package auth

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Plan 0039 C: invitations.

// invite makes an invitation as the admin of newAEnv.
func (a *aenv) invite(name string) string {
	a.t.Helper()
	_, token, _, err := a.s.Invite(ctx, a.uid, a.public, name)
	if err != nil {
		a.t.Fatal(err)
	}
	return token
}

// begin opens the invitation and returns what JoinComplete needs.
func (a *aenv) begin(token string) JoinComplete {
	a.t.Helper()
	_, en, err := a.s.JoinBegin(ctx, token)
	if err != nil {
		a.t.Fatal(err)
	}
	seed, err := b32().DecodeString(en.Secret)
	if err != nil {
		a.t.Fatal(err)
	}
	return JoinComplete{Token: token, EnrollmentID: en.EnrollmentID, Password: goodPassword,
		Code: TOTPCode(seed, TOTPCounter(a.clk.Now())), IPKey: "203.0.113.9", UserAgent: "t", HostKind: "name"}
}

func TestAnInvitationWorksOnce(t *testing.T) {
	a := newAEnv(t)
	token := a.invite("mo")
	if a.count(`SELECT count(*) FROM member_invites WHERE token_hash = ?`, hashSecret(token)) != 1 || a.count(`SELECT count(*) FROM users`) != 1 {
		t.Fatal("an invitation stores the hash and writes no user")
	}
	in := a.begin(token)
	var wg sync.WaitGroup
	results := make([]error, 20)
	for i := range results {
		wg.Go(func() { _, results[i] = a.s.JoinComplete(ctx, in) })
	}
	wg.Wait()
	joined := 0
	for _, err := range results {
		switch {
		case err == nil:
			joined++
		case !errors.Is(err, ErrInviteInvalid):
			t.Errorf("%v", err)
		}
	}
	if joined != 1 {
		t.Fatalf("%d members of one link", joined)
	}
	for q, want := range map[string]int{
		`SELECT count(*) FROM users WHERE username = 'mo' AND scope = 'write' AND totp_confirmed_at IS NOT NULL AND password_hash IS NOT NULL AND setup_ip IS NULL`: 1,
		`SELECT count(*) FROM recovery_codes r JOIN users u ON u.id = r.user_id WHERE u.username = 'mo'`:                                                            10,
		`SELECT count(*) FROM sessions s JOIN users u ON u.id = s.user_id WHERE u.username = 'mo'`:                                                                  1,
		`SELECT count(*) FROM member_invites`: 0,
	} {
		if got := a.count(q); got != want {
			t.Errorf("%s: %d, want %d", q, got, want)
		}
	}
	if _, _, err := a.s.JoinBegin(ctx, token); !errors.Is(err, ErrInviteInvalid) {
		t.Errorf("a used link: %v", err)
	}
}

func TestAnInvitationExpiresAndABadOneIsTheSame(t *testing.T) {
	a := newAEnv(t)
	token := a.invite("mo")
	in := a.begin(token)
	a.clk.Add(InviteTTL)
	for name, tok := range map[string]string{"expired": token, "wrong": strings.Repeat("x", 43), "empty": "", "long": strings.Repeat("x", 10_000)} {
		if _, _, err := a.s.JoinBegin(ctx, tok); !errors.Is(err, ErrInviteInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := a.s.JoinComplete(ctx, in); !errors.Is(err, ErrInviteInvalid) {
		t.Errorf("complete after 72h: %v", err)
	}
}

// Between begin and complete the inviter is demoted, removed or reset.
func TestTheInviterIsCheckedAgain(t *testing.T) {
	for name, change := range map[string]string{
		"demoted": `UPDATE users SET scope = 'write'`,
		"removed": `UPDATE users SET removed_at = 1, removed_name = username`,
		"reset":   `UPDATE users SET password_hash = NULL`,
	} {
		t.Run(name, func(t *testing.T) {
			a := newAEnv(t)
			in := a.begin(a.invite("mo"))
			if _, err := a.st.W.Exec(change); err != nil {
				t.Fatal(err)
			}
			if _, err := a.s.JoinComplete(ctx, in); !errors.Is(err, ErrInviteInvalid) {
				t.Fatalf("%v", err)
			}
			if a.count(`SELECT count(*) FROM users`) != 1 {
				t.Fatal("a member was written")
			}
		})
	}
}

func TestWhoCanBeInvited(t *testing.T) {
	a := newAEnv(t)
	a.invite("mo")
	refused := func(name, want string) {
		t.Helper()
		if _, _, _, err := a.s.Invite(ctx, a.uid, a.public, name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
	refused("MO", "already invited")
	refused("ADMIN", "already called")
	refused("removed:2", "")
	for i := 1; i < MaxInvites; i++ {
		a.invite(fmt.Sprintf("m%d", i))
	}
	refused("one-more", "open invitations")

	// Twenty people, open invitations included: the admin, ten invited and nine joined.
	for i := range MaxPeople - MaxInvites - 1 {
		a.member(fmt.Sprintf("j%d", i))
	}
	a.st.W.Exec(`DELETE FROM member_invites WHERE username = 'm1'`)
	a.member("j-last")
	refused("one-more", "at most 20 people")

	// An expired invitation is deleted when the next one is made, so its name is free again.
	a.clk.Add(InviteTTL)
	a.st.W.Exec(`UPDATE sessions SET idle_expires_at = idle_expires_at + 10000000, abs_expires_at = abs_expires_at + 10000000`)
	a.st.W.Exec(`DELETE FROM users WHERE username LIKE 'j%'`)
	a.invite("mo")
	if n := a.count(`SELECT count(*) FROM member_invites`); n != 1 {
		t.Errorf("%d invitations are left", n)
	}
}

func TestInvitingNeedsAnAdminsFreshSession(t *testing.T) {
	a := newAEnv(t)
	id, secret := a.member("mo")
	sess, err := a.s.LookupSession(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}
	// The store checks the caller again, whatever the registry said.
	if _, _, _, err := a.s.Invite(ctx, id, sess.PublicID, "x"); !errors.Is(err, actions.ErrDenied) {
		t.Errorf("a member: %v", err)
	}
	if _, _, _, err := a.s.Invite(ctx, a.uid, "gone", "x"); !errors.Is(err, actions.ErrDenied) {
		t.Errorf("a session that ended: %v", err)
	}
	stale := actions.UserSessionActor(fmt.Sprint(a.uid), a.public, actions.RoleAdmin, actions.ScopeAdmin, a.clk.Now().Add(-time.Minute))
	for name, who := range map[string]actions.Actor{"stale": stale, "admin token": actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin)} {
		if _, err := a.inv(who, "members.invite", `{"username":"x"}`); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if a.count(`SELECT count(*) FROM member_invites`) != 0 {
		t.Error("an invitation was made")
	}
}
