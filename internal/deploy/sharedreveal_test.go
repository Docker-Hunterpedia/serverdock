package deploy

import (
	"context"
	"encoding/base32"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
)

// Plan 0051 D11, with the real code check: a wrong or used code gives no value and counts,
// only a signed-in administrator reveals, and the log holds the act and no value.
func TestSharedRevealWithRealCodes(t *testing.T) {
	const canary = "canary-shared-value-1"
	g := newSvcRig(t)
	open(t, g.r)
	box := testBox(t, 7)
	ctx := context.Background()
	as := auth.NewStore(g.st, box, auth.NewHasher(), auth.Options{})
	RegisterEnvActions(g.reg, EnvDeps{DB: g.st, Box: box, Now: g.clk.Now, Codes: as, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	g.create("p", "web", nil)
	if _, err := as.PrepareSetup(ctx); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(g.st.Dir, auth.SetupTokenFile))
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(string(raw))
	enroll, err := as.SetupEnroll(ctx, token, "admin")
	if err != nil {
		t.Fatal(err)
	}
	seed, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(enroll.Secret)
	if err != nil {
		t.Fatal(err)
	}
	counter := auth.TOTPCounter(time.Now())
	done, err := as.SetupComplete(ctx, auth.SetupComplete{Token: token, EnrollmentID: enroll.EnrollmentID, Username: "admin", Password: "correct horse battery staple",
		Code: auth.TOTPCode(seed, counter-1), IPKey: "203.0.113.5", UserAgent: "t", HostKind: "ip"})
	if err != nil {
		t.Fatal(err)
	}
	user := fmt.Sprint(done.UserID)
	admin := actions.UserSessionActor(user, done.Session.PublicID, actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	if _, err := callAs[VariablesSetOut](g, admin, "projects.variables_set", m{"project": "p", "scope": "project", "base_version": 0, "set": []m{{"name": "PW", "value": canary}}}); err != nil {
		t.Fatal(err)
	}
	reveal := func(a actions.Actor, code string) (string, error) {
		out, err := callAs[VariablesRevealOut](g, a, "projects.variables_reveal", m{"project": "p", "scope": "project", "code": code})
		return fmt.Sprintf("%+v", out), err
	}
	refused := func(who string, a actions.Actor, code string) {
		t.Helper()
		out, err := reveal(a, code)
		if err == nil || strings.Contains(out+err.Error(), canary) {
			t.Errorf("%s: %s %v", who, out, err)
		}
	}
	good := auth.TOTPCode(seed, counter)
	stale := actions.UserSessionActor(user, done.Session.PublicID, actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute))
	for who, a := range map[string]actions.Actor{
		"an admin token": adminTok, "a write token": writeTok, "a member": actions.UserSessionActor(user, done.Session.PublicID, actions.RoleMember, actions.ScopeWrite, time.Now().Add(time.Hour)),
		"a session without a fresh code": stale,
	} {
		refused(who, a, good)
	}
	refused("a wrong code", admin, "000000")
	var failures int
	if err := g.st.R.QueryRow(`SELECT reauth_failures FROM sessions`).Scan(&failures); err != nil || failures != 1 {
		t.Errorf("a wrong code was not counted: %d %v", failures, err)
	}
	if out, err := reveal(admin, good); err != nil || !strings.Contains(out, canary) {
		t.Fatalf("a good code: %v", err)
	}
	refused("the same code again", admin, good)
	var rows, leaked int
	if err := g.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'projects.variables_reveal' AND (phase = 'intent' AND target = 'p#project' OR phase = 'outcome' AND result = 'ok')`).Scan(&rows); err != nil || rows < 2 {
		t.Errorf("intent and outcome: %d %v", rows, err)
	}
	if err := g.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE instr(args_json || error || target, ?) > 0 OR instr(args_json, ?) > 0`, canary, good).Scan(&leaked); err != nil || leaked != 0 {
		t.Errorf("%d rows hold the value or the code (%v)", leaked, err)
	}
	// Without a log there is no value.
	mustExec(t, g.st, `CREATE TRIGGER no_audit BEFORE INSERT ON audit_log BEGIN SELECT RAISE(ABORT, 'no log'); END`)
	refused("an unwritable log", admin, auth.TOTPCode(seed, counter+1))
}
