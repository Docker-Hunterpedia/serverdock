package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// A rig with every action a deploy touches: the service actions (a never-run
// scheduler: gate closed), the env actions, and fixtures for deploys that were once
// live.
type cfgRig struct {
	*rrig
	box *secretbox.Box
}

func newCfgRig(t *testing.T) *cfgRig {
	t.Helper()
	g := newRRig(t)
	g.start(true) // the gate stays closed: queued deploys are looked at, not run
	g.host = &fakeFacts{facts: dockerapi.HostFacts{Version: "29.9.3", MemTotal: 2 << 30, NCPU: 4}}
	g.runner.cfg.Host = g.host
	box := testBox(t, 7)
	g.runner.cfg.Box = box
	g.services()
	RegisterEnvActions(g.reg, EnvDeps{DB: g.st, Box: box, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	return &cfgRig{rrig: g, box: box}
}

var cfgIP int

// fixture adds a deploy that was once live (committed), with snapshot s and the image
// pinned; live makes it the service's active deploy.
func (c *cfgRig) fixture(number int, s Snapshot, live bool) int64 {
	c.t.Helper()
	raw, err := s.Marshal()
	if err != nil {
		c.t.Fatal(err)
	}
	cfgIP++
	d := addDeployWithSnap(c.t, c.st, c.svc, number, "succeeded", fmt.Sprintf("10.250.9.%d", cfgIP%250+2), string(raw))
	mustExec(c.t, c.st, `UPDATE deploys SET image_id = ?, committed_at = 'x', finished_at = 'x' WHERE id = ?`, testImageID, d)
	if live {
		mustExec(c.t, c.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, c.svc)
	}
	return d
}

// envVersion seals a version and returns its row id (it does not point the service at it).
func (c *cfgRig) envVersion(version int, vars ...envDocVar) int64 {
	c.t.Helper()
	pt, _ := json.Marshal(envDoc{V: envDocVersion, Vars: vars})
	ct, err := c.box.Seal(envAAD(c.svc, version), pt)
	if err != nil {
		c.t.Fatal(err)
	}
	flags := []nameFlag{}
	for _, v := range vars {
		flags = append(flags, nameFlag{Name: v.Name, Secret: v.Secret, Ref: v.Ref})
	}
	names, _ := json.Marshal(flags)
	mustExec(c.t, c.st, `INSERT INTO service_env_versions(service_id, version, ciphertext, names_json, actor_kind, actor_id, created_at) VALUES (?, ?, ?, ?, 'user', '1', 'x')`, c.svc, version, ct, string(names))
	var id int64
	c.st.R.QueryRow(`SELECT id FROM service_env_versions WHERE service_id = ? AND version = ?`, c.svc, version).Scan(&id)
	return id
}

func (c *cfgRig) pointAt(id int64) {
	c.t.Helper()
	mustExec(c.t, c.st, `UPDATE services SET env_version_id = ? WHERE id = ?`, id, c.svc)
}

func (c *cfgRig) addVolume(name, target string, ro bool) {
	c.t.Helper()
	r := 0
	if ro {
		r = 1
	}
	mustExec(c.t, c.st, `INSERT INTO service_volumes(service_id, kind, name, target, read_only, created_at) VALUES (?, 'volume', ?, ?, ?, 'x')`, c.svc, name, target, r)
}

func (c *cfgRig) addBind(path, target string, ro bool) {
	c.t.Helper()
	r := 0
	if ro {
		r = 1
	}
	mustExec(c.t, c.st, `INSERT INTO service_volumes(service_id, kind, host_path, target, read_only, created_at) VALUES (?, 'bind', ?, ?, ?, 'x')`, c.svc, path, target, r)
}

func (c *cfgRig) timeoutOf(job int64) int {
	c.t.Helper()
	j, err := c.js.Get(context.Background(), job)
	if err != nil {
		c.t.Fatal(err)
	}
	return j.TimeoutS
}

func snapWith(f func(*Snapshot)) Snapshot {
	s := baseSnap()
	s.V = SnapshotVersion
	s.ImageRef = "nginx:1"
	if f != nil {
		f(&s)
	}
	return s
}

func sv(id int64, number int) func(*Snapshot) {
	return func(s *Snapshot) { s.EnvVersion, s.EnvVersionID = number, id }
}

func (c *cfgRig) deployVia(a actions.Actor) DeployOut {
	c.t.Helper()
	return c.deployOut(c.invoke(a, "services.deploy", m{"service": "p/web"}))
}

// A redeploy is how a variable change is applied: it takes the service's CURRENT env
// version, not the live deploy's.
func TestRedeployTakesTheCurrentEnvVersion(t *testing.T) {
	c := newCfgRig(t)
	v1 := c.envVersion(1, envDocVar{Name: "A", Value: "one"})
	v2 := c.envVersion(2, envDocVar{Name: "A", Value: "two"})
	c.fixture(1, snapWith(sv(v1, 1)), true)
	c.pointAt(v2)
	out := c.deployOut(c.invoke(rigWrite, "services.redeploy", m{"service": "p/web"}))
	s, kind, _ := c.snapOf(c.deployID(out.Job))
	if kind != "redeploy" || s.EnvVersion != 2 || s.EnvVersionID != v2 {
		t.Fatalf("%s: env %d/%d, want 2/%d", kind, s.EnvVersion, s.EnvVersionID, v2)
	}
	// And a plain deploy takes it too.
	out = c.deployVia(rigWrite)
	if s, _, _ := c.snapOf(c.deployID(out.Job)); s.EnvVersionID != v2 {
		t.Errorf("a plain deploy: %+v", s)
	}
}

// A rollback takes its TARGET's env version, and the service's mounts and limits now.
func TestRollbackTakesTheTargetsEnvVersion(t *testing.T) {
	c := newCfgRig(t)
	v1 := c.envVersion(1, envDocVar{Name: "A", Value: "one"})
	v2 := c.envVersion(2, envDocVar{Name: "A", Value: "two"})
	c.fixture(1, snapWith(sv(v1, 1)), false)
	c.fixture(2, snapWith(sv(v2, 2)), true)
	c.pointAt(v2)
	mustExec(t, c.st, `UPDATE services SET memory_mb = 256, cpus_milli = 500, no_new_privileges = 1 WHERE id = ?`, c.svc)
	out := c.deployOut(c.invoke(adminTok, "services.rollback", m{"service": "p/web", "to": 1}))
	s, kind, _ := c.snapOf(c.deployID(out.Job))
	if kind != "rollback" || s.EnvVersion != 1 || s.EnvVersionID != v1 {
		t.Fatalf("%s: env %d/%d, want 1/%d", kind, s.EnvVersion, s.EnvVersionID, v1)
	}
	if s.MemoryMB != 256 || s.CPUsMilli != 500 || !s.NoNewPrivileges {
		t.Errorf("a rollback must keep the limits of now: %+v", s)
	}
}

func TestRollbackToBlueGreenIsStopFirstWhenTheServiceHasAWritableVolume(t *testing.T) {
	c := newCfgRig(t)
	c.fixture(1, snapWith(nil), false) // ran blue-green, before the service had a volume
	c.fixture(2, snapWith(nil), true)
	c.addVolume("data", "/data", false)
	out := c.deployOut(c.invoke(rigWrite, "services.rollback", m{"service": "p/web", "to": 1}))
	s, _, _ := c.snapOf(c.deployID(out.Job))
	if s.Strategy != jobs.StrategyStopFirst || !s.StrategyForced || len(s.Mounts) != 1 || s.Mounts[0].Source != "data" || s.Mounts[0].ReadOnly {
		t.Fatalf("%+v", s)
	}
	want, _ := jobs.TimeoutSeconds(jobs.Settings{Strategy: jobs.StrategyStopFirst, HealthTimeoutS: s.Health.TimeoutS, DrainS: s.DrainS, StopGraceS: s.StopGraceS})
	if got := c.timeoutOf(out.Job); got != want {
		t.Errorf("timeout_s %d, want %d (stop-first)", got, want)
	}
	// A read-only volume does not force it.
	mustExec(t, c.st, `UPDATE service_volumes SET read_only = 1`)
	out = c.deployOut(c.invoke(rigWrite, "services.rollback", m{"service": "p/web", "to": 1}))
	if s, _, _ := c.snapOf(c.deployID(out.Job)); s.Strategy != jobs.StrategyBlueGreen || s.StrategyForced || len(s.Mounts) != 1 {
		t.Errorf("read-only volume: %+v", s)
	}
	// A rollback to a target that was itself forced keeps the SETTING it was made from:
	// with the volume gone the service is blue-green again.
	forced := snapWith(func(s *Snapshot) {
		s.Strategy, s.StrategyForced, s.Mounts = jobs.StrategyStopFirst, true, []SnapMount{{Kind: "volume", Source: "data", Target: "/data"}}
	})
	c.fixture(10, forced, false)
	mustExec(t, c.st, `DELETE FROM service_volumes`)
	out = c.deployOut(c.invoke(rigWrite, "services.rollback", m{"service": "p/web", "to": 10}))
	if s, _, _ := c.snapOf(c.deployID(out.Job)); s.Strategy != jobs.StrategyBlueGreen || s.StrategyForced || len(s.Mounts) != 0 {
		t.Errorf("target forced by a volume the service no longer has: %+v", s)
	}
}

func TestSetVolumesAfterEnqueueDoesNotChangeTheQueuedDeploy(t *testing.T) {
	c := newCfgRig(t)
	out := c.deployVia(rigWrite)
	d := c.deployID(out.Job)
	before, _, _ := c.snapOf(d)
	timeout := c.timeoutOf(out.Job)
	// What set_volumes, set_resources and env_set write, written directly (their actions
	// come in later steps): the queued deploy keeps its snapshot and its timeout.
	c.addVolume("data", "/data", false)
	mustExec(t, c.st, `UPDATE services SET memory_mb = 128, cpus_milli = 100, no_new_privileges = 1 WHERE id = ?`, c.svc)
	c.pointAt(c.envVersion(1, envDocVar{Name: "A", Value: "one"}))
	after, _, _ := c.snapOf(d)
	if fmt.Sprintf("%+v", before) != fmt.Sprintf("%+v", after) || len(after.Mounts) != 0 || after.MemoryMB != 0 || after.EnvVersionID != 0 {
		t.Fatalf("the queued snapshot changed:\nbefore %+v\nafter  %+v", before, after)
	}
	if c.timeoutOf(out.Job) != timeout {
		t.Error("the queued job's timeout changed")
	}
	// The next deploy sees the change, and its timeout follows its effective strategy.
	out2 := c.deployVia(rigWrite)
	next, _, _ := c.snapOf(c.deployID(out2.Job))
	if len(next.Mounts) != 1 || next.MemoryMB != 128 || next.CPUsMilli != 100 || !next.NoNewPrivileges || next.EnvVersion != 1 || next.Strategy != jobs.StrategyStopFirst || !next.StrategyForced {
		t.Fatalf("%+v", next)
	}
	if c.timeoutOf(out2.Job) <= timeout {
		t.Errorf("timeout %d did not grow for stop-first (was %d)", c.timeoutOf(out2.Job), timeout)
	}
}

func TestTimeoutDerivedFromTheEffectiveStrategy(t *testing.T) {
	c := newCfgRig(t)
	mustExec(t, c.st, `UPDATE services SET strategy = 'stop_first' WHERE id = ?`, c.svc)
	setting := func(strategy string, s Snapshot) int {
		want, err := jobs.TimeoutSeconds(jobs.Settings{Strategy: strategy, HealthTimeoutS: s.Health.TimeoutS, DrainS: s.DrainS, StopGraceS: s.StopGraceS})
		if err != nil {
			t.Fatal(err)
		}
		return want
	}
	out := c.deployVia(rigWrite) // stop_first by setting
	s, _, _ := c.snapOf(c.deployID(out.Job))
	if s.StrategyForced || c.timeoutOf(out.Job) != setting(jobs.StrategyStopFirst, s) {
		t.Errorf("stop-first by setting: forced=%v timeout %d", s.StrategyForced, c.timeoutOf(out.Job))
	}
	mustExec(t, c.st, `UPDATE services SET strategy = 'blue_green' WHERE id = ?`, c.svc)
	out = c.deployVia(rigWrite)
	s, _, _ = c.snapOf(c.deployID(out.Job))
	if c.timeoutOf(out.Job) != setting(jobs.StrategyBlueGreen, s) {
		t.Errorf("blue-green: timeout %d", c.timeoutOf(out.Job))
	}
	c.addVolume("data", "/data", false)
	out = c.deployVia(rigWrite)
	s, _, _ = c.snapOf(c.deployID(out.Job))
	if !s.StrategyForced || c.timeoutOf(out.Job) != setting(jobs.StrategyStopFirst, s) {
		t.Errorf("forced: %+v timeout %d", s.StrategyForced, c.timeoutOf(out.Job))
	}
}

// A job queued before M3b (a v1 snapshot) keeps its timeout_s whatever the service
// has now: nothing recomputes it.
func TestQueuedM3aJobKeepsItsTimeout(t *testing.T) {
	g := newRRig(t)
	g.start(true)
	d, job := g.deploy(g.svc) // a v1 snapshot, blue-green
	j, _ := g.js.Get(context.Background(), job)
	timeout := j.TimeoutS
	mustExec(t, g.st, `INSERT INTO service_volumes(service_id, kind, name, target, read_only, created_at) VALUES (?, 'volume', 'data', '/data', 0, 'x')`, g.svc)
	g.sched.OpenGate()
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("job %s: %+v", s, g.row(d))
	}
	if j, _ = g.js.Get(context.Background(), job); j.TimeoutS != timeout {
		t.Errorf("timeout_s %d, was %d", j.TimeoutS, timeout)
	}
	if s, _, _ := g.snapOf(d); len(s.Mounts) != 0 || s.Strategy != jobs.StrategyBlueGreen {
		t.Errorf("an M3a snapshot gained a mount: %+v", s)
	}
}

func TestWriteTokenRollbackToAnotherEnvVersionNeedsAdmin(t *testing.T) {
	c := newCfgRig(t)
	v1 := c.envVersion(1, envDocVar{Name: "A", Value: "one"})
	v2 := c.envVersion(2, envDocVar{Name: "A", Value: "two", Secret: false})
	c.fixture(1, snapWith(sv(v1, 1)), false)
	c.fixture(2, snapWith(sv(v2, 2)), false)
	c.fixture(3, snapWith(sv(v2, 2)), true)
	c.pointAt(v2)
	// To another env version: a write token is refused, with the reason; an admin is not.
	_, err := c.invoke(rigWrite, "services.rollback", m{"service": "p/web", "to": 1})
	var de *actions.DeniedError
	if !errors.As(err, &de) || !strings.Contains(de.Reason, "environment variables") {
		t.Fatalf("write token: %v", err)
	}
	if n := countRows(t, c.st, "jobs"); n != 0 {
		t.Errorf("a refused rollback queued %d jobs", n)
	}
	// To a deploy that ran the CURRENT version: allowed for a write token.
	if _, err := c.invoke(rigWrite, "services.rollback", m{"service": "p/web", "to": 2}); err != nil {
		t.Errorf("same env version: %v", err)
	}
	// The rule is checked in the enqueue transaction: an env_set that lands after the
	// request read the service, before its enqueue, is seen. (Simulated through the
	// check the transaction runs; TestEnqueueTransactionRechecksWhatTheRequestRead, a testhooks test, does it for real.)
	if _, err := c.invoke(adminTok, "services.rollback", m{"service": "p/web", "to": 1}); err != nil {
		t.Errorf("admin token: %v", err)
	}
	// A target with no variables (a pre-M3b deploy) against a service that has some is
	// another env version too.
	c.fixture(20, snapWith(nil), false)
	if _, err := c.invoke(rigWrite, "services.rollback", m{"service": "p/web", "to": 20}); !errors.As(err, &de) {
		t.Errorf("no variables vs some: %v", err)
	}
}

func TestEnvLostRefusesDeployRedeployRollback(t *testing.T) {
	c := newCfgRig(t)
	c.fixture(1, snapWith(nil), false)
	c.fixture(2, snapWith(nil), true)
	mustExec(t, c.st, `UPDATE services SET env_lost = 1 WHERE id = ?`, c.svc)
	for name, in := range map[string]m{"services.deploy": {"service": "p/web"}, "services.redeploy": {"service": "p/web"}, "services.rollback": {"service": "p/web", "to": 1}} {
		_, err := c.invoke(adminTok, name, in)
		if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "lost with the master key") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := countRows(t, c.st, "jobs"); n != 0 {
		t.Errorf("%d jobs queued", n)
	}
	o := must[ServiceOut](c.svcRig(), "services.get", m{"service": "p/web"})
	if !o.EnvLost {
		t.Error("services.get does not say env_lost")
	}
}

// svcRig adapts the rrig's registry for must[].
func (c *cfgRig) svcRig() *svcRig { return &svcRig{t: c.t, st: c.st, reg: c.reg, r: c.routes} }

// A rollback to a version whose variables were pruned is refused (409), and so is one
// whose variables are gone when the enqueue transaction runs.
func TestRollbackToAPrunedEnvVersionIsRefused(t *testing.T) {
	c := newCfgRig(t)
	v1 := c.envVersion(1, envDocVar{Name: "A", Value: "one"})
	v2 := c.envVersion(2, envDocVar{Name: "A", Value: "two"})
	c.fixture(1, snapWith(sv(v1, 1)), false)
	c.fixture(2, snapWith(sv(v2, 2)), true)
	c.pointAt(v2)
	mustExec(t, c.st, `DELETE FROM service_env_versions WHERE id = ?`, v1)
	_, err := c.invoke(adminTok, "services.rollback", m{"service": "p/web", "to": 1})
	if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "removed") {
		t.Fatalf("%v", err)
	}
}

// A queued deploy whose variables are lost (or deleted, or another service's) before
// it runs fails closed at the check stage; nothing is created.
func TestRunTimeRefusesLostGoneAndForeignEnvVersions(t *testing.T) {
	cases := map[string]struct {
		prep func(c *cfgRig) int64 // returns the env version id to put in the snapshot
		code string
	}{
		"lost after queuing": {func(c *cfgRig) int64 {
			id := c.envVersion(1, envDocVar{Name: "A", Value: "one"})
			mustExec(t, c.st, `UPDATE services SET env_lost = 1 WHERE id = ?`, c.svc)
			return id
		}, CodeEnvLost},
		"version deleted": {func(c *cfgRig) int64 {
			id := c.envVersion(1, envDocVar{Name: "A", Value: "one"})
			mustExec(t, c.st, `DELETE FROM service_env_versions WHERE id = ?`, id)
			return id
		}, CodeEnvGone},
		"another service's version": {func(c *cfgRig) int64 {
			other := c.service("other")
			pt, _ := json.Marshal(envDoc{V: envDocVersion, Vars: []envDocVar{{Name: "A", Value: "theirs"}}})
			ct, _ := c.box.Seal(envAAD(other, 1), pt)
			mustExec(t, c.st, `INSERT INTO service_env_versions(service_id, version, ciphertext, names_json, actor_kind, actor_id, created_at) VALUES (?, 1, ?, '[]', 'user', '1', 'x')`, other, ct)
			var id int64
			c.st.R.QueryRow(`SELECT id FROM service_env_versions WHERE service_id = ?`, other).Scan(&id)
			return id
		}, CodeEnvGone},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := newCfgRig(t)
			id := tc.prep(c)
			d, job := c.deploy(c.svc, sv(id, 1), func(s *Snapshot) { s.V = SnapshotVersion })
			c.sched.OpenGate()
			if s := c.wait(job); s != jobs.StateFailed {
				t.Fatalf("job %s", s)
			}
			r := c.row(d)
			if r.status != StatusFailed || r.code != tc.code || r.stage != StageCheck {
				t.Fatalf("%+v", r)
			}
			if c.ops.count("create") != 0 || !c.noContainers() {
				t.Error("a container was created for a deploy that failed closed")
			}
			if strings.Contains(r.reason, "theirs") || strings.Contains(r.reason, "one") && strings.Contains(r.reason, "A=") {
				t.Errorf("the reason holds a value: %q", r.reason)
			}
		})
	}
	t.Run("no key", func(t *testing.T) {
		c := newCfgRig(t)
		id := c.envVersion(1, envDocVar{Name: "A", Value: "one"})
		c.runner.cfg.Box = nil
		d, job := c.deploy(c.svc, sv(id, 1), func(s *Snapshot) { s.V = SnapshotVersion })
		c.sched.OpenGate()
		c.wait(job)
		if r := c.row(d); r.status != StatusFailed || r.code != CodeEnvUnreadable {
			t.Fatalf("%+v", r)
		}
	})
}

// The runner gives the container the variables of the snapshot's version (plain and
// secret), then the four context variables; a variable of the same name as a context
// variable cannot be saved, and one that got into a version anyway is refused at the
// check stage. The limits and no-new-privileges of the snapshot are applied.
func TestContextVariablesAreSetAndCannotBeOverridden(t *testing.T) {
	c := newCfgRig(t)
	id := c.envVersion(1, envDocVar{Name: "PLAIN", Value: "plain-value-1"}, envDocVar{Name: "TOKEN", Value: "SECRET-value-1234", Secret: true})
	d, job := c.deploy(c.svc, sv(id, 1), func(s *Snapshot) {
		s.V, s.MemoryMB, s.CPUsMilli, s.NoNewPrivileges = SnapshotVersion, 256, 500, true
	})
	c.sched.OpenGate()
	if s := c.wait(job); s != jobs.StateSucceeded {
		t.Fatalf("job %s: %+v", s, c.row(d))
	}
	c.ops.mu.Lock()
	spec := c.ops.specs[len(c.ops.specs)-1]
	c.ops.mu.Unlock()
	want := []string{"PLAIN=plain-value-1", "TOKEN=SECRET-value-1234", "SD_DEPLOY_ID=" + fmt.Sprint(d), "SD_ENV=production", "SD_FQDN=", "SD_COMMIT="}
	if strings.Join(spec.Env, "|") != strings.Join(want, "|") {
		t.Errorf("env %q, want %q", spec.Env, want)
	}
	if spec.HostConfig.Memory != 256<<20 || spec.HostConfig.NanoCpus != 500_000_000 || len(spec.HostConfig.SecurityOpt) != 1 {
		t.Errorf("limits: %+v", spec.HostConfig)
	}
	// A saved variable cannot be named like a context variable.
	_, err := c.invoke(adminTok, "services.env_set", m{"service": "p/web", "base_version": 0, "vars": []m{{"name": "SD_ENV", "value": "staging", "secret": false}}})
	if !errors.Is(err, actions.ErrInvalidInput) {
		t.Errorf("env_set of SD_ENV: %v", err)
	}
	// One planted in a version (a tampered database) is refused when the container is built.
	bad := c.envVersion(2, envDocVar{Name: "SD_ENV", Value: "staging"})
	d2, job2 := c.deploy(c.svc, sv(bad, 2), func(s *Snapshot) { s.V = SnapshotVersion })
	if s := c.wait(job2); s != jobs.StateFailed {
		t.Fatalf("job %s", s)
	}
	if r := c.row(d2); r.code != CodePolicy {
		t.Errorf("%+v", r)
	}
}

func TestPendingChangesComparesWithTheActiveSnapshot(t *testing.T) {
	c := newCfgRig(t)
	get := func() ServiceOut { return must[ServiceOut](c.svcRig(), "services.get", m{"service": "p/web"}) }
	if o := get(); len(o.PendingChanges) != 0 || o.EffectiveStrategy != "blue_green" || o.EnvLost {
		t.Fatalf("nothing live: %+v", o)
	}
	v1 := c.envVersion(1, envDocVar{Name: "A", Value: "one"})
	c.pointAt(v1)
	if o := get(); len(o.PendingChanges) != 0 {
		t.Errorf("nothing is live, so nothing is pending: %v", o.PendingChanges)
	}
	c.fixture(1, snapWith(sv(v1, 1)), true)
	if o := get(); len(o.PendingChanges) != 0 {
		t.Errorf("the live deploy runs the current configuration: %v", o.PendingChanges)
	}
	// A new env version, a writable volume, limits.
	v2 := c.envVersion(2, envDocVar{Name: "A", Value: "two"})
	c.pointAt(v2)
	if o := get(); strings.Join(o.PendingChanges, ",") != "environment" {
		t.Errorf("env: %v", o.PendingChanges)
	}
	// Saving the live version again (pointer back) clears it: the comparison is with the
	// live snapshot, not with the previous save.
	c.pointAt(v1)
	if o := get(); len(o.PendingChanges) != 0 {
		t.Errorf("back to the live version: %v", o.PendingChanges)
	}
	c.addVolume("data", "/data", false)
	mustExec(t, c.st, `UPDATE services SET memory_mb = 128, cpus_milli = 100, no_new_privileges = 1 WHERE id = ?`, c.svc)
	o := get()
	if strings.Join(o.PendingChanges, ",") != "storage,memory,cpus,no_new_privileges" || o.EffectiveStrategy != "stop_first" || o.Strategy != "blue_green" {
		t.Errorf("%v %s %s", o.PendingChanges, o.EffectiveStrategy, o.Strategy)
	}
	lst := must[ServicesOut](c.svcRig(), "services.list", m{})
	if len(lst.Services) != 1 || strings.Join(lst.Services[0].PendingChanges, ",") != "storage,memory,cpus,no_new_privileges" {
		t.Errorf("list: %+v", lst.Services)
	}
}

// ---- services.create with env ----

func newCreateEnvRig(t *testing.T, box *secretbox.Box) *svcRig {
	t.Helper()
	return newSvcRig(t, func(d *ServiceDeps) { d.Box = box })
}

func TestCreateWithEnvIsOneTransaction(t *testing.T) {
	g := newCreateEnvRig(t, testBox(t, 7))
	out, err := callAs[ServiceChangeOut](g, adminActor(), "services.create", m{"project": "p", "name": "web", "image_ref": "nginx:1",
		"env": []m{{"name": "PLAIN", "value": "plain-value-1"}, {"name": "TOKEN", "value": "SECRET-value-1234", "secret": true}}})
	if err != nil {
		t.Fatal(err)
	}
	var versions int
	var cur, vid sql.NullInt64
	g.st.R.QueryRow(`SELECT count(*), (SELECT env_version_id FROM services WHERE name = 'web') FROM service_env_versions`).Scan(&versions, &cur)
	g.st.R.QueryRow(`SELECT id FROM service_env_versions WHERE version = 1`).Scan(&vid)
	if versions != 1 || !cur.Valid || cur.Int64 != vid.Int64 || out.Service.Service != "p/web" {
		t.Fatalf("%d versions, pointer %v", versions, cur)
	}
	// What was saved is readable through the env actions, secret flag included.
	e := &envRig{svcRig: g, box: testBox(t, 7)}
	RegisterEnvActions(g.reg, EnvDeps{DB: g.st, Box: e.box})
	got := e.get()
	if got.Version != 1 || len(got.Vars) != 2 {
		t.Fatalf("%+v", got)
	}
	// A failure while the variables are written leaves no service and no project.
	mustExec(t, g.st, `CREATE TRIGGER fail_env_version BEFORE INSERT ON service_env_versions BEGIN SELECT RAISE(ABORT, 'boom'); END`)
	_, err = callAs[ServiceChangeOut](g, adminActor(), "services.create", m{"project": "q", "name": "api", "image_ref": "nginx:1",
		"env": []m{{"name": "A", "value": "one"}}})
	if err == nil {
		t.Fatal("create succeeded although its variables could not be written")
	}
	if n := countRows(t, g.st, "services"); n != 1 {
		t.Errorf("%d services: the half-created one stayed", n)
	}
	var p int
	g.st.R.QueryRow(`SELECT count(*) FROM projects WHERE name = 'q'`).Scan(&p)
	if p != 0 {
		t.Error("the project of the failed create stayed")
	}
	// No key: a create with variables is a 503 and writes nothing; one without is fine.
	g2 := newCreateEnvRig(t, nil)
	_, err = callAs[ServiceChangeOut](g2, adminActor(), "services.create", m{"project": "p", "name": "web", "image_ref": "nginx:1", "env": []m{{"name": "A", "value": "one"}}})
	if !errors.Is(err, actions.ErrUnavailable) || countRows(t, g2.st, "services") != 0 {
		t.Errorf("no key: %v", err)
	}
	if _, err := callAs[ServiceChangeOut](g2, adminActor(), "services.create", m{"project": "p", "name": "web", "image_ref": "nginx:1"}); err != nil {
		t.Errorf("no variables, no key: %v", err)
	}
	// Rules: the same as env_set, and keep has nothing to keep.
	for name, env := range map[string][]m{
		"short secret":   {{"name": "A", "value": "short", "secret": true}},
		"bad name":       {{"name": "1A", "value": "x"}},
		"reserved name":  {{"name": "SD_ENV", "value": "x"}},
		"duplicate name": {{"name": "A", "value": "x"}, {"name": "A", "value": "y"}},
		"keep":           {{"name": "A", "secret": true, "keep": true}},
	} {
		_, err := callAs[ServiceChangeOut](g, adminActor(), "services.create", m{"project": "p", "name": "x1", "image_ref": "nginx:1", "env": env})
		if !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestServicesCreateAuditRowsHoldNoEnvValues(t *testing.T) {
	g := newCreateEnvRig(t, testBox(t, 7))
	_, err := callAs[ServiceChangeOut](g, adminActor(), "services.create", m{"project": "p", "name": "web", "image_ref": "nginx:1",
		"env": []m{{"name": "PLAIN", "value": plainSentinel}, {"name": "TOKEN", "value": secretSentinel, "secret": true}}})
	if err != nil {
		t.Fatal(err)
	}
	// A refused create audits too (the variables are in its input).
	callAs[ServiceChangeOut](g, adminActor(), "services.create", m{"project": "p", "name": "web", "image_ref": "nginx:1", "env": []m{{"name": "TOKEN", "value": secretSentinel, "secret": true}}})
	rows, err := g.st.R.Query(`SELECT args_json || target || error FROM audit_log WHERE action = 'services.create'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var all string
		rows.Scan(&all)
		n++
		if strings.Contains(all, secretSentinel) || strings.Contains(all, plainSentinel) {
			t.Errorf("an audit row holds a value: %s", all)
		}
	}
	if n < 2 {
		t.Fatalf("%d audit rows: the check proves nothing", n)
	}
	if b := dbBytes(t, g.st.Dir); strings.Contains(string(b), secretSentinel) || strings.Contains(string(b), plainSentinel) {
		t.Error("a plaintext value is in the database bytes")
	}
}

var _ = policy.MaxMounts

// The enqueue transaction compares the configuration it freezes with what is there
// now: a set_volumes, set_resources, env_set or forget that landed after the request
// read the service refuses the request (409) instead of queuing a stale snapshot.
func TestEnqueueRefusesAConfigurationThatChangedUnderIt(t *testing.T) {
	c := newCfgRig(t)
	was, err := loadFrozen(context.Background(), c.st.R, c.svc)
	if err != nil {
		t.Fatal(err)
	}
	check := func(withEnv bool) error {
		return c.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
			_, err := checkFrozen(context.Background(), tx, c.svc, was, withEnv)
			return err
		})
	}
	if err := check(true); err != nil {
		t.Fatalf("nothing changed: %v", err)
	}
	for name, change := range map[string]func(){
		"a volume":   func() { c.addVolume("data", "/data", true) },
		"memory":     func() { mustExec(t, c.st, `UPDATE services SET memory_mb = 64 WHERE id = ?`, c.svc) },
		"cpus":       func() { mustExec(t, c.st, `UPDATE services SET cpus_milli = 50 WHERE id = ?`, c.svc) },
		"privileges": func() { mustExec(t, c.st, `UPDATE services SET no_new_privileges = 1 WHERE id = ?`, c.svc) },
	} {
		change()
		if err := check(true); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "changed while") {
			t.Errorf("%s: %v", name, err)
		}
		mustExec(t, c.st, `DELETE FROM service_volumes`)
		mustExec(t, c.st, `UPDATE services SET memory_mb = NULL, cpus_milli = NULL, no_new_privileges = 0 WHERE id = ?`, c.svc)
	}
	// The env version counts for a deploy and a redeploy, not for a rollback (its own
	// comes from its target).
	c.pointAt(c.envVersion(1, envDocVar{Name: "A", Value: "one"}))
	if err := check(true); !errors.Is(err, actions.ErrConflict) {
		t.Errorf("env version: %v", err)
	}
	if err := check(false); err != nil {
		t.Errorf("a rollback ignores the env version: %v", err)
	}
	mustExec(t, c.st, `UPDATE services SET env_lost = 1 WHERE id = ?`, c.svc)
	if err := check(false); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "lost with the master key") {
		t.Errorf("lost: %v", err)
	}
}

// services.list never holds a reader connection while it asks for another: the pool has
// two, and a cursor held across a nested query deadlocked two concurrent lists (and then
// every reader). Two concurrent lists, and a list while another cursor is open, finish.
func TestServicesListNeverNeedsASecondReaderWhileItsCursorIsOpen(t *testing.T) {
	c := newCfgRig(t)
	for i := 0; i < 5; i++ {
		c.service(fmt.Sprintf("extra%d", i))
	}
	c.addVolume("data", "/data", false)
	list := func(ctx context.Context) error {
		_, err := callAsCtx[ServicesOut](ctx, c.svcRig(), adminActor(), "services.list", m{})
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() { errs <- list(ctx) }()
	}
	for i := 0; i < 8; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent lists: %v", err)
		}
	}
	// One reader connection is taken by a cursor that stays open: a list still finishes.
	rows, err := c.st.R.QueryContext(ctx, `SELECT id FROM services`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	rows.Next()
	if err := list(ctx); err != nil {
		t.Fatalf("a list beside an open cursor: %v", err)
	}
	// The data it returns is the same as get's, mounts included.
	out, err := callAsCtx[ServicesOut](ctx, c.svcRig(), adminActor(), "services.list", m{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range out.Services {
		if s.Service == "p/web" && s.EffectiveStrategy == "stop_first" {
			found = true
		}
	}
	if !found {
		t.Errorf("list lost the effective strategy: %+v", out.Services)
	}
}

func callAsCtx[T any](ctx context.Context, g *svcRig, a actions.Actor, name string, in any) (T, error) {
	raw, _ := json.Marshal(in)
	res, err := g.reg.Invoke(ctx, a, name, raw, actions.Options{})
	var out T
	if res.Out != nil {
		out = res.Out.(T)
	}
	return out, err
}
