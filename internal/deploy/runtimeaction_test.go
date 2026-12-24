package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/metrics"
)

type rtRig struct {
	*topRig
	routes *Routes
	mu     sync.Mutex
	calls  int
	byID   map[string]agentops.ContainerState
	errs   map[string]error
}

// newRtRig has a service "web" (project p, id 1) with deploys 5 (live), 6 (a candidate) and
// 4 (old), and the runtime action registered next to the metrics ones.
func newRtRig(t *testing.T, withCollector bool) *rtRig {
	t.Helper()
	g := &rtRig{topRig: newTopRig(t, withCollector), byID: map[string]agentops.ContainerState{}, errs: map[string]error{}}
	g.routes = NewRoutes(g.st, &fakeProxy{}, nil)
	g.svc("web", "1000000", "104857600")
	d := RuntimeDeps{DB: g.st, Routes: g.routes, Now: func() time.Time { return g.now },
		Inspect: func(_ context.Context, id string) (agentops.ContainerState, error) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.calls++
			if err := g.errs[id]; err != nil {
				return agentops.ContainerState{}, err
			}
			return g.byID[id], nil
		}}
	if withCollector {
		d.Collector = g.col
	}
	RegisterRuntimeActions(g.reg, d)
	return g
}

func (g *rtRig) deploys(active int64, ids ...int64) {
	g.t.Helper()
	svc := g.ids["web"]
	for i, n := range ids {
		d := addDeploy(g.t, g.st, svc, int(n), "succeeded", "10.250.1.2")
		if n == active {
			mustExec(g.t, g.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, svc)
		}
		_ = i
	}
}

func (g *rtRig) run(a actions.Actor, ref string) (RuntimeOut, error) {
	g.t.Helper()
	res, err := g.reg.Invoke(context.Background(), a, "services.runtime", json.RawMessage(fmt.Sprintf(`{"service":%q}`, ref)), actions.Options{})
	if err != nil {
		return RuntimeOut{}, err
	}
	return res.Out.(RuntimeOut), nil
}

func (g *rtRig) put(n int, deploy int64, state, name string, restarts int) string {
	id := cid(n)
	g.routes.state.set(Container{ID: id, Service: g.ids["web"], Deploy: deploy, State: state, IP: "10.250.1.2"})
	g.mu.Lock()
	g.byID[id] = agentops.ContainerState{ID: id, Name: name, StartedAt: "2026-12-11T07:11:00.123Z", RestartCount: restarts,
		State: state, Running: state == StateRunning, Restarting: state == StateRestarting}
	g.mu.Unlock()
	return id
}

func TestRuntimeLiveContainerAndLatestFigure(t *testing.T) {
	g := newRtRig(t, true)
	mustExec(t, g.st, `UPDATE services SET memory_mb = 512 WHERE id = ?`, g.ids["web"])
	g.deploys(1, 1) // deploy id 1 is live
	g.put(1, 1, StateRunning, "sd-p-web-d1-a1", 2)
	ctx := context.Background()
	g.col.Tick(ctx)
	g.now = g.now.Add(metrics.Interval)
	g.setCPU("web", 1000000+7_500_000) // 50 % of one core over 15 s
	g.col.Tick(ctx)

	o, err := g.run(readTok, "p/web")
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Containers) != 1 || o.Containers[0].Role != "live" || o.Containers[0].Name != "sd-p-web-d1-a1" ||
		o.Containers[0].StartedAt != "2026-12-11T07:11:00Z" || *o.Containers[0].RestartCount != 2 || o.Containers[0].State != StateRunning {
		t.Fatalf("%+v", o.Containers)
	}
	if o.CPUPct == nil || *o.CPUPct != 50 || *o.MemBytes != 100<<20 || *o.MemLimitBytes != 512<<20 || o.Note != "" {
		t.Fatalf("%+v", o)
	}
	// The same figure metrics.service gives as "latest".
	res, err := g.reg.Invoke(ctx, readTok, "metrics.service", json.RawMessage(`{"service":"p/web"}`), actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if l := res.Out.(MetricsOut).Latest; l == nil || *l.CPUPct != *o.CPUPct || *l.MemBytes != *o.MemBytes {
		t.Fatalf("latest %+v", l)
	}
	// Tokens of every scope and MCP read it.
	for _, a := range []actions.Actor{readTok, adminTok, actions.MCPActor("m", actions.RoleAdmin)} {
		if _, err := g.run(a, "p/web"); err != nil {
			t.Fatalf("%v", err)
		}
	}
}

func TestRuntimeSwitchRolesAndInspectsEach(t *testing.T) {
	g := newRtRig(t, false)
	g.deploys(2, 1, 2, 3, 4) // deploy ids 1..4; id 2 is live
	g.put(1, 1, "exited", "sd-p-web-d1-a1", 0)
	g.put(2, 2, StateRunning, "sd-p-web-d2-a1", 0)
	g.put(3, 3, StateRunning, "sd-p-web-d3-a1", 0)
	g.put(4, 4, StateRunning, "sd-p-web-d4-a1", 0)
	o, err := g.run(readTok, "p/web")
	if err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, c := range o.Containers {
		roles = append(roles, c.Role+":"+c.Name)
	}
	if got := strings.Join(roles, " "); got != "live:sd-p-web-d2-a1 candidate:sd-p-web-d4-a1 candidate:sd-p-web-d3-a1 old:sd-p-web-d1-a1" {
		t.Fatalf("%s", got)
	}
	if g.calls != 4 {
		t.Fatalf("inspect calls: %d", g.calls)
	}
	if o.CPUPct != nil || o.MemBytes != nil {
		t.Fatalf("no collector: %+v", o)
	}
}

// A version of several containers lists each with its name, in order, and how one that does
// not run ended.
func TestRuntimeOfSeveralContainers(t *testing.T) {
	g := newRtRig(t, false)
	g.deploys(1, 1)
	for i, sl := range slotsOf(2, []Process{proc("worker")}) {
		ip := "10.250.1." + strconv.Itoa(2+i)
		mustExec(t, g.st, `INSERT INTO deploy_instances(deploy_id, k, process, replica, ip, live) VALUES (1, ?, ?, ?, ?, 0)`, sl.k, sl.process, sl.replica, ip)
		name := instanceContainerName("p", "web", 1, 1, sl.k)
		id := g.put(9-i, 1, StateRunning, name, 0) // ids in the other order
		g.routes.state.set(Container{ID: id, Service: g.ids["web"], Deploy: 1, State: StateRunning, IP: ip})
		if sl.process != "" {
			g.byID[id] = agentops.ContainerState{ID: id, Name: name, ExitCode: 3}
		} else {
			g.byID[id] = agentops.ContainerState{ID: id, Name: name, Running: true}
		}
	}
	o, err := g.run(readTok, "p/web")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range o.Containers {
		exit := "-"
		if c.ExitCode != nil {
			exit = strconv.Itoa(*c.ExitCode)
		}
		got = append(got, c.Instance+" "+c.Name+" "+exit)
	}
	want := []string{"web.1 sd-p-web-d1-a1 -", "web.2 sd-p-web-d1-a1-i2 -", "worker.1 sd-p-web-d1-a1-i3 3"}
	if !slices.Equal(got, want) || o.Note != "" {
		t.Fatalf("%q %q", got, o.Note)
	}
}

func TestRuntimeNamesAreChecked(t *testing.T) {
	g := newRtRig(t, false)
	g.deploys(1, 1)
	// A name of another service, one with a bad tail, one with a sibling prefix: all dropped with a note.
	for _, bad := range []string{"sd-p-other-d1-a1", "sd-p-web-d1-a1x", "sd-p-web-dx-a1", "sd-p-web-d-a1", "sd-p-webx-d1-a1", "sd-p-web-d1-a1-a2"} {
		g.put(1, 1, StateRunning, bad, 0)
		o, err := g.run(readTok, "p/web")
		if err != nil || o.Containers[0].Name != "" || !strings.Contains(o.Note, "could not be confirmed") {
			t.Errorf("%q: %+v %v", bad, o, err)
		}
	}
	g.put(1, 1, StateRunning, "sd-p-web-d1-a1", 0)
	if o, _ := g.run(readTok, "p/web"); o.Containers[0].Name != "sd-p-web-d1-a1" || o.Note != "" {
		t.Fatalf("%+v", o)
	}
}

func TestRuntimeFailedInspectAndUnknowns(t *testing.T) {
	g := newRtRig(t, true) // a collector with no samples yet: CPU and memory unknown, not 0
	g.deploys(2, 1, 2)
	live := g.put(1, 2, StateRunning, "sd-p-web-d2-a1", 1)
	cand := g.put(2, 3, StateRunning, "sd-p-web-d3-a1", 1)
	_ = live
	g.errs[cand] = errors.New("docker timeout")
	o, err := g.run(readTok, "p/web")
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Containers) != 2 || o.Containers[0].Name == "" || o.Containers[1].Name != "" ||
		o.Containers[1].RestartCount != nil || o.Containers[1].StartedAt != "" || !strings.Contains(o.Note, "candidate") {
		t.Fatalf("%+v note %q", o.Containers, o.Note)
	}
	raw, _ := json.Marshal(o)
	if strings.Contains(string(raw), `"cpu_pct"`) || strings.Contains(string(raw), `"mem_bytes"`) {
		t.Fatalf("an unknown figure was sent: %s", raw)
	}
}

func TestRuntimeStaleSampleNoLiveVersionAndNotFound(t *testing.T) {
	g := newRtRig(t, true)
	// No live version: no containers, and no figures.
	o, err := g.run(readTok, "p/web")
	if err != nil || len(o.Containers) != 0 || o.CPUPct != nil || g.calls != 0 {
		t.Fatalf("%+v %v", o, err)
	}
	g.deploys(1, 1)
	g.put(1, 1, StateRunning, "sd-p-web-d1-a1", 0)
	ctx := context.Background()
	g.col.Tick(ctx)
	g.now = g.now.Add(metrics.Interval)
	g.setCPU("web", 2000000)
	g.col.Tick(ctx)
	if o, _ = g.run(readTok, "p/web"); o.CPUPct == nil {
		t.Fatalf("fresh sample unused: %+v", o)
	}
	g.now = g.now.Add(2 * time.Minute) // older than a minute
	if o, _ = g.run(readTok, "p/web"); o.CPUPct != nil || o.MemBytes != nil {
		t.Fatalf("stale sample used: %+v", o)
	}
	if _, err := g.run(readTok, "p/nothing"); !errors.Is(err, actions.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if _, err := g.run(readTok, "bad"); err == nil {
		t.Fatal("a bad reference was accepted")
	}
	if info, ok := g.reg.Lookup("services.runtime"); !ok || info.Scope != actions.ScopeRead || info.Risk != actions.RiskRead {
		t.Fatalf("%+v", info)
	}
}

func TestRuntimeDoesNotLeakGoroutines(t *testing.T) {
	g := newRtRig(t, true)
	g.deploys(1, 1)
	g.put(1, 1, StateRunning, "sd-p-web-d1-a1", 0)
	g.run(readTok, "p/web")
	before := runtime.NumGoroutine()
	for range 100 {
		if _, err := g.run(readTok, "p/web"); err != nil {
			t.Fatal(err)
		}
	}
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Fatalf("goroutines %d -> %d", before, after)
	}
}

// The state map can lag behind: the row says what the inspect says, so that "running" never
// stands beside an exit code.
func TestRuntimeStateIsTheInspects(t *testing.T) {
	g := newRtRig(t, false)
	g.deploys(1, 1)
	id := g.put(1, 1, StateRunning, "sd-p-web-d1-a1", 0)
	g.byID[id] = agentops.ContainerState{ID: id, Name: "sd-p-web-d1-a1", State: "exited", ExitCode: 137}
	o, err := g.run(readTok, "p/web")
	if err != nil || o.Containers[0].State != "exited" || o.Containers[0].ExitCode == nil || *o.Containers[0].ExitCode != 137 {
		t.Fatalf("%+v %v", o.Containers, err)
	}
}
