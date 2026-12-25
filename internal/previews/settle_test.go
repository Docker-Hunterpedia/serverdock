package previews

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

type txT = *sql.Tx

type applier struct{}

func (applier) ProxyApply(context.Context, []agentops.Route, bool) (agentops.ApplyResult, error) {
	return agentops.ApplyResult{Applied: true}, nil
}

func (applier) ProxyApplyArgs(context.Context, agentops.ApplyArgs) (agentops.ApplyResult, error) {
	return agentops.ApplyResult{Applied: true}, nil
}

// settleRig is newRig with the real services' code and job store; no job runs: the tests
// end them by hand.
type settleRig struct {
	*rig
	p      *Previews
	alerts []string
}

func newSettleRig(t *testing.T, with m) *settleRig {
	t.Helper()
	g := newRig(t)
	log := slog.New(slog.DiscardHandler)
	now := func() time.Time { g.now = g.now.Add(time.Millisecond * 3); return g.now }
	sched, err := jobs.NewScheduler(jobs.Config{Store: jobs.NewStore(g.st, now), Run: func(context.Context, jobs.Job) error { return nil }, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	al, err := audit.New(g.st, log)
	if err != nil {
		t.Fatal(err)
	}
	routes := deploy.NewRoutes(g.st, applier{}, log)
	ds := domainstore.New(g.st, g.box)
	if err := routes.SetDomains(deploy.DomainConfig{Store: ds, PanelHosts: func() []string { return nil }}); err != nil {
		t.Fatal(err)
	}
	kit := &deploy.PreviewKit{}
	deploy.RegisterServiceActions(actions.New(al, log), deploy.ServiceDeps{DB: g.st, Routes: routes, DomainStore: ds, Box: g.box, Jobs: sched, Now: now, Log: log, PreviewKit: kit})
	s := &settleRig{rig: g}
	s.p = &Previews{DB: g.st, Jobs: sched, Kit: kit, Box: g.box, Log: log, Now: now,
		PanelDockerID: func(context.Context) (string, error) { return "PANEL", nil },
		Alert:         func(key, title, detail string) { s.alerts = append(s.alerts, title+": "+detail) },
		run:           func(f func()) { f() }}

	// The original has its variables, and its database runs.
	g.exec(`UPDATE services SET env_version_id = NULL, container_port = 3000 WHERE id = 1`)
	g.exec(`UPDATE services SET env_version_id = NULL, health_kind = 'running' WHERE id = 2`)
	g.exec(`DELETE FROM service_env_versions`)
	s.setEnv(1, deploy.PreviewVar{Name: "DATABASE_URL", Value: "postgres://original-secret@db", Secret: true}, deploy.PreviewVar{Name: "KEY", Value: "ORIGINALKEY", Secret: true})
	s.setEnv(2, deploy.PreviewVar{Name: "POSTGRES_PASSWORD", Value: "ORIGINALPASSWORD", Secret: true})
	s.live(2, `{"v":2,"image_ref":"postgres:17","health":{"kind":"running","timeout_s":60,"passes":3},"strategy":"stop_first","drain_s":10,"stop_grace_s":10}`)
	g.save(with)
	return s
}

func (s *settleRig) setEnv(service int64, vars ...deploy.PreviewVar) {
	s.t.Helper()
	err := s.st.WriteTx(context.Background(), func(tx txT) error {
		return s.p.Kit.SetEnv(context.Background(), tx, s.p.actor("shop"), service, vars)
	})
	if err != nil {
		s.t.Fatal(err)
	}
}

func (s *settleRig) live(service int64, snapshot string) {
	s.t.Helper()
	s.exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, image_id, status, actor_kind, actor_id, created_at)
		VALUES (?, 1, 'deploy', ?, ?, 'succeeded', 'user', '1', '2026-01-01T00:00:00.000Z')`, service, snapshot, "sha256:"+strings.Repeat("1", 64))
	s.exec(`UPDATE services SET active_deploy_id = (SELECT MAX(id) FROM deploys WHERE service_id = ?1) WHERE id = ?1`, service)
}

func (s *settleRig) settle() {
	s.t.Helper()
	if err := s.p.Settle(context.Background(), 1); err != nil {
		s.t.Fatal(err)
	}
}

func (s *settleRig) boot() { s.t.Helper(); s.p.Boot(context.Background()) }

// open sends the opened event and settles.
func (s *settleRig) open() {
	s.t.Helper()
	if got := s.event(ev{"opened", shaA, 1, false}); got != "" {
		s.t.Fatal(got)
	}
	s.settle()
}

// pending is the jobs not yet ended, as "kind project/service".
func (s *settleRig) pending() string {
	s.t.Helper()
	return s.text(`SELECT ifnull(group_concat(what, ', '), '') FROM (SELECT j.kind || ifnull(' ' || (SELECT p.name || '/' || v.name FROM services v JOIN projects p ON p.id = v.project_id
		WHERE 'service:' || v.id = j.lock_key), '') AS what FROM jobs j WHERE j.state IN ('queued', 'running') ORDER BY j.id)`)
}

func (s *settleRig) state() string {
	s.t.Helper()
	return s.text(`SELECT ifnull((SELECT state || ifnull(': ' || reason, '') FROM previews), 'none')`)
}

func (s *settleRig) count(q string, args ...any) string {
	s.t.Helper()
	return s.text("SELECT COUNT(*) FROM "+q, args...)
}

// id is the preview's service of that name.
func (s *settleRig) id(name string) (id int64) {
	s.t.Helper()
	if err := s.st.R.QueryRow(`SELECT v.id FROM services v JOIN previews p ON p.project_id = v.project_id WHERE v.name = ?`, name).Scan(&id); err != nil {
		s.t.Fatal(err)
	}
	return id
}

// The ways a job ends.
const (
	ok          = "succeeded"
	failed      = "failed"
	cancelled   = "cancelled"
	superseded  = "superseded"
	interrupted = "interrupted"
)

// end ends every unfinished job whose kind starts with prefix, with the deploy or build row
// that goes with it, as the runners and the boot pass would.
func (s *settleRig) end(prefix, how string) {
	s.t.Helper()
	rows, err := s.st.R.Query(`SELECT id, kind, lock_key FROM jobs WHERE state IN ('queued', 'running') AND kind LIKE ? || '%' ORDER BY id`, prefix)
	if err != nil {
		s.t.Fatal(err)
	}
	type job struct {
		id         int64
		kind, lock string
	}
	var list []job
	for rows.Next() {
		var j job
		if err := rows.Scan(&j.id, &j.kind, &j.lock); err != nil {
			s.t.Fatal(err)
		}
		list = append(list, j)
	}
	rows.Close()
	if len(list) == 0 {
		s.t.Fatalf("no %s job to end; pending: %s", prefix, s.pending())
	}
	for _, j := range list {
		state, text, status, code := how, "", how, ""
		switch how {
		case failed:
			text = "boom"
		case superseded:
			state, text = "cancelled", "superseded"
		case interrupted:
			state, text, status, code = "failed", interruptedText, "failed", "interrupted"
		}
		s.exec(`UPDATE jobs SET state = ?, error = NULLIF(?, ''), finished_at = ? WHERE id = ?`, state, text, s.p.now().UTC().Format(timeLayout), j.id)
		s.exec(`UPDATE deploys SET status = ?, reason_code = NULLIF(?, '') WHERE job_id = ?`, status, code, j.id)
		s.exec(`UPDATE builds SET status = ?, reason_code = NULLIF(?, '') WHERE job_id = ?`, status, code, j.id)
		if how != ok {
			continue
		}
		switch j.kind {
		case jobs.KindDeploy:
			s.exec(`UPDATE deploys SET image_id = ? WHERE job_id = ?`, "sha256:"+strings.Repeat("2", 64), j.id)
			s.exec(`UPDATE services SET active_deploy_id = (SELECT id FROM deploys WHERE job_id = ?1) WHERE id = (SELECT service_id FROM deploys WHERE job_id = ?1)`, j.id)
		case jobs.KindServiceDelete:
			s.exec(`DELETE FROM services WHERE 'service:' || id = ?`, j.lock)
		case jobs.KindPreviewSeed: // the job says it itself (seed.go)
			s.exec(`UPDATE previews SET seeded_at = 'x', seed_from = '{"db":1}'`)
		}
	}
}

// build ends the build and then the deploy it queues, as the build runner and PreviewBuild do.
func (s *settleRig) built(commit string) {
	s.t.Helper()
	web := s.id("web")
	s.end("build", ok)
	s.exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, image_id, status, actor_kind, actor_id, created_at)
		VALUES (?1, (SELECT ifnull(MAX(number), 0) + 1 FROM deploys WHERE service_id = ?1), 'deploy', ?2, ?3, 'succeeded', 'user', '1', ?4)`,
		web, fmt.Sprintf(`{"v":2,"image_ref":"serverdock.invalid/s%d:b1","commit":%q}`, web, commit), "sha256:"+strings.Repeat("3", 64), s.p.now().UTC().Format(timeLayout))
	s.exec(`UPDATE services SET active_deploy_id = (SELECT MAX(id) FROM deploys WHERE service_id = ?1) WHERE id = ?1`, web)
}

// active takes a preview of shaA all the way to active.
func (s *settleRig) activate() {
	s.t.Helper()
	s.open()
	s.end("deploy", ok)
	s.settle()
	s.built(shaA)
	s.settle()
	if got := s.state(); got != "active" || s.pending() != "" {
		s.t.Fatalf("not active: %s; pending %s", got, s.pending())
	}
}

func TestSettleMakesAPreview(t *testing.T) {
	s := newSettleRig(t, m{"memory_mb": 256, "variables": []m{
		{"service": "web", "name": "DATABASE_URL", "value": "postgres://app:{{db.POSTGRES_PASSWORD}}@db/app"},
		{"service": "web", "name": "MODE", "value": "preview"},
		{"service": "db", "name": "POSTGRES_PASSWORD", "value": "from-the-list"},
	}})
	s.open()
	if got, want := s.pending(), "deploy shop-pr-1/db"; got != want {
		t.Fatalf("first: %q, want %q", got, want)
	}
	if got := s.state(); got != "creating" {
		t.Fatal(got)
	}
	s.settle() // any number of times
	if got := s.count("jobs"); got != "1" {
		t.Fatalf("jobs %s", got)
	}
	// The marker: nothing of the original is in the preview.
	db, web := s.id("db"), s.id("web")
	var all string
	err := s.st.WriteTx(context.Background(), func(tx txT) error {
		for _, id := range []int64{db, web} {
			vars, err := s.p.Kit.Env(context.Background(), tx, id)
			if err != nil {
				return err
			}
			all += fmt.Sprint(vars)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, never := range []string{"ORIGINAL", "original-secret", "from-the-list", "{{"} {
		if strings.Contains(all, never) {
			t.Errorf("the preview's variables hold %q", never)
		}
	}
	if !strings.Contains(all, "preview") || !strings.Contains(all, "postgres://app:") {
		t.Errorf("the listed variables are missing: %d bytes", len(all))
	}
	if got := s.text(`SELECT environment || ' ' || (SELECT name FROM projects b WHERE b.name = p.environment_of) FROM projects p WHERE p.name = 'shop-pr-1'`); got != "pr-1 shop" {
		t.Error(got)
	}
	if got := s.text(`SELECT branch || ' ' || pinned_ref || ' ' || auto_deploy FROM git_sources WHERE service_id = ?`, web); got != "feature refs/heads/feature 0" {
		t.Error(got)
	}
	if got := s.text(`SELECT memory_mb || ' ' || replicas FROM services WHERE id = ?`, web); got != "256 1" {
		t.Error(got)
	}
	if got := s.text(`SELECT name FROM domains WHERE service_id = ?`, web); got != "pr-1-web-shop.pr.acme.dev" {
		t.Error(got)
	}
	if got := s.count("domains WHERE service_id = ?", db); got != "0" {
		t.Error("the database has a name")
	}

	s.end("deploy", ok)
	s.settle()
	if got, want := s.pending(), "build shop-pr-1/web"; got != want {
		t.Fatalf("second: %q, want %q", got, want)
	}
	s.built(shaA)
	s.settle()
	if got := s.state(); got != "active" || s.pending() != "" {
		t.Fatalf("%s; pending %s", got, s.pending())
	}
	// A person's change that leaves the commit live changes nothing.
	s.settle()
	if got := s.count("jobs"); got != "2" {
		t.Errorf("jobs %s", got)
	}
}

// Every state of the row against every way the job it waits for ends.
func TestSettleTable(t *testing.T) {
	// reach brings a preview to the point where the named step's job is queued.
	steps := []struct {
		name, job string
		reach     func(*settleRig)
	}{
		{"deploy of the database", "deploy", func(s *settleRig) { s.open() }},
		{"build", "build", func(s *settleRig) { s.open(); s.end("deploy", ok); s.settle() }},
	}
	// want is the state and the pending jobs after the job ended so and the preview is
	// looked at again: by the job's end, and by a start.
	type result struct{ state, pending, atBoot string }
	for _, step := range steps {
		what := "db: the deploy failed"
		next := "build shop-pr-1/web"
		again := "deploy shop-pr-1/db"
		if step.job == "build" {
			what, next, again = "web: the build failed", "deploy shop-pr-1/web", "build shop-pr-1/web"
		}
		for how, want := range map[string]result{
			"queued":    {"creating", again, again},
			"running":   {"creating", again, again},
			ok:          {"creating", next, next},
			failed:      {"failed: " + what, "", ""},
			cancelled:   {"failed: " + what, "", ""},
			superseded:  {"creating", again, again},
			interrupted: {"failed: " + what, "", again},
		} {
			for _, boot := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s %s boot=%v", step.name, how, boot), func(t *testing.T) {
					s := newSettleRig(t, nil)
					step.reach(s)
					switch how {
					case "queued":
					case "running":
						s.exec(`UPDATE jobs SET state = 'running' WHERE state = 'queued'`)
					case ok:
						if step.job == "build" {
							// The build succeeded; its deploy is queued and not yet run.
							s.end("build", ok)
							s.queueDeploy(s.id("web"), shaA)
							break
						}
						s.end(step.job, ok)
					default:
						s.end(step.job, how)
					}
					state, pending := want.state, want.pending
					if boot {
						s.boot()
						pending = want.atBoot
						if how == interrupted {
							state = "creating"
						}
					} else {
						s.settle()
					}
					if got := s.state(); got != state {
						t.Errorf("state %q, want %q", got, state)
					}
					if got := s.pending(); got != pending {
						t.Errorf("pending %q, want %q", got, pending)
					}
					// Looking again changes nothing: nothing runs in a loop.
					before := s.count("jobs")
					s.settle()
					s.settle()
					if got := s.count("jobs"); got != before {
						t.Errorf("jobs %s, then %s", before, got)
					}
				})
			}
		}
	}
}

func (s *settleRig) queueDeploy(service int64, commit string) {
	s.t.Helper()
	err := s.st.WriteTx(context.Background(), func(tx txT) error {
		_, _, err := s.p.Jobs.EnqueuePreviewDeployTx(context.Background(), tx, jobs.PreviewStep{Preview: 1, Commit: commit}, jobs.NewDeploy{ServiceID: service, Kind: "deploy", Settings: jobs.Settings{Strategy: "blue_green", HealthTimeoutS: 60, DrainS: 10, StopGraceS: 10},
			Snapshot: []byte(fmt.Sprintf(`{"v":2,"image_ref":"serverdock.invalid/s%d:b1","commit":%q,"health":{"kind":"running","timeout_s":60,"passes":3},"strategy":"blue_green","drain_s":10,"stop_grace_s":10}`, service, commit))})
		return err
	})
	if err != nil {
		s.t.Fatal(err)
	}
}

// The states that queue nothing, whatever a job says.
func TestSettleStatesThatWait(t *testing.T) {
	for _, state := range []string{"closed", "limit"} {
		s := newSettleRig(t, nil)
		if got := s.event(ev{"opened", shaA, 1, false}); got != "" {
			t.Fatal(got)
		}
		closed := "NULL"
		if state == "closed" {
			closed = "'2026-03-01T12:00:00.000Z'"
		}
		s.exec(`UPDATE previews SET state = ?, closed_at = `+closed, state)
		s.settle()
		s.boot()
		if got := s.count("jobs") + " " + s.count("projects"); got != "0 1" {
			t.Errorf("%s: %s", state, got)
		}
	}
}

// A step that a restart cut is queued again at most twice.
func TestSettleRetriesAreBounded(t *testing.T) {
	s := newSettleRig(t, nil)
	s.open()
	for i := 1; i <= 2; i++ {
		s.end("deploy", interrupted)
		s.boot()
		if got := s.pending(); got != "deploy shop-pr-1/db" {
			t.Fatalf("start %d: %q %s", i, got, s.state())
		}
	}
	s.end("deploy", interrupted)
	s.boot()
	if got := s.pending() + "|" + s.state(); got != "|failed: db: the deploy failed" {
		t.Fatal(got)
	}
}

// A crash after the row, or after the project, leaves nothing that a start does not finish.
func TestSettleAtBoot(t *testing.T) {
	s := newSettleRig(t, nil)
	s.event(ev{"opened", shaA, 1, false}) // and no settle: the process died
	s.boot()
	if got := s.pending(); got != "deploy shop-pr-1/db" {
		t.Fatal(got, s.state())
	}
	// Project and settings, but no job.
	s.exec(`DELETE FROM deploys WHERE job_id IS NOT NULL`)
	s.exec(`DELETE FROM jobs`)
	s.boot()
	if got := s.pending(); got != "deploy shop-pr-1/db" {
		t.Fatal(got, s.state())
	}
	if got := s.count("projects"); got != "2" {
		t.Fatal(got)
	}
}

// The job and the project appear in one step: a job that cannot be queued leaves no project
// half made, and a project that cannot be made leaves none.
func TestSettleQueuesWithProject(t *testing.T) {
	s := newSettleRig(t, nil)
	s.event(ev{"opened", shaA, 1, false})
	s.exec(`CREATE TRIGGER no_jobs BEFORE INSERT ON jobs BEGIN SELECT RAISE(ABORT, 'no'); END`)
	if err := s.p.Settle(context.Background(), 1); err == nil {
		t.Fatal("settle answered no error")
	}
	// Nothing is half made.
	if got := s.count("projects") + " " + s.text(`SELECT ifnull(applied_sha, '-') FROM previews`); got != "1 -" {
		t.Fatal(got)
	}
	s.exec(`DROP TRIGGER no_jobs`)
	s.settle()
	if got := s.pending(); got != "deploy shop-pr-1/db" {
		t.Fatal(got)
	}
}

func TestSettleNeverTakesAProject(t *testing.T) {
	s := newSettleRig(t, nil)
	s.exec(`INSERT INTO projects(id, name, created_at) VALUES (7, 'shop-pr-1', 'x')`)
	s.open()
	if got := s.state(); !strings.HasPrefix(got, "failed: ") || !strings.Contains(got, "already exists") {
		t.Fatal(got)
	}
	if got := s.count("jobs") + " " + s.count("services WHERE project_id = 7"); got != "0 0" {
		t.Fatal(got)
	}
}

func TestSettleLimit(t *testing.T) {
	s := newSettleRig(t, m{"max_open": 1})
	s.open()
	s.exec(`INSERT INTO previews(id, base_project, number, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
		SELECT 2, base_project, 2, 'creating', 0, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at FROM previews WHERE id = 1`)
	if err := s.p.Settle(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	if got := s.text(`SELECT state || ': ' || reason FROM previews WHERE id = 2`); got != "limit: 1 of 1 previews are open: #1" {
		t.Fatal(got)
	}
	if got := s.count("projects"); got != "2" {
		t.Fatal(got)
	}
}

// The commit that is live is compared with the wanted one.
func TestSettleNewCommit(t *testing.T) {
	s := newSettleRig(t, nil)
	s.open()
	s.end("deploy", ok)
	s.settle()
	// A new commit while the old one builds: the old build's end does not make it active.
	s.event(ev{"updated", shaB, 2, false})
	s.settle()
	s.built(shaA)
	s.settle()
	if got := s.state(); got != "creating" {
		t.Fatal(got, s.pending())
	}
	if got := s.pending(); got != "build shop-pr-1/web" {
		t.Fatal(got)
	}
	if got := s.text(`SELECT commit_sha FROM builds ORDER BY id DESC LIMIT 1`); got != shaB {
		t.Fatal(got)
	}
	s.built(shaB)
	s.settle()
	if got := s.state(); got != "active" {
		t.Fatal(got)
	}
	// A person redeploys the earlier version: the wanted commit is built again.
	web := s.id("web")
	s.exec(`UPDATE services SET active_deploy_id = (SELECT MIN(id) FROM deploys WHERE service_id = ?1) WHERE id = ?1`, web)
	s.p.jobDone(jobs.Job{LockKey: jobs.LockKey(web)})
	if got := s.pending() + "|" + s.state(); got != "build shop-pr-1/web|creating" {
		t.Fatal(got)
	}
}

// Rebuild of the same commit tries again what failed.
func TestSettleRebuild(t *testing.T) {
	s := newSettleRig(t, nil)
	s.open()
	s.end("deploy", ok)
	s.settle()
	s.end("build", failed)
	s.settle()
	if got := s.state(); got != "failed: web: the build failed" {
		t.Fatal(got)
	}
	s.now = s.now.Add(time.Second)
	if _, err := s.rebuild(); err != nil {
		t.Fatal(err)
	}
	s.settle()
	if got := s.pending() + "|" + s.state(); got != "build shop-pr-1/web|creating" {
		t.Fatal(got)
	}
}

func TestSettleWhoMayNot(t *testing.T) {
	s := newSettleRig(t, nil)
	s.event(ev{"opened", shaA, 1, false})
	s.exec(`UPDATE users SET scope = 'read' WHERE id = 1`)
	s.settle()
	if got := s.state(); !strings.Contains(got, "no longer an administrator") {
		t.Fatal(got)
	}
	s.exec(`UPDATE users SET scope = 'admin' WHERE id = 1`)
	s.exec(`UPDATE preview_settings SET enabled = 0`)
	s.settle()
	if got := s.count("jobs") + " " + s.count("projects"); got != "0 1" {
		t.Fatal(got)
	}
}

// A read and a seed run once: what failed is not queued again.
func TestSettleSeed(t *testing.T) {
	for _, how := range []string{failed, cancelled, ok, interrupted} {
		t.Run(how, func(t *testing.T) {
			s := newSettleRig(t, nil)
			s.exec(`UPDATE preview_settings SET seed_json = '["db"]', login_user = 'u', login_hash = 'h'`)
			s.backup()
			s.open()
			s.end("deploy", ok)
			s.settle()
			if got := s.pending(); got != "preview_seed" {
				t.Fatal(got, s.state())
			}
			s.end("preview_seed", how)
			s.settle()
			s.settle()
			want := "|failed: copying the data failed"
			if how == failed {
				want += ": boom"
			}
			if how == ok {
				want = "build shop-pr-1/web|creating"
			}
			if got := s.pending() + "|" + s.state(); got != want {
				t.Fatal(got)
			}
			if how == interrupted {
				s.boot()
				if got := s.pending(); got != "preview_seed" {
					t.Fatal("at a start: ", got, s.state())
				}
			}
		})
	}
}

func TestSettleHooks(t *testing.T) {
	s := newSettleRig(t, nil)
	s.activate()
	var h deploy.PreviewHooks
	s.p.Hooks(&h)
	web := s.id("web")
	for ref, want := range map[string]bool{"postgres:16": false, "registry.example.com/other/app:1": true} {
		got, err := h.NoCredential(context.Background(), web, ref)
		if err != nil || got != want {
			t.Errorf("%s: %v %v", ref, got, err)
		}
	}
	if got, err := h.NoCredential(context.Background(), 1, "registry.example.com/other/app:1"); got || err != nil {
		t.Error("the original: ", got, err)
	}
	for _, err := range []error{h.Read(context.Background(), actions.Call{}, jobs.Job{}), h.Seed(context.Background(), actions.Call{}, jobs.Job{})} {
		if err == nil || errors.Is(err, context.Canceled) {
			t.Error("not a plain refusal: ", err)
		}
	}
}

// A fork's row queues nothing while forks or previews are off, or once its approver is gone.
func TestSettleRefusesAFork(t *testing.T) {
	for name, c := range map[string]struct{ set, want string }{
		"forks off":        {`UPDATE preview_settings SET forks = 0`, "failed: previews of forks are switched off"},
		"previews off":     {`UPDATE preview_settings SET enabled = 0`, "failed: previews are switched off"},
		"approver deleted": {`UPDATE previews SET approved_by = NULL`, "waiting: the person who approved this commit is no longer an administrator: approve it again"},
		"approver demoted": {`UPDATE users SET scope = 'read' WHERE id = 2`, "waiting: the person who approved this commit is no longer an administrator: approve it again"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSettleRig(t, nil)
			s.event(ev{"opened", shaA, 1, false})
			s.exec(`INSERT INTO users(id, username, created_at) VALUES (2, 'bo', 0)`)
			s.exec(`UPDATE previews SET fork = 1, approved_sha = head_sha, approved_by = 2, approved_at = 'x'`)
			s.server("fork", "D1")
			s.exec(`UPDATE preview_settings SET forks = 1, server_name = 'fork', shared_site_ok = 0`)
			s.exec(c.set)
			s.settle()
			s.boot()
			if got := s.state(); got != c.want {
				t.Errorf("%q, want %q", got, c.want)
			}
			if got := s.count("jobs") + " " + s.count("projects"); got != "0 1" {
				t.Error("something was made: ", got)
			}
		})
	}
}

// A project that an adoption holds is not copied, and its data not either.
func TestSettleHeldProject(t *testing.T) {
	hold := func(s *settleRig) {
		s.exec(`INSERT INTO adoptions(id, project_id, project_name, source_name, digest, choices_json, state, created_at) VALUES (1, 1, 'shop', 'old', 'd', '{}', 'attention', 'x')`)
		s.exec(`INSERT INTO adoption_containers(adoption_id, container_id, container_name, created, started_at, position, service_id, image_id, image_digest, was_running, restart_name)
			VALUES (1, ?, 'c', 'x', 'x', 0, 2, 'i', 'd', 1, 'always')`, strings.Repeat("a", 64))
	}
	s := newSettleRig(t, nil)
	hold(s)
	s.open()
	held := (&jobs.HeldError{Adoption: 1, State: jobs.AdoptionAttention, Source: "old"}).Error()
	if got := s.state(); !strings.Contains(got, held) || s.count("projects") != "1" || s.count("jobs") != "0" {
		t.Fatal(got)
	}
	s.exec(`DELETE FROM adoptions`)
	s.settle()
	if got := s.pending(); got != "deploy shop-pr-1/db" {
		t.Fatal(got, s.state())
	}
	// Held since the project was made: the copy of its data does not start.
	s = newSettleRig(t, nil)
	s.exec(`UPDATE preview_settings SET seed_json = '["db"]', login_user = 'u', login_hash = 'h'`)
	s.backup()
	s.open()
	hold(s)
	s.end("deploy", ok)
	s.settle()
	if got := s.state(); !strings.Contains(got, held) || s.pending() != "" {
		t.Fatal(got, s.pending())
	}
}

// Every state a row can be in against every way a job ends. A row that is being made says
// what the jobs say, whatever it said before; "limit" and "closed" queue nothing; a removal
// deletes whatever a job said.
func TestSettleEveryRowState(t *testing.T) {
	const build = "build shop-pr-1/web"
	made := map[string]string{
		"queued": "creating|" + build, "running": "creating|" + build,
		ok: "creating|deploy shop-pr-1/web", superseded: "creating|" + build,
		failed: "failed: web: the build failed|", cancelled: "failed: web: the build failed|", interrupted: "failed: web: the build failed|",
	}
	for how, want := range made {
		for _, state := range []string{"creating", "active", "failed", "waiting", "limit", "removing", "closed"} {
			t.Run(state+" "+how, func(t *testing.T) {
				s := newSettleRig(t, nil)
				s.open()
				s.end("deploy", ok)
				s.settle()
				switch how {
				case "queued":
				case "running":
					s.exec(`UPDATE jobs SET state = 'running' WHERE state = 'queued'`)
				case ok:
					s.end("build", ok)
					s.queueDeploy(s.id("web"), shaA)
				default:
					s.end("build", how)
				}
				closed := "NULL"
				if state == "closed" {
					closed = "'2026-03-01T12:00:00.000Z'"
				}
				s.exec(`UPDATE previews SET state = ?, reason_code = NULL, reason = NULL, closed_at = `+closed, state)
				before := s.count("jobs")
				s.settle()
				switch state {
				case "limit", "closed":
					if got := s.state() + " " + s.count("jobs"); got != state+" "+before {
						t.Error(got)
					}
				case "removing":
					if got := s.pending(); !strings.Contains(got, "service_delete shop-pr-1/web") || strings.Contains(got, "service_delete shop-pr-1/db") {
						t.Error(got)
					}
					if got := s.state(); got != "removing" {
						t.Error(got)
					}
				default:
					if got := s.state() + "|" + s.pending(); got != want {
						t.Errorf("%q, want %q", got, want)
					}
				}
			})
		}
	}
}

// Crash point 7: between two deploys only what is missing is deployed.
func TestSettleQueuesWhatIsMissing(t *testing.T) {
	s := newSettleRig(t, nil)
	s.open()
	s.end("deploy", ok)
	s.boot()
	if got := s.pending() + "|" + s.count("jobs WHERE kind = 'deploy'"); got != "build shop-pr-1/web|1" {
		t.Fatal(got)
	}
}

// A preview has the logins and the protection of what it copies, without the request log;
// a service with an address and no login of its own gets the preview login.
func TestSettleProtection(t *testing.T) {
	s := newSettleRig(t, nil)
	s.exec(`UPDATE preview_settings SET login_user = 'rev', login_hash = 'preview-hash'`)
	s.exec(`INSERT INTO app_guard(service_id, log_mode, created_at, updated_at) VALUES (1, 'all', 1, 1)`)
	s.exec(`INSERT INTO guard_rules(service_id, name, action, state, match_json, created_at, updated_at) VALUES (1, 'no-admin', 'block', 'on', '{}', 1, 1)`)
	s.open()
	web := s.id("web")
	q := `SELECT (SELECT group_concat(username || ' ' || password_hash) FROM site_logins WHERE service_id = ?1) || '|' || (SELECT log_mode FROM app_guard WHERE service_id = ?1)
		|| '|' || (SELECT group_concat(name) FROM guard_rules WHERE service_id = ?1)`
	if got := s.text(q, web); got != "rev preview-hash|off|no-admin" {
		t.Fatal(got)
	}
	// The original's own login wins at the next commit.
	s.exec(`INSERT INTO site_logins(service_id, username, password_hash, created_at, updated_at) VALUES (1, 'own', 'own-hash', 1, 1)`)
	s.event(ev{"updated", shaB, 2, false})
	s.settle()
	if got := s.text(q, web); got != "own own-hash|off|no-admin" {
		t.Fatal(got)
	}
}

// imagesOnly makes the project one of images, which alone can be previewed on an enrolled
// server, and makes that server the previews'.
func (s *settleRig) imagesOnly() {
	s.t.Helper()
	s.exec(`DELETE FROM git_sources`)
	s.exec(`DELETE FROM databases`)
	s.exec(`DELETE FROM services WHERE id = 2`)
	s.exec(`UPDATE services SET image_ref = 'nginx:1' WHERE id = 1`)
	s.live(1, `{"v":2,"image_ref":"nginx:1","health":{"kind":"running","timeout_s":60,"passes":3},"strategy":"blue_green","drain_s":10,"stop_grace_s":10}`)
	s.server("edge", "D1")
	s.exec(`UPDATE preview_settings SET server_name = 'edge'`)
}

// The project is made on its server: a project never changes it afterwards.
func TestSettleOnAnEnrolledServer(t *testing.T) {
	s := newSettleRig(t, nil)
	s.imagesOnly()
	s.open()
	if got := s.text(`SELECT server_name FROM projects WHERE name = 'shop-pr-1'`); got != "edge" || s.pending() != "deploy shop-pr-1/web" {
		t.Fatal(got, s.pending(), s.state())
	}
	// And a project that is previewed on an enrolled server cannot have gained a database.
	s = newSettleRig(t, nil)
	s.imagesOnly()
	s.service(9, 1, "added", "postgres:17")
	s.exec(`INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (9, 'postgres', 'app', 'app', 'x')`)
	s.open()
	if got := s.state(); !strings.Contains(got, "the database added cannot be on an enrolled server") || s.count("projects") != "1" {
		t.Fatal(got)
	}
}

// No limit (0 or none) is the preview's limit, for the main process and every other.
func TestSettleLimitsWhatHasNoLimit(t *testing.T) {
	s := newSettleRig(t, m{"memory_mb": 256, "cpus": nil})
	s.exec(`UPDATE services SET processes_json = '[{"name":"worker","command":["x"],"replicas":2,"health":{"kind":"running","timeout_s":60,"passes":3}},{"name":"small","command":["y"],"replicas":1,"memory_mb":64,"health":{"kind":"running","timeout_s":60,"passes":3}}]' WHERE id = 1`)
	s.open()
	got := s.text(`SELECT memory_mb || ' ' || (cpus_milli > 0) || ' ' || json_extract(processes_json, '$[0].memory_mb') || ' ' || (json_extract(processes_json, '$[0].cpus_milli') > 0)
		|| ' ' || json_extract(processes_json, '$[1].memory_mb') FROM services WHERE id = ?`, s.id("web"))
	if got != "256 1 256 1 64" {
		t.Fatal(got)
	}
}

// A preview that holds copied data never loses its login.
func TestSettleSeededKeepsItsLogin(t *testing.T) {
	s := newSettleRig(t, nil)
	s.exec(`UPDATE preview_settings SET seed_json = '["db"]', login_user = 'rev', login_hash = 'h'`)
	s.backup()
	s.open()
	s.end("deploy", ok)
	s.settle()
	s.end("preview_seed", ok)
	s.settle()
	s.exec(`UPDATE preview_settings SET seed_json = '[]', login_user = NULL, login_hash = NULL`)
	s.event(ev{"updated", shaB, 2, false})
	s.settle()
	if got := s.state(); got != "failed: "+seedNeedsLogin {
		t.Fatal(got)
	}
	if got := s.count("site_logins WHERE service_id = ?", s.id("web")); got != "1" {
		t.Fatal("the login is gone: ", got)
	}
}

// The panel's Docker is asked only for a fork's commit, and once per run over all previews.
func TestSettleAsksDockerOnlyForForks(t *testing.T) {
	s := newSettleRig(t, m{"max_open": 10})
	calls := 0
	s.p.PanelDockerID = func(ctx context.Context) (string, error) {
		calls++
		if _, bounded := ctx.Deadline(); !bounded {
			t.Error("asked without a bound")
		}
		return "PANEL", nil
	}
	s.event(ev{"opened", shaA, 1, false})
	add := `INSERT INTO previews(id, base_project, number, state, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at)
		SELECT ?, base_project, ?, 'creating', 0, head_ref, head_sha, event_at, provider, status_host, status_repo, expires_at, created_at, updated_at FROM previews WHERE id = 1`
	for n := 2; n <= 10; n++ {
		s.exec(add, n, n)
	}
	s.boot()
	s.p.Daily(context.Background())
	if calls != 0 {
		t.Fatalf("%d calls for own branches", calls)
	}
	s.server("fork", "D1")
	s.exec(`UPDATE preview_settings SET forks = 1, server_name = 'fork'`)
	s.exec(`UPDATE previews SET fork = 1, approved_sha = ?, approved_by = 1, approved_at = 'x', head_sha = ?, applied_sha = NULL, applied_at = NULL, project_id = NULL WHERE id IN (2, 3)`, shaB, shaB)
	s.boot()
	if calls != 1 {
		t.Fatalf("%d calls for two forks", calls)
	}
}

// A clock set back does not make each deploy older than the apply, one after another.
func TestSettleClockSetBack(t *testing.T) {
	s := newSettleRig(t, nil)
	s.open()
	s.now = s.now.Add(-time.Hour)
	s.end("deploy", ok)
	s.settle()
	s.built(shaA)
	s.settle()
	s.settle()
	if got := s.state() + "|" + s.pending(); got != "active|" {
		t.Fatal(got)
	}
}

// A push while the data is copied waits for the copy's end.
func TestSettlePushDuringACopy(t *testing.T) {
	s := newSettleRig(t, nil)
	s.exec(`UPDATE preview_settings SET seed_json = '["db"]', login_user = 'u', login_hash = 'h'`)
	s.backup()
	s.open()
	s.end("deploy", ok)
	s.settle()
	s.event(ev{"updated", shaB, 2, false})
	s.settle()
	if got := s.pending() + "|" + s.state() + "|" + s.text(`SELECT substr(applied_sha, 1, 1) FROM previews`); got != "preview_seed|creating|b" {
		t.Fatal(got)
	}
}

// An error that is no refusal does not leave "creating" with nothing said.
func TestSettleErrorIsSaid(t *testing.T) {
	s := newSettleRig(t, nil)
	s.event(ev{"opened", shaA, 1, false})
	s.exec(`CREATE TRIGGER no_jobs BEFORE INSERT ON jobs BEGIN SELECT RAISE(ABORT, 'no'); END`)
	if err := s.p.Settle(context.Background(), 1); err == nil {
		t.Fatal("no error")
	}
	if got := s.state(); got != "failed: it could not be made: see the log of ServerDock, then press Rebuild" {
		t.Fatal(got)
	}
	s.exec(`DROP TRIGGER no_jobs`)
	s.boot()
	if got := s.pending() + "|" + s.state(); got != "deploy shop-pr-1/db|creating" {
		t.Fatal(got)
	}
}

// What runs stays "active" when the person who switched previews on is demoted.
func TestSettleActiveStaysWithoutAnEnabler(t *testing.T) {
	s := newSettleRig(t, nil)
	s.activate()
	s.exec(`UPDATE users SET scope = 'read' WHERE id = 1`)
	s.settle()
	if got := s.state(); got != "active" {
		t.Fatal(got)
	}
}

// An open preview stays on its project's server when the settings name another one: that is
// the server checked and said (security L2).
func TestSettleKeepsTheProjectsServer(t *testing.T) {
	s := newSettleRig(t, nil)
	s.imagesOnly()
	s.open()
	s.server("other", "D2")
	s.exec(`UPDATE preview_settings SET server_name = 'other'`)
	list := func() string {
		t.Helper()
		out, err := readPreviews(context.Background(), s.st.R, "")
		if err != nil || len(out) != 1 {
			t.Fatal(out, err)
		}
		return out[0].Server
	}
	s.event(ev{"updated", shaB, 2, false})
	s.settle()
	if got := list() + "|" + s.text(`SELECT substr(applied_sha, 1, 1) FROM previews`) + "|" + s.state(); got != "edge|b|creating" {
		t.Fatal(got)
	}
}

// Plan 0045, 45-D: a preview of a Railpack app listens where PORT says, so it gets one unless
// the list names its own.
func TestSettleGivesARailpackPreviewItsPORT(t *testing.T) {
	for listed, want := range map[string]string{"": "3000", "8000": "8000"} {
		var vars []m
		if listed != "" {
			vars = []m{{"service": "web", "name": "PORT", "value": listed}}
		}
		s := newSettleRig(t, m{"variables": vars})
		s.exec(`UPDATE git_sources SET method = 'railpack'`)
		s.open()
		var got []string
		err := s.st.WriteTx(context.Background(), func(tx txT) error {
			env, err := s.p.Kit.Env(context.Background(), tx, s.id("web"))
			for _, v := range env {
				if v.Name == "PORT" {
					got = append(got, v.Value)
				}
			}
			return err
		})
		if err != nil || len(got) != 1 || got[0] != want {
			t.Errorf("listed %q: PORT %v, %v", listed, got, err)
		}
	}
}

// Security L2: a preview made on this server is not judged by the server the settings name
// now.
func TestSettleOnItsOwnServerAfterTheSettingsMoved(t *testing.T) {
	s := newSettleRig(t, nil)
	s.open()
	s.server("other", "D2")
	s.exec(`UPDATE preview_settings SET server_name = 'other'`)
	s.event(ev{"updated", shaB, 2, false})
	s.settle()
	if got := s.state() + "|" + s.text(`SELECT substr(applied_sha, 1, 1) FROM previews`); got != "creating|b" {
		t.Fatal(got)
	}
}
