package domainstore

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

func TestPausedUntilIsTheLatestOfWindowsRetryAfterAndBackoff(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 7, 0, 0, time.UTC)
	m := func(d time.Duration) time.Time { return now.Add(d) }
	// Back-off alone: 1 h, 4 h, 24 h, 24 h, rounded up to a 15-minute boundary.
	for streak, want := range []time.Duration{time.Hour, 4 * time.Hour, 24 * time.Hour, 24 * time.Hour} {
		got := PausedUntil(now, nil, nil, time.Time{}, streak)
		if got.Before(now.Add(want)) || got.After(now.Add(want+PauseBoundary)) || got.Minute()%15 != 0 {
			t.Errorf("streak %d: %v", streak, got)
		}
	}
	// The restart window's end beats a short back-off: the oldest of the last two restarts + 70 min.
	rs := []time.Time{m(-60 * time.Minute), m(-1 * time.Minute)}
	if got := PausedUntil(now, rs, nil, time.Time{}, 0); got.Before(rs[0].Add(RestartWindow)) {
		t.Errorf("%v", got)
	}
	// The CA's retry-after, capped at seven days.
	if got := PausedUntil(now, nil, nil, m(3*time.Hour), 0); got.Before(m(3 * time.Hour)) {
		t.Errorf("%v", got)
	}
	if got := PausedUntil(now, nil, nil, m(30*24*time.Hour), 0); got.After(m(RetryAfterCap + PauseBoundary)) {
		t.Errorf("retry-after was not capped: %v", got)
	}
	// The failure window: the oldest of the last P failures + 60 minutes (here beyond the back-off).
	fs := []time.Time{m(-50 * time.Minute), m(-1 * time.Minute)}
	if got := PausedUntil(now, nil, fs, time.Time{}, 0); got.Before(fs[0].Add(FailureWindow)) {
		t.Errorf("%v", got)
	}
}

func eventStore(t *testing.T) (*Store, func(time.Duration)) {
	s := newStore(t, 3)
	cur := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return cur }
	return s, func(d time.Duration) { cur = cur.Add(d) }
}

func addAutomatic(t *testing.T, s *Store, name string) {
	t.Helper()
	if _, err := s.Add(context.Background(), AddIn{Raw: name, ServiceID: 1}); err != nil {
		t.Fatal(err)
	}
}

func TestRollingHourCountsAcrossTheBoundary(t *testing.T) {
	s, adv := eventStore(t)
	addAutomatic(t, s, "a.example.com")
	ctx := context.Background()
	fail := func(off time.Duration) EventOutcome {
		o, err := s.RecordCertEvent(ctx, CertEvent{Identifier: "a.example.com", At: s.Now().Add(off), ProblemType: "urn:ietf:params:acme:error:connection", Detail: "x"})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	if fail(-61 * time.Minute).WantPause {
		t.Error("one failure asked for a pause")
	}
	// The second failure is 61 minutes after the first: only one is inside the hour.
	if fail(0).WantPause {
		t.Error("two failures 61 minutes apart count as one hour")
	}
	adv(0)
	if !fail(time.Second).WantPause {
		t.Error("two failures within the hour did not ask for a pause")
	}
	d, _ := s.Get(ctx, "a.example.com")
	if d.CertFailTimes == "[]" {
		t.Error("no failure times kept")
	}
}

func TestFailureTimesKeepTheLastFive(t *testing.T) {
	s, _ := eventStore(t)
	addAutomatic(t, s, "a.example.com")
	for i := 0; i < 9; i++ {
		if _, err := s.RecordCertEvent(context.Background(), CertEvent{Identifier: "a.example.com", At: s.Now().Add(time.Duration(i) * time.Second), ProblemType: "", Detail: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	d, _ := s.Get(context.Background(), "a.example.com")
	if n := len(failTimes(d.CertFailTimes)); n != MaxFailTimes {
		t.Errorf("%d failure times kept", n)
	}
}

func TestBudgetCountsRestartsAndPausesTheThird(t *testing.T) {
	s, adv := eventStore(t)
	addAutomatic(t, s, "a.example.com")
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		res, err := s.RunBudget(ctx, []string{"a.example.com"})
		if err != nil || len(res.Recorded) != 1 || len(res.Paused) != 0 {
			t.Fatalf("%d: %+v %v", i, res, err)
		}
		adv(time.Second)
	}
	res, err := s.RunBudget(ctx, []string{"a.example.com"})
	if err != nil || len(res.Paused) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	// After the window the rows are pruned and the name is not paused again by a stale count.
	adv(RestartWindow + time.Minute)
	if _, err := s.RunBudget(ctx, nil); err != nil {
		t.Fatal(err)
	}
	rs, _ := s.Restarts(ctx, "a.example.com")
	if len(rs) != 0 {
		t.Errorf("%d rows", len(rs))
	}
}

func TestBudgetWritesNothingAfterAFailedTransaction(t *testing.T) {
	// RunBudget is one transaction: when it fails nothing stays (a half-recorded budget
	// would pause or spare the wrong names).
	s, _ := eventStore(t)
	addAutomatic(t, s, "a.example.com")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.RunBudget(ctx, []string{"a.example.com"}); err == nil {
		t.Fatal("a cancelled context must fail")
	}
	var n int
	if err := s.DB.R.QueryRow(`SELECT COUNT(*) FROM acme_restart_log`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d rows %v", n, err)
	}
	_ = sql.ErrNoRows
}
