package auth

import (
	"context"
	"errors"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// MemberInviteIn is the input of members.invite.
type MemberInviteIn struct {
	Username string `json:"username" doc:"the new member's user name"`
}

// Validate checks the name.
func (i MemberInviteIn) Validate() error {
	if err := ValidateUsername(i.Username); err != nil {
		return errors.New("a user name has 1 to 64 letters, digits and . _ - @")
	}
	return nil
}

// MemberInviteOut is returned once: the link cannot be read again.
type MemberInviteOut struct {
	ID        int64     `json:"id"`
	Username  string    `json:"username"`
	Link      string    `json:"link" doc:"shown once; whoever opens it first becomes this member"`
	ExpiresAt time.Time `json:"expires_at"`
}

// registerMemberActions adds the people actions. None is in the member list, and all are for a
// signed-in session.
func registerMemberActions(r *actions.Registry, s *Store, d ActionDeps) {
	actions.Register(r, actions.Def[MemberInviteIn, MemberInviteOut]{
		Name: "members.invite", Summary: "Invite a member: returns a link, once, that is valid for 72 hours.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(i MemberInviteIn) string { return i.Username },
		Execute: func(ctx context.Context, c actions.Call, in MemberInviteIn) (MemberInviteOut, error) {
			uid, err := userID(c)
			if err != nil {
				return MemberInviteOut{}, err
			}
			// The committed panel domain, else the address this request came to (a panel host:
			// the Host allowlist ran before).
			address := d.panelDomain()
			if address == "" {
				address = c.Actor.RequestHost()
			}
			if address == "" {
				return MemberInviteOut{}, actions.Conflict("the panel's address is not known; make the invitation in the panel")
			}
			id, token, expires, err := s.Invite(ctx, uid, c.Actor.SessionID(), in.Username)
			if err != nil {
				return MemberInviteOut{}, err
			}
			// After the #, so that the token is in no request line or log.
			return MemberInviteOut{ID: id, Username: in.Username, Link: "https://" + address + "/join#" + token, ExpiresAt: expires}, nil
		},
	})
}
