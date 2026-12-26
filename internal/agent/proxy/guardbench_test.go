package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
)

// BenchmarkGuardOff is one request to an app without protection, on a domain and on a public
// port, up to the reverse_proxy (plan 0040: one nil check and one comparison, 0 allocations).
func BenchmarkGuardOff(b *testing.B) {
	oldHosts, oldPorts := hosts.Load(), table.Load()
	b.Cleanup(func() { hosts.Store(oldHosts); table.Store(oldPorts) })
	hosts.Store(newHostTable([]Domain{{Host: "app.example.com", Upstream: "100.64.0.2:80"}}, "", false))
	table.Store(newTable([]AppRoute{{Port: 9000, Upstream: "100.64.0.2:80"}}))
	next := caddyhttp.HandlerFunc(func(http.ResponseWriter, *http.Request) error { return nil })
	r := httptest.NewRequest("GET", "https://app.example.com/", nil)
	r.RemoteAddr = "8.8.8.8:1000"
	w := discardResponse{h: http.Header{}}
	b.Run("domain", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = serveHost(w, r, next, false)
		}
	})
	b.Run("port", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = Handler{}.ServeHTTP(w, r, next)
		}
	})
}
