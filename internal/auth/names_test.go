package auth

import (
	"testing"
	"time"
)

// Plan 0039 C: ids in records become names when they are read, and an id never means two people.

func TestSetupAfterAResetMakesANewRow(t *testing.T) {
	a := newAEnv(t)
	member, _ := a.member("mo")
	if _, err := a.s.AdminReset(ctx, false); err != nil {
		t.Fatal(err)
	}
	// Even a member's row that lost its password, and the removed ones, are never taken over.
	if _, err := a.st.W.Exec(`INSERT INTO users(username, scope, created_at) VALUES ('bare', 'write', 1)`); err != nil {
		t.Fatal(err)
	}
	token, er, seed := a.enrolled()
	res, err := a.s.SetupComplete(ctx, a.completion(token, er, seed))
	if err != nil {
		t.Fatal(err)
	}
	if res.UserID == a.uid || res.UserID == member || a.count(`SELECT count(*) FROM users WHERE username = 'bare' AND password_hash IS NULL`) != 1 {
		t.Errorf("the new admin took row %d", res.UserID)
	}
}

// An install reset just before the upgrade: the admin's row, without a password, is reused.
func TestSetupReusesAnAdminRowResetBeforeTheUpgrade(t *testing.T) {
	a := newAEnv(t)
	a.st.W.Exec(`UPDATE users SET password_hash = NULL, totp_seed = NULL, totp_confirmed_at = NULL`)
	token, er, seed := a.enrolled()
	res, err := a.s.SetupComplete(ctx, a.completion(token, er, seed))
	if err != nil || res.UserID != a.uid {
		t.Errorf("%d %v", res.UserID, err)
	}
}

func TestActorNames(t *testing.T) {
	a := newAEnv(t)
	a.st.W.Exec(`INSERT INTO users(id, username, created_at, removed_at, removed_name) VALUES (7, 'removed:7', 1, 1, 'bob')`)
	a.createToken("read", 30)
	names := ActorNames(ctx, a.st.R)
	for _, c := range [][3]string{
		{"user", "1", "admin"}, {"user", "user:1", "admin"}, {"user", "7", "bob (removed)"},
		{"token", "1", "admin, token ci"}, {"mcp", "1", "admin, token ci"}, {"token", "99", "a deleted token"},
		{"user", "99", ""}, {"webhook", "1", ""}, {"system", "system", ""}, {"anonymous", "anonymous:auth.join", ""},
	} {
		if got := names(c[0], c[1]); got != c[2] {
			t.Errorf("%s %s: %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

// api_tokens.id is not AUTOINCREMENT: the cleanup keeps the highest row, so no id comes back.
func TestTheHighestTokenIDIsNotGivenAgain(t *testing.T) {
	a := newAEnv(t)
	first, last := a.createToken("read", 1), a.createToken("read", 1)
	a.clk.Add(40 * 24 * time.Hour)
	_, next, err := a.s.CreateToken(ctx, a.uid, "new", "read", 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if next.ID <= last.ID || a.count(`SELECT count(*) FROM api_tokens WHERE id = ?`, first.ID) != 0 || a.count(`SELECT count(*) FROM api_tokens WHERE id = ?`, last.ID) != 1 {
		t.Errorf("first %d, last %d, next %d", first.ID, last.ID, next.ID)
	}
	if got := ActorNames(ctx, a.st.R)("token", "1"); got != "a deleted token" {
		t.Errorf("%q", got)
	}
}
