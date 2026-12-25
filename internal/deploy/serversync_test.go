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
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub/hubtest"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

// fakeBox is the Docker host behind a fake enrolled agent: a container list the sync reads
// and an ordered log of every mutating or route op it receives.
type fakeBox struct {
	mu         sync.Mutex
	instance   string
	caps       []string
	noInfo     bool // an agent older than M10b
	list       []fakeCtr
	log        []string
	infoCalls  int
	listBlock  chan struct{} // a container_list waits for it to be closed, when set
	listing    atomic.Int32
	applyCount int
	failList   error // container_list answers this, when set
	applies    []agentops.ApplyArgs
	extra      map[string]agent.Handler // more ops than the box has
	trusted    bool                     // cert_status says every asked host has a trusted certificate

	// The renewal ops (plan 0033): the agent's own identity files behind them, an identity_csr that
	// waits for csrBlock, and an identity_install that fails with installErr.
	renewer    func() *agent.Renewer
	csrBlock   chan struct{}
	installErr error
	// installBlock makes identity_install wait (a timeout on the hub's side).
	installBlock chan struct{}
}

type fakeCtr struct {
	id            string
	svc, dep, att int64
	state         string                 // running or exited
	vols          []agentops.StateVolume // said when asked
}

func ctrID(n int) string { return strings.Repeat(strconv.Itoa(n%10), 63) + string(rune('a'+n/10)) }

func (b *fakeBox) note(s string) { b.mu.Lock(); b.log = append(b.log, s); b.mu.Unlock() }

func (b *fakeBox) ops() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.log)
}

func (b *fakeBox) indexOf(prefix string) int {
	for i, s := range b.ops() {
		if strings.HasPrefix(s, prefix) {
			return i
		}
	}
	return -1
}

func (b *fakeBox) find(id string) *fakeCtr {
	for i := range b.list {
		if b.list[i].id == id {
			return &b.list[i]
		}
	}
	return nil
}

func (b *fakeBox) handlers() map[string]agent.Handler {
	h := map[string]agent.Handler{
		agent.OpNetworkEnsure: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			b.note("network_ensure")
			return agentops.NetworkResult{ID: "n1", Subnet: "10.77.1.0/24", Gateway: "10.77.1.1"}, nil
		},
		agent.OpContainerList: func(ctx context.Context, _ json.RawMessage, _ *agent.Out) (any, error) {
			b.note("list")
			b.mu.Lock()
			fl := b.failList
			b.mu.Unlock()
			if fl != nil {
				return nil, &agent.OpError{Code: agent.CodeDocker, Msg: fl.Error()}
			}
			b.listing.Add(1)
			defer b.listing.Add(-1)
			b.mu.Lock()
			blk := b.listBlock
			b.mu.Unlock()
			if blk != nil {
				select {
				case <-blk:
				case <-ctx.Done():
				}
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			out := agentops.ListResult{Containers: []agentops.ListedContainer{}}
			for _, c := range b.list {
				out.Containers = append(out.Containers, agentops.ListedContainer{ID: c.id, State: c.state, ImageID: "sha256:" + strings.Repeat("e", 64),
					IP: "10.77.1.5", ConfiguredIP: "10.77.1.5",
					Labels: agentops.ListedLabels{Project: "1", Service: fmt.Sprint(c.svc), Deploy: fmt.Sprint(c.dep), Attempt: fmt.Sprint(c.att)}})
			}
			return out, nil
		},
		agent.OpContainerInspect: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			var a agentops.InspectArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return nil, err
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			c := b.find(a.ID)
			if c == nil {
				return nil, &agent.OpError{Code: agent.CodeNotFound, Msg: "no such container"}
			}
			var vols []agentops.StateVolume
			if a.Volumes {
				vols = c.vols
			}
			return agentops.ContainerState{Volumes: vols, ID: c.id, State: c.state, Running: c.state == "running", ConfiguredIP: "10.77.1.5", IP: ifRunning(c.state, "10.77.1.5"),
				ImageID: "sha256:" + strings.Repeat("e", 64), Owned: true,
				Labels: map[string]string{agentops.LabelService: fmt.Sprint(c.svc), agentops.LabelDeploy: fmt.Sprint(c.dep), agentops.LabelAttempt: fmt.Sprint(c.att)}}, nil
		},
		agent.OpContainerStop: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			var a agentops.GraceArgs
			_ = json.Unmarshal(raw, &a)
			b.note("stop:" + a.ID[:4] + fmt.Sprintf(":g%d", a.Grace))
			b.mu.Lock()
			if c := b.find(a.ID); c != nil {
				c.state = "exited"
			}
			b.mu.Unlock()
			return agentops.Empty{}, nil
		},
		agent.OpContainerRemove: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			var a agentops.IDArgs
			_ = json.Unmarshal(raw, &a)
			b.note("remove:" + a.ID[:4])
			b.mu.Lock()
			for i := range b.list {
				if b.list[i].id == a.ID {
					b.list = append(b.list[:i], b.list[i+1:]...)
					break
				}
			}
			b.mu.Unlock()
			return agentops.Empty{}, nil
		},
		agent.OpContainerStart: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			var a agentops.IDArgs
			_ = json.Unmarshal(raw, &a)
			b.note("start:" + a.ID[:4])
			b.mu.Lock()
			if c := b.find(a.ID); c != nil {
				c.state = "running"
			}
			b.mu.Unlock()
			return agentops.Empty{}, nil
		},
		agent.OpCertStatus: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			var a agentops.CertStatusArgs
			_ = json.Unmarshal(raw, &a)
			b.note("cert_status")
			b.mu.Lock()
			defer b.mu.Unlock()
			out := agentops.CertStatusResult{}
			for _, h := range a.Hosts {
				st := agentops.HostCertStatus{Host: h, Source: "none"}
				// The real proxy drops a paused name's certificate from memory: not present.
				paused := len(b.applies) > 0 && slices.ContainsFunc(b.applies[len(b.applies)-1].Domains,
					func(d agentops.DomainSpec) bool { return d.Host == h && d.Paused })
				if b.trusted && !paused {
					st.Source, st.Present, st.Trusted = "managed", true, true
				}
				out.Hosts = append(out.Hosts, st)
			}
			return out, nil
		},
		agent.OpProxyApply: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			b.note("proxy_apply")
			var a agentops.ApplyArgs
			_ = json.Unmarshal(raw, &a)
			b.mu.Lock()
			b.applyCount++
			b.applies = append(b.applies, a)
			b.mu.Unlock()
			return agentops.ApplyResult{Applied: true}, nil
		},
	}
	if b.renewer != nil {
		h[agent.OpIdentityCSR] = func(ctx context.Context, _ json.RawMessage, _ *agent.Out) (any, error) {
			b.note("identity_csr")
			if blk := b.csrBlock; blk != nil {
				select {
				case <-blk:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			csr, err := b.renewer().NewCSR()
			if err != nil {
				return nil, &agent.OpError{Code: agent.CodeInvalid, Msg: err.Error()}
			}
			return agent.IdentityCSRResult{CSR: csr}, nil
		}
		h[agent.OpIdentityInstall] = func(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			b.note("identity_install")
			if blk := b.installBlock; blk != nil {
				select {
				case <-blk:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			var a agent.IdentityInstallArgs
			if err := agent.DecodeArgs(raw, &a); err != nil {
				return nil, err
			}
			if b.installErr != nil {
				return nil, &agent.OpError{Code: agent.CodeInvalid, Msg: b.installErr.Error()}
			}
			if err := b.renewer().Install(a.Certificate, a.CA); err != nil {
				return nil, &agent.OpError{Code: agent.CodeInvalid, Msg: err.Error()}
			}
			return agent.IdentityInstallResult{OK: true}, nil
		}
	}
	if !b.noInfo {
		inst := b.instance
		if inst == "" {
			inst = hubtest.Instance
		}
		caps := b.caps
		if caps == nil {
			caps = []string{agent.CapDeploy, agent.CapProxy}
		}
		info := hubtest.InfoHandler(inst, caps...)
		h[agent.OpServerInfo] = func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
			b.note("server_info")
			b.mu.Lock()
			b.infoCalls++
			b.mu.Unlock()
			r, err := info(ctx, raw, out)
			if err != nil {
				return nil, err
			}
			res := r.(agent.ServerInfoResult)
			res.AppSubnet = ""
			res.Proxy.On = slices.Contains(caps, agent.CapProxy)
			if res.Proxy.On {
				res.Proxy.HTTP, res.Proxy.HTTPS = ":80", ":443"
			}
			return res, nil
		}
	}
	for op, f := range b.extra {
		h[op] = f
	}
	return h
}

func ifRunning(state, ip string) string {
	if state == "running" {
		return ip
	}
	return ""
}

type syncRig struct {
	*hubtest.Env
	ss  *ServerSync
	res *Resolver
	box *fakeBox
	// agent is the one start made last. A test that lets it connect again stops it first: two
	// agents with one identity replace each other's session for ever.
	agent *hubtest.Agent

	mu        sync.Mutex
	raised    []alerts.Alert
	resolved  []string
	queuedOff []string
}

func (g *syncRig) alertKinds() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, a := range g.raised {
		out = append(out, a.Kind)
	}
	return out
}

func newSyncRig(t *testing.T) *syncRig { return newSyncRigOpt(t, true) }

// newSyncRigOpt is newSyncRig; with run false the hub's hooks do nothing, so a connected agent is
// a bare session (the heap test's baseline).
func newSyncRigOpt(t *testing.T, run bool) *syncRig {
	t.Helper()
	g := &syncRig{box: &fakeBox{}}
	var ss atomic.Pointer[ServerSync]
	g.Env = hubtest.New(t, hub.WithHooks(hub.Hooks{
		OnAttach: func(ctx context.Context, s *hub.Session) {
			if p := ss.Load(); p != nil {
				p.OnAttach(ctx, s)
			}
		},
		OnDetach: func(s *hub.Session) {
			if p := ss.Load(); p != nil {
				p.OnDetach(s)
			}
		},
	}))
	g.res = NewResolver(ResolverConfig{Hub: g.Hub, Servers: g.Reg, SyncWait: 5 * time.Second})
	g.ss = NewServerSync(SyncConfig{DB: g.DB, Servers: g.Reg, Resolver: g.res, Locks: &ServiceLocks{}, Slot: g.Hub.SyncSlot,
		Raise:   func(a alerts.Alert) { g.mu.Lock(); g.raised = append(g.raised, a); g.mu.Unlock() },
		Resolve: func(k string) { g.mu.Lock(); g.resolved = append(g.resolved, k); g.mu.Unlock() },
		QueueOffline: func(_ context.Context, s string) error {
			g.mu.Lock()
			g.queuedOff = append(g.queuedOff, s)
			g.mu.Unlock()
			return nil
		}})
	if run {
		ss.Store(g.ss)
	}
	return g
}

// start enrolls web1 with the box and waits for its sync to finish.
func (g *syncRig) start(t *testing.T, name string) *hub.Session {
	t.Helper()
	g.agent = g.EnrolledAgent(t, name, g.box.handlers(), nil)
	s := g.WaitSession(t, name, 0)
	select {
	case <-s.Synced():
	case <-time.After(10 * time.Second):
		t.Fatal("the session did not sync")
	}
	// Synced closes inside the attach sync, just before it releases the session's sync mark:
	// wait for that too, so a "Check now" right after is not refused as already running.
	for deadline := time.Now().Add(10 * time.Second); s.Syncing(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the attach sync did not end")
		}
	}
	return s
}

// project and service on server, with deploy 1 (active, succeeded, committed) and the ids given.
func (g *syncRig) service(t *testing.T, server, project, name string) (svc int64) {
	t.Helper()
	if _, err := g.Reg.Get(context.Background(), server); err != nil {
		if _, err := g.Reg.Add(context.Background(), server, 0, false); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(t, g.DB, `INSERT OR IGNORE INTO projects(name, created_at, server_name) VALUES (?, 'x', ?)`, project, server)
	var pid int64
	if err := g.DB.R.QueryRow(`SELECT id FROM projects WHERE name = ?`, project).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	res, err := g.DB.W.Exec(`INSERT INTO services(project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at, container_port)
		VALUES (?, ?, 'nginx:1', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x', 80)`, pid, name)
	if err != nil {
		t.Fatal(err)
	}
	svc, _ = res.LastInsertId()
	dep := addDeploy(t, g.DB, svc, 1, "succeeded", "10.77.1.5")
	mustExec(t, g.DB, `UPDATE deploys SET committed_at = 'x', server_name = ? WHERE id = ?`, server, dep)
	mustExec(t, g.DB, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, dep, svc)
	return svc
}

func (g *syncRig) deploy2(t *testing.T, svc int64, status string, committed bool) int64 {
	t.Helper()
	d := addDeploy(t, g.DB, svc, 2, status, "10.77.1.6")
	if committed {
		mustExec(t, g.DB, `UPDATE deploys SET committed_at = 'x' WHERE id = ?`, d)
	}
	return d
}

func TestSyncOrderSettleRoutesFinish(t *testing.T) {
	g := newSyncRig(t)
	svc := g.service(t, "web1", "shop", "api")
	d2 := g.deploy2(t, svc, "failed", false)
	active, orphan := ctrID(1), ctrID(2)
	g.box.list = []fakeCtr{{id: active, svc: svc, dep: 1, att: 1, state: "running"}, {id: orphan, svc: svc, dep: d2, att: 1, state: "running"}}
	g.start(t, "web1")
	ops := g.box.ops()
	idx := func(prefix string) int { return g.box.indexOf(prefix) }
	order := []string{"server_info", "network_ensure", "list", "proxy_apply", "stop:" + orphan[:4], "remove:" + orphan[:4]}
	prev := -1
	for _, p := range order {
		i := idx(p)
		if i < 0 || i <= prev {
			t.Fatalf("op %q out of order or missing in %v", p, ops)
		}
		prev = i
	}
	if idx("remove:"+active[:4]) >= 0 || idx("stop:"+active[:4]) >= 0 {
		t.Fatalf("the active container was touched: %v", ops)
	}
	// The registry has the instance, the facts and the subnet the agent picked.
	row, err := g.Reg.Get(context.Background(), "web1")
	if err != nil || row.InstanceID != hubtest.Instance || row.AppSubnet != "10.77.1.0/24" || row.LastSeenAt == "" {
		t.Fatalf("row %+v %v", row, err)
	}
	if info, _ := g.Reg.InfoJSON(context.Background(), "web1"); !strings.Contains(info, hubtest.Instance) {
		t.Errorf("info %q", info)
	}
	if st, ok := g.ss.Status("WEB1"); !ok || !st.Synced || st.Changed || st.TooOld {
		t.Errorf("status %+v", st)
	}
	// The state map holds the active container only.
	if _, ok := g.ss.Routes("web1").State().Get(active); !ok {
		t.Error("the active container is not in the server's state map")
	}
	if _, ok := g.ss.Routes("web1").State().Get(orphan); ok {
		t.Error("the removed orphan is still in the state map")
	}
	// A job can now get ops for the server.
	l, err := g.res.For(context.Background(), RemoteServer("web1"), agent.CapDeploy)
	if err != nil {
		t.Fatal(err)
	}
	l.Release()
	if n := g.res.InUse("web1"); n != 0 {
		t.Errorf("the sync kept the gate: %d", n)
	}
}

func TestSyncWithoutProxyCapCountsEmptyRoutesApplied(t *testing.T) {
	g := newSyncRig(t)
	svc := g.service(t, "web1", "shop", "api")
	d2 := g.deploy2(t, svc, "failed", false)
	g.box.caps = []string{agent.CapDeploy}
	g.box.list = []fakeCtr{{id: ctrID(1), svc: svc, dep: 1, att: 1, state: "running"}, {id: ctrID(2), svc: svc, dep: d2, att: 1, state: "running"}}
	s := g.start(t, "web1")
	if g.box.indexOf("proxy_apply") >= 0 {
		t.Fatalf("proxy_apply was sent to an agent without proxy/1: %v", g.box.ops())
	}
	if g.box.indexOf("remove:"+ctrID(2)[:4]) < 0 {
		t.Fatalf("the orphan was not removed, so the empty list did not count as applied: %v", g.box.ops())
	}
	if f := s.Facts(); f.HasCap(agent.CapProxy) || !f.HasCap(agent.CapDeploy) {
		t.Errorf("facts %+v", f)
	}
}

// TestSyncStopFirstGapRemovesCandidateFirst: the old version is stopped (a stop-first gap) and
// the new one never committed: the candidate goes first, then the old version starts.
func TestSyncStopFirstGapRemovesCandidateFirst(t *testing.T) {
	g := newSyncRig(t)
	svc := g.service(t, "web1", "shop", "api")
	d2 := g.deploy2(t, svc, "failed", false)
	old, cand := ctrID(1), ctrID(2)
	g.box.list = []fakeCtr{{id: old, svc: svc, dep: 1, att: 1, state: "exited"}, {id: cand, svc: svc, dep: d2, att: 1, state: "running"}}
	g.start(t, "web1")
	ops := g.box.ops()
	ri, si := g.box.indexOf("remove:"+cand[:4]), g.box.indexOf("start:"+old[:4])
	if ri < 0 || si < 0 || ri > si {
		t.Fatalf("want the candidate removed before the old version starts: %v", ops)
	}
	if i := g.box.indexOf("stop:" + cand[:4]); i < 0 || !strings.HasSuffix(ops[i], ":g10") {
		t.Errorf("the candidate's stop grace is capped at 10 s: %v", ops)
	}
}

func TestSyncSkipsBusyService(t *testing.T) {
	g := newSyncRig(t)
	svc := g.service(t, "web1", "shop", "api")
	d2 := g.deploy2(t, svc, "failed", false)
	g.box.list = []fakeCtr{{id: ctrID(1), svc: svc, dep: 1, att: 1, state: "running"}, {id: ctrID(2), svc: svc, dep: d2, att: 1, state: "running"}}
	unlock, ok := g.ss.cfg.Locks.TryLock(svc) // a job holds the service
	if !ok {
		t.Fatal("lock")
	}
	g.start(t, "web1")
	if g.box.indexOf("remove:") >= 0 || g.box.indexOf("start:") >= 0 || g.box.indexOf("stop:") >= 0 {
		t.Fatalf("the sync touched a service a job holds: %v", g.box.ops())
	}
	unlock()
}

func TestInstanceChangedSkipsRouteApplyAndAlerts(t *testing.T) {
	g := newSyncRig(t)
	svc := g.service(t, "web1", "shop", "api")
	d2 := g.deploy2(t, svc, "failed", false)
	g.box.list = []fakeCtr{{id: ctrID(1), svc: svc, dep: 1, att: 1, state: "exited"}, {id: ctrID(2), svc: svc, dep: d2, att: 1, state: "running"}}
	// The registry already holds another machine's instance under this name.
	g.EnrolledAgent(t, "web1", g.box.handlers(), nil)
	// The agent connects and syncs once with the recorded id of "web1" unset; record another and sync again.
	s := g.WaitSession(t, "web1", 0)
	<-s.Synced()
	mustExec(t, g.DB, `UPDATE servers SET instance_id = ? WHERE name = 'web1'`, strings.Repeat("b", 32))
	g.box.mu.Lock()
	g.box.log = nil
	g.box.mu.Unlock()
	// Synced closes a moment before the first sync lets go of the session: Check now answers "already running" until then.
	_, err := g.ss.CheckNow(context.Background(), "web1")
	for end := time.Now().Add(10 * time.Second); errors.Is(err, ErrSyncRunning) && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
		_, err = g.ss.CheckNow(context.Background(), "web1")
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"proxy_apply", "network_ensure", "stop:", "remove:", "start:"} {
		if g.box.indexOf(p) >= 0 {
			t.Fatalf("%s was sent to a server whose instance changed: %v", p, g.box.ops())
		}
	}
	if kinds := g.alertKinds(); !slices.Contains(kinds, alerts.KindServerInstanceChanged) {
		t.Fatalf("no takeover alert: %v", kinds)
	}
	if st, _ := g.ss.Status("web1"); !st.Changed || !strings.Contains(st.Reason, "Docker identity changed") {
		t.Errorf("status %+v", st)
	}
	// Mutations are refused, reads are not (TestInstanceChangeBlocksMutations).
	if _, err := g.res.For(context.Background(), RemoteServer("web1")); !errors.Is(err, ErrInstanceChanged) {
		t.Fatalf("a mutation on a changed instance: %v", err)
	}
	l, err := g.res.ForRead(context.Background(), RemoteServer("web1"))
	if err != nil {
		t.Fatalf("a read: %v", err)
	}
	l.Release()
}

func TestOfflineAlertAfterFiveMinutesOnly(t *testing.T) {
	g := newSyncRig(t)
	a := g.EnrolledAgent(t, "web1", g.box.handlers(), nil)
	s := g.WaitSession(t, "web1", 0)
	<-s.Synced()
	g.mu.Lock()
	queued := len(g.queuedOff)
	g.mu.Unlock()
	if queued != 0 {
		t.Fatal("a check was queued while connected")
	}
	// Connected: a check that runs finds it and raises nothing.
	job := func() jobs.Job {
		raw, _ := json.Marshal(jobs.ServerOfflinePayload{Server: "web1"})
		return jobs.Job{Kind: jobs.KindServerOffline, Payload: raw}
	}
	if err := g.ss.RunOfflineCheck(context.Background(), job()); err != nil || len(g.alertKinds()) != 0 {
		t.Fatalf("connected: %v %v", err, g.alertKinds())
	}
	a.Stop()
	for deadline := time.Now().Add(5 * time.Second); ; {
		g.mu.Lock()
		n := len(g.queuedOff)
		g.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the disconnect queued no offline check")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if k := g.alertKinds(); len(k) != 0 {
		t.Fatalf("an alert at the disconnect itself: %v", k)
	}
	if jobs.ServerOfflineDelay != 5*time.Minute {
		t.Fatalf("delay %s", jobs.ServerOfflineDelay)
	}
	// Y-7: a check that fires within the delay of the LATEST disconnect (an earlier row of a
	// flapping agent) raises nothing and queues the next one.
	if err := g.ss.RunOfflineCheck(context.Background(), job()); err != nil || len(g.alertKinds()) != 0 {
		t.Fatalf("a flapping agent: %v %v", err, g.alertKinds())
	}
	g.mu.Lock()
	requeued := len(g.queuedOff)
	g.mu.Unlock()
	if requeued != 2 {
		t.Fatalf("the check was not queued again: %d", requeued)
	}
	g.ss.cfg.Now = func() time.Time { return time.Now().Add(6 * time.Minute) }
	if err := g.ss.RunOfflineCheck(context.Background(), job()); err != nil {
		t.Fatal(err)
	}
	if k := g.alertKinds(); len(k) != 1 || k[0] != alerts.KindServerOffline {
		t.Fatalf("after the check: %v", k)
	}
	// The next sync closes it.
	g.Reconnect(t, "web1", g.box.handlers())
	s2 := g.WaitSession(t, "web1", s.Seq)
	<-s2.Synced()
	g.mu.Lock()
	defer g.mu.Unlock()
	if !slices.Contains(g.resolved, "server_offline:web1") {
		t.Errorf("resolved %v", g.resolved)
	}
	// A server revoked meanwhile raises nothing.
}

func TestAgentTooOldIsSyncedNotSyncing(t *testing.T) {
	g := newSyncRig(t)
	g.box.noInfo = true
	s := g.start(t, "web1")
	if f := s.Facts(); f.HasInfo {
		t.Fatalf("facts %+v", f)
	}
	if _, err := g.res.For(context.Background(), RemoteServer("web1")); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("an agent without server_info: %v", err)
	}
	if st, _ := g.ss.Status("web1"); !st.TooOld {
		t.Errorf("status %+v", st)
	}
}

func TestOneSyncPerSessionAndCheckNowReusesSync(t *testing.T) {
	g := newSyncRig(t)
	s := g.start(t, "web1")
	// Check now runs the same entry again.
	before := func() int { g.box.mu.Lock(); defer g.box.mu.Unlock(); return g.box.infoCalls }
	n := before()
	if _, err := g.ss.CheckNow(context.Background(), "web1"); err != nil {
		t.Fatal(err)
	}
	if before() != n+1 {
		t.Fatalf("server_info calls %d -> %d", n, before())
	}
	// A sync running now: a second one is refused, not queued.
	block := make(chan struct{})
	g.box.mu.Lock()
	g.box.listBlock = block
	g.box.mu.Unlock()
	done := make(chan error, 1)
	go func() { _, err := g.ss.CheckNow(context.Background(), "web1"); done <- err }()
	for deadline := time.Now().Add(5 * time.Second); g.box.listing.Load() == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the sync never listed containers")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := g.ss.CheckNow(context.Background(), "web1"); !errors.Is(err, ErrSyncRunning) {
		t.Fatalf("second sync: %v", err)
	}
	if err := g.ss.Run(context.Background(), s); !errors.Is(err, ErrSyncRunning) {
		t.Fatalf("Run: %v", err)
	}
	close(block)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// Offline and unknown servers are refused.
	if _, err := g.ss.CheckNow(context.Background(), "nope"); !errors.Is(err, servers.ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

// TestSyncStopsWhenSessionCloses (deploy side): a sync stuck in an op ends when the session
// closes, and the session is not marked synced.
func TestSyncStopsWhenSessionCloses(t *testing.T) {
	g := newSyncRig(t)
	block := make(chan struct{})
	g.box.listBlock = block
	defer close(block)
	g.EnrolledAgent(t, "web1", g.box.handlers(), nil)
	s := g.WaitSession(t, "web1", 0)
	for deadline := time.Now().Add(5 * time.Second); g.box.listing.Load() == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the sync never listed containers")
		}
		time.Sleep(5 * time.Millisecond)
	}
	g.Hub.Disconnect("web1")
	select {
	case <-s.Closed():
	case <-time.After(3 * time.Second):
		t.Fatal("not closed")
	}
	for deadline := time.Now().Add(5 * time.Second); s.Syncing(); {
		if time.Now().After(deadline) {
			t.Fatal("the sync is still running after the session closed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case <-s.Synced():
		t.Fatal("a session whose sync was cut off was marked synced")
	default:
	}
	if st, ok := g.ss.Status("web1"); !ok || st.Synced || st.Err == "" {
		t.Errorf("status %+v %v", st, ok)
	}
}

// memHeld is what the program holds after a collection: the live heap and the stacks. pages is the
// same with the unused rest of every heap page, which depends on how busy the machine is.
func memHeld() (held, pages uint64) {
	var m runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&m)
	return m.HeapAlloc + m.StackInuse, m.HeapInuse + m.StackInuse
}

// settledMem is memHeld once it no longer falls: what a sync or a closed connection used for a
// moment goes some time after it, later on a busy machine, and is not what a server keeps.
func settledMem() (held, pages uint64) {
	held, pages = memHeld()
	for same, end := 0, time.Now().Add(10*time.Second); same < 5 && time.Now().Before(end); {
		time.Sleep(100 * time.Millisecond)
		h, p := memHeld()
		pages = min(pages, p)
		// A few KiB always come and go; without the margin the loop would run to its end.
		if h+4<<10 < held {
			same = 0
		} else {
			same++
		}
		held = min(held, h)
	}
	return held, pages
}

// prepareMany adds n servers with 20 services each (a running container per service) to the
// database and returns their boxes; nothing connects yet.
func (g *syncRig) prepareMany(t *testing.T, n int) (names []string, boxes []*fakeBox) {
	t.Helper()
	for i := range n {
		name := fmt.Sprintf("web%d", i+1)
		box := &fakeBox{}
		for j := range 20 {
			svc := g.service(t, name, fmt.Sprintf("%s-p%d", name, j), "api")
			box.list = append(box.list, fakeCtr{id: ctrID(j + 1), svc: svc, dep: 1, att: 1, state: "running"})
		}
		names, boxes = append(names, name), append(boxes, box)
	}
	return names, boxes
}

// connectMany connects them and waits for every sync.
func (g *syncRig) connectMany(t *testing.T, names []string, boxes []*fakeBox) {
	t.Helper()
	for i, name := range names {
		g.EnrolledAgent(t, name, boxes[i].handlers(), nil)
	}
	for _, name := range names {
		s := g.WaitSession(t, name, 0)
		select {
		case <-s.Synced():
		case <-time.After(20 * time.Second):
			t.Fatalf("%s did not sync", name)
		}
	}
}

// heapServers is how many servers one measure connects: all that a hub takes by default, less the
// warm-up server, so that what the program itself does meanwhile is shared by as many as possible.
const heapServers = hub.DefaultMaxSessions - 1

// serverMem is the growth per server in bytes.
type serverMem struct{ held, pages int64 }

// perServerMem connects heapServers servers (20 services each) to a rig and returns the growth per
// server after a warm-up server has come and gone. With synced false the hub does not sync them:
// the growth is then a bare session, both ends.
func perServerMem(t *testing.T, synced bool) serverMem {
	g := newSyncRigOpt(t, synced)
	all, allBoxes := g.prepareMany(t, heapServers+1)
	warmName, names, boxes := all[0], all[1:], allBoxes[1:]
	// One server connects, syncs and leaves first, so the one-time costs (the TLS tables, the
	// regexps, the JSON type caches, the database's statements) are not counted as growth per server.
	wa := g.EnrolledAgent(t, warmName, allBoxes[0].handlers(), nil)
	ws := g.WaitSession(t, warmName, 0)
	if synced {
		<-ws.Synced()
	} else {
		<-ws.HelloDone()
	}
	wa.Stop()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, ok := g.Hub.Get(warmName); !ok || time.Now().After(deadline) {
			break
		}
	}
	held, pages := settledMem()
	for i, name := range names {
		g.EnrolledAgent(t, name, boxes[i].handlers(), nil)
	}
	for _, name := range names {
		s := g.WaitSession(t, name, 0)
		ch := s.HelloDone()
		if synced {
			ch = s.Synced()
		}
		select {
		case <-ch:
		case <-time.After(20 * time.Second):
			t.Fatalf("%s did not finish connecting", name)
		}
	}
	held2, pages2 := settledMem()
	return serverMem{held: (int64(held2) - int64(held)) / heapServers, pages: (int64(pages2) - int64(pages)) / heapServers}
}

// TestHeapPerEnrolledServer: footprint note F7 and plan D14. The live heap and the stacks (the
// session goroutines' stacks count) with 0 and with 15 synced enrolled servers of 20 services
// each. The fake agents run in this process, so one measurement holds both ends of every
// connection (TLS, WebSocket, yamux). The agent's end is taken from a baseline: the same
// agents connected to a hub that does not sync them (a bare session, both ends), half of which is
// the agent's end (the two ends run the same machinery). The hub's share is the total less that
// half: the hub's own end of the session plus everything the sync keeps.
//
// It used to judge whole heap pages (HeapInuse). Those hold unused rests that grow with the load
// of the machine: the same code gave 170 and 310 KiB for the hub's share in two CI runs, while
// what is held stayed within a tenth: 222 to 242 KiB for both ends and about 185 KiB for the
// hub's share, under -race on a machine with a load of 50. The promise is 300 KiB for the hub's
// share (plan 0031 footprint section, F7) and 400 KiB in total (D14); without the unused rests
// the limits here are lower, 250 and 300 KiB. The pages are only logged. This is a regression
// tripwire, not RSS.
func TestHeapPerEnrolledServer(t *testing.T) {
	const runs = 3
	var total, bare, pages [runs]int64
	for i := range runs {
		m := perServerMem(t, true)
		total[i], pages[i], bare[i] = m.held, m.pages, perServerMem(t, false).held
	}
	slices.Sort(total[:])
	slices.Sort(bare[:])
	tot, base := total[runs/2], bare[runs/2]
	hubShare := tot - base/2
	t.Logf("median of %d runs: %d KiB per server for both ends with the sync; a bare session is %d KiB for both ends; the hub's share is about %d KiB (runs: %v KiB, with the unused rest of the pages %v KiB)",
		runs, tot>>10, base>>10, hubShare>>10, kib(total[:]), kib(pages[:]))
	if hubShare > 250<<10 {
		t.Errorf("about %d KiB per enrolled server on the hub; the limit is 250 KiB", hubShare>>10)
	}
	if tot > 300<<10 {
		t.Errorf("both ends together grew %d KiB per server (limit 300 KiB): look at what the sync keeps", tot>>10)
	}
}

func kib(v []int64) []int64 {
	out := make([]int64, len(v))
	for i, x := range v {
		out[i] = x >> 10
	}
	return out
}

// TestNoGoroutinePerServerBeyondSession: the sync adds no goroutine to a session. After three
// servers synced, every goroutine in the process was created by the session machinery (yamux's
// three per end, the hub's AcceptStream drain, the agent client, the HTTP server) in the numbers a
// bare session has; nothing was created by the sync, the reconciler or the resolver.
func TestNoGoroutinePerServerBeyondSession(t *testing.T) {
	g := newSyncRig(t)
	names, boxes := g.prepareMany(t, 3)
	g.connectMany(t, names, boxes)
	time.Sleep(300 * time.Millisecond)
	buf := make([]byte, 4<<20)
	buf = buf[:runtime.Stack(buf, true)]
	created := map[string]int{}
	for _, line := range strings.Split(string(buf), "\n") {
		if rest, ok := strings.CutPrefix(line, "created by "); ok {
			if i := strings.Index(rest, " in goroutine"); i >= 0 {
				rest = rest[:i]
			}
			created[rest]++
		}
	}
	per := map[string]int{ // goroutines per connected server
		"github.com/hashicorp/yamux.newSession": 6, // recv, send and keepalive, on each end
		"sync.(*WaitGroup).Go":                  1, // the hub's AcceptStream drain (the hello goroutine has ended)
		"net/http.(*Server).Serve":              1, // the hub's request goroutine
		"github.com/Docker-Hunterpedia/serverdock/internal/hub/hubtest.(*Env).enrollAndRun": 1, // the fake agent's client
	}
	for k, n := range created {
		if want, ok := per[k]; ok {
			if n != want*3 && !(k == "net/http.(*Server).Serve" && n == want*3+1) {
				t.Errorf("%s: %d goroutines for three servers, want %d", k, n, want*3)
			}
			continue
		}
		switch k {
		case "database/sql.OpenDB", "testing.(*T).Run", "github.com/Docker-Hunterpedia/serverdock/internal/hub/hubtest.New", "github.com/Docker-Hunterpedia/serverdock/internal/hub/hubtest.NewWithClock":
		default:
			t.Errorf("a goroutine created by %s (%d) beyond the session machinery", k, n)
		}
	}
	for _, marker := range []string{"deploy.(*ServerSync)", "deploy.(*Reconciler)", "deploy.(*Resolver)"} {
		if strings.Contains(string(buf), marker) {
			t.Errorf("a goroutine of %s is alive after the sync", marker)
		}
	}
}

// The real View: Synced only for the current session's own recorded sync, and AsOf is when the
// containers were last read in full, which a failed Check now does not move.
func TestServerSyncViewOnTheRealSync(t *testing.T) {
	g := newSyncRig(t)
	var cmu sync.Mutex
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	g.ss.cfg.Now = func() time.Time { cmu.Lock(); defer cmu.Unlock(); return now }
	tick := func(d time.Duration) { cmu.Lock(); now = now.Add(d); cmu.Unlock() }
	view := func() ServerView { return g.ss.View(context.Background(), "web1") }
	first := now
	s := g.start(t, "web1")

	// The current session synced and its status has its Seq.
	if v := view(); !v.Synced || !v.AsOf.Equal(first) || v.Routes == nil {
		t.Fatalf("after the sync: %+v", v)
	}
	if cur, ok := g.res.CurrentSynced(context.Background(), RemoteServer("web1")); !ok || cur.Seq != s.Seq {
		t.Fatalf("CurrentSynced %v %v", cur, ok)
	}

	// Synced, then Check now fails: the session stays synced, At moves, ReadAt does not.
	tick(time.Minute)
	g.box.mu.Lock()
	g.box.failList = errors.New("docker is down")
	g.box.mu.Unlock()
	if _, err := g.ss.CheckNow(context.Background(), "web1"); err == nil {
		t.Fatal("the check should have failed")
	}
	st, _ := g.ss.Status("web1")
	if st.Synced || st.Err == "" || st.Seq != s.Seq || !st.At.Equal(first.Add(time.Minute)) {
		t.Fatalf("status %+v", st)
	}
	if v := view(); !v.Synced || !v.AsOf.Equal(first) {
		t.Fatalf("after a failed check: %+v", v)
	}

	// A later good check moves AsOf.
	tick(time.Minute)
	g.box.mu.Lock()
	g.box.failList = nil
	g.box.mu.Unlock()
	if _, err := g.ss.CheckNow(context.Background(), "web1"); err != nil {
		t.Fatal(err)
	}
	if v := view(); !v.Synced || !v.AsOf.Equal(first.Add(2*time.Minute)) {
		t.Fatalf("after a good check: %+v", v)
	}

	// A status left over from an older session does not count.
	old := *func() *SyncStatus { x, _ := g.ss.Status("web1"); return &x }()
	old.Seq = s.Seq + 100
	g.ss.setStatus("web1", &old)
	if v := view(); v.Synced {
		t.Fatalf("a status of another session counted: %+v", v)
	}
	g.ss.setStatus("web1", func() *SyncStatus { x := old; x.Seq = s.Seq; return &x }())

	// A newer session that is still syncing: not synced, whatever the old session recorded.
	block := make(chan struct{})
	g.box.mu.Lock()
	g.box.listBlock = block
	g.box.mu.Unlock()
	defer close(block)
	g.Reconnect(t, "web1", g.box.handlers())
	s2 := g.WaitSession(t, "web1", s.Seq)
	if s2.Seq == s.Seq {
		t.Fatal("no new session")
	}
	if v := view(); v.Synced {
		t.Fatalf("a session that is still syncing counted: %+v", v)
	}
}
