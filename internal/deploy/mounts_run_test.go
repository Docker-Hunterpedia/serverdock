package deploy

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// mountRig is the config rig with bind rules wired in (the fake host of volumes_test.go).
type mountRig struct {
	*cfgRig
	binds *fakeBinds
}

func newMountRig(t *testing.T) *mountRig {
	t.Helper()
	c := newCfgRig(t)
	b := &fakeBinds{links: map[string]string{}}
	c.runner.cfg.Binds = b
	return &mountRig{cfgRig: c, binds: b}
}

func (c *mountRig) dockerName(short string) string {
	return policy.VolumeDockerName(instance, c.svc, short)
}

// run opens the gate, waits for the job and returns the deploy's row.
func (c *mountRig) run(job int64, deploy int64) drow {
	c.t.Helper()
	c.sched.OpenGate()
	c.wait(job)
	return c.row(deploy)
}

func (c *mountRig) createdMounts() []string {
	c.ops.mu.Lock()
	defer c.ops.mu.Unlock()
	var out []string
	for _, s := range c.ops.specs {
		for _, m := range s.HostConfig.Mounts {
			out = append(out, fmt.Sprintf("%s:%s:%s:%v", m.Type, m.Source, m.Target, m.ReadOnly))
		}
	}
	return out
}

func indexOf(calls []string, prefix string) int {
	for i, c := range calls {
		if strings.HasPrefix(c, prefix) {
			return i
		}
	}
	return -1
}

// A writable volume makes the deploy stop-first (the maintenance page, the old
// version stopped before the new one starts), and the runner ensures the volume and
// mounts it by its Docker name before the container is created.
func TestWritableVolumeForcesStopFirst(t *testing.T) {
	c := newMountRig(t)
	c.addVolume("data", "/data", false)
	out := c.deployVia(rigWrite)
	d := c.deployID(out.Job)
	snap, _, _ := c.snapOf(d)
	if snap.Strategy != jobs.StrategyStopFirst || !snap.StrategyForced {
		t.Fatalf("the snapshot: %+v", snap)
	}
	r := c.run(out.Job, d)
	if r.status != StatusSucceeded {
		t.Fatalf("%+v", r)
	}
	// The stop-first stage list (a first deploy has no old version, so its gap stages are skipped).
	st := c.stages(d)
	if _, ok := st[StageMaintenance]; !ok || st[StageStopOldFirst] == "" {
		t.Errorf("a stop-first deploy has no gap stages: %v", st)
	}
	name := c.dockerName("data")
	calls := c.ops.names()
	ensure, create := indexOf(calls, "volume_ensure:"+name), indexOf(calls, "create:")
	if ensure < 0 || create < 0 || ensure > create {
		t.Errorf("volume_ensure must come before create: %v", calls)
	}
	if got := c.createdMounts(); len(got) != 1 || got[0] != "volume:"+name+":/data:false" {
		t.Errorf("the create body's mounts: %v", got)
	}
	c.ops.mu.Lock()
	owner := c.ops.vols[name]
	c.ops.mu.Unlock()
	if owner != c.svc {
		t.Errorf("the volume was ensured for service %d, want %d", owner, c.svc)
	}
}

// A read-only volume keeps blue-green: no gap.
func TestReadOnlyVolumeAllowsBlueGreen(t *testing.T) {
	c := newMountRig(t)
	c.addVolume("conf", "/conf", true)
	out := c.deployVia(rigWrite)
	d := c.deployID(out.Job)
	if snap, _, _ := c.snapOf(d); snap.Strategy != jobs.StrategyBlueGreen || snap.StrategyForced {
		t.Fatalf("the snapshot: %+v", snap)
	}
	if r := c.run(out.Job, d); r.status != StatusSucceeded {
		t.Fatalf("%+v", r)
	}
	if _, ok := c.stages(d)[StageMaintenance]; ok {
		t.Errorf("a blue-green deploy has a maintenance stage: %v", c.stages(d))
	}
	if got := c.createdMounts(); len(got) != 1 || got[0] != "volume:"+c.dockerName("conf")+":/conf:true" {
		t.Errorf("mounts: %v", got)
	}
}

// With no bind root a deploy that records a bind mount fails before anything is
// pulled (the check stage would refuse it too).
func TestBindMountFailsWithoutABindRoot(t *testing.T) {
	for name, rules := range map[string]BindPolicy{"no rules": nil, "rules without a root": &fakeBinds{off: true}} {
		c := newMountRig(t)
		c.runner.cfg.Binds = rules
		d, job := c.deploy(c.svc, func(s *Snapshot) {
			s.V, s.Strategy, s.StrategyForced = SnapshotVersion, jobs.StrategyBlueGreen, false
			s.Mounts = []SnapMount{{Kind: "bind", Source: "/srv/bind/a", Target: "/a", ReadOnly: true}}
		})
		r := c.run(job, d)
		if r.status != StatusFailed || r.code != CodePolicy || !strings.Contains(r.reason, "--bind-root") {
			t.Errorf("%s: %+v", name, r)
		}
		if c.ops.count("pull") != 0 || c.ops.count("create") != 0 || c.ops.count("volume_ensure") != 0 {
			t.Errorf("%s: work was done: %v", name, c.ops.names())
		}
	}
}

// A bind source is a real path: one that resolves elsewhere (a link, or one retargeted
// since it was saved) fails the deploy at the check stage; the real path is created as is.
func TestBindMountMustBeItsOwnRealPath(t *testing.T) {
	c := newMountRig(t)
	c.binds.links["/srv/bind/link"] = "/srv/bind/real"
	d, job := c.deploy(c.svc, func(s *Snapshot) {
		s.V = SnapshotVersion
		s.Mounts = []SnapMount{{Kind: "bind", Source: "/srv/bind/link", Target: "/a", ReadOnly: true}}
	})
	if r := c.run(job, d); r.status != StatusFailed || r.code != CodePolicy || !strings.Contains(r.reason, "no longer a real path") || c.ops.count("create") != 0 {
		t.Fatalf("a link: %+v", r)
	}
	d, job = c.deploy(c.svc, func(s *Snapshot) {
		s.V = SnapshotVersion
		s.Mounts = []SnapMount{{Kind: "bind", Source: "/srv/bind/real", Target: "/a", ReadOnly: true}}
	})
	if r := c.run(job, d); r.status != StatusSucceeded {
		t.Fatalf("%+v", r)
	}
	if got := c.createdMounts(); len(got) != 1 || got[0] != "bind:/srv/bind/real:/a:true" {
		t.Errorf("mounts: %v", got)
	}
}

// A bind source the rules refuse fails the deploy at the check stage, before any
// volume is made and before the create.
func TestBindSourceRefusedByTheRulesLeavesNoVolumeBehind(t *testing.T) {
	c := newMountRig(t)
	d, job := c.deploy(c.svc, func(s *Snapshot) {
		s.V = SnapshotVersion
		s.Mounts = []SnapMount{{Kind: "volume", Source: "data", Target: "/data", ReadOnly: true}, {Kind: "bind", Source: "/etc", Target: "/a", ReadOnly: true}}
	})
	r := c.run(job, d)
	if r.status != StatusFailed || r.code != CodePolicy || !strings.Contains(r.reason, "not allowed") {
		t.Fatalf("%+v", r)
	}
	if c.ops.count("volume_ensure") != 0 || c.ops.count("create") != 0 {
		t.Errorf("work was done: %v", c.ops.names())
	}
}

// A volume of the right name that is not ServerDock's: refused with the recovery text,
// and never retried.
func TestUnlabelledVolumeIsRefusedWithRecoveryText(t *testing.T) {
	c := newMountRig(t)
	name := c.dockerName("data")
	c.ops.volEnsureFn = func(string) error {
		return &agent.OpError{Code: agent.CodeRefusedUnowned, Msg: "the volume is not this service's ServerDock volume"}
	}
	c.addVolume("data", "/data", false)
	out := c.deployVia(rigWrite)
	d := c.deployID(out.Job)
	r := c.run(out.Job, d)
	if r.status != StatusFailed || r.code != CodePolicy {
		t.Fatalf("%+v", r)
	}
	for _, want := range []string{name, "never adopts", "docker volume rm " + name, "give the volume"} {
		if !strings.Contains(r.reason, want) {
			t.Errorf("the reason lacks %q: %s", want, r.reason)
		}
	}
	if c.ops.count("create") != 0 || c.ops.count("volume_ensure") != 1 {
		t.Errorf("calls: %v", c.ops.names())
	}
}

// Docker not answering while a volume is ensured is a transient failure that is retried.
func TestVolumeEnsureDockerTroubleIsRetried(t *testing.T) {
	c := newMountRig(t)
	n := 0
	c.ops.volEnsureFn = func(string) error {
		n++
		if n == 1 {
			return &agent.OpError{Code: agent.CodeDocker, Msg: "the Docker request failed"}
		}
		return nil
	}
	c.addVolume("data", "/data", true)
	out := c.deployVia(rigWrite)
	d := c.deployID(out.Job)
	if r := c.run(out.Job, d); r.status != StatusSucceeded || n != 2 {
		t.Fatalf("%+v ensures=%d", r, n)
	}
}

// The overlap rule at the check stage, from every source of "existing" (the save-time
// version is TestOverlapSeesQueuedAndRunningDeploysAndKeptContainers). Each case
// refuses the deploy with a policy failure, before the container is created.
func TestOverlapAtTheCheckStageSeesEverySource(t *testing.T) {
	type setup func(c *mountRig, other int64)
	cases := map[string]setup{
		"another service's current list": func(c *mountRig, other int64) {
			mustExec(c.t, c.st, `INSERT INTO service_volumes(service_id, kind, host_path, target, read_only, created_at) VALUES (?, 'bind', '/srv/bind/shared/x', '/x', 0, 'x')`, other)
		},
		"a queued deploy of another service": func(c *mountRig, other int64) {
			insertBindDeploy(c.t, c.st, other, "queued", "/srv/bind/shared/x")
		},
		"a running deploy of another service": func(c *mountRig, other int64) {
			insertBindDeploy(c.t, c.st, other, "running", "/srv/bind/shared/x")
		},
		"another service's live deploy": func(c *mountRig, other int64) {
			d := insertBindDeploy(c.t, c.st, other, "succeeded", "/srv/bind/shared/x")
			mustExec(c.t, c.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, other)
		},
		"a container kept for rollback (only Docker's list names it)": func(c *mountRig, other int64) {
			d := insertBindDeploy(c.t, c.st, other, "failed", "/srv/bind/shared/x")
			c.ops.mu.Lock()
			c.ops.extra = append(c.ops.extra, agentops.ListedContainer{ID: strings.Repeat("c", 64), State: "exited",
				Labels: agentops.ListedLabels{Service: itoa(other), Deploy: itoa(d), Attempt: "1"}})
			c.ops.mu.Unlock()
		},
		"the same service's live deploy (a changed path under it)": func(c *mountRig, other int64) {
			d := insertBindDeploy(c.t, c.st, c.svc, "succeeded", "/srv/bind/shared/x/deeper")
			mustExec(c.t, c.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, c.svc)
		},
	}
	for name, setup := range cases {
		c := newMountRig(t)
		other := c.service("db")
		setup(c, other)
		d, job := c.deploy(c.svc, func(s *Snapshot) {
			s.V = SnapshotVersion
			s.Mounts = []SnapMount{{Kind: "bind", Source: "/srv/bind/shared/x", Target: "/a", ReadOnly: true}}
		})
		r := c.run(job, d)
		if r.status != StatusFailed || r.code != CodePolicy || !strings.Contains(r.reason, "overlap") {
			t.Errorf("%s: %+v", name, r)
		}
		if c.ops.count("create") != 0 {
			t.Errorf("%s: the container was created", name)
		}
	}
	// And with nothing recorded elsewhere the same snapshot goes through.
	c := newMountRig(t)
	d, job := c.deploy(c.svc, func(s *Snapshot) {
		s.V = SnapshotVersion
		s.Mounts = []SnapMount{{Kind: "bind", Source: "/srv/bind/shared/x", Target: "/a", ReadOnly: true}}
	})
	if r := c.run(job, d); r.status != StatusSucceeded {
		t.Errorf("no overlap: %+v", r)
	}
}

// A rollback re-runs the check stage: a source that overlaps when the rollback runs
// refuses it, even though the target deploy itself was fine when it ran.
func TestRollbackRerunsTheOverlapCheck(t *testing.T) {
	c := newMountRig(t)
	other := c.service("db")
	c.addBind("/srv/bind/x", "/x", true)
	c.fixture(1, snapWith(func(s *Snapshot) { s.ImageID = testImageID }), true)
	c.fixture(2, snapWith(func(s *Snapshot) { s.ImageID = testImageID }), false)
	blocker := insertBindDeploy(t, c.st, other, "queued", "/srv/bind/x/inside")
	out := c.deployOut(c.invoke(rigWrite, "services.rollback", m{"service": "p/web", "to": 2}))
	d := c.deployID(out.Job)
	if snap, kind, _ := c.snapOf(d); kind != "rollback" || len(snap.Mounts) != 1 || snap.Mounts[0].Source != "/srv/bind/x" {
		t.Fatalf("the rollback's snapshot: %s %+v", kind, snap)
	}
	r := c.run(out.Job, d)
	if r.status != StatusFailed || r.code != CodePolicy || !strings.Contains(r.reason, "overlap") {
		t.Fatalf("%+v", r)
	}
	// The blocker goes away: the same rollback, queued again, passes the check.
	mustExec(t, c.st, `UPDATE deploys SET status = 'cancelled' WHERE id = ?`, blocker)
	out = c.deployOut(c.invoke(rigWrite, "services.rollback", m{"service": "p/web", "to": 2}))
	d = c.deployID(out.Job)
	c.wait(out.Job)
	if r := c.row(d); r.status != StatusSucceeded {
		t.Fatalf("after the blocker went: %+v", r)
	}
}

// QM3b-11 for a rollback: to a deploy of ANOTHER repository, a service with a bind mount
// needs a signed-in user with fresh two-factor confirmation; a rollback within the same
// repository is not affected.
func TestRollbackToAnotherRepositoryOfAServiceWithABindMountNeedsFreshTwoFactor(t *testing.T) {
	c := newMountRig(t)
	c.addBind("/srv/bind/x", "/x", true)
	other := snapWith(func(s *Snapshot) { s.ImageRef = "ghcr.io/acme/other:1"; s.ImageID = testImageID })
	c.fixture(1, other, false)
	c.fixture(2, snapWith(func(s *Snapshot) { s.ImageID = testImageID }), true) // nginx:1, live
	same := snapWith(func(s *Snapshot) { s.ImageRef = "nginx:0.9"; s.ImageID = testImageID })
	c.fixture(3, same, false)
	in := m{"service": "p/web", "to": 1}
	adminToken := actions.TokenActor("3", actions.RoleAdmin, actions.ScopeAdmin)
	_, err0 := c.invoke(adminToken, "services.rollback", in)
	var de0 *actions.DeniedError
	if !errors.Is(err0, actions.ErrDenied) || (errors.As(err0, &de0) && de0.Code == "mfa_required") {
		t.Errorf("an admin token: %v (the denial must not ask for two-factor)", err0)
	}
	stale := c.adminSession("sess-stale", time.Now().Add(-time.Minute))
	_, err := c.invoke(stale, "services.rollback", in)
	var de *actions.DeniedError
	if !errors.As(err, &de) || de.Code != "mfa_required" {
		t.Errorf("a stale session: %v", err)
	}
	if n := c.rows(`SELECT COUNT(*) FROM jobs`); n != 0 {
		t.Errorf("a refused rollback queued %d jobs", n)
	}
	fresh := c.adminSession("sess-fresh", time.Now().Add(time.Hour))
	if _, err := c.invoke(fresh, "services.rollback", in); err != nil {
		t.Errorf("fresh two-factor: %v", err)
	}
	// Within the repository (nginx:1 to nginx:0.9) a write token may still roll back.
	if _, err := c.invoke(rigWrite, "services.rollback", m{"service": "p/web", "to": 3}); err != nil {
		t.Errorf("a rollback within the repository: %v", err)
	}
}
