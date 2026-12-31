package main

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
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

// The Overview's notice is for admins.
func TestMissedPushesNoticeIsForAdmins(t *testing.T) {
	st := storetest.Open(t)
	m := &maintenance{st: st, jobs: jobs.NewStore(st, nil), data: t.TempDir(), now: time.Now, log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		missed: func(context.Context) (int, int, error) { return 1, 0, nil }}
	for name, c := range map[string]struct {
		who  actions.Actor
		want bool
	}{
		"an admin": {actions.UserActor("a", actions.RoleAdmin, actions.ScopeAdmin, time.Now()), true},
		"a member": {actions.UserActor("m", actions.RoleMember, actions.ScopeWrite, time.Now()), false},
	} {
		out, err := m.status(context.Background(), c.who)
		if err != nil {
			t.Fatal(err)
		}
		got := slices.ContainsFunc(out.Attention, func(a housekeeping.AttentionOut) bool { return a.Code == "missed_pushes" })
		if got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
