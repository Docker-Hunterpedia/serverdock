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

// A task that hangs is cut off at TaskTimeout and recorded failed; the next one runs.
func TestHangingTaskIsCutOff(t *testing.T) {
	db := testDB(t)
	old := TaskTimeout
	TaskTimeout = 50 * time.Millisecond
	t.Cleanup(func() { TaskTimeout = old })
	ran := false
	tasks := []Task{
		{Name: "hang", Run: func(ctx context.Context) (string, error) { <-ctx.Done(); return "", ctx.Err() }},
		{Name: "next", Run: func(context.Context) (string, error) { ran = true; return "ok", nil }},
	}
	start := time.Now()
	if err := Run(context.Background(), db, tasks, nil, nil); err == nil {
		t.Fatal("a hanging task did not fail the run")
	}
	if time.Since(start) > 5*time.Second || !ran {
		t.Fatalf("took %v, next ran %v", time.Since(start), ran)
	}
	if r, ok, _ := Last(context.Background(), db.R, "hang"); !ok || r.Outcome != Failed {
		t.Fatalf("%+v %v", r, ok)
	}
}

// The shield_digest task has its own switch, and housekeeping.set_task accepts it.
func TestDigestTaskSwitchable(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	ran := 0
	tasks := []Task{{Name: TaskShieldDigest, Run: func(context.Context) (string, error) { ran++; return "Nothing to report.", nil }}}
	if err := Run(ctx, db, tasks, nil, nil); err != nil || ran != 1 {
		t.Fatalf("on by default: %v ran %d", err, ran)
	}
	if err := SetEnabled(ctx, db.W, TaskShieldDigest, false); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, db, tasks, nil, nil); err != nil || ran != 1 {
		t.Fatalf("off: %v ran %d", err, ran)
	}
	if (SetTaskIn{Task: TaskShieldDigest, On: false}).Validate() != nil {
		t.Fatal("set_task refuses shield_digest")
	}
	if (SetTaskIn{Task: "certificates"}).Validate() == nil {
		t.Fatal("set_task accepts a task with its own switch")
	}
}
