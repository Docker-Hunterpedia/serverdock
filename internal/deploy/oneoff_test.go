package deploy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

func (r *cronRig) runCmd(args ...string) RunCommandOut {
	r.t.Helper()
	return must2[RunCommandOut](r.t, r.rrig, "services.run_command", m{"service": "p/web", "command": args})
}

func (r *cronRig) forever() {
	r.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult { return agentops.TaskWaitResult{} }
}

// newService adds a service to the rig's project, without a live version.
func (r *cronRig) newService(id int64, name string) {
	r.t.Helper()
	mustExec(r.t, r.st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		SELECT ?, project_id, ?, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at FROM services WHERE id = ?`, id, name, r.svc)
}

func TestOneOffRunsInTheLiveVersion(t *testing.T) {
	r := newCronRig(t, withSecret("hunter2-long"))
	answered := make(chan struct{}) // the command ends only once the first answer was given
	r.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult {
		<-answered
		return agentops.TaskWaitResult{Done: true, ExitCode: 3, Output: "used hunter2-long\n"}
	}
	r.run()
	out := r.runCmd("npm", "run", "migrate")
	close(answered)
	if out.Run.ID < 1 || out.Run.Kind != TaskRun || out.Run.State != TaskRunning || out.Run.Version != 1 || strings.Join(out.Run.Command, " ") != "npm run migrate" {
		t.Fatalf("%+v", out)
	}
	r.untilStates(TaskFailed)
	l := must2[CommandRunsOut](t, r.rrig, "services.command_runs", m{"service": "p/web", "run": out.Run.ID})
	if len(l.Runs) != 1 || l.Runs[0].ExitCode == nil || *l.Runs[0].ExitCode != 3 || !l.Runs[0].HasOutput {
		t.Fatalf("%+v", l)
	}
	o := must2[CommandOutputOut](t, r.rrig, "services.command_output", m{"service": "p/web", "run": out.Run.ID})
	if o.Text == "" || strings.Contains(o.Text, "hunter2") {
		t.Errorf("output %q", o.Text)
	}
	if a := r.ops.started[0]; a.ImageID != testImageID || a.Spec.Entrypoint[0] != "npm" {
		t.Errorf("%+v", a)
	}
	// A person looks at it, so nobody is alerted; and it is not among the scheduled jobs' runs.
	if n := len(r.ev.all()); n != 0 {
		t.Errorf("%d alerts about a one-off command", n)
	}
	if c := must2[CronRunsOut](t, r.rrig, "cron.runs", m{"service": "p/web"}); len(c.Runs) != 0 {
		t.Errorf("%+v", c)
	}
	if r.ops.left() != 0 {
		t.Error("the container was left")
	}
}

// A run whose end could not be written does not hold its place for ever: stopping it settles it.
func TestStoppingARunThatIsGoneSettlesIt(t *testing.T) {
	r := newCronRig(t)
	r.forever()
	stop := func(run int64) (RunCommandOut, error) {
		out, err := r.invoke(actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin), "services.command_stop", m{"service": "p/web", "run": run})
		o, _ := out.(RunCommandOut)
		return o, err
	}
	if _, err := r.invoke(actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin), "services.run_command", m{"service": "p/web", "command": []string{"x"}}); err == nil || !strings.Contains(err.Error(), "right now") {
		t.Fatalf("before the engine runs: %v", err)
	}
	var n int
	if r.st.R.QueryRow(`SELECT count(*) FROM task_runs`).Scan(&n); n != 0 {
		t.Fatal("a refused command left a row")
	}
	r.run()
	mustExec(t, r.st, `INSERT INTO task_runs(id, service_id, kind, version, manual, state, started_at, deadline_at, command_json) VALUES (90, ?, 'run', 1, 1, 'running', 1, 2, '["x"]')`, r.svc)
	if _, err := r.invoke(actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin), "services.run_command", m{"service": "p/web", "command": []string{"x"}}); err == nil {
		t.Fatal("the open row holds no place")
	}
	if o, err := stop(90); err != nil || o.Run.State != TaskFailed || !strings.Contains(o.Run.Reason, "not known") || o.Notice == "" {
		t.Fatalf("%+v %v", o, err)
	}
	if _, err := stop(90); !errors.Is(err, actions.ErrConflict) {
		t.Fatalf("a second stop: %v", err)
	}
	// A row of this moment may belong to a command that is just starting: it is left alone.
	now := time.Now().Unix()
	mustExec(t, r.st, `INSERT INTO task_runs(id, service_id, kind, version, manual, state, started_at, deadline_at, command_json) VALUES (91, ?, 'run', 1, 1, 'running', ?, ?, '["x"]')`, r.svc, now, now+60)
	if _, err := stop(91); err == nil || !strings.Contains(err.Error(), "only just starting") {
		t.Fatalf("a stop while it starts: %v", err)
	}
	// And a row that was ended before its start never runs.
	mustExec(t, r.st, `UPDATE task_runs SET state = 'failed', finished_at = started_at WHERE id = 91`)
	if !r.c.startOneOff(91, r.svc, []string{"x"}, time.Minute, time.Now().Add(time.Minute)) {
		t.Fatal("the engine took no command")
	}
	r.until("the engine is done with it", func() bool { return !r.c.busy(-91) })
	if len(r.ops.started) != 0 {
		t.Fatalf("an ended command ran: %+v", r.ops.started)
	}
	if out := r.runCmd("y"); out.Run.State != TaskRunning {
		t.Fatalf("%+v", out)
	}
}

func TestOneOffLimitsAndRefusals(t *testing.T) {
	r := newCronRig(t)
	r.forever()
	r.run()
	refused := func(actor actions.Actor, want string, in m) {
		t.Helper()
		_, err := r.invoke(actor, "services.run_command", in)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
	refused(rigWrite, "scope", m{"service": "p/web", "command": []string{"a"}})
	refused(adminTok, "timeout_s", m{"service": "p/web", "command": []string{"a"}, "timeout_s": 9})
	refused(adminTok, "", m{"service": "p/web", "command": []string{}})
	// No command starts on a volume whose data is being switched.
	raw, err := switchSnap(SwitchRestore).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	r.sched.Pause() // the switch stays queued
	queued, err := r.js.EnqueueDataDeploy(context.Background(), jobs.NewDataDeploy{ServiceID: r.svc, Snapshot: raw, Actor: jobs.ActorOf(adminTok)})
	if err != nil {
		t.Fatal(err)
	}
	refused(adminTok, dataSwitchingMessage, m{"service": "p/web", "command": []string{"a"}})
	mustExec(t, r.st, `UPDATE jobs SET state = 'cancelled' WHERE id = ?`, queued.JobID)
	r.sched.Resume()
	r.newService(50, "idle")
	refused(adminTok, "no live version", m{"service": "p/idle", "command": []string{"a"}})

	r.runCmd("a")
	refused(adminTok, "already", m{"service": "p/web", "command": []string{"b"}})
	// Another app's command takes the second and last place.
	mustExec(t, r.st, `INSERT INTO task_runs(service_id, kind, state, started_at, command_json) VALUES (50, 'run', 'running', 1, '["x"]')`)
	r.newService(51, "third")
	mustExec(t, r.st, `UPDATE services SET active_deploy_id = NULL WHERE id = 51`)
	mustExec(t, r.st, `UPDATE task_runs SET state = 'succeeded', finished_at = 2 WHERE service_id = ?`, r.svc)
	mustExec(t, r.st, `INSERT INTO task_runs(service_id, kind, state, started_at, command_json) VALUES (51, 'run', 'running', 1, '["x"]')`)
	refused(adminTok, "most this installation", m{"service": "p/web", "command": []string{"b"}})
}

// A bind mount that was removed from the service is in the live version until the next deploy.
func TestACommandReadsNoBindMountThatOnlyTheLiveVersionHas(t *testing.T) {
	r := newCronRig(t)
	r.forever()
	r.run()
	mustExec(t, r.st, `DROP TRIGGER deploys_snapshot_immutable`)
	mustExec(t, r.st, `UPDATE deploys SET snapshot_json = json_set(snapshot_json, '$.mounts', json('[{"kind":"bind","source":"/srv/data","target":"/data"}]')) WHERE service_id = ?`, r.svc)
	for name, in := range map[string]m{
		"services.run_command": {"service": "p/web", "command": []string{"cat", "/data/x"}},
		"cron.create":          {"service": "p/web", "name": "n", "schedule": "@daily", "command": []string{"cat", "/data/x"}},
	} {
		var de *actions.DeniedError
		if _, err := r.invoke(adminTok, name, in); !errors.As(err, &de) {
			t.Errorf("%s by a token: %v", name, err)
		}
	}
	if r.states() != "" {
		t.Errorf("something ran: %s", r.states())
	}
}

func TestOneOffWithABindMountNeedsAPerson(t *testing.T) {
	r := newCronRig(t)
	r.forever()
	r.run()
	mustExec(t, r.st, `INSERT INTO service_volumes(service_id, kind, host_path, target, created_at) VALUES (?, 'bind', '/srv/data', '/data', 'x')`, r.svc)
	if _, err := r.invoke(adminTok, "services.run_command", m{"service": "p/web", "command": []string{"cat", "/data/x"}}); err == nil {
		t.Error("an API token read a bind mount with a one-off command")
	}
	if r.states() != "" {
		t.Errorf("a refused command left a row: %s", r.states())
	}
}

func TestOneOffDoesNotTakeASchedulesPlace(t *testing.T) {
	r := newCronRig(t)
	r.forever()
	r.run()
	r.runCmd("a")
	for _, n := range []string{"a", "b", "c", "d"} {
		r.add(n)
		must2[CronOut](t, r.rrig, "cron.run", m{"service": "p/web", "name": n})
	}
	r.until("four jobs beside the one-off", func() bool { return r.ops.startedN() == cronParallel+1 })
}

func TestOneOffSurvivesARestart(t *testing.T) {
	r := newCronRig(t)
	r.forever()
	r.run()
	id := r.runCmd("long").Run.ID
	r.until("the container", func() bool { rows := r.taskRows(); return len(rows) == 1 && rows[0].container != "" })
	cid := r.ops.idOf(0)
	r.halt()
	if r.states() != TaskRunning || r.ops.left() != 1 {
		t.Fatalf("a restart ended the command: %s, %d containers", r.states(), r.ops.left())
	}
	// While ServerDock stops nothing starts, and the refusal is recorded as one.
	mustExec(t, r.st, `INSERT INTO task_runs(service_id, kind, state, started_at, command_json) VALUES (?, 'run', 'running', 1, '["cut"]')`, r.svc)

	r.newCron()
	r.run()
	r.untilStates("running failed") // the second never had a container
	r.ops.finish(cid, 0, "bye\n")
	r.untilStates("succeeded failed")
	if o := must2[CommandOutputOut](t, r.rrig, "services.command_output", m{"service": "p/web", "run": id}); o.Text != "bye\n" {
		t.Errorf("%+v", o)
	}
}

func TestOneOffStop(t *testing.T) {
	r := newCronRig(t)
	r.forever()
	r.run()
	id := r.runCmd("long").Run.ID
	in := m{"service": "p/web", "run": id}
	r.until("the container", func() bool { return r.ops.left() == 1 })
	if _, err := r.invoke(rigWrite, "services.command_stop", in); err == nil {
		t.Error("a write token stopped it")
	}
	if out := must2[RunCommandOut](t, r.rrig, "services.command_stop", in); out.Notice == "" {
		t.Errorf("%+v", out)
	}
	r.untilStates(TaskCancelled)
	r.until("the end", func() bool { return !r.c.Running(-id) })
	if _, err := r.invoke(adminTok, "services.command_stop", in); err == nil {
		t.Error("stopped a command that had ended")
	}
	// A scheduled job's run is not a one-off, whatever its id.
	r.add("job")
	must2[CronOut](t, r.rrig, "cron.run", m{"service": "p/web", "name": "job"})
	r.until("the job", func() bool { return r.ops.left() == 1 })
	if _, err := r.invoke(adminTok, "services.command_stop", m{"service": "p/web", "run": id + 1}); err == nil {
		t.Error("command_stop reached a scheduled job")
	}
}

// A stop that comes while Docker still makes the container leaves none behind, and the run is not called stopped before
// its container is gone.
func TestStoppingAOneOffThatIsStillStarting(t *testing.T) {
	r := newCronRig(t)
	r.forever()
	slow := make(chan struct{})
	r.ops.slow = slow
	r.run()
	id := r.runCmd("long").Run.ID
	r.until("the start", func() bool { r.ops.tmu.Lock(); defer r.ops.tmu.Unlock(); return r.ops.slow == nil })
	must2[RunCommandOut](t, r.rrig, "services.command_stop", m{"service": "p/web", "run": id})
	time.Sleep(50 * time.Millisecond)
	r.untilStates(TaskRunning)
	close(slow)
	r.untilStates(TaskCancelled)
	r.until("the end", func() bool { return !r.c.Running(-id) })
	time.Sleep(50 * time.Millisecond) // a start that was cut would make its container only now
	if n := r.ops.left(); n != 0 || r.ops.startedN() != 1 {
		t.Errorf("%d containers are left of %d", n, r.ops.startedN())
	}
}

func TestADeployLeavesAOneOffAlone(t *testing.T) {
	r := newCronRig(t)
	r.forever()
	r.run()
	r.runCmd("long")
	r.until("the container", func() bool { rows := r.taskRows(); return len(rows) == 1 && rows[0].container != "" })
	r.runner.endLeftovers(context.Background(), r.svc)
	if r.states() != TaskRunning || r.ops.left() != 1 {
		t.Errorf("a deploy ended a one-off command: %s, %d containers", r.states(), r.ops.left())
	}
}

func TestDeleteEndsAOneOff(t *testing.T) {
	r := newCronRig(t)
	r.forever()
	r.run()
	r.runCmd("long")
	r.until("the container", func() bool { return r.ops.left() == 1 })
	job, err := r.sched.EnqueueDelete(context.Background(), jobs.NewDelete{ServiceID: r.svc, Target: "p/web", Actor: jobs.ActorOf(r.adminSession("sess-d", time.Now().Add(time.Hour)))})
	if err != nil {
		t.Fatal(err)
	}
	if s := r.wait(job.JobID); s != jobs.StateSucceeded {
		t.Fatalf("delete %s", s)
	}
	if r.ops.left() != 0 || r.states() != "" {
		t.Errorf("left %d containers, rows %q", r.ops.left(), r.states())
	}
}

func TestOneOffAuditKeepsNoArguments(t *testing.T) {
	r := newCronRig(t)
	r.forever()
	r.run()
	r.runCmd("/usr/bin/psql", "--password=correct-horse")
	var args string
	if err := r.st.R.QueryRow(`SELECT group_concat(args_json) FROM audit_log WHERE action = 'services.run_command'`).Scan(&args); err != nil {
		t.Fatal(err)
	}
	// Typed as in a shell, the first word is a secret, not a program.
	r.invoke(adminTok, "services.run_command", m{"service": "p/web", "command": []string{"API_KEY=correct-horse", "npm", "start"}})
	if err := r.st.R.QueryRow(`SELECT group_concat(args_json) FROM audit_log WHERE action = 'services.run_command'`).Scan(&args); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(args, "(not recorded)") || strings.Contains(args, "correct-horse") || strings.Contains(args, "/usr/bin") || !strings.Contains(args, `"program":"psql"`) || !strings.Contains(args, `"arguments":1`) {
		t.Errorf("audit args: %s", args)
	}
}
