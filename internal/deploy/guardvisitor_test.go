package deploy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/guardops"
)

// The whole way of one setting (plan 0040): the admin's own proxy as stored reaches the
// address the running proxy gives the app, through the hub's send and the real guard ops.
func TestAStoredProxyReachesTheAppsVisitorAddress(t *testing.T) {
	dir, err := os.MkdirTemp("", "visitor") // certmagic may still write while the test ends
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	// The proxy refuses port 0: ports outside the range the kernel hands out, so that no
	// connection of another test can be given one before the proxy binds it.
	plain := lowPort(t, "127.0.0.1")
	secure := lowPort(t, "127.0.0.1")
	for secure == plain {
		secure = lowPort(t, "127.0.0.1")
	}
	at := func(p int) string { return "127.0.0.1:" + strconv.Itoa(p) }
	ap := proxy.NewApplier(proxy.Config{DataDir: dir, Listen: at(plain), Edge: &proxy.Edge{HTTPSListen: at(secure)}})
	if err := ap.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ap.Stop() })

	g := newGuardRig(t)
	g.px.applier, g.px.ops = ap, guardops.New(t.TempDir(), ap, nil).Handlers()
	mustExec(t, g.st, protect, g.svc)
	mustExec(t, g.st, `UPDATE app_guard SET proxy_header = 'X-Real-IP', proxy_cidrs_json = '["203.0.113.0/24"]' WHERE service_id = ?`, g.svc)
	g.routes.ForgetApplied(context.Background())
	g.send()

	// The domain as the hub sent it, served with an app behind it and no certificate order.
	var d proxy.Desired
	for _, spec := range g.lastArgs().Domains {
		if spec.Host != "app.example.org" {
			continue
		}
		spec.Page, spec.Upstream, spec.Paused = "", "127.0.0.1:9", true
		dom, ok := agentops.DomainFromSpec(spec, nil)
		if !ok {
			t.Fatal("not a domain")
		}
		d.TLS.Domains = append(d.TLS.Domains, dom)
	}
	if _, err := ap.ApplyDesired(context.Background(), d, false); err != nil {
		t.Fatal(err)
	}
	told := ""
	next := caddyhttp.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) error {
		told = r.RemoteAddr
		return nil
	})
	r := httptest.NewRequest("GET", "https://app.example.org/", nil)
	r.RemoteAddr = "203.0.113.9:4000"
	r.Header.Set("X-Real-IP", "198.51.100.7")
	if err := (proxy.Handler{Mode: "host"}).ServeHTTP(httptest.NewRecorder(), r, next); err != nil {
		t.Fatal(err)
	}
	if told != "198.51.100.7:0" {
		t.Errorf("the app is told %q", told)
	}
}
