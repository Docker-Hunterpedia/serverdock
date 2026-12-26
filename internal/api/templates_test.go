package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/templates"
	catalogfiles "github.com/Docker-Hunterpedia/serverdock/templates"
)

// The picture of a template: an administrator's session, a WebP image that a browser keeps
// to itself for a day, and only for an id the catalog's index holds.
func TestTheLogoOfATemplate(t *testing.T) {
	f := newFixture(t, true)
	cfg := f.srv.cfg
	cfg.TemplateLogo = func(id string) ([]byte, bool, error) { return templates.Logo(catalogfiles.FS, id) }
	h := New(cfg).Handler()
	get := func(path, session, bearer string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Host = "127.0.0.1:8443"
		if session != "" {
			r.AddCookie(&http.Cookie{Name: SessionCookie, Value: session})
		}
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	admin := f.login()
	rec := get("/api/v1/templates/n8n/logo", admin, "")
	if rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "RIFF") || rec.Header().Get("Content-Type") != "image/webp" ||
		rec.Header().Get("Cache-Control") != "private, max-age=86400" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	// Never a path: not of the archive, not of the disk.
	for _, id := range []string{"index.json", "n8n%2F..%2Findex.json", "..%2Fimages.lock", "%2E%2E", "no-such-app"} {
		if rec := get("/api/v1/templates/"+id+"/logo", admin, ""); rec.Code == 200 {
			t.Errorf("%s: %d", id, rec.Code)
		}
	}
	if rec := get("/api/v1/templates/n8n/logo", "", ""); rec.Code != 401 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("signed out: %d", rec.Code)
	}
	if rec := get("/api/v1/templates/n8n/logo", "", "sd_nothing"); rec.Code == 200 {
		t.Errorf("a token: %d", rec.Code)
	}
	if rec := get("/api/v1/templates/n8n/logo", f.loginMember(f.addMember("mia")), ""); rec.Code != 403 {
		t.Errorf("a member: %d %s", rec.Code, rec.Body)
	}
}
