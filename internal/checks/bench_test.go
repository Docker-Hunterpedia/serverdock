package checks

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

func procStatusText(rssKiB, anonKiB, fileKiB, hwmKiB, threads int) string {
	return fmt.Sprintf("Name:\tserverdock\nVmHWM:\t%8d kB\nVmRSS:\t%8d kB\nRssAnon:\t%8d kB\nRssFile:\t%8d kB\nRssShmem:\t       0 kB\nThreads:\t%d\n",
		hwmKiB, rssKiB, anonKiB, fileKiB, threads)
}

// procStatText is a /proc/<pid>/stat line whose command name has spaces and a bracket.
func procStatText(pid int, utime, stime, start uint64) string {
	return fmt.Sprintf("%d (server dock) S 1 %d %d 0 -1 4194560 100 0 0 0 %d %d 0 0 20 0 8 0 %d 1000000 2000 18446744073709551615 1 1 0 0 0 0 0 0 0 0 0 0 17 0 0 0 0 0 0\n",
		pid, pid, pid, utime, stime, start)
}

// benchRig is a service with one process whose numbers change every second.
type benchRig struct {
	env   Env
	clk   *fakeClock
	m     *memFS
	rn    *seqRunner
	idx   int
	sleep []time.Duration
}

var benchRSS = []int{5000, 1000, 9000, 3000, 7000, 2000, 8000, 4000, 6000} // KiB, median 5000

// per-second tick increments (utime+stime): 8 intervals between 9 samples
var benchTicks = []uint64{1, 1, 1, 2, 2, 3, 3, 10}

func newBenchRig(t *testing.T, show string) *benchRig {
	t.Helper()
	b := &benchRig{clk: newClock()}
	env, rn, m := statusEnv(show)
	b.env, b.rn, b.m = env, rn, m
	env.Now = b.clk.Now
	b.write()
	m.file("/proc/sys/kernel/osrelease", "6.8.0-45-generic\n", 0o444, 0, 0)
	m.file("/proc/meminfo", meminfo(1024, 500, 0), 0o444, 0, 0)
	env.Docker = &fakeDocker{facts: DockerFacts{Version: "28.1.0"}}
	env.Sleep = func(ctx context.Context, d time.Duration) error {
		b.sleep = append(b.sleep, d)
		if err := b.clk.Sleep(ctx, d); err != nil {
			return err
		}
		if d == time.Second && b.idx < len(benchRSS)-1 {
			b.idx++
			b.write()
		}
		return nil
	}
	b.env = env
	return b
}

func (b *benchRig) write() {
	var cum uint64
	for i := 0; i < b.idx; i++ {
		cum += benchTicks[i]
	}
	b.m.file("/proc/42/status", procStatusText(benchRSS[b.idx], benchRSS[b.idx]/4, benchRSS[b.idx]*3/4, 9500, 8), 0o444, 0, 0)
	b.m.file("/proc/42/stat", procStatText(42, cum, 0, 777), 0o444, 0, 0)
}

var benchParams = BenchParams{Warmup: 2 * time.Second, Window: 9 * time.Second, Interval: time.Second}

func running42() string { return svcShow("active", "running", "success", "MainPID", "42") }

func TestBenchMedians(t *testing.T) {
	b := newBenchRig(t, running42())
	three := 3
	b.env.Status = func(dir string, since time.Time) (StatusDB, error) {
		return StatusDB{Schema: "v6", Services: three, Domains: 2}, nil
	}
	var progress strings.Builder
	res := Bench(context.Background(), b.env, benchParams, &progress)
	if !res.Complete {
		t.Fatalf("not complete: %s", res.Why)
	}
	if res.Samples != 9 || res.RSSKiB != 5000 || res.RSSAnonKiB != 1250 || res.RSSFileKiB != 3750 || res.Threads != 8 || res.HWMKiB != 9500 {
		t.Errorf("%+v", res)
	}
	// Per-second CPU values are 1 1 1 2 2 3 3 10 percent of a core: median 2, mean 23/8.
	if math.Abs(res.CPUMedianPct-2) > 1e-9 || math.Abs(res.CPUMeanPct-2.875) > 1e-9 {
		t.Errorf("cpu median %v mean %v", res.CPUMedianPct, res.CPUMeanPct)
	}
	if math.Abs(res.WindowSeconds-8) > 1e-9 {
		t.Errorf("window %v s", res.WindowSeconds)
	}
	if res.Version != "9.9.9" || res.Kernel != "6.8.0-45-generic" || res.Docker != "28.1.0" || res.MemTotalKiB != 1024*1024 {
		t.Errorf("%+v", res)
	}
	if res.Services == nil || *res.Services != 3 || res.Domains == nil || *res.Domains != 2 {
		t.Errorf("services/domains %v %v", res.Services, res.Domains)
	}
	// 2 s warm-up, then 8 one-second sleeps between 9 samples.
	if len(b.sleep) != 9 || b.sleep[0] != 2*time.Second {
		t.Errorf("sleeps %v", b.sleep)
	}
	var sb strings.Builder
	res.WriteText(&sb)
	for _, want := range []string{"resident 4.9 MiB", "median 2.00 %", "Docker 28.1.0", "3 services, 2 domains"} {
		if !strings.Contains(sb.String(), want) {
			t.Errorf("missing %q:\n%s", want, sb.String())
		}
	}
	if !strings.Contains(progress.String(), "Warming up") {
		t.Errorf("progress: %q", progress.String())
	}
	// An even number of samples takes the middle two.
	if got := medianInt([]int64{1, 2, 3, 10}); got != 2 {
		t.Errorf("median of four = %d", got)
	}
	if got := medianFloat([]float64{1, 2, 3, 10}); got != 2.5 {
		t.Errorf("median of four = %v", got)
	}
}

func TestBenchNotIdleWhenAJobRuns(t *testing.T) {
	run := func(t *testing.T, st func(dir string, since time.Time) (StatusDB, error)) *BenchResult {
		t.Helper()
		b := newBenchRig(t, running42())
		b.env.Status = st
		res := Bench(context.Background(), b.env, benchParams, &strings.Builder{})
		if !res.Complete {
			t.Fatalf("%s", res.Why)
		}
		return res
	}
	t.Run("a job running when the window begins", func(t *testing.T) {
		res := run(t, func(string, time.Time) (StatusDB, error) { return StatusDB{Schema: "v6", Running: 1}, nil })
		if res.Idle != "no" || !strings.Contains(res.IdleWhy, "running or queued") {
			t.Fatalf("%q %q", res.Idle, res.IdleWhy)
		}
		var sb strings.Builder
		res.WriteText(&sb)
		if !strings.Contains(sb.String(), "NOT IDLE") {
			t.Errorf("%s", sb.String())
		}
	})
	t.Run("a job queued, run and finished inside the window", func(t *testing.T) {
		var sinces []time.Time
		res := run(t, func(_ string, since time.Time) (StatusDB, error) {
			sinces = append(sinces, since)
			if since.IsZero() {
				return StatusDB{Schema: "v6"}, nil
			}
			return StatusDB{Schema: "v6", JobsSince: 2}, nil
		})
		if res.Idle != "no" || !strings.Contains(res.IdleWhy, "during the window") {
			t.Fatalf("%q %q", res.Idle, res.IdleWhy)
		}
		last := sinces[len(sinces)-1]
		if last.IsZero() || last.Before(newClock().t.Add(2*time.Second)) {
			t.Errorf("the window starts after the warm-up, got %v", last)
		}
	})
	t.Run("no job at all is idle", func(t *testing.T) {
		res := run(t, func(string, time.Time) (StatusDB, error) { return StatusDB{Schema: "v6"}, nil })
		if res.Idle != "yes" {
			t.Fatalf("%q %q", res.Idle, res.IdleWhy)
		}
		var sb strings.Builder
		res.WriteText(&sb)
		if !strings.Contains(sb.String(), "no job ran during the window; HTTP traffic was not measured") || strings.Contains(sb.String(), "Idle:      yes") {
			t.Errorf("%s", sb.String())
		}
	})
	t.Run("a job table that cannot be read is not claimed idle", func(t *testing.T) {
		res := run(t, func(string, time.Time) (StatusDB, error) { return StatusDB{}, fmt.Errorf("locked") })
		if res.Idle != "unknown" {
			t.Fatalf("%q", res.Idle)
		}
	})
}

func TestBenchRefusesWithoutMainPID(t *testing.T) {
	for _, tc := range []struct{ name, show string }{
		{"active but no main process", svcShow("active", "running", "success", "MainPID", "0")},
		{"stopped", svcShow("inactive", "dead", "success")},
		{"failed", svcShow("failed", "failed", "exit-code", "ExecMainStatus", "78")},
		{"starting", svcShow("activating", "start", "success", "MainPID", "42")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBenchRig(t, tc.show)
			res := Bench(context.Background(), b.env, benchParams, &strings.Builder{})
			if res.Complete || !strings.Contains(res.Why, "nothing to measure") {
				t.Fatalf("%+v", res)
			}
			if len(b.sleep) != 0 {
				t.Errorf("it waited %v before refusing", b.sleep)
			}
			for _, p := range b.m.log {
				if strings.HasPrefix(p, "/proc/42") {
					t.Errorf("it read %s", p)
				}
			}
			var sb strings.Builder
			res.WriteText(&sb)
			if !strings.Contains(sb.String(), "No result") || strings.Contains(sb.String(), "Memory:") {
				t.Errorf("%s", sb.String())
			}
		})
	}
	t.Run("the process changed during the warm-up", func(t *testing.T) {
		b := newBenchRig(t, running42())
		b.rn.shows = []string{running42(), svcShow("active", "running", "success", "MainPID", "99")}
		res := Bench(context.Background(), b.env, benchParams, &strings.Builder{})
		if res.Complete || !strings.Contains(res.Why, "restarted") {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("the process was replaced inside the window", func(t *testing.T) {
		b := newBenchRig(t, running42())
		orig := b.env.Sleep
		b.env.Sleep = func(ctx context.Context, d time.Duration) error {
			err := orig(ctx, d)
			if b.idx == 3 {
				b.m.file("/proc/42/stat", procStatText(42, 0, 0, 999), 0o444, 0, 0)
			}
			return err
		}
		res := Bench(context.Background(), b.env, benchParams, &strings.Builder{})
		if res.Complete || !strings.Contains(res.Why, "replaced") {
			t.Fatalf("%+v", res)
		}
	})
}

func TestParseProcStat(t *testing.T) {
	ticks, start, ok := parseProcStat([]byte(procStatText(5, 12, 30, 4242)))
	if !ok || ticks != 42 || start != 4242 {
		t.Fatalf("%d %d %v", ticks, start, ok)
	}
	for _, bad := range []string{"", "1 (x", "1 (x) S 1 2", "1 (x) S 1 2 3 4 5 6 7 8 9 10 a b c d e f g h i j k"} {
		if _, _, ok := parseProcStat([]byte(bad)); ok {
			t.Errorf("%q was accepted", bad)
		}
	}
}
