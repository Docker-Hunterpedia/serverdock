package deploy

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

func (g *rrig) releaseRan(deploy int64) (ran bool) {
	g.t.Helper()
	if err := g.st.R.QueryRow(`SELECT release_ran FROM deploys WHERE id = ?`, deploy).Scan(&ran); err != nil {
		g.t.Fatal(err)
	}
	return ran
}

func (g *rrig) detail(deploy int64, stage string) (s string) {
	g.t.Helper()
	if err := g.st.R.QueryRow(`SELECT detail FROM deploy_stages WHERE deploy_id = ? AND stage = ?`, deploy, stage).Scan(&s); err != nil {
		g.t.Fatal(err)
	}
	return s
}

func TestReleaseIsStoredBeforeItsContainerStarts(t *testing.T) {
	g := newRRig(t)
	g.live(g.svc, 1, "10.250.0.2")
	var atStart, atAfterStart atomic.Bool
	var running atomic.Int64
	g.ops.script = func(a agentops.TaskStartArgs) agentops.TaskWaitResult {
		var ran bool
		_ = g.st.R.QueryRow(`SELECT release_ran FROM deploys WHERE id = ?`, running.Load()).Scan(&ran)
		if a.Spec.Entrypoint[0] == "migrate" {
			atStart.Store(ran)
		} else {
			atAfterStart.Store(ran)
		}
		return agentops.TaskWaitResult{Done: true}
	}
	g.start(true)
	d, j := g.deploy(g.svc, withCommands(cmd("migrate"), cmd("warm")))
	running.Store(d)
	g.sched.OpenGate()
	if s := g.wait(j); s != jobs.StateSucceeded {
		t.Fatalf("%s %+v", s, g.row(d))
	}
	if !atStart.Load() || !atAfterStart.Load() || !g.releaseRan(d) {
		t.Errorf("stored at the start of the command: %v, at the command after: %v", atStart.Load(), atAfterStart.Load())
	}
	if got := g.detail(d, StageBefore); !strings.Contains(got, "may have changed the database") {
		t.Errorf("stage detail %q", got)
	}
}

// A command after the deploy alone is not a release.
func TestCommandAfterIsNotARelease(t *testing.T) {
	g := newRRig(t)
	g.live(g.svc, 1, "10.250.0.2")
	g.start(false)
	d, j := g.deploy(g.svc, withCommands(nil, cmd("warm")))
	if s := g.wait(j); s != jobs.StateSucceeded || g.releaseRan(d) {
		t.Errorf("%s, release_ran %v", s, g.releaseRan(d))
	}
}

func TestFailedReleaseSaysTheDatabaseMayHaveChanged(t *testing.T) {
	g := newRRig(t)
	g.live(g.svc, 1, "10.250.0.2")
	g.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult {
		return agentops.TaskWaitResult{Done: true, ExitCode: 1}
	}
	g.start(false)
	d, j := g.deploy(g.svc, withCommands(cmd("migrate"), nil))
	g.wait(j)
	r := g.row(d)
	if r.code != CodeCommandFailed || !strings.Contains(r.reason, "may have changed the database") || !g.releaseRan(d) {
		t.Errorf("%+v", r)
	}
}

// A cancel during the command says it too.
func TestCancelDuringReleaseSaysTheDatabaseMayHaveChanged(t *testing.T) {
	g := newRRig(t)
	g.live(g.svc, 1, "10.250.0.2")
	g.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult { return agentops.TaskWaitResult{} }
	g.start(false)
	d, j := g.deploy(g.svc, withCommands(cmd("migrate"), nil))
	g.until("the command", func() bool { return g.ops.startedN() == 1 })
	if _, err := g.sched.CancelDeploy(context.Background(), j, "cancelled", nonCancellableStages); err != nil {
		t.Fatal(err)
	}
	g.wait(j)
	if r := g.row(d); !strings.Contains(r.reason, stillWorking) {
		t.Errorf("%+v", r)
	}
}

const stillWorking = "the command before the deploy may have changed the database and may still be working in it; check before you deploy again"

func TestTimedOutReleaseMayStillBeWorking(t *testing.T) {
	g := newRRig(t)
	g.live(g.svc, 1, "10.250.0.2")
	g.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult { return agentops.TaskWaitResult{} }
	g.start(false)
	d, j := g.deploy(g.svc, withCommands(&DeployCommand{Command: []string{"migrate"}, TimeoutS: 10}, nil))
	g.wait(j)
	if r := g.row(d); r.code != CodeCommandTimeout || !strings.Contains(r.reason, stillWorking) {
		t.Errorf("%+v", r)
	}
}

// A start whose answer was lost may have run until it was stopped; a refused start did not.
func TestALostStartOfTheReleaseMayStillBeWorking(t *testing.T) {
	for _, c := range []struct {
		err  error
		lost bool
	}{
		{errors.New("the session ended"), true},
		{&agent.OpError{Code: agent.CodeTimeout, Msg: "no answer"}, true},
		{&agent.OpError{Code: agent.CodeDocker, Msg: "no such image"}, false},
	} {
		g := newRRig(t)
		g.live(g.svc, 1, "10.250.0.2")
		g.ops.startErr = c.err
		g.start(false)
		d, j := g.deploy(g.svc, withCommands(cmd("migrate"), nil))
		g.wait(j)
		if r := g.row(d); r.code != CodeCommandFailed || strings.Contains(r.reason, stillWorking) != c.lost {
			t.Errorf("%v: %+v", c.err, r)
		}
	}
}

// The command works and something after it fails: the reason still names the command.
func TestLaterFailureNamesTheCommand(t *testing.T) {
	g := newRRig(t)
	g.live(g.svc, 1, "10.250.0.2")
	g.ops.healthFn = func(context.Context, agentops.HealthArgs) (agentops.HealthResult, error) {
		return agentops.HealthResult{Status: 500}, nil
	}
	g.start(false)
	d, j := g.deploy(g.svc, withCommands(cmd("migrate"), nil), func(s *Snapshot) { s.Health.TimeoutS = 5 })
	g.wait(j)
	r := g.row(d)
	if r.status != StatusFailed || r.code == CodeCommandFailed || !strings.HasSuffix(r.reason, "; the command before the deploy may have changed the database") {
		t.Errorf("%+v", r)
	}
}

// Once the command has started, a failure that is retried today is final; before it, or
// without a command, the deploy is retried as before.
func TestNoRetryOnceTheReleaseStarted(t *testing.T) {
	for _, release := range []bool{false, true} {
		var ensures, pulls atomic.Int64
		g := newRRig(t, withProjectNets(&fakeNets{}, &fakeHost{}, ""))
		g.ops.createFn = func(context.Context, string, dockerapi.CreateSpec, string) (agentops.CreateResult, error, bool) {
			return agentops.CreateResult{}, &agent.OpError{Code: agent.CodeNotFound, Msg: agentops.MsgProjectNetworkMissing}, true
		}
		// Each attempt: the check stage's ensure works, the one after the create fails.
		g.ops.pnetEnsureFn = func(string, string, int64) error {
			if ensures.Add(1)%2 == 0 {
				return &agent.OpError{Code: agent.CodeDocker, Msg: "the docker request failed"}
			}
			return nil
		}
		g.ops.onCall = func(op, _ string) {
			if op == "pull" {
				pulls.Add(1)
			}
		}
		g.start(false)
		var mods []snapMod
		if release {
			mods = append(mods, withCommands(cmd("migrate"), nil))
		}
		d, j := g.deploy(g.svc, mods...)
		if s := g.wait(j); s != jobs.StateFailed {
			t.Fatalf("release %v: job %s", release, s)
		}
		switch {
		case !release && pulls.Load() < 2:
			t.Errorf("without a command the deploy was not retried: %d pulls %+v", pulls.Load(), g.row(d))
		case release && (pulls.Load() != 1 || g.ops.startedN() != 1):
			t.Errorf("after the command: %d pulls, %d commands %+v", pulls.Load(), g.ops.startedN(), g.row(d))
		}
	}
}

// brokenTasks is an agent whose task list or removal fails.
type brokenTasks struct {
	*fakeOps
	listErr, endErr error
}

func (b *brokenTasks) TaskList(ctx context.Context) ([]agentops.ListedTask, error) {
	if b.listErr != nil {
		return nil, b.listErr
	}
	return b.fakeOps.TaskList(ctx)
}

func (b *brokenTasks) TaskEnd(ctx context.Context, id string, grace int) (agentops.TaskWaitResult, error) {
	if b.endErr != nil {
		return agentops.TaskWaitResult{}, b.endErr
	}
	return b.fakeOps.TaskEnd(ctx, id, grace)
}

// leftover starts a task container as an earlier process would have, with an optional row.
func (g *rrig) leftover(svc, id int64, kind, state string) string {
	g.t.Helper()
	old := g.activeDeploy(g.svc)
	args, err := BuildTask(taskInput(svc, old), id, []string{"old-" + kind})
	if err != nil {
		g.t.Fatal(err)
	}
	cid, err := g.ops.TaskStart(context.Background(), args)
	if err != nil {
		g.t.Fatal(err)
	}
	var deploy, cronID, command, finished any
	switch kind {
	case "":
		return cid
	case TaskCron:
		mustExec(g.t, g.st, `INSERT INTO cron_jobs(id, service_id, name, schedule, timezone, command_json, timeout_s, enabled, created_at, updated_at) VALUES (1, ?, 'n', '0 0 * * *', 'UTC', '["x"]', 60, 0, 1, 1)`, svc)
		cronID = 1
	case TaskRun:
		command = `["x"]`
	default:
		deploy = old
	}
	if state != TaskRunning {
		finished = 2
	}
	mustExec(g.t, g.st, `INSERT INTO task_runs(id, service_id, kind, cron_id, deploy_id, command_json, state, container_id, started_at, finished_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?)`,
		id, svc, kind, cronID, deploy, command, state, cid, finished)
	return cid
}

func stillRunning(a agentops.TaskStartArgs) agentops.TaskWaitResult {
	return agentops.TaskWaitResult{Done: a.Spec.Entrypoint[0] == "migrate"}
}

// The containers of this service's deploy commands are ended whatever their row says, and
// one without a row; a schedule's, a one-off's and another service's are not touched.
func TestEarlierDeployCommandsAreEndedByLabel(t *testing.T) {
	g := newRRig(t)
	g.live(g.svc, 1, "10.250.0.2")
	other := g.service("other")
	g.ops.script = stillRunning
	cancelled := g.leftover(g.svc, 101, TaskBefore, TaskCancelled)
	after := g.leftover(g.svc, 102, TaskAfter, TaskFailed)
	noRow := g.leftover(g.svc, 103, "", "")
	keep := []string{g.leftover(g.svc, 104, TaskCron, TaskRunning), g.leftover(g.svc, 105, TaskRun, TaskRunning), g.leftover(other, 106, TaskBefore, TaskRunning)}
	g.start(false)
	d, j := g.deploy(g.svc, withCommands(cmd("migrate"), nil))
	if s := g.wait(j); s != jobs.StateSucceeded {
		t.Fatalf("%s %+v", s, g.row(d))
	}
	ended := strings.Join(g.ops.ended, " ")
	for _, id := range []string{cancelled, after, noRow} {
		if !strings.Contains(ended, id) {
			t.Errorf("not ended: %s", id)
		}
	}
	for _, id := range keep {
		if strings.Contains(ended, id) {
			t.Errorf("somebody else's container was ended: %s", id)
		}
	}
}

// If it can't be confirmed that the earlier command is gone, the new one does not start.
func TestReleaseDoesNotStartOverAnEarlierOne(t *testing.T) {
	gone := errors.New("Docker does not answer")
	for name, b := range map[string]*brokenTasks{"list": {listErr: gone}, "end": {endErr: gone}} {
		t.Run(name, func(t *testing.T) {
			g := newRRig(t, func(c *RunnerConfig) { b.fakeOps = c.Ops.(*fakeOps); c.Ops = b })
			old := g.live(g.svc, 1, "10.250.0.2")
			g.ops.script = stillRunning
			g.leftover(g.svc, 101, TaskBefore, TaskCancelled)
			g.start(false)
			d, j := g.deploy(g.svc, withCommands(cmd("migrate"), nil))
			if s := g.wait(j); s != jobs.StateFailed {
				t.Fatalf("job %s", s)
			}
			r := g.row(d)
			if g.ops.startedN() != 1 || g.releaseRan(d) || g.activeDeploy(g.svc) != old || r.appSafe != AppSafeYes {
				t.Errorf("commands %d, release_ran %v, %+v", g.ops.startedN(), g.releaseRan(d), r)
			}
			if !strings.Contains(r.reason, "was not run") || strings.Contains(r.reason, "changed the database") {
				t.Errorf("reason %q", r.reason)
			}
		})
	}
}

// After a stop of ServerDock in the middle of the command, the deploy says so.
func TestInterruptedReleaseIsSaidAfterARestart(t *testing.T) {
	g := newRRig(t)
	g.live(g.svc, 1, "10.250.0.2")
	during := addDeploy(t, g.st, g.svc, 2, "failed", nil)
	without := addDeploy(t, g.st, g.svc, 3, "failed", nil)
	later := addDeploy(t, g.st, g.svc, 4, "failed", nil)
	mustExec(t, g.st, `UPDATE deploys SET reason_code = 'interrupted', reason = 'interrupted by restart' WHERE id IN (?, ?, ?)`, during, without, later)
	mustExec(t, g.st, `UPDATE deploys SET release_ran = 1 WHERE id IN (?, ?)`, during, later)
	mustExec(t, g.st, `INSERT INTO task_runs(service_id, kind, deploy_id, state, started_at) VALUES (?, 'before_deploy', ?, 'running', 1)`, g.svc, during)
	mustExec(t, g.st, `INSERT INTO task_runs(service_id, kind, deploy_id, state, exit_code, started_at, finished_at) VALUES (?, 'before_deploy', ?, 'succeeded', 0, 1, 2)`, g.svc, later)
	c := NewCron(CronConfig{Runner: g.runner})
	c.adopt(context.Background(), nil)
	c.adopt(context.Background(), nil) // a second start adds nothing
	for deploy, want := range map[int64]string{
		during:  "interrupted by restart; " + stillWorking,
		later:   "interrupted by restart; the command before the deploy may have changed the database",
		without: "interrupted by restart",
	} {
		if got := g.row(deploy).reason; got != want {
			t.Errorf("reason %q, want %q", got, want)
		}
	}
}

// deploys.list and deploys.get say it from ServerDock's own rows, without asking any
// server, before a rollback is asked for.
func TestDeploysCountTheReleasesAhead(t *testing.T) {
	g := newRRig(t)
	g.start(true)
	g.services()
	RegisterDeployReadActions(g.reg, DeployReadDeps{DB: g.st})
	g.live(g.svc, 1, "10.250.0.2")
	g.live(g.svc, 2, "10.250.0.3")
	mustExec(t, g.st, `UPDATE deploys SET committed_at = 'x' WHERE service_id = ?`, g.svc)
	mustExec(t, g.st, `UPDATE deploys SET release_ran = 1 WHERE service_id = ? AND number = 2`, g.svc)
	list := must2[DeploysListOut](t, g, "deploys.list", m{"service": "p/web"})
	if len(list.Deploys) != 2 || list.Deploys[0].SchemaAhead != 0 || list.Deploys[1].SchemaAhead != 1 {
		t.Errorf("%+v", list.Deploys)
	}
	if got := must2[DeploysGetOut](t, g, "deploys.get", m{"service": "p/web", "number": 1}); got.Deploy.SchemaAhead != 1 {
		t.Errorf("%+v", got.Deploy)
	}
}

func TestCopyNotesTheCommandBeforeADeploy(t *testing.T) {
	c := cloneRig(t)
	mustExec(t, c.st, `UPDATE services SET before_deploy_json = '{"command":["migrate"],"timeout_s":60}' WHERE name = 'web'`)
	out, err := c.clone(adminActor(), m{"from": cloneMe, "to": "q", "secrets": "names"})
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, n := range out.Notes {
		if strings.Contains(n.Text, "command before a deploy") {
			found = append(found, n.Service+": "+n.Text)
		}
	}
	if len(found) != 1 || !strings.HasPrefix(found[0], "q/web: ") || !strings.Contains(found[0], "DATABASE_URL") {
		t.Errorf("%q", found)
	}
}

func TestReleasesAfter(t *testing.T) {
	g := newRRig(t)
	// #1 image a, #2 image b with a release, #3 a rollback to #1, #4 a failed release.
	add := func(n int, kind, image string, ran, committed bool) {
		d := addDeploy(t, g.st, g.svc, n, "succeeded", nil)
		var at any
		if committed {
			at = "x"
		}
		mustExec(t, g.st, `UPDATE deploys SET kind = ?, image_id = ?, release_ran = ?, committed_at = ? WHERE id = ?`, kind, image, ran, at, d)
	}
	add(1, "deploy", "a", false, true)
	add(2, "deploy", "b", true, true)
	add(3, "rollback", "a", false, true)
	add(4, "deploy", "c", true, false)
	for number, want := range map[int]int{1: 2, 2: 1, 3: 2, 4: 0} {
		if n, err := releasesAfter(context.Background(), g.st.R, g.svc, number); err != nil || n != want {
			t.Errorf("after #%d: %d %v, want %d", number, n, err, want)
		}
	}
	if rollbackWarning(0, 1) != "" || rollbackWarning(1, 41) != "1 release after #41 ran a command that may have changed the database. A rollback doesn't undo that. Version #41 must work with the database as it is now." ||
		!strings.HasPrefix(rollbackWarning(2, 41), "2 releases after #41 ran") {
		t.Errorf("%q", rollbackWarning(2, 41))
	}
}

// A rollback behind a release is warned about, never refused.
func TestRollbackWarnsBehindARelease(t *testing.T) {
	c := newCfgRig(t)
	c.fixture(1, baseSnap(), false)
	c.fixture(2, baseSnap(), false)
	c.fixture(3, baseSnap(), true)
	out := c.deployOut(c.invoke(rigWrite, "services.rollback", m{"service": "p/web", "to": 2}))
	if out.Warning != "" {
		t.Errorf("warning without a release: %q", out.Warning)
	}
	mustExec(t, c.st, `UPDATE deploys SET release_ran = 1 WHERE number IN (2, 3)`)
	out = c.deployOut(c.invoke(rigWrite, "services.rollback", m{"service": "p/web", "to": 1}))
	if !strings.HasPrefix(out.Warning, "2 releases after #1 ran a command") {
		t.Errorf("warning %q", out.Warning)
	}
}

func TestVersionsCountTheReleasesAhead(t *testing.T) {
	g := versionsFixture(t)
	mustExec(t, g.st, `UPDATE deploys SET release_ran = 1 WHERE service_id = 1 AND number IN (3, 5)`)
	v, err := g.versions("shop/api")
	if err != nil {
		t.Fatal(err)
	}
	for image, want := range map[string]int{himg(1): 2, himg(3): 1, himg(4): 1, himg(5): 0} {
		if got := stateOf(t, v, image).SchemaAhead; got != want {
			t.Errorf("%s: schema_ahead %d, want %d", image[:10], got, want)
		}
	}
}
