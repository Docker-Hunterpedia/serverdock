package metrics

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func cid(n int) string { return fmt.Sprintf("%064x", n) }

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fixture lays out one container per cgroup layout.
func fixture(t *testing.T) (root string, dirs map[string]string) {
	root = t.TempDir()
	dirs = map[string]string{
		"v2-systemd":  filepath.Join(root, "system.slice", "docker-"+cid(1)+".scope"),
		"v2-cgroupfs": filepath.Join(root, "docker", cid(2)),
		"v1":          filepath.Join(root, "memory", "docker", cid(3)),
	}
	for _, k := range []string{"v2-systemd", "v2-cgroupfs"} {
		write(t, dirs[k], "cpu.stat", "usage_usec 1000000\nuser_usec 600000\nsystem_usec 400000\n")
		write(t, dirs[k], "memory.current", "109715200\n") // 100 MiB + the inactive page cache
		write(t, dirs[k], "memory.stat", "anon 50000000\nfile 54857600\ninactive_file 4857600\n")
	}
	write(t, dirs["v1"], "memory.usage_in_bytes", "219430400\n") // 200 MiB + the inactive page cache
	write(t, dirs["v1"], "memory.stat", "cache 10\ntotal_inactive_file 9715200\n")
	write(t, filepath.Join(root, "cpuacct", "docker", cid(3)), "cpuacct.usage", "2000000000\n")
	return root, dirs
}

func TestCgroupLayoutsAndMath(t *testing.T) {
	root, dirs := fixture(t)
	clk := &clock{t: time.Unix(1_800_000_000, 0)}
	targets := []Target{{ID: cid(1), Service: 1}, {ID: cid(2), Service: 2}, {ID: cid(3), Service: 3}, {ID: cid(4), Service: 4}, {ID: "../../etc", Service: 5}}
	c := New(Config{Root: root, Targets: func() []Target { return targets }, Now: clk.now})
	c.Tick(context.Background())
	// The first tick has no CPU delta yet: CPU unknown, memory known.
	for svc := int64(1); svc <= 3; svc++ {
		pts, _ := c.Fine(svc, time.Unix(0, 0))
		if len(pts) != 1 || !math.IsNaN(float64(pts[0].CPU)) || pts[0].Mem <= 0 {
			t.Fatalf("service %d first tick: %+v", svc, pts)
		}
	}
	// 15 s later: +1.5 s of CPU on v2 (10 %), +3 s on v1 (20 %).
	clk.t = clk.t.Add(15 * time.Second)
	for _, k := range []string{"v2-systemd", "v2-cgroupfs"} {
		write(t, dirs[k], "cpu.stat", "usage_usec 2500000\n")
	}
	write(t, filepath.Join(root, "cpuacct", "docker", cid(3)), "cpuacct.usage", "5000000000\n")
	c.Tick(context.Background())
	want := map[int64]struct {
		cpu float32
		mem int64
	}{1: {10, 100 << 20}, 2: {10, 100 << 20}, 3: {20, 200 << 20}}
	for svc, w := range want {
		pts, _ := c.Fine(svc, time.Unix(0, 0))
		last := pts[len(pts)-1]
		if math.Abs(float64(last.CPU-w.cpu)) > 0.01 || last.Mem != w.mem {
			t.Errorf("service %d: cpu %.2f mem %d, want %.0f %d", svc, last.CPU, last.Mem, w.cpu, w.mem)
		}
	}
	// No cgroup found (4) and a malformed id (5): nothing collected, nothing read outside the root.
	for _, svc := range []int64{4, 5} {
		pts, _ := c.Fine(svc, time.Unix(0, 0))
		for _, p := range pts {
			if !math.IsNaN(float64(p.CPU)) || p.Mem != -1 {
				t.Errorf("service %d has figures it could not have read: %+v", svc, p)
			}
		}
	}
}

func TestRollupWritesAveragesAndPrunes(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0o700)
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.W.Exec(`INSERT INTO projects (id, name, created_at) VALUES (1, 'p', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.W.Exec(`INSERT INTO services (id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 'x', 'nginx:1', 'running', 60, 3, 'blue_green', 10, 10, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	root, dirs := fixture(t)
	clk := &clock{t: time.Unix(1_800_000_000, 0)}
	// An old row that the rollup must prune.
	if _, err := st.W.Exec(`INSERT INTO metrics_10m (service_id, ts, cpu_pct, mem_bytes, samples) VALUES (1, ?, 1, 1, 1)`, clk.t.Add(-31*24*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	rolled := 0
	c := New(Config{Root: root, Targets: func() []Target { return []Target{{ID: cid(1), Service: 1}} }, DB: st.R, Exec: st.WriteTx, Now: clk.now,
		OnRollup: func(context.Context, []Average) { rolled++ }})
	usec := int64(1_000_000)
	for i := 0; i < RollupEvery; i++ {
		usec += 1_500_000 // 10 % of a core every 15 s
		write(t, dirs["v2-systemd"], "cpu.stat", fmt.Sprintf("usage_usec %d\n", usec))
		c.Tick(context.Background())
		clk.t = clk.t.Add(Interval)
	}
	if rolled != 1 {
		t.Fatalf("%d rollups after %d ticks", rolled, RollupEvery)
	}
	pts, err := c.Coarse(context.Background(), 1, clk.t.Add(-time.Hour))
	if err != nil || len(pts) != 1 {
		t.Fatalf("coarse %v %v", pts, err)
	}
	if math.Abs(float64(pts[0].CPU)-10) > 0.01 || pts[0].Mem != 100<<20 {
		t.Errorf("rollup %+v", pts[0])
	}
	var n int
	st.R.QueryRow(`SELECT count(*) FROM metrics_10m`).Scan(&n)
	if n != 1 {
		t.Errorf("%d rows: the 31-day-old row was not pruned", n)
	}
}

func TestSeriesCapAndMemoryBound(t *testing.T) {
	root := t.TempDir()
	var targets []Target
	for i := 0; i < MaxSeries+5; i++ {
		d := filepath.Join(root, "docker", cid(i+10))
		write(t, d, "memory.current", "1048576\n")
		targets = append(targets, Target{ID: cid(i + 10), Service: int64(i + 1)})
	}
	c := New(Config{Root: root, Targets: func() []Target { return targets }})
	c.Tick(context.Background())
	if c.SeriesCount() != MaxSeries {
		t.Fatalf("%d series, cap %d", c.SeriesCount(), MaxSeries)
	}
	if _, collected := c.Fine(int64(MaxSeries+3), time.Unix(0, 0)); collected {
		t.Error("a service over the cap claims to be collected")
	}
	// The plan's bound: 12 bytes a sample.
	if got := int(12 * FinePoints * MaxSeries); got > 4500*1024 {
		t.Errorf("worst case %d bytes", got)
	}
}

// Idle (no running service) a rollup opens no transaction once the daily prune has
// run; the prune runs at most once a day; a dropped service with no target is forgotten.
func TestIdleRollupWritesNothingAndPrunesDaily(t *testing.T) {
	clk := &clock{t: time.Unix(1_800_000_000, 0)}
	txs := 0
	c := New(Config{Root: t.TempDir(), Targets: func() []Target { return nil }, Now: clk.now,
		Exec: func(context.Context, func(*sql.Tx) error) error { txs++; return nil }})
	c.dropped[42] = true
	for i := 0; i < 3*RollupEvery; i++ {
		c.Tick(context.Background())
		clk.t = clk.t.Add(Interval)
	}
	if txs != 1 {
		t.Fatalf("%d transactions over three idle rollups, want 1 (the first day's prune)", txs)
	}
	if len(c.dropped) != 0 {
		t.Errorf("dropped %v: a service with no target is kept", c.dropped)
	}
	clk.t = clk.t.Add(24 * time.Hour)
	for i := 0; i < RollupEvery; i++ {
		c.Tick(context.Background())
		clk.t = clk.t.Add(Interval)
	}
	if txs != 2 {
		t.Fatalf("%d transactions, want the next day's prune", txs)
	}
}

func TestRingKeepsTheNewest24Hours(t *testing.T) {
	var r ring
	for i := 1; i <= FinePoints+10; i++ {
		r.add(Point{T: int64(i), CPU: 1, Mem: 2048})
	}
	all := r.since(0)
	if len(all) != FinePoints || all[0].T != 11 || all[len(all)-1].T != int64(FinePoints+10) {
		t.Fatalf("ring: %d points, first %d", len(all), all[0].T)
	}
	if strings.Contains(fmt.Sprint(all[0].Mem), "-") {
		t.Error("a known memory figure came back unknown")
	}
}

// BenchmarkTickTenContainers is the per-tick cost with 10 running containers (plan 0011
// footprint): divide ns/op by 15 s for the idle CPU share.
func BenchmarkTickTenContainers(b *testing.B) {
	root := b.TempDir()
	var targets []Target
	for i := 0; i < 10; i++ {
		d := filepath.Join(root, "system.slice", "docker-"+cid(i+100)+".scope")
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "cpu.stat"), []byte("usage_usec 123456789\nuser_usec 1\nsystem_usec 2\n"), 0o644)
		os.WriteFile(filepath.Join(d, "memory.current"), []byte("104857600\n"), 0o644)
		os.WriteFile(filepath.Join(d, "memory.stat"), []byte(strings.Repeat("x 1\n", 30)+"inactive_file 4857600\n"), 0o644)
		targets = append(targets, Target{ID: cid(i + 100), Service: int64(i + 1)})
	}
	t0 := time.Unix(1_800_000_000, 0)
	n := 0
	c := New(Config{Root: root, Targets: func() []Target { return targets }, Now: func() time.Time { n++; return t0.Add(time.Duration(n) * Interval) }})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c.Tick(context.Background())
	}
}

// Plan 0067: the 10-minute hook also settles owed deploy messages, so it must run on a
// server with no app running.
func TestTheRollupHookRunsWithNothingToMeasure(t *testing.T) {
	rolled := 0
	c := New(Config{Root: t.TempDir(), OnRollup: func(context.Context, []Average) { rolled++ }})
	for range 2 * RollupEvery {
		c.Tick(context.Background())
	}
	if rolled != 2 {
		t.Fatalf("%d rollups after %d ticks", rolled, 2*RollupEvery)
	}
}
