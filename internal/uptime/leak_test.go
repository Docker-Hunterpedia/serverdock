package uptime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/probe"
)

// Plan 0063: a token in the path or the query of a checked address is in no alert, audit row,
// log line or answer to a token or AI client, through the actions and through the states a
// check goes through. A member sees the path, never the query.
func TestTokenInAnAddressLeaksNowhere(t *testing.T) {
	const inPath, inQuery, word = "path-token-sentinel", "query-token-sentinel", "word-token-sentinel"
	e := newEnv(t)
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&syncWriter{w: &logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e.k = New(Config{DB: e.st, Box: e.box, Alerts: e.al, Now: e.clock, Probe: e.probe, Log: log})
	if err := e.k.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	al, err := audit.New(e.st, log, audit.WithClock(e.clock))
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, log, actions.WithClock(e.clock))
	Register(reg, Deps{Checker: e.k})

	admin := actions.UserActor("u", actions.RoleAdmin, actions.ScopeAdmin, e.clock().Add(time.Hour))
	others := map[string]actions.Actor{
		"a member":            actions.UserActor("m", actions.RoleMember, actions.ScopeWrite, e.clock().Add(time.Hour)),
		"an admin read token": actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead),
		"an admin token":      actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin),
		"a member's token":    actions.TokenActor("t", actions.RoleMember, actions.ScopeRead),
		"an AI client":        actions.MCPActor("t", actions.RoleAdmin),
	}
	invoke := func(a actions.Actor, name string, in any) (string, error) {
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		out, err := reg.Invoke(context.Background(), a, name, raw, actions.Options{Confirm: "site"})
		b, _ := json.Marshal(out)
		return fmt.Sprintf("%s %+v %v", b, out, err), err
	}
	// Everything a refusal or a note says to the administrator is kept too.
	var said strings.Builder
	mustRun := func(name string, in any) {
		t.Helper()
		answer, err := invoke(admin, name, in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		said.WriteString(answer)
	}
	if _, err := e.st.W.Exec(`INSERT INTO projects(name, created_at) VALUES ('shop', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	address := "https://site.example/" + inPath + "?key=" + inQuery
	create := map[string]any{"name": "site", "kind": "http", "address": address, "word": word, "interval_s": 60, "project": "shop"}
	mustRun("uptime.create", create)
	mustRun("uptime.test", create)
	// Refused inputs must not repeat what was sent.
	for _, bad := range []string{"ftp://site.example/" + inPath, "https://user:" + inQuery + "@site.example/", address + "#" + inQuery, "https://site example/" + inPath} {
		in := map[string]any{"name": "other", "kind": "http", "address": bad, "interval_s": 60}
		answer, err := invoke(admin, "uptime.create", in)
		if err == nil {
			t.Errorf("%s was accepted", bad)
		}
		said.WriteString(answer)
	}

	// Up, down, back: alerts and log lines of every kind.
	e.run(3 * time.Minute)
	e.answers(func(_ string, r probe.Request) probe.Result { return probe.Result{Reason: probe.ReasonTimeout} })
	e.run(5 * time.Minute)
	e.answers(func(_ string, r probe.Request) probe.Result { return probe.Result{OK: true, MS: 20} })
	e.run(5 * time.Minute)
	e.k.Rollup(context.Background())
	if len(e.al.raised) < 2 {
		t.Fatalf("alerts: %v", e.al.kinds())
	}

	seen := map[string]string{}
	for who, a := range others {
		for name, in := range map[string]any{"uptime.list": map[string]any{}, "uptime.get": map[string]any{"name": "site"}} {
			answer, err := invoke(a, name, in)
			if err != nil {
				t.Errorf("%s, %s: %v", who, name, err)
			}
			seen[who+" "+name] = answer
		}
		// They may not change anything, and the refusal is recorded without the address.
		for _, name := range []string{"uptime.create", "uptime.test"} {
			answer, err := invoke(a, name, create)
			if err == nil {
				t.Errorf("%s ran %s", who, name)
			}
			seen[who+" "+name] = answer
		}
	}
	mustRun("uptime.update", map[string]any{"check": "site", "name": "site", "kind": "http", "address": address, "word": word, "interval_s": 300, "project": "shop"})
	mustRun("uptime.pause", map[string]any{"name": "site"})
	mustRun("uptime.resume", map[string]any{"name": "site"})
	mustRun("uptime.remove", map[string]any{"name": "site"})

	seen["the alerts"] = fmt.Sprintf("%+v %v", e.al.raised, e.al.resolved)
	seen["the logs"] = logs.String()
	rows, err := e.st.R.Query(`SELECT * FROM audit_log`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var audited strings.Builder
	n := 0
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		for _, v := range vals {
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			fmt.Fprintf(&audited, "%v|", v)
		}
		n++
	}
	if n == 0 || !strings.Contains(audited.String(), "site.example") {
		t.Fatalf("the audit log says nothing of the check: %d rows", n)
	}
	seen["the audit log"] = audited.String()

	for where, text := range seen {
		forbidden := []string{inPath, inQuery, word}
		if strings.HasPrefix(where, "a member uptime.") {
			forbidden = []string{inQuery, word} // a member sees scheme, host and path
		}
		for _, f := range forbidden {
			if strings.Contains(text, f) {
				t.Errorf("%s holds %s: %s", where, f, text)
			}
		}
	}
	// The administrator's own refusals and notes repeat nothing either; only the reads show it.
	for _, f := range []string{inPath, inQuery, word} {
		if strings.Contains(said.String(), f) {
			t.Errorf("an answer to a change holds %s: %s", f, said.String())
		}
	}
}

// syncWriter lets the checker's goroutines log into one buffer.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(b)
}
