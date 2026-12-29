package deploy

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func setShared(t *testing.T, e *envRig, admin actions.Actor, project, scope string, base int64, name, value string) int64 {
	t.Helper()
	out, err := callAs[VariablesSetOut](e.svcRig, admin, "projects.variables_set", m{"project": project, "scope": scope, "base_version": base, "set": []m{{"name": name, "value": value}}})
	if err != nil {
		t.Fatal(err)
	}
	return out.Version
}

func sharedValue(t *testing.T, e *envRig, project int64, scope, name string) string {
	t.Helper()
	cur, err := currentShared(context.Background(), e.st.R, e.box, project, scope)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range cur.Doc.Vars {
		if v.Name == name {
			return v.Value
		}
	}
	return ""
}

// The row that takes a project's name gets its variables, and the set in use stays current.
func TestSharedFollowsName(t *testing.T) {
	e := newEnvRig(t)
	admin := seedSession(t, e.svcRig, "carrysession")
	mustExec(t, e.st, `INSERT INTO projects(id, name, title, created_at) VALUES (90, 'from', 'Title', 'x'), (91, 'to', '', 'x')`)
	mustExec(t, e.st, `UPDATE projects SET title = 'Title' WHERE id = 90`)
	setShared(t, e, admin, "from", "project", 0, "PW", "in-use-password")
	setShared(t, e, admin, "to", "project", 0, "PW", "newer-password")
	move := func(from, to int64) {
		t.Helper()
		if err := e.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
			return moveShared(context.Background(), tx, e.box, from, to, "x")
		}); err != nil {
			t.Fatal(err)
		}
	}
	move(90, 91)
	var title string
	if err := e.st.R.QueryRow(`SELECT title FROM projects WHERE id = 91`).Scan(&title); err != nil || title != "Title" {
		t.Fatalf("title %q %v", title, err)
	}
	if got := sharedValue(t, e, 91, policy.ScopeProject, "PW"); got != "in-use-password" {
		t.Fatalf("after the swap: %q", got)
	}
	move(91, 90)
	if got := sharedValue(t, e, 90, policy.ScopeProject, "PW"); got != "in-use-password" {
		t.Fatalf("after going back: %q", got)
	}
}

// A production project that lost its last app keeps its row only while its variables matter.
func TestSharedKeepsProjectRow(t *testing.T) {
	e := newEnvRig(t)
	admin := seedSession(t, e.svcRig, "carrysession")
	mustExec(t, e.st, `INSERT INTO projects(id, name, created_at) VALUES (90, 'empty', 'x')`)
	setShared(t, e, admin, "empty", "project", 0, "PW", "some-password-1")
	drop := func() bool {
		t.Helper()
		var gone int64
		if err := e.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
			res, err := tx.Exec(dropEmptyProject, 90)
			if err == nil {
				gone, err = res.RowsAffected()
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return gone == 1
	}
	mustExec(t, e.st, `INSERT INTO projects(id, name, environment, environment_of, created_at) VALUES (91, 'empty-staging', 'staging', 'empty', 'x')`)
	if drop() {
		t.Fatal("the row with an environment was deleted")
	}
	// The environment's row goes by dropEmpty, and takes the production row kept for it along.
	if err := e.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := dropEmpty(context.Background(), tx, 91)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := e.st.R.QueryRow(`SELECT count(*) FROM projects WHERE id IN (90, 91)`).Scan(&left); err != nil || left != 0 {
		t.Fatal(left, err)
	}
	// A deploy that names a version keeps the row: a rollback may need it.
	mustExec(t, e.st, `INSERT INTO projects(id, name, created_at) VALUES (90, 'empty', 'x')`)
	setShared(t, e, admin, "empty", "project", 0, "PW", "some-password-1")
	var version int64
	if err := e.st.R.QueryRow(`SELECT max(id) FROM shared_env_versions WHERE project_id = 90`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	snap := baseSnap()
	snap.V, snap.SharedProjectID = SnapshotVersion, version
	raw, err := snap.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	addDeployWithSnap(t, e.st, e.svc, 1, "succeeded", "10.250.9.9", string(raw))
	if drop() {
		t.Fatal("the row whose version a deploy names was deleted")
	}
	mustExec(t, e.st, `DELETE FROM deploys`)
	if !drop() {
		t.Fatal("a row nothing needs stayed")
	}
}

// A copy of a project takes both sets; with names only none, and a note says so.
func TestSharedCopy(t *testing.T) {
	e := newEnvRig(t)
	admin := seedSession(t, e.svcRig, "carrysession")
	mustExec(t, e.st, `INSERT INTO projects(id, name, created_at) VALUES (90, 'src', 'x'), (91, 'full', 'x'), (92, 'names', 'x')`)
	setShared(t, e, admin, "src", "project", 0, "PW", "copied-password")
	setShared(t, e, admin, "src", "environment", 0, "URL", "https://example.com/x")
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: e.st, Box: e.box, Now: time.Now}}
	var notes []string
	for to, secrets := range map[int64]string{91: CloneCopySecrets, 92: CloneSecretNames} {
		if err := e.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
			return d.copyShared(context.Background(), tx, adminTok, 90, to, sharedScopes, secrets, nil, func(f string, a ...any) { notes = append(notes, f) })
		}); err != nil {
			t.Fatal(err)
		}
	}
	if sharedValue(t, e, 91, policy.ScopeProject, "PW") != "copied-password" || sharedValue(t, e, 91, policy.ScopeEnvironment, "URL") == "" {
		t.Error("the copy lacks a set")
	}
	if sharedValue(t, e, 92, policy.ScopeProject, "PW") != "" || len(notes) != 2 || !strings.Contains(notes[0], "not copied") {
		t.Errorf("names only: %v", notes)
	}
}

// An environment copy whose apps would reach a source database through a project variable
// is refused until the name is accepted; a move names what the destination fills in
// differently.
func TestSharedRefusalsOfCopyAndMove(t *testing.T) {
	e := newEnvRig(t)
	admin := seedSession(t, e.svcRig, "carrysession")
	mustExec(t, e.st, `INSERT INTO projects(id, name, created_at) VALUES (90, 'src', 'x'), (91, 'dst', 'x')`)
	setShared(t, e, admin, "src", "project", 0, "PW", "source-db-password")
	setShared(t, e, admin, "dst", "project", 0, "PW", "other-db-password")
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: e.st, Box: e.box, Now: time.Now}}
	ctx := context.Background()
	sources := []cloneSource{{name: "web", vars: []envDocVar{{Name: "URL", Value: "${{project.PW}}", Ref: true}}}}
	swaps := []swap{{old: "source-db-password", new: "new-db-password", of: []string{"db"}}}
	if err := e.st.WriteTx(ctx, func(tx *sql.Tx) error {
		err := d.sharedPasswords(ctx, tx, 90, sources, swaps, nil)
		if err == nil || !strings.Contains(err.Error(), "PW") || strings.Contains(err.Error(), "db-password") {
			t.Errorf("not accepted: %v", err)
		}
		return d.sharedPasswords(ctx, tx, 90, sources, swaps, []string{"PW"})
	}); err != nil {
		t.Fatal(err)
	}

	// The app of p/web refers to PW; p's and dst's differ.
	setShared(t, e, admin, "p", "project", 0, "PW", "source-db-password")
	if err := e.st.WriteTx(ctx, func(tx *sql.Tx) error {
		id, err := insertEnvVersion(ctx, tx, e.box, e.svc, 1, []envDocVar{sharedRef}, admin, "x")
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE services SET env_version_id = ? WHERE id = ?`, id, e.svc)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	have, _, err := currentSharedIDs(ctx, e.st.R, e.svc)
	if err != nil {
		t.Fatal(err)
	}
	differ, err := d.sharedMissing(ctx, e.st.R, e.svc, 91, have)
	if err != nil || len(differ) != 1 || !strings.Contains(differ[0], "PW") || strings.Contains(differ[0], "password") {
		t.Errorf("differ %v %v", differ, err)
	}
}
