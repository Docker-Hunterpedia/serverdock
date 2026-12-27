package actions

import (
	"errors"
	"testing"
	"time"
)

// ADR 0052: the two-factor step of the sign-in counts for the whole session, and only an action
// that changes how one signs in asks for a recent code.

func TestSessionAndRecentCode(t *testing.T) {
	e := newEnv(t)
	sessionEnd := e.clk.Now().Add(7 * 24 * time.Hour)
	codeEnd := e.clk.Now().Add(5 * time.Minute)

	for name, risk := range map[string]Risk{"thing.sensitive": RiskMutate, "thing.destroy": RiskDestructive} {
		e.add(name, Def[in, string]{Risk: risk, Scope: ScopeAdmin, Sensitive: risk == RiskMutate, Target: func(i in) string { return i.Name }})
	}
	for name, p := range pinnedRecentCode {
		e.add(name, pinnedDef(p.risk, p))
	}
	admin := UserSessionActor("u", "s", RoleAdmin, ScopeAdmin, sessionEnd).WithCode(codeEnd)

	run := func(a Actor, name string) error {
		_, err := e.reg.Invoke(ctx, a, name, raw("web"), Options{Confirm: "web"})
		return err
	}
	asksForCode := func(err error) bool {
		var de *DeniedError
		return errors.As(err, &de) && de.Code == "mfa_required"
	}

	for name := range pinnedRecentCode {
		if err := run(admin, name); err != nil {
			t.Errorf("%s with a recent code: %v", name, err)
		}
		if err := run(UserActor("u", RoleAdmin, ScopeAdmin, sessionEnd), name); !asksForCode(err) {
			t.Errorf("%s without any code: %v", name, err)
		}
	}

	e.clk.Add(6 * time.Minute)
	for _, n := range []string{"thing.sensitive", "thing.destroy"} {
		if err := run(admin, n); err != nil {
			t.Errorf("%s six minutes after sign-in: %v", n, err)
		}
	}
	for name := range pinnedRecentCode {
		if err := run(admin, name); !asksForCode(err) {
			t.Errorf("%s six minutes after the code: %v", name, err)
		}
		if err := run(admin.WithCode(e.clk.Now().Add(5*time.Minute)), name); err != nil {
			t.Errorf("%s after a new code: %v", name, err)
		}
	}
	// The typed name is still asked.
	if _, err := e.reg.Invoke(ctx, admin, "thing.destroy", raw("web"), Options{}); err == nil {
		t.Error("a destructive action ran without the typed name")
	}
	// Nobody but a session gets this far, code or not.
	for who, a := range map[string]Actor{
		"token":   TokenActor("t", RoleAdmin, ScopeAdmin).WithCode(sessionEnd),
		"mcp":     MCPActor("t", RoleAdmin).WithCode(sessionEnd),
		"webhook": WebhookActor("h", "web").WithCode(sessionEnd),
		"nobody":  {},
	} {
		for _, n := range []string{"thing.sensitive", "thing.destroy", "auth.password_change"} {
			if err := run(a, n); !errors.Is(err, ErrDenied) {
				t.Errorf("%s ran %s: %v", who, n, err)
			}
		}
	}
	// An ended session gives nothing.
	e.clk.Add(8 * 24 * time.Hour)
	for _, n := range []string{"thing.sensitive", "thing.destroy"} {
		if err := run(admin, n); !asksForCode(err) {
			t.Errorf("%s after the session ended: %v", n, err)
		}
	}
}

func TestRecentCodeIsPinned(t *testing.T) {
	for name, p := range pinnedRecentCode {
		bad := pinnedDef(p.risk, p)
		bad.RecentCode = false
		mustNotRegister(t, name+" without the recent code", name, bad)
	}
	bad := pinnedDef(RiskMutate, handOver)
	mustNotRegister(t, "a recent code on an action that is not pinned to it", "thing.sensitive", bad)
}

// A job never carries a recent code, only how long the session's two-factor counts.
func TestJobBlobHasNoRecentCode(t *testing.T) {
	e := newEnv(t)
	end := time.Unix(e.clk.Now().Unix(), 0).UTC().Add(7 * 24 * time.Hour)
	inv := e.reg.SystemInvoker()
	a, err := inv.ActorFromJob(UserSessionActor("1", "s", RoleAdmin, ScopeAdmin, end).WithCode(end).JobBlob())
	if err != nil {
		t.Fatal(err)
	}
	if !a.TwoFactorUntil().Equal(end) || !a.CodeUntil().IsZero() {
		t.Errorf("job actor: two-factor %v, code %v", a.TwoFactorUntil(), a.CodeUntil())
	}
}
