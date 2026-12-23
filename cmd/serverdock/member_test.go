package main

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0039 C: "a signed-in user" no longer means the admin.
func TestAMemberIsNotPrivilegedAboutBackups(t *testing.T) {
	fresh := time.Now().Add(time.Hour)
	for who, c := range map[string]struct {
		a    actions.Actor
		want bool
	}{
		"admin session":   {actions.UserSessionActor("1", "s", actions.RoleAdmin, actions.ScopeAdmin, fresh), true},
		"admin token":     {actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin), true},
		"member session":  {actions.UserSessionActor("2", "s", actions.RoleMember, actions.ScopeWrite, fresh), false},
		"member token":    {actions.TokenActor("t", actions.RoleMember, actions.ScopeWrite), false},
		"admin read only": {actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead), false},
	} {
		if got := privileged(c.a); got != c.want {
			t.Errorf("%s: %v", who, got)
		}
	}
}

func TestStatusDoesNotCountAMemberAsTheAdmin(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.W.Exec(`INSERT INTO users(username, scope, created_at, password_hash, totp_confirmed_at) VALUES ('mo', 'write', 1, 'x', 1)`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	db, err := statusDatabase(dir, time.Time{})
	if err != nil || db.AdminSetUp {
		t.Errorf("%+v %v", db, err)
	}
}

// Plan 0039 C: the reset names everyone above its prompt, and in the result with --yes.
func TestAdminResetNamesThePeopleItRemoves(t *testing.T) {
	a := seedAdmin(t)
	ctx := context.Background()
	s, err := store.Open(ctx, a.data)
	if err != nil {
		t.Fatal(err)
	}
	s.W.Exec(`INSERT INTO users(username, scope, created_at, password_hash, totp_confirmed_at) VALUES ('mo', 'write', 1, 'x', 1)`)
	s.W.Exec(`INSERT INTO member_invites(username, token_hash, expires_at, invited_by, created_at) VALUES ('zed', x'09', 9999999999, ?, 1)`, a.userID)
	s.Close()

	var out, errb bytes.Buffer
	code := adminReset([]string{"reset", "--data", a.data}, strings.NewReader("no\n"), true, os.Geteuid(), &out, &errb)
	list := "These people will be removed: admin (admin), mo (member).\nSet up the first administrator again with the new setup token, then invite the others."
	if i := strings.Index(out.String(), list); code != 1 || i < 0 || i > strings.Index(out.String(), "Type reset") {
		t.Fatalf("%d %s %s", code, out.String(), errb.String())
	}
	if code, o, e := runReset(t, a.data, "--yes"); code != 0 || !strings.Contains(o, "people removed: admin (admin), mo (member)") {
		t.Fatalf("%d %s %s", code, o, e)
	}
	if n := dbCount(t, a.data, `SELECT count(*) FROM users WHERE removed_at IS NULL`); n != 0 {
		t.Errorf("%d people left", n)
	}
	if n := dbCount(t, a.data, `SELECT count(*) FROM member_invites`); n != 0 {
		t.Errorf("%d invitations left", n)
	}
}
