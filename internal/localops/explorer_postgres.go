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
// The reader's objects are never given to another role: the main user is a superuser, and
// what the reader owns (a table with an index of somebody's function, say) would run with a
// superuser's rights, by autovacuum alone. A reader that owns anything stays, shut: no
// login, no password, no membership either way. One that owns nothing loses its rights in
// every database that takes connections and is dropped; if that cannot be (a database that
// takes none), it stays shut too.
const pgRemoveReader = `u="${SD_USER:-$POSTGRES_USER}"
export u PGCLIENTENCODING=UTF8 PGOPTIONS='-c statement_timeout=60000 -c lock_timeout=5000 -c search_path=pg_catalog'
db="${SD_DB:-postgres}"
q() { PGDATABASE="$db" psql -X -q -At -w -v ON_ERROR_STOP=1 -U "$u" "$@"; }
state=$(q -c "SELECT CASE WHEN rolsuper THEN 'super' ELSE 'there' END FROM pg_catalog.pg_roles WHERE rolname = 'serverdock_reader'") || exit 1
[ "$state" = super ] && { echo super; exit 0; }
[ "$state" = there ] || { echo gone; exit 0; }
# From the login's end on, a failure is not "nothing was changed".
part() { echo part; exit 0; }
q -c "ALTER ROLE serverdock_reader NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS NOLOGIN PASSWORD NULL" || exit 1
q -c "SELECT pg_catalog.pg_terminate_backend(pid) FROM pg_catalog.pg_stat_activity WHERE usename = 'serverdock_reader'" >/dev/null || part
q >&2 <<'SDEOF' || part
SELECT pg_catalog.format('REVOKE %I FROM %I GRANTED BY %I CASCADE', g.rolname, r.rolname, b.rolname) FROM pg_catalog.pg_auth_members m
JOIN pg_catalog.pg_roles g ON g.oid = m.roleid JOIN pg_catalog.pg_roles r ON r.oid = m.member JOIN pg_catalog.pg_roles b ON b.oid = m.grantor
WHERE 'serverdock_reader' IN (g.rolname, r.rolname) \gexec
SDEOF
owns=$(q <<'SDEOF'
SELECT pg_catalog.translate(pg_catalog.left(pg_catalog.string_agg(pg_catalog.format('%s in %s: %s', kind, COALESCE(datname, 'the server'), n), '; ' ORDER BY datname, kind), 500), E'\n\r', '  ')
FROM (SELECT d.datname, CASE s.classid WHEN 'pg_catalog.pg_class'::pg_catalog.regclass THEN 'tables or views' WHEN 'pg_catalog.pg_proc'::pg_catalog.regclass THEN 'functions'
WHEN 'pg_catalog.pg_largeobject'::pg_catalog.regclass THEN 'large objects' WHEN 'pg_catalog.pg_type'::pg_catalog.regclass THEN 'types' WHEN 'pg_catalog.pg_namespace'::pg_catalog.regclass THEN 'schemas' ELSE 'other objects' END AS kind, pg_catalog.count(*) AS n
FROM pg_catalog.pg_shdepend s JOIN pg_catalog.pg_roles r ON r.oid = s.refobjid LEFT JOIN pg_catalog.pg_database d ON d.oid = s.dbid
WHERE s.refclassid = 'pg_catalog.pg_authid'::pg_catalog.regclass AND s.deptype = 'o' AND s.classid <> 'pg_catalog.pg_default_acl'::pg_catalog.regclass AND r.rolname = 'serverdock_reader' GROUP BY 1, 2) t
SDEOF
) || part
[ -n "$owns" ] && { echo "owns $owns"; echo kept; exit 0; }
q -0 -c "SELECT datname FROM pg_catalog.pg_database WHERE datallowconn AND datconnlimit <> -2 ORDER BY 1" | xargs -0 -n1 sh -c 'printf "%s\n" "DROP OWNED BY serverdock_reader;" | PGDATABASE="$1" psql -X -q -w -v ON_ERROR_STOP=1 -U "$u"' sh >&2
failed=$?
q -c "DROP ROLE serverdock_reader" && { echo gone; exit 0; }
[ "$failed" = 0 ] && echo kept || echo part
`

// removal reads what pgRemoveReader printed: the state, and before it what the reader owns.
func removal(lines []string) (state, holds string) {
	for _, l := range lines {
		if h, ok := strings.CutPrefix(l, "owns "); ok {
			holds = h
		} else if l != "" {
			state = l
		}
	}
	return state, holds
}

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
func (h *handlers) pgAccount(ctx context.Context, a agentops.ExplorerAccountArgs) (res agentops.ExplorerAccountResult, err error) {
	var verifier string
	if a.Enable {
		if verifier, err = scramVerifier(a.Password.Get()); err != nil {
			return res, opErr(agent.CodeInvalid, "the password could not be prepared")
		}
	}
	// As the admin, a time limit a person set for that role must not cut the work.
	run, err := h.client(ctx, a.Container, []string{"sh", "-c", postgresNoLimit + pgRemoveReader}, []string{"SD_USER=" + a.Admin, "SD_DB=" + a.Database})
	if err != nil {
		return res, err
	}
	state, holds := removal(run.lines())
	refused := opErr(agent.CodeConflict, "the database did not change the read-only account")
	switch {
	case run.code == 0 && state == "part":
		return res, opErr(agent.CodeConflict, "the read-only account can no longer sign in, but could not be removed from every database: try again")
	case run.code != 0 || state != "gone" && state != "kept" && state != "super":
		return res, refused
	case !a.Enable:
		return agentops.ExplorerAccountResult{Kept: state == "kept", Holds: holds}, nil
	case state == "super":
		return res, opErr(agent.CodeConflict, "the database has a superuser named serverdock_reader, which ServerDock did not make: remove it first")
	case holds != "":
		// Made again it could read everything, and what it owns would run with that right.
		return res, opErr(agent.CodeConflict, "the old account serverdock_reader owns something (%s): remove it or give it to another role first, then turn the explorer on", agent.CleanText(holds, 300))
	}
	// BEGIN and COMMIT in the script: a failure leaves the account without its login.
	if run, err = h.psql(ctx, a.Container, a.Admin, a.Database, pgCreate, []string{"SD_VERIFIER=" + verifier, noTimeLimit}); err != nil {
		return res, err
	}
	switch run.code {
	case 0:
		return res, nil
	case psqlLost:
		return res, lostAccount()
	}
	return res, refused
}

// psqlLost is psql's exit status for a connection that went away: the COMMIT may have
// happened, so it is no refusal.
const psqlLost = 2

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
	// Reading these could run code of a role that is not a superuser with the reader's right
	// to read everything: the planner runs immutable functions of indexes, statistics and
	// partition keys, a view and a row rule run what they call, and a cast to text runs for a
	// type its owner made. So a relation is opened only if it, what is below it, what its
	// view or row rule reads, and the types of its columns belong to superusers; and so do
	// the schemas of those relations (public: the database's owner), because the owner of a
	// schema may drop what is in it and put its own in its place between check and read.
	pgOthers = `(EXISTS (WITH RECURSIVE e(a, b) AS (
		SELECT i.inhparent, i.inhrelid FROM pg_catalog.pg_inherits i
		UNION ALL SELECT w.ev_class, d.refobjid FROM pg_catalog.pg_rewrite w JOIN pg_catalog.pg_class v ON v.oid = w.ev_class AND v.relkind = 'v'
			JOIN pg_catalog.pg_depend d ON d.classid = 'pg_catalog.pg_rewrite'::pg_catalog.regclass AND d.objid = w.oid AND d.refclassid = 'pg_catalog.pg_class'::pg_catalog.regclass
		UNION ALL SELECT p.polrelid, d.refobjid FROM pg_catalog.pg_policy p JOIN pg_catalog.pg_depend d ON d.classid = 'pg_catalog.pg_policy'::pg_catalog.regclass AND d.objid = p.oid AND d.refclassid = 'pg_catalog.pg_class'::pg_catalog.regclass),
		r(oid) AS (SELECT c.oid UNION SELECT e.b FROM r JOIN e ON e.a = r.oid)
		SELECT 1 FROM r JOIN pg_catalog.pg_class x ON x.oid = r.oid JOIN pg_catalog.pg_roles o ON o.oid = x.relowner
		JOIN pg_catalog.pg_namespace ns ON ns.oid = x.relnamespace JOIN pg_catalog.pg_roles so ON so.oid = CASE
			WHEN ns.nspowner = (SELECT g.oid FROM pg_catalog.pg_roles g WHERE g.rolname = 'pg_database_owner')
			THEN (SELECT d.datdba FROM pg_catalog.pg_database d WHERE d.datname = pg_catalog.current_database()) ELSE ns.nspowner END
		WHERE NOT (o.rolsuper AND so.rolsuper))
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
// its catalogue (format's %I quotes every name) and psql runs with \gexec. The relation is
// locked first and every later statement checks it again, so that what was checked is what is
// read (a materialized view takes no LOCK TABLE: preparing a statement on it holds it, and
// plans nothing).
//
// A value is cut and measured in the database, and its text is made once. What it may cost
// depends on its type, because a few stored bytes can be a very long text (a number is
// 1e131000):
//   - text, json, xml: not over 1 MiB as stored, nor over 64 KiB that is stored compressed;
//   - bytea: not over 1 MiB (only its head is unpacked);
//   - types of fixed length: always;
//   - arrays of those (of fixed length, or text), jsonb and numeric[]: not over 1 MiB, nor over
//     8 KiB compressed, and an array not over 10,000 elements (NULLs are stored in a few
//     bytes); jsonb and numeric[] also hold no number of 1e100 or more, or with over 100
//     decimals;
//   - everything else (composite, range, other arrays): not over 256 bytes, nor compressed.
const pgRows = `BEGIN READ ONLY;
SELECT pg_catalog.format(CASE c.relkind WHEN 'm' THEN 'PREPARE sd_hold AS SELECT 1 FROM %I.%I' ELSE 'LOCK TABLE %I.%I IN ACCESS SHARE MODE' END, n.nspname, c.relname)
FROM ` + pgFrom + ` WHERE ` + pgTable + `
\gexec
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
		'CASE WHEN pg_catalog.num_nulls(%1$I) = 1 THEN NULL ' ||
		CASE WHEN k.kind = 'fixed' THEN '' ELSE 'WHEN pg_catalog.pg_column_size(%1$I) > ' ||
			CASE k.kind WHEN 'other' THEN '256 OR pg_catalog.pg_column_compression(%1$I) IS NOT NULL'
				WHEN 'bytea' THEN '1048576'
				ELSE '1048576 OR pg_catalog.pg_column_compression(%1$I) IS NOT NULL AND pg_catalog.pg_column_size(%1$I) > ' ||
					CASE k.kind WHEN 'text' THEN '65536' ELSE '8192' END END ||
			CASE WHEN k.kind IN ('array', 'numerics') THEN ' OR pg_catalog.cardinality(%1$I) > 10000' ELSE '' END ||
			CASE k.kind
				WHEN 'jsonb' THEN $q$ OR EXISTS (SELECT 1 FROM pg_catalog.jsonb_path_query(%1$I, 'strict $.** ? (@.type() == "number")') AS sd(v) WHERE pg_catalog.abs(sd.v::numeric) >= 1e100 OR pg_catalog.scale(sd.v::numeric) > 100)$q$
				WHEN 'numerics' THEN ' OR EXISTS (SELECT 1 FROM pg_catalog.unnest(%1$I) AS sd(v) WHERE pg_catalog.abs(sd.v) >= 1e100 AND sd.v NOT IN (''NaN'', ''Infinity'', ''-Infinity'') OR pg_catalog.scale(sd.v) > 100)'
				ELSE '' END ||
			$q$ THEN pg_catalog.json_build_array('large', '', pg_catalog.pg_column_size(%1$I)) $q$ END ||
		CASE k.kind WHEN 'bytea' THEN $q$ELSE pg_catalog.json_build_array('binary', pg_catalog.encode(pg_catalog.substring(%1$I, 1, 32), 'hex'), pg_catalog.octet_length(%1$I)) END$q$
			ELSE $q$ELSE (SELECT pg_catalog.json_build_array('text', pg_catalog.left(sd.v, 1024), pg_catalog.octet_length(sd.v), pg_catalog.length(pg_catalog.left(sd.v, 1025)) > 1024) FROM (SELECT %1$I::text AS v OFFSET 0) AS sd) END$q$ END,
		a.attname), ', ' ORDER BY a.attnum)
	FROM (SELECT attname, atttypid, attnum FROM pg_catalog.pg_attribute WHERE attrelid = c.oid AND attnum > 0 AND NOT attisdropped ORDER BY attnum LIMIT 100) a
	CROSS JOIN LATERAL (WITH RECURSIVE y(oid) AS (SELECT a.atttypid UNION ALL SELECT t.typbasetype FROM pg_catalog.pg_type t JOIN y ON t.oid = y.oid WHERE t.typbasetype <> 0)
		SELECT CASE
			WHEN t.oid = 'pg_catalog.bytea'::pg_catalog.regtype THEN 'bytea'
			WHEN t.oid = 'pg_catalog.jsonb'::pg_catalog.regtype THEN 'jsonb'
			WHEN t.oid = 'pg_catalog.numeric[]'::pg_catalog.regtype THEN 'numerics'
			WHEN t.typlen > 0 THEN 'fixed'
			WHEN t.typcategory = 'S' OR t.oid IN ('pg_catalog.json'::pg_catalog.regtype, 'pg_catalog.xml'::pg_catalog.regtype) THEN 'text'
			WHEN t.typcategory = 'A' AND EXISTS (SELECT 1 FROM pg_catalog.pg_type el WHERE el.oid = t.typelem AND (el.typlen > 0 OR el.typcategory = 'S')) THEN 'array'
			ELSE 'other' END AS kind
		FROM y JOIN pg_catalog.pg_type t ON t.oid = y.oid WHERE t.typbasetype = 0) k),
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
		"PGOPTIONS=-c statement_timeout=10000 -c lock_timeout=5000 -c idle_in_transaction_session_timeout=15000 -c default_transaction_read_only=on -c search_path=pg_catalog " +
			// A read that is given up (a closed tab) ends in the database within a second, not at
			// its time limit: until then it holds one of the two connections.
			"-c client_connection_check_interval=1000"}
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
