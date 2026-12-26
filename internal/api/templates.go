package api

import (
	"net/http"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// templateLogoPattern is the picture of one template of the catalog.
const templateLogoPattern = "/api/v1/templates/{id}/logo"

// templateLogo is GET /api/v1/templates/{id}/logo: an administrator's session only, as the
// template actions are refused to members. The id is only ever looked up in the catalog's
// index (Config.TemplateLogo), never used as a path.
func (s *Server) templateLogo(w http.ResponseWriter, r *http.Request) {
	p := PrincipalFrom(r.Context())
	if p.Kind != SessionPrincipal || p.Session.Role != actions.RoleAdmin {
		WriteError(w, http.StatusForbidden, "forbidden", "only an administrator reads the templates")
		return
	}
	var data []byte
	var ok bool
	var err error
	if s.cfg.TemplateLogo != nil {
		data, ok, err = s.cfg.TemplateLogo(r.PathValue("id"))
	}
	if err != nil {
		s.log.Error("template logo", "err", err)
		WriteError(w, http.StatusInternalServerError, "internal", "the picture cannot be read")
		return
	}
	if !ok {
		WriteError(w, http.StatusNotFound, "not_found", "there is no picture of this template")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/webp") // nosniff is on every response
	h.Set("Cache-Control", "private, max-age=86400")
	_, _ = w.Write(data)
}
