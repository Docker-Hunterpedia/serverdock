package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub/hubtest"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

// listOps are the handlers of a fake enrolled agent: server_info and an empty container_list.
func listOps(calls *atomic.Int32, instance string, caps ...string) map[string]agent.Handler {
	return map[string]agent.Handler{
		agent.OpServerInfo: hubtest.InfoHandler(instance, caps...),
		agent.OpContainerList: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
			if calls != nil {
				calls.Add(1)
			}
			return agentops.ListResult{Containers: []agentops.ListedContainer{}}, nil
		},
	}
}

type resolverEnv struct {
	*hubtest.Env
	res *Resolver
}

func newResolverEnv(t *testing.T) *resolverEnv {
	t.Helper()
	e := hubtest.New(t)
	return &resolverEnv{Env: e, res: NewResolver(ResolverConfig{Hub: e.Hub, Servers: e.Reg, SyncWait: 150 * time.Millisecond})}
}

// connect enrolls name, waits for its session and marks it synced with the given facts.
func (e *resolverEnv) connect(t *testing.T, name string, calls *atomic.Int32, f hub.Facts) (*hubtest.Agent, *hub.Session) {
	t.Helper()
	a := e.EnrolledAgent(t, name, listOps(calls, f.Instance, f.Caps...), nil)
	s := e.WaitSession(t, name, 0)
	<-s.HelloDone()
	s.SetFacts(f)
	s.MarkSynced()
	return a, s
}

func goodFacts() hub.Facts {
	return hub.Facts{HasInfo: true, Instance: hubtest.Instance, Caps: []string{agent.CapDeploy}}
}

func TestResolverRefusesOfflineRevokedPendingTooOldInstanceChanged(t *testing.T) {
	e := newResolverEnv(t)
	ctx := context.Background()
	if _, err := e.res.For(ctx, RemoteServer("nope")); !errors.Is(err, ErrServerRevoked) {
		t.Errorf("unknown: %v", err)
	}
	if _, err := e.Reg.Add(ctx, "pend", 0, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.res.For(ctx, RemoteServer("pend")); !errors.Is(err, ErrServerPending) {
		t.Errorf("pending: %v", err)
	}
	off, _ := e.connect(t, "off1", nil, goodFacts())
	off.Stop()
	for deadline := time.Now().Add(5 * time.Second); ; {
		if _, ok := e.Hub.Get("off1"); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the session did not end")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var se *ServerError
	if _, err := e.res.For(ctx, RemoteServer("off1")); !errors.Is(err, ErrServerOffline) || !errors.As(err, &se) || se.Server != "off1" {
		t.Errorf("enrolled, no session: %v", err)
	}
	if Transient(ErrServerOffline) {
		t.Error("offline is not transient: a job fails at once")
	}

	// An agent without server_info (older than M10b).
	_, s := e.connect(t, "old1", nil, hub.Facts{})
	_ = s
	if _, err := e.res.For(ctx, RemoteServer("old1")); !errors.Is(err, ErrAgentTooOld) {
		t.Errorf("no server_info: %v", err)
	}
	// A capability it does not list.
	e.connect(t, "dep1", nil, goodFacts())
	if l, err := e.res.For(ctx, RemoteServer("dep1"), agent.CapDeploy); err != nil {
		t.Errorf("deploy cap: %v", err)
	} else {
		l.Release()
	}
	if _, err := e.res.For(ctx, RemoteServer("dep1"), agent.CapProxy); !errors.Is(err, ErrAgentTooOld) {
		t.Errorf("missing proxy cap: %v", err)
	}
	// The instance id changed: a mutation is refused, a read is not.
	f := goodFacts()
	f.InstanceChanged = true
	_, s = e.connect(t, "chg1", nil, f)
	if _, err := e.res.For(ctx, RemoteServer("chg1")); !errors.Is(err, ErrInstanceChanged) {
		t.Errorf("instance changed: %v", err)
	}
	if l, err := e.res.ForRead(ctx, RemoteServer("chg1")); err != nil {
		t.Errorf("a read of a changed instance: %v", err)
	} else {
		l.Release()
	}
	// The recorded id differs from the reported one: the same.
	e.connect(t, "chg2", nil, goodFacts())
	if _, err := e.Reg.RecordInstance(ctx, "chg2", strings.Repeat("b", 32)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.res.For(ctx, RemoteServer("chg2")); !errors.Is(err, ErrInstanceChanged) {
		t.Errorf("recorded id differs: %v", err)
	}
	// Revoked.
	e.connect(t, "rev1", nil, goodFacts())
	if _, err := e.Reg.Revoke(ctx, "rev1"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.res.For(ctx, RemoteServer("rev1")); !errors.Is(err, ErrServerRevoked) {
		t.Errorf("revoked: %v", err)
	}
}

func TestResolverWaitsForSyncThenSyncing(t *testing.T) {
	e := newResolverEnv(t)
	ctx := context.Background()
	e.EnrolledAgent(t, "web1", listOps(nil, hubtest.Instance, agent.CapDeploy), nil)
	s := e.WaitSession(t, "web1", 0)
	<-s.HelloDone()
	s.SetFacts(goodFacts())

	// Not synced for the whole wait: ErrServerSyncing (the job's transient retry).
	start := time.Now()
	_, err := e.res.For(ctx, RemoteServer("web1"))
	if !errors.Is(err, ErrServerSyncing) || !Transient(err) {
		t.Fatalf("want syncing, got %v", err)
	}
	if d := time.Since(start); d < 100*time.Millisecond {
		t.Errorf("returned after %s: it did not wait", d)
	}
	// Synced while it waits: it returns the lease.
	go func() { time.Sleep(40 * time.Millisecond); s.MarkSynced() }()
	l, err := e.res.For(ctx, RemoteServer("web1"))
	if err != nil {
		t.Fatalf("after the sync: %v", err)
	}
	l.Release()

	// A session that closes while For waits ends the wait with a disconnect.
	e.EnrolledAgent(t, "web2", listOps(nil, hubtest.Instance, agent.CapDeploy), nil)
	s2 := e.WaitSession(t, "web2", 0)
	<-s2.HelloDone()
	s2.SetFacts(goodFacts())
	res := NewResolver(ResolverConfig{Hub: e.Hub, Servers: e.Reg, SyncWait: 5 * time.Second})
	go func() { time.Sleep(40 * time.Millisecond); e.Hub.Disconnect("web2") }()
	start = time.Now()
	if _, err := res.For(ctx, RemoteServer("web2")); !errors.Is(err, ErrServerDisconnected) {
		t.Fatalf("closed while waiting: %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Error("the wait did not end with the session")
	}
	// The caller's context ends the wait too.
	e.EnrolledAgent(t, "web3", listOps(nil, hubtest.Instance, agent.CapDeploy), nil)
	s3 := e.WaitSession(t, "web3", 0)
	<-s3.HelloDone()
	s3.SetFacts(goodFacts())
	cctx, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	if _, err := res.For(cctx, RemoteServer("web3")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("context: %v", err)
	}
}

// TestOpsBoundToOneSession: the ops of one lease never reach a later session of the same
// server, even after it reconnected and synced.
func TestOpsBoundToOneSession(t *testing.T) {
	e := newResolverEnv(t)
	ctx := context.Background()
	var calls atomic.Int32
	a, s1 := e.connect(t, "web1", &calls, goodFacts())
	l, err := e.res.For(ctx, RemoteServer("web1"), agent.CapDeploy)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	if l.Seq != s1.Seq {
		t.Fatalf("lease seq %d, session %d", l.Seq, s1.Seq)
	}
	if _, err := l.Ops.ContainerList(ctx); err != nil {
		t.Fatalf("op on its own session: %v", err)
	}
	a.Stop()
	e.EnrolledAgentSameName(t, "web1", &calls)
	s2 := e.WaitSession(t, "web1", s1.Seq)
	<-s2.HelloDone()
	s2.SetFacts(goodFacts())
	s2.MarkSynced()
	before := calls.Load()
	if _, err := l.Ops.ContainerList(ctx); !errors.Is(err, ErrServerDisconnected) {
		t.Fatalf("op on the old lease: %v", err)
	}
	if calls.Load() != before {
		t.Error("the op reached the new session")
	}
	l2, err := e.res.For(ctx, RemoteServer("web1"), agent.CapDeploy)
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Release()
	if l2.Seq != s2.Seq {
		t.Errorf("new lease on seq %d, want %d", l2.Seq, s2.Seq)
	}
	if _, err := l2.Ops.ContainerList(ctx); err != nil {
		t.Errorf("op on the new lease: %v", err)
	}
}

// EnrolledAgentSameName starts another client for an already enrolled server, with the
// certificate of its first enrollment (a reconnect after an agent restart).
func (e *resolverEnv) EnrolledAgentSameName(t *testing.T, name string, calls *atomic.Int32) {
	t.Helper()
	e.Reconnect(t, name, listOps(calls, hubtest.Instance, agent.CapDeploy))
}

// TestReplacedSessionIsDisconnectedNotRevoked: a session replaced by a new certificate (a
// renewal or an upgrade does the same) is a disconnect for the job holding it; only a registry
// that says "revoked" is a revocation.
func TestReplacedSessionIsDisconnectedNotRevoked(t *testing.T) {
	e := newResolverEnv(t)
	ctx := context.Background()
	_, s1 := e.connect(t, "web1", nil, goodFacts())
	l, err := e.res.For(ctx, RemoteServer("web1"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	e.Reenroll(t, "web1", listOps(nil, hubtest.Instance, agent.CapDeploy), nil)
	e.WaitSession(t, "web1", s1.Seq)
	if _, err := l.Ops.ContainerList(ctx); !errors.Is(err, ErrServerDisconnected) || errors.Is(err, ErrServerRevoked) {
		t.Fatalf("replaced session: %v", err)
	}
	// The mapping itself: the hub's ErrRevoked is "disconnected" while the registry still
	// has the server enrolled, "revoked" once it does not.
	bc := &boundCaller{r: e.res, s: s1, name: "web1"}
	if err := bc.mapErr(ctx, hub.ErrRevoked); !errors.Is(err, ErrServerDisconnected) {
		t.Errorf("ErrRevoked with the server enrolled: %v", err)
	}
	if _, err := e.Reg.Revoke(ctx, "web1"); err != nil {
		t.Fatal(err)
	}
	if err := bc.mapErr(ctx, hub.ErrRevoked); !errors.Is(err, ErrServerRevoked) {
		t.Errorf("ErrRevoked after a revoke: %v", err)
	}
	// An agent's own refusal stays itself.
	oe := &agent.OpError{Code: agent.CodeDocker, Msg: "x"}
	if err := bc.mapErr(ctx, oe); !errors.Is(err, error(oe)) {
		t.Errorf("an op error was rewritten: %v", err)
	}
}

func TestOpsInUseGate(t *testing.T) {
	e := newResolverEnv(t)
	ctx := context.Background()
	_, s := e.connect(t, "web1", nil, goodFacts())
	l1, err := e.res.For(ctx, RemoteServer("web1"))
	if err != nil {
		t.Fatal(err)
	}
	l2, err := e.res.ForSync(s)
	if err != nil {
		t.Fatal(err)
	}
	if n := e.res.InUse("web1"); n != 2 {
		t.Fatalf("in use %d", n)
	}
	if _, ok := e.res.TryExclusive("WEB1"); ok {
		t.Fatal("an exclusive holder got a server in use (the name is any case)")
	}
	l1.Release()
	l1.Release() // twice is harmless
	if n := e.res.InUse("web1"); n != 1 {
		t.Fatalf("in use after one release %d", n)
	}
	if _, ok := e.res.TryExclusive("web1"); ok {
		t.Fatal("the sync's hold does not count")
	}
	l2.Release()
	rel, ok := e.res.TryExclusive("web1")
	if !ok {
		t.Fatal("an idle server refused an exclusive holder")
	}
	if _, err := e.res.For(ctx, RemoteServer("web1")); !errors.Is(err, ErrServerBusy) || !Transient(err) {
		t.Fatalf("job during an exclusive hold: %v", err)
	}
	if _, err := e.res.ForSync(s); !errors.Is(err, ErrServerBusy) {
		t.Fatalf("sync during an exclusive hold: %v", err)
	}
	if _, ok := e.res.TryExclusive("web1"); ok {
		t.Fatal("two exclusive holders")
	}
	rel()
	l, err := e.res.For(ctx, RemoteServer("web1"))
	if err != nil {
		t.Fatalf("after the exclusive hold: %v", err)
	}
	l.Release()
	// Another server is not affected.
	if _, ok := e.res.TryExclusive("other"); !ok {
		t.Error("the gate is per server")
	}
}

// R-5: a live log stream's lease is bound to the session but never enters the ops-in-use gate.
func TestStreamLeaseDoesNotHoldTheGate(t *testing.T) {
	e := newResolverEnv(t)
	ctx := context.Background()
	_, _ = e.connect(t, "web1", nil, goodFacts())
	l, err := e.res.ForStream(ctx, RemoteServer("web1"))
	if err != nil {
		t.Fatal(err)
	}
	if n := e.res.InUse("web1"); n != 0 {
		t.Fatalf("a stream holds the gate: %d", n)
	}
	rel, ok := e.res.TryExclusive("web1")
	if !ok {
		t.Fatal("an open log stream held off an exclusive holder")
	}
	rel()
	l.Release() // harmless
	if n := e.res.InUse("web1"); n != 0 {
		t.Fatalf("in use %d", n)
	}
	// A job's lease still counts.
	j, err := e.res.For(ctx, RemoteServer("web1"))
	if err != nil {
		t.Fatal(err)
	}
	if n := e.res.InUse("web1"); n != 1 {
		t.Fatalf("a job's lease: %d", n)
	}
	j.Release()
}

type fakeHub struct{ s *hub.Session }

func (f fakeHub) Get(string) (*hub.Session, bool) { return f.s, f.s != nil }
func (f fakeHub) Replaced(*hub.Session) bool      { return false }

// TestLocalPathUnchanged: this server's lease is the in-process session as before: no
// registry read, no gate, a short bounded wait while there is no session, then ErrAgentDown.
// (The M3a/M3b suites in this package run over the same Caller.)
func TestLocalPathUnchanged(t *testing.T) {
	res := NewResolver(ResolverConfig{Hub: fakeHub{}, Servers: nopRows{}, LocalWait: 30 * time.Millisecond})
	l, err := res.For(context.Background(), LocalServer())
	if err != nil {
		t.Fatal(err)
	}
	if l.Seq != 0 || res.InUse("") != 0 {
		t.Error("the local lease holds a gate or a seq")
	}
	l.Release()
	start := time.Now()
	if _, err := l.Ops.ContainerList(context.Background()); !errors.Is(err, ErrAgentDown) {
		t.Fatalf("no local session: %v", err)
	}
	if d := time.Since(start); d < 20*time.Millisecond || d > 2*time.Second {
		t.Errorf("waited %s", d)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := l.Ops.ContainerList(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	if got := (Server{Local: true}).String(); got != "this server" {
		t.Errorf("string %q", got)
	}
	if s := OfProject("", false); !s.Local {
		t.Error("NULL server_name is this server")
	}
	if s := OfProject("web1", true); s.Local || s.Name != "web1" {
		t.Errorf("OfProject %+v", s)
	}
}

type nopRows struct{}

func (nopRows) Get(context.Context, string) (servers.Server, error) {
	return servers.Server{}, servers.ErrNotFound
}
