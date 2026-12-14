package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// fakeFacts is the host's facts as set_resources and the check stage read them.
type fakeFacts struct {
	mu    sync.Mutex
	facts dockerapi.HostFacts
	err   error
	calls int
}

func (f *fakeFacts) Facts(context.Context) (dockerapi.HostFacts, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.facts, f.err
}

func (f *fakeFacts) set(mem int64, ncpu int) {
	f.mu.Lock()
	f.facts.MemTotal, f.facts.NCPU = mem, ncpu
	f.mu.Unlock()
}

func (f *fakeFacts) nCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (c *cfgRig) hostFake() *fakeFacts { return c.host.(*fakeFacts) }

func (c *cfgRig) setResources(in m) (ServiceChangeOut, error) {
	c.t.Helper()
	if _, ok := in["no_new_privileges"]; !ok { // required by the action; most tests do not care
		in["no_new_privileges"] = false
	}
	out, err := c.invoke(adminTok, "services.set_resources", in)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	return out.(ServiceChangeOut), nil
}

func (c *cfgRig) getService() ServiceOut {
	return must[ServiceOut](c.svcRig(), "services.get", m{"service": "p/web"})
}

// A limit above the host is refused at set_resources, and again at the check stage
// (the host may have changed since it was saved), with the same helpers.
func TestLimitsRefusedAboveTheHost(t *testing.T) {
	t.Run("at set_resources", func(t *testing.T) {
		c := newCfgRig(t) // the host: 2 GiB, 4 CPUs
		for name, in := range map[string]m{
			"memory above the host":  {"service": "p/web", "memory_mb": 4096},
			"cpus above the host":    {"service": "p/web", "cpus_milli": 4050},
			"both, one above":        {"service": "p/web", "memory_mb": 512, "cpus_milli": 8000},
			"memory just above":      {"service": "p/web", "memory_mb": 2049},
			"memory below the floor": {"service": "p/web", "memory_mb": 31},
			"cpus off the step":      {"service": "p/web", "cpus_milli": 75},
			"cpus below the floor":   {"service": "p/web", "cpus_milli": 0},
			"absurd memory":          {"service": "p/web", "memory_mb": 1 << 62},
			"absurd cpus":            {"service": "p/web", "cpus_milli": 1 << 62},
		} {
			if _, err := c.setResources(in); !errors.Is(err, actions.ErrInvalidInput) {
				t.Errorf("%s: %v, want invalid input", name, err)
			}
		}
		if o := c.getService(); o.MemoryMB != 0 || o.CPUsMilli != 0 {
			t.Errorf("a refused save changed the limits: %+v", o)
		}
		// The host's own totals are allowed.
		if o, err := c.setResources(m{"service": "p/web", "memory_mb": 2048, "cpus_milli": 4000}); err != nil || o.Service.MemoryMB != 2048 || o.Service.CPUsMilli != 4000 {
			t.Fatalf("%+v %v", o, err)
		}
		// No answer from Docker: nothing is saved, and the caller is told to try again.
		c.hostFake().mu.Lock()
		c.hostFake().err = errors.New("no answer")
		c.hostFake().mu.Unlock()
		if _, err := c.setResources(m{"service": "p/web", "memory_mb": 512}); !errors.Is(err, actions.ErrUnavailable) {
			t.Errorf("host unreadable: %v", err)
		}
		if o := c.getService(); o.MemoryMB != 2048 {
			t.Errorf("the unreadable host changed the limit: %+v", o)
		}
		// Removing the limits needs no answer from Docker.
		calls := c.hostFake().nCalls()
		if o, err := c.setResources(m{"service": "p/web", "no_new_privileges": true}); err != nil || o.Service.MemoryMB != 0 || o.Service.CPUsMilli != 0 || !o.Service.NoNewPrivileges {
			t.Fatalf("%+v %v", o, err)
		}
		if c.hostFake().nCalls() != calls {
			t.Error("clearing the limits asked Docker for the host's totals")
		}
	})
	t.Run("a server with no source of totals cannot save a limit", func(t *testing.T) {
		g := newSvcRig(t)
		open(t, g.r)
		g.create("shop", "api", nil)
		if _, err := callAs[ServiceChangeOut](g, adminActor(), "services.set_resources", m{"service": "shop/api", "memory_mb": 64, "no_new_privileges": false}); !errors.Is(err, actions.ErrUnavailable) {
			t.Errorf("%v", err)
		}
		if _, err := callAs[ServiceChangeOut](g, adminActor(), "services.set_resources", m{"service": "shop/api", "no_new_privileges": true}); err != nil {
			t.Errorf("a switch needs no totals: %v", err)
		}
	})
	t.Run("at the check stage", func(t *testing.T) {
		c := newCfgRig(t)
		c.sched.OpenGate()
		// Saved while the host had 2 GiB; queued; the host is smaller when the deploy runs.
		if _, err := c.setResources(m{"service": "p/web", "memory_mb": 1536}); err != nil {
			t.Fatal(err)
		}
		d := c.deployID(c.deployVia(rigWrite).Job)
		c.hostFake().set(1<<30, 4)
		job := c.jobOfDeploy(d)
		if s := c.wait(job); s != jobs.StateFailed {
			t.Fatalf("job %s: %+v", s, c.row(d))
		}
		r := c.row(d)
		if r.code != CodePolicy || !strings.Contains(r.reason, "more than this host has") {
			t.Fatalf("%+v", r)
		}
		if c.ops.count("create") != 0 {
			t.Errorf("a container was created: %v", c.ops.names())
		}
		// The CPU side.
		if _, err := c.setResources(m{"service": "p/web", "cpus_milli": 3000}); err != nil {
			t.Fatal(err)
		}
		c.hostFake().set(2<<30, 4)
		d2 := c.deployID(c.deployVia(rigWrite).Job)
		c.hostFake().set(2<<30, 2)
		if s := c.wait(c.jobOfDeploy(d2)); s != jobs.StateFailed {
			t.Fatalf("job %s", s)
		}
		if r := c.row(d2); r.code != CodePolicy || !strings.Contains(r.reason, "CPU limit is more than this host has") {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("a deploy with a limit and no way to read the totals fails closed; with no limit it never asks", func(t *testing.T) {
		c := newCfgRig(t)
		c.sched.OpenGate()
		d, job := c.deploy(c.svc)
		if s := c.wait(job); s != jobs.StateSucceeded {
			t.Fatalf("no limit: %s %+v", s, c.row(d))
		}
		if c.hostFake().nCalls() != 0 {
			t.Error("a deploy without limits asked for the host's totals")
		}
		c.runner.cfg.Host = nil
		d2, job2 := c.deploy(c.svc, func(s *Snapshot) { s.V, s.MemoryMB = SnapshotVersion, 64 })
		if s := c.wait(job2); s != jobs.StateFailed {
			t.Fatalf("%s", s)
		}
		if r := c.row(d2); r.code != CodePolicy || !strings.Contains(r.reason, "cannot read the host's totals") {
			t.Errorf("%+v", r)
		}
		c.runner.cfg.Host = &fakeFacts{err: errors.New("no answer")}
		d3, job3 := c.deploy(c.svc, func(s *Snapshot) { s.V, s.CPUsMilli = SnapshotVersion, 500 })
		if s := c.wait(job3); s != jobs.StateFailed {
			t.Fatalf("%s", s)
		}
		if r := c.row(d3); r.code != CodeDocker || !strings.Contains(r.reason, "could not be checked against the host") {
			t.Errorf("%+v", r)
		}
	})
}

// jobOfDeploy is the job a deploy was queued by.
func (c *cfgRig) jobOfDeploy(deploy int64) int64 {
	c.t.Helper()
	var job int64
	if err := c.st.R.QueryRow(`SELECT job_id FROM deploys WHERE id = ?`, deploy).Scan(&job); err != nil {
		c.t.Fatal(err)
	}
	return job
}

// The limits a deploy runs with are the ones frozen into its snapshot when it was
// queued: a later set_resources changes the next deploy, never a queued one, and the
// container is created with what the snapshot says (not with what the row says now).
func TestLimitsFrozenAtEnqueue(t *testing.T) {
	c := newCfgRig(t)
	if _, err := c.setResources(m{"service": "p/web", "memory_mb": 256, "cpus_milli": 500}); err != nil {
		t.Fatal(err)
	}
	first := c.deployVia(rigWrite)
	d1 := c.deployID(first.Job)
	s1, _, _ := c.snapOf(d1)
	if s1.MemoryMB != 256 || s1.CPUsMilli != 500 || s1.NoNewPrivileges {
		t.Fatalf("snapshot %+v", s1)
	}
	if _, err := c.setResources(m{"service": "p/web", "memory_mb": 512, "no_new_privileges": true}); err != nil {
		t.Fatal(err)
	}
	if after, _, _ := c.snapOf(d1); after.MemoryMB != 256 || after.CPUsMilli != 500 || after.NoNewPrivileges {
		t.Fatalf("the queued snapshot changed: %+v", after)
	}
	// The container is created from the snapshot, not from the service's row.
	c.sched.OpenGate()
	if s := c.wait(first.Job); s != jobs.StateSucceeded {
		t.Fatalf("job %s: %+v", s, c.row(d1))
	}
	c.ops.mu.Lock()
	spec := c.ops.specs[len(c.ops.specs)-1]
	c.ops.mu.Unlock()
	if spec.HostConfig.Memory != 256<<20 || spec.HostConfig.MemorySwap != 256<<20 || spec.HostConfig.NanoCpus != 500_000_000 || len(spec.HostConfig.SecurityOpt) != 0 {
		t.Errorf("the container was built from the row, not the snapshot: %+v", spec.HostConfig)
	}
	// The row now differs from the live deploy: pending, until a deploy takes it.
	if got := strings.Join(c.getService().PendingChanges, ","); got != "memory,cpus,no_new_privileges" {
		t.Errorf("pending changes %q", got)
	}
	second := c.deployVia(rigWrite)
	s2, _, _ := c.snapOf(c.deployID(second.Job))
	if s2.MemoryMB != 512 || s2.CPUsMilli != 0 || !s2.NoNewPrivileges {
		t.Fatalf("the next deploy: %+v", s2)
	}
	if c.wait(second.Job) != jobs.StateSucceeded {
		t.Fatal("second deploy")
	}
	if got := c.getService().PendingChanges; len(got) != 0 {
		t.Errorf("pending after the deploy: %v", got)
	}
}

// no-new-privileges is off by default, saved by set_resources, frozen into the
// snapshot and sent as exactly SecurityOpt ["no-new-privileges:true"].
func TestNoNewPrivilegesSwitch(t *testing.T) {
	c := newCfgRig(t)
	c.sched.OpenGate()
	last := func() dockerapi.CreateSpec {
		c.ops.mu.Lock()
		defer c.ops.mu.Unlock()
		return c.ops.specs[len(c.ops.specs)-1]
	}
	if o := c.getService(); o.NoNewPrivileges {
		t.Fatal("on by default")
	}
	out := c.deployVia(rigWrite)
	if c.wait(out.Job) != jobs.StateSucceeded {
		t.Fatal("deploy")
	}
	if so := last().HostConfig.SecurityOpt; len(so) != 0 {
		t.Errorf("default SecurityOpt %v", so)
	}
	if o, err := c.setResources(m{"service": "p/web", "no_new_privileges": true}); err != nil || !o.Service.NoNewPrivileges {
		t.Fatalf("%+v %v", o, err)
	}
	out = c.deployVia(rigWrite)
	if c.wait(out.Job) != jobs.StateSucceeded {
		t.Fatal("deploy")
	}
	if so := last().HostConfig.SecurityOpt; len(so) != 1 || so[0] != "no-new-privileges:true" {
		t.Errorf("SecurityOpt %v", so)
	}
	// Switching it off again removes it at the next deploy.
	if _, err := c.setResources(m{"service": "p/web", "no_new_privileges": false}); err != nil {
		t.Fatal(err)
	}
	out = c.deployVia(rigWrite)
	if c.wait(out.Job) != jobs.StateSucceeded {
		t.Fatal("deploy")
	}
	if so := last().HostConfig.SecurityOpt; len(so) != 0 {
		t.Errorf("SecurityOpt after switching off: %v", so)
	}
}

// set_resources is an admin action (a write token is refused) and an audited mutate.
func TestSetResourcesNeedsAdminAndIsAudited(t *testing.T) {
	c := newCfgRig(t)
	if _, err := c.invoke(rigWrite, "services.set_resources", m{"service": "p/web", "memory_mb": 64, "no_new_privileges": false}); err == nil {
		t.Error("a write token set limits")
	}
	if _, err := c.invoke(rigRead, "services.set_resources", m{"service": "p/web", "memory_mb": 64, "no_new_privileges": false}); err == nil {
		t.Error("a read token set limits")
	}
	if _, err := c.invoke(adminTok, "services.set_resources", m{"service": "p/web", "memory_mb": 64, "no_new_privileges": false}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := c.st.R.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'services.set_resources' AND phase = 'intent' AND target = 'p/web'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d intent rows, %v", n, err)
	}
	if err := c.st.R.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'services.set_resources' AND phase = 'outcome' AND result = 'ok'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d outcome rows, %v", n, err)
	}
}

// ---- the health gate ----

// oomRig is a runner rig with a tracker and a host of 1 GiB.
func oomRig(t *testing.T, mods ...rigOpt) (*rrig, *OOMTracker) {
	t.Helper()
	tr := NewOOMTracker(nil)
	g := newRRig(t, func(c *RunnerConfig) {
		c.OOM = tr
		c.Host = &fakeFacts{facts: dockerapi.HostFacts{MemTotal: 1 << 30, NCPU: 2}}
		for _, m := range mods {
			m(c)
		}
	})
	g.live(g.svc, 1, "10.250.0.2")
	g.ops.healthFn = func(ctx context.Context, _ agentops.HealthArgs) (agentops.HealthResult, error) {
		return agentops.HealthResult{OK: false, Err: "refused"}, nil // the failure must come from the inspect
	}
	return g, tr
}

// restartAtThirdInspect makes Docker restart the candidate (RestartCount 0 to 1) at
// its third inspect, as it does after an OOM kill with unless-stopped, and calls
// before (if any) first: the events stream's oom event.
func restartAtThirdInspect(g *rrig, before func(id string)) {
	n := 0
	g.ops.inspectFn = func(_ context.Context, id string) (agentops.ContainerState, error, bool) {
		n++
		if n == 3 {
			if before != nil {
				before(id)
			}
			g.ops.mu.Lock()
			if c := g.ops.cs[id]; c != nil {
				c.restarts++
			}
			g.ops.mu.Unlock()
		}
		return agentops.ContainerState{}, nil, false
	}
}

// A candidate that Docker restarted during its gate fails it; with an oom event seen
// for that container the reason is oom and names the limit, without one it is a crash.
func TestOOMDuringTheHealthGateNamesTheLimit(t *testing.T) {
	t.Run("an oom event was seen: the reason names the limit", func(t *testing.T) {
		g, tr := oomRig(t)
		restartAtThirdInspect(g, func(id string) { tr.Note(agentops.Event{Action: "oom", ID: id, Service: "1"}) })
		g.start(false)
		d, job := g.deploy(g.svc, func(s *Snapshot) { s.V, s.MemoryMB, s.Health.TimeoutS = SnapshotVersion, 256, 600 })
		g.wait(job)
		r := g.row(d)
		if r.code != CodeOOM || !strings.Contains(r.reason, "256 MB") || r.appSafe != AppSafeYes {
			t.Fatalf("%+v", r)
		}
		if g.containerOf(d) != nil {
			t.Error("the failed candidate was left behind")
		}
	})
	t.Run("an oom event that arrives many intervals after the restart still names the limit", func(t *testing.T) {
		// The events stream can lag the restart on a loaded host (CI saw a crash reported
		// for a real oom kill): the gate waits OOMEventWait, not one interval.
		g, tr := oomRig(t, func(c *RunnerConfig) { c.OOMEventWait = 10 * time.Second })
		restartAtThirdInspect(g, func(id string) {
			time.AfterFunc(150*time.Millisecond, func() { tr.Note(agentops.Event{Action: "oom", ID: id, Service: "1"}) })
		})
		g.start(false)
		d, job := g.deploy(g.svc, func(s *Snapshot) { s.V, s.MemoryMB, s.Health.TimeoutS = SnapshotVersion, 256, 600 })
		g.wait(job)
		if r := g.row(d); r.code != CodeOOM || !strings.Contains(r.reason, "256 MB") {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("a restart with no oom event is a crash, never oom", func(t *testing.T) {
		g, _ := oomRig(t)
		restartAtThirdInspect(g, nil)
		g.start(false)
		d, job := g.deploy(g.svc, func(s *Snapshot) { s.V, s.MemoryMB, s.Health.TimeoutS = SnapshotVersion, 256, 600 })
		g.wait(job)
		r := g.row(d)
		if r.code != CodeExited || !strings.Contains(r.reason, "keeps crashing") || strings.Contains(r.reason, "memory") {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("an oom event for another container does not count", func(t *testing.T) {
		g, tr := oomRig(t)
		restartAtThirdInspect(g, func(string) { tr.Note(agentops.Event{Action: "oom", ID: strings.Repeat("e", 64), Service: "1"}) })
		g.start(false)
		d, job := g.deploy(g.svc, func(s *Snapshot) { s.V, s.MemoryMB, s.Health.TimeoutS = SnapshotVersion, 256, 600 })
		g.wait(job)
		if r := g.row(d); r.code != CodeExited {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("a candidate with no limit says so", func(t *testing.T) {
		g, tr := oomRig(t)
		restartAtThirdInspect(g, func(id string) { tr.Note(agentops.Event{Action: "oom", ID: id, Service: "1"}) })
		g.start(false)
		d, job := g.deploy(g.svc, func(s *Snapshot) { s.Health.TimeoutS = 600 })
		g.wait(job)
		if r := g.row(d); r.code != CodeOOM || !strings.Contains(r.reason, "no memory limit") {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("a flag that is still set is the backstop", func(t *testing.T) {
		g, _ := oomRig(t)
		g.ops.startFn = func(c *fcont) { c.running, c.exit, c.oom = false, 137, true }
		g.start(false)
		d, job := g.deploy(g.svc, func(s *Snapshot) { s.V, s.MemoryMB, s.Health.TimeoutS = SnapshotVersion, 128, 600 })
		g.wait(job)
		if r := g.row(d); r.code != CodeOOM || !strings.Contains(r.reason, "128 MB") {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("a restart that was there before the gate is not counted", func(t *testing.T) {
		g, _ := oomRig(t)
		g.ops.startFn = func(c *fcont) { c.restarts = 2 } // already restarted when the gate begins
		g.ops.healthFn = func(context.Context, agentops.HealthArgs) (agentops.HealthResult, error) {
			return agentops.HealthResult{OK: true}, nil
		}
		g.start(false)
		d, job := g.deploy(g.svc)
		if s := g.wait(job); s != jobs.StateSucceeded {
			t.Fatalf("%s %+v", s, g.row(d))
		}
	})
}

// The request is the complete set, so no_new_privileges must be said: leaving it out is
// refused (it would otherwise read as false and quietly turn the option off), and so is
// null. Nothing is saved by a refused request.
func TestSetResourcesRefusesAMissingNoNewPrivileges(t *testing.T) {
	c := newCfgRig(t)
	if _, err := c.setResources(m{"service": "p/web", "no_new_privileges": true}); err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]m{
		"absent": {"service": "p/web", "memory_mb": 64},
		"null":   {"service": "p/web", "no_new_privileges": nil},
		"empty":  {"service": "p/web"},
	} {
		raw, _ := json.Marshal(in)
		_, err := c.reg.Invoke(context.Background(), adminTok, "services.set_resources", raw, actions.Options{})
		if !errors.Is(err, actions.ErrInvalidInput) || !strings.Contains(fmt.Sprint(err), "no_new_privileges is required") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if o := c.getService(); !o.NoNewPrivileges || o.MemoryMB != 0 {
		t.Errorf("a refused request changed the service: %+v", o)
	}
	if _, err := c.setResources(m{"service": "p/web", "no_new_privileges": false}); err != nil || c.getService().NoNewPrivileges {
		t.Errorf("an explicit false must turn it off: %v", err)
	}
}

// onInspect runs hook(n, id) before the n-th inspect of each container (per id) is
// answered, so a test can make Docker restart a container, or the oom event arrive, at
// an exact look: 1 is the runner's confirm, 2 the first look of the health gate.
func onInspect(g *rrig, hook func(n int, id string)) {
	counts := map[string]int{}
	var mu sync.Mutex
	g.ops.inspectFn = func(_ context.Context, id string) (agentops.ContainerState, error, bool) {
		mu.Lock()
		counts[id]++
		n := counts[id]
		mu.Unlock()
		hook(n, id)
		return agentops.ContainerState{}, nil, false
	}
}

func bumpRestarts(g *rrig, id string) {
	g.ops.mu.Lock()
	if c := g.ops.cs[id]; c != nil {
		c.restarts++
	}
	g.ops.mu.Unlock()
}

func gateSnap(s *Snapshot) { s.V, s.MemoryMB, s.Health.TimeoutS = SnapshotVersion, 256, 600 }

// A restart between the runner's confirm and the gate's first look counts: the baseline
// is taken at confirm. (Taking it at the first look would forgive exactly that restart.)
func TestRestartBetweenConfirmAndTheFirstGateLookCounts(t *testing.T) {
	g, tr := oomRig(t)
	onInspect(g, func(n int, id string) {
		if n == 2 {
			tr.Note(agentops.Event{Action: "oom", ID: id, Service: "1"})
			bumpRestarts(g, id)
		}
	})
	g.start(false)
	d, job := g.deploy(g.svc, gateSnap)
	g.wait(job)
	if r := g.row(d); r.code != CodeOOM || !strings.Contains(r.reason, "256 MB") {
		t.Fatalf("%+v", r)
	}
}

// The restart is seen by the gate before the oom event has crossed the pipe: the gate
// keeps looking for up to OOMEventWait before it decides, so a slow event is still an
// oom, and one that never comes is a crash.
func TestOOMEventArrivingAfterTheRestartIsSeenStillCountsAsOOM(t *testing.T) {
	for _, tc := range []struct {
		name  string
		event bool
		code  string
	}{{"the event arrives one look late", true, CodeOOM}, {"no event ever", false, CodeExited}} {
		t.Run(tc.name, func(t *testing.T) {
			g, tr := oomRig(t)
			onInspect(g, func(n int, id string) {
				switch n {
				case 3:
					bumpRestarts(g, id) // the gate sees the count grow here, with no event yet
				case 4:
					if tc.event {
						tr.Note(agentops.Event{Action: "oom", ID: id, Service: "1"})
					}
				}
			})
			g.start(false)
			d, job := g.deploy(g.svc, gateSnap)
			g.wait(job)
			if r := g.row(d); r.code != tc.code {
				t.Fatalf("%+v", r)
			}
		})
	}
}

// The second look right before the switch keeps the baseline of the first: a restart
// after the gate passed fails the deploy before traffic moves (it used to be forgotten).
func TestRestartAfterTheGateFailsBeforeTheSwitch(t *testing.T) {
	g, tr := oomRig(t)
	g.ops.healthFn = func(context.Context, agentops.HealthArgs) (agentops.HealthResult, error) {
		return agentops.HealthResult{OK: true}, nil
	}
	var cid string
	onInspect(g, func(n int, id string) {
		if n == 1 {
			cid = id
		}
		if n == 3 && id == cid { // 1 confirm, 2 the gate (passes: 1 pass needed), 3 ensureTracked
			tr.Note(agentops.Event{Action: "oom", ID: id, Service: "1"})
			bumpRestarts(g, id)
		}
	})
	g.start(false)
	d, job := g.deploy(g.svc, func(s *Snapshot) { s.V, s.MemoryMB = SnapshotVersion, 128 })
	g.wait(job)
	r := g.row(d)
	if r.code != CodeOOM || !strings.Contains(r.reason, "before switching traffic") || !strings.Contains(r.reason, "128 MB") || r.appSafe != AppSafeYes {
		t.Fatalf("%+v", r)
	}
}
