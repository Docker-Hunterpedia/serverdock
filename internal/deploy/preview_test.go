package deploy

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

var previewSHA = strings.Repeat("a", 40)

var previewStep1 = jobs.PreviewStep{Preview: 1, Commit: previewSHA}

// makePreview turns the named project into the preview of pull request 7 of the project
// "base", which has previews switched on by the administrator.
func makePreview(t *testing.T, st *store.Store, project, state string) {
	t.Helper()
	mustExec(t, st, `INSERT OR IGNORE INTO users(id, username, scope, created_at) VALUES (1, 'admin', 'admin', 1)`)
	mustExec(t, st, `INSERT INTO projects(id, name, created_at) VALUES (900, 'base', 'x')`)
	mustExec(t, st, `INSERT INTO preview_settings(project_id, enabled, enabled_by, provider, repo_url, base_domain, created_at, updated_at)
		VALUES (900, 1, 1, 'gitea', 'https://git.example/a/b', 'preview.example.com', 'x', 'x')`)
	mustExec(t, st, `UPDATE projects SET environment = 'pr-7', environment_of = 'base' WHERE name = ?`, project)
	mustExec(t, st, `INSERT INTO previews(id, base_project, number, project_id, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
		SELECT 1, 'base', 7, id, ?, 0, 'topic', ?, 'x', 'gitea', 'git.example', 'a/b', 'x', 'x', 'x' FROM projects WHERE name = ?`, state, previewSHA, project)
}

func (g *rrig) previewDeploy() (jobs.Enqueued, error) {
	s := baseSnap()
	raw, err := s.Marshal()
	if err != nil {
		g.t.Fatal(err)
	}
	return g.sched.EnqueuePreviewDeploy(context.Background(), previewStep1, jobs.NewDeploy{ServiceID: g.svc, Snapshot: raw, Settings: s.Settings()})
}

// A preview's deploy runs the ordinary deploy as the system, and its delete removes it with
// its project.
func TestSystemRunsOnlyPreviewWork(t *testing.T) {
	g := newRRig(t)
	makePreview(t, g.st, "p", "creating")
	g.start(false)
	g.services()

	out, err := g.previewDeploy()
	if err != nil {
		t.Fatal(err)
	}
	if s := g.wait(out.JobID); s != jobs.StateSucceeded {
		t.Fatalf("deploy %s: %s", s, g.jobError(out.JobID))
	}
	if g.auditRows(`action = 'jobs.run_preview_step' AND actor_kind = 'system'`) < 2 {
		t.Error("no audit rows of the run")
	}

	mustExec(t, g.st, `UPDATE previews SET state = 'removing'`)
	del, err := previewDelete(g.st, g.sched, previewStep1, jobs.NewDelete{ServiceID: g.svc, Target: "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	if s := g.wait(del.JobID); s != jobs.StateSucceeded {
		t.Fatalf("delete %s: %s", s, g.jobError(del.JobID))
	}
	if g.rows(`SELECT COUNT(*) FROM services`) != 0 || g.auditRows(`action = 'previews.remove_closed' AND actor_kind = 'system'`) < 2 {
		t.Error("the service is still there, or the run was not audited")
	}
}

// What stopped being true while a job waited stops the job.
func TestSystemPreviewJobIsCheckedAgainWhenItRuns(t *testing.T) {
	for name, q := range map[string]string{
		"previews switched off":   `UPDATE preview_settings SET enabled = 0`,
		"the enabler was demoted": `UPDATE users SET scope = 'write'`,
		"a newer commit":          `UPDATE previews SET head_sha = '` + strings.Repeat("b", 40) + `'`,
		"the preview was closed":  `UPDATE previews SET state = 'closed', closed_at = 'x'`,
	} {
		t.Run(name, func(t *testing.T) {
			g := newRRig(t)
			makePreview(t, g.st, "p", "creating")
			g.start(true)
			g.services()
			out, err := g.previewDeploy()
			if err != nil {
				t.Fatal(err)
			}
			mustExec(t, g.st, q)
			g.sched.OpenGate()
			if s := g.wait(out.JobID); s != jobs.StateFailed {
				t.Fatalf("job %s", s)
			}
			if len(g.ops.names()) != 0 || g.rows(`SELECT COUNT(*) FROM deploys WHERE status IN ('queued', 'running')`) != 0 {
				t.Errorf("something ran, or the deploy is still open: %v", g.ops.names())
			}
		})
	}
}

// A system job that says it is preview work but is not one the system queued does not run.
func TestSystemJobThatIsNotPreviewWorkIsDenied(t *testing.T) {
	h := newHookRig(t)
	st := h.r.cfg.DB
	mustExec(t, st, `INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	sys := jobs.Actor{Kind: "system", ID: "system", Blob: jobs.SystemActorBlob}
	mustExec(t, st, `INSERT INTO jobs(id, kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
		VALUES (5, 'deploy', 'service:1', 'queued', 'system', 'system', 'system', ?1, '{"deploy":1,"preview":1}', ?1, 60, ?1)`, jobs.FormatTime(time.Now()))
	err := h.r.Run(context.Background(), jobs.Job{ID: 5, Kind: jobs.KindDeploy, Attempt: 1, Actor: sys, Payload: []byte(`{"deploy":1,"preview":1}`)})
	if !errors.Is(err, actions.ErrDenied) || h.n() != 0 {
		t.Fatalf("%v, ran %d", err, h.n())
	}
}

func TestPreviewDeleteChecksInItsTransaction(t *testing.T) {
	g := newRRig(t)
	makePreview(t, g.st, "p", "removing")
	ctx := context.WithValue(context.Background(), previewDeleteKey{}, previewStep1)
	for _, q := range []string{
		`UPDATE projects SET environment = 'staging' WHERE name = 'p'`,
		`UPDATE projects SET environment = 'pr-7', environment_of = 'other' WHERE name = 'p'`,
		`UPDATE projects SET environment_of = 'base' WHERE name = 'p'; UPDATE previews SET project_id = NULL`,
	} {
		mustExec(t, g.st, q)
		if _, err := g.runner.deleteRows(ctx, g.svc); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", q, err)
		}
	}
	if g.rows(`SELECT COUNT(*) FROM services`) != 1 {
		t.Fatal("the service was deleted")
	}
	mustExec(t, g.st, `UPDATE previews SET project_id = (SELECT id FROM projects WHERE name = 'p')`)
	if _, err := g.runner.deleteRows(ctx, g.svc); err != nil || g.rows(`SELECT COUNT(*) FROM services`) != 0 {
		t.Fatalf("%v", err)
	}
}

// A preview's build runs as the system, and the deploy that follows is on the preview path.
func TestPreviewBuildQueuesAPreviewDeploy(t *testing.T) {
	g := newBuildRig(t)
	g.createGit("web", nil)
	mustExec(t, g.st, `DELETE FROM jobs; DELETE FROM builds`)
	makePreview(t, g.st, "p", "creating")
	sched := g.e.Jobs.(*jobs.Scheduler)
	g.e.Preview = &PreviewHooks{BeforeBuild: func(context.Context, int64, *build.Request) error { return nil }}
	r := NewRunner(RunnerConfig{DB: g.st, Jobs: jobs.NewStore(g.st, nil), Inv: g.inv, Refresh: &fakeRefresh{}, Locks: &ServiceLocks{}, Preview: &PreviewHooks{Build: g.e.PreviewBuild}})
	RegisterJobActions(g.reg, r)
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
	if err := r.Run(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	var actor, payload string
	var low int
	if err := g.st.R.QueryRow(`SELECT actor_kind, payload_json, low_priority FROM jobs WHERE kind = 'deploy'`).Scan(&actor, &payload, &low); err != nil {
		t.Fatal(err)
	}
	if actor != "system" || low != 1 || !strings.Contains(payload, `"preview":1`) || !strings.Contains(payload, previewSHA) {
		t.Fatalf("%s low=%d %s", actor, low, payload)
	}
}

// A preview job cut off by a restart ends failed, and its audit intent gets its outcome.
func TestInterruptedPreviewJobsEndFailedAtBoot(t *testing.T) {
	st := openStore(t)
	al, err := audit.New(st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	now := jobs.FormatTime(time.Now())
	for i, c := range []struct{ kind, action string }{
		{jobs.KindPreviewRead, "jobs.run_preview_step"},
		{jobs.KindPreviewSeed, "jobs.run_preview_step"},
		{jobs.KindServiceDelete, "previews.remove_closed"},
	} {
		id := i + 1
		mustExec(t, st, `INSERT INTO jobs(id, kind, lock_key, state, boot_id, request_id, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
			VALUES (?1, ?2, 'preview:' || ?1, 'running', 'old', 'job-' || ?1 || '-a1', 'system', 'system', 'system', ?3, '{}', ?3, 60, ?3)`, id, c.kind, now)
		if _, err := al.Append(context.Background(), audit.Entry{Phase: audit.PhaseIntent, RequestID: jobs.RequestID(int64(id), 1), ActorKind: "system", ActorID: "system",
			Action: c.action, Target: "x", Risk: "mutate", ArgsJSON: "{}", Result: audit.ResultPending}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := ResolveInterrupted(context.Background(), st, "new", time.Now(), al); err != nil || n != 3 {
		t.Fatalf("%d %v", n, err)
	}
	var failed, outcomes int
	st.R.QueryRow(`SELECT COUNT(*) FROM jobs WHERE state = 'failed'`).Scan(&failed)
	st.R.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE phase = ? AND result = ?`, audit.PhaseOutcome, audit.ResultError).Scan(&outcomes)
	if failed != 3 || outcomes != 3 {
		t.Fatalf("failed %d, outcomes %d", failed, outcomes)
	}
}

func previewDelete(st *store.Store, s *jobs.Scheduler, step jobs.PreviewStep, n jobs.NewDelete) (out jobs.Deleted, err error) {
	var after func()
	err = st.WriteTx(context.Background(), func(tx *sql.Tx) (err error) {
		out, after, err = s.EnqueuePreviewDeleteTx(context.Background(), tx, step, n)
		return err
	})
	if err == nil {
		after()
	}
	return out, err
}

func previewBuildJob(st *store.Store, s *jobs.Scheduler, step jobs.PreviewStep, n jobs.NewBuild) (out jobs.BuildEnqueued, err error) {
	var after func()
	err = st.WriteTx(context.Background(), func(tx *sql.Tx) (err error) {
		out, after, err = s.EnqueuePreviewBuildTx(context.Background(), tx, step, n)
		return err
	})
	if err == nil {
		after()
	}
	return out, err
}

// A build that gets no credential asks for none (security L1).
func TestForkBuildAsksForNoGitToken(t *testing.T) {
	for _, none := range []bool{true, false} {
		g := newBuildRig(t)
		sess := seedSession(t, g.svcRig, "sess-hook")
		if _, err := g.e.gitTokenSet(context.Background(), GitTokenSetIn{Name: "ci", Host: "gitlab.example.com", Username: "u", Token: "read-token-value"}); err != nil {
			t.Fatal(err)
		}
		must[any](g.svcRig, "services.create", m{"project": "p", "name": "web", "container_port": 8080,
			"git": m{"repo_url": "https://gitlab.example.com/g/app.git", "branch": "main"}})
		mustExec(t, g.st, `UPDATE git_sources SET credential_id = (SELECT id FROM git_credentials WHERE name = 'ci')`)
		q, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web", "commit": previewSHA})
		if err != nil {
			t.Fatal(err)
		}
		g.e.Preview = &PreviewHooks{BeforeBuild: func(context.Context, int64, *build.Request) error { return nil },
			NoGitCredential: func(context.Context, int64) (bool, error) { return none, nil }}
		_ = g.runJob(q.Job)
		if len(g.fb.reqs) != 1 || (g.fb.reqs[0].Token == "") != none {
			t.Fatalf("none %t: %d requests", none, len(g.fb.reqs))
		}
	}
}

// Review S2: a proxy that did not take the routes is an error, not a login that was sent.
func TestSendRoutesSaysWhenTheProxyDidNotTakeThem(t *testing.T) {
	g := newDomRig(t)
	g.add("app.example.com")
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	kit := &PreviewKit{d: &svcDeps{ServiceDeps: ServiceDeps{DB: g.st, Routes: g.routes, DomainStore: g.ds, Box: box, Now: g.clock, Log: slog.New(slog.DiscardHandler)}}}
	if err := kit.SendRoutes(context.Background(), g.svc); err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `INSERT INTO site_logins(service_id, username, password_hash, created_at, updated_at) VALUES (?, 'a', 'h', 1, 1)`, g.svc)
	g.px.mu2.Lock()
	g.px.failWith = errors.New("refused")
	g.px.mu2.Unlock()
	if err := kit.SendRoutes(context.Background(), g.svc); err == nil || !strings.Contains(err.Error(), "could not apply") {
		t.Fatal(err)
	}
}

type readingBuilder struct {
	fakeBuilder
	read []build.Request
}

func (f *readingBuilder) ReadRepoFile(_ context.Context, req build.Request, _ string, _ *build.LogBuffer) ([]byte, bool, error) {
	f.read = append(f.read, req)
	return []byte("x"), true, nil
}

// Plan 0045, B8: the file is read with the credential a build of the preview would have,
// from the pull request's ref at its commit; a fork gets none, whatever is named.
func TestReadPreviewFileCredentials(t *testing.T) {
	g := newBuildRig(t)
	rb := &readingBuilder{}
	g.e.Builder = rb
	must[GitTokenOut](g.svcRig, "git_tokens.set", m{"name": "ci", "host": "git.example.com", "username": "bot", "token": "tok-read"})
	var id int64
	if err := g.st.R.QueryRow(`SELECT id FROM git_credentials WHERE name = 'ci'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	in := PreviewRead{Repo: "https://git.example.com/acme/app", Ref: "refs/heads/topic", Commit: previewSHA, Path: "compose.yaml", Base: 1, Credential: id}
	if data, found, err := g.e.ReadPreviewFile(context.Background(), in); err != nil || !found || string(data) != "x" {
		t.Fatal(err, found)
	}
	got := rb.read[0]
	if got.Token != "tok-read" || got.Username != "bot" || got.Commit != previewSHA || got.Preview == nil || got.Preview.Ref != "refs/heads/topic" || got.Preview.Fork {
		t.Fatalf("%+v %+v", got, got.Preview)
	}
	// The builder takes it: a real one refuses what it cannot run before it reads.
	if _, err := got.Argv(); err != nil {
		t.Fatal(err)
	}
	// Whatever is named, a fork's request has no credential.
	fork := in
	fork.Fork, fork.Ref, fork.Installation = true, "refs/pull/7/head", 9
	if req, err := g.e.previewReadRequest(context.Background(), fork); err != nil || req.Token != "" || req.Username != "" || !req.Preview.Fork {
		t.Fatalf("%+v %v", req, err)
	}
	// A fork's read carries no credential, and is refused here: its server is not this one.
	in.Fork, in.Ref = true, "refs/pull/7/head"
	if _, _, err := g.e.ReadPreviewFile(context.Background(), in); err == nil || len(rb.read) != 1 {
		t.Fatal("a fork's file was read on this server: ", err)
	}
}

// Security L1: the audit row of a delete says that a preview's volumes go, asked or not.
func TestPreviewDeleteAuditSaysVolumes(t *testing.T) {
	g := newBuildRig(t)
	g.createGit("web", nil)
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: g.st}}
	in := ServiceDeleteIn{Service: "p/web"}
	if got := d.auditDelete(in); got != nil {
		t.Fatal(got)
	}
	makePreview(t, g.st, "p", "active")
	if got := d.auditDelete(in); got["preview_volumes_deleted"] != true {
		t.Fatal(got)
	}
}
