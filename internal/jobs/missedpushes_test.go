package jobs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

// Plan 0066: each start moves the one queued row, so an overdue one never runs at once.
func TestEachStartMovesTheLookForMissedPushes(t *testing.T) {
	if !IsSystemKind(KindMissedPushes) || systemLockKey(KindMissedPushes) != MissedPushesLockKey || !slices.Contains(LongKinds, KindMissedPushes) {
		t.Fatal("the kind is not wired")
	}
	st := storetest.Open(t)
	s := NewStore(st, nil)
	ctx := context.Background()
	old, next := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 6, 1, 0, 2, 0, 0, time.UTC)
	for _, at := range []time.Time{old, next} {
		if err := s.QueueAt(ctx, KindMissedPushes, at); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var runAfter string
	if err := st.R.QueryRow(`SELECT count(*), max(run_after) FROM jobs WHERE kind = 'missed_pushes'`).Scan(&n, &runAfter); err != nil || n != 1 || runAfter != FormatTime(next) {
		t.Fatalf("%d rows, run after %q: %v", n, runAfter, err)
	}
	if err := s.QueueAt(ctx, "deploy", next); err == nil {
		t.Fatal("any kind could be queued")
	}
}
