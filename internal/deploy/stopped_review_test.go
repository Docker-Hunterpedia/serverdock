package deploy

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// Findings of the systems and security reviews of plan 0052, each with the case that showed it.

// R1: a Stop of an app on a server that is away is not done, and nothing of it is asked of
// this server's Docker.
func TestAStopOnAServerThatIsAwayFails(t *testing.T) {
	var failed, done atomic.Int32
	fs := newFakeJobServers()
	g := newRRig(t, func(c *RunnerConfig) {
		fs.routes = NewServerRoutes(c.DB, fs.px, nil, "web1")
		c.Servers = fs
		c.OnStop = func(_ int64, ok bool, _ string) {
			if ok {
				done.Add(1)
			} else {
				failed.Add(1)
			}
		}
	})
	mustExec(t, g.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	mustExec(t, g.st, `DROP TRIGGER projects_server_fixed`)
	mustExec(t, g.st, `UPDATE projects SET server_name = 'web1' WHERE id = 1`)
	g.start(false)
	// The server is there when Stop is pressed and gone when the job runs.
	fs.err = errors.New("web1 is not connected")
	out, err := g.sched.EnqueueStop(context.Background(), jobs.PowerJob{ServiceID: g.svc, Actor: jobs.ActorOf(stopAdmin), TimeoutS: 60, ByAdmin: true})
	if err != nil {
		t.Fatal(err)
	}
	if s := g.wait(out.JobID); s != jobs.StateFailed {
		t.Errorf("the job %s", s)
	}
	if calls := g.ops.names(); len(calls) != 0 {
		t.Errorf("this server's Docker was asked: %v", calls)
	}
	g.until("the failure to be told", func() bool { return failed.Load() == 1 })
	if done.Load() != 0 {
		t.Error("the app was reported stopped")
	}
	// A Start of it waits for the server's resync instead: it did not fail.
	st, err := g.sched.EnqueueStart(context.Background(), jobs.PowerJob{ServiceID: g.svc, Actor: jobs.ActorOf(stopAdmin), TimeoutS: 60})
	if err != nil {
		t.Fatal(err)
	}
	if s := g.wait(st.JobID); s != jobs.StateDeferred {
		t.Errorf("the Start %s", s)
	}
}

// R3: a restored state may say "stopped" about an app that was started since. The restore
// hold leaves it alone: the resync does not stop it and its domains do not answer 503, until
// a person presses Start or Stop.
func TestARestoredStopNeitherStopsNorClosesARunningApp(t *testing.T) {
	g := newRecRig(t, nil)
	g.routes.px = rulesProxy{g.px}
	_, id := g.activeDeploy(g.svc, 1, "10.250.0.2", true)
	markStopped(t, g.st, g.svc)
	mustExec(t, g.st, `INSERT INTO meta(key, value) VALUES (?, 'x')`, statebackup.RestoredAtKey)
	if _, err := HoldRestored(context.Background(), g.st, time.Now()); err != nil {
		t.Fatal(err)
	}
	g.resync(true)
	if c := g.ops.find(id); c == nil || !c.running {
		t.Fatalf("the resync stopped a live app of a restored state: %+v", c)
	}
	closed := func() bool {
		rules, err := loadRules(context.Background(), g.st.R, "")
		if err != nil {
			t.Fatal(err)
		}
		return rules.at[g.svc] != 0
	}
	if closed() {
		t.Error("its domains answer 503")
	}
	// A Stop by a person, during the hold, is a new wish: the 503 and the resync apply.
	g.start(false)
	g.services()
	if _, err := g.power(stopAdmin, "services.stop"); err != nil {
		t.Fatal(err)
	}
	if !closed() || g.ops.find(id).running {
		t.Error("the person's Stop did not take")
	}
	g.ops.mu.Lock()
	g.ops.cs[id].running = true
	g.ops.mu.Unlock()
	g.resync(true)
	if g.ops.find(id).running {
		t.Error("the resync left a stopped app running")
	}
	if g.rows(`SELECT restore_hold FROM services WHERE id = ?`, g.svc) != 1 {
		t.Error("the hold ended")
	}
}

// R4: a deploy of a stopped stop-first service that was cut off leaves versions_kept. Once
// nothing of the service runs the flag says nothing, and the next deploy is not refused.
func TestAnInterruptedDeployOfAStoppedServiceDoesNotLeaveItStuck(t *testing.T) {
	var stopped atomic.Int32
	g := newRecRig(t, func(_ *recRig, c *ReconcilerConfig) { c.OnStopped = func(int64) { stopped.Add(1) } })
	g.routes.px = rulesProxy{g.px}
	_, id := g.activeDeploy(g.svc, 1, "10.250.0.2", false)
	markStopped(t, g.st, g.svc)
	mustExec(t, g.st, `UPDATE services SET strategy = 'stop_first', needs_attention = ? WHERE id = ?`, AttentionVersionsKept, g.svc)
	g.resync(true)
	if c := g.ops.find(id); c == nil || c.running {
		t.Fatalf("%+v", c)
	}
	if g.rows(`SELECT COUNT(*) FROM services WHERE id = ? AND needs_attention IS NULL`, g.svc) != 1 {
		t.Error("the flag stayed")
	}
	// R5: the reconciler says that it saw nothing of it running, which ends a "failed to stop".
	if stopped.Load() == 0 {
		t.Error("nobody was told that the app is down")
	}
}

// R5: a Stop that a shutdown cuts off has not failed: the next start finishes it.
func TestAShutdownDoesNotRaiseAFailedStop(t *testing.T) {
	var told atomic.Int32
	g := newRRig(t, func(c *RunnerConfig) { c.OnStop = func(int64, bool, string) { told.Add(1) } })
	g.routes.px = rulesProxy{g.px}
	g.start(false)
	g.services()
	g.liveVia()
	unlock, err := g.runner.cfg.Locks.Lock(context.Background(), g.svc)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	out, err := g.sched.EnqueueStop(context.Background(), jobs.PowerJob{ServiceID: g.svc, Actor: jobs.ActorOf(stopAdmin), TimeoutS: 60, ByAdmin: true})
	if err != nil {
		t.Fatal(err)
	}
	g.until("the job to run", func() bool {
		return g.rows(`SELECT COUNT(*) FROM jobs WHERE id = ? AND state = 'running'`, out.JobID) == 1
	})
	g.stop()
	if told.Load() != 0 {
		t.Error("the shutdown was told as a failed Stop")
	}
}

// R6: every service load asks for the newest Stop or Start job; it must not scan the jobs.
func TestTheNewestStopOrStartIsFoundByIndex(t *testing.T) {
	st := openStore(t)
	rows, err := st.R.Query(`EXPLAIN QUERY PLAN SELECT ` + serviceCols + serviceFrom)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var a, b, c int
		var detail string
		if err := rows.Scan(&a, &b, &c, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	// Both lookups, the newest Stop or Start and a deploy or restart after it, go by the
	// service's lock key: never through every job of a state, never a scan.
	all := strings.Join(plan, "\n")
	for _, line := range plan {
		if strings.Contains(line, "jobs_due") || strings.HasPrefix(line, "SCAN j") || strings.HasPrefix(line, "SCAN k") {
			t.Errorf("the plan:\n%s", all)
		}
	}
	if !strings.Contains(all, "jobs_power") || !strings.Contains(all, "jobs_lock") {
		t.Errorf("the plan:\n%s", all)
	}
}

// The containers of an app that is wanted stopped are stopped side by side: each may take its
// whole grace time, and the resync waits.
func TestTheResyncStopsContainersSideBySide(t *testing.T) {
	g := newRecRig(t, nil)
	g.routes.px = rulesProxy{g.px}
	d, _ := g.activeDeploy(g.svc, 1, "10.250.0.2", true)
	g.put(g.svc, d, 2, "10.250.0.3", true)
	markStopped(t, g.st, g.svc)
	var waiting atomic.Int32
	both := make(chan struct{})
	g.ops.stopGraceFn = func(int) {
		if waiting.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
		case <-time.After(5 * time.Second):
			t.Error("one stop waited for the other")
		}
	}
	g.resync(true)
}

// A Stop or a Start that a kill cut off gets an outcome in the audit log, as the other jobs do.
func TestAnInterruptedStopOrStartIsAuditedToItsEnd(t *testing.T) {
	st := openStore(t)
	al, err := audit.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"jobs.run_stop", "jobs.run_start"} {
		id, err := al.Append(context.Background(), audit.Entry{ActorKind: "user", ActorID: "1", Action: action, Target: "p/web", Risk: "mutate", Phase: audit.PhaseIntent, ArgsJSON: "{}", Result: audit.ResultOK, RequestID: action})
		if err != nil {
			t.Fatal(err)
		}
		resolveIntent(context.Background(), st, al, settledJob{reqID: action, errText: "interrupted"})
		var n int
		if err := st.R.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE intent_id = ?`, id).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s: %d outcomes (%v)", action, n, err)
		}
	}
}
