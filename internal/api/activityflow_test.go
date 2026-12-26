package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// activityOf runs activity.recent over the flow's own store and clock.
func (f *flow) activityOf() deploy.ActivityRecentOut {
	f.t.Helper()
	reg := actions.New(f.aud, slog.New(slog.NewTextHandler(io.Discard, nil)))
	deploy.RegisterActivityRecent(reg, deploy.ActivityDeps{DB: f.st, Now: f.clk.Now})
	res, err := reg.Invoke(context.Background(), actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, f.clk.Now().Add(time.Hour)), "activity.recent", json.RawMessage(`{}`), actions.Options{})
	if err != nil {
		f.t.Fatal(err)
	}
	return res.Out.(deploy.ActivityRecentOut)
}

func activityKinds(o deploy.ActivityRecentOut) string {
	var k []string
	for _, it := range o.Items {
		k = append(k, it.Kind)
	}
	return strings.Join(k, ",")
}

// A correct password followed by a wrong code writes auth.login_password ok and
// auth.login denied, and never shows "signed in" (plan 0016 R1). A correct password and a
// correct code show one "signed in" and no incomplete sign-in.
func TestRealSignInStepsInTheActivityList(t *testing.T) {
	f := newFlow(t)
	if err := audit.EnsureLoginSplit(context.Background(), f.st); err != nil { // as the server does at start
		t.Fatal(err)
	}
	f.setup()

	c := f.client("198.51.100.7")
	if r := c.do("POST", "/api/v1/auth/login", map[string]string{"username": "admin", "password": testPassword}); r.Code != 200 {
		t.Fatalf("login: %d %s", r.Code, r.Raw)
	}
	if r := c.do("POST", "/api/v1/auth/2fa", map[string]string{"code": "000000"}); r.Code != 401 {
		t.Fatalf("wrong code: %d %s", r.Code, r.Raw)
	}
	var pwOK, loginDenied, loginOK int
	f.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'auth.login_password' AND phase = 'outcome' AND result = 'ok'`).Scan(&pwOK)
	f.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'auth.login' AND phase = 'denied'`).Scan(&loginDenied)
	f.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'auth.login' AND phase = 'outcome' AND result = 'ok'`).Scan(&loginOK)
	if pwOK != 1 || loginDenied != 1 || loginOK != 0 {
		t.Fatalf("password ok %d, 2FA denied %d, 2FA ok %d", pwOK, loginDenied, loginOK)
	}
	out := f.activityOf()
	if got := activityKinds(out); got != "sign_in_refused" {
		t.Fatalf("while the code may still be typed: %s", got)
	}
	f.clk.Add(auth.PendingTTL + time.Second)
	out = f.activityOf()
	if got := activityKinds(out); !strings.Contains(got, "sign_in_incomplete") || strings.Contains(got, "signed_in") || strings.Contains(got, "sign_in_step_old") {
		t.Fatalf("after the lifetime: %s", got)
	}

	// A full sign-in.
	f2 := newFlow(t)
	if err := audit.EnsureLoginSplit(context.Background(), f2.st); err != nil {
		t.Fatal(err)
	}
	f2.setup()
	_, r := f2.signIn("198.51.100.8")
	if r.Code != 200 {
		t.Fatalf("2fa: %d %s", r.Code, r.Raw)
	}
	f2.clk.Add(auth.PendingTTL + time.Minute)
	out = f2.activityOf()
	if got := activityKinds(out); got != "signed_in" || out.Items[0].By != "you" {
		t.Fatalf("a finished sign-in: %s", got)
	}
}
