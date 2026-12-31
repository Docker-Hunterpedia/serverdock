package deploy

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Security review 1 of the project page: a project goes only when no app still runs, or is
// about to run, with its shared variables; and a set that is gone while in use fails closed.
func TestProjectDeleteWithVariablesInUse(t *testing.T) {
	c := newCfgRig(t)
	admin := seedSession(t, c.svcRig(), "deletesession")
	mustExec(t, c.st, `INSERT INTO projects(name, created_at) VALUES ('a', 'x')`)
	mustExec(t, c.st, `UPDATE projects SET environment = 'staging', environment_of = 'a' WHERE name = 'p'`)
	pw := sharedAt(c, "a", "canary-inuse-password")
	env := c.envVersion(1, sharedRef)
	c.pointAt(env)
	snap := func(version int, shared int64) Snapshot {
		s := snapWith(sv(env, version))
		s.SharedProjectID = shared
		return s
	}
	c.fixture(1, snap(1, pw), true)
	if _, err := c.invoke(adminTok, "environments.set", m{"project": "p", "of": "", "name": ""}); err != nil {
		t.Fatalf("detach: %v", err)
	}
	del := func() error {
		_, err := c.svcRig().reg.Invoke(context.Background(), admin, "projects.delete", []byte(`{"project":"a"}`), actions.Options{Confirm: "a"})
		return err
	}
	refused := func(when string) {
		t.Helper()
		if err := del(); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "p/web still runs with") || strings.Contains(err.Error(), "canary") {
			t.Fatalf("%s: %v", when, err)
		}
	}
	refused("the live deploy names them")
	c.fixture(2, snap(1, 0), true)
	mustExec(t, c.st, `UPDATE deploys SET status = 'queued' WHERE number = 1`)
	refused("a queued deploy names them")
	mustExec(t, c.st, `UPDATE deploys SET status = 'succeeded' WHERE number = 1`)
	mustExec(t, c.st, `UPDATE services SET active_deploy_id = (SELECT id FROM deploys WHERE number = 1 AND service_id = services.id)`)

	// The row removed all the same: nothing can be hidden, so nothing is shown.
	mustExec(t, c.st, `DELETE FROM shared_env_versions WHERE id = ?`, pw)
	s := &Secrets{DB: c.st, Box: c.box}
	var live int64
	if err := c.st.R.QueryRow(`SELECT active_deploy_id FROM services WHERE id = ?`, c.svc).Scan(&live); err != nil {
		t.Fatal(err)
	}
	_, errDeploy := s.For(context.Background(), live)
	_, errService := s.ForService(context.Background(), c.svc)
	_, errProject := s.ForProject(context.Background(), "p")
	for who, err := range map[string]error{"deploy": errDeploy, "service": errService, "project": errProject} {
		if !errors.Is(err, ErrSecretsUnavailable) {
			t.Errorf("%s: %v", who, err)
		}
	}

	// Once nothing in use names it, a set that is gone hides nothing and the project goes.
	mustExec(t, c.st, `UPDATE services SET active_deploy_id = (SELECT id FROM deploys WHERE number = 2 AND service_id = services.id)`)
	if _, err := s.ForService(context.Background(), c.svc); err != nil {
		t.Fatal(err)
	}
	if err := del(); err != nil {
		t.Fatal(err)
	}
}
