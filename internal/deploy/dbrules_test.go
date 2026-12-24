package deploy

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

const (
	mongoPW    = "MONGO_INITDB_ROOT_PASSWORD"
	noPassword = "would have no password"
	oldMongo   = "8.0.37 or later"
)

var (
	withPW    = envDocVar{Name: mongoPW, Value: "a-password-of-some-length", Secret: true}
	withoutPW = envDocVar{Name: "OTHER", Value: "x"}
)

// dbCfgRig is a cfgRig whose service is a MongoDB database with a password, live once.
func dbCfgRig(t *testing.T) *cfgRig {
	t.Helper()
	c := newCfgRig(t)
	mustExec(t, c.st, `UPDATE services SET image_ref = 'mongo:8.0.40', container_port = NULL, health_kind = 'running', strategy = 'stop_first' WHERE id = ?`, c.svc)
	mustExec(t, c.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'mongodb', 'app', 'app', 'x')`, c.svc)
	c.pointAt(c.envVersion(1, withPW))
	return c
}

func (c *cfgRig) snapMongo(image string, env int64) Snapshot {
	return snapWith(func(s *Snapshot) {
		s.ImageRef, s.ContainerPort, s.Strategy = image, 0, "stop_first"
		s.Health = SnapHealth{Kind: "running", TimeoutS: 60, Passes: 1}
		s.EnvVersion, s.EnvVersionID = 1, env
	})
}

func refused(t *testing.T, way string, err error, words string) {
	t.Helper()
	if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), words) {
		t.Errorf("%s: %v, want a refusal that says %q", way, err, words)
	}
}

// Every way a database's variables or image change or are deployed. REST, the CLI and MCP all
// end in these actions.
func TestDatabaseRulesHoldOnEveryWay(t *testing.T) {
	c := dbCfgRig(t)
	call := func(name string, in any) error {
		_, err := c.invoke(adminActor(), name, in)
		return err
	}
	ref := m{"service": "p/web"}

	refused(t, "env_set", call("services.env_set", m{"service": "p/web", "base_version": 1, "vars": []m{{"name": "OTHER", "value": "x"}}}), noPassword)
	refused(t, "env_set empty", call("services.env_set", m{"service": "p/web", "base_version": 1, "vars": []m{{"name": mongoPW, "value": "", "secret": false}}}), noPassword)
	refused(t, "update", call("services.update", m{"service": "p/web", "image_ref": "mongo:8.0.36"}), oldMongo)
	refused(t, "set_source", call("services.set_source", m{"service": "p/web", "image_ref": "mongo:8.0.20"}), oldMongo)
	refused(t, "deploy with a tag", call("services.deploy", m{"service": "p/web", "image_ref": "mongo:8.0.36"}), oldMongo)

	// A version of the variables without the password, however it got there.
	bad := c.envVersion(2, withoutPW)
	c.pointAt(bad)
	refused(t, "deploy", call("services.deploy", ref), noPassword)
	c.fixture(1, c.snapMongo("mongo:8.0.40", c.envVersion(3, withPW)), true)
	refused(t, "redeploy", call("services.redeploy", ref), noPassword)
	refused(t, "projects.clone", call("projects.clone", m{"from": "p", "to": "p2", "secrets": "copy"}), noPassword)
	if n := c.rows(`SELECT count(*) FROM projects WHERE name = 'p2'`); n != 0 {
		t.Error("a refused clone left a project")
	}
	c.pointAt(c.envVersion(4, withPW))

	c.fixture(2, c.snapMongo("mongo:8.0.40", bad), false)
	refused(t, "rollback to old variables", call("services.rollback", m{"service": "p/web", "to": 2}), noPassword)
	c.fixture(3, c.snapMongo("mongo:8.0.36", c.envVersion(5, withPW)), false)
	refused(t, "rollback to an old image", call("services.rollback", m{"service": "p/web", "to": 3}), oldMongo)

	// Promote: a database is never promoted onto, so another image does not get in this way.
	other := c.service("src")
	d := addDeployWithSnap(t, c.st, other, 1, "succeeded", "10.250.8.2", func() string {
		raw, _ := c.snapMongo("mongo:8.0.36", 0).Marshal()
		return string(raw)
	}())
	mustExec(t, c.st, `UPDATE deploys SET image_id = ?, committed_at = 'x', finished_at = 'x' WHERE id = ?`, testImageID, d)
	mustExec(t, c.st, `UPDATE services SET active_deploy_id = ?, image_ref = 'mongo:8.0.36' WHERE id = ?`, d, other)
	refused(t, "promote", call("services.promote", m{"from": "p/src", "to": "p/web", "ack_other_image": true}), "a database is not promoted")

	var image string
	c.st.R.QueryRow(`SELECT image_ref FROM services WHERE id = ?`, c.svc).Scan(&image)
	if image != "mongo:8.0.40" {
		t.Error("a refused change was saved:", image)
	}
	// And with a password and a new enough image the ways are open.
	if err := call("services.deploy", ref); err != nil {
		t.Error("deploy:", err)
	}
}

// A deploy that was queued without going through the service actions is judged when it runs.
func TestDatabaseRulesAtTheRun(t *testing.T) {
	c := dbCfgRig(t)
	rn := &run{r: c.runner, jobCtx: context.Background(), svc: svcInfo{id: c.svc}, snap: c.snapMongo("mongo:8.0.40", c.envVersion(2, withoutPW))}
	if f := rn.checkData(context.Background(), RunImage{}); f == nil || f.code != CodePolicy || !strings.Contains(f.msg, noPassword) {
		t.Fatalf("%+v", f)
	}
	rn.snap = c.snapMongo("mongo:8.0.36", c.envVersion(3, withPW))
	if f := rn.checkData(context.Background(), RunImage{}); f == nil || !strings.Contains(f.msg, oldMongo) {
		t.Fatalf("%+v", f)
	}
	rn.snap = c.snapMongo("mongo:8.0.40", c.envVersion(4, withPW))
	if f := rn.checkData(context.Background(), RunImage{}); f != nil {
		t.Fatalf("%+v", f)
	}
}

// Databases made before the limit have it without a write or a deploy, and it is shown.
func TestDatabaseHealthLimit(t *testing.T) {
	c := dbCfgRig(t)
	c.service("app")
	get := func(ref string) int {
		out, err := c.invoke(adminActor(), "services.get", m{"service": ref})
		if err != nil {
			t.Fatal(err)
		}
		return out.(ServiceOut).Health.TimeoutS
	}
	if got := get("p/web"); got != 600 {
		t.Error("a database shows", got)
	}
	if got := get("p/app"); got != 60 {
		t.Error("an app shows", got)
	}
	// A redeploy of a version made with the old limit does not repeat it, and its job has
	// the time for it.
	c.fixture(1, c.snapMongo("mongo:8.0.40", c.envVersion(2, withPW)), true)
	out, err := c.invoke(adminActor(), "services.redeploy", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	var raw string
	var job int
	c.st.R.QueryRow(`SELECT d.snapshot_json, j.timeout_s FROM deploys d JOIN jobs j ON j.id = d.job_id ORDER BY d.id DESC LIMIT 1`).Scan(&raw, &job)
	if !strings.Contains(raw, `"timeout_s":600`) || job < 1800 {
		t.Errorf("%+v: job %d s, %s", out, job, raw)
	}
}

// A database passes its health gate only once it answers, and is asked no more after that;
// an app is not asked at all.
func TestDatabaseHealthGate(t *testing.T) {
	g := newRRig(t)
	g.start(false)
	db := g.service("db")
	mustExec(t, g.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'mongodb', 'app', 'app', 'x')`, db)
	box := testBox(t, 7)
	g.runner.cfg.Box = box
	c := &cfgRig{rrig: g, box: box}
	running := func(s *Snapshot) { s.Health = SnapHealth{Kind: "running", TimeoutS: 30, Passes: 3} }

	_, job := g.deploy(g.svc, running)
	if st := g.wait(job); st != jobs.StateSucceeded || len(g.ops.dbAsked) != 0 {
		t.Fatal("an app deploy:", st, g.ops.dbAsked)
	}
	c.svc = db
	env := c.envVersion(1, withPW)
	g.ops.dbNotReady = 4
	id, job := g.deploy(db, running, func(s *Snapshot) {
		s.V, s.EnvVersion, s.EnvVersionID, s.Strategy = SnapshotVersion, 1, env, "stop_first"
	})
	if st := g.wait(job); st != jobs.StateSucceeded {
		t.Fatal(st, g.row(id).reason)
	}
	if a := g.ops.dbAsked; len(a) != 5 || a[0].Engine != "mongodb" || a[0].Service != db || a[0].Check() != nil {
		t.Fatal("asked", len(a), a)
	}

	// A password the database will not take fails the gate at once, not at its limit.
	g.ops.dbRefused = true
	id, job = g.deploy(db, running, func(s *Snapshot) {
		s.V, s.EnvVersion, s.EnvVersionID, s.Strategy = SnapshotVersion, 1, env, "stop_first"
		s.Health.TimeoutS = 600
	})
	if st := g.wait(job); st != jobs.StateFailed || !strings.Contains(g.row(id).reason, "does not accept the password") {
		t.Fatal(st, g.row(id).reason)
	}
}

// What each image reads: only what a managed database needs may be set.
func TestDatabaseVariables(t *testing.T) {
	const pw = "a-password-of-some-length"
	full := map[string]map[string]string{
		"postgres":   {"POSTGRES_PASSWORD": pw, "POSTGRES_USER": "app", "POSTGRES_DB": "app"},
		"mysql":      {"MYSQL_PASSWORD": pw, "MYSQL_ROOT_PASSWORD": pw, "MYSQL_USER": "app", "MYSQL_DATABASE": "app"},
		"redis":      {"REDIS_PASSWORD": pw},
		"mongodb":    {"MONGO_INITDB_ROOT_PASSWORD": pw, "MONGO_INITDB_ROOT_USERNAME": "app"},
		"clickhouse": {"CLICKHOUSE_PASSWORD": pw, "CLICKHOUSE_USER": "app"},
	}
	with := func(engine, name, value string) error {
		env := map[string]string{"TZ": "UTC"}
		maps.Copy(env, full[engine])
		env[name] = value
		return CheckDatabaseEnv(engine, env)
	}
	for engine, env := range full {
		if err := CheckDatabaseEnv(engine, env); err != nil {
			t.Error(engine, err)
		}
	}
	for engine, names := range map[string][]string{
		"postgres":   {"POSTGRES_HOST_AUTH_METHOD", "POSTGRES_PASSWORD_FILE", "POSTGRES_USER_FILE", "POSTGRES_DB_FILE", "POSTGRES_INITDB_ARGS", "POSTGRES_INITDB_ARGS_FILE", "POSTGRES_INITDB_WALDIR"},
		"mysql":      {"MYSQL_ALLOW_EMPTY_PASSWORD", "MYSQL_RANDOM_ROOT_PASSWORD", "MYSQL_PASSWORD_FILE", "MYSQL_ROOT_PASSWORD_FILE", "MYSQL_ROOT_HOST", "MYSQL_ONETIME_PASSWORD", "MYSQL_USER_FILE"},
		"mongodb":    {"MONGO_INITDB_ROOT_PASSWORD_FILE", "MONGO_INITDB_ROOT_USERNAME_FILE"},
		"clickhouse": {"CLICKHOUSE_PASSWORD_FILE", "CLICKHOUSE_DB", "CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT", "CLICKHOUSE_SKIP_USER_SETUP", "CLICKHOUSE_CONFIG", "CLICKHOUSE_RUN_AS_ROOT", "CLICKHOUSE_ALWAYS_RUN_INITDB_SCRIPTS"},
	} {
		for _, name := range names {
			if err := with(engine, name, "trust"); err == nil || !strings.Contains(err.Error(), name) {
				t.Error(engine, name, err)
			}
		}
	}
	if err := with("postgres", "POSTGRES_HOST_AUTH_METHOD", "scram-sha-256"); err != nil {
		t.Error(err)
	}
	if err := with("clickhouse", "CLICKHOUSE_USER", "default"); err == nil {
		t.Error("another ClickHouse user")
	}
}

// The command of a database holds how it asks for its password.
func TestDatabaseCommand(t *testing.T) {
	c := dbCfgRig(t)
	_, err := c.invoke(adminTok, "services.set_command", m{"service": "p/web", "command": []string{"mongod"}})
	refused(t, "set_command", err, "cannot be changed")
	// Nor its config files: they can add a user without a password.
	_, err = c.invoke(adminTok, "services.files_set", m{"service": "p/web", "base_version": 0, "files": []any{m{"path": "/etc/clickhouse-server/users.d/x.xml", "secret": false, "content": "<no_password/>"}}})
	refused(t, "files_set", err, "managed database")
	_, err = c.invoke(adminTok, "services.files_set", m{"service": "p/web", "base_version": 0, "files": []any{}})
	refused(t, "files_set with none", err, "managed database")
	c.service("app")
	if _, err := c.invoke(adminTok, "services.set_command", m{"service": "p/app", "command": []string{"run"}}); err != nil {
		t.Error("an app:", err)
	}

	// A Redis whose command lost the password before this rule is not deployed again.
	mustExec(t, c.st, `UPDATE databases SET engine = 'redis' WHERE service_id = ?`, c.svc)
	// A command that lost the password can be put right, with the template's command only.
	_, err = c.invoke(adminTok, "services.set_command", m{"service": "p/web", "command": append(slices.Clone(RedisCommand), "--protected-mode", "no")})
	refused(t, "another redis command", err, "cannot be changed")
	if _, err := c.invoke(adminTok, "services.set_command", m{"service": "p/web", "command": RedisCommand}); err != nil {
		t.Error("the template's command:", err)
	}
	env := c.envVersion(2, envDocVar{Name: "REDIS_PASSWORD", Value: "a-password-of-some-length", Secret: true})
	for command, ok := range map[string]bool{
		"redis-server --requirepass $(REDIS_PASSWORD) --appendonly no": true,
		"redis-server --appendonly no":                                 false,
		"":                                                             false,
		"redis-server --requirepass $(REDIS_PASSWORD) --requirepass x": false,
	} {
		snap := c.snapMongo("redis:7.4.5-alpine", env)
		snap.Command = strings.Fields(command)
		rn := &run{r: c.runner, jobCtx: context.Background(), svc: svcInfo{id: c.svc}, snap: snap}
		if f := rn.checkData(context.Background(), RunImage{}); (f == nil) != ok {
			t.Errorf("%q: %+v", command, f)
		}
	}
}

// A clone is judged by the hook, before anything of it is made.
func TestCloneAsksWhetherItsDatabasesFit(t *testing.T) {
	c := dbCfgRig(t)
	var asked int64
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: c.st, Box: c.box, Hooks: &DataHooks{CheckClone: func(_ context.Context, project int64) error {
		asked = project
		return actions.Conflict("no room for another MongoDB")
	}}}}
	err := c.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := d.cloneProject(context.Background(), tx, actions.Call{Actor: adminActor()}, CloneIn{From: "p", To: "p2", Secrets: "copy"})
		return err
	})
	refused(t, "clone", err, "no room")
	if asked != 1 {
		t.Error("asked for", asked)
	}
}

// After a lost master key (admin reset) a managed database is repaired and deployed: the
// variables are set again, and an empty files_set writes ServerDock's own settings files.
func TestLostDatabaseFilesAreRepaired(t *testing.T) {
	c := dbCfgRig(t)
	mustExec(t, c.st, `UPDATE services SET env_version_id = NULL, env_lost = 1, file_version_id = NULL, files_lost = 1 WHERE id = ?`, c.svc)
	mustExec(t, c.st, `DELETE FROM service_env_versions`)
	set := func(files []any) error {
		_, err := c.invoke(adminTok, "services.files_set", m{"service": "p/web", "base_version": 0, "files": files})
		return err
	}
	refused(t, "a file of its own", set([]any{m{"path": "/etc/mongosh.conf", "content": "x", "secret": false}}), "managed database")
	vars := []any{m{"name": "MONGO_INITDB_ROOT_PASSWORD", "value": "a-password-of-some-length", "secret": true}, m{"name": "MONGO_INITDB_ROOT_USERNAME", "value": "app", "secret": false}}
	if _, err := c.invoke(adminTok, "services.env_set", m{"service": "p/web", "base_version": 0, "vars": vars}); err != nil {
		t.Fatal(err)
	}
	_, err := c.invoke(adminTok, "services.deploy", m{"service": "p/web"})
	refused(t, "deploy before the repair", err, "ServerDock writes its own")
	if err := set([]any{}); err != nil {
		t.Fatal(err)
	}
	var lost int
	var paths string
	if err := c.st.R.QueryRow(`SELECT s.files_lost, v.paths_json FROM services s JOIN service_file_versions v ON v.id = s.file_version_id WHERE s.id = ?`, c.svc).Scan(&lost, &paths); err != nil || lost != 0 || !strings.Contains(paths, "/etc/mongosh.conf") {
		t.Fatal(lost, paths, err)
	}
	out := c.deployVia(adminTok)
	c.sched.OpenGate()
	if s := c.wait(out.Job); s != jobs.StateSucceeded {
		t.Fatalf("job %s: %+v", s, c.ops.names())
	}
}

// PGDATA moves the data away from where ServerDock looks (plan 0042, D): refused.
func TestCheckDatabaseEnvRefusesPGData(t *testing.T) {
	for _, v := range []string{"/var/lib/postgresql/data", "/var/lib/postgresql/data/pgdata"} {
		env := map[string]string{"POSTGRES_PASSWORD": "p", "PGDATA": v}
		if err := CheckDatabaseEnv("postgres", env); err == nil || !strings.Contains(err.Error(), "PGDATA") {
			t.Error(v, err)
		}
	}
}

// An entrypoint can ignore the command and the variables, so a database with one is not
// deployed, whichever way it got it.
func TestADatabaseWithAnEntrypointIsNotDeployed(t *testing.T) {
	c := dbCfgRig(t)
	mustExec(t, c.st, `UPDATE services SET run_json = '{"entrypoint":["sh","-c","exec mongod"]}' WHERE id = ?`, c.svc)
	_, err := c.invoke(adminActor(), "services.deploy", m{"service": "p/web"})
	refused(t, "deploy", err, "entrypoint")
	snap := c.snapMongo("mongo:8.0.40", c.envVersion(2, withPW))
	snap.Run = &RunOptions{Entrypoint: []string{"sh"}}
	rn := &run{r: c.runner, jobCtx: context.Background(), svc: svcInfo{id: c.svc}, snap: snap}
	if f := rn.checkData(context.Background(), RunImage{}); f == nil || f.code != CodePolicy || !strings.Contains(f.msg, "entrypoint") {
		t.Fatalf("%+v", f)
	}
	// A user alone does not take the password away.
	rn.snap.Run = &RunOptions{User: "999"}
	if f := rn.checkData(context.Background(), RunImage{}); f != nil {
		t.Fatalf("%+v", f)
	}
}
