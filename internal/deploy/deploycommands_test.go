package deploy

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

func cmd(argv ...string) *DeployCommand { return &DeployCommand{Command: argv, TimeoutS: 60} }

func withCommands(before, after *DeployCommand) snapMod {
	return func(s *Snapshot) { s.V, s.Before, s.After = SnapshotVersion, before, after }
}

func withSecret(value string) rigOpt {
	return func(c *RunnerConfig) {
		c.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return redact.New(value), nil }
	}
}

type events struct {
	mu   sync.Mutex
	list []TaskEvent
}

func (e *events) add(ev TaskEvent) { e.mu.Lock(); e.list = append(e.list, ev); e.mu.Unlock() }
func (e *events) all() []TaskEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]TaskEvent(nil), e.list...)
}

type taskRow struct {
	kind, state, reason, output, container string
	exit                                   int
}

func (g *rrig) taskRows() []taskRow {
	g.t.Helper()
	rs, err := g.st.R.Query(`SELECT kind, state, reason, output, ifnull(container_id, ''), ifnull(exit_code, -1) FROM task_runs ORDER BY id`)
	if err != nil {
		g.t.Fatal(err)
	}
	defer rs.Close()
	var out []taskRow
	for rs.Next() {
		var r taskRow
		if err := rs.Scan(&r.kind, &r.state, &r.reason, &r.output, &r.container, &r.exit); err != nil {
			g.t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func TestDeployCommandsRunAroundTheSwitch(t *testing.T) {
	ev := &events{}
	g := newRRig(t, func(c *RunnerConfig) { c.OnTask = ev.add })
	old := g.live(g.svc, 1, "10.250.0.2")
	var atBefore, atAfter int64
	var beforeHadCandidate bool
	g.ops.script = func(a agentops.TaskStartArgs) agentops.TaskWaitResult {
		if a.Spec.Entrypoint[0] == "migrate" {
			atBefore = g.activeDeploy(g.svc)
			beforeHadCandidate = g.ops.count("create") > 0
		} else {
			atAfter = g.activeDeploy(g.svc)
		}
		return agentops.TaskWaitResult{Done: true, Output: "done\n"}
	}
	g.start(false)
	d, j := g.deploy(g.svc, withCommands(cmd("migrate", "--all"), cmd("warm")))
	if s := g.wait(j); s != jobs.StateSucceeded {
		t.Fatalf("%s %+v", s, g.row(d))
	}
	if atBefore != old || beforeHadCandidate || atAfter != d {
		t.Errorf("before ran with version %d live (candidate made: %v), after with %d; old %d new %d", atBefore, beforeHadCandidate, atAfter, old, d)
	}
	st := g.stages(d)
	if st[StageBefore] != StageOK || st[StageAfter] != StageOK {
		t.Errorf("stages %v", st)
	}
	rows := g.taskRows()
	if len(rows) != 2 || rows[0].kind != TaskBefore || rows[1].kind != TaskAfter || rows[0].state != TaskSucceeded || rows[1].output != "done\n" {
		t.Errorf("rows %+v", rows)
	}
	if g.ops.left() != 0 {
		t.Error("a command's container is still there")
	}
	a := g.ops.started[0]
	if a.Name != "sd-p-web-t1" || a.ImageID != testImageID || a.Spec.HostConfig.RestartPolicy.Name != "no" || len(a.Spec.Labels) != 5 || a.Spec.Labels[policy.LabelTask] != "1" {
		t.Errorf("task container %+v", a)
	}
	for n, e := range a.Spec.NetworkingConfig.EndpointsConfig {
		if e.IPAMConfig.IPv4Address != "" || len(e.Aliases) != 0 {
			t.Errorf("network %s: a task has an address or an alias: %+v", n, e)
		}
	}
	if es := ev.all(); len(es) != 1 || es[0].Kind != TaskAfter || es[0].Failed {
		t.Errorf("events %+v", es)
	}
}

func TestFailedCommandBeforeStopsTheDeploy(t *testing.T) {
	g := newRRig(t, withSecret("hunter2-long"))
	old := g.live(g.svc, 1, "10.250.0.2")
	g.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult {
		return agentops.TaskWaitResult{Done: true, ExitCode: 3, Output: "password hunter2-long is wrong\n"}
	}
	g.start(false)
	d, j := g.deploy(g.svc, withCommands(cmd("migrate"), cmd("warm")))
	if s := g.wait(j); s != jobs.StateFailed {
		t.Fatalf("job %s", s)
	}
	r := g.row(d)
	if r.status != StatusFailed || r.code != CodeCommandFailed || r.appSafe != AppSafeYes || !strings.Contains(r.reason, "exit code 3") {
		t.Errorf("%+v", r)
	}
	if g.activeDeploy(g.svc) != old || g.ops.count("create") != 0 || g.ops.startedN() != 1 {
		t.Error("the old version was touched, a candidate was made, or the command after ran")
	}
	if st := g.stages(d); st[StageBefore] != StageFailed {
		t.Errorf("stages %v", st)
	}
	rows := g.taskRows()
	if len(rows) != 1 || rows[0].exit != 3 || strings.Contains(rows[0].output, "hunter2-long") || !strings.Contains(rows[0].output, "is wrong") {
		t.Errorf("rows %+v", rows)
	}
}

func TestFailedCommandAfterKeepsTheNewVersionAndTells(t *testing.T) {
	ev := &events{}
	g := newRRig(t, func(c *RunnerConfig) { c.OnTask = ev.add })
	g.live(g.svc, 1, "10.250.0.2")
	g.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult {
		return agentops.TaskWaitResult{Done: true, ExitCode: 127}
	}
	g.start(false)
	d, j := g.deploy(g.svc, withCommands(nil, cmd("warm")))
	if s := g.wait(j); s != jobs.StateSucceeded {
		t.Fatalf("job %s %+v", s, g.row(d))
	}
	if g.activeDeploy(g.svc) != d || g.row(d).status != StatusSucceeded {
		t.Errorf("the new version is not live: %+v", g.row(d))
	}
	if st := g.stages(d); st[StageAfter] != StageFailed {
		t.Errorf("stages %v", st)
	}
	if _, has := g.stages(d)[StageBefore]; has {
		t.Error("a stage for a command that is not set")
	}
	if es := ev.all(); len(es) != 1 || !es[0].Failed || es[0].Service != g.svc || !strings.Contains(es[0].Reason, "not found in the image") {
		t.Errorf("events %+v", es)
	}
}

func TestSupersedeWaitsForTheCommandBefore(t *testing.T) {
	g := newRRig(t)
	g.live(g.svc, 1, "10.250.0.2")
	n := 0
	g.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult { n++; return agentops.TaskWaitResult{Done: n > 1} }
	g.start(false)
	d1, j1 := g.deploy(g.svc, withCommands(cmd("migrate"), nil))
	g.until("the command", func() bool { return g.ops.startedN() == 1 })
	d2, j2 := g.deploy(g.svc, withCommands(cmd("migrate"), nil))
	time.Sleep(60 * time.Millisecond)
	if g.ops.left() != 1 || g.jobState(j1) != jobs.StateRunning {
		t.Fatalf("a newer deploy cut the command: job %s, containers %d", g.jobState(j1), g.ops.left())
	}
	g.ops.finish(g.ops.idOf(0), 0, "")
	g.wait(j1)
	if s := g.wait(j2); s != jobs.StateSucceeded {
		t.Fatalf("second deploy %s %+v", s, g.row(d2))
	}
	if r := g.row(d1); r.status != "superseded" || r.supersededBy != d2 {
		t.Errorf("%+v", r)
	}
	if rows := g.taskRows(); rows[0].state != TaskSucceeded {
		t.Errorf("the first command: %+v", rows[0])
	}
}

func TestCancelEndsTheCommandBefore(t *testing.T) {
	g := newRRig(t)
	old := g.live(g.svc, 1, "10.250.0.2")
	g.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult { return agentops.TaskWaitResult{} }
	g.start(false)
	g.services()
	_, j := g.deploy(g.svc, withCommands(cmd("migrate"), nil))
	g.until("the command", func() bool { return g.ops.startedN() == 1 })
	if _, err := g.invoke(rigWrite, "deploys.cancel", m{"service": "p/web", "number": 2}); err != nil {
		t.Fatal(err)
	}
	if s := g.wait(j); s != jobs.StateCancelled {
		t.Fatalf("job %s", s)
	}
	if rows := g.taskRows(); rows[0].state != TaskCancelled || !strings.Contains(rows[0].reason, "cancelled") {
		t.Errorf("%+v", rows)
	}
	if g.ops.left() != 0 || g.ops.graces[0] != taskStopGrace || g.activeDeploy(g.svc) != old {
		t.Error("the container was left, was not given time, or the old version was touched")
	}
}

// The new version is live by then: neither a person nor a newer deploy (or a rollback) has to
// wait for a command that hangs.
func TestCommandAfterCanBeEnded(t *testing.T) {
	for _, how := range []string{"cancel", "newer"} {
		t.Run(how, func(t *testing.T) {
			ev := &events{}
			g := newRRig(t, func(c *RunnerConfig) { c.OnTask = ev.add })
			g.live(g.svc, 1, "10.250.0.2")
			g.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult { return agentops.TaskWaitResult{} }
			g.start(false)
			g.services()
			d, j := g.deploy(g.svc, withCommands(nil, cmd("warm")))
			g.until("the command", func() bool { return g.ops.startedN() == 1 })
			if how == "cancel" {
				if _, err := g.invoke(rigWrite, "deploys.cancel", m{"service": "p/web", "number": 2}); err != nil {
					t.Fatal(err)
				}
			} else {
				d2, j2 := g.deploy(g.svc)
				if s := g.wait(j2); s != jobs.StateSucceeded || g.activeDeploy(g.svc) != d2 {
					t.Fatalf("the newer deploy: %s", s)
				}
			}
			if s := g.wait(j); s != jobs.StateSucceeded || g.row(d).status != StatusSucceeded {
				t.Fatalf("job %s %+v", s, g.row(d))
			}
			if how == "cancel" && g.activeDeploy(g.svc) != d {
				t.Error("the new version is not live")
			}
			if rows := g.taskRows(); rows[0].state != TaskCancelled || g.ops.left() != 0 {
				t.Errorf("%+v, %d containers left", rows[0], g.ops.left())
			}
			if len(ev.all()) != 0 {
				t.Error("a stopped command raised an alert")
			}
		})
	}
}

func TestTaskTimeoutStopsIt(t *testing.T) {
	g := newRRig(t)
	g.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult {
		return agentops.TaskWaitResult{Output: "working\n"}
	}
	d := g.live(g.svc, 1, "10.250.0.2")
	end := g.runner.runTask(context.Background(), taskSpec{Service: g.svc, Kind: TaskBefore, Deploy: d, Version: 1, Command: []string{"sleep"}, Timeout: 40 * time.Millisecond, In: taskInput(g.svc, d)})
	if end.State != TaskTimedOut || end.Output != "working\n" || g.ops.left() != 0 {
		t.Errorf("%+v, left %d", end, g.ops.left())
	}
}

func taskInput(svc, deploy int64) CreateInput {
	return CreateInput{ProjectName: "p", ServiceName: "web", ProjectID: 1, ServiceID: svc, DeployID: deploy, Instance: instance,
		ImageID: testImageID, Network: policy.AppNetworkName(instance), Subnet: "10.250.0.0/24"}
}

func TestLeftoverCommandIsEndedByTheNextDeploy(t *testing.T) {
	g := newRRig(t)
	old := g.live(g.svc, 1, "10.250.0.2")
	// An earlier process made this one and stopped.
	args, err := BuildTask(taskInput(g.svc, old), 1, []string{"migrate"})
	if err != nil {
		t.Fatal(err)
	}
	g.ops.script = func(a agentops.TaskStartArgs) agentops.TaskWaitResult {
		return agentops.TaskWaitResult{Done: a.Spec.Labels[policy.LabelTask] != "1"}
	}
	cid, _ := g.ops.TaskStart(context.Background(), args)
	mustExec(t, g.st, `INSERT INTO task_runs(id, service_id, kind, deploy_id, state, container_id, started_at) VALUES (1, ?, 'before_deploy', ?, 'running', ?, 1)`, g.svc, old, cid)
	g.start(false)
	d, j := g.deploy(g.svc, withCommands(cmd("migrate"), nil))
	if s := g.wait(j); s != jobs.StateSucceeded {
		t.Fatalf("%s %+v", s, g.row(d))
	}
	if g.ops.ended[0] != cid || g.ops.left() != 0 {
		t.Errorf("ended %v, left %d", g.ops.ended, g.ops.left())
	}
	if rows := g.taskRows(); rows[0].state != TaskCancelled || rows[0].reason != interruptedReason {
		t.Errorf("%+v", rows)
	}
}

func TestTaskOutputNeverHoldsASecret(t *testing.T) {
	const secret = "s3cret-value-1"
	sp := taskSpec{Redact: redact.New(secret)}
	// The agent kept only the end, which begins inside the secret.
	got, cut := taskOutput(agentops.TaskWaitResult{Output: secret[4:] + " tail\nline " + secret + " two\n", Truncated: true}, sp)
	if strings.Contains(got, secret[4:]) || !cut || !strings.Contains(got, "two") {
		t.Errorf("%q %v", got, cut)
	}
	got, cut = taskOutput(agentops.TaskWaitResult{Output: strings.Repeat("é", agentops.MaxTaskOutput)}, sp)
	if len(got) > agentops.MaxTaskOutput || !cut || strings.ContainsRune(got, '\uFFFD') {
		t.Errorf("len %d cut %v", len(got), cut)
	}
	if got, _ = taskOutput(agentops.TaskWaitResult{Output: secret}, taskSpec{Withhold: true}); got != outputWithheld {
		t.Errorf("%q", got)
	}
}

func TestRunsAndOutputsArePruned(t *testing.T) {
	g := newRRig(t)
	d := g.live(g.svc, 1, "10.250.0.2")
	for range keepRuns + 5 {
		mustExec(t, g.st, `INSERT INTO task_runs(service_id, kind, deploy_id, state, started_at, finished_at, output) VALUES (?, 'after_deploy', ?, 'succeeded', 1, 1, 'x')`, g.svc, d)
	}
	id, err := insertTask(context.Background(), g.st, taskSpec{Service: g.svc, Kind: TaskAfter, Deploy: d, Timeout: time.Minute}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := finishTask(context.Background(), g.st, id, taskEnd{State: TaskSucceeded, Output: "new"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	var runs, outputs int
	g.st.R.QueryRow(`SELECT COUNT(*), SUM(output <> '') FROM task_runs`).Scan(&runs, &outputs)
	if runs != keepRuns || outputs != keepOutputs {
		t.Errorf("%d runs, %d outputs", runs, outputs)
	}
}

func TestSetDeployCommands(t *testing.T) {
	c := newCfgRig(t)
	set := func(in m) (ServiceChangeOut, error) {
		in["service"] = "p/web"
		out, err := c.invoke(adminTok, "services.set_deploy_commands", in)
		if err != nil {
			return ServiceChangeOut{}, err
		}
		return out.(ServiceChangeOut), nil
	}
	out, err := set(m{"before": m{"command": []string{"migrate"}}, "after": m{"command": []string{"/bin/sh", "-c", "warm"}, "timeout_s": 30}})
	if err != nil {
		t.Fatal(err)
	}
	if s := out.Service; s.BeforeDeploy == nil || s.BeforeDeploy.TimeoutS != DefaultCommandTimeoutS || s.AfterDeploy == nil || s.AfterDeploy.TimeoutS != 30 {
		t.Fatalf("%+v", s)
	}
	for _, bad := range []m{
		{"before": m{"command": []string{}}}, {"before": m{"command": []string{"x"}, "timeout_s": 5}},
		{"after": m{"command": []string{"x"}, "timeout_s": 3601}}, {"after": m{"command": []string{"a\x00b"}}},
	} {
		if _, err := set(bad); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
	if _, err := c.invoke(rigWrite, "services.set_deploy_commands", m{"service": "p/web"}); err == nil {
		t.Error("a write token set a command")
	}

	// A deploy freezes them, and its time limit has room for them.
	c.fixture(1, baseSnap(), true)
	d := c.deployOut(c.invoke(rigWrite, "services.deploy", m{"service": "p/web"}))
	s, _, _ := c.snapOf(c.deployID(d.Job))
	if s.Before == nil || s.Before.Command[0] != "migrate" || s.After == nil {
		t.Fatalf("%+v", s)
	}
	if got := c.timeoutOf(d.Job); got < DefaultCommandTimeoutS+30 {
		t.Errorf("the job may take %d s, less than its commands", got)
	}
	if _, err := set(m{}); err != nil {
		t.Fatal(err)
	}
	if s := must2[ServiceOut](t, c.rrig, "services.get", m{"service": "p/web"}); s.BeforeDeploy != nil || s.AfterDeploy != nil {
		t.Errorf("not removed: %+v", s)
	}
}

func must2[T any](t *testing.T, g *rrig, name string, in any) T {
	t.Helper()
	out, err := g.invoke(adminTok, name, in)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return out.(T)
}

func TestRollbackRunsNoCommand(t *testing.T) {
	c := newCfgRig(t)
	c.fixture(1, snapWith(func(s *Snapshot) { s.Before, s.After = cmd("migrate"), cmd("warm") }), false)
	c.fixture(2, snapWith(func(s *Snapshot) { s.Before = cmd("migrate") }), true)
	if _, err := c.invoke(adminTok, "services.set_deploy_commands", m{"service": "p/web", "before": m{"command": []string{"migrate"}}}); err != nil {
		t.Fatal(err)
	}
	out := c.deployOut(c.invoke(rigWrite, "services.rollback", m{"service": "p/web", "to": 1}))
	if s, _, _ := c.snapOf(c.deployID(out.Job)); s.Before != nil || s.After != nil {
		t.Errorf("a rollback has a command: %+v", s)
	}
}

func TestDeployReadListsItsCommands(t *testing.T) {
	g := newRRig(t)
	g.live(g.svc, 1, "10.250.0.2")
	g.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult {
		return agentops.TaskWaitResult{Done: true, Output: "42 rows\n"}
	}
	g.start(false)
	g.services()
	RegisterDeployReadActions(g.reg, DeployReadDeps{DB: g.st})
	d, j := g.deploy(g.svc, withCommands(cmd("migrate"), nil))
	g.wait(j)
	out := must2[DeploysGetOut](t, g, "deploys.get", m{"service": "p/web", "number": g.number(d)})
	if len(out.Commands) != 1 || out.Commands[0].Kind != TaskBefore || !out.Commands[0].HasOutput || out.Commands[0].ExitCode == nil {
		t.Fatalf("%+v", out.Commands)
	}
	if raw, _ := json.Marshal(out); strings.Contains(string(raw), "42 rows") {
		t.Error("the output is in a read-scope answer")
	}
	in := m{"service": "p/web", "run": out.Commands[0].ID}
	if got := must2[CommandOutputOut](t, g, "services.command_output", in); got.Text != "42 rows\n" {
		t.Errorf("%+v", got)
	}
	if _, err := g.invoke(rigRead, "services.command_output", in); err == nil {
		t.Error("a read token got the output")
	}
	g.service("api")
	if _, err := g.invoke(adminTok, "services.command_output", m{"service": "p/api", "run": out.Commands[0].ID}); err == nil {
		t.Error("another service's run was served")
	}
	var n int
	g.st.R.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'services.command_output'`).Scan(&n)
	if n == 0 {
		t.Error("the read is not in the audit log")
	}
}

func (g *rrig) number(deploy int64) (n int) {
	g.t.Helper()
	if err := g.st.R.QueryRow(`SELECT number FROM deploys WHERE id = ?`, deploy).Scan(&n); err != nil {
		g.t.Fatal(err)
	}
	return n
}
