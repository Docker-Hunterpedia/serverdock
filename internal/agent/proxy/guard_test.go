package proxy

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/guard"
	"github.com/Docker-Hunterpedia/serverdock/internal/netdata"
)

// guarded is an app with the policy, on a domain, the tunnel and a port, with a fresh guard.
func guarded(t *testing.T, p edgepolicy.Policy) *Applier {
	t.Helper()
	guardMemory.Store(nil)
	t.Cleanup(func() { guardMemory.Store(nil) })
	a := testApplier(t, Domain{Host: checkedHost, Upstream: "10.0.0.2:80", Guard: 3},
		Domain{Host: "t.example.com", Upstream: "10.0.0.2:80", Guard: 3, Via: "tunnel"})
	t.Cleanup(CloseRequestLogs)
	RequestLogs(a.base.DataDir)
	resetCounts(t)
	p.Version = 1
	if err := a.SetPolicy(3, &p); err != nil {
		t.Fatal(err)
	}
	guardNow().SetData(netdata.Fake{netdata.Search: {}, netdata.Country: {}, netdata.Tor: {}, netdata.Hosting: {}})
	return a
}

// knock is one request to an app that answers status; reached says whether the app got it.
func knock(t *testing.T, target string, status int, change ...func(*http.Request)) (w *httptest.ResponseRecorder, reached bool) {
	t.Helper()
	r := httptest.NewRequest("GET", target, nil)
	r.RemoteAddr = visitorIP
	for _, c := range change {
		c(r)
	}
	r = r.WithContext(context.WithValue(r.Context(), caddyhttp.VarsCtxKey, map[string]any{}))
	w = httptest.NewRecorder()
	if err := serveHost(w, r, caddyhttp.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) error {
		reached = true
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "app")
		return nil
	}), r.TLS == nil); err != nil {
		t.Fatal(err)
	}
	return w, reached
}

func at(addr string) func(*http.Request) { return func(r *http.Request) { r.RemoteAddr = addr } }
func browser(r *http.Request)            { r.Header.Set("Accept", "text/html,*/*") }

const home = "https://a.example.com/"

// A restricted app is never served open: not before its policy is read, not after.
func TestRestrictionsAreEnforced(t *testing.T) {
	guarded(t, edgepolicy.Policy{Rules: []edgepolicy.Rule{{ID: 1, Action: edgepolicy.ActionOnly, Match: edgepolicy.Match{CIDRs: []string{"93.184.216.34/32"}}}}})
	if w, reached := knock(t, home, 200); !reached || w.Code != 200 {
		t.Errorf("the listed address: %d", w.Code)
	}
	for _, addr := range []string{"94.0.0.1:1", "10.0.0.9:1", "[2a01::1]:1"} {
		if w, reached := knock(t, home, 200, at(addr)); reached || w.Code != 403 {
			t.Errorf("%s: %d, reached %v", addr, w.Code, reached)
		}
	}
	guarded(t, edgepolicy.Policy{CloudflareOnly: true})
	if w, reached := knock(t, home, 200); reached || w.Code != 403 {
		t.Errorf("directly: %d", w.Code)
	}
	if _, reached := knock(t, home, 200, at("173.245.48.1:1"), func(r *http.Request) { r.Header.Set("CF-Connecting-IP", "93.184.216.34") }); !reached {
		t.Error("through Cloudflare")
	}
}

// A refusal is a small page for a browser and plain text for everything else; it names no rule.
func TestRefusalPages(t *testing.T) {
	guarded(t, edgepolicy.Policy{VisitorPerMin: 2, VisitorBurst: 2, Probes: &edgepolicy.Phase{Mode: edgepolicy.ModeOn},
		Rules: []edgepolicy.Rule{{ID: 1, Name: "no-secret-name", Action: edgepolicy.ActionBlock, Match: edgepolicy.Match{Paths: []string{"/no"}}}}})
	for path, status := range map[string]int{"/no": 403, "/.env": 404} {
		w, reached := knock(t, "https://a.example.com"+path, 200, browser)
		b := w.Body.String()
		if reached || w.Code != status || w.Header().Get("Content-Type") != "text/html; charset=utf-8" || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d %v", path, w.Code, w.Header())
		}
		for _, s := range []string{`<html lang="en">`, `name="viewport"`, "<title>", "<h1>"} {
			if !strings.Contains(b, s) {
				t.Errorf("%s: no %s in %s", path, s, b)
			}
		}
		if strings.Contains(b, "no-secret-name") || strings.Contains(b, "rule") {
			t.Errorf("the page talks of the rule: %s", b)
		}
		w, _ = knock(t, "https://a.example.com"+path, 200)
		if w.Code != status || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" || strings.Contains(w.Body.String(), "<") {
			t.Errorf("%s as text: %q", path, w.Body)
		}
	}
	knock(t, home, 200)
	knock(t, home, 200)
	w, reached := knock(t, home, 200, browser)
	if n, _ := strconv.Atoi(w.Header().Get("Retry-After")); reached || w.Code != 429 || n < 1 || n > 60 || !strings.Contains(w.Body.String(), "Too many requests") {
		t.Errorf("limit: %d %v", w.Code, w.Header())
	}
}

// The check comes after Block: a blocked visitor gets no page and no pass by any way.
func TestBlockComesBeforeTheCheck(t *testing.T) {
	guarded(t, edgepolicy.Policy{BrowserCheck: true, Rules: []edgepolicy.Rule{{ID: 1, Action: edgepolicy.ActionBlock, Match: edgepolicy.Match{CIDRs: []string{"94.0.0.0/8"}}}}})
	if w, _ := send(t, "GET", home, ""); w.Code != 503 {
		t.Errorf("the check: %d", w.Code)
	}
	for _, target := range []string{home, "https://a.example.com" + challengePath} {
		if w, _ := send(t, "GET", target, "", at("94.0.0.1:1")); w.Code != 403 || strings.Contains(w.Body.String(), "data-seed") {
			t.Errorf("%s: %d", target, w.Code)
		}
	}
	if w := post(t, checkedHost, "t=x&n=1", at("94.0.0.1:1")); w.Code != 403 || passOf(w) != "" {
		t.Errorf("post: %d", w.Code)
	}
}

// A panic in the guard: a restricted app stays shut, another is served, and it is counted.
func TestAPanicInTheGuard(t *testing.T) {
	a := guarded(t, edgepolicy.Policy{AppPerMin: 100})
	for _, p := range []*edgepolicy.Policy{
		{Version: 2, AppPerMin: 100},
		{Version: 3, AppPerMin: 100, CloudflareOnly: true},
	} {
		if err := a.SetPolicy(3, p); err != nil {
			t.Fatal(err)
		}
		e := entry(t, checkedHost)
		bad := *e.app
		bad.ownState = &guard.Set{}
		r := httptest.NewRequest("GET", home, nil)
		r = r.WithContext(context.WithValue(r.Context(), caddyhttp.VarsCtxKey, map[string]any{}))
		w := httptest.NewRecorder()
		done := bad.guard(w, r, Visit{Via: ViaDirect})
		if done != p.Restricts() || p.Restricts() && w.Code != 503 {
			t.Errorf("restricted %v: done %v, %d", p.Restricts(), done, w.Code)
		}
	}
	if g := guardNow().Apps(time.Now()); len(g) != 1 || g[0].Refused[edgepolicy.ReasonError] != 2 {
		t.Errorf("%+v", g)
	}
}

// Strikes come from the app's own answers, and a ban then holds; our own pages give none.
func TestStrikesFromTheApp(t *testing.T) {
	p := edgepolicy.Policy{Bans: &edgepolicy.Phase{Mode: edgepolicy.ModeOn}}
	a := guarded(t, p)
	for i := range 60 {
		knock(t, home+"gone/"+strconv.Itoa(i), 200)
	}
	if _, reached := knock(t, home, 200); !reached {
		t.Fatal("banned by pages that exist")
	}
	for i := range 60 {
		knock(t, home+"gone/"+strconv.Itoa(i), 404)
	}
	if w, reached := knock(t, home, 200); reached || w.Code != 403 {
		t.Errorf("not banned: %d", w.Code)
	}
	report := a.GuardReport(edgepolicy.BanKey{}, true)
	if len(report.Bans) != 1 || report.Bans[0].Address != "93.184.216.34/32" || report.Apps[0].Refused[edgepolicy.ReasonBanned] == 0 {
		t.Fatalf("%+v", report)
	}
	a.GuardUnban(report.Bans[0].BanKey)
	if _, reached := knock(t, home, 200); !reached {
		t.Error("still banned")
	}
}

func TestSecurityHeaders(t *testing.T) {
	guarded(t, edgepolicy.Policy{Headers: &edgepolicy.Headers{NoSniff: true, Referrer: "no-referrer", Frame: "deny", Permissions: "camera=()", HSTSDays: 2}})
	w, _ := knock(t, home, 200, func(r *http.Request) { r.TLS = &tls.ConnectionState{} })
	for name, value := range map[string]string{"X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer", "X-Frame-Options": "DENY",
		"Permissions-Policy": "camera=()", "Strict-Transport-Security": "max-age=172800"} {
		if got := w.Header().Get(name); got != value {
			t.Errorf("%s: %q", name, got)
		}
	}
	// Over plain HTTP (the tunnel): no HSTS.
	w, _ = knock(t, "http://t.example.com/", 200, func(r *http.Request) { r.TLS = nil; r.RemoteAddr = "@" })
	if w.Code != 200 || w.Header().Get("Referrer-Policy") == "" || w.Header().Get("Strict-Transport-Security") != "" {
		t.Errorf("%d %v", w.Code, w.Header())
	}
}

// The request log says what the guard decided.
func TestTheLogSaysTheDecision(t *testing.T) {
	a := guarded(t, edgepolicy.Policy{Log: &edgepolicy.Log{Mode: edgepolicy.LogAll, Sample: 1, Days: 1, Address: edgepolicy.AddressFull},
		Rules: []edgepolicy.Rule{{ID: 7, Action: edgepolicy.ActionBlock, Match: edgepolicy.Match{Paths: []string{"/no"}}}}})
	knock(t, home+"no", 200)
	l := logged(t, a)
	if len(l) != 1 || l[0].Decision != edgepolicy.ReasonBlock || l[0].Rule != 7 || l[0].Status != 403 {
		t.Errorf("%+v", l)
	}
}

// An app without protection is not looked at: no allocation, no guard made.
func TestNoPolicyNoGuard(t *testing.T) {
	guardMemory.Store(nil)
	p := &appPolicy{own: &edgepolicy.Policy{Version: 1, RequestID: edgepolicy.RequestIDSeparate}}
	r := httptest.NewRequest("GET", home, nil)
	w := httptest.NewRecorder()
	if n := testing.AllocsPerRun(100, func() {
		if p.guard(w, r, Visit{Via: ViaDirect}) {
			t.Fatal("answered")
		}
	}); n != 0 || guardMemory.Load() != nil {
		t.Errorf("%v allocations, guard %v", n, guardMemory.Load() != nil)
	}
}
