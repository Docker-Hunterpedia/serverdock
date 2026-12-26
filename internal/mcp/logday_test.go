package mcp

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/limits"
)

func TestLogCallsOfADayAreCountedFromTheAudit(t *testing.T) {
	r, f := newLogRig(t)
	f.projects = []string{"shop"}
	al, err := audit.New(r.st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	// A start: a new server over what the audit holds.
	start := func() {
		r.srv = New(Config{Actions: r.reg, Audit: al, Version: "test", Log: slog.New(slog.DiscardHandler), Limiter: limits.NewKeyed(60, 100, 0, nil),
			Logs: f, LogCalls: al.Recent, Now: func() time.Time { return now }})
		r.srv.day.limit = 6
	}
	rows := func() (n int) {
		if err := r.st.R.QueryRow(`SELECT count(*) FROM audit_log`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	start()
	r.call(1, toolSearchLogs, `{"project":"shop"}`)
	r.call(2, toolSearchLogs, `{"project":"other"}`) // refused: one row, and counted
	if got := rows(); got != 3 {
		t.Errorf("a read and a refusal wrote %d rows", got)
	}
	start()
	if res := r.call(3, toolSearchLogs, `{"project":"shop"}`); res.Status != 200 {
		t.Fatalf("the third: %s", res.Raw)
	}
	before := rows()
	for name, again := range map[string]func(){"at once": func() {}, "after a restart": start} {
		again()
		res := r.call(4, toolSearchLogs, `{"project":"shop"}`)
		if res.Status != 429 || !strings.Contains(res.Raw, "one token may make 3 log calls") || !strings.Contains(res.Raw, "free at ") || res.Header.Get("Retry-After") == "" {
			t.Errorf("%s: %d %s", name, res.Status, res.Raw)
		}
	}
	if rows() != before || len(f.asked) != 2 {
		t.Errorf("a call over the limit wrote %d rows or read: %d", rows()-before, len(f.asked))
	}
	// Other tokens have the other half, and then the day is full for everybody.
	take := func(token string) (free time.Time, own bool) {
		free, own, err := r.srv.takeDay(t.Context(), token)
		if err != nil {
			t.Fatal(err)
		}
		return free, own
	}
	for range 3 {
		if free, _ := take("token:other"); !free.IsZero() {
			t.Fatal("another token is blocked")
		}
	}
	if free, own := take("token:third"); free.IsZero() || own {
		t.Error("the day of all tokens is not full", free, own)
	}
	now = now.Add(logDay + time.Minute)
	if res := r.call(5, toolSearchLogs, `{"project":"shop"}`); res.Status != 200 {
		t.Errorf("a day later: %d %s", res.Status, res.Raw)
	}
}

func TestNoLogReadWhenTheDayCannotBeCounted(t *testing.T) {
	r, f := newLogRig(t)
	f.projects = []string{"shop"}
	r.srv.cfg.LogCalls = nil
	if res := r.call(1, toolSearchLogs, `{"project":"shop"}`); res.Status != 503 || len(f.asked) != 0 {
		t.Errorf("%d %s", res.Status, res.Raw)
	}
}

// The client is told which apps keep no request log; the audit row keeps a short text, so
// that it stays as small as ADR 0046 says.
func TestTraceNotFoundIsRecordedShort(t *testing.T) {
	r, f := newLogRig(t)
	f.projects = []string{"shop"}
	al, err := audit.New(r.st, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	r.srv = New(Config{Actions: r.reg, Audit: al, Version: "test", Log: slog.New(slog.DiscardHandler), Limiter: limits.NewKeyed(60, 100, 0, nil),
		Logs: f, LogCalls: al.Recent})
	f.traceErr = actions.NotFound("no request with this ID. No request log: shop/a-long-app-name")
	res := r.call(1, toolTrace, `{"id":"0123456789abcdef0123456789abcdef"}`)
	if !strings.Contains(res.Raw, "shop/a-long-app-name") {
		t.Fatal(res.Raw)
	}
	var recorded string
	if err := r.st.R.QueryRow(`SELECT error FROM audit_log WHERE phase = 'outcome'`).Scan(&recorded); err != nil || recorded != "not found" {
		t.Fatal(recorded, err)
	}
}
