package api

import (
	"strings"
	"testing"
)

// G27: the host-update actions over REST. Tokens never get the package names, the log,
// or any action that runs as root; a stale session needs fresh two-factor; a destructive
// one needs the server's name as the confirmation.
func TestHostActionsPolicy(t *testing.T) {
	f := newFixture(t, true)
	f.rec.reset()

	// A read token may read the status, and the answer holds counts and states only.
	res := f.rest("POST", actionPath("host.updates_status"), `{}`, restCred{token: f.tokens["token read"]})
	if res.Code != 200 {
		t.Fatalf("status as read token: %d %s", res.Code, res.Raw)
	}
	if strings.Contains(res.Raw, `"packages"`) || strings.Contains(res.Raw, `"name"`) {
		t.Errorf("status carries package data: %s", res.Raw)
	}

	// Tokens (any scope) are refused everything that lists packages, shows output or acts.
	for _, tok := range []string{"token read", "token write", "token admin"} {
		for _, name := range []string{"host.updates_packages", "host.updates_log", "host.updates_check", "host.updates_upgrade", "host.reboot"} {
			r := f.rest("POST", actionPath(name), `{}`, restCred{token: f.tokens[tok]})
			if r.Code != 403 {
				t.Errorf("%s as %s: %d, want 403 (%s)", name, tok, r.Code, r.Raw)
			}
		}
	}

	// The recording action is the system's alone.
	if r := f.rest("POST", actionPath("host.update_recorded"), `{}`, restCred{session: f.freshSession()}); r.Code != 404 {
		t.Errorf("host.update_recorded over REST: %d, want 404", r.Code)
	}

	// A stale session is asked for fresh two-factor on each action that acts.
	stale := restCred{session: f.staleSession()}
	for _, name := range []string{"host.updates_check", "host.updates_upgrade", "host.reboot"} {
		r := f.rest("POST", actionPath(name), `{}`, stale)
		if r.Code != 403 || !strings.Contains(r.Raw, "mfa_required") {
			t.Errorf("%s with a stale session: %d %s", name, r.Code, r.Raw)
		}
	}

	// A fresh session without the right confirmation is refused for the destructive two.
	fresh := f.freshSession()
	for _, name := range []string{"host.updates_upgrade", "host.reboot"} {
		for _, c := range []map[string]string{nil, {"SD-Confirm": "not-the-host"}} {
			r := f.rest("POST", actionPath(name), `{}`, restCred{session: fresh, headers: c})
			if r.Code != 403 || !strings.Contains(r.Raw, "confirm") {
				t.Errorf("%s with confirm %v: %d %s", name, c, r.Code, r.Raw)
			}
		}
	}
	f.rec.assertClean(t)
}
