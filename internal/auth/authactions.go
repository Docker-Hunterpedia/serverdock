package auth

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// ActionDeps are what the auth actions need beyond the store.
type ActionDeps struct {
	// Hasher hashes and verifies passwords (the process-wide *Hasher).
	Hasher interface {
		Hash(ctx context.Context, password string) (string, error)
		Verify(ctx context.Context, phc, password string) (bool, error)
	}
	// PasswordGate is the account-password back-off (the same instance the sign-in
	// uses), so a stolen session cannot guess the current password faster than a login.
	PasswordGate interface {
		Check(key string, bypassFull bool) time.Duration
		Fail(key string, bypassFull bool) (time.Duration, bool)
		Reset(key string)
	}
	// PersonJobs, when set, cancels the jobs of a person who is signed out, removed or given
	// another role, in that change's transaction.
	PersonJobs PersonJobCanceller
	// OnPromoted, if set, hears that a member became an administrator (a loud alert). It must
	// not block.
	OnPromoted func(userID int64, username string)
	// Jobs, when set, cancels the jobs a revoked session queued, in the same
	// transaction that deletes the session (explicit auth.sessions_revoke only;
	// signing out or expiry leaves them). The jobs scheduler implements it.
	Jobs JobCanceller
	// OnReenrolled, if set, is called after an administrator's auth.totp_reenroll_confirm
	// succeeded (never a member's: it feeds the panel domain's checklist), with
	// the normalised Host of the request ("" when unknown). The panel domain's re-secure
	// checklist uses it (plan 0006 D14). It never fails the action.
	OnReenrolled func(ctx context.Context, host string)
	// OnReenrollBegun, if set, is called after auth.totp_reenroll_begin succeeded, with the
	// request's normalised Host: the enrolment started there is the one the checklist counts.
	OnReenrollBegun func(ctx context.Context, host string)
	// PanelDomain is the committed panel domain ("" when there is none): the passkey
	// RP ID (plan 0013 D4). Nil means passkeys are never available.
	PanelDomain func() string
}

// passkeyRP is the RP ID and origin the actor's request allows, or ErrPasskeyUnavailable.
func (d ActionDeps) passkeyRP(c actions.Call) (rpID, origin string, err error) {
	if d.PanelDomain == nil {
		return "", "", ErrPasskeyUnavailable
	}
	rpID, origin, ok := PasskeyOrigin(c.Actor.RequestHost(), d.PanelDomain())
	if !ok {
		return "", "", ErrPasskeyUnavailable
	}
	return rpID, origin, nil
}

func (d ActionDeps) panelDomain() string {
	if d.PanelDomain == nil {
		return ""
	}
	return d.PanelDomain()
}

// Errors of the auth actions.
var (
	ErrWrongPassword = errors.New("the current password is wrong")
	ErrRateLimited   = errors.New("too many attempts; try again later")
)

type none = actions.None

func userID(c actions.Call) (int64, error) {
	if c.Actor.Kind() != actions.KindUser {
		return 0, errors.New("a signed-in user is required")
	}
	return strconv.ParseInt(c.Actor.ID(), 10, 64)
}

// ---- inputs and outputs ----------------------------------------------------------

// TokenCreateIn is the input of tokens.create.
type TokenCreateIn struct {
	Name          string   `json:"name" doc:"what the token is for" sd:"audit"`
	Scope         string   `json:"scope" doc:"read, write or admin" sd:"audit"`
	ExpiresInDays int      `json:"expires_in_days,omitempty" doc:"1 to 365; default 90"`
	CanPropose    bool     `json:"can_propose,omitempty" sd:"audit" doc:"read scope only: an AI client with this token may ask for changes over MCP. Nothing is done before an admin approves it in the panel"`
	CanReadLogs   bool     `json:"can_read_logs,omitempty" sd:"audit" doc:"read scope only, administrators only: an AI client with this token may read logs of the projects in log_projects over MCP. The lines leave this server"`
	LogProjects   []string `json:"log_projects,omitempty" sd:"audit" doc:"with can_read_logs: 1 to 20 project names; there is no way to name all"`
	UploadService string   `json:"upload_service,omitempty" sd:"audit" doc:"<project>/<service>, with write scope: the token may only upload to this app (serverdock up) and read its builds and deploys"`
}

// Validate implements actions.Validator.
func (i TokenCreateIn) Validate() error {
	_, err := ValidateTokenRequest(i.Name, i.Scope, i.ExpiresInDays, i.CanPropose)
	if err == nil && i.CanReadLogs != (len(i.LogProjects) > 0) {
		err = errors.Join(ErrInvalidToken, errors.New("can_read_logs needs log_projects, 1 to 20 project names, and log_projects needs can_read_logs"))
	}
	if err == nil {
		err = validateLogProjects(i.Scope, i.LogProjects)
	}
	if err == nil && i.UploadService != "" {
		project, service, ok := strings.Cut(i.UploadService, "/")
		if i.Scope != "write" || !ok || project == "" || service == "" || strings.Contains(service, "/") || len(i.UploadService) > 200 {
			return errors.Join(ErrInvalidToken, errors.New("upload_service is <project>/<service>, with write scope"))
		}
	}
	return err
}

// TokenCreateOut is returned once: the plaintext token is not retrievable again.
type TokenCreateOut struct {
	ID        int64     `json:"id"`
	Token     string    `json:"token" doc:"shown once"`
	Prefix    string    `json:"prefix"`
	Scope     string    `json:"scope"`
	ExpiresAt time.Time `json:"expires_at"`
}

// TokenInfo is a listed token (never its hash).
type TokenInfo struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Scope      string     `json:"scope"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	Revoked    bool       `json:"revoked"`
	CanPropose bool       `json:"can_propose,omitempty" doc:"it may ask for changes over MCP, which an admin approves or rejects"`
	// LogProjects are set for a token whose AI client may read logs.
	LogProjects []string `json:"log_projects,omitempty" doc:"the projects whose logs an AI client with this token may read"`
	UploadOnly  bool     `json:"upload_only,omitempty" doc:"it may only upload to one app"`
	// UploadService is empty when that app was deleted.
	UploadService string `json:"upload_service,omitempty" doc:"the app it may upload to"`
}

// TokenListOut is the output of tokens.list.
type TokenListOut struct {
	Tokens []TokenInfo `json:"tokens"`
}

// TokenRevokeIn is the input of tokens.revoke.
type TokenRevokeIn struct {
	ID int64 `json:"id"`
}

// Validate implements actions.Validator.
func (i TokenRevokeIn) Validate() error {
	if i.ID <= 0 {
		return errors.New("id is required")
	}
	return nil
}

// RevokedOut is the output of the revoke actions.
type RevokedOut struct {
	Revoked int64 `json:"revoked"`
}

// PasswordChangeIn is the input of auth.password_change.
type PasswordChangeIn struct {
	CurrentPassword string `json:"current_password" sd:"secret"`
	NewPassword     string `json:"new_password" sd:"secret"`
	KeepTokens      bool   `json:"keep_tokens,omitempty" doc:"keep API tokens; set this only when rotating routinely, not after a suspected compromise"`
}

// Validate implements actions.Validator.
func (i PasswordChangeIn) Validate() error {
	if i.CurrentPassword == "" || i.NewPassword == "" {
		return errors.New("current_password and new_password are required")
	}
	return nil
}

// ChangedOut says what a password or authenticator change revoked.
type ChangedOut struct {
	SessionsRevoked int64 `json:"sessions_revoked"`
	TokensRevoked   int64 `json:"tokens_revoked"`
}

// ReenrollBeginOut is the pending enrolment (shown once).
type ReenrollBeginOut struct {
	EnrollmentID string `json:"enrollment_id"`
	Secret       string `json:"secret"`
	OtpauthURI   string `json:"otpauth_uri"`
}

// ReenrollConfirmIn is the input of auth.totp_reenroll_confirm.
type ReenrollConfirmIn struct {
	EnrollmentID string `json:"enrollment_id" sd:"secret"`
	Code         string `json:"code" sd:"secret"`
	// KeepTokens is deliberately untagged, so it is recorded in the audit row.
	KeepTokens bool `json:"keep_tokens,omitempty" doc:"keep API tokens; set this only when rotating routinely, not after a suspected compromise"`
}

// Validate implements actions.Validator.
func (i ReenrollConfirmIn) Validate() error {
	if i.EnrollmentID == "" || i.Code == "" {
		return errors.New("enrollment_id and code are required")
	}
	return nil
}

// RecoveryOut holds the new recovery codes (shown once).
type RecoveryOut struct {
	Codes []string `json:"codes"`
}

// SessionInfoOut is the output of auth.session_info.
type SessionInfoOut struct {
	Username          string    `json:"username"`
	PublicID          string    `json:"public_id"`
	MFAFreshUntil     time.Time `json:"mfa_fresh_until" doc:"how long the last two-factor code counts: only changing how you sign in, who administers or the backup passphrase asks for a new one after it"`
	IdleExpiresAt     time.Time `json:"idle_expires_at"`
	AbsExpiresAt      time.Time `json:"abs_expires_at"`
	Notice            Notice    `json:"notice"`
	RecoveryCodesLeft int       `json:"recovery_codes_left"`
	// AdminCreatedAt and AdminCreatedFrom say when and from where first-run setup
	// was completed (docs/security.md G5). Zero and empty when unknown (a reset
	// admin that was created before this was recorded).
	AdminCreatedAt   time.Time `json:"admin_created_at"`
	AdminCreatedFrom string    `json:"admin_created_from"`
}

// SessionRow is a listed session.
type SessionRow struct {
	PublicID   string    `json:"public_id"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	IPKey      string    `json:"ip_key"`
	UserAgent  string    `json:"user_agent"`
	Current    bool      `json:"current"`
}

// SessionsListOut is the output of auth.sessions_list.
type SessionsListOut struct {
	Sessions []SessionRow `json:"sessions"`
}

// SessionsRevokeIn is the input of auth.sessions_revoke: one session by public id,
// or every session but the current one.
type SessionsRevokeIn struct {
	PublicID  string `json:"public_id,omitempty"`
	AllOthers bool   `json:"all_others,omitempty"`
}

// Validate implements actions.Validator.
func (i SessionsRevokeIn) Validate() error {
	if (i.PublicID == "") == !i.AllOthers {
		return errors.New("give either public_id or all_others")
	}
	return nil
}

// RegisterAuthActions registers the token and account actions. Every one of them
// PasskeysOut is the output of auth.passkeys_list.
type PasskeysOut struct {
	Passkeys []PasskeyInfo `json:"passkeys"`
	// Available is true when this request came to the panel domain, so a passkey can be added here.
	Available bool `json:"available"`
	// PanelDomain is the current panel domain ("" when there is none).
	PanelDomain string `json:"panel_domain"`
}

// PasskeyRegisterIn is the input of auth.passkey_register.
type PasskeyRegisterIn struct {
	Name string `json:"name" doc:"a name for the passkey, 1 to 64 characters" sd:"audit"`
	// Response is not secret (a public key and signed-over client data), but it is
	// kept out of the audit row: it is large and says nothing an auditor needs.
	Response PasskeyRegistration `json:"response" doc:"the browser's registration response, base64url fields" sd:"secret"`
}

// Validate checks the name.
func (i PasskeyRegisterIn) Validate() error { return ValidatePasskeyName(i.Name) }

// PasskeyRemoveIn is the input of auth.passkey_remove.
type PasskeyRemoveIn struct {
	ID int64 `json:"id"`
}

// Validate checks the id.
func (i PasskeyRemoveIn) Validate() error {
	if i.ID <= 0 {
		return errors.New("id must be a passkey id")
	}
	return nil
}

// PasskeyRemovedOut is the output of auth.passkey_remove.
type PasskeyRemovedOut struct {
	Removed int64  `json:"removed"`
	Name    string `json:"name"`
}

// is SessionOnly: no API token, at any scope, can create, list or revoke tokens,
// change the password or the authenticator, or look at sessions. The ones that
// change a credential are Sensitive (audited intent first) and RecentCode (a fresh
// two-factor code), and
// the ones that only remove access (tokens.revoke, auth.sessions_revoke) always
// run even when the audit log is down.
func RegisterAuthActions(r *actions.Registry, s *Store, d ActionDeps) {
	actions.Register(r, actions.Def[none, SessionInfoOut]{
		Name: "auth.session_info", Summary: "The signed-in user, the session's expiry, how long the last two-factor code counts, the sign-in notice and the recovery codes left.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead, SessionOnly: true,
		Execute: func(ctx context.Context, c actions.Call, _ none) (SessionInfoOut, error) {
			uid, err := userID(c)
			if err != nil {
				return SessionInfoOut{}, err
			}
			sess, err := s.SessionByPublicID(ctx, uid, c.Actor.SessionID())
			if err != nil {
				return SessionInfoOut{}, err
			}
			name, _ := s.Username(ctx, uid)
			left, _ := s.RecoveryCodesLeft(ctx, uid)
			from, at, _ := s.AdminCreated(ctx, uid)
			return SessionInfoOut{Username: name, PublicID: sess.PublicID, MFAFreshUntil: sess.MFAFreshUntil, IdleExpiresAt: sess.IdleExpiresAt,
				AbsExpiresAt: sess.AbsExpiresAt, Notice: sess.Notice, RecoveryCodesLeft: left, AdminCreatedAt: at, AdminCreatedFrom: from}, nil
		},
	})

	actions.Register(r, actions.Def[PasswordChangeIn, ChangedOut]{
		Name: "auth.password_change", Summary: "Change the admin password. Ends every session and, unless keep_tokens, revokes every API token.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, RecentCode: true,
		Target: func(PasswordChangeIn) string { return "password" },
		Execute: func(ctx context.Context, c actions.Call, in PasswordChangeIn) (ChangedOut, error) {
			uid, err := userID(c)
			if err != nil {
				return ChangedOut{}, err
			}
			name, err := s.Username(ctx, uid)
			if err != nil {
				return ChangedOut{}, err
			}
			key := "user:" + strings.ToLower(name)
			if d.PasswordGate != nil {
				if wait := d.PasswordGate.Check(key, false); wait > 0 {
					return ChangedOut{}, ErrRateLimited
				}
			}
			phc, err := s.PasswordHash(ctx, uid)
			if err != nil || phc == "" {
				return ChangedOut{}, errors.New("no password is set")
			}
			ok, err := d.Hasher.Verify(ctx, phc, in.CurrentPassword)
			if err != nil {
				return ChangedOut{}, err
			}
			if !ok {
				if d.PasswordGate != nil {
					d.PasswordGate.Fail(key, false)
				}
				return ChangedOut{}, ErrWrongPassword
			}
			if err := CheckPassword(name, in.NewPassword); err != nil {
				return ChangedOut{}, err
			}
			newPHC, err := d.Hasher.Hash(ctx, in.NewPassword)
			if err != nil {
				return ChangedOut{}, err
			}
			sess, toks, err := s.ChangePassword(ctx, uid, phc, newPHC, in.KeepTokens)
			if err != nil {
				return ChangedOut{}, err
			}
			if d.PasswordGate != nil {
				d.PasswordGate.Reset(key)
			}
			return ChangedOut{SessionsRevoked: sess, TokensRevoked: toks}, nil
		},
	})

	actions.Register(r, actions.Def[none, ReenrollBeginOut]{
		Name: "auth.totp_reenroll_begin", Summary: "Start replacing the authenticator: returns a new key and QR link (valid 10 minutes).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, RecentCode: true,
		Target: func(none) string { return "totp" },
		Execute: func(ctx context.Context, c actions.Call, _ none) (ReenrollBeginOut, error) {
			uid, err := userID(c)
			if err != nil {
				return ReenrollBeginOut{}, err
			}
			name, _ := s.Username(ctx, uid)
			res, err := s.ReenrollBegin(ctx, uid, c.Actor.SessionID(), name)
			if err == nil && d.OnReenrollBegun != nil && c.Actor.Admin() {
				d.OnReenrollBegun(ctx, c.Actor.Host())
			}
			return ReenrollBeginOut{EnrollmentID: res.EnrollmentID, Secret: res.Secret, OtpauthURI: res.URI}, err
		},
	})

	actions.Register(r, actions.Def[ReenrollConfirmIn, ChangedOut]{
		Name: "auth.totp_reenroll_confirm", Summary: "Finish replacing the authenticator with a code from the new one. Ends every session and, unless keep_tokens, revokes every API token.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, RecentCode: true,
		Target: func(ReenrollConfirmIn) string { return "totp" },
		// The audit row records the Host the confirmation came to (plan 0006 X5).
		AuditActor: func(a actions.Actor) map[string]any {
			if a.Host() == "" {
				return nil
			}
			return map[string]any{"host": a.Host()}
		},
		Execute: func(ctx context.Context, c actions.Call, in ReenrollConfirmIn) (ChangedOut, error) {
			uid, err := userID(c)
			if err != nil {
				return ChangedOut{}, err
			}
			sess, toks, err := s.ReenrollConfirm(ctx, uid, c.Actor.SessionID(), in.EnrollmentID, in.Code, c.Actor.HostKind(), in.KeepTokens)
			if err == nil && d.OnReenrolled != nil && c.Actor.Admin() {
				d.OnReenrolled(ctx, c.Actor.Host())
			}
			return ChangedOut{SessionsRevoked: sess, TokensRevoked: toks}, err
		},
	})

	actions.Register(r, actions.Def[none, RecoveryOut]{
		Name: "auth.recovery_regenerate", Summary: "Replace all ten recovery codes; the new ones are returned once.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, RecentCode: true,
		Target: func(none) string { return "recovery_codes" },
		Execute: func(ctx context.Context, c actions.Call, _ none) (RecoveryOut, error) {
			uid, err := userID(c)
			if err != nil {
				return RecoveryOut{}, err
			}
			codes, err := s.RegenerateRecoveryCodes(ctx, uid, c.Actor.SessionID())
			return RecoveryOut{Codes: codes}, err
		},
	})

	actions.Register(r, actions.Def[none, SessionsListOut]{
		Name: "auth.sessions_list", Summary: "The signed-in user's sessions.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, c actions.Call, _ none) (SessionsListOut, error) {
			uid, err := userID(c)
			if err != nil {
				return SessionsListOut{}, err
			}
			list, err := s.ListSessions(ctx, uid)
			out := SessionsListOut{Sessions: []SessionRow{}}
			for _, x := range list {
				out.Sessions = append(out.Sessions, SessionRow{PublicID: x.PublicID, CreatedAt: x.CreatedAt, LastSeenAt: x.LastSeenAt,
					IPKey: x.IPKey, UserAgent: x.UserAgent, Current: x.PublicID == c.Actor.SessionID()})
			}
			return out, err
		},
	})

	actions.Register(r, actions.Def[SessionsRevokeIn, RevokedOut]{
		Name: "auth.sessions_revoke", Summary: "Sign out one session by its public id, or every session but this one.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, SessionOnly: true, RemovesAccess: true,
		Target: func(i SessionsRevokeIn) string {
			if i.AllOthers {
				return "all_others"
			}
			return i.PublicID
		},
		Execute: func(ctx context.Context, c actions.Call, in SessionsRevokeIn) (RevokedOut, error) {
			uid, err := userID(c)
			if err != nil {
				return RevokedOut{}, err
			}
			if in.AllOthers {
				if c.Actor.SessionID() == "" {
					return RevokedOut{}, errors.New("all_others needs to know which session is the caller's")
				}
				ids, after, err := s.RevokeOtherSessionsAndJobs(ctx, uid, c.Actor.SessionID(), d.Jobs)
				if err != nil {
					return RevokedOut{}, err
				}
				if after != nil {
					after()
				}
				return RevokedOut{Revoked: int64(len(ids))}, nil
			}
			after, err := s.RevokeSessionAndJobs(ctx, uid, in.PublicID, d.Jobs)
			if err != nil {
				return RevokedOut{}, err
			}
			if after != nil {
				after()
			}
			return RevokedOut{Revoked: 1}, nil
		},
	})

	registerPasskeyActions(r, s, d)
	registerMemberActions(r, s, d)

	actions.Register(r, actions.Def[TokenCreateIn, TokenCreateOut]{
		Name: "tokens.create", Summary: "Create an API token. The token is shown once.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(i TokenCreateIn) string { return i.Name },
		Execute: func(ctx context.Context, c actions.Call, in TokenCreateIn) (TokenCreateOut, error) {
			uid, err := userID(c)
			if err != nil {
				return TokenCreateOut{}, err
			}
			if in.Scope == "admin" && !c.Actor.Admin() {
				return TokenCreateOut{}, &actions.DeniedError{Reason: "needs an administrator: a member's token has read or write scope"}
			}
			if in.UploadService != "" && !c.Actor.Admin() {
				return TokenCreateOut{}, &actions.DeniedError{Reason: "needs an administrator: only an administrator may upload"}
			}
			if in.CanReadLogs && !c.Actor.Admin() {
				return TokenCreateOut{}, &actions.DeniedError{Reason: "needs an administrator: only an administrator may let an AI client read logs"}
			}
			secret, t, err := s.createToken(ctx, uid, c.Actor.SessionID(), in.Name, in.Scope, in.ExpiresInDays, in.CanPropose, in.UploadService, in.LogProjects)
			return TokenCreateOut{ID: t.ID, Token: secret, Prefix: t.Prefix, Scope: t.Scope, ExpiresAt: t.ExpiresAt}, err
		},
	})

	actions.Register(r, actions.Def[none, TokenListOut]{
		Name: "tokens.list", Summary: "The user's API tokens (never the token itself).",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, c actions.Call, _ none) (TokenListOut, error) {
			uid, err := userID(c)
			if err != nil {
				return TokenListOut{}, err
			}
			list, err := s.ListTokens(ctx, uid)
			out := TokenListOut{Tokens: []TokenInfo{}}
			for _, t := range list {
				ti := TokenInfo{ID: t.ID, Name: t.Name, Prefix: t.Prefix, Scope: t.Scope, CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt, Revoked: t.Revoked, CanPropose: t.CanPropose,
					UploadOnly: t.UploadOnly, UploadService: t.UploadService, LogProjects: t.LogProjects}
				if !t.LastUsedAt.IsZero() {
					lu := t.LastUsedAt
					ti.LastUsedAt = &lu
				}
				out.Tokens = append(out.Tokens, ti)
			}
			return out, err
		},
	})

	actions.Register(r, actions.Def[TokenRevokeIn, RevokedOut]{
		Name: "tokens.revoke", Summary: "Revoke an API token.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, RemovesAccess: true,
		Target: func(i TokenRevokeIn) string { return strconv.FormatInt(i.ID, 10) },
		Execute: func(ctx context.Context, c actions.Call, in TokenRevokeIn) (RevokedOut, error) {
			uid, err := userID(c)
			if err != nil {
				return RevokedOut{}, err
			}
			if err := s.RevokeToken(ctx, uid, in.ID); err != nil {
				return RevokedOut{}, err
			}
			return RevokedOut{Revoked: 1}, nil
		},
	})
}

// registerPasskeyActions adds the Settings › Security passkey actions (plan 0013).
// Adding and removing are Sensitive (audited intent first), RecentCode and
// SessionOnly; neither revokes anything else.
func registerPasskeyActions(r *actions.Registry, s *Store, d ActionDeps) {
	actions.Register(r, actions.Def[none, PasskeysOut]{
		Name: "auth.passkeys_list", Summary: "The signed-in user's passkeys (never a key), and whether one can be added on this address.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, c actions.Call, _ none) (PasskeysOut, error) {
			uid, err := userID(c)
			if err != nil {
				return PasskeysOut{}, err
			}
			pd := d.panelDomain()
			list, err := s.ListPasskeys(ctx, uid, pd)
			_, _, rpErr := d.passkeyRP(c)
			return PasskeysOut{Passkeys: list, Available: rpErr == nil, PanelDomain: pd}, err
		},
	})

	actions.Register(r, actions.Def[none, PasskeyCreation]{
		Name: "auth.passkey_register_begin", Summary: "Start adding a passkey on the panel domain: returns the challenge for the browser (valid 2 minutes, single use).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, RecentCode: true,
		Target: func(none) string { return "passkeys" },
		Execute: func(ctx context.Context, c actions.Call, _ none) (PasskeyCreation, error) {
			uid, err := userID(c)
			if err != nil {
				return PasskeyCreation{}, err
			}
			rpID, _, err := d.passkeyRP(c)
			if err != nil {
				return PasskeyCreation{}, err
			}
			return s.PasskeyBeginRegister(ctx, uid, rpID)
		},
	})

	actions.Register(r, actions.Def[PasskeyRegisterIn, PasskeyInfo]{
		Name: "auth.passkey_register", Summary: "Finish adding a passkey with the browser's response. Revokes nothing.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, RecentCode: true,
		Target: func(i PasskeyRegisterIn) string { return "passkey:" + strings.TrimSpace(i.Name) },
		AuditActor: func(a actions.Actor) map[string]any {
			if a.Host() == "" {
				return nil
			}
			return map[string]any{"host": a.Host()}
		},
		Execute: func(ctx context.Context, c actions.Call, in PasskeyRegisterIn) (PasskeyInfo, error) {
			uid, err := userID(c)
			if err != nil {
				return PasskeyInfo{}, err
			}
			rpID, origin, err := d.passkeyRP(c)
			if err != nil {
				return PasskeyInfo{}, err
			}
			return s.RegisterPasskey(ctx, uid, c.Actor.SessionID(), rpID, origin, in.Name, in.Response)
		},
	})

	actions.Register(r, actions.Def[PasskeyRemoveIn, PasskeyRemovedOut]{
		Name: "auth.passkey_remove", Summary: "Remove a passkey. Works on any address, including passkeys of an old panel domain. Revokes nothing else.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, RecentCode: true,
		Target: func(i PasskeyRemoveIn) string { return "passkey:" + strconv.FormatInt(i.ID, 10) },
		Execute: func(ctx context.Context, c actions.Call, in PasskeyRemoveIn) (PasskeyRemovedOut, error) {
			uid, err := userID(c)
			if err != nil {
				return PasskeyRemovedOut{}, err
			}
			name, err := s.RemovePasskey(ctx, uid, in.ID)
			if err != nil {
				return PasskeyRemovedOut{}, err
			}
			return PasskeyRemovedOut{Removed: 1, Name: name}, nil
		},
	})
}
