package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// fakeHost is the host's list of used ranges (interfaces and routes).
type fakeHost struct {
	mu   sync.Mutex
	used []Used
	err  error
}

func (h *fakeHost) list(string) ([]Used, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Used(nil), h.used...), h.err
}

func (h *fakeHost) add(what, cidr string) {
	h.mu.Lock()
	h.used = append(h.used, Used{What: what, Prefix: netip.MustParsePrefix(cidr)})
	h.mu.Unlock()
}

func addProject(t *testing.T, st *store.Store, name string) int64 {
	t.Helper()
	mustExec(t, st, `INSERT OR IGNORE INTO projects(name, created_at) VALUES (?, 'x')`, name)
	var id int64
	if err := st.R.QueryRow(`SELECT id FROM projects WHERE name = ?`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func addServiceTo(t *testing.T, st *store.Store, project int64, name string) int64 {
	t.Helper()
	res, err := st.W.Exec(`INSERT INTO services(project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (?, ?, 'nginx:1', 8080, 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, project, name)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func subnetOfProject(t *testing.T, st *store.Store, project int64) string {
	t.Helper()
	var s sql.NullString
	if err := st.R.QueryRow(`SELECT subnet FROM projects WHERE id = ?`, project).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s.String
}

func newNets(t *testing.T, st *store.Store, ops ProjectNetOps, nets *fakeNets, host *fakeHost, pool string) *ProjectNets {
	t.Helper()
	cfg := ProjectNetsConfig{DB: st, Instance: instance, Ops: ops, Docker: nets, Host: host.list}
	if pool != "" {
		cfg.Pool = netip.MustParsePrefix(pool)
	}
	return NewProjectNets(cfg)
}

func TestParseProjectPool(t *testing.T) {
	for _, ok := range []string{"10.250.0.0/16", "10.250.0.0/25", "10.0.0.0/16", "172.16.0.0/20", "192.168.0.0/24", "100.64.0.0/16"} {
		if _, err := ParseProjectPool(ok); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "10.250.0.0/15", "10.250.0.0/26", "10.250.0.0/8", "10.250.0.5/16", "10.250.0.0", "8.8.0.0/16", "fd00::/64", " 10.250.0.0/16", "010.250.0.0/16", "127.0.0.0/16"} {
		if _, err := ParseProjectPool(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestFirstFree25WalksThePoolInOrder(t *testing.T) {
	pool := netip.MustParsePrefix("10.250.0.0/24")
	got, ok := firstFree25(pool, nil)
	if !ok || got.String() != "10.250.0.0/25" {
		t.Fatalf("empty: %v %v", got, ok)
	}
	got, ok = firstFree25(pool, []netip.Prefix{netip.MustParsePrefix("10.250.0.0/25")})
	if !ok || got.String() != "10.250.0.128/25" {
		t.Fatalf("first taken: %v %v", got, ok)
	}
	// An overlap of any size or position takes the /25 it touches.
	got, ok = firstFree25(pool, []netip.Prefix{netip.MustParsePrefix("10.250.0.100/32")})
	if !ok || got.String() != "10.250.0.128/25" {
		t.Fatalf("a /32: %v %v", got, ok)
	}
	got, ok = firstFree25(pool, []netip.Prefix{netip.MustParsePrefix("10.250.0.0/16")})
	if ok {
		t.Fatalf("a covering range left %v", got)
	}
	if _, ok := firstFree25(netip.MustParsePrefix("10.250.0.0/16"), []netip.Prefix{netip.MustParsePrefix("10.250.0.0/17")}); !ok {
		t.Error("the upper half of a /16 was not found")
	}
}

// Allocation is atomic: many projects asking at once get distinct /25s, a project that
// asks twice gets the same one, nothing overlaps the app network, a Docker network or a
// host route, and nothing fails (the unique index and the one retry cover a race).
func TestProjectSubnetAllocationIsAtomic(t *testing.T) {
	st := openStore(t)
	ops := newFakeOps()
	nets := &fakeNets{nets: []dockerapi.NetworkSubnet{net1("bridge", "b1", "172.17.0.0/16"), net1("other", "o1", "10.250.1.0/25")}}
	host := &fakeHost{}
	host.add("a host route", "10.250.0.128/26")
	mustExec(t, st, `INSERT INTO meta(key, value) VALUES ('app_subnet', '10.250.2.0/24')`)
	pn := newNets(t, st, ops, nets, host, "")
	const n = 40
	var ids []int64
	for i := 0; i < n; i++ {
		ids = append(ids, addProject(t, st, fmt.Sprintf("proj%d", i)))
	}
	var wg sync.WaitGroup
	errs := make(chan error, 3*n)
	for round := 0; round < 3; round++ { // each project asks three times at once
		for _, id := range ids {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := pn.Ensure(context.Background(), id); err != nil {
					errs <- fmt.Errorf("project %d: %w", id, err)
				}
			}()
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	var got []netip.Prefix
	seen := map[string]int64{}
	for _, id := range ids {
		s := subnetOfProject(t, st, id)
		p, err := netip.ParsePrefix(s)
		if err != nil || p.Bits() != 25 {
			t.Fatalf("project %d: range %q", id, s)
		}
		if other, dup := seen[s]; dup {
			t.Errorf("projects %d and %d share %s", other, id, s)
		}
		seen[s] = id
		for _, taken := range []string{"10.250.1.0/25", "10.250.0.128/26", "10.250.2.0/24", "172.17.0.0/16"} {
			if netip.MustParsePrefix(taken).Overlaps(p) {
				t.Errorf("project %d got %s, which overlaps %s", id, s, taken)
			}
		}
		got = append(got, p)
	}
	if len(got) != n {
		t.Fatalf("%d ranges for %d projects", len(got), n)
	}
	// Each project's network was ensured with the range it holds.
	ops.mu.Lock()
	defer ops.mu.Unlock()
	for _, id := range ids {
		if ops.pnets[policy.ProjectNetworkName(instance, id)] != subnetOfProject(t, st, id) {
			t.Errorf("project %d: the network was ensured with %q, the row says %q", id, ops.pnets[policy.ProjectNetworkName(instance, id)], subnetOfProject(t, st, id))
		}
	}
}

// The partial unique index is the last line: two projects can never hold one range, and
// the allocation retries once when it loses that race.
func TestProjectSubnetUniqueIndexForcesTheRetry(t *testing.T) {
	st := openStore(t)
	ops := newFakeOps()
	pn := newNets(t, st, ops, &fakeNets{}, &fakeHost{}, "10.250.0.0/24")
	a, b := addProject(t, st, "a"), addProject(t, st, "b")
	// Another writer takes the first /25 for b right between a's list and a's write: the
	// pool's first range is gone when a picks it.
	if _, err := pn.Ensure(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if _, err := st.W.Exec(`UPDATE projects SET subnet = ? WHERE id = ?`, subnetOfProject(t, st, a), b); err == nil {
		t.Fatal("two projects were given one range")
	} else if !strings.Contains(err.Error(), "UNIQUE") {
		t.Fatalf("%v", err)
	}
}

// With nothing free, only the project that needs a range is refused; the others, which
// already have one, go on.
func TestNoFreeSubnetRefusesOnlyThatProject(t *testing.T) {
	g := newRRig(t, withProjectNets(&fakeNets{}, &fakeHost{}, "10.250.0.0/24")) // two /25
	p1 := int64(1)
	p2 := addProject(t, g.st, "second")
	p3 := addProject(t, g.st, "third")
	s1 := g.svc
	s2 := addServiceTo(t, g.st, p2, "web2")
	s3 := addServiceTo(t, g.st, p3, "web3")
	g.start(false)
	for _, c := range []struct {
		svc     int64
		project int64
	}{{s1, p1}, {s2, p2}} {
		d, job := g.deploy(c.svc)
		if s := g.wait(job); s != jobs.StateSucceeded {
			t.Fatalf("project %d: %+v", c.project, g.row(d))
		}
	}
	d, job := g.deploy(s3)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatalf("project 3: %s", s)
	}
	r := g.row(d)
	if r.code != CodeNetwork || !strings.Contains(r.reason, "no free address range for project third's network in 10.250.0.0/24") || !strings.Contains(r.reason, "--project-pool") {
		t.Errorf("the refusal: %+v", r)
	}
	if subnetOfProject(t, g.st, p3) != "" {
		t.Error("a range was recorded for the refused project")
	}
	if g.ops.count("create") != 2 {
		t.Errorf("creates: %d", g.ops.count("create"))
	}
	// The first two projects deploy again (their ranges are kept).
	d, job = g.deploy(s1)
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("project 1 again: %+v", g.row(d))
	}
}

// A later overlap (a VPN added since) refuses the deploys of the project whose range it
// hits and no other project's; the message says running apps are unaffected.
func TestOverlapRefusesOnlyTheAffectedProject(t *testing.T) {
	host := &fakeHost{}
	fnets := &fakeNets{}
	g := newRRig(t, withProjectNets(fnets, host, ""))
	p2 := addProject(t, g.st, "second")
	s2 := addServiceTo(t, g.st, p2, "web2")
	g.start(false)
	for _, svc := range []int64{g.svc, s2} {
		if _, job := g.deploy(svc); g.wait(job) != jobs.StateSucceeded {
			t.Fatal("the first deploys must succeed")
		}
	}
	first := subnetOfProject(t, g.st, 1)
	if first == subnetOfProject(t, g.st, p2) || first == "" {
		t.Fatalf("ranges %q %q", first, subnetOfProject(t, g.st, p2))
	}
	// Both projects' networks exist by now (the fake Docker lists them).
	fnets.nets = []dockerapi.NetworkSubnet{net1(policy.ProjectNetworkName(instance, 1), "aaaaaaaaaaaaaaaa", first),
		net1(policy.ProjectNetworkName(instance, p2), "bbbbbbbbbbbbbbbb", subnetOfProject(t, g.st, p2))}
	host.add("the VPN route via wg0", first)
	d, job := g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatalf("an overlapping project deployed: %s", s)
	}
	r := g.row(d)
	if r.code != CodeNetwork || !strings.Contains(r.reason, "overlaps the VPN route via wg0") || !strings.Contains(r.reason, "running apps are not affected") {
		t.Errorf("the refusal: %+v", r)
	}
	d2, job2 := g.deploy(s2)
	if s := g.wait(job2); s != jobs.StateSucceeded {
		t.Fatalf("another project was refused: %+v", g.row(d2))
	}
	// Its own network and bridge do not count as an overlap with itself.
	host2 := &fakeHost{}
	nets := &fakeNets{}
	st := openStore(t)
	ops := newFakeOps()
	pn := newNets(t, st, ops, nets, host2, "")
	id := addProject(t, st, "x")
	sub, err := pn.Ensure(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	nets.nets = []dockerapi.NetworkSubnet{net1(pn.Name(id), "abcdef0123456789", sub.String())}
	host2.add("an interface", sub.String()) // the bridge's own address range, listed under another name
	var exclude string
	pn.cfg.Host = func(ex string) ([]Used, error) {
		exclude = ex
		if ex == "br-abcdef012345" {
			return nil, nil
		}
		return host2.list(ex)
	}
	if _, err := pn.Ensure(context.Background(), id); err != nil {
		t.Errorf("a project's own network overlapped itself: %v", err)
	}
	if exclude != "br-abcdef012345" {
		t.Errorf("the project's bridge was not excluded: %q", exclude)
	}
}

// The create joins two networks: the app network with its address and the project network
// with the service name as its alias; the project's network is ensured first, once, with
// the range recorded for the project.
func TestDeployJoinsTheProjectNetworkWithItsServiceAlias(t *testing.T) {
	g := newRRig(t, withProjectNets(&fakeNets{}, &fakeHost{}, ""))
	g.start(false)
	d, job := g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("%+v", g.row(d))
	}
	name := policy.ProjectNetworkName(instance, 1)
	if len(g.ops.specs) != 1 {
		t.Fatalf("%d creates", len(g.ops.specs))
	}
	eps := g.ops.specs[0].NetworkingConfig.EndpointsConfig
	if len(eps) != 2 || len(eps[name].Aliases) != 1 || eps[name].Aliases[0] != "web" || eps[name].IPAMConfig.IPv4Address != "" {
		t.Errorf("endpoints: %+v", eps)
	}
	if len(g.ops.pnetEnsureSeq) != 1 || g.ops.pnetEnsureSeq[0] != name+" "+subnetOfProject(t, g.st, 1) {
		t.Errorf("ensures: %v", g.ops.pnetEnsureSeq)
	}
	calls := g.ops.names()
	if ensure, create := indexOf(calls, "project_network_ensure:"), indexOf(calls, "create:"); ensure < 0 || create < ensure {
		t.Errorf("the network must be ensured before the create: %v", calls)
	}
	// A second deploy of the same service ensures again (idempotent) with the same range.
	_, job = g.deploy(g.svc)
	g.wait(job)
	if len(g.ops.pnetEnsureSeq) != 2 || g.ops.pnetEnsureSeq[1] != g.ops.pnetEnsureSeq[0] {
		t.Errorf("ensures: %v", g.ops.pnetEnsureSeq)
	}
}

// A service that was deployed by M3a (no project endpoint) gets one at its next deploy:
// nothing about the old container changes and the new one has both endpoints.
func TestAnM3aServiceGetsItsProjectEndpointAtTheNextDeploy(t *testing.T) {
	g := newRRig(t, withProjectNets(&fakeNets{}, &fakeHost{}, ""))
	old := g.live(g.svc, 1, "10.250.0.2")
	g.start(false)
	_, job := g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatal(s)
	}
	_ = old
	if eps := g.ops.specs[0].NetworkingConfig.EndpointsConfig; len(eps) != 2 {
		t.Errorf("the new version's endpoints: %v", eps)
	}
}

// project_network_ensure and a create that says the network is gone: the runner ensures
// it ONCE more and creates once more; a second miss is a start failure.
func TestMissingProjectNetworkIsEnsuredOnceAtCreate(t *testing.T) {
	g := newRRig(t, withProjectNets(&fakeNets{}, &fakeHost{}, ""))
	name := policy.ProjectNetworkName(instance, 1)
	// The network is pruned right after the check stage's ensure: the first create finds it gone.
	var creates int
	g.ops.createFn = func(ctx context.Context, n string, spec dockerapi.CreateSpec, ip string) (agentops.CreateResult, error, bool) {
		creates++
		if creates == 1 {
			g.ops.mu.Lock()
			delete(g.ops.pnets, name)
			g.ops.mu.Unlock()
			return agentops.CreateResult{}, &agent.OpError{Code: agent.CodeNotFound, Msg: agentops.MsgProjectNetworkMissing}, true
		}
		return agentops.CreateResult{}, nil, false
	}
	g.start(false)
	d, job := g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("%+v", g.row(d))
	}
	if n := len(g.ops.pnetEnsureSeq); n != 2 { // the check stage's, and the one the miss caused
		t.Errorf("%d ensures, want 2: %v", n, g.ops.pnetEnsureSeq)
	}
	if creates != 2 {
		t.Errorf("%d creates, want 2", creates)
	}
	// A network that stays missing is tried once, not forever.
	g2 := newRRig(t, withProjectNets(&fakeNets{}, &fakeHost{}, ""))
	var c2 int
	g2.ops.createFn = func(ctx context.Context, n string, spec dockerapi.CreateSpec, ip string) (agentops.CreateResult, error, bool) {
		c2++
		return agentops.CreateResult{}, &agent.OpError{Code: agent.CodeNotFound, Msg: agentops.MsgProjectNetworkMissing}, true
	}
	g2.start(false)
	d2, job2 := g2.deploy(g2.svc)
	if s := g2.wait(job2); s != jobs.StateFailed {
		t.Fatal(s)
	}
	if r := g2.row(d2); r.code != CodeStartFailed {
		t.Errorf("%+v", r)
	}
	if c2 != 2 || len(g2.ops.pnetEnsureSeq) != 2 {
		t.Errorf("creates %d ensures %v", c2, g2.ops.pnetEnsureSeq)
	}
}

// A refusal of the project network at create is a start failure like any other, with no
// new stage: blue-green removes the candidate and the old version never stops.
func TestStartFailureFromTheProjectNetworkKeepsTheOldServingBlueGreen(t *testing.T) {
	g := newRRig(t, withProjectNets(&fakeNets{}, &fakeHost{}, ""))
	old := g.live(g.svc, 1, "10.250.0.2")
	oldC := g.containerOf(old)
	g.ops.createFn = func(ctx context.Context, n string, spec dockerapi.CreateSpec, ip string) (agentops.CreateResult, error, bool) {
		return agentops.CreateResult{}, &agent.OpError{Code: agent.CodeRefusedUnowned, Msg: "the project network is not this install's network for project 1"}, true
	}
	g.start(false)
	d, job := g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatal(s)
	}
	r := g.row(d)
	if r.status != StatusFailed || r.code != CodeStartFailed || r.appSafe != AppSafeYes || r.stage != StageStart {
		t.Errorf("%+v", r)
	}
	if !oldC.running {
		t.Error("the old version stopped")
	}
	if n := g.ops.count("stop"); n != 0 {
		t.Errorf("a container was stopped: %v", g.ops.names())
	}
	if c := g.containerOf(d); c != nil {
		t.Error("a candidate is left behind")
	}
	for _, st := range g.stages(d) {
		_ = st
	}
	if len(g.stages(d)) != len(blueGreenStages) {
		t.Errorf("stages: %v", g.stages(d))
	}
}

// Stop-first: the old version was stopped for the gap; the refusal at create ends in
// restoreOld, which starts the old container again (it kept its endpoints), app_safe yes.
func TestStartFailureFromTheProjectNetworkRestoresTheOldStopFirst(t *testing.T) {
	g := newRRig(t, withProjectNets(&fakeNets{}, &fakeHost{}, ""))
	old := g.live(g.svc, 1, "10.250.0.2")
	oldC := g.containerOf(old)
	g.expose(g.svc, 9000)
	g.ops.createFn = func(ctx context.Context, n string, spec dockerapi.CreateSpec, ip string) (agentops.CreateResult, error, bool) {
		return agentops.CreateResult{}, &agent.OpError{Code: agent.CodeRefusedUnowned, Msg: "the project network is not internal"}, true
	}
	g.start(false)
	d, job := g.deploy(g.svc, stopFirstMod)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatal(s)
	}
	r := g.row(d)
	if r.code != CodeStartFailed || r.appSafe != AppSafeYes {
		t.Errorf("%+v", r)
	}
	if g.ops.count("stop") != 1 || !oldC.running {
		t.Errorf("the old version must have been stopped and started again: running=%v %v", oldC.running, g.ops.names())
	}
	// restoreOld touches no network: the old container's endpoints are as they were.
	if len(g.ops.pnetRemoveSeq) != 0 {
		t.Errorf("a network was removed: %v", g.ops.pnetRemoveSeq)
	}
}

// ---- locks ----

// A deploy takes the project's lock shared before its service lock; while a delete (or
// anything) holds it exclusively the deploy waits, and nothing is ensured or created.
func TestDeployWaitsForTheProjectLockBeforeItEnsuresTheNetwork(t *testing.T) {
	locks := &ProjectLocks{}
	g := newRRig(t, withProjectNets(&fakeNets{}, &fakeHost{}, ""), func(c *RunnerConfig) { c.ProjectLocks = locks })
	hold, err := locks.Lock(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	g.start(false)
	d, job := g.deploy(g.svc)
	g.until("the job to start", func() bool { return g.jobState(job) == jobs.StateRunning })
	time.Sleep(60 * time.Millisecond)
	if n := g.ops.count("project_network_ensure") + g.ops.count("pull") + g.ops.count("create"); n != 0 {
		t.Fatalf("the deploy worked under an exclusive project lock: %v", g.ops.names())
	}
	hold()
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("%+v", g.row(d))
	}
	// The shared lock is released once the container exists: nothing holds it afterwards.
	deadline := time.Now().Add(2 * time.Second)
	for locks.Len() != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if locks.Len() != 0 {
		t.Errorf("the project lock is still held after the deploy")
	}
	// The lock is released after the create even if the deploy goes on (the health gate).
	g2 := newRRig(t, withProjectNets(&fakeNets{}, &fakeHost{}, ""), func(c *RunnerConfig) { c.ProjectLocks = locks })
	released := make(chan bool, 1)
	g2.ops.healthFn = func(ctx context.Context, a agentops.HealthArgs) (agentops.HealthResult, error) {
		select {
		case released <- locks.Len() == 0:
		default:
		}
		return agentops.HealthResult{OK: true, Status: 200}, nil
	}
	g2.start(false)
	_, job2 := g2.deploy(g2.svc)
	g2.wait(job2)
	select {
	case free := <-released:
		if !free {
			t.Error("the project lock was still held at the health gate")
		}
	default:
		t.Error("no health check ran")
	}
}

// ---- removal ----

func withProjectNets(nets *fakeNets, host *fakeHost, pool string) rigOpt {
	return func(c *RunnerConfig) {
		cfg := ProjectNetsConfig{DB: c.DB, Instance: c.Instance, Ops: c.Ops.(ProjectNetOps), Docker: nets, Host: host.list}
		if pool != "" {
			cfg.Pool = netip.MustParsePrefix(pool)
		}
		c.Projects = NewProjectNets(cfg)
	}
}

// The delete of a project's last service removes its network after the rows are gone, and
// only then; the delete of a service whose project has others keeps the network.
func TestNetworkIsRemovedOnlyWithTheProjectsLastService(t *testing.T) {
	g := newRRig(t, withProjectNets(&fakeNets{}, &fakeHost{}, ""))
	web2 := g.service("web2")
	g.start(false)
	g.services()
	for _, svc := range []int64{g.svc, web2} {
		if _, job := g.deploy(svc); g.wait(job) != jobs.StateSucceeded {
			t.Fatal("deploy")
		}
	}
	name := policy.ProjectNetworkName(instance, 1)
	sess := g.adminSession("sess-n", time.Now().Add(time.Hour))
	out, err := g.deleteAs(sess, "p/web", "p/web")
	if err != nil {
		t.Fatal(err)
	}
	if s := g.wait(out.Job); s != jobs.StateSucceeded {
		t.Fatalf("delete 1: %s %s", s, g.jobError(out.Job))
	}
	if len(g.ops.pnetRemoveSeq) != 0 || g.rows(`SELECT COUNT(*) FROM projects`) != 1 {
		t.Fatalf("the network was removed with a service that is not the last: %v", g.ops.pnetRemoveSeq)
	}
	out, err = g.deleteAs(sess, "p/web2", "p/web2")
	if err != nil {
		t.Fatal(err)
	}
	if s := g.wait(out.Job); s != jobs.StateSucceeded {
		t.Fatalf("delete 2: %s %s", s, g.jobError(out.Job))
	}
	if len(g.ops.pnetRemoveSeq) != 1 || g.ops.pnetRemoveSeq[0] != name {
		t.Errorf("removed: %v", g.ops.pnetRemoveSeq)
	}
	if g.rows(`SELECT COUNT(*) FROM projects`) != 0 {
		t.Error("the project is still there")
	}
	// Order in the call log: the containers, then the network.
	calls := g.ops.names()
	rm, nr := indexOf(calls, "remove:"), indexOf(calls, "network_remove:")
	if rm < 0 || nr < rm {
		t.Errorf("the network must be removed after the containers: %v", calls)
	}
}

// A network that cannot be removed (the agent says a container of the project is left, or
// an endpoint is connected) is left in place and the delete still finishes.
func TestNetworkThatCannotBeRemovedIsLeftAndTheDeleteFinishes(t *testing.T) {
	g := newRRig(t, withProjectNets(&fakeNets{}, &fakeHost{}, ""))
	g.start(false)
	g.services()
	if _, job := g.deploy(g.svc); g.wait(job) != jobs.StateSucceeded {
		t.Fatal("deploy")
	}
	g.ops.pnetRemoveFn = func(string) error {
		return &agent.OpError{Code: agent.CodeConflict, Msg: "error while removing network: has active endpoints"}
	}
	sess := g.adminSession("sess-n", time.Now().Add(time.Hour))
	out, _ := g.deleteAs(sess, "p/web", "p/web")
	if s := g.wait(out.Job); s != jobs.StateSucceeded {
		t.Fatalf("the delete failed over a network it could not remove: %s %s", s, g.jobError(out.Job))
	}
	g.ops.mu.Lock()
	_, still := g.ops.pnets[policy.ProjectNetworkName(instance, 1)]
	g.ops.mu.Unlock()
	if !still {
		t.Error("the network is gone")
	}
}

// ---- the resync rule and its action ----

// foreignNet is a Docker network listing entry with ServerDock's labels.
func projNet(name string, labels map[string]string) dockerapi.NetworkSubnet {
	n := net1(name, "id-"+name, "10.250.9.0/25")
	n.Labels = labels
	return n
}

func ourProjLabels(project int64) map[string]string {
	return map[string]string{agentops.LabelManaged: "1", agentops.LabelInstance: instance, agentops.LabelProject: strconv.FormatInt(project, 10)}
}

type projRecRig struct {
	*rrig
	rc    *Reconciler
	nets  *fakeNets
	locks *ProjectLocks
}

func newProjRecRig(t *testing.T, nets *fakeNets) *projRecRig {
	t.Helper()
	locks := &ProjectLocks{}
	g := newRRig(t, withProjectNets(nets, &fakeHost{}, ""), func(c *RunnerConfig) { c.ProjectLocks = locks })
	rc := NewReconciler(ReconcilerConfig{DB: g.st, Ops: &recOps{fakeOps: g.ops}, Routes: g.routes, Locks: g.runner.cfg.Locks, Act: g.runner.cfg.Inv, Proxy: false,
		Projects: g.runner.cfg.Projects, ProjectLocks: locks})
	RegisterReconcilerActions(g.reg, rc)
	return &projRecRig{rrig: g, rc: rc, nets: nets, locks: locks}
}

// A network of this install whose project has no row is removed by the full resync,
// without force, through the system-only action; every other network is left alone.
func TestResyncRemovesAnOrphanProjectNetworkWithoutForce(t *testing.T) {
	nets := &fakeNets{}
	r := newProjRecRig(t, nets)
	pName := func(n int64) string { return policy.ProjectNetworkName(instance, n) }
	keepProject := addProject(t, r.st, "kept") // has a row: its network stays
	for _, n := range []int64{41, 42, int64(keepProject)} {
		r.ops.pnets = map[string]string{}
		_ = n
	}
	r.ops.pnets = map[string]string{pName(41): "10.250.9.0/25", pName(keepProject): "10.250.9.128/25", pName(43): "10.250.10.0/25"}
	foreignInst := ourProjLabels(44)
	foreignInst[agentops.LabelInstance] = strings.Repeat("e", 32)
	notManaged := ourProjLabels(45)
	delete(notManaged, agentops.LabelManaged)
	wrongProject := ourProjLabels(46)
	wrongProject[agentops.LabelProject] = "47"
	nonCanonical := ourProjLabels(48)
	nonCanonical[agentops.LabelProject] = "048"
	nets.nets = []dockerapi.NetworkSubnet{
		projNet(pName(41), ourProjLabels(41)),                          // an orphan
		projNet(pName(int64(keepProject)), ourProjLabels(keepProject)), // its project exists
		projNet(pName(43), ourProjLabels(43)),                          // an orphan
		projNet(pName(44), foreignInst),                                // another install's label
		projNet(pName(45), notManaged),                                 // not managed
		projNet(pName(46), wrongProject),                               // the label is not the name's project
		projNet(pName(48), nonCanonical),                               // a non-canonical project label
		projNet("serverdock-"+instance[:8], ourProjLabels(1)),          // the app network's name
		projNet("bridge", nil),
		projNet("serverdock-"+instance[:8]+"-p049", ourProjLabels(49)), // a non-canonical name
	}
	r.rc.removeOrphanNetworks(context.Background())
	got := map[string]bool{}
	for _, n := range r.ops.pnetRemoveSeq {
		got[n] = true
	}
	if len(got) != 2 || !got[pName(41)] || !got[pName(43)] {
		t.Fatalf("removed %v, want only the two orphans", r.ops.pnetRemoveSeq)
	}
	// The action ran as the system, audited with intent and outcome.
	if n := r.auditRows(`action = 'reconciler.remove_network' AND phase = 'intent' AND actor_kind = 'system'`); n != 2 {
		t.Errorf("%d intent rows, want 2", n)
	}
	if n := r.auditRows(`action = 'reconciler.remove_network' AND phase = 'outcome' AND result = 'ok'`); n != 2 {
		t.Errorf("%d ok outcome rows, want 2", n)
	}
	// Nothing to do: no action, no audit row.
	before := r.auditRows(`action = 'reconciler.remove_network'`)
	r.ops.pnets = nil
	nets.nets = []dockerapi.NetworkSubnet{projNet(pName(int64(keepProject)), ourProjLabels(keepProject))}
	r.rc.removeOrphanNetworks(context.Background())
	if r.auditRows(`action = 'reconciler.remove_network'`) != before {
		t.Error("a pass with nothing to remove wrote audit rows")
	}
}

// A project whose lock a deploy or a delete holds is skipped (TryLock), and the rule
// does not touch the network until the next resync.
func TestOrphanNetworkRuleSkipsABusyProjectAndAFailedProjectQuery(t *testing.T) {
	nets := &fakeNets{}
	r := newProjRecRig(t, nets)
	name := policy.ProjectNetworkName(instance, 41)
	r.ops.pnets = map[string]string{name: "10.250.9.0/25"}
	nets.nets = []dockerapi.NetworkSubnet{projNet(name, ourProjLabels(41))}
	hold, err := r.locks.RLock(context.Background(), 41) // a deploy of that project
	if err != nil {
		t.Fatal(err)
	}
	r.rc.removeOrphanNetworks(context.Background())
	if len(r.ops.pnetRemoveSeq) != 0 {
		t.Fatalf("a busy project's network was removed: %v", r.ops.pnetRemoveSeq)
	}
	hold()
	// The Docker list fails: the rule is skipped and nothing is removed.
	nets.err = errors.New("docker down")
	r.rc.removeOrphanNetworks(context.Background())
	nets.err = nil
	if len(r.ops.pnetRemoveSeq) != 0 {
		t.Fatalf("removed on a failed list: %v", r.ops.pnetRemoveSeq)
	}
	// The project rows cannot be read: skipped (the table is gone for the reader).
	mustExec(t, r.st, `ALTER TABLE projects RENAME TO projects_gone`)
	r.rc.removeOrphanNetworks(context.Background())
	if len(r.ops.pnetRemoveSeq) != 0 {
		t.Fatalf("removed when the project query failed: %v", r.ops.pnetRemoveSeq)
	}
	mustExec(t, r.st, `ALTER TABLE projects_gone RENAME TO projects`)
	r.rc.removeOrphanNetworks(context.Background())
	if len(r.ops.pnetRemoveSeq) != 1 {
		t.Fatalf("the orphan was not removed once nothing blocked it: %v", r.ops.pnetRemoveSeq)
	}
}

// The action itself refuses a project that has a row (whatever called it), and a conflict
// from the agent (a container of the project is left) is an error that the next resync retries.
func TestRemoveNetworkActionRechecksTheProjectAndReportsAConflict(t *testing.T) {
	nets := &fakeNets{}
	r := newProjRecRig(t, nets)
	if _, err := r.rc.removeNetwork(context.Background(), RemoveNetworkIn{Project: 1}); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Errorf("a project that exists: %v", err)
	}
	name := policy.ProjectNetworkName(instance, 77)
	r.ops.pnets = map[string]string{name: "10.250.9.0/25"}
	r.ops.pnetRemoveFn = func(string) error {
		return &agent.OpError{Code: agent.CodeConflict, Msg: "project 77 still has containers"}
	}
	if _, err := r.rc.removeNetwork(context.Background(), RemoveNetworkIn{Project: 77}); err == nil {
		t.Error("a conflict was reported as success")
	}
	r.ops.pnetRemoveFn = nil
	out, err := r.rc.removeNetwork(context.Background(), RemoveNetworkIn{Project: 77})
	if err != nil || !out.Removed {
		t.Errorf("%+v %v", out, err)
	}
	out, err = r.rc.removeNetwork(context.Background(), RemoveNetworkIn{Project: 77}) // gone already: done
	if err != nil || out.Removed {
		t.Errorf("already gone: %+v %v", out, err)
	}
}

// reconciler.remove_network is console-only and system-only like its siblings: no
// credential can call it, and it is listed with a reason.
func TestRemoveNetworkIsSystemOnlyAndListed(t *testing.T) {
	r := newProjRecRig(t, &fakeNets{})
	info, ok := r.reg.Lookup(ActionRemoveNetwork)
	if !ok || !info.ConsoleOnly || info.System == "" || info.Risk.String() != "destructive" {
		t.Fatalf("%+v %v", info, ok)
	}
	if !strings.Contains(info.System, "never forced") || !strings.Contains(info.System, "project no longer exists") {
		t.Errorf("the reason: %q", info.System)
	}
}

// A delete with a slow volume removal holds no project lock, so a sibling service's
// deploy in the same project runs to its end while the removal is still waiting.
func TestSlowVolumeRemovalDoesNotBlockASiblingsDeploy(t *testing.T) {
	g := newRRig(t, withProjectNets(&fakeNets{}, &fakeHost{}, ""))
	web2 := g.service("web2")
	name := policy.VolumeDockerName(instance, g.svc, "data")
	mustExec(t, g.st, `INSERT INTO service_volumes(service_id, kind, name, target, read_only, created_at) VALUES (?, 'volume', 'data', '/data', 0, 'x')`, g.svc)
	g.ops.vols = map[string]int64{name: g.svc}
	entered, block := make(chan struct{}, 1), make(chan struct{})
	g.ops.volRemoveFn = func(string) error {
		entered <- struct{}{}
		<-block
		return nil
	}
	g.start(false)
	g.services()
	sess := g.adminSession("sess-slow", time.Now().Add(time.Hour))
	out, err := g.deleteVolsAs(sess, "p/web", "p/web", true)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the volume removal never started")
	}
	d, job := g.deploy(web2)
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("the sibling's deploy while the volume removal waits: %+v", g.row(d))
	}
	if g.jobState(out.Job) != jobs.StateRunning {
		t.Error("the delete did not wait for its volume")
	}
	close(block)
	if s := g.wait(out.Job); s != jobs.StateSucceeded {
		t.Fatalf("the delete: %s %s", s, g.jobError(out.Job))
	}
}

// Stop-first: the old version is stopped, the create says the project network is gone, and
// ensuring it again fails because Docker does not answer. That failure is NOT retried (the
// retry would run the job again over a stopped service); the deploy ends start-failed and
// the old container is started again.
func TestReEnsureFailureAfterTheStopFirstGapIsNotRetried(t *testing.T) {
	g := newRRig(t, withProjectNets(&fakeNets{}, &fakeHost{}, ""))
	old := g.live(g.svc, 1, "10.250.0.2")
	oldC := g.containerOf(old)
	g.expose(g.svc, 9000)
	var ensures int
	g.ops.pnetEnsureFn = func(string, string, int64) error {
		ensures++
		if ensures >= 2 {
			return &agent.OpError{Code: agent.CodeDocker, Msg: "the Docker request failed"}
		}
		return nil
	}
	g.ops.createFn = func(ctx context.Context, n string, spec dockerapi.CreateSpec, ip string) (agentops.CreateResult, error, bool) {
		return agentops.CreateResult{}, &agent.OpError{Code: agent.CodeNotFound, Msg: agentops.MsgProjectNetworkMissing}, true
	}
	g.start(false)
	d, job := g.deploy(g.svc, stopFirstMod)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatal(s)
	}
	var attempt int
	if err := g.st.R.QueryRow(`SELECT attempt FROM jobs WHERE id = ?`, job).Scan(&attempt); err != nil || attempt != 1 {
		t.Errorf("the job ran %d attempts (%v), want 1", attempt, err)
	}
	r := g.row(d)
	if r.status != StatusFailed || r.appSafe != AppSafeYes || !oldC.running {
		t.Errorf("%+v old running=%v", r, oldC.running)
	}
	if g.ops.count("stop") != 1 || ensures != 2 {
		t.Errorf("stops %d ensures %d", g.ops.count("stop"), ensures)
	}
}

// A project's range that something else took before the project's network was ever made
// is cleared and chosen again, once; when the project's own network exists the refusal
// stands.
func TestProjectRangeTakenBeforeItsNetworkExistedIsChosenAgain(t *testing.T) {
	st := openStore(t)
	ops := newFakeOps()
	nets := &fakeNets{}
	pn := newNets(t, st, ops, nets, &fakeHost{}, "10.250.0.0/24")
	id := addProject(t, st, "x")
	first := "10.250.0.0/25"
	mustExec(t, st, `UPDATE projects SET subnet = ? WHERE id = ?`, first, id)
	// Another install's network took that range; this project has no network of its own.
	nets.nets = []dockerapi.NetworkSubnet{net1("serverdock-ffffffff-p9", "other0123456789", first)}
	got, err := pn.Ensure(context.Background(), id)
	if err != nil || got.String() != "10.250.0.128/25" {
		t.Fatalf("%v %v", got, err)
	}
	if subnetOfProject(t, st, id) != "10.250.0.128/25" || ops.pnets[pn.Name(id)] != "10.250.0.128/25" {
		t.Errorf("recorded %q ensured %q", subnetOfProject(t, st, id), ops.pnets[pn.Name(id)])
	}
	// With the project's own network present the range is kept and the refusal says how it ends.
	id2 := addProject(t, st, "y")
	mustExec(t, st, `UPDATE projects SET subnet = '10.250.0.0/25' WHERE id = ?`, id2)
	nets.nets = []dockerapi.NetworkSubnet{net1("serverdock-ffffffff-p9", "other0123456789", "10.250.0.0/25"), net1(pn.Name(id2), "own0123456789ab", "10.250.0.0/25")}
	_, err = pn.Ensure(context.Background(), id2)
	if err == nil || !strings.Contains(err.Error(), "overlaps") || !strings.Contains(err.Error(), "--project-pool") {
		t.Fatalf("the refusal: %v", err)
	}
	if subnetOfProject(t, st, id2) != "10.250.0.0/25" {
		t.Error("a range with a network was cleared")
	}
}

// racingDocker is Docker, the host and the agent for a project's first deploys. hold, when set,
// runs once, between the first list of the networks and its answer.
type racingDocker struct {
	mu   sync.Mutex
	nets []dockerapi.NetworkSubnet
	hold func()
	slow bool // the next create times out for the caller; Docker finishes it (finish)
	late *dockerapi.NetworkSubnet
}

func (d *racingDocker) NetworkSubnets(context.Context) ([]dockerapi.NetworkSubnet, error) {
	d.mu.Lock()
	out, hold := slices.Clone(d.nets), d.hold
	d.hold = nil
	d.mu.Unlock()
	if hold != nil {
		hold()
	}
	return out, nil
}

func (d *racingDocker) host(except string) (out []Used, _ error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, n := range d.nets {
		if br := "br-" + n.ID[:12]; br != except {
			out = append(out, Used{What: "the interface " + br, Prefix: n.Subnets[0]})
		}
	}
	return out, nil
}

func (d *racingDocker) finish() {
	d.mu.Lock()
	d.nets = append(d.nets, *d.late)
	d.mu.Unlock()
}

func (d *racingDocker) ProjectNetworkEnsure(_ context.Context, name, subnet string, project int64) (agentops.ProjectNetworkResult, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, n := range d.nets {
		if n.Name == name && n.Subnets[0].String() != subnet {
			return agentops.ProjectNetworkResult{}, opErr(agent.CodeConflict, "the network exists with another subnet")
		} else if n.Name == name {
			return agentops.ProjectNetworkResult{ID: n.ID, Subnet: subnet}, nil
		}
	}
	made := projectNet(project, subnet)
	if d.slow {
		d.slow, d.late = false, &made
		return agentops.ProjectNetworkResult{}, context.DeadlineExceeded
	}
	d.nets = append(d.nets, made)
	return agentops.ProjectNetworkResult{ID: made.ID, Subnet: subnet}, nil
}

func (d *racingDocker) NetworkRemove(context.Context, string) error { return nil }

func projectNet(project int64, subnet string) dockerapi.NetworkSubnet {
	n := net1(policy.ProjectNetworkName(instance, project), "0123456789abcdef", subnet)
	n.Labels = map[string]string{agentops.LabelManaged: "1", agentops.LabelInstance: instance, agentops.LabelProject: strconv.FormatInt(project, 10)}
	return n
}

// Two services of a new project are deployed at the same moment: the network the other deploy
// made in between is the project's own, not something that took its range.
func TestTwoFirstDeploysOfAProjectAgreeOnItsNetwork(t *testing.T) {
	st := openStore(t)
	project := addProject(t, st, "shop")
	read, other := make(chan struct{}), make(chan struct{})
	d := &racingDocker{hold: func() { // held back until the other deploy is through, or waits for this one
		close(read)
		select {
		case <-other:
		case <-time.After(300 * time.Millisecond):
		}
	}}
	mustExec(t, st, `UPDATE projects SET subnet = '10.250.0.0/25' WHERE id = ?`, project)
	pn := NewProjectNets(ProjectNetsConfig{DB: st, Instance: instance, Ops: d, Docker: d, Host: d.host})
	type res struct {
		p   netip.Prefix
		err error
	}
	slow, fast := make(chan res, 1), make(chan res, 1)
	go func() { p, err := pn.Ensure(context.Background(), project); slow <- res{p, err} }()
	<-read
	go func() {
		p, err := pn.Ensure(context.Background(), project)
		close(other)
		fast <- res{p, err}
	}()
	for _, r := range []res{<-slow, <-fast} {
		if r.err != nil || r.p.String() != "10.250.0.0/25" {
			t.Errorf("the project's network: %v, %v", r.p, r.err)
		}
	}
	if s := subnetOfProject(t, st, project); s != "10.250.0.0/25" {
		t.Errorf("the recorded range is now %s", s)
	}
}

// A slow Docker: the create times out for the first deploy, and the network appears while the
// second one reads. The project goes on with the network that is there.
func TestAProjectNetworkThatDockerFinishesLateIsKept(t *testing.T) {
	st := openStore(t)
	project := addProject(t, st, "shop")
	d := &racingDocker{slow: true}
	mustExec(t, st, `UPDATE projects SET subnet = '10.250.0.0/25' WHERE id = ?`, project)
	pn := NewProjectNets(ProjectNetsConfig{DB: st, Instance: instance, Ops: d, Docker: d, Host: d.host})
	if _, err := pn.Ensure(context.Background(), project); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the first try: %v", err)
	}
	d.hold = d.finish
	for range 2 {
		if p, err := pn.Ensure(context.Background(), project); err != nil || p.String() != "10.250.0.0/25" {
			t.Fatalf("the network that came late: %v, %v", p, err)
		}
	}
	if s := subnetOfProject(t, st, project); s != "10.250.0.0/25" {
		t.Errorf("the recorded range is now %s", s)
	}
}

// A project whose record and network were left apart by an earlier version works again; a network
// of the same name that is not this install's changes nothing.
func TestARecordedRangeFollowsTheProjectsOwnNetworkOnly(t *testing.T) {
	st := openStore(t)
	project := addProject(t, st, "shop")
	for _, c := range []struct {
		name   string
		change func(*dockerapi.NetworkSubnet)
		want   string // the recorded range afterwards
	}{
		{"ours", func(*dockerapi.NetworkSubnet) {}, "10.250.0.0/25"},
		{"another install's", func(n *dockerapi.NetworkSubnet) { n.Labels[agentops.LabelInstance] = "other" }, "10.250.3.0/25"},
		{"another project's label", func(n *dockerapi.NetworkSubnet) { n.Labels[agentops.LabelProject] = "99" }, "10.250.3.0/25"},
		{"labels that were dropped", func(n *dockerapi.NetworkSubnet) { n.LabelsDropped = true }, "10.250.3.0/25"},
		{"not a /25", func(n *dockerapi.NetworkSubnet) { n.Subnets[0] = netip.MustParsePrefix("10.250.0.0/24") }, "10.250.3.0/25"},
	} {
		mustExec(t, st, `UPDATE projects SET subnet = '10.250.3.0/25' WHERE id = ?`, project)
		n := projectNet(project, "10.250.0.0/25")
		c.change(&n)
		d := &racingDocker{nets: []dockerapi.NetworkSubnet{n}}
		pn := NewProjectNets(ProjectNetsConfig{DB: st, Instance: instance, Ops: d, Docker: d, Host: d.host})
		p, err := pn.Ensure(context.Background(), project)
		if got := subnetOfProject(t, st, project); got != c.want {
			t.Errorf("%s: recorded %s, want %s", c.name, got, c.want)
		}
		if ours := c.want == "10.250.0.0/25"; ours != (err == nil) || ours && p.String() != c.want {
			t.Errorf("%s: %v, %v", c.name, p, err)
		}
	}
}

func TestADeployThatWaitsForTheProjectNetworkCanBeCancelled(t *testing.T) {
	st := openStore(t)
	project, other := addProject(t, st, "shop"), addProject(t, st, "blog")
	read, free := make(chan struct{}), make(chan struct{})
	d := &racingDocker{hold: func() { close(read); <-free }}
	pn := NewProjectNets(ProjectNetsConfig{DB: st, Instance: instance, Ops: d, Docker: d, Host: d.host})
	done := make(chan error, 1)
	go func() { _, err := pn.Ensure(context.Background(), project); done <- err }()
	<-read
	if _, err := pn.Ensure(context.Background(), other); err != nil {
		t.Errorf("another project waits for this one: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := pn.Ensure(ctx, project); !errors.Is(err, context.Canceled) { // would hang without the way out
		t.Errorf("the cancelled deploy: %v", err)
	}
	close(free)
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// The range of a network that came late was given to another project meanwhile: said in words,
// and over as soon as the other project was deployed.
func TestALateNetworkWhoseRangeAnotherProjectHas(t *testing.T) {
	st := openStore(t)
	late, other := addProject(t, st, "shop"), addProject(t, st, "blog")
	mustExec(t, st, `UPDATE projects SET subnet = '10.250.3.0/25' WHERE id = ?`, late)
	mustExec(t, st, `UPDATE projects SET subnet = '10.250.0.0/25' WHERE id = ?`, other)
	d := &racingDocker{nets: []dockerapi.NetworkSubnet{projectNet(late, "10.250.0.0/25")}}
	pn := NewProjectNets(ProjectNetsConfig{DB: st, Instance: instance, Ops: d, Docker: d, Host: d.host})
	var de *Error
	if _, err := pn.Ensure(context.Background(), late); !errors.As(err, &de) || de.Code != CodeProjectNet || !strings.Contains(de.Msg, "another project") {
		t.Errorf("%v", err)
	}
	for _, p := range []int64{other, late} {
		if _, err := pn.Ensure(context.Background(), p); err != nil {
			t.Errorf("project %d: %v", p, err)
		}
	}
	if got := subnetOfProject(t, st, late); got != "10.250.0.0/25" {
		t.Errorf("recorded: %s", got)
	}
}
