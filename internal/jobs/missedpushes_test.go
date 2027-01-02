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

// Plan 0066 E3: a new run starts 10 minutes after the newest finished one at the earliest,
// and is never dropped.
func TestTheLookForMissedPushesKeepsApartFromTheLastOne(t *testing.T) {
	st := storetest.Open(t)
	s := NewStore(st, nil)
	ctx := context.Background()
	runAfter := func(at time.Time) time.Time {
		t.Helper()
		if err := s.QueueApart(ctx, KindMissedPushes, at, 10*time.Minute); err != nil {
			t.Fatal(err)
		}
		var v string
		if err := st.R.QueryRow(`SELECT run_after FROM jobs WHERE state = 'queued'`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		got, err := ParseTime(v)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	soon := time.Now().UTC().Add(2 * time.Minute).Truncate(time.Second)
	if got := runAfter(soon); !got.Equal(soon) {
		t.Fatalf("with no run before: %v", got)
	}
	last := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	if _, err := st.W.Exec(`UPDATE jobs SET state = 'succeeded', finished_at = ?`, FormatTime(last)); err != nil {
		t.Fatal(err)
	}
	if got := runAfter(soon); !got.Equal(last.Add(10 * time.Minute)) {
		t.Fatalf("a minute after the last: %v", got)
	}
	// A finish time far in the future: the clock went back.
	if _, err := st.W.Exec(`UPDATE jobs SET finished_at = ? WHERE state = 'succeeded'`, FormatTime(last.Add(240*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if got := runAfter(soon); got.After(time.Now().Add(21 * time.Minute)) {
		t.Fatalf("a clock that went back: %v", got)
	}
}

// The second round is queued by the run that is still going.
func TestTheSecondLookIsQueuedWhileTheFirstRuns(t *testing.T) {
	st := storetest.Open(t)
	s := NewStore(st, nil)
	ctx := context.Background()
	if err := s.QueueAt(ctx, KindMissedPushes, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.W.Exec(`UPDATE jobs SET state = 'running'`); err != nil {
		t.Fatal(err)
	}
	if err := s.QueueAt(ctx, KindMissedPushes, time.Now().Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.R.QueryRow(`SELECT COUNT(*) FROM jobs WHERE state = 'queued'`).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}
