package dockerview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const install = "0123456789abcdef0123456789abcdef"

func hid(n int) string      { return fmt.Sprintf("%064x", n) }
func imgid(c string) string { return "sha256:" + strings.Repeat(c, 64) }
func quiet() *slog.Logger   { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
func ptr[T any](v T) *T     { return &v }
func sd(kv ...string) dockerapi.SDFacts {
	f := dockerapi.SDFacts{Any: true, Labels: map[string]string{}}
	for i := 0; i < len(kv); i += 2 {
		f.Labels[kv[i]] = kv[i+1]
	}
	return f
}

// fakeOps is the agent: it answers Inventory with res and counts the calls.
type fakeOps struct {
	mu    sync.Mutex
	res   agentops.InventoryResult
	err   error
	calls atomic.Int32
	block chan struct{} // when set, Inventory waits for it
}

func (f *fakeOps) Inventory(ctx context.Context) (agentops.InventoryResult, error) {
	f.calls.Add(1)
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return agentops.InventoryResult{}, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.res, f.err
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

// fakeTimers records the AfterFunc timers: Fire runs a callback by hand.
type fakeTimers struct {
	mu   sync.Mutex
	live map[int]func()
	next int
}

type fakeTimer struct {
	ft *fakeTimers
	id int
}

func (t fakeTimer) Stop() bool {
	t.ft.mu.Lock()
	defer t.ft.mu.Unlock()
	_, ok := t.ft.live[t.id]
	delete(t.ft.live, t.id)
	return ok
}

func (ft *fakeTimers) AfterFunc(d time.Duration, f func()) Stopper {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	if ft.live == nil {
		ft.live = map[int]func(){}
	}
	ft.next++
	ft.live[ft.next] = f
	return fakeTimer{ft, ft.next}
}

func (ft *fakeTimers) count() int { ft.mu.Lock(); defer ft.mu.Unlock(); return len(ft.live) }

// takeAll removes every live timer and returns its callback (fired late by the test: Stop
// then returns false, as when a timer has already fired).
func (ft *fakeTimers) takeAll() []func() {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	var out []func()
	for id, f := range ft.live {
		out = append(out, f)
		delete(ft.live, id)
	}
	return out
}

type rig struct {
	t    *testing.T
	st   *store.Store
	ops  *fakeOps
	clk  *clock
	tm   *fakeTimers
	v    *View
	reg  *actions.Registry
	al   actions.Sink
	alog *audit.Logger
	hk   *deploy.Housekeeping
}

func newRig(t *testing.T) *rig {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.W.Exec(`UPDATE meta SET value = ? WHERE key = 'install_id'`, install); err != nil {
		t.Fatal(err)
	}
	al, err := audit.New(st, quiet())
	if err != nil {
		t.Fatal(err)
	}
	g := &rig{t: t, st: st, ops: &fakeOps{}, clk: &clock{t: time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)}, tm: &fakeTimers{}}
	g.v = New(Deps{DB: st, Ops: g.ops, Install: install, Now: g.clk.Now, AfterFunc: g.tm.AfterFunc,
		Managed: func(ctx context.Context) (map[string]string, error) { return deployManaged(ctx, st) }})
	g.al, g.alog = al, al
	g.reg = actions.New(al, quiet())
	Register(g.reg, g.v)
	return g
}

func deployManaged(ctx context.Context, st *store.Store) (map[string]string, error) {
	rows, err := st.R.QueryContext(ctx, `SELECT image_id, ref FROM managed_images`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, ref string
		if rows.Scan(&id, &ref) == nil {
			out[id] = ref
		}
	}
	return out, rows.Err()
}

func (g *rig) exec(q string, args ...any) {
	g.t.Helper()
	if _, err := g.st.W.Exec(q, args...); err != nil {
		g.t.Fatalf("%s: %v", q, err)
	}
}

func (g *rig) service(id int64, project, name string) {
	g.exec(`INSERT OR IGNORE INTO projects(id, name, created_at) VALUES (?, ?, 'x')`, 1, project)
	g.exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (?, 1, ?, 'nginx:1', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, id, name)
}

func ctr(n int, name, state, image string, sdf dockerapi.SDFacts, vols []string, nets []string) dockerapi.InvContainer {
	c := dockerapi.InvContainer{ID: hid(n), Name: name, Image: "img", ImageID: image, State: state, Status: state, SizeRw: -1, SD: sdf,
		Ports: []dockerapi.InvPort{}, Volumes: vols, Networks: []dockerapi.InvNet{}}
	for _, nn := range nets {
		c.Networks = append(c.Networks, dockerapi.InvNet{Name: "n", ID: nn})
	}
	return c
}

func list[T any](items ...T) dockerapi.InvList[T] {
	return dockerapi.InvList[T]{Items: items, Total: len(items)}
}

// ---- the classifier (D6) ----

func TestClassifier(t *testing.T) {
	g := newRig(t)
	g.service(7, "shop", "api")
	g.exec(`INSERT INTO managed_images(image_id, ref, first_seen) VALUES (?, 'nginx:1', 1)`, imgid("a"))
	cacheVol := build.CacheVolumeName(install)
	g.ops.res = agentops.InventoryResult{
		Containers: list(
			ctr(1, "shop-api", "running", imgid("a"), sd("serverdock.instance", install, "serverdock.service", "7"), nil, nil),
			ctr(2, "orphan", "exited", imgid("b"), sd("serverdock.instance", install, "serverdock.service", "99"), nil, nil),
			ctr(3, "buildkit", "running", imgid("c"), sd("serverdock.builder", install), nil, nil),
			ctr(4, "other", "running", imgid("d"), sd("serverdock.instance", "ffffffffffffffffffffffffffffffff"), nil, nil),
			ctr(5, "dropped", "running", imgid("d"), dockerapi.SDFacts{Any: true, Dropped: true}, nil, nil),
			ctr(6, "plain", "exited", imgid("e"), dockerapi.SDFacts{}, nil, nil),
			ctr(7, "serverdock-tunnel", "running", imgid("d"), sd("serverdock.tunnel", install), nil, nil),
		),
		Images: list(
			dockerapi.InvImage{ID: imgid("a"), Tags: []string{"nginx:1"}, TagsSHA: hid(1), SharedSize: -1},
			dockerapi.InvImage{ID: imgid("c"), Tags: []string{}, TagsSHA: hid(1), SharedSize: -1},
			dockerapi.InvImage{ID: imgid("f"), Tags: []string{"serverdock.invalid/shop/api:3"}, TagsSHA: hid(1), SharedSize: -1},
			dockerapi.InvImage{ID: imgid("e"), Tags: []string{"redis:7"}, TagsSHA: hid(1), SharedSize: -1},
		),
		Volumes: list(
			dockerapi.InvVolume{Name: cacheVol, Driver: "local", CreatedAt: "2026-01-01T00:00:00Z", SD: sd("serverdock.builder", install)},
			dockerapi.InvVolume{Name: cacheVol + "x", Driver: "local", CreatedAt: "2026-01-01T00:00:00Z"}, // a look-alike without the label
			dockerapi.InvVolume{Name: "shop-data", Driver: "local", CreatedAt: "2026-01-01T00:00:00Z", SD: sd("serverdock.instance", install, "serverdock.service", "7")},
			dockerapi.InvVolume{Name: "nfs", Driver: "nfs"},
		),
		Networks: list(
			dockerapi.InvNetwork{ID: hid(10), Name: "bridge", Driver: "bridge"},
			dockerapi.InvNetwork{ID: hid(11), Name: "ingress", Driver: "overlay", Scope: "swarm"},
			dockerapi.InvNetwork{ID: hid(12), Name: "serverdock-p1", Driver: "bridge", SD: sd("serverdock.instance", install, "serverdock.project", "1")},
			dockerapi.InvNetwork{ID: hid(13), Name: "mine", Driver: "bridge"},
		),
	}
	out, err := g.v.Read(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	cls := func(m ManagedOut) string { return m.Class }
	want := []string{ClassServerDock, ClassOrphan, ClassBuilder, ClassOtherInstall, ClassOtherInstall, ClassForeign, ClassServerDock}
	for i, c := range out.Containers {
		if cls(c.Managed) != want[i] {
			t.Errorf("container %s: %s, want %s", c.Name, c.Managed.Class, want[i])
		}
	}
	if l := out.Containers[0].Managed.Links; len(l) != 1 || l[0].Project != "shop" || l[0].Service != "api" {
		t.Errorf("service link %+v", l)
	}
	for i, w := range []string{ClassServerDock, ClassBuilder, ClassServerDock, ClassForeign} {
		if cls(out.Images[i].Managed) != w {
			t.Errorf("image %d: %s, want %s", i, out.Images[i].Managed.Class, w)
		}
	}
	for i, w := range []string{ClassBuilder, ClassForeign, ClassServerDock, ClassForeign} {
		if cls(out.Volumes[i].Managed) != w {
			t.Errorf("volume %s: %s, want %s", out.Volumes[i].Name, out.Volumes[i].Managed.Class, w)
		}
	}
	if out.Volumes[3].NotOffered != "driver nfs" {
		t.Errorf("not offered %q", out.Volumes[3].NotOffered)
	}
	for i, w := range []string{ClassDocker, ClassDocker, ClassServerDock, ClassForeign} {
		if cls(out.Networks[i].Managed) != w {
			t.Errorf("network %s: %s, want %s", out.Networks[i].Name, out.Networks[i].Managed.Class, w)
		}
	}
	if out.Networks[2].Managed.Project != "shop" {
		t.Errorf("project network: %+v", out.Networks[2].Managed)
	}
	// The rules agree with the counts: one foreign stopped container (plain); the orphan is
	// ServerDock's own.
	if out.Cleanup.Containers == nil || *out.Cleanup.Containers != 1 {
		t.Errorf("stopped containers: %v", out.Cleanup.Containers)
	}
	if out.Cleanup.Networks == nil || *out.Cleanup.Networks != 1 {
		t.Errorf("networks: %v", out.Cleanup.Networks)
	}
}

func TestManagedImageNamesItsServicesUpToThree(t *testing.T) {
	g := newRig(t)
	for i := int64(1); i <= 5; i++ {
		g.service(i, "p", fmt.Sprintf("s%d", i))
		g.exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, image_id) VALUES (?, 1, 'deploy', '{}', 'succeeded', 'user', '1', 'x', ?)`, i, imgid("a"))
	}
	g.exec(`INSERT INTO managed_images(image_id, ref, first_seen) VALUES (?, 'nginx:1', 1)`, imgid("a"))
	g.ops.res.Images = list(dockerapi.InvImage{ID: imgid("a"), Tags: []string{"nginx:1"}, TagsSHA: hid(1), SharedSize: -1})
	out, err := g.v.Read(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	m := out.Images[0].Managed
	if m.Class != ClassServerDock || len(m.Links) != 3 || m.More != 2 {
		t.Fatalf("%+v", m)
	}
}

// ---- used by (D6) ----

func TestStoppedContainersCountAsUsers(t *testing.T) {
	g := newRig(t)
	g.ops.res = agentops.InventoryResult{
		Containers: list(
			ctr(1, "stopped", "exited", imgid("a"), dockerapi.SDFacts{}, []string{"vol"}, []string{hid(50)}),
			ctr(2, "b", "running", imgid("a"), dockerapi.SDFacts{}, nil, nil), ctr(3, "c", "running", imgid("a"), dockerapi.SDFacts{}, nil, nil),
			ctr(4, "d", "running", imgid("a"), dockerapi.SDFacts{}, nil, nil), ctr(5, "e", "running", imgid("a"), dockerapi.SDFacts{}, nil, nil),
			ctr(6, "f", "running", imgid("a"), dockerapi.SDFacts{}, nil, nil), ctr(7, "g", "running", imgid("a"), dockerapi.SDFacts{}, nil, nil),
		),
		Images:   list(dockerapi.InvImage{ID: imgid("a"), TagsSHA: hid(1), SharedSize: -1}, dockerapi.InvImage{ID: imgid("b"), TagsSHA: hid(1), SharedSize: -1}),
		Volumes:  list(dockerapi.InvVolume{Name: "vol", Driver: "local", CreatedAt: "2026-01-01T00:00:00Z"}, dockerapi.InvVolume{Name: "free", Driver: "local", CreatedAt: "2026-01-01T00:00:00Z"}),
		Networks: list(dockerapi.InvNetwork{ID: hid(50), Name: "used"}, dockerapi.InvNetwork{ID: hid(51), Name: "free"}),
	}
	out, err := g.v.Read(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	if u := out.Images[0].UsedBy; !u.Known || len(u.Names) != 5 || u.More != 2 {
		t.Errorf("image a used by %+v", u)
	}
	if u := out.Images[1].UsedBy; !u.Known || len(u.Names) != 0 {
		t.Errorf("image b used by %+v", u)
	}
	if u := out.Volumes[0].UsedBy; len(u.Names) != 1 || u.Names[0] != "stopped" {
		t.Errorf("volume used by %+v", u)
	}
	if u := out.Networks[0].UsedBy; len(u.Names) != 1 {
		t.Errorf("network used by %+v", u)
	}
	// An unused object says "names": [] on the wire, never null (the page reads its length).
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(`"names":null`)) {
		t.Errorf("an unused object encodes names as null: %s", raw)
	}
	// One unused image, one unused volume, one unused network.
	c := out.Cleanup
	if *c.Images != 1 || *c.Volumes != 1 || *c.Networks != 1 || *c.Containers != 1 {
		t.Errorf("counts %d %d %d %d", *c.Images, *c.Volumes, *c.Networks, *c.Containers)
	}
}

func TestUsedByIsUnknownWhenTheContainerListIsCut(t *testing.T) {
	for name, mod := range map[string]func(r *agentops.InventoryResult){
		"cut list":       func(r *agentops.InventoryResult) { r.Containers.Truncated, r.Containers.Total = true, 600 },
		"failed list":    func(r *agentops.InventoryResult) { r.Containers.Failed = true },
		"cut join lists": func(r *agentops.InventoryResult) { r.Containers.Items[0].NetworksMore = 3 },
	} {
		g := newRig(t)
		g.ops.res = agentops.InventoryResult{
			Containers: list(ctr(1, "a", "running", imgid("a"), dockerapi.SDFacts{}, nil, nil)),
			Images:     list(dockerapi.InvImage{ID: imgid("b"), TagsSHA: hid(1), SharedSize: -1}),
			Volumes:    list(dockerapi.InvVolume{Name: "v", Driver: "local", CreatedAt: "2026-01-01T00:00:00Z"}),
			Networks:   list(dockerapi.InvNetwork{ID: hid(5), Name: "n"}),
		}
		mod(&g.ops.res)
		out, err := g.v.Read(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		if out.Images[0].UsedBy.Known || out.Volumes[0].UsedBy.Known || out.Networks[0].UsedBy.Known {
			t.Errorf("%s: a Used by was trusted", name)
		}
		if out.Cleanup.Images != nil || out.Cleanup.Volumes != nil || out.Cleanup.Networks != nil {
			t.Errorf("%s: the clean-up counts are not unknown", name)
		}
		if name == "failed list" && out.ContainersInfo.Failed != true {
			t.Errorf("failed is not reported")
		}
	}
}

func TestAListThatFailedIsReportedNotEmpty(t *testing.T) {
	g := newRig(t)
	g.ops.res.Images = dockerapi.InvList[dockerapi.InvImage]{Items: []dockerapi.InvImage{}, Failed: true}
	g.ops.res.Containers = list(ctr(1, "a", "running", imgid("a"), dockerapi.SDFacts{}, nil, nil))
	out, err := g.v.Read(t.Context(), false)
	if err != nil || !out.ImagesInfo.Failed || out.ContainersInfo.Failed || out.Cleanup.Images != nil {
		t.Fatalf("%+v %v", out.ImagesInfo, err)
	}
}

// ---- the cache (D3) ----

func TestCacheServesWithin45SecondsAndFreshHonoursTheFloor(t *testing.T) {
	g := newRig(t)
	ctx := t.Context()
	if _, err := g.v.Read(ctx, false); err != nil {
		t.Fatal(err)
	}
	g.clk.Add(30 * time.Second)
	if _, err := g.v.Read(ctx, false); err != nil || g.ops.calls.Load() != 1 {
		t.Fatalf("a second read in the TTL made %d calls", g.ops.calls.Load())
	}
	g.clk.Add(-25 * time.Second) // 5 s old: fresh is served from the cache
	if _, err := g.v.Read(ctx, true); err != nil || g.ops.calls.Load() != 1 {
		t.Fatalf("fresh under 10 s made %d calls", g.ops.calls.Load())
	}
	g.clk.Add(10 * time.Second) // 15 s old
	if _, err := g.v.Read(ctx, true); err != nil || g.ops.calls.Load() != 2 {
		t.Fatalf("fresh over 10 s made %d calls", g.ops.calls.Load())
	}
	g.clk.Add(46 * time.Second)
	if _, err := g.v.Read(ctx, false); err != nil || g.ops.calls.Load() != 3 {
		t.Fatalf("an expired answer was served: %d calls", g.ops.calls.Load())
	}
}

func TestConcurrentReadersShareOneOp(t *testing.T) {
	g := newRig(t)
	g.ops.block = make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := g.v.Read(context.Background(), false); err != nil {
				t.Error(err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(g.ops.block)
	wg.Wait()
	if n := g.ops.calls.Load(); n != 1 {
		t.Fatalf("%d ops for 8 concurrent readers", n)
	}
}

func TestACallerThatLeavesDoesNotCancelTheRead(t *testing.T) {
	g := newRig(t)
	g.ops.block = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := g.v.Read(ctx, false); done <- err }()
	time.Sleep(30 * time.Millisecond)
	cancel()
	if err := <-done; err == nil {
		t.Fatal("a cancelled caller got an answer")
	}
	close(g.ops.block)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		g.v.mu.Lock()
		have := g.v.have
		g.v.mu.Unlock()
		if have {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the read did not finish for the others")
}

func TestTheCacheHoldsTheClassifiedAnswerNotTheOpResult(t *testing.T) {
	g := newRig(t)
	g.ops.res.Containers = list(ctr(1, "a", "running", imgid("a"), sd("serverdock.instance", install), nil, nil))
	if _, err := g.v.Read(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	g.v.mu.Lock()
	defer g.v.mu.Unlock()
	raw, _ := json.Marshal(g.v.out)
	if strings.Contains(string(raw), "serverdock.instance") || strings.Contains(string(raw), install) {
		t.Fatalf("the cache holds the labels: %s", raw)
	}
}

func TestInventoryCacheIsDroppedAndNoTimerRemains(t *testing.T) {
	g := newRig(t)
	ctx := t.Context()
	if _, err := g.v.Read(ctx, false); err != nil {
		t.Fatal(err)
	}
	if g.tm.count() != 1 {
		t.Fatalf("%d timers after a fill", g.tm.count())
	}
	for _, f := range g.tm.takeAll() {
		f()
	}
	g.v.mu.Lock()
	have := g.v.have
	g.v.mu.Unlock()
	if have || g.tm.count() != 0 {
		t.Fatalf("after the drop: cached %v, timers %d", have, g.tm.count())
	}

	// The generation race: fill A, let A's callback be late (Stop returns false), fill B
	// (a miss), then fire A's callback. B's answer stays; B's own callback clears it.
	if _, err := g.v.Read(ctx, false); err != nil {
		t.Fatal(err)
	}
	late := g.tm.takeAll() // A's callback, detached from the timers as if it had already fired
	g.clk.Add(time.Minute)
	if _, err := g.v.Read(ctx, false); err != nil { // fill B
		t.Fatal(err)
	}
	for _, f := range late {
		f()
	}
	g.v.mu.Lock()
	have = g.v.have
	g.v.mu.Unlock()
	if !have {
		t.Fatal("a late callback of fill A cleared fill B's answer")
	}
	for _, f := range g.tm.takeAll() {
		f()
	}
	g.v.mu.Lock()
	have = g.v.have
	g.v.mu.Unlock()
	if have || g.tm.count() != 0 {
		t.Fatal("B's own callback did not clear it")
	}
}

func TestInvalidateDropsTheAnswerAndTheTimerAndAReadInFlightIsNotCached(t *testing.T) {
	g := newRig(t)
	if _, err := g.v.Read(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	g.v.Invalidate()
	if g.tm.count() != 0 {
		t.Fatal("the timer survived Invalidate")
	}
	if _, err := g.v.Read(t.Context(), false); err != nil || g.ops.calls.Load() != 2 {
		t.Fatalf("a read after Invalidate used the cache: %d calls", g.ops.calls.Load())
	}
	// A read that started before an Invalidate does not fill the cache.
	g.v.Invalidate()
	g.ops.block = make(chan struct{})
	done := make(chan struct{})
	go func() { g.v.Read(context.Background(), false); close(done) }()
	time.Sleep(30 * time.Millisecond)
	g.v.Invalidate()
	close(g.ops.block)
	<-done
	g.v.mu.Lock()
	have := g.v.have
	g.v.mu.Unlock()
	if have || g.tm.count() != 0 {
		t.Fatalf("a stale read was cached (have %v, timers %d)", have, g.tm.count())
	}
}

func TestGoroutineCountIsStableOver100Calls(t *testing.T) {
	g := newRig(t)
	before := runtime.NumGoroutine()
	for i := 0; i < 100; i++ {
		g.clk.Add(time.Minute)
		if _, err := g.v.Read(t.Context(), false); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Fatalf("goroutines %d -> %d", before, after)
	}
}

func TestADockerErrorIsUnknownNotEmpty(t *testing.T) {
	g := newRig(t)
	g.ops.err = errors.New("dial unix /var/run/docker.sock: no such file")
	_, err := g.v.Read(t.Context(), false)
	if err == nil || strings.Contains(err.Error(), "docker.sock") || !strings.Contains(err.Error(), "Status unknown") {
		t.Fatalf("%v", err)
	}
	if g.tm.count() != 0 {
		t.Fatal("a failed read left a timer")
	}
}

// ---- policy and secrets ----

func TestPolicyAdminReadsAndEveryoneElseIsDenied(t *testing.T) {
	g := newRig(t)
	raw := json.RawMessage(`{}`)
	admin := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Time{})
	if _, err := g.reg.Invoke(t.Context(), admin, "docker.inventory", raw, actions.Options{}); err != nil {
		t.Fatalf("admin session: %v", err)
	}
	if _, err := g.reg.Invoke(t.Context(), actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin), "docker.inventory", raw, actions.Options{}); err != nil {
		t.Fatalf("admin token: %v", err)
	}
	for name, a := range map[string]actions.Actor{
		"read token":  actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead),
		"write token": actions.TokenActor("t", actions.RoleAdmin, actions.ScopeWrite),
		"mcp":         actions.MCPActor("t", actions.RoleAdmin),
		"webhook":     actions.WebhookActor("h", "x"),
		"member":      actions.UserActor("2", actions.RoleAdmin, actions.ScopeWrite, time.Time{}),
	} {
		if _, err := g.reg.Invoke(t.Context(), a, "docker.inventory", raw, actions.Options{}); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestNoSecretReachesTheAnswer(t *testing.T) {
	g := newRig(t)
	const secret = "SENTINEL-s3cr3t"
	c := ctr(1, "web", "running", imgid("a"), sd("serverdock.instance", install), nil, nil)
	c.SD.Labels["serverdock.service"] = "99"
	g.ops.res.Containers = list(c)
	out, err := g.v.Read(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	for _, bad := range []string{"serverdock.instance", install, secret, "labels", "env"} {
		if strings.Contains(string(raw), `"`+bad) || strings.Contains(string(raw), bad+`"`) && bad == install {
			t.Errorf("the answer carries %q", bad)
		}
	}
}
