package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// D2 and D4: a Stop does not cut into a restore, a volume restore or a data deploy, whether
// it waits or runs.
func TestStopIsRefusedDuringADataChange(t *testing.T) {
	for _, kind := range []string{jobs.KindRestore, jobs.KindVolumeRestore, jobs.KindDataDeploy} {
		for _, state := range []string{jobs.StateQueued, jobs.StateRunning} {
			t.Run(kind+" "+state, func(t *testing.T) {
				g, d := powerRig(t)
				g.sched.Pause()
				mustExec(t, g.st, `INSERT INTO jobs(kind, lock_key, state, payload_json, actor_kind, actor_id, actor_blob, enqueued_at, run_after, max_attempts, timeout_s, created_at)
					VALUES (?, ?, ?, '{}', 'user', '1', '', 'x', 'x', 1, 60, 'x')`, kind, jobs.LockKey(g.svc), state)
				_, err := g.invoke(stopAdmin, "services.stop", m{"service": "p/web"})
				wantRefused(t, err, stopBusyData)
				if g.wantedStop() || !g.running(d) {
					t.Error("something was done all the same")
				}
			})
		}
	}
}

// An upgrade, a conversion and a data switch are refused for a stopped service.
func TestNoDataDeployOfAStoppedService(t *testing.T) {
	g, _ := powerRig(t)
	markStopped(t, g.st, g.svc)
	raw, err := switchSnap(SwitchRestore).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	_, err = g.js.EnqueueDataDeploy(context.Background(), jobs.NewDataDeploy{ServiceID: g.svc, Snapshot: raw, Actor: jobs.ActorOf(stopAdmin)})
	wantRefused(t, err, stoppedMessage)
}

// Every action that deploys asks an API token for start: true, and takes it.
func TestATokenSaysStartOnEveryDeployingAction(t *testing.T) {
	token := actions.TokenActor("3", actions.RoleAdmin, actions.ScopeAdmin)
	for action, in := range map[string]m{
		"services.deploy":   {"service": "p/web"},
		"services.redeploy": {"service": "p/web"},
		"services.rollback": {"service": "p/web", "to": 1},
	} {
		t.Run(action, func(t *testing.T) {
			g, _ := powerRig(t)
			g.liveVia()
			markStopped(t, g.st, g.svc)
			mustExec(t, g.st, `UPDATE services SET stop_job_id = 0 WHERE id = ?`, g.svc)
			_, err := g.invoke(token, action, in)
			wantRefused(t, err, stoppedNeedsStart)
			with := m{"start": true}
			for k, v := range in {
				with[k] = v
			}
			if _, err := g.invoke(token, action, with); err != nil {
				t.Errorf("with start: %v", err)
			}
		})
	}
}

// C5 (1): a deploy that is past its switch when Stop is pressed finishes, and the service
// stays stopped: only a deploy queued after the Stop clears it.
func TestADeployPastItsSwitchDoesNotClearTheStop(t *testing.T) {
	g, _ := powerRig(t)
	g.expose(g.svc, 9000) // a route: the switch is an apply
	var once sync.Once
	pressed := make(chan struct{})
	var stopJob int64
	g.px.mu.Lock()
	g.px.enterCtx = func(context.Context) {
		once.Do(func() {
			// The job store directly: the action applies routes, which this apply holds.
			out, err := g.sched.EnqueueStop(context.Background(), jobs.PowerJob{ServiceID: g.svc, Actor: jobs.ActorOf(stopAdmin), TimeoutS: 60, ByAdmin: true})
			if err != nil {
				t.Error(err)
			}
			stopJob = out.JobID
			close(pressed)
		})
	}
	g.px.mu.Unlock()
	d, job := g.deploy(g.svc)
	g.wait(job)
	select {
	case <-pressed:
	default:
		t.Fatal("the deploy applied no routes, so nothing was held")
	}
	g.wait(stopJob)
	if r := g.row(d); r.status != "succeeded" {
		t.Fatalf("the deploy was past its switch and ends: %+v", r)
	}
	if !g.wantedStop() {
		t.Fatal("the deploy cleared a Stop that was pressed after it was queued")
	}
	if g.running(d) {
		t.Error("the new version still runs")
	}
}

// C5 (3): a restart job that was queued before the Stop restarts nothing.
func TestAQueuedRestartOfAStoppedServiceRestartsNothing(t *testing.T) {
	g, _ := powerRig(t)
	g.sched.Pause()
	out, err := g.invoke(rigWrite, "services.restart", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	markStopped(t, g.st, g.svc)
	g.sched.Resume()
	if s := g.wait(out.(RestartOut).Job); s != jobs.StateFailed {
		t.Errorf("the job %s", s)
	}
	for _, c := range g.ops.names() {
		if len(c) >= 7 && c[:7] == "restart" {
			t.Errorf("a container was restarted: %v", g.ops.names())
		}
	}
}

// C5 (2): finish_deploy refuses a stopped service in the action itself, whoever calls it.
func TestFinishDeployStartsNothingOfAStoppedService(t *testing.T) {
	g := newRecRig(t, nil)
	d, id := g.activeDeploy(g.svc, 1, "10.250.0.2", false)
	markStopped(t, g.st, g.svc)
	raw, err := json.Marshal(FinishDeployIn{Service: g.svc, Deploy: d})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.runner.cfg.Inv.Invoke(context.Background(), ActionFinishDeploy, raw, actions.Options{}); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Errorf("%v", err)
	}
	if g.runningC(id) {
		t.Error("finish_deploy started a stopped service")
	}
}

// A Git webhook and the automatic build are unattended: no build of a stopped service.
func TestAWebhookBuildsNothingForAStoppedService(t *testing.T) {
	g := newBuildRig(t)
	g.createGit("web", nil)
	var id int64
	if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'web'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	markStopped(t, g.st, id)
	_, err := callAs[BuildStartOut](g.svcRig, actions.WebhookActor("h", "p/web"), "builds.start", m{"service": "p/web", "start": true})
	wantRefused(t, err, stoppedUnattended)
}

// A scheduled run is asked again as it is recorded: a Stop may have come since it was judged.
func TestNoScheduledRunIsRecordedForAStoppedService(t *testing.T) {
	g, _ := powerRig(t)
	markStopped(t, g.st, g.svc)
	_, err := insertTask(context.Background(), g.st, taskSpec{Service: g.svc, Kind: TaskCron, Cron: 1, Timeout: time.Minute}, time.Now())
	wantRefused(t, err, stoppedMessage)
}

type oldAgent struct{}

func (oldAgent) Check(_ context.Context, srv Server, _ ...string) error {
	return &ServerError{Server: srv.Name, Err: ErrAgentTooOld}
}

// An agent that does not know Stop: the Stop is refused, nothing is written, and the state of
// a service that is wanted stopped there is not claimed.
func TestAnAgentWithoutStopIsNotAsked(t *testing.T) {
	g := newRRig(t)
	g.start(false)
	RegisterServiceActions(g.reg, ServiceDeps{DB: g.st, Routes: g.routes, Jobs: g.sched, Gate: oldAgent{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, addDeploy(t, g.st, g.svc, 1, "succeeded", "10.250.0.2"), g.svc)
	mustExec(t, g.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	mustExec(t, g.st, `DROP TRIGGER projects_server_fixed`)
	mustExec(t, g.st, `UPDATE projects SET server_name = 'web1' WHERE id = 1`)
	if _, err := g.invoke(stopAdmin, "services.stop", m{"service": "p/web"}); err == nil {
		t.Error("an old agent was asked to stop")
	}
	if g.wantedStop() {
		t.Error("the wanted state was written")
	}
	markStopped(t, g.st, g.svc)
	out, err := g.invoke(rigRead, "services.get", m{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	if o := out.(ServiceOut); o.State != ServiceUnknown || o.LastKnownState != ServiceStopped {
		t.Errorf("%s, last known %s", o.State, o.LastKnownState)
	}
}

// The same for a promote, whose target is the stopped one.
func TestATokenSaysStartOnAPromote(t *testing.T) {
	token := actions.TokenActor("3", actions.RoleAdmin, actions.ScopeAdmin)
	c := newCfgRig(t)
	c.second("nginx:2")
	c.fixture(1, snapWith(func(s *Snapshot) { s.ImageRef, s.ContainerPort, s.MemoryMB = "nginx:1", 9090, 64 }), true)
	mustExec(t, c.st, `UPDATE services SET image_ref = 'nginx:1' WHERE id = ?`, c.svc)
	markStopped(t, c.st, c.svc)
	_, err := c.promote(token, nil)
	wantRefused(t, err, stoppedNeedsStart)
	if _, err := c.promote(token, m{"start": true}); err != nil {
		t.Errorf("with start: %v", err)
	}
}

// Rev should 2: a blue-green deploy that fails on a stopped service says that it is stopped.
func TestAFailedDeployOfAStoppedServiceSaysSo(t *testing.T) {
	g, _ := powerRig(t)
	g.liveVia()
	markStopped(t, g.st, g.svc)
	mustExec(t, g.st, `UPDATE services SET stop_job_id = 0 WHERE id = ?`, g.svc)
	g.ops.startErrFn = func(string) error { return errors.New("no") }
	out, err := g.invoke(adminTok, "services.redeploy", m{"service": "p/web", "start": true})
	if err != nil {
		t.Fatal(err)
	}
	g.wait(out.(DeployOut).Job)
	var reason string
	if err := g.st.R.QueryRow(`SELECT reason FROM deploys WHERE service_id = ? ORDER BY number DESC`, g.svc).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reason, deployFailedStopped) {
		t.Error(reason)
	}
}

// Security should 2: the size limit is measured on the rules of the running app, so that a
// stopped app's short rule does not let in what no longer fits after its Start.
func TestTheRulesLimitIsMeasuredAsIfTheAppRuns(t *testing.T) {
	g, _ := powerRig(t)
	markStopped(t, g.st, g.svc)
	mustExec(t, g.st, `INSERT INTO path_redirects(service_id, path, target, permanent, created_at) VALUES (?, '/a', '/`+strings.Repeat("x", 2000)+`', 0, 1)`, g.svc)
	running, err := readRules(context.Background(), g.st.R, "", false)
	if err != nil {
		t.Fatal(err)
	}
	sent, err := loadRules(context.Background(), g.st.R, "")
	if err != nil {
		t.Fatal(err)
	}
	if running.size() < 2000 || sent.size() > 200 {
		t.Errorf("measured %d, sent %d", running.size(), sent.size())
	}
}

// Security should 3: a member's Stop does not replace an administrator's that still waits.
func TestAMembersStopDoesNotReplaceAWaitingStopOfAnAdministrator(t *testing.T) {
	g := newRRig(t)
	g.start(true) // the gate stays shut: the job waits
	enqueue := func(by jobs.Actor, admin bool) (jobs.Powered, error) {
		return g.sched.EnqueueStop(context.Background(), jobs.PowerJob{ServiceID: g.svc, Actor: by, TimeoutS: 60, ByAdmin: admin})
	}
	first, err := enqueue(jobs.ActorOf(adminTok), true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = enqueue(jobs.ActorOf(rigWrite), false)
	wantRefused(t, err, "an administrator already stopped this service")
	var id int64
	var state string
	if err := g.st.R.QueryRow(`SELECT id, state FROM jobs WHERE kind = 'service_stop' ORDER BY id DESC LIMIT 1`).Scan(&id, &state); err != nil {
		t.Fatal(err)
	}
	if id != first.JobID || state != jobs.StateQueued {
		t.Errorf("job %d is %s, want %d waiting", id, state, first.JobID)
	}
	if _, err := enqueue(jobs.ActorOf(adminTok), true); err != nil {
		t.Errorf("an administrator replaces a waiting Stop: %v", err)
	}
}

// The same at the action: a stopped app's rules are refused when they are too large together.
func TestASiteRuleTooLargeIsRefusedWhileStopped(t *testing.T) {
	g, _ := powerRig(t)
	g.expose(g.svc, 9000)
	markStopped(t, g.st, g.svc)
	var list []m
	for i := range 50 {
		list = append(list, m{"from": fmt.Sprintf("/p%d/", i) + strings.Repeat("y", 450), "to": "/" + strings.Repeat("x", 450)})
	}
	_, err := g.invoke(adminTok, "services.set_redirects", m{"service": "p/web", "redirects": list})
	wantRefused(t, err, rulesTooLarge)
}
