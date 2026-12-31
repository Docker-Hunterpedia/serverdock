package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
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

// A new service (by a template too, which creates through services.create) and an adopted
// app keep the syntax as text: it is not marked, so nothing fills it in.
func TestNewAndAdoptedServicesKeepReferencesAsText(t *testing.T) {
	box := testBox(t, 7)
	g := newSvcRig(t, func(d *ServiceDeps) { d.Box = box })
	const text = "${{project.PW}}"
	must[ServiceChangeOut](g, "services.create", m{"project": "p", "name": "made", "image_ref": "nginx:1", "env": []m{{"name": "A", "value": text}}})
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
		if err != nil || len(doc.Vars) != 1 || doc.Vars[0].Ref {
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
