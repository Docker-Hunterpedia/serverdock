package auth

import (
	"context"
	"errors"
	"strconv"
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

// MembersOut is the output of members.list.
type MembersOut struct {
	People      []Person     `json:"people"`
	Invitations []Invitation `json:"invitations"`
}

// MemberIDIn names a person (or, for members.invite_cancel, an invitation).
type MemberIDIn struct {
	ID int64 `json:"id"`
}

// Validate checks the id.
func (i MemberIDIn) Validate() error {
	if i.ID <= 0 {
		return errors.New("id must be a positive number")
	}
	return nil
}

// MemberRoleIn is the input of members.set_role.
type MemberRoleIn struct {
	ID   int64  `json:"id"`
	Role string `json:"role" doc:"admin or member"`
}

// Validate checks the id and the role.
func (i MemberRoleIn) Validate() error {
	if i.ID <= 0 || (i.Role != "admin" && i.Role != "member") {
		return errors.New("id must be a person and role admin or member")
	}
	return nil
}

// MemberRemoveIn is the input of members.remove.
type MemberRemoveIn struct {
	ID       int64  `json:"id"`
	Username string `json:"username" doc:"the person's user name, as typed to confirm"`
}

// Validate checks the id and the name.
func (i MemberRemoveIn) Validate() error {
	if i.ID <= 0 || ValidateUsername(i.Username) != nil {
		return errors.New("id and username must be a person's")
	}
	return nil
}

// MemberChangedOut is the output of the changes to a person.
type MemberChangedOut struct {
	ID int64 `json:"id"`
}

// registerMemberActions adds the people actions. None is in the member list, and all are for a
// signed-in session.
func registerMemberActions(r *actions.Registry, s *Store, d ActionDeps) {
	// caller is who asks: every write checks this session again inside its transaction.
	caller := func(c actions.Call) (int64, string, error) {
		uid, err := userID(c)
		return uid, c.Actor.SessionID(), err
	}
	person := func(id int64) string { return strconv.FormatInt(id, 10) }

	actions.Register(r, actions.Def[none, MembersOut]{
		Name: "members.list", Summary: "The people of this server and the open invitations.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, _ none) (MembersOut, error) {
			people, invitations, err := s.People(ctx)
			return MembersOut{People: people, Invitations: invitations}, err
		},
	})

	actions.Register(r, actions.Def[MemberIDIn, MemberChangedOut]{
		Name: "members.invite_cancel", Summary: "Cancel an open invitation.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, RemovesAccess: true,
		Target: func(i MemberIDIn) string { return person(i.ID) },
		Execute: func(ctx context.Context, c actions.Call, in MemberIDIn) (MemberChangedOut, error) {
			uid, public, err := caller(c)
			if err != nil {
				return MemberChangedOut{}, err
			}
			return MemberChangedOut{ID: in.ID}, s.CancelInvite(ctx, uid, public, in.ID)
		},
	})

	actions.Register(r, actions.Def[MemberIDIn, MemberChangedOut]{
		Name: "members.sign_out", Summary: "Sign a person out everywhere: every session and API token, the jobs those queued, and the invitations they made.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, RemovesAccess: true,
		Target: func(i MemberIDIn) string { return person(i.ID) },
		Execute: func(ctx context.Context, c actions.Call, in MemberIDIn) (MemberChangedOut, error) {
			uid, public, err := caller(c)
			if err != nil {
				return MemberChangedOut{}, err
			}
			return MemberChangedOut{ID: in.ID}, s.SignOutPerson(ctx, uid, public, in.ID, d.PersonJobs)
		},
	})

	actions.Register(r, actions.Def[MemberRoleIn, MemberChangedOut]{
		Name: "members.set_role", Summary: "Make a person an administrator or a member. Their sessions and API tokens end and their queued jobs are cancelled. Asks for a two-factor code from the last 5 minutes.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, RecentCode: true,
		Target:     func(i MemberRoleIn) string { return person(i.ID) },
		AuditExtra: func(i MemberRoleIn) map[string]any { return map[string]any{"role": i.Role} },
		Execute: func(ctx context.Context, c actions.Call, in MemberRoleIn) (MemberChangedOut, error) {
			uid, public, err := caller(c)
			if err != nil {
				return MemberChangedOut{}, err
			}
			role := actions.RoleMember
			if in.Role == "admin" {
				role = actions.RoleAdmin
			}
			name, err := s.SetRole(ctx, uid, public, in.ID, role, d.PersonJobs)
			if err == nil && role == actions.RoleAdmin && d.OnPromoted != nil {
				d.OnPromoted(in.ID, name)
			}
			return MemberChangedOut{ID: in.ID}, err
		},
	})

	actions.Register(r, actions.Def[MemberRemoveIn, MemberChangedOut]{
		Name: "members.remove", Summary: "Remove a person: sessions, API tokens, passkeys, recovery codes and invitations go, and their jobs are cancelled.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target:      func(i MemberRemoveIn) string { return i.Username },
		AuditTarget: func(i MemberRemoveIn) string { return person(i.ID) + " " + i.Username },
		Execute: func(ctx context.Context, c actions.Call, in MemberRemoveIn) (MemberChangedOut, error) {
			uid, public, err := caller(c)
			if err != nil {
				return MemberChangedOut{}, err
			}
			return MemberChangedOut{ID: in.ID}, s.Remove(ctx, uid, public, in.ID, in.Username, d.PersonJobs)
		},
	})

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
