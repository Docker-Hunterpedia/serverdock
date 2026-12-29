package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// A lost login (plan 0055, A14). `serverdock admin reset-login` on the server ends one
// person's old login and leaves them a code; with it they choose a new password and a new
// authenticator on the /reset page. Nobody else is touched.

const (
	// ResetCodePrefix starts the printed code.
	ResetCodePrefix = "sdreset_"
	// ResetCodeTTL counts from the moment the console asked, not from when it was carried out.
	ResetCodeTTL = time.Hour
	// resetSkew is how far ahead of this clock a request may be dated.
	resetSkew = time.Minute

	// LoginResetAction is the console-only action that carries a reset out.
	LoginResetAction = "auth.login_reset"
	// LoginResetSystemReason is why it may run as the system actor.
	LoginResetSystemReason = "console recovery: the operator ran `serverdock admin reset-login` for one person as the data owner"

	personResetJobReason = "the login of the person who queued this job was reset on the server"
)

var (
	// ErrResetInvalid is the one answer for a wrong, used or expired code.
	ErrResetInvalid = errors.New("auth: the reset code is wrong, used or expired")
	// ErrResetRefused wraps a request that can never succeed: its file is removed.
	ErrResetRefused = errors.New("auth: the reset request cannot be carried out")
)

// NewResetCode returns a code and the hex of its SHA-256, which is all that is stored.
func NewResetCode() (code, hash string, err error) {
	raw, _, err := newSecret()
	if err != nil {
		return "", "", err
	}
	code = ResetCodePrefix + raw
	return code, hex.EncodeToString(hashSecret(code)), nil
}

// LoginResetArgs are the input of auth.login_reset, and what a request file holds.
type LoginResetArgs struct {
	Username string `json:"username"`
	// CodeHash is the hex SHA-256 of the code. It is kept out of the audit log.
	CodeHash string `json:"code_hash" sd:"secret"`
	// RequestedAt is when the console asked, in unix nanoseconds.
	RequestedAt int64 `json:"requested_at"`
}

// Validate implements actions.Validator.
func (a LoginResetArgs) Validate() error {
	if err := ValidateUsername(a.Username); err != nil {
		return err
	}
	if b, err := hex.DecodeString(a.CodeHash); err != nil || len(b) != 32 {
		return errors.New("the code hash is not a SHA-256")
	}
	if a.RequestedAt <= 0 {
		return errors.New("the request has no time")
	}
	return nil
}

// LoginResetResult says what a reset ended (counts and the name, never a secret).
type LoginResetResult struct {
	UserID   int64  `json:"user_id"`
	Username string `json:"username"`
	// Applied is false when this request, or a newer one, was carried out before.
	Applied         bool  `json:"applied"`
	SessionsDeleted int64 `json:"sessions_deleted"`
	TokensRevoked   int64 `json:"tokens_revoked"`
	PasskeysDeleted int64 `json:"passkeys_deleted"`
}

// LoginResetHooks is what the process that resets adds to the transaction.
type LoginResetHooks struct {
	// Jobs cancels the person's queued and running jobs.
	Jobs PersonJobCanceller
	// Stopped: no server runs, so the person's terminal rows are ended here too.
	Stopped bool
	// Record writes the alert in the reset's own transaction.
	Record func(ctx context.Context, tx *sql.Tx, userID int64, username string, requestedAt int64) error
	// After runs once the reset committed.
	After func(LoginResetResult, int64)
}

// randomPHC is a well-formed password hash of bytes nobody knows. It is not computed: the key
// is random. An empty password would make AdminExists false, and open first-run setup.
func randomPHC() (string, error) {
	b := make([]byte, argonSaltLen+argonKeyLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return encodePHC(phcParams{memory: argonMemoryKiB, time: argonTime, threads: argonThreads, salt: b[:argonSaltLen], key: b[argonSaltLen:]}), nil
}

// endLoginTx ends everything the person could sign in or act with, except the password itself.
func (s *Store) endLoginTx(ctx context.Context, tx *sql.Tx, id int64) (sessions, tokens, passkeys int64, err error) {
	if sessions, tokens, err = s.revokeAllTx(ctx, tx, id, false); err != nil {
		return
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM passkeys WHERE user_id = ?`, id)
	if err != nil {
		return
	}
	passkeys, _ = res.RowsAffected()
	for _, q := range []string{
		`DELETE FROM recovery_codes WHERE user_id = ?`,
		`DELETE FROM auth_known_ips WHERE user_id = ?`,
		`DELETE FROM member_invites WHERE invited_by = ?`,
	} {
		if _, err = tx.ExecContext(ctx, q, id); err != nil {
			return
		}
	}
	return
}

// LoginResetApplied reports whether the request with this code hash was carried out.
func (s *Store) LoginResetApplied(ctx context.Context, codeHash string) (bool, error) {
	h, err := hex.DecodeString(codeHash)
	if err != nil {
		return false, nil
	}
	var ok bool
	err = s.st.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM login_resets WHERE token_hash = ?)`, h).Scan(&ok)
	return ok, err
}

// ResetLogin ends the person's old login, in ONE transaction: the password becomes a hash of
// random bytes, and every passkey, recovery code, session, pending sign-in, push device, API
// token, job and open invitation of theirs goes. The account, its role and its history stay.
func (s *Store) ResetLogin(ctx context.Context, in LoginResetArgs, h LoginResetHooks) (LoginResetResult, error) {
	var res LoginResetResult
	if err := in.Validate(); err != nil {
		return res, fmt.Errorf("%w: %w", ErrResetRefused, err)
	}
	hash, _ := hex.DecodeString(in.CodeHash)
	phc, err := randomPHC()
	if err != nil {
		return res, err
	}
	var after func()
	// Durable: the command says "Done" and the request file is removed, so a power loss must
	// not bring the old login back.
	err = s.st.WriteTxDurable(ctx, func(tx *sql.Tx) error {
		after = nil // the transaction may be retried
		res = LoginResetResult{Username: in.Username}
		var done bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM login_resets WHERE token_hash = ?)`, hash).Scan(&done); err != nil || done {
			return err
		}
		now := s.now()
		asked := time.Unix(0, in.RequestedAt)
		if !now.Before(asked.Add(ResetCodeTTL)) || asked.After(now.Add(resetSkew)) {
			return fmt.Errorf("%w: it is older than an hour, or dated in the future", ErrResetRefused)
		}
		var id, created int64
		err := tx.QueryRowContext(ctx, `SELECT id, username, created_at FROM users WHERE username = ? AND removed_at IS NULL
			AND password_hash IS NOT NULL AND totp_confirmed_at IS NOT NULL`, in.Username).Scan(&id, &res.Username, &created)
		if errors.Is(err, sql.ErrNoRows) || err == nil && created > asked.Unix() {
			return fmt.Errorf("%w: no such person", ErrResetRefused)
		}
		if err != nil {
			return err
		}
		res.UserID = id
		var newer bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM login_resets WHERE user_id = ? AND requested_at > ? AND requested_at <= ?)`,
			id, in.RequestedAt, now.Add(resetSkew).UnixNano()).Scan(&newer); err != nil || newer {
			return err
		}
		// Jobs first: the query finds them by the tokens' rows.
		if h.Jobs != nil {
			if after, err = h.Jobs.CancelPersonJobsTx(ctx, tx, id, true, personResetJobReason); err != nil {
				return fmt.Errorf("cancelling the person's jobs: %w", err)
			}
		}
		if res.SessionsDeleted, res.TokensRevoked, res.PasskeysDeleted, err = s.endLoginTx(ctx, tx, id); err != nil {
			return err
		}
		if h.Stopped {
			if _, err := tx.ExecContext(ctx, `UPDATE terminal_sessions SET state = 'ended', ended_at = ?, end_reason = 'signed_out',
				may_still_run = (kind = 'container' AND state = 'open') WHERE state <> 'ended' AND user_id = ?`, now.Unix(), id); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ?, password_changed_at = ?, totp_pending_seed = NULL,
			totp_pending_expires_at = NULL, totp_pending_enrollment_hash = NULL, totp_pending_tries = 0 WHERE id = ?`, phc, now.Unix(), id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO login_resets (user_id, token_hash, expires_at, requested_at) VALUES (?, ?, ?, ?)
			ON CONFLICT(user_id) DO UPDATE SET token_hash = excluded.token_hash, expires_at = excluded.expires_at,
			requested_at = excluded.requested_at, enrollment_hash = NULL, pending_seed = NULL, used_at = NULL`,
			id, hash, asked.Add(ResetCodeTTL).Unix(), in.RequestedAt); err != nil {
			return err
		}
		if h.Record != nil {
			if err := h.Record(ctx, tx, id, res.Username, in.RequestedAt); err != nil {
				return err
			}
		}
		res.Applied = true
		return nil
	})
	if err != nil {
		return LoginResetResult{Username: in.Username}, err
	}
	if res.Applied {
		s.revoked(Revoked{User: res.UserID})
		if after != nil {
			after()
		}
		if h.After != nil {
			h.After(res, in.RequestedAt)
		}
	}
	return res, nil
}

// RegisterLoginReset registers auth.login_reset. It is console only: the server's
// newServerRegistry never gets it from there, and no HTTP, token or MCP caller may run it.
func RegisterLoginReset(r *actions.Registry, s *Store, h LoginResetHooks) {
	actions.Register(r, actions.Def[LoginResetArgs, LoginResetResult]{
		Name: LoginResetAction, Summary: "Reset one person's login: end their password, passkeys, recovery codes, sessions and API tokens, and leave them a one-time code.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, ConsoleOnly: true, System: LoginResetSystemReason,
		Target: func(a LoginResetArgs) string { return a.Username },
		Execute: func(ctx context.Context, _ actions.Call, in LoginResetArgs) (LoginResetResult, error) {
			return s.ResetLogin(ctx, in, h)
		},
	})
}

// ---- the new login -------------------------------------------------------------

type loginReset struct {
	userID                        int64
	username                      string
	tokenHash, enrollHash, sealed []byte
}

func (r loginReset) aad() string { return fmt.Sprintf("login_resets/%d/pending_seed", r.userID) }

// readReset finds the open reset of a code. The lookup is by SHA-256 of 256 random bits.
func (s *Store) readReset(ctx context.Context, code string) (loginReset, error) {
	code = strings.TrimSpace(code)
	r := loginReset{tokenHash: hashSecret(code)}
	if code == "" || len(code) > maxTokenInput {
		return r, ErrResetInvalid
	}
	err := s.st.R.QueryRowContext(ctx, `SELECT u.id, u.username, l.enrollment_hash, l.pending_seed FROM login_resets l JOIN users u ON u.id = l.user_id
		WHERE l.token_hash = ? AND l.used_at IS NULL AND l.expires_at > ? AND u.removed_at IS NULL`, r.tokenHash, s.now().Unix()).
		Scan(&r.userID, &r.username, &r.enrollHash, &r.sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrResetInvalid
	}
	return r, err
}

// ResetBegin gives the holder of a code a new authenticator, replacing an earlier one.
func (s *Store) ResetBegin(ctx context.Context, code string) (username string, res EnrollResult, err error) {
	r, err := s.readReset(ctx, code)
	if err != nil {
		return "", res, err
	}
	en, err := s.newEnrolment(r.aad(), r.username)
	if err != nil {
		return "", res, err
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		out, err := tx.ExecContext(ctx, `UPDATE login_resets SET enrollment_hash = ?, pending_seed = ? WHERE token_hash = ? AND used_at IS NULL AND expires_at > ?`,
			en.idHash, en.sealed, r.tokenHash, s.now().Unix())
		if err != nil {
			return err
		}
		if n, _ := out.RowsAffected(); n != 1 {
			return ErrResetInvalid
		}
		return nil
	})
	if err != nil {
		return "", res, err
	}
	return r.username, en.EnrollResult, nil
}

// ResetComplete is the input of ResetComplete.
type ResetComplete struct {
	Code, EnrollmentID, Password, TOTP string
	IPKey, UserAgent, HostKind         string
	// Record writes the second alert in the same transaction (may be nil).
	Record func(ctx context.Context, tx *sql.Tx, userID int64, username string) error
}

type resetChecked struct {
	reset   loginReset
	seed    []byte
	counter int64
}

func (s *Store) checkReset(ctx context.Context, in ResetComplete) (resetChecked, error) {
	var zero resetChecked
	r, err := s.readReset(ctx, in.Code)
	if err != nil {
		return zero, err
	}
	seed, counter, err := s.checkEnrolment("login_resets", r.aad(), r.sealed, r.enrollHash, in.EnrollmentID, in.TOTP)
	if err != nil {
		return zero, err
	}
	if err := CheckPassword(r.username, in.Password); err != nil {
		return zero, err
	}
	return resetChecked{reset: r, seed: seed, counter: counter}, nil
}

// PrecheckReset runs the read-only checks of ResetComplete and returns the person's name.
func (s *Store) PrecheckReset(ctx context.Context, in ResetComplete) (string, error) {
	c, err := s.checkReset(ctx, in)
	return c.reset.username, err
}

// ResetComplete makes the new login, in setup's order: read-only checks, argon2, then ONE
// transaction that spends the code, ends the old access once more (a request that was running
// during the reset may have added to it) and writes the account. Twenty completions of one
// code produce one login.
func (s *Store) ResetComplete(ctx context.Context, in ResetComplete) (JoinResult, error) {
	var zero JoinResult
	chk, err := s.checkReset(ctx, in)
	if err != nil {
		return zero, err
	}
	phc, err := s.hasher.Hash(ctx, in.Password) // outside any transaction
	if err != nil {
		return zero, err
	}
	codes, codeHashes, err := NewRecoveryCodes()
	if err != nil {
		return zero, err
	}
	r := chk.reset
	var res JoinResult
	err = s.write(ctx, func(tx *sql.Tx) error {
		now := s.now().Unix()
		spent, err := tx.ExecContext(ctx, `UPDATE login_resets SET used_at = ?, enrollment_hash = NULL, pending_seed = NULL
			WHERE token_hash = ? AND enrollment_hash = ? AND used_at IS NULL AND expires_at > ?`, now, r.tokenHash, r.enrollHash, now)
		if err != nil {
			return err
		}
		if n, _ := spent.RowsAffected(); n != 1 {
			return ErrResetInvalid
		}
		// Name and role come from the row, never from the request. writeAccount replaces
		// setup_ip and setup_at, so they are passed through.
		var name, scope string
		a := account{id: r.userID, phc: phc, seed: chk.seed, counter: chk.counter, codeHashes: codeHashes,
			hostKind: knownHostKind(in.HostKind), ipKey: in.IPKey, userAgent: in.UserAgent}
		err = tx.QueryRowContext(ctx, `SELECT username, scope, setup_ip, setup_at FROM users WHERE id = ? AND removed_at IS NULL`, r.userID).
			Scan(&name, &scope, &a.setupIP, &a.setupAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrResetInvalid
		}
		if err != nil {
			return err
		}
		a.username = name
		if _, _, _, err := s.endLoginTx(ctx, tx, r.userID); err != nil {
			return err
		}
		stmt := func(q string, args ...any) (sql.Result, error) { return tx.ExecContext(ctx, q, args...) }
		id, secret, _, err := s.writeAccount(ctx, tx, stmt, nil, scope, a)
		if err != nil {
			return err
		}
		if in.Record != nil {
			if err := in.Record(ctx, tx, id, name); err != nil {
				return err
			}
		}
		res = JoinResult{UserID: id, Username: name, RecoveryCodes: codes, SessionSecret: secret}
		return nil
	})
	if err != nil {
		return zero, err
	}
	// Terminals opened while the reset ran. The new session is not one of the old ones.
	s.revoked(Revoked{User: r.userID})
	return res, nil
}
