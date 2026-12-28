package api

import (
	"context"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// G27: the host-update actions over REST. Tokens never get the package names, the log,
// or any action that runs as root; a stale session needs fresh two-factor; a destructive
// one needs the server's name as the confirmation.
// hostBody is a body each host action accepts: the install carries the list's hash.
func hostBody(name string) string {
	if name == "host.updates_upgrade" {
		return `{"list_sha256":"` + strings.Repeat("ab", 32) + `"}`
	}
	return `{}`
}

func TestHostActionsPolicy(t *testing.T) {
	f := newFixture(t, true)
	f.rec.reset()

	// A read token may read the status, and the answer holds counts and states only.
	res := f.rest("POST", actionPath("host.updates_status"), `{}`, restCred{token: f.tokens["token read"]})
	if res.Code != 200 {
		t.Fatalf("status as read token: %d %s", res.Code, res.Raw)
	}
	if b, _ := res.Body["data"].(map[string]any); b == nil || b["boot_id"] == nil {
		t.Errorf("the status has no boot_id (the reconnect screen needs it): %s", res.Raw)
	}
	if strings.Contains(res.Raw, `"packages"`) || strings.Contains(res.Raw, `"name"`) {
		t.Errorf("status carries package data: %s", res.Raw)
	}

	// Tokens (any scope) are refused everything that lists packages, shows output or acts.
	for _, tok := range []string{"token read", "token write", "token admin"} {
		for _, name := range []string{"host.updates_packages", "host.updates_log", "host.updates_check", "host.updates_upgrade", "host.reboot"} {
			r := f.rest("POST", actionPath(name), hostBody(name), restCred{token: f.tokens[tok]})
			if r.Code != 403 {
				t.Errorf("%s as %s: %d, want 403 (%s)", name, tok, r.Code, r.Raw)
			}
		}
	}

	// The recording action is the system's alone.
	if r := f.rest("POST", actionPath("host.update_recorded"), `{}`, restCred{session: f.freshSession()}); r.Code != 404 {
		t.Errorf("host.update_recorded over REST: %d, want 404", r.Code)
	}

	// ADR 0052 as plan 0049 D4 changes it: installing and restarting ask for a recent code,
	// a check does not.
	stale := restCred{session: f.staleSession()}
	for _, name := range []string{"host.updates_check", "host.updates_upgrade", "host.reboot"} {
		r := f.rest("POST", actionPath(name), hostBody(name), stale)
		if asked := strings.Contains(r.Raw, "mfa_required"); asked != (name != "host.updates_check") {
			t.Errorf("%s with a stale session: %d %s", name, r.Code, r.Raw)
		}
	}

	// A fresh session without the right confirmation is refused for the destructive two.
	fresh := f.freshSession()
	for _, name := range []string{"host.updates_upgrade", "host.reboot"} {
		for _, c := range []map[string]string{nil, {"SD-Confirm": "not-the-host"}} {
			r := f.rest("POST", actionPath(name), hostBody(name), restCred{session: fresh, headers: c})
			if r.Code != 403 || !strings.Contains(r.Raw, "confirm") {
				t.Errorf("%s with confirm %v: %d %s", name, c, r.Code, r.Raw)
			}
		}
	}
	// MCP and webhook actors are denied every action that acts, lists packages or shows output.
	for _, a := range []actions.Actor{actions.MCPActor("m", actions.RoleAdmin), actions.WebhookActor("h", "app:x")} {
		for _, name := range []string{"host.updates_packages", "host.updates_log", "host.updates_check", "host.updates_upgrade", "host.reboot"} {
			if _, err := f.reg.Invoke(context.Background(), a, name, []byte(hostBody(name)), actions.Options{Confirm: "testhost"}); err == nil {
				t.Errorf("%s was allowed for a %s actor", name, a.Kind())
			}
		}
	}
	f.rec.assertClean(t)
}
