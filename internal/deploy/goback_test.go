package deploy

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// switched makes a move that has switched, as its deploy would have left it.
func (m *moveRig) switched(t *testing.T) (newID int64) {
	t.Helper()
	res, err := m.move()
	if err != nil {
		t.Fatal(err)
	}
	out := res.(MoveOut)
	if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves WHERE id = ?`, out.Move).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE app_moves SET state = 'running' WHERE id = ?`, out.Move)
	d := DataDeploy{Job: out.Job, Service: newID, Snapshot: Snapshot{Move: out.Move}}
	if err := m.st.WriteTx(context.Background(), func(tx *sql.Tx) error { return m.runner.moveCommit(context.Background(), tx, d) }); err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE services SET active_deploy_id = (SELECT id FROM deploys WHERE service_id = ?1) WHERE id = ?1`, newID)
	mustExec(t, m.st, `UPDATE deploys SET status = 'succeeded' WHERE service_id = ?`, newID)
	mustExec(t, m.st, `UPDATE jobs SET state = 'succeeded' WHERE id = ?`, out.Job)
	return newID
}

func (m *moveRig) back(who actions.Actor, in string) (GoBackOut, error) {
	in = m.planned("moves.back_plan", in)
	res, err := m.reg.Invoke(context.Background(), who, "moves.go_back", []byte(in), actions.Options{Confirm: "p-2/web"})
	if err != nil {
		return GoBackOut{}, err
	}
	return res.Out.(GoBackOut), nil
}

// Go back is the old version deployed again on its own volume, which must be there, and a
// commit that mirrors the switch. The new server, which cannot be asked here, needs a tick.
func TestGoBack(t *testing.T) {
	m := newMoveRig(t)
	newID := m.switched(t)
	const in = `{"service":"p-2/web","accept":["server_away"]}`
	for name, who := range map[string]actions.Actor{
		"a token":            actions.TokenActor("3", actions.RoleAdmin, actions.ScopeAdmin),
		"a member's session": actions.UserActor("2", actions.RoleMember, actions.ScopeAdmin, time.Now().Add(time.Hour)),
	} {
		if _, err := m.back(who, in); err == nil {
			t.Error(name, "went back")
		}
	}
	// web2 cannot be asked: the rig has no such server, so say the gate refuses it.
	mustExec(t, m.st, `UPDATE servers SET cert_serial = '09'`)
	if _, err := m.back(adminActor(), `{"service":"p-2/web"}`); err == nil || !strings.Contains(err.Error(), "may still run") {
		t.Fatal(err)
	}
	out, err := m.back(adminActor(), in)
	if err != nil || out.Service != "p/web" || !strings.Contains(out.Notice, "stays there") {
		t.Fatalf("%+v %v", out, err)
	}
	if mayRunMove(context.Background(), m.st.R, newID, 0) == nil || mayRunMove(context.Background(), m.st.R, m.old, 0) == nil {
		t.Fatal("something may start by itself on the way back")
	}
	// A queued way back stays through a start.
	if err := SettleMoves(context.Background(), m.st, m.sched, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	m.sched.OpenGate()
	if state := m.wait(out.Job); state != jobs.StateSucceeded {
		t.Fatalf("%s: %+v", state, m.row(int64(0)))
	}
	var state string
	var live, gone sql.NullInt64
	var on, off int
	if err := m.st.R.QueryRow(`SELECT state, (SELECT active_deploy_id FROM services WHERE id = ?1), (SELECT active_deploy_id FROM services WHERE id = ?2),
		(SELECT enabled FROM cron_jobs WHERE service_id = ?1), (SELECT enabled FROM cron_jobs WHERE service_id = ?2) FROM app_moves`, m.old, newID).Scan(&state, &live, &gone, &on, &off); err != nil {
		t.Fatal(err)
	}
	if state != "returned" || !live.Valid || gone.Valid || on != 1 || off != 0 {
		t.Fatal(state, live, gone, on, off)
	}
	calls := m.ops.names()
	vol := volumeName(instance, m.old, "data", "")
	if indexOf(calls, "volume_must_exist:"+vol) < 0 || indexOf(calls, "volume_ensure:"+vol) >= 0 || indexOf(calls, "volume_create_new:"+vol) >= 0 {
		t.Fatal(calls)
	}
}

// A way back whose deploy does not end well changes nothing: the new app is the live one again.
func TestGoBackThatFails(t *testing.T) {
	m := newMoveRig(t)
	newID := m.switched(t)
	mustExec(t, m.st, `UPDATE servers SET cert_serial = '09'`)
	out, err := m.back(adminActor(), `{"service":"p-2/web","accept":["server_away"]}`)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE jobs SET state = 'failed' WHERE id = ?`, out.Job)
	mustExec(t, m.st, `UPDATE deploys SET status = 'failed', reason_code = 'interrupted', reason = 'interrupted by restart' WHERE job_id = ?`, out.Job)
	if err := SettleMoves(context.Background(), m.st, m.sched, out.Job, time.Now()); err != nil {
		t.Fatal(err)
	}
	var state, reason string
	if err := m.st.R.QueryRow(`SELECT state, reason FROM app_moves`).Scan(&state, &reason); err != nil || state != "switched" || reason != "Going back did not happen: it was interrupted" {
		t.Fatal(state, reason, err)
	}
	if mayRunMove(context.Background(), m.st.R, newID, 0) != nil || mayRunMove(context.Background(), m.st.R, m.old, 0) == nil {
		t.Fatal("the new app is the live one")
	}
	// And it can be tried again.
	if _, err := m.back(adminActor(), `{"service":"p-2/web","accept":["server_away"]}`); err != nil {
		t.Fatal(err)
	}
}

// A volume that was removed by hand on the old server stops the way back: nothing new and
// empty takes its place, and the app stays where it is.
func TestGoBackWithTheOldVolumeGone(t *testing.T) {
	m := newMoveRig(t)
	newID := m.switched(t)
	mustExec(t, m.st, `UPDATE servers SET cert_serial = '09'`)
	vol := volumeName(instance, m.old, "data", "")
	m.ops.gone = map[string]bool{vol: true}
	out, err := m.back(adminActor(), `{"service":"p-2/web","accept":["server_away"]}`)
	if err != nil {
		t.Fatal(err)
	}
	m.sched.OpenGate()
	if state := m.wait(out.Job); state != jobs.StateFailed {
		t.Fatal(state)
	}
	if err := SettleMoves(context.Background(), m.st, m.sched, out.Job, time.Now()); err != nil {
		t.Fatal(err)
	}
	var state string
	var live, old sql.NullInt64
	if err := m.st.R.QueryRow(`SELECT state, (SELECT active_deploy_id FROM services WHERE id = ?), (SELECT active_deploy_id FROM services WHERE id = ?) FROM app_moves`, newID, m.old).Scan(&state, &live, &old); err != nil {
		t.Fatal(err)
	}
	if calls := m.ops.names(); state != "switched" || !live.Valid || old.Valid || indexOf(calls, "volume_ensure:"+vol) >= 0 || indexOf(calls, "volume_create_new:"+vol) >= 0 {
		t.Fatal(state, live, old, calls)
	}
}

// The tick is honoured for a server that answers, and the job still stops the app there if it
// can. Without the tick an app that cannot be stopped ends the way back, and the list then says
// that the server can be left alone.
func TestGoBackAsksTheNewServerAgain(t *testing.T) {
	for _, c := range []struct {
		name, accept string
		refuses      bool
		job          string
	}{
		{"ticked, it stops", `,"accept":["server_away"]`, false, jobs.StateSucceeded},
		{"ticked, it does not", `,"accept":["server_away"]`, true, jobs.StateSucceeded},
		{"not ticked, it does not", ``, true, jobs.StateFailed},
		{"ticked, a command runs in it", `,"accept":["server_away"]`, false, jobs.StateSucceeded},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMoveRig(t)
			newID := m.switched(t)
			var dep string
			if err := m.st.R.QueryRow(`SELECT active_deploy_id FROM services WHERE id = ?`, newID).Scan(&dep); err != nil {
				t.Fatal(err)
			}
			id := strings.Repeat("b", 64)
			m.ops.mu.Lock()
			m.ops.cs[id] = &fcont{id: id, name: "sd-moved", ip: "10.0.0.9", image: testImageID, running: true, labels: map[string]string{
				agentops.LabelProject: "2", agentops.LabelService: strconv.FormatInt(newID, 10), agentops.LabelDeploy: dep, agentops.LabelAttempt: "1"}}
			m.ops.mu.Unlock()
			if c.refuses {
				m.ops.stopErrFn = func(got string) error {
					if got == id {
						return errors.New("no")
					}
					return nil
				}
			}
			if strings.Contains(c.name, "command") { // ended, not waited for
				mustExec(t, m.st, `INSERT INTO task_runs(service_id, kind, state, started_at, command_json) VALUES (?, 'run', 'running', 1, '["true"]')`, newID)
			}
			out, err := m.back(adminActor(), `{"service":"p-2/web"`+c.accept+`}`)
			if err != nil {
				t.Fatal(err)
			}
			m.sched.OpenGate()
			if state := m.wait(out.Job); state != c.job {
				t.Fatal(state)
			}
			if indexOf(m.ops.names(), "stop:"+id[:8]) < 0 {
				t.Fatal(m.ops.names())
			}
			if c.job == jobs.StateSucceeded {
				return
			}
			if err := SettleMoves(context.Background(), m.st, m.sched, out.Job, time.Now()); err != nil {
				t.Fatal(err)
			}
			res, err := m.invoke(adminActor(), "moves.list", struct{}{})
			if err != nil {
				t.Fatal(err)
			}
			list := res.(AppMovesOut).Moves[0]
			if list.State != "switched" || list.ReasonCode != CodeServerAway || !strings.Contains(list.Reason, "accept server_away") {
				t.Fatalf("%+v", list)
			}
		})
	}
}

// What was changed on the new app is named before the way back, never a value, and needs a
// tick; the list and the plan call both apps by the names they have now.
func TestGoBackPlanNamesWhatDiffers(t *testing.T) {
	m := newMoveRig(t)
	RegisterEnvActions(m.reg, EnvDeps{DB: m.st, Box: testBox(t, 1)})
	m.runner.cfg.Box = testBox(t, 1)
	newID := m.switched(t)
	// The old app's volume was restored once: it has a part, the new app's has none.
	mustExec(t, m.st, `UPDATE service_volumes SET part = 'abcdefgh' WHERE service_id = ?`, m.old)
	plan := func() GoBackPlanOut {
		t.Helper()
		res, err := m.invoke(adminActor(), "moves.back_plan", map[string]any{"service": "p-2/web"})
		if err != nil {
			t.Fatal(err)
		}
		return res.(GoBackPlanOut)
	}
	// What pushes proved and showed (plan 0066) differs after a move, and nobody changed it.
	for id, proof := range map[int64]any{m.old: "x", newID: nil} {
		mustExec(t, m.st, `INSERT INTO git_sources(service_id, kind, repo_url, branch, auto_deploy, created_at, updated_at, push_proven_at, seen_sha)
			VALUES (?, 'git', 'https://git.example.com/acme/app', 'main', 1, 'x', 'x', ?, ?)`, id, proof, proof)
	}
	if out := plan(); !out.Ready || len(out.Ticks) != 0 || len(out.Notes) != 1 || out.Service != "p/web" || out.Moved != "p-2/web" {
		t.Fatalf("right after the move: %+v", out)
	}
	for _, c := range []struct {
		name string
		in   map[string]any
	}{
		{"services.env_set", map[string]any{"service": "p-2/web", "base_version": 0, "vars": []map[string]any{{"name": "API_KEY", "value": "hunter2hunter2", "secret": true}}}},
		{"services.files_set", map[string]any{"service": "p-2/web", "base_version": 0, "files": []map[string]any{{"path": "/etc/app.conf", "content": "s3cret-content"}}}},
	} {
		if _, err := m.invoke(adminActor(), c.name, c.in); err != nil {
			t.Fatal(c.name, err)
		}
	}
	mustExec(t, m.st, `INSERT INTO site_logins(service_id, username, password_hash, created_at, updated_at) VALUES (?, 'guest', 'hash-of-it', 1, 1)`, newID)
	mustExec(t, m.st, `UPDATE services SET image_ref = 'nginx:2' WHERE id = ?`, newID)
	mustExec(t, m.st, `UPDATE services SET memory_mb = 256, command_json = '["x"]' WHERE id = ?`, newID)
	mustExec(t, m.st, `UPDATE cron_jobs SET schedule = '0 2 * * *' WHERE service_id = ?`, newID)
	mustExec(t, m.st, `INSERT INTO service_volumes(service_id, kind, name, target, created_at) VALUES (?, 'volume', 'more', '/more', 'x')`, newID)
	mustExec(t, m.st, `INSERT INTO path_redirects(service_id, path, target, permanent, created_at) VALUES (?, '/old', '/new', 0, 1)`, newID)
	out := plan()
	if len(out.Ticks) != 1 || out.Ticks[0].Key != tickChanged {
		t.Fatalf("%+v", out)
	}
	for _, want := range []string{"variables added: API_KEY", "config files added: /etc/app.conf", "logins added: guest", "the image",
		"the settings: memory limit, command", "scheduled jobs changed: nightly", "volumes added: more", "redirects added: /old"} {
		if !strings.Contains(out.Ticks[0].Text, want) {
			t.Error(want, "is not named:", out.Ticks[0].Text)
		}
	}
	for _, never := range []string{"hunter2", "s3cret", "hash-of-it"} {
		if strings.Contains(out.Ticks[0].Text, never) {
			t.Error("a value is shown:", out.Ticks[0].Text)
		}
	}
	mustExec(t, m.st, `UPDATE servers SET cert_serial = '09'`)
	if out := plan(); len(out.Ticks) != 2 || out.Ticks[0].Key != tickServerAway || len(out.Notes) != 2 || !strings.Contains(out.Notes[1], "change the secrets") {
		t.Fatalf("%+v", out)
	}
	if _, err := m.back(adminActor(), `{"service":"p-2/web","accept":["server_away"]}`); err == nil || !strings.Contains(err.Error(), `tick "changed" first`) {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE projects SET name = 'renamed' WHERE name = 'p'`)
	res, err := m.invoke(adminActor(), "moves.list", struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	if l := res.(AppMovesOut).Moves[0]; l.From != "renamed/web" || l.To != "p-2/web" || l.FromID != m.old || l.ToID != newID || l.Live != "to" || l.FromWas != "p/web" {
		t.Fatalf("%+v", l)
	}
	if out := plan(); out.Service != "renamed/web" {
		t.Fatal(out.Service)
	}
	if _, err := m.back(adminActor(), `{"service":"p-2/web","accept":["server_away","changed"]}`); err != nil {
		t.Fatal(err)
	}
}

// A push that was refused while the app was moved is noted on the app that takes over, on
// the way there and on the way back: that one runs without it.
func TestTheNoteOfARefusedPushGoesToTheAppThatTakesOver(t *testing.T) {
	m := newMoveRig(t)
	note := func(id int64) string {
		t.Helper()
		return text(t, m.st, `SELECT ifnull(refused_push_at, '-') || '/' || ifnull(refused_push_commit, '-') || '/' || ifnull(refused_push_reason, '-') FROM services WHERE id = ?`, id)
	}
	set := func(id int64, commit string) {
		mustExec(t, m.st, `UPDATE services SET refused_push_at = 'x', refused_push_commit = ?, refused_push_reason = 'moved' WHERE id = ?`, commit, id)
	}
	set(m.old, "aaaaaaa")
	newID := m.switched(t)
	if was, is := note(m.old), note(newID); was != "-/-/-" || is != "x/aaaaaaa/moved" {
		t.Fatalf("after the switch: the old app %s, the new one %s", was, is)
	}
	set(newID, "bbbbbbb")
	mustExec(t, m.st, `UPDATE servers SET cert_serial = '09'`)
	out, err := m.back(adminActor(), `{"service":"p-2/web","accept":["server_away"]}`)
	if err != nil {
		t.Fatal(err)
	}
	m.sched.OpenGate()
	if state := m.wait(out.Job); state != jobs.StateSucceeded {
		t.Fatalf("%s: %+v", state, m.row(int64(0)))
	}
	if is, was := note(m.old), note(newID); is != "x/bbbbbbb/moved" || was != "-/-/-" {
		t.Fatalf("after going back: the old app %s, the new one %s", is, was)
	}
}

// A way back that fails at the switch says where the app stays.
func TestGoBackThatFailsAtTheSwitchSaysWhereTheAppIs(t *testing.T) {
	m := newMoveRig(t)
	m.switched(t)
	mustExec(t, m.st, `UPDATE servers SET cert_serial = '09'`)
	out, err := m.back(adminActor(), `{"service":"p-2/web","accept":["server_away"]}`)
	if err != nil {
		t.Fatal(err)
	}
	m.runner.trace = func(event string) {
		if event == "commit:lock" {
			mustExec(t, m.st, `CREATE TRIGGER no_commit BEFORE UPDATE OF committed_at ON deploys BEGIN SELECT RAISE(ABORT, 'no'); END`)
		}
	}
	m.sched.OpenGate()
	if state := m.wait(out.Job); state != jobs.StateFailed {
		t.Fatal(state)
	}
	var why string
	if err := m.st.R.QueryRow(`SELECT error FROM jobs WHERE id = ?`, out.Job).Scan(&why); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(why, "stays on the server it was moved to") {
		t.Error(why)
	}
}
