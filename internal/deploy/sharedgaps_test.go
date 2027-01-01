package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Security review of the project page, item 2: the parts of the reference rules that had no
// test of their own.

func TestAddPortKeepsTheReferenceMark(t *testing.T) {
	c := newCfgRig(t)
	c.pointAt(c.envVersion(1, sharedRef, envDocVar{Name: "B", Value: "plain"}))
	mustExec(t, c.st, `UPDATE services SET container_port = 80 WHERE id = ?`, c.svc)
	if err := c.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := addPort(context.Background(), tx, c.box, c.svc, adminTok, "x")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := c.st.R.QueryRow(`SELECT env_version_id FROM services WHERE id = ?`, c.svc).Scan(&id); err != nil {
		t.Fatal(err)
	}
	_, doc, err := openEnvVersion(context.Background(), c.st.R, c.box, c.svc, id)
	if err != nil || len(doc.Vars) != 3 {
		t.Fatal(len(doc.Vars), err)
	}
	for _, v := range doc.Vars {
		if v.Ref != (v.Name == "URL") {
			t.Errorf("%s: mark %v", v.Name, v.Ref)
		}
	}
}

// An adopted app keeps the syntax as text: it is not marked, so nothing fills it in. A new
// service (by a template too) is as services.env_set: a signed-in administrator adds a
// reference, a token cannot, and nothing is created.
func TestReferencesOfNewAndAdoptedServices(t *testing.T) {
	box := testBox(t, 7)
	g := newSvcRig(t, func(d *ServiceDeps) { d.Box = box })
	const text = "${{project.PW}}"
	open(t, g.r)
	admin := seedSession(t, g, "createsession")
	create := m{"project": "p", "name": "made", "image_ref": "nginx:1", "env": []m{{"name": "A", "value": text}}}
	g.create("p", "first", nil)
	if _, err := callAs[ServiceChangeOut](g, adminTok, "services.create", create); err == nil || !strings.Contains(err.Error(), "signed-in administrator") {
		t.Fatalf("a token: %v", err)
	}
	if n := countRows(t, g.st, "services"); n != 1 {
		t.Fatal("something was created", n)
	}
	if _, err := callAs[ServiceChangeOut](g, admin, "services.create", create); err != nil {
		t.Fatal(err)
	}
	var adopted int64
	if err := g.st.WriteTx(context.Background(), func(tx *sql.Tx) (err error) {
		var project int64
		if err := tx.QueryRow(`SELECT id FROM projects WHERE name = 'p'`).Scan(&project); err != nil {
			return err
		}
		adopted, err = InsertAdoptedTx(context.Background(), tx, box, project, AdoptedService{Name: "old", Image: "nginx:1", Env: []policy.EnvVar{{Name: "A", Value: text}}}, adminActor(), time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var made int64
	if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'made'`).Scan(&made); err != nil {
		t.Fatal(err)
	}
	for _, service := range []int64{made, adopted} {
		var id int64
		if err := g.st.R.QueryRow(`SELECT env_version_id FROM services WHERE id = ?`, service).Scan(&id); err != nil {
			t.Fatal(err)
		}
		_, doc, err := openEnvVersion(context.Background(), g.st.R, box, service, id)
		if err != nil || len(doc.Vars) != 1 || doc.Vars[0].Ref != (service == made) {
			t.Fatalf("%d: %+v %v", service, doc.Vars, err)
		}
	}
}

func TestUnmarkedReferenceReachesTheContainerAsText(t *testing.T) {
	c := newCfgRig(t)
	id := sharedAt(c, "p", "canary-shared-value")
	env := c.envVersion(1, envDocVar{Name: "A", Value: "${{project.PW}}"})
	c.pointAt(env)
	c.sched.OpenGate()
	_, job := c.deploy(c.svc, sv(env, 1), func(s *Snapshot) { s.V, s.SharedProjectID = SnapshotVersion, id })
	if s := c.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("job %s: %s", s, c.jobError(job))
	}
	if !slices.Contains(c.lastEnv(), "A=${{project.PW}}") {
		t.Fatalf("env %q", c.lastEnv())
	}
}

func TestProjectWithItsOwnVariablesCannotBecomeAnEnvironment(t *testing.T) {
	g := newShopRig(t)
	mustExec(t, g.st, `INSERT INTO projects(name, created_at) VALUES ('other', 'x')`)
	mustExec(t, g.st, `INSERT INTO shared_env_versions(project_id, scope, ciphertext, names_json, actor_kind, actor_id, created_at)
		SELECT id, 'project', x'00', '[{"name":"PW"}]', 'user', '1', 'x' FROM projects WHERE name = 'other'`)
	_, err := g.setEnvironment("other", "shop", "qa")
	refusedWith(t, "own variables", err, "has project variables of its own")
}

// Beside a folder of the server, a rollback to variables that cannot be filled in cannot be
// compared: only a signed-in administrator may.
func TestRollbackBesideAServerFolderWhenASideCannotBeFilledIn(t *testing.T) {
	c := newCfgRig(t)
	ref := c.envVersion(1, sharedRef)
	plain := c.envVersion(2, envDocVar{Name: "URL", Value: "plain"})
	c.fixture(1, snapWith(sv(plain, 2)), true)
	c.pointAt(plain)
	c.addBind("/srv/bind/x", "/x", false)
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: c.st, Box: c.box, Now: time.Now}}
	admin := seedSession(t, c.svcRig(), "gatesession")
	gate := func(who actions.Actor) error {
		return d.rollbackEnvGate(context.Background(), c.st.R, actions.Call{Actor: who}, c.svc, snapWith(sv(ref, 1)))
	}
	if err := gate(adminTok); !denied(err) {
		t.Fatalf("a token: %v", err)
	}
	if err := gate(admin); err != nil {
		t.Fatalf("an administrator's session: %v", err)
	}
}

func TestCopyWithNamesOnlySaysWhichSharedVariablesStay(t *testing.T) {
	m := newMoveRig(t)
	m.runner.cfg.Box = testBox(t, 1)
	m.shared(t, "p", "first-password-1")
	m.deployed(t)
	raw, err := json.Marshal(CopyIn{Service: "p/web", Server: "web2", Secrets: CloneSecretNames}.move())
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.reg.Invoke(context.Background(), adminActor(), "moves.plan", raw, actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	stays := strings.Join(res.Out.(MovePlanOut).Stays, "\n")
	if !strings.Contains(stays, "shared variables of the project are not copied, set them again: PW") || strings.Contains(stays, "password-1") {
		t.Fatal(stays)
	}
}

// Systems review 1: the variables of a staging environment name the stale apps of production
// too, each with its project, so that the page can tell them apart.
func TestStaleNamesEachServiceWithItsProject(t *testing.T) {
	c := newCfgRig(t)
	old := sharedAt(c, "p", "old-password-1")
	env := c.envVersion(1, sharedRef)
	c.pointAt(env)
	s := snapWith(sv(env, 1))
	s.SharedProjectID = old
	c.fixture(1, s, true)
	mustExec(t, c.st, `INSERT INTO projects(name, created_at, environment, environment_of) VALUES ('p-staging', 'x', 'staging', 'p')`)
	sharedAt(c, "p", "new-password-2")
	res, err := c.invoke(adminTok, "projects.variables", m{"project": "p-staging"})
	if err != nil {
		t.Fatal(err)
	}
	if out := res.(VariablesOut); len(out.Stale) != 1 || out.Stale[0].Service != "p/web" {
		t.Fatalf("%+v", out.Stale)
	}
}

// Systems review 3: a redeploy takes the new value and runs the same image: the build secret
// in it is the old one, and it stays "not deployed yet" until it is built again.
func TestStaleUntilTheBuildHasTheNewValue(t *testing.T) {
	c := newCfgRig(t)
	old := sharedAt(c, "p", "old-password-1")
	env := c.envVersion(1, sharedRef)
	c.pointAt(env)
	var file int64
	if err := c.st.WriteTx(context.Background(), func(tx *sql.Tx) (err error) {
		file, err = storeConfig(context.Background(), tx, c.box, c.svc, []byte("version = 1\n[build]\nsecrets = [\"URL\"]\n"), "x")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	now := sharedAt(c, "p", "new-password-2")
	tag := fmt.Sprintf("serverdock.invalid/s%d:b1", c.svc)
	s := snapWith(sv(env, 1))
	s.ImageRef, s.ConfigFileID, s.SharedProjectID = tag, file, now
	c.fixture(1, s, true)
	stale := func() (bool, bool) {
		var active sql.NullString
		if err := c.st.R.QueryRow(`SELECT d.snapshot_json FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, c.svc).Scan(&active); err != nil {
			t.Fatal(err)
		}
		return sharedPending(context.Background(), c.st.R, c.box, c.svc, active)
	}
	if pending, again := stale(); pending || again {
		t.Fatal("no build row: nothing is said about the build", pending, again)
	}
	mustExec(t, c.st, `INSERT INTO builds(service_id, number, status, trigger, ref, image_tag, actor_kind, actor_id, created_at, shared_project_id, shared_environment_id)
		VALUES (?, 1, 'succeeded', 'user', 'main', ?, 'user', '1', 'x', ?, 0)`, c.svc, tag, old)
	if pending, again := stale(); !pending || !again {
		t.Fatal("the image holds the old value", pending, again)
	}
	mustExec(t, c.st, `UPDATE builds SET shared_project_id = ?`, now)
	if pending, again := stale(); pending || again {
		t.Fatal("built with the current value", pending, again)
	}
}

// A deploy that filled nothing in is not opened: services.list asks this of every live app.
func TestStaleSkipsADeployThatFilledNothingIn(t *testing.T) {
	c := newCfgRig(t)
	env := c.envVersion(1, sharedRef)
	c.pointAt(env)
	c.fixture(1, snapWith(sv(env, 1)), true)
	sharedAt(c, "p", "new-password-2")
	var active sql.NullString
	if err := c.st.R.QueryRow(`SELECT d.snapshot_json FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, c.svc).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if pending, _ := sharedPending(context.Background(), c.st.R, c.box, c.svc, active); pending {
		t.Fatal("pending")
	}
}

// Plan 0051 D10, through environments.create: a project variable with a database's password
// is accepted by name or the environment is not made.
func TestEnvironmentAsksToAcceptASharedDatabasePassword(t *testing.T) {
	box := testBox(t, 7)
	g := newSvcRig(t, func(d *ServiceDeps) { d.Box = box })
	RegisterEnvActions(g.reg, EnvDeps{DB: g.st, Box: box, Now: g.clk.Now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	open(t, g.r)
	admin := seedSession(t, g, "acceptsession")
	const password = "canary-database-password"
	must[ServiceChangeOut](g, "services.create", m{"project": "shop", "name": "db", "image_ref": "postgres:17", "container_port": 5432,
		"env": []m{{"name": "POSTGRES_PASSWORD", "value": password, "secret": true}}})
	mustExec(t, g.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) SELECT id, 'postgres', 'a', 'a', 'x' FROM services WHERE name = 'db'`)
	if _, err := callAs[VariablesSetOut](g, admin, "projects.variables_set", m{"project": "shop", "scope": "project", "base_version": 0, "set": []m{{"name": "DB_URL", "value": "postgres://a:" + password + "@db/a"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := callAs[ServiceChangeOut](g, admin, "services.create", m{"project": "shop", "name": "web", "image_ref": "nginx:1", "env": []m{{"name": "URL", "value": "${{project.DB_URL}}"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.newEnvironment(nil); err == nil || !strings.Contains(err.Error(), "DB_URL") || strings.Contains(err.Error(), password) {
		t.Fatalf("not accepted: %v", err)
	}
	if _, err := g.newEnvironment(m{"accept_shared": []string{"DB_URL"}}); err != nil {
		t.Fatal(err)
	}
}
