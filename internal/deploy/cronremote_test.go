package deploy

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// A job of an app on another server runs there, goes on through a lost connection and is
// waited for again; what no run owns is removed after the next sync.
func TestCronOnAnotherServer(t *testing.T) {
	g := newSyncRig(t)
	far := &fakeTasks{script: func(agentops.TaskStartArgs) agentops.TaskWaitResult { return agentops.TaskWaitResult{} }}
	g.box.extra = far.handlers()
	g.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapTasks}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(g.DB, log)
	if err != nil {
		t.Fatal(err)
	}
	here := newFakeOps()
	runner := NewRunner(RunnerConfig{DB: g.DB, Jobs: jobs.NewStore(g.DB, nil), Inv: actions.New(al, log).SystemInvoker(), Refresh: &fakeRefresh{},
		Locks: &ServiceLocks{}, Log: log, Ops: here, Servers: g.ss, Instance: instance, TaskRetry: 10 * time.Millisecond})
	ev := &events{}
	c := NewCron(CronConfig{Runner: runner, Resolver: g.res, OnTask: ev.add, Log: log})
	g.ss.cfg.OnSynced = c.SweepServer

	svc := g.service(t, "web1", "shop", "api")
	snap, err := baseSnap().Marshal()
	if err != nil {
		t.Fatal(err)
	}
	d := addDeployWithSnap(t, g.DB, svc, 4, "succeeded", "10.77.1.5", string(snap))
	mustExec(t, g.DB, `UPDATE deploys SET image_id = ? WHERE id = ?`, testImageID, d)
	mustExec(t, g.DB, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, svc)
	mustExec(t, g.DB, `INSERT INTO cron_jobs(id, service_id, name, schedule, timezone, command_json, timeout_s, enabled, next_at, created_at, updated_at)
		VALUES (5, ?, 'sync', '* * * * *', 'UTC', '["work"]', 600, 1, ?, 1, 1)`, svc, time.Now().Unix())
	g.start(t, "web1")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	until := func(what string, cond func() bool) {
		t.Helper()
		for end := time.Now().Add(15 * time.Second); !cond(); time.Sleep(3 * time.Millisecond) {
			if time.Now().After(end) {
				var state, reason string
				g.DB.R.QueryRow(`SELECT state, reason FROM task_runs`).Scan(&state, &reason)
				t.Fatalf("timed out waiting for %s (%s %s)", what, state, reason)
			}
		}
	}
	until("the run", func() bool { return far.startedN() == 1 })
	if here.startedN() != 0 {
		t.Error("the job ran on this server")
	}
	// The run does not hold the gate that an upgrade of the agent waits for.
	until("the start's lease", func() bool {
		var cid string
		g.DB.R.QueryRow(`SELECT ifnull(container_id, '') FROM task_runs`).Scan(&cid)
		return cid != ""
	})

	stray := far.started[0]
	stray.Name = "sd-shop-api-t99"
	stray.Spec.Labels = map[string]string{"serverdock.task": "99", "serverdock.service": "1"}
	strayID, _ := far.TaskStart(context.Background(), stray)
	g.agent.Stop() // the connection is lost while the run is waited for
	g.Reconnect(t, "web1", g.box.handlers())
	until("the sweep", func() bool { far.tmu.Lock(); defer far.tmu.Unlock(); return len(far.ended) == 1 })
	if far.ended[0] != strayID {
		t.Fatalf("the wrong container was removed: %v", far.ended)
	}
	far.finish(far.idOf(0), 0, "synced\n")
	until("the end", func() bool { return len(ev.all()) == 1 })
	var state, out string
	if err := g.DB.R.QueryRow(`SELECT state, output FROM task_runs WHERE cron_id = 5`).Scan(&state, &out); err != nil || state != TaskSucceeded || out != "synced\n" {
		t.Errorf("%s %q %v", state, out, err)
	}
}

// An agent that cannot run a command is told apart from a failure of the command.
func TestCronOnAnOldAgent(t *testing.T) {
	g := newSyncRig(t)
	g.start(t, "web1")
	c := NewCron(CronConfig{Runner: NewRunner(RunnerConfig{DB: g.DB, Jobs: jobs.NewStore(g.DB, nil), Inv: &actions.SystemInvoker{}, Refresh: &fakeRefresh{},
		Locks: &ServiceLocks{}, Ops: newFakeOps(), Servers: g.ss, Instance: instance}), Resolver: g.res})
	_, end := c.startOn(context.Background(), RemoteServer("web1"), 1, &taskSpec{Command: []string{"x"}})
	if end == nil || end.State != TaskFailed || end.Reason != "it was not started: the agent on web1 is too old to run one: upgrade it on the Servers page" {
		t.Errorf("%+v", end)
	}
}
