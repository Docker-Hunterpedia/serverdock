package api

import (
	"net/http"
	"testing"
)

// The terminal's WebSocket (plan 0047) is a route only when its handler is wired, and then it
// takes a session and an exact Origin, like every upgrade.
func TestTerminalAttachRoute(t *testing.T) {
	find := func(s *Server) *Route {
		for _, rt := range s.Routes() {
			if rt.Pattern == "/api/v1/terminals/{id}/attach" {
				return &rt
			}
		}
		return nil
	}
	if rt := find(New(Config{})); rt != nil {
		t.Fatalf("%+v", rt)
	}
	rt := find(New(Config{TerminalAttach: func(http.ResponseWriter, *http.Request) {}}))
	if rt == nil || rt.Method != "GET" || rt.Auth != Session || !rt.Upgrade {
		t.Fatalf("%+v", rt)
	}
}
