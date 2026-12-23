package deploy

import (
	"context"
	"crypto/sha256"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
)

// Plan 0041: the browser keeps the cookie of the old panel name and sends it to whatever gets
// that name next, so a change or a removal of the panel domain ends the sessions.
func TestLeavingAPanelNameEndsTheSessions(t *testing.T) {
	g := newDomRig(t)
	ctx := context.Background()
	mustExec(t, g.st, `INSERT INTO users(id, username, password_hash, totp_confirmed_at, created_at) VALUES (1, 'ada', 'x', 1, 1)`)
	sessions := auth.NewStore(g.st, nil, nil, auth.Options{Log: slog.New(slog.DiscardHandler)})
	signIn := func(secret, public string) {
		h := sha256.Sum256([]byte(secret))
		mustExec(t, g.st, `INSERT INTO sessions(id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, reauth_failures, ip_key, user_agent)
			VALUES (?, ?, 1, 4000000000, 4000000000, 4000000000, 4000000000, 0, 0, 'k', 'ua')`, h[:], public)
		mustExec(t, g.st, `INSERT INTO auth_pending(id_hash, user_id, expires_at, tries_left, ip_key, created_at) VALUES (?, 1, 4000000000, 5, 'k', 1)`, h[:])
	}
	// valid is what a request with that cookie is told.
	valid := func(secret string) bool { _, err := sessions.LookupSession(ctx, secret); return err == nil }
	change := func(host, name string) PanelDomainOut {
		t.Helper()
		a := actions.UserSessionActor("1", "mine", actions.RoleAdmin, actions.ScopeAdmin, g.clock().Add(5*time.Minute)).WithHost(host)
		return g.must(a, "panel.set_domain", PanelDomainIn{Domain: name}).(PanelDomainOut)
	}
	reset := func() {
		mustExec(t, g.st, `DELETE FROM sessions`)
		mustExec(t, g.st, `DELETE FROM auth_pending`)
		signIn("mine-secret", "mine")
		signIn("other-secret", "other")
	}
	pendings := func() int { return g.rowsOf(`SELECT count(*) FROM auth_pending`) }

	// The first name: nobody held a cookie for a name that goes.
	reset()
	out := change("203.0.113.5", "admin.example.com")
	if !valid("mine-secret") || !valid("other-secret") || pendings() != 2 || strings.Contains(out.Notice, "signed out") {
		t.Fatalf("first name: %q", out.Notice)
	}
	// The same name again changes nothing.
	change("admin.example.com", "admin.example.com")
	if !valid("other-secret") {
		t.Fatal("the same name ended a session")
	}
	for _, c := range []struct {
		host, name string
		kept       bool
	}{
		{"203.0.113.5", "panel.example.com", true},      // changed, from the IP address
		{"panel.example.com", "new.example.com", false}, // changed, through the old name
		{"", "panel.example.com", false},                // how it came is not known
		{"localhost", "", true},                         // cleared
		{"203.0.113.5", "admin.example.com", true},      // set again: nothing ends
		{"admin.example.com", "", false},                // cleared through the old name
	} {
		had := g.panelStatus().Domain
		reset()
		out := change(c.host, c.name)
		if had == "" {
			if !valid("other-secret") {
				t.Errorf("%+v: a first name ended a session", c)
			}
			continue
		}
		if valid("other-secret") || valid("mine-secret") != c.kept || pendings() != 0 {
			t.Errorf("%+v: other %v, mine %v, pending %d", c, valid("other-secret"), valid("mine-secret"), pendings())
		}
		if want := map[bool]string{true: "Everyone else was signed out", false: "you too"}[c.kept]; !strings.Contains(out.Notice, want) {
			t.Errorf("%+v: %q", c, out.Notice)
		}
	}
}
