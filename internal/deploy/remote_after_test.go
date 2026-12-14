package deploy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub/hubtest"
)

func (g *syncRig) addCtr(c fakeCtr) {
	g.box.mu.Lock()
	g.box.list = append(g.box.list, c)
	g.box.mu.Unlock()
}

// TestPostJobResyncOnCurrentSyncedSession: when a job on a server ends, its service is settled on
// the server's CURRENT synced session at once: the failed deploy's candidate is removed.
func TestPostJobResyncOnCurrentSyncedSession(t *testing.T) {
	g := newSyncRig(t)
	svc := g.service(t, "web1", "shop", "api")
	d2 := g.deploy2(t, svc, "failed", false)
	active, cand := ctrID(1), ctrID(2)
	g.box.list = []fakeCtr{{id: active, svc: svc, dep: 1, att: 1, state: "running"}}
	g.start(t, "web1")
	g.addCtr(fakeCtr{id: cand, svc: svc, dep: d2, att: 1, state: "running"})
	g.ss.AfterJob(context.Background(), "web1", svc)
	if g.box.indexOf("remove:"+cand[:4]) < 0 {
		t.Fatalf("the candidate stayed: %v", g.box.ops())
	}
	if g.box.indexOf("remove:"+active[:4]) >= 0 {
		t.Errorf("the live container was removed")
	}
	if g.res.InUse("web1") != 0 {
		t.Errorf("the gate is still held: %d", g.res.InUse("web1"))
	}
}

// TestReconnectAndSyncWhileJobHoldsLock (D10): a sync that finds the service's lock held skips it;
// the job's own resync after it ends settles it, and the candidate is gone.
func TestReconnectAndSyncWhileJobHoldsLock(t *testing.T) {
	g := newSyncRig(t)
	svc := g.service(t, "web1", "shop", "api")
	d2 := g.deploy2(t, svc, "failed", false)
	active, cand := ctrID(1), ctrID(2)
	g.box.list = []fakeCtr{{id: active, svc: svc, dep: 1, att: 1, state: "running"}, {id: cand, svc: svc, dep: d2, att: 1, state: "running"}}
	unlock, err := g.ss.cfg.Locks.Lock(context.Background(), svc) // the job holds the service
	if err != nil {
		t.Fatal(err)
	}
	g.start(t, "web1") // the connect's sync runs while the lock is held
	if g.box.indexOf("remove:"+cand[:4]) >= 0 || g.box.indexOf("stop:"+cand[:4]) >= 0 {
		t.Fatalf("the sync touched a service a job holds: %v", g.box.ops())
	}
	unlock() // the job ends
	g.ss.AfterJob(context.Background(), "web1", svc)
	if g.box.indexOf("remove:"+cand[:4]) < 0 {
		t.Fatalf("the candidate was not settled after the job: %v", g.box.ops())
	}
}

// Without a synced current session nothing is asked of the server: its sync covers the service.
func TestPostJobResyncSkippedWhenNotSynced(t *testing.T) {
	g := newSyncRig(t)
	svc := g.service(t, "web1", "shop", "api")
	g.ss.AfterJob(context.Background(), "web1", svc) // offline
	if len(g.box.ops()) != 0 {
		t.Fatalf("%v", g.box.ops())
	}
}

// Y-3: a failed sync attempt ends the wait of a job at once with the sync's own reason, and the
// connect retries it on the same goroutine.
func TestFailedSyncFailsJobsFastAndRetries(t *testing.T) {
	g := newSyncRig(t)
	g.ss.cfg.RetryDelays = []time.Duration{20 * time.Millisecond}
	svc := g.service(t, "web1", "shop", "api")
	_ = svc
	g.box.mu.Lock()
	g.box.listBlock = nil
	g.box.failList = errors.New("docker exploded")
	g.box.mu.Unlock()
	g.EnrolledAgent(t, "web1", g.box.handlers(), nil)
	s := g.WaitSession(t, "web1", 0)
	deadline := time.Now().Add(5 * time.Second)
	for s.SyncError() == "" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if s.SyncError() == "" {
		t.Fatal("the failure was not recorded")
	}
	t0 := time.Now()
	_, err := g.res.For(context.Background(), RemoteServer("web1"), "deploy/1")
	if !errors.Is(err, ErrServerSyncing) || !strings.Contains(err.Error(), "docker exploded") || time.Since(t0) > time.Second {
		t.Fatalf("%v after %s", err, time.Since(t0))
	}
	if cerr := g.res.Check(context.Background(), RemoteServer("web1"), "deploy/1"); !errors.Is(cerr, ErrServerSyncing) {
		t.Errorf("queue check: %v", cerr)
	}
	// The retry on the same goroutine finishes the sync once Docker answers.
	g.box.mu.Lock()
	g.box.failList = nil
	g.box.mu.Unlock()
	select {
	case <-s.Synced():
	case <-time.After(5 * time.Second):
		t.Fatal("the retry did not finish the sync")
	}
	l, err := g.res.For(context.Background(), RemoteServer("web1"), "deploy/1")
	if err != nil {
		t.Fatal(err)
	}
	l.Release()
}

// Y-5: a route list is never sent without a lease the caller holds.
func TestServerApplierWithoutLeaseFails(t *testing.T) {
	g := newSyncRig(t)
	g.start(t, "web1")
	a := serverApplier{res: g.res, srv: RemoteServer("web1")}
	_, err := a.ProxyApply(context.Background(), []agentops.Route{{}}, false)
	if !errors.Is(err, ErrNoLease) {
		t.Fatalf("%v", err)
	}
	before := g.box.applyCount
	l, err := g.res.For(context.Background(), RemoteServer("web1"), "proxy/1")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	if _, err := a.ProxyApply(WithLease(context.Background(), l), nil, false); err != nil {
		t.Fatal(err)
	}
	if g.box.applyCount != before+1 {
		t.Errorf("the leased apply was not sent")
	}
}

// ForJob hands a job that server's own facts: its instance, the subnet its agent picked, its
// network control and its allocator over its own addresses; the gate is held until Release.
func TestForJobBuildsThatServersBundle(t *testing.T) {
	g := newSyncRig(t)
	g.start(t, "web1")
	b, err := g.ss.ForJob(context.Background(), "web1")
	if err != nil {
		t.Fatal(err)
	}
	if b.Instance != hubtest.Instance || g.res.InUse("web1") != 1 {
		t.Fatalf("instance %q in use %d", b.Instance, g.res.InUse("web1"))
	}
	sub, err := b.AppNet.Subnet(context.Background())
	if err != nil || sub.String() != "10.77.1.0/24" {
		t.Fatalf("%v %v", sub, err)
	}
	if st := b.Net.NetworkStatus(); st.State != NetUnknown {
		t.Errorf("status %+v before a run", st)
	}
	if err := b.Net.Run(context.Background()); err != nil || b.Net.NetworkStatus().State != NetOK {
		t.Fatalf("%v %+v", err, b.Net.NetworkStatus())
	}
	if b.Routes == nil || b.Projects == nil || b.Alloc == nil {
		t.Fatal("an incomplete bundle")
	}
	b.Release()
	b.Release()
	if g.res.InUse("web1") != 0 {
		t.Errorf("in use %d after Release", g.res.InUse("web1"))
	}
}
