package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/autoupdate"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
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
	during   func() // run while a backup is taken
}

func (f *fakeBackups) PreUpdate(_ context.Context, service int64) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.services = append(f.services, service)
	if f.during != nil {
		f.during()
	}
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
func newAURun(t *testing.T, prep ...func(*hkRig)) *auRun {
	t.Helper()
	a := newAUCheck(t, "1.2.3", "patch", prep...)
	r := &auRun{auCheck: a, sched: &fakeSched{}, backups: &fakeBackups{failFor: map[int64]error{}}}
	mustExec(t, a.st, `INSERT INTO users(id, username, scope, password_hash, totp_confirmed_at, created_at) VALUES (1, 'alice', 'admin', 'x', 2, 1)`)
	a.hk.AutoUpdate = &autoupdate.Hub{Now: a.clk.Now, Notify: func(n autoupdate.Notice) { r.mu.Lock(); r.notices = append(r.notices, n); r.mu.Unlock() }}
	a.hk.Sched, a.hk.Backups, a.hk.Queue = r.sched, r.backups, jobs.NewStore(a.st, nil)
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
	for _, a := range []actions.Actor{adminActor(), adminTok, readTok, actions.MCPActor("1", actions.RoleAdmin)} {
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

func TestAutoUpdateQueuesThePinnedDeployAsTheSystem(t *testing.T) {
	r := newAURun(t)
	out := r.run()
	if len(out.Services) != 1 || out.Services[0].Outcome != "running" {
		t.Fatalf("%+v", out.Services)
	}
	var kind, actor, raw, blob string
	var jobID int64
	if err := r.st.R.QueryRow(`SELECT d.kind, d.actor_kind, d.snapshot_json, j.actor_blob, j.id FROM deploys d JOIN jobs j ON j.id = d.job_id WHERE d.kind = 'auto_update'`).
		Scan(&kind, &actor, &raw, &blob, &jobID); err != nil {
		t.Fatal(err)
	}
	var snap Snapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		t.Fatal(err)
	}
	if actor != "system" || blob != jobs.SystemActorBlob || snap.ImageRef != "acme/api:1.2.4" || snap.PinDigest != dg("e") || snap.FromRef != "acme/api:1.2.3" {
		t.Fatalf("%s %s %+v", actor, blob, snap)
	}
	// The service's desired image changes at commit, never at enqueue.
	var image string
	r.st.R.QueryRow(`SELECT image_ref FROM services WHERE id = 1`).Scan(&image)
	if image != "acme/api:1.2.3" {
		t.Fatalf("image_ref moved at enqueue: %s", image)
	}
	p := r.last()
	if !p.Running() || p.LastDeploy == 0 || p.LastFrom != "1.2.3" || p.LastTo != "1.2.4" {
		t.Fatalf("marker %+v", p)
	}
	// One in flight: a second run does nothing and queues nothing, however many are due.
	n := len(r.sched.calls)
	if again := r.run(); len(again.Services) != 0 || len(r.sched.calls) != n {
		t.Fatalf("a run while one is in flight: %+v %v", again.Services, r.sched.calls)
	}
}

func TestAutoUpdateMarkerNeverStaysRunning(t *testing.T) {
	r := newAURun(t)
	r.run()
	p := r.last()
	// The deploy ended some other way (the process stopped): the boot pass settles it.
	mustExec(t, r.st, `UPDATE deploys SET status = 'failed' WHERE id = ?`, p.LastDeploy)
	if n, err := SettleAutoUpdateMarkers(context.Background(), r.st, r.clk.Now()); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if p := r.last(); p.Running() || p.LastOutcome != "failed" {
		t.Fatalf("%+v", p)
	}
	// A deploy that is still queued or running is left alone.
	mustExec(t, r.st, `UPDATE auto_update_policies SET last_outcome = 'running'`)
	mustExec(t, r.st, `UPDATE deploys SET status = 'running' WHERE kind = 'auto_update'`)
	if n, _ := SettleAutoUpdateMarkers(context.Background(), r.st, r.clk.Now()); n != 0 {
		t.Fatalf("settled a live update: %d", n)
	}
	// A superseded or cancelled deploy settles the marker where it ends.
	mustExec(t, r.st, `UPDATE deploys SET status = 'superseded' WHERE kind = 'auto_update'`)
	if p := r.last(); p.LastOutcome != "superseded" {
		t.Fatalf("trigger: %+v", p)
	}
}

func TestSnapshotPinDigestIsValidated(t *testing.T) {
	base := Snapshot{V: SnapshotVersion, ImageRef: "acme/api:1.2.4", Health: SnapHealth{Kind: "running", TimeoutS: 60, Passes: 3},
		Strategy: jobs.StrategyBlueGreen, DrainS: 10, StopGraceS: 10, PinDigest: dg("e"), FromRef: "acme/api:1.2.3"}
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*Snapshot){
		"bad digest":       func(s *Snapshot) { s.PinDigest = "sha256:xyz" },
		"other repository": func(s *Snapshot) { s.FromRef = "evil/api:1.2.3" },
		"pin without from": func(s *Snapshot) { s.FromRef = "" },
		"from without pin": func(s *Snapshot) { s.PinDigest = "" },
		"pin and image id": func(s *Snapshot) { s.ImageID = img(1) },
	} {
		s := base
		mod(&s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	_ = policy.ParseRef
}

// newAURunner is the part of a Runner the recorder and the run-time guards use.
func newAURunner(r *auRun) *Runner {
	hub := r.hk.AutoUpdate
	return &Runner{cfg: RunnerConfig{DB: r.st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: r.clk.Now, AutoUpdate: hub}}
}

func TestAutoUpdateRecorderMapsOutcomes(t *testing.T) {
	type tc struct {
		name, status, code, appSafe string
		outcome                     string
		paused, loud                bool
		skip                        bool
	}
	for _, c := range []tc{
		{"succeeded", StatusSucceeded, "", AppSafeYes, "succeeded", false, false, false},
		{"rolled back", StatusFailed, CodeHealthTimeout, AppSafeYes, "rolled_back", true, true, false},
		{"failed pull", StatusFailed, CodePullFailed, AppSafeYes, "failed", true, true, false},
		{"app safe unknown", StatusFailed, CodeSwitchFailed, AppSafeUnknown, "rolled_back", true, true, false},
		{"major version", StatusFailed, CodeMajorVersion, AppSafeYes, "held", false, false, true},
		{"image mismatch", StatusFailed, CodeImageMismatch, AppSafeYes, "held", false, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newAURun(t)
			r.run()
			rn := &run{deploy: r.last().LastDeploy, svc: svcInfo{id: 1, project: "shop", name: "api", deployNumber: 2, hasActive: true},
				snap: Snapshot{ImageRef: "acme/api:1.2.4", FromRef: "acme/api:1.2.3"}}
			rr := newAURunner(r)
			var after int
			rr.cfg.AfterAutoUpdate = func(context.Context) { after++ }
			r.mu.Lock()
			r.notices = nil
			r.mu.Unlock()
			rr.recordAutoUpdate(context.Background(), rn, c.status, c.code, c.appSafe, true)
			p := r.last()
			if p.LastOutcome != c.outcome || p.Paused() != c.paused || (len(r.loudNotices()) == 1) != c.loud || (p.SkipDigest != "") != c.skip || after != 1 {
				t.Fatalf("%+v loud=%v after=%d", p, r.loudNotices(), after)
			}
			if c.appSafe == AppSafeUnknown && !strings.Contains(r.loudNotices()[0].Detail, "Check the app now") {
				t.Fatalf("unknown app_safe not said: %q", r.loudNotices()[0].Detail)
			}
			// Idempotent: a second recording changes nothing.
			rr.recordAutoUpdate(context.Background(), rn, StatusFailed, CodePullFailed, AppSafeYes, true)
			if q := r.last(); q.LastOutcome != c.outcome {
				t.Fatalf("second record changed %s to %s", c.outcome, q.LastOutcome)
			}
		})
	}
	// A run that will be retried records nothing.
	r := newAURun(t)
	r.run()
	rr := newAURunner(r)
	rr.recordAutoUpdate(context.Background(), &run{deploy: r.last().LastDeploy, svc: svcInfo{id: 1}}, StatusFailed, CodePullFailed, AppSafeYes, false)
	if !r.last().Running() {
		t.Fatal("a non-final result settled the marker")
	}
}

func TestAutoUpdateRunTimeGuards(t *testing.T) {
	for name, mod := range map[string]func(r *auRun){
		"paused":                func(r *auRun) { mustExec(t, r.st, `UPDATE auto_update_policies SET paused_at = 5`) },
		"approver gone":         func(r *auRun) { mustExec(t, r.st, `DELETE FROM users`) },
		"image changed by hand": func(r *auRun) { mustExec(t, r.st, `UPDATE services SET image_ref = 'acme/api:1.9.9'`) },
		"repository changed":    func(r *auRun) { mustExec(t, r.st, `UPDATE services SET image_ref = 'evil/api:1.2.3'`) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newAURun(t)
			r.run()
			mod(r)
			rr := newAURunner(r)
			ran := false
			rr.exec = func(context.Context, actions.Call, int64) (RunDeployOut, error) {
				ran = true
				return RunDeployOut{}, nil
			}
			var jobID int64
			r.st.R.QueryRow(`SELECT job_id FROM deploys WHERE kind = 'auto_update'`).Scan(&jobID)
			_, err := rr.runAutoUpdate(context.Background(), actions.Call{}, jobID)
			if !errors.Is(err, actions.ErrDenied) || ran {
				t.Fatalf("err %v ran %v", err, ran)
			}
			if p := r.last(); p.Running() {
				t.Fatalf("marker still running: %+v", p)
			}
		})
	}
	r := newAURun(t)
	r.run()
	rr := newAURunner(r)
	ran := false
	rr.exec = func(context.Context, actions.Call, int64) (RunDeployOut, error) {
		ran = true
		return RunDeployOut{Status: "succeeded"}, nil
	}
	var jobID int64
	r.st.R.QueryRow(`SELECT job_id FROM deploys WHERE kind = 'auto_update'`).Scan(&jobID)
	if _, err := rr.runAutoUpdate(context.Background(), actions.Call{}, jobID); err != nil || !ran {
		t.Fatalf("a valid policy did not run: %v", err)
	}
}

// Only an automatic update's deploy runs as the system: the job's columns, its fixed blob
// and the deploy's kind must all agree, and anything else is refused and audited.
func TestOnlyAutoUpdateDeploysRunAsSystem(t *testing.T) {
	h := newHookRig(t)
	sys := jobs.Actor{Kind: "system", ID: "system", Blob: jobs.SystemActorBlob}
	st := h.r.cfg.DB
	mustExec(t, st, `INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	mustExec(t, st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 'web', 'nginx:1.27.3', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x')`)
	job := func(id int64, kind string) {
		mustExec(t, st, `INSERT INTO jobs(id, kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
			VALUES (?, 'deploy', 'service:' || ?, 'queued', 'system', 'system', 'system', 'x', '{}', 'x', 60, 'x')`, id, id)
		mustExec(t, st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, job_id)
			VALUES (?, 1, ?, ?, '{}', 'queued', 'system', 'system', 'x', ?)`, id, id, kind, id)
	}
	job(1, "deploy")
	job(2, "redeploy")
	job(3, "auto_update")
	run := func(id int64, mod func(*jobs.Job)) error {
		j := jobs.Job{ID: id, Kind: jobs.KindDeploy, Attempt: 1, Actor: sys, Payload: []byte(`{}`)}
		if mod != nil {
			mod(&j)
		}
		return h.r.Run(context.Background(), j)
	}
	for _, id := range []int64{1, 2, 99} {
		if err := run(id, nil); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("job %d: %v", id, err)
		}
	}
	for name, mod := range map[string]func(*jobs.Job){
		"another blob": func(j *jobs.Job) { j.Actor.Blob = "x" },
		"another id":   func(j *jobs.Job) { j.Actor.ID = "other" },
		"a restart":    func(j *jobs.Job) { j.Kind = jobs.KindRestart },
	} {
		if err := run(3, mod); err == nil || h.n() != 0 {
			t.Errorf("%s: err %v, ran %d", name, err, h.n())
		}
	}
	if h.n() != 0 {
		t.Fatalf("a refused job ran %d times", h.n())
	}
}

// A policy turned off while its update is queued: the deploy ends cancelled, nothing runs,
// and the marker is settled in the same step.
func TestAutoUpdateTurnedOffEndsTheQueuedDeployCancelled(t *testing.T) {
	r := newAURun(t)
	r.run()
	mustExec(t, r.st, `UPDATE auto_update_policies SET enabled = 0`)
	rr := newAURunner(r)
	ran := false
	rr.exec = func(context.Context, actions.Call, int64) (RunDeployOut, error) {
		ran = true
		return RunDeployOut{}, nil
	}
	var jobID int64
	r.st.R.QueryRow(`SELECT job_id FROM deploys WHERE kind = 'auto_update'`).Scan(&jobID)
	out, err := rr.runAutoUpdate(context.Background(), actions.Call{}, jobID)
	var status string
	r.st.R.QueryRow(`SELECT status FROM deploys WHERE kind = 'auto_update'`).Scan(&status)
	if err != nil || ran || out.Status != StatusCancelled || status != "cancelled" || r.last().LastOutcome != "cancelled" {
		t.Fatalf("%v ran=%v %+v deploy=%s marker=%s", err, ran, out, status, r.last().LastOutcome)
	}
}

// Every run-time guard of D10 refuses, pauses (except for a policy turned off or paused
// already) and settles the marker; a facts error refuses too.
func TestAutoUpdateRunTimeGuardsD10(t *testing.T) {
	for name, c := range map[string]struct {
		mod    func(r *auRun)
		paused bool
	}{
		"marker is not this deploy": {func(r *auRun) { mustExec(t, r.st, `UPDATE auto_update_policies SET last_outcome = 'succeeded'`) }, false},
		"candidate moved":           {func(r *auRun) { mustExec(t, r.st, `UPDATE auto_update_policies SET candidate_digest = 'sha256:other'`) }, true},
		"digest on the skip list":   {func(r *auRun) { mustExec(t, r.st, `UPDATE auto_update_policies SET skip_digest = candidate_digest`) }, true},
		"window closed": {func(r *auRun) {
			h := r.clk.Now().Hour()
			mustExec(t, r.st, `UPDATE auto_update_policies SET window_start = ?, window_end = ?, window_tz = 'UTC'`, ((h+3)%24)*60, ((h+5)%24)*60)
		}, true},
		"a bind mount appeared": {func(r *auRun) {
			mustExec(t, r.st, `INSERT INTO service_volumes(service_id, kind, host_path, target, read_only, created_at) VALUES (1, 'bind', '/srv/x', '/x', 0, 'x')`)
		}, true},
		"the facts cannot be read":  {func(r *auRun) { mustExec(t, r.st, `DROP TABLE git_sources`) }, true},
		"approver changed password": {func(r *auRun) { mustExec(t, r.st, `UPDATE users SET password_changed_at = 5000`) }, true},
		"approver id reused":        {func(r *auRun) { mustExec(t, r.st, `UPDATE users SET created_at = 5000`) }, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAURun(t)
			r.run()
			c.mod(r)
			rr := newAURunner(r)
			ran := false
			rr.exec = func(context.Context, actions.Call, int64) (RunDeployOut, error) {
				ran = true
				return RunDeployOut{}, nil
			}
			var jobID int64
			r.st.R.QueryRow(`SELECT job_id FROM deploys WHERE kind = 'auto_update'`).Scan(&jobID)
			_, err := rr.runAutoUpdate(context.Background(), actions.Call{}, jobID)
			if !errors.Is(err, actions.ErrDenied) || ran {
				t.Fatalf("err %v ran %v", err, ran)
			}
			p := r.last()
			if p.Paused() != c.paused {
				t.Fatalf("paused=%v want %v: %+v", p.Paused(), c.paused, p)
			}
			if name != "marker is not this deploy" && p.Running() {
				t.Fatalf("marker still running")
			}
		})
	}
}

// A failure the runner could not record is settled by the queue's backstop and pauses the
// policy; a restart settles the same way.
func TestAutoUpdateBackstopSettlesAndPauses(t *testing.T) {
	r := newAURun(t)
	r.run()
	p := r.last()
	var job int64
	r.st.R.QueryRow(`SELECT job_id FROM deploys WHERE kind = 'auto_update'`).Scan(&job)
	js := jobs.NewStore(r.st, nil)
	mustExec(t, r.st, `UPDATE jobs SET state = 'running', boot_id = 'b' WHERE id = ?`, job)
	if err := js.Finish(context.Background(), job, jobs.StateFailed, "boom"); err != nil {
		t.Fatal(err)
	}
	if q := r.last(); q.LastOutcome != "failed" || !q.Paused() || q.LastDeploy != p.LastDeploy {
		t.Fatalf("%+v", q)
	}
	// The boot pass: a failed end pauses too.
	r2 := newAURun(t)
	r2.run()
	mustExec(t, r2.st, `UPDATE deploys SET status = 'failed' WHERE kind = 'auto_update'`)
	if n, err := SettleAutoUpdateMarkers(context.Background(), r2.st, r2.clk.Now()); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if q := r2.last(); q.LastOutcome != "failed" || !q.Paused() {
		t.Fatalf("boot pass: %+v", q)
	}
	// The daily task settles first.
	r3 := newAURun(t)
	r3.run()
	mustExec(t, r3.st, `UPDATE deploys SET status = 'failed' WHERE kind = 'auto_update'`)
	if _, err := r3.hk.AutoUpdateTask(context.Background()); err != nil {
		t.Fatal(err)
	}
	if q := r3.last(); q.Running() || !q.Paused() {
		t.Fatalf("task: %+v", q)
	}
}

// A service is looked at once per run, a failing write cannot make the run spin, and a
// clock that stepped back changes nothing.
func TestAutoUpdateRunDoesNotSpinOnAFailedWriteOrABackwardsClock(t *testing.T) {
	r := newAURun(t)
	mustExec(t, r.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, committed_at, actor_kind, actor_id, created_at, repo_digest) VALUES (2, 1, 2, 'deploy', '{}', 'succeeded', 'x', 'user', '1', 'x', ?)`, "acme/api@"+dg("c"))
	mustExec(t, r.st, `UPDATE services SET active_deploy_id = 2`) // every attempt is skipped
	mustExec(t, r.st, `CREATE TRIGGER au_fail BEFORE UPDATE ON auto_update_policies BEGIN SELECT RAISE(ABORT, 'no'); END`)
	for i := 0; i < 3; i++ {
		if out := r.run(); len(out.Services) != 1 {
			t.Fatalf("run %d looked at %d services", i, len(out.Services))
		}
	}
	mustExec(t, r.st, `DROP TRIGGER au_fail`)
	r.run() // the write works now: last_at is at least the check time
	r.clk.Add(-24 * time.Hour)
	if out := r.run(); len(out.Services) != 0 {
		t.Fatalf("a clock that stepped back made it eligible again: %+v", out.Services)
	}
}

func TestAutoUpdateWaitsWhileSavedSettingsAreNotDeployed(t *testing.T) {
	r := newAURun(t)
	mustExec(t, r.st, `UPDATE services SET memory_mb = 256 WHERE id = 1`)
	out := r.run()
	if len(out.Services) != 1 || out.Services[0].Outcome != "skipped" || out.Services[0].Detail != detailSettings {
		t.Fatalf("%+v", out.Services)
	}
	var n int
	r.st.R.QueryRow(`SELECT count(*) FROM deploys WHERE kind = 'auto_update'`).Scan(&n)
	if n != 0 {
		t.Fatal("a deploy was queued")
	}
}

func TestAutoUpdateSuccessClearsTheSkipList(t *testing.T) {
	r := newAURun(t)
	r.run()
	mustExec(t, r.st, `UPDATE auto_update_policies SET skip_digest = 'sha256:old'`)
	rn := &run{deploy: r.last().LastDeploy, svc: svcInfo{id: 1, project: "shop", name: "api", deployNumber: 2, hasActive: true}, snap: Snapshot{ImageRef: "acme/api:1.2.4", FromRef: "acme/api:1.2.3"}}
	newAURunner(r).recordAutoUpdate(context.Background(), rn, StatusSucceeded, "", AppSafeYes, true)
	if p := r.last(); p.SkipDigest != "" || p.LastOutcome != "succeeded" {
		t.Fatalf("%+v", p)
	}
}

// A redeploy or rollback to an automatic update's deploy runs the image it recorded and
// never pulls by the pin or touches the image reference.
func TestPinnedDropsTheAutoUpdatePin(t *testing.T) {
	snap := Snapshot{V: SnapshotVersion, ImageRef: "acme/api:1.2.4", Health: SnapHealth{Kind: "running", TimeoutS: 60, Passes: 3}, Strategy: jobs.StrategyBlueGreen,
		DrainS: 10, StopGraceS: 10, PinDigest: dg("e"), FromRef: "acme/api:1.2.3"}
	raw, _ := snap.Marshal()
	id := sql.NullString{String: img(1), Valid: true}
	digest := sql.NullString{String: "acme/api@" + dg("e"), Valid: true}
	got, err := pinned(string(raw), id, digest)
	if err != nil || got.PinDigest != "" || got.FromRef != "" || got.ImageID != img(1) || got.RepoDigest != "acme/api@"+dg("e") {
		t.Fatalf("%v %+v", err, got)
	}
	if !digestPullable(string(raw), id, digest) {
		t.Fatal("a rollback to an auto-update deploy is not offered as pull again")
	}
	if digestPullable(string(raw), id, sql.NullString{}) {
		t.Fatal("pullable without a digest")
	}
}

// An app that a restore holds is not updated: nothing is backed up for it and nothing fails
// loudly. A hold that comes while the backups run still stops the deploy.
func TestAutoUpdateOfAHeldApp(t *testing.T) {
	setUp := func(t *testing.T) (*auRun, int) {
		r := newAURun(t)
		mustExec(t, r.st, `INSERT INTO backup_target(id, endpoint, region, bucket, access_key, secret, updated_at) VALUES (1, 'https://s3.example.com', 'r', 'b', 'k', x'00', 'x')`)
		// A database beside the app: the update backs it up first.
		mustExec(t, r.st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (10, 1, 'db', 'postgres:17', 'running', 60, 3, 'stop_first', 10, 10, 'x', 'x')`)
		mustExec(t, r.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (10, 'postgres', 'a', 'a', 'x')`)
		var n int
		if err := r.st.R.QueryRow(`SELECT count(*) FROM deploys`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return r, n
	}
	refused := func(t *testing.T, r *auRun, deploys int, detail string, outcome string) {
		t.Helper()
		var n int
		if err := r.st.R.QueryRow(`SELECT count(*) FROM deploys`).Scan(&n); err != nil || n != deploys || outcome == "queued" {
			t.Fatalf("%d deploys, %s (%s) %v", n, outcome, detail, err)
		}
		if !strings.Contains(detail, RestoreHeldMessage) {
			t.Errorf("%s: %q", outcome, detail)
		}
	}
	t.Run("held before", func(t *testing.T) {
		r, deploys := setUp(t)
		mustExec(t, r.st, `UPDATE services SET restore_hold = 1 WHERE id = 1`)
		out := r.run()
		refused(t, r, deploys, out.Services[0].Detail, out.Services[0].Outcome)
		if len(r.backups.services) != 0 || len(r.loudNotices()) != 0 {
			t.Errorf("backups %v, notices %+v", r.backups.services, r.notices)
		}
	})
	t.Run("held during the backups", func(t *testing.T) {
		r, deploys := setUp(t)
		r.backups.during = func() { mustExec(t, r.st, `UPDATE services SET restore_hold = 1 WHERE id = 1`) }
		out := r.run()
		refused(t, r, deploys, out.Services[0].Detail, out.Services[0].Outcome)
		if len(r.backups.services) != 1 {
			t.Errorf("backups %v", r.backups.services)
		}
	})
}
