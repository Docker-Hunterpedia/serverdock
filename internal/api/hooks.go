package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/limits"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
)

// The webhook routes (plan 0007): POST /api/v1/hooks/github (the GitHub App) and
// POST /api/v1/hooks/{id} (a service's generic webhook). Their credential is the
// delivery's signature (AuthKind Signature): no cookie or token is read. The body is
// read with a 2 MiB cap and verified BEFORE it is parsed; then each call it asks for
// runs as the webhook actor bound to one service, through the registry, so the
// policy table applies (only builds.start, WebhookAllowed, for that one service).

// Hooks verifies deliveries (*webhook.Resolver and *github.App behind one value).
type Hooks interface {
	Generic(ctx context.Context, id string, h http.Header, body []byte) ([]webhook.Call, error)
	GitHub(ctx context.Context, h http.Header, body []byte) ([]webhook.Call, error)
}

// hookResult is one call's outcome in the answer.
type hookResult struct {
	Service string          `json:"service"`
	Data    json.RawMessage `json:"data,omitempty"`
	Error   string          `json:"error,omitempty"`
}

func (s *Server) hookHandler(github bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.Hooks == nil || s.cfg.Actions == nil {
			WriteError(w, http.StatusNotFound, "not_found", "webhooks are not available on this server")
			return
		}
		// Failed deliveries count against the client's address, like bad API tokens:
		// a guesser is stopped before any lookup or HMAC.
		ip := limits.ClientIP(r)
		if blocked, wait := s.badTokens.BlockedIfTracked(ip); blocked {
			tooMany(w, wait)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, webhook.MaxBody))
		if err != nil {
			WriteError(w, http.StatusRequestEntityTooLarge, "too_large", "the delivery is larger than 2 MiB")
			return
		}
		var calls []webhook.Call
		if github {
			calls, err = s.cfg.Hooks.GitHub(r.Context(), r.Header, body)
		} else {
			calls, err = s.cfg.Hooks.Generic(r.Context(), r.PathValue("id"), r.Header, body)
		}
		var ignored webhook.Ignored // verified, and nothing to start
		switch {
		case errors.As(err, &ignored):
			calls = nil
		case errors.Is(err, webhook.ErrUnauthorized):
			s.badTokens.Take(ip)
			WriteError(w, http.StatusUnauthorized, "unauthenticated", "the delivery could not be verified")
			return
		case errors.Is(err, webhook.ErrBusy):
			WriteError(w, http.StatusTooManyRequests, "rate_limited", "too many deliveries; try again later")
			return
		case err != nil:
			WriteError(w, http.StatusBadRequest, "invalid_input", "the delivery could not be read")
			return
		}
		out := struct {
			Accepted int          `json:"accepted"`
			Ignored  string       `json:"ignored,omitempty"`
			Results  []hookResult `json:"results"`
		}{Ignored: string(ignored), Results: []hookResult{}}
		status := http.StatusAccepted
		for _, c := range calls {
			actor := actions.WebhookActor(c.ActorID, c.Target)
			if peer, ok := limits.PeerAddr(r); ok {
				actor = actor.WithPeer(peer) // recorded as sender_ip in the audit row
			}
			res, err := s.cfg.Actions.Invoke(r.Context(), actor, c.Action, c.Input, actions.Options{RequestID: newRequestID()})
			hr := hookResult{Service: c.Target}
			if err != nil && !errors.Is(err, audit.ErrAuditOutcome) { // that one ran; only its audit row is missing
				hr.Error = webhookErrorText(err)
				// A pull request's event that was not recorded is lost unless it is sent again:
				// the Git host's list of deliveries must show it (plan 0045). Only for a failure
				// of ours, where sending again helps: a refusal (a quota, a bad time) is
				// answered as before.
				if c.Action == webhook.PullAction && !refused(err) {
					status = http.StatusServiceUnavailable
				}
				if c.Forget != nil {
					if ferr := c.Forget(context.WithoutCancel(r.Context())); ferr != nil && s.cfg.Log != nil {
						s.cfg.Log.Warn("a delivery that started no build stays remembered, so sending it again does nothing", "service", c.Target, "err", ferr.Error())
					}
				}
			} else {
				out.Accepted++
				hr.Data, _ = json.Marshal(res.Out)
			}
			out.Results = append(out.Results, hr)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(out)
	})
}

// refused: the call was judged and refused, rather than failed.
func refused(err error) bool {
	var ue *actions.UserError
	var de *actions.DeniedError
	// "Unavailable" is not one: ServerDock was not able to, for instance while it updates.
	return errors.As(err, &ue) && !errors.Is(err, actions.ErrUnavailable) || errors.As(err, &de) || errors.Is(err, actions.ErrInvalidInput)
}

// webhookErrorText is what a sender is told about a call that did not run: the
// user-facing text of a refusal, never an internal error.
func webhookErrorText(err error) string {
	var ue *actions.UserError
	var de *actions.DeniedError
	switch {
	case errors.As(err, &ue):
		return ue.Msg
	case errors.As(err, &de):
		return "refused: " + de.Reason
	case errors.Is(err, actions.ErrInvalidInput):
		return "the request is not valid"
	}
	return "the build could not be queued"
}
