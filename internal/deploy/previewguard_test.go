package deploy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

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
		{"services.update", m{"service": "base-pr-7/web", "container_port": 9999}, true},
		{"services.update", m{"service": "base-pr-7/web", "health": m{"kind": "tcp"}}, true},
		{"services.update", m{"service": "base-pr-7/web", "drain_s": 0}, true},
		{"services.update", m{"service": "base-pr-7/web", "stop_grace_s": 77}, true},
		{"services.update", m{"service": "base-pr-7/web", "strategy": "stop_first", "keep_versions": 2}, false},
		{"services.update", m{"service": "other/web", "container_port": 9999}, false},
		{"services.restart", m{"service": "base-pr-7/web"}, false},
		{"services.delete", m{"service": "base-pr-7/web"}, true},
		{"services.delete", m{"service": "other/web"}, false},
		{"services.remove_login", m{"service": "base-pr-7/web", "username": "a"}, false},
		{"domains.add", m{"service": "base-pr-7/web", "name": "evil.example.net"}, true},
		{"domains.add", m{"service": "other/web", "name": "shop.example.net"}, false},
		{"domains.set_redirect", m{"name": "a.example.net"}, false},
		{"services.env_set", m{"service": "base-pr-7/web"}, false},
		{"services.redeploy", m{"service": "base-pr-7/web"}, false},
		{"backups.run", m{"service": "base-pr-7/web"}, true},
		{"backups.schedule_set", m{"service": "base-pr-7/web"}, true},
		{"backups.restore", m{"service": "base-pr-7/web"}, true},
		{"volumes.backup", m{"service": "base-pr-7/web"}, true},
		{"volumes.schedule_set", m{"service": "base-pr-7/web"}, true},
		{"backups.run", m{"service": "other/web"}, false},
		{"services.files_set", m{"service": "base-pr-7/web"}, false},
		{"services.get", m{"service": "base-pr-7/web"}, false},
	} {
		if err := guardErr(t, st, c.action, c.in); (err != nil) != c.refuse || (err != nil && !errors.Is(err, actions.ErrConflict)) {
			t.Errorf("%s %v: %v", c.action, c.in, err)
		}
	}
	// Only a revoked server lets one service of a preview go by itself (plan 0045).
	there := guardFixture(t, "edge")
	mustExec(t, there, `UPDATE servers SET state = 'revoked', cert_serial = NULL, cert_sha256 = NULL WHERE name = 'edge'`)
	if err := guardErr(t, there, "services.delete", m{"service": "base-pr-7/web", "forget": true}); err != nil {
		t.Error("on a revoked server: ", err)
	}
	// With a copy of a database the last login stays; a second one may go.
	mustExec(t, st, `UPDATE previews SET seed_started_at = 'x'`) // begun, whole or not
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
	del, err := previewDelete(g.st, g.sched, previewStep1, jobs.NewDelete{ServiceID: g.svc, Target: "p/web"})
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

// A fork's preview gets no variable and no file from anybody.
func TestForksPreviewGetsNoVariables(t *testing.T) {
	st := guardFixture(t, "edge")
	mustExec(t, st, `UPDATE preview_settings SET forks = 1, server_name = 'edge'`)
	mustExec(t, st, `UPDATE previews SET fork = 1, approved_sha = head_sha, approved_at = 'x', approved_by = 1`)
	for _, name := range []string{"services.env_set", "services.files_set"} {
		if err := guardErr(t, st, name, map[string]any{"service": "base-pr-7/web"}); !errors.Is(err, actions.ErrConflict) {
			t.Errorf("%s: %v", name, err)
		}
		if err := guardErr(t, st, name, map[string]any{"service": "other/web"}); err != nil && strings.Contains(err.Error(), "fork's code") {
			t.Errorf("%s on another app: %v", name, err)
		}
	}
}

// The base domain of previews counts from the approval of a fork, before any name exists.
func TestNoNameBesideAnApprovedForksDomain(t *testing.T) {
	st := guardFixture(t, "edge")
	mustExec(t, st, `UPDATE preview_settings SET forks = 1, server_name = 'edge', base_domain = 'preview.example.org'`)
	mustExec(t, st, `UPDATE previews SET fork = 1, state = 'waiting', project_id = NULL`)
	add := func() error {
		return guardErr(t, st, "panel.set_domain", map[string]any{"domain": "panel.example.org"})
	}
	if err := add(); err != nil {
		t.Errorf("nobody approved it: %v", err)
	}
	mustExec(t, st, `UPDATE previews SET approved_sha = head_sha, approved_at = 'x', approved_by = 1`)
	if err := add(); !errors.Is(err, actions.ErrConflict) {
		t.Errorf("approved: %v", err)
	}
}

func TestNoTemplateIntoAProjectWithPreviews(t *testing.T) {
	st := guardFixture(t)
	install := func(project string) error {
		return guardErr(t, st, "templates.install", map[string]any{"template": "wordpress", "project": project})
	}
	if err := install("base"); !errors.Is(err, actions.ErrConflict) {
		t.Errorf("previews on: %v", err)
	}
	if err := install("other"); err != nil {
		t.Errorf("no previews: %v", err)
	}
	mustExec(t, st, `UPDATE preview_settings SET enabled = 0`)
	if err := install("base"); err != nil {
		t.Errorf("previews off: %v", err)
	}
}

// Without its hook a preview still pulls with no stored credential.
func TestPreviewPullsWithoutACredentialWhenNotWired(t *testing.T) {
	for _, preview := range []bool{false, true} {
		g := newRRig(t)
		g.runner.cfg.Registries = oneCredential{}
		if preview {
			makePreview(t, g.st, "p", "active")
		}
		g.start(false)
		_, job := g.deploy(g.svc)
		g.wait(job)
		want := "secret-auth"
		if preview {
			want = ""
		}
		if len(g.ops.pullAuths) != 1 || g.ops.pullAuths[0] != want {
			t.Errorf("preview=%v: pulled with %q", preview, g.ops.pullAuths)
		}
	}
}

// The last login of a preview with a database copy stays also for a removal that the guard
// let through, with open_site or without.
func TestPreviewLastLoginIsCountedInTheRemoval(t *testing.T) {
	g := newSvcRig(t)
	if _, err := callAs[ServiceChangeOut](g, adminTok, "services.create", m{"project": "p", "name": "web", "image_ref": "nginx:1", "container_port": 80}); err != nil {
		t.Fatal(err)
	}
	if _, err := callAs[SiteChangeOut](g, adminTok, "services.set_login", m{"service": "p/web", "username": "a", "password": "correct horse battery staple"}); err != nil {
		t.Fatal(err)
	}
	makePreview(t, g.st, "p", "active")
	mustExec(t, g.st, `UPDATE previews SET seed_started_at = 'x'`)
	if _, err := callAs[SiteChangeOut](g, adminTok, "services.remove_login", m{"service": "p/web", "username": "a", "open_site": true}); !errors.Is(err, actions.ErrConflict) {
		t.Fatalf("%v", err)
	}
}

// A fact that stops being true while a preview's delete waits for the service's lock stops
// it before anything of the service is touched.
func TestPreviewDeleteAsksAgainAfterTheLock(t *testing.T) {
	g := newRRig(t)
	makePreview(t, g.st, "p", "removing")
	g.start(false)
	g.services()
	unlock, err := g.runner.cfg.Locks.Lock(context.Background(), g.svc)
	if err != nil {
		t.Fatal(err)
	}
	del, err := previewDelete(g.st, g.sched, previewStep1, jobs.NewDelete{ServiceID: g.svc, Target: "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	// The run has passed its first check once it is waiting for the lock.
	deadline := time.Now().Add(10 * time.Second)
	for g.auditRows(`action = 'previews.remove_closed'`) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	mustExec(t, g.st, `UPDATE previews SET state = 'active'`)
	unlock()
	if s := g.wait(del.JobID); s != jobs.StateFailed {
		t.Fatalf("job %s", s)
	}
	if n := g.ops.names(); len(n) != 0 || g.rows(`SELECT COUNT(*) FROM services`) != 1 {
		t.Errorf("something of the service was touched: %v", n)
	}
}

func TestPreviewBuildWithoutItsHookFails(t *testing.T) {
	g := newBuildRig(t)
	g.createGit("web", nil)
	mustExec(t, g.st, `DELETE FROM jobs; DELETE FROM builds`)
	makePreview(t, g.st, "p", "creating")
	sched := g.e.Jobs.(*jobs.Scheduler)
	var service int64
	if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'web'`).Scan(&service); err != nil {
		t.Fatal(err)
	}
	b, err := previewBuildJob(g.st, sched, previewStep1, jobs.NewBuild{ServiceID: service, Ref: "topic", Trigger: jobs.TriggerWebhook, TimeoutS: 1800})
	if err != nil {
		t.Fatal(err)
	}
	j, err := jobs.NewStore(g.st, nil).Get(context.Background(), b.JobID)
	if err != nil {
		t.Fatal(err)
	}
	err = g.e.PreviewBuild(context.Background(), actions.Call{}, j)
	if err == nil || !strings.Contains(err.Error(), "not wired") || len(g.fb.reqs) != 0 {
		t.Fatalf("%v, builder got %d requests", err, len(g.fb.reqs))
	}
}

// A redeploy brings a preview's container back; a saved setting says what becomes of it.
func TestPreviewSettingsSayTheyAreOverwritten(t *testing.T) {
	g := newSvcRig(t)
	if _, err := callAs[ServiceChangeOut](g, adminTok, "services.create", m{"project": "p", "name": "web", "image_ref": "nginx:1", "container_port": 80}); err != nil {
		t.Fatal(err)
	}
	id := int64(countRows(t, g.st, "services"))
	if got := savedText(context.Background(), g.st.R, id, "as usual"); got != "as usual" {
		t.Errorf("no preview: %q", got)
	}
	makePreview(t, g.st, "p", "active")
	if got := savedText(context.Background(), g.st.R, id, "as usual"); !strings.Contains(got, "overwrites") {
		t.Errorf("a preview: %q", got)
	}
	out, err := callAs[ServiceChangeOut](g, adminActor(), "services.set_command", m{"service": "p/web", "command": []string{"serve"}})
	if err != nil || !strings.Contains(out.Notice, "overwrites") {
		t.Errorf("%q %v", out.Notice, err)
	}
}

// A job cancelled while queued runs no more, so previews are told by the cancel itself.
func TestCancelOfAQueuedBuildIsTold(t *testing.T) {
	g := newBuildRig(t)
	g.createGit("web", nil)
	var told []jobs.Job
	g.e.Preview = &PreviewHooks{JobDone: func(j jobs.Job) { told = append(told, j) }}
	sess := seedSession(t, g.svcRig, "sess-e")
	q, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	must[BuildCancelOut](g.svcRig, "builds.cancel", m{"service": "p/web", "number": q.Build})
	if len(told) != 1 || told[0].ID != q.Job || told[0].State != jobs.StateCancelled {
		t.Errorf("%+v", told)
	}
	// Also told when the person who cancelled has left by then.
	left, cancel := context.WithCancel(context.Background())
	cancel()
	g.e.cancelled(left, q.Job)
	if len(told) != 2 {
		t.Errorf("a request that ended: %+v", told)
	}
}

func TestCancelOfAQueuedDeployIsTold(t *testing.T) {
	var told []jobs.Job
	g := newSvcRig(t, withJobs, func(d *ServiceDeps) {
		d.Builds = &BuildEngine{DB: d.DB, Preview: &PreviewHooks{JobDone: func(j jobs.Job) { told = append(told, j) }}}
	})
	g.create("p", "web", nil)
	sess := seedSession(t, g, "sess-a")
	q, err := callAs[DeployOut](g, sess, "services.deploy", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callAs[CancelOut](g, writeTok, "deploys.cancel", m{"service": "p/web", "number": q.Deploy}); err != nil {
		t.Fatal(err)
	}
	if len(told) != 1 || told[0].State != jobs.StateCancelled {
		t.Errorf("%+v", told)
	}
}

// What should follow a build never turns into an ordinary deploy.
func TestBuildWithANextQueuesNoDeploy(t *testing.T) {
	g := newBuildRig(t)
	g.createGit("web", nil)
	sess := seedSession(t, g.svcRig, "sess-n")
	q, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `UPDATE jobs SET payload_json = json_set(payload_json, '$.next', json('{"kind":"move","id":7}'))`)
	before := countRows(t, g.st, "deploys")
	err = g.runJob(q.Job)
	if err == nil || !strings.Contains(err.Error(), "what follows this build") || countRows(t, g.st, "deploys") != before {
		t.Fatalf("%v, %d deploys", err, countRows(t, g.st, "deploys"))
	}
}

// A redeploy brings nothing back to a preview that is ending, and cannot throw away the deploy
// of one that is being made.
func TestPreviewRedeployByState(t *testing.T) {
	st := guardFixture(t)
	for state, refused := range map[string]bool{
		"waiting": false, "creating": true, "active": false, "failed": false, "limit": true, "removing": true,
	} {
		mustExec(t, st, `UPDATE previews SET state = '`+state+`'`)
		err := guardErr(t, st, "services.redeploy", map[string]any{"service": "base-pr-7/web"})
		if errors.Is(err, actions.ErrConflict) != refused || !refused && err != nil {
			t.Errorf("%s: %v", state, err)
		}
		if err := guardErr(t, st, "services.redeploy", map[string]any{"service": "other/web"}); err != nil {
			t.Errorf("%s, another app: %v", state, err)
		}
	}
}

// A preview adopts nothing (plan 0044 beside plan 0045).
func TestNothingIsAdoptedIntoAPreview(t *testing.T) {
	st := guardFixture(t)
	var preview string
	if err := st.R.QueryRow(`SELECT p.name FROM previews v JOIN projects p ON p.id = v.project_id LIMIT 1`).Scan(&preview); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"adopt.plan", "adopt.start", "adopt.go_back", "adopt.close", "jobs.run_adopt"} {
		if err := previewGuard(context.Background(), st.R, action, map[string]any{"project": preview}); !errors.Is(err, actions.ErrConflict) {
			t.Errorf("%s: %v", action, err)
		}
		if err := previewGuard(context.Background(), st.R, action, map[string]any{"project": "shop"}); err != nil {
			t.Errorf("%s of another project: %v", action, err)
		}
	}
}
