package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// keptLog is one call of the deploy-log hook.
type keptLog struct {
	deploy          int64
	container, note string
}

type keptLogs struct {
	mu  sync.Mutex
	all []keptLog
}

func (k *keptLogs) opt() rigOpt {
	return func(c *RunnerConfig) {
		c.KeepLog = func(_ context.Context, d int64, id string) error { return k.add(d, id, "") }
		c.KeepLogNote = func(_ context.Context, d int64, id, note string) error { return k.add(d, id, note) }
	}
}

func (k *keptLogs) add(d int64, id, note string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.all = append(k.all, keptLog{d, id, note})
	return nil
}

// web3 is a deploy of three copies of the app and one worker.
func web3(s *Snapshot) {
	s.Replicas = 3
	w := proc("worker")
	w.Health.Passes, w.Health.TimeoutS = 1, 5
	s.Processes = []Process{w}
}

// liveFour makes a live version of web3: four running containers with their rows.
func (g *rrig) liveFour(svc int64) (int64, []string) {
	g.t.Helper()
	d := addDeploy(g.t, g.st, svc, 1, "succeeded", "10.250.0.2")
	mustExec(g.t, g.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, svc)
	var ids []string
	for i, sl := range slotsOf(3, []Process{proc("worker")}) {
		ip := "10.250.0." + strconv.Itoa(2+i)
		mustExec(g.t, g.st, `INSERT INTO deploy_instances(deploy_id, k, process, replica, ip, live) VALUES (?, ?, ?, ?, ?, 0)`, d, sl.k, sl.process, sl.replica, ip)
		id := strings.Repeat(string(rune('a'+i)), 8) + strings.Repeat("0", 56)
		g.ops.mu.Lock()
		g.ops.cs[id] = &fcont{id: id, name: instanceContainerName("p", "web", d, 1, sl.k), ip: ip, image: testImageID, running: true, labels: map[string]string{
			agentops.LabelProject: "1", agentops.LabelService: strconv.FormatInt(svc, 10), agentops.LabelDeploy: strconv.FormatInt(d, 10), agentops.LabelAttempt: "1"}}
		g.ops.mu.Unlock()
		g.routes.Track(Container{ID: id, Service: svc, Deploy: d, State: StateRunning, IP: ip})
		ids = append(ids, id)
	}
	return d, ids
}

// containersOf are the deploy's containers, by name.
func (g *rrig) containersOf(deploy int64) map[string]*fcont {
	g.ops.mu.Lock()
	defer g.ops.mu.Unlock()
	out := map[string]*fcont{}
	for _, c := range g.ops.cs {
		if c.labels[agentops.LabelDeploy] == strconv.FormatInt(deploy, 10) {
			out[c.name] = c
		}
	}
	return out
}

func (g *rrig) nameIDs(deploy int64) (byName map[string]string) {
	byName = map[string]string{}
	for n, c := range g.containersOf(deploy) {
		byName[n] = c.id
	}
	return byName
}

func (g *rrig) stillRuns(ids []string) bool {
	for _, id := range ids {
		if c := g.ops.find(id); c == nil || !c.running {
			return false
		}
	}
	return true
}

func TestFourContainersAreStartedCheckedAndReplaceTheOldFour(t *testing.T) {
	logs := &keptLogs{}
	g := newRRig(t, logs.opt())
	old, oldIDs := g.liveFour(g.svc)
	g.start(false)
	d, job := g.deploy(g.svc, web3)
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatal(s, g.row(d))
	}
	cs := g.containersOf(d)
	suffix := "sd-p-web-d" + strconv.FormatInt(d, 10) + "-a1"
	if len(cs) != 4 || cs[suffix] == nil || cs[suffix+"-i2"] == nil || cs[suffix+"-i3"] == nil || cs[suffix+"-i4"] == nil {
		t.Fatal(cs)
	}
	for name, c := range cs {
		if !c.running {
			t.Error(name, "is not running")
		}
	}
	ips := map[string]bool{}
	for _, c := range cs {
		ips[c.ip] = true
	}
	if len(ips) != 4 || g.row(d).ip != cs[suffix].ip {
		t.Error("addresses", ips, g.row(d).ip)
	}
	// Three web copies are probed, the worker is not: it only has to run.
	probed := map[string]bool{}
	for _, call := range g.ops.names() {
		if target, ok := strings.CutPrefix(call, "health:"); ok {
			probed[strings.TrimSuffix(target, ":8080")] = true
		}
	}
	if len(probed) != 3 || probed[cs[suffix+"-i4"].ip] {
		t.Error("probed", probed)
	}
	for _, id := range oldIDs {
		if g.ops.find(id) != nil {
			t.Error("an old container is left")
		}
	}
	// One log, container 1's.
	if len(logs.all) != 1 || logs.all[0].deploy != old || logs.all[0].container != oldIDs[0] {
		t.Error(logs.all)
	}
	// The worker has its own command and no port; only the web copies have the port.
	worker := g.ops.specs[3]
	if len(worker.Cmd) != 2 || worker.Cmd[1] != "worker.js" || worker.ExposedPorts != nil || g.ops.specs[0].ExposedPorts == nil {
		t.Error(worker.Cmd, worker.ExposedPorts)
	}
}

// A replica that dies after it passed its check, before the switch, fails the deploy; the
// old four keep serving, all new ones are removed and the dead one's log is kept.
func TestAReplicaThatDiesBetweenTheGateAndTheSwitchFailsTheDeploy(t *testing.T) {
	logs := &keptLogs{}
	g := newRRig(t, logs.opt())
	_, oldIDs := g.liveFour(g.svc)
	var d int64
	var died string
	g.runner.trace = func(e string) {
		if e == "health:done" {
			for n, c := range g.containersOf(d) {
				if strings.HasSuffix(n, "-i2") {
					g.ops.mu.Lock()
					c.running, c.exit, died = false, 1, c.id
					g.ops.mu.Unlock()
				}
			}
		}
	}
	g.start(true)
	d, job := g.deploy(g.svc, web3)
	g.sched.OpenGate()
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatal(s)
	}
	r := g.row(d)
	if r.code != CodeExited || !strings.HasPrefix(r.reason, "web.2: the new version stopped before traffic") || r.appSafe != AppSafeYes {
		t.Fatal(r)
	}
	if len(g.containersOf(d)) != 0 || !g.stillRuns(oldIDs) {
		t.Fatal("candidates left or old ones touched", g.containersOf(d))
	}
	if len(logs.all) != 1 || logs.all[0].container != died {
		t.Fatal("the dead replica's log is the one to keep", logs.all, died)
	}
	for _, list := range g.routeLists() {
		for _, route := range list {
			if route.Page != "" {
				t.Fatal("a page was served", route)
			}
		}
	}
}

func TestAWorkerThatFailsItsCheckFailsTheDeployAndItsLogIsKept(t *testing.T) {
	logs := &keptLogs{}
	g := newRRig(t, logs.opt())
	_, oldIDs := g.liveFour(g.svc)
	var worker string
	g.ops.startFn = func(c *fcont) {
		if strings.HasSuffix(c.name, "-i4") {
			c.running, c.exit, worker = false, 3, c.id
		}
	}
	g.start(false)
	d, job := g.deploy(g.svc, web3)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatal(s)
	}
	if r := g.row(d); r.code != CodeExited || !strings.HasPrefix(r.reason, "worker.1: ") || !strings.Contains(r.reason, "exited with code 3") {
		t.Fatal(r)
	}
	if len(g.containersOf(d)) != 0 || !g.stillRuns(oldIDs) {
		t.Fatal("candidates left or old ones touched")
	}
	if len(logs.all) != 1 || logs.all[0].container != worker || !strings.Contains(logs.all[0].note, "worker.1") {
		t.Fatal(logs.all, worker)
	}
}

func TestAReplicaThatNeverPassesTimesOutAndIsNamed(t *testing.T) {
	g := newRRig(t)
	_, oldIDs := g.liveFour(g.svc)
	g.ops.healthFn = func(_ context.Context, a agentops.HealthArgs) (agentops.HealthResult, error) {
		return agentops.HealthResult{OK: !strings.HasPrefix(a.Target, "10.250.0.7:"), Status: 500}, nil
	}
	g.start(false)
	d, job := g.deploy(g.svc, web3, func(s *Snapshot) {
		s.Health = SnapHealth{Kind: "http", Path: "/", TimeoutS: 5, Passes: 2}
		s.Processes[0].Health.TimeoutS = 5
	})
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatal(s)
	}
	if r := g.row(d); r.code != CodeHealthTimeout || !strings.HasPrefix(r.reason, "web.2: ") {
		t.Fatal(r)
	}
	if len(g.containersOf(d)) != 0 || !g.stillRuns(oldIDs) {
		t.Fatal("candidates left or old ones touched")
	}
}

// A create whose answer is lost leaves a container no id is known of: it is found by label.
func TestALostCreateAnswerLeavesNoContainerInStopFirst(t *testing.T) {
	g := newRRig(t)
	_, oldIDs := g.liveFour(g.svc)
	g.ops.createFn = func(_ context.Context, name string, spec dockerapi.CreateSpec, ip string) (agentops.CreateResult, error, bool) {
		if strings.HasSuffix(name, "-i3") {
			g.ops.makeContainer(name, spec, ip, false)
			return agentops.CreateResult{}, &agent.OpError{Code: agent.CodeTimeout, Msg: "timed out"}, true
		}
		return agentops.CreateResult{}, nil, false
	}
	g.start(false)
	d, job := g.deploy(g.svc, web3, stopFirstSnap)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatal(s)
	}
	if len(g.containersOf(d)) != 0 {
		t.Fatal("left", g.containersOf(d))
	}
	if !g.stillRuns(oldIDs) || g.row(d).appSafe != AppSafeYes {
		t.Fatal("the old version does not run again", g.row(d))
	}
}

func stopFirstSnap(s *Snapshot) { s.Strategy = jobs.StrategyStopFirst }

// The server goes away in the gap. A create that was never sent made no container, so the
// previous version is simply down. One that was sent and not answered may have made one: the
// app is down too, and nothing is started until the server is back and that is settled.
func TestAServerLostInTheGapSaysWhetherACandidateMayExist(t *testing.T) {
	for _, c := range []struct {
		name            string
		at              string // the end of the container name whose create the server is lost at; "": the first
		lost            error
		safe, attention string
	}{
		{"never sent", "", ErrNotSent, AppSafeNo, AttentionPreviousDown},
		{"no answer", "", ErrServerDisconnected, AppSafeNo, AttentionVersionsKept},
		{"the second never sent", "-i2", ErrNotSent, AppSafeNo, AttentionVersionsKept},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newRRig(t)
			_, oldIDs := g.liveFour(g.svc)
			gone := serr("web1", ErrNotSent)
			g.ops.createFn = func(_ context.Context, name string, _ dockerapi.CreateSpec, _ string) (agentops.CreateResult, error, bool) {
				if !strings.HasSuffix(name, c.at) {
					return agentops.CreateResult{}, nil, false
				}
				// From here on nothing reaches the server.
				g.ops.mu.Lock()
				g.ops.listErr = gone
				g.ops.startErrFn = func(string) error { return gone }
				g.ops.stopErrFn = func(string) error { return gone }
				g.ops.removeFn = func(string) error { return gone }
				g.ops.mu.Unlock()
				return agentops.CreateResult{}, serr("web1", c.lost), true
			}
			g.start(false)
			d, job := g.deploy(g.svc, web3, stopFirstSnap)
			if s := g.wait(job); s != jobs.StateFailed {
				t.Fatal(s)
			}
			var attention string
			g.st.R.QueryRow(`SELECT COALESCE(needs_attention, '') FROM services WHERE id = ?`, g.svc).Scan(&attention)
			if r := g.row(d); r.code != CodeServerDisconnected || r.appSafe != c.safe || attention != c.attention {
				t.Errorf("code %q app_safe %q attention %q, want %q %q %q: %s", r.code, r.appSafe, attention, CodeServerDisconnected, c.safe, c.attention, r.reason)
			}
			if g.stillRuns(oldIDs[:1]) {
				t.Error("the previous version runs, though nothing could start it")
			}
		})
	}
}

func TestStopFirstStopsAllOldContainersBeforeItStartsTheNewOnes(t *testing.T) {
	g := newRRig(t)
	_, oldIDs := g.liveFour(g.svc)
	var runningAtStart []string
	g.ops.startFn = func(c *fcont) {
		for _, id := range oldIDs {
			if o := g.ops.find(id); o != nil && o.running {
				runningAtStart = append(runningAtStart, o.name)
			}
		}
	}
	g.start(false)
	d, job := g.deploy(g.svc, web3, stopFirstSnap)
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatal(s, g.row(d))
	}
	if len(runningAtStart) != 0 {
		t.Fatal("a new container started beside", runningAtStart)
	}
	if len(g.containersOf(d)) != 4 {
		t.Fatal(g.containersOf(d))
	}
}

// Stop-first: the new version fails, every old container is started again and checked, one
// that cannot start does not keep the others down.
func TestStopFirstStartsEveryOldContainerAgain(t *testing.T) {
	for name, broken := range map[string]bool{"all start": false, "one cannot": true} {
		t.Run(name, func(t *testing.T) {
			g := newRRig(t)
			_, oldIDs := g.liveFour(g.svc)
			g.ops.startFn = func(c *fcont) {
				if strings.HasSuffix(c.name, "-i4") && !strings.HasPrefix(c.id, "dddd") {
					c.running, c.exit = false, 3
				}
			}
			if broken {
				g.ops.startErrFn = func(id string) error {
					if id == oldIDs[1] {
						return opErr(agent.CodeDocker, "no")
					}
					return nil
				}
			}
			g.start(false)
			d, job := g.deploy(g.svc, web3, stopFirstSnap)
			if s := g.wait(job); s != jobs.StateFailed {
				t.Fatal(s)
			}
			for i, id := range oldIDs {
				if c := g.ops.find(id); c == nil || c.running == (broken && i == 1) {
					t.Error("old container", i, c)
				}
			}
			// The copies that did start serve: the app is not down (systems review S1).
			row := g.row(d)
			if row.appSafe != AppSafeYes {
				t.Error(row)
			}
			if broken && (!strings.Contains(row.reason, "3 of 4 containers of the previous version are serving; web.") || !strings.Contains(row.reason, " is not running: it could not be started: ") || g.attentionOf().String != AttentionPreviousDown) {
				t.Error(row.reason, g.attentionOf().String)
			}
		})
	}
}

// An image the agent would refuse at create is refused at the check stage, before a stop-first
// deploy has stopped anything.
func TestStopFirstStopsNothingForAnImageWithOurLabels(t *testing.T) {
	g := newRRig(t)
	_, oldIDs := g.liveFour(g.svc)
	g.ops.imageLabels = []string{"io.serverdock.process"}
	g.start(false)
	d, job := g.deploy(g.svc, web3, stopFirstSnap)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatal(s)
	}
	if r := g.row(d); r.code != CodePolicy || !strings.Contains(r.reason, "io.serverdock.*") {
		t.Error(r)
	}
	if g.ops.count("stop") != 0 || g.ops.count("create") != 0 || !g.stillRuns(oldIDs) {
		t.Error("the old version was touched", g.ops.count("stop"), g.ops.count("create"))
	}
}

// A candidate that can be neither stopped nor removed: the old version is not started
// beside it.
func TestStopFirstKeepsTheOldVersionStoppedWhileACandidateIsLeft(t *testing.T) {
	g := newRRig(t)
	_, oldIDs := g.liveFour(g.svc)
	var stuck string
	g.ops.startFn = func(c *fcont) {
		if strings.HasSuffix(c.name, "-i4") {
			c.running, c.exit = false, 3
		}
		if strings.HasSuffix(c.name, "-i2") {
			stuck = c.id
		}
	}
	g.ops.stopErrFn = func(id string) error {
		if id == stuck {
			return opErr(agent.CodeDocker, "cannot stop")
		}
		return nil
	}
	g.start(false)
	g.ops.mu.Lock()
	g.ops.removeFn = func(id string) error {
		if id == stuck {
			return opErr(agent.CodeDocker, "cannot remove")
		}
		return nil
	}
	g.ops.mu.Unlock()
	d, job := g.deploy(g.svc, web3, stopFirstSnap)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatal(s)
	}
	if g.stillRuns(oldIDs[:1]) {
		t.Fatal("the old version was started beside a candidate that is left")
	}
	var attention string
	g.st.R.QueryRow(`SELECT COALESCE(needs_attention, '') FROM services WHERE id = ?`, g.svc).Scan(&attention)
	if attention != AttentionVersionsKept || !strings.Contains(g.row(d).reason, "could not be removed") {
		t.Fatal(attention, g.row(d))
	}
}

func TestLimitsAreAskedAtTheCheckStage(t *testing.T) {
	g := newRRig(t)
	other := g.service("other")
	mustExec(t, g.st, `UPDATE services SET replicas = 10, processes_json = ? WHERE id = ?`, `[{"name":"a","replicas":10},{"name":"b","replicas":10}]`, other)
	for i := range 3 {
		id := g.service("s" + strconv.Itoa(i))
		mustExec(t, g.st, `UPDATE services SET replicas = 10, processes_json = ? WHERE id = ?`, `[{"name":"a","replicas":10}]`, id)
	}
	// 30 + 3*20 = 90 in the project already.
	g.start(false)
	d, job := g.deploy(g.svc, web3)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatal(s)
	}
	if r := g.row(d); r.code != CodePolicy || !strings.Contains(r.reason, "more than 80") {
		t.Fatal(r)
	}
	if g.ops.count("create") != 0 {
		t.Fatal("a container was made")
	}
	// A single container is never refused for what is there.
	_, job = g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatal(s)
	}
}

func TestADatabaseAndAWritableMountRunOneCopy(t *testing.T) {
	st := openStore(t)
	svc := addService(t, st, "db")
	if err := containerLimits(t.Context(), st.R, svc, 2); err != nil {
		t.Fatal(err)
	}
	mustExec(t, st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'postgres', 'd', 'u', 'x')`, svc)
	if err := containerLimits(t.Context(), st.R, svc, 2); err == nil || !strings.Contains(err.Error(), "one container") {
		t.Fatal(err)
	}
	if err := containerLimits(t.Context(), st.R, svc, 1); err != nil {
		t.Fatal(err)
	}
}

func TestOneLogIsChosenByOneRule(t *testing.T) {
	names := map[string]string{"c": "sd-p-web-d1-a1-i3", "a": "sd-p-web-d1-a1", "b": "sd-p-web-d1-a1-i2"}
	if got := logContainer(names, "sd-p-web-d1-a1-i3"); got != "c" {
		t.Error("the failed one:", got)
	}
	if got := logContainer(names, ""); got != "a" {
		t.Error("container 1:", got)
	}
	if got := logContainer(names, "gone"); got != "a" {
		t.Error("container 1 when the failed one is not there:", got)
	}
	delete(names, "a")
	if got := logContainer(names, ""); got != "b" || logContainer(nil, "") != "" {
		t.Error("the first by name:", got)
	}
}

// Bringing the old version back starts its containers side by side, inside a bound made from
// its own health timeout: the new version's short one would call a slow old version down.
func TestStopFirstRestoresSideBySideWithinTheOldVersionsBound(t *testing.T) {
	g := newRRig(t)
	g.routes.px = &poolProxy{fakeProxy: g.px}
	g.liveCopies([]string{"10.250.0.2", "10.250.0.3", "10.250.0.4"}, 8080) // its health timeout is 30 s
	g.start(false)
	isOld := map[string]bool{}
	for _, c := range g.containersOfLive(g.svc) {
		isOld[c.id] = true
	}
	var mu sync.Mutex
	now, most, least := 0, 0, time.Hour
	g.ops.startWait = func(ctx context.Context, id string) {
		if !isOld[id] {
			return
		}
		deadline, _ := ctx.Deadline()
		mu.Lock()
		now++
		most, least = max(most, now), min(least, time.Until(deadline))
		mu.Unlock()
		time.Sleep(100 * time.Millisecond)
		mu.Lock()
		now--
		mu.Unlock()
	}
	g.ops.startFn = func(c *fcont) {
		if !isOld[c.id] && strings.HasSuffix(c.name, "-i4") {
			c.running, c.exit = false, 3
		}
	}
	d, job := g.deploy(g.svc, web3, stopFirstSnap, func(s *Snapshot) { s.Health.TimeoutS = 5 })
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatal(s)
	}
	if r := g.row(d); r.appSafe != AppSafeYes {
		t.Fatal(r)
	}
	if most < 2 || least < 50*time.Second {
		t.Errorf("%d started at once, %s left for them", most, least)
	}
}

// A copy that crashes while the other containers are still starting fails the deploy: the
// restart count its health gate starts from is taken right after its own start.
func TestACrashWhileTheOthersStartIsSeen(t *testing.T) {
	g := newRRig(t)
	g.liveFour(g.svc)
	var first *fcont
	g.ops.startFn = func(c *fcont) {
		g.ops.mu.Lock()
		defer g.ops.mu.Unlock()
		switch {
		case first == nil:
			first = c
		case strings.HasSuffix(c.name, "-i3"):
			first.restarts = 3
		}
	}
	g.start(false)
	d, job := g.deploy(g.svc, web3)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatal(s, g.row(d))
	}
}

// A delete stops the containers a few at a time: twenty that ignore SIGTERM must not take
// twenty grace times.
func TestADeleteStopsContainersSideBySide(t *testing.T) {
	g := newRRig(t)
	g.deployedFour()
	var mu sync.Mutex
	now, most := 0, 0
	g.ops.stopGraceFn = func(int) {
		mu.Lock()
		now++
		most = max(most, now)
		mu.Unlock()
		time.Sleep(100 * time.Millisecond)
		mu.Lock()
		now--
		mu.Unlock()
	}
	out, err := g.deleteAs(adminActor(), "p/web", "p/web")
	if err != nil {
		t.Fatal(err)
	}
	if s := g.wait(out.Job); s != jobs.StateSucceeded {
		t.Fatal(s, g.jobError(out.Job))
	}
	if most < 2 {
		t.Error("one at a time")
	}
}

// A rollback runs today's copies and processes on the old image. When a process cannot run
// there, the live version stays whole and the message says what to do.
func TestARollbackRunsTodaysProcesses(t *testing.T) {
	for name, workerFails := range map[string]bool{"it runs": false, "the worker cannot run": true} {
		t.Run(name, func(t *testing.T) {
			g := newRRig(t)
			g.routes.px = &poolProxy{fakeProxy: g.px}
			g.start(false)
			g.services()
			first, job := g.deploy(g.svc) // one container
			if s := g.wait(job); s != jobs.StateSucceeded {
				t.Fatal(s, g.row(first))
			}
			processes, err := json.Marshal([]Process{proc("worker")})
			if err != nil {
				t.Fatal(err)
			}
			mustExec(t, g.st, `UPDATE services SET replicas = 3, processes_json = ? WHERE id = ?`, string(processes), g.svc)
			live, job := g.deploy(g.svc, web3)
			if s := g.wait(job); s != jobs.StateSucceeded {
				t.Fatal(s, g.row(live))
			}
			var liveIDs []string
			for _, c := range g.containersOf(live) {
				liveIDs = append(liveIDs, c.id)
			}
			if workerFails {
				g.ops.startFn = func(c *fcont) {
					if strings.HasSuffix(c.name, "-i4") {
						c.running, c.exit = false, 127
					}
				}
			}
			out, err := g.invoke(rigWrite, "services.rollback", m{"service": "p/web", "to": 1})
			if err != nil {
				t.Fatal(err)
			}
			d := out.(DeployOut)
			state := g.wait(d.Job)
			var id int64
			if err := g.st.R.QueryRow(`SELECT id FROM deploys WHERE job_id = ?`, d.Job).Scan(&id); err != nil {
				t.Fatal(err)
			}
			if !workerFails {
				if state != jobs.StateSucceeded || len(g.containersOf(id)) != 4 || len(g.containersOf(live)) != 0 {
					t.Fatal(state, g.row(id), len(g.containersOf(id)), len(g.containersOf(live)))
				}
				return
			}
			if state != jobs.StateFailed || !g.stillRuns(liveIDs) || len(g.containersOf(id)) != 0 {
				t.Fatal(state, g.row(id), len(g.containersOf(id)))
			}
			if r := g.row(id); !strings.Contains(r.reason, "may not have the command of worker") {
				t.Error(r.reason)
			}
		})
	}
}

// Memory limits that add up to more than the server has are said at the check stage, with
// both numbers, and the deploy goes on.
func TestTheCheckStageSaysWhatTheContainersMayUse(t *testing.T) {
	g := newRRig(t)
	g.routes.px = &poolProxy{fakeProxy: g.px}
	g.runner.cfg.Host = &fakeFacts{facts: dockerapi.HostFacts{MemTotal: 1 << 30, NCPU: 4}}
	g.start(false)
	d, job := g.deploy(g.svc, web3, func(s *Snapshot) { s.MemoryMB = 512 })
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatal(s, g.row(d))
	}
	var detail string
	if err := g.st.R.QueryRow(`SELECT detail FROM deploy_stages WHERE deploy_id = ? AND stage = ?`, d, StageCheck).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "1536 MB, 3072 MB while a blue-green deploy") || !strings.Contains(detail, "1024 MB; a stop-first deploy") {
		t.Error(detail)
	}
}

// A copy that was gone before the deploy is named as that, not as one that could not be
// started.
func TestStopFirstSaysThatAContainerWasAlreadyGone(t *testing.T) {
	g := newRRig(t)
	_, oldIDs := g.liveFour(g.svc)
	g.ops.startFn = func(c *fcont) {
		if strings.HasSuffix(c.name, "-i4") && !strings.HasPrefix(c.id, "dddd") {
			c.running, c.exit = false, 3
		}
	}
	g.ops.mu.Lock()
	delete(g.ops.cs, oldIDs[1])
	g.ops.mu.Unlock()
	g.start(false)
	d, job := g.deploy(g.svc, web3, stopFirstSnap)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatal(s)
	}
	if row := g.row(d); !strings.Contains(row.reason, "web.2 is not running: its container no longer exists") {
		t.Error(row.reason)
	}
}

// Logs are read from container 1 unless another is named; a container that is gone or that
// the app does not have says so.
func TestLogsOfTheContainerThatIsAskedFor(t *testing.T) {
	g := newRRig(t)
	g.liveFour(g.svc)
	l := &LiveLogs{DB: g.st, Routes: g.routes}
	ctx := context.Background()
	idOf := map[string]string{}
	for _, c := range g.routes.State().snapshot() {
		idOf[c.IP] = c.ID
	}
	for instance, ip := range map[string]string{"": "10.250.0.2", "web.1": "10.250.0.2", "web.3": "10.250.0.4", "worker.1": "10.250.0.5"} {
		tg, err := l.target(ctx, "p/web", instance)
		if err != nil || tg.container == "" || tg.container != idOf[ip] {
			t.Errorf("%q: %q %v", instance, tg.container, err)
		}
	}
	if _, err := l.target(ctx, "p/web", "web.4"); err == nil || !strings.Contains(err.Error(), "the app has no container web.4: it has web.1, web.2, web.3, worker.1") {
		t.Error(err)
	}
	gone, _ := g.routes.State().Get(idOf["10.250.0.3"])
	g.routes.Untrack(gone.ID)
	if _, err := l.target(ctx, "p/web", "web.2"); !errors.Is(err, ErrNoContainer) || !strings.Contains(err.Error(), "web.2 is gone: use Redeploy") {
		t.Error(err)
	}
	for _, bad := range []string{"web", "web.0", "Web.1", "web.1 ", "../x.1", "web.100"} {
		if (LiveIn{Service: "p/web", Instance: bad}).Validate() == nil {
			t.Errorf("%q passed", bad)
		}
	}
	if (SearchIn{Query: "x", Instance: "web.2"}).Validate() == nil || (SearchIn{Query: "x", Instance: "web.2", Services: []string{"p/web"}}).Validate() != nil {
		t.Error("an instance needs exactly one service")
	}
}

// An image for another processor fails the deploy before the old version is touched
// (plan 0045, wrong_arch); an image that names none is not judged.
func TestAWrongProcessorIsRefusedBeforeTheSwitch(t *testing.T) {
	g := newRRig(t)
	_, oldIDs := g.liveFour(g.svc)
	g.ops.arch = "mips64"
	g.start(false)
	d, job := g.deploy(g.svc, web3, stopFirstSnap)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatal(s)
	}
	if r := g.row(d); r.code != CodeWrongArch || !strings.Contains(r.reason, "This image is for mips64; this server is "+runtime.GOARCH+".") {
		t.Error(r)
	}
	if g.ops.count("stop") != 0 || g.ops.count("create") != 0 || !g.stillRuns(oldIDs) {
		t.Error("the old version was touched")
	}
	g.ops.arch = ""
	_, job = g.deploy(g.svc, web3, stopFirstSnap)
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatal(s)
	}
}

// The processor of a server that is not this one is what its agent last told.
func TestServerArch(t *testing.T) {
	g := newRRig(t)
	if _, err := g.st.W.Exec(`INSERT INTO servers(name, state, created_at, updated_at, info_json) VALUES ('box', 'pending', 'x', 'x', '{"arch":"arm64"}')`); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"BOX": "arm64", "unknown": ""} {
		rn := &run{r: &Runner{cfg: RunnerConfig{DB: g.st}, server: RemoteServer(name)}}
		if got := rn.serverArch(context.Background()); got != want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// The check refuses only what this server has never run: 32-bit images beside 64-bit ones, a
// version that was live before, and an app that already runs through emulation go on.
func TestTheProcessorCheckLetsWhatRunsGoOnRunning(t *testing.T) {
	g := newRRig(t)
	g.liveFour(g.svc)
	g.start(false)
	deploy := func() *drow {
		t.Helper()
		d, job := g.deploy(g.svc, web3, stopFirstSnap)
		g.wait(job)
		r := g.row(d)
		return &r
	}
	detail := func() (s string) {
		if err := g.st.R.QueryRow(`SELECT ifnull(detail, '') FROM deploy_stages WHERE stage = ? AND deploy_id = (SELECT max(id) FROM deploys)`, StageCheck).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	for image, server := range map[string]string{"386": "amd64", "arm": "arm64"} {
		if !runsBeside(image, server) || runsBeside(server, image) {
			t.Errorf("%s on %s", image, server)
		}
	}
	// A 32-bit image that never ran here: the 64-bit processor runs it itself.
	narrow := map[string]string{"amd64": "386", "arm64": "arm"}[runtime.GOARCH]
	mustExec(t, g.st, `UPDATE deploys SET image_id = 'sha256:old' WHERE service_id = ?`, g.svc)
	g.ops.archs = map[string]string{testImageID: narrow, "sha256:old": runtime.GOARCH}
	if r := deploy(); r.code != "" {
		t.Fatalf("%s on %s: %+v %q", narrow, runtime.GOARCH, r, detail())
	}
	// The live version's image is for this processor too.
	g.ops.arch = "mips64"
	mustExec(t, g.st, `UPDATE deploys SET image_id = 'sha256:old' WHERE id = (SELECT active_deploy_id FROM services WHERE id = ?)`, g.svc)
	g.ops.archs = map[string]string{"sha256:old": "mips64"}
	if r := deploy(); r.code != "" || !strings.Contains(detail(), "only through emulation") {
		t.Fatalf("as the live version: %+v %q", r, detail())
	}
	// This very image ran here before, though the live one is another.
	g.ops.archs = map[string]string{testImageID: "mips64"}
	g.ops.arch = runtime.GOARCH
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = (SELECT min(id) FROM deploys WHERE service_id = ?1) WHERE id = ?1`, g.svc)
	mustExec(t, g.st, `UPDATE deploys SET image_id = 'sha256:old' WHERE id = (SELECT active_deploy_id FROM services WHERE id = ?)`, g.svc)
	if r := deploy(); r.code != "" {
		t.Fatalf("a version of before: %+v", r)
	}
}
