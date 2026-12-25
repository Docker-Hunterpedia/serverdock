package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/uploads"
)

// PUT /api/v1/uploads/{id} takes the archive of "serverdock up" (plan 0044). It is not an
// action: an action's input is at most 64 KiB. The right to send is the right to the id,
// which builds.upload_begin gave after the policy allowed it; the id belongs to the
// credential that asked, and the body is read only once both are known.

// UploadReceiver is *uploads.Store.
type UploadReceiver interface {
	Check(owner uploads.Owner, id string) error
	Receive(ctx context.Context, owner uploads.Owner, id string, body io.Reader) (string, error)
}

func (s *Server) uploadRoutes() []Route {
	if s.cfg.Uploads == nil {
		return nil
	}
	return []Route{{Method: "PUT", Pattern: "/api/v1/uploads/{id}", Auth: SessionOrToken, Handler: http.HandlerFunc(s.putUpload)}}
}

// paced gives each read a deadline: so long without a byte, and no later than end.
type paced struct {
	r     io.Reader
	rc    *http.ResponseController
	stall time.Duration
	end   time.Time
}

func (p *paced) Read(b []byte) (int, error) {
	until := time.Now().Add(p.stall)
	if until.After(p.end) {
		until = p.end
	}
	if err := p.rc.SetReadDeadline(until); err != nil {
		return 0, err // no limit, no upload
	}
	return p.r.Read(b)
}

func (s *Server) putUpload(w http.ResponseWriter, r *http.Request) {
	actor, ok := actorFor(r, PrincipalFrom(r.Context()))
	if !ok {
		WriteError(w, http.StatusUnauthorized, "unauthenticated", "sign in or use an API token")
		return
	}
	owner, id := uploads.OwnerOf(actor), r.PathValue("id")
	if err := s.cfg.Uploads.Check(owner, id); err != nil {
		s.uploadFailed(w, err)
		return
	}
	stall, total := s.cfg.UploadStall, s.cfg.UploadTotal
	if stall <= 0 {
		stall = uploads.Stall
	}
	if total <= 0 {
		total = uploads.Total
	}
	rc := http.NewResponseController(w)
	sha, err := s.cfg.Uploads.Receive(r.Context(), owner, id, &paced{r: r.Body, rc: rc, stall: stall, end: time.Now().Add(total)})
	if err != nil {
		s.uploadFailed(w, err)
		return
	}
	_ = rc.SetReadDeadline(time.Time{})
	WriteJSON(w, http.StatusOK, map[string]string{"sha256": sha})
}

func (s *Server) uploadFailed(w http.ResponseWriter, err error) {
	var refused *uploads.Refused
	switch {
	case errors.As(err, &refused):
		WriteError(w, http.StatusBadRequest, "upload_refused", refused.Msg)
	case errors.Is(err, uploads.ErrNotFound):
		WriteError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, uploads.ErrState):
		WriteError(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, uploads.ErrNoSpace):
		WriteError(w, http.StatusInsufficientStorage, "no_space", err.Error())
	default:
		s.log.Error("an upload failed", "err", err.Error())
		WriteError(w, http.StatusInternalServerError, "internal", "the upload could not be received")
	}
}
