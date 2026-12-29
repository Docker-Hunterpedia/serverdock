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
	refused("still has 1 service", del(admin, "p"))
	mustExec(t, g.st, `INSERT INTO projects(name, created_at, environment, environment_of) VALUES ('p-staging', 'x', 'staging', 'p')`)
	res, err := g.reg.Invoke(context.Background(), admin, "services.delete", []byte(`{"service":"p/web","of_project":true}`), actions.Options{Confirm: "p/web"})
	if err == nil || !strings.Contains(err.Error(), "has environments") {
		t.Errorf("services.delete of_project with an environment: %+v %v", res, err)
	}
	mustExec(t, g.st, `DELETE FROM projects WHERE name = 'p-staging'`)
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
