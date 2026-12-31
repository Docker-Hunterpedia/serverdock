package metrics

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const mib = int64(1) << 20

// box writes one container's memory files: v2, or v1 when v1 is set. A negative field is left out.
func box(t *testing.T, root string, n int, v1 bool, current, inactive, active, slab int64) {
	t.Helper()
	dir, cur, prefix := filepath.Join(root, "docker", cid(n)), "memory.current", ""
	if v1 {
		dir, cur, prefix = filepath.Join(root, "memory", "docker", cid(n)), "memory.usage_in_bytes", "total_"
	}
	stat := "anon 1\n"
	for _, f := range []struct {
		name string
		v    int64
	}{{prefix + "inactive_file", inactive}, {prefix + "active_file", active}, {"slab_reclaimable", slab}} {
		if f.v >= 0 {
			stat += fmt.Sprintf("%s %d\n", f.name, f.v*mib)
		}
	}
	write(t, dir, cur, fmt.Sprintf("%d\n", current*mib))
	write(t, dir, "memory.stat", stat)
}

func peakStore(t *testing.T) *store.Store {
	t.Helper()
	dir := t.TempDir()
	os.Chmod(dir, 0o700)
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.W.Exec(`INSERT INTO projects (id, name, created_at) VALUES (1, 'p', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.W.Exec(`INSERT INTO services (id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 'x', 'nginx:1', 'running', 60, 3, 'blue_green', 10, 10, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	return st
}

// rolled runs one 10-minute window over the targets and returns the stored peak.
func rolled(t *testing.T, st *store.Store, root string, at time.Time, targets ...Target) sql.NullInt64 {
	t.Helper()
	clk := &clock{t: at}
	c := New(Config{Root: root, ProcStat: filepath.Join(root, "nostat"), Targets: func() []Target { return targets }, DB: st.R, Exec: st.WriteTx, Now: clk.now})
	for range RollupEvery {
		c.Tick(context.Background())
	}
	var peak sql.NullInt64
	if err := st.R.QueryRow(`SELECT mem_peak_bytes FROM metrics_10m WHERE service_id = 1 AND ts = ?`, at.Truncate(10*time.Minute).Unix()).Scan(&peak); err != nil {
		t.Fatal(err)
	}
	return peak
}

// The peak is one container of the app without the file cache: never a sum, never a figure
// made up where a field is missing.
func TestPeakIsOneContainerWithoutCache(t *testing.T) {
	root := t.TempDir()
	box(t, root, 1, false, 900, 0, 700, 0)   // 900 MB of which 700 MB active cache
	box(t, root, 2, false, 300, 100, 50, 30) // 120: slab_reclaimable goes too
	box(t, root, 3, true, 500, 100, 150, -1) // v1: 250, and no slab to subtract
	box(t, root, 4, false, 800, 0, -1, 0)    // no active_file
	box(t, root, 5, false, 800, 0, 0, -1)    // v2 without slab_reclaimable
	box(t, root, 6, true, 800, 0, -1, -1)    // v1 without total_active_file
	box(t, root, 7, false, 100, 80, 80, 0)   // below 0
	box(t, root, 8, false, 1000, 0, 0, 0)    // an extra process
	one := func(n ...int) []Target {
		var out []Target
		for _, i := range n {
			out = append(out, Target{ID: cid(i), Service: 1, Process: i == 8})
		}
		return out
	}
	st := peakStore(t)
	for i, tc := range []struct {
		name    string
		targets []Target
		want    int64 // MB; -1: NULL
	}{
		{"active cache", one(1), 200},
		{"slab", one(2), 120},
		{"v1", one(3), 250},
		{"three copies give the largest", one(2, 3, 1), 250},
		{"old and new version together give no sum", one(1, 1), 200},
		{"no active_file", one(4), -1},
		{"no slab on v2", one(5), -1},
		{"no active_file on v1", one(6), -1},
		{"below zero", one(7), -1},
		{"an extra process is left out", one(8, 2), 120},
		{"only an extra process", one(8), -1},
	} {
		got := rolled(t, st, root, time.Unix(1_800_000_000, 0).Add(time.Duration(i)*time.Hour), tc.targets...)
		if (tc.want < 0) != !got.Valid || got.Valid && got.Int64 != tc.want*mib {
			t.Errorf("%s: peak %v, want %d MB", tc.name, got, tc.want)
		}
	}
}

// The graph's number stays what it was: the sum, with the active cache in it.
func TestPeakKeepsTheHighestTickAndTheGraph(t *testing.T) {
	root := t.TempDir()
	clk := &clock{t: time.Unix(1_800_000_000, 0)}
	st := peakStore(t)
	c := New(Config{Root: root, ProcStat: filepath.Join(root, "nostat"), Targets: func() []Target { return []Target{{ID: cid(1), Service: 1}} }, DB: st.R, Exec: st.WriteTx, Now: clk.now})
	for i := range RollupEvery {
		held := int64(200)
		if i == 7 {
			held = 412 // one short peak
		}
		box(t, root, 1, false, held+100, 0, 100, 0)
		c.Tick(context.Background())
	}
	var avg, peak int64
	if err := st.R.QueryRow(`SELECT mem_bytes, mem_peak_bytes FROM metrics_10m`).Scan(&avg, &peak); err != nil {
		t.Fatal(err)
	}
	if peak != 412*mib {
		t.Errorf("peak %d MB, want 412", peak/mib)
	}
	if avg <= 300*mib || avg >= 320*mib {
		t.Errorf("average %d bytes: the graph's figure changed", avg)
	}
	// The next window starts anew.
	box(t, root, 1, false, 100, 0, 0, 0)
	clk.t = clk.t.Add(10 * time.Minute)
	for range RollupEvery {
		c.Tick(context.Background())
	}
	if err := st.R.QueryRow(`SELECT mem_peak_bytes FROM metrics_10m ORDER BY ts DESC LIMIT 1`).Scan(&peak); err != nil {
		t.Fatal(err)
	}
	if peak != 100*mib {
		t.Errorf("the next window's peak %d MB, want 100", peak/mib)
	}
}

// Two writes into one row, which a restart can cause: the higher peak stays, also beside NULL.
func TestPeakOfTwoWritesStays(t *testing.T) {
	for i, tc := range []struct{ first, second, want int64 }{
		{300, 200, 300}, {200, 300, 300}, {-1, 200, 200}, {200, -1, 200}, {-1, -1, -1},
	} {
		st := peakStore(t)
		at := time.Unix(1_800_000_000, 0)
		var got sql.NullInt64
		for _, mb := range []int64{tc.first, tc.second} {
			root := t.TempDir()
			if mb < 0 {
				box(t, root, 1, false, 100, 0, -1, 0)
			} else {
				box(t, root, 1, false, mb, 0, 0, 0)
			}
			got = rolled(t, st, root, at, Target{ID: cid(1), Service: 1})
		}
		if (tc.want < 0) != !got.Valid || got.Valid && got.Int64 != tc.want*mib {
			t.Errorf("case %d: peak %v, want %d", i, got, tc.want)
		}
	}
}

// memory.stat of the kernel this runs on (v2 in CI, v1 on some machines) is read whole into the
// collector's 8 KiB, and holds every field the peak needs.
func TestRealMemoryStatFitsTheBuffer(t *testing.T) {
	path, keys := "/sys/fs/cgroup/memory.stat", []string{"inactive_file", "active_file", "slab_reclaimable"}
	if _, err := os.Stat(path); err != nil {
		path, keys = "/sys/fs/cgroup/memory/memory.stat", []string{"total_inactive_file", "total_active_file"}
	}
	whole, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("no cgroup memory.stat on this system: %v", err)
	}
	var buf [8 << 10]byte
	b, ok := readFile(path, buf[:])
	if !ok || len(whole) >= len(buf) {
		t.Fatalf("%s: %d bytes, %d read", path, len(whole), len(b))
	}
	for _, k := range keys {
		if _, ok := statField(b, k); !ok {
			t.Errorf("%s: no %s in %d bytes", path, k, len(b))
		}
	}
}
