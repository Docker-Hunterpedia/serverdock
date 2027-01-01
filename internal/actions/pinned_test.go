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
		e.add(name, pinnedDef(RiskRead, p))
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
	// Plan 0047: the list of terminals and a database's tables are for a signed-in admin only.
	session := []string{"terminal.list", "explorer.tables", "databases.health", "host.jobs_status", "host.services", "host.logs_follow", "host.server_settings", "host.ssh_keys", "host.ssh_wait", "host.ssh_signins", "host.check", "loads.get", "host.firewall", "state.restore_sources", "state.restore_status"}
	read := []string{"volumes.list", "volumes.backups"}
	// Plan 0047: rows and keys are sensitive, so only a person with a fresh second factor.
	secret := []string{"explorer.rows", "explorer.keys", "explorer.key", "host.logs", "projects.variables_reveal", "databases.health_texts"}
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
	if len(pinnedReads) != len(admin)+len(session)+len(read)+len(secret) {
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
		for _, n := range session {
			if got := may(c.actor, n); got != (c.who == "an admin") {
				t.Errorf("%s, %s: %v", c.who, n, got)
			}
		}
		for _, n := range read {
			if got := may(c.actor, n); got != c.read {
				t.Errorf("%s, %s: %v", c.who, n, got)
			}
		}
	}
	mustNotRegister(t, "backups.targets with read scope", "backups.targets", Def[in, string]{Risk: RiskRead, Scope: ScopeRead})
}

func pinnedDef(risk Risk, p pinned) Def[in, string] {
	d := Def[in, string]{Risk: risk, Scope: p.scope, Sensitive: p.sensitive, SessionOnly: p.sessionOnly, AuditRead: p.auditRead, OwnCode: p.ownCode, MergeAudit: p.mergeAudit, RecentCode: p.recentCode}
	if p.sensitive || risk != RiskRead { // such an action names what it is about
		d.Target = func(i in) string { return i.Name }
	}
	return d
}

func mustNotRegister(t *testing.T, what, name string, d Def[in, string]) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("registered: %s", what)
		}
	}()
	newEnv(t).add(name, d)
}

// The actions of plan 0047 that change something: only a signed-in admin, and a track that
// forgets a field is refused at registration.
func TestPinnedChanges(t *testing.T) {
	e := newEnv(t)
	for name, p := range pinnedChanges {
		d := pinnedDef(p.risk, p)
		e.add(name, d)
		for who, c := range map[string]struct {
			a    Actor
			want bool
		}{
			"an admin with a fresh code": {UserActor("u", RoleAdmin, ScopeAdmin, e.fresh()), true},
			"an admin token":             {TokenActor("t", RoleAdmin, ScopeAdmin), false},
			"an AI client":               {MCPActor("t", RoleAdmin), false},
			"a member":                   {UserActor("m", RoleMember, ScopeWrite, e.fresh()), false},
		} {
			_, err := e.reg.Invoke(ctx, c.a, name, raw("web"), Options{Confirm: "web"})
			if err != nil && !errors.Is(err, ErrDenied) {
				t.Fatalf("%s, %s: %v", name, who, err)
			}
			if (err == nil) != c.want {
				t.Errorf("%s, %s: %v", name, who, err)
			}
		}
		// The window is asked for unless the action takes a code of its own.
		_, err := e.reg.Invoke(ctx, UserActor("u", RoleAdmin, ScopeAdmin, time.Time{}), name, raw("web"), Options{Confirm: "web"})
		// A sensitive action asks for the session's two-factor whatever else it takes.
		if want := !p.sensitive && (p.ownCode || p.risk != RiskDestructive); (err == nil) != want {
			t.Errorf("%s with no fresh code: %v", name, err)
		}
		if other := pinnedDef(p.risk, p); p.risk == RiskDestructive {
			other.OwnCode, other.Target = true, func(i in) string { return i.Name }
			mustNotRegister(t, "a code of its own for an action that is not pinned to one", "thing.destroy", other)
		}
		for what, change := range map[string]func(*Def[in, string]){
			"a code of its own": func(d *Def[in, string]) { d.OwnCode = !d.OwnCode },
			"session only":      func(d *Def[in, string]) { d.SessionOnly = false },
			"sensitivity":       func(d *Def[in, string]) { d.Sensitive = !d.Sensitive },
			"a lower scope":     func(d *Def[in, string]) { d.Scope = ScopeWrite },
			"another risk": func(d *Def[in, string]) {
				if d.Risk == RiskMutate {
					d.Risk = RiskDestructive
				} else {
					d.Risk = RiskMutate
				}
			},
		} {
			bad := pinnedDef(p.risk, p)
			bad.Target = func(i in) string { return i.Name }
			change(&bad)
			mustNotRegister(t, name+" without "+what, name, bad)
		}
	}
	for name, p := range pinnedReads {
		bad := pinnedDef(RiskRead, p)
		bad.SessionOnly = !bad.SessionOnly
		mustNotRegister(t, name+" with another session-only", name, bad)
	}
}

// A merged change is open to members and tokens with write scope, and only the named action
// may merge its audit rows (plan 0051 D12).
func TestPinnedMerged(t *testing.T) {
	e := newEnv(t)
	for name, p := range pinnedMerged {
		e.add(name, pinnedDef(p.risk, p))
		for who, a := range map[string]Actor{"a member": UserActor("m", RoleMember, ScopeWrite, e.fresh()), "an admin token": TokenActor("t", RoleAdmin, ScopeAdmin)} {
			if _, err := e.reg.Invoke(ctx, a, name, raw("web"), Options{}); err != nil && !errors.Is(err, ErrDenied) {
				t.Errorf("%s, %s: %v", name, who, err)
			}
		}
	}
	mustNotRegister(t, "merged audit rows for an action that is not pinned", "thing.change", Def[in, string]{Risk: RiskMutate, Scope: ScopeWrite, MergeAudit: true, Target: func(i in) string { return i.Name }})
}
