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
const pgClient = `exec psql -X -q -At -w -v ON_ERROR_STOP=1 -U "$SD_USER" -d "$SD_DB" "$@"` + sqlDoc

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

// pgRemoveReader takes the reader out of a PostgreSQL server: the one way it is removed, when
// the explorer is switched off or made new and before an old volume goes on the network
// (password.go). It answers one word: gone, kept (it can no longer sign in), part (the same,
// and a database that takes connections refused: to be tried again) or super (a superuser of
// that name is not ServerDock's and is left alone).
//
// What somebody gave the reader is given to the main user, database by database, before DROP
// OWNED, which then only takes back rights: DROP OWNED alone would delete it. A database that
// takes no connections is not opened; if the role cannot be dropped for what it has there, it
// loses its login and its password instead.
//
// What is given over must not come with the main user's rights, who is a superuser: the
// reader's SECURITY DEFINER routines become SECURITY INVOKER, its views check their caller's
// rights, and its rules, which would act with the new owner's rights, are switched off.
const pgRemoveReader = `u="${SD_USER:-$POSTGRES_USER}"
export u PGCLIENTENCODING=UTF8 PGOPTIONS='-c statement_timeout=60000 -c lock_timeout=5000'
db="${SD_DB:-postgres}"
q() { PGDATABASE="$db" psql -X -q -At -w -v ON_ERROR_STOP=1 -U "$u" "$@"; }
state=$(q -c "SELECT CASE WHEN rolsuper THEN 'super' ELSE 'there' END FROM pg_catalog.pg_roles WHERE rolname = 'serverdock_reader'") || exit 1
[ "$state" = super ] && { echo super; exit 0; }
[ "$state" = there ] || { echo gone; exit 0; }
q -c "ALTER ROLE serverdock_reader NOLOGIN" || exit 1
q -c "SELECT pg_catalog.pg_terminate_backend(pid) FROM pg_catalog.pg_stat_activity WHERE usename = 'serverdock_reader'" >/dev/null || exit 1
q -0 -c "SELECT datname FROM pg_catalog.pg_database WHERE datallowconn AND datconnlimit <> -2 ORDER BY 1" | xargs -0 -n1 sh -c 'printf "%s\n" "BEGIN;" "SET LOCAL search_path = pg_catalog;" "SELECT format(\$q\$ALTER ROUTINE %I.%I(%s) SECURITY INVOKER\$q\$, n.nspname, p.proname, pg_get_function_identity_arguments(p.oid)) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace JOIN pg_roles r ON r.oid = p.proowner WHERE r.rolname = \$q\$serverdock_reader\$q\$ AND p.prosecdef \\gexec" "SELECT format(\$q\$ALTER VIEW %I.%I SET (security_invoker = true)\$q\$, n.nspname, c.relname) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace JOIN pg_roles r ON r.oid = c.relowner WHERE r.rolname = \$q\$serverdock_reader\$q\$ AND c.relkind = \$q\$v\$q\$ \\gexec" "SELECT format(\$q\$ALTER TABLE %I.%I DISABLE RULE %I\$q\$, n.nspname, c.relname, w.rulename) FROM pg_rewrite w JOIN pg_class c ON c.oid = w.ev_class JOIN pg_namespace n ON n.oid = c.relnamespace JOIN pg_roles r ON r.oid = c.relowner WHERE r.rolname = \$q\$serverdock_reader\$q\$ AND w.rulename <> \$q\$_RETURN\$q\$ \\gexec" "REASSIGN OWNED BY serverdock_reader TO :\"main\";" "DROP OWNED BY serverdock_reader;" "COMMIT;" |
	PGDATABASE="$1" psql -X -q -w -v ON_ERROR_STOP=1 -U "$u" -v main="$u"' sh >&2
failed=$?
if q -c "DROP ROLE serverdock_reader"; then echo gone; exit 0; fi
q -c "ALTER ROLE serverdock_reader NOLOGIN PASSWORD NULL" || exit 1
[ "$failed" = 0 ] && echo kept || echo part
`

// The account is made, or, where it could not be removed, made new in its place: no
// membership, setting or password of before stays.
const pgCreate = `BEGIN;
SET statement_timeout = '10s';
\getenv verifier SD_VERIFIER
SELECT 'CREATE ROLE serverdock_reader' WHERE NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = 'serverdock_reader') \gexec
SELECT pg_catalog.format('REVOKE %I FROM serverdock_reader', g.rolname) FROM pg_catalog.pg_auth_members m
	JOIN pg_catalog.pg_roles g ON g.oid = m.roleid JOIN pg_catalog.pg_roles r ON r.oid = m.member WHERE r.rolname = 'serverdock_reader' \gexec
ALTER ROLE serverdock_reader RESET ALL;
ALTER ROLE serverdock_reader LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS CONNECTION LIMIT 2 PASSWORD :'verifier';
GRANT pg_read_all_data TO serverdock_reader;
ALTER ROLE serverdock_reader SET search_path = '';
ALTER ROLE serverdock_reader SET default_transaction_read_only = on;
ALTER ROLE serverdock_reader SET temp_file_limit = '256MB';
ALTER ROLE serverdock_reader SET statement_timeout = '10s';
ALTER ROLE serverdock_reader SET lock_timeout = '5s';
ALTER ROLE serverdock_reader SET idle_in_transaction_session_timeout = '15s';
COMMIT;`

// pgAccount reports whether an old account could only be shut and not removed.
func (h *handlers) pgAccount(ctx context.Context, a agentops.ExplorerAccountArgs) (kept bool, err error) {
	var verifier string
	if a.Enable {
		if verifier, err = scramVerifier(a.Password.Get()); err != nil {
			return false, opErr(agent.CodeInvalid, "the password could not be prepared")
		}
	}
	// As the admin, a time limit a person set for that role must not cut the work.
	run, err := h.client(ctx, a.Container, []string{"sh", "-c", postgresNoLimit + pgRemoveReader}, []string{"SD_USER=" + a.Admin, "SD_DB=" + a.Database})
	if err != nil {
		return false, err
	}
	state := run.lines()[len(run.lines())-1]
	refused := opErr(agent.CodeConflict, "the database did not change the read-only account")
	switch {
	case run.code == 0 && state == "part":
		return false, opErr(agent.CodeConflict, "the read-only account can no longer sign in, but could not be removed from every database: try again")
	case run.code != 0 || state != "gone" && state != "kept" && state != "super":
		return false, refused
	case !a.Enable:
		return state == "kept", nil
	case state == "super":
		return false, opErr(agent.CodeConflict, "the database has a superuser named serverdock_reader, which ServerDock did not make: remove it first")
	}
	// BEGIN and COMMIT in the script: a failure leaves the account without its login.
	if run, err = h.psql(ctx, a.Container, a.Admin, a.Database, pgCreate, []string{"SD_VERIFIER=" + verifier, "PGOPTIONS=-c statement_timeout=0"}); err != nil {
		return false, err
	}
	if run.code != 0 {
		return false, refused
	}
	return false, nil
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
	pgOwn = `n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'`
	// Reading these would run code of a role that is not a superuser with the reader's right
	// to read everything: its view, its row rules, or a cast it made for a type it owns.
	pgOthers = `((c.relkind = 'v' OR c.relrowsecurity) AND NOT (SELECT o.rolsuper FROM pg_catalog.pg_roles o WHERE o.oid = c.relowner)
		OR EXISTS (WITH RECURSIVE y(oid) AS (SELECT a.atttypid FROM pg_catalog.pg_attribute a WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		UNION SELECT b.typbasetype FROM pg_catalog.pg_type b JOIN y ON y.oid = b.oid WHERE b.typbasetype <> 0)
		SELECT 1 FROM y JOIN pg_catalog.pg_type b ON b.oid = y.oid JOIN pg_catalog.pg_roles o ON o.oid = b.typowner WHERE NOT o.rolsuper))`
	pgTable = `n.nspname = :'s' AND c.relname = :'t' AND c.relkind IN ('r', 'p', 'm', 'v') AND ` + pgOwn + ` AND NOT ` + pgForeign + ` AND NOT ` + pgOthers
)

const pgTables = `BEGIN READ ONLY;
SELECT pg_catalog.json_build_object('s', n.nspname, 't', c.relname, 'k', c.relkind, 'n', c.reltuples::bigint, 'f', (` + pgForeign + `)::int, 'o', (` + pgOthers + `)::int)
FROM ` + pgFrom + `
WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f') AND NOT c.relispartition AND ` + pgOwn + `
ORDER BY n.nspname, c.relname LIMIT 501;
COMMIT;`

// The head, the columns, and the statement of the rows, which the database writes itself from
// its catalogue (format's %I quotes every name) and psql runs with \gexec. A value is cut and
// measured in the database. Over 1 MiB as stored it is not read; nor is a value over 64 KiB
// that is stored compressed, unless it is plain text: making text of it would unpack all of
// it, far beyond what it takes as stored.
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
SELECT pg_catalog.format('SELECT pg_catalog.array_to_json(ARRAY[%1$s]::json[]) FROM (SELECT * FROM %2$I.%3$I%4$s LIMIT 51 OFFSET %5$s) AS %3$I',
	(SELECT pg_catalog.string_agg(pg_catalog.format(
		CASE WHEN a.atttypid = 'pg_catalog.bytea'::pg_catalog.regtype THEN
			$q$CASE WHEN pg_catalog.num_nulls(%1$I) = 1 THEN NULL WHEN pg_catalog.pg_column_size(%1$I) > 1048576 THEN pg_catalog.json_build_array('large', '', pg_catalog.pg_column_size(%1$I)) ELSE pg_catalog.json_build_array('binary', pg_catalog.encode(pg_catalog.substring(%1$I, 1, 32), 'hex'), pg_catalog.octet_length(%1$I)) END$q$
		ELSE
			$q$CASE WHEN pg_catalog.num_nulls(%1$I) = 1 THEN NULL WHEN pg_catalog.pg_column_size(%1$I) > 1048576 OR pg_catalog.pg_column_size(%1$I) > %2$s AND pg_catalog.pg_column_compression(%1$I) IS NOT NULL THEN pg_catalog.json_build_array('large', '', pg_catalog.pg_column_size(%1$I)) ELSE pg_catalog.json_build_array('text', pg_catalog.left(%1$I::text, 1024), pg_catalog.octet_length(%1$I::text), pg_catalog.length(%1$I::text) > 1024) END$q$
		END, a.attname,
		CASE WHEN a.atttypid IN ('pg_catalog.text'::pg_catalog.regtype, 'pg_catalog.varchar'::pg_catalog.regtype, 'pg_catalog.bpchar'::pg_catalog.regtype) THEN '1048576' ELSE '65536' END), ', ' ORDER BY a.attnum)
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
		case strings.Contains(run.errText, `role "serverdock_reader" does not exist`) || strings.Contains(run.errText, "password authentication failed") ||
			strings.Contains(run.errText, "is not permitted to log in"):
			res.NoAccount = true
			return nil
		case strings.Contains(run.errText, "statement timeout") || strings.Contains(run.errText, "lock timeout"):
			return opErr(agent.CodeTimeout, explorerStopped)
		case strings.Contains(run.errText, "too many connections"):
			return opErr(agent.CodeConflict, "busy, try again")
		case strings.Contains(run.errText, "has not been populated") || strings.Contains(run.errText, "invalid byte sequence"):
			return opErr(agent.CodeConflict, explorerUnread)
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
