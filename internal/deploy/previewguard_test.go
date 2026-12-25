package deploy

import (
	"context"
	"errors"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// guardFixture has a project "base" with previews, its preview "base-pr-7" with one app,
// an ordinary project "other" and the servers edge and far.
func guardFixture(t *testing.T, server ...string) *store.Store {
	t.Helper()
	st := openStore(t)
	for _, s := range []string{"edge", "far"} {
		mustExec(t, st, `INSERT INTO servers(name, state, created_at, updated_at, cert_serial, cert_sha256) VALUES (?1, 'enrolled', 'x', 'x', ?1, ?1)`, s)
	}
	on := any(nil)
	if len(server) == 1 {
		on = server[0]
	}
	mustExec(t, st, `INSERT INTO projects(id, name, server_name, created_at) VALUES (1, 'base-pr-7', ?1, 'x'), (2, 'other', ?1, 'x')`, on)
	makePreview(t, st, "base-pr-7", "active")
	for i, p := range []int{1, 2} {
		mustExec(t, st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (?, ?, 'web', 'nginx', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, i+1, p)
	}
	return st
}

func guardErr(t *testing.T, st *store.Store, action string, in map[string]any) error {
	t.Helper()
	return previewGuard(context.Background(), st.R, action, in)
}

func TestPreviewRefusals(t *testing.T) {
	st := guardFixture(t)
	type m = map[string]any
	for _, c := range []struct {
		action string
		in     m
		refuse bool
	}{
		{"services.create", m{"project": "base-pr-7", "name": "x"}, true},
		{"services.create", m{"project": "other", "name": "x"}, false},
		{"databases.create", m{"project": "base-pr-7"}, true},
		{"compose.deploy", m{"project": "base-pr-7"}, true},
		{"projects.clone", m{"from": "base-pr-7", "to": "new"}, true},
		{"projects.clone", m{"from": "other", "to": "base-pr-7"}, true},
		{"services.promote", m{"from": "base-pr-7/web", "to": "other/web"}, true},
		{"services.promote", m{"from": "other/web", "to": "base-pr-7/web"}, true},
		{"environments.create", m{"project": "base", "from": "pr-7", "name": "qa"}, true},
		{"environments.delete", m{"of": "base-pr-7", "name": "x"}, true},
		{"builds.start", m{"service": "base-pr-7/web"}, true},
		{"builds.upload_begin", m{"service": "base-pr-7/web"}, true},
		{"webhooks.create", m{"service": "base-pr-7/web"}, true},
		{"tokens.create", m{"upload_service": "base-pr-7/web"}, true},
		{"ports.set", m{"service": "base-pr-7/web"}, true},
		{"services.deploy", m{"service": "base-pr-7/web"}, true},
		{"services.deploy", m{"service": "other/web"}, false},
		{"services.set_source", m{"service": "base-pr-7/web"}, true},
		{"services.update", m{"service": "base-pr-7/web", "image_ref": "nginx:2"}, true},
		{"services.update", m{"service": "base-pr-7/web", "health": "tcp"}, false},
		{"services.restart", m{"service": "base-pr-7/web"}, false},
		{"services.delete", m{"service": "base-pr-7/web"}, false},
		{"services.remove_login", m{"service": "base-pr-7/web", "username": "a"}, false},
		{"services.get", m{"service": "base-pr-7/web"}, false},
	} {
		if err := guardErr(t, st, c.action, c.in); (err != nil) != c.refuse || (err != nil && !errors.Is(err, actions.ErrConflict)) {
			t.Errorf("%s %v: %v", c.action, c.in, err)
		}
	}
	// With a copy of a database the last login stays; a second one may go.
	mustExec(t, st, `UPDATE previews SET seeded_at = 'x'`)
	mustExec(t, st, `INSERT INTO site_logins(service_id, username, password_hash, created_at, updated_at) VALUES (1, 'a', 'h', 1, 1)`)
	if err := guardErr(t, st, "services.remove_login", m{"service": "base-pr-7/web", "username": "a"}); err == nil {
		t.Error("the last login of a preview with a database copy was removed")
	}
	mustExec(t, st, `INSERT INTO site_logins(service_id, username, password_hash, created_at, updated_at) VALUES (1, 'b', 'h', 1, 1)`)
	if err := guardErr(t, st, "services.remove_login", m{"service": "base-pr-7/web", "username": "a"}); err != nil {
		t.Errorf("one of two logins: %v", err)
	}
}

// A server kept for forks takes nothing else, for as long as settings name it or a fork's
// preview that is not closed has a project there.
func TestForkServer(t *testing.T) {
	type m = map[string]any
	forkOnEdge := func(t *testing.T) *store.Store {
		st := guardFixture(t, "edge")
		mustExec(t, st, `UPDATE preview_settings SET forks = 1, server_name = 'edge'`)
		mustExec(t, st, `UPDATE previews SET fork = 1, approved_sha = head_sha, approved_at = 'x', approved_by = 1`)
		return st
	}
	for name, c := range map[string]struct {
		change string
		kept   bool
	}{
		"forks on":                   {`UPDATE previews SET state = 'closed', closed_at = 'x'`, true},
		"previews off":               {`UPDATE preview_settings SET enabled = 0`, true},
		"forks off":                  {`UPDATE preview_settings SET forks = 0`, true},
		"another server chosen":      {`UPDATE preview_settings SET server_name = 'far'`, true},
		"the base project deleted":   {`DELETE FROM projects WHERE name = 'base'`, true},
		"forks off and none is left": {`UPDATE preview_settings SET forks = 0; UPDATE previews SET state = 'closed', closed_at = 'x'`, false},
	} {
		t.Run(name, func(t *testing.T) {
			st := forkOnEdge(t)
			mustExec(t, st, c.change)
			for _, a := range []struct {
				action string
				in     m
			}{
				{"services.create", m{"project": "new", "server": "edge"}},
				{"services.create", m{"project": "other"}},
				{"compose.deploy", m{"project": "other"}},
				{"projects.clone", m{"from": "other", "to": "new"}},
				{"environments.create", m{"project": "other", "name": "qa"}},
				{"services.promote", m{"from": "other/web", "to": "new/web"}},
			} {
				if err := guardErr(t, st, a.action, a.in); (err != nil) != c.kept {
					t.Errorf("%s %v: %v", a.action, a.in, err)
				}
			}
			if err := guardErr(t, st, "services.restart", m{"service": "other/web"}); err != nil {
				t.Errorf("an app that is already there: %v", err)
			}
		})
	}
}

// No name under the registrable domain of a running fork's preview is added.
func TestNoNameBesideAForksPreview(t *testing.T) {
	type m = map[string]any
	st := guardFixture(t)
	mustExec(t, st, `INSERT INTO domains(name, kind, service_id, cert_source, created_at) VALUES ('x-pr-7.preview.example.co.uk', 'app', 1, 'acme', 'x')`)
	ask := func() []error {
		return []error{
			guardErr(t, st, "domains.add", m{"service": "other/web", "name": "shop.Example.co.uk"}),
			guardErr(t, st, "domains.move", m{"service": "other/web", "name": "example.co.uk"}),
			guardErr(t, st, "panel.set_domain", m{"domain": "panel.example.co.uk"}),
			guardErr(t, st, "services.create", m{"project": "new", "domain": "a.example.co.uk"}),
		}
	}
	for _, err := range ask() {
		if err != nil {
			t.Errorf("a preview that is no fork: %v", err)
		}
	}
	mustExec(t, st, `UPDATE preview_settings SET forks = 1, server_name = 'edge'`)
	mustExec(t, st, `UPDATE previews SET fork = 1, approved_sha = head_sha, approved_at = 'x', approved_by = 1`)
	for _, err := range ask() {
		if !errors.Is(err, actions.ErrConflict) {
			t.Errorf("beside a fork's preview: %v", err)
		}
	}
	if err := guardErr(t, st, "domains.add", m{"service": "other/web", "name": "shop.other.co.uk"}); err != nil {
		t.Errorf("another registrable domain: %v", err)
	}
	mustExec(t, st, `UPDATE previews SET state = 'closed', closed_at = 'x'`)
	for _, err := range ask() {
		if err != nil {
			t.Errorf("after the preview closed: %v", err)
		}
	}
}

type oneCredential struct{}

func (oneCredential) ForPull(context.Context, string) (string, bool, error) {
	return "secret-auth", true, nil
}

func TestPreviewHooksInADeploy(t *testing.T) {
	for _, none := range []bool{false, true} {
		g := newRRig(t)
		g.runner.cfg.Registries = oneCredential{}
		g.runner.cfg.Preview = &PreviewHooks{NoCredential: func(_ context.Context, service int64, _ string) (bool, error) { return none && service == g.svc, nil }}
		g.start(false)
		_, job := g.deploy(g.svc)
		g.wait(job)
		want := "secret-auth"
		if none {
			want = ""
		}
		if len(g.ops.pullAuths) != 1 || g.ops.pullAuths[0] != want {
			t.Errorf("none=%v: pulled with %q", none, g.ops.pullAuths)
		}
	}
}

func TestPreviewHookKeepsTheRowsOfAService(t *testing.T) {
	g := newRRig(t)
	makePreview(t, g.st, "p", "removing")
	g.runner.cfg.Preview = &PreviewHooks{BeforeRemove: func(context.Context, int64) error { return errors.New("no") }}
	g.start(false)
	g.services()
	del, err := g.sched.EnqueuePreviewDelete(context.Background(), previewStep1, jobs.NewDelete{ServiceID: g.svc, Target: "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	if s := g.wait(del.JobID); s != "failed" || g.rows(`SELECT COUNT(*) FROM services`) != 1 {
		t.Fatalf("%s, services %d", s, g.rows(`SELECT COUNT(*) FROM services`))
	}
}

// A build that the preview side refuses fails before the builder is asked.
func TestPreviewHookRefusesABuild(t *testing.T) {
	g := newBuildRig(t)
	sess := seedSession(t, g.svcRig, "sess-hook")
	g.createGit("web", nil)
	q, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web", "commit": previewSHA})
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	g.e.Preview = &PreviewHooks{BeforeBuild: func(context.Context, int64, *build.Request) error {
		asked++
		return errors.New("this preview may not build")
	}}
	_ = g.runJob(q.Job)
	b := must[BuildGetOut](g.svcRig, "builds.get", m{"service": "p/web", "number": 1})
	if asked != 1 || b.Build.Status != "failed" || len(g.fb.reqs) != 0 {
		t.Fatalf("asked %d, %+v, builder got %+v", asked, b.Build, g.fb.reqs)
	}
}
