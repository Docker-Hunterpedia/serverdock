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
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &r); err != nil {
		return agentops.DBCheckResult{}, opErr(agent.CodeConflict, "the database's answer could not be read")
	}
	r.OK = true
	return r, nil
}

func pgList(query string) string {
	return "(SELECT json_agg(n) FROM (" + query + " ORDER BY 1 LIMIT " + listLimit + ") q)"
}

const pgOwnSchemas = `n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'`

var pgQuery = sync.OnceValue(func() string {
	return `SELECT json_build_object(` +
		`'databases', ` + pgList(`SELECT datname AS n FROM pg_database WHERE NOT datistemplate AND datname NOT IN ('postgres', current_database())`) + `,` +
		`'roles', ` + pgList(`SELECT rolname AS n FROM pg_roles WHERE rolname !~ '^pg_' AND rolname <> current_user`) + `,` +
		`'grants', ` + pgList(`SELECT m.rolname || ' is a member of ' || r.rolname AS n FROM pg_auth_members a JOIN pg_roles r ON r.oid = a.roleid JOIN pg_roles m ON m.oid = a.member WHERE m.rolname !~ '^pg_'`+
		` UNION SELECT coalesce(r.rolname, 'PUBLIC') || ' on ' || c.oid::regclass::text FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace CROSS JOIN LATERAL aclexplode(c.relacl) a LEFT JOIN pg_roles r ON r.oid = a.grantee WHERE `+pgOwnSchemas+` AND a.grantee <> c.relowner`) + `,` +
		`'settings', ` + pgList(`SELECT concat_ws(' ', 'database ' || d.datname, 'role ' || r.rolname) || ': ' || split_part(c, '=', 1) AS n FROM pg_db_role_setting s LEFT JOIN pg_database d ON d.oid = s.setdatabase LEFT JOIN pg_roles r ON r.oid = s.setrole, unnest(s.setconfig) c`+
		` UNION SELECT 'server: ' || name FROM pg_file_settings WHERE sourcefile LIKE '%postgresql.auto.conf'`) + `,` +
		`'definers', ` + pgList(`SELECT c.oid::regclass::text AS n FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('v', 'm') AND `+pgOwnSchemas+` AND pg_get_userbyid(c.relowner) <> current_user`+
		` UNION SELECT p.oid::regprocedure::text FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE `+pgOwnSchemas+` AND pg_get_userbyid(p.proowner) <> current_user`) + `,` +
		`'max_connections', current_setting('max_connections')::int)`
})

func (h *handlers) checkPostgres(ctx context.Context, container, ip string, vars map[string]string) (any, error) {
	user, db, pw := vars["POSTGRES_USER"], vars["POSTGRES_DB"], vars["POSTGRES_PASSWORD"]
	if !nameRe().MatchString(user) || !nameRe().MatchString(db) || pw == "" {
		return nil, opErr(agent.CodeInvalid, "POSTGRES_USER, POSTGRES_DB and POSTGRES_PASSWORD are needed")
	}
	out, errText, code, err := h.run(ctx, container, []string{"psql", "-XqtA", "-w", "-v", "ON_ERROR_STOP=1", "-h", ip, "-U", user, "-d", db, "-c", pgQuery()},
		[]string{"PGPASSWORD=" + pw, "PGCONNECT_TIMEOUT=10"})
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
	other := "user NOT IN ('root', 'mysql.sys', 'mysql.session', 'mysql.infoschema', '" + user + "')"
	definer := "'" + user + "@%'"
	return "SELECT JSON_OBJECT(" +
		"'databases', " + myList("SELECT schema_name AS n FROM information_schema.schemata WHERE schema_name NOT IN "+system+" AND schema_name <> '"+db+"'") + "," +
		"'roles', " + myList("SELECT CONCAT(user, '@', host) AS n FROM mysql.user WHERE "+other) + "," +
		"'grants', " + myList("SELECT CONCAT(grantee, ' ', privilege_type, ' on ', table_schema) AS n FROM information_schema.schema_privileges WHERE table_schema <> '"+db+"' AND grantee NOT LIKE '''mysql.%'"+
		" UNION SELECT CONCAT(grantee, ' ', privilege_type) FROM information_schema.user_privileges WHERE grantee = "+own+" AND privilege_type <> 'USAGE'") + "," +
		"'settings', " + myList("SELECT variable_name AS n FROM performance_schema.persisted_variables") + "," +
		"'definers', " + myList("SELECT CONCAT(table_schema, '.', table_name) AS n FROM information_schema.views WHERE table_schema NOT IN "+system+" AND definer <> "+definer+
		" UNION SELECT CONCAT(routine_schema, '.', routine_name) FROM information_schema.routines WHERE routine_schema NOT IN "+system+" AND definer <> "+definer+
		" UNION SELECT CONCAT(event_schema, '.', event_name) FROM information_schema.events WHERE definer <> "+definer) +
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
	return client("root", root, myQuery(user, db))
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
