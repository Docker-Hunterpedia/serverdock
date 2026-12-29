package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/limits"
)

// Passkey sign-in (plan 0013). Every ceremony is refused off the panel domain:
// the RP ID is the committed panel domain and the expected origin is https:// +
// the request's Host, which must name that domain.

// passkeyUnknownBucket is the shared per-account bucket for credential ids that
// belong to nobody (the <unknown> rule of plan 0003).
const passkeyUnknownBucket = "passkey:<unknown>"

func (a *authAPI) passkeyRP(r *http.Request) (rpID, origin string, ok bool) {
	if a.PanelDomain == nil {
		return "", "", false
	}
	return auth.PasskeyOrigin(r.Host, a.PanelDomain())
}

func passkeyUnavailable(w http.ResponseWriter) {
	WriteError(w, http.StatusConflict, "passkey_unavailable", "Passkeys work only on the panel's domain.")
}

// passkeyBegin is POST /api/v1/auth/passkey/begin: a challenge for a passkey-only
// sign-in (a discoverable credential, user verification required).
func (a *authAPI) passkeyBegin(w http.ResponseWriter, r *http.Request) {
	var in struct{}
	if !decode(w, r, &in) {
		return
	}
	rpID, _, ok := a.passkeyRP(r)
	if !ok {
		passkeyUnavailable(w)
		return
	}
	if exists, err := a.Auth.AdminExists(r.Context()); err != nil || !exists {
		WriteError(w, http.StatusNotFound, "not_found", "no such route")
		return
	}
	if !a.checkIP(w, r, false) {
		return
	}
	// Every request, answered or refused as busy, counts: a challenge costs a slot for 2 minutes (at most 32 live), so every one counts against the address like a failed
	// sign-in does; a passkey sign-in that works resets it. No SignInFailed hook: opening the sheet is not a wrong answer.
	a.Limits.IP64.Fail(limits.ClientIP(r), false)
	a.Limits.IP48.Fail(limits.ClientIP48(r), false)
	req, err := a.Auth.PasskeyBeginLogin(rpID, limits.ClientIP(r))
	if errors.Is(err, auth.ErrPasskeyBusy) {
		w.Header().Set("Retry-After", "5")
		WriteError(w, http.StatusServiceUnavailable, "busy", "Too many passkey requests are in progress. Try again in a moment.")
		return
	}
	if err != nil {
		a.Log.Error("passkey challenge failed", "err", err.Error())
		WriteError(w, http.StatusInternalServerError, "internal", "could not start the passkey sign-in")
		return
	}
	WriteJSON(w, http.StatusOK, req)
}

// passkeyLogin is POST /api/v1/auth/passkey/login: a passkey-only sign-in.
func (a *authAPI) passkeyLogin(w http.ResponseWriter, r *http.Request) {
	p := PrincipalFrom(r.Context())
	var in struct {
		Assertion auth.PasskeyAssertion `json:"assertion"`
	}
	if !decode(w, r, &in) {
		return
	}
	ctx := r.Context()
	rpID, origin, ok := a.passkeyRP(r)
	if !ok {
		passkeyUnavailable(w)
		return
	}
	a.hygiene(w, r, p)
	uid := a.Auth.PasskeyUserID(ctx, in.Assertion.CredentialID, rpID)
	known := false
	acct := passkeyUnknownBucket
	if uid != 0 {
		known, _ = a.Auth.KnownIP(ctx, uid, limits.ClientIP(r))
		acct = "user:" + strconv.FormatInt(uid, 10)
	}
	if !a.checkIP(w, r, known) {
		return
	}
	if wait := a.Limits.Account2FA.Check(acct, false); wait > 0 {
		tooMany(w, wait)
		return
	}
	username := ""
	if uid != 0 {
		username, _ = a.Auth.Username(ctx, uid)
	}
	ipKey := limits.ClientIP(r)
	var res auth.LoginResult
	var err error
	if uid == 0 {
		// No intent row for a credential nobody owns: the attempt is checked (and so
		// its challenge used up) and recorded as a denial below.
		res, err = a.Auth.PasskeyLogin(ctx, in.Assertion, rpID, origin, p.OldSessionSecret, ipKey, r.UserAgent())
	} else {
		kind, id := userActor(uid)
		var out audit.Outcome[auth.LoginResult]
		out, err = execute(ctx, a, kind, id, "auth.login", username, map[string]any{"username": username, "ip_key": ipKey, "method": "passkey_only"},
			func(ctx context.Context) (auth.LoginResult, error) {
				return a.Auth.PasskeyLogin(ctx, in.Assertion, rpID, origin, p.OldSessionSecret, ipKey, r.UserAgent())
			})
		res = out.Value
		if errors.Is(err, audit.ErrAuditUnavailable) {
			a.auditDown(w)
			return
		}
	}
	unrecorded := errors.Is(err, audit.ErrAuditOutcome) && res.SessionSecret != ""
	if err != nil && !unrecorded {
		switch {
		case errors.Is(err, auth.ErrPasskeyChallenge):
			WriteError(w, http.StatusConflict, "passkey_expired", "The passkey request expired or was already used. Try again.")
		case errors.Is(err, auth.ErrPasskeyCounter):
			a.failIP(r, known)
			a.Limits.Account2FA.Fail(acct, false)
			a.denied(ctx, "auth.login", username, r, "passkey_counter", "counter")
			WriteError(w, http.StatusUnauthorized, "passkey_counter", "This passkey's signature counter went backwards, so it may have been copied. Sign in another way, then check your passkeys in Settings › Security.")
		case errors.Is(err, auth.ErrPasskeyInvalid), errors.Is(err, auth.ErrPasskeyUnavailable):
			a.failIP(r, known)
			a.Limits.Account2FA.Fail(acct, false)
			a.denied(ctx, "auth.login", username, r, "passkey_only", auth.PasskeyRefusalReason(err))
			WriteError(w, http.StatusUnauthorized, "passkey_invalid", "That passkey was not accepted. Try another one, or sign in with your password.")
		default:
			a.Log.Error("passkey sign-in failed", "err", err.Error())
			WriteError(w, http.StatusInternalServerError, "internal", "could not sign in")
		}
		return
	}
	a.resetIP(r)
	a.Limits.Account2FA.Reset(acct)
	if username != "" {
		a.Limits.AccountPassword.Reset("user:" + strings.ToLower(username))
	}
	ClearCookie(w, PendingCookie)
	resp := map[string]any{"username": username, "csrf": a.startSession(w, res.SessionSecret), "notice": res.Session.Notice,
		"mfa_fresh_until": res.Session.MFAFreshUntil.Format(time.RFC3339)}
	if unrecorded {
		resp["audit"] = "unrecorded"
	}
	WriteJSON(w, http.StatusOK, resp)
}

// twoFAPasskeyBegin is POST /api/v1/auth/2fa/passkey/begin: a challenge for the
// pending user's passkeys, as the second factor after the password.
func (a *authAPI) twoFAPasskeyBegin(w http.ResponseWriter, r *http.Request) {
	p := PrincipalFrom(r.Context())
	var in struct{}
	if !decode(w, r, &in) {
		return
	}
	rpID, _, ok := a.passkeyRP(r)
	if !ok {
		passkeyUnavailable(w)
		return
	}
	req, err := a.Auth.PasskeyBeginSecondFactor(r.Context(), p.PendingUserID, rpID)
	switch {
	case errors.Is(err, auth.ErrNoSuchPasskey):
		WriteError(w, http.StatusConflict, "no_passkey", "You have no passkey for this address. Use a code from your authenticator app.")
	case errors.Is(err, auth.ErrPasskeyBusy):
		w.Header().Set("Retry-After", "5")
		WriteError(w, http.StatusServiceUnavailable, "busy", "Too many passkey requests are in progress. Try again in a moment.")
	case err != nil:
		a.Log.Error("passkey challenge failed", "err", err.Error())
		WriteError(w, http.StatusInternalServerError, "internal", "could not start the passkey step")
	default:
		WriteJSON(w, http.StatusOK, req)
	}
}
