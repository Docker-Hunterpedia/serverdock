package deploy

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

func (m *moveRig) names(t *testing.T) (old, moved string) {
	t.Helper()
	if err := m.st.R.QueryRow(`SELECT (SELECT p.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = m.from_service_id),
		(SELECT p.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = m.to_service_id) FROM app_moves m`).Scan(&old, &moved); err != nil {
		t.Fatal(err)
	}
	return old, moved
}

// The last app of a project takes the project's name along in the commit, and gives it back
// on the way back. Until then nothing new is queued for either project.
func TestMoveKeepsTheName(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	m.service("other") // p has a second app: it is not the last one
	p, err := m.invoke(adminActor(), "moves.plan", MoveIn{Service: "p/web", Server: "web2", KeepName: true})
	if err != nil {
		t.Fatal(err)
	}
	if out := p.(MovePlanOut); out.CanKeepName || out.Ready || !strings.Contains(strings.Join(out.Blocks, " "), "last app") {
		t.Fatalf("%+v", out)
	}
	mustExec(t, m.st, `DELETE FROM services WHERE name = 'other'`)

	res, err := m.reg.Invoke(ctx, adminActor(), "moves.move", []byte(m.planned("moves.plan", `{"service":"p/web","server":"web2","keep_name":true}`)), confirmed("p/web"))
	if err != nil {
		t.Fatal(err)
	}
	out := res.Out.(MoveOut)
	var newID int64
	if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves`).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	if err := swapRefusal(ctx, m.st.R, m.old); err != nil {
		t.Fatal("while preparing nothing waits:", err)
	}
	mustExec(t, m.st, `UPDATE app_moves SET state = 'running'`)
	for _, id := range []int64{m.old, newID} {
		if err := swapRefusal(ctx, m.st.R, id); err == nil {
			t.Fatal("work can be queued under a name that changes", id)
		}
	}
	// An action that only names a project is refused too (previews cannot be turned on).
	guard := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st}}
	for _, in := range []any{map[string]string{"project": "p"}, map[string]string{"project": "p-2"}, map[string]string{"service": "p/web"}} {
		if err := guard.swapGuard(ctx, in); err == nil {
			t.Error("allowed", in)
		}
	}
	d := DataDeploy{Job: out.Job, Service: newID, Snapshot: Snapshot{Move: out.Move}}
	commit := func() {
		t.Helper()
		if err := m.st.WriteTx(ctx, func(tx *sql.Tx) error { return m.runner.moveCommit(ctx, tx, d) }); err != nil {
			t.Fatal(err)
		}
	}
	commit()
	if old, moved := m.names(t); old != "p-2" || moved != "p" {
		t.Fatal(old, moved)
	}
	var swapped bool
	if err := m.st.R.QueryRow(`SELECT swapped FROM app_moves`).Scan(&swapped); err != nil || !swapped {
		t.Fatal(swapped, err)
	}
	// And back: the names change back with the traffic.
	mustExec(t, m.st, `UPDATE jobs SET state = 'succeeded'`)
	mustExec(t, m.st, `UPDATE servers SET cert_serial = '09'`)
	back, err := m.reg.Invoke(ctx, adminActor(), "moves.go_back", []byte(m.planned("moves.back_plan", `{"service":"p/web","accept":["server_away"]}`)), confirmed("p/web"))
	if err != nil {
		t.Fatal(err)
	}
	d = DataDeploy{Job: back.Out.(GoBackOut).Job, Service: m.old, Snapshot: Snapshot{Move: out.Move}}
	commit()
	if old, moved := m.names(t); old != "p" || moved != "p-2" {
		t.Fatal(old, moved)
	}
}

// A job that is there at the commit after all: the switch happens, the swap does not, and the
// row says so.
func TestMoveWithoutTheSwapWhenAJobIsThere(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	res, err := m.reg.Invoke(ctx, adminActor(), "moves.move", []byte(m.planned("moves.plan", `{"service":"p/web","server":"web2","keep_name":true}`)), confirmed("p/web"))
	if err != nil {
		t.Fatal(err)
	}
	out := res.Out.(MoveOut)
	mustExec(t, m.st, `UPDATE app_moves SET state = 'running'`)
	mustExec(t, m.st, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
		VALUES ('deploy', 'service:1', 'queued', 'user', '1', 'x', 'x', '{}', 'x', 60, 'x')`)
	var newID int64
	if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves`).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	d := DataDeploy{Job: out.Job, Service: newID, Snapshot: Snapshot{Move: out.Move}}
	if err := m.st.WriteTx(ctx, func(tx *sql.Tx) error { return m.runner.moveCommit(ctx, tx, d) }); err != nil {
		t.Fatal(err)
	}
	var state, reason string
	if err := m.st.R.QueryRow(`SELECT state, reason FROM app_moves`).Scan(&state, &reason); err != nil || state != "switched" || !strings.Contains(reason, "not swapped") {
		t.Fatal(state, reason, err)
	}
	if old, moved := m.names(t); old != "p" || moved != "p-2" {
		t.Fatal(old, moved)
	}
}

func confirmed(target string) actions.Options { return actions.Options{Confirm: target} }
