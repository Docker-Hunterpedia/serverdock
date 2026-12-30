package deploy

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// What services.get says of a Stop or a Start (code and accessibility reviews of plan 0052).

func (g *rrig) got() ServiceOut {
	g.t.Helper()
	out, err := g.invoke(rigRead, "services.get", m{"service": "p/web"})
	if err != nil {
		g.t.Fatal(err)
	}
	return out.(ServiceOut)
}

// C1 and C2: a Start is "starting" until its health check ends, "start failed" when that
// fails, whatever the containers do; and no longer once a later deploy succeeded.
func TestAStartIsNotRunningBeforeItIsHealthy(t *testing.T) {
	g, _ := powerRig(t)
	if _, err := g.power(stopAdmin, "services.stop"); err != nil {
		t.Fatal(err)
	}
	healthy := g.ops.healthFn
	during := make(chan string, 1)
	g.ops.healthFn = func(context.Context, agentops.HealthArgs) (agentops.HealthResult, error) {
		select {
		case during <- g.stateOf():
		default:
		}
		return agentops.HealthResult{}, errors.New("no answer")
	}
	if _, err := g.power(stopAdmin, "services.start"); err != nil {
		t.Fatal(err)
	}
	if s := <-during; s != ServiceStarting {
		t.Errorf("during the health check: %s", s)
	}
	o := g.got()
	if o.State != ServiceStartFailed || o.Stop == nil || o.Stop.Reason == "" {
		t.Errorf("after it failed: %s %+v", o.State, o.Stop)
	}
	g.ops.healthFn = healthy
	g.liveVia()
	if o := g.got(); o.State == ServiceStartFailed || o.Stop != nil {
		t.Errorf("after a deploy that succeeded: %s %+v", o.State, o.Stop)
	}
}

// A static site has no container: its stop is the proxy's answer, so it is "stopped" only
// once that was applied (C3).
func TestAStaticSiteIsStoppedOnlyWhenTheProxySaysSo(t *testing.T) {
	refuse := &refusingProxy{}
	g := newRRig(t)
	refuse.rulesProxy = rulesProxy{g.px}
	g.routes.px = refuse
	g.start(false)
	g.services()
	g.liveVia()
	mustExec(t, g.st, `UPDATE services SET static_json = '{"output_dir":"dist"}' WHERE id = ?`, g.svc)
	g.ops.mu.Lock()
	for id := range g.ops.cs {
		g.routes.Untrack(id)
		delete(g.ops.cs, id)
	}
	g.ops.mu.Unlock()

	// Waiting behind other work: not yet stopped, the site is still served.
	unlock, err := g.runner.cfg.Locks.Lock(context.Background(), g.svc)
	if err != nil {
		t.Fatal(err)
	}
	out, err := g.invoke(stopAdmin, "services.stop", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	job := out.(PowerOut).Job
	if s := g.stateOf(); s != ServiceStopping {
		t.Errorf("queued: %s", s)
	}
	refuse.err.Store(true)
	unlock()
	if s := g.wait(job); s != jobs.StateFailed {
		t.Errorf("a stop whose 503 the proxy refused: the job %s", s)
	}
	if o := g.got(); o.State != ServiceStopFailed || !strings.Contains(o.Stop.Reason, "proxy") {
		t.Errorf("%s %+v", o.State, o.Stop)
	}
	refuse.err.Store(false)
	if _, err := g.power(stopAdmin, "services.stop"); err != nil {
		t.Fatal(err)
	}
	if s := g.stateOf(); s != ServiceStopped {
		t.Errorf("applied: %s", s)
	}
}

// refusingProxy refuses every apply while err is set.
type refusingProxy struct {
	rulesProxy
	err atomic.Bool
}

func (p *refusingProxy) ProxyApplyArgs(ctx context.Context, a agentops.ApplyArgs) (agentops.ApplyResult, error) {
	if p.err.Load() {
		return agentops.ApplyResult{}, errors.New("the proxy refused")
	}
	return p.rulesProxy.ProxyApplyArgs(ctx, a)
}

// "stopping" ends: a container that runs again after its Stop is said, and Stop is offered.
func TestAnAppThatRunsAgainAfterItsStopIsNotStoppingForEver(t *testing.T) {
	g, d := powerRig(t)
	if _, err := g.power(stopAdmin, "services.stop"); err != nil {
		t.Fatal(err)
	}
	c := g.containerOf(d)
	g.ops.mu.Lock()
	c.running = true
	g.ops.mu.Unlock()
	g.routes.Track(Container{ID: c.id, Service: g.svc, Deploy: d, State: StateRunning, IP: c.ip})
	if o := g.got(); o.State != ServiceStopFailed || !strings.Contains(o.Stop.Reason, "runs again") {
		t.Errorf("%s %+v", o.State, o.Stop)
	}
}
