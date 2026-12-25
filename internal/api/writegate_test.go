package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// M7b (plan 0010 D6): while the update holds writes closed, unsafe requests to routes
// other than the actions route get 503 (the registry refuses non-read actions itself,
// so the panel's reads keep working); GET is untouched.
func TestWritesClosedAnswers503ToUnsafeRequests(t *testing.T) {
	closed := true
	s := New(Config{WritesClosed: func() bool { return closed }})
	h := s.Handler()
	do := func(method, path string) int {
		r := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(`{}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if got := do(http.MethodPost, "/api/v1/auth/login"); got != http.StatusServiceUnavailable {
		t.Fatalf("login while closed: %d", got)
	}
	if got := do(http.MethodGet, "/healthz"); got == http.StatusServiceUnavailable {
		t.Fatalf("GET while closed: %d", got)
	}
	// The update began while the body was on its way.
	asked := 0
	s.cfg.WritesClosed = func() bool { asked++; return asked > 1 }
	if got := do(http.MethodPost, "/api/v1/auth/login"); got != http.StatusServiceUnavailable {
		t.Fatalf("login opened before the update: %d", got)
	}
	s.cfg.WritesClosed = func() bool { return closed }
	closed = false
	if got := do(http.MethodPost, "/api/v1/auth/login"); got == http.StatusServiceUnavailable {
		t.Fatalf("login while open: %d", got)
	}
}
