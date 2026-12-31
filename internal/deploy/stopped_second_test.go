package deploy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// The second systems review of plan 0052.

func (g *rrig) restored() {
	g.t.Helper()
	mustExec(g.t, g.st, `INSERT INTO meta(key, value) VALUES (?, 'x')`, statebackup.RestoredAtKey)
	if _, err := HoldRestored(context.Background(), g.st, time.Now()); err != nil {
		g.t.Fatal(err)
	}
}

// 1: "these apps may run again" takes the restored stop back, so the resync stops nothing.
func TestConfirmingARestoredAppDoesNotStopIt(t *testing.T) {
	g := newRecRig(t, nil)
	g.routes.px = rulesProxy{g.px}
	_, id := g.activeDeploy(g.svc, 1, "10.250.0.2", true)
	markStopped(t, g.st, g.svc)
	g.restored()
	g.start(false)
	g.services()
	if _, err := g.invoke(adminActor(), "services.confirm_restored", m{"services": []string{"p/web"}}); err != nil {
		t.Fatal(err)
	}
	g.resync(true)
	if c := g.ops.find(id); c == nil || !c.running {
		t.Fatalf("confirming stopped the app: %+v", c)
	}
	if g.wantedStop() {
		t.Error("it is still wanted stopped")
	}
}

// 1: a stop-first deploy that fails on such a running app brings the old version back.
func TestAFailedStopFirstDeployOfARestoredAppBringsTheOldVersionBack(t *testing.T) {
	g := newRRig(t)
	g.routes.px = rulesProxy{g.px}
	g.start(false)
	g.services()
	d := g.liveVia(stopFirstMod)
	old := g.containerOf(d).id
	mustExec(t, g.st, `UPDATE services SET strategy = 'stop_first' WHERE id = ?`, g.svc)
	markStopped(t, g.st, g.svc)
	mustExec(t, g.st, `UPDATE services SET stop_job_id = 0 WHERE id = ?`, g.svc)
	g.restored()
	healthy := g.ops.healthFn
	g.ops.healthFn = func(ctx context.Context, a agentops.HealthArgs) (agentops.HealthResult, error) {
		if c := g.containerOf(d); c != nil && len(a.Target) > len(c.ip) && a.Target[:len(c.ip)] == c.ip {
			if healthy != nil {
				return healthy(ctx, a)
			}
			return agentops.HealthResult{OK: true, Status: 200}, nil
		}
		return agentops.HealthResult{}, errors.New("no answer")
	}
	out, err := g.invoke(adminActor(), "services.redeploy", m{"service": "p/web", "start": true})
	if err != nil {
		t.Fatal(err)
	}
	if s := g.wait(out.(DeployOut).Job); s != jobs.StateFailed {
		t.Fatalf("the job %s", s)
	}
	if !g.ops.find(old).running {
		t.Error("the previous version was not started again")
	}
	var reason string
	if err := g.st.R.QueryRow(`SELECT reason FROM deploys WHERE job_id = ?`, out.(DeployOut).Job).Scan(&reason); err != nil || strings.Contains(reason, deployFailedStopped) {
		t.Errorf("the reason of a deploy whose old version serves again: %q %v", reason, err)
	}
}

// 2: a Stop or Start cut off by a restart did not fail: what is shown follows what is seen.
func TestAnInterruptedStopOrStartIsNotShownAsFailed(t *testing.T) {
	g, _ := powerRig(t)
	cut := func(job int64) {
		mustExec(t, g.st, `UPDATE jobs SET state = 'running', boot_id = 'old', finished_at = NULL WHERE id = ?`, job)
		if _, err := ResolveInterrupted(context.Background(), g.st, "new", time.Now(), nil); err != nil {
			t.Fatal(err)
		}
		var state string
		if err := g.st.R.QueryRow(`SELECT state FROM jobs WHERE id = ?`, job).Scan(&state); err != nil || state != jobs.StateCancelled {
			t.Errorf("the job is %s %v", state, err)
		}
	}
	p, err := g.power(stopAdmin, "services.stop")
	if err != nil {
		t.Fatal(err)
	}
	cut(p.Job)
	if s := g.stateOf(); s != ServiceStopped {
		t.Errorf("after a cut Stop: %s", s)
	}
	if p, err = g.power(stopAdmin, "services.start"); err != nil {
		t.Fatal(err)
	}
	cut(p.Job)
	if o := g.got(); o.State != StateRunning || o.Stop != nil {
		t.Errorf("after a cut Start: %s %+v", o.State, o.Stop)
	}
}

// 2 and should 1: a static site shows a failed Stop or Start only while the proxy does not
// have its routes; a Start that succeeds is told.
func TestAStaticSitesFailureEndsWithTheNextApply(t *testing.T) {
	refuse := &refusingProxy{}
	var started int
	g := newRRig(t, func(c *RunnerConfig) { c.OnStarted = func(int64) { started++ } })
	refuse.rulesProxy = rulesProxy{g.px}
	g.routes.px = plainRefusingProxy{refuse}
	g.start(false)
	g.services()
	g.liveVia()
	mustExec(t, g.st, `UPDATE services SET static_json = '{"output_dir":"dist"}' WHERE id = ?`, g.svc)
	mustExec(t, g.st, `DROP TRIGGER deploys_snapshot_immutable`)
	mustExec(t, g.st, `UPDATE deploys SET snapshot_json = json_set(snapshot_json, '$.static', json('{"dir":"/dist","spa":false}')) WHERE service_id = ?`, g.svc)
	g.ops.mu.Lock()
	for id := range g.ops.cs {
		g.routes.Untrack(id)
		delete(g.ops.cs, id)
	}
	g.ops.mu.Unlock()
	g.expose(g.svc, 9000)
	apply := func() {
		if err := g.routes.ApplyRoutes(context.Background(), func() error { return nil }); err != nil {
			t.Fatal(err)
		}
	}

	refuse.err.Store(true)
	if _, err := g.power(stopAdmin, "services.stop"); err != nil {
		t.Fatal(err)
	}
	if s := g.stateOf(); s != ServiceStopFailed {
		t.Errorf("a refused Stop: %s", s)
	}
	refuse.err.Store(false)
	apply()
	if s := g.stateOf(); s != ServiceStopped {
		t.Errorf("after the apply: %s", s)
	}
	refuse.err.Store(true)
	if _, err := g.power(stopAdmin, "services.start"); err != nil {
		t.Fatal(err)
	}
	if o := g.got(); o.State != ServiceStartFailed || o.Stop == nil || started != 0 {
		t.Errorf("a refused Start: %s %+v, told %d", o.State, o.Stop, started)
	}
	refuse.err.Store(false)
	apply()
	if o := g.got(); o.State == ServiceStartFailed || o.Stop != nil {
		t.Errorf("after the apply: %s %+v", o.State, o.Stop)
	}
	for _, a := range []string{"services.stop", "services.start"} {
		if _, err := g.power(stopAdmin, a); err != nil {
			t.Fatal(err)
		}
	}
	if started != 1 {
		t.Errorf("a Start that succeeded was told %d times", started)
	}
}

// plainRefusingProxy refuses also the apply of routes without rules, as after a Start.
type plainRefusingProxy struct{ *refusingProxy }

func (p plainRefusingProxy) ProxyApply(ctx context.Context, routes []agentops.Route, retry bool) (agentops.ApplyResult, error) {
	if p.err.Load() {
		return agentops.ApplyResult{}, errors.New("the proxy refused")
	}
	return p.rulesProxy.ProxyApply(ctx, routes, retry)
}

// A Stop of a static site that a restart cut off ends as cancelled. The proxy's answer is the
// whole stop, so while it lacks the change the site is not called stopped.
func TestACutOffStopOfAStaticSiteThatIsStillServedIsNotCalledStopped(t *testing.T) {
	refuse := &refusingProxy{}
	g := newRRig(t)
	refuse.rulesProxy = rulesProxy{g.px}
	g.routes.px = plainRefusingProxy{refuse}
	g.start(false)
	g.services()
	g.liveVia()
	mustExec(t, g.st, `UPDATE services SET static_json = '{"output_dir":"dist"}' WHERE id = ?`, g.svc)
	mustExec(t, g.st, `DROP TRIGGER deploys_snapshot_immutable`)
	mustExec(t, g.st, `UPDATE deploys SET snapshot_json = json_set(snapshot_json, '$.static', json('{"dir":"/dist","spa":false}')) WHERE service_id = ?`, g.svc)
	g.ops.mu.Lock()
	for id := range g.ops.cs {
		g.routes.Untrack(id)
		delete(g.ops.cs, id)
	}
	g.ops.mu.Unlock()
	g.expose(g.svc, 9000)
	apply := func() {
		_ = g.routes.ApplyRoutes(context.Background(), func() error { return nil })
	}

	// The proxy never took the Stop, and the restart ends its job as cancelled.
	refuse.err.Store(true)
	p, err := g.power(stopAdmin, "services.stop")
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `UPDATE jobs SET state = 'running', boot_id = 'old', finished_at = NULL WHERE id = ?`, p.Job)
	if _, err := ResolveInterrupted(context.Background(), g.st, "new", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	apply()
	if o := g.got(); o.State != ServiceStopFailed || o.Stop == nil || o.Stop.Reason != stoppedMaybeServed {
		t.Errorf("while the proxy lacks the change: %s %+v", o.State, o.Stop)
	}
	refuse.err.Store(false)
	apply()
	if s := g.stateOf(); s != ServiceStopped {
		t.Errorf("after the apply: %s", s)
	}
}
