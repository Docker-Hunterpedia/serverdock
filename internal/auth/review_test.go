package auth

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Signing somebody out also ends the invitations they made: whoever had their session may
// hold the links.
func TestSigningAnAdministratorOutDeletesTheirInvitations(t *testing.T) {
	a := newAEnv(t)
	p := a.somebody("mo")
	a.st.W.Exec(`UPDATE users SET scope = 'admin' WHERE id = ?`, p.id)
	sess, err := a.s.LookupSession(ctx, p.secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := a.s.Invite(ctx, p.id, sess.PublicID, "zed"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := a.s.Invite(ctx, a.uid, a.public, "amy"); err != nil {
		t.Fatal(err)
	}
	if err := a.s.SignOutPerson(ctx, a.uid, a.public, p.id, personJobs{jobs.NewStore(a.st, a.clk.Now)}); err != nil {
		t.Fatal(err)
	}
	if n, all := a.count(`SELECT count(*) FROM member_invites WHERE invited_by = ?`, p.id), a.count(`SELECT count(*) FROM member_invites`); n != 0 || all != 1 {
		t.Errorf("invitations: %d of theirs, %d in all", n, all)
	}
}

// The audit row of a removal names the person's id, not only a name that can be used again.
func TestTheAuditRowOfARemovalNamesTheID(t *testing.T) {
	a := newAEnv(t)
	p := a.somebody("mo")
	reg := actions.New(a.sink, nil, actions.WithClock(a.clk.Now))
	RegisterAuthActions(reg, a.s, ActionDeps{Hasher: a.s.hasher})
	in := fmt.Appendf(nil, `{"id":%d,"username":"mo"}`, p.id)
	if _, err := reg.Invoke(ctx, a.user(), "members.remove", in, actions.Options{Confirm: "mo"}); err != nil {
		t.Fatal(err)
	}
	if n := a.count(`SELECT count(*) FROM audit_log WHERE action = 'members.remove' AND target = ?`, strconv.FormatInt(p.id, 10)+" mo"); n != 2 {
		t.Errorf("%d rows with the id", n)
	}
}
