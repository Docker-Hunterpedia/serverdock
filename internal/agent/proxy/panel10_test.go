package proxy

import (
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/certmagic"
)

// Plan 0006 step 10, the agent's half: the redirect from the IP addresses to the panel
// domain while it is "trusted for redirects" (D14), driven through the real :80 handler
// with a stubbed certificate cache.

const panelName = "panel.example.com"

// trustedPanel stores a host table with the panel domain and a trusted certificate
// for it (valid from an hour ago).
func trustedPanel(t *testing.T, keep bool, failedAt time.Time) *testPKI {
	t.Helper()
	p := newTestPKI(t)
	withCerts(t, map[string][]certmagic_Certificate{panelName: {p.cert(t, panelName, time.Hour)}})
	withRoots(t, func() (*x509_CertPool, error) { return p.pool, nil })
	panelObtained.Store(0)
	panelFailed.Store(0)
	tb := newHostTable(nil, panelName, keep)
	tb.failedAt = failedAt
	hosts.Store(tb)
	t.Cleanup(func() { hosts.Store(nil); panelObtained.Store(0); panelFailed.Store(0) })
	return p
}

func get80(t *testing.T, host, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	h := &HTTPHandler{Hosts: []string{"panel.lan"}}
	if err := h.Provision(caddy.Context{}); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(method, "http://"+host+target, nil)
	r.Host = host
	w := httptest.NewRecorder()
	_ = h.ServeHTTP(w, r, nil)
	return w
}

func TestIPRedirectsOnlyWhileTrustedForRedirects(t *testing.T) {
	trustedPanel(t, false, time.Time{})
	if got := get80(t, "203.0.113.5", "GET", "/apps?x=1").Header().Get("Location"); got != "https://"+panelName+"/apps?x=1" {
		t.Errorf("trusted: %q", got)
	}
	// Keep-IP on: the IP address keeps working.
	trustedPanel(t, true, time.Time{})
	if got := get80(t, "203.0.113.5", "GET", "/apps").Header().Get("Location"); got != "https://203.0.113.5/apps" {
		t.Errorf("keep-IP: %q", got)
	}
	// No trusted certificate: the plain M2 redirect to https on the same host.
	trustedPanel(t, false, time.Time{})
	withCerts(t, map[string][]certmagic_Certificate{})
	if got := get80(t, "203.0.113.5", "GET", "/apps").Header().Get("Location"); got != "https://203.0.113.5/apps" {
		t.Errorf("untrusted: %q", got)
	}
}

func TestEveryNonLoopbackLiteralAndPanelHostRedirects(t *testing.T) {
	trustedPanel(t, false, time.Time{})
	for _, host := range []string{"203.0.113.5", "203.0.113.5:8443", "10.1.2.3", "192.168.0.7", "[2001:db8::7]", "[fe80::1]", "[::ffff:10.0.0.1]", "panel.lan"} {
		if got := get80(t, host, "GET", "/").Header().Get("Location"); got != "https://"+panelName+"/" {
			t.Errorf("%s: %q", host, got)
		}
	}
}

func TestLoopbackAndAPINeverRedirect(t *testing.T) {
	trustedPanel(t, false, time.Time{})
	for _, host := range []string{"localhost", "127.0.0.1", "127.9.9.9:8443", "[::1]", "[::ffff:127.0.0.1]"} {
		got := get80(t, host, "GET", "/").Header().Get("Location")
		if got == "" || strings.HasPrefix(got, "https://"+panelName) {
			t.Errorf("%s redirected to the domain: %q", host, got)
		}
	}
	if got := get80(t, "203.0.113.5", "GET", "/api/v1/auth/session").Header().Get("Location"); got != "https://203.0.113.5/api/v1/auth/session" {
		t.Errorf("/api/ went to the domain: %q", got)
	}
	if got := get80(t, "203.0.113.5", "POST", "/x").Header().Get("Location"); got != "https://203.0.113.5/x" {
		t.Errorf("a POST went to the domain: %q", got)
	}
}

// The failure rule: a cert_failed of kind unauthorized, dns or connection newer than
// the later of the last cert_obtained and the served certificate's NotBefore stops the
// redirect; an older one (or one older than the NotBefore, when the cert_obtained event
// was lost) does not.
func TestRedirectFailureRuleUsesNotBefore(t *testing.T) {
	redirected := func() bool {
		return get80(t, "203.0.113.5", "GET", "/").Header().Get("Location") == "https://"+panelName+"/"
	}
	// The certificate became valid an hour ago. No cert_obtained was ever seen.
	trustedPanel(t, false, time.Now().Add(-3*time.Hour))
	if !redirected() {
		t.Error("a failure older than the certificate's NotBefore stopped the redirect")
	}
	trustedPanel(t, false, time.Now().Add(-10*time.Minute))
	if redirected() {
		t.Error("a failure newer than the certificate's NotBefore did not stop the redirect")
	}
	// A cert_obtained newer than the failure restores it.
	panelObtained.Store(time.Now().UnixNano())
	if !redirected() {
		t.Error("a newer cert_obtained did not restore the redirect")
	}
}

func TestEventsFeedTheRedirectRule(t *testing.T) {
	trustedPanel(t, false, time.Time{})
	redirected := func() bool {
		return get80(t, "203.0.113.5", "GET", "/").Header().Get("Location") == "https://"+panelName+"/"
	}
	for _, pt := range []string{"urn:ietf:params:acme:error:connection", "urn:ietf:params:acme:error:dns", "urn:ietf:params:acme:error:unauthorized"} {
		trustedPanel(t, false, time.Time{})
		noteRedirectEvent(CertEvent{Kind: EventFailed, Identifier: panelName, ProblemType: pt, At: time.Now()})
		if redirected() {
			t.Errorf("%s did not stop the redirect", pt)
		}
	}
	for name, e := range map[string]CertEvent{
		"rate limited": {Kind: EventFailed, Identifier: panelName, ProblemType: "urn:ietf:params:acme:error:rateLimited", At: time.Now()},
		"no problem":   {Kind: EventFailed, Identifier: panelName, At: time.Now()},
		"another name": {Kind: EventFailed, Identifier: "app.example.com", ProblemType: "urn:ietf:params:acme:error:connection", At: time.Now()},
	} {
		trustedPanel(t, false, time.Time{})
		noteRedirectEvent(e)
		if !redirected() {
			t.Errorf("%s stopped the redirect", name)
		}
	}
	// A failure and then an obtained event: the later one wins.
	trustedPanel(t, false, time.Time{})
	noteRedirectEvent(CertEvent{Kind: EventFailed, Identifier: panelName, ProblemType: "urn:ietf:params:acme:error:dns", At: time.Now().Add(-time.Minute)})
	noteRedirectEvent(CertEvent{Kind: EventObtained, Identifier: panelName, At: time.Now()})
	if !redirected() {
		t.Error("a newer cert_obtained did not restore the redirect")
	}
}

func TestPanelHandlerRedirectsOn443Too(t *testing.T) {
	trustedPanel(t, false, time.Time{})
	h := &PanelHandler{Hosts: []string{"panel.lan"}}
	if err := h.Provision(caddy.Context{}); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "https://203.0.113.5/a/b?c=d", nil)
	r.Host = "203.0.113.5"
	w := httptest.NewRecorder()
	_ = h.ServeHTTP(w, r, nil)
	if w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != "https://"+panelName+"/a/b?c=d" {
		t.Errorf("%d %q", w.Code, w.Header().Get("Location"))
	}
}

func TestTrustedNotBeforeIsTheNewestTrustedCertificate(t *testing.T) {
	p := newTestPKI(t)
	withCerts(t, map[string][]certmagic.Certificate{panelName: {p.cert(t, panelName, time.Hour)}})
	withRoots(t, func() (*x509.CertPool, error) { return p.pool, nil })
	nb, ok := trustedNotBefore(panelName)
	if !ok || time.Since(nb) < 30*time.Minute || time.Since(nb) > 2*time.Hour {
		t.Errorf("%v %v", nb, ok)
	}
	if _, ok := trustedNotBefore("none.example.com"); ok {
		t.Error("trusted without a certificate")
	}
}
