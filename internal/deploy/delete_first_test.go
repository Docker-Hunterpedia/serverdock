package deploy

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// goesFirst makes each service of pairs go before its key, as a database's pooler does.
func (g *rrig) goesFirst(pairs map[int64]int64) {
	g.runner.cfg.Hooks = &DataHooks{DeleteFirst: func(_ context.Context, id int64) ([]int64, error) {
		if first, ok := pairs[id]; ok && g.rows(`SELECT COUNT(*) FROM services WHERE id = ?`, first) == 1 {
			return []int64{first}, nil
		}
		return nil, nil
	}}
}

func (g *rrig) left(ids ...int64) (rows, containers int) {
	g.t.Helper()
	g.ops.mu.Lock()
	defer g.ops.mu.Unlock()
	for _, id := range ids {
		rows += g.rows(`SELECT COUNT(*) FROM services WHERE id = ?`, id)
		for _, c := range g.ops.cs {
			if c.labels["serverdock.service"] == itoa(id) {
				containers++
			}
		}
	}
	return rows, containers
}

func (g *rrig) liveOf(svc int64) {
	g.t.Helper()
	if _, job := g.deploy(svc); g.wait(job) != jobs.StateSucceeded {
		g.t.Fatalf("service %d is not live", svc)
	}
}

// A service that goes with another (plan 0042) is deleted inside the same job while the other
// worker is busy for the whole time, its waiting work is cancelled, and a delete that stops
// half way is finished by the next one.
func TestDeleteFirstNeedsNoSecondWorkerAndCanBeRunAgain(t *testing.T) {
	g := newRRig(t, withLogs(t.TempDir()))
	pooler, slow := g.service("api"), g.service("slow")
	g.start(false)
	g.services()
	web := g.svc
	g.liveOf(web)
	g.liveOf(pooler)
	g.goesFirst(map[int64]int64{web: pooler})
	block, busy := make(chan struct{}), make(chan struct{}, 1)
	g.ops.pullFn = func(ctx context.Context, _ string, _ func(agentops.PullProgress)) (agentops.PullResult, error) {
		busy <- struct{}{}
		select {
		case <-block:
		case <-ctx.Done():
		}
		return agentops.PullResult{}, errors.New("stopped")
	}
	_, slowJob := g.deploy(slow)
	defer close(block)
	<-busy
	// A deploy of the other service that waits (a retry, say).
	snap := baseSnap()
	raw, err := snap.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	queued, err := g.js.EnqueueDeploy(context.Background(), jobs.NewDeploy{ServiceID: pooler, Kind: "deploy", Snapshot: raw, Settings: snap.Settings(),
		Actor: jobs.ActorOf(actions.TokenActor("1", actions.RoleAdmin, actions.ScopeWrite))})
	if err != nil {
		t.Fatal(err)
	}
	waiting := queued.JobID
	mustExec(t, g.st, `UPDATE jobs SET run_after = '9999-01-01T00:00:00.000Z' WHERE id = ?`, waiting)
	admin := g.adminSession("sess-first", time.Now().Add(time.Hour))
	del := func() string {
		out, err := g.deleteAs(admin, "p/web", "p/web")
		if err != nil {
			t.Fatal(err)
		}
		return g.wait(out.Job)
	}
	stop := func(err error) {
		g.ops.mu.Lock()
		g.ops.removeErr = err
		g.ops.mu.Unlock()
	}
	// The other service's container cannot be removed: both stay.
	stop(errors.New("no"))
	if s := del(); s != jobs.StateFailed {
		t.Fatalf("with a container that stays: %s", s)
	}
	if rows, _ := g.left(web, pooler); rows != 2 {
		t.Fatalf("%d services left", rows)
	}
	stop(nil)
	if s := del(); s != jobs.StateSucceeded {
		t.Fatalf("again: %s", s)
	}
	if rows, containers := g.left(web, pooler); rows != 0 || containers != 0 {
		t.Errorf("%d services and %d containers left", rows, containers)
	}
	if g.rows(`SELECT COUNT(*) FROM jobs WHERE id = ? AND state = 'cancelled'`, waiting) != 1 {
		t.Error("the waiting deploy was not cancelled")
	}
	if g.rows(`SELECT COUNT(*) FROM jobs WHERE id = ? AND state = 'running'`, slowJob) != 1 {
		t.Error("the other worker was not busy to the end")
	}
}

// Two such pairs deleted at once fill both workers; neither waits for another job.
func TestDeleteFirstTwoAtOnce(t *testing.T) {
	g := newRRig(t, withLogs(t.TempDir()))
	p1, db2, p2 := g.service("api"), g.service("two"), g.service("three")
	g.start(false)
	g.services()
	db1 := g.svc
	for _, id := range []int64{db1, p1, db2, p2} {
		g.liveOf(id)
	}
	g.goesFirst(map[int64]int64{db1: p1, db2: p2})
	admin := g.adminSession("sess-two", time.Now().Add(time.Hour))
	var jobIDs []int64
	for _, ref := range []string{"p/web", "p/two"} {
		out, err := g.deleteAs(admin, ref, ref)
		if err != nil {
			t.Fatal(err)
		}
		jobIDs = append(jobIDs, out.Job)
	}
	for _, id := range jobIDs {
		if s := g.wait(id); s != jobs.StateSucceeded {
			t.Errorf("job %d: %s %s", id, s, g.jobError(id))
		}
	}
	if rows, containers := g.left(db1, p1, db2, p2); rows != 0 || containers != 0 {
		t.Errorf("%d services and %d containers left", rows, containers)
	}
}

// A deploy of the other service that is still pulling is cancelled, not waited for.
func TestDeleteFirstCancelsARunningDeploy(t *testing.T) {
	g := newRRig(t, withLogs(t.TempDir()))
	pooler := g.service("api")
	g.start(false)
	g.services()
	web := g.svc
	g.liveOf(web)
	g.liveOf(pooler)
	g.goesFirst(map[int64]int64{web: pooler})
	pulling := make(chan struct{}, 1)
	g.ops.pullFn = func(ctx context.Context, _ string, _ func(agentops.PullProgress)) (agentops.PullResult, error) {
		pulling <- struct{}{}
		<-ctx.Done() // only a cancel of the job ends it
		return agentops.PullResult{}, context.Cause(ctx)
	}
	_, running := g.deploy(pooler)
	<-pulling
	admin := g.adminSession("sess-pull", time.Now().Add(time.Hour))
	out, err := g.deleteAs(admin, "p/web", "p/web")
	if err != nil {
		t.Fatal(err)
	}
	if s := g.wait(out.Job); s != jobs.StateSucceeded {
		t.Fatalf("delete %s: %s", s, g.jobError(out.Job))
	}
	if rows, containers := g.left(web, pooler); rows != 0 || containers != 0 {
		t.Errorf("%d services and %d containers left", rows, containers)
	}
	if g.rows(`SELECT COUNT(*) FROM jobs WHERE id = ? AND state = 'cancelled'`, running) != 1 {
		t.Error("the running deploy was not cancelled")
	}
}
