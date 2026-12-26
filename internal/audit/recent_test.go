package audit

import (
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

func TestRecentCountsEachCallOnceAndOnlySinceThen(t *testing.T) {
	st := storetest.Open(t)
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	l := newLogger(t, st, WithClock(func() time.Time { return now }))
	add := func(action, phase string, intent int64) int64 {
		result := map[string]string{PhaseIntent: ResultPending, PhaseOutcome: ResultOK, PhaseDenied: ResultDenied}[phase]
		id, err := l.Append(t.Context(), Entry{ActorKind: "mcp", ActorID: "token:1", Action: action, Risk: "read", Phase: phase, Result: result, IntentID: intent, ArgsJSON: "{}", RequestID: "r"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	day := now
	now = day.Add(-25 * time.Hour)
	add("a.read", PhaseIntent, 0)
	now = day.Add(-2 * time.Hour)
	add("a.read", PhaseOutcome, add("a.read", PhaseIntent, 0))
	add("other", PhaseIntent, 0)
	now = day.Add(-time.Hour)
	add("a.read", PhaseDenied, 0)
	got, err := l.Recent(t.Context(), day.Add(-24*time.Hour), 10, "a.read")
	if err != nil || len(got) != 2 || !got[0].At.Equal(day.Add(-time.Hour)) || !got[1].At.Equal(day.Add(-2*time.Hour)) || got[0].ActorID != "token:1" {
		t.Fatal(got, err)
	}
	if got, err = l.Recent(t.Context(), day.Add(-24*time.Hour), 1, "a.read"); err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
}
