package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

const lockMarker = "NoDeploysBeforeTheFair-9f3a"

// lockByHand locks a service without the action.
func (e *env) lockByHand(t *testing.T, id int64, byAdmin bool) {
	t.Helper()
	e.exec(t, `UPDATE services SET locked_at = '2026-12-23T10:00:00Z', lock_reason = ?, locked_by = '1', locked_by_admin = ? WHERE id = ?`, lockMarker, byAdmin, id)
}

func (e *env) rows(t *testing.T) (n int) {
	t.Helper()
	if err := e.st.R.QueryRow(`SELECT (SELECT COUNT(*) FROM deploys) + (SELECT COUNT(*) FROM builds) + (SELECT COUNT(*) FROM jobs)`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// wantLocked checks the refusal: the type, the fixed words, and that it is a conflict and a
// UserError without the reason.
func wantLocked(t *testing.T, err error, message string) {
	t.Helper()
	var le *LockedError
	var ue *actions.UserError
	if !errors.As(err, &le) || !errors.As(err, &ue) || !errors.Is(err, actions.ErrConflict) {
		t.Fatalf("not a lock refusal: %v", err)
	}
	if err.Error() != message || ue.Msg != message || ue.Code != LockedCode {
		t.Errorf("words: %q, %q, %q", err.Error(), ue.Msg, ue.Code)
	}
	if strings.Contains(err.Error()+ue.Msg, lockMarker) || le.Reason != lockMarker || le.By != "admin" || le.Service == "" {
		t.Errorf("reason or name in the wrong place: %+v", le)
	}
}

func buildOf(svc int64) NewBuild {
	return NewBuild{ServiceID: svc, Ref: "main", Trigger: TriggerUser, Actor: testActor, TimeoutS: 600}
}

func TestALockRefusesEveryWayOfMakingARow(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	svc := e.service(t, "web")
	first, err := e.js.EnqueueDeploy(ctx, deploy(svc))
	if err != nil {
		t.Fatal(err)
	}
	e.exec(t, `UPDATE jobs SET state = 'succeeded' WHERE id = ?`, first.JobID)
	e.exec(t, `UPDATE deploys SET status = 'succeeded' WHERE id = ?`, first.DeployID)
	e.lockByHand(t, svc, false)
	before := e.rows(t)

	again := func(kind string, admin bool) NewDeploy {
		n := deploy(svc)
		n.Kind, n.SourceDeployID, n.ByAdmin = kind, first.DeployID, admin
		return n
	}
	_, err = e.js.EnqueueDeploy(ctx, deploy(svc))
	wantLocked(t, err, LockedMessage)
	// An administrator's deploy is refused too: only a rollback goes past.
	byAdmin := deploy(svc)
	byAdmin.ByAdmin = true
	_, err = e.js.EnqueueDeploy(ctx, byAdmin)
	wantLocked(t, err, LockedMessage)
	_, err = e.js.EnqueueDeploy(ctx, again("redeploy", true))
	wantLocked(t, err, LockedMessage)
	// A member's rollback, and a caller that forgot ByAdmin.
	_, err = e.js.EnqueueDeploy(ctx, again("rollback", false))
	wantLocked(t, err, LockedRollbackMessage)
	_, err = e.js.EnqueueBuild(ctx, buildOf(svc))
	wantLocked(t, err, LockedMessage)
	_, err = e.js.EnqueueDataDeploy(ctx, NewDataDeploy{ServiceID: svc, Snapshot: json.RawMessage(`{"switch":{},"strategy":"stop_first"}`), Actor: testActor})
	wantLocked(t, err, LockedMessage)
	_, err = e.js.EnqueueAutoUpdateDeploy(ctx, NewAutoUpdateDeploy{ServiceID: svc, Snapshot: json.RawMessage(`{"v":1}`), Settings: settings()})
	wantLocked(t, err, LockedMessage)
	if got := e.rows(t); got != before {
		t.Errorf("a refusal left rows: %d, then %d", before, got)
	}

	// An administrator's rollback goes in, and the lock stays.
	if _, err := e.js.EnqueueDeploy(ctx, again("rollback", true)); err != nil {
		t.Fatal(err)
	}
	var locked bool
	if err := e.st.R.QueryRow(`SELECT locked_at IS NOT NULL FROM services WHERE id = ?`, svc).Scan(&locked); err != nil || !locked {
		t.Error("the lock did not stay", err)
	}
	// Another service of the project is not locked.
	other := e.service(t, "api")
	if _, err := e.js.EnqueueDeploy(ctx, deploy(other)); err != nil {
		t.Error(err)
	}
}

// What InTx wrote goes back with the refusal.
func TestALockRollsBackWhatTheQueueingWrote(t *testing.T) {
	e := newEnv(t)
	svc := e.service(t, "web")
	e.lockByHand(t, svc, true)
	n := deploy(svc)
	n.InTx = func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE services SET image_ref = 'nginx:2' WHERE id = ?`, svc)
		return err
	}
	_, err := e.js.EnqueueDeploy(context.Background(), n)
	wantLocked(t, err, LockedMessage)
	var image string
	if err := e.st.R.QueryRow(`SELECT image_ref FROM services WHERE id = ?`, svc).Scan(&image); err != nil || image != "nginx:1" {
		t.Errorf("image %q, %v", image, err)
	}
}

// Plan 0074, D3: a way in that nobody thought of cannot go past the lock, because a row of a
// deploy or a build is made only in a function that asks.
func TestEveryRowOfABuildOrADeployAsksForTheLock(t *testing.T) {
	insert := regexp.MustCompile(`(?i)\b(INSERT|REPLACE)\s+(OR\s+\w+\s+)?INTO\s+(deploys|builds)\b`)
	found := 0
	for _, root := range []string{"..", "../../cmd"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, src, 0)
			if err != nil {
				return err
			}
			for _, decl := range file.Decls {
				var inserts []string
				asks := false
				ast.Inspect(decl, func(n ast.Node) bool {
					switch x := n.(type) {
					case *ast.BasicLit:
						if x.Kind == token.STRING && insert.MatchString(x.Value) {
							inserts = append(inserts, fset.Position(x.Pos()).String())
						}
					case *ast.CallExpr:
						if name, ok := x.Fun.(*ast.Ident); ok && name.Name == "RefuseLocked" {
							asks = true
						}
						if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "RefuseLocked" {
							asks = true
						}
					}
					return true
				})
				found += len(inserts)
				if len(inserts) > 0 && !asks {
					t.Errorf("%v: makes a row of a build or a deploy without jobs.RefuseLocked", inserts)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if found < 4 {
		t.Errorf("only %d inserts found: the test no longer reads them", found)
	}
}
