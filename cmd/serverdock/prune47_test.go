package main

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func TestPruneAccess(t *testing.T) {
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	m := &maintenance{st: st, now: func() time.Time { return now }, log: slog.New(slog.DiscardHandler)}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.W.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO users(id, username, created_at) VALUES (1, 'a', 1)`)
	day := func(n int) int64 { return now.Add(-time.Duration(n) * 24 * time.Hour).Unix() }
	term := func(name string, endedDaysAgo int) {
		t.Helper()
		exec(`INSERT INTO terminal_sessions(public_id, kind, user_id, session_ref, target, state, created_at, ended_at, end_reason) VALUES (?, 'container', 1, 's', 'shop/web', 'ended', 1, ?, 'closed')`,
			fmt.Sprintf("%024s", name), day(endedDaysAgo))
	}
	term("old", 91)
	term("kept", 89)
	exec(`INSERT INTO terminal_sessions(public_id, kind, user_id, session_ref, target, created_at) VALUES ('wwwwwwwwwwwwwwwwwwwwwwww', 'container', 1, 's', 'shop/web', 1)`)
	sub := func(i int, created int, ok any, lastError any, failingDays int) {
		t.Helper()
		var at, since any
		if lastError != nil {
			at, since = day(1), day(failingDays)
		}
		exec(`INSERT INTO push_subscriptions(public_id, user_id, session_ref, endpoint_hash, sub_enc, provider, origin, label, created_at, last_ok_at, last_error, last_error_at, failing_since)
			VALUES (?, 1, 's', CAST(printf('%-32d', ?) AS BLOB), x'00', 'google', 'o', ?, ?, ?, ?, ?, ?)`, fmt.Sprintf("%024d", i), i, fmt.Sprint(i), day(created), ok, lastError, at, since)
	}
	sub(1, 100, nil, "refused", 61)     // never worked, errors for long
	sub(2, 100, day(61), "busy", 1)     // quiet for two months, then one busy provider: stays
	sub(3, 100, day(90), "busy", 59)    // errors for not yet 60 days
	sub(4, 100, nil, nil, 0)            // nothing was ever sent
	sub(5, 100, day(80), "refused", 61) // worked, errors for long since
	m.pruneAccess(context.Background())
	got := func(q string) (v string) {
		t.Helper()
		if err := st.R.QueryRow(q).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := got(`SELECT group_concat(trim(public_id, ' '), ',') FROM (SELECT public_id FROM terminal_sessions ORDER BY id)`); v != fmt.Sprintf("%024s", "kept")+",wwwwwwwwwwwwwwwwwwwwwwww" {
		t.Errorf("terminals: %s", v)
	}
	if v := got(`SELECT group_concat(label, ',') FROM (SELECT label FROM push_subscriptions ORDER BY id)`); v != "2,3,4" {
		t.Errorf("subscriptions: %s", v)
	}
	// At most 1,000 rows of what has ended.
	exec(`DELETE FROM terminal_sessions`)
	for i := range terminalRows + 5 {
		term(fmt.Sprint(i), 1)
	}
	m.pruneAccess(context.Background())
	if v := got(`SELECT count(*) || '/' || min(ltrim(public_id, '0')) FROM terminal_sessions`); v != "1000/10" {
		t.Errorf("%s", v)
	}
}
