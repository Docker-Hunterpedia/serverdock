package deploy

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"
)

func (m *moveRig) shared(t *testing.T, project, value string) {
	t.Helper()
	var id int64
	if err := m.st.R.QueryRow(`SELECT id FROM projects WHERE name = ?`, project).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := m.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := insertShared(context.Background(), tx, testBox(t, 1), id, "project", []envDocVar{{Name: "PW", Value: value}}, adminActor(), "x")
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (m *moveRig) sharedNow(t *testing.T, project string) string {
	t.Helper()
	var id int64
	if err := m.st.R.QueryRow(`SELECT id FROM projects WHERE name = ?`, project).Scan(&id); err != nil {
		t.Fatal(err)
	}
	set, err := currentShared(context.Background(), m.st.R, testBox(t, 1), id, "project")
	if err != nil || len(set.Doc.Vars) != 1 {
		t.Fatal(set.Doc.Vars, err)
	}
	return set.Doc.Vars[0].Value
}

// Plan 0051 D10: a move that keeps the name takes the shared variables with it, and the way
// back notices that the app left behind would fill its references in differently.
func TestMoveTakesSharedVariables(t *testing.T) {
	m := newMoveRig(t)
	ctx := context.Background()
	m.runner.cfg.Box = testBox(t, 1)
	m.shared(t, "p", "first-password-1")
	if err := m.st.WriteTx(ctx, func(tx *sql.Tx) error {
		id, err := insertEnvVersion(ctx, tx, testBox(t, 1), m.old, 1, []envDocVar{sharedRef}, adminActor(), "x")
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE services SET env_version_id = ? WHERE id = ?`, id, m.old)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	m.deployed(t)
	mustExec(t, m.st, `INSERT INTO service_positions(service_id, x, y) VALUES (?, 120, -40)`, m.old)
	res, err := m.reg.Invoke(ctx, adminActor(), "moves.move", []byte(m.planned("moves.plan", `{"service":"p/web","server":"web2","keep_name":true}`)), confirmed("p/web"))
	if err != nil {
		t.Fatal(err)
	}
	out := res.Out.(MoveOut)
	var x, y int
	if err := m.st.R.QueryRow(`SELECT c.x, c.y FROM service_positions c JOIN app_moves m ON m.to_service_id = c.service_id WHERE m.id = ?`, out.Move).Scan(&x, &y); err != nil || x != 120 || y != -40 {
		t.Fatal("the card does not stand where it stood", x, y, err)
	}
	// The new project has the variables before its first deploy.
	if got := m.sharedNow(t, "p-2"); got != "first-password-1" {
		t.Fatal(got)
	}
	var newID int64
	if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves`).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	mustExec(t, m.st, `UPDATE app_moves SET state = 'running'`)
	d := DataDeploy{Job: out.Job, Service: newID, Snapshot: Snapshot{Move: out.Move}}
	if err := m.st.WriteTx(ctx, func(tx *sql.Tx) error { return m.runner.moveCommit(ctx, tx, d) }); err != nil {
		t.Fatal(err)
	}
	// After the swap the name p holds them, also a change made after the copy was made.
	if got := m.sharedNow(t, "p"); got != "first-password-1" {
		t.Fatal(got)
	}
	sd := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st, Box: testBox(t, 1)}}
	var move int64
	if err := m.st.R.QueryRow(`SELECT id FROM app_moves`).Scan(&move); err != nil {
		t.Fatal(err)
	}
	changes, err := sd.backChanges(ctx, m.st.R, backMove{id: move, from: m.old, to: newID})
	if err != nil || slices.Contains(changes, "shared variables") {
		t.Fatal(changes, err)
	}
	m.shared(t, "p", "second-password-2")
	changes, err = sd.backChanges(ctx, m.st.R, backMove{id: move, from: m.old, to: newID})
	if err != nil || !slices.Contains(changes, "shared variables") {
		t.Fatal(changes, err)
	}
}

// Systems review 6: what a move that keeps the name would replace is named, and both sides'
// sets are part of what the plan's value stands for.
func TestSharedReplacedIsNamed(t *testing.T) {
	m := newMoveRig(t)
	mustExec(t, m.st, `INSERT INTO projects(name, created_at) VALUES ('other', 'x')`)
	m.shared(t, "p", "first-password-1")
	m.shared(t, "other", "other-password-2")
	var from, to int64
	m.st.R.QueryRow(`SELECT id FROM projects WHERE name = 'p'`).Scan(&from)
	m.st.R.QueryRow(`SELECT id FROM projects WHERE name = 'other'`).Scan(&to)
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: m.st, Box: testBox(t, 1)}}
	names, ids, err := d.sharedReplaced(context.Background(), m.st.R, from, to)
	if err != nil || strings.Join(names, ",") != "project.PW" || ids.project == 0 {
		t.Fatal(names, ids, err)
	}
	m.shared(t, "other", "first-password-1")
	if names, _, err = d.sharedReplaced(context.Background(), m.st.R, from, to); err != nil || len(names) != 0 {
		t.Fatal(names, err)
	}
	var s moveSubject
	before := movePlanHash(MovePlanOut{}, s, true)
	s.destShared = ids
	if movePlanHash(MovePlanOut{}, s, true) == before {
		t.Fatal("the destination's sets are not in the plan value")
	}
}
