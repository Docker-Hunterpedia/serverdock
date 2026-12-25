package localops

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// psql reads the statements from its input, so that \gexec and \getenv work; values are given
// as variables, which psql quotes (:'x'). The socket of the postgres image trusts.
const pgClient = `printf '%s\n' "$SD_SQL" | exec psql -X -q -At -w -v ON_ERROR_STOP=1 -U "$SD_USER" -d "$SD_DB" "$@"`

func (h *handlers) psql(ctx context.Context, container, user, db, script string, env []string, vars ...string) (clientRun, error) {
	argv := []string{"sh", "-c", pgClient, "sh"}
	for _, v := range vars {
		argv = append(argv, "-v", v)
	}
	return h.client(ctx, container, argv, append(env, "SD_USER="+user, "SD_DB="+db, "SD_SQL="+script, "PGCLIENTENCODING=UTF8"))
}

// scramVerifier is what PostgreSQL stores of a password (RFC 5802), made here so that the
// password never stands in a statement or a log of the database.
func scramVerifier(password string) (string, error) {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	const iterations = 4096
	salted, err := pbkdf2.Key(sha256.New, password, salt, iterations, sha256.Size)
	if err != nil {
		return "", err
	}
	mac := func(key []byte, text string) []byte {
		m := hmac.New(sha256.New, key)
		m.Write([]byte(text))
		return m.Sum(nil)
	}
	stored := sha256.Sum256(mac(salted, "Client Key"))
	b64 := base64.StdEncoding.EncodeToString
	return "SCRAM-SHA-256$" + strconv.Itoa(iterations) + ":" + b64(salt) + "$" + b64(stored[:]) + ":" + b64(mac(salted, "Server Key")), nil
}

// The account is removed, if it is there, and made new, so that an old one with an old
// password is never met. A superuser of that name is not ServerDock's and is left alone.
const pgDrop = `SET statement_timeout = '10s';
SELECT pg_catalog.pg_terminate_backend(pid) FROM pg_catalog.pg_stat_activity WHERE usename = 'serverdock_reader' \g /dev/null
SELECT 'DROP OWNED BY serverdock_reader' FROM pg_catalog.pg_roles WHERE rolname = 'serverdock_reader' AND NOT rolsuper \gexec
SELECT 'DROP ROLE serverdock_reader' FROM pg_catalog.pg_roles WHERE rolname = 'serverdock_reader' AND NOT rolsuper \gexec
`

const pgCreate = `\getenv verifier SD_VERIFIER
CREATE ROLE serverdock_reader LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS CONNECTION LIMIT 2 PASSWORD :'verifier';
GRANT pg_read_all_data TO serverdock_reader;
ALTER ROLE serverdock_reader SET search_path = '';
ALTER ROLE serverdock_reader SET default_transaction_read_only = on;
ALTER ROLE serverdock_reader SET statement_timeout = '10s';
ALTER ROLE serverdock_reader SET lock_timeout = '5s';
ALTER ROLE serverdock_reader SET idle_in_transaction_session_timeout = '15s';
`

func (h *handlers) pgAccount(ctx context.Context, a agentops.ExplorerAccountArgs) error {
	script, env := pgDrop, []string(nil)
	if a.Enable {
		v, err := scramVerifier(a.Password.Get())
		if err != nil {
			return opErr(agent.CodeInvalid, "the password could not be prepared")
		}
		script, env = pgDrop+pgCreate, []string{"SD_VERIFIER=" + v}
	}
	// BEGIN and COMMIT: a failure leaves the account as it was.
	run, err := h.psql(ctx, a.Container, a.Admin, a.Database, "BEGIN;\n"+script+"COMMIT;", env)
	if err != nil {
		return err
	}
	switch {
	case run.code == 0:
		return nil
	case strings.Contains(run.errText, "already exists"):
		return opErr(agent.CodeConflict, "the database has a superuser named serverdock_reader, which ServerDock did not make: remove it first")
	case strings.Contains(run.errText, "cannot be dropped"):
		return opErr(agent.CodeConflict, "the role serverdock_reader owns or was granted something in another database: remove it by hand first")
	}
	return opErr(agent.CodeConflict, "the database did not change the read-only account")
}

// A view is read like a table: it runs its query, and with it whatever code of the app the
// query calls, in the read-only transaction.
//
// The system schemas are left out of the list and of every question: pg_read_all_data reaches
// password hashes there. A table that has a foreign table below it reaches another server.
const (
	pgFrom    = `pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace`
	pgForeign = `EXISTS (WITH RECURSIVE d(oid) AS (SELECT i.inhrelid FROM pg_catalog.pg_inherits i WHERE i.inhparent = c.oid
		UNION SELECT i.inhrelid FROM pg_catalog.pg_inherits i JOIN d ON i.inhparent = d.oid)
		SELECT 1 FROM d JOIN pg_catalog.pg_class x ON x.oid = d.oid WHERE x.relkind = 'f')`
	pgOwn   = `n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'`
	pgTable = `n.nspname = :'s' AND c.relname = :'t' AND c.relkind IN ('r', 'p', 'm', 'v') AND ` + pgOwn + ` AND NOT ` + pgForeign
)

const pgTables = `BEGIN READ ONLY;
SELECT pg_catalog.json_build_object('s', n.nspname, 't', c.relname, 'k', c.relkind, 'n', c.reltuples::bigint, 'f', (` + pgForeign + `)::int)
FROM ` + pgFrom + `
WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f') AND NOT c.relispartition AND ` + pgOwn + `
ORDER BY n.nspname, c.relname LIMIT 501;
COMMIT;`

// The head, the columns, and the statement of the rows, which the database writes itself from
// its catalogue (format's %I quotes every name) and psql runs with \gexec. A value is cut and
// measured in the database; over 1 MiB as stored it is not read.
const pgRows = `BEGIN READ ONLY;
SELECT pg_catalog.json_build_object('head', 1, 'n', c.reltuples::bigint,
	'columns', (SELECT count(*) FROM pg_catalog.pg_attribute a WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped),
	'pk', (SELECT count(*) FROM pg_catalog.pg_index i WHERE i.indrelid = c.oid AND i.indisprimary),
	'rls', (CASE WHEN c.relkind = 'v' THEN EXISTS (SELECT 1 FROM pg_catalog.pg_class x WHERE x.relrowsecurity)
		ELSE pg_catalog.row_security_active(c.oid) END)::int)
FROM ` + pgFrom + ` WHERE ` + pgTable + `;
SELECT pg_catalog.json_build_object('c', a.attname, 'y', pg_catalog.format_type(a.atttypid, a.atttypmod),
	'p', COALESCE(a.attnum = ANY (i.indkey), false)::int)
FROM ` + pgFrom + ` JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
LEFT JOIN pg_catalog.pg_index i ON i.indrelid = c.oid AND i.indisprimary
WHERE ` + pgTable + ` ORDER BY a.attnum LIMIT 100;
SELECT pg_catalog.format('SELECT pg_catalog.array_to_json(ARRAY[%s]::json[]) FROM %I.%I%s LIMIT 51 OFFSET %s',
	(SELECT pg_catalog.string_agg(pg_catalog.format(
		CASE WHEN a.atttypid = 'pg_catalog.bytea'::pg_catalog.regtype THEN
			$q$CASE WHEN pg_catalog.num_nulls(%1$I) = 1 THEN NULL WHEN pg_catalog.pg_column_size(%1$I) > 1048576 THEN pg_catalog.json_build_array('large', '', pg_catalog.pg_column_size(%1$I)) ELSE pg_catalog.json_build_array('binary', pg_catalog.encode(pg_catalog.substring(%1$I, 1, 32), 'hex'), pg_catalog.octet_length(%1$I)) END$q$
		ELSE
			$q$CASE WHEN pg_catalog.num_nulls(%1$I) = 1 THEN NULL WHEN pg_catalog.pg_column_size(%1$I) > 1048576 THEN pg_catalog.json_build_array('large', '', pg_catalog.pg_column_size(%1$I)) ELSE pg_catalog.json_build_array('text', pg_catalog.left(%1$I::text, 1024), pg_catalog.octet_length(%1$I::text)) END$q$
		END, a.attname), ', ' ORDER BY a.attnum)
	FROM (SELECT attname, atttypid, attnum FROM pg_catalog.pg_attribute WHERE attrelid = c.oid AND attnum > 0 AND NOT attisdropped ORDER BY attnum LIMIT 100) a),
	n.nspname, c.relname,
	COALESCE((SELECT ' ORDER BY ' || pg_catalog.string_agg(pg_catalog.format('%I.%I', c.relname, a.attname), ', ' ORDER BY k.ord)
		FROM pg_catalog.pg_index i CROSS JOIN LATERAL pg_catalog.unnest(i.indkey) WITH ORDINALITY k(attnum, ord)
		JOIN pg_catalog.pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
		WHERE i.indrelid = c.oid AND i.indisprimary), ''),
	:'off'::int)
FROM ` + pgFrom + ` WHERE ` + pgTable + `
\gexec
COMMIT;`

func (h *handlers) pgRead(ctx context.Context, a agentops.ExplorerReadArgs, res *agentops.ExplorerReadResult) error {
	env := []string{"PGPASSWORD=" + a.Password.Get(),
		"PGOPTIONS=-c statement_timeout=10000 -c lock_timeout=5000 -c idle_in_transaction_session_timeout=15000 -c default_transaction_read_only=on -c search_path=pg_catalog"}
	script, vars := pgTables, []string(nil)
	if a.What == agentops.ExplorerRows {
		script, vars = pgRows, []string{"s=" + a.Schema, "t=" + a.Table, "off=" + strconv.Itoa(a.Offset)}
	}
	run, err := h.psql(ctx, a.Container, "serverdock_reader", a.Database, script, env, vars...)
	if err != nil {
		return err
	}
	if run.code != 0 {
		switch {
		case strings.Contains(run.errText, `role "serverdock_reader" does not exist`) || strings.Contains(run.errText, "password authentication failed"):
			res.NoAccount = true
			return nil
		case strings.Contains(run.errText, "statement timeout") || strings.Contains(run.errText, "lock timeout"):
			return opErr(agent.CodeTimeout, explorerStopped)
		case strings.Contains(run.errText, "too many connections"):
			return opErr(agent.CodeConflict, "busy, try again")
		case strings.Contains(run.errText, "permission denied"):
			return opErr(agent.CodeConflict, explorerNotRead)
		case strings.Contains(run.errText, "read-only transaction"):
			return opErr(agent.CodeConflict, explorerWrites)
		}
		return opErr(agent.CodeConflict, explorerNoAnswer)
	}
	if a.What == agentops.ExplorerRows {
		return rowsResult(run, res)
	}
	return tablesResult(run, res,
		map[string]string{"r": "table", "p": "table", "v": "view", "m": "materialized view", "f": "foreign table"},
		map[string]bool{"r": true, "p": true, "m": true, "v": true})
}
