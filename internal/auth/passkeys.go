package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// Passkey limits.
const (
	MaxPasskeysPerUser = 20
	maxPasskeyName     = 64
	userHandleLen      = 16
)

// ErrNoSuchPasskey: no passkey with that id belongs to the user.
var ErrNoSuchPasskey = errors.New("auth: no such passkey")

// ErrTooManyPasskeys: the user already has MaxPasskeysPerUser passkeys.
var ErrTooManyPasskeys = errors.New("auth: at most 20 passkeys per account; remove one first")

// PasskeyInfo is a stored passkey as Settings shows it (never the public key).
type PasskeyInfo struct {
	ID             int64      `json:"id"`
	Name           string     `json:"name"`
	CredentialHint string     `json:"credential_hint" doc:"the first 8 hex characters of the credential id"`
	Transports     []string   `json:"transports"`
	BackupEligible bool       `json:"backup_eligible" doc:"a synced passkey (it can be on more than one device)"`
	RPID           string     `json:"rp_id" doc:"the panel domain it was registered on"`
	UsableHere     bool       `json:"usable_here" doc:"its rp_id is the current panel domain"`
	CreatedAt      time.Time  `json:"created_at"`
	LastUsedAt     *time.Time `json:"last_used_at,omitempty"`
}

// PasskeyCreation is what the browser needs for navigator.credentials.create.
type PasskeyCreation struct {
	Challenge  string   `json:"challenge"`
	RPID       string   `json:"rp_id"`
	UserHandle string   `json:"user_handle"`
	UserName   string   `json:"user_name"`
	Exclude    []string `json:"exclude_credentials"`
	TimeoutMS  int      `json:"timeout_ms"`
}

// PasskeyRequest is what the browser needs for navigator.credentials.get.
type PasskeyRequest struct {
	Challenge string   `json:"challenge"`
	RPID      string   `json:"rp_id"`
	Allow     []string `json:"allow_credentials"`
	TimeoutMS int      `json:"timeout_ms"`
}

// ValidatePasskeyName checks a passkey's display name.
func ValidatePasskeyName(name string) error {
	n := strings.TrimSpace(name)
	if n == "" || !utf8.ValidString(n) || utf8.RuneCountInString(n) > maxPasskeyName {
		return errors.New("give the passkey a name of 1 to 64 characters")
	}
	for _, r := range n {
		if r < 0x20 || r == 0x7f {
			return errors.New("the passkey name cannot hold control characters")
		}
	}
	return nil
}

func enc(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// userHandle returns the WebAuthn user.id for a new registration: the one of the
// user's oldest passkey, or a new random one when it has none. It is called once
// for a registration: the authenticator keeps the handle it was sent, so exactly
// that one is stored (it travels with the challenge).
func (s *Store) userHandle(ctx context.Context, userID int64) ([]byte, error) {
	var h []byte
	err := s.st.R.QueryRowContext(ctx, `SELECT user_handle FROM passkeys WHERE user_id = ? ORDER BY id LIMIT 1`, userID).Scan(&h)
	if err == nil {
		return h, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	h = make([]byte, userHandleLen)
	_, err = rand.Read(h)
	return h, err
}

func (s *Store) credentialIDs(ctx context.Context, userID int64, rpID string) ([]string, error) {
	rows, err := s.st.R.QueryContext(ctx, `SELECT credential_id FROM passkeys WHERE user_id = ? AND rp_id = ? ORDER BY id`, userID, rpID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id []byte
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, enc(id))
	}
	return out, rows.Err()
}

// PasskeyBeginRegister issues a registration challenge for the user on rpID.
func (s *Store) PasskeyBeginRegister(ctx context.Context, userID int64, rpID string) (PasskeyCreation, error) {
	var out PasskeyCreation
	if rpID == "" {
		return out, ErrPasskeyUnavailable
	}
	name, err := s.Username(ctx, userID)
	if err != nil {
		return out, err
	}
	h, err := s.userHandle(ctx, userID)
	if err != nil {
		return out, err
	}
	ex, err := s.credentialIDs(ctx, userID, rpID)
	if err != nil {
		return out, err
	}
	chal, err := s.passkeyChallenges.issue(s.now(), PurposeRegister, userID, rpID, "", h)
	if err != nil {
		return out, err
	}
	return PasskeyCreation{Challenge: chal, RPID: rpID, UserHandle: enc(h), UserName: name, Exclude: ex, TimeoutMS: int(PasskeyChallengeTTL / time.Millisecond)}, nil
}

// RegisterPasskey verifies a registration response and stores the passkey.
func (s *Store) RegisterPasskey(ctx context.Context, userID int64, publicID, rpID, origin, name string, in PasskeyRegistration) (PasskeyInfo, error) {
	var info PasskeyInfo
	if rpID == "" {
		return info, ErrPasskeyUnavailable
	}
	if err := ValidatePasskeyName(name); err != nil {
		return info, err
	}
	now := s.now()
	var h []byte
	v, err := verifyRegistration(in, rpID, origin, func(c string) (ok bool) {
		h, ok = s.passkeyChallenges.take(now, c, PurposeRegister, userID, rpID)
		return ok
	})
	if err != nil {
		return info, err
	}
	if len(h) == 0 {
		return info, errors.New("auth: the registration challenge holds no user handle")
	}
	name = strings.TrimSpace(name)
	err = s.write(ctx, func(tx *sql.Tx) error {
		if err := sessionLivesTx(ctx, tx, userID, publicID); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM passkeys WHERE user_id = ?`, userID).Scan(&n); err != nil {
			return err
		}
		if n >= MaxPasskeysPerUser {
			return ErrTooManyPasskeys
		}
		var dup bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM passkeys WHERE credential_id = ?)`, v.credID).Scan(&dup); err != nil {
			return err
		}
		if dup {
			return ErrPasskeyDuplicate
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO passkeys (user_id, credential_id, public_key, algorithm, sign_count, transports, aaguid, backup_eligible, user_handle, name, rp_id, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			userID, v.credID, v.spki, v.alg, int64(v.counter), v.transports, v.aaguid, boolInt(v.backupEligible), h, name, rpID, now.Unix())
		if err != nil {
			return err
		}
		info.ID, _ = res.LastInsertId()
		return nil
	})
	if err != nil {
		return PasskeyInfo{}, err
	}
	info.Name, info.CredentialHint, info.RPID, info.UsableHere, info.CreatedAt = name, hint(v.credID), rpID, true, time.Unix(now.Unix(), 0)
	info.BackupEligible, info.Transports = v.backupEligible, splitTransports(v.transports)
	return info, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func hint(id []byte) string {
	h := hex.EncodeToString(id)
	if len(h) > 8 {
		h = h[:8]
	}
	return h
}

func splitTransports(s string) []string {
	if s == "" {
		return []string{}
	}
	return strings.Split(s, ",")
}

// ListPasskeys returns the user's passkeys; usable_here compares with rpID (the
// current panel domain, "" when there is none).
func (s *Store) ListPasskeys(ctx context.Context, userID int64, rpID string) ([]PasskeyInfo, error) {
	rows, err := s.st.R.QueryContext(ctx, `SELECT id, name, credential_id, transports, backup_eligible, rp_id, created_at, last_used_at FROM passkeys WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PasskeyInfo{}
	for rows.Next() {
		var p PasskeyInfo
		var cred []byte
		var tr string
		var be int
		var created int64
		var used sql.NullInt64
		if err := rows.Scan(&p.ID, &p.Name, &cred, &tr, &be, &p.RPID, &created, &used); err != nil {
			return nil, err
		}
		p.CredentialHint, p.Transports, p.BackupEligible, p.CreatedAt = hint(cred), splitTransports(tr), be == 1, time.Unix(created, 0)
		p.UsableHere = rpID != "" && p.RPID == rpID
		if used.Valid {
			t := time.Unix(used.Int64, 0)
			p.LastUsedAt = &t
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// RemovePasskey deletes one of the user's passkeys and returns its name.
func (s *Store) RemovePasskey(ctx context.Context, userID, id int64) (string, error) {
	var name string
	err := s.write(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `DELETE FROM passkeys WHERE id = ? AND user_id = ? RETURNING name`, id, userID).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoSuchPasskey
		}
		return err
	})
	return name, err
}

// PasskeyBeginLogin issues a challenge for a passkey-only sign-in (a
// discoverable credential: the user is not known yet). client is the request's
// client address: one address holds at most a few live sign-in challenges.
func (s *Store) PasskeyBeginLogin(rpID, client string) (PasskeyRequest, error) {
	if rpID == "" {
		return PasskeyRequest{}, ErrPasskeyUnavailable
	}
	chal, err := s.passkeyChallenges.issue(s.now(), PurposeLogin, 0, rpID, client, nil)
	return PasskeyRequest{Challenge: chal, RPID: rpID, Allow: []string{}, TimeoutMS: int(PasskeyChallengeTTL / time.Millisecond)}, err
}

// PasskeyBeginSecondFactor issues a challenge for the second factor of the
// pending user, with the user's passkeys for rpID as allowCredentials. A user
// without one gets ErrNoSuchPasskey.
func (s *Store) PasskeyBeginSecondFactor(ctx context.Context, userID int64, rpID string) (PasskeyRequest, error) {
	if rpID == "" {
		return PasskeyRequest{}, ErrPasskeyUnavailable
	}
	ids, err := s.credentialIDs(ctx, userID, rpID)
	if err != nil {
		return PasskeyRequest{}, err
	}
	if len(ids) == 0 {
		return PasskeyRequest{}, ErrNoSuchPasskey
	}
	chal, err := s.passkeyChallenges.issue(s.now(), PurposeSecondFactor, userID, rpID, "", nil)
	return PasskeyRequest{Challenge: chal, RPID: rpID, Allow: ids, TimeoutMS: int(PasskeyChallengeTTL / time.Millisecond)}, err
}

// passkeyUse is a verified assertion, waiting to be recorded in the sign-in's
// transaction (the counter moves with a compare-and-set).
type passkeyUse struct {
	id, userID int64
	oldCount   int64
	newCount   uint32
	// settle is the user handle to store for a passkey saved before ADR 0057, whose
	// stored handle may be a wrong one. nil: nothing to settle.
	settle []byte
}

func (u passkeyUse) record(ctx context.Context, tx *sql.Tx, now int64) error {
	res, err := tx.ExecContext(ctx, `UPDATE passkeys SET sign_count = ?, last_used_at = ? WHERE id = ? AND sign_count = ?`, int64(u.newCount), now, u.id, u.oldCount)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrPasskeyCounter // another sign-in moved the counter first
	}
	if u.settle == nil {
		return nil
	}
	// Once, and never the handle of somebody else. A sign-in beside this one may have
	// settled the same handle already.
	res, err = tx.ExecContext(ctx, `UPDATE passkeys SET user_handle = ?1, handle_unsure = 0
		WHERE id = ?2 AND (handle_unsure = 1 OR user_handle = ?1)
		AND NOT EXISTS (SELECT 1 FROM passkeys o WHERE o.user_handle = ?1 AND o.user_id <> passkeys.user_id)`, u.settle, u.id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return refusedHandle
	}
	return nil
}

// checkPasskey verifies an assertion for purpose. For PurposeLogin, wantUser is 0
// and the user comes from the credential; for PurposeSecondFactor the credential
// must belong to wantUser. The challenge is used up whatever the outcome. The
// user must be able to sign in (password and confirmed TOTP: plan 0013 D8).
func (s *Store) checkPasskey(ctx context.Context, in PasskeyAssertion, p PasskeyPurpose, wantUser int64, rpID, origin string) (passkeyUse, error) {
	var u passkeyUse
	if rpID == "" {
		return u, ErrPasskeyUnavailable
	}
	now := s.now()
	d, err := decodeAssertion(in, origin)
	if err != nil {
		return u, err
	}
	if _, ok := s.passkeyChallenges.take(now, d.challenge, p, wantUser, rpID); !ok {
		return u, ErrPasskeyChallenge
	}
	var spki, handle []byte
	var alg int
	var unsure bool
	err = s.st.R.QueryRowContext(ctx, `SELECT p.id, p.user_id, p.public_key, p.algorithm, p.sign_count, p.user_handle, p.handle_unsure FROM passkeys p
		JOIN users u ON u.id = p.user_id AND u.password_hash IS NOT NULL AND u.totp_confirmed_at IS NOT NULL
		WHERE p.credential_id = ? AND p.rp_id = ?`, d.credID, rpID).Scan(&u.id, &u.userID, &spki, &alg, &u.oldCount, &handle, &unsure)
	if errors.Is(err, sql.ErrNoRows) {
		return passkeyUse{}, refusedCredential
	}
	if err != nil {
		return passkeyUse{}, err
	}
	if wantUser != 0 && u.userID != wantUser {
		return passkeyUse{}, refusedOtherUser
	}
	if err := checkAssertion(d, rpID, p == PurposeLogin, spki, alg); err != nil {
		return passkeyUse{}, err
	}
	if !counterOK(u.oldCount, d.ad.counter) {
		return u, ErrPasskeyCounter
	}
	// Last, when all that the passkey signs has passed. The handle is not signed, and one that
	// is not sent is accepted: the credential id names the account. So this finds a mix-up,
	// it does not prove who signs in, and settling it once opens nothing (ADR 0057).
	switch {
	case len(d.userHandle) == 0:
	case unsure && len(d.userHandle) == userHandleLen:
		u.settle = d.userHandle
	case !bytes.Equal(d.userHandle, handle):
		return passkeyUse{}, refusedHandle
	}
	u.newCount = d.ad.counter
	return u, nil
}

// PasskeyLoginError carries the user a passkey-only failure belongs to (0 when
// the credential is unknown), for the back-off key and the denied row.
type PasskeyLoginError struct {
	Err    error
	UserID int64
}

func (e *PasskeyLoginError) Error() string { return e.Err.Error() }
func (e *PasskeyLoginError) Unwrap() error { return e.Err }

// PasskeyLogin is a passkey-only sign-in (user verification required). It
// verifies the assertion and, in one transaction, records the counter and mints a
// NEW session exactly like CompleteLogin does.
func (s *Store) PasskeyLogin(ctx context.Context, in PasskeyAssertion, rpID, origin, oldSession, ipKey, userAgent string) (LoginResult, error) {
	u, err := s.checkPasskey(ctx, in, PurposeLogin, 0, rpID, origin)
	if err != nil {
		return LoginResult{}, &PasskeyLoginError{Err: err, UserID: u.userID}
	}
	var out LoginResult
	err = s.write(ctx, func(tx *sql.Tx) error {
		now := s.now().Unix()
		var canSignIn bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id = ? AND password_hash IS NOT NULL AND totp_confirmed_at IS NOT NULL)`, u.userID).Scan(&canSignIn); err != nil {
			return err
		}
		if !canSignIn {
			return refusedAccount
		}
		if err := u.record(ctx, tx, now); err != nil {
			return err
		}
		var err error
		out, err = s.finishLoginTx(ctx, tx, u.userID, oldSession, ipKey, userAgent, now)
		return err
	})
	if err != nil {
		return LoginResult{}, &PasskeyLoginError{Err: err, UserID: u.userID}
	}
	s.replacedSession(out)
	return out, nil
}

// PasskeyUserID is the user a credential id belongs to on rpID (0 when unknown).
// The sign-in handler uses it to pick the back-off key before verifying.
func (s *Store) PasskeyUserID(ctx context.Context, credentialID, rpID string) int64 {
	id, err := b64(credentialID, maxCredentialID)
	if err != nil {
		return 0
	}
	var uid int64
	_ = s.st.R.QueryRowContext(ctx, `SELECT user_id FROM passkeys WHERE credential_id = ? AND rp_id = ?`, id, rpID).Scan(&uid)
	return uid
}

// HasUsablePasskey reports whether the user has a passkey for rpID.
func (s *Store) HasUsablePasskey(ctx context.Context, userID int64, rpID string) bool {
	if rpID == "" {
		return false
	}
	var ok bool
	_ = s.st.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM passkeys WHERE user_id = ? AND rp_id = ?)`, userID, rpID).Scan(&ok)
	return ok
}
