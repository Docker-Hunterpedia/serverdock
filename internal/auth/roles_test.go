package auth

import (
	"context"
	"database/sql"
	"strconv"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Plan 0039 C: users.scope is the role, read from the database on each request and each job.

// member inserts a person with scope 'write' who can sign in, and gives him a session.
func (e *env) member(name string) (id int64, sessionSecret string) {
	e.t.Helper()
	res, err := e.st.W.Exec(`INSERT INTO users(username, scope, created_at, password_hash, totp_confirmed_at) VALUES (?, 'write', 1, 'x', 1)`, name)
	if err != nil {
		e.t.Fatal(err)
	}
	id, _ = res.LastInsertId()
	if err := e.s.write(ctx, func(tx *sql.Tx) error {
		var err error
		sessionSecret, _, err = e.s.createSession(ctx, tx, id, "203.0.113.6", "t", "{}", nil)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return id, sessionSecret
}

// A member neither closes setup nor stands in for the admin.
func TestAMemberIsNotTheAdmin(t *testing.T) {
	e := newEnv(t)
	e.member("mo")
	if ok, err := e.s.AdminExists(ctx); err != nil || ok {
		t.Fatalf("a member counts as the admin: %v %v", ok, err)
	}
	if info, err := e.s.PrepareSetup(ctx); err != nil || info == nil {
		t.Errorf("setup is closed by a member: %v %v", info, err)
	}
}

func TestSessionsAndTokensCarryTheRoleAsItIsNow(t *testing.T) {
	a := newAEnv(t)
	id, secret := a.member("mo")
	sess, err := a.s.LookupSession(ctx, secret)
	if err != nil || sess.Role != actions.RoleMember {
		t.Fatalf("%+v %v", sess, err)
	}
	own, err := a.s.LookupSession(ctx, a.secret)
	if err != nil || own.Role != actions.RoleAdmin {
		t.Fatalf("%+v %v", own, err)
	}
	tok, _, err := a.s.CreateToken(ctx, id, "t", "write", 30, false)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := a.s.VerifyToken(ctx, tok); err != nil || c.Role != actions.RoleMember || c.Scope != "write" {
		t.Errorf("%+v %v", c, err)
	}
	a.st.W.Exec(`UPDATE users SET scope = 'admin' WHERE id = ?`, id)
	if c, err := a.s.VerifyToken(ctx, tok); err != nil || c.Role != actions.RoleAdmin {
		t.Errorf("after a promotion: %+v %v", c, err)
	}
}

func TestAQueuedJobRunsWithTheRoleAsItIsNow(t *testing.T) {
	a := newAEnv(t)
	later := a.clk.Now().Add(time.Minute)
	tok := a.createToken("admin", 30)
	// The actor as a job blob rebuilds it: no role.
	refresh := func(x actions.Actor) actions.Actor {
		t.Helper()
		got, err := a.s.RefreshJobActor(context.Background(), x, later)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	uid := strconv.FormatInt(a.uid, 10)
	user := actions.UserSessionActor(uid, a.public, actions.RoleAdmin, actions.ScopeAdmin, time.Time{})
	token := actions.TokenActor(strconv.FormatInt(tok.ID, 10), actions.RoleAdmin, actions.ScopeAdmin)
	for _, x := range []actions.Actor{user, token} {
		if got := refresh(x); got.Role() != actions.RoleAdmin || got.Scope() != actions.ScopeAdmin {
			t.Errorf("%s: %v %v", x.Kind(), got.Role(), got.Scope())
		}
	}
	a.st.W.Exec(`UPDATE users SET scope = 'write' WHERE id = ?`, a.uid)
	for _, x := range []actions.Actor{user, token} {
		if got := refresh(x); got.Role() != actions.RoleMember || got.Scope() != actions.ScopeWrite {
			t.Errorf("%s after a demotion: %v %v", x.Kind(), got.Role(), got.Scope())
		}
	}
}

// Only an administrator's new authenticator feeds the panel domain's checklist.
func TestAMembersReenrolmentIsNotReported(t *testing.T) {
	a := newAEnv(t)
	id, secret := a.member("mo")
	begun := 0
	reg := actions.New(a.sink, nil, actions.WithClock(a.clk.Now))
	RegisterAuthActions(reg, a.s, ActionDeps{Hasher: a.s.hasher, OnReenrollBegun: func(context.Context, string) { begun++ }})
	sess, err := a.s.LookupSession(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}
	who := actions.UserSessionActor(strconv.FormatInt(id, 10), sess.PublicID, actions.RoleMember, actions.ScopeWrite, sess.AbsExpiresAt).WithCode(sess.MFAFreshUntil)
	if _, err := reg.Invoke(ctx, who, "auth.totp_reenroll_begin", []byte(`{}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
	if begun != 0 {
		t.Errorf("a member's enrolment was reported")
	}
}
