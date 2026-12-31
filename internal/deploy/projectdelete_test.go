package deploy

import (
	"context"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Plan 0051 D13: a project goes only empty, without environments or previews, and only by a
// person who types its name.
func TestProjectDelete(t *testing.T) {
	g := newDeployRig(t)
	g.create("p", "web", m{"container_port": 80})
	admin := seedSession(t, g, "delsession")
	del := func(a actions.Actor, confirm string) error {
		_, err := g.reg.Invoke(context.Background(), a, "projects.delete", []byte(`{"project":"p"}`), actions.Options{Confirm: confirm})
		return err
	}
	refused := func(why string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: %v", why, err)
		}
	}
	refused("say which you saw", del(admin, "p"))
	mustExec(t, g.st, `DELETE FROM services WHERE name = 'web'`)
	mustExec(t, g.st, `INSERT INTO previews(base_project, number, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
		VALUES ('p', 7, 'waiting', 0, 'topic', ?, 'x', 'gitea', 'git.example', 'a/b', 'x', 'x', 'x')`, strings.Repeat("a", 40))
	refused("open previews", del(admin, "p"))
	mustExec(t, g.st, `DELETE FROM previews`)
	if err := del(adminTok, "p"); err == nil {
		t.Error("a token deleted a project")
	}
	if err := del(admin, "other"); err == nil {
		t.Error("deleted without its name typed")
	}
	if err := del(admin, "p"); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := g.st.R.QueryRow(`SELECT count(*) FROM projects WHERE name = 'p'`).Scan(&left); err != nil || left != 0 {
		t.Fatal(left, err)
	}
}

// Systems review 4: the server queues every service, apps before databases, and asking again
// goes on with what a restart cut off. Nothing is queued when the request is refused.
func TestProjectDeleteQueuesEveryService(t *testing.T) {
	g := newDeployRig(t)
	g.create("p", "web", m{"container_port": 80})
	g.create("p", "api", m{"container_port": 80})
	admin := seedSession(t, g, "queuesession")
	del := func(services string) (ProjectDeleteOut, error) {
		res, err := g.reg.Invoke(context.Background(), admin, "projects.delete", []byte(`{"project":"p","services":`+services+`}`), actions.Options{Confirm: "p"})
		out, _ := res.Out.(ProjectDeleteOut)
		return out, err
	}
	jobsNow := func() int { return countRows(t, g.st, "jobs") }
	before := jobsNow()
	if _, err := del(`["web"]`); err == nil || !strings.Contains(err.Error(), "also has api") {
		t.Fatalf("unseen: %v", err)
	}
	mustExec(t, g.st, `INSERT INTO projects(name, created_at, environment, environment_of) VALUES ('p-staging', 'x', 'staging', 'p')`)
	if _, err := del(`["web","api"]`); err == nil || !strings.Contains(err.Error(), "has environments") {
		t.Fatalf("environments: %v", err)
	}
	mustExec(t, g.st, `DELETE FROM projects WHERE name = 'p-staging'`)
	if jobsNow() != before {
		t.Fatal("a refused request queued something")
	}
	out, err := del(`["web","api"]`)
	if err != nil || len(out.Queued) != 2 || out.Queued[0].Service != "p/api" {
		t.Fatalf("%+v %v", out, err)
	}
	// Again while they run: what is being deleted counts as done.
	if out, err = del(`["web","api"]`); err != nil || len(out.Queued) != 0 {
		t.Fatalf("again: %+v %v", out, err)
	}
	// A restart cut them off: the same request queues them again.
	mustExec(t, g.st, `UPDATE jobs SET state = 'failed', finished_at = created_at WHERE state IN ('queued', 'running')`)
	mustExec(t, g.st, `UPDATE services SET needs_attention = ?`, AttentionDeleteInterrupted)
	if out, err = del(`["web","api"]`); err != nil || len(out.Queued) != 2 {
		t.Fatalf("after a cut: %+v %v", out, err)
	}
}

// Security and systems together: nothing is queued while an app of another project runs with
// the variables that would go.
func TestProjectDeleteQueuesNothingWhileItsVariablesRunElsewhere(t *testing.T) {
	c := newCfgRig(t)
	admin := seedSession(t, c.svcRig(), "elsewheresession")
	mustExec(t, c.st, `INSERT INTO projects(name, created_at) VALUES ('a', 'x')`)
	var a int64
	if err := c.st.R.QueryRow(`SELECT id FROM projects WHERE name = 'a'`).Scan(&a); err != nil {
		t.Fatal(err)
	}
	if _, err := c.invoke(adminTok, "services.create", m{"project": "a", "name": "own", "image_ref": "nginx:1", "container_port": 80}); err != nil {
		t.Fatal(err)
	}
	pw := sharedAt(c, "a", "canary-elsewhere-password")
	env := c.envVersion(1, sharedRef)
	c.pointAt(env)
	s := snapWith(sv(env, 1))
	s.SharedProjectID = pw
	c.fixture(1, s, true)
	jobs := countRows(t, c.st, "jobs")
	_, err := c.reg.Invoke(context.Background(), admin, "projects.delete", []byte(`{"project":"a","services":["own"]}`), actions.Options{Confirm: "a"})
	if err == nil || !strings.Contains(err.Error(), "p/web still runs with") || countRows(t, c.st, "jobs") != jobs {
		t.Fatal(err)
	}
}
