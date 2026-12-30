package deploy

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

var (
	stopAdmin  = actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	stopMember = actions.UserActor("2", actions.RoleMember, actions.ScopeAdmin, time.Now().Add(time.Hour))
)

// rulesProxy is the fake proxy of an agent that knows site rules, which a stopped service needs.
type rulesProxy struct{ *fakeProxy }

func (p rulesProxy) ProxyApplyArgs(ctx context.Context, a agentops.ApplyArgs) (agentops.ApplyResult, error) {
	return p.ProxyApply(ctx, a.Routes, a.RetryFailed)
}

// powerRig is a service with one live version and the service actions.
func powerRig(t *testing.T, mods ...snapMod) (*rrig, int64) {
	g := newRRig(t)
	g.routes.px = rulesProxy{g.px}
	g.start(false)
	g.services()
	return g, g.liveVia(mods...)
}

func (g *rrig) power(a actions.Actor, action string) (PowerOut, error) {
	g.t.Helper()
	out, err := g.invoke(a, action, m{"service": "p/web"})
	if err != nil {
		return PowerOut{}, err
	}
	p := out.(PowerOut)
	if p.Job > 0 {
		g.wait(p.Job)
	}
	return p, nil
}

func (g *rrig) stateOf() string {
	g.t.Helper()
	out, err := g.invoke(rigRead, "services.get", m{"service": "p/web"})
	if err != nil {
		g.t.Fatal(err)
	}
	return out.(ServiceOut).State
}

func (g *rrig) wantedStop() bool {
	g.t.Helper()
	s, err := loadStop(context.Background(), g.st.R, g.svc)
	if err != nil {
		g.t.Fatal(err)
	}
	return s.stopped
}

func (g *rrig) running(deploy int64) bool {
	c := g.containerOf(deploy)
	g.ops.mu.Lock()
	defer g.ops.mu.Unlock()
	return c != nil && c.running
}

func TestStopKeepsTheContainerAndStartRunsItAgain(t *testing.T) {
	g, d1 := powerRig(t)
	if _, err := g.power(stopAdmin, "services.stop"); err != nil {
		t.Fatal(err)
	}
	if c := g.containerOf(d1); c == nil || g.running(d1) {
		t.Fatal("the container must be stopped and kept")
	}
	g.until("the state to say stopped", func() bool { return g.stateOf() == ServiceStopped })
	rules, err := loadRules(context.Background(), g.st.R, "")
	if err != nil {
		t.Fatal(err)
	}
	if i := rules.at[g.svc]; i == 0 || !rules.list[i-1].Maintenance || rules.list[i-1].Message != StoppedPageMessage {
		t.Errorf("the domains must answer that it is stopped: %+v", rules.list)
	}
	if _, err := g.invoke(rigWrite, "services.restart", m{"service": "p/web"}); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "Start") {
		t.Errorf("a restart of a stopped service: %v", err)
	}
	if _, err := g.power(stopAdmin, "services.start"); err != nil {
		t.Fatal(err)
	}
	if !g.running(d1) || g.wantedStop() {
		t.Fatal("Start must run the same container and clear the wanted state")
	}
	g.until("the state to say running", func() bool { return g.stateOf() == ServiceRunning })
}

func TestWhoMayStartAStoppedService(t *testing.T) {
	g, _ := powerRig(t)
	if _, err := g.power(stopAdmin, "services.stop"); err != nil {
		t.Fatal(err)
	}
	// A member's Stop does not take the administrator's place.
	if _, err := g.invoke(stopMember, "services.stop", m{"service": "p/web"}); err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func() error{
		"start":    func() error { _, err := g.invoke(stopMember, "services.start", m{"service": "p/web"}); return err },
		"redeploy": func() error { _, err := g.invoke(stopMember, "services.redeploy", m{"service": "p/web"}); return err },
	} {
		var denied *actions.DeniedError
		if err := call(); !errors.As(err, &denied) {
			t.Errorf("a member's %s after an administrator's Stop: %v", name, err)
		}
	}
	// A token without the admin scope is not an administrator; one with it says start: true,
	// or nothing is queued.
	var no *actions.DeniedError
	if _, err := g.invoke(rigWrite, "services.redeploy", m{"service": "p/web", "start": true}); !errors.As(err, &no) {
		t.Errorf("a write token after an administrator's Stop: %v", err)
	}
	adminToken := actions.TokenActor("3", actions.RoleAdmin, actions.ScopeAdmin)
	if _, err := g.invoke(adminToken, "services.redeploy", m{"service": "p/web"}); !errors.Is(err, actions.ErrConflict) {
		t.Errorf("a token's redeploy without start: %v", err)
	}
	var jobsNow int
	if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM jobs WHERE kind = 'deploy' AND state IN ('queued', 'running')`).Scan(&jobsNow); err != nil || jobsNow != 0 {
		t.Fatalf("a refused call queued work: %d %v", jobsNow, err)
	}
	if !g.wantedStop() {
		t.Fatal("still stopped")
	}
	out := g.deployOut(g.invoke(adminToken, "services.redeploy", m{"service": "p/web", "start": true}))
	if st := g.wait(out.Job); st != jobs.StateSucceeded || g.wantedStop() {
		t.Fatalf("start: true: job %s, still stopped %v", st, g.wantedStop())
	}
}

func TestAMemberStartsWhatAMemberStopped(t *testing.T) {
	g, d1 := powerRig(t)
	if _, err := g.power(stopMember, "services.stop"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.power(stopMember, "services.start"); err != nil {
		t.Fatal(err)
	}
	if !g.running(d1) {
		t.Fatal("not started")
	}
}

func TestADeployByAPersonAlsoStarts(t *testing.T) {
	for _, strategy := range []string{"blue_green", "stop_first"} {
		t.Run(strategy, func(t *testing.T) {
			mod := func(s *Snapshot) { s.Strategy = strategy }
			g, d1 := powerRig(t, mod)
			if _, err := g.power(stopAdmin, "services.stop"); err != nil {
				t.Fatal(err)
			}
			// A deploy that fails leaves it stopped, and the old version stays down.
			g.ops.startFn = func(c *fcont) {
				if c.labels["serverdock.deploy"] != g.containerOf(d1).labels["serverdock.deploy"] {
					c.running, c.exit = false, 1
				}
			}
			out := g.deployOut(g.invoke(stopAdmin, "services.redeploy", m{"service": "p/web"}))
			if s := g.wait(out.Job); s == jobs.StateSucceeded {
				t.Fatal("the deploy should have failed")
			}
			if !g.wantedStop() || g.running(d1) {
				t.Fatalf("a failed deploy must leave it stopped (flag %v, old running %v)", g.wantedStop(), g.running(d1))
			}
			g.ops.startFn = nil
			out = g.deployOut(g.invoke(stopAdmin, "services.redeploy", m{"service": "p/web"}))
			if s := g.wait(out.Job); s != jobs.StateSucceeded {
				t.Fatalf("job %s %+v", s, g.row(g.deployID(out.Job)))
			}
			if g.wantedStop() {
				t.Fatal("a committed deploy clears the wanted state")
			}
		})
	}
}

func TestStopCancelsWhatIsQueued(t *testing.T) {
	g := newRRig(t)
	g.start(false)
	g.services()
	d1 := g.liveVia()
	g.stop() // nothing runs from here: the queue is what Stop meets
	raw, _ := baseSnap().Marshal()
	queued, err := g.js.EnqueueDeploy(context.Background(), jobs.NewDeploy{ServiceID: g.svc, Kind: "deploy", Snapshot: raw, Settings: baseSnap().Settings(), Actor: jobs.ActorOf(rigWrite)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.invoke(stopAdmin, "services.stop", m{"service": "p/web"}); err != nil {
		t.Fatal(err)
	}
	if s := g.jobState(queued.JobID); s != jobs.StateCancelled {
		t.Fatalf("a deploy queued before the Stop is %s", s)
	}
	// What was queued before the Stop is refused when it runs, whatever it does.
	if err := stoppedCheck(context.Background(), g.st.R, g.svc, queued.JobID, deploys); !errors.Is(err, actions.ErrConflict) {
		t.Errorf("queued before: %v", err)
	}
	if err := stoppedCheck(context.Background(), g.st.R, g.svc, 1<<40, deploys); err != nil {
		t.Errorf("a deploy queued after the Stop: %v", err)
	}
	if err := stoppedCheck(context.Background(), g.st.R, g.svc, 1<<40, startsNow); !errors.Is(err, actions.ErrConflict) {
		t.Errorf("starting while stopped: %v", err)
	}
	_ = d1
}

func TestAPushToAStoppedServiceIsRecorded(t *testing.T) {
	g, _ := powerRig(t)
	if _, err := g.power(stopAdmin, "services.stop"); err != nil {
		t.Fatal(err)
	}
	if err := NoteRefusedPush(context.Background(), g.st, "p/web", strings.Repeat("a", 40), time.Now()); err != nil {
		t.Fatal(err)
	}
	out, err := g.invoke(rigRead, "services.get", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	if p := out.(ServiceOut).RefusedPush; p == nil || p.Reason != RefusedStopped {
		t.Fatalf("%+v", p)
	}
}

// A stopped service whose container runs again (Docker restarted it, or a Stop was cut) is
// stopped again by the next resync; a resync never starts it.
func TestTheResyncKeepsAStoppedServiceStopped(t *testing.T) {
	g := newRecRig(t, nil)
	g.routes.px = rulesProxy{g.px}
	_, id := g.activeDeploy(g.svc, 1, "10.250.0.2", false)
	mustExec(t, g.st, `UPDATE services SET stopped_at = 'x', stop_job_id = 1000, stopped_by_admin = 1 WHERE id = ?`, g.svc)
	g.resync(true)
	if c := g.ops.find(id); c == nil || c.running {
		t.Fatalf("the resync started a stopped service: %+v", c)
	}
	g.ops.mu.Lock()
	g.ops.cs[id].running = true
	g.ops.mu.Unlock()
	g.resync(true)
	if c := g.ops.find(id); c == nil || c.running {
		t.Fatalf("a running container of a stopped service stays running: %+v", c)
	}
}

// Nobody unattended starts a stopped service, and a token says start: true.
func TestMayStart(t *testing.T) {
	g, _ := powerRig(t)
	if _, err := g.power(stopAdmin, "services.stop"); err != nil {
		t.Fatal(err)
	}
	adminToken := actions.TokenActor("3", actions.RoleAdmin, actions.ScopeAdmin)
	for name, c := range map[string]struct {
		by   actions.Actor
		said bool
		want error
	}{
		"a webhook":                 {actions.WebhookActor("h", "p/web"), true, actions.ErrConflict},
		"an administrator":          {stopAdmin, false, nil},
		"a member":                  {stopMember, false, actions.ErrDenied},
		"a token without start":     {adminToken, false, actions.ErrConflict},
		"a token with start":        {adminToken, true, nil},
		"a token without the scope": {rigWrite, true, actions.ErrDenied},
	} {
		if err := mayStart(context.Background(), g.st.R, g.svc, c.by, c.said); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

func TestStopAndDataChangesDoNotMeet(t *testing.T) {
	g, _ := powerRig(t)
	g.stop()
	if _, err := g.invoke(stopAdmin, "services.stop", m{"service": "p/web"}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{jobs.KindRestore, jobs.KindVolumeRestore} {
		_, err := g.js.Enqueue(context.Background(), jobs.NewJob{Kind: kind, LockKey: "service:" + strconv.FormatInt(g.svc, 10), Actor: jobs.ActorOf(rigWrite), Payload: []byte(`{}`), TimeoutS: 60})
		if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "start it first") {
			t.Errorf("%s of a stopped service: %v", kind, err)
		}
	}
}
