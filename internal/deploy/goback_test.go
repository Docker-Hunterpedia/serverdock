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
	if err := SettleMoves(context.Background(), m.st, m.sched, out.Job, time.Now()); err != nil {
		t.Fatal(err)
	}
	var state, reason string
	if err := m.st.R.QueryRow(`SELECT state, reason FROM app_moves`).Scan(&state, &reason); err != nil || state != "switched" || reason == "" {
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
