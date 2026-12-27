package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

const dataPath = "/srv/secret-data-root/serverdock"

type nopSink struct{}

func (nopSink) Append(context.Context, audit.Entry) (int64, error) { return 1, nil }
func (nopSink) Denied(context.Context, audit.Entry) (bool, error)  { return false, nil }

// scFS is a fake file system that counts the two reads system.checks may make and fails
// every other one (it has no other method to count: anything else would panic through
// the embedded nil interface).
type scFS struct {
	checks.FS // nil: any call outside the two below panics, which fails the test
	mu        sync.Mutex
	free      uint64
	statErr   error
	clock     error // the Lstat error: nil means the file exists
	statfs    int
	lstat     int
	paths     []string
}

func (f *scFS) FreeSpace(name string) (uint64, uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statfs++
	f.paths = append(f.paths, name)
	if f.statErr != nil {
		return 0, 0, f.statErr
	}
	return f.free, 1, nil
}

func (f *scFS) Lstat(name string) (checks.FileInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lstat++
	f.paths = append(f.paths, name)
	return checks.FileInfo{}, f.clock
}

type scRig struct {
	reg *actions.Registry
	fs  *scFS
	now time.Time
	mu  sync.Mutex
}

func (g *scRig) clock() time.Time { g.mu.Lock(); defer g.mu.Unlock(); return g.now }
func (g *scRig) advance(d time.Duration) {
	g.mu.Lock()
	g.now = g.now.Add(d)
	g.mu.Unlock()
}

func newSCRig(t *testing.T, supervised bool, free uint64) *scRig {
	t.Helper()
	g := &scRig{fs: &scFS{free: free}, now: time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	g.reg = actions.New(nopSink{}, log)
	RegisterSystemChecks(g.reg, SystemChecksDeps{FS: g.fs, Data: dataPath, Supervised: supervised, Now: g.clock})
	return g
}

func (g *scRig) call(t *testing.T, a actions.Actor) (SystemChecksOut, []byte) {
	t.Helper()
	res, err := g.reg.Invoke(context.Background(), a, "system.checks", json.RawMessage(`{}`), actions.Options{})
	if err != nil {
		t.Fatalf("system.checks: %v", err)
	}
	out := res.Out.(SystemChecksOut)
	raw, _ := json.Marshal(out)
	return out, raw
}

func byID(t *testing.T, o SystemChecksOut, id string) SystemCheckOut {
	t.Helper()
	for _, c := range o.Checks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no check %q in %+v", id, o)
	return SystemCheckOut{}
}

// SystemChecksDeps has no runner, Docker or agent field, so none can be called; the fake
// FS embeds a nil interface, so any file-system call other than the one statfs and the
// one Lstat panics and fails the test.

func TestSystemChecksIsReadScopeAndLazy(t *testing.T) {
	g := newSCRig(t, true, 10<<30)
	info, ok := g.reg.Lookup("system.checks")
	if !ok || info.Scope != actions.ScopeRead || info.Risk != actions.RiskRead {
		t.Fatalf("system.checks: %+v ok=%v", info, ok)
	}
	var raws [][]byte
	for _, a := range []actions.Actor{
		actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)),
		actions.TokenActor("1", actions.RoleAdmin, actions.ScopeRead),
		actions.TokenActor("2", actions.RoleAdmin, actions.ScopeAdmin),
		actions.MCPActor("m", actions.RoleAdmin),
	} {
		_, raw := g.call(t, a)
		raws = append(raws, raw)
	}
	for i := 1; i < len(raws); i++ {
		if string(raws[i]) != string(raws[0]) {
			t.Errorf("the answer depends on the actor:\n%s\n%s", raws[0], raws[i])
		}
	}
	if g.fs.statfs != 1 || g.fs.lstat != 1 {
		t.Fatalf("one cache window: %d statfs and %d lstat, want 1 and 1", g.fs.statfs, g.fs.lstat)
	}
	if len(g.fs.paths) != 2 || g.fs.paths[0] != dataPath && g.fs.paths[1] != dataPath {
		t.Errorf("paths read: %v", g.fs.paths)
	}
	// Still inside the window just before 30 s; asked again right after.
	g.advance(SystemChecksTTL - time.Second)
	g.call(t, actions.TokenActor("1", actions.RoleAdmin, actions.ScopeRead))
	if g.fs.statfs != 1 || g.fs.lstat != 1 {
		t.Errorf("inside the window: %d statfs, %d lstat", g.fs.statfs, g.fs.lstat)
	}
	g.advance(2 * time.Second)
	g.call(t, actions.TokenActor("1", actions.RoleAdmin, actions.ScopeRead))
	if g.fs.statfs != 2 || g.fs.lstat != 2 {
		t.Errorf("after the window: %d statfs, %d lstat, want 2 and 2", g.fs.statfs, g.fs.lstat)
	}
}

func TestSystemChecksSingleFlight(t *testing.T) {
	g := newSCRig(t, true, 10<<30)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			g.call(t, actions.TokenActor("1", actions.RoleAdmin, actions.ScopeRead))
		}()
	}
	wg.Wait()
	if g.fs.statfs != 1 || g.fs.lstat != 1 {
		t.Errorf("16 concurrent callers made %d statfs and %d lstat", g.fs.statfs, g.fs.lstat)
	}
}

func TestNotSupervisedDetection(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, c := range []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"none", nil, false},
		{"empty values", map[string]string{"NOTIFY_SOCKET": "", "INVOCATION_ID": ""}, false},
		{"notify socket", map[string]string{"NOTIFY_SOCKET": "/run/systemd/notify"}, true},
		{"invocation id", map[string]string{"INVOCATION_ID": "0123456789abcdef"}, true},
		{"unrelated", map[string]string{"HOME": "/root"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			sup := checks.Supervised(env(c.env))
			if sup != c.want {
				t.Fatalf("Supervised = %v, want %v", sup, c.want)
			}
			g := newSCRig(t, sup, 10<<30)
			out, raw := g.call(t, actions.TokenActor("1", actions.RoleAdmin, actions.ScopeRead))
			got := byID(t, out, checks.IDSupervised)
			if c.want && got.State != "ok" || !c.want && got.State != "warning" {
				t.Errorf("state %q for supervised=%v", got.State, c.want)
			}
			// The values and the variable names never reach the client.
			for _, bad := range []string{"NOTIFY_SOCKET", "INVOCATION_ID", "0123456789abcdef", "/run/systemd/notify"} {
				if strings.Contains(string(raw), bad) {
					t.Errorf("the answer contains %q: %s", bad, raw)
				}
			}
			if !c.want && !strings.Contains(got.Detail, "sudo serverdock status") {
				t.Errorf("detail: %q", got.Detail)
			}
		})
	}
}

func TestLowDiskUsesSharedThresholds(t *testing.T) {
	const gib = uint64(1 << 30)
	for _, c := range []struct {
		free  uint64
		state string
		core  checks.State
	}{
		{0, "problem", checks.Refuse},
		{gib - 1, "problem", checks.Refuse},
		{gib, "warning", checks.Warn},
		{3*gib - 1, "warning", checks.Warn},
		{3 * gib, "ok", checks.Ok},
		{50 * gib, "ok", checks.Ok},
	} {
		if checks.DataDiskState(c.free) != c.core {
			t.Fatalf("DataDiskState(%d) = %v", c.free, checks.DataDiskState(c.free))
		}
		g := newSCRig(t, true, c.free)
		out, _ := g.call(t, actions.TokenActor("1", actions.RoleAdmin, actions.ScopeRead))
		got := byID(t, out, checks.IDDiskData)
		if got.State != c.state {
			t.Errorf("free %d: state %q, want %q", c.free, got.State, c.state)
		}
		if got.Title != "Free disk space for ServerDock's data" {
			t.Errorf("title %q", got.Title)
		}
		if c.state == "problem" && !strings.Contains(got.Detail, "ServerDock reports a problem below 1.0 GiB.") {
			t.Errorf("detail %q", got.Detail)
		}
		if c.state == "warning" && !strings.Contains(got.Detail, "ServerDock warns below 3.0 GiB.") {
			t.Errorf("detail %q", got.Detail)
		}
		if c.state == "ok" && strings.Contains(got.Detail, "Free some") {
			t.Errorf("an ok result carries a fix: %q", got.Detail)
		}
		if g.fs.statfs != 1 || len(g.fs.paths) == 0 || g.fs.paths[0] != dataPath {
			t.Errorf("the statfs must be on DATA itself: %v", g.fs.paths)
		}
	}
	// The detail with the fix, as the page shows it.
	g := newSCRig(t, true, 700<<20)
	out, _ := g.call(t, actions.TokenActor("1", actions.RoleAdmin, actions.ScopeRead))
	got := byID(t, out, checks.IDDiskData)
	if got.Detail != "0.7 GiB free. ServerDock reports a problem below 1.0 GiB. "+checks.DiskAdvice || got.Command != "docker image prune" {
		t.Errorf("detail %q, command %q", got.Detail, got.Command)
	}
	// The command line (doctor, status, the install preflight) still names the command in its fix.
	if fix := checks.DataDiskResult(700 << 20).Fix; !strings.Contains(fix, "docker image prune") {
		t.Errorf("CLI fix %q", fix)
	}
}

func TestNoDockerRootOnOverview(t *testing.T) {
	notAbsPath := func(s string) bool {
		for _, f := range strings.Fields(s) {
			if strings.HasPrefix(f, "/") {
				return false
			}
		}
		return true
	}
	secretErr := errors.New("statfs " + dataPath + ": permission denied")
	cases := map[string]func(*scRig){
		"ok":      func(g *scRig) {},
		"warning": func(g *scRig) { g.fs.free = 2 << 30 },
		"problem": func(g *scRig) { g.fs.free = 1 << 29 },
		"error":   func(g *scRig) { g.fs.statErr = secretErr },
		"unknown": func(g *scRig) {
			g.fs.clock = errors.New("lstat /run/systemd/timesync/synchronized: no such file or directory")
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			g := newSCRig(t, name == "ok", 10<<30)
			setup(g)
			out, raw := g.call(t, actions.TokenActor("1", actions.RoleAdmin, actions.ScopeRead))
			s := string(raw)
			for _, bad := range []string{dataPath, "secret-data-root", "data root", "Data root", "permission denied", "no such file", "/run/", "/var/", "/srv"} {
				if strings.Contains(s, bad) {
					t.Errorf("%s: the answer contains %q: %s", name, bad, s)
				}
			}
			for _, c := range out.Checks {
				for _, f := range []string{c.Title, c.Detail} {
					if !notAbsPath(f) {
						t.Errorf("%s: a path in %q", name, f)
					}
				}
				if c.Docs != ServerChecksDocsURL || !strings.HasPrefix(c.Docs, "https://") {
					t.Errorf("%s: docs %q", name, c.Docs)
				}
			}
		})
	}
}

func TestSystemChecksClockHasTwoStates(t *testing.T) {
	g := newSCRig(t, true, 10<<30)
	out, _ := g.call(t, actions.TokenActor("1", actions.RoleAdmin, actions.ScopeRead))
	if c := byID(t, out, checks.IDClock); c.State != "ok" {
		t.Errorf("clock with the file: %+v", c)
	}
	g = newSCRig(t, true, 10<<30)
	g.fs.clock = errors.New("gone")
	out, _ = g.call(t, actions.TokenActor("1", actions.RoleAdmin, actions.ScopeRead))
	c := byID(t, out, checks.IDClock)
	want := "systemd-timesyncd does not report a synchronised clock. Either the clock is not synchronised, or another time service is used, which ServerDock does not read. A wrong clock breaks HTTPS certificates and sign-in codes. Check with: timedatectl"
	if c.State != "unknown" || c.Detail != want {
		t.Errorf("clock without the file: %+v", c)
	}
	// An unreadable disk is unknown with a fixed sentence.
	g = newSCRig(t, true, 0)
	g.fs.statErr = errors.New("boom")
	out, _ = g.call(t, actions.TokenActor("1", actions.RoleAdmin, actions.ScopeRead))
	if d := byID(t, out, checks.IDDiskData); d.State != "unknown" || d.Detail != "Could not read the free space." {
		t.Errorf("disk: %+v", d)
	}
}
