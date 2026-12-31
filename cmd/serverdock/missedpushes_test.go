package main

import (
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
)

// Plan 0066: the notice holds numbers only and can be closed until the next start.
func TestMissedPushesNotice(t *testing.T) {
	at := time.Date(2026, 12, 30, 10, 2, 0, 0, time.UTC)
	if got := missedAttention(at, 0, 0); got != nil {
		t.Fatalf("%+v", got)
	}
	got := missedAttention(at, 2, 1)
	if len(got) != 1 || got[0].Severity != "info" || !housekeeping.ValidDismissKey(got[0].DismissKey) ||
		got[0].Text != "2 apps have a newer commit that was not built here. 1 app could not be checked for newer commits." {
		t.Fatalf("%+v", got)
	}
	if missedAttention(at.Add(time.Second), 1, 0)[0].DismissKey == got[0].DismissKey {
		t.Fatal("the next start would stay closed")
	}
}
