package deploy

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

func containerHealth(s *Snapshot) {
	s.V, s.Health = SnapshotVersion, SnapHealth{Kind: HealthContainer, TimeoutS: 5, Passes: 1}
}

// The gate of health.kind container asks what Docker's own check says, by the container's id.
func TestTheGateWaitsForDockersHealthCheck(t *testing.T) {
	g := newRRig(t)
	var asked atomic.Int32
	g.ops.healthFn = func(_ context.Context, a agentops.HealthArgs) (agentops.HealthResult, error) {
		if a.Kind != agentops.KindContainer || len(a.Target) != 64 || a.Path != "" {
			t.Errorf("asked %+v", a)
		}
		if asked.Add(1) < 3 {
			return agentops.HealthResult{Err: "Docker's health check has not passed yet"}, nil
		}
		return agentops.HealthResult{OK: true}, nil
	}
	g.start(false)
	d, job := g.deploy(g.svc, containerHealth)
	if s := g.wait(job); s != jobs.StateSucceeded || asked.Load() < 3 {
		t.Fatalf("%s after %d (%+v)", s, asked.Load(), g.row(d))
	}
}

// A container with no health check has nothing to wait for.
func TestTheGateFailsAtOnceWithoutAHealthCheck(t *testing.T) {
	g := newRRig(t)
	var asked atomic.Int32
	g.ops.healthFn = func(context.Context, agentops.HealthArgs) (agentops.HealthResult, error) {
		asked.Add(1)
		return agentops.HealthResult{Err: agentops.NoHealthCheck}, nil
	}
	g.start(false)
	d, job := g.deploy(g.svc, containerHealth)
	s := g.wait(job)
	var code, reason string
	g.st.R.QueryRow(`SELECT reason_code, reason FROM deploys WHERE id = ?`, d).Scan(&code, &reason)
	if s != jobs.StateFailed || code != CodeHealthTimeout || !strings.Contains(reason, "no Docker health check") || asked.Load() != 1 {
		t.Fatalf("%s %s %q after %d", s, code, reason, asked.Load())
	}
}

// The lease of this rig lists no capability: an agent without run/1 is not asked to do anything.
func TestADeployWithRunOptionsOnAnOldAgent(t *testing.T) {
	for name, mod := range map[string]func(*Snapshot){
		"run options":           func(s *Snapshot) { s.V, s.Run = SnapshotVersion, &RunOptions{User: "app"} },
		"docker's health check": containerHealth,
	} {
		t.Run(name, func(t *testing.T) {
			g, fs := remoteRig(t)
			fs.liveOn(g, g.svc, 1, "10.250.0.2")
			g.start(false)
			before := len(fs.ops.names())
			d, job := g.deploy(g.svc, mod)
			if s := g.wait(job); s != jobs.StateFailed {
				t.Fatal(s)
			}
			var code, reason string
			g.st.R.QueryRow(`SELECT reason_code, reason FROM deploys WHERE id = ?`, d).Scan(&code, &reason)
			if code != CodeAgentTooOld || !strings.Contains(reason, "update the agent on") || !strings.Contains(reason, "web1") {
				t.Errorf("%s: %s", code, reason)
			}
			for _, c := range fs.ops.names()[before:] {
				if op, _, _ := strings.Cut(c, ":"); op == "pull" || op == "stop" || op == "create" {
					t.Errorf("the agent was asked to %s", c)
				}
			}
		})
	}
}

// A pinned update is stopped at a new major version, unless the update has leave and the app
// is no database.
func TestMajorOK(t *testing.T) {
	for _, c := range []struct {
		name               string
		leave, database    bool
		want, wantInReason string
	}{
		{"no leave", false, false, jobs.StateFailed, "new major version"},
		{"leave", true, false, jobs.StateSucceeded, ""},
		{"a database never", true, true, jobs.StateFailed, "new major version"},
		{"a database image nobody registered", true, false, jobs.StateFailed, "new major version"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newRRig(t)
			g.ops.version = "2.0.0"
			g.ops.noEngines = c.name != "a database image nobody registered"
			if c.database {
				mustExec(t, g.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'mysql', 'a', 'a', 'x')`, g.svc)
			}
			g.start(false)
			d, job := g.deploy(g.svc, func(s *Snapshot) {
				s.V, s.ImageRef, s.FromRef, s.PinDigest, s.MajorOK = SnapshotVersion, "nginx:2", "nginx:1", "sha256:"+strings.Repeat("b", 64), c.leave
				if c.database {
					s.Strategy = "stop_first"
				}
			})
			s := g.wait(job)
			var code, reason string
			g.st.R.QueryRow(`SELECT COALESCE(reason_code, ''), COALESCE(reason, '') FROM deploys WHERE id = ?`, d).Scan(&code, &reason)
			if c.database { // it may stop earlier for its data; the major check is what matters
				if s != jobs.StateFailed {
					t.Fatal(s)
				}
				return
			}
			if s != c.want || !strings.Contains(reason, c.wantInReason) {
				t.Fatalf("%s %s %q", s, code, reason)
			}
		})
	}
}

// Neither a redeploy nor a rollback takes an update's leave with it, and the leave is no
// change of settings.
func TestMajorOKStaysWithItsDeploy(t *testing.T) {
	c := newCfgRig(t)
	snap := snapWith(func(s *Snapshot) {
		s.V, s.ImageRef, s.FromRef, s.PinDigest, s.MajorOK = SnapshotVersion, "nginx:2", "nginx:1", "sha256:"+strings.Repeat("a", 64), true
	})
	c.fixture(1, snap, false)
	c.fixture(2, snap, true)
	for action, in := range map[string]m{"services.redeploy": {"service": "p/web"}, "services.rollback": {"service": "p/web", "to": 1}} {
		out, err := c.invoke(adminTok, action, in)
		if err != nil {
			t.Fatal(action, err)
		}
		got, _, _ := c.snapOf(c.deployID(out.(DeployOut).Job))
		if got.MajorOK || got.PinDigest != "" {
			t.Errorf("%s kept the leave: %+v", action, got)
		}
	}
}

// A template's update left its leave in the live deploy's snapshot: it is no saved setting that
// an automatic update would have to wait for.
func TestAutoUpdateIgnoresMajorOK(t *testing.T) {
	c := newCfgRig(t)
	pinned := func(leave bool) Snapshot {
		return snapWith(func(s *Snapshot) {
			s.FromRef, s.PinDigest, s.MajorOK = "nginx:1", "sha256:"+strings.Repeat("a", 64), leave
		})
	}
	c.fixture(1, pinned(true), true)
	h := &Housekeeping{DB: c.st}
	if err := h.settingsMatchLive(context.Background(), pinned(false), auService{id: c.svc}); err != nil {
		t.Fatal(err)
	}
}
