package deploy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// logBuf is a log sink that is safe to read while the code under test writes.
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.b.Write(p) }
func (l *logBuf) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// count is the number of log lines at level (WARN, INFO) that contain every part.
func (l *logBuf) count(level string, parts ...string) int {
	n := 0
	for _, line := range strings.Split(l.String(), "\n") {
		if !strings.Contains(line, "level="+level) {
			continue
		}
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(line, p)
		}
		if ok {
			n++
		}
	}
	return n
}

// engineRig is an Engine over a real store and a docker whose facts a test sets.
type engineRig struct {
	t     *testing.T
	st    *store.Store
	e     *Engine
	log   *logBuf
	mu    sync.Mutex
	facts dockerapi.HostFacts
	err   error
	reads int
}

func newEngineRig(t *testing.T, version string) *engineRig {
	t.Helper()
	g := &engineRig{t: t, st: openStore(t), log: &logBuf{}, facts: dockerapi.HostFacts{Version: version, DaemonAPIVersion: "1.54", MemTotal: 2 << 30, NCPU: 4, DockerRootDir: "/var/lib/docker"}}
	g.e = NewEngine(EngineConfig{DB: g.st, Log: slog.New(slog.NewTextHandler(g.log, nil)), Read: func(context.Context) (dockerapi.HostFacts, error) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.reads++
		return g.facts, g.err
	}})
	return g
}

func (g *engineRig) setVersion(v string) { g.mu.Lock(); g.facts.Version = v; g.mu.Unlock() }
func (g *engineRig) nReads() int         { g.mu.Lock(); defer g.mu.Unlock(); return g.reads }
func (g *engineRig) setErr(err error)    { g.mu.Lock(); g.err = err; g.mu.Unlock() }

func (g *engineRig) meta() (string, bool) {
	var v string
	err := g.st.R.QueryRow(`SELECT value FROM meta WHERE key = ?`, MetaEngineVersion).Scan(&v)
	return v, err == nil
}

func (g *engineRig) status() actions.EngineStatus {
	g.t.Helper()
	st, err := g.e.Status(context.Background(), "")
	if err != nil {
		g.t.Fatal(err)
	}
	return st
}

// The first run records the engine it finds as the baseline, with no warning and
// nothing to acknowledge.
func TestFirstRunRecordsTheEngineSilently(t *testing.T) {
	g := newEngineRig(t, "29.9.3")
	g.setErr(errors.New("docker is down"))
	if st := g.status(); st.Known {
		t.Fatalf("known before any read: %+v", st)
	}
	g.setErr(nil)
	if _, ok := g.meta(); ok {
		t.Fatal("recorded before any read")
	}
	g.e.Observe(context.Background())
	if v, ok := g.meta(); !ok || v != "29.9.3" {
		t.Fatalf("meta %q %v", v, ok)
	}
	st := g.status()
	if !st.Known || st.Version != "29.9.3" || st.Acknowledged != "29.9.3" || st.Changed || st.Pre28 || st.Unrecognised || st.MemTotalMB != 2048 || st.NCPU != 4 {
		t.Errorf("%+v", st)
	}
	if n := g.log.count("WARN") + g.log.count("ERROR"); n != 0 {
		t.Errorf("the first run logged %d warnings:\n%s", n, g.log.String())
	}
	// A second connection with the same engine says nothing and writes nothing new.
	g.e.Observe(context.Background())
	if n := g.log.count("WARN"); n != 0 || g.status().Changed {
		t.Errorf("a repeat raised something:\n%s", g.log.String())
	}
	// A value that is already there is never overwritten by a read (a second process,
	// or an older start): INSERT OR IGNORE.
	mustExec(t, g.st, `UPDATE meta SET value = '28.0.0' WHERE key = ?`, MetaEngineVersion)
	g.e.Observe(context.Background())
	if v, _ := g.meta(); v != "28.0.0" {
		t.Errorf("a read overwrote the acknowledged version: %q", v)
	}
}

// A different engine than the acknowledged one shows as changed until an admin
// acknowledges exactly that version.
func TestEngineChangeRaisesNeedsAttentionUntilAcknowledged(t *testing.T) {
	g := newEngineRig(t, "29.9.3")
	ctx := context.Background()
	g.e.Observe(ctx)
	g.setVersion("29.10.0")
	g.e.Observe(ctx)
	st := g.status()
	if !st.Changed || st.Version != "29.10.0" || st.Acknowledged != "29.9.3" {
		t.Fatalf("%+v", st)
	}
	if g.log.count("WARN", "changed", "was=29.9.3", "now=29.10.0") != 1 {
		t.Errorf("log:\n%s", g.log.String())
	}
	// Seen again at the next reconnect: still changed, logged once.
	g.e.Observe(ctx)
	if !g.status().Changed || g.log.count("WARN", "changed") != 1 {
		t.Errorf("a repeat logged again:\n%s", g.log.String())
	}
	// Nothing acknowledges by itself.
	if v, _ := g.meta(); v != "29.9.3" {
		t.Errorf("meta %q", v)
	}
	// An acknowledgement of anything but the version shown is a conflict and changes nothing.
	for _, v := range []string{"29.9.3", "30.0.0", ""} {
		if _, err := g.e.Ack(ctx, "", v); !errors.Is(err, actions.ErrConflict) {
			t.Errorf("Ack(%q): %v", v, err)
		}
	}
	if v, _ := g.meta(); v != "29.9.3" || !g.status().Changed {
		t.Fatalf("a refused ack changed the state: %q", v)
	}
	if st, err := g.e.Ack(ctx, "", "29.10.0"); err != nil || st.Changed || st.Acknowledged != "29.10.0" {
		t.Fatalf("%+v %v", st, err)
	}
	if v, _ := g.meta(); v != "29.10.0" || g.status().Changed {
		t.Errorf("after the ack: %q %+v", v, g.status())
	}
	// Acknowledging again is harmless, and the engine changing back is a change again.
	if _, err := g.e.Ack(ctx, "", "29.10.0"); err != nil {
		t.Error(err)
	}
	g.setVersion("29.9.3")
	g.e.Observe(ctx)
	if !g.status().Changed || g.log.count("WARN", "changed", "now=29.9.3") != 1 {
		t.Errorf("changing back: %+v\n%s", g.status(), g.log.String())
	}
	// With nothing read yet an ack is a 503, not a guess.
	fresh := newEngineRig(t, "29.9.3")
	fresh.setErr(errors.New("docker is down"))
	if _, err := fresh.e.Ack(ctx, "", "29.9.3"); !errors.Is(err, actions.ErrUnavailable) {
		t.Errorf("ack before any read: %v", err)
	}
}

// ServerDock keeps running while the daemon is upgraded and restarted: the events
// stream drops, the reconnect reads the facts again, and the change shows without a
// ServerDock restart.
func TestEngineChangeSeenAfterADaemonRestart(t *testing.T) {
	var eng *Engine
	var rig *engineRig
	g := newRecRig(t, func(r *recRig, c *ReconcilerConfig) {
		rig = newEngineRig(t, "29.9.3")
		rig.st = r.st
		rig.e = NewEngine(EngineConfig{DB: r.st, Log: slog.New(slog.NewTextHandler(rig.log, nil)), Read: func(context.Context) (dockerapi.HostFacts, error) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			rig.reads++
			return rig.facts, rig.err
		}})
		eng = rig.e
		c.Engine = eng
	})
	g.run()
	g.waitUp()
	// The read follows the first resync (and the up flag): wait for it.
	g.until("the first read", func() bool { return rig.nReads() >= 1 })
	time.Sleep(20 * time.Millisecond) // let Observe record it (a status call before that would read on demand)
	if st := rig.status(); !st.Known || st.Changed || st.Version != "29.9.3" {
		t.Fatalf("after the first connect: %+v", st)
	}
	if rig.nReads() != 1 {
		t.Errorf("%d reads on the first connect, want 1", rig.nReads())
	}
	// The daemon is upgraded and restarted: the stream ends, the watcher reconnects.
	rig.setVersion("29.10.0")
	g.rops.drop(errors.New("the daemon restarted"))
	g.until("the second stream", func() bool { return g.rops.nStreams() == 2 })
	g.waitUp()
	g.until("the second read", func() bool { rig.mu.Lock(); defer rig.mu.Unlock(); return rig.reads >= 2 })
	st := rig.status()
	if !st.Changed || st.Version != "29.10.0" || st.Acknowledged != "29.9.3" {
		t.Fatalf("after the reconnect: %+v", st)
	}
	if rig.nReads() != 2 {
		t.Errorf("%d reads after one reconnect, want 2 (one per connection, no timer)", rig.nReads())
	}
}

// What a version string means for the pre-28 warning and the flags.
func TestPre28WarningOnlyBelow28AndNeverOnAnUnknownFormat(t *testing.T) {
	for _, tc := range []struct {
		version      string
		warn         bool
		pre28        bool
		unrecognised bool
	}{
		{"27.5.1", true, true, false},
		{"25.0.3", true, true, false},
		{"20.10.24", true, true, false},
		{"27.4.0-rc.1", true, true, false},
		{"28.0.0", false, false, false},
		{"28.0.0-rc.1", false, false, false},
		{"29.9.3", false, false, false},
		{"29.10.0-rc.2", false, false, false},
		{"unknown", false, false, true},
		{"v27.0.0", false, false, true},
		{"", false, false, true},
	} {
		g := newEngineRig(t, tc.version)
		g.e.Observe(context.Background())
		st := g.status()
		if st.Pre28 != tc.pre28 || st.Unrecognised != tc.unrecognised {
			t.Errorf("%q: %+v", tc.version, st)
		}
		warns := g.log.count("WARN", "older than 28.0.0")
		if (warns == 1) != tc.warn || warns > 1 {
			t.Errorf("%q: %d pre-28 warnings, want warn=%v\n%s", tc.version, warns, tc.warn, g.log.String())
		}
		if tc.warn && !strings.Contains(g.log.String(), "N13") {
			t.Errorf("%q: the warning does not point at the docs", tc.version)
		}
		if !tc.warn && g.log.count("WARN", "28") != 0 {
			t.Errorf("%q: a claim about 28 for an engine that is not older: %s", tc.version, g.log.String())
		}
		// Once, not on every reconnect.
		g.e.Observe(context.Background())
		g.e.Observe(context.Background())
		if n := g.log.count("WARN", "older than 28.0.0"); n > 1 {
			t.Errorf("%q: the warning was written %d times", tc.version, n)
		}
	}
}

// A read that fails is logged and nothing else: the connection goes on, the facts
// last read stay, and the next connection tries again.
func TestFailedInfoNeverFailsTheResync(t *testing.T) {
	var rig *engineRig
	g := newRecRig(t, func(r *recRig, c *ReconcilerConfig) {
		rig = newEngineRig(t, "29.9.3")
		rig.setErr(errors.New("docker did not answer /info"))
		rig.e = NewEngine(EngineConfig{DB: r.st, Log: slog.New(slog.NewTextHandler(rig.log, nil)), Read: func(context.Context) (dockerapi.HostFacts, error) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			rig.reads++
			return rig.facts, rig.err
		}})
		c.Engine = rig.e
	})
	_, id := g.activeDeploy(g.svc, 1, "10.250.0.2", true)
	g.run()
	g.waitUp() // up: the resync finished although the read failed
	g.until("the failure is logged", func() bool { return rig.log.count("WARN", "could not be read") >= 1 })
	if g.gates.Load() != 1 {
		t.Errorf("the start gate opened %d times", g.gates.Load())
	}
	if c, ok := g.routes.State().Get(id); !ok || c.State != StateRunning {
		t.Errorf("the resync did not load the state: %+v %v", c, ok)
	}
	if rig.log.count("WARN", "could not be read") != 1 {
		t.Errorf("the failure was not logged once:\n%s", rig.log.String())
	}
	if st := rig.status(); st.Known {
		t.Errorf("a failed read left facts: %+v", st)
	}
	// Docker answers on the next connection: the facts arrive, the change check runs.
	rig.setErr(nil)
	g.rops.drop(errors.New("docker restarted"))
	g.until("the second stream", func() bool { return g.rops.nStreams() == 2 })
	g.waitUp()
	if st := rig.status(); !st.Known || st.Version != "29.9.3" {
		t.Errorf("%+v", st)
	}
	// Facts, the source of the host's totals, reads on demand while none is known, and
	// keeps the last good answer when a later read fails.
	rig2 := newEngineRig(t, "29.9.3")
	rig2.setErr(errors.New("no answer"))
	if _, err := rig2.e.Facts(context.Background()); err == nil {
		t.Error("Facts answered while Docker did not")
	}
	rig2.setErr(nil)
	if f, err := rig2.e.Facts(context.Background()); err != nil || f.MemTotal != 2<<30 {
		t.Errorf("%+v %v", f, err)
	}
	rig2.setErr(errors.New("gone again"))
	rig2.e.Observe(context.Background())
	if f, err := rig2.e.Facts(context.Background()); err != nil || f.NCPU != 4 {
		t.Errorf("the last facts were lost: %+v %v", f, err)
	}
	var none *Engine
	none.Observe(context.Background()) // a nil engine does nothing
	if _, err := none.Facts(context.Background()); err == nil {
		t.Error("a nil engine has facts")
	}
}

// engineRegistry is a registry with the built-ins over a real store and audit log.
func engineRegistry(t *testing.T, g *engineRig) *actions.Registry {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(g.st, log)
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, log)
	actions.RegisterBuiltins(reg, actions.Deps{Version: "test", Audit: al, Docker: fakeInfo{g: g}, Engine: g.e, DB: g.st.R})
	return reg
}

// fakeInfo is the live /version: always the engine the rig's daemon is now.
type fakeInfo struct {
	g   *engineRig
	err error
}

func (f fakeInfo) Info(context.Context) (string, string, error) {
	f.g.mu.Lock()
	defer f.g.mu.Unlock()
	return f.g.facts.Version, "1.54", f.err
}

// Acknowledging is an admin action, and an audited one: an intent and an outcome.
func TestAckIsAdminAndAudited(t *testing.T) {
	g := newEngineRig(t, "29.9.3")
	ctx := context.Background()
	g.e.Observe(ctx)
	g.setVersion("29.10.0")
	g.e.Observe(ctx)
	reg := engineRegistry(t, g)
	invoke := func(a actions.Actor, version string) error {
		_, err := reg.Invoke(ctx, a, "system.docker_ack", []byte(`{"version":"`+version+`"}`), actions.Options{})
		return err
	}
	info, ok := reg.Lookup("system.docker_ack")
	if !ok || info.Risk != actions.RiskMutate || info.Scope != actions.ScopeAdmin || info.Sensitive || info.SessionOnly {
		t.Fatalf("%+v", info)
	}
	for name, a := range map[string]actions.Actor{"read token": readTok, "write token": writeTok} {
		if err := invoke(a, "29.10.0"); err == nil {
			t.Errorf("a %s acknowledged the engine", name)
		}
	}
	if !g.status().Changed {
		t.Fatal("a refused call acknowledged")
	}
	if err := invoke(adminTok, "bad\"version"); err == nil || !g.status().Changed {
		t.Errorf("a malformed version: %v", err)
	}
	if err := invoke(adminTok, "29.10.0"); err != nil {
		t.Fatal(err)
	}
	if g.status().Changed {
		t.Error("the admin's acknowledgement did not clear the change")
	}
	var intents, outcomes int
	if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'system.docker_ack' AND phase = 'intent' AND risk = 'mutate' AND target = 'docker_engine'`).Scan(&intents); err != nil {
		t.Fatal(err)
	}
	if err := g.st.R.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'system.docker_ack' AND phase = 'outcome' AND result = 'ok'`).Scan(&outcomes); err != nil {
		t.Fatal(err)
	}
	if intents != 1 || outcomes != 1 {
		t.Errorf("%d intent and %d outcome rows for the one acknowledgement that ran", intents, outcomes)
	}
	// Without an Engine neither the ack nor the extra fields exist.
	al, err := audit.New(g.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	bare := actions.New(al, slog.New(slog.NewTextHandler(io.Discard, nil)))
	actions.RegisterBuiltins(bare, actions.Deps{Version: "test", Docker: fakeInfo{g: g}})
	if _, ok := bare.Lookup("system.docker_ack"); ok {
		t.Error("system.docker_ack is registered with no engine source")
	}
}

// system.docker adds what ServerDock remembers to the live answer, and the flags always
// describe the version it shows; with Docker down it still answers from the last facts.
func TestSystemDockerShowsWhatIsRemembered(t *testing.T) {
	g := newEngineRig(t, "27.5.1")
	ctx := context.Background()
	reg := engineRegistry(t, g)
	call := func() actions.DockerInfo {
		res, err := reg.Invoke(ctx, readTok, "system.docker", []byte(`{}`), actions.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return res.Out.(actions.DockerInfo)
	}
	// No read has worked: the live version is shown, with its own flags (27.5.1 is old),
	// nothing acknowledged and no totals.
	g.setErr(errors.New("/info did not answer"))
	if o := call(); !o.Available || o.Engine != "27.5.1" || !o.Pre28 || o.Changed || o.Acknowledged != "" || o.MemTotalMB != 0 {
		t.Errorf("before any read: %+v", o)
	}
	g.setErr(nil)
	g.e.Observe(ctx)
	o := call()
	if !o.Available || o.Engine != "27.5.1" || !o.Pre28 || o.Changed || o.Acknowledged != "27.5.1" || o.MemTotalMB != 2048 || o.NCPU != 4 || o.Unrecognised {
		t.Errorf("%+v", o)
	}
	g.setVersion("weird")
	g.e.Observe(ctx)
	if o := call(); o.Pre28 || !o.Unrecognised || !o.Changed || o.Engine != "weird" {
		t.Errorf("an unrecognised version: %+v", o)
	}
	// Docker down: not available, the remembered engine and flags still show.
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(g.st, log)
	if err != nil {
		t.Fatal(err)
	}
	reg2 := actions.New(al, log)
	actions.RegisterBuiltins(reg2, actions.Deps{Version: "test", Docker: fakeInfo{g: g, err: errors.New("no socket")}, Engine: g.e})
	res, err := reg2.Invoke(ctx, readTok, "system.docker", []byte(`{}`), actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if d := res.Out.(actions.DockerInfo); d.Available || d.Error == "" || d.Engine != "weird" || d.NCPU != 4 {
		t.Errorf("%+v", d)
	}
}

// The engine was upgraded from 27.5.1 to 29.10.0 and the read at the reconnect failed
// (/info did not answer): the screen must not show 27.5.1's warning next to the new
// version, an ack must name what is shown, and the next call reads again on demand.
func TestStaleFactsNeverDescribeAReplacedEngine(t *testing.T) {
	g := newEngineRig(t, "27.5.1")
	ctx := context.Background()
	reg := engineRegistry(t, g)
	g.e.Observe(ctx) // 27.5.1, acknowledged
	g.setVersion("29.10.0")
	g.setErr(errors.New("/info did not answer"))
	g.e.Observe(ctx) // fails: the facts kept are 27.5.1's, and they are marked stale
	readsAfterFailure := g.reads
	res, err := reg.Invoke(ctx, readTok, "system.docker", []byte(`{}`), actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	o := res.Out.(actions.DockerInfo)
	if o.Engine != "29.10.0" || o.Pre28 || !o.Changed || o.Acknowledged != "27.5.1" {
		t.Fatalf("flags of the old engine next to the new one: %+v", o)
	}
	if g.reads <= readsAfterFailure {
		t.Error("the stale facts were not read again on demand")
	}
	// An ack of what was shown works, one of the old version is a conflict.
	if _, err := reg.Invoke(ctx, adminTok, "system.docker_ack", []byte(`{"version":"27.5.1"}`), actions.Options{}); !errors.Is(err, actions.ErrConflict) {
		t.Errorf("ack of the replaced engine: %v", err)
	}
	if _, err := reg.Invoke(ctx, adminTok, "system.docker_ack", []byte(`{"version":"29.10.0"}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
	if v, _ := g.meta(); v != "29.10.0" {
		t.Errorf("meta %q", v)
	}
	// /info answers again: the next call reads once, clears the stale flag and reads no more.
	g.setErr(nil)
	if f, err := g.e.Facts(ctx); err != nil || f.Version != "29.10.0" {
		t.Fatalf("%+v %v", f, err)
	}
	reads := g.reads
	for i := 0; i < 3; i++ {
		if _, err := g.e.Facts(ctx); err != nil {
			t.Fatal(err)
		}
		g.e.Status(ctx, "29.10.0")
	}
	if g.reads != reads {
		t.Errorf("%d more reads after the facts were current again", g.reads-reads)
	}
	// While stale and still failing, Facts keeps answering with the last totals.
	g.setErr(errors.New("down again"))
	g.e.Observe(ctx)
	if f, err := g.e.Facts(ctx); err != nil || f.MemTotal != 2<<30 {
		t.Errorf("the last totals were lost: %+v %v", f, err)
	}
}

// A read of the engine facts that hangs (Docker answers the events stream and nothing
// else) delays neither the start gate nor the first route apply: the read comes after
// the first resync.
func TestBlockedFactsReadNeverDelaysTheStartGate(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	var once sync.Once
	g := newRecRig(t, func(r *recRig, c *ReconcilerConfig) {
		c.Engine = NewEngine(EngineConfig{DB: r.st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Read: func(ctx context.Context) (dockerapi.HostFacts, error) {
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
			return dockerapi.HostFacts{Version: "29.9.3", MemTotal: 1 << 30, NCPU: 2}, nil
		}})
	})
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	_, id := g.activeDeploy(g.svc, 1, "10.250.0.2", true)
	g.run()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the facts were never read")
	}
	// The reader is blocked: the gate is open and the state is loaded all the same.
	// Well inside the 12 s bound of the read itself: the gate does not wait for it.
	deadline := time.Now().Add(3 * time.Second)
	for g.gates.Load() != 1 || !g.rec.synced.Load() {
		if time.Now().After(deadline) {
			t.Fatal("the start gate waited for the facts read")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if c, ok := g.routes.State().Get(id); !ok || c.State != StateRunning {
		t.Errorf("the state map: %+v %v", c, ok)
	}
	select {
	case <-g.rec.Synced():
	default:
		t.Error("the first resync had not finished")
	}
	once.Do(func() { close(release) })
	g.waitUp()
}
