package hub

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

// renewReg is a Registry and RenewalRegistry whose answers a test controls. It records the order
// of the promotion against the agent's hello.
type renewReg struct {
	fakeReg
	promoteOK  atomic.Bool
	promoteErr atomic.Value // error
	promotes   atomic.Int32
	takeovers  atomic.Int32
	addrChange atomic.Bool
	oldCert    atomic.Bool
}

func newRenewReg() *renewReg {
	r := &renewReg{}
	r.ok.Store(true)
	r.promoteOK.Store(true)
	return r
}

func (r *renewReg) AuthenticateCert(_ context.Context, name, _, _ string) (servers.CertAuth, error) {
	return servers.CertAuth{Name: name, Kind: servers.CertCurrent}, nil
}
func (r *renewReg) PromoteCAS(context.Context, string, string, string) (bool, error) {
	if e, _ := r.promoteErr.Load().(error); e != nil {
		return false, e
	}
	r.promotes.Add(1)
	return r.promoteOK.Load(), nil
}
func (r *renewReg) NoteOldCert(context.Context, string, string) (bool, error) {
	return r.oldCert.Load(), nil
}
func (r *renewReg) NoteAddr(_ context.Context, _, addr string) (string, bool, error) {
	return "198.51.100.1", r.addrChange.Load(), nil
}
func (r *renewReg) NoteTakeover(context.Context, string) error { r.takeovers.Add(1); return nil }

type renewEnv struct {
	h       *Hub
	reg     *renewReg
	ctx     context.Context
	signals chan Signal
}

func newRenewEnv(t *testing.T, hk Hooks, opts ...Option) *renewEnv {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	reg := newRenewReg()
	e := &renewEnv{reg: reg, ctx: ctx, signals: make(chan Signal, 8)}
	e.h = New(ctx, quiet, append([]Option{WithRegistry(reg, nil), WithHooks(hk), WithSignals(func(s Signal) { e.signals <- s })}, opts...)...)
	return e
}

// attach connects a real (yamux-answering) agent from remote with a credential. onHello runs on the
// agent when it has answered `hello`.
func (e *renewEnv) attach(t *testing.T, id, remote string, cred credential, onHello func()) (agentConn net.Conn, returned <-chan error) {
	t.Helper()
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- e.h.attachAs(e.ctx, id, remote, a, 0, cred) }()
	go func() {
		_ = agent.Serve(e.ctx, b, agent.Config{Logs: newFakeLogs(), Mode: agent.ModeEnrolled, OnHello: onHello}, 0, quiet)
	}()
	t.Cleanup(func() { a.Close(); b.Close() })
	return b, done
}

// silent connects a session whose peer reads and discards everything: it never answers a ping.
func (e *renewEnv) silent(t *testing.T, id, remote string) <-chan error {
	t.Helper()
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- e.h.attachAs(e.ctx, id, remote, a, 0, credential{serial: "s0", sha: "x"}) }()
	go func() { _, _ = io.Copy(io.Discard, b) }()
	t.Cleanup(func() { a.Close(); b.Close() })
	return done
}

var nextCred = credential{serial: "n1", sha: "x", next: true, current: "c1"}

func TestPromotionOnlyAfterRecheck(t *testing.T) {
	e := newRenewEnv(t, Hooks{})
	e.reg.ok.Store(false) // the re-check fails
	_, done := e.attach(t, "web1", "203.0.113.1", nextCred, nil)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the refused session did not end")
	}
	if n := e.reg.promotes.Load(); n != 0 {
		t.Fatalf("promoted %d times although the re-check failed", n)
	}
}

func TestPromotionCommitsBeforeHello(t *testing.T) {
	e := newRenewEnv(t, Hooks{})
	var before atomic.Bool
	hello := make(chan struct{})
	e.attach(t, "web1", "203.0.113.1", nextCred, func() {
		before.Store(e.reg.promotes.Load() == 1)
		close(hello)
	})
	select {
	case <-hello:
	case <-time.After(5 * time.Second):
		t.Fatal("no hello")
	}
	if !before.Load() {
		t.Fatal("hello was sent before the promotion committed")
	}
}

func TestPromotionWriteErrorClosesBeforeHello(t *testing.T) {
	e := newRenewEnv(t, Hooks{})
	e.reg.promoteErr.Store(errors.New("database is locked"))
	var hello atomic.Bool
	_, done := e.attach(t, "web1", "203.0.113.1", nextCred, func() { hello.Store(true) })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the session stayed open after a failed promotion write")
	}
	if hello.Load() {
		t.Fatal("hello reached the agent after a failed promotion write")
	}
}

func TestPromotionLosesRaceToRevoke(t *testing.T) {
	var attached atomic.Bool
	e := newRenewEnv(t, Hooks{OnAttach: func(context.Context, *Session) { attached.Store(true) }})
	e.reg.promoteOK.Store(false) // zero rows: revoked, re-enrolled or promoted meanwhile
	var hello atomic.Bool
	_, done := e.attach(t, "web1", "203.0.113.1", nextCred, func() { hello.Store(true) })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the session stayed open")
	}
	if hello.Load() || attached.Load() {
		t.Fatalf("hello=%v onattach=%v for a session whose promotion changed no row", hello.Load(), attached.Load())
	}
	if _, ok := e.h.Get("web1"); ok {
		t.Fatal("the session is still registered")
	}
}

// A renewal replaces the session: the other session holding the old serial ends, the promoted one
// stays, and neither is a revocation (the registry row stays enrolled).
func TestRenewedSessionIsDisconnectedNotRevoked(t *testing.T) {
	e := newRenewEnv(t, Hooks{})
	_, oldDone := e.attach(t, "web1", "203.0.113.1", credential{serial: "c1", sha: "x"}, nil)
	waitFor(t, func() bool { _, ok := e.h.Get("web1"); return ok })
	hello := make(chan struct{})
	e.attach(t, "web1", "203.0.113.1", nextCred, func() { close(hello) })
	select {
	case <-oldDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the session with the old serial stayed open")
	}
	<-hello
	s, ok := e.h.Get("web1")
	if !ok || s.Serial() != "n1" || isClosed(s.Closed()) {
		t.Fatalf("the promoted session is not the live one: %v", ok)
	}
	if e.h.DisconnectFor("web1", "renewed") != true || !s.ys.IsClosed() {
		t.Fatal("DisconnectFor did not close the session")
	}
}

// CloseSession ends exactly the session it is given, not the one the name has by then.
func TestCloseSessionClosesOnlyThatSession(t *testing.T) {
	e := newRenewEnv(t, Hooks{})
	e.attach(t, "web1", "203.0.113.1", credential{serial: "c1", sha: "x"}, nil)
	waitFor(t, func() bool { _, ok := e.h.Get("web1"); return ok })
	first, _ := e.h.Get("web1")
	hello := make(chan struct{})
	e.attach(t, "web1", "203.0.113.1", nextCred, func() { close(hello) })
	<-hello
	second, _ := e.h.Get("web1")
	if second == first {
		t.Skip("the first session was still the live one")
	}
	e.h.CloseSession(first, "renewed") // already closed by the promotion; must not touch the second
	if isClosed(second.Closed()) {
		t.Fatal("CloseSession closed the session the name has now")
	}
	e.h.CloseSession(second, "renewed")
	if !second.ys.IsClosed() {
		t.Fatal("CloseSession did not close the session")
	}
	e.h.CloseSession(nil, "x")
}

func TestLiveConcurrentSessionRaisesTakeover(t *testing.T) {
	e := newRenewEnv(t, Hooks{})
	e.attach(t, "web1", "203.0.113.1", credential{serial: "c1", sha: "x"}, nil)
	waitFor(t, func() bool { _, ok := e.h.Get("web1"); return ok })
	e.attach(t, "web1", "198.51.100.4", credential{serial: "c1", sha: "x"}, nil)
	select {
	case sg := <-e.signals:
		if sg.Kind != SignalTakeover || sg.From != "203.0.113.1" || sg.To != "198.51.100.4" {
			t.Fatalf("signal %+v", sg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no takeover signal although the old session answered a ping")
	}
	if e.reg.takeovers.Load() != 1 {
		t.Fatalf("takeover recorded %d times", e.reg.takeovers.Load())
	}
}

func TestAddressChangeWithDeadOldSessionIsNotTakeover(t *testing.T) {
	e := newRenewEnv(t, Hooks{}, withPingBound(150*time.Millisecond))
	e.reg.addrChange.Store(true)
	e.silent(t, "web1", "203.0.113.1")
	waitFor(t, func() bool { _, ok := e.h.Get("web1"); return ok })
	e.attach(t, "web1", "198.51.100.4", credential{serial: "c1", sha: "x"}, nil)
	select {
	case sg := <-e.signals:
		if sg.Kind != SignalAddrChanged {
			t.Fatalf("signal %+v: a dead old session is information only", sg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no address information")
	}
	if e.reg.takeovers.Load() != 0 {
		t.Fatal("a dead old session was recorded as a takeover")
	}
}

func TestPingBoundedAtFiveSeconds(t *testing.T) {
	if defaultPingBound != 5*time.Second || newRenewEnv(t, Hooks{}).h.pingBound != 5*time.Second {
		t.Fatalf("the ping bound is %v, the plan says 5 s", defaultPingBound)
	}
	e := newRenewEnv(t, Hooks{}, withPingBound(200*time.Millisecond))
	e.silent(t, "web1", "203.0.113.1")
	waitFor(t, func() bool { _, ok := e.h.Get("web1"); return ok })
	start := time.Now()
	e.attach(t, "web1", "198.51.100.4", credential{serial: "c1", sha: "x"}, nil)
	waitFor(t, func() bool { s, ok := e.h.Get("web1"); return ok && s.remote == "198.51.100.4" })
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("the attach waited %v for a ping that never came back", d)
	}
}

// While a ping to an old session that never answers is pending, nothing else waits on the hub.
func TestPingDoesNotHoldHubMutex(t *testing.T) {
	e := newRenewEnv(t, Hooks{}, withPingBound(2*time.Second))
	e.silent(t, "web1", "203.0.113.1")
	waitFor(t, func() bool { _, ok := e.h.Get("web1"); return ok })
	e.attach(t, "web1", "198.51.100.4", credential{serial: "c1", sha: "x"}, nil) // pings the silent one
	time.Sleep(200 * time.Millisecond)                                           // the ping is pending now
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		e.h.Get("other")
		e.h.List()
		e.h.Disconnect("other")
		// A second attach for another name goes through while the ping is pending.
		e.attach(t, "web2", "203.0.113.9", credential{serial: "c2", sha: "x"}, nil)
		waitFor(t, func() bool { _, ok := e.h.Get("web2"); return ok })
	}()
	select {
	case <-finished:
	case <-time.After(1 * time.Second):
		t.Fatal("Get, List, Disconnect or another attach waited for the ping: the hub mutex is held")
	}
}

// The replaced certificate is refused with a 401 like any unregistered one; more than 15 minutes
// after the promotion it also raises the old-certificate signal, and pauses renewal (once).
func TestReplacedSerialAfter15MinutesAlerts(t *testing.T) {
	sigs := make(chan Signal, 4)
	e := newEnrollEnv(t, WithSignals(func(s Signal) { sigs <- s }))
	var mu sync.Mutex
	now := time.Now()
	e.reg.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	old := e.cert(t, "web1")
	cur, err := e.reg.Get(context.Background(), "web1")
	if err != nil {
		t.Fatal(err)
	}
	_, _, csr, err := pki.NewAgentKey("")
	if err != nil {
		t.Fatal(err)
	}
	is, err := e.reg.IssueNext(context.Background(), "web1", csr, cur.CertSerial, "system", "system")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := e.reg.PromoteCAS(context.Background(), "web1", cur.CertSerial, is.Cert.Serial); !ok || err != nil {
		t.Fatalf("promote: %v %v", ok, err)
	}
	status := func() int {
		tc := &tls.Config{InsecureSkipVerify: true, Certificates: []tls.Certificate{*old}} //nolint:gosec // a test client
		c := &http.Client{Transport: &http.Transport{TLSClientConfig: tc, DisableKeepAlives: true}}
		resp, err := c.Get(e.base + agent.ConnectPath)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	advance(10 * time.Minute)
	if got := status(); got != http.StatusUnauthorized {
		t.Fatalf("status %d", got)
	}
	select {
	case s := <-sigs:
		t.Fatalf("a signal within the 15 minute grace: %+v", s)
	default:
	}
	advance(6 * time.Minute)
	if got := status(); got != http.StatusUnauthorized {
		t.Fatalf("status %d", got)
	}
	select {
	case s := <-sigs:
		if s.Kind != SignalOldCert || s.Server != "web1" {
			t.Fatalf("signal %+v", s)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no old-certificate signal")
	}
	row, _ := e.reg.Get(context.Background(), "web1")
	if p, paused := e.reg.Paused(row); !paused || p.Text("web1") == "" {
		t.Fatal("renewal is not paused after the old-certificate signal")
	}
}

// Only the two confirmed signals pause renewal; an address change on its own does not.
func TestPauseOnlyAfterConfirmedSignal(t *testing.T) {
	e := newEnrollEnv(t)
	e.cert(t, "web1")
	ctx := context.Background()
	for _, a := range []string{"198.51.100.1", "198.51.100.2", "198.51.100.3"} {
		if _, _, err := e.reg.NoteAddr(ctx, "web1", a); err != nil {
			t.Fatal(err)
		}
	}
	row, _ := e.reg.Get(ctx, "web1")
	if _, paused := e.reg.Paused(row); paused {
		t.Fatal("address changes paused renewal")
	}
	if err := e.reg.NoteTakeover(ctx, "web1"); err != nil {
		t.Fatal(err)
	}
	row, _ = e.reg.Get(ctx, "web1")
	if _, paused := e.reg.Paused(row); !paused {
		t.Fatal("a confirmed concurrent session did not pause renewal")
	}
}
