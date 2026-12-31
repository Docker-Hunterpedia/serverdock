package deploy

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

var sharedRef = envDocVar{Name: "URL", Value: "${{project.PW}}", Ref: true}

// sharedAt stores a version of the project variable PW on the row of project name.
func sharedAt(c *cfgRig, name, value string) int64 {
	c.t.Helper()
	var id int64
	if err := c.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
		var row int64
		if err := tx.QueryRow(`SELECT id FROM projects WHERE name = ?`, name).Scan(&row); err != nil {
			return err
		}
		var err error
		id, err = insertShared(context.Background(), tx, c.box, row, policy.ScopeProject, []envDocVar{{Name: "PW", Value: value, Secret: true}}, adminTok, "x")
		return err
	}); err != nil {
		c.t.Fatal(err)
	}
	return id
}

func denied(err error) bool { var de *actions.DeniedError; return errors.As(err, &de) }

// Security review 1: a token cannot connect references to another project's variables.
func TestTokenCannotAttachSharedReferences(t *testing.T) {
	c := newCfgRig(t)
	admin := seedSession(t, c.svcRig(), "attachsession")
	mustExec(t, c.st, `INSERT INTO projects(name, created_at) VALUES ('a', 'x'), ('b', 'x')`)
	mustExec(t, c.st, `UPDATE projects SET environment = 'staging', environment_of = 'a' WHERE name = 'p'`)
	c.pointAt(c.envVersion(1, sharedRef))
	set := func(who actions.Actor, of, name string) error {
		_, err := c.invoke(who, "environments.set", m{"project": "p", "of": of, "name": name})
		return err
	}
	if err := set(adminTok, "", ""); err != nil {
		t.Fatalf("detach: %v", err)
	}
	if err := set(adminTok, "b", "staging"); !denied(err) {
		t.Fatalf("a token attached references: %v", err)
	}
	if err := set(admin, "b", "staging"); err != nil {
		t.Fatalf("a session: %v", err)
	}
	c.pointAt(c.envVersion(2, envDocVar{Name: "URL", Value: "plain"}))
	if err := set(adminTok, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := set(adminTok, "a", "staging"); err != nil {
		t.Fatalf("no reference: %v", err)
	}
}

// Security review 2: a token cannot bring back a removed reference or an old shared value.
func TestTokenRollbackAndSharedValues(t *testing.T) {
	c := newCfgRig(t)
	admin := seedSession(t, c.svcRig(), "rollsession")
	old := sharedAt(c, "p", "old-password-1")
	withRef := c.envVersion(1, sharedRef)
	plain := c.envVersion(2, envDocVar{Name: "URL", Value: "plain"})
	snap := func(env int64, version int, shared int64) Snapshot {
		s := snapWith(sv(env, version))
		s.SharedProjectID = shared
		return s
	}
	c.fixture(1, snap(withRef, 1, old), false)
	c.fixture(2, snap(plain, 2, old), true)
	c.pointAt(plain)
	to := func(who actions.Actor, n int) error {
		_, err := c.invoke(who, "services.rollback", m{"service": "p/web", "to": n})
		return err
	}
	for who, a := range map[string]actions.Actor{"admin token": adminTok, "write token": rigWrite} {
		if err := to(a, 1); !denied(err) {
			t.Errorf("%s brought back a removed reference: %v", who, err)
		}
	}
	c.pointAt(withRef)
	if err := to(adminTok, 1); err != nil {
		t.Errorf("nothing differs: %v", err)
	}
	sharedAt(c, "p", "new-password-2")
	if err := to(adminTok, 1); !denied(err) {
		t.Errorf("an admin token brought back an old shared value: %v", err)
	}
	if err := to(admin, 1); err != nil {
		t.Errorf("a session: %v", err)
	}
}

// Security review 3: a set that is there and does not open hides the logs.
func TestDamagedSharedSetFailsClosed(t *testing.T) {
	c := newCfgRig(t)
	sharedAt(c, "p", "old-password-1")
	c.pointAt(c.envVersion(1, sharedRef))
	mustExec(t, c.st, `INSERT INTO shared_env_versions(project_id, scope, ciphertext, names_json, actor_kind, actor_id, created_at)
		SELECT project_id, scope, x'00112233', names_json, 'user', '1', 'x' FROM shared_env_versions`)
	d := c.fixture(1, snapWith(nil), true)
	s := &Secrets{DB: c.st, Box: c.box}
	_, errDeploy := s.For(context.Background(), d)
	_, errService := s.ForService(context.Background(), c.svc)
	_, errProject := s.ForProject(context.Background(), "p")
	for who, err := range map[string]error{"deploy": errDeploy, "service": errService, "project": errProject} {
		if !errors.Is(err, ErrSecretsUnavailable) {
			t.Errorf("%s: %v", who, err)
		}
	}
}

// Security review 4: a short shared value is not searched for.
func TestShortSharedValuesAreNotSearched(t *testing.T) {
	c := newCfgRig(t)
	sharedAt(c, "p", "1")
	c.pointAt(c.envVersion(1, envDocVar{Name: "PORT", Value: "${{project.PW}}", Ref: true}))
	d := c.fixture(1, snapWith(nil), true)
	s := &Secrets{DB: c.st, Box: c.box}
	const line = "listening on 10.1.1.1 attempt 1"
	byDeploy, err := s.For(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	byProject, err := s.ForProject(context.Background(), "p")
	if err != nil {
		t.Fatal(err)
	}
	for who, got := range map[string]string{"deploy": byDeploy.String(line), "project": byProject.Lines(line)} {
		if got != line {
			t.Errorf("%s: %s", who, got)
		}
	}
}

// Beside a server folder, a rollback is compared as the variables are filled in: an old PATH
// behind a reference is seen, though the variable's text is the same.
func TestRollbackToAnOldPathBehindAReference(t *testing.T) {
	c := newCfgRig(t)
	g := c.svcRig()
	admin := seedSession(t, g, "rbksession")
	old := sharedAt(c, "p", "/srv/bind/x/bin")
	now := sharedAt(c, "p", "/usr/bin:/bin")
	env := c.envVersion(1, envDocVar{Name: "PATH", Value: "${{project.PW}}", Ref: true})
	with := func(id int64) Snapshot {
		s := snapWith(sv(env, 1))
		s.SharedProjectID = id
		return s
	}
	c.fixture(1, with(old), false)
	c.fixture(2, with(now), true)
	c.pointAt(env)
	c.addBind("/srv/bind/x", "/x", false)
	stale := actions.UserSessionActor("1", "rbksession", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute))
	var de *actions.DeniedError
	if _, err := c.invoke(stale, "services.rollback", m{"service": "p/web", "to": 1}); !errors.As(err, &de) || de.Code != "mfa_required" {
		t.Errorf("without a fresh code: %v", err)
	}
	if _, err := c.invoke(admin, "services.rollback", m{"service": "p/web", "to": 1}); err != nil {
		t.Errorf("an administrator with a fresh code: %v", err)
	}
}

// A managed database reads its variables as saved, so none of them is a reference.
func TestManagedDatabaseRefusesSharedReferences(t *testing.T) {
	c := newCfgRig(t)
	mustExec(t, c.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'postgres', 'a', 'a', 'x')`, c.svc)
	err := checkDatabaseVars(context.Background(), c.st.R, c.svc, []envDocVar{sharedRef})
	if err == nil || !strings.Contains(err.Error(), "cannot use shared variables") {
		t.Fatal(err)
	}
}
