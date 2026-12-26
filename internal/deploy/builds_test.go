package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// fakeBuilder is the BuildRunner: it writes output (with a planted token) and
// returns res or err.
type fakeBuilder struct {
	mu   sync.Mutex
	reqs []build.Request
	out  string
	res  build.Result
	err  error
	// ClearCache's answer.
	cleared  bool
	clearErr error
	// during runs while the build runs, after it has read its source.
	during func()
	// send takes an image through the request's sink, as a real build for another server does.
	send bool
	// file is the serverdock.toml of the repository (nil: none).
	file []byte
}

func (f *fakeBuilder) Run(ctx context.Context, req build.Request, log *build.LogBuffer, onStage func(string)) (build.Result, error) {
	if req.Config != nil {
		onStage(build.StageConfig)
		if err := req.Config.Use(f.file, f.file != nil, &req); err != nil {
			return build.Result{}, &build.Failure{Code: build.CodeConfig, Msg: err.Error()}
		}
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()
	onStage(build.StageBuild)
	if f.during != nil {
		f.during()
	}
	if f.send && req.Sink != nil {
		if _, err := req.Sink(ctx, bytes.NewReader(sendArchive(req.Tag, req.Tag, "", layerTar(10)))); err != nil {
			return build.Result{}, err
		}
	}
	if req.Commit == "" {
		log.WatchBranch(req.Ref) // as the real builder does
	}
	_, _ = log.Write([]byte(f.out))
	if f.err != nil {
		return build.Result{}, f.err
	}
	r := f.res
	r.Tag = req.Tag
	return r, nil
}

func (f *fakeBuilder) ClearCache(context.Context) (bool, error) { return f.cleared, f.clearErr }

type buildRig struct {
	*svcRig
	e   *BuildEngine
	fb  *fakeBuilder
	inv *actions.SystemInvoker
	box *secretbox.Box
}

func newBuildRig(t *testing.T, more ...func(*ServiceDeps)) *buildRig {
	t.Helper()
	box, err := secretbox.New(bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatal(err)
	}
	fb := &fakeBuilder{res: build.Result{ImageID: "sha256:" + strings.Repeat("b", 64)}}
	var e *BuildEngine
	g := newSvcRig(t, withJobs, func(d *ServiceDeps) {
		sched := d.Jobs.(*jobs.Scheduler)
		e = &BuildEngine{DB: d.DB, Box: box, Jobs: sched, Builder: fb, Refresh: &fakeRefresh{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
		d.Builds = e
		d.Box = box
		for _, f := range more {
			f(d)
		}
	})
	b := &buildRig{svcRig: g, e: e, fb: fb, box: box}
	b.inv = g.reg.SystemInvoker()
	e.Inv = b.inv
	return b
}

func (b *buildRig) createGit(name string, extra m) ServiceChangeOut {
	b.t.Helper()
	in := m{"project": "p", "name": name, "container_port": 80, "git": m{"repo_url": "https://github.com/acme/app.git", "branch": "main"}}
	for k, v := range extra {
		in[k] = v
	}
	return must[ServiceChangeOut](b.svcRig, "services.create", in)
}

// runJob runs a queued build job the way the scheduler would.
func (b *buildRig) runJob(id int64) error {
	b.t.Helper()
	j, err := jobs.NewStore(b.st, nil).Get(context.Background(), id)
	if err != nil {
		b.t.Fatal(err)
	}
	return b.e.Run(context.Background(), j)
}

func TestGitServiceCreateQueuesABuildAndRefusesPlainDeploys(t *testing.T) {
	g := newBuildRig(t)
	sess := seedSession(t, g.svcRig, "sess-b")
	out, err := callAs[ServiceChangeOut](g.svcRig, sess, "services.create", m{"project": "p", "name": "web", "container_port": 80, "deploy": true,
		"git": m{"repo_url": "https://github.com/acme/app.git", "branch": "main", "dockerfile": "docker/Dockerfile", "context_dir": "svc/"}})
	if err != nil {
		t.Fatal(err)
	}
	if out.Build == nil || out.Build.Build != 1 || out.Build.Status != "queued" || out.Deploy != nil {
		t.Fatalf("%+v", out)
	}
	s := g.get("p/web")
	if s.Git == nil || s.Git.Kind != "git" || s.Git.Branch != "main" || s.Git.Dockerfile != "docker/Dockerfile" || s.Git.ContextDir != "svc" || !s.Git.AutoDeploy {
		t.Fatalf("git %+v", s.Git)
	}
	if !strings.HasPrefix(s.ImageRef, build.ImageHost+"/") {
		t.Fatalf("image_ref %q", s.ImageRef)
	}
	// Plain deploys and image changes are refused on a git service.
	if _, err := callAs[DeployOut](g.svcRig, sess, "services.deploy", m{"service": "p/web"}); err == nil || !strings.Contains(err.Error(), "builds.start") {
		t.Fatalf("deploy: %v", err)
	}
	if _, err := callAs[ServiceChangeOut](g.svcRig, sess, "services.update", m{"service": "p/web", "image_ref": "nginx:1"}); err == nil {
		t.Fatal("an image change was accepted on a git service")
	}
	// The reserved image host cannot be set by hand.
	if _, err := callAs[ServiceChangeOut](g.svcRig, adminActor(), "services.set_source", m{"service": "p/web", "image_ref": build.ImageHost + "/s1:b1"}); err == nil {
		t.Fatal("the reserved image host was accepted")
	}
	// set_source switches back to an image and drops the git source.
	must[ServiceChangeOut](g.svcRig, "services.set_source", m{"service": "p/web", "image_ref": "nginx:1.27"})
	if s := g.get("p/web"); s.Git != nil {
		t.Fatal("the git source survived set_source")
	}
	// Bad git input is refused before anything is written.
	for _, bad := range []m{
		{"repo_url": "http://github.com/a/b", "branch": "main"},
		{"repo_url": "https://user:tok@github.com/a/b", "branch": "main"},
		{"repo_url": "https://github.com/a/b", "branch": "--upload-pack=x"},
		{"repo_url": "https://github.com/a/b", "branch": "main", "dockerfile": "../x"},
		{"repo_url": "https://10.0.0.1/a/b", "branch": "main"},
		{"repo_url": "https://gitlab.com/a/b", "branch": "main", "github": true},
	} {
		if _, err := callAs[ServiceChangeOut](g.svcRig, adminActor(), "services.create", m{"project": "p", "name": "bad", "git": bad}); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	if _, err := callAs[ServiceChangeOut](g.svcRig, adminActor(), "services.create", m{"project": "p", "name": "bad", "image_ref": "nginx", "git": m{"repo_url": "https://github.com/a/b", "branch": "main"}}); err == nil {
		t.Error("image_ref with git accepted")
	}
}

// A successful build queues a normal deploy pinned to the built image id: the M3a
// "image present, not pulled" path; the service's image_ref becomes the tag.
func TestBuildQueuesADeployPinnedToTheImage(t *testing.T) {
	g := newBuildRig(t)
	sess := seedSession(t, g.svcRig, "sess-c")
	g.createGit("web", nil)
	commit := strings.Repeat("f", 40)
	q, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web", "commit": commit})
	if err != nil {
		t.Fatal(err)
	}
	g.fb.out = "#1 step one\n#2 DONE\n"
	if err := g.runJob(q.Job); err != nil {
		t.Fatal(err)
	}
	b := must[BuildGetOut](g.svcRig, "builds.get", m{"service": "p/web", "number": 1})
	if b.Build.Status != "succeeded" || b.Build.Deploy == nil || *b.Build.Deploy != 1 || b.Build.ImageTag != build.ImageTag(1, 1) || b.Cancellable {
		t.Fatalf("%+v", b)
	}
	var snap, kind string
	if err := g.st.R.QueryRow(`SELECT d.snapshot_json, j.actor_kind FROM deploys d JOIN jobs j ON j.id = d.job_id WHERE d.number = 1`).Scan(&snap, &kind); err != nil {
		t.Fatal(err)
	}
	s, err := ParseSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}
	if s.ImageID != g.fb.res.ImageID || s.ImageRef != build.ImageTag(1, 1) || kind != "user" || s.Commit != commit {
		t.Fatalf("snapshot %+v kind %s", s, kind)
	}
	if got := g.get("p/web").ImageRef; got != build.ImageTag(1, 1) {
		t.Fatalf("image_ref %q", got)
	}
	lg := must[BuildLogOut](g.svcRig, "builds.log", m{"service": "p/web", "number": 1})
	if !strings.Contains(lg.Text, "#2 DONE") || lg.Live || !lg.Kept {
		t.Fatalf("log %+v", lg)
	}
	// The request the builder got: the source's settings and the build's tag.
	r := g.fb.reqs[0]
	if r.Repo.URL != "https://github.com/acme/app.git" || r.Ref != "main" || r.Commit != commit || r.Dockerfile != "Dockerfile" || r.Token != "" {
		t.Fatalf("%+v", r)
	}
}

// B8: a manual build (a branch, no commit) records the commit BuildKit resolved the
// branch to, on the build and on the deploy it queues; a failed build keeps it too.
func TestManualBuildRecordsTheResolvedCommit(t *testing.T) {
	g := newBuildRig(t)
	sess := seedSession(t, g.svcRig, "sess-m")
	g.createGit("web", nil)
	sha := strings.Repeat("c", 40)
	q, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	g.fb.res.Commit = sha
	if err := g.runJob(q.Job); err != nil {
		t.Fatal(err)
	}
	b := must[BuildGetOut](g.svcRig, "builds.get", m{"service": "p/web", "number": 1})
	if b.Build.Commit != sha {
		t.Fatalf("commit %q", b.Build.Commit)
	}
	var snap string
	if err := g.st.R.QueryRow(`SELECT snapshot_json FROM deploys WHERE number = 1`).Scan(&snap); err != nil {
		t.Fatal(err)
	}
	if s, err := ParseSnapshot(snap); err != nil || s.Commit != sha {
		t.Fatalf("snapshot %+v %v", s, err)
	}
	// A failed build: the commit comes from the log's git source step.
	g.fb.res.Commit = ""
	g.fb.err = &build.Failure{Code: build.CodeBuild, Msg: "the build failed"}
	other := strings.Repeat("d", 40)
	g.fb.out = "#1 [internal] load git source https://github.com/acme/app.git#main\n#1 0.4 " + other + "\trefs/heads/main\n#1 DONE\n"
	q, err = callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	_ = g.runJob(q.Job)
	b = must[BuildGetOut](g.svcRig, "builds.get", m{"service": "p/web", "number": 2})
	if b.Build.Status != "failed" || b.Build.Commit != other {
		t.Fatalf("%+v", b.Build)
	}
}

// A private repository's token is sealed, reaches only the builder, and never
// appears in the stored log, the reason or the database in clear.
func TestBuildWithATokenNeverKeepsItInClear(t *testing.T) {
	g := newBuildRig(t)
	const tok = "glpat-SENTINEL-TOKEN-0123456789"
	tk := must[GitTokenOut](g.svcRig, "git_tokens.set", m{"name": "ci", "host": "gitlab.example.com:8443", "username": "deploy-bot", "token": tok})
	if !tk.HasToken || tk.Host != "gitlab.example.com:8443" {
		t.Fatalf("%+v", tk)
	}
	// A token is attached only by services.set_git_source (fresh 2FA, no API tokens), and only for its own host.
	if _, err := callAs[ServiceChangeOut](g.svcRig, adminActor(), "services.create", m{"project": "p", "name": "x",
		"git": m{"repo_url": "https://gitlab.example.com:8443/g/app.git", "branch": "main", "credential": "ci"}}); err == nil {
		t.Fatal("services.create attached a stored token")
	}
	must[ServiceChangeOut](g.svcRig, "services.create", m{"project": "p", "name": "web",
		"git": m{"repo_url": "https://gitlab.example.com:8443/g/app.git", "branch": "main"}})
	if _, err := callAs[ServiceChangeOut](g.svcRig, adminActor(), "services.set_git_source", m{"service": "p/web",
		"git": m{"repo_url": "https://github.com/a/b", "branch": "main", "credential": "ci"}}); err == nil {
		t.Fatal("a token was bound to another host")
	}
	if _, err := callAs[ServiceChangeOut](g.svcRig, adminTok, "services.set_git_source", m{"service": "p/web",
		"git": m{"repo_url": "https://gitlab.example.com:8443/g/app.git", "branch": "main", "credential": "ci"}}); !errors.Is(err, actions.ErrDenied) {
		t.Fatal("an API token attached a stored git token")
	}
	must[ServiceChangeOut](g.svcRig, "services.set_git_source", m{"service": "p/web",
		"git": m{"repo_url": "https://gitlab.example.com:8443/g/app.git", "branch": "main", "credential": "ci"}})
	sess := seedSession(t, g.svcRig, "sess-d")
	q, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	g.fb.out = "fetching https://deploy-bot:" + tok + "@gitlab.example.com:8443/g/app.git\nAuthorization: basic ZGVwbG95LWJvdDp0b2tlbg==\n"
	g.fb.err = &build.Failure{Code: build.CodeBuild, Msg: "the build failed: token " + tok + " rejected"}
	if err := g.runJob(q.Job); err == nil {
		t.Fatal("a failed build's job succeeded")
	}
	if r := g.fb.reqs[0]; r.Token != tok || r.Username != "deploy-bot" {
		t.Fatalf("the builder did not get the credential: %+v", r.Username)
	}
	b := must[BuildGetOut](g.svcRig, "builds.get", m{"service": "p/web", "number": 1})
	if b.Build.Status != "failed" || strings.Contains(b.Build.Reason, tok) {
		t.Fatalf("%+v", b.Build)
	}
	lg := must[BuildLogOut](g.svcRig, "builds.log", m{"service": "p/web", "number": 1})
	if strings.Contains(lg.Text, tok) || strings.Contains(lg.Text, "ZGVwbG95LWJvdDp0b2tlbg==") {
		t.Fatalf("the log keeps a secret: %q", lg.Text)
	}
	// Nothing in the database holds the token in clear, and the list never returns it.
	for _, q := range []string{`SELECT COALESCE(GROUP_CONCAT(log), '') FROM build_logs`, `SELECT COALESCE(GROUP_CONCAT(reason), '') FROM builds`,
		`SELECT COALESCE(GROUP_CONCAT(args_json), '') FROM audit_log`, `SELECT COALESCE(GROUP_CONCAT(CAST(token AS TEXT)), '') FROM git_credentials`} {
		var s string
		if err := g.st.R.QueryRow(q).Scan(&s); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(s, tok) {
			t.Fatalf("%s holds the token", q)
		}
	}
	list := must[GitTokensOut](g.svcRig, "git_tokens.list", m{})
	raw, _ := json.Marshal(list)
	if strings.Contains(string(raw), tok) || len(list.Tokens) != 1 || list.Tokens[0].UsedBy != 1 {
		t.Fatalf("%s", raw)
	}
	if _, err := callAs[GitTokenNameIn](g.svcRig, adminActor(), "git_tokens.delete", m{"name": "ci"}); err == nil {
		t.Fatal("a token in use was deleted")
	}
	// A token that only the previews of a project use stays too, and says whose it is.
	must[ServiceChangeOut](g.svcRig, "services.set_git_source", m{"service": "p/web",
		"git": m{"repo_url": "https://gitlab.example.com:8443/g/app.git", "branch": "main"}})
	mustExec(t, g.st, `INSERT INTO preview_settings(project_id, provider, repo_url, base_domain, status_credential_id, created_at, updated_at)
		SELECT id, 'gitlab', 'https://gitlab.example.com:8443/g/app.git', 'preview.example.org', (SELECT id FROM git_credentials WHERE name = 'ci'), 'x', 'x' FROM projects WHERE name = 'p'`)
	if _, err := callAs[GitTokenNameIn](g.svcRig, adminActor(), "git_tokens.delete", m{"name": "ci"}); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "the previews of p use this token") {
		t.Errorf("a token of previews: %v", err)
	}
}

// The webhook actor can run builds.start for its bound service only, and nothing else.
func TestWebhookActorCannotBuildAnotherService(t *testing.T) {
	g := newBuildRig(t)
	g.createGit("a", nil)
	g.createGit("b", nil)
	hook := actions.WebhookActor("hook:0123456789abcdef01234567", "p/a")
	if _, err := callAs[BuildStartOut](g.svcRig, hook, "builds.start", m{"service": "p/b"}); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("another service: %v", err)
	}
	out, err := callAs[BuildStartOut](g.svcRig, hook, "builds.start", m{"service": "p/a", "commit": strings.Repeat("c", 40)})
	if err != nil || out.Status != "queued" {
		t.Fatalf("%+v %v", out, err)
	}
	var trig, actorKind string
	if err := g.st.R.QueryRow(`SELECT trigger, actor_kind FROM builds WHERE job_id = ?`, out.Job).Scan(&trig, &actorKind); err != nil || trig != "webhook" || actorKind != "webhook" {
		t.Fatalf("%s %s %v", trig, actorKind, err)
	}
	// The same commit again (a replayed delivery) queues nothing.
	again, err := callAs[BuildStartOut](g.svcRig, hook, "builds.start", m{"service": "p/a", "commit": strings.Repeat("c", 40)})
	if err != nil || again.Status != "duplicate" || again.Build != out.Build {
		t.Fatalf("%+v %v", again, err)
	}
	for name, body := range map[string]string{
		"services.deploy":         `{"service":"p/a"}`,
		"builds.cancel":           `{"service":"p/a","number":1}`,
		"services.set_git_source": `{"service":"p/a","git":{"repo_url":"https://github.com/acme/app.git","branch":"main"}}`,
		"webhooks.create":         `{"service":"p/a"}`,
		"services.delete":         `{"service":"p/a"}`,
		"builds.list":             `{"service":"p/a"}`,
	} {
		if err := g.reg.Authorize(context.Background(), hook, name, json.RawMessage(body), actions.Options{Confirm: "p/a"}); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s allowed for a webhook: %v", name, err)
		}
	}
	// Automatic builds off: a webhook is refused, a user is not.
	must[ServiceChangeOut](g.svcRig, "services.set_git_source", m{"service": "p/a", "git": m{"repo_url": "https://github.com/acme/app.git", "branch": "main", "auto_deploy": false}})
	if _, err := callAs[BuildStartOut](g.svcRig, hook, "builds.start", m{"service": "p/a"}); err == nil {
		t.Fatal("a webhook built with automatic builds off")
	}
}

// A deploy a webhook queued (through its build) runs only as that webhook, on its
// bound service: jobs.run_deploy targets the service for a webhook actor.
func TestWebhookOwnedDeployRunsOnlyOnTheBoundService(t *testing.T) {
	h := newHookRig(t)
	st := h.r.cfg.DB
	a := addService(t, st, "a")
	b := addService(t, st, "b")
	mk := func(svc int64) int64 {
		res, err := st.W.Exec(`INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
			VALUES ('deploy', ?, 'running', 'webhook', 'hook:x', 'x', 'x', '{}', 'x', 60, 'x')`, jobs.LockKey(svc))
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		mustExec(t, st, `INSERT INTO deploys(service_id, number, job_id, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (?, 1, ?, 'deploy', '{}', 'running', 'webhook', 'hook:x', 'x')`, svc, id)
		return id
	}
	ja, jb := mk(a), mk(b)
	var ref string
	if err := st.R.QueryRow(`SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, a).Scan(&ref); err != nil {
		t.Fatal(err)
	}
	hook := actions.WebhookActor("hook:x", ref)
	inv := h.r.cfg.Inv
	run := func(job int64, service string) error {
		in, _ := json.Marshal(RunDeployIn{Job: job, Service: service})
		_, err := inv.InvokeAs(context.Background(), hook, "jobs.run_deploy", in, actions.Options{})
		return err
	}
	if err := run(ja, ref); err != nil {
		t.Fatalf("bound service: %v", err)
	}
	if err := run(jb, ref); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("another service's deploy ran: %v", err)
	}
	if err := run(ja, ""); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("a webhook ran a deploy without its service target: %v", err)
	}
	if len(h.execs) != 1 || h.execs[0].job != ja {
		t.Fatalf("execs %+v", h.execs)
	}
}

// webhooks.create shows the secret once, needs fresh 2FA and refuses tokens;
// webhooks.get never returns it.
func TestWebhookSecretShownOnce(t *testing.T) {
	g := newBuildRig(t)
	g.createGit("web", nil)
	if _, err := callAs[WebhookCreateOut](g.svcRig, adminTok, "webhooks.create", m{"service": "p/web"}); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("token: %v", err)
	}
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute))
	if _, err := callAs[WebhookCreateOut](g.svcRig, stale, "webhooks.create", m{"service": "p/web"}); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("stale session: %v", err)
	}
	c := must[WebhookCreateOut](g.svcRig, "webhooks.create", m{"service": "p/web"})
	if !strings.HasPrefix(c.Secret, "sdwh_") || !strings.HasPrefix(c.Path, "/api/v1/hooks/") {
		t.Fatalf("%+v", c)
	}
	got := must[WebhookOut](g.svcRig, "webhooks.get", m{"service": "p/web"})
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), c.Secret) || !got.Exists || got.Path != c.Path {
		t.Fatalf("%s", raw)
	}
	var argsAll string
	_ = g.st.R.QueryRow(`SELECT COALESCE(GROUP_CONCAT(args_json), '') || COALESCE(GROUP_CONCAT(error), '') FROM audit_log`).Scan(&argsAll)
	if strings.Contains(argsAll, c.Secret) {
		t.Fatal("the audit trail holds the webhook secret")
	}
	// Replacing it changes the path (the old URL stops at once).
	c2 := must[WebhookCreateOut](g.svcRig, "webhooks.create", m{"service": "p/web"})
	if c2.Path == c.Path || c2.Secret == c.Secret {
		t.Fatal("not replaced")
	}
}

// Build settings: validated and stored; concurrency is a cap of 1 (long jobs share one
// slot), so 2 is refused.
func TestBuildSettingsRoundTrip(t *testing.T) {
	g := newBuildRig(t)
	got := must[BuildSettingsOut](g.svcRig, "builds.settings_get", m{})
	if got.Settings != build.Defaults() || got.Image != build.BuildKitImage {
		t.Fatalf("%+v", got)
	}
	if _, err := callAs[BuildSettingsOut](g.svcRig, adminActor(), "builds.settings_set", m{"memory_mb": 2048, "cpus_milli": 1500, "cache_mb": 4096, "concurrency": 2, "timeout_s": 900}); err == nil {
		t.Fatal("concurrency 2 accepted")
	}
	set := must[BuildSettingsOut](g.svcRig, "builds.settings_set", m{"memory_mb": 2048, "cpus_milli": 1500, "cache_mb": 4096, "concurrency": 1, "timeout_s": 900})
	if set.Settings.MemoryMB != 2048 || set.Settings.Concurrency != 1 {
		t.Fatalf("%+v", set)
	}
	if again := must[BuildSettingsOut](g.svcRig, "builds.settings_get", m{}); again.Settings != set.Settings {
		t.Fatalf("%+v", again)
	}
	if _, err := callAs[BuildSettingsOut](g.svcRig, adminActor(), "builds.settings_set", m{"memory_mb": 64, "cpus_milli": 1000, "cache_mb": 4096, "concurrency": 1, "timeout_s": 900}); err == nil {
		t.Fatal("64 MB accepted")
	}
	if _, err := callAs[BuildSettingsOut](g.svcRig, writeTok, "builds.settings_set", m{"memory_mb": 1024, "cpus_milli": 1000, "cache_mb": 4096, "concurrency": 1, "timeout_s": 900}); !errors.Is(err, actions.ErrDenied) {
		t.Fatal("a write token changed the build limits")
	}
}

// Cancel: a queued build ends cancelled; a finished one is a conflict.
func TestBuildCancel(t *testing.T) {
	g := newBuildRig(t)
	g.createGit("web", nil)
	sess := seedSession(t, g.svcRig, "sess-e")
	q, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	c := must[BuildCancelOut](g.svcRig, "builds.cancel", m{"service": "p/web", "number": q.Build})
	if c.Status != "cancelled" {
		t.Fatalf("%+v", c)
	}
	if _, err := callAs[BuildCancelOut](g.svcRig, adminActor(), "builds.cancel", m{"service": "p/web", "number": q.Build}); err == nil {
		t.Fatal("a finished build was cancelled again")
	}
	if _, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/nope"}); err == nil {
		t.Fatal("a missing service built")
	}
}

var _ = audit.New

// A build cut off by a restart ends failed at the next start (the boot pass), and its
// job is settled, so the service's lock is free.
func TestInterruptedBuildEndsFailedAtBoot(t *testing.T) {
	g := newBuildRig(t)
	g.createGit("web", nil)
	sess := seedSession(t, g.svcRig, "sess-f")
	q, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `UPDATE jobs SET state = 'running', boot_id = 'old' WHERE id = ?`, q.Job)
	mustExec(t, g.st, `UPDATE builds SET status = 'running' WHERE job_id = ?`, q.Job)
	n, err := ResolveInterrupted(context.Background(), g.st, "new", time.Now(), nil)
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	b := must[BuildGetOut](g.svcRig, "builds.get", m{"service": "p/web", "number": q.Build})
	if b.Build.Status != "failed" || b.Build.ReasonCode != "interrupted" {
		t.Fatalf("%+v", b.Build)
	}
}

// A build stores the source it was built from, as it read it: an edit while it runs changes the
// service's source, not what was built.
func TestABuildRecordsTheSourceItWasBuiltFrom(t *testing.T) {
	g := newBuildRig(t)
	sess := seedSession(t, g.svcRig, "sess-src")
	g.createGit("web", m{"git": m{"repo_url": "https://github.com/acme/app.git", "branch": "main", "dockerfile": "docker/Dockerfile", "context_dir": "svc"}})
	recorded := func(number int) (s string) {
		if err := g.st.R.QueryRow(`SELECT ifnull(source_repo || ' ' || source_dockerfile || ' ' || source_dir, 'none') FROM builds WHERE number = ?`, number).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	q, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	if got := recorded(1); got != "none" {
		t.Errorf("a queued build: %s", got)
	}
	g.fb.during = func() {
		mustExec(t, g.st, `UPDATE git_sources SET repo_url = 'https://github.com/acme/other.git', dockerfile = 'Other', context_dir = ''`)
	}
	if err := g.runJob(q.Job); err != nil {
		t.Fatal(err)
	}
	if got := recorded(1); got != "https://github.com/acme/app.git docker/Dockerfile svc" {
		t.Errorf("recorded %q", got)
	}
}
