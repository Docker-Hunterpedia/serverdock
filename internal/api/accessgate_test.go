package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/web"
)

// denyAll is an allowlist that refuses every request.
type denyAll struct{ calls int }

func (d *denyAll) Wrap(http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		d.calls++
		w.WriteHeader(http.StatusForbidden)
	})
}

// TestAgentListenerNeverFiltered: the panel IP allowlist (plan 0015 D9) wraps the control
// plane only. The debug socket is not behind it, the agent listener is the hub's own mux
// (cmd/serverdock never hands it this handler), and a request for a name the server does
// not answer to is refused by the Host check before the allowlist looks at it.
func TestAgentListenerNeverFiltered(t *testing.T) {
	gate := &denyAll{}
	srv := New(Config{SPA: web.FS(), Access: gate})
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://203.0.113.1/healthz", nil))
	if w.Code != http.StatusForbidden || gate.calls != 1 {
		t.Fatalf("control plane: %d, gate calls %d", w.Code, gate.calls)
	}
	w = httptest.NewRecorder()
	srv.DebugHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://unix/debug/mem", nil))
	if w.Code != http.StatusOK || gate.calls != 1 {
		t.Fatalf("debug socket went through the allowlist: %d, calls %d", w.Code, gate.calls)
	}
	w = httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "https://evil.example/", nil)
	srv.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusMisdirectedRequest || gate.calls != 1 {
		t.Fatalf("Host check first: %d, calls %d", w.Code, gate.calls)
	}
	// Without an allowlist, nothing changes.
	w = httptest.NewRecorder()
	New(Config{SPA: web.FS()}).Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://203.0.113.1/healthz", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("no allowlist: %d", w.Code)
	}
}
