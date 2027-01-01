package api

import (
	"slices"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
)

// ADR 0052: exactly these actions still ask for a code after sign-in (besides
// terminal.open_host, host.ssh_key_add and host.terminal_on, which take their own each time). A new one is a decision.
func TestTheActionsThatAskForARecentCode(t *testing.T) {
	f := newFixture(t, true)
	var got []string
	for _, info := range f.reg.List() {
		if info.RecentCode {
			got = append(got, info.Name)
		}
	}
	want := []string{
		"auth.passkey_register", "auth.passkey_register_begin", "auth.passkey_remove", "auth.password_change",
		"auth.recovery_regenerate", "auth.totp_reenrol_dismiss", "auth.totp_reenroll_begin", "auth.totp_reenroll_confirm",
		"databases.slow_queries_set",
		"host.autoupdates_set", "host.disk_clean_logs", "host.firewall_set", "host.folder_allow", "host.folder_remove", "host.jobs_enable", "host.reboot", "host.repair_packages", "host.repair_serverdock",
		"host.service_control_important", "host.ssh_key_remove", "host.ssh_set", "host.swap_make", "host.swap_remove", "host.terminal_off", "host.updates_set", "host.updates_upgrade", "members.set_role", "panel.set_domain", "state.set_passphrase",
	}
	// Packages this fixture may leave out register these.
	for _, n := range []string{"auth.totp_reenrol_dismiss", "panel.set_domain", "state.set_passphrase"} {
		if !slices.Contains(got, n) {
			want = slices.DeleteFunc(want, func(w string) bool { return w == n })
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("actions that ask for a recent code: %v, want %v", got, want)
	}
}

func TestASessionPastFiveMinutesOverREST(t *testing.T) {
	f := newFixture(t, true)
	session := f.login()
	c := restCred{session: session}
	named := restCred{session: session, headers: map[string]string{"SD-Confirm": "the-target"}}
	f.clk.Add(6 * time.Minute)

	if x := f.rest("POST", actionPath("t.sensitive"), `{}`, c); x.Code != 200 {
		t.Fatalf("sensitive after six minutes: %d %s", x.Code, x.Raw)
	}
	if x := f.rest("POST", actionPath("t.destroy"), `{}`, c); x.Code != 403 || x.errCode() != "confirm" {
		t.Fatalf("destructive without the name: %d %s", x.Code, x.Raw)
	}
	if x := f.rest("POST", actionPath("t.destroy"), `{}`, named); x.Code != 200 {
		t.Fatalf("destructive after six minutes: %d %s", x.Code, x.Raw)
	}
	if x := f.rest("POST", actionPath("auth.recovery_regenerate"), `{}`, c); x.Code != 403 || x.errCode() != "mfa_required" {
		t.Fatalf("a sign-in change after six minutes: %d %s", x.Code, x.Raw)
	}
	f.clk.Add(31 * time.Second) // a code of a new time step
	if _, err := f.as.Reauth(t.Context(), session, auth.TOTPCode(f.seed, auth.TOTPCounter(f.clk.Now()))); err != nil {
		t.Fatal(err)
	}
	if x := f.rest("POST", actionPath("auth.recovery_regenerate"), `{}`, c); x.Code != 200 {
		t.Fatalf("a sign-in change after a new code: %d %s", x.Code, x.Raw)
	}
	for _, tok := range []string{"token read", "token write", "token admin"} {
		for _, n := range []string{"t.sensitive", "t.destroy", "auth.recovery_regenerate"} {
			if x := f.rest("POST", actionPath(n), `{}`, restCred{token: f.tokens[tok], headers: named.headers}); x.Code != 403 {
				t.Errorf("%s as %s: %d %s", n, tok, x.Code, x.Raw)
			}
		}
	}
	// An expired session gives nothing.
	f.clk.Add(auth.SessionAbsolute)
	for _, n := range []string{"t.sensitive", "t.destroy"} {
		if x := f.rest("POST", actionPath(n), `{}`, named); x.Code != 401 {
			t.Errorf("%s with an expired session: %d %s", n, x.Code, x.Raw)
		}
	}
}
