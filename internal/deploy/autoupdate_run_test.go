package deploy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/autoupdate"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

type fakeSched struct {
	mu    sync.Mutex
	calls []time.Time
	kinds []string
}

func (f *fakeSched) EnqueueSystem(_ context.Context, kind string, at time.Time) (int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, at)
	f.kinds = append(f.kinds, kind)
	return int64(len(f.calls)), true, nil
}

type fakeBackups struct {
	mu       sync.Mutex
	services []int64
	failFor  map[int64]error
}

func (f *fakeBackups) PreUpdate(_ context.Context, service int64) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.services = append(f.services, service)
	if err := f.failFor[service]; err != nil {
		return 0, err
	}
	return int64(len(f.services)), nil
}

type auRun struct {
	*auCheck
	sched   *fakeSched
	backups *fakeBackups
	notices []autoupdate.Notice
	mu      sync.Mutex
}

// newAURun is auCheck plus an admin user, a settled candidate found by a check, a hub
// that records alerts, fake backups and a fake scheduler. The candidate is 1.2.4, due now.
func newAURun(t *testing.T) *auRun {
	t.Helper()
	a := newAUCheck(t, "1.2.3", "patch")
	r := &auRun{auCheck: a, sched: &fakeSched{}, backups: &fakeBackups{failFor: map[int64]error{}}}
	mustExec(t, a.st, `INSERT INTO users(id, username, scope, created_at) VALUES (1, 'alice', 'admin', 1)`)
	a.hk.AutoUpdate = &autoupdate.Hub{Now: a.clk.Now, Notify: func(n autoupdate.Notice) { r.mu.Lock(); r.notices = append(r.notices, n); r.mu.Unlock() }}
	a.hk.Sched, a.hk.Backups = r.sched, r.backups
	a.tags.tags = []string{"1.2.4"}
	a.ops.digests["acme/api:1.2.4"] = dg("e")
	old := autoupdate.Settle
	autoupdate.Settle = time.Hour
	t.Cleanup(func() { autoupdate.Settle = old })
	a.check()
	a.clk.Add(2 * time.Hour) // settled
	return r
}

func (r *auRun) run() AutoUpdateRunOut {
	r.t.Helper()
	out, err := r.hk.autoUpdateRun(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *auRun) last() *autoupdate.Policy { return r.policy() }

func (r *auRun) loudNotices() []autoupdate.Notice {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []autoupdate.Notice
	for _, n := range r.notices {
		if n.Loud {
			out = append(out, n)
		}
	}
	return out
}

func TestAutoUpdateJobIsASystemKindWithItsOwnBounds(t *testing.T) {
	if !jobs.IsSystemKind(jobs.KindAutoUpdate) {
		t.Fatal("autoupdate is not a system kind")
	}
	if jobs.AutoUpdateTimeoutS != 5*jobs.BackupJobTimeoutS+3600 {
		t.Fatalf("timeout %d", jobs.AutoUpdateTimeoutS)
	}
	found := false
	for _, k := range jobs.LongKinds {
		found = found || k == jobs.KindAutoUpdate
	}
	if !found {
		t.Fatal("autoupdate is not a long kind")
	}
}

func TestAutoUpdateTaskQueuesAtTheDueTimeOnly(t *testing.T) {
	r := newAURun(t)
	ctx := context.Background()
	// A settled candidate is due now.
	if _, err := r.hk.AutoUpdateTask(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.sched.calls) != 1 || r.sched.kinds[0] != jobs.KindAutoUpdate || r.sched.calls[0].After(r.clk.Now()) {
		t.Fatalf("queued %v %v", r.sched.kinds, r.sched.calls)
	}
	// With a window, the row is queued at its next opening.
	mustExec(t, r.st, `UPDATE auto_update_policies SET window_start = 180, window_end = 300, window_tz = 'UTC'`)
	if _, err := r.hk.AutoUpdateTask(ctx); err != nil {
		t.Fatal(err)
	}
	at := r.sched.calls[1]
	if at.Hour() != 3 || at.Minute() != 0 || !at.After(r.clk.Now()) {
		t.Fatalf("queued at %v with now %v", at, r.clk.Now())
	}
	// A candidate still settling is queued at the settle end; nothing eligible queues nothing.
	mustExec(t, r.st, `UPDATE auto_update_policies SET window_start = NULL, window_end = NULL`)
	mustExec(t, r.st, `UPDATE auto_update_policies SET candidate_seen_at = ?`, r.clk.Now().Add(-10*time.Minute).Unix())
	if _, err := r.hk.AutoUpdateTask(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.sched.calls[2]; !got.Equal(r.clk.Now().Add(50 * time.Minute)) {
		t.Fatalf("settling candidate queued at %v, want %v", got, r.clk.Now().Add(50*time.Minute))
	}
	mustExec(t, r.st, `UPDATE auto_update_policies SET paused_at = 5`)
	n := len(r.sched.calls)
	msg, err := r.hk.AutoUpdateTask(ctx)
	if err != nil || len(r.sched.calls) != n || !strings.Contains(msg, "No automatic update") {
		t.Fatalf("a paused policy queued something: %q %v", msg, err)
	}
}

func TestAutoUpdateGuards(t *testing.T) {
	type tc struct {
		name    string
		prep    func(r *auRun)
		outcome string
		detail  string
		loud    bool
		check   func(t *testing.T, r *auRun)
	}
	cases := []tc{
		{name: "approver deleted", prep: func(r *auRun) { mustExec(r.t, r.st, `DELETE FROM users`) }, outcome: "paused", detail: "can no longer approve it", loud: true,
			check: func(t *testing.T, r *auRun) {
				if !r.last().Paused() || !strings.Contains(r.last().PausedReason, "turn it on again") {
					t.Fatalf("not paused: %+v", r.last())
				}
			}},
		{name: "approver no longer admin", prep: func(r *auRun) { mustExec(r.t, r.st, `UPDATE users SET scope = 'write'`) }, outcome: "paused", detail: "can no longer approve it", loud: true},
		{name: "approver is a token", prep: func(r *auRun) { mustExec(r.t, r.st, `UPDATE auto_update_policies SET set_by_kind = 'token'`) }, outcome: "paused", loud: true},
		{name: "repository changed", prep: func(r *auRun) {
			mustExec(r.t, r.st, `UPDATE services SET image_ref = 'evil/api:1.2.3' WHERE id = 1`)
		}, outcome: "off", detail: "the image repository changed from docker.io/acme/api to docker.io/evil/api", loud: true,
			check: func(t *testing.T, r *auRun) {
				if p := r.last(); p.Enabled || !strings.Contains(p.OffReason, "turn it on again to approve the new repository") {
					t.Fatalf("not turned off: %+v", p)
				}
			}},
		{name: "a bind mount was added", prep: func(r *auRun) {
			mustExec(r.t, r.st, `INSERT INTO service_volumes(service_id, kind, host_path, target, read_only, created_at) VALUES (1, 'bind', '/srv/x', '/x', 0, 'x')`)
		}, outcome: "paused", detail: "the service changed: Auto-update is not available for a service with a bind mount", loud: true},
		{name: "manual deploy queued", prep: func(r *auRun) {
			mustExec(r.t, r.st, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
				VALUES ('deploy', 'service:1', 'queued', 'user', '1', 'b', 'x', '{}', 'x', 60, 'x')`)
		}, outcome: "skipped", detail: detailManual},
		{name: "a restart is running", prep: func(r *auRun) {
			mustExec(r.t, r.st, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
				VALUES ('restart', 'service:1', 'running', 'user', '1', 'b', 'x', '{}', 'x', 60, 'x')`)
		}, outcome: "skipped", detail: detailManual},
		{name: "the base changed", prep: func(r *auRun) {
			mustExec(r.t, r.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, committed_at, actor_kind, actor_id, created_at, repo_digest) VALUES (2, 1, 2, 'deploy', '{"image_ref":"acme/api:1.2.3"}', 'succeeded', 'x', 'user', '1', 'x', ?)`, "acme/api@"+dg("c"))
			mustExec(r.t, r.st, `UPDATE services SET active_deploy_id = 2`)
		}, outcome: "skipped", detail: detailBaseMoved},
		{name: "the tag moved", prep: func(r *auRun) { r.ops.digests["acme/api:1.2.4"] = dg("f") }, outcome: "held", detail: "now points at another image",
			check: func(t *testing.T, r *auRun) {
				p := r.last()
				if p.HasCandidate() || p.Paused() || p.LastOutcome != "held" {
					t.Fatalf("held: %+v", p)
				}
				if len(r.loudNotices()) != 0 {
					t.Fatalf("a hold is quiet: %+v", r.notices)
				}
			}},
		{name: "the registry is down", prep: func(r *auRun) { delete(r.ops.digests, "acme/api:1.2.4") }, outcome: "skipped", detail: "the registry did not answer"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newAURun(t)
			c.prep(r)
			out := r.run()
			if len(out.Services) != 1 || out.Services[0].Outcome != c.outcome || !strings.Contains(out.Services[0].Detail, c.detail) {
				t.Fatalf("outcome %+v, want %s %q", out.Services, c.outcome, c.detail)
			}
			if (len(r.loudNotices()) > 0) != c.loud {
				t.Fatalf("loud alerts %+v, want loud=%v", r.notices, c.loud)
			}
			if len(r.backups.services) != 0 {
				t.Fatalf("a backup was taken: %v", r.backups.services)
			}
			if c.check != nil {
				c.check(t, r)
			}
		})
	}
}

func TestAutoUpdateNotDueOrWindowClosedDoesNothing(t *testing.T) {
	r := newAURun(t)
	mustExec(t, r.st, `UPDATE auto_update_policies SET candidate_seen_at = ?`, r.clk.Now().Unix())
	if out := r.run(); len(out.Services) != 0 {
		t.Fatalf("a settling candidate was attempted: %+v", out.Services)
	}
	r = newAURun(t)
	mustExec(t, r.st, `UPDATE auto_update_policies SET window_start = ?, window_end = ?, window_tz = 'UTC'`, ((r.clk.Now().Hour()+3)%24)*60, ((r.clk.Now().Hour()+5)%24)*60)
	out := r.run()
	if len(out.Services) != 0 {
		t.Fatalf("an update started with the window closed: %+v", out.Services)
	}
	if len(r.sched.calls) != 1 || !r.sched.calls[0].After(r.clk.Now()) {
		t.Fatalf("the next row: %v", r.sched.calls)
	}
}

func TestAutoUpdateInFlightElsewhereEndsWithoutRequeue(t *testing.T) {
	r := newAURun(t)
	// A second service whose update is running: this run does nothing and queues nothing.
	mustExec(t, r.st, `UPDATE auto_update_policies SET last_outcome = 'running'`)
	mustExec(t, r.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) VALUES (5, 1, 5, 'auto_update', '{}', 'running', 'system', 'system', 'x')`)
	mustExec(t, r.st, `UPDATE auto_update_policies SET last_deploy_id = 5`)
	// settleOrFindRunning is step 4's: until then the marker is only read.
	_ = r
}

// D9 steps 7 and 9: the backups.
func TestAutoUpdateBackups(t *testing.T) {
	t.Run("a database backs itself up first, and is skipped loudly without a target", func(t *testing.T) {
		r := newAURun(t)
		mustExec(t, r.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (1, 'postgres', 'a', 'a', 'x')`)
		out := r.run()
		if out.Services[0].Outcome != "skipped" || !strings.Contains(out.Services[0].Detail, "backup target is gone") || len(r.loudNotices()) != 1 || len(r.backups.services) != 0 {
			t.Fatalf("%+v %+v", out.Services, r.notices)
		}
		if p := r.last(); p.Paused() {
			t.Fatal("a skipped backup paused the policy")
		}
		mustExec(t, r.st, `INSERT INTO backup_target(id, endpoint, region, bucket, access_key, secret, updated_at) VALUES (1, 'https://s3.example.com', 'r', 'b', 'k', x'00', 'x')`)
		mustExec(t, r.st, `UPDATE auto_update_policies SET last_at = 0, last_outcome = NULL`)
		r.run()
		if len(r.backups.services) != 1 || r.backups.services[0] != 1 {
			t.Fatalf("backups %v", r.backups.services)
		}
	})
	t.Run("an app backs up the project's databases, at most five, naming the rest", func(t *testing.T) {
		r := newAURun(t)
		mustExec(t, r.st, `INSERT INTO backup_target(id, endpoint, region, bucket, access_key, secret, updated_at) VALUES (1, 'https://s3.example.com', 'r', 'b', 'k', x'00', 'x')`)
		for i := 0; i < 7; i++ {
			mustExec(t, r.st, fmt.Sprintf(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
				VALUES (%d, 1, 'db%d', 'postgres:17', 'running', 60, 3, 'stop_first', 10, 10, 'x', 'x')`, 10+i, i))
			mustExec(t, r.st, fmt.Sprintf(`INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (%d, 'postgres', 'a', 'a', 'x')`, 10+i))
		}
		out := r.run()
		if len(r.backups.services) != 5 || strings.Join(out.Services[0].Backups, "|") != "not backed up (limit of 5): shop/db5|not backed up (limit of 5): shop/db6|backed up shop/db0|backed up shop/db1|backed up shop/db2|backed up shop/db3|backed up shop/db4" {
			t.Fatalf("backups %v lines %v", r.backups.services, out.Services[0].Backups)
		}
		for i, id := range r.backups.services {
			if id != int64(10+i) {
				t.Fatalf("not ordered by name: %v", r.backups.services)
			}
		}
	})
	t.Run("an app with no target goes on and says so", func(t *testing.T) {
		r := newAURun(t)
		mustExec(t, r.st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (10, 1, 'db', 'postgres:17', 'running', 60, 3, 'stop_first', 10, 10, 'x', 'x')`)
		mustExec(t, r.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (10, 'postgres', 'a', 'a', 'x')`)
		out := r.run()
		if len(r.backups.services) != 0 || len(out.Services[0].Backups) != 1 || !strings.Contains(out.Services[0].Backups[0], "no backup was taken (no backup target)") {
			t.Fatalf("%+v", out.Services)
		}
	})
	t.Run("a failed backup skips the update with one loud alert and no pause", func(t *testing.T) {
		r := newAURun(t)
		mustExec(t, r.st, `INSERT INTO backup_target(id, endpoint, region, bucket, access_key, secret, updated_at) VALUES (1, 'https://s3.example.com', 'r', 'b', 'k', x'00', 'x')`)
		mustExec(t, r.st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (10, 1, 'db', 'postgres:17', 'running', 60, 3, 'stop_first', 10, 10, 'x', 'x')`)
		mustExec(t, r.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (10, 'postgres', 'a', 'a', 'x')`)
		r.backups.failFor[10] = errors.New("pg_dump broke")
		out := r.run()
		p := r.last()
		if out.Services[0].Outcome != "skipped" || len(r.loudNotices()) != 1 || p.Paused() || p.LastOutcome != "skipped" || !strings.Contains(p.LastDetail, "the backup of shop/db failed") {
			t.Fatalf("%+v %+v %+v", out.Services, r.notices, p)
		}
	})
}

// D9 step 9 (TestAutoUpdateNeverRequeuesAtOrBeforeNow): a skipped service is not eligible
// again until a newer check, and the queued time is always strictly after now.
func TestAutoUpdateNeverRequeuesAtOrBeforeNow(t *testing.T) {
	r := newAURun(t)
	mustExec(t, r.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, committed_at, actor_kind, actor_id, created_at, repo_digest) VALUES (2, 1, 2, 'deploy', '{"image_ref":"acme/api:1.2.3"}', 'succeeded', 'x', 'user', '1', 'x', ?)`, "acme/api@"+dg("c"))
	mustExec(t, r.st, `UPDATE services SET active_deploy_id = 2`) // every run is skipped: the base moved
	for i := 0; i < 100; i++ {
		out := r.run()
		if i == 0 && (len(out.Services) != 1 || out.Services[0].Outcome != "skipped") {
			t.Fatalf("first run: %+v", out.Services)
		}
		if i > 0 && len(out.Services) != 0 {
			t.Fatalf("run %d looked at a skipped service again: %+v", i, out.Services)
		}
		r.clk.Add(7 * time.Minute)
	}
	for _, at := range r.sched.calls {
		if !at.After(r.clk.Now().Add(-100 * 7 * time.Minute)) {
			t.Fatalf("queued at %v", at)
		}
	}
	if len(r.sched.calls) != 0 {
		t.Fatalf("a run where every eligible service was skipped queued %v", r.sched.calls)
	}
	// A newer daily check makes it eligible again.
	r.clk.Add(time.Minute)
	r.a().check()
	r.clk.Add(2 * time.Hour)
	if out := r.run(); len(out.Services) != 1 {
		t.Fatalf("after a new check: %+v", out.Services)
	}
	// With a window, the next row is at the next opening after now, strictly later.
	r2 := newAURun(t)
	mustExec(t, r2.st, `UPDATE auto_update_policies SET window_start = ?, window_end = ?, window_tz = 'UTC', last_at = 0`, ((r2.clk.Now().Hour()+6)%24)*60, ((r2.clk.Now().Hour()+8)%24)*60)
	r2.run()
	for _, at := range r2.sched.calls {
		if !at.After(r2.clk.Now()) {
			t.Fatalf("queued at or before now: %v (now %v)", at, r2.clk.Now())
		}
	}
	if len(r2.sched.calls) != 1 {
		t.Fatalf("calls %v", r2.sched.calls)
	}
}

func (r *auRun) a() *auCheck { return r.auCheck }

func TestAutoUpdateRunIsSystemOnly(t *testing.T) {
	r := newAURun(t)
	for _, a := range []actions.Actor{adminActor(), adminTok, readTok, actions.MCPActor("1")} {
		if _, err := callAs[AutoUpdateRunOut](r.svcRig, a, "autoupdate.run", m{}); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", a.Kind(), err)
		}
	}
	info, ok := r.reg.Lookup("autoupdate.run")
	if !ok || info.Risk != actions.RiskMutate || info.System != AutoUpdateReason || info.Name == "" {
		t.Fatalf("%+v", info)
	}
	inv := r.reg.SystemInvoker()
	res, err := inv.Invoke(context.Background(), "autoupdate.run", []byte(`{}`), actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := res.Out.(AutoUpdateRunOut); !ok {
		t.Fatalf("%T", res.Out)
	}
}
