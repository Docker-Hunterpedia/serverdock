package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// People (plan 0039 C): an administrator invites, the invited person sets a password and an
// authenticator, and only then has a users row. No row exists without a confirmed authenticator.

const (
	InviteTTL  = 72 * time.Hour
	MaxInvites = 10 // open ones
	MaxPeople  = 20 // open invitations included
)

// ErrInviteInvalid is the one answer for a wrong, used or expired invitation.
var ErrInviteInvalid = errors.New("auth: the invitation is wrong, used or expired") // 401

// checkAdminCaller checks the caller of a members.* write again inside its own transaction: the
// session's row still exists and the person can sign in, is not removed and is an administrator.
// Two administrators acting against each other are then settled by the order of the writes.
func checkAdminCaller(ctx context.Context, tx *sql.Tx, uid int64, publicID string) error {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.public_id = ? AND u.id = ? AND u.scope = 'admin' AND u.removed_at IS NULL
		AND u.password_hash IS NOT NULL AND u.totp_confirmed_at IS NOT NULL)`, publicID, uid).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return &actions.DeniedError{Reason: "needs an administrator who is still signed in"}
	}
	return nil
}

// Invite makes an invitation for a member and returns the token of its link, once.
func (s *Store) Invite(ctx context.Context, uid int64, publicID, username string) (id int64, token string, expires time.Time, err error) {
	if err := ValidateUsername(username); err != nil {
		return 0, "", expires, err
	}
	token, hash, err := newSecret()
	if err != nil {
		return 0, "", expires, err
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		if err := checkAdminCaller(ctx, tx, uid, publicID); err != nil {
			return err
		}
		now := s.now()
		expires = now.Add(InviteTTL)
		if _, err := tx.ExecContext(ctx, `DELETE FROM member_invites WHERE expires_at <= ?`, now.Unix()); err != nil {
			return err
		}
		var taken, invited bool
		var open, people int
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE username = ?),
			EXISTS (SELECT 1 FROM member_invites WHERE username = ?),
			(SELECT COUNT(*) FROM member_invites),
			(SELECT COUNT(*) FROM users WHERE removed_at IS NULL AND password_hash IS NOT NULL)`, username, username).
			Scan(&taken, &invited, &open, &people); err != nil {
			return err
		}
		switch {
		case taken:
			return actions.Conflict("somebody here is already called %s", username)
		case invited:
			return actions.Conflict("%s is already invited; cancel that invitation to make a new link", username)
		case open >= MaxInvites:
			return actions.Conflict("there are already %d open invitations; cancel one first", MaxInvites)
		case people+open >= MaxPeople:
			return actions.Conflict("at most %d people, open invitations included", MaxPeople)
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO member_invites (username, token_hash, expires_at, invited_by, created_at) VALUES (?, ?, ?, ?, ?)`,
			username, hash, expires.Unix(), uid, now.Unix())
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return 0, "", time.Time{}, err
	}
	return id, token, expires, nil
}

type invitation struct {
	id, invitedBy                 int64
	username                      string
	tokenHash, enrollHash, sealed []byte
}

func (i invitation) aad() string { return fmt.Sprintf("member_invites/%d/pending_seed", i.id) }

// readInvite finds an open invitation by its token. The lookup is by SHA-256 of 256 random bits.
func (s *Store) readInvite(ctx context.Context, token string) (invitation, error) {
	i := invitation{tokenHash: hashSecret(token)}
	if token == "" || len(token) > maxTokenInput {
		return i, ErrInviteInvalid
	}
	err := s.st.R.QueryRowContext(ctx, `SELECT id, username, invited_by, enrollment_hash, pending_seed FROM member_invites WHERE token_hash = ? AND expires_at > ?`,
		i.tokenHash, s.now().Unix()).Scan(&i.id, &i.username, &i.invitedBy, &i.enrollHash, &i.sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return i, ErrInviteInvalid
	}
	return i, err
}

// JoinBegin gives the invited person a new authenticator, replacing an earlier one.
func (s *Store) JoinBegin(ctx context.Context, token string) (username string, res EnrollResult, err error) {
	i, err := s.readInvite(ctx, token)
	if err != nil {
		return "", res, err
	}
	en, err := s.newEnrolment(i.aad(), i.username)
	if err != nil {
		return "", res, err
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `UPDATE member_invites SET enrollment_hash = ?, pending_seed = ? WHERE id = ? AND token_hash = ? AND expires_at > ?`,
			en.idHash, en.sealed, i.id, i.tokenHash, s.now().Unix())
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n != 1 {
			return ErrInviteInvalid
		}
		return nil
	})
	if err != nil {
		return "", res, err
	}
	return i.username, en.EnrollResult, nil
}

// JoinComplete is the input of JoinComplete.
type JoinComplete struct {
	Token, EnrollmentID, Password, Code string
	IPKey, UserAgent, HostKind          string
}

// JoinResult is returned once, after the member was created.
type JoinResult struct {
	UserID        int64
	Username      string
	RecoveryCodes []string // shown once
	SessionSecret string
}

type joinChecked struct {
	invite  invitation
	seed    []byte
	counter int64
}

func (s *Store) checkJoin(ctx context.Context, in JoinComplete) (joinChecked, error) {
	var zero joinChecked
	i, err := s.readInvite(ctx, in.Token)
	if err != nil {
		return zero, err
	}
	seed, counter, err := s.checkEnrolment("member_invites", i.aad(), i.sealed, i.enrollHash, in.EnrollmentID, in.Code)
	if err != nil {
		return zero, err
	}
	if err := CheckPassword(i.username, in.Password); err != nil {
		return zero, err
	}
	return joinChecked{invite: i, seed: seed, counter: counter}, nil
}

// PrecheckJoin runs the read-only checks of JoinComplete and returns the invited name.
func (s *Store) PrecheckJoin(ctx context.Context, in JoinComplete) (string, error) {
	c, err := s.checkJoin(ctx, in)
	return c.invite.username, err
}

// JoinComplete creates the member, in setup's order: read-only checks, argon2, then ONE
// transaction that compare-and-deletes the invitation, checks the inviter again and writes
// the account. Twenty completions of one link produce one member.
func (s *Store) JoinComplete(ctx context.Context, in JoinComplete) (JoinResult, error) {
	var zero JoinResult
	chk, err := s.checkJoin(ctx, in)
	if err != nil {
		return zero, err
	}
	i := chk.invite
	phc, err := s.hasher.Hash(ctx, in.Password) // outside any transaction
	if err != nil {
		return zero, err
	}
	codes, codeHashes, err := NewRecoveryCodes()
	if err != nil {
		return zero, err
	}
	var res JoinResult
	err = s.write(ctx, func(tx *sql.Tx) error {
		del, err := tx.ExecContext(ctx, `DELETE FROM member_invites WHERE id = ? AND token_hash = ? AND enrollment_hash = ? AND expires_at > ?`,
			i.id, i.tokenHash, i.enrollHash, s.now().Unix())
		if err != nil {
			return err
		}
		if n, _ := del.RowsAffected(); n != 1 {
			return ErrInviteInvalid
		}
		var inviter, taken bool
		var people int
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id = ? AND scope = 'admin' AND removed_at IS NULL
				AND password_hash IS NOT NULL AND totp_confirmed_at IS NOT NULL),
			EXISTS (SELECT 1 FROM users WHERE username = ?),
			(SELECT COUNT(*) FROM users WHERE removed_at IS NULL AND password_hash IS NOT NULL)`, i.invitedBy, i.username).
			Scan(&inviter, &taken, &people); err != nil {
			return err
		}
		if !inviter || taken || people >= MaxPeople {
			return ErrInviteInvalid
		}
		stmt := func(q string, args ...any) (sql.Result, error) { return tx.ExecContext(ctx, q, args...) }
		id, secret, _, err := s.writeAccount(ctx, tx, stmt, nil, "write", account{username: i.username, phc: phc, seed: chk.seed, counter: chk.counter,
			codeHashes: codeHashes, hostKind: knownHostKind(in.HostKind), ipKey: in.IPKey, userAgent: in.UserAgent})
		if err != nil {
			return err
		}
		res = JoinResult{UserID: id, Username: i.username, RecoveryCodes: codes, SessionSecret: secret}
		return nil
	})
	if err != nil {
		return zero, err
	}
	return res, nil
}

// PersonJobCanceller cancels the jobs one person queued, by session or token: *jobs.Scheduler.
type PersonJobCanceller interface {
	CancelPersonJobsTx(ctx context.Context, tx *sql.Tx, user int64, running bool, reason string) (afterCommit func(), err error)
}

// The reasons stored on a cancelled job.
const (
	signedOutJobReason = "the person who queued this job was signed out by an administrator"
	roleJobReason      = "the role of the person who queued this job changed"
	removedJobReason   = "the person who queued this job was removed"
)

// Person is one row of members.list.
type Person struct {
	ID          int64      `json:"id"`
	Username    string     `json:"username"`
	Role        string     `json:"role" doc:"admin or member"`
	Joined      time.Time  `json:"joined"`
	LastSeenAt  *time.Time `json:"last_seen_at,omitempty" doc:"the newest of the sessions and recent sign-ins"`
	Passkeys    int        `json:"passkeys"`
	Sessions    int        `json:"sessions"`
	Tokens      int        `json:"tokens" doc:"API tokens that work"`
	AutoUpdates int        `json:"auto_updates" doc:"automatic-update policies this person approved; they stop with a demotion or removal"`
}

// Invitation is one open invitation (never its token).
type Invitation struct {
	ID        int64     `json:"id"`
	Username  string    `json:"username"`
	InvitedBy string    `json:"invited_by"`
	ExpiresAt time.Time `json:"expires_at"`
}

// People lists everyone who can sign in, and the open invitations.
func (s *Store) People(ctx context.Context) ([]Person, []Invitation, error) {
	now := s.now().Unix()
	rows, err := s.st.R.QueryContext(ctx, `SELECT u.id, u.username, u.scope, u.created_at,
		max(COALESCE((SELECT MAX(last_seen_at) FROM sessions WHERE user_id = u.id), 0), COALESCE((SELECT MAX(last_ok_at) FROM auth_known_ips WHERE user_id = u.id), 0)),
		(SELECT COUNT(*) FROM passkeys WHERE user_id = u.id),
		(SELECT COUNT(*) FROM sessions WHERE user_id = u.id AND idle_expires_at > ? AND abs_expires_at > ?),
		(SELECT COUNT(*) FROM api_tokens WHERE user_id = u.id AND revoked_at IS NULL AND expires_at > ?),
		(SELECT COUNT(*) FROM auto_update_policies WHERE enabled = 1 AND set_by_kind = 'user' AND set_by_id = CAST(u.id AS TEXT))
		FROM users u WHERE u.removed_at IS NULL AND u.password_hash IS NOT NULL AND u.totp_confirmed_at IS NOT NULL ORDER BY u.id`, now, now, now)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	people := []Person{}
	for rows.Next() {
		var p Person
		var scope string
		var joined, seen int64
		if err := rows.Scan(&p.ID, &p.Username, &scope, &joined, &seen, &p.Passkeys, &p.Sessions, &p.Tokens, &p.AutoUpdates); err != nil {
			return nil, nil, err
		}
		p.Role, p.Joined = RoleName(RoleOf(scope)), time.Unix(joined, 0).UTC()
		if seen > 0 {
			t := time.Unix(seen, 0).UTC()
			p.LastSeenAt = &t
		}
		people = append(people, p)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	inv, err := s.st.R.QueryContext(ctx, `SELECT i.id, i.username, COALESCE(u.removed_name, u.username), i.expires_at
		FROM member_invites i JOIN users u ON u.id = i.invited_by WHERE i.expires_at > ? ORDER BY i.id`, now)
	if err != nil {
		return nil, nil, err
	}
	defer inv.Close()
	invitations := []Invitation{}
	for inv.Next() {
		var i Invitation
		var expires int64
		if err := inv.Scan(&i.ID, &i.Username, &i.InvitedBy, &expires); err != nil {
			return nil, nil, err
		}
		i.ExpiresAt = time.Unix(expires, 0).UTC()
		invitations = append(invitations, i)
	}
	return people, invitations, inv.Err()
}

// RoleName is the word for a role: "admin" or "member".
func RoleName(r actions.Role) string {
	if r == actions.RoleAdmin {
		return "admin"
	}
	return "member"
}

// CancelInvite deletes an open invitation.
func (s *Store) CancelInvite(ctx context.Context, uid int64, publicID string, id int64) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := checkAdminCaller(ctx, tx, uid, publicID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM member_invites WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return actions.NotFound("no such invitation")
		}
		return nil
	})
}

// personTx runs change on the person id in one write transaction: the caller is checked again,
// the person has to be one who can sign in, and afterwards their sessions, pending sign-ins,
// tokens and jobs end (running ones too when running).
type person struct {
	id       int64
	username string
	role     actions.Role
}

func (s *Store) personTx(ctx context.Context, uid int64, publicID string, id int64, jc PersonJobCanceller, running bool, reason string,
	change func(tx *sql.Tx, p person) error) (person, error) {
	var p person
	var after func()
	err := s.write(ctx, func(tx *sql.Tx) error {
		after = nil // the transaction may be retried
		if err := checkAdminCaller(ctx, tx, uid, publicID); err != nil {
			return err
		}
		var scope string
		err := tx.QueryRowContext(ctx, `SELECT username, scope FROM users WHERE id = ? AND removed_at IS NULL
			AND password_hash IS NOT NULL AND totp_confirmed_at IS NOT NULL`, id).Scan(&p.username, &scope)
		if errors.Is(err, sql.ErrNoRows) {
			return actions.NotFound("no such person")
		}
		if err != nil {
			return err
		}
		p.id, p.role = id, RoleOf(scope)
		// Jobs first: the query finds them by the tokens' rows.
		if jc != nil {
			if after, err = jc.CancelPersonJobsTx(ctx, tx, id, running, reason); err != nil {
				return fmt.Errorf("cancelling the person's jobs: %w", err)
			}
		}
		if _, _, err := s.revokeAllTx(ctx, tx, id, false); err != nil {
			return err
		}
		// A reset code that is still open ends too (plan 0055). The row stays spent.
		if _, err := tx.ExecContext(ctx, `UPDATE login_resets SET used_at = ?, enrollment_hash = NULL, pending_seed = NULL WHERE user_id = ? AND used_at IS NULL`, s.now().Unix(), id); err != nil {
			return err
		}
		return change(tx, p)
	})
	if err != nil {
		return person{}, err
	}
	s.revoked(Revoked{User: id})
	if after != nil {
		after()
	}
	return p, nil
}

// keepsAnAdmin refuses to take the last administrator away.
func keepsAnAdmin(ctx context.Context, tx *sql.Tx, without int64) error {
	var another bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id <> ? AND scope = 'admin' AND removed_at IS NULL
		AND password_hash IS NOT NULL AND totp_confirmed_at IS NOT NULL)`, without).Scan(&another); err != nil {
		return err
	}
	if !another {
		return actions.Conflict("the last administrator cannot be removed or made a member")
	}
	return nil
}

// SignOutPerson ends every session and token of a person, the jobs those queued, and the
// invitations they made: somebody who had their session may hold the links.
func (s *Store) SignOutPerson(ctx context.Context, uid int64, publicID string, id int64, jc PersonJobCanceller) error {
	_, err := s.personTx(ctx, uid, publicID, id, jc, true, signedOutJobReason, func(tx *sql.Tx, p person) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM member_invites WHERE invited_by = ?`, p.id)
		return err
	})
	return err
}

// SetRole makes a person an administrator or a member. Either way their sessions and tokens end
// and their queued jobs are cancelled: a token made as a member, perhaps on a careless machine,
// would otherwise gain an administrator behind it. It returns the person's name.
func (s *Store) SetRole(ctx context.Context, uid int64, publicID string, id int64, role actions.Role, jc PersonJobCanceller) (string, error) {
	if id == uid {
		return "", actions.Conflict("nobody can change their own role")
	}
	scope := "write"
	if role == actions.RoleAdmin {
		scope = "admin"
	}
	p, err := s.personTx(ctx, uid, publicID, id, jc, false, roleJobReason, func(tx *sql.Tx, p person) error {
		if p.role == role {
			return actions.Conflict("%s is already %s", p.username, RoleName(role))
		}
		if role != actions.RoleAdmin {
			if err := keepsAnAdmin(ctx, tx, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM member_invites WHERE invited_by = ?`, id); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE users SET scope = ? WHERE id = ?`, scope, id)
		return err
	})
	return p.username, err
}

// Remove takes a person's access away for good. The row stays, so that the id in the audit log
// never means somebody else; the name is free to be invited again. username must be the
// person's: it is what the administrator typed to confirm.
func (s *Store) Remove(ctx context.Context, uid int64, publicID string, id int64, username string, jc PersonJobCanceller) error {
	if id == uid {
		return actions.Conflict("nobody can remove themselves")
	}
	_, err := s.personTx(ctx, uid, publicID, id, jc, true, removedJobReason, func(tx *sql.Tx, p person) error {
		if p.username != username {
			return actions.Conflict("that is not the name of this person")
		}
		if err := keepsAnAdmin(ctx, tx, id); err != nil {
			return err
		}
		for _, q := range []string{
			`DELETE FROM passkeys WHERE user_id = ?`,
			`DELETE FROM recovery_codes WHERE user_id = ?`,
			`DELETE FROM auth_known_ips WHERE user_id = ?`,
			`DELETE FROM member_invites WHERE invited_by = ?`,
			`DELETE FROM login_resets WHERE user_id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, id); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE users SET removed_at = ?, removed_name = username, username = 'removed:' || id,
			password_hash = NULL, totp_seed = NULL, totp_confirmed_at = NULL, totp_pending_seed = NULL,
			totp_pending_expires_at = NULL, totp_pending_enrollment_hash = NULL, totp_pending_tries = 0 WHERE id = ?`, s.now().Unix(), id)
		return err
	})
	return err
}
