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
