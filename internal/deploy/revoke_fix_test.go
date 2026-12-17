package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

// Plan 0036 D3: a bound session that is gone is a revoke only when the registry says so.

// waitClosed waits for the session's end.
func waitClosed(t *testing.T, s *hub.Session) {
	t.Helper()
	select {
	case <-s.Closed():
	case <-time.After(5 * time.Second):
		t.Fatal("the session did not close")
	}
}

func TestBoundCallerGoneAfterRevokeIsRevoked(t *testing.T) {
	e := newResolverEnv(t)
	ctx := context.Background()
	a, s := e.connect(t, "web1", nil, goodFacts())
	l, err := e.res.For(ctx, RemoteServer("web1"), agent.CapDeploy)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	if _, err := e.Reg.Revoke(ctx, "web1"); err != nil {
		t.Fatal(err)
	}
	a.Stop()
	waitClosed(t, s)
	_, err = l.Ops.ContainerList(ctx)
	if !errors.Is(err, ErrServerRevoked) || errors.Is(err, ErrServerDisconnected) || Transient(err) {
		t.Fatalf("a call after the revoke: %v", err)
	}
	bc := &boundCaller{r: e.res, s: s, name: "web1"}
	if _, err := bc.logs(ctx, "c", 10); !errors.Is(err, ErrServerRevoked) {
		t.Errorf("logs: %v", err)
	}
	if _, err := bc.logsOnce(ctx, "c", 10); !errors.Is(err, ErrServerRevoked) {
		t.Errorf("logsOnce: %v", err)
	}
}

func TestBoundCallerInFlightRevokeIsRevoked(t *testing.T) {
	e := newResolverEnv(t)
	ctx := context.Background()
	inCall := make(chan struct{})
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	ops := listOps(nil, hubtestInstance(), agent.CapDeploy)
	ops[agent.OpContainerList] = func(ctx context.Context, _ json.RawMessage, _ *agent.Out) (any, error) {
		close(inCall)
		select {
		case <-block:
		case <-ctx.Done():
		}
		return agentops.ListResult{Containers: []agentops.ListedContainer{}}, nil
	}
	a := e.EnrolledAgent(t, "web1", ops, nil)
	s := e.WaitSession(t, "web1", 0)
	<-s.HelloDone()
	s.SetFacts(goodFacts())
	s.MarkSynced()
	l, err := e.res.For(ctx, RemoteServer("web1"), agent.CapDeploy)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	res := make(chan error, 1)
	go func() { _, err := l.Ops.ContainerList(ctx); res <- err }()
	<-inCall
	if _, err := e.Reg.Revoke(ctx, "web1"); err != nil {
		t.Fatal(err)
	}
	a.Stop()
	e.Hub.Disconnect("web1")
	waitClosed(t, s)
	select {
	case err := <-res:
		// The transport reports a session that ended mid-call as a broken stream (ErrAgentProtocol), which
		// mapErr leaves alone (it says nothing about why the session ended); it never says "disconnected only".
		if errors.Is(err, ErrServerDisconnected) && !errors.Is(err, ErrServerRevoked) {
			t.Fatalf("an in-flight call when the revoke landed was a plain disconnect: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the call did not end")
	}
	// The mapping of a transport error on that closed session, and the very next call, are revoked.
	bc := &boundCaller{r: e.res, s: s, name: "web1"}
	if err := bc.mapErr(ctx, io.ErrClosedPipe); !errors.Is(err, ErrServerRevoked) || Transient(err) {
		t.Errorf("a transport error on the revoked session: %v", err)
	}
	if _, err := l.Ops.ContainerList(ctx); !errors.Is(err, ErrServerRevoked) {
		t.Errorf("the next call: %v", err)
	}
}

func TestBoundCallerGoneAfterReplaceIsDisconnected(t *testing.T) {
	e := newResolverEnv(t)
	ctx := context.Background()
	_, s1 := e.connect(t, "web1", nil, goodFacts())
	l, err := e.res.For(ctx, RemoteServer("web1"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	e.Reenroll(t, "web1", listOps(nil, hubtestInstance(), agent.CapDeploy), nil)
	e.WaitSession(t, "web1", s1.Seq)
	_, err = l.Ops.ContainerList(ctx)
	if !errors.Is(err, ErrServerDisconnected) || errors.Is(err, ErrServerRevoked) {
		t.Fatalf("a renewal is never a revoke: %v", err)
	}
}

// errRows is a registry whose read fails.
type errRows struct {
	err   error
	delay bool
}

func (r errRows) Get(ctx context.Context, _ string) (servers.Server, error) {
	if r.delay {
		<-ctx.Done()
		return servers.Server{}, ctx.Err()
	}
	return servers.Server{}, r.err
}

func TestBoundCallerRegistryErrorStaysDisconnected(t *testing.T) {
	e := newResolverEnv(t)
	_, s := e.connect(t, "web1", nil, goodFacts())
	e.Hub.Disconnect("web1")
	waitClosed(t, s)
	old := revokedReadTimeout
	revokedReadTimeout = 100 * time.Millisecond
	t.Cleanup(func() { revokedReadTimeout = old })
	const secret = "DB-DSN-password-hunter2"
	for name, rows := range map[string]errRows{
		"read error": {err: errors.New("sqlite: " + secret)},
		"not found":  {err: servers.ErrNotFound},
		"timeout":    {delay: true},
	} {
		var logged strings.Builder
		res := NewResolver(ResolverConfig{Hub: e.Hub, Servers: rows, Log: slog.New(slog.NewTextHandler(&logged, nil))})
		bc := &boundCaller{r: res, s: s, name: "web1"}
		ctx := context.Background()
		check := func(path string, err error, notSent bool) {
			t.Helper()
			if !errors.Is(err, ErrServerDisconnected) || errors.Is(err, ErrServerRevoked) || !Transient(err) {
				t.Errorf("%s/%s: %v", name, path, err)
			}
			if notSent && !errors.Is(err, ErrNotSent) {
				t.Errorf("%s/%s: not an ErrNotSent: %v", name, path, err)
			}
			if err != nil && strings.Contains(err.Error(), secret) {
				t.Errorf("%s/%s: the read error's text reached the message: %v", name, path, err)
			}
		}
		_, err := bc.Call(ctx, agent.OpContainerList, nil, nil)
		check("pre-check", err, true)
		_, err = bc.logsOnce(ctx, "c", 1)
		check("logsOnce", err, false)
		check("in-flight", bc.mapErr(ctx, io.ErrUnexpectedEOF), false)
		check("hub.ErrRevoked", bc.mapErr(ctx, hub.ErrRevoked), true)
		if strings.Contains(logged.String(), secret) {
			t.Errorf("%s: the read error's text was logged: %s", name, logged.String())
		}
		if !strings.Contains(logged.String(), "web1") {
			t.Errorf("%s: no warning with the server name: %s", name, logged.String())
		}
	}
}

func TestRevokedErrorsAreNeverTransient(t *testing.T) {
	if Transient(serr("web1", ErrServerRevoked)) || errors.Is(serr("web1", ErrServerRevoked), ErrNotSent) || errors.Is(serr("web1", ErrServerRevoked), ErrServerDisconnected) {
		t.Error("ErrServerRevoked looks retryable")
	}
	// What the resolver returns for a revoked or unknown server, and what the bound caller returns.
	e := newResolverEnv(t)
	ctx := context.Background()
	if _, err := e.res.For(ctx, RemoteServer("nope")); err == nil || Transient(err) || !errors.Is(err, ErrServerRevoked) {
		t.Errorf("resolver, unknown: %v", err)
	}
	a, s := e.connect(t, "web1", nil, goodFacts())
	if _, err := e.Reg.Revoke(ctx, "web1"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.res.For(ctx, RemoteServer("web1")); err == nil || Transient(err) {
		t.Errorf("resolver, revoked: %v", err)
	}
	a.Stop()
	waitClosed(t, s)
	bc := &boundCaller{r: e.res, s: s, name: "web1"}
	_, err := bc.Call(ctx, agent.OpContainerList, nil, nil)
	for p, err := range map[string]error{"pre-check": err, "in-flight": bc.mapErr(ctx, io.ErrUnexpectedEOF), "hub.ErrRevoked": bc.mapErr(ctx, hub.ErrRevoked)} {
		if !errors.Is(err, ErrServerRevoked) || Transient(err) {
			t.Errorf("bound caller %s: %v", p, err)
		}
	}
}

// ---- the health gate ----

func gateRig(t *testing.T) (*rrig, *fakeJobServers) {
	t.Helper()
	g, fs := remoteRig(t)
	fs.liveOn(g, g.svc, 1, "10.250.0.2")
	g.start(false)
	return g, fs
}

func TestHealthGateEndsAtOnceOnDisconnectedSession(t *testing.T) {
	healthGateEndsAtOnce(t, ErrServerDisconnected, CodeServerDisconnected)
}
func TestHealthGateEndsAtOnceOnRevokedSession(t *testing.T) {
	healthGateEndsAtOnce(t, ErrServerRevoked, CodeServerRevoked)
}

func healthGateEndsAtOnce(t *testing.T, cause error, code string) {
	for _, strategy := range []string{"blue_green", "stop_first"} {
		for _, via := range []string{"probe", "inspect"} {
			t.Run(strategy+"/"+via, func(t *testing.T) {
				g, fs := gateRig(t)
				var checks atomic.Int32
				fs.ops.healthFn = func(context.Context, agentops.HealthArgs) (agentops.HealthResult, error) {
					checks.Add(1)
					if via == "probe" {
						return agentops.HealthResult{}, serr("web1", cause)
					}
					return agentops.HealthResult{OK: true, Status: 200}, nil
				}
				if via == "inspect" {
					fs.ops.inspectFn = func(context.Context, string) (agentops.ContainerState, error, bool) {
						checks.Add(1)
						return agentops.ContainerState{}, serr("web1", cause), true
					}
				}
				start := time.Now()
				d, job := g.deploy(g.svc, func(s *Snapshot) {
					s.Strategy = strategy
					s.Health = SnapHealth{Kind: "tcp", TimeoutS: 120, Passes: 1}
				})
				if s := g.wait(job); s != jobs.StateFailed {
					t.Fatalf("job %s (%+v)", s, g.row(d))
				}
				if took := time.Since(start); took > 2*time.Second {
					t.Errorf("the job took %s with a 120 s gate", took)
				}
				r := g.row(d)
				if r.code != code || r.status != "failed" {
					t.Errorf("%+v", r)
				}
				if checks.Load() == 0 {
					t.Error("the gate never ran")
				}
				var attempts int
				g.st.R.QueryRow(`SELECT attempts FROM jobs WHERE id = ?`, job).Scan(&attempts)
				if attempts > 1 {
					t.Errorf("the job ran %d attempts: a revoked or disconnected gate must not retry", attempts)
				}
			})
		}
	}
}

func TestHealthGateRegistryUnavailableKeepsWaiting(t *testing.T) {
	for name, cause := range map[string]error{
		"registry unavailable": hub.ErrRegistryUnavailable,
		"op error":             &agent.OpError{Code: agent.CodeDocker, Msg: "x"},
		"op timeout":           hub.ErrOpTimeout,
		"agent protocol":       hub.ErrAgentProtocol,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, fs := gateRig(t)
			var checks atomic.Int32
			fs.ops.healthFn = func(context.Context, agentops.HealthArgs) (agentops.HealthResult, error) {
				checks.Add(1)
				return agentops.HealthResult{}, cause
			}
			d, job := g.deploy(g.svc, func(s *Snapshot) { s.Health = SnapHealth{Kind: "tcp", TimeoutS: 5, Passes: 1} })
			g.wait(job)
			r := g.row(d)
			if r.code != CodeHealthTimeout {
				t.Errorf("%+v", r)
			}
			if checks.Load() < 3 {
				t.Errorf("the gate ended after %d check(s): the error was not one failed check", checks.Load())
			}
		})
	}
}

func TestLocalHealthGateUnchanged(t *testing.T) {
	g := newRRig(t)
	g.live(g.svc, 1, "10.250.0.2")
	var checks atomic.Int32
	g.ops.healthFn = func(context.Context, agentops.HealthArgs) (agentops.HealthResult, error) {
		checks.Add(1)
		return agentops.HealthResult{}, errors.New("the check could not run")
	}
	g.start(false)
	d, job := g.deploy(g.svc, func(s *Snapshot) { s.Health = SnapHealth{Kind: "tcp", TimeoutS: 5, Passes: 1} })
	g.wait(job)
	if r := g.row(d); r.code != CodeHealthTimeout || checks.Load() < 3 {
		t.Errorf("%+v after %d checks", r, checks.Load())
	}
}

// ---- the agent upgrade ----

func TestAgentUpgradeAfterRevokeIsHonest(t *testing.T) {
	const want = "the server is revoked; ServerDock no longer manages it"
	t.Run("hub refused", func(t *testing.T) {
		// The row is enrolled when the upgrade reads it and revoked right after: the hub's own re-check
		// before the op refuses (hub.ErrRevoked) and the registry confirms the revoke.
		r, s := newUpRig(t, "0.1.0", agent.CapDeploy, agent.CapUpgrade)
		disconnects := atomic.Int32{}
		r.up.Disconnect = func(name string) bool { disconnects.Add(1); return r.Hub.Disconnect(name) }
		rows := &flipRows{inner: r.Reg, onFirst: func() {
			if _, err := r.Reg.Revoke(context.Background(), "web1"); err != nil {
				t.Error(err)
			}
		}}
		res := NewResolver(ResolverConfig{Hub: r.Hub, Servers: rows, Now: r.res.cfg.Now})
		r.up.Resolver = res
		r.res = res
		_, err := r.up.Upgrade(context.Background(), "web1")
		assertRevokedUpgrade(t, r, s, err, want, &disconnects)
	})
	t.Run("pre-check", func(t *testing.T) {
		r, s := newUpRig(t, "0.1.0", agent.CapDeploy, agent.CapUpgrade)
		disconnects := atomic.Int32{}
		r.up.Disconnect = func(name string) bool { disconnects.Add(1); return r.Hub.Disconnect(name) }
		// The row is read twice: session() sees it enrolled; the bound caller's check, revoked.
		rows := &flipRows{inner: r.Reg}
		hb := &flipHub{SessionHub: r.Hub, rows: rows}
		res := NewResolver(ResolverConfig{Hub: hb, Servers: rows, Now: r.res.cfg.Now})
		r.up.Resolver = res
		r.res = res
		_, err := r.up.Upgrade(context.Background(), "web1")
		assertRevokedUpgrade(t, r, s, err, want, &disconnects)
	})
}

func assertRevokedUpgrade(t *testing.T, r *upRig, s *hub.Session, err error, want string, disconnects *atomic.Int32) {
	t.Helper()
	var ref *servers.UpgradeRefusal
	if !errors.As(err, &ref) || ref.Msg != want {
		t.Fatalf("the upgrade answered %v, want a refusal %q", err, want)
	}
	if _, ok := r.res.Upgrading("web1"); ok {
		t.Error("the upgrading mark was not cleared")
	}
	if disconnects.Load() != 0 {
		t.Error("Disconnect was called")
	}
	_ = s
}

// flipRows reads the real registry; from its second read on it reports the row revoked.
type flipRows struct {
	inner   ServerRows
	n       atomic.Int32
	onFirst func() // runs after the first read
}

func (f *flipRows) Get(ctx context.Context, name string) (servers.Server, error) {
	row, err := f.inner.Get(ctx, name)
	if n := f.n.Add(1); n >= 2 {
		row.State = servers.StateRevoked
	} else if f.onFirst != nil {
		f.onFirst()
	}
	return row, err
}

// flipHub reports every session replaced once the registry has been read once.
type flipHub struct {
	SessionHub
	rows *flipRows
}

func (h *flipHub) Replaced(s *hub.Session) bool {
	return h.rows.n.Load() >= 1 || h.SessionHub.Replaced(s)
}

func hubtestInstance() string { return goodFacts().Instance }
