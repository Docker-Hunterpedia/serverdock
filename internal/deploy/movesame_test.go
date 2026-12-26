package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// A move and a way back run the same version on copied data: no command before or after.
func TestMoveAndGoBackRunNoCommands(t *testing.T) {
	m := newMoveRig(t)
	mustExec(t, m.st, `UPDATE services SET before_deploy_json = '{"command":["migrate"],"timeout_s":60}' WHERE id = ?`, m.old)
	var raw string
	if err := m.st.R.QueryRow(`SELECT snapshot_json FROM deploys WHERE id = ?`, m.live).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	with, err := ParseSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	with.Before = &DeployCommand{Command: []string{"migrate"}, TimeoutS: 60}
	with.After = &DeployCommand{Command: []string{"warm"}, TimeoutS: 60}
	full, err := with.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `DELETE FROM deploys`)
	mustExec(t, m.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, repo_digest, image_id, actor_kind, actor_id, created_at)
		VALUES (?, ?, 1, 'deploy', ?, 'succeeded', ?, ?, 'user', '1', 'x')`, m.live, m.old, string(full), moveDigest, "sha256:"+strings.Repeat("d", 64))
	mustExec(t, m.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, m.live, m.old)
	if out := m.plan(t); indexOf(out.Stays, noCommandsNote) < 0 {
		t.Fatal(out.Stays)
	}
	queued := func(job int64) {
		t.Helper()
		var raw string
		if err := m.st.R.QueryRow(`SELECT snapshot_json FROM deploys WHERE job_id = ?`, job).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		snap, err := ParseSnapshot(raw)
		if err != nil || snap.Before != nil || snap.After != nil {
			t.Fatal(err, snap.Before, snap.After)
		}
	}
	m.switched(t)
	var job int64
	if err := m.st.R.QueryRow(`SELECT job_id FROM app_moves`).Scan(&job); err != nil {
		t.Fatal(err)
	}
	queued(job)
	mustExec(t, m.st, `UPDATE servers SET cert_serial = '09'`)
	out, err := m.back(adminActor(), `{"service":"p-2/web","accept":["server_away"]}`)
	if err != nil {
		t.Fatal(err)
	}
	queued(out.Job)
}

// The old app of a switched move is kept for going back: every action that is not a read is
// refused on it unless it is listed, so a new action is refused too.
func TestSwitchedOldAppIsOnlyReadDeletedOrGoneBackTo(t *testing.T) {
	m := newMoveRig(t)
	m.switched(t)
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st}}
	in := map[string]any{"service": "p/web"}
	refused := 0
	for _, a := range m.reg.List() {
		if a.Risk == actions.RiskRead {
			continue
		}
		err := d.moveGuard(context.Background(), a.Name, in)
		if may := switchedOldMay(a.Name) || moveFree(a.Name); may != (err == nil) {
			t.Errorf("%s: %v", a.Name, err)
		}
		if err != nil {
			refused++
		}
	}
	if refused < 20 {
		t.Error("only", refused)
	}
	// Another app of the same project is not the moved one; what changes the project's apps
	// together names the moved app and the way out.
	mustExec(t, m.st, `INSERT INTO services(project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		SELECT project_id, 'api', image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, 'x', 'x' FROM services WHERE id = ?`, m.old)
	for _, name := range []string{"services.restart", "services.env_set", "cron.create"} {
		if err := d.moveGuard(context.Background(), name, map[string]any{"service": "p/api"}); err != nil {
			t.Error(name, err)
		}
	}
	for _, name := range []string{"projects.clone", "environments.create"} {
		if err := d.moveGuard(context.Background(), name, map[string]any{"from": "p", "project": "p", "name": "staging"}); err != nil {
			t.Error(name, err)
		}
	}
	for _, name := range []string{"previews.settings_set", "environments.set", "templates.update"} {
		err := d.moveGuard(context.Background(), name, map[string]any{"project": "p"})
		if err == nil || !strings.Contains(err.Error(), "p/web was moved to web2 and is kept for going back: delete it or go back first") {
			t.Error(name, err)
		}
	}
	for _, name := range []string{"webhooks.create", "image_hooks.create", "services.env_set", "cron.create", "cron.update", "services.restart",
		"services.set_deploy_commands", "services.set_processes", "ports.set", "services.set_public_port", "a.new_action"} {
		if err := d.moveGuard(context.Background(), name, in); err == nil {
			t.Error(name, "allowed")
		}
	}
}

// While a move prepares, the old app is run and nothing about it is changed: the new app was
// copied when the move was queued.
func TestPreparingMoveKeepsBothAppsAsTheyAre(t *testing.T) {
	m := newMoveRig(t)
	if _, err := m.move(); err != nil {
		t.Fatal(err)
	}
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st}}
	refused := 0
	for _, a := range m.reg.List() {
		if a.Risk == actions.RiskRead {
			continue
		}
		err := d.moveGuard(context.Background(), a.Name, map[string]any{"service": "p/web"})
		if may := preparingMay(a.Name) || moveFree(a.Name); may != (err == nil) {
			t.Errorf("%s: %v", a.Name, err)
		}
		if err != nil {
			refused++
		}
		if a.Name != "jobs.run_deploy" && !moveFree(a.Name) && d.moveGuard(context.Background(), a.Name, map[string]any{"service": "p-2/web"}) == nil {
			t.Error(a.Name, "allowed on the new app")
		}
	}
	if refused < 30 {
		t.Error("only", refused)
	}
	// No new app and no previews in either project.
	for _, name := range []string{"services.create", "databases.create", "compose.deploy", "previews.settings_set"} {
		for _, project := range []string{"p", "p-2"} {
			if err := d.moveGuard(context.Background(), name, map[string]any{"project": project, "name": "api"}); err == nil {
				t.Error(name, project, "allowed")
			}
		}
	}
	for _, name := range []string{"services.env_set", "cron.update", "webhooks.create", "ports.set", "a.new_action"} {
		if preparingMay(name) {
			t.Error(name)
		}
	}
}

// What the plan refuses is asked again before the app is stopped, and a name that cannot go
// along any more is left behind, not found out after the outage.
func TestRunningMoveAsksAgain(t *testing.T) {
	const newApp = `INSERT INTO services(project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		SELECT project_id, 'api', image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, 'x', 'x' FROM services WHERE id = ?`
	start := func(t *testing.T) (*moveRig, openMove) {
		m := newMoveRig(t)
		res, err := m.reg.Invoke(context.Background(), adminActor(), "moves.move", []byte(m.planned("moves.plan", `{"service":"p/web","server":"web2","keep_name":true}`)), actions.Options{Confirm: "p/web"})
		if err != nil {
			t.Fatal(err)
		}
		out := res.Out.(MoveOut)
		var to int64
		if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves`).Scan(&to); err != nil {
			t.Fatal(err)
		}
		open, err := m.runner.moveOfDeploy(context.Background(), m.st.R, DataDeploy{Job: out.Job, Service: to, Snapshot: Snapshot{Move: out.Move}}, "preparing")
		if err != nil {
			t.Fatal(err)
		}
		return m, open
	}
	row := func(m *moveRig) (state string, swap bool, reason string) {
		if err := m.st.R.QueryRow(`SELECT state, swap_names, COALESCE(reason, '') FROM app_moves`).Scan(&state, &swap, &reason); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Run("as confirmed", func(t *testing.T) {
		m, open := start(t)
		if err := m.runner.moveRuns(context.Background(), open); err != nil {
			t.Fatal(err)
		}
		if state, swap, reason := row(m); state != "running" || !swap || reason != "" {
			t.Fatal(state, swap, reason)
		}
		// Something that came after all: the commit switches without the names.
		mustExec(t, m.st, newApp, m.old)
		if err := m.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
			return m.runner.moveCommit(context.Background(), tx, DataDeploy{Job: m.jobOf(t), Service: open.to, Snapshot: Snapshot{Move: open.id}})
		}); err != nil {
			t.Fatal(err)
		}
		var name string
		if err := m.st.R.QueryRow(`SELECT p.name FROM projects p JOIN services s ON s.project_id = p.id WHERE s.id = ?`, m.old).Scan(&name); err != nil {
			t.Fatal(err)
		}
		if state, _, reason := row(m); state != "switched" || name != "p" || !strings.HasPrefix(reason, notSwapped) {
			t.Fatal(state, name, reason)
		}
	})
	t.Run("another app came", func(t *testing.T) {
		m, open := start(t)
		mustExec(t, m.st, newApp, m.old)
		if err := m.runner.moveRuns(context.Background(), open); err != nil {
			t.Fatal(err)
		}
		if state, swap, reason := row(m); state != "running" || swap || reason != notSwapped+"p/api was added" {
			t.Fatal(state, swap, reason)
		}
	})
	t.Run("it ended meanwhile", func(t *testing.T) {
		m, open := start(t)
		mustExec(t, m.st, newApp, m.old)
		mustExec(t, m.st, `UPDATE app_moves SET state = 'failed'`)
		if err := m.runner.moveRuns(context.Background(), open); err == nil {
			t.Fatal("it goes on")
		}
	})
	t.Run("a public port came", func(t *testing.T) {
		m, open := start(t)
		mustExec(t, m.st, `UPDATE services SET public_port = 5000 WHERE id = ?`, m.old)
		err := m.runner.moveRuns(context.Background(), open)
		if err == nil || !strings.Contains(err.Error(), "changed since the move was confirmed") {
			t.Fatal(err)
		}
		if state, _, _ := row(m); state != "preparing" {
			t.Fatal(state)
		}
	})
}

func (m *moveRig) jobOf(t *testing.T) (job int64) {
	t.Helper()
	if err := m.st.R.QueryRow(`SELECT job_id FROM app_moves`).Scan(&job); err != nil {
		t.Fatal(err)
	}
	return job
}

// Two rows of an address that one app may have once are named before anything stops.
func TestGoBackNamesASecondWebhook(t *testing.T) {
	m := newMoveRig(t)
	newID := m.switched(t)
	for i, id := range []int64{m.old, newID} {
		mustExec(t, m.st, `INSERT INTO webhooks(public_id, service_id, secret, created_at) VALUES (?, ?, x'00', 'x')`, strings.Repeat("a", 23)+string(rune('0'+i)), id)
	}
	mustExec(t, m.st, `UPDATE servers SET cert_serial = '09'`)
	if _, err := m.back(adminActor(), `{"service":"p-2/web","accept":["server_away"]}`); err == nil || !strings.Contains(err.Error(), "each have a webhook") {
		t.Fatal(err)
	}
}

// Both machines are compared before anything is sent to either: no image is pulled and no
// container made for one that was enrolled again while the job waited.
func TestMoveAndGoBackCompareTheMachinesFirst(t *testing.T) {
	sent := func(m *moveRig) bool {
		for _, c := range m.ops.names() {
			if strings.HasPrefix(c, "pull") || strings.HasPrefix(c, "create") || strings.HasPrefix(c, "volume_") {
				return true
			}
		}
		return false
	}
	t.Run("move", func(t *testing.T) {
		m := newMoveRig(t)
		res, err := m.move()
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, m.st, `UPDATE servers SET cert_serial = '03'`)
		m.sched.OpenGate()
		if state := m.wait(res.(MoveOut).Job); state != jobs.StateFailed || sent(m) {
			t.Fatal(state, m.ops.names())
		}
	})
	t.Run("way back", func(t *testing.T) {
		m := newMoveRig(t)
		m.switched(t)
		out, err := m.back(adminActor(), `{"service":"p-2/web","accept":["server_away"]}`)
		if err != nil {
			t.Fatal(err)
		}
		// The old server is this one in the rig: say it was another, which is gone.
		mustExec(t, m.st, `UPDATE app_moves SET from_server = 'web9', from_instance = 'cccccccccccccccc', from_cert_serial = '07'`)
		m.sched.OpenGate()
		if state := m.wait(out.Job); state != jobs.StateFailed || sent(m) {
			t.Fatal(state, m.ops.names())
		}
	})
}

// A container made for an empty volume fills it from the image, so the new app's is made
// after the copy, also when it has config files.
func TestMoveMakesTheContainerAfterTheCopy(t *testing.T) {
	m := newMoveRig(t)
	m.ops.volSizes[0].Size = 5 // what the fake volume holds
	if _, err := m.invoke(adminActor(), "services.files_set", map[string]any{"service": "p/web", "base_version": 0,
		"files": []map[string]any{{"path": "/etc/app.conf", "content": "x"}}}); err != nil {
		t.Fatal(err)
	}
	m.deployed(t)
	from := volumeName(instance, m.old, "data", "")
	m.runner.cfg.Box = testBox(t, 1) // the actions' box, to read the files back
	m.runner.cfg.Ops = &moveOpsFake{fakeOps: m.ops, vols: map[string][]byte{from: volumeTar()}}
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	m.sched.OpenGate()
	if state := m.wait(res.(MoveOut).Job); state != jobs.StateSucceeded {
		var why string
		_ = m.st.R.QueryRow(`SELECT COALESCE(reason, '') FROM deploys WHERE job_id = ?`, res.(MoveOut).Job).Scan(&why)
		t.Fatal(state, why, m.ops.names())
	}
	calls := m.ops.names()
	copied, made := -1, -1
	for i, c := range calls {
		if strings.HasPrefix(c, "volume_in:") {
			copied = i
		}
		if strings.HasPrefix(c, "create:") && made < 0 {
			made = i
		}
	}
	if copied < 0 || made < copied {
		t.Fatal(copied, made, calls)
	}
}

// An app that was added never closes the way back: the names stay, after a tick that says
// which app is in the way. A queued job of another app is no reason at all.
func TestGoBackWithoutTheNames(t *testing.T) {
	m := newMoveRig(t)
	m.domain(t, "shop.example.com", m.old, "")
	res, err := m.reg.Invoke(context.Background(), adminActor(), "moves.move", []byte(m.planned("moves.plan", `{"service":"p/web","server":"web2","keep_name":true}`)), actions.Options{Confirm: "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	out := res.Out.(MoveOut)
	var newID int64
	if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves`).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE app_moves SET state = 'running'`)
	if err := m.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
		return m.runner.moveCommit(context.Background(), tx, DataDeploy{Job: out.Job, Service: newID, Snapshot: Snapshot{Move: out.Move}})
	}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE services SET active_deploy_id = (SELECT id FROM deploys WHERE service_id = ?1) WHERE id = ?1`, newID)
	mustExec(t, m.st, `UPDATE deploys SET status = 'succeeded' WHERE service_id = ?`, newID)
	mustExec(t, m.st, `UPDATE jobs SET state = 'succeeded' WHERE id = ?`, out.Job)
	// p is now the project of the app that runs on web2; one more app comes there.
	mustExec(t, m.st, `INSERT INTO services(project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		SELECT project_id, 'new', image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, 'x', 'x' FROM services WHERE id = ?`, newID)
	planned, err := m.invoke(adminActor(), "moves.back_plan", map[string]any{"service": "p/web"})
	if err != nil {
		t.Fatal(err)
	}
	p := planned.(GoBackPlanOut)
	if !p.Ready || len(p.Ticks) != 1 || p.Ticks[0] != (MoveTick{tickNamesStay, "p-2 keeps its name, because p/new was added"}) {
		t.Fatalf("%+v", p)
	}
	if len(p.Domains) != 1 || p.Domains[0].Name != "shop.example.com" || len(p.Covered) != 0 {
		t.Fatalf("the plan of the way back does not show the names: %+v", p)
	}
	back := func(accept string) (GoBackOut, error) {
		res, err := m.reg.Invoke(context.Background(), adminActor(), "moves.go_back", []byte(m.planned("moves.back_plan", `{"service":"p/web"`+accept+`}`)), actions.Options{Confirm: "p/web"})
		if err != nil {
			return GoBackOut{}, err
		}
		return res.Out.(GoBackOut), nil
	}
	if _, err := back(""); err == nil || !strings.Contains(err.Error(), "p/new was added") {
		t.Fatal(err)
	}
	q, err := back(`,"accept":["names_stay"]`)
	if err != nil {
		t.Fatal(err)
	}
	m.sched.OpenGate()
	if state := m.wait(q.Job); state != jobs.StateSucceeded {
		t.Fatal(state)
	}
	var state, old, reason string
	if err := m.st.R.QueryRow(`SELECT a.state, p.name, a.reason FROM app_moves a JOIN services s ON s.id = a.from_service_id JOIN projects p ON p.id = s.project_id`).
		Scan(&state, &old, &reason); err != nil || state != "returned" || old != "p-2" || reason != "p-2 kept its name, as was chosen" {
		t.Fatal(state, old, reason, err)
	}
	var holder int64
	if err := m.st.R.QueryRow(`SELECT service_id FROM domains WHERE name = 'shop.example.com'`).Scan(&holder); err != nil || holder != m.old {
		t.Fatal("the domain did not go back:", holder, m.old, err)
	}
}

// The plan that was read is the one that is acted on: the same ticks with another text behind
// them, or another project, are another plan.
func TestMoveAndGoBackRefuseAPlanThatChanged(t *testing.T) {
	m := newMoveRig(t)
	start := func(in string) error {
		_, err := m.reg.Invoke(context.Background(), adminActor(), "moves.move", []byte(in), actions.Options{Confirm: "p/web"})
		return err
	}
	read := m.planned("moves.plan", `{"service":"p/web","server":"web2"}`)
	// Somebody takes the project's name: the move would now be into another one.
	mustExec(t, m.st, `INSERT INTO projects(name, created_at) VALUES ('p-2', 'x')`)
	for _, in := range []string{read, `{"service":"p/web","server":"web2"}`} {
		var said *actions.UserError
		if err := start(in); !errors.As(err, &said) || said.Code != codePlanChanged || said.Msg != "The plan has changed: read it again" {
			t.Fatal(in, err)
		}
	}
	if err := start(m.planned("moves.plan", `{"service":"p/web","server":"web2"}`)); err != nil {
		t.Fatal(err)
	}

	// A volume that came since the plan was read: another amount is copied.
	v := newMoveRig(t)
	stale := v.planned("moves.plan", `{"service":"p/web","server":"web2"}`)
	mustExec(t, v.st, `INSERT INTO service_volumes(service_id, kind, name, target, created_at) VALUES (?, 'volume', 'logs', '/logs', 'x')`, v.old)
	v.ops.volSizes = append(v.ops.volSizes, dockerapi.VolumeSize{Name: volumeName(instance, v.old, "logs", ""), Size: 1, SizeKnown: true})
	v.deployed(t)
	var changed *actions.UserError
	if _, err := v.reg.Invoke(context.Background(), adminActor(), "moves.move", []byte(stale), actions.Options{Confirm: "p/web"}); !errors.As(err, &changed) || changed.Code != codePlanChanged {
		t.Fatal(err)
	}

	b := newMoveRig(t)
	newID := b.switched(t)
	mustExec(t, b.st, `INSERT INTO site_logins(service_id, username, password_hash, created_at, updated_at) VALUES (?, 'guest', 'h', 1, 1)`, newID)
	in := b.planned("moves.back_plan", `{"service":"p-2/web","accept":["changed","server_away"]}`)
	mustExec(t, b.st, `INSERT INTO site_logins(service_id, username, password_hash, created_at, updated_at) VALUES (?, 'second', 'h', 1, 1)`, newID)
	_, err := b.reg.Invoke(context.Background(), adminActor(), "moves.go_back", []byte(in), actions.Options{Confirm: "p-2/web"})
	var said *actions.UserError
	if !errors.As(err, &said) || said.Code != codePlanChanged {
		t.Fatal(err)
	}
}

// A moved app and what a failed move left say which move that was about.
func TestServiceSaysItsMove(t *testing.T) {
	m := newMoveRig(t)
	get := func(ref string) int64 {
		t.Helper()
		res, err := m.invoke(adminActor(), "services.get", map[string]any{"service": ref})
		if err != nil {
			t.Fatal(err)
		}
		return res.(ServiceOut).MoveID
	}
	if get("p/web") != 0 {
		t.Fatal("not moved")
	}
	m.switched(t)
	var id int64
	if err := m.st.R.QueryRow(`SELECT id FROM app_moves`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if get("p/web") != id || get("p-2/web") != 0 {
		t.Fatal(get("p/web"), get("p-2/web"))
	}
	for _, c := range []struct {
		set      string
		old, new int64
	}{{`state = 'failed'`, 0, id}, {`state = 'failed', reason_code = 'restored'`, id, id}} {
		mustExec(t, m.st, `UPDATE app_moves SET `+c.set)
		if get("p/web") != c.old || get("p-2/web") != c.new {
			t.Fatal(c.set, get("p/web"), get("p-2/web"))
		}
	}
}

// The old app takes a repair only while there is something to repair, and the way back says
// what it is instead of queueing a job that fails.
func TestSwitchedOldAppTakesARepair(t *testing.T) {
	m := newMoveRig(t)
	m.switched(t)
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st}}
	may := func(name string) bool {
		return d.moveGuard(context.Background(), name, map[string]any{"service": "p/web"}) == nil
	}
	back := func() string {
		_, err := judgeBack(context.Background(), m.st.R, m.old)
		if err == nil {
			return ""
		}
		return err.Error()
	}
	for _, c := range []struct {
		set, undo, why string
		repairs        []string
	}{
		{`INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, created_at, since) VALUES (1, 'data', 'abc', 'found', 'found', '/data', 'x', 'x')`,
			`DELETE FROM spare_volumes WHERE state = 'found'`, "keep its current data first (volumes.keep_current)", []string{"volumes.keep_current"}},
		{`UPDATE services SET env_lost = 1 WHERE id = 1`, `UPDATE services SET env_lost = 0`, "variables of p/web were lost", []string{"services.env_set"}},
		{`UPDATE services SET files_lost = 1 WHERE id = 1`, `UPDATE services SET files_lost = 0`, "config files of p/web were lost", []string{"services.files_set"}},
	} {
		for _, name := range c.repairs {
			if may(name) {
				t.Error(name, "with nothing to repair")
			}
		}
		mustExec(t, m.st, c.set)
		for _, name := range c.repairs {
			if !may(name) {
				t.Error(name, "refused")
			}
		}
		if got := back(); !strings.Contains(got, c.why) {
			t.Error(got)
		}
		mustExec(t, m.st, c.undo)
	}
	if got := back(); got != "" {
		t.Fatal(got)
	}
	// The version names variables that are gone: what was saved again is used.
	mustExec(t, m.st, `INSERT INTO service_env_versions(id, service_id, version, ciphertext, names_json, actor_kind, actor_id, created_at) VALUES (77, 1, 9, x'00', '[]', 'user', '1', 'x')`)
	mustExec(t, m.st, `UPDATE services SET env_version_id = 77 WHERE id = 1`)
	snap := Snapshot{EnvVersion: 3, EnvVersionID: 55, FileVersion: 2, FileVersionID: 56}
	if err := savedAgain(context.Background(), m.st.R, m.old, &snap); err != nil || snap.EnvVersion != 9 || snap.EnvVersionID != 77 || snap.FileVersionID != 0 || snap.FileVersion != 0 {
		t.Fatal(err, snap.EnvVersion, snap.EnvVersionID, snap.FileVersionID)
	}
}

// What a failed move left is deleted and nothing else; an environment is not made of the
// project that a swap gave up.
func TestKeptAppsTakeNothingNew(t *testing.T) {
	m := newMoveRig(t)
	if _, err := m.move(); err != nil {
		t.Fatal(err)
	}
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st}}
	guard := func(name string, in map[string]any) error { return d.moveGuard(context.Background(), name, in) }
	mustExec(t, m.st, `UPDATE app_moves SET state = 'failed'`)
	for _, name := range []string{"services.env_set", "cron.create", "webhooks.create", "volumes.switch", "a.new_action"} {
		if err := guard(name, map[string]any{"service": "p-2/web"}); err == nil || !strings.Contains(err.Error(), "left behind") {
			t.Error(name, err)
		}
	}
	for name, in := range map[string]map[string]any{"services.delete": {"service": "p-2/web"}, "projects.delete": {"project": "p-2"}, "services.create": {"project": "p-2"}} {
		if err := guard(name, in); err != nil {
			t.Error(name, err)
		}
	}
	mustExec(t, m.st, `UPDATE app_moves SET state = 'switched'`)
	if err := guard("environments.create", map[string]any{"project": "p", "name": "staging"}); err != nil {
		t.Error(err)
	}
	mustExec(t, m.st, `UPDATE app_moves SET swapped = 1`)
	if err := guard("environments.create", map[string]any{"project": "p", "name": "staging"}); err == nil || !strings.Contains(err.Error(), "swapped") {
		t.Error(err)
	}
}

// The new server is asked once more just before the switch is recorded: when it is gone, or
// the app is, the move fails and the old app is the one that runs.
func TestMoveAsksTheNewServerBeforeItRecords(t *testing.T) {
	for name, gone := range map[string]func() (agentops.ContainerState, error){
		"the server does not answer": func() (agentops.ContainerState, error) { return agentops.ContainerState{}, ErrServerDisconnected },
		"the app stopped":            func() (agentops.ContainerState, error) { return agentops.ContainerState{Owned: true}, nil },
	} {
		t.Run(name, func(t *testing.T) {
			m := newMoveRig(t)
			from := volumeName(instance, m.old, "data", "")
			m.runner.cfg.Ops = &moveOpsFake{fakeOps: m.ops, vols: map[string][]byte{from: volumeTar()}}
			m.runner.trace = func(event string) {
				if event == "commit:lock" {
					m.ops.inspectFn = func(context.Context, string) (agentops.ContainerState, error, bool) {
						st, err := gone()
						return st, err, true
					}
				}
			}
			res, err := m.move()
			if err != nil {
				t.Fatal(err)
			}
			job := res.(MoveOut).Job
			m.sched.OpenGate()
			if state := m.wait(job); state != jobs.StateFailed {
				t.Fatal(state)
			}
			if err := SettleMoves(context.Background(), m.st, m.sched, job, time.Now()); err != nil {
				t.Fatal(err)
			}
			var state string
			var live int64
			if err := m.st.R.QueryRow(`SELECT a.state, s.active_deploy_id FROM app_moves a JOIN services s ON s.id = a.from_service_id`).Scan(&state, &live); err != nil {
				t.Fatal(err)
			}
			if state != "failed" || live != m.live || mayRunMove(context.Background(), m.st.R, m.old, 0) != nil {
				t.Fatal(state, live)
			}
			var why string
			if err := m.st.R.QueryRow(`SELECT reason FROM app_moves`).Scan(&why); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(why, "the original app is kept") || strings.Contains(why, "nothing is being served") {
				t.Error(why)
			}
		})
	}
}

// The audit log names both apps by id, their names, the servers and the size, at the start and
// at each end, and the plan says what the new server will hold.
func TestMoveIsAudited(t *testing.T) {
	m := newMoveRig(t)
	log := &auditRows{}
	newID := func() int64 {
		m.switched(t)
		var id int64
		if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}()
	var job int64
	if err := m.st.R.QueryRow(`SELECT job_id FROM app_moves`).Scan(&job); err != nil {
		t.Fatal(err)
	}
	if err := RecordMove(context.Background(), m.st, log, job, true); err != nil {
		t.Fatal(err)
	}
	if err := RecordMove(context.Background(), m.st, log, job, false); err != nil {
		t.Fatal(err)
	}
	if len(log.got) != 4 || log.got[1].Action != "moves.started" || log.got[3].Action != "moves.switched" || log.got[3].Phase != audit.PhaseOutcome {
		t.Fatalf("%+v", log.got)
	}
	want := fmt.Sprintf("service:%d p/web@local (now p/web) to service:%d p-2/web@web2 (now p-2/web) bytes=0", m.old, newID)
	if !strings.Contains(log.got[3].Target, want) {
		t.Error(log.got[3].Target)
	}
	// A job that is no move's writes nothing, and nothing is written while it is to run again.
	mustExec(t, m.st, `UPDATE app_moves SET state = 'preparing'`)
	for _, j := range []int64{job, job + 100} {
		if err := RecordMove(context.Background(), m.st, log, j, false); err != nil || len(log.got) != 4 {
			t.Fatal(err, len(log.got))
		}
	}
}

type auditRows struct{ got []audit.Entry }

func (a *auditRows) Append(_ context.Context, e audit.Entry) (int64, error) {
	a.got = append(a.got, e)
	return int64(len(a.got)), nil
}

// An app closed for maintenance comes up closed, and a target that is an environment is not
// taken.
func TestMoveKeepsMaintenance(t *testing.T) {
	m := newMoveRig(t)
	mustExec(t, m.st, `UPDATE services SET maintenance = 1, maintenance_message = 'back soon' WHERE id = ?`, m.old)
	m.switched(t)
	var on bool
	var msg string
	if err := m.st.R.QueryRow(`SELECT s.maintenance, s.maintenance_message FROM services s JOIN app_moves a ON a.to_service_id = s.id`).Scan(&on, &msg); err != nil || !on || msg != "back soon" {
		t.Fatal(on, msg, err)
	}
}

// A command that runs is waited for, and none starts while it is.
func TestHoldNewLeavesWhatRuns(t *testing.T) {
	c := &Cron{held: map[int64]int{}}
	release := c.HoldNew(3)
	if !c.isHeld(3) || c.isHeld(4) {
		t.Fatal("not held")
	}
	release()
	if c.isHeld(3) {
		t.Fatal("still held")
	}
}

// A queued move, and a queued way back, that are cancelled end at once (not at the next
// start): the move fails, the way back leaves the app where it was.
func TestCancelledQueuedMoveEnds(t *testing.T) {
	m := newMoveRig(t)
	m.stop()
	m.onDone = func(j jobs.Job) {
		if err := SettleMoves(context.Background(), m.st, m.sched, j.ID, time.Now()); err != nil {
			t.Error(err)
		}
	}
	m.start(true)
	// The actions keep the scheduler they were wired with; it queues in the same store.
	state := func() (state string) {
		if err := m.st.R.QueryRow(`SELECT state FROM app_moves ORDER BY id DESC LIMIT 1`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.sched.Cancel(context.Background(), res.(MoveOut).Job, "asked"); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != "failed" || mayRunMove(context.Background(), m.st.R, m.old, 0) != nil {
		t.Fatal(got)
	}
	// The way back.
	mustExec(t, m.st, `DELETE FROM services WHERE id = (SELECT to_service_id FROM app_moves)`)
	mustExec(t, m.st, `DELETE FROM projects WHERE name = 'p-2'`)
	newID := m.switched(t)
	back, err := m.back(adminActor(), `{"service":"p-2/web","accept":["server_away"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.sched.Cancel(context.Background(), back.Job, "asked"); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != "switched" || mayRunMove(context.Background(), m.st.R, newID, 0) != nil {
		t.Fatal(got)
	}
}

// A saved setting that the live version does not run with stops a move, in the plan and when
// the job asks again.
func TestMoveWaitsForSavedSettingsToBeDeployed(t *testing.T) {
	m := newMoveRig(t)
	mustExec(t, m.st, `UPDATE services SET memory_mb = 128 WHERE id = ?`, m.old)
	if out := m.plan(t); out.Ready || len(out.Blocks) != 1 || !strings.Contains(out.Blocks[0], "not deployed") {
		t.Fatalf("%+v", out.Blocks)
	}
	m.deployed(t)
	m.runner.cfg.Ops = &moveOpsFake{fakeOps: m.ops, vols: map[string][]byte{volumeName(instance, m.old, "data", ""): volumeTar()}}
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE services SET memory_mb = 256 WHERE id = ?`, m.old)
	m.sched.OpenGate()
	if state := m.wait(res.(MoveOut).Job); state != jobs.StateFailed {
		t.Fatal(state)
	}
}

// A command that does not end is named as what it is, not as a server that cannot be reached.
func TestMoveNamesTheCommandItWaitedFor(t *testing.T) {
	m := newMoveRig(t)
	mustExec(t, m.st, `INSERT INTO task_runs(service_id, kind, state, started_at, command_json) VALUES (?, 'run', 'running', 1, '["true"]')`, m.old)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := m.runner.waitCommands(ctx, m.old)
	// The read itself may be what the context ended.
	if errors.Is(err, context.Canceled) {
		return
	}
	var u *actions.UserError
	if !errors.As(err, &commandRuns{}) || !errors.As(err, &u) || !strings.Contains(u.Msg, "a one-off command still runs") {
		t.Fatal(err)
	}
}

// An old app deleted before its siblings moved does not send them to a second project; a public
// port is not handed to an app on another server; a move whose end was not written is settled
// when a server is synced.
func TestMoveLeftovers(t *testing.T) {
	m := newMoveRig(t)
	newID := m.switched(t)
	mustExec(t, m.st, `UPDATE services SET public_port = 20000 WHERE id = ?`, newID)
	mustExec(t, m.st, `UPDATE app_moves SET from_server = 'web1', from_instance = 'x', from_cert_serial = '1', to_server = NULL, to_instance = NULL, to_cert_serial = NULL`)
	if _, err := judgeBack(context.Background(), m.st.R, newID); err == nil || !strings.Contains(err.Error(), "public port") {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE app_moves SET from_server = NULL, from_instance = NULL, from_cert_serial = NULL, to_server = 'web2', to_instance = 'bbbbbbbbbbbbbbbb', to_cert_serial = '02'`)
	mustExec(t, m.st, `INSERT INTO services(project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		SELECT project_id, 'api', image_ref, container_port, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at FROM services WHERE id = ?`, m.old)
	mustExec(t, m.st, `DELETE FROM services WHERE id = ?`, m.old)
	out, err := m.invoke(adminActor(), "moves.plan", MoveIn{Service: "p/api", Server: "web2"})
	if err != nil || out.(MovePlanOut).Project != "p-2" {
		t.Fatalf("%v %+v", err, out)
	}

	m = newMoveRig(t)
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if apps, err := SettleLostMoves(ctx, m.st, m.sched, nil, time.Now()); err != nil || len(apps) != 0 {
		t.Fatal("a queued move was settled", apps, err)
	}
	mustExec(t, m.st, `UPDATE jobs SET state = 'failed' WHERE id = ?`, res.(MoveOut).Job)
	log := &auditRows{}
	apps, err := SettleLostMoves(ctx, m.st, m.sched, log, time.Now())
	if len(log.got) != 2 || log.got[1].Action != "moves.failed" {
		t.Error("the end is not in the audit", log.got)
	}
	var state string
	if e := m.st.R.QueryRow(`SELECT state FROM app_moves`).Scan(&state); err != nil || e != nil || state != "failed" || len(apps) == 0 {
		t.Fatal(state, apps, err, e)
	}
}

// What a deploy sets by itself is not a change somebody saved: a volume switch, and a
// serverdock.toml laid over the settings.
func TestSavedSettingsAreComparedAsDeployed(t *testing.T) {
	a, b := baseSnap(), baseSnap()
	a.Switch = &DataSwitch{Volume: "data"}
	if !sameSettings(a, b) {
		t.Error("a switched volume reads as a change")
	}

	m := newMoveRig(t)
	ctx := context.Background()
	box := testBox(t, 1)
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st, Box: box}}
	var file int64
	if err := m.st.WriteTx(ctx, func(tx *sql.Tx) (err error) {
		file, err = storeConfig(ctx, tx, box, m.old, []byte("version = 1\n[app]\nmemory = \"512MB\"\n"), "x")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r, err := d.loadID(ctx, m.old)
	if err != nil {
		t.Fatal(err)
	}
	f, err := loadFrozen(ctx, m.st.R, m.old)
	if err != nil {
		t.Fatal(err)
	}
	live := d.snapshotOf(r, r.imageRef, f)
	live.MemoryMB, live.ConfigFileID = 512, file
	raw, err := live.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE services SET active_deploy_id = NULL WHERE id = ?`, m.old)
	mustExec(t, m.st, `DELETE FROM deploys WHERE id = ?`, m.live)
	mustExec(t, m.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, image_id, actor_kind, actor_id, created_at)
		VALUES (?, ?, 1, 'deploy', ?, 'succeeded', ?, 'user', '1', 'x')`, m.live, m.old, string(raw), "sha256:"+strings.Repeat("d", 64))
	mustExec(t, m.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, m.live, m.old)
	if changed, err := notDeployed(ctx, d, m.st.R, r); err != nil || changed {
		t.Fatal("the file's own values read as a change", err)
	}
	r.graceS++
	if changed, err := notDeployed(ctx, d, m.st.R, r); err != nil || !changed {
		t.Fatal("a saved change is not seen", err)
	}
}
