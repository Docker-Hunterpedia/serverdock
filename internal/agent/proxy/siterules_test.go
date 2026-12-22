package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

func hashOf(t *testing.T, pw string) string {
	t.Helper()
	h, err := proxyspec.HashPassword(pw)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// ask sends one request to the app at a.example.com; seen is the request the app got, or nil.
func ask(t *testing.T, target string, change func(r *http.Request)) (*httptest.ResponseRecorder, *http.Request) {
	t.Helper()
	r := httptest.NewRequest("GET", target, nil)
	if change != nil {
		change(r)
	}
	w := httptest.NewRecorder()
	var seen *http.Request
	r = r.WithContext(context.WithValue(r.Context(), caddyhttp.VarsCtxKey, map[string]any{}))
	err := serveHost(w, r, caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error { seen = r; return nil }))
	if err != nil {
		t.Fatal(err)
	}
	return w, seen
}

func useSites(t *testing.T, ds ...Domain) {
	t.Helper()
	old, oldGate := hosts.Load(), gate
	gate = newLoginGate()
	hosts.Store(newHostTable(ds, "", false))
	t.Cleanup(func() { hosts.Store(old); gate = oldGate })
}

func TestSiteLogin(t *testing.T) {
	rules := &proxyspec.SiteRules{Logins: []proxyspec.Login{{User: "sam", Hash: hashOf(t, "sams password")}, {User: "lee", Hash: hashOf(t, "lees password")}},
		Redirects: []proxyspec.Redirect{{From: "/old", To: "/new"}}}
	useSites(t, Domain{Host: "a.example.com", Upstream: "10.0.0.2:80", Rules: rules}, Domain{Host: "b.example.com", Upstream: "10.0.0.3:80"})
	const site = "https://a.example.com/x"
	if w, seen := ask(t, site, nil); w.Code != 401 || seen != nil || !strings.HasPrefix(w.Header().Get("WWW-Authenticate"), "Basic ") {
		t.Fatalf("no login: %d", w.Code)
	}
	// The redirect tells nothing to a visitor who has not signed in.
	if w, _ := ask(t, "https://a.example.com/old", nil); w.Code != 401 || w.Header().Get("Location") != "" {
		t.Fatalf("a redirect before the login: %d", w.Code)
	}
	for _, c := range []struct {
		user, pass string
		ok         bool
	}{{"sam", "sams password", true}, {"lee", "lees password", true}, {"sam", "lees password", false}, {"kim", "sams password", false}, {"", "", false}, {"sam", "", false}} {
		w, seen := ask(t, site, func(r *http.Request) { r.SetBasicAuth(c.user, c.pass) })
		if (seen != nil) != c.ok || (!c.ok && w.Code != 401) {
			t.Errorf("%s/%s: code %d, reached the app: %v", c.user, c.pass, w.Code, seen != nil)
		}
		if seen != nil && seen.Header.Get("Authorization") != "" {
			t.Error("the app got the visitor's site password")
		}
	}
	// Another app's own Authorization header is left alone.
	if _, seen := ask(t, "https://b.example.com/", func(r *http.Request) { r.Header.Set("Authorization", "Bearer x") }); seen == nil || seen.Header.Get("Authorization") != "Bearer x" {
		t.Error("an app without a login lost its Authorization header")
	}
	// A login that is removed, or gets a new password, stops at once although it was remembered.
	useSitesKeepGate(Domain{Host: "a.example.com", Upstream: "10.0.0.2:80", Rules: &proxyspec.SiteRules{Logins: []proxyspec.Login{{User: "sam", Hash: hashOf(t, "another one")}}}})
	for _, u := range []string{"sam", "lee"} {
		if _, seen := ask(t, site, func(r *http.Request) { r.SetBasicAuth(u, u+"s password") }); seen != nil {
			t.Errorf("%s's old login still works", u)
		}
	}
}

func useSitesKeepGate(ds ...Domain) { hosts.Store(newHostTable(ds, "", false)) }

func TestWrongPasswordsAreLimitedPerAddress(t *testing.T) {
	useSites(t, Domain{Host: "a.example.com", Upstream: "10.0.0.2:80", Rules: &proxyspec.SiteRules{Logins: []proxyspec.Login{{User: "sam", Hash: hashOf(t, "sams password")}}}})
	now := time.Now()
	gate.now = func() time.Time { return now }
	from := func(addr, pass string) func(r *http.Request) {
		return func(r *http.Request) {
			r.RemoteAddr = addr
			r.Header.Set("X-Forwarded-For", "9.9.9.9") // never believed
			r.SetBasicAuth("sam", pass)
		}
	}
	const site = "https://a.example.com/"
	for i := range maxWrong {
		if w, _ := ask(t, site, from("192.0.2.1:1000", "wrong")); w.Code != 401 {
			t.Fatalf("try %d: %d", i, w.Code)
		}
	}
	w, seen := ask(t, site, from("192.0.2.1:1001", "sams password"))
	if w.Code != 429 || seen != nil || w.Header().Get("Retry-After") == "" {
		t.Fatalf("after %d wrong passwords: %d", maxWrong, w.Code)
	}
	if _, seen := ask(t, site, from("192.0.2.2:1000", "sams password")); seen == nil {
		t.Fatal("another address is held up too")
	}
	// Remembered now, so the blocked address gets in with the right password.
	if _, seen := ask(t, site, from("192.0.2.1:1002", "sams password")); seen == nil {
		t.Error("a remembered login was held up")
	}
	now = now.Add(wrongWindow)
	if w, _ := ask(t, site, from("192.0.2.1:1003", "wrong")); w.Code != 401 {
		t.Errorf("after the wait: %d", w.Code)
	}
}

func TestMaintenanceAndRedirects(t *testing.T) {
	useSites(t,
		Domain{Host: "a.example.com", Upstream: "10.0.0.2:80", Rules: &proxyspec.SiteRules{Maintenance: true, Message: "Back at 5 <script>x</script>"}},
		Domain{Host: "b.example.com", Upstream: "10.0.0.3:80", Rules: &proxyspec.SiteRules{Redirects: []proxyspec.Redirect{{From: "/old", To: "/new", Permanent: true}, {From: "/away", To: "https://example.org/x?a=1"}}}},
		Domain{Host: "www.example.com", Upstream: "10.0.0.3:80", Redirect: &HostRedirect{Host: "example.com", Permanent: true}})
	w, seen := ask(t, "https://a.example.com/x", func(r *http.Request) { r.Header.Set("Accept", "text/html") })
	if w.Code != 503 || seen != nil || strings.Contains(w.Body.String(), "<script>") || !strings.Contains(w.Body.String(), "Back at 5 &lt;script&gt;") {
		t.Fatalf("maintenance: %d %s", w.Code, w.Body)
	}
	if w, _ := ask(t, "https://a.example.com/x", nil); !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		t.Error("a program got HTML")
	}
	for _, c := range []struct {
		url, loc string
		code     int
	}{
		{"https://b.example.com/old?q=1", "/new?q=1", 308},
		{"https://b.example.com/old/", "/new", 308},
		{"https://b.example.com/away?q=1", "https://example.org/x?a=1&q=1", 307},
		{"https://www.example.com/p%20q?z=1", "https://example.com/p%20q?z=1", 308},
		{"https://www.example.com:8443//evil.example", "https://example.com:8443//evil.example", 308},
	} {
		if w, seen := ask(t, c.url, nil); w.Code != c.code || w.Header().Get("Location") != c.loc || seen != nil {
			t.Errorf("%s: %d %q", c.url, w.Code, w.Header().Get("Location"))
		}
	}
	if _, seen := ask(t, "https://b.example.com/older", nil); seen == nil {
		t.Error("a path that only starts the same was redirected")
	}
}
