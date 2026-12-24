package deploy

import (
	"context"
	"errors"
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
	if f := rn.checkData(context.Background()); f == nil || f.code != CodePolicy || !strings.Contains(f.msg, noPassword) {
		t.Fatalf("%+v", f)
	}
	rn.snap = c.snapMongo("mongo:8.0.36", c.envVersion(3, withPW))
	if f := rn.checkData(context.Background()); f == nil || !strings.Contains(f.msg, oldMongo) {
		t.Fatalf("%+v", f)
	}
	rn.snap = c.snapMongo("mongo:8.0.40", c.envVersion(4, withPW))
	if f := rn.checkData(context.Background()); f != nil {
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
	mustExec(t, g.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'redis', '', '', 'x')`, db)
	box := testBox(t, 7)
	g.runner.cfg.Box = box
	c := &cfgRig{rrig: g, box: box}
	running := func(s *Snapshot) { s.Health = SnapHealth{Kind: "running", TimeoutS: 30, Passes: 3} }

	_, job := g.deploy(g.svc, running)
	if st := g.wait(job); st != jobs.StateSucceeded || len(g.ops.dbAsked) != 0 {
		t.Fatal("an app deploy:", st, g.ops.dbAsked)
	}
	c.svc = db
	env := c.envVersion(1, envDocVar{Name: "REDIS_PASSWORD", Value: "a-password-of-some-length", Secret: true})
	g.ops.dbNotReady = 4
	id, job := g.deploy(db, running, func(s *Snapshot) {
		s.V, s.EnvVersion, s.EnvVersionID, s.Strategy = SnapshotVersion, 1, env, "stop_first"
	})
	if st := g.wait(job); st != jobs.StateSucceeded {
		t.Fatal(st, g.row(id).reason)
	}
	if a := g.ops.dbAsked; len(a) != 5 || a[0].Engine != "redis" || a[0].Service != db || a[0].Check() != nil {
		t.Fatal("asked", len(a), a)
	}
}
