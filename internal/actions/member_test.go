package actions

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// The golden file is the second place the member lists are written down, so that a change to
// what a member may run is always seen in a review. The comparison with the server's registry
// is in internal/api (TestMemberListAgainstTheRegistry), which can build it.
func TestMemberListMatchesItsGoldenFile(t *testing.T) {
	want, err := os.ReadFile("testdata/member.golden")
	if err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	apps, own := MemberActions()
	for _, n := range apps {
		got.WriteString("app " + n + "\n")
		if memberOwnAccount[n] {
			t.Errorf("%s is in both lists", n)
		}
	}
	for _, n := range own {
		got.WriteString("own " + n + "\n")
	}
	if got.String() != string(want) {
		t.Errorf("member.go and testdata/member.golden differ; member.go has:\n%s", got.String())
	}
}

// A member is refused every action that nobody added to the list.
func TestANewActionIsRefusedToMembers(t *testing.T) {
	e := newEnv(t)
	for _, name := range []string{"t.read", "t.mutate", "t.session", "t.sensitive", "t.destroy"} {
		if MemberMay(name) {
			t.Fatalf("%s is listed", name)
		}
		for who, a := range map[string]Actor{
			"session": UserActor("u", RoleMember, ScopeAdmin, e.fresh()),
			"token":   TokenActor("t", RoleMember, ScopeAdmin),
			"mcp":     MCPActor("m", RoleMember),
		} {
			_, err := e.reg.Invoke(ctx, a, name, raw("web"), Options{Confirm: "app:web"})
			var d *DeniedError
			if !errors.As(err, &d) {
				t.Errorf("%s by a member's %s: %v", name, who, err)
			}
		}
	}
}

// The two groups behave differently: an app action still needs its scope, at most write, so a
// name of admin scope listed by mistake gives nothing; for an own-account action the list takes
// the place of a member's session's scope check, and only a session's.
func TestMemberGroups(t *testing.T) {
	e := newEnv(t)
	e.add("t.own", Def[in, string]{Risk: RiskMutate, Scope: ScopeAdmin, Sensitive: true, Target: target})
	e.add("t.wrong", Def[in, string]{Risk: RiskRead, Scope: ScopeAdmin})
	memberApps["t.wrong"], memberApps["t.mutate"], memberOwnAccount["t.own"] = true, true, true
	t.Cleanup(func() {
		delete(memberApps, "t.wrong")
		delete(memberApps, "t.mutate")
		delete(memberOwnAccount, "t.own")
	})
	allowed := func(a Actor, name string) bool {
		t.Helper()
		_, err := e.reg.Invoke(ctx, a, name, raw("web"), Options{})
		if err != nil && !errors.Is(err, ErrDenied) {
			t.Fatalf("%s: %v", name, err)
		}
		return err == nil
	}
	// Even an actor built with admin scope gets no more than write as a member.
	member := UserActor("u", RoleMember, ScopeAdmin, e.fresh())
	stale := UserActor("u", RoleMember, ScopeWrite, e.clk.Now().Add(-time.Minute))
	for _, c := range []struct {
		name   string
		actor  Actor
		action string
		want   bool
	}{
		{"admin-scope app action", member, "t.wrong", false},
		{"write app action", member, "t.mutate", true},
		{"read-scope token, write app action", TokenActor("t", RoleMember, ScopeRead), "t.mutate", false},
		{"write token, write app action", TokenActor("t", RoleMember, ScopeWrite), "t.mutate", true},
		{"own account, session", member, "t.own", true},
		{"own account, write-scope session", UserActor("u", RoleMember, ScopeWrite, e.fresh()), "t.own", true},
		{"own account still needs fresh two-factor", stale, "t.own", false},
		{"own account, token", TokenActor("t", RoleMember, ScopeAdmin), "t.own", false},
		{"own account, MCP", MCPActor("m", RoleMember), "t.own", false},
		{"an admin with write scope is not helped by the list", UserActor("u", RoleAdmin, ScopeWrite, e.fresh()), "t.own", false},
	} {
		if got := allowed(c.actor, c.action); got != c.want {
			t.Errorf("%s: allowed %v", c.name, got)
		}
	}
}

// An actor without a role is refused everything: every constructor, and a job's actor that
// never went through auth.Store.RefreshJobActor.
func TestAnActorWithoutARoleIsRefused(t *testing.T) {
	e := newEnv(t)
	inv := e.reg.SystemInvoker()
	actors := map[string]Actor{}
	for _, role := range []Role{0, RoleMember + 1, -1} {
		for _, a := range []Actor{
			UserActor("u", role, ScopeAdmin, e.fresh()),
			UserSessionActor("u", "pub", role, ScopeAdmin, e.fresh()),
			TokenActor("t", role, ScopeAdmin),
			MCPActor("m", role),
		} {
			if a != (Actor{}) {
				t.Fatalf("role %d made %+v", role, a)
			}
		}
	}
	actors["empty"] = UserSessionActor("u", "pub", 0, ScopeAdmin, e.fresh())
	for name, blob := range map[string]string{
		"job user":  UserSessionActor("1", "pub", RoleAdmin, ScopeAdmin, e.fresh()).JobBlob(),
		"job token": TokenActor("2", RoleAdmin, ScopeAdmin).JobBlob(),
		"job mcp":   MCPActor("3", RoleAdmin).JobBlob(),
	} {
		a, err := inv.ActorFromJob(blob)
		if err != nil || a.Role() != 0 || a.Admin() {
			t.Fatalf("%s: %+v %v", name, a, err)
		}
		actors[name] = a
	}
	for name, a := range actors {
		for _, action := range []string{"t.read", "t.mutate"} {
			if _, err := inv.InvokeAs(context.Background(), a, action, raw("web"), Options{}); !errors.Is(err, ErrDenied) {
				t.Errorf("%s ran %s: %v", name, action, err)
			}
		}
	}
}

func TestActorAdmin(t *testing.T) {
	until := time.Now()
	for name, c := range map[string]struct {
		actor Actor
		want  bool
	}{
		"admin session":     {UserActor("1", RoleAdmin, ScopeAdmin, until), true},
		"member session":    {UserActor("1", RoleMember, ScopeAdmin, until), false},
		"admin token":       {TokenActor("1", RoleAdmin, ScopeAdmin), true},
		"admin write token": {TokenActor("1", RoleAdmin, ScopeWrite), false},
		"member token":      {TokenActor("1", RoleMember, ScopeAdmin), false},
		"mcp":               {MCPActor("1", RoleAdmin), false},
		"webhook":           {WebhookActor("h", "p/s"), false},
		"nobody":            {Actor{}, false},
	} {
		if got := c.actor.Admin(); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Plan 0043: none of its actions is a member's, when its tracks register them.
func TestAppShapeActionsAreNotForMembers(t *testing.T) {
	for _, name := range []string{"services.set_processes", "services.set_static", "ports.list", "ports.set", "ports.close", "ports.confirm",
		"ports.activity", "databases.open_access", "databases.close_access", "databases.access_ca"} {
		if MemberMay(name) {
			t.Errorf("%s is listed", name)
		}
	}
}
