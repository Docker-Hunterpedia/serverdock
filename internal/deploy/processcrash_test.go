package deploy

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// The crash table of plan 0043 for the rows of track A: the process stops there and starts
// again, which is the boot pass and then the first resync.

// newShapeRig is a reconciler's rig whose proxy takes pools, as the agent's client does.
func newShapeRig(t *testing.T) *recRig {
	t.Helper()
	g := newRecRig(t, nil)
	g.routes.px = &poolProxy{fakeProxy: g.px}
	return g
}

// half is a deploy of web3 that was running when the process stopped, with made of its four
// containers created (running or not).
func (r *recRig) half(running []bool, mods ...snapMod) (deploy int64, ids []string) {
	r.t.Helper()
	d, job := r.deploy(r.svc, append([]snapMod{web3}, mods...)...)
	mustExec(r.t, r.st, `UPDATE jobs SET state = 'running', boot_id = 'old', request_id = 'job-1-a1' WHERE id = ?`, job)
	mustExec(r.t, r.st, `UPDATE deploys SET status = 'running', ip = '10.250.0.6' WHERE id = ?`, d)
	for i, sl := range slotsOf(3, []Process{proc("worker")}) {
		ip := "10.250.0." + strconv.Itoa(6+i)
		mustExec(r.t, r.st, `INSERT INTO deploy_instances(deploy_id, k, process, replica, ip, live) VALUES (?, ?, ?, ?, ?, 1)`, d, sl.k, sl.process, sl.replica, ip)
		if i >= len(running) {
			continue
		}
		id := r.put(r.svc, d, 1, ip, running[i])
		r.ops.mu.Lock()
		r.ops.cs[id].name = instanceContainerName("p", "web", d, 1, sl.k)
		r.ops.mu.Unlock()
		ids = append(ids, id)
	}
	return d, ids
}

func (r *recRig) boot() {
	r.t.Helper()
	if _, err := ResolveInterrupted(context.Background(), r.st, "new", time.Now(), nil); err != nil {
		r.t.Fatal(err)
	}
	r.resync(true)
}

func (r *recRig) stopContainers(ids ...string) {
	r.ops.mu.Lock()
	defer r.ops.mu.Unlock()
	for _, id := range ids {
		r.ops.cs[id].running = false
	}
}

func (r *recRig) allRun(ids []string) bool {
	return !slices.ContainsFunc(ids, func(id string) bool { return !r.runningC(id) })
}

func (r *recRig) noneLeft(ids []string) bool {
	return !slices.ContainsFunc(ids, r.exists)
}

func TestCrashBeforeTheCommitKeepsTheOldVersion(t *testing.T) {
	for name, made := range map[string][]bool{
		"after some new containers were made":    {false, false},
		"after the switch, before the commit":    {true, true, true, true},
		"with one new container that had exited": {true, false, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			g := newShapeRig(t)
			old, oldIDs := g.liveFour(g.svc)
			g.expose(g.svc, 9000)
			d, ids := g.half(made)
			g.boot()
			if row := g.row(d); row.status != StatusFailed || row.code != "interrupted" {
				t.Error(row)
			}
			if !g.noneLeft(ids) || !g.allRun(oldIDs) {
				t.Log(g.noneLeft(ids), g.allRun(oldIDs), g.ops.names(), g.attention(g.svc))
				t.Error("new left, or old not running")
			}
			var active int64
			g.st.R.QueryRow(`SELECT active_deploy_id FROM services WHERE id = ?`, g.svc).Scan(&active)
			if last := g.px.last(); active != old || len(last) != 1 || last[0].Upstream != "10.250.0.2:8080" {
				t.Error(active, last)
			}
		})
	}
}

func TestCrashAfterTheCommitRemovesEveryOldContainer(t *testing.T) {
	g := newShapeRig(t)
	_, oldIDs := g.liveFour(g.svc)
	g.expose(g.svc, 9000)
	d, ids := g.half([]bool{true, true, true, true})
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, g.svc)
	mustExec(t, g.st, `UPDATE deploys SET committed_at = 'x' WHERE id = ?`, d)
	g.stopContainers(oldIDs[0], oldIDs[1]) // some old ones were stopped already
	g.boot()
	if row := g.row(d); row.status != StatusSucceeded {
		t.Error(row)
	}
	if !g.noneLeft(oldIDs) || !g.allRun(ids) {
		t.Error("old left, or new not running")
	}
}

func TestCrashInStopFirstStartsEveryStoppedContainer(t *testing.T) {
	for name, made := range map[string][]bool{"no candidate yet": nil, "some candidates": {true, false}} {
		t.Run(name, func(t *testing.T) {
			g := newShapeRig(t)
			_, oldIDs := g.liveFour(g.svc)
			g.expose(g.svc, 9000)
			d, ids := g.half(made, stopFirstSnap)
			mustExec(t, g.st, `INSERT OR REPLACE INTO deploy_stages(deploy_id, stage, state) VALUES (?, 'start', 'running')`, d)
			g.stopContainers(oldIDs[1], oldIDs[3])
			g.boot()
			if !g.noneLeft(ids) || !g.allRun(oldIDs) || g.attention(g.svc) != "" {
				t.Error(g.noneLeft(ids), g.allRun(oldIDs), g.attention(g.svc))
			}
		})
	}
}

func TestCrashInARestartStartsEveryStoppedContainer(t *testing.T) {
	g := newShapeRig(t)
	_, ids := g.liveFour(g.svc)
	g.stopContainers(ids[1])
	payload, _ := json.Marshal(restartPayload{Service: g.svc})
	job, err := g.js.Enqueue(context.Background(), jobs.NewJob{Kind: jobs.KindRestart, LockKey: jobs.LockKey(g.svc), Payload: payload, MaxAttempts: 1, TimeoutS: 60,
		Actor: jobs.ActorOf(actions.TokenActor("1", actions.RoleAdmin, actions.ScopeWrite))})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `UPDATE jobs SET state = 'running', boot_id = 'old' WHERE id = ?`, job)
	g.boot()
	if !g.allRun(ids) {
		t.Error("a container stayed stopped")
	}
}

// One container that cannot start does not keep the others down, and the next resync tries it
// again. A missing one is left missing.
func TestResyncStartsTheOthersWhenOneCannotStart(t *testing.T) {
	g := newShapeRig(t)
	_, ids := g.liveFour(g.svc)
	g.stopContainers(ids...)
	g.ops.startErrFn = func(id string) error {
		if id == ids[0] {
			return &agent.OpError{Code: agent.CodeDocker, Msg: "no"}
		}
		return nil
	}
	g.resync(true)
	if g.runningC(ids[0]) || !g.allRun(ids[1:]) {
		t.Fatal("the others were not started")
	}
	g.ops.startErrFn = nil
	g.resync(false)
	if !g.allRun(ids) {
		t.Fatal("not tried again")
	}
	n := g.ops.count("create")
	g.ops.mu.Lock()
	delete(g.ops.cs, ids[2])
	g.ops.mu.Unlock()
	g.stopContainers(ids[1])
	g.resync(false)
	if !g.runningC(ids[1]) || g.exists(ids[2]) || g.ops.count("create") != n {
		t.Error("a missing container was made, or a stopped one left")
	}
}

// ---- restart ----

// deployedFour is a live version of web3 made by a real deploy, with the service actions on.
func (g *rrig) deployedFour() (ids []string) {
	g.t.Helper()
	g.routes.px = &poolProxy{fakeProxy: g.px}
	g.start(false)
	g.services()
	d, job := g.deploy(g.svc, web3)
	if s := g.wait(job); s != jobs.StateSucceeded {
		g.t.Fatal(s, g.row(d))
	}
	for _, c := range g.containersOf(d) {
		ids = append(ids, c.id)
	}
	slices.Sort(ids)
	return ids
}

func (g *rrig) restartJob() int64 {
	g.t.Helper()
	out, err := g.invoke(rigWrite, "services.restart", m{"service": "p/web"})
	if err != nil {
		g.t.Fatal(err)
	}
	return out.(RestartOut).Job
}

func TestARestartGoesOneContainerAtATime(t *testing.T) {
	g := newRRig(t)
	ids := g.deployedFour()
	var order []string
	g.ops.restartFn = func(c *fcont, _ int) error {
		for _, id := range ids {
			if id != c.id && !g.ops.find(id).running {
				t.Error("restarting", c.name, "while another is down")
			}
		}
		order = append(order, c.id)
		return nil
	}
	var asked []string
	g.ops.healthFn = func(_ context.Context, a agentops.HealthArgs) (agentops.HealthResult, error) {
		asked = append(asked, a.Target)
		return agentops.HealthResult{OK: true}, nil
	}
	ok := g.restartJob()
	if s := g.wait(ok); s != jobs.StateSucceeded {
		t.Fatal(s, g.jobError(ok))
	}
	if len(order) != 4 {
		t.Fatal(order)
	}
	slices.Sort(asked)
	if got := slices.Compact(asked); !slices.Equal(got, []string{"10.250.0.2:8080", "10.250.0.3:8080", "10.250.0.4:8080"}) {
		t.Error("asked", got)
	}
}

func TestARestartStopsAtTheContainerThatDoesNotComeBack(t *testing.T) {
	g := newRRig(t)
	g.deployedFour()
	n := 0
	g.ops.restartFn = func(c *fcont, _ int) error {
		if n++; n == 2 {
			c.running, c.exit = false, 1
			return nil
		}
		return nil
	}
	job := g.restartJob()
	if s := g.wait(job); s != jobs.StateFailed || n != 2 {
		t.Fatal(s, n, g.jobError(job))
	}
	if why := g.jobError(job); !strings.Contains(why, "container 2 of 4; the ones after it were not restarted") {
		t.Error(why)
	}
	// services.get says so too, so a screen never has to guess how it ended.
	last := must2[ServiceOut](t, g, "services.get", m{"service": "p/web"}).LastRestart
	if last == nil || last.State != jobs.StateFailed || !strings.Contains(last.Reason, "container 2 of 4") {
		t.Fatalf("%+v", last)
	}
	// A deploy that succeeded afterwards replaced those containers: the failure is not shown on.
	mustExec(t, g.st, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
		SELECT ?, lock_key, ?, actor_kind, actor_id, actor_blob, enqueued_at, '{}', run_after, timeout_s, created_at FROM jobs WHERE id = ?`, jobs.KindDeploy, jobs.StateSucceeded, job)
	if last = must2[ServiceOut](t, g, "services.get", m{"service": "p/web"}).LastRestart; last != nil {
		t.Fatalf("%+v", last)
	}
	g.ops.restartFn = nil
	if s := g.wait(g.restartJob()); s != jobs.StateSucceeded {
		t.Fatal(s)
	}
	if last = must2[ServiceOut](t, g, "services.get", m{"service": "p/web"}).LastRestart; last == nil || *last != (LastRestart{State: jobs.StateSucceeded}) {
		t.Fatalf("%+v", last)
	}
}

// ---- the check after Docker or the server restarted ----

func TestRestartCheckLooksAtEveryContainer(t *testing.T) {
	c := newCheckRig(t)
	id, first := c.svc("many", "http")
	var d int64
	var ip string
	if err := c.st.R.QueryRow(`SELECT id, ip FROM deploys WHERE service_id = ?`, id).Scan(&d, &ip); err != nil {
		t.Fatal(err)
	}
	mustExec(t, c.st, `INSERT OR REPLACE INTO deploy_instances(deploy_id, k, process, replica, ip, live) VALUES (?, 1, '', 1, ?, 0)`, d, ip)
	others := map[string]string{"": "10.250.9.2", "worker": "10.250.9.3"}
	for k, process := range []string{"", "worker"} {
		replica := 2 - k
		mustExec(t, c.st, `INSERT INTO deploy_instances(deploy_id, k, process, replica, ip, live) VALUES (?, ?, ?, ?, ?, 0)`, d, k+2, process, replica, others[process])
	}
	ids := map[string]string{}
	for process, addr := range others {
		ids[process] = c.put(id, d, 1, addr, true)
		c.routes.Track(Container{ID: ids[process], Service: id, Deploy: d, State: StateRunning, IP: addr})
	}
	var asked []string
	c.ops.healthFn = func(_ context.Context, a agentops.HealthArgs) (agentops.HealthResult, error) {
		asked = append(asked, a.Target)
		if strings.HasPrefix(a.Target, others[""]) {
			return agentops.HealthResult{Status: 500}, nil
		}
		return agentops.HealthResult{OK: true}, nil
	}
	r := c.run()
	if len(r.Bad) != 1 || !strings.Contains(r.Bad[0].Why, "HTTP 500") || slices.ContainsFunc(asked, func(a string) bool { return strings.HasPrefix(a, others["worker"]) }) {
		t.Fatal(r, asked)
	}
	// The worker down is enough to list the service.
	c.routes.Track(Container{ID: ids["worker"], Service: id, Deploy: d, State: "exited", IP: others["worker"]})
	if r = c.run(); len(r.Bad) != 1 || r.Bad[0].Why != ServiceExited {
		t.Fatal(r, first)
	}
}

// Every container of the live version, stopped ones too, the web copies first (volume
// backups' hold is to use this at the merge of plan 0042).
func TestLiveVersionListsEveryContainer(t *testing.T) {
	g := newRRig(t)
	d, ids := g.liveFour(g.svc)
	g.ops.mu.Lock()
	g.ops.cs[ids[1]].running = false
	g.ops.mu.Unlock()
	got, err := g.runner.liveVersion(context.Background(), g.svc, d)
	if err != nil || len(got) != 4 {
		t.Fatal(got, err)
	}
	for i, c := range got {
		if c.ID != ids[i] || c.IP != "10.250.0."+strconv.Itoa(2+i) || c.Running == (i == 1) || (c.Process == "worker") != (i == 3) {
			t.Errorf("%d: %+v", i, c)
		}
	}
}

// With every copy of web gone and the worker running there is nothing to start: the resync
// runs no action, so it writes no audit row.
func TestAResyncWithNothingToStartRunsNoAction(t *testing.T) {
	g := newShapeRig(t)
	d, ids := g.half([]bool{true, true, true, true})
	mustExec(t, g.st, `UPDATE deploys SET status = 'succeeded' WHERE id = ?`, d)
	mustExec(t, g.st, `UPDATE jobs SET state = 'succeeded'`)
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, g.svc)
	g.ops.mu.Lock()
	for _, id := range ids[:3] {
		delete(g.ops.cs, id)
	}
	g.ops.mu.Unlock()
	g.resync(true)
	rows := g.auditRows()
	for range 5 {
		g.resync(true)
	}
	if got := g.auditRows(); got != rows || g.ops.count("start") != 0 {
		t.Errorf("%d audit rows after %d, %d starts", got, rows, g.ops.count("start"))
	}
}
