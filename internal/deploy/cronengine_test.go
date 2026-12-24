package deploy

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

type cronRig struct {
	*rrig
	c    *Cron
	ev   *events
	off  atomic.Int64 // the clock's offset, in seconds
	halt func()
}

func newCronRig(t *testing.T, opts ...rigOpt) *cronRig {
	t.Helper()
	r := &cronRig{ev: &events{}}
	r.rrig = newRRig(t, append(opts, func(c *RunnerConfig) {
		c.Now = r.now
		c.HoldTasks = func(ctx context.Context, svc int64) func() { return r.c.Hold(ctx, svc) }
	})...)
	r.start(false)
	r.liveVia()
	r.newCron()
	RegisterServiceActions(r.reg, ServiceDeps{DB: r.st, Routes: r.routes, Jobs: r.sched, Cron: r.c, Now: r.now})
	return r
}

func (r *cronRig) now() time.Time { return time.Now().Add(time.Duration(r.off.Load()) * time.Second) }

func (r *cronRig) newCron() {
	r.c = NewCron(CronConfig{Runner: r.runner, OnTask: r.ev.add})
}

func (r *cronRig) run() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	c := r.c
	go func() { c.Run(ctx); close(done) }()
	var once atomic.Bool
	r.halt = func() {
		if once.CompareAndSwap(false, true) {
			cancel()
			<-done
		}
	}
	r.t.Cleanup(r.halt)
	r.until("the engine", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.life != nil })
}

func (r *cronRig) add(name string) {
	r.t.Helper()
	must2[CronOut](r.t, r.rrig, "cron.create", m{"service": "p/web", "name": name, "schedule": "* * * * *", "command": []string{"work"}})
}

// due makes every job due since ago.
func (r *cronRig) due(ago time.Duration) {
	r.t.Helper()
	mustExec(r.t, r.st, `UPDATE cron_jobs SET next_at = ? WHERE enabled = 1`, r.now().Add(-ago).Unix())
	r.c.Wake()
}

func (r *cronRig) states() string {
	var out []string
	for _, x := range r.taskRows() {
		out = append(out, x.state)
	}
	return strings.Join(out, " ")
}

func (r *cronRig) untilStates(want string) {
	r.t.Helper()
	r.until("states "+want+" (now "+r.states()+")", func() bool { return r.states() == want })
}

func TestCronRunsADueJobInTheLiveVersion(t *testing.T) {
	r := newCronRig(t, withSecret("hunter2-long"))
	r.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult {
		return agentops.TaskWaitResult{Done: true, Output: "used hunter2-long\n"}
	}
	r.run()
	r.add("nightly")
	r.due(time.Second)
	r.untilStates(TaskSucceeded)
	l := must2[CronListOut](t, r.rrig, "cron.list", m{"service": "p/web"})
	if len(l.Jobs) != 1 || l.Jobs[0].Last == nil || l.Jobs[0].Last.Version != 1 || l.Jobs[0].NextAt == "" || l.Jobs[0].Timezone != "UTC" {
		t.Fatalf("%+v", l)
	}
	next, err := time.Parse(timeLayout, l.Jobs[0].NextAt)
	if err != nil || !next.After(r.now().Add(-time.Second)) {
		t.Errorf("next %v %v", next, err)
	}
	if a := r.ops.started[0]; a.ImageID != testImageID || a.Spec.Entrypoint[0] != "work" {
		t.Errorf("%+v", a)
	}
	if rows := r.taskRows(); strings.Contains(rows[0].output, "hunter2") {
		t.Errorf("a secret was stored: %q", rows[0].output)
	}
	r.until("the event", func() bool { return len(r.ev.all()) == 1 })
	if e := r.ev.all()[0]; e.Failed || e.Kind != TaskCron || e.Name != "nightly" {
		t.Errorf("%+v", e)
	}
	if r.ops.left() != 0 {
		t.Error("the container was left")
	}
}

func TestCronFailureIsRecordedAndTold(t *testing.T) {
	r := newCronRig(t)
	r.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult {
		return agentops.TaskWaitResult{Done: true, ExitCode: 1, OOMKilled: true}
	}
	r.run()
	r.add("a")
	r.due(time.Second)
	r.untilStates(TaskFailed)
	r.until("the event", func() bool { return len(r.ev.all()) == 1 })
	if e := r.ev.all()[0]; !e.Failed || !strings.Contains(e.Reason, "memory") {
		t.Errorf("%+v", e)
	}
	// A start that is refused is a failed run too, not a lost one.
	r.ops.tmu.Lock()
	r.ops.startErr = opErr("policy", "not allowed")
	r.ops.tmu.Unlock()
	r.due(time.Second)
	r.untilStates("failed failed")
}

func TestCronNeverOverlapsItself(t *testing.T) {
	r := newCronRig(t)
	r.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult { return agentops.TaskWaitResult{} }
	r.run()
	r.add("slow")
	r.due(time.Second)
	r.until("the run", func() bool { return r.ops.startedN() == 1 })
	r.due(time.Second)
	r.untilStates("running skipped")
	if _, err := r.invoke(adminTok, "cron.run", m{"service": "p/web", "name": "slow"}); err == nil {
		t.Error("a second run was started by hand")
	}
	r.ops.finish(r.ops.idOf(0), 0, "")
	r.untilStates("succeeded skipped")
	// The run's row is written before its event is sent.
	r.until("the run's event", func() bool { return len(r.ev.all()) > 0 })
	if n := len(r.ev.all()); n != 1 {
		t.Errorf("%d events: a skipped time is not a failure", n)
	}
}

func TestCronLateAndMissedTimes(t *testing.T) {
	r := newCronRig(t)
	r.run()
	r.add("a")
	r.due(cronLate + time.Minute)
	r.untilStates(TaskMissed)
	r.due(cronLate - time.Minute)
	r.untilStates("missed succeeded")
}

func TestCronWithoutALiveVersionIsSkipped(t *testing.T) {
	r := newCronRig(t)
	r.run()
	r.add("a")
	mustExec(t, r.st, `UPDATE services SET active_deploy_id = NULL`)
	r.due(time.Second)
	r.untilStates(TaskSkipped)
	if _, err := r.invoke(adminTok, "cron.run", m{"service": "p/web", "name": "a"}); err == nil {
		t.Error("ran without a live version")
	}
}

func TestCronRunsGoOnWhenServerDockRestarts(t *testing.T) {
	r := newCronRig(t)
	r.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult { return agentops.TaskWaitResult{} }
	r.run()
	r.add("long")
	must2[CronOut](t, r.rrig, "cron.run", m{"service": "p/web", "name": "long"})
	r.until("the container", func() bool { rows := r.taskRows(); return len(rows) == 1 && rows[0].container != "" })
	cid := r.ops.idOf(0)
	r.halt()
	if r.states() != TaskRunning || r.ops.left() != 1 {
		t.Fatalf("a restart ended the run: %s, %d containers", r.states(), r.ops.left())
	}
	// A row whose container was never made, and a container no row knows.
	mustExec(t, r.st, `INSERT INTO cron_jobs(id, service_id, name, schedule, timezone, command_json, timeout_s, enabled, created_at, updated_at) VALUES (77, ?, 'cut', '* * * * *', 'UTC', '["x"]', 60, 0, 1, 1)`, r.svc)
	mustExec(t, r.st, `INSERT INTO task_runs(service_id, kind, cron_id, state, started_at) VALUES (?, 'cron', 77, 'running', 1)`, r.svc)
	stray, err := BuildTask(taskInput(r.svc, 1), 999, []string{"x"})
	if err != nil {
		t.Fatal(err)
	}
	strayID, _ := r.ops.TaskStart(context.Background(), stray)

	r.newCron()
	r.run()
	r.untilStates("running failed")
	r.until("the sweep", func() bool { return r.ops.left() == 1 })
	if r.ops.ended[0] != strayID {
		t.Errorf("the wrong container was ended: %v", r.ops.ended)
	}
	r.ops.finish(cid, 0, "bye\n")
	r.untilStates("succeeded failed")
	if rows := r.taskRows(); rows[0].output != "bye\n" {
		t.Errorf("%+v", rows[0])
	}
}

func TestCronStopAndRemove(t *testing.T) {
	r := newCronRig(t)
	r.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult { return agentops.TaskWaitResult{} }
	r.run()
	r.add("a")
	in := m{"service": "p/web", "name": "a"}
	if _, err := r.invoke(rigWrite, "cron.stop", in); err == nil {
		t.Error("stopped a job that does not run")
	}
	must2[CronOut](t, r.rrig, "cron.run", in)
	r.until("the container", func() bool { rows := r.taskRows(); return rows != nil && rows[0].container != "" })
	if _, err := r.invoke(rigWrite, "cron.stop", in); err != nil {
		t.Fatal(err)
	}
	r.untilStates(TaskCancelled)
	if len(r.ev.all()) != 0 {
		t.Error("a stop by hand raised an alert")
	}
	r.until("the end", func() bool { return !r.c.Running(1) })
	must2[CronOut](t, r.rrig, "cron.run", in)
	r.until("the container", func() bool { return r.ops.left() == 1 })
	must2[CronRemoveOut](t, r.rrig, "cron.remove", in)
	r.until("the container's end", func() bool { return r.ops.left() == 0 })
	if r.states() != "" {
		t.Errorf("history left: %s", r.states())
	}
}

func TestDeleteEndsTheServicesJobs(t *testing.T) {
	r := newCronRig(t)
	r.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult { return agentops.TaskWaitResult{} }
	r.run()
	r.add("a")
	must2[CronOut](t, r.rrig, "cron.run", m{"service": "p/web", "name": "a"})
	r.until("the container", func() bool { rows := r.taskRows(); return rows != nil && rows[0].container != "" })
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

func TestCronHoldStopsAndBlocks(t *testing.T) {
	r := newCronRig(t)
	r.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult { return agentops.TaskWaitResult{} }
	r.run()
	r.add("a")
	in := m{"service": "p/web", "name": "a"}
	must2[CronOut](t, r.rrig, "cron.run", in)
	r.until("the container", func() bool { return r.ops.left() == 1 })
	release := r.c.Hold(context.Background(), r.svc)
	if r.ops.left() != 0 {
		t.Error("a held service still has a run")
	}
	if _, err := r.invoke(adminTok, "cron.run", in); err == nil {
		t.Error("a held service started a run")
	}
	// A time that comes due meanwhile is said, not lost.
	was := r.states()
	r.due(time.Second)
	r.untilStates(strings.TrimSpace(was + " " + TaskSkipped))
	release()
	must2[CronOut](t, r.rrig, "cron.run", in)
}

func TestCronAtMostFourAtOnce(t *testing.T) {
	r := newCronRig(t)
	r.ops.script = func(agentops.TaskStartArgs) agentops.TaskWaitResult { return agentops.TaskWaitResult{} }
	r.run()
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		r.add(n)
		must2[CronOut](t, r.rrig, "cron.run", m{"service": "p/web", "name": n})
	}
	r.until("four runs", func() bool { return r.ops.startedN() == cronParallel })
	time.Sleep(40 * time.Millisecond)
	if n := r.ops.startedN(); n != cronParallel {
		t.Fatalf("%d runs at once", n)
	}
	r.ops.finish(r.ops.idOf(0), 0, "")
	r.until("the fifth", func() bool { return r.ops.startedN() == cronParallel+1 })
}

func TestCronHasNoTimerWithoutAJob(t *testing.T) {
	r := newCronRig(t)
	if _, ok, err := r.c.tick(context.Background()); ok || err != nil {
		t.Errorf("a due time without a job: %v %v", ok, err)
	}
}

func TestCronActions(t *testing.T) {
	r := newCronRig(t)
	job := func(extra m) m {
		in := m{"service": "p/web", "name": "a", "schedule": "0 3 * * *", "command": []string{"x"}}
		for k, v := range extra {
			in[k] = v
		}
		return in
	}
	for _, bad := range []m{{"schedule": "nope"}, {"schedule": "0 0 31 2 *"}, {"timezone": "Mars/Base"}, {"timezone": "../etc/passwd"}, {"command": []string{}}, {"timeout_s": 5},
		{"timeout_s": 86401}, {"name": " a"}, {"name": "a\nb"}, {"name": strings.Repeat("a", 65)}, {"service": "p/none"}} {
		if _, err := r.invoke(adminTok, "cron.create", job(bad)); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
	if _, err := r.invoke(rigWrite, "cron.create", job(nil)); err == nil {
		t.Error("a write token made a job")
	}
	out := must2[CronOut](t, r.rrig, "cron.create", job(m{"timezone": "Europe/Berlin"}))
	at, _ := time.Parse(timeLayout, out.Job.NextAt)
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	if h := at.In(loc).Hour(); h != 3 || out.Job.TimeoutS != defaultCronTimeoutS {
		t.Errorf("%+v runs at %d in Berlin", out.Job, h)
	}
	if _, err := r.invoke(adminTok, "cron.create", job(nil)); err == nil {
		t.Error("a second job of the same name")
	}
	off := must2[CronOut](t, r.rrig, "cron.update", job(m{"new_name": "b", "off": true}))
	if off.Job.Name != "b" || !off.Job.Off || off.Job.NextAt != "" || off.Job.Timezone != "UTC" {
		t.Errorf("%+v", off.Job)
	}
	for i := 1; i < maxCronJobs; i++ {
		must2[CronOut](t, r.rrig, "cron.create", job(m{"name": strings.Repeat("c", i)}))
	}
	if _, err := r.invoke(adminTok, "cron.create", job(m{"name": "one more"})); err == nil {
		t.Error("too many jobs")
	}
}
