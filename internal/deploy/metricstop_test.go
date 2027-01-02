package deploy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/metrics"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

type topRig struct {
	t    *testing.T
	st   *store.Store
	reg  *actions.Registry
	root string
	now  time.Time
	col  *metrics.Collector
	ids  map[string]int64
	cid  map[string]string
}

func newTopRig(t *testing.T, withCollector bool) *topRig {
	t.Helper()
	st := openStore(t)
	g := &topRig{t: t, st: st, root: t.TempDir(), now: time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC), ids: map[string]int64{}, cid: map[string]string{}}
	g.reg = actions.New(nopSink{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	d := MetricsDeps{DB: st, Now: func() time.Time { return g.now }}
	if withCollector {
		g.col = metrics.New(metrics.Config{Root: g.root, ProcStat: filepath.Join(g.root, "nostat"), Now: func() time.Time { return g.now },
			Targets: func() []metrics.Target {
				var out []metrics.Target
				for n, id := range g.ids {
					out = append(out, metrics.Target{ID: g.cid[n], Service: id})
				}
				return out
			}})
		d.Collector = g.col
	}
	RegisterMetricsActions(g.reg, d)
	return g
}

// svc adds a service whose container has the given cgroup files ("" leaves a file out).
func (g *topRig) svc(name string, cpuUsec, mem string) {
	g.t.Helper()
	g.ids[name] = addService(g.t, g.st, name)
	cid := fmt.Sprintf("%064x", len(g.cid)+1)
	g.cid[name] = cid
	dir := filepath.Join(g.root, "system.slice", "docker-"+cid+".scope")
	if cpuUsec == "skip" { // no cgroup directory at all
		return
	}
	os.MkdirAll(dir, 0o755)
	if cpuUsec != "" {
		os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte("usage_usec "+cpuUsec+"\n"), 0o644)
	}
	if mem != "" {
		os.WriteFile(filepath.Join(dir, "memory.current"), []byte(mem+"\n"), 0o644)
	}
}

func (g *topRig) setCPU(name string, usec int64) {
	cid := g.cid[name]
	p := filepath.Join(g.root, "system.slice", "docker-"+cid+".scope", "cpu.stat")
	if _, err := os.Stat(p); err == nil {
		os.WriteFile(p, []byte(fmt.Sprintf("usage_usec %d\n", usec)), 0o644)
	}
}

func (g *topRig) top(a actions.Actor) (TopOut, string) {
	g.t.Helper()
	res, err := g.reg.Invoke(context.Background(), a, "metrics.top", json.RawMessage(`{}`), actions.Options{})
	if err != nil {
		g.t.Fatal(err)
	}
	raw, _ := json.Marshal(res.Out)
	return res.Out.(TopOut), string(raw)
}

func names(o TopOut) string {
	var n []string
	for _, it := range o.Items {
		n = append(n, strings.TrimPrefix(it.Service, "p/"))
	}
	return strings.Join(n, ",")
}

func TestMetricsTopWithoutCollector(t *testing.T) {
	g := newTopRig(t, false)
	o, raw := g.top(readTok)
	if o.Collected || o.Note != "Metrics are not collected on this server." || !strings.Contains(raw, `"items":[]`) {
		t.Fatalf("%s", raw)
	}
	if info, ok := g.reg.Lookup("metrics.top"); !ok || info.Scope != actions.ScopeRead || info.Risk != actions.RiskRead {
		t.Fatalf("%+v", info)
	}
}

func TestMetricsTopOrderUnknownsDeletedAndStale(t *testing.T) {
	g := newTopRig(t, true)
	const base = 1_000_000
	g.svc("s1", fmt.Sprint(base), "104857600")
	g.svc("s2", fmt.Sprint(base), "314572800")
	g.svc("s3", fmt.Sprint(base), "10485760")
	g.svc("s4", "", "943718400")         // CPU unknown, memory known
	g.svc("s5", fmt.Sprint(base), "")    // memory unknown
	g.svc("s6", fmt.Sprint(base), "100") // deleted below
	g.svc("s7", fmt.Sprint(base), "100")
	g.svc("s8", fmt.Sprint(base), "100")
	g.svc("s9", "skip", "") // no cgroup: both unknown
	mustExec(t, g.st, `UPDATE services SET memory_mb = 512 WHERE id = ?`, g.ids["s5"])
	ctx := context.Background()
	g.col.Tick(ctx)
	g.now = g.now.Add(metrics.Interval)
	// 15 s window: usec delta / 15,000,000 us.
	for n, pct := range map[string]float64{"s1": 50, "s2": 50, "s3": 10, "s5": 20, "s6": 90, "s7": 5, "s8": 1} {
		g.setCPU(n, base+int64(pct/100*15_000_000))
	}
	g.col.Tick(ctx)
	mustExec(t, g.st, `DELETE FROM services WHERE id = ?`, g.ids["s6"]) // its series is still in the collector

	o, raw := g.top(readTok)
	if !o.Collected || len(o.Items) != 5 || names(o) != "s2,s1,s5,s3,s7" {
		t.Fatalf("order: %s", raw)
	}
	if strings.Contains(raw, "s6") {
		t.Fatalf("a deleted service is listed: %s", raw)
	}
	s5 := o.Items[2]
	if s5.MemBytes != nil || s5.MemLimitBytes == nil || *s5.MemLimitBytes != 512<<20 || *s5.CPUPct != 20 {
		t.Fatalf("s5: %s", raw)
	}
	if *o.Items[0].MemBytes != 300<<20 {
		t.Fatalf("the memory tie-break: %s", raw)
	}
	// An MCP client and an admin read the same.
	if _, r := g.top(actions.MCPActor("m", actions.RoleAdmin)); r != raw {
		t.Errorf("the answer depends on the actor")
	}

	// Unknown values are absent, never 0; an unknown CPU sorts last.
	for _, n := range []string{"s1", "s2", "s3", "s7"} {
		mustExec(t, g.st, `DELETE FROM services WHERE id = ?`, g.ids[n])
	}
	o, raw = g.top(readTok)
	if names(o) != "s5,s8,s4,s9" {
		t.Fatalf("unknown last: %s", raw)
	}
	var generic struct{ Items []map[string]any }
	json.Unmarshal([]byte(raw), &generic)
	for _, it := range generic.Items {
		switch it["service"] {
		case "p/s4":
			if _, has := it["cpu_pct"]; has || it["mem_bytes"] != float64(900<<20) {
				t.Errorf("s4: %v", it)
			}
		case "p/s5":
			if _, has := it["mem_bytes"]; has || it["cpu_pct"] != float64(20) {
				t.Errorf("s5: %v", it)
			}
		case "p/s9":
			if len(it) != 1 {
				t.Errorf("s9 has only its name: %v", it)
			}
		}
	}

	// Samples older than a minute are left out; the collector is still "collected".
	g.now = g.now.Add(61 * time.Second)
	if o, raw := g.top(readTok); !o.Collected || len(o.Items) != 0 || !strings.Contains(raw, `"items":[]`) {
		t.Fatalf("stale: %s", raw)
	}
}

func TestMetricsTopAll(t *testing.T) {
	g := newTopRig(t, true)
	for i := 1; i <= 7; i++ {
		g.svc(fmt.Sprintf("s%d", i), "1000000", "104857600")
	}
	mustExec(t, g.st, `UPDATE services SET memory_mb = 512 WHERE id = ?`, g.ids["s1"])
	g.col.Tick(context.Background())
	g.now = g.now.Add(metrics.Interval)
	g.setCPU("s1", 1_000_000+1_500_000) // 10 % of 15 s
	g.col.Tick(context.Background())
	mustExec(t, g.st, `DELETE FROM services WHERE id = ?`, g.ids["s7"])
	if o, raw := g.top(readTok); len(o.Items) != 5 || o.Containers != nil || o.MemTotalBytes != nil {
		t.Fatalf("without all: %s", raw)
	}
	all := func() TopOut {
		t.Helper()
		res, err := g.reg.Invoke(context.Background(), readTok, "metrics.top", json.RawMessage(`{"all":true}`), actions.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return res.Out.(TopOut)
	}
	o := all()
	if len(o.Items) != 6 || len(o.Containers) != 6 { // the deleted service and its container are left out
		t.Fatalf("%+v", o)
	}
	for _, c := range o.Containers {
		if c.ID != g.cid["s1"] {
			continue
		}
		if c.CPUPct == nil || *c.CPUPct != 10 || c.MemBytes == nil || *c.MemBytes != 100<<20 || c.MemLimitBytes == nil || *c.MemLimitBytes != 512<<20 {
			t.Fatalf("s1: %+v", c)
		}
	}
	// A container that stopped is gone at the next tick, not shown with its last figures.
	delete(g.ids, "s2")
	g.now = g.now.Add(metrics.Interval)
	g.col.Tick(context.Background())
	for _, c := range all().Containers {
		if c.ID == g.cid["s2"] {
			t.Fatal("a stopped container is still listed")
		}
	}
}

func TestMetricsTopNoNaNOnTheWire(t *testing.T) {
	g := newTopRig(t, true)
	g.svc("a", "", "")
	g.col.Tick(context.Background())
	_, raw := g.top(readTok) // json.Marshal would have failed on NaN
	if strings.Contains(raw, "NaN") || strings.Contains(raw, "-1") {
		t.Fatalf("%s", raw)
	}
}
