package deploy

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/autoupdate"
)

// auRig is a service rig whose auto-update hub records alerts and audit rows.
type auRig struct {
	*svcRig
	mu     sync.Mutex
	alerts []autoupdate.Notice
	rows   []audit.Entry
}

func (a *auRig) Append(_ context.Context, e audit.Entry) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rows = append(a.rows, e)
	return int64(len(a.rows)), nil
}

func (a *auRig) notices(kind string) []autoupdate.Notice {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []autoupdate.Notice
	for _, n := range a.alerts {
		if n.Kind == kind {
			out = append(out, n)
		}
	}
	return out
}

func newAURig(t *testing.T) *auRig {
	t.Helper()
	a := &auRig{}
	hub := &autoupdate.Hub{Audit: a, Notify: func(n autoupdate.Notice) { a.mu.Lock(); a.alerts = append(a.alerts, n); a.mu.Unlock() }}
	a.svcRig = newSvcRig(t, func(d *ServiceDeps) { d.AutoUpdate = hub })
	hub.Now = a.clk.Now
	open(t, a.r)
	mustExec(t, a.st, `INSERT INTO users(id, username, scope, created_at) VALUES (1, 'alice', 'admin', 1)`)
	return a
}

func (a *auRig) svc(name, image string, extra m) {
	a.t.Helper()
	in := m{"project": "shop", "name": name, "image_ref": image}
	for k, v := range extra {
		in[k] = v
	}
	must[ServiceChangeOut](a.svcRig, "services.create", in)
}

func (a *auRig) set(name string, in m) (AutoUpdateChangeOut, error) {
	in["service"] = "shop/" + name
	return callAs[AutoUpdateChangeOut](a.svcRig, adminActor(), "services.auto_update_set", in)
}

func invalid(t *testing.T, err error, want string) {
	t.Helper()
	if !errors.Is(err, actions.ErrInvalidInput) || !strings.Contains(err.Error(), want) {
		t.Fatalf("error %v, want invalid input containing %q", err, want)
	}
}

// D2: who can have a policy, with each refusal text.
func TestAutoUpdateRefusals(t *testing.T) {
	g := newAURig(t)
	g.svc("web", "nginx:1.27.3", nil)
	g.svc("floating", "nginx:latest", nil)
	g.svc("bare", "nginx", nil)
	g.svc("one", "postgres:17", nil)
	g.svc("pinned", "nginx@sha256:"+strings.Repeat("a", 64), nil)
	g.svc("bind", "nginx:1.27.3", nil)
	mustExec(t, g.st, `INSERT INTO service_volumes(service_id, kind, host_path, target, read_only, created_at) SELECT id, 'bind', '/srv/x', '/x', 0, 'x' FROM services WHERE name = 'bind'`)
	g.svc("git", "nginx:1.27.3", nil)
	mustExec(t, g.st, `INSERT INTO git_sources(service_id, kind, repo_url, branch, dockerfile, context_dir, created_at, updated_at) SELECT id, 'git', 'https://example.com/a/b.git', 'main', 'Dockerfile', '.', 'x', 'x' FROM services WHERE name = 'git'`)

	for name, want := range map[string]string{
		"floating": "Auto-update needs a version tag such as 1.2.3.",
		"bare":     "Auto-update needs a version tag such as 1.2.3.",
		"pinned":   "Auto-update needs a version tag such as 1.2.3.",
		"bind":     "not available for a service with a bind mount",
		"git":      "Auto-update is for registry images. A git service updates when you push or press Build now.",
	} {
		_, err := g.set(name, m{"level": "patch"})
		invalid(t, err, want)
		got := g.get("shop/" + name).AutoUpdate
		if got == nil || got.Available || !strings.Contains(got.WhyNot, want) || got.Enabled {
			t.Errorf("%s: services.get says %+v", name, got)
		}
	}
	// patch on a 1-part tag is refused with the guidance.
	_, err := g.set("one", m{"level": "patch"})
	invalid(t, err, "The tag 17 moves to new minor versions by itself. Choose Minor and patch, or deploy a full version such as 17.2.")
	if _, err := g.set("one", m{"level": "minor"}); err != nil {
		t.Fatalf("minor on a 1-part tag: %v", err)
	}
	// Bad inputs.
	for _, in := range []m{{"level": "major"}, {"level": "patch", "notify": "shout"}, {"level": "patch", "window": m{"start": 60, "end": 60, "tz": "UTC"}},
		{"level": "patch", "window": m{"start": 60, "end": 120, "tz": "Mars/Base"}}, {"level": "patch", "window": m{"start": 60, "end": 2000, "tz": "UTC"}}} {
		if _, err := g.set("web", in); !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("%v: %v", in, err)
		}
	}
}

func TestAutoUpdateDatabaseNeedsATarget(t *testing.T) {
	g := newAURig(t)
	g.svc("db", "postgres:17.2", nil)
	mustExec(t, g.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) SELECT id, 'postgres', 'app', 'app', 'x' FROM services WHERE name = 'db'`)
	_, err := g.set("db", m{"level": "patch"})
	invalid(t, err, "Set up a backup target in Settings › Backups first")
	mustExec(t, g.st, `INSERT INTO backup_target(id, endpoint, region, bucket, access_key, secret, updated_at) VALUES (1, 'https://s3.example.com', 'r', 'b', 'k', x'00', 'x')`)
	if _, err := g.set("db", m{"level": "patch"}); err != nil {
		t.Fatal(err)
	}
}

func TestAutoUpdateSetReadsBackAndAlertsQuietly(t *testing.T) {
	g := newAURig(t)
	g.svc("web", "nginx:1.27.3", nil)
	off := g.get("shop/web").AutoUpdate
	if off == nil || !off.Available || off.Enabled || strings.Join(off.Levels, ",") != "patch,minor" {
		t.Fatalf("off state: %+v", off)
	}
	out, err := g.set("web", m{"level": "patch", "window": m{"start": 180, "end": 300, "tz": "Europe/Berlin"}})
	if err != nil {
		t.Fatal(err)
	}
	au := out.AutoUpdate
	if !au.Enabled || au.Level != "patch" || au.Window == nil || au.Window.TZ != "Europe/Berlin" || au.ApprovedRepo != "docker.io/library/nginx" || au.Notify != "quiet" || au.SetBy != "user:1" {
		t.Fatalf("policy: %+v", au)
	}
	if got := g.get("shop/web").AutoUpdate; got == nil || !got.Enabled {
		t.Fatalf("services.get after set: %+v", got)
	}
	l := must[ServicesOut](g.svcRig, "services.list", m{})
	if len(l.Services) != 1 || l.Services[0].AutoUpdate == nil || !l.Services[0].AutoUpdate.Enabled {
		t.Fatalf("services.list: %+v", l.Services)
	}
	// Exactly one quiet alert naming the actor, and an audit row with the verdict.
	n := g.notices(autoupdate.AlertKindPolicy)
	if len(n) != 1 || n[0].Loud || !strings.Contains(n[0].Detail, "alice") {
		t.Fatalf("alerts: %+v", n)
	}
	g.mu.Lock()
	row := g.rows[len(g.rows)-1]
	g.mu.Unlock()
	if row.Action != "autoupdate.classified" || !strings.Contains(row.ArgsJSON, `"widens":true`) || !strings.Contains(row.ArgsJSON, "auto_update.on") {
		t.Fatalf("audit row: %+v", row)
	}
	// A narrowing change.
	if _, err := g.set("web", m{"level": "patch", "window": m{"start": 180, "end": 240, "tz": "Europe/Berlin"}, "notify": "loud"}); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	row = g.rows[len(g.rows)-1]
	g.mu.Unlock()
	if !strings.Contains(row.ArgsJSON, `"narrows":true`) || strings.Contains(row.ArgsJSON, `"widens":true`) {
		t.Fatalf("a narrowing change: %s", row.ArgsJSON)
	}
	if got := len(g.notices(autoupdate.AlertKindPolicy)); got != 2 {
		t.Fatalf("%d policy alerts after two changes, want 2", got)
	}
}

// Q1: the on switch and the resume are sensitive; the off switch takes write scope.
func TestAutoUpdateScopes(t *testing.T) {
	g := newAURig(t)
	g.svc("web", "nginx:1.27.3", nil)
	in := m{"service": "shop/web", "level": "patch"}
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Hour))
	_, err := callAs[AutoUpdateChangeOut](g.svcRig, stale, "services.auto_update_set", in)
	var de *actions.DeniedError
	if !errors.As(err, &de) || de.Code != "mfa_required" {
		t.Fatalf("no fresh two-factor: %v", err)
	}
	for _, a := range []actions.Actor{readTok, writeTok, adminTok, actions.MCPActor("9", actions.RoleAdmin), actions.WebhookActor("h", "shop/web")} {
		for name, in := range map[string]m{"services.auto_update_set": in, "services.auto_update_resume": {"service": "shop/web"}} {
			if _, err := callAs[AutoUpdateChangeOut](g.svcRig, a, name, in); !errors.Is(err, actions.ErrDenied) {
				t.Errorf("%s as %s: %v", name, a.Kind(), err)
			}
		}
	}
	if _, err := g.set("web", m{"level": "patch"}); err != nil {
		t.Fatal(err)
	}
	off := m{"service": "shop/web"}
	for _, a := range []actions.Actor{readTok, actions.MCPActor("9", actions.RoleAdmin)} {
		if _, err := callAs[AutoUpdateChangeOut](g.svcRig, a, "services.auto_update_off", off); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("off as %s: %v", a.Kind(), err)
		}
	}
	// A write token may turn it off, with no step-up.
	out, err := callAs[AutoUpdateChangeOut](g.svcRig, writeTok, "services.auto_update_off", off)
	if err != nil || out.AutoUpdate.Enabled {
		t.Fatalf("off with a write token: %v %+v", err, out.AutoUpdate)
	}
	if n := g.notices(autoupdate.AlertKindPolicy); len(n) != 2 || !strings.Contains(n[1].Detail, "token") {
		t.Fatalf("alerts %+v", n)
	}
	// MCP and a read token can read the object.
	for _, a := range []actions.Actor{readTok, actions.MCPActor("9", actions.RoleAdmin)} {
		o, err := callAs[ServiceOut](g.svcRig, a, "services.get", m{"service": "shop/web"})
		if err != nil || o.AutoUpdate == nil || o.AutoUpdate.Level != "patch" {
			t.Fatalf("read as %s: %v %+v", a.Kind(), err, o.AutoUpdate)
		}
	}
	// Off again is a no-op that says so, with no alert.
	out, err = callAs[AutoUpdateChangeOut](g.svcRig, writeTok, "services.auto_update_off", off)
	if err != nil || !strings.Contains(out.Notice, "already off") || len(g.notices(autoupdate.AlertKindPolicy)) != 2 {
		t.Fatalf("off twice: %v %+v", err, out)
	}
}

func TestAutoUpdateResume(t *testing.T) {
	g := newAURig(t)
	g.svc("web", "nginx:1.27.3", nil)
	resume := func(in m) (AutoUpdateChangeOut, error) {
		in["service"] = "shop/web"
		return callAs[AutoUpdateChangeOut](g.svcRig, adminActor(), "services.auto_update_resume", in)
	}
	if _, err := resume(m{}); !errors.Is(err, actions.ErrInvalidInput) {
		t.Fatalf("resume while off: %v", err)
	}
	if _, err := g.set("web", m{"level": "patch"}); err != nil {
		t.Fatal(err)
	}
	if _, err := resume(m{}); !errors.Is(err, actions.ErrInvalidInput) {
		t.Fatalf("resume while not paused: %v", err)
	}
	// A realistic failure: the update to 1.27.4 (pinned by digest) was rolled back, and the
	// next check has already found 1.27.5 under another digest. Only the failed image is
	// skipped, whatever candidate is stored now.
	mustExec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at)
		SELECT 900, service_id, 900, 'auto_update', '{"v":2,"image_ref":"nginx:1.27.4","pin_digest":"sha256:bad","from_ref":"nginx:1.27.3"}', 'failed', 'system', 'system', 'x' FROM auto_update_policies`)
	mustExec(t, g.st, `UPDATE auto_update_policies SET paused_at = 5, paused_reason = '1.27.4 did not pass its health check', candidate_ref = 'docker.io/library/nginx:1.27.5', candidate_digest = 'sha256:new',
		last_from = '1.27.3', last_to = '1.27.4', last_outcome = 'rolled_back', last_at = 5, last_deploy_id = 900`)
	if o := g.get("shop/web").AutoUpdate; !o.Paused || o.PausedReason == "" {
		t.Fatalf("paused state: %+v", o)
	}
	out, err := resume(m{})
	if err != nil || out.AutoUpdate.Paused {
		t.Fatalf("resume: %v %+v", err, out.AutoUpdate)
	}
	var skip string
	if err := g.st.R.QueryRow(`SELECT COALESCE(skip_digest, '') FROM auto_update_policies`).Scan(&skip); err != nil || skip != "sha256:bad" {
		t.Fatalf("skip_digest %q (%v)", skip, err)
	}
	// After a success there is nothing to skip.
	mustExec(t, g.st, `UPDATE auto_update_policies SET paused_at = 5, skip_digest = NULL, last_outcome = 'succeeded'`)
	if _, err := resume(m{}); err != nil {
		t.Fatal(err)
	}
	if err := g.st.R.QueryRow(`SELECT COALESCE(skip_digest, '') FROM auto_update_policies`).Scan(&skip); err != nil || skip != "" {
		t.Fatalf("skip_digest %q after a success (%v)", skip, err)
	}
	// skip_failed false retries it.
	mustExec(t, g.st, `UPDATE auto_update_policies SET paused_at = 5, skip_digest = NULL, last_outcome = 'rolled_back'`)
	f := false
	if _, err := resume(m{"skip_failed": f}); err != nil {
		t.Fatal(err)
	}
	if err := g.st.R.QueryRow(`SELECT COALESCE(skip_digest, '') FROM auto_update_policies`).Scan(&skip); err != nil || skip != "" {
		t.Fatalf("skip_digest %q after skip_failed false (%v)", skip, err)
	}
	g.mu.Lock()
	row := g.rows[len(g.rows)-1]
	g.mu.Unlock()
	if !strings.Contains(row.ArgsJSON, `"resume"`) || !strings.Contains(row.ArgsJSON, `"widens":true`) {
		t.Fatalf("resume verdict: %s", row.ArgsJSON)
	}
}

// The service ref, level and window are validated at the boundary.
func TestAutoUpdateSetsApprovedRepoFromTheImage(t *testing.T) {
	g := newAURig(t)
	g.svc("api", "ghcr.io/acme/api:2.4.1", nil)
	out, err := g.set("api", m{"level": "minor"})
	if err != nil || out.AutoUpdate.ApprovedRepo != "ghcr.io/acme/api" {
		t.Fatalf("%v %+v", err, out.AutoUpdate)
	}
}

// Setting the policy again with no window means "any time": the stored window is cleared.
func TestAutoUpdateSetWithoutWindowClearsIt(t *testing.T) {
	g := newAURig(t)
	g.svc("web", "nginx:1.27.3", nil)
	if _, err := g.set("web", m{"level": "patch", "window": m{"start": 120, "end": 300, "tz": "UTC"}}); err != nil {
		t.Fatal(err)
	}
	if o := g.get("shop/web").AutoUpdate; o.Window == nil {
		t.Fatalf("window not stored: %+v", o)
	}
	if _, err := g.set("web", m{"level": "patch"}); err != nil {
		t.Fatal(err)
	}
	if o := g.get("shop/web").AutoUpdate; o.Window != nil {
		t.Fatalf("window kept: %+v", o.Window)
	}
}

// A policy paused by a guard (the window closed) has no failed image: resuming puts nothing on the skip list.
func TestAutoUpdateResumeAfterAGuardPauseSkipsNothing(t *testing.T) {
	g := newAURig(t)
	g.svc("web", "nginx:1.27.3", nil)
	if _, err := g.set("web", m{"level": "patch"}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at)
		SELECT 901, service_id, 901, 'auto_update', '{"v":2,"image_ref":"nginx:1.27.4","pin_digest":"sha256:pinned","from_ref":"nginx:1.27.3"}', 'cancelled', 'system', 'system', 'x' FROM auto_update_policies`)
	mustExec(t, g.st, `UPDATE auto_update_policies SET paused_at = 5, paused_reason = 'the update window closed before the update started', last_outcome = 'skipped', last_deploy_id = 901, last_at = 5`)
	if _, err := callAs[AutoUpdateChangeOut](g.svcRig, adminActor(), "services.auto_update_resume", m{"service": "shop/web"}); err != nil {
		t.Fatal(err)
	}
	var skip string
	if err := g.st.R.QueryRow(`SELECT COALESCE(skip_digest, '') FROM auto_update_policies`).Scan(&skip); err != nil || skip != "" {
		t.Fatalf("skip_digest %q (%v)", skip, err)
	}
}
