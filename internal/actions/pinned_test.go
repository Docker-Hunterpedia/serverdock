package actions

import (
	"errors"
	"testing"
	"time"
)

// Who may run the reads of plan 0042, as plan 0039 judges an actor.
func TestPinnedReadScopes(t *testing.T) {
	e := newEnv(t)
	for name, p := range pinnedReads {
		d := Def[in, string]{Risk: RiskRead, Scope: p.scope, Sensitive: p.sensitive}
		if p.sensitive { // a sensitive action names what it is about
			d.Target = func(i in) string { return i.Name }
		}
		e.add(name, d)
	}
	may := func(a Actor, name string) bool {
		t.Helper()
		_, err := e.reg.Invoke(ctx, a, name, raw("web"), Options{})
		if err != nil && !errors.Is(err, ErrDenied) {
			t.Fatalf("%s: %v", name, err)
		}
		return err == nil
	}
	admin := []string{"backups.targets", "databases.upgrade_check", "terminal.list", "explorer.tables"}
	read := []string{"volumes.list", "volumes.backups"}
	// Plan 0047: rows and keys are sensitive, so only a person with a fresh second factor.
	secret := []string{"explorer.rows", "explorer.keys", "explorer.key"}
	for _, n := range secret {
		if !may(UserActor("u", RoleAdmin, ScopeAdmin, e.fresh()), n) {
			t.Errorf("an admin with a fresh code, %s: refused", n)
		}
		for who, a := range map[string]Actor{
			"an admin without a fresh code": UserActor("u", RoleAdmin, ScopeAdmin, time.Time{}),
			"an admin token":                TokenActor("t", RoleAdmin, ScopeAdmin),
			"an AI client":                  MCPActor("t", RoleAdmin),
			"a member":                      UserActor("m", RoleMember, ScopeWrite, e.fresh()),
		} {
			if may(a, n) {
				t.Errorf("%s ran %s", who, n)
			}
		}
	}
	if len(pinnedReads) != len(admin)+len(read)+len(secret) {
		t.Fatalf("pinned: %v", pinnedReads)
	}
	for _, c := range []struct {
		who         string
		actor       Actor
		admin, read bool
	}{
		{"an admin", UserActor("u", RoleAdmin, ScopeAdmin, e.fresh()), true, true},
		{"an admin token", TokenActor("t", RoleAdmin, ScopeAdmin), true, true},
		{"a write token", TokenActor("t", RoleAdmin, ScopeWrite), false, true},
		{"a read token", TokenActor("t", RoleAdmin, ScopeRead), false, true},
		{"an AI client", MCPActor("t", RoleAdmin), false, true},
		{"a member", UserActor("m", RoleMember, ScopeWrite, e.fresh()), false, false},
		{"a member's token", TokenActor("t", RoleMember, ScopeWrite), false, false},
		{"a member's AI client", MCPActor("t", RoleMember), false, false},
	} {
		for _, n := range admin {
			if got := may(c.actor, n); got != c.admin {
				t.Errorf("%s, %s: %v", c.who, n, got)
			}
		}
		for _, n := range read {
			if got := may(c.actor, n); got != c.read {
				t.Errorf("%s, %s: %v", c.who, n, got)
			}
		}
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("backups.targets was registered with read scope")
			}
		}()
		e2 := newEnv(t)
		e2.add("backups.targets", Def[in, string]{Risk: RiskRead, Scope: ScopeRead})
	}()
}
