// Package databases is one-click Postgres, MySQL and Redis (plan 0008 D8). A
// database is an ordinary ServerDock service made from a pinned template: generated
// credentials stored as secret variables, one named volume, stop-first, no public
// port, no-new-privileges. It is created through the existing service actions as the
// same actor, so the deploy engine, checks and audit rows are the M3a/M3b ones.
// Nothing here runs at package load.
package databases

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Engines.
const (
	Postgres   = "postgres"
	MySQL      = "mysql"
	Redis      = "redis"
	MongoDB    = "mongodb"
	ClickHouse = "clickhouse"
)

// Template is how one engine runs. Images are pinned to an exact version; a new
// version is a ServerDock release, not a silent pull.
type Template struct {
	Engine   string
	Image    string
	Port     int    // the port other services connect to (on the project network)
	DataDir  string // the volume's target
	Command  []string
	UserVar  string // the variable that holds the user ("" for redis)
	PassVar  string // the variable that holds the password other services use
	DBVar    string // the variable that names the database ("" for redis)
	RootVar  string // mysql: the root password (used by dumps and restores)
	Scheme   string // for the connection string
	FixedUsr string // the user the template creates
}

var templates = map[string]Template{
	Postgres: {Engine: Postgres, Image: "postgres:17.6-alpine", Port: 5432, DataDir: "/var/lib/postgresql/data",
		UserVar: "POSTGRES_USER", PassVar: "POSTGRES_PASSWORD", DBVar: "POSTGRES_DB", Scheme: "postgres", FixedUsr: "app"},
	MySQL: {Engine: MySQL, Image: "mysql:8.4.6", Port: 3306, DataDir: "/var/lib/mysql",
		UserVar: "MYSQL_USER", PassVar: "MYSQL_PASSWORD", DBVar: "MYSQL_DATABASE", RootVar: "MYSQL_ROOT_PASSWORD", Scheme: "mysql", FixedUsr: "app"},
	Redis: {Engine: Redis, Image: "redis:7.4.5-alpine", Port: 6379, DataDir: "/data", PassVar: "REDIS_PASSWORD", Scheme: "redis",
		Command: deploy.RedisCommand},
	// --auth is in the command because the image adds it only when both variables are set.
	// The user is made in the admin database.
	MongoDB: {Engine: MongoDB, Image: "mongo:8.0.40", Port: 27017, DataDir: "/data/db",
		UserVar: "MONGO_INITDB_ROOT_USERNAME", PassVar: "MONGO_INITDB_ROOT_PASSWORD", Scheme: "mongodb", FixedUsr: "app",
		Command: []string{"mongod", "--auth", "--wiredTigerCacheSizeGB", "0.25"}},
	// No CLICKHOUSE_DB: with it the image starts a temporary server with the password on a
	// command line. The database is made once the server answers (localops).
	ClickHouse: {Engine: ClickHouse, Image: "clickhouse/clickhouse-server:26.8.73-alpine", Port: 9000, DataDir: "/var/lib/clickhouse",
		UserVar: "CLICKHOUSE_USER", PassVar: "CLICKHOUSE_PASSWORD", Scheme: "clickhouse", FixedUsr: "app"},
}

// Engines are the engines that have a template.
func Engines() []string { return slices.Sorted(maps.Keys(templates)) }

// TemplateFor returns an engine's template.
func TemplateFor(engine string) (Template, bool) { t, ok := templates[engine]; return t, ok }

var dbNameRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z][a-z0-9_]{0,30}$`) })

// CreateIn is the input of databases.create.
type CreateIn struct {
	Project string `json:"project"`
	Name    string `json:"name" doc:"the service name, which is also the host name other services of the project connect to"`
	Engine  string `json:"engine" doc:"postgres, mysql, redis, mongodb or clickhouse"`
	DBName  string `json:"db_name,omitempty" doc:"postgres, mysql and mongodb: the database to create (default: app); a lowercase letter, then lowercase letters, digits and _ (31 at most)"`
	Version string `json:"version,omitempty" doc:"empty for the version databases.list offers; 7.0 for mongodb where MongoDB 8 does not start"`
	Deploy  bool   `json:"deploy,omitempty" doc:"queue the first deploy right away"`
}

// Validate implements actions.Validator.
func (in CreateIn) Validate() error {
	if err := policy.ValidateName(in.Project); err != nil {
		return fmt.Errorf("project: %w", err)
	}
	if err := policy.ValidateName(in.Name); err != nil {
		return fmt.Errorf("name: %w", err)
	}
	if _, ok := templates[in.Engine]; !ok {
		return errors.New("engine must be postgres, mysql, redis, mongodb or clickhouse")
	}
	if in.Version != "" && (in.Engine != MongoDB || in.Version != mongo7Version) {
		return errors.New("version: only 7.0 of mongodb can be chosen")
	}
	if in.Engine == ClickHouse && in.DBName != "" && in.DBName != "app" {
		return errors.New("db_name: a clickhouse database is named app")
	}
	if in.DBName != "" {
		if in.Engine == Redis {
			return errors.New("db_name: redis has no named databases")
		}
		// MongoDB's own: users and the server's records live there.
		if in.Engine == MongoDB && (in.DBName == "admin" || in.DBName == "config" || in.DBName == "local") {
			return errors.New("db_name: admin, config and local are MongoDB's own")
		}
		if in.Engine == MySQL && agentops.MySQLSystemDatabase(in.DBName) {
			return errors.New("db_name: mysql, sys, information_schema and performance_schema are MySQL's own")
		}
		if !dbNameRe().MatchString(in.DBName) {
			return errors.New("db_name: a lowercase letter, then lowercase letters, digits and _ (31 at most)")
		}
	}
	return nil
}

// Out is one database.
type Out struct {
	Problem    string `json:"problem,omitempty" doc:"why this database cannot start on this server, such as MongoDB 8 on a kernel it does not run on"`
	Service    string `json:"service" doc:"<project>/<service>"`
	Engine     string `json:"engine"`
	Image      string `json:"image"`
	Host       string `json:"host" doc:"the name other services of the same project connect to"`
	Port       int    `json:"port"`
	DBName     string `json:"db_name,omitempty"`
	User       string `json:"user,omitempty"`
	PasswordIn string `json:"password_variable" doc:"the secret variable of the database service that holds the password (reveal it with services.env_reveal)"`
	URL        string `json:"url" doc:"the connection string with the password left as <password>"`
	Schedule   string `json:"schedule,omitempty" doc:"the backup schedule (5-field cron), empty when none"`
	Timezone   string `json:"timezone"`
	Keep       int    `json:"keep" doc:"how many scheduled and manual backups are kept; the backups of API tokens are counted by themselves, the same number"`
	CreatedAt  string `json:"created_at"`
	// OnAnotherServer is set for a database of an enrolled server.
	OnAnotherServer bool `json:"on_another_server,omitempty"`
	// LastBackupAt is the newest verified backup's finish time; left out when the database has never been backed up.
	LastBackupAt string `json:"last_backup_at,omitempty" doc:"when the newest verified backup finished (RFC 3339); left out when there is none"`
	// Version and what can be done about it (plan 0042, D).
	Version   string `json:"version,omitempty" doc:"the major version of the data; left out when it is not known"`
	UpgradeTo string `json:"upgrade_to,omitempty" doc:"the version databases.upgrade would move it to; left out when there is none"`
	UndoTo    string `json:"undo_to,omitempty" doc:"the version databases.upgrade_undo would go to, on the volume kept from then; left out when there is no way back"`
	UndoSince string `json:"undo_since,omitempty" doc:"when the version last changed: what was written since is not in the volume of undo_to"`
	// UndoNotes is what to read before databases.upgrade_undo; its answer's note says the same.
	UndoNotes []string `json:"undo_notes,omitempty" doc:"with undo_to: what to read before databases.upgrade_undo"`
	// Upgrade is there only while one is queued or running: upgrade_to and undo_to are not then.
	Upgrade   *RunningUpgrade `json:"upgrade,omitempty"`
	TryFailed *FailedTry      `json:"try_failed,omitempty" doc:"the newest try of upgrade_to, when it did not pass"`
}

// RunningUpgrade is the upgrade or undo of a database that is queued or running.
type RunningUpgrade struct {
	Kind    string `json:"kind" doc:"upgrade or undo"`
	State   string `json:"state" doc:"waiting or running"`
	Version string `json:"version" doc:"the version it goes to"`
	Deploy  int    `json:"deploy" doc:"the number of its deploy"`
}

// FailedTry is the newest try of the next version, when it did not pass.
type FailedTry struct {
	Version    string `json:"version"`
	State      string `json:"state" doc:"failed or not_run"`
	Detail     string `json:"detail,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
}

// ListOut is the output of databases.list.
type ListOut struct {
	Databases []Out `json:"databases"`
	// Engines are the offers that depend on this server (plan 0042).
	Engines []EngineOffer `json:"engines" doc:"MongoDB and ClickHouse as this server can have them, with the reason where it cannot"`
}

// CreateOut is the output of databases.create.
type CreateOut struct {
	Database Out      `json:"database"`
	Job      int64    `json:"job,omitempty" doc:"the first deploy's job (with deploy: true)"`
	Notice   string   `json:"notice"`
	Warnings []string `json:"warnings,omitempty" doc:"what to know about this server, such as its memory"`
}

// Deps is what the actions need.
type Deps struct {
	DB       *store.Store
	Registry *actions.Registry // databases.create calls the service actions through it
	Now      func() time.Time
	Host     func() Host // nil: ThisHost
	// Open signs in to a running database with a wrong password (databases.register); nil or
	// an error: that could not be checked.
	Open func(ctx context.Context, service int64) (bool, error)
}

// Register registers databases.create and databases.list.
func Register(r *actions.Registry, d Deps) {
	if d.DB == nil || d.Registry == nil {
		panic("databases: Register needs the database and the registry")
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Host == nil {
		d.Host = ThisHost
	}
	actions.Register(r, actions.Def[CreateIn, CreateOut]{
		Name: "databases.create", Summary: "Create a Postgres, MySQL, Redis, MongoDB or ClickHouse database as a service of a project: a pinned image, generated credentials stored as secret variables, one named volume, stop-first, no public port. Other services of the project reach it by its name. Needs a signed-in session; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in CreateIn) string { return in.Project + "/" + in.Name },
		Execute: func(ctx context.Context, c actions.Call, in CreateIn) (CreateOut, error) { return d.create(ctx, c, in) },
	})
	actions.Register(r, actions.Def[actions.None, ListOut]{
		Name: "databases.list", Summary: "The databases created with databases.create: engine, connection details (never a password) and backup schedule.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (ListOut, error) { return d.list(ctx) },
	})
}

// password returns 24 random bytes, base64url: 32 characters with no character that
// needs quoting in a URL or a shell.
func password() (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func (d Deps) call(ctx context.Context, c actions.Call, name string, in any) (actions.Result, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return actions.Result{}, err
	}
	return d.Registry.Invoke(ctx, c.Actor, name, raw, actions.Options{RequestID: c.RequestID})
}

// offered refuses an engine this project or server cannot have, and gives the warnings
// that go with one it can.
func (d Deps) offered(ctx context.Context, project, engine, version string) ([]string, error) {
	var server sql.NullString
	if err := d.DB.R.QueryRowContext(ctx, `SELECT server_name FROM projects WHERE name = ?`, project).Scan(&server); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if server.Valid {
		return nil, &actions.UserError{Kind: actions.ErrConflict, Msg: "databases can only be created on this server: backups do not work on another server yet"}
	}
	host := d.Host()
	refused, warnings := host.offer(engine, version)
	if refused == "" {
		sum, warning, err := d.sumCheck(ctx, host, engine)
		if err != nil {
			return nil, err
		}
		if refused = sum; warning != "" {
			warnings = append(warnings, warning)
		}
	}
	if refused != "" {
		return nil, &actions.UserError{Kind: actions.ErrConflict, Msg: refused}
	}
	return warnings, nil
}

// made is one database to make: what databases.create and a move have in common.
type made struct {
	project, name, engine, image, dataDir, dbName, user string
	env                                                 []map[string]any
}

// halfMade says that the service exists and a later step of it failed.
func halfMade(ref, step string, err error) error {
	return &actions.UserError{Kind: actions.ErrConflict, Msg: fmt.Sprintf("the service %s was created, but %s failed: %v. Finish it on the service page or delete it", ref, step, userText(err))}
}

// make creates the service of a database through the service actions, and records it.
func (d Deps) make(ctx context.Context, c actions.Call, m made) error {
	t := templates[m.engine]
	ref := m.project + "/" + m.name
	if _, err := d.call(ctx, c, "services.create", map[string]any{"project": m.project, "name": m.name, "image_ref": m.image,
		"strategy": "stop_first", "stop_grace_s": 30, "env": m.env,
		// A slow first start must not be removed in the middle: it leaves a half-made directory.
		"health": map[string]any{"timeout_s": 600}}); err != nil {
		return err
	}
	// From here on the service exists; a later failure says so.
	fail := func(step string, err error) error { return halfMade(ref, step, err) }
	if len(t.Command) > 0 {
		if _, err := d.call(ctx, c, "services.set_command", map[string]any{"service": ref, "command": t.Command}); err != nil {
			return fail("setting its command", err)
		}
	}
	if _, err := d.call(ctx, c, "services.set_volumes", map[string]any{"service": ref, "volumes": []any{map[string]any{"kind": "volume", "name": "data", "target": m.dataDir}}}); err != nil {
		return fail("attaching its volume", err)
	}
	resources := map[string]any{"service": ref, "no_new_privileges": true}
	if mb := MemoryLimitMB(m.engine); mb > 0 {
		resources["memory_mb"] = mb
	}
	if _, err := d.call(ctx, c, "services.set_resources", resources); err != nil {
		return fail("setting no-new-privileges and the memory limit", err)
	}
	if files := deploy.DatabaseSettingsFiles(m.engine); files != nil {
		if _, err := d.call(ctx, c, "services.files_set", map[string]any{"service": ref, "base_version": 0, "files": files}); err != nil {
			return fail("writing its settings", err)
		}
	}
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var id int64
		if err := tx.QueryRowContext(ctx, `SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, m.project, m.name).Scan(&id); err != nil {
			return err
		}
		version, known := ImageVersion(m.engine, m.image)
		_, err := tx.ExecContext(ctx, `INSERT INTO databases(service_id, engine, db_name, db_user, engine_version, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			id, m.engine, m.dbName, m.user, sql.NullString{String: version, Valid: known}, d.Now().UTC().Format(timeLayout))
		return err
	})
	if err != nil {
		return fail("recording it as a database", err)
	}
	return nil
}

func (d Deps) create(ctx context.Context, c actions.Call, in CreateIn) (CreateOut, error) {
	t := templates[in.Engine]
	if in.Version == mongo7Version {
		t.Image = mongo7.Image
	}
	// Before anything is made or pulled.
	warnings, err := d.offered(ctx, in.Project, in.Engine, in.Version)
	if err != nil {
		return CreateOut{}, err
	}
	dbName := in.DBName
	if dbName == "" && in.Engine != Redis {
		dbName = "app"
	}
	var env []map[string]any
	pw, err := password()
	if err != nil {
		return CreateOut{}, err
	}
	env = append(env, map[string]any{"name": t.PassVar, "value": pw, "secret": true})
	if t.UserVar != "" {
		env = append(env, map[string]any{"name": t.UserVar, "value": t.FixedUsr, "secret": false})
	}
	if t.DBVar != "" {
		env = append(env, map[string]any{"name": t.DBVar, "value": dbName, "secret": false})
	}
	if t.RootVar != "" {
		root, err := password()
		if err != nil {
			return CreateOut{}, err
		}
		env = append(env, map[string]any{"name": t.RootVar, "value": root, "secret": true})
	}
	ref := in.Project + "/" + in.Name
	if err := d.make(ctx, c, made{project: in.Project, name: in.Name, engine: in.Engine, image: t.Image, dataDir: t.DataDir, dbName: dbName, user: t.FixedUsr, env: env}); err != nil {
		return CreateOut{}, err
	}
	fail := func(step string, err error) (CreateOut, error) { return CreateOut{}, halfMade(ref, step, err) }
	out := CreateOut{Notice: "Created. Deploy it to start the database.", Warnings: warnings}
	if in.Deploy {
		res, err := d.call(ctx, c, "services.deploy", map[string]any{"service": ref})
		if err != nil {
			return fail("queuing its first deploy", err)
		}
		if dep, ok := res.Out.(deploy.DeployOut); ok {
			out.Job = dep.Job
		}
		out.Notice = "Created, and the first deploy is queued."
	}
	dbs, err := d.list(ctx)
	if err != nil {
		return CreateOut{}, err
	}
	for _, x := range dbs.Databases {
		if x.Service == ref {
			out.Database = x
		}
	}
	return out, nil
}

func userText(err error) string {
	var ue *actions.UserError
	if errors.As(err, &ue) {
		return ue.Msg
	}
	var de *actions.DeniedError
	if errors.As(err, &de) {
		return "refused: " + de.Reason
	}
	return "an internal error"
}

const timeLayout = "2006-01-02T15:04:05.000Z"

func (d Deps) list(ctx context.Context) (ListOut, error) {
	last, err := d.lastBackups(ctx)
	if err != nil {
		return ListOut{}, err
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT x.service_id, p.name, s.name, s.image_ref, x.engine, x.db_name, x.db_user, COALESCE(x.schedule_cron, ''), x.schedule_tz, x.keep, x.created_at,
		COALESCE(x.engine_version, ''), p.server_name IS NULL,
		COALESCE((SELECT v.from_version || ' ' || v.created_at FROM volume_switches v WHERE v.id = (SELECT max(w.id) FROM volume_switches w
				WHERE w.service_id = x.service_id AND w.reason IN ('upgrade', 'undo') AND w.from_version IS NOT NULL)
			AND v.to_version = x.engine_version AND EXISTS (SELECT 1 FROM spare_volumes k WHERE k.service_id = x.service_id AND k.volume = v.volume
				AND k.part = v.from_part AND k.state IN ('ready', 'kept') AND COALESCE(k.error, '') NOT IN ('`+store.VolumeBeingRemoved+`', '`+store.VolumeWasFilling+`'))), ''),
		COALESCE((SELECT json_object('kind', json_extract(d.snapshot_json, '$.switch.reason'), 'state', iif(j.state = 'queued', 'waiting', 'running'),
				'version', json_extract(d.snapshot_json, '$.switch.to_version'), 'deploy', d.number)
			FROM deploys d JOIN jobs j ON j.id = d.job_id WHERE d.service_id = x.service_id AND j.kind = 'data_deploy' AND j.state IN ('queued', 'running')
				AND json_extract(d.snapshot_json, '$.switch.reason') IN ('upgrade', 'undo') AND json_extract(d.snapshot_json, '$.switch.to_version') IS NOT NULL
			ORDER BY d.number DESC LIMIT 1), ''),
		COALESCE((SELECT json_object('version', t.engine_version, 'state', t.state, 'detail', t.detail, 'finished_at', t.finished_at)
			FROM restore_tests t WHERE t.id = (SELECT max(u.id) FROM restore_tests u WHERE u.service_id = x.service_id AND u.engine_version IS NOT NULL)), '')
		FROM databases x JOIN services s ON s.id = x.service_id JOIN projects p ON p.id = s.project_id ORDER BY p.name, s.name`)
	if err != nil {
		return ListOut{}, err
	}
	defer rows.Close()
	host := d.Host()
	out := ListOut{Databases: []Out{}, Engines: d.engines()}
	for rows.Next() {
		var project, name string
		var id int64
		var o Out
		var local bool
		var undo, running, tried string
		if err := rows.Scan(&id, &project, &name, &o.Image, &o.Engine, &o.DBName, &o.User, &o.Schedule, &o.Timezone, &o.Keep, &o.CreatedAt, &o.Version, &local, &undo, &running, &tried); err != nil {
			return ListOut{}, err
		}
		o.OnAnotherServer = !local
		if local {
			if _, to, err := UpgradeOf(o.Engine, o.Version); err == nil {
				o.UpgradeTo = to.Version
				var t FailedTry
				if json.Unmarshal([]byte(tried), &t) == nil && t.Version == to.Version && (t.State == "failed" || t.State == "not_run") {
					o.TryFailed = &t
				}
			}
			if o.UndoTo, o.UndoSince, _ = strings.Cut(undo, " "); o.UndoTo != "" {
				pooler, err := deploy.PoolerNotes(ctx, d.DB.R, id)
				if err != nil {
					return ListOut{}, err
				}
				o.UndoNotes = append(deploy.SwitchNotes(o.Engine, o.UndoSince, o.Version, o.UndoTo), pooler...)
			}
			// While one goes on, neither is offered.
			if running != "" {
				o.Upgrade = &RunningUpgrade{}
				if err := json.Unmarshal([]byte(running), o.Upgrade); err != nil {
					return ListOut{}, err
				}
				o.UpgradeTo, o.UndoTo, o.UndoSince, o.UndoNotes, o.TryFailed = "", "", "", nil, nil
			}
		}
		o.LastBackupAt = last[id]
		t := templates[o.Engine]
		// The image names the version: MongoDB 7.0 starts on every kernel.
		if v, _ := ImageVersion(MongoDB, o.Image); o.Engine == MongoDB && v != mongo7Version && checks.MongoDBKernel(host.Kernel) == checks.MongoKernelBroken {
			o.Problem = checks.MongoDBKernelText(host.Kernel)
		}
		o.Service, o.Host, o.Port, o.PasswordIn = project+"/"+name, name, t.Port, t.PassVar
		switch o.Engine {
		case Redis:
			o.URL = fmt.Sprintf("redis://:<password>@%s:%d", name, t.Port)
		case MongoDB:
			// The user is one of the admin database.
			o.URL = fmt.Sprintf("mongodb://%s:<password>@%s:%d/%s?authSource=admin", o.User, name, t.Port, o.DBName)
		default:
			o.URL = fmt.Sprintf("%s://%s:<password>@%s:%d/%s", t.Scheme, o.User, name, t.Port, o.DBName)
		}
		out.Databases = append(out.Databases, o)
	}
	return out, rows.Err()
}

// lastBackupsSQL is one grouped query on the backups_service index (plan 0017 D4): the
// newest finished verified backup of each database. Failed, running and deleted ones do not count.
const lastBackupsSQL = `SELECT service_id, MAX(finished_at) FROM backups
	WHERE service_id IS NOT NULL AND state = 'verified' AND finished_at IS NOT NULL GROUP BY service_id`

func (d Deps) lastBackups(ctx context.Context) (map[int64]string, error) {
	rows, err := d.DB.R.QueryContext(ctx, lastBackupsSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var at string
		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}
		out[id] = at
	}
	return out, rows.Err()
}

// Info is what the backup code needs to know about one database.
type Info struct {
	ServiceID int64
	Ref       string // <project>/<service>
	Engine    string
	DBName    string
	User      string
	Cron, TZ  string
	Keep      int
	// RestoreTestDays is the interval of the restore tests (0: off).
	RestoreTestDays int
}

// Lookup reads one database by service id (sql.ErrNoRows when it is not one).
func Lookup(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, service int64) (Info, error) {
	var i Info
	var project, name string
	err := q.QueryRowContext(ctx, `SELECT x.service_id, p.name, s.name, x.engine, x.db_name, x.db_user, COALESCE(x.schedule_cron, ''), x.schedule_tz, x.keep, x.restore_test_days
		FROM databases x JOIN services s ON s.id = x.service_id JOIN projects p ON p.id = s.project_id WHERE x.service_id = ?`, service).
		Scan(&i.ServiceID, &project, &name, &i.Engine, &i.DBName, &i.User, &i.Cron, &i.TZ, &i.Keep, &i.RestoreTestDays)
	i.Ref = project + "/" + name
	return i, err
}

// LookupRef reads one database by "<project>/<service>".
func LookupRef(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, ref string) (Info, error) {
	var id int64
	project, name, ok := cut(ref)
	if !ok {
		return Info{}, actions.InvalidInput("service must look like <project>/<service>")
	}
	err := q.QueryRowContext(ctx, `SELECT x.service_id FROM databases x JOIN services s ON s.id = x.service_id JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Info{}, actions.NotFound("%s is not a database created with databases.create", ref)
	}
	if err != nil {
		return Info{}, err
	}
	return Lookup(ctx, q, id)
}

func cut(ref string) (string, string, bool) {
	for i := 0; i < len(ref); i++ {
		if ref[i] == '/' {
			return ref[:i], ref[i+1:], ref[i+1:] != "" && i > 0
		}
	}
	return "", "", false
}
