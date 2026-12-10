package jobs

import (
	"context"
	"errors"
	"testing"
	"time"
)

// M7b: a run that returns Deferred ends "deferred" with its message.
func TestDeferredRunEndsDeferred(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s, _ := start(t, e, func(context.Context, Job) error { return Deferred("blocked by deploy job 7") }, nil)
	s.OpenGate()
	id, _, err := s.EnqueueSystem(ctx, KindUpdate, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "deferred", func() bool { return e.state(t, id) == StateDeferred })
	var msg string
	_ = e.st.R.QueryRow(`SELECT error FROM jobs WHERE id = ?`, id).Scan(&msg)
	if msg != "blocked by deploy job 7" {
		t.Errorf("error %q", msg)
	}
	if !IsDeferred(Deferred("x")) || IsDeferred(errors.New("x")) {
		t.Error("IsDeferred")
	}
}

// The housekeeping row: EnsureRecurring inserts only when none is queued and never
// moves the existing row (a restart keeps the daily time).
func TestEnsureRecurringNeverMovesTheQueuedRow(t *testing.T) {
	e := newEnv(t)
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	js := NewStore(e.st, func() time.Time { return now })
	ctx := context.Background()
	ins, err := js.EnsureRecurring(ctx, KindHousekeeping, now.Add(24*time.Hour))
	if err != nil || !ins {
		t.Fatal(ins, err)
	}
	ins, err = js.EnsureRecurring(ctx, KindHousekeeping, now.Add(15*time.Minute))
	if err != nil || ins {
		t.Fatal(ins, err)
	}
	at, ok, _ := js.QueuedSystem(ctx, KindHousekeeping)
	if !ok || !at.Equal(now.Add(24*time.Hour)) {
		t.Errorf("queued at %v", at)
	}
	var lock string
	_ = e.st.R.QueryRow(`SELECT lock_key FROM jobs WHERE kind = ?`, KindHousekeeping).Scan(&lock)
	if lock != HousekeepingLockKey {
		t.Errorf("lock %q", lock)
	}
	if _, err := js.EnsureRecurring(ctx, KindDeploy, now); err == nil {
		t.Error("a user kind was accepted")
	}
}

// The quiesce check is generic: any running job of this boot except the update's own
// counts, whatever its kind; a job from an older boot does not.
func TestOtherRunningIsGenericAndIgnoresOlderBoots(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	ins := func(kind, lock, boot string) int64 {
		res, err := e.st.W.Exec(`INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at, boot_id)
			VALUES (?, ?, 'running', 'system', 'system', 'system', 'x', '{}', 'x', 60, 'x', ?)`, kind, lock, boot)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	self := ins(KindUpdate, UpdateLockKey, "b1")
	other := ins("test_only_kind", "test:1", "b1")
	ins("test_only_kind", "test:2", "old-boot")
	got, err := e.js.OtherRunning(ctx, "b1", self)
	if err != nil || len(got) != 1 || got[0].ID != other || got[0].Kind != "test_only_kind" {
		t.Fatalf("%+v %v", got, err)
	}
	if got, _ := e.js.OtherRunning(ctx, "b2", 0); len(got) != 0 {
		t.Fatalf("another boot sees %+v", got)
	}
	// SettleRunning ends a running row once; an ended row is untouched.
	if ok, err := e.js.SettleRunning(ctx, self, StateSucceeded, ""); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, _ := e.js.SettleRunning(ctx, self, StateFailed, "rolled back"); ok {
		t.Error("an ended job was settled again")
	}
}
