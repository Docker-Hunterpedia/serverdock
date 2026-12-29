package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/limits"
)

// Plan 0006 step 10: the IP sign-in refusal and the Host allowlist that follows the
// committed panel domain. The guard, the credential checks and the action registry are
// stubs; what is under test is the route-matching rule in front of them.

type fakeGuard struct {
	mu      sync.Mutex
	domain  string
	refuse  bool
	checked atomic.Int64
}

func (g *fakeGuard) set(domain string, refuse bool) {
	g.mu.Lock()
	g.domain, g.refuse = domain, refuse
	g.mu.Unlock()
}

func (g *fakeGuard) PanelDomain() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.domain
}

func (g *fakeGuard) RefuseSignIn(context.Context) (string, bool) {
	g.checked.Add(1)
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.domain, g.refuse
}

type countRunner struct{ invoked atomic.Int64 }

func (c *countRunner) Invoke(context.Context, actions.Actor, string, json.RawMessage, actions.Options) (actions.Result, error) {
	c.invoked.Add(1)
	return actions.Result{Out: map[string]string{"ok": "1"}}, nil
}

// Lookup knows exactly the registry's names (an exact map lookup, as the real one is).
func (c *countRunner) Lookup(name string) (actions.Info, bool) {
	switch name {
	case "auth.password_change", "auth.totp_reenroll_begin", "auth.totp_reenroll_confirm", "auth.recovery_regenerate", "auth.sessions_revoke",
		"auth.sessions_list", "tokens.revoke", "services.list", "domains.list", "panel.status", "deploys.run", "domains.add":
	default:
		return actions.Info{}, false
	}
	return actions.Info{Name: name, Risk: actions.RiskMutate, Scope: actions.ScopeAdmin}, true
}

func (c *countRunner) List() []actions.Info { return nil }

type okTokens struct{}

func (okTokens) VerifyToken(context.Context, string) (TokenInfo, error) {
	return TokenInfo{ID: 1, UserID: 1, Scope: "admin"}, nil
}

type panelRig struct {
	h       http.Handler
	guard   *fakeGuard
	runner  *countRunner
	reached atomic.Int64 // the pre-session handlers that ran
}

func newPanelRig(t *testing.T) *panelRig {
	t.Helper()
	r := &panelRig{guard: &fakeGuard{}, runner: &countRunner{}}
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		r.reached.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	srv := New(Config{
		Actions: r.runner, Tokens: okTokens{}, PanelHosts: []string{"panel.lan"}, Panel: r.guard,
		Auth: &AuthHandlers{SetupEnroll: h, SetupComplete: h, Login: h, TwoFA: h, Reauth: h, Logout: h, SetupStatus: h, SessionInfo: h,
			ResetBegin: h, ResetComplete: h},
	})
	r.h = srv.Handler()
	return r
}

// do sends one request: the Host, the path and the peer (RemoteAddr, or the single
// X-Forwarded-For value on a connection marked as coming from our proxy).
func (p *panelRig) do(method, host, path, peer string, mark bool, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://"+host+path, strings.NewReader("{}"))
	r.Host = host
	r.Header.Set("Content-Type", "application/json")
	r.RemoteAddr = peer + ":40000"
	if mark {
		r = r.WithContext(limits.WithProxyMark(r.Context()))
		r.Header.Set("X-Forwarded-For", peer)
	}
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	p.h.ServeHTTP(w, r)
	return w
}

func refusedBody(w *httptest.ResponseRecorder) bool {
	return w.Code == http.StatusForbidden && strings.Contains(w.Body.String(), SignInRefusedCode) && strings.Contains(w.Body.String(), "Sign in at https://panel.example.com")
}

var signInRoutes = []struct{ path, name string }{
	{"/api/v1/setup/enroll", ""}, {"/api/v1/setup/complete", ""}, {"/api/v1/join/begin", ""}, {"/api/v1/join/complete", ""}, {"/api/v1/auth/login", ""}, {"/api/v1/auth/2fa", ""}, {"/api/v1/auth/reauth", ""},
	{"/api/v1/reset/begin", ""}, {"/api/v1/reset/complete", ""},
	{"/api/v1/actions/auth.password_change", "auth.password_change"}, {"/api/v1/actions/auth.totp_reenroll_begin", "auth.totp_reenroll_begin"},
	{"/api/v1/actions/auth.totp_reenroll_confirm", "auth.totp_reenroll_confirm"}, {"/api/v1/actions/auth.recovery_regenerate", "auth.recovery_regenerate"},
}

func TestIPSignInRefusedOnEveryAffectedHost(t *testing.T) {
	p := newPanelRig(t)
	p.guard.set("panel.example.com", true)
	hosts := []string{"203.0.113.5", "203.0.113.5:8443", "10.1.2.3", "192.168.1.1:443", "[2001:db8::5]", "[fe80::1]:443", "[::ffff:10.0.0.9]", "panel.lan", "PANEL.LAN:8443"}
	for _, host := range hosts {
		for _, rt := range signInRoutes {
			w := p.do("POST", host, rt.path, "198.51.100.7", true, nil)
			if !refusedBody(w) {
				t.Errorf("%s %s: %d %s", host, rt.path, w.Code, w.Body)
			}
		}
	}
	if p.reached.Load() != 0 || p.runner.invoked.Load() != 0 {
		t.Errorf("a refused request reached a handler: %d pre-session, %d actions", p.reached.Load(), p.runner.invoked.Load())
	}
}

func TestIPSignInRefusedEvenWithABearerHeader(t *testing.T) {
	p := newPanelRig(t)
	p.guard.set("panel.example.com", true)
	for _, hdr := range []map[string]string{
		{"Authorization": "Bearer sd_" + strings.Repeat("a", 40)},
		{"Authorization": "Bearer nonsense"},
		{"Cookie": "__Host-sd_session=abc; __Host-sd_pending=def"},
		{"Authorization": "Bearer sd_x", "Cookie": "__Host-sd_session=abc", "X-SD-CSRF": "x", "Origin": "https://203.0.113.5"},
	} {
		for _, rt := range signInRoutes {
			if w := p.do("POST", "203.0.113.5", rt.path, "198.51.100.7", true, hdr); !refusedBody(w) {
				t.Errorf("%v %s: %d %s", hdr, rt.path, w.Code, w.Body)
			}
		}
	}
	if p.runner.invoked.Load() != 0 {
		t.Error("an action ran")
	}
}

// Whatever the request path looks like, a sign-in is either refused or never reaches a
// handler: the check is on the route the mux matched, not on a prefix of the raw path.
func TestIPSignInRefusalMatchesNormalisedRoutes(t *testing.T) {
	p := newPanelRig(t)
	p.guard.set("panel.example.com", true)
	for _, path := range []string{
		"//api/v1/auth/login", "/api//v1/auth/login", "/api/v1/auth/login/", "/api/v1/auth/../auth/login", "/api/v1/./auth/login",
		"/api/v1/auth%2Flogin", "/api%2Fv1/auth/login", "/api/v1/auth/%6Cogin", "/api/v1/actions/auth.password_change/", "/api/v1/actions//auth.password_change",
		"/api/v1/actions/auth.password%5Fchange", "/api/v1/actions/auth.password_change%2F", "/api/v1/actions/%61uth.password_change",
		"/api/v1/actions/./auth.totp_reenroll_confirm", "/api/v1/actions/x/../auth.recovery_regenerate", "/api/v1/setup/enroll/", "//api/v1/setup/complete",
	} {
		w := p.do("POST", "203.0.113.5", path, "198.51.100.7", true, map[string]string{"Authorization": "Bearer sd_" + strings.Repeat("b", 40)})
		switch {
		case refusedBody(w): // matched the route: refused
		case w.Code >= 300 && w.Code < 400: // the mux's own redirect to the clean path: a GET with no body, no sign-in
		case w.Code == http.StatusNotFound || w.Code == http.StatusMethodNotAllowed || w.Code == http.StatusMisdirectedRequest:
		default:
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	if p.reached.Load() != 0 {
		t.Errorf("a pre-session handler ran %d times", p.reached.Load())
	}
	if n := p.runner.invoked.Load(); n != 0 {
		t.Errorf("an account action ran %d times through a variant path", n)
	}
}

func TestRemoteClientWithLocalhostHostIsNotExempt(t *testing.T) {
	p := newPanelRig(t)
	p.guard.set("panel.example.com", true)
	for _, host := range []string{"localhost", "localhost:8443", "127.0.0.1", "[::1]", "127.5.5.5:443", "[::ffff:127.0.0.1]"} {
		// Behind our proxy: the peer is Caddy's single X-Forwarded-For value.
		if w := p.do("POST", host, "/api/v1/auth/login", "203.0.113.77", true, nil); !refusedBody(w) {
			t.Errorf("%s with a remote forwarded peer: %d", host, w.Code)
		}
		// Directly (RemoteAddr, no proxy mark).
		if w := p.do("POST", host, "/api/v1/auth/login", "203.0.113.77", false, nil); !refusedBody(w) {
			t.Errorf("%s with a remote direct peer: %d", host, w.Code)
		}
		// An attacker's own X-Forwarded-For claiming loopback on an unmarked connection is ignored.
		w := p.do("POST", host, "/api/v1/auth/login", "203.0.113.77", false, map[string]string{"X-Forwarded-For": "127.0.0.1"})
		if !refusedBody(w) {
			t.Errorf("%s with a forged X-Forwarded-For: %d", host, w.Code)
		}
	}
}

func TestLoopbackPeerAndHostIsExempt(t *testing.T) {
	p := newPanelRig(t)
	p.guard.set("panel.example.com", true)
	for _, host := range []string{"localhost", "localhost:8443", "127.0.0.1", "[::1]:443"} {
		for _, peer := range []string{"127.0.0.1", "::1"} {
			if w := p.do("POST", host, "/api/v1/auth/login", peer, true, nil); w.Code != http.StatusNoContent {
				t.Errorf("%s from %s: %d %s", host, peer, w.Code, w.Body)
			}
		}
	}
	// The exemption needs a loopback HOST too: a public Host from a loopback peer is refused
	// (a tunnel to the public address is not the SSH-tunnel path).
	if w := p.do("POST", "203.0.113.5", "/api/v1/auth/login", "127.0.0.1", true, nil); !refusedBody(w) {
		t.Errorf("a public Host from a loopback peer: %d", w.Code)
	}
}

func TestPanelDomainHostIsNeverRefused(t *testing.T) {
	p := newPanelRig(t)
	p.guard.set("panel.example.com", true)
	for _, host := range []string{"panel.example.com", "Panel.Example.Com:8443", "panel.example.com."} {
		if w := p.do("POST", host, "/api/v1/auth/login", "198.51.100.7", true, nil); w.Code != http.StatusNoContent {
			t.Errorf("%s: %d %s", host, w.Code, w.Body)
		}
	}
}

func TestLogoutAndSessionRevokeStayAllowed(t *testing.T) {
	p := newPanelRig(t)
	p.guard.set("panel.example.com", true)
	if w := p.do("POST", "203.0.113.5", "/api/v1/auth/logout", "198.51.100.7", true, nil); refusedBody(w) {
		t.Error("logout was refused")
	}
	// An action route that is not in the refused set reaches the registry (token).
	for _, name := range []string{"auth.sessions_revoke", "tokens.revoke", "auth.sessions_list"} {
		w := p.do("POST", "203.0.113.5", "/api/v1/actions/"+name, "198.51.100.7", true, map[string]string{"Authorization": "Bearer sd_" + strings.Repeat("c", 40)})
		if refusedBody(w) {
			t.Errorf("%s was refused", name)
		}
	}
	if w := p.do("GET", "203.0.113.5", "/api/v1/auth/session", "198.51.100.7", true, nil); refusedBody(w) {
		t.Error("session info was refused")
	}
}

func TestTokenActionRoutesNotRefused(t *testing.T) {
	p := newPanelRig(t)
	p.guard.set("panel.example.com", true)
	for _, name := range []string{"services.list", "domains.list", "panel.status", "deploys.run", "domains.add"} {
		w := p.do("POST", "203.0.113.5", "/api/v1/actions/"+name, "198.51.100.7", true, map[string]string{"Authorization": "Bearer sd_" + strings.Repeat("d", 40)})
		if w.Code != http.StatusOK {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if p.runner.invoked.Load() != 5 {
		t.Errorf("%d actions ran", p.runner.invoked.Load())
	}
}

func TestIPSignInReopensWhenTheDomainStopsBeingTrusted(t *testing.T) {
	p := newPanelRig(t)
	p.guard.set("panel.example.com", true)
	if w := p.do("POST", "203.0.113.5", "/api/v1/auth/login", "198.51.100.7", true, nil); !refusedBody(w) {
		t.Fatal("not refused while trusted")
	}
	p.guard.set("panel.example.com", false) // keep-IP, a failure, an expired certificate
	if w := p.do("POST", "203.0.113.5", "/api/v1/auth/login", "198.51.100.7", true, nil); w.Code != http.StatusNoContent {
		t.Errorf("still refused: %d", w.Code)
	}
	p.guard.set("", false) // the domain was cleared: no check at all
	checked := p.guard.checked.Load()
	if w := p.do("POST", "203.0.113.5", "/api/v1/auth/login", "198.51.100.7", true, nil); w.Code != http.StatusNoContent || p.guard.checked.Load() != checked {
		t.Errorf("a cleared domain: %d, evaluated %d times", w.Code, p.guard.checked.Load()-checked)
	}
}

func TestHostAllowlistFollowsTheCommittedPanelDomain(t *testing.T) {
	p := newPanelRig(t)
	get := func(host string) int {
		r := httptest.NewRequest("GET", "/healthz", nil)
		r.Host = host
		w := httptest.NewRecorder()
		p.h.ServeHTTP(w, r)
		return w.Code
	}
	if get("panel.example.com") != http.StatusMisdirectedRequest {
		t.Fatal("the name was accepted before it was committed")
	}
	p.guard.set("panel.example.com", false)
	for _, h := range []string{"panel.example.com", "PANEL.example.com:8443", "panel.example.com."} {
		if c := get(h); c != http.StatusOK {
			t.Errorf("%s: %d", h, c)
		}
	}
	for _, h := range []string{"evil.panel.example.com", "panel.example.com.evil.test", "xpanel.example.com"} {
		if c := get(h); c != http.StatusMisdirectedRequest {
			t.Errorf("%s: %d", h, c)
		}
	}
	p.guard.set("", false)
	if get("panel.example.com") != http.StatusMisdirectedRequest {
		t.Error("a cleared name is still allowed")
	}
	// The Origin rule is exact on the Host of the request, so it follows too: an unsafe
	// request from the panel domain's own origin passes it, another origin does not.
	p.guard.set("panel.example.com", false)
	r := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader("{}"))
	r.Host = "panel.example.com"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "https://panel.example.com")
	w := httptest.NewRecorder()
	p.h.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent {
		t.Errorf("the panel domain's own origin: %d %s", w.Code, w.Body)
	}
	r.Header.Set("Origin", "https://203.0.113.5")
	w = httptest.NewRecorder()
	p.h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Errorf("another origin: %d", w.Code)
	}
}

// `admin reset-login` wakes the server with an empty reset attempt through the control socket
// (plan 0055): loopback in both Host and peer, so it passes while the IP sign-in is refused.
func TestTheResetCommandsOwnRequestPassesThePanelGuard(t *testing.T) {
	p := newPanelRig(t)
	p.guard.set("panel.example.com", true)
	if w := p.do("POST", "127.0.0.1", "/api/v1/reset/begin", "127.0.0.1", true, nil); w.Code != http.StatusNoContent {
		t.Fatal(w.Code, w.Body)
	}
	if w := p.do("POST", "127.0.0.1", "/api/v1/reset/begin", "198.51.100.7", true, nil); !refusedBody(w) {
		t.Fatal("a remote client with a loopback Host:", w.Code)
	}
}
