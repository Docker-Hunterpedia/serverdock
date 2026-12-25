package main

import (
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/terminal"
)

// The server tells the open terminals of what takes access away (plan 0047): a session that
// is signed out, every other session, and the panel leaving a name.
func TestWhatEndsTerminals(t *testing.T) {
	cfg := baseCfg(t)
	cfg.Proxy, cfg.Listen, cfg.HTTPSListen = true, testbinFree(t), testbinFree(t)
	addrs, stop := startServer(t, cfg)
	defer func() { _ = stop() }()
	a := newAdminSession(t, addrs.HTTPS, cfg.Data)
	var session string
	var user int64
	if err := addrs.db.R.QueryRow(`SELECT public_id, user_id FROM sessions`).Scan(&session, &user); err != nil {
		t.Fatal(err)
	}
	ended := map[string]terminal.Reason{}
	add := func(id, session string) {
		t.Cleanup(addrs.terminals.Add(terminal.Info{ID: id, Session: session, User: user}, func(why terminal.Reason) { ended[id] = why }))
	}
	add("mine", session)
	add("elsewhere", "another-session")
	want := func(what string, ids ...string) {
		t.Helper()
		for _, id := range ids {
			if ended[id] != terminal.SignedOut {
				t.Errorf("%s: %q was not ended: %v", what, id, ended)
			}
		}
		if len(ended) != len(ids) {
			t.Errorf("%s: ended %v, want %v", what, ended, ids)
		}
		clear(ended)
	}

	addrs.routes.SessionsEnded(session)
	want("the panel left a name", "elsewhere")
	if _, err := addrs.db.W.Exec(`INSERT INTO sessions(id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, ip_key, user_agent)
		SELECT zeroblob(32), 'another-session', user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, 0, ip_key, user_agent FROM sessions`); err != nil {
		t.Fatal(err)
	}
	a.reauth()
	a.must("auth.sessions_revoke", map[string]any{"all_others": true})
	want("signing out the other sessions", "elsewhere")
	if code, out := a.post("/api/v1/auth/logout", map[string]any{}); code >= 300 {
		t.Fatal(code, out)
	}
	want("signing out", "mine")
}
