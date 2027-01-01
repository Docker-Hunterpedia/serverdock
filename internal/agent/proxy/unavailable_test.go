package proxy

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// pageview adds what a browser sends for a page a person opens over HTTPS.
func pageview(r *http.Request) {
	r.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Dest", "document")
	r.Header.Set("Sec-Fetch-Site", "none")
}

var refreshOf = regexp.MustCompile(`<meta http-equiv="refresh" content="(\d+)">`)

// delayOf is the delay of the page's reload, 0 for none.
func delayOf(body string) int {
	m := refreshOf.FindStringSubmatch(body)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

func TestOnlyAPageAPersonOpenedReloads(t *testing.T) {
	request := func(change func(*http.Request)) *http.Request {
		r := httptest.NewRequest("GET", "https://a.example.com/x", nil)
		pageview(r)
		if change != nil {
			change(r)
		}
		return r
	}
	if !reloads(request(nil)) {
		t.Fatal("a page a person opened does not reload")
	}
	// A browser also says where the request comes from; that does not matter here.
	if !reloads(request(func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") })) {
		t.Error("a page opened from another site does not reload")
	}
	no := map[string]func(*http.Request){}
	for _, name := range []string{"Accept", "Sec-Fetch-Mode", "Sec-Fetch-Dest"} {
		no[name+" missing"] = func(r *http.Request) { r.Header.Del(name) }
		no[name+" doubled"] = func(r *http.Request) { r.Header.Add(name, r.Header.Get(name)) }
		no[name+" wrong"] = func(r *http.Request) { r.Header.Set(name, "*/*") }
	}
	for _, v := range []string{"cors", "no-cors", "same-origin", "websocket", "Navigate", ""} {
		no["mode "+v] = func(r *http.Request) { r.Header.Set("Sec-Fetch-Mode", v) }
	}
	for _, v := range []string{"iframe", "frame", "empty", "image", "script", "object"} {
		no["dest "+v] = func(r *http.Request) { r.Header.Set("Sec-Fetch-Dest", v) }
	}
	for _, m := range []string{"HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "CONNECT", "TRACE", "get"} {
		no["method "+m] = func(r *http.Request) { r.Method = m }
	}
	no["an upgrade"] = func(r *http.Request) { r.Header.Set("Upgrade", "websocket") }
	no["an empty upgrade"] = func(r *http.Request) { r.Header.Set("Upgrade", "") }
	no["fetched ahead"] = func(r *http.Request) { r.Header.Set("Sec-Purpose", "prefetch") }
	no["curl"] = func(r *http.Request) { r.Header = http.Header{"Accept": {"*/*"}, "User-Agent": {"curl/8"}} }
	no["plain HTTP, no Sec-Fetch"] = func(r *http.Request) { r.Header = http.Header{"Accept": {"text/html"}} }
	for name, change := range no {
		if reloads(request(change)) {
			t.Errorf("%s: reloads", name)
		}
	}
}

func TestTheDelayIsDrawnInItsRange(t *testing.T) {
	for _, c := range []struct {
		a        away
		min, max int
	}{{awayDeploying, 10, 25}, {awayMaintenance, 30, 90}, {awayNotRunning, 30, 90}} {
		seen := map[int]int{}
		for range 10_000 {
			n := c.a.delay()
			if n < c.min || n > c.max {
				t.Fatalf("%s: %d is outside %d..%d", c.a.title, n, c.min, c.max)
			}
			seen[n]++
		}
		if len(seen) != c.max-c.min+1 {
			t.Errorf("%s: only %d different delays", c.a.title, len(seen))
		}
	}
}

// awayTable has every way an app is not there, by name, and the same on the public ports 8801..
func awayTable(t *testing.T) {
	t.Helper()
	useSites(t,
		Domain{Host: "deploy.example.com", Static: proxyspec.Maintenance()},
		Domain{Host: "gone.example.com", Static: proxyspec.NotRunning()},
		Domain{Host: "maint.example.com", Upstream: "10.0.0.2:80", Rules: &proxyspec.SiteRules{Maintenance: true, Message: "Back on Monday.\nSorry <b>all</b>."}},
		Domain{Host: "quiet.example.com", Upstream: "10.0.0.2:80", Rules: &proxyspec.SiteRules{Maintenance: true}},
		Domain{Host: "site.example.com", Site: &SiteRef{Service: 1, Deploy: 99}},
		Domain{Host: "login.example.com", Upstream: "10.0.0.2:80", Rules: &proxyspec.SiteRules{Logins: []proxyspec.Login{{User: "sam", Hash: proxyspec.DummyHash}}}},
		Domain{Host: "up.example.com", Upstream: "10.0.0.2:80"})
}

func TestWhatEachCaseAnswers(t *testing.T) {
	awayTable(t)
	for _, c := range []struct {
		host, title, words, plain, retry string
		min, max                         int
		sniff                            bool // plain text had nosniff before
	}{
		{"deploy", "Back in a moment", "This app is being updated.", "Deploying, back in a moment\n", "10", 10, 25, false},
		{"gone", "Not available", "This app is not running at the moment.", "This app is not running (ServerDock)\n", "", 30, 90, false},
		{"site", "Not available", "This app is not running at the moment.", "This app is not running (ServerDock)\n", "", 30, 90, false},
		{"maint", "Down for maintenance", "Back on Monday.\nSorry &lt;b&gt;all&lt;/b&gt;.", "Back on Monday.\nSorry <b>all</b>.\n", "300", 30, 90, true},
		{"quiet", "Down for maintenance", "We&#39;re doing some maintenance and will be back soon.", defaultMaintenance + "\n", "300", 30, 90, true},
	} {
		url := "https://" + c.host + ".example.com/some/page?q=1"
		// Everything that is no browser: byte for byte what it was.
		for _, method := range []string{"GET", "POST"} {
			if c.host == "site" && method == "POST" {
				continue // a static site takes no POST
			}
			w, seen := ask(t, url, func(r *http.Request) { r.Method = method; r.Header.Set("Accept", "application/json") })
			want := http.Header{"Content-Type": {"text/plain; charset=utf-8"}, "Cache-Control": {"no-store"}}
			if c.retry != "" {
				want.Set("Retry-After", c.retry)
			}
			if c.sniff {
				want.Set("X-Content-Type-Options", "nosniff")
			}
			if seen != nil || w.Code != 503 || w.Body.String() != c.plain || !headersEqual(w.Header(), want) {
				t.Errorf("%s %s plain: %d %q %v", method, c.host, w.Code, w.Body.String(), w.Header())
			}
		}
		// A person's page view.
		w, seen := ask(t, url, pageview)
		body, h := w.Body.String(), w.Header()
		if n := delayOf(body); seen != nil || w.Code != 503 || n < c.min || n > c.max {
			t.Errorf("%s: %d, delay %d", c.host, w.Code, delayOf(body))
		}
		words := "in about a minute."
		if c.min == 10 {
			words = "in a few seconds."
		}
		for _, s := range []string{`<html lang="en">`, "<title>" + c.title + "</title>", "<h1>" + c.title + "</h1>", c.words, "This page reloads by itself " + words,
			`<a href="/.well-known/serverdock/wait?to=%2fsome%2fpage%3fq%3d1">Stop reloading</a>`} {
			if !strings.Contains(body, s) {
				t.Errorf("%s: the page lacks %q:\n%s", c.host, s, body)
			}
		}
		for k, v := range map[string]string{"Cache-Control": "no-store", "Retry-After": c.retry, "X-Content-Type-Options": "nosniff", "X-Robots-Tag": "noindex",
			"Content-Security-Policy": "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'", "Connection": "close", "Refresh": ""} {
			if h.Get(k) != v {
				t.Errorf("%s: %s %q, want %q", c.host, k, h.Get(k), v)
			}
		}
		// A browser over plain HTTP or an old one: the page, without a reload.
		w, _ = ask(t, url, func(r *http.Request) { r.Header.Set("Accept", "text/html") })
		noReload(t, c.host, w, tryAgain)
		// A form that was sent.
		if c.host != "site" {
			w, _ = ask(t, url, func(r *http.Request) { pageview(r); r.Method = "POST" })
			noReload(t, c.host, w, "What you sent may not have arrived. Go back in your browser: your text is often still there. Then try again.")
		}
	}
}

func headersEqual(a, b http.Header) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if !slices.Equal(v, b[k]) {
			return false
		}
	}
	return true
}

func noReload(t *testing.T, what string, w *httptest.ResponseRecorder, note string) {
	t.Helper()
	body := w.Body.String()
	if w.Code != 503 || delayOf(body) != 0 || strings.Contains(body, "Stop reloading") || !strings.Contains(body, note) ||
		w.Header().Get("Connection") != "" {
		t.Errorf("%s: %d %v\n%s", what, w.Code, w.Header(), body)
	}
}

const waitURL = "https://%s.example.com/.well-known/serverdock/wait"

func waitAt(host string, to string) string {
	return strings.Replace(waitURL, "%s", host, 1) + "?to=" + url.QueryEscape(to)
}

var againOf = regexp.MustCompile(`<a href="([^"]*)">Try again</a>`)

func TestTheWaitingPage(t *testing.T) {
	awayTable(t)
	sameSite := func(r *http.Request) { pageview(r); r.Header.Set("Sec-Fetch-Site", "same-origin") }
	again := func(w *httptest.ResponseRecorder) string {
		m := againOf.FindStringSubmatch(w.Body.String())
		if m == nil {
			t.Fatalf("no Try again: %s", w.Body.String())
		}
		return strings.ReplaceAll(m[1], "&amp;", "&")
	}
	// Behind maintenance, a sign-in, no container and a running app: the proxy answers it.
	for _, host := range []string{"maint", "login", "gone", "deploy", "up", "site"} {
		w, seen := ask(t, waitAt(host, "/a/b?x=1&y=%20"), sameSite)
		h := w.Header()
		if seen != nil || w.Code != 200 || again(w) != "/a/b?x=1&y=%20" || delayOf(w.Body.String()) != 0 ||
			!strings.Contains(w.Body.String(), "<h1>This page does not reload by itself</h1>") || h.Get("Cache-Control") != "no-store" ||
			h.Get("X-Robots-Tag") != "noindex" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Connection") != "" ||
			h.Get("Content-Security-Policy") != "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'" {
			t.Errorf("%s: %d, reached the app: %v %v\n%s", host, w.Code, seen != nil, h, w.Body.String())
		}
	}
	// Where "to" may lead.
	for _, to := range []string{"", "//evil.example", "///evil.example", `/\evil.example`, `\\evil.example`, "https://evil.example/", "javascript:alert(1)",
		"evil", "/a\r\nSet-Cookie: x=1", "/a\x00", "/a b", "/é", "/" + strings.Repeat("a", 5000)} {
		w, _ := ask(t, waitAt("gone", to), sameSite)
		if w.Code != 200 || again(w) != "/" {
			t.Errorf("to %.40q: %d %q", to, w.Code, again(w))
		}
	}
	// Quotes and angle brackets stay inside the attribute.
	w, _ := ask(t, waitAt("gone", `/"><script>alert(1)</script>'`), sameSite)
	if strings.Contains(w.Body.String(), "<script>") || strings.ContainsAny(again(w), `"<>'`) {
		t.Errorf("not escaped: %s", w.Body.String())
	}
	// A link from another site, or a browser that does not say.
	for _, site := range []string{"cross-site", "same-site", ""} {
		w, _ := ask(t, waitAt("gone", "/delete-everything"), func(r *http.Request) { pageview(r); r.Header.Set("Sec-Fetch-Site", site) })
		if again(w) != "/" {
			t.Errorf("from %q: %q", site, again(w))
		}
	}
	for _, method := range []string{"POST", "PUT", "DELETE", "OPTIONS"} {
		w, seen := ask(t, waitAt("up", "/"), func(r *http.Request) { r.Method = method })
		if w.Code != 405 || w.Header().Get("Allow") != "GET, HEAD" || seen != nil {
			t.Errorf("%s: %d", method, w.Code)
		}
	}
	if w, _ := ask(t, waitAt("up", "/"), func(r *http.Request) { r.Method = "HEAD" }); w.Code != 200 {
		t.Errorf("HEAD: %d", w.Code)
	}
	// Only the exact path is the proxy's.
	for _, path := range []string{"/.well-known/serverdock/wait/", "/.well-known/serverdock/waiting", "/.well-known/serverdock%2Fwait", "/x/.well-known/serverdock/wait"} {
		if _, seen := ask(t, "https://up.example.com"+path, sameSite); seen == nil {
			t.Errorf("%s did not reach the app", path)
		}
	}
}

// The public ports answer the same way (answerPort), also for a port with no route.
func TestAPublicPortAnswersTheSame(t *testing.T) {
	old := table.Load()
	table.Store(newTable([]AppRoute{{Port: 8801, Static: proxyspec.Maintenance()}, {Port: 8802, Upstream: "10.0.0.2:80"}}))
	t.Cleanup(func() { table.Store(old) })
	send := func(port int, target string, next func(http.ResponseWriter, *http.Request) error) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", target, nil)
		pageview(r)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		ctx := context.WithValue(r.Context(), caddyhttp.VarsCtxKey, map[string]any{})
		r = r.WithContext(context.WithValue(ctx, http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}))
		w := httptest.NewRecorder()
		if err := (Handler{}).ServeHTTP(w, r, caddyhttp.HandlerFunc(next)); err != nil {
			t.Fatal(err)
		}
		return w
	}
	fail := func(http.ResponseWriter, *http.Request) error { return nil }
	for port, want := range map[int]string{8801: "This app is being updated.", 8899: "This app is not running at the moment."} {
		if w := send(port, "http://192.0.2.1/", fail); !strings.Contains(w.Body.String(), want) || delayOf(w.Body.String()) == 0 {
			t.Errorf("port %d: %d %s", port, w.Code, w.Body.String())
		}
		if w := send(port, "http://192.0.2.1"+waitPath+"?to=/x", fail); w.Code != 200 || !strings.Contains(w.Body.String(), `<a href="/x">Try again</a>`) {
			t.Errorf("port %d, waiting page: %d %s", port, w.Code, w.Body.String())
		}
	}
}
