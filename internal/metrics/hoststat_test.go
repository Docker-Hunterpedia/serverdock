package metrics

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestParseProcStatCPU(t *testing.T) {
	cases := []struct {
		name, in    string
		busy, total uint64
		ok          bool
	}{
		// busy = user+nice+system+irq+softirq+steal; idle = idle+iowait; guest is inside user.
		{"4 columns", "cpu  100 0 50 850\n", 150, 1000, true},
		{"7 columns", "cpu  100 10 50 800 40 5 5\n", 170, 1010, true},
		{"8 columns", "cpu  100 10 50 800 40 5 5 20\n", 190, 1030, true},
		{"10 columns", "cpu  4705 150 1120 16250 520 30 45 20 10 5\nintr 1\n", 6070, 6070 + 16770, true},
		{"only first line", "cpu  1 1 1 1\ncpu0 9 9 9 abc\n", 3, 4, true},
		{"no trailing newline", "cpu 1 0 1 8", 2, 10, true},
		{"missing first line", "cpu0 1 1 1 1\n", 0, 0, false},
		{"empty", "", 0, 0, false},
		{"too few", "cpu 1 2 3\n", 0, 0, false},
		{"junk", "cpu a b c d e\n", 0, 0, false},
		{"negative", "cpu -1 0 0 5\n", 0, 0, false},
		{"huge", "cpu 18446744073709551615 0 0 5\n", 0, 0, false},
	}
	for _, c := range cases {
		busy, total, ok := ParseProcStatCPU([]byte(c.in))
		if ok != c.ok || busy != c.busy || total != c.total {
			t.Errorf("%s: %d %d %v", c.name, busy, total, ok)
		}
	}
	for _, f := range []string{"stat-10col.txt", "stat-4col.txt"} {
		b, err := os.ReadFile(filepath.Join("testdata", f))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, ok := ParseProcStatCPU(b); !ok {
			t.Errorf("fixture %s", f)
		}
	}
}

type hostRig struct {
	c    *Collector
	file string
	now  time.Time
}

func newHostRig(t *testing.T) *hostRig {
	t.Helper()
	g := &hostRig{file: filepath.Join(t.TempDir(), "stat"), now: time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)}
	g.stat("cpu 1000 0 0 9000\n")
	g.c = New(Config{ProcStat: g.file, Now: func() time.Time { return g.now }})
	return g
}

func (g *hostRig) stat(s string) { _ = os.WriteFile(g.file, []byte(s), 0o600) }

func TestHostCPUFromTwoReadings(t *testing.T) {
	g := newHostRig(t)
	if _, _, ok := g.c.HostCPU(); ok {
		t.Fatal("no reading yet")
	}
	g.c.readHost(g.now) // the start reading in Run
	if _, _, ok := g.c.HostCPU(); ok {
		t.Fatal("one reading is not enough")
	}
	g.stat("cpu 1300 0 0 9700\n") // +300 busy of +1000 total
	g.now = g.now.Add(Interval)
	g.c.Tick(context.Background())
	pct, win, ok := g.c.HostCPU()
	if !ok || pct != 30 || win != Interval {
		t.Fatalf("%v %v %v", pct, win, ok)
	}
	g.stat("cpu 1301 0 0 9703\n") // 1 of 4 = 25 %; one decimal
	g.now = g.now.Add(Interval)
	g.c.Tick(context.Background())
	if pct, _, ok := g.c.HostCPU(); !ok || pct != 25 {
		t.Fatalf("%v %v", pct, ok)
	}
	g.stat("cpu 1303 0 0 9707\n") // +2 busy of +6 total: 33.3
	g.now = g.now.Add(Interval)
	g.c.Tick(context.Background())
	if pct, _, ok := g.c.HostCPU(); !ok || pct != 33.3 {
		t.Fatalf("one decimal: %v %v", pct, ok)
	}
}

func TestHostCPUUnknownCases(t *testing.T) {
	ctx := context.Background()
	t.Run("counters go backwards", func(t *testing.T) {
		g := newHostRig(t)
		g.c.readHost(g.now)
		g.stat("cpu 500 0 0 9000\n")
		g.now = g.now.Add(Interval)
		g.c.Tick(ctx)
		if _, _, ok := g.c.HostCPU(); ok {
			t.Fatal("busy went backwards")
		}
	})
	t.Run("total did not grow", func(t *testing.T) {
		g := newHostRig(t)
		g.c.readHost(g.now)
		g.now = g.now.Add(Interval)
		g.c.Tick(ctx)
		if _, _, ok := g.c.HostCPU(); ok {
			t.Fatal("delta of 0")
		}
	})
	t.Run("stale", func(t *testing.T) {
		g := newHostRig(t)
		g.c.readHost(g.now)
		g.stat("cpu 1100 0 0 9100\n")
		g.now = g.now.Add(Interval)
		g.c.Tick(ctx)
		g.now = g.now.Add(45 * time.Second)
		if _, _, ok := g.c.HostCPU(); !ok {
			t.Fatal("45 s old is still fine")
		}
		g.now = g.now.Add(time.Second)
		if _, _, ok := g.c.HostCPU(); ok {
			t.Fatal("older than 45 s must be unknown")
		}
	})
	t.Run("unreadable file keeps the old readings", func(t *testing.T) {
		g := newHostRig(t)
		g.c.readHost(g.now)
		g.stat("junk\n")
		g.now = g.now.Add(Interval)
		g.c.Tick(ctx)
		if _, _, ok := g.c.HostCPU(); ok {
			t.Fatal("one reading only")
		}
		g.c.cfg.ProcStat = filepath.Join(t.TempDir(), "missing")
		g.c.Tick(ctx) // must not panic
	})
}

func TestHostReadAddsNoGoroutine(t *testing.T) {
	g := newHostRig(t)
	before := runtime.NumGoroutine()
	for i := 0; i < 50; i++ {
		g.now = g.now.Add(Interval)
		g.c.Tick(context.Background())
		g.c.HostCPU()
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutines %d -> %d", before, after)
	}
}

func TestParseProcStatCPUFixtures(t *testing.T) {
	b, _ := os.ReadFile(filepath.Join("testdata", "stat-10col.txt"))
	if busy, total, ok := ParseProcStatCPU(b); !ok || busy != 4705+150+1120+30+45+20 || total != busy+16250+520 {
		t.Fatalf("%d %d %v", busy, total, ok)
	}
}
