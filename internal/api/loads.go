package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
)

// PUT /api/v1/loads/{id} takes the file of "Load data" (plan 0057, D1). It is not an action:
// an action's input is at most 64 KiB. The right to send is the right to the id, which
// loads.begin gave after the policy allowed it; the id belongs to the session that asked, a
// signed-in one (with its CSRF token, like every change), and the body is read only once
// both are known.

// LoadReceiver is *loads.Store.
type LoadReceiver interface {
	Check(ctx context.Context, owner loads.Owner, id string) error
	Receive(ctx context.Context, owner loads.Owner, id string, body io.Reader) (loads.Received, error)
}

func (s *Server) loadRoutes() []Route {
	if s.cfg.Loads == nil {
		return nil
	}
	return []Route{{Method: "PUT", Pattern: loadPattern, Auth: Session, Handler: http.HandlerFunc(s.putLoad)}}
}

func (s *Server) putLoad(w http.ResponseWriter, r *http.Request) {
	actor, ok := actorFor(r, PrincipalFrom(r.Context()))
	if !ok || actor.SessionID() == "" {
		WriteError(w, http.StatusUnauthorized, "unauthenticated", "sign in")
		return
	}
	owner, id := loads.Owner{User: actor.ID(), Session: actor.SessionID()}, r.PathValue("id")
	if err := s.cfg.Loads.Check(r.Context(), owner, id); err != nil {
		s.loadFailed(w, err)
		return
	}
	stall, total := s.cfg.UploadStall, s.cfg.UploadTotal
	if stall <= 0 {
		stall = loads.Stall
	}
	if total <= 0 {
		total = loads.Total
	}
	rc := http.NewResponseController(w)
	body := &paced{r: r.Body, rc: rc, stall: stall, end: time.Now().Add(total)}
	// The first reading goes on after the last byte, with no deadline on the connection.
	out, err := s.cfg.Loads.Receive(r.Context(), owner, id, &thenFree{r: body, rc: rc})
	if err != nil {
		s.loadFailed(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, out)
}

// thenFree takes the read deadline off once the body is all there, so that a long first
// reading does not end the request.
type thenFree struct {
	r  io.Reader
	rc *http.ResponseController
}

func (t *thenFree) Read(b []byte) (int, error) {
	n, err := t.r.Read(b)
	if errors.Is(err, io.EOF) {
		_ = t.rc.SetReadDeadline(time.Time{})
	}
	return n, err
}

func (s *Server) loadFailed(w http.ResponseWriter, err error) {
	var refused *loads.Refused
	switch {
	case errors.As(err, &refused):
		WriteError(w, http.StatusBadRequest, "load_refused", refused.Msg)
	case errors.Is(err, loads.ErrNotFound):
		WriteError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, loads.ErrState):
		WriteError(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, loads.ErrNoSpace):
		WriteError(w, http.StatusInsufficientStorage, "no_space", err.Error())
	default:
		s.log.Error("a load's upload failed", "err", err.Error())
		WriteError(w, http.StatusInternalServerError, "internal", "the upload could not be received")
	}
}
