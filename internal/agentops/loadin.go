package agentops

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// The ops of "Load data" (plan 0057): a person's dump into a database of this server. The
// commands are built here, from the engine and checked names; no argv comes from outside.
// What the dump holds and what the database says about it are a stranger's words: no error
// quotes them.

// The steps of database_load.
const (
	LoadInspect     = "inspect"      // is it empty, who can sign in, what is there
	LoadPrepare     = "prepare"      // an empty database to load into
	LoadCheck       = "check"        // count what arrived
	LoadExchange    = "exchange"     // Postgres: the loaded database takes the old one's name
	LoadDropOld     = "drop_old"     // Postgres: the old one goes
	LoadDiscard     = "discard"      // Postgres: the one beside goes, nothing else changed
	LoadEnd         = "end"          // end what is left of a load
	LoadState       = "state"        // Postgres: which of the three names exist
	LoadRestoreName = "restore_name" // Postgres: the old one gets its name back
	LoadSetPassword = "set_password" // the app's account gets the saved password again
	LoadEnsure      = "ensure"       // MySQL: the database is made again if it is not there
)

// LoadArgs are the args of database_load and database_load_in.
type LoadArgs struct {
	Container string   `json:"container"`
	Service   int64    `json:"service"`
	Engine    string   `json:"engine"` // postgres | mysql | redis | mongodb
	DB        string   `json:"db"`
	User      string   `json:"user"`
	Env       []string `json:"env"` // secret: the password the programs sign in with
	ID        string   `json:"id"`  // the load's
	Step      string   `json:"step,omitempty"`
	Kind      string   `json:"kind,omitempty"`   // postgres_custom | postgres_sql | mysql_sql | redis_rdb | mongodb_archive
	Source    string   `json:"source,omitempty"` // mongodb: the database of the archive
	Bytes     int64    `json:"bytes,omitempty"`  // redis: the file's size
	Password  string   `json:"password,omitempty"`
	// Charset is MySQL's "character_set collation" of the database, as inspect gave it.
	Charset string `json:"charset,omitempty"`
	// Earlier are the ids of loads of this database that are over: what they left under the
	// load's names is removed before the next one.
	Earlier []string `json:"earlier,omitempty"`
}

// String, GoString, Format and LogValue keep the passwords out of logs and errors.
func (a LoadArgs) String() string {
	return fmt.Sprintf("load{service %d, %s, %s}", a.Service, a.Engine, a.Step)
}
func (a LoadArgs) GoString() string           { return a.String() }
func (a LoadArgs) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, a.String()) }
func (a LoadArgs) LogValue() slog.Value       { return slog.StringValue(a.String()) }

// Account is one that can sign in (or a role), as the server has it.
type Account struct {
	Name   string `json:"a"`
	Rights string `json:"r,omitempty"`
	// Digest changes with anything about the account; Password only with its password. Both
	// are made inside the container: no hash leaves it.
	Digest   string `json:"d"`
	Password string `json:"p,omitempty"`
}

// LoadInfo is what database_load answers.
type LoadInfo struct {
	Empty     bool      `json:"empty"`
	Accounts  []Account `json:"accounts,omitempty"`
	Databases []string  `json:"databases,omitempty"`
	// Truncated: there are more accounts or databases than are listed.
	Truncated bool `json:"truncated,omitempty"`
	// Charset is MySQL's "character_set collation" of the database.
	Charset string `json:"charset,omitempty"`
	// Settings are the names set with ALTER DATABASE … SET, which a load does not carry over.
	Settings []string `json:"settings,omitempty"`
	// OwnRights: the database has access rights of its own (GRANT or REVOKE ON DATABASE),
	// which a load does not carry over.
	OwnRights bool `json:"own_rights,omitempty"`
	// Unconfined: the container has a folder of the server, or may gain privileges.
	Unconfined bool `json:"unconfined,omitempty"`
	// AppendOnly: Redis writes an append-only file now.
	AppendOnly bool `json:"append_only,omitempty"`
	// Expired is how many keys of a loaded file Redis left out as expired; ExpiredUnknown:
	// this version does not say.
	Expired        int64 `json:"expired,omitempty"`
	ExpiredUnknown bool  `json:"expired_unknown,omitempty"`
	// Blocked says why the database cannot be replaced.
	Blocked string `json:"blocked,omitempty"`
	Count   int64  `json:"count,omitempty"` // tables, collections or keys
	// Postgres: which names exist (state).
	Has    bool `json:"has,omitempty"`
	HasNew bool `json:"has_new,omitempty"`
	HasOld bool `json:"has_old,omitempty"`
}

// LoadResult is what database_load_in answers: how the loading program ended.
type LoadResult struct {
	Code int `json:"code"`
	// Line is the line of SQL text the program stopped at, 0 unknown.
	Line int `json:"line,omitempty"`
	// Table is a table the program's error named. The caller shows it only when it knows it.
	Table string `json:"table,omitempty"`
}

var (
	loadName  = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,62}$`) })
	loadID    = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{32}$`) })
	mongoFrom = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9_-]{1,63}$`) })
)

// The suffixes of the two databases beside; a Postgres name is 63 characters at most.
const (
	newSuffix = "_sdload"
	oldSuffix = "_sdold"
	// MaxLoadName is the longest name of a Postgres database that can be loaded.
	MaxLoadName = 63 - len(newSuffix)
)

// ownMark is the comment of a database that a load made. Nothing else is dropped, renamed or
// counted as a load's, whatever its name is.
func ownMark(id string) string { return "serverdock load " + id }

// tempName is the database beside before it has its mark: the load's random id is in it.
func tempName(id string) string { return "sdload_" + id }

func (a LoadArgs) check() error {
	if !dockerapi.ValidFullID(a.Container) || a.Service < 1 || !loadID().MatchString(a.ID) || len(a.Env) > 8 {
		return opErr(agent.CodeInvalid, "bad load request")
	}
	switch a.Engine {
	case "postgres", "mysql", "mongodb":
		if !loadName().MatchString(a.DB) || !loadName().MatchString(a.User) {
			return opErr(agent.CodeInvalid, "the database's name or its user has characters a load cannot use (only letters, digits, - and _)")
		}
		if a.Engine == "postgres" && len(a.DB) > MaxLoadName {
			return opErr(agent.CodeInvalid, "the database's name is too long for a load (%d characters at most)", MaxLoadName)
		}
	case "redis":
	default:
		return opErr(agent.CodeInvalid, "bad engine")
	}
	if len(a.Earlier) > 40 || slices.ContainsFunc(a.Earlier, func(id string) bool { return !loadID().MatchString(id) }) {
		return opErr(agent.CodeInvalid, "bad load request")
	}
	if a.Source != "" && !mongoFrom().MatchString(a.Source) {
		return opErr(agent.CodeInvalid, "bad source database")
	}
	return nil
}

// loadOwn checks the args and that the container is the service's.
func (h *handlers) loadOwn(ctx context.Context, a LoadArgs) (dockerapi.ContainerInfo, error) {
	if err := a.check(); err != nil {
		return dockerapi.ContainerInfo{}, err
	}
	return h.ownContainer(ctx, a.Container, a.Service)
}

// loadOut keeps the first max bytes and says whether more came.
type loadOut struct {
	b    []byte
	max  int
	over bool
}

func (c *loadOut) Write(p []byte) (int, error) {
	n := min(c.max-len(c.b), len(p))
	c.b = append(c.b, p[:n]...)
	c.over = c.over || n < len(p)
	return len(p), nil
}

const maxLoadList = 1 << 20

// run is one program in the container: as user, with in as its input when given.
func (h *handlers) run(ctx context.Context, a LoadArgs, user string, argv, env []string, in io.Reader) (code int, out *loadOut, stderr string, err error) {
	env = append(slices.Clone(env), a.Env...)
	// HOME: a client that writes a history must not write it into the data folder.
	env = append(env, "HOME=/tmp")
	id, err := h.Docker.ExecCreateUser(ctx, a.Container, user, argv, env, in != nil)
	if err != nil {
		return -1, nil, "", h.fail(ctx, "exec_create", err)
	}
	out = &loadOut{max: maxLoadList}
	var errs stderrTail
	if in == nil {
		if code, err = h.Docker.ExecStart(ctx, id, out, &errs); err != nil {
			return -1, nil, "", h.fail(ctx, "exec", err)
		}
		return code, out, errs.String(), nil
	}
	if err := h.Docker.ExecStdin(ctx, id, in, out, &errs); err != nil {
		return -1, out, errs.String(), err
	}
	if code, err = h.Docker.ExecExitCode(ctx, id); err != nil {
		return -1, nil, "", h.fail(ctx, "exec_inspect", err)
	}
	return code, out, errs.String(), nil
}

// ---- Postgres ----

// Every psql and pg_restore of a load is a superuser's, so no name in what it runs is looked
// up where a user of the database can write. The one session that reads the dump has
// dumpPath: its database was just made, empty, for this load, and what runs there is the
// dump's own text anyway; names without a schema go to public, as a person expects.
const (
	pgPath   = "-c search_path=pg_catalog"
	dumpPath = "-c search_path=public"
	// An error of that session quotes rows, and the database's log is read by members and AI
	// clients: it logs nothing of it. psql still says the line. A hostile dump can switch the
	// log on again.
	dumpQuiet = "-c log_min_messages=fatal -c log_min_error_statement=panic -c log_statement=none -c log_min_duration_statement=-1"
)

// psql runs a script of ServerDock's own, connected to database db.
func (h *handlers) psql(ctx context.Context, a LoadArgs, db, script string, vars ...string) (*loadOut, error) {
	argv := []string{"psql", "-X", "-q", "-At", "-v", "ON_ERROR_STOP=1", "-U", a.User, "-d", db}
	for _, v := range vars {
		argv = append(argv, "-v", v)
	}
	code, out, _, err := h.run(ctx, a, "postgres", argv, []string{"PGOPTIONS=-c statement_timeout=120000 -c client_min_messages=error " + pgPath, "PGAPPNAME=serverdock-load-" + a.ID}, strings.NewReader(script))
	if err != nil {
		return nil, loadRunErr(err)
	}
	if code != 0 {
		return out, opErr(agent.CodeDocker, "the database refused a step of the load (%s)", exitText(code))
	}
	return out, nil
}

func loadRunErr(err error) error {
	var oe *agent.OpError
	if errors.As(err, &oe) {
		return oe
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return opErr(agent.CodeCancelled, "stopped")
	}
	return opErr(agent.CodeDocker, "the program in the database's container could not be run")
}

// pgVars are the three names, for psql's :"db" and :'db'.
func pgVars(a LoadArgs) []string {
	// marks and temps are this load's and those of the loads that are over.
	var marks, temps []string
	for _, id := range append([]string{a.ID}, a.Earlier...) {
		marks, temps = append(marks, ownMark(id)), append(temps, tempName(id))
	}
	return []string{"db=" + a.DB, "new=" + a.DB + newSuffix, "old=" + a.DB + oldSuffix, "tmp=" + tempName(a.ID),
		"mark=" + ownMark(a.ID), "marks=" + strings.Join(marks, ","), "temps=" + strings.Join(temps, ",")}
}

const (
	// pgEmpty: nothing of a person's in any schema, and no large object.
	pgEmpty = `SELECT NOT (
 EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast') AND n.nspname !~ '^pg_temp' AND n.nspname !~ '^pg_toast_temp' AND c.relkind IN ('r', 'p', 'v', 'm', 'S', 'f', 'c'))
 OR EXISTS (SELECT 1 FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname NOT IN ('pg_catalog', 'information_schema'))
 OR EXISTS (SELECT 1 FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace WHERE n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast') AND n.nspname !~ '^pg_temp' AND n.nspname !~ '^pg_toast_temp')
 OR EXISTS (SELECT 1 FROM pg_largeobject_metadata));
`
	pgAccounts = `SELECT json_build_object('a', r.rolname,
 'r', concat_ws(', ', CASE WHEN r.rolsuper THEN 'superuser' END, CASE WHEN r.rolcanlogin THEN 'can sign in' END, CASE WHEN r.rolcreaterole THEN 'creates roles' END,
   CASE WHEN r.rolcreatedb THEN 'creates databases' END, CASE WHEN r.rolreplication THEN 'replication' END, CASE WHEN r.rolbypassrls THEN 'passes row security' END,
   (SELECT 'member of ' || string_agg(g.rolname, ' ' ORDER BY g.rolname) FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid WHERE m.member = r.oid)),
 'd', md5(concat_ws('|', r.rolpassword, r.rolsuper, r.rolinherit, r.rolcanlogin, r.rolcreaterole, r.rolcreatedb, r.rolreplication, r.rolbypassrls, r.rolvaliduntil,
   (SELECT string_agg(concat_ws(':', s.setdatabase = 0, s.setconfig::text), ';' ORDER BY s.setdatabase) FROM pg_db_role_setting s WHERE s.setrole = r.oid),
   (SELECT string_agg(g.rolname || m.admin_option::text, ',' ORDER BY g.rolname) FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid WHERE m.member = r.oid))),
 'p', md5(coalesce(r.rolpassword, '')))
FROM pg_authid r WHERE r.rolname !~ '^pg_' ORDER BY r.rolname LIMIT 2001;
SELECT json_build_object('db', datname) FROM pg_database ORDER BY datname LIMIT 2001;
`
	pgBlocked = `SELECT CASE
 WHEN EXISTS (SELECT 1 FROM pg_replication_slots WHERE database = :'db') THEN 'a replication slot'
 WHEN EXISTS (SELECT 1 FROM pg_subscription s JOIN pg_database d ON d.oid = s.subdbid WHERE d.datname = :'db') THEN 'a subscription'
 WHEN EXISTS (SELECT 1 FROM pg_prepared_xacts WHERE database = :'db') THEN 'a prepared transaction'
 ELSE '' END;
SELECT json_build_object('set', split_part(c, '=', 1)) FROM pg_db_role_setting s JOIN pg_database d ON d.oid = s.setdatabase, unnest(s.setconfig) c WHERE d.datname = :'db' AND s.setrole = 0 LIMIT 50;
SELECT json_build_object('rights', true) FROM pg_database WHERE datname = :'db' AND datacl IS NOT NULL;
`
	// pgTaken lists the databases under the load's two names that no load of this database
	// made.
	pgTaken = `SELECT 'taken ' || datname FROM pg_database WHERE datname IN (:'new', :'old') AND coalesce(shobj_description(oid, 'pg_database'), '') <> ALL (string_to_array(:'marks', ','));
`
	// pgPrepare makes the database beside with the owner, encoding and locale of the old
	// one. It is made under a name with the load's id, marked, and then renamed: a stop in
	// between leaves nothing under the load's names that has no mark. The CREATE and the
	// RENAME fail when a name is taken.
	pgPrepare = `SELECT format('DROP DATABASE %I WITH (FORCE)', datname) FROM pg_database WHERE datname IN (:'new', :'old') AND shobj_description(oid, 'pg_database') = ANY (string_to_array(:'marks', ',')) \gexec
SELECT format('DROP DATABASE %I WITH (FORCE)', datname) FROM pg_database WHERE datname = ANY (string_to_array(:'temps', ',')) \gexec
SELECT format('CREATE DATABASE %I TEMPLATE template0 OWNER %I ENCODING %L LC_COLLATE %L LC_CTYPE %L', :'tmp', pg_get_userbyid(d.datdba), pg_encoding_to_char(d.encoding), d.datcollate, d.datctype)
 || CASE to_jsonb(d)->>'datlocprovider'
    WHEN 'i' THEN format(' LOCALE_PROVIDER icu ICU_LOCALE %L', coalesce(to_jsonb(d)->>'datlocale', to_jsonb(d)->>'daticulocale'))
    WHEN 'b' THEN format(' LOCALE_PROVIDER builtin BUILTIN_LOCALE %L', to_jsonb(d)->>'datlocale')
    ELSE '' END
FROM pg_database d WHERE d.datname = :'db' \gexec
COMMENT ON DATABASE :"tmp" IS :'mark';
-- The apps run on while it is filled: only a superuser connects to it.
ALTER DATABASE :"tmp" CONNECTION LIMIT 0;
ALTER DATABASE :"tmp" RENAME TO :"new";
`
	// pgExchange renames both in one transaction: there is no moment with neither, and the
	// old one has the load's mark from the moment it has its new name.
	pgExchange = `ALTER DATABASE :"db" ALLOW_CONNECTIONS false;
SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE datname IN (:'db', :'new') AND pid <> pg_backend_pid();
BEGIN;
SET LOCAL lock_timeout = '10s';
SELECT format('ALTER DATABASE %I CONNECTION LIMIT %s', :'new', datconnlimit) FROM pg_database WHERE datname = :'db' \gexec
ALTER DATABASE :"db" RENAME TO :"old";
COMMENT ON DATABASE :"old" IS :'mark';
ALTER DATABASE :"new" RENAME TO :"db";
COMMIT;
COMMENT ON DATABASE :"db" IS NULL;
`
	pgDropOld = `SELECT format('DROP DATABASE %I WITH (FORCE)', datname) FROM pg_database WHERE datname = :'old' AND shobj_description(oid, 'pg_database') = :'mark' \gexec
`
	// pgDiscard drops the database beside; the old one takes connections again, in case an
	// exchange was stopped.
	pgDiscard = `SELECT format('DROP DATABASE %I WITH (FORCE)', datname) FROM pg_database WHERE datname = :'new' AND shobj_description(oid, 'pg_database') = :'mark' \gexec
SELECT format('DROP DATABASE %I WITH (FORCE)', datname) FROM pg_database WHERE datname = :'tmp' \gexec
SELECT format('ALTER DATABASE %I ALLOW_CONNECTIONS true', datname) FROM pg_database WHERE datname = :'db' \gexec
`
	pgState = `SELECT CASE datname WHEN :'db' THEN 'db' WHEN :'new' THEN 'new' ELSE 'old' END FROM pg_database WHERE datname = :'db' OR datname IN (:'new', :'old') AND shobj_description(oid, 'pg_database') = :'mark';
`
)

// takenNames is the sentence for a database under one of the load's names that no load made,
// "" for none.
func takenNames(out *loadOut) string {
	var names []string
	for _, l := range strings.Split(string(out.b), "\n") {
		if name, ok := strings.CutPrefix(l, "taken "); ok {
			names = append(names, agent.CleanText(name, 80))
		}
	}
	if len(names) == 0 {
		return ""
	}
	return "there is already a database called " + strings.Join(names, " and one called ") + " that no load made: rename or remove it first"
}

// noTaken refuses when a name of the load belongs to someone else.
func (h *handlers) noTaken(ctx context.Context, a LoadArgs) error {
	out, err := h.psql(ctx, a, "template1", pgTaken, pgVars(a)...)
	if err != nil {
		return err
	}
	if taken := takenNames(out); taken != "" {
		return opErr(agent.CodeConflict, "%s", taken)
	}
	return nil
}

// ---- MySQL ----

func (h *handlers) mysql(ctx context.Context, a LoadArgs, sql string, database string) (*loadOut, error) {
	argv := []string{"mysql", "-uroot", "--binary-mode", "-N", "-r", "-B"}
	if database != "" {
		argv = append(argv, database)
	}
	code, out, _, err := h.run(ctx, a, "mysql", argv, nil, strings.NewReader(sql))
	if err != nil {
		return nil, loadRunErr(err)
	}
	if code != 0 {
		return out, opErr(agent.CodeDocker, "the database refused a step of the load (%s)", exitText(code))
	}
	return out, nil
}

// The names are checked: none holds a quote, a backtick or a backslash.
func myEmpty(db string) string {
	return fmt.Sprintf("SELECT NOT (EXISTS (SELECT 1 FROM information_schema.TABLES WHERE TABLE_SCHEMA = '%[1]s') OR EXISTS (SELECT 1 FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA = '%[1]s') OR EXISTS (SELECT 1 FROM information_schema.EVENTS WHERE EVENT_SCHEMA = '%[1]s'));\n", db)
}

// SHA2 and not MD5, which MySQL 9.6 and newer have only with a component.
const myAccounts = `SET SESSION group_concat_max_len = 1048576;
SELECT JSON_OBJECT('a', CONCAT(u.User, '@', u.Host),
 'r', CONCAT_WS(', ', IF(u.Super_priv = 'Y', 'superuser', NULL), IF(u.Grant_priv = 'Y', 'grants rights', NULL), IF(u.account_locked = 'Y', 'locked', NULL)),
 'd', SHA2(CONCAT_WS('|', HEX(u.authentication_string), u.plugin, u.account_locked,
   (SELECT GROUP_CONCAT(PRIVILEGE_TYPE, IS_GRANTABLE ORDER BY PRIVILEGE_TYPE) FROM information_schema.USER_PRIVILEGES WHERE GRANTEE = CONCAT('''', u.User, '''@''', u.Host, '''')),
   (SELECT GROUP_CONCAT(SHA2(CONCAT_WS(',', Db, Select_priv, Insert_priv, Update_priv, Delete_priv, Create_priv, Drop_priv, Grant_priv, References_priv, Index_priv, Alter_priv, Create_tmp_table_priv, Lock_tables_priv, Create_view_priv, Show_view_priv, Create_routine_priv, Alter_routine_priv, Execute_priv, Event_priv, Trigger_priv), 256) ORDER BY Db) FROM mysql.db d WHERE d.User = u.User AND d.Host = u.Host),
   (SELECT GROUP_CONCAT(SHA2(CONCAT_WS(',', Db, Table_name, Table_priv, Column_priv), 256) ORDER BY Db, Table_name) FROM mysql.tables_priv t WHERE t.User = u.User AND t.Host = u.Host),
   (SELECT GROUP_CONCAT(SHA2(CONCAT_WS(',', Db, Routine_name, Proc_priv), 256) ORDER BY Db, Routine_name) FROM mysql.procs_priv p WHERE p.User = u.User AND p.Host = u.Host),
   (SELECT GROUP_CONCAT(PRIV, WITH_GRANT_OPTION ORDER BY PRIV) FROM mysql.global_grants g WHERE g.USER = u.User AND g.HOST = u.Host),
   (SELECT GROUP_CONCAT(FROM_USER, '@', FROM_HOST ORDER BY FROM_USER) FROM mysql.role_edges e WHERE e.TO_USER = u.User AND e.TO_HOST = u.Host)), 256),
 'p', SHA2(CONCAT(HEX(u.authentication_string), u.plugin), 256))
FROM mysql.user u ORDER BY u.User, u.Host LIMIT 2001;
SELECT JSON_OBJECT('db', SCHEMA_NAME) FROM information_schema.SCHEMATA ORDER BY SCHEMA_NAME LIMIT 2001;
`

var charsetName = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z0-9_]{1,64}$`) })

// myCharset is the end of a CREATE DATABASE for the character set as inspect gave it.
func myCharset(pair string) string {
	cs, co, ok := strings.Cut(pair, " ")
	if !ok || !charsetName().MatchString(cs) || !charsetName().MatchString(co) {
		return ""
	}
	return " CHARACTER SET " + cs + " COLLATE " + co
}

// ---- MongoDB ----

// mongoConfigScript runs a MongoDB tool ($0 and its arguments) with the password in a config
// file that only exists as a pipe (as the backups do).
const mongoConfigScript = `p=${MONGO_INITDB_ROOT_PASSWORD//\\/\\\\}; p=${p//\"/\\\"}
exec "$0" --config <(printf 'password: "%s"\n' "$p") "$@"`

const mongoAuth = `const c = connect("mongodb://127.0.0.1:27017/admin"); c.auth(process.env.SD_USER, process.env.MONGO_INITDB_ROOT_PASSWORD); `

const mongoAccounts = mongoAuth + `const h = (v) => require("crypto").createHash("sha256").update(EJSON.stringify(v)).digest("hex").slice(0, 32);
c.getSiblingDB("admin").system.users.find().limit(2001).forEach(u => print(JSON.stringify({a: u.user + "@" + u.db, r: (u.roles || []).map(r => r.role + " on " + (r.db || "")).join(", "), d: h([u.credentials, u.roles, u.customData, u.authenticationRestrictions]), p: h(u.credentials)})));
c.getSiblingDB("admin").system.roles.find().limit(2001).forEach(x => print(JSON.stringify({a: "role " + x.role + "@" + x.db, d: h([x.privileges, x.roles])})));
c.adminCommand({listDatabases: 1, nameOnly: true}).databases.forEach(d => print(JSON.stringify({db: d.name})));`

func (h *handlers) mongosh(ctx context.Context, a LoadArgs, script string) (*loadOut, error) {
	code, out, _, err := h.run(ctx, a, "mongodb", []string{"mongosh", "--quiet", "--nodb", "--eval", script}, nil, nil)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return out, opErr(agent.CodeDocker, "the database refused a step of the load (%s)", exitText(code))
	}
	return out, nil
}

// ---- database_load ----

// parseLists reads the JSON lines of the account and database lists.
func parseLists(out *loadOut, info *LoadInfo) error {
	info.Truncated = out.over
	lines := strings.Split(string(out.b), "\n")
	if out.over && len(lines) > 0 {
		lines = lines[:len(lines)-1]
	}
	for _, l := range lines {
		if !strings.HasPrefix(l, "{") {
			continue
		}
		var v struct {
			Account
			DB     *string `json:"db"`
			Set    *string `json:"set"`
			Rights bool    `json:"rights"`
		}
		if err := json.Unmarshal([]byte(l), &v); err != nil {
			return opErr(agent.CodeDocker, "the database's list of accounts could not be read")
		}
		switch {
		case v.DB != nil:
			info.Databases = append(info.Databases, agent.CleanText(*v.DB, 120))
		case v.Rights:
			info.OwnRights = true
		case v.Set != nil:
			info.Settings = append(info.Settings, agent.CleanText(*v.Set, 120))
		case v.Name != "":
			v.Account.Name, v.Account.Rights = agent.CleanText(v.Account.Name, 160), agent.CleanText(v.Account.Rights, 200)
			info.Accounts = append(info.Accounts, v.Account)
		}
	}
	if len(info.Accounts) > 2000 || len(info.Databases) > 2000 {
		info.Truncated = true
	}
	return nil
}

func lastLine(out *loadOut) string {
	s := strings.TrimSpace(string(out.b))
	return s[strings.LastIndexByte(s, '\n')+1:]
}

func (h *handlers) inspectLoad(ctx context.Context, a LoadArgs) (LoadInfo, error) {
	var info LoadInfo
	switch a.Engine {
	case "postgres":
		out, err := h.psql(ctx, a, a.DB, pgEmpty)
		if err != nil {
			return info, err
		}
		info.Empty = lastLine(out) == "t"
		if out, err = h.psql(ctx, a, "template1", pgAccounts+pgBlocked+pgTaken, pgVars(a)...); err != nil {
			return info, err
		}
		for _, l := range strings.Split(string(out.b), "\n") {
			if l == "a replication slot" || l == "a subscription" || l == "a prepared transaction" {
				info.Blocked = "the database has " + l + ", which stops it from being replaced"
			}
		}
		if taken := takenNames(out); taken != "" {
			info.Blocked = taken
		}
		return info, parseLists(out, &info)
	case "mysql":
		out, err := h.mysql(ctx, a, myEmpty(a.DB), "")
		if err != nil {
			return info, err
		}
		info.Empty = lastLine(out) == "1"
		if out, err = h.mysql(ctx, a, fmt.Sprintf("SELECT CONCAT(DEFAULT_CHARACTER_SET_NAME, ' ', DEFAULT_COLLATION_NAME) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = '%s';\n", a.DB), ""); err != nil {
			return info, err
		}
		info.Charset = lastLine(out)
		if out, err = h.mysql(ctx, a, myAccounts, ""); err != nil {
			return info, err
		}
		return info, parseLists(out, &info)
	case "mongodb":
		out, err := h.mongosh(ctx, a, mongoAuth+`print(c.getSiblingDB(process.env.SD_DB).getCollectionNames().length)`)
		if err != nil {
			return info, err
		}
		info.Empty = lastLine(out) == "0"
		if out, err = h.mongosh(ctx, a, mongoAccounts); err != nil {
			return info, err
		}
		return info, parseLists(out, &info)
	}
	out, err := h.redis(ctx, a, "INFO", "keyspace")
	if err != nil {
		return info, err
	}
	info.Empty = !strings.Contains(string(out.b), "keys=")
	// An append-only file that was switched on by hand is off again after the load's restart,
	// as after every restart: it is noted, to be said.
	if out, err = h.redis(ctx, a, "CONFIG", "GET", "appendonly"); err != nil {
		return info, err
	}
	info.AppendOnly = lastLine(out) == "yes"
	return info, nil
}

func (h *handlers) redis(ctx context.Context, a LoadArgs, args ...string) (*loadOut, error) {
	code, out, _, err := h.run(ctx, a, "redis", append([]string{"redis-cli", "--no-auth-warning"}, args...), nil, nil)
	if err != nil {
		return nil, err
	}
	// redis-cli exits 0 also for a refusal, which it prints.
	if code != 0 || strings.HasPrefix(string(out.b), "NOAUTH") || strings.HasPrefix(string(out.b), "ERR") || strings.HasPrefix(string(out.b), "LOADING") {
		return out, opErr(agent.CodeDocker, "Redis did not answer (%s)", exitText(code))
	}
	return out, nil
}

func (h *handlers) databaseLoad(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	ctx = context.WithValue(ctx, quietDocker{}, true)
	var a LoadArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	info, err := h.loadOwn(ctx, a)
	if err != nil {
		return nil, err
	}
	if a.Step == LoadInspect {
		res, err := h.inspectLoad(ctx, a)
		if err != nil {
			return res, err
		}
		for _, m := range info.Mounts {
			res.Unconfined = res.Unconfined || m.Source != ""
		}
		if info.State.Running {
			code, out, _, err := h.run(ctx, a, "", []string{"cat", "/proc/1/status"}, nil, nil)
			res.Unconfined = res.Unconfined || err == nil && code == 0 && !strings.Contains(string(out.b), "NoNewPrivs:\t1")
		}
		return res, nil
	}
	var res LoadInfo
	switch a.Step + " " + a.Engine {
	case LoadPrepare + " postgres":
		if err := h.noTaken(ctx, a); err != nil {
			return nil, err
		}
		if _, err := h.psql(ctx, a, "template1", pgPrepare, pgVars(a)...); err != nil {
			return nil, err
		}
	case LoadPrepare + " mysql":
		if _, err := h.mysql(ctx, a, fmt.Sprintf("DROP DATABASE IF EXISTS `%[1]s`; CREATE DATABASE `%[1]s`%[2]s;\n", a.DB, myCharset(a.Charset)), ""); err != nil {
			return nil, err
		}
	case LoadEnsure + " mysql":
		// A stop between the DROP and the CREATE leaves none, which a restore cannot make.
		if _, err := h.mysql(ctx, a, fmt.Sprintf("CREATE DATABASE IF NOT EXISTS `%s`%s;\n", a.DB, myCharset(a.Charset)), ""); err != nil {
			return nil, err
		}
	case LoadPrepare + " mongodb":
		if _, err := h.mongosh(ctx, a, mongoAuth+`c.getSiblingDB(process.env.SD_DB).dropDatabase()`); err != nil {
			return nil, err
		}
	case LoadCheck + " postgres", LoadCheck + " mysql", LoadCheck + " mongodb", LoadCheck + " redis":
		return h.countLoad(ctx, a)
	case LoadExchange + " postgres":
		return res, h.exchange(ctx, a)
	case LoadDropOld + " postgres":
		if _, err := h.psql(ctx, a, "template1", pgDropOld, pgVars(a)...); err != nil {
			return nil, err
		}
	case LoadDiscard + " postgres":
		if _, err := h.psql(ctx, a, "template1", pgDiscard, pgVars(a)...); err != nil {
			return nil, err
		}
	case LoadState + " postgres":
		out, err := h.psql(ctx, a, "template1", pgState, pgVars(a)...)
		if err != nil {
			return nil, err
		}
		have := strings.Fields(string(out.b))
		res.Has, res.HasNew, res.HasOld = slices.Contains(have, "db"), slices.Contains(have, "new"), slices.Contains(have, "old")
	case LoadRestoreName + " postgres":
		if err := h.noTaken(ctx, a); err != nil {
			return nil, err
		}
		if _, err := h.psql(ctx, a, "template1", `ALTER DATABASE :"old" RENAME TO :"db";
ALTER DATABASE :"db" ALLOW_CONNECTIONS true;
COMMENT ON DATABASE :"db" IS NULL;
`, pgVars(a)...); err != nil {
			return nil, err
		}
	case LoadEnd + " postgres":
		if err := h.endPostgres(ctx, a); err != nil {
			return nil, err
		}
	case LoadEnd + " mysql", LoadEnd + " mongodb":
		// The program may still run in the container: only a new start of it is sure.
		if err := h.portsMayStart(ctx, info); err != nil {
			return nil, err
		}
		if err := h.Docker.ContainerRestart(ctx, a.Container, 30); err != nil {
			return nil, h.fail(ctx, "container_restart", err)
		}
		if err := h.waitAnswers(ctx, a); err != nil {
			return nil, err
		}
	case LoadPrepare + " redis":
		// Redis is stopped and started by the load: refused here, nothing was touched yet.
		if err := h.portsMayStart(ctx, info); err != nil {
			return nil, err
		}
	case LoadDiscard + " redis":
		// Redis was empty before a load that failed: an RDB file with no key in the new
		// file's place, and it starts empty again.
		if err := h.portsMayStart(ctx, info); err != nil {
			return nil, err
		}
		if err := h.Docker.Stop(ctx, a.Container, 30); err != nil {
			return nil, h.fail(ctx, "container_stop", err)
		}
		file := dockerapi.ArchiveFile{Name: "dump.rdb", Size: int64(len(emptyRDB)), Mode: 0o600, UID: 999, GID: 1000}
		if err := h.Docker.PutFile(ctx, a.Container, "/data", file, strings.NewReader(emptyRDB)); err != nil {
			return nil, h.fail(ctx, "container_file", err)
		}
		if err := h.Docker.ContainerStart(ctx, a.Container); err != nil {
			return nil, h.fail(ctx, "container_start", err)
		}
	case LoadEnd + " redis":
		// Stopped or not, as found: a half file must not be read by a start of ours.
	case LoadSetPassword + " postgres":
		sql := "ALTER ROLE \"" + a.User + "\" PASSWORD '" + strings.ReplaceAll(a.Password, "'", "''") + "';\n"
		if _, err := h.psql(ctx, a, "template1", "SET standard_conforming_strings = on;\nSET log_statement = 'none';\nSET log_min_error_statement = 'panic';\nSET log_min_duration_statement = -1;\nSET log_min_duration_sample = -1;\nSET log_transaction_sample_rate = 0;\n"+sql); err != nil {
			return nil, err
		}
	case LoadSetPassword + " mysql":
		q := strings.ReplaceAll(strings.ReplaceAll(a.Password, `\`, `\\`), "'", `\'`)
		if _, err := h.mysql(ctx, a, fmt.Sprintf("ALTER USER '%s'@'%%' IDENTIFIED BY '%s';\n", a.User, q), ""); err != nil {
			return nil, err
		}
	case LoadSetPassword + " mongodb":
		cur := a
		cur.Env = append(slices.Clone(a.Env), "SD_PASSWORD="+a.Password)
		if _, err := h.mongosh(ctx, cur, mongoAuth+`c.getSiblingDB("admin").updateUser(process.env.SD_USER, {pwd: process.env.SD_PASSWORD})`); err != nil {
			return nil, err
		}
	default:
		return nil, opErr(agent.CodeInvalid, "bad step")
	}
	return res, nil
}

// waitAnswers waits until a database that was started again takes a sign-in.
func (h *handlers) waitAnswers(ctx context.Context, a LoadArgs) error {
	var err error
	for range 60 {
		if a.Engine == "mysql" {
			_, err = h.mysql(ctx, a, "SELECT 1;\n", "")
		} else {
			_, err = h.mongosh(ctx, a, mongoAuth+"1")
		}
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return opErr(agent.CodeCancelled, "stopped")
		case <-time.After(time.Second):
		}
	}
	return err
}

// endPostgres ends the sessions of a load and waits until they are gone.
func (h *handlers) endPostgres(ctx context.Context, a LoadArgs) error {
	name := "app=serverdock-load-" + a.ID
	for range 60 {
		out, err := h.psql(ctx, a, "template1", `SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE application_name = :'app' AND pid <> pg_backend_pid();`+"\n", name)
		if err != nil {
			return err
		}
		if lastLine(out) == "0" {
			return nil
		}
		select {
		case <-ctx.Done():
			return opErr(agent.CodeCancelled, "stopped")
		case <-time.After(time.Second):
		}
	}
	return opErr(agent.CodeTimeout, "the program of the load did not end")
}

func (h *handlers) exchange(ctx context.Context, a LoadArgs) error {
	// A name that the dump or a person took since the load began is said by name.
	err := h.noTaken(ctx, a)
	if err != nil {
		return err
	}
	for try := 0; try < 3; try++ {
		if _, err = h.psql(ctx, a, "template1", pgExchange, pgVars(a)...); err == nil {
			return nil
		}
		// Open the old one again before anything else.
		if _, oerr := h.psql(context.WithoutCancel(ctx), a, "template1", `SELECT format('ALTER DATABASE %I ALLOW_CONNECTIONS true', datname) FROM pg_database WHERE datname = :'db' \gexec`+"\n", pgVars(a)...); oerr != nil {
			h.Log.Warn("a database could not be opened again after an exchange failed", "service", a.Service)
		}
		if ctx.Err() != nil {
			break
		}
		time.Sleep(time.Second)
	}
	return opErr(agent.CodeConflict, "the loaded database could not take the old one's place (it stayed in use)")
}

func (h *handlers) countLoad(ctx context.Context, a LoadArgs) (LoadInfo, error) {
	var res LoadInfo
	var out *loadOut
	var err error
	switch a.Engine {
	case "postgres":
		out, err = h.psql(ctx, a, a.DB+newSuffix, "SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r', 'p', 'm') AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast');\n")
	case "mysql":
		out, err = h.mysql(ctx, a, fmt.Sprintf("SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = '%s';\n", a.DB), "")
	case "mongodb":
		out, err = h.mongosh(ctx, a, mongoAuth+`print(c.getSiblingDB(process.env.SD_DB).getCollectionNames().length)`)
	default:
		// A Redis that just started may still be reading the file.
		for range 600 {
			if _, err = h.redis(ctx, a, "DBSIZE"); err == nil {
				break
			}
			select {
			case <-ctx.Done():
				return res, opErr(agent.CodeCancelled, "stopped")
			case <-time.After(time.Second):
			}
		}
	}
	if err != nil {
		return res, err
	}
	if a.Engine == "redis" {
		return h.countRedis(ctx, a)
	}
	if res.Count, err = strconv.ParseInt(lastLine(out), 10, 64); err != nil {
		return res, opErr(agent.CodeDocker, "what was loaded could not be counted")
	}
	return res, nil
}

// emptyRDB is an RDB file with no key and no checksum, which every Redis reads.
const emptyRDB = "REDIS0009\xff\x00\x00\x00\x00\x00\x00\x00\x00"

// countRedis asks Redis, which has read the file, what it got from it.
func (h *handlers) countRedis(ctx context.Context, a LoadArgs) (LoadInfo, error) {
	var res LoadInfo
	// Started with an append-only file, Redis ignores dump.rdb and gives no error.
	out, err := h.redis(ctx, a, "CONFIG", "GET", "appendonly")
	if err != nil {
		return res, err
	}
	if lastLine(out) != "no" {
		return res, opErr(agent.CodeConflict, "Redis started with its append-only file on, so it did not read the file")
	}
	if out, err = h.redis(ctx, a, "INFO", "persistence"); err != nil {
		return res, err
	}
	// From 7.0 it says how many keys of the file it loaded, over every numbered database,
	// and how many had expired.
	if loaded := loadedKeys().FindSubmatch(out.b); loaded != nil {
		res.Count, _ = strconv.ParseInt(string(loaded[1]), 10, 64)
		if expired := expiredKeys().FindSubmatch(out.b); expired != nil {
			res.Expired, _ = strconv.ParseInt(string(expired[1]), 10, 64)
		}
		return res, nil
	}
	res.ExpiredUnknown = true
	if out, err = h.redis(ctx, a, "INFO", "keyspace"); err != nil {
		return res, err
	}
	for _, m := range keyspaceLine().FindAllSubmatch(out.b, -1) {
		n, _ := strconv.ParseInt(string(m[1]), 10, 64)
		res.Count += n
	}
	return res, nil
}

// ---- database_load_in ----

var (
	keyspaceLine = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`(?m)^db\d{1,4}:keys=(\d{1,18})[,\r]`) })
	loadedKeys   = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`(?m)^rdb_last_load_keys_loaded:(\d{1,18})`) })
	expiredKeys  = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`(?m)^rdb_last_load_keys_expired:(\d{1,18})`) })
	psqlLine     = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`(?m)^psql:<stdin>:(\d{1,12}): ERROR`) })
	mysqlLine    = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?m)^ERROR \d+ \([0-9A-Za-z]{5}\) at line (\d{1,12})`)
	})
	errTable = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?:relation|Table|table) ["'](?:[A-Za-z0-9_]+\.)?([A-Za-z_][A-Za-z0-9_]{0,62})["']`)
	})
)

// loadCommand is the program that reads the dump, its user in the container, and the lines
// put before the dump. No program runs as root: what a dump can make one do, it does as the
// database's own user. restrict is a key for psql's restricted mode, "" without one.
func loadCommand(a LoadArgs, restrict string) (user string, argv []string, before string, err error) {
	if engine, _, _ := strings.Cut(a.Kind, "_"); engine != a.Engine {
		return "", nil, "", opErr(agent.CodeInvalid, "bad format")
	}
	switch a.Kind {
	case "postgres_custom":
		return "postgres", []string{"pg_restore", "-U", a.User, "-d", a.DB + newSuffix, "--no-owner", "--no-privileges", "--exit-on-error", "--single-transaction"}, "", nil
	case "postgres_sql":
		// Restricted, psql takes no command of its own from the dump: no shell, no other
		// database, wherever on a line it stands.
		return "postgres", []string{"psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "--single-transaction", "-U", a.User, "-d", a.DB + newSuffix, "-f", "-"}, "\\restrict " + restrict + "\n", nil
	case "mysql_sql":
		// --binary-mode: the client takes none of its own commands but \C and DELIMITER.
		return "mysql", []string{"mysql", "-uroot", "--binary-mode", a.DB}, "", nil
	case "mongodb_archive":
		// Without --nsInclude the other databases of the archive are written, and its users
		// made.
		if !mongoFrom().MatchString(a.Source) || a.Source == "admin" || a.Source == "config" || a.Source == "local" {
			return "", nil, "", opErr(agent.CodeInvalid, "bad source database")
		}
		return "mongodb", []string{"bash", "-c", mongoConfigScript, "mongorestore", "--username", a.User, "--authenticationDatabase", "admin",
			"--stopOnError", "--archive", "--nsInclude=" + a.Source + ".*", "--nsFrom=" + a.Source + ".*", "--nsTo=" + a.DB + ".*"}, "", nil
	}
	return "", nil, "", opErr(agent.CodeInvalid, "bad format")
}

func (h *handlers) databaseLoadIn(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
	ctx = context.WithValue(ctx, quietDocker{}, true)
	var a LoadArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	info, err := h.loadOwn(ctx, a)
	if err != nil {
		return nil, err
	}
	in, done, release, err := out.Input(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	fr := NewFrameReader(in)
	var res LoadResult
	full, err := h.watchDisk(ctx, func(ctx context.Context) error {
		if a.Engine == "redis" {
			return h.loadRedis(ctx, a, info, fr)
		}
		restrict := ""
		if a.Kind == "postgres_sql" {
			ok, err := h.restricts(ctx, a)
			if err != nil {
				return err
			}
			if !ok {
				return opErr(agent.CodeInvalid, "this database's psql cannot be restricted to SQL (it is older than August 2025): make the dump with -Fc, or upgrade the database")
			}
			if restrict, err = randomKey(); err != nil {
				return err
			}
		}
		user, argv, before, err := loadCommand(a, restrict)
		if err != nil {
			return err
		}
		var env []string
		src, dropped := loadInput(a, fr, before)
		env = append(env, "PGAPPNAME=serverdock-load-"+a.ID)
		if a.Engine == "postgres" {
			env = append(env, "PGOPTIONS=-c statement_timeout=0 "+dumpPath+" "+dumpQuiet)
		}
		code, _, stderr, err := h.run(ctx, a, user, argv, env, src)
		if err != nil {
			return h.loadInError(ctx, err)
		}
		res.Code = code
		added := strings.Count(before, "\n") - dropped()
		for _, re := range []*regexp.Regexp{psqlLine(), mysqlLine()} {
			if m := re.FindStringSubmatch(stderr); m != nil {
				if n, err := strconv.Atoi(m[1]); err == nil && n > added {
					res.Line = n - added
				}
			}
		}
		if m := errTable().FindStringSubmatch(stderr); m != nil && code != 0 {
			res.Table = m[1]
		}
		// The sender's last word: a program that stopped early, or that did not need the
		// rest, does not make the data complete.
		if _, err := io.Copy(io.Discard, fr); err != nil {
			return h.loadInError(ctx, err)
		}
		done()
		return nil
	})
	if full {
		h.Log.Warn("a load was stopped for lack of disk space", "service", a.Service)
		// The watcher's words are those of a restore.
		var oe *agent.OpError
		if errors.As(err, &oe) {
			err = opErr(oe.Code, "%s", strings.ReplaceAll(oe.Msg, "the restore was stopped", "the load was stopped"))
		}
	}
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (h *handlers) loadInError(ctx context.Context, err error) error {
	var oe *agent.OpError
	switch {
	case errors.As(err, &oe):
		return oe
	case errors.Is(err, ErrFrameAborted), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, ErrFrameTooLarge):
		return opErr(agent.CodeCancelled, "the sender gave up before the data was complete")
	}
	return loadRunErr(err)
}

// loadInput is what the loading program reads: before, then the dump. dropped is how many
// lines of the dump were left out in front of the rest, known once it was read.
func loadInput(a LoadArgs, dump io.Reader, before string) (src io.Reader, dropped func() int) {
	dropped = func() int { return 0 }
	if a.Kind == "mysql_sql" {
		f := WithoutGTIDPurged(dump).(*gtidFilter)
		dump, dropped = f, func() int { return f.dropped }
	}
	if before != "" {
		dump = io.MultiReader(strings.NewReader(before), dump)
	}
	return dump, dropped
}

// restricts reports whether this psql knows \restrict, with which it takes no command of its
// own from the dump.
func (h *handlers) restricts(ctx context.Context, a LoadArgs) (bool, error) {
	code, _, _, err := h.run(ctx, a, "postgres", []string{"psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-U", a.User, "-d", "template1"}, []string{"PGOPTIONS=" + pgPath},
		strings.NewReader("\\restrict serverdockprobe\n\\unrestrict serverdockprobe\n"))
	if err != nil {
		return false, loadRunErr(err)
	}
	return code == 0, nil
}

func randomKey() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// loadRedis puts the RDB file where Redis reads it at its start: stopped first, so that its
// own save on shutdown does not write over it. A failed copy leaves it stopped.
func (h *handlers) loadRedis(ctx context.Context, a LoadArgs, info dockerapi.ContainerInfo, in io.Reader) error {
	if a.Bytes < 9 {
		return opErr(agent.CodeInvalid, "bad size")
	}
	if err := h.portsMayStart(ctx, info); err != nil {
		return err
	}
	if err := h.Docker.Stop(ctx, a.Container, 30); err != nil {
		return h.fail(ctx, "container_stop", err)
	}
	file := dockerapi.ArchiveFile{Name: "dump.rdb", Size: a.Bytes, Mode: 0o600, UID: 999, GID: 1000}
	err := h.Docker.PutFile(ctx, a.Container, "/data", file, in)
	if err == nil {
		var n int64
		if n, err = io.Copy(io.Discard, in); err == nil && n > 0 {
			err = opErr(agent.CodeInvalid, "the file is longer than it was said to be")
		}
	}
	if err != nil {
		return h.loadInError(ctx, err)
	}
	if err := h.Docker.ContainerStart(ctx, a.Container); err != nil {
		return h.fail(ctx, "container_start", err)
	}
	return nil
}
