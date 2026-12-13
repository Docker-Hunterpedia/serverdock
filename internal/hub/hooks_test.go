package hub

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

// fakeReg is a Registry whose answer a test controls; it lets attachAs run over a pipe
// with a credential, with no TLS and no database.
type fakeReg struct{ ok atomic.Bool }

func (f *fakeReg) Authenticate(_ context.Context, name, _, _ string) (string, bool, error) {
	return name, f.ok.Load(), nil
}
func (f *fakeReg) Enroll(context.Context, string, []byte, string) (servers.Enrolled, error) {
	return servers.Enrolled{}, servers.ErrBadToken
}

type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *logBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

type pipeEnv struct {
	h      *Hub
	reg    *fakeReg
	logs   *logBuf
	ctx    context.Context
	cancel context.CancelFunc
}

func newPipeEnv(t *testing.T, hk Hooks) *pipeEnv {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	reg := &fakeReg{}
	reg.ok.Store(true)
	buf := &logBuf{}
	log := slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	e := &pipeEnv{h: New(ctx, log, WithRegistry(reg, nil), WithHooks(hk)), reg: reg, logs: buf, ctx: ctx, cancel: cancel}
	t.Cleanup(cancel)
	return e
}

// attach connects a fake agent over a pipe. serial "" is a session with no certificate. It returns
// the agent side's connection (closing it ends the session) and a channel closed when
// attachAs has returned.
func (e *pipeEnv) attach(t *testing.T, id, serial string) (agentConn net.Conn, returned <-chan struct{}) {
	t.Helper()
	a, b := net.Pipe()
	done := make(chan struct{})
	cred := credential{}
	if serial != "" {
		cred = credential{serial: serial, sha: "x"}
	}
	go func() { defer close(done); _ = e.h.attachAs(e.ctx, id, "test", a, 0, cred) }()
	go func() {
		_ = agent.Serve(e.ctx, b, agent.Config{Logs: newFakeLogs(), Mode: agent.ModeEnrolled}, 0, quiet)
	}()
	t.Cleanup(func() { a.Close(); b.Close() })
	return b, done
}

func waitUntil(t *testing.T, what string, f func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// TestSyncRunsOnlyAfterRecheckPasses: OnAttach and OnDetach are called for an enrolled session
// that passed the re-check, after hello; never for a session the re-check closed, nor for a
// session with no certificate.
func TestSyncRunsOnlyAfterRecheckPasses(t *testing.T) {
	var attached, detached atomic.Int32
	var helloDoneAtAttach atomic.Bool
	var names sync.Map
	e := newPipeEnv(t, Hooks{
		OnAttach: func(ctx context.Context, s *Session) {
			attached.Add(1)
			names.Store(s.ID, true)
			select {
			case <-s.HelloDone():
				helloDoneAtAttach.Store(true)
			default:
			}
		},
		OnDetach: func(s *Session) { detached.Add(1) },
	})
	// The re-check refuses: closed, no hook of either kind.
	e.reg.ok.Store(false)
	_, ret := e.attach(t, "refused", "s0")
	select {
	case <-ret:
	case <-time.After(5 * time.Second):
		t.Fatal("a refused session was not closed")
	}
	if attached.Load() != 0 || detached.Load() != 0 {
		t.Fatalf("hooks for a refused session: %d attach, %d detach", attached.Load(), detached.Load())
	}
	// A session with no certificate: closed by the re-check, no hooks.
	e.reg.ok.Store(true)
	_, tokRet := e.attach(t, "tok", "")
	select {
	case <-tokRet:
	case <-time.After(5 * time.Second):
		t.Fatal("a session with no certificate was not closed")
	}
	if attached.Load() != 0 || detached.Load() != 0 {
		t.Fatalf("hooks for a session with no certificate: %d, %d", attached.Load(), detached.Load())
	}
	// An enrolled session that passes.
	conn, ret2 := e.attach(t, "web1", "s1")
	waitUntil(t, "OnAttach", func() bool { return attached.Load() == 1 })
	if !helloDoneAtAttach.Load() {
		t.Error("OnAttach ran before hello finished")
	}
	conn.Close()
	<-ret2
	if detached.Load() != 1 || attached.Load() != 1 {
		t.Errorf("after the session ended: %d attach, %d detach", attached.Load(), detached.Load())
	}
}

// TestNoConnectedLogAfterFailedRecheck: "agent connected" was logged even for a session the
// re-check closed; now a failed re-check logs only the refusal.
func TestNoConnectedLogAfterFailedRecheck(t *testing.T) {
	e := newPipeEnv(t, Hooks{})
	e.reg.ok.Store(false)
	_, ret := e.attach(t, "refused", "s0")
	<-ret
	out := e.logs.String()
	if strings.Contains(out, "agent connected") || strings.Contains(out, "agent disconnected") {
		t.Fatalf("a refused session was logged as connected:\n%s", out)
	}
	if !strings.Contains(out, "agent session refused after connect") {
		t.Fatalf("the refusal was not logged:\n%s", out)
	}
	e.reg.ok.Store(true)
	conn, ret2 := e.attach(t, "web1", "s1")
	waitSession(t, e.h, "web1", 0)
	conn.Close()
	<-ret2
	if !strings.Contains(e.logs.String(), "agent connected") {
		t.Fatalf("a good session was not logged:\n%s", e.logs.String())
	}
}

// TestSyncStopsWhenSessionCloses: the context OnAttach gets ends when the yamux session
// closes, though the request context does not (R0031-2, Y2): the handler returns at once and
// attachAs returns without waiting for anything. A session closing while it waits for a slot
// of the global cap returns at once too, and its hook never runs.
func TestSyncStopsWhenSessionCloses(t *testing.T) {
	started := make(chan struct{}, 8)
	var attached atomic.Int32
	e := newPipeEnv(t, Hooks{OnAttach: func(ctx context.Context, s *Session) {
		attached.Add(1)
		started <- struct{}{}
		<-ctx.Done() // a sync that would run for ten minutes
	}})
	conn, ret := e.attach(t, "web1", "s1")
	<-started
	conn.Close()
	select {
	case <-ret:
	case <-time.After(3 * time.Second):
		t.Fatal("the session did not end: the hook was not cancelled by the close")
	}

	// Waiting for a slot: fill the cap, attach another, close it.
	var rel []func()
	for range MaxConcurrentSyncs {
		r, err := e.h.SyncSlot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		rel = append(rel, r)
	}
	before := attached.Load()
	conn2, ret2 := e.attach(t, "web2", "s2")
	waitSession(t, e.h, "web2", 0)
	time.Sleep(100 * time.Millisecond) // it is waiting for a slot now
	if attached.Load() != before {
		t.Fatal("a hook ran without a slot")
	}
	conn2.Close()
	select {
	case <-ret2:
	case <-time.After(3 * time.Second):
		t.Fatal("a session waiting for a slot did not end when it closed")
	}
	if attached.Load() != before {
		t.Fatal("the hook ran for a session that closed while it waited")
	}
	for _, r := range rel {
		r()
	}
	if _, err := e.h.SyncSlot(context.Background()); err != nil {
		t.Fatal(err) // the slots are all free again
	}
	// The wait for a slot also ends with its own context.
	for range MaxConcurrentSyncs - 1 {
		if _, err := e.h.SyncSlot(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := e.h.SyncSlot(ctx); err == nil {
		t.Fatal("a fifth slot was granted")
	}
}

// TestReconnectBurstSyncCap: 16 agents connect at once; at most MaxConcurrentSyncs hooks run
// at the same time, all 16 run in the end, and the peak heap growth is recorded.
func TestReconnectBurstSyncCap(t *testing.T) {
	var cur, peak, done atomic.Int32
	release := make(chan struct{})
	e := newPipeEnv(t, Hooks{OnAttach: func(ctx context.Context, s *Session) {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		select {
		case <-release:
		case <-time.After(20 * time.Millisecond):
		case <-ctx.Done():
		}
		cur.Add(-1)
		done.Add(1)
	}})
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	for i := range DefaultMaxSessions {
		e.attach(t, "srv"+string(rune('a'+i)), "s"+string(rune('a'+i)))
	}
	waitUntil(t, "the first syncs to fill the cap", func() bool { return cur.Load() == MaxConcurrentSyncs })
	close(release)
	waitUntil(t, "all 16 syncs", func() bool { return done.Load() == DefaultMaxSessions })
	if p := peak.Load(); p > MaxConcurrentSyncs {
		t.Fatalf("%d syncs ran at once, the cap is %d", p, MaxConcurrentSyncs)
	}
	runtime.ReadMemStats(&m1)
	delta := int64(m1.HeapInuse) - int64(m0.HeapInuse)
	t.Logf("16 sessions, peak syncs %d, HeapInuse delta %d KiB", peak.Load(), delta>>10)
	if delta > 40<<20 {
		t.Errorf("heap grew by %d MiB in a burst (budget 40 MiB)", delta>>20)
	}
}

// TestOneSyncPerSession: the session's flag lets one sync in at a time.
func TestOneSyncPerSession(t *testing.T) {
	s := &Session{synced: make(chan struct{})}
	if !s.BeginSync() || s.BeginSync() {
		t.Fatal("a second sync was let in")
	}
	s.EndSync()
	if !s.BeginSync() {
		t.Fatal("the flag was not released")
	}
	select {
	case <-s.Synced():
		t.Fatal("synced before MarkSynced")
	default:
	}
	s.MarkSynced()
	s.MarkSynced() // twice is harmless
	<-s.Synced()
}

// TestHooksReadyHoldsTheSyncBackAndTakesNoSlot: while Hooks.Ready is open-pending (an update
// trial), OnAttach does not run and no slot of the global cap is held by the waiting session; a
// session that closes meanwhile never runs its hook; once Ready is closed the hook runs.
func TestHooksReadyHoldsTheSyncBackAndTakesNoSlot(t *testing.T) {
	ready := make(chan struct{})
	var attached atomic.Int32
	e := newPipeEnv(t, Hooks{Ready: ready, OnAttach: func(ctx context.Context, s *Session) {
		attached.Add(1)
	}})
	conn, ret := e.attach(t, "web1", "s1")
	waitSession(t, e.h, "web1", 0)
	time.Sleep(150 * time.Millisecond)
	if attached.Load() != 0 {
		t.Fatal("a hook ran during the trial")
	}
	// The waiting session holds no slot: the whole cap can still be taken.
	var rel []func()
	for range MaxConcurrentSyncs {
		r, err := e.h.SyncSlot(context.Background())
		if err != nil {
			t.Fatalf("a waiting session held a slot: %v", err)
		}
		rel = append(rel, r)
	}
	for _, r := range rel {
		r()
	}
	// A session that closes while it waits never runs its hook.
	conn.Close()
	select {
	case <-ret:
	case <-time.After(3 * time.Second):
		t.Fatal("a session waiting for Ready did not end when it closed")
	}
	if attached.Load() != 0 {
		t.Fatal("the hook ran for a session that closed during the trial")
	}
	// After the trial passes, a session syncs.
	close(ready)
	conn2, ret2 := e.attach(t, "web2", "s2")
	waitUntil(t, "OnAttach after Ready", func() bool { return attached.Load() == 1 })
	conn2.Close()
	<-ret2
}
