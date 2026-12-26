package localops

import (
	"context"
	"encoding/json"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// nameRe is the shape of a user or database name that may stand in a statement or in argv.
var nameRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`) })

// listLimit is one more than a result keeps, so that a cut list is reported as cut.
const listLimit = "65" // agentops.MaxCheckItems + 1

const (
	refused      = "the database refused the password"
	notAnswering = "the database did not answer; one that was just deployed needs a moment"
)

// address is the container's own address on one of its networks, never a loopback one: the
// postgres image trusts its socket and loopback, where any password passes.
func address(info dockerapi.ContainerInfo) (string, bool) {
	for _, n := range slices.Sorted(maps.Keys(info.Networks)) {
		ip, err := netip.ParseAddr(info.Networks[n].IPAddress)
		if err == nil && !ip.IsLoopback() && !ip.IsUnspecified() {
			return ip.String(), true
		}
	}
	return "", false
}

// check is db_check: it signs in to the live database over the network, with the engine's
// template variables, and lists what a dump would not carry over.
func (h *handlers) check(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agentops.DBCheckArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	info, err := h.container(ctx, a.Container, a.Service)
	if err != nil {
		return nil, err
	}
	ip, ok := address(info)
	if !ok {
		return nil, opErr(agent.CodeConflict, "the database's container has no network address")
	}
	vars := map[string]string{}
	for _, e := range a.Env.Get() {
		k, v, _ := strings.Cut(e, "=")
		vars[k] = v
	}
	switch a.Engine {
	case "postgres":
		return h.checkPostgres(ctx, a.Container, ip, vars)
	case "mysql":
		return h.checkMySQL(ctx, a.Container, ip, vars)
	case "redis":
		return h.checkRedis(ctx, a.Container, ip, vars)
	}
	return nil, opErr(agent.CodeInvalid, "there is no password check for this engine")
}

// answer reads the one line of JSON a check's query prints. A client that failed with one of
// the refusals means a wrong password; any other failure means the database did not answer.
func answer(stdout, stderr string, code int, refusals ...string) (agentops.DBCheckResult, error) {
	var r agentops.DBCheckResult
	if code != 0 {
		for _, s := range refusals {
			if strings.Contains(stderr, s) {
				return agentops.DBCheckResult{Detail: refused}, nil
			}
		}
		return r, opErr(agent.CodeConflict, notAnswering)
	}
	unreadable := opErr(agent.CodeConflict, "the database's answer could not be read")
	d, n := json.NewDecoder(strings.NewReader(stdout)), 0
	for ; d.More(); n++ {
		if d.Decode(&r) != nil {
			return agentops.DBCheckResult{}, unreadable
		}
	}
	if n == 0 {
		return agentops.DBCheckResult{}, unreadable
	}
	r.OK = true
	return r, nil
}

func pgList(query string) string {
	return "(SELECT json_agg(n) FROM (" + query + " ORDER BY 1 LIMIT " + listLimit + ") q)"
}

// ReaderAccount is the read-only account of the data explorer (plan 0047). It is ServerDock's,
// so no check lists it as something of the user's. Only the account as ServerDock makes it is
// left out: in MySQL the one on localhost, in PostgreSQL the one that is no superuser.
const ReaderAccount = "serverdock_reader"

// pgNotReader is true of every row of pg_roles r but the reader as ServerDock makes it.
func pgNotReader(r string) string {
	return "(" + r + ".rolname IS DISTINCT FROM '" + ReaderAccount + "' OR " + r + ".rolsuper)"
}

const pgOwnSchemas = `n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'`

// ownCode are the functions of the database's own schemas that no extension brought.
const ownCode = `pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE ` + pgOwnSchemas +
	` AND NOT EXISTS (SELECT 1 FROM pg_depend x WHERE x.classid = 'pg_proc'::regclass AND x.objid = p.oid AND x.deptype = 'e')`

// pgGrants are the grants and the restrictions that --no-privileges leaves behind. A list that
// is there and has no entry for PUBLIC where the default has one is a restriction.
var pgGrants = sync.OnceValue(func() string {
	// entries lists, for one kind of object, who else than the owner has a right on it.
	entries := func(label, from, acl, owner, except string) string {
		return ` UNION SELECT coalesce(r.rolname, 'PUBLIC') || ` + label + ` AS n FROM ` + from + ` CROSS JOIN LATERAL aclexplode(` + acl + `) a LEFT JOIN pg_roles r ON r.oid = a.grantee WHERE a.grantee <> ` + owner + except
	}
	noPublic := func(acl, right string) string {
		return acl + ` IS NOT NULL AND NOT EXISTS (SELECT 1 FROM aclexplode(` + acl + `) a WHERE a.grantee = 0 AND a.privilege_type = '` + right + `')`
	}
	return `SELECT m.rolname || ' is a member of ' || r.rolname AS n FROM pg_auth_members a JOIN pg_roles r ON r.oid = a.roleid JOIN pg_roles m ON m.oid = a.member WHERE m.rolname !~ '^pg_' AND ` + pgNotReader("m") +
		entries(`' on ' || c.oid::regclass::text`, `pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace`, `c.relacl`, `c.relowner`, ` AND `+pgOwnSchemas) +
		entries(`' on column ' || c.oid::regclass::text || '.' || t.attname`, `pg_attribute t JOIN pg_class c ON c.oid = t.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace`, `t.attacl`, `c.relowner`, ` AND `+pgOwnSchemas) +
		entries(`' on ' || p.oid::regprocedure::text`, `pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace`, `p.proacl`, `p.proowner`, ` AND a.grantee <> 0 AND `+pgOwnSchemas) +
		entries(`' on schema ' || n.nspname`, `pg_namespace n`, `n.nspacl`, `n.nspowner`, ` AND `+pgOwnSchemas+` AND NOT (n.nspname = 'public' AND a.grantee = 0 AND a.privilege_type = 'USAGE')`) +
		entries(`' ' || a.privilege_type || ' on the database'`, `pg_database d`, `d.datacl`, `d.datdba`, ` AND d.datname = current_database() AND a.grantee <> 0`) +
		` UNION SELECT 'restriction: PUBLIC may not run ' || p.oid::regprocedure::text FROM ` + ownCode + ` AND ` + noPublic(`p.proacl`, "EXECUTE") +
		` UNION SELECT 'restriction: PUBLIC may not use schema public' FROM pg_namespace WHERE nspname = 'public' AND ` + noPublic(`nspacl`, "USAGE") +
		` UNION SELECT 'restriction: PUBLIC may not connect to the database' FROM pg_database WHERE datname = current_database() AND ` + noPublic(`datacl`, "CONNECT") +
		` UNION SELECT 'default privileges of ' || pg_get_userbyid(d.defaclrole) || coalesce(' in schema ' || n.nspname, '') FROM pg_default_acl d LEFT JOIN pg_namespace n ON n.oid = d.defaclnamespace`
})

// pgQueries each print one JSON object; together they are the answer. An argument of an exec is
// bounded, so it is not one query.
var pgQueries = sync.OnceValue(func() []string {
	grants := `SELECT json_build_object('grants', ` + pgList(pgGrants()) + `)`
	return []string{grants, `SELECT json_build_object(` +
		`'databases', ` + pgList(`SELECT datname AS n FROM pg_database WHERE NOT datistemplate AND datname NOT IN ('postgres', current_database())`) + `,` +
		`'roles', ` + pgList(`SELECT rolname AS n FROM pg_roles WHERE rolname !~ '^pg_' AND rolname <> current_user AND `+pgNotReader("pg_roles")) + `,` +
		`'settings', ` + pgList(`SELECT concat_ws(' ', 'database ' || d.datname, 'role ' || r.rolname) || ': ' || split_part(c, '=', 1) AS n FROM pg_db_role_setting s LEFT JOIN pg_database d ON d.oid = s.setdatabase LEFT JOIN pg_roles r ON r.oid = s.setrole, unnest(s.setconfig) c WHERE `+pgNotReader("r")+
		` UNION SELECT 'server: ' || name FROM pg_file_settings WHERE sourcefile LIKE '%postgresql.auto.conf'`) + `,` +
		`'definers', ` + pgList(`SELECT c.oid::regclass::text AS n FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('v', 'm') AND `+pgOwnSchemas+` AND pg_get_userbyid(c.relowner) <> current_user`) + `,` +
		// A dump is loaded by a superuser, so another role's code would run with all rights.
		`'blockers', ` + pgList(postgresOwners) + `,` +
		`'security_definers', ` + pgList(`SELECT p.oid::regprocedure::text AS n FROM `+ownCode+` AND p.prosecdef AND pg_get_userbyid(p.proowner) = current_user`) + `,` +
		`'max_connections', current_setting('max_connections')::int)`}
})

func (h *handlers) checkPostgres(ctx context.Context, container, ip string, vars map[string]string) (any, error) {
	user, db, pw := vars["POSTGRES_USER"], vars["POSTGRES_DB"], vars["POSTGRES_PASSWORD"]
	if !nameRe().MatchString(user) || !nameRe().MatchString(db) || pw == "" {
		return nil, opErr(agent.CodeInvalid, "POSTGRES_USER, POSTGRES_DB and POSTGRES_PASSWORD are needed")
	}
	argv := []string{"psql", "-XqtA", "-w", "-v", "ON_ERROR_STOP=1", "-h", ip, "-U", user, "-d", db}
	for _, q := range pgQueries() {
		argv = append(argv, "-c", q)
	}
	out, errText, code, err := h.run(ctx, container, argv,
		[]string{"PGPASSWORD=" + pw, "PGCONNECT_TIMEOUT=10", noTimeLimit})
	if err != nil {
		return nil, err
	}
	return answer(out, errText, code, "password authentication failed")
}

func myList(query string) string {
	return "(SELECT JSON_ARRAYAGG(n) FROM (" + query + " ORDER BY 1 LIMIT " + listLimit + ") q)"
}

// myQuery lists what a dump of db alone would leave behind. user and db have passed nameRe.
func myQuery(user, db string) string {
	system := "('mysql', 'information_schema', 'performance_schema', 'sys')"
	own := "'''" + user + "''@''%'''" // the grantee as information_schema writes it: 'user'@'%'
	other := "user NOT IN ('root', 'mysql.sys', 'mysql.session', 'mysql.infoschema', '" + user + "') AND NOT (user = '" + ReaderAccount + "' AND host = 'localhost')"
	definer := "'" + user + "@%'"
	return "SELECT JSON_OBJECT(" +
		"'databases', " + myList("SELECT schema_name AS n FROM information_schema.schemata WHERE schema_name NOT IN "+system+" AND schema_name <> '"+db+"'") + "," +
		"'roles', " + myList("SELECT CONCAT(user, '@', host) AS n FROM mysql.user WHERE "+other) + "," +
		"'grants', " + myList("SELECT CONCAT(grantee, ' ', privilege_type, ' on ', table_schema) AS n FROM information_schema.schema_privileges WHERE table_schema <> '"+db+"' AND grantee NOT LIKE '''mysql.%' AND grantee <> '''"+ReaderAccount+"''@''localhost'''"+
		" UNION SELECT CONCAT(grantee, ' ', privilege_type) FROM information_schema.user_privileges WHERE grantee = "+own+" AND privilege_type <> 'USAGE'") + "," +
		"'settings', " + myList("SELECT variable_name AS n FROM performance_schema.persisted_variables") + "," +
		"'definers', " + myList("SELECT CONCAT(table_schema, '.', table_name) AS n FROM information_schema.views WHERE table_schema NOT IN "+system+" AND definer <> "+definer+
		" UNION SELECT CONCAT(routine_schema, '.', routine_name) FROM information_schema.routines WHERE routine_schema NOT IN "+system+" AND definer <> "+definer+
		" UNION SELECT CONCAT(event_schema, '.', event_name) FROM information_schema.events WHERE definer <> "+definer+
		" UNION SELECT CONCAT(trigger_schema, '.', trigger_name) FROM information_schema.triggers WHERE trigger_schema NOT IN "+system+" AND definer <> "+definer) +
		")"
}

// removedCall matches a call of MD5(), SHA1() or SHA(), which MySQL 9.6 moved out of the
// server, and not of sha2() or of a stored function of a schema (`db`.`md5`).
const removedCall = "'(^|[^0-9a-z_$.`''\"])(md5|sha1?)[[:space:]]*[(]'"

// myRemoved lists db's objects that call them. MySQL does not allow them in a table's
// definition or a view any more, so those cannot be loaded; code loads and fails when it runs.
// db has passed nameRe.
func myRemoved(db string) string {
	uses := func(col string) string { return "REGEXP_LIKE(" + col + ", " + removedCall + ", 'i')" }
	from := func(what, name, table, schema, where string) string {
		return "SELECT CONCAT(" + what + ", ' ', " + name + ") AS n FROM information_schema." + table + " WHERE " + schema + " = '" + db + "' AND (" + where + ")"
	}
	return "SELECT JSON_OBJECT(" +
		"'no_load', " + myList(from("'column'", "table_name, '.', column_name", "columns", "table_schema",
		uses("generation_expression")+" OR extra LIKE '%DEFAULT_GENERATED%' AND "+uses("column_default"))+
		" UNION "+from("'check constraint'", "constraint_name", "check_constraints", "constraint_schema", uses("check_clause"))+
		" UNION "+from("'index'", "table_name, '.', index_name", "statistics", "table_schema", uses("expression"))+
		" UNION "+from("'view'", "table_name", "views", "table_schema", uses("view_definition"))) + "," +
		"'no_run', " + myList(from("LOWER(routine_type)", "routine_name", "routines", "routine_schema", uses("routine_definition"))+
		" UNION "+from("'trigger'", "trigger_name", "triggers", "trigger_schema", uses("action_statement"))+
		" UNION "+from("'event'", "event_name", "events", "event_schema", uses("event_definition"))) +
		")"
}

func (h *handlers) checkMySQL(ctx context.Context, container, ip string, vars map[string]string) (any, error) {
	user, db, pw, root := vars["MYSQL_USER"], vars["MYSQL_DATABASE"], vars["MYSQL_PASSWORD"], vars["MYSQL_ROOT_PASSWORD"]
	if !nameRe().MatchString(user) || !nameRe().MatchString(db) || pw == "" || root == "" {
		return nil, opErr(agent.CodeInvalid, "MYSQL_USER, MYSQL_DATABASE, MYSQL_PASSWORD and MYSQL_ROOT_PASSWORD are needed")
	}
	client := func(as, password, query string) (agentops.DBCheckResult, error) {
		out, errText, code, err := h.run(ctx, container, []string{"mysql", "--protocol=TCP", "--connect-timeout=10", "-h", ip, "-u", as, "-N", "-B", "-r", "-e", query},
			[]string{"MYSQL_PWD=" + password})
		if err != nil {
			return agentops.DBCheckResult{}, err
		}
		return answer(out, errText, code, "Access denied")
	}
	// The password apps use is the one in question; root reads the lists.
	if r, err := client(user, pw, "SELECT JSON_OBJECT()"); err != nil || !r.OK {
		return r, err
	}
	// A persisted max_execution_time must not end the check.
	// Two calls: an argument of an exec is bounded.
	const unlimited = "SET SESSION max_execution_time = 0; "
	r, err := client("root", root, unlimited+myQuery(user, db))
	if err != nil || !r.OK {
		return r, err
	}
	removed, err := client("root", root, unlimited+myRemoved(db))
	if err != nil || !removed.OK {
		return removed, err
	}
	r.NoLoad, r.NoRun = removed.NoLoad, removed.NoRun
	return r, nil
}

// checkRedis: redis-cli exits 0 when it is refused, so only PONG counts.
func (h *handlers) checkRedis(ctx context.Context, container, ip string, vars map[string]string) (any, error) {
	pw := vars["REDIS_PASSWORD"]
	if pw == "" {
		return nil, opErr(agent.CodeInvalid, "REDIS_PASSWORD is needed")
	}
	out, errText, _, err := h.run(ctx, container, []string{"redis-cli", "--no-auth-warning", "-h", ip, "PING"}, []string{"REDISCLI_AUTH=" + pw})
	if err != nil {
		return nil, err
	}
	all := out + errText
	switch {
	case strings.TrimSpace(out) == "PONG" && !strings.Contains(errText, "AUTH failed"):
		return agentops.DBCheckResult{OK: true}, nil
	case strings.Contains(all, "WRONGPASS") || strings.Contains(all, "NOAUTH") || strings.Contains(all, "AUTH failed"):
		return agentops.DBCheckResult{Detail: refused}, nil
	}
	return nil, opErr(agent.CodeConflict, notAnswering)
}
