package main

import (
	"context"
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
