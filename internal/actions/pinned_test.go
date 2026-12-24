package actions

import (
	"errors"
	"testing"
)

// Who may run the reads of plan 0042, as plan 0039 judges an actor.
func TestPinnedReadScopes(t *testing.T) {
	e := newEnv(t)
	for name, scope := range pinnedReads {
		e.add(name, Def[in, string]{Risk: RiskRead, Scope: scope})
	}
	may := func(a Actor, name string) bool {
		t.Helper()
		_, err := e.reg.Invoke(ctx, a, name, raw("web"), Options{})
		if err != nil && !errors.Is(err, ErrDenied) {
			t.Fatalf("%s: %v", name, err)
		}
		return err == nil
	}
	admin := []string{"backups.targets", "databases.upgrade_check"}
	read := []string{"volumes.list", "volumes.backups"}
	if len(pinnedReads) != len(admin)+len(read) {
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
