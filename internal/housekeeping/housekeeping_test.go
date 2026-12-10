package housekeeping

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func testDB(t *testing.T) DB {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return DB{R: st.R, W: st.W}
}

// A failing (or panicking) task does not stop the others; each result is recorded;
// a task turned off does not run.
func TestFailingTaskDoesNotStopTheOthers(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	ran := map[string]bool{}
	tasks := []Task{
		{Name: "a", Run: func(context.Context) (string, error) { ran["a"] = true; return "", errors.New("boom") }},
		{Name: "b", Run: func(context.Context) (string, error) { ran["b"] = true; panic("x") }},
		{Name: TaskUpdateCheck, Run: func(context.Context) (string, error) { ran["u"] = true; return "checked", nil }},
		{Name: TaskStateBackup, Run: func(context.Context) (string, error) { ran["s"] = true; return "no passphrase", ErrSkipped }},
	}
	err := Run(ctx, db, tasks, nil, nil)
	if err == nil || !ran["a"] || !ran["b"] || !ran["u"] || !ran["s"] {
		t.Fatalf("err %v ran %v", err, ran)
	}
	for task, want := range map[string]string{"a": Failed, "b": Failed, TaskUpdateCheck: OK, TaskStateBackup: Skipped} {
		r, ok, _ := Last(ctx, db.R, task)
		if !ok || r.Outcome != want {
			t.Errorf("%s: %+v", task, r)
		}
	}
	// Turning the update check off works.
	if err := SetEnabled(ctx, db.W, TaskUpdateCheck, false); err != nil {
		t.Fatal(err)
	}
	if on, _ := Enabled(ctx, db.R, TaskUpdateCheck); on {
		t.Fatal("still on")
	}
	ran = map[string]bool{}
	_ = Run(ctx, db, tasks[2:], func() time.Time { return time.Now() }, nil)
	if ran["u"] || !ran["s"] {
		t.Fatalf("ran %v", ran)
	}
	SetEnabled(ctx, db.W, TaskUpdateCheck, true)
	if on, _ := Enabled(ctx, db.R, TaskUpdateCheck); !on {
		t.Fatal("not on again")
	}
}
