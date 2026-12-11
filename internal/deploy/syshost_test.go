package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// shFS counts the two reads system.host may make; any other method panics through the
// embedded nil interface.
type shFS struct {
	checks.FS
	mu      sync.Mutex
	files   map[string]string // the other small files (os-release, uptime, loadavg, cpu list); missing = not found
	fileRd  map[string]int
	meminfo string
	memErr  error
	total   uint64
	free    uint64
	diskErr error
	reads   int
	stats   int
}

func (f *shFS) ReadFile(name string, _ int) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if name != "/proc/meminfo" {
		v, ok := f.files[name]
		if !ok {
			return nil, errors.New("open " + name + ": no such file")
		}
		f.fileRd[name]++
		return []byte(v), nil
	}
	f.reads++
	if f.memErr != nil {
		return nil, f.memErr
	}
	return []byte(f.meminfo), nil
}

func (f *shFS) DiskSize(name string) (uint64, uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stats++
	if f.diskErr != nil {
		return 0, 0, f.diskErr
	}
	return f.total, f.free, nil
}

const goodMeminfo = "MemTotal:        1016852 kB\nMemFree:          100000 kB\nMemAvailable:      600000 kB\n"

type shRig struct {
	reg   *actions.Registry
	fs    *shFS
	now   time.Time
	mu    sync.Mutex
	hosts int
	host  string
	// cpu is the fake collector figure; nil means no collector.
	cpuFn func() (float64, time.Duration, bool)
}

func (g *shRig) cpu() (float64, time.Duration, bool) {
	if g.cpuFn == nil {
		return 0, 0, false
	}
	return g.cpuFn()
}

func (g *shRig) clock() time.Time { g.mu.Lock(); defer g.mu.Unlock(); return g.now }
func (g *shRig) set(d time.Time)  { g.mu.Lock(); g.now = d; g.mu.Unlock() }

func newSHRig(t *testing.T, inContainer bool) *shRig {
	t.Helper()
	g := &shRig{fs: &shFS{meminfo: goodMeminfo, total: 40 << 30, free: 10 << 30, fileRd: map[string]int{}, files: map[string]string{
		"/etc/os-release":                "NAME=\"Ubuntu\"\nPRETTY_NAME=\"Ubuntu 24.04.1 LTS\"\n",
		"/proc/uptime":                   "276480.55 500000.10\n",
		"/proc/loadavg":                  "0.24 0.31 0.28 1/200 12345\n",
		"/sys/devices/system/cpu/online": "0-1\n",
	}}, now: time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC), host: "vps-01"}
	g.reg = actions.New(nopSink{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	RegisterSystemHost(g.reg, SystemHostDeps{FS: g.fs, Data: dataPath, InContainer: inContainer, Now: g.clock, HostCPU: func() (float64, time.Duration, bool) { return g.cpu() },
		Hostname: func() (string, error) { g.mu.Lock(); defer g.mu.Unlock(); g.hosts++; return g.host, nil }})
	return g
}

func (g *shRig) call(t *testing.T, a actions.Actor) (SystemHostOut, string) {
	t.Helper()
	res, err := g.reg.Invoke(context.Background(), a, "system.host", json.RawMessage(`{}`), actions.Options{})
	if err != nil {
		t.Fatalf("system.host: %v", err)
	}
	raw, _ := json.Marshal(res.Out)
	return res.Out.(SystemHostOut), string(raw)
}

func TestSystemHostReturnsTheFacts(t *testing.T) {
	g := newSHRig(t, false)
	info, ok := g.reg.Lookup("system.host")
	if !ok || info.Scope != actions.ScopeRead || info.Risk != actions.RiskRead {
		t.Fatalf("system.host: %+v", info)
	}
	out, raw := g.call(t, readTok)
	if out.Hostname != "vps-01" || *out.MemTotalBytes != 1016852<<10 || *out.MemAvailableBytes != 600000<<10 ||
		*out.DiskTotalBytes != 40<<30 || *out.DiskFreeBytes != 10<<30 {
		t.Fatalf("%s", raw)
	}
	// Every actor that may read gets the same answer: a read token, an MCP client, an admin session.
	for _, a := range []actions.Actor{actions.MCPActor("m"), actions.UserActor("1", actions.ScopeAdmin, time.Now().Add(time.Hour))} {
		if _, r := g.call(t, a); r != raw {
			t.Errorf("the answer depends on the actor:\n%s\n%s", raw, r)
		}
	}
}

func TestSystemHostLeavesOutWhatItCannotRead(t *testing.T) {
	secret := errors.New("statfs " + dataPath + ": permission denied")
	cases := map[string]func(*shRig){
		"no meminfo":        func(g *shRig) { g.fs.memErr = errors.New("open /proc/meminfo: no such file") },
		"no MemAvailable":   func(g *shRig) { g.fs.meminfo = "MemTotal: 1016852 kB\n" },
		"no MemTotal":       func(g *shRig) { g.fs.meminfo = "MemAvailable: 1016852 kB\n" },
		"statfs error":      func(g *shRig) { g.fs.diskErr = secret },
		"zero sized system": func(g *shRig) { g.fs.total = 0 },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			g := newSHRig(t, false)
			setup(g)
			out, raw := g.call(t, readTok)
			memOne := (out.MemTotalBytes == nil) != (out.MemAvailableBytes == nil)
			diskOne := (out.DiskTotalBytes == nil) != (out.DiskFreeBytes == nil)
			if memOne || diskOne {
				t.Errorf("both or neither: %s", raw)
			}
			switch name {
			case "statfs error", "zero sized system":
				if out.DiskTotalBytes != nil || out.MemTotalBytes == nil {
					t.Errorf("%s", raw)
				}
			default:
				if out.MemTotalBytes != nil || out.DiskTotalBytes == nil {
					t.Errorf("%s", raw)
				}
			}
			for _, bad := range []string{dataPath, "secret-data-root", "permission denied", "/proc", "no such file", "error"} {
				if strings.Contains(raw, bad) {
					t.Errorf("the answer contains %q: %s", bad, raw)
				}
			}
		})
	}
}

func TestSystemHostFullDiskIsNotUnknown(t *testing.T) {
	g := newSHRig(t, false)
	g.fs.free = 0
	out, raw := g.call(t, readTok)
	if out.DiskFreeBytes == nil || *out.DiskFreeBytes != 0 || !strings.Contains(raw, `"disk_free_bytes":0`) {
		t.Fatalf("a full disk must say 0 free, not nothing: %s", raw)
	}
}

func TestSystemHostCleansAndCapsTheName(t *testing.T) {
	g := newSHRig(t, false)
	g.host = "web\x00-‮01\n" + strings.Repeat("x", 200)
	out, _ := g.call(t, readTok)
	if strings.ContainsAny(out.Hostname, "\x00\n‮") || len(out.Hostname) > hostNameMax || !strings.HasPrefix(out.Hostname, "web-01") {
		t.Fatalf("hostname %q", out.Hostname)
	}
}

func TestSystemHostInContainerHasNoHostname(t *testing.T) {
	g := newSHRig(t, true)
	out, raw := g.call(t, readTok)
	if out.Hostname != "" || strings.Contains(raw, "hostname") || g.hosts != 0 {
		t.Fatalf("a container id was presented as the host: %s (hostname called %d times)", raw, g.hosts)
	}
	if out.MemTotalBytes == nil || out.DiskTotalBytes == nil {
		t.Errorf("memory and disk still show: %s", raw)
	}
}

func TestSystemHostCacheWindow(t *testing.T) {
	g := newSHRig(t, false)
	_, first := g.call(t, readTok)
	// The files change; inside the 5 s window nothing is read again.
	g.fs.meminfo = "MemTotal: 2000000 kB\nMemAvailable: 1000000 kB\n"
	g.fs.free = 1 << 30
	g.host = "other"
	g.set(g.now.Add(SystemHostTTL - time.Second))
	for i := 0; i < 5; i++ {
		if _, r := g.call(t, readTok); r != first {
			t.Fatalf("inside the window the answer changed:\n%s\n%s", first, r)
		}
	}
	if g.fs.reads != 1 || g.fs.stats != 1 || g.hosts != 1 {
		t.Fatalf("reads %d, statfs %d, hostname %d; want 1 each", g.fs.reads, g.fs.stats, g.hosts)
	}
	g.set(g.now.Add(2 * time.Second))
	if _, r := g.call(t, readTok); r == first || g.fs.reads != 2 || g.fs.stats != 2 || g.hosts != 2 {
		t.Fatalf("after 5 s it must read again: %s (reads %d)", r, g.fs.reads)
	}
}

func TestSystemHostClockGoingBackwardsReadsAgain(t *testing.T) {
	g := newSHRig(t, false)
	g.call(t, readTok)
	g.set(g.now.Add(-time.Hour))
	g.call(t, readTok)
	if g.fs.reads != 2 {
		t.Fatalf("a clock that went back must not serve the cache: %d reads", g.fs.reads)
	}
}

func TestSystemHostSingleFlightAndNoGoroutineLeft(t *testing.T) {
	g := newSHRig(t, false)
	before := runtime.NumGoroutine()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); g.call(t, readTok) }()
	}
	wg.Wait()
	if g.fs.reads != 1 || g.fs.stats != 1 {
		t.Errorf("16 concurrent callers made %d reads and %d statfs", g.fs.reads, g.fs.stats)
	}
	for i := 0; i < 100; i++ {
		g.set(g.now.Add(SystemHostTTL + time.Second)) // every call reads
		g.call(t, readTok)
	}
	time.Sleep(20 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutines: %d before, %d after 100 calls", before, after)
	}
}
