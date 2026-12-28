package deploy

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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
		a := actions.UserSessionActor("1", "mine", actions.RoleAdmin, actions.ScopeAdmin, g.clock().Add(5*time.Minute)).WithHost(host).WithCode(g.clock().Add(5 * time.Minute))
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
		// A device of the name that goes, whose session is no longer there (plan 0047, S2):
		// ending the sessions would not reach it.
		mustExec(t, g.st, `DELETE FROM push_subscriptions`)
		mustExec(t, g.st, `INSERT INTO push_subscriptions(public_id, user_id, session_ref, endpoint_hash, sub_enc, provider, origin, label, show_names, created_at)
			VALUES (?, 1, 'gone', randomblob(32), x'00', 'google', ?, 'd', 0, 0)`, strings.Repeat("g", 24), "https://"+had)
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
		if n := g.rowsOf(`SELECT count(*) FROM push_subscriptions`); c.name != had && n != 0 {
			t.Errorf("%+v: the device of %s is still there", c, had)
		}
		if want := map[bool]string{true: "Everyone else was signed out", false: "you too"}[c.kept]; !strings.Contains(out.Notice, want) {
			t.Errorf("%+v: %q", c, out.Notice)
		}
	}
}

// Plan 0041: while a change fails to load the proxy still answers the old name, so people can
// sign in there; those sessions end once the change is committed. The caller's own stays.
func TestSessionsMadeWhileTheChangeFailedEndWhenItLoads(t *testing.T) {
	for _, atBoot := range []bool{false, true} {
		g := newDomRig(t)
		ctx := context.Background()
		var told []string // plan 0047: who is kept, each time sessions ended
		g.routes.SessionsEnded = func(keep string) { told = append(told, keep) }
		mustExec(t, g.st, `INSERT INTO users(id, username, password_hash, totp_confirmed_at, created_at) VALUES (1, 'ada', 'x', 1, 1)`)
		signIn := func(public string) {
			mustExec(t, g.st, `INSERT INTO sessions(id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, reauth_failures, ip_key, user_agent)
				VALUES (?, ?, 1, 1, 1, 4000000000, 4000000000, 0, 0, 'k', 'ua')`, []byte(public), public) // made "before" the change: a clock set back
		}
		a := actions.UserSessionActor("1", "mine", actions.RoleAdmin, actions.ScopeAdmin, g.clock().Add(time.Hour)).WithHost("203.0.113.5").WithCode(g.clock().Add(5 * time.Minute))
		g.must(a, "panel.set_domain", PanelDomainIn{Domain: "admin.example.com"})
		signIn("mine")
		device := func(n int, session string) { // plan 0047: a browser gets no messages once its session is ended
			mustExec(t, g.st, `INSERT INTO push_subscriptions(public_id, user_id, session_ref, endpoint_hash, sub_enc, provider, origin, label, created_at)
				VALUES (?, 1, ?, ?, x'00', 'google', 'o', 'phone', 1)`, fmt.Sprintf("%024d", n), session, []byte(fmt.Sprintf("%032d", n)))
		}
		device(1, "mine")
		device(2, "late")
		g.px.failWith = errors.New("lost")
		_, _ = g.invoke(a, "panel.set_domain", PanelDomainIn{Domain: "new.example.com"})
		signIn("late")
		mustExec(t, g.st, `INSERT INTO auth_pending(id_hash, user_id, expires_at, tries_left, ip_key, created_at) VALUES (x'01', 1, 4000000000, 5, 'k', 1)`)
		count := func(public string) int {
			return g.rowsOf(`SELECT count(*) FROM sessions WHERE public_id = '` + public + `'`)
		}
		if count("late") != 1 {
			t.Fatal("ended before the change loaded")
		}
		g.px.failWith = nil
		if atBoot {
			if _, _, err := g.routes.BootPart(ctx); err != nil {
				t.Fatal(err)
			}
			g.routes.BootLoaded(nil, "")
		} else if err := g.routes.RefreshNoRetry(ctx); err != nil {
			t.Fatal(err)
		}
		if count("late") != 0 || count("mine") != 1 || g.rowsOf(`SELECT count(*) FROM auth_pending`) != 0 || g.rowsOf(`SELECT count(*) FROM meta WHERE key = 'panel_left_name'`) != 0 {
			t.Errorf("boot %v: late %d, mine %d", atBoot, count("late"), count("mine"))
		}
		if got := g.rowsOf(`SELECT count(*) FROM push_subscriptions WHERE session_ref = 'mine'`)*10 + g.rowsOf(`SELECT count(*) FROM push_subscriptions`); got != 11 {
			t.Errorf("boot %v: subscriptions %d", atBoot, got)
		}
		// Once by the change itself and once when it loaded, both keeping the caller's.
		if !slices.Equal(told, []string{"mine", "mine"}) {
			t.Errorf("boot %v: told %q", atBoot, told)
		}
		signIn("after") // the mark is gone: a later apply ends nothing
		if err := g.routes.RefreshNoRetry(ctx); err != nil || count("after") != 1 {
			t.Errorf("after: %v %d", err, count("after"))
		}
	}
}

// Plan 0041: a --panel-host that is gone since the last start ends the sessions too.
func TestADroppedPanelHostEndsTheSessions(t *testing.T) {
	var hosts []string
	g := newDomRigCfg(t, func(c *DomainConfig) { c.PanelHosts = func() []string { return hosts } })
	mustExec(t, g.st, `INSERT INTO users(id, username, password_hash, totp_confirmed_at, created_at) VALUES (1, 'ada', 'x', 1, 1)`)
	start := func(want int, names ...string) {
		t.Helper()
		hosts = names
		mustExec(t, g.st, `INSERT OR IGNORE INTO sessions(id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, reauth_failures, ip_key, user_agent)
			VALUES (x'02', 's', 1, 1, 1, 4000000000, 4000000000, 0, 0, 'k', 'ua')`)
		if _, _, err := g.routes.BootPart(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := g.rowsOf(`SELECT count(*) FROM sessions`); got != want {
			t.Errorf("%v: %d sessions", names, got)
		}
	}
	start(1, "Old.example.com", "192.0.2.1")
	start(1, "old.example.com", "new.example.com")
	start(0, "new.example.com")
	start(1, "new.example.com", "192.0.2.9")
}

// Plan 0041: a second change after one that did not load: a caller still on the name the proxy
// runs on is not kept, though it is not the stored old name.
func TestACallerOnTheStillRunningNameIsSignedOut(t *testing.T) {
	g := newDomRig(t)
	mustExec(t, g.st, `INSERT INTO users(id, username, password_hash, totp_confirmed_at, created_at) VALUES (1, 'ada', 'x', 1, 1)`)
	a := actions.UserSessionActor("1", "mine", actions.RoleAdmin, actions.ScopeAdmin, g.clock().Add(time.Hour)).WithCode(g.clock().Add(5 * time.Minute))
	g.must(a.WithHost("203.0.113.5"), "panel.set_domain", PanelDomainIn{Domain: "a.example.com"})
	g.px.failWith = errors.New("lost")
	_, _ = g.invoke(a.WithHost("203.0.113.5"), "panel.set_domain", PanelDomainIn{Domain: "b.example.com"})
	mustExec(t, g.st, `INSERT INTO sessions(id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, reauth_failures, ip_key, user_agent)
		VALUES (x'03', 'mine', 1, 1, 1, 4000000000, 4000000000, 0, 0, 'k', 'ua')`)
	_, _ = g.invoke(a.WithHost("a.example.com"), "panel.set_domain", PanelDomainIn{Domain: "c.example.com"})
	if n := g.rowsOf(`SELECT count(*) FROM sessions`); n != 0 {
		t.Errorf("%d sessions", n)
	}
}
