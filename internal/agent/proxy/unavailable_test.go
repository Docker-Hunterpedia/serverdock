package proxy

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
	"github.com/Docker-Hunterpedia/serverdock/internal/reqlog"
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
	}{{awayDeploying, 20, 35}, {awayMaintenance, 30, 90}, {awayNotRunning, 30, 90}, {awayNoAnswer, 30, 90}} {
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
		{"deploy", "Back in a moment", "This app is being updated.", "Deploying, back in a moment\n", "10", 20, 35, false},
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
		if c.min == 20 {
			words = "in about half a minute."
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

// The waiting page repeats why the app is away, from what the entry holds and escaped as on
// the first page; nothing of it comes from the address.
func TestTheWaitingPageSaysWhy(t *testing.T) {
	awayTable(t)
	for host, want := range map[string]string{
		"maint":  "Back on Monday.\nSorry &lt;b&gt;all&lt;/b&gt;.",
		"quiet":  "We&#39;re doing some maintenance and will be back soon.",
		"deploy": "This app is being updated.",
		"gone":   "This app is not running at the moment.",
		"up":     readAgain,
		"login":  readAgain,
		"site":   readAgain,
	} {
		w, _ := ask(t, waitAt(host, "/x")+"&text=planted&message=planted", pageview)
		body := w.Body.String()
		if !strings.Contains(body, `<p class="text" dir="auto">`+want+`</p>`) || strings.Contains(body, "planted") || strings.Contains(body, "<b>") {
			t.Errorf("%s: the waiting page lacks %q:\n%s", host, want, body)
		}
	}
}

// A link is a target at least 44 px high: one line of 1.125rem at 1.6 and half a rem above and below.
func TestTheLinksAreLargeEnough(t *testing.T) {
	awayTable(t)
	for _, url := range []string{"https://gone.example.com/", waitAt("gone", "/")} {
		w, _ := ask(t, url, pageview)
		if !strings.Contains(w.Body.String(), "a{display:inline-block;padding:.5rem 0}") {
			t.Errorf("%s: %s", url, w.Body.String())
		}
	}
}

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

// noAnswer sends r to up.example.com with a next handler in the reverse_proxy's place.
func noAnswer(r *http.Request, next func(http.ResponseWriter, *http.Request) error) (*httptest.ResponseRecorder, error) {
	w := httptest.NewRecorder()
	r = r.WithContext(context.WithValue(r.Context(), caddyhttp.VarsCtxKey, map[string]any{}))
	return w, serveHost(w, r, caddyhttp.HandlerFunc(next), false)
}

func TestTheContainerDoesNotAnswer(t *testing.T) {
	awayTable(t)
	var lines []string
	old := logNoAnswer
	logNoAnswer = func(status int, app string, _ error) { lines = append(lines, strconv.Itoa(status)+" "+app) }
	t.Cleanup(func() { logNoAnswer = old })
	failWith := func(status int) func(http.ResponseWriter, *http.Request) error {
		return func(http.ResponseWriter, *http.Request) error { return caddyhttp.Error(status, io.ErrUnexpectedEOF) }
	}
	request := func(change func(*http.Request)) *http.Request {
		r := httptest.NewRequest("GET", "https://up.example.com/private?token=hidden", nil)
		change(r)
		return r
	}
	for _, status := range []int{502, 504} {
		// A page view, a sent form and plain HTTP all get a readable page with the same status.
		for name, c := range map[string]struct {
			change func(*http.Request)
			reload bool
		}{
			"a page view": {pageview, true},
			"a form":      {func(r *http.Request) { pageview(r); r.Method = "POST" }, false},
			"plain HTTP":  {func(r *http.Request) { r.Header.Set("Accept", "text/html") }, false},
		} {
			w, err := noAnswer(request(c.change), failWith(status))
			body, h := w.Body.String(), w.Header()
			if n := delayOf(body); err != nil || w.Code != status || (n >= 30 && n <= 90) != c.reload || !strings.Contains(body, "This app is not answering right now.") ||
				(h.Get("Connection") == "close") != c.reload || h.Get("Cache-Control") != "no-store" || h.Get("X-Robots-Tag") != "noindex" ||
				h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Content-Security-Policy") == "" || h.Get("Retry-After") != "" {
				t.Errorf("%d %s: %d %v %v\n%s", status, name, w.Code, err, h, body)
			}
			for _, leak := range []string{"example.com", "10.0.0.2", "unexpected EOF", "connection refused"} {
				if strings.Contains(body, leak) {
					t.Errorf("%d %s: the page holds %q", status, name, leak)
				}
			}
		}
	}
	if !slices.Equal(lines, []string{"502 up.example.com", "502 up.example.com", "502 up.example.com", "504 up.example.com", "504 up.example.com", "504 up.example.com"}) {
		t.Errorf("logged: %q", lines)
	}
	lines = nil
	// Everything else is left to Caddy as before.
	passes := map[string]struct {
		change func(*http.Request)
		status int
	}{
		"an API client": {func(*http.Request) {}, 502},
		"a gone caller": {pageview, 499},
		"too large":     {pageview, 413},
		"no upstream":   {pageview, 503},
		"our own fault": {pageview, 500},
	}
	for name, c := range passes {
		w, err := noAnswer(request(c.change), failWith(c.status))
		if err == nil || w.Body.Len() != 0 || len(w.Header()) != 0 {
			t.Errorf("%s: %v %d %q", name, err, w.Code, w.Body.String())
		}
	}
	// An answer of the app, also a 502, passes; and an error after it started adds nothing.
	w, err := noAnswer(request(pageview), func(w http.ResponseWriter, _ *http.Request) error {
		w.WriteHeader(502)
		_, _ = w.Write([]byte("the app's own"))
		return nil
	})
	if err != nil || w.Code != 502 || w.Body.String() != "the app's own" || w.Header().Get("Connection") != "" {
		t.Errorf("the app's 502: %v %d %q", err, w.Code, w.Body.String())
	}
	for name, start := range map[string]func(http.ResponseWriter){
		"headers": func(w http.ResponseWriter) { w.WriteHeader(200) },
		"a body":  func(w http.ResponseWriter) { _, _ = w.Write([]byte("half")) },
	} {
		var sofar string
		w, err := noAnswer(request(pageview), func(w http.ResponseWriter, _ *http.Request) error {
			start(w)
			if name == "a body" {
				sofar = "half"
			}
			return caddyhttp.Error(502, io.ErrUnexpectedEOF)
		})
		if err == nil || w.Code != 200 || w.Body.String() != sofar {
			t.Errorf("after %s: %v %d %q", name, err, w.Code, w.Body.String())
		}
	}
	// An early hint is not yet an answer.
	w, err = noAnswer(request(pageview), func(w http.ResponseWriter, _ *http.Request) error {
		w.WriteHeader(http.StatusEarlyHints)
		return caddyhttp.Error(502, io.ErrUnexpectedEOF)
	})
	if err != nil || !strings.Contains(w.Body.String(), "not answering") {
		t.Errorf("after 103: %v %q", err, w.Body.String())
	}
	if !slices.Equal(lines, []string{"502 up.example.com"}) {
		t.Errorf("logged: %q", lines)
	}
}

// Through a real Caddy: a dead container, one that breaks off, an app's own 502, a WebSocket,
// the request log, and "Connection: close" over HTTP/2.
func TestUnavailableThroughCaddy(t *testing.T) {
	s := newSite(t, TLSPart{}, nil)
	rogue := func(serve func(net.Conn)) string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go func() {
					defer c.Close()
					_, _ = c.Read(make([]byte, 4096))
					serve(c)
				}()
			}
		}()
		return l.Addr().String()
	}
	mute := rogue(func(net.Conn) {})
	half := rogue(func(c net.Conn) {
		_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nhalf")
	})
	own502 := rogue(func(c net.Conn) {
		_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 3\r\nConnection: close\r\n\r\nown")
	})
	socket := rogue(func(c net.Conn) {
		_, _ = io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\nhello")
	})
	dead := freeAddr(t)
	p := TLSPart{ACME: ACME{Issuer: IssuerInternal}}
	for name, upstream := range map[string]string{"dead": dead, "mute": mute, "half": half, "own": own502, "ws": socket} {
		p.Domains = append(p.Domains, Domain{Host: name + ".example.com", Upstream: upstream, Guard: 3})
	}
	p.Domains = append(p.Domains, Domain{Host: "deploy.example.com", Static: proxyspec.Maintenance()})
	s.apply(t, Desired{TLS: p})
	t.Cleanup(CloseRequestLogs)
	RequestLogs(s.cfg.DataDir)
	if err := s.ap.SetPolicy(3, &edgepolicy.Policy{Version: 1, Log: logAll()}); err != nil {
		t.Fatal(err)
	}
	page := map[string]string{"Accept": "text/html", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}
	for _, host := range []string{"dead", "mute"} {
		resp, body := s.tlsDo(t, host+".example.com", host+".example.com", "/x?secret=1", page)
		if resp.StatusCode != 502 || delayOf(body) < 30 || !strings.Contains(body, "This app is not answering right now.") || strings.Contains(body, "127.0.0.1") {
			t.Errorf("%s: %d\n%s", host, resp.StatusCode, body)
		}
		// Without Accept: text/html, Caddy's empty answer as before.
		resp, body = s.tlsDo(t, host+".example.com", host+".example.com", "/x", nil)
		if resp.StatusCode != 502 || body != "" {
			t.Errorf("%s for an API client: %d %q", host, resp.StatusCode, body)
		}
	}
	if resp, body := s.tlsDo(t, "half.example.com", "half.example.com", "/", page); resp.StatusCode != 200 || body != "half" {
		t.Errorf("breaks off: %d %q", resp.StatusCode, body)
	}
	if resp, body := s.tlsDo(t, "own.example.com", "own.example.com", "/", page); resp.StatusCode != 502 || body != "own" {
		t.Errorf("the app's own 502: %d %q", resp.StatusCode, body)
	}
	c, err := tls.Dial("tcp", s.tlsAddr, &tls.Config{InsecureSkipVerify: true, ServerName: "ws.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(c, "GET / HTTP/1.1\r\nHost: ws.example.com\r\nAccept: text/html\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
	var got strings.Builder
	for buf := make([]byte, 1024); !strings.Contains(got.String(), "hello"); {
		n, err := c.Read(buf)
		got.Write(buf[:n])
		if err != nil {
			break
		}
	}
	if !strings.HasPrefix(got.String(), "HTTP/1.1 101") || !strings.HasSuffix(got.String(), "hello") {
		t.Errorf("websocket: %q", got.String())
	}

	// The request log's line is the same with and without the page.
	var dl []string
	for end := time.Now().Add(5 * time.Second); len(dl) < 2 && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		dl = nil
		read, err := RequestLogs(s.cfg.DataDir).Read(context.Background(), reqlog.ReadArgs{Service: 3})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range read.Lines {
			if e.Domain == "dead.example.com" {
				dl = append(dl, e.Method+" "+e.Path+" "+strconv.Itoa(e.Status)+" "+strconv.FormatBool(e.Aborted))
			}
		}
	}
	if len(dl) != 2 || dl[0] != "GET /x 502 false" || !strings.HasPrefix(dl[1], "GET /x") || !strings.HasSuffix(dl[1], " 502 false") {
		t.Errorf("request log: %q", dl)
	}

	// An answer that reloads ends its connection, over HTTP/2 too; the same answer without a
	// reload keeps it.
	for _, h2 := range []bool{true, false} {
		for _, reload := range []bool{true, false} {
			tr := &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "tcp", s.tlsAddr)
				},
				TLSClientConfig:   &tls.Config{InsecureSkipVerify: true, ServerName: "deploy.example.com"},
				ForceAttemptHTTP2: h2,
			}
			if !h2 {
				tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
			}
			var reused []bool
			for range 2 {
				trace := &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { reused = append(reused, i.Reused) }}
				req, _ := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace), "GET", "https://deploy.example.com/", nil)
				req.Header.Set("Accept", "text/html")
				if reload {
					req.Header.Set("Sec-Fetch-Mode", "navigate")
					req.Header.Set("Sec-Fetch-Dest", "document")
				}
				resp, err := tr.RoundTrip(req)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if (resp.ProtoMajor == 2) != h2 {
					t.Fatalf("protocol %s", resp.Proto)
				}
				if reload {
					// Give the server's close (HTTP/2: GOAWAY, then the socket) time to arrive.
					time.Sleep(1500 * time.Millisecond)
				}
			}
			if reused[1] == reload {
				t.Errorf("HTTP/2 %v, reload %v: second request reused the connection: %v", h2, reload, reused[1])
			}
			tr.CloseIdleConnections()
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
	fail := func(http.ResponseWriter, *http.Request) error { return caddyhttp.Error(502, io.EOF) }
	var lines []string
	oldLog := logNoAnswer
	logNoAnswer = func(status int, app string, _ error) { lines = append(lines, strconv.Itoa(status)+" "+app) }
	t.Cleanup(func() { logNoAnswer = oldLog })
	for port, want := range map[int]string{8801: "This app is being updated.", 8802: "This app is not answering right now.", 8899: "This app is not running at the moment."} {
		if w := send(port, "http://192.0.2.1/", fail); !strings.Contains(w.Body.String(), want) || delayOf(w.Body.String()) == 0 {
			t.Errorf("port %d: %d %s", port, w.Code, w.Body.String())
		}
		if w := send(port, "http://192.0.2.1"+waitPath+"?to=/x", fail); w.Code != 200 || !strings.Contains(w.Body.String(), `<a href="/x">Try again</a>`) {
			t.Errorf("port %d, waiting page: %d %s", port, w.Code, w.Body.String())
		}
	}
	if !slices.Equal(lines, []string{"502 :8802"}) {
		t.Errorf("logged: %q", lines)
	}
}
