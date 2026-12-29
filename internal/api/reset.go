package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/limits"
)

// The two steps of a new login after `serverdock admin reset-login` (plan 0055 D11). Neither
// takes a credential: the code is the proof, in the body, with setup's limits per address.

// LoginResetDeps is what the server adds to the two steps.
type LoginResetDeps struct {
	// Apply carries out what the console left waiting, at most once a second.
	Apply func(ctx context.Context)
	// Record writes the alert of a new login in the completion's transaction.
	Record func(ctx context.Context, tx *sql.Tx, userID int64, username string) error
	// Done hears that a new login was made. It must not block.
	Done func(userID int64, username string)
}

const resetWrong = "This reset code is wrong, was already used or has expired. Run the reset command on the server again."

func (a *authAPI) resetError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, auth.ErrResetInvalid) {
		a.failIP(r, false)
		a.denied(r.Context(), "auth.login_reset_complete", "", r, "reset-code")
		WriteError(w, http.StatusUnauthorized, "invalid_token", resetWrong)
		return
	}
	a.setupError(w, r, err, "auth.login_reset_complete", "")
}

func rejectCodeInURL(w http.ResponseWriter, r *http.Request) bool {
	q := r.URL.Query()
	if q.Has("code") || q.Has("token") || q.Has("access_token") {
		WriteError(w, http.StatusBadRequest, "invalid_input", "send the reset code in the request body, never in the URL")
		return true
	}
	return false
}

// resetGate is what both steps do first: apply what the console left, BEFORE the limits, then
// turn away an empty code (the command's own request) without counting it.
func (a *authAPI) resetGate(w http.ResponseWriter, r *http.Request, code string) bool {
	if a.Reset.Apply != nil {
		a.Reset.Apply(r.Context())
	}
	if strings.TrimSpace(code) == "" {
		WriteError(w, http.StatusUnauthorized, "invalid_token", resetWrong)
		return false
	}
	return a.checkIP(w, r, false)
}

func (a *authAPI) resetBegin(w http.ResponseWriter, r *http.Request) {
	if rejectCodeInURL(w, r) {
		return
	}
	var in struct {
		Token string `json:"token"`
	}
	if !decode(w, r, &in) || !a.resetGate(w, r, in.Token) {
		return
	}
	name, res, err := a.Auth.ResetBegin(r.Context(), in.Token)
	if err != nil {
		a.resetError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]string{"username": name, "enrollment_id": res.EnrollmentID, "secret": res.Secret, "otpauth_uri": res.URI})
}

func (a *authAPI) resetComplete(w http.ResponseWriter, r *http.Request) {
	if rejectCodeInURL(w, r) {
		return
	}
	p := PrincipalFrom(r.Context())
	var in struct {
		Token        string `json:"token"`
		EnrollmentID string `json:"enrollment_id"`
		Password     string `json:"password"`
		Code         string `json:"code"`
	}
	if !decode(w, r, &in) {
		return
	}
	a.hygiene(w, r, p)
	if !a.resetGate(w, r, in.Token) {
		return
	}
	req := auth.ResetComplete{Code: in.Token, EnrollmentID: in.EnrollmentID, Password: in.Password, TOTP: in.Code,
		IPKey: limits.ClientIP(r), UserAgent: r.UserAgent(), HostKind: hostKind(r.Host), Record: a.Reset.Record}
	name, err := a.Auth.PrecheckReset(r.Context(), req)
	if err != nil {
		a.resetError(w, r, err)
		return
	}
	if p.OldSessionSecret != "" { // revoke an old session before minting anything
		_ = a.Auth.RevokeSession(r.Context(), p.OldSessionSecret)
		ClearCookie(w, SessionCookie)
	}
	out, err := execute(r.Context(), a, "anonymous", "anonymous:auth.login_reset_complete", "auth.login_reset_complete", name,
		map[string]any{"username": name, "ip_key": req.IPKey, "method": "reset-code"},
		func(ctx context.Context) (auth.JoinResult, error) { return a.Auth.ResetComplete(ctx, req) })
	if errors.Is(err, audit.ErrAuditUnavailable) {
		a.auditDown(w)
		return
	}
	if err != nil && !errors.Is(err, audit.ErrAuditOutcome) || err != nil && out.Value.SessionSecret == "" {
		a.resetError(w, r, err)
		return
	}
	a.resetIP(r)
	res := out.Value
	a.Log.Warn("a new login was made with a reset code", "username", res.Username, "from", req.IPKey)
	if a.Reset.Done != nil {
		a.Reset.Done(res.UserID, res.Username)
	}
	resp := map[string]any{"username": res.Username, "recovery_codes": res.RecoveryCodes, "csrf": a.startSession(w, res.SessionSecret)}
	if err != nil {
		resp["audit"] = "unrecorded"
	}
	WriteJSON(w, http.StatusOK, resp)
}
