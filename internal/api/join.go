package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/limits"
)

// The two steps of joining by an invitation (plan 0039). Neither takes a credential: the
// invitation's token is the proof, in the body, with setup's limits per address.

// joinError maps the errors of the two steps; a wrong token counts against the address.
func (a *authAPI) joinError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, auth.ErrInviteInvalid) {
		a.failIP(r, false)
		a.denied(r.Context(), "auth.join", "", r, "invitation")
		WriteError(w, http.StatusUnauthorized, "invalid_token", "This invitation link is wrong, was already used or has expired. Ask an administrator for a new one.")
		return
	}
	a.setupError(w, r, err, "auth.join", "")
}

// rejectInviteInURL is setup's rejectTokenInURL with the words for an invitation.
func rejectInviteInURL(w http.ResponseWriter, r *http.Request) bool {
	q := r.URL.Query()
	if q.Has("token") || q.Has("access_token") {
		WriteError(w, http.StatusBadRequest, "invalid_input", "send the invitation token in the request body, never in the URL")
		return true
	}
	return false
}

func (a *authAPI) joinBegin(w http.ResponseWriter, r *http.Request) {
	if rejectInviteInURL(w, r) {
		return
	}
	var in struct {
		Token string `json:"token"`
	}
	if !decode(w, r, &in) || !a.checkIP(w, r, false) {
		return
	}
	name, res, err := a.Auth.JoinBegin(r.Context(), in.Token)
	if err != nil {
		a.joinError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]string{"username": name, "enrollment_id": res.EnrollmentID, "secret": res.Secret, "otpauth_uri": res.URI})
}

func (a *authAPI) joinComplete(w http.ResponseWriter, r *http.Request) {
	if rejectInviteInURL(w, r) {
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
	if !a.checkIP(w, r, false) {
		return
	}
	req := auth.JoinComplete{Token: in.Token, EnrollmentID: in.EnrollmentID, Password: in.Password, Code: in.Code,
		IPKey: limits.ClientIP(r), UserAgent: r.UserAgent(), HostKind: hostKind(r.Host)}
	name, err := a.Auth.PrecheckJoin(r.Context(), req)
	if err != nil {
		a.joinError(w, r, err)
		return
	}
	if p.OldSessionSecret != "" { // revoke an old session before minting anything
		_ = a.Auth.RevokeSession(r.Context(), p.OldSessionSecret)
		ClearCookie(w, SessionCookie)
	}
	out, err := execute(r.Context(), a, "anonymous", "anonymous:auth.join", "auth.join", name,
		map[string]any{"username": name, "ip_key": req.IPKey, "method": "invitation"},
		func(ctx context.Context) (auth.JoinResult, error) { return a.Auth.JoinComplete(ctx, req) })
	if errors.Is(err, audit.ErrAuditUnavailable) {
		a.auditDown(w)
		return
	}
	if err != nil && !errors.Is(err, audit.ErrAuditOutcome) || err != nil && out.Value.SessionSecret == "" {
		a.joinError(w, r, err)
		return
	}
	a.resetIP(r)
	res := out.Value
	a.Log.Warn("a member joined", "username", res.Username, "from", req.IPKey)
	if a.Joined != nil {
		a.Joined(res.UserID, res.Username)
	}
	resp := map[string]any{"username": res.Username, "recovery_codes": res.RecoveryCodes, "csrf": a.startSession(w, res.SessionSecret)}
	if err != nil {
		resp["audit"] = "unrecorded"
	}
	WriteJSON(w, http.StatusOK, resp)
}
