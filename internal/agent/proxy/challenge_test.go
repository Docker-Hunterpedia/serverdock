package proxy

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	stdhtml "html"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
)

const (
	checkedHost = "a.example.com"
	visitorIP   = "93.184.216.34:5000"
)

// checked is a. with the check, b. of another app with the check, and a port of each kind.
func checked(t *testing.T, change func(p *edgepolicy.Policy)) *Applier {
	t.Helper()
	a := testApplier(t, Domain{Host: checkedHost, Upstream: "10.0.0.2:80", Guard: 3}, Domain{Host: "b.example.com", Upstream: "10.0.0.3:80", Guard: 4},
		Domain{Host: "t.example.com", Upstream: "10.0.0.2:80", Guard: 3, Via: "tunnel"}, Domain{Host: "p.example.com", Upstream: "10.0.0.2:80", Guard: 3, Proxied: true})
	p := &edgepolicy.Policy{Version: 1, BrowserCheck: true, Excluded: []string{"/api/", "/webhook", "/hooks/"}}
	if change != nil {
		change(p)
	}
	for _, id := range []int64{3, 4} {
		if err := a.SetPolicy(id, p); err != nil {
			t.Fatal(err)
		}
	}
	resetCounts(t)
	return a
}

func resetCounts(t *testing.T) {
	oldNow := challengeNow
	formQuota.table, postLimit.table = nil, nil
	t.Cleanup(func() { challengeNow, formQuota.table, postLimit.table = oldNow, nil, nil })
}

// send is one request; seen is what the app got, nil when it was not reached.
func send(t *testing.T, method, target string, body string, change ...func(*http.Request)) (*httptest.ResponseRecorder, *http.Request) {
	t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.RemoteAddr = visitorIP
	if method == "GET" || method == "HEAD" {
		r.Header.Set("Accept", "text/html,*/*")
	}
	if method == "POST" && body != "" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, c := range change {
		c(r)
	}
	w := httptest.NewRecorder()
	var seen *http.Request
	r = r.WithContext(context.WithValue(r.Context(), caddyhttp.VarsCtxKey, map[string]any{}))
	err := serveHost(w, r, caddyhttp.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) error { seen = r; return nil }), r.TLS == nil)
	if err != nil {
		t.Fatal(err)
	}
	return w, seen
}

type served struct{ seed, form, puzzle string }

var attr = map[string]*regexp.Regexp{
	"seed": regexp.MustCompile(`data-seed="([^"]*)"`), "puzzle": regexp.MustCompile(`data-c="([^"]*)"`),
	"form": regexp.MustCompile(`name="t" value="([^"]*)"`),
}

func parsePage(t *testing.T, body string) served {
	t.Helper()
	get := func(k string) string {
		m := attr[k].FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("no %s in the page:\n%s", k, body)
		}
		return stdhtml.UnescapeString(m[1])
	}
	return served{get("seed"), get("form"), get("puzzle")}
}

func solve(c string) string {
	for n := 0; ; n++ {
		if s := strconv.Itoa(n); solved(c, s) {
			return s
		}
	}
}

func passOf(w *httptest.ResponseRecorder) string {
	for _, c := range w.Result().Cookies() {
		if c.Name == passCookie {
			return c.Value
		}
	}
	return ""
}

func withPass(v string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Add("Cookie", passCookie+"="+v) }
}

func from(peer string) func(*http.Request) { return func(r *http.Request) { r.RemoteAddr = peer } }

func post(t *testing.T, host, form string, change ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	w, seen := send(t, "POST", "https://"+host+challengePath, form, change...)
	if seen != nil {
		t.Fatal("the app got the check's post")
	}
	return w
}

// earn does the check the way the script does.
func earn(t *testing.T, host, path string, change ...func(*http.Request)) string {
	t.Helper()
	w, _ := send(t, "GET", "https://"+host+path, "", change...)
	s := parsePage(t, w.Body.String())
	w = post(t, host, "t="+s.seed+"&n="+solve(s.puzzle), change...)
	if w.Code != http.StatusSeeOther || passOf(w) == "" {
		t.Fatalf("no pass: %d %s", w.Code, w.Body)
	}
	return passOf(w)
}

func TestWhoSeesTheCheck(t *testing.T) {
	for name, attack := range map[string]bool{"check": false, "under attack": true} {
		t.Run(name, func(t *testing.T) {
			checked(t, func(p *edgepolicy.Policy) {
				if attack {
					p.BrowserCheck, p.AttackUntil = false, time.Now().Add(time.Hour).Unix()
				}
			})
			set := func(k, v string) func(*http.Request) { return func(r *http.Request) { r.Header.Set(k, v) } }
			for what, c := range map[string]struct {
				method, path string
				change       []func(*http.Request)
				asked        bool
			}{
				"page view":            {"GET", "/", nil, true},
				"head":                 {"HEAD", "/x", nil, true},
				"navigate":             {"GET", "/x", []func(*http.Request){set("Accept", "*/*"), set("Sec-Fetch-Mode", "navigate")}, true},
				"api client":           {"GET", "/x", []func(*http.Request){set("Accept", "application/json")}, false},
				"acme validator":       {"GET", "/.well-known/acme-challenge/x", []func(*http.Request){set("Accept", "*/*")}, false},
				"post":                 {"POST", "/x", nil, false},
				"authorization":        {"GET", "/x", []func(*http.Request){set("Authorization", "Bearer x")}, false},
				"websocket":            {"GET", "/x", []func(*http.Request){set("Upgrade", "websocket")}, false},
				"excluded":             {"GET", "/api/users", nil, false},
				"excluded exact":       {"GET", "/webhook", nil, false},
				"not a whole segment":  {"GET", "/webhooks", nil, true},
				"dot segment":          {"GET", "/api/../admin", nil, true},
				"encoded dot":          {"GET", "/api/%2e%2e/admin", nil, true},
				"encoded slash":        {"GET", "/api%2fx", nil, true},
				"double encoded":       {"GET", "/api/%252e", nil, true},
				"semicolon":            {"GET", "/api/x;y", nil, true},
				"two slashes":          {"GET", "//api/x", nil, true},
				"backslash":            {"GET", "/api/%5cx", nil, true},
				"case":                 {"GET", "/API/x", nil, true},
				"trailing slash in it": {"GET", "/hooks/a/", nil, false},
			} {
				w, seen := send(t, c.method, "https://"+checkedHost+c.path, "", c.change...)
				if asked := seen == nil; asked != c.asked || c.asked && w.Code != http.StatusServiceUnavailable {
					t.Errorf("%s: asked %v, status %d", what, asked, w.Code)
				}
			}
		})
	}
}

func TestUnderAttackEnds(t *testing.T) {
	end := time.Now().Add(time.Hour)
	checked(t, func(p *edgepolicy.Policy) { p.BrowserCheck, p.AttackUntil = false, end.Unix() })
	challengeNow = func() time.Time { return end.Add(time.Second) }
	if _, seen := send(t, "GET", "https://a.example.com/", ""); seen == nil {
		t.Error("asked after the end")
	}
}

func TestThePage(t *testing.T) {
	checked(t, nil)
	const evil = `/"><script>alert(1)</script>?q=<b>`
	w, _ := send(t, "GET", "https://a.example.com/", "", func(r *http.Request) { r.URL = &url.URL{Path: "/x\"><img>", RawQuery: "q=<b>"} })
	body := w.Body.String()
	if strings.Contains(body, "<img") || strings.Contains(body, "<b>") || strings.Contains(body, evil) {
		t.Errorf("text of the request is in the page:\n%s", body)
	}
	for k, v := range map[string]string{"Cache-Control": "no-store", "Retry-After": "30", "X-Robots-Tag": "noindex",
		"X-Content-Type-Options": "nosniff", "Content-Type": "text/html; charset=utf-8"} {
		if got := w.Header().Get(k); got != v {
			t.Errorf("%s: %q", k, got)
		}
	}
	csp := w.Header().Get("Content-Security-Policy")
	for _, tag := range []string{"script", "style"} {
		_, rest, _ := strings.Cut(body, "<"+tag+">")
		inner, _, _ := strings.Cut(rest, "</"+tag+">")
		sum := sha256.Sum256([]byte(inner))
		if want := tag + "-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"; inner == "" || !strings.Contains(csp, want) {
			t.Errorf("the policy %q has no %s", csp, want)
		}
	}
	for _, want := range []string{`<html lang="en">`, "<title>", "<h1>", `role="status"`, "<noscript>", "default-src 'none'"} {
		if !strings.Contains(body+csp, want) {
			t.Errorf("no %s", want)
		}
	}
	if regexp.MustCompile(`(?i)(src|href)="?(https?:)?//`).MatchString(body) {
		t.Error("the page loads something from outside")
	}
	t.Logf("the page is %d bytes", len(body))
	if len(body) > 4<<10 {
		t.Errorf("the page grew to %d bytes", len(body))
	}
}

func TestAPassOpensTheApp(t *testing.T) {
	checked(t, nil)
	w, _ := send(t, "GET", "https://a.example.com/shop?item=1&x=%2F", "")
	s := parsePage(t, w.Body.String())
	form := "t=" + s.seed + "&n=" + solve(s.puzzle)
	w = post(t, checkedHost, form)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/shop?item=1&x=%2F" {
		t.Fatalf("%d to %q", w.Code, w.Header().Get("Location"))
	}
	c := w.Result().Cookies()[0]
	if c.Name != "__Host-sd_pass" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" ||
		c.MaxAge < 86400 || c.MaxAge > 2*86400 {
		t.Errorf("cookie %+v", c)
	}
	// Posting the same answer again gives the same pass: one page is one pass number.
	if again := passOf(post(t, checkedHost, form)); again != c.Value {
		t.Error("a replay gave another pass")
	}
	_, seen := send(t, "GET", "https://a.example.com/shop", "", func(r *http.Request) {
		r.Header.Set("Cookie", "a=1; "+passCookie+"="+c.Value+"; b=2")
	})
	if seen == nil {
		t.Fatal("a pass did not open the app")
	}
	if got := seen.Header["Cookie"]; len(got) != 1 || got[0] != "a=1; b=2" {
		t.Errorf("the app got the cookies %q", got)
	}
	if _, seen = send(t, "GET", "https://a.example.com/", "", withPass(c.Value)); seen == nil || seen.Header["Cookie"] != nil {
		t.Error("the pass reached the app")
	}
	// Also where the check is off.
	if _, seen = send(t, "GET", "https://a.example.com/api/x", "", withPass("junk")); seen.Header["Cookie"] != nil {
		t.Error("the cookie reached the app on an excluded path")
	}
}

func TestTokensDoNotStandInForEachOther(t *testing.T) {
	checked(t, nil)
	w, _ := send(t, "GET", "https://a.example.com/", "")
	s := parsePage(t, w.Body.String())
	n := solve(s.puzzle)
	pass := earn(t, checkedHost, "/")
	later := time.Now().Add(formWait + time.Second)
	challengeNow = func() time.Time { return later }
	for what, form := range map[string]string{
		"seed as a form token":   "t=" + s.seed,
		"form token with a work": "t=" + s.form + "&n=" + n,
		"pass as a form token":   "t=" + pass,
		"pass as a seed":         "t=" + pass + "&n=" + n,
		"no work":                "t=" + s.seed + "&n=x",
		"wrong work":             "t=" + s.seed + "&n=" + strconv.Itoa(len(n)) + "99999999",
		"cut":                    "t=" + s.seed[:len(s.seed)-4] + "&n=" + n,
		"nothing":                "",
	} {
		if w := post(t, checkedHost, form); passOf(w) != "" || w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: %d", what, w.Code)
		}
	}
	for what, v := range map[string]string{"seed": s.seed, "form token": s.form} {
		if _, seen := send(t, "GET", "https://a.example.com/", "", withPass(v)); seen != nil {
			t.Errorf("the %s is a pass", what)
		}
	}
	// A changed pass number, day or MAC.
	raw, err := base64.RawURLEncoding.DecodeString(pass)
	if err != nil {
		t.Fatal(err)
	}
	for i := range raw {
		x := append([]byte(nil), raw...)
		x[i] ^= 1
		if _, seen := send(t, "GET", "https://a.example.com/", "", withPass(base64.RawURLEncoding.EncodeToString(x))); seen != nil {
			t.Errorf("a pass with byte %d changed was taken", i)
		}
	}
}

func TestAPassIsBound(t *testing.T) {
	checked(t, nil)
	pass := earn(t, checkedHost, "/")
	open := func(url string, change ...func(*http.Request)) bool {
		_, seen := send(t, "GET", url, "", append(change, withPass(pass))...)
		return seen != nil
	}
	if !open("https://a.example.com/", from("93.184.216.34:9")) {
		t.Fatal("the pass does not work")
	}
	// IPv4 is bound to the /24: a mobile network may move somebody inside it.
	if !open("https://a.example.com/", from("93.184.216.35:9")) || open("https://a.example.com/", from("93.184.217.34:9")) {
		t.Error("not bound to the /24")
	}
	if open("https://b.example.com/") {
		t.Error("works on another app")
	}
	if open("https://p.example.com/") {
		t.Error("works on another name of the app")
	}
	day := time.Now().Unix()/86400*86400 + 100
	challengeNow = func() time.Time { return time.Unix(day+86400, 0) }
	if !open("https://a.example.com/") {
		t.Error("yesterday's pass is refused")
	}
	challengeNow = func() time.Time { return time.Unix(day+2*86400, 0) }
	if open("https://a.example.com/") {
		t.Error("a pass of two days ago is taken")
	}
	// IPv6 is bound to the /64.
	challengeNow = time.Now
	pass = earn(t, checkedHost, "/", from("[2a01:4f8:1:2::1]:9"))
	if !open("https://a.example.com/", from("[2a01:4f8:1:2:ffff::7]:9")) || open("https://a.example.com/", from("[2a01:4f8:1:3::1]:9")) {
		t.Error("not bound to the /64")
	}
	// A claimed address is a class of its own: its pass is no pass for the direct way.
	cf := func(r *http.Request) {
		r.RemoteAddr = "104.16.0.1:9"
		r.Header.Set("CF-Connecting-IP", "93.184.216.34")
	}
	pass = earn(t, "p.example.com", "/", cf)
	if !open("https://p.example.com/", cf) {
		t.Fatal("the pass of a claimed address does not work")
	}
	if open("https://p.example.com/") {
		t.Error("a claimed address got a pass for the direct way")
	}
	// Without a usable address: the class "unknown", for the host and day.
	unknown := func(r *http.Request) { r.RemoteAddr = "104.16.0.9:9" }
	pass = earn(t, checkedHost, "/", unknown)
	if !open("https://a.example.com/", from("104.16.0.200:9")) || open("https://a.example.com/") {
		t.Error("the unknown class")
	}
}

func TestSeedsAndFormTokensEnd(t *testing.T) {
	checked(t, nil)
	now := time.Now()
	challengeNow = func() time.Time { return now }
	w, _ := send(t, "GET", "https://a.example.com/deep?q=1", "")
	s := parsePage(t, w.Body.String())
	n := solve(s.puzzle)
	for what, at := range map[string]time.Time{"old": now.Add(tokenLife + time.Second), "from the future": now.Add(-2 * time.Minute)} {
		challengeNow = func() time.Time { return at }
		for _, form := range []string{"t=" + s.seed + "&n=" + n, "t=" + s.form} {
			w := post(t, checkedHost, form)
			if passOf(w) != "" || w.Code != http.StatusServiceUnavailable {
				t.Errorf("%s: %d", what, w.Code)
			}
		}
	}
}

func TestTheReturnPathStaysHere(t *testing.T) {
	for _, s := range []string{"", "x", "//evil.example", `/\evil.example`, "/\t/evil.example", "/ /x", "/a\r\nSet-Cookie: x", "https://evil.example",
		"/é", "/" + strings.Repeat("a", maxReturn)} {
		if safePath(s) {
			t.Errorf("%q is taken", s)
		}
	}
	checked(t, nil)
	for _, to := range []string{"//evil.example", `/\evil.example`, "https://evil.example/", "/\t/evil.example"} {
		w, _ := send(t, "GET", "https://a.example.com"+challengePath+"?to="+url.QueryEscape(to), "")
		s := parsePage(t, w.Body.String())
		w = post(t, checkedHost, "t="+s.seed+"&n="+solve(s.puzzle))
		if got := w.Header().Get("Location"); got != "/" {
			t.Errorf("%q: sent to %q", to, got)
		}
	}
	w, _ := send(t, "GET", "https://a.example.com//evil.example/x", "")
	s := parsePage(t, w.Body.String())
	w = post(t, checkedHost, "t="+s.seed+"&n="+solve(s.puzzle))
	if got := w.Header().Get("Location"); got != "/" {
		t.Errorf("sent to %q", got)
	}
}

func TestTheFormWithoutJavaScript(t *testing.T) {
	checked(t, nil)
	now := time.Unix(time.Now().Unix(), 0)
	challengeNow = func() time.Time { return now }
	form := func(from_ string) (string, *httptest.ResponseRecorder) {
		w, _ := send(t, "GET", "https://a.example.com/x", "", from(from_))
		s := parsePage(t, w.Body.String())
		return "t=" + s.form, w
	}
	f, _ := form(visitorIP)
	now = now.Add(3 * time.Second)
	w := post(t, checkedHost, f)
	if passOf(w) != "" || w.Header().Get("Retry-After") != "5" || !strings.Contains(w.Body.String(), "wait 5 seconds") {
		t.Fatalf("too early: %d %q %s", w.Code, w.Header().Get("Retry-After"), w.Body)
	}
	if got := parsePage(t, w.Body.String()); "t="+got.form != f {
		t.Error("an early press restarted the wait")
	}
	now = now.Add(6 * time.Second)
	first := passOf(post(t, checkedHost, f))
	if first == "" {
		t.Fatal("no pass after the wait")
	}
	if passOf(post(t, checkedHost, f)) != first {
		t.Error("a replay gave another pass")
	}
	for range int(formQuota.net) - 2 {
		if passOf(post(t, checkedHost, f)) == "" {
			t.Fatal("refused under the quota")
		}
	}
	w = post(t, checkedHost, f)
	if w.Code != http.StatusTooManyRequests || passOf(w) != "" || w.Header().Get("Retry-After") == "" {
		t.Fatalf("over the quota: %d", w.Code)
	}
	now = now.Add(formQuota.window)
	if passOf(post(t, checkedHost, f)) == "" {
		t.Error("the quota did not end")
	}
}

func TestTheQuota(t *testing.T) {
	visit := func(a string) Visit { return Visit{Addr: netip.MustParseAddr(a), Via: ViaDirect} }
	now := time.Unix(1_800_000_000, 0)
	form := func() quota {
		return quota{window: formQuota.window, net: formQuota.net, net48: formQuota.net48, noNet: formQuota.noNet}
	}
	q := form()
	// 20 per /48, over many /64s.
	passed := 0
	for i := range 30 {
		if q.take(1, "h", visit(fmt.Sprintf("2a01:4f8:1:%x::1", i)), now) == 0 {
			passed++
		}
	}
	if passed != int(q.net48) {
		t.Errorf("%d passes for one /48", passed)
	}
	// All visitors without a network share one count per app.
	passed = 0
	for range 100 {
		if q.take(2, "h", Visit{Via: ViaUnknown}, now) == 0 {
			passed++
		}
	}
	if passed != int(q.noNet) {
		t.Errorf("%d passes without a network", passed)
	}
	// One app holds at most half of the places, and another still gets one.
	q = form()
	for i := range 5000 {
		q.take(1, "h", visit(fmt.Sprintf("93.%d.%d.1", i/256, i%256)), now)
	}
	if n := q.held(q.table[heldAt(&q)].app, func(e *quotaEntry) bool { return e.count > 0 }); n > quotaPlaces/2 {
		t.Errorf("one app holds %d places", n)
	}
	got := 0
	for i := range 100 {
		if q.take(9, "h", visit(fmt.Sprintf("94.0.%d.1", i)), now) == 0 {
			got++
		}
	}
	if got < 50 {
		t.Errorf("another app got only %d of 100", got)
	}
	q.release(now.Add(time.Minute))
	if q.table == nil {
		t.Error("released while counting")
	}
	q.release(now.Add(q.window))
	if q.table != nil {
		t.Error("not released")
	}
}

func heldAt(q *quota) int {
	for i, e := range q.table {
		if e.count > 0 {
			return i
		}
	}
	return 0
}

// A flood of unsolved requests leaves nothing behind.
func TestNoStateBeforeThePass(t *testing.T) {
	checked(t, nil)
	p := hosts.Load().apps[checkedHost].app
	flood := func(n int) {
		r := httptest.NewRequest("GET", "https://a.example.com/", nil)
		r.Header.Set("Accept", "text/html")
		w := discard{http.Header{}}
		for i := range n {
			p.check(w, r, Visit{Addr: netip.AddrFrom4([4]byte{93, byte(i >> 16), byte(i >> 8), byte(i)}), Via: ViaDirect})
		}
	}
	heap := func() int64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	flood(100) // the key, the template and the pool
	before := heap()
	flood(20_000)
	grew := heap() - before
	t.Logf("heap after 20,000 unsolved requests: %+d KiB", grew/1024)
	if grew > 512<<10 || formQuota.table != nil || postLimit.table != nil {
		t.Errorf("a page view made state (%d bytes)", grew)
	}
}

func TestACheckedPathTakesNoRequestWithoutAPass(t *testing.T) {
	a := checked(t, nil)
	p := a.policies.bind(3, false)
	try := func(method, path string, every bool, change ...func(*http.Request)) (*httptest.ResponseRecorder, bool) {
		r := httptest.NewRequest(method, "https://a.example.com"+path, nil)
		r.RemoteAddr = visitorIP
		for _, c := range change {
			c(r)
		}
		w := httptest.NewRecorder()
		return w, p.checkRule(w, r, Visitor(r, ClientEdge{}), every)
	}
	w, done := try("POST", "/login?a=1", true)
	if !done || w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), challengePath+"?to=%2Flogin%3Fa%3D1") {
		t.Fatalf("%v %d %s", done, w.Code, w.Body)
	}
	w, done = try("POST", "/login", true, func(r *http.Request) { r.Header.Set("Accept", "text/html") })
	if !done || w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `<a href="/.well-known/serverdock/challenge?to=%2Flogin">`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w, done = try("GET", "/login", true, func(r *http.Request) { r.Header.Set("Accept", "text/html") }); w.Code != http.StatusForbidden || parsePage(t, w.Body.String()).seed == "" {
		t.Errorf("a page view on a checked path: %d", w.Code)
	}
	if _, done = try("POST", "/api/login", true); !done {
		t.Error("an excluded prefix went round a rule with a path")
	}
	if _, done = try("POST", "/x", false); done {
		t.Error("a rule without a path refused a POST")
	}
	pass := earn(t, checkedHost, "/")
	if _, done = try("POST", "/login", true, withPass(pass)); done {
		t.Error("a pass did not open the path")
	}
}

func TestThePublicPort(t *testing.T) {
	for name, c := range map[string]struct {
		domain, attack, closed bool
	}{"check": {domain: true}, "attack with a domain": {domain: true, attack: true}, "attack, only a port": {attack: true}} {
		var ds []Domain
		if c.domain {
			ds = append(ds, Domain{Host: checkedHost, Upstream: "10.0.0.2:80", Guard: 3})
		}
		a := testApplier(t, ds...)
		p := &edgepolicy.Policy{Version: 1, BrowserCheck: !c.attack}
		if c.attack {
			p.AttackUntil = time.Now().Add(time.Hour).Unix()
		}
		if err := a.SetPolicy(3, p); err != nil {
			t.Fatal(err)
		}
		for _, method := range []string{"GET", "POST"} {
			r := httptest.NewRequest(method, "http://192.0.2.1:9000/api/x", nil)
			r.RemoteAddr = visitorIP
			w := httptest.NewRecorder()
			done := (*table.Load())[9000].app.check(w, r, Visitor(r, ClientEdge{}))
			if done != c.domain || done && (w.Code != http.StatusForbidden || w.Header().Get("Set-Cookie") != "") {
				t.Errorf("%s %s: done %v, %d", name, method, done, w.Code)
			}
		}
	}
}

// Behind the tunnel there is no TLS on the socket, and the page works.
func TestTheTunnelGetsTheCheck(t *testing.T) {
	checked(t, nil)
	tun := func(r *http.Request) {
		r.TLS, r.RemoteAddr = nil, "@"
		r.Header.Set("CF-Connecting-IP", "93.184.216.34")
	}
	pass := earn(t, "t.example.com", "/", tun)
	if _, seen := send(t, "GET", "https://t.example.com/", "", tun, withPass(pass)); seen == nil {
		t.Error("the pass does not work in the tunnel")
	}
}

func TestARestrictionComesFirst(t *testing.T) {
	a := testApplier(t, Domain{Host: checkedHost, Upstream: "10.0.0.2:80", Guard: 3, Closed: true})
	resetCounts(t)
	_ = a.SetPolicy(3, &edgepolicy.Policy{Version: 1, BrowserCheck: true, CloudflareOnly: true})
	for _, c := range [][2]string{{"GET", "/"}, {"GET", challengePath}, {"POST", challengePath}} {
		if w, _ := send(t, c[0], "https://a.example.com"+c[1], "t=x"); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "cannot be opened") {
			t.Errorf("%v: %d %s", c, w.Code, w.Body)
		}
	}
}

func TestTheCheckPathTakesLittle(t *testing.T) {
	checked(t, nil)
	if w := post(t, checkedHost, "t="+strings.Repeat("a", maxForm)); w.Code != http.StatusBadRequest {
		t.Errorf("a large post: %d", w.Code)
	}
	if w, seen := send(t, "DELETE", "https://a.example.com"+challengePath, ""); w.Code != http.StatusMethodNotAllowed || seen != nil {
		t.Errorf("%d", w.Code)
	}
}

func BenchmarkChallengePage(b *testing.B) {
	p := &appPolicy{service: 3, own: &edgepolicy.Policy{BrowserCheck: true}}
	r := httptest.NewRequest("GET", "https://a.example.com/shop?item=1", nil)
	r.Header.Set("Accept", "text/html")
	v := Visitor(r, ClientEdge{})
	b.ReportAllocs()
	for b.Loop() {
		p.check(discard{http.Header{}}, r, v)
	}
}

func BenchmarkChallengeVerify(b *testing.B) {
	p := &appPolicy{service: 3, own: &edgepolicy.Policy{BrowserCheck: true}}
	v := Visit{Addr: netip.MustParseAddr("93.184.216.34"), Via: ViaDirect}
	body := make([]byte, headLen+5)
	body[0] = tokenVersion
	seed := p.tokenMAC(labelSeed, "a.example.com", v, body)
	token, c := p.sign(labelSeed, "a.example.com", v, body), puzzle(seed)
	n := solve(c)
	b.ReportAllocs()
	for b.Loop() {
		_, mac, ok := p.open(labelSeed, "a.example.com", v, token)
		if !ok || !solved(puzzle(mac), n) {
			b.Fatal("refused")
		}
	}
}

func BenchmarkPassHolder(b *testing.B) {
	p := &appPolicy{service: 3, own: &edgepolicy.Policy{BrowserCheck: true}}
	r := httptest.NewRequest("GET", "https://a.example.com/", nil)
	v := Visitor(r, ClientEdge{})
	body := make([]byte, headLen)
	body[0] = tokenVersion
	day := uint32(time.Now().Unix() / 86400)
	body[1], body[2], body[3], body[4] = byte(day>>24), byte(day>>16), byte(day>>8), byte(day)
	r.Header.Set("Cookie", "a=1; "+passCookie+"="+p.sign(labelPass, "a.example.com", v, body))
	b.ReportAllocs()
	for b.Loop() {
		if _, ok := p.passHolder(r, v); !ok {
			b.Fatal("no pass")
		}
	}
}

// A guarded app without the check pays only for looking.
func BenchmarkCheckOff(b *testing.B) {
	p := &appPolicy{service: 3, own: &edgepolicy.Policy{}}
	r := httptest.NewRequest("GET", "https://a.example.com/", nil)
	r.Header.Set("Cookie", "a=1; b=2")
	v := Visitor(r, ClientEdge{})
	w := discard{http.Header{}}
	b.ReportAllocs()
	for b.Loop() {
		p.check(w, r, v)
	}
}

type discard struct{ h http.Header }

func (d discard) Header() http.Header         { clear(d.h); return d.h }
func (d discard) Write(b []byte) (int, error) { return len(b), nil }
func (d discard) WriteHeader(int)             {}

// The security review of the tokens, point by point (plan 0040, section D).

// 1. A pass never opens a new limit: what it is counted on depends on the way in.
func TestWhatAPassCountsOn(t *testing.T) {
	checked(t, nil)
	p := hosts.Load().apps[checkedHost].app
	for name, c := range map[string]struct {
		host     string
		change   func(*http.Request)
		class    byte
		byNumber bool
	}{
		"direct": {checkedHost, from(visitorIP), classProven, false},
		"local":  {checkedHost, from("10.1.2.3:9"), classProven, true},
		"claimed": {"p.example.com", func(r *http.Request) {
			r.RemoteAddr = "104.16.0.1:9"
			r.Header.Set("CF-Connecting-IP", "93.184.216.34")
		}, classClaimed, true},
		"none": {checkedHost, from("104.16.0.9:9"), classNone, true},
	} {
		pass := earn(t, c.host, "/", c.change)
		r := httptest.NewRequest("GET", "https://"+c.host+"/", nil)
		c.change(r)
		r.Header.Set("Cookie", passCookie+"="+pass)
		h, ok := p.passHolder(r, Visitor(r, ClientEdge{Proxied: c.host == "p.example.com"}))
		if !ok || h.class != c.class || h.byNumber != c.byNumber || h.number == (passNumber{}) || r.Header.Get("Cookie") == "" {
			t.Errorf("%s: %v %+v", name, ok, h.class)
		}
	}
}

// 2. The POST comes after the restrictions and has a limit of its own.
func TestThePostHasItsOwnLimit(t *testing.T) {
	checked(t, nil)
	for i := range int(postLimit.net) {
		if w := post(t, checkedHost, "t=x&n=1"); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("post %d: %d", i, w.Code)
		}
	}
	if w := post(t, checkedHost, "t=x&n=1"); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Errorf("over the limit: %d", w.Code)
	}
	if w := post(t, checkedHost, "t=x&n=1", from("93.184.216.35:9")); w.Code != http.StatusServiceUnavailable {
		t.Errorf("the address beside it: %d", w.Code)
	}
	// A full table lets through.
	for i := range 3000 {
		postLimit.take(3, checkedHost, Visit{Addr: netip.AddrFrom4([4]byte{93, byte(i >> 8), byte(i), 1}), Via: ViaDirect}, time.Now())
	}
	if d := postLimit.take(3, checkedHost, Visit{Addr: netip.MustParseAddr("94.1.1.1"), Via: ViaDirect}, time.Now()); d != 0 {
		t.Errorf("a full table refused: %v", d)
	}
}

// 3. Switching "Under attack" on ends every pass and answer made before.
func TestUnderAttackEndsStockpiledPasses(t *testing.T) {
	a := checked(t, nil)
	pass := earn(t, checkedHost, "/")
	w, _ := send(t, "GET", "https://a.example.com/", "")
	s := parsePage(t, w.Body.String())
	end := time.Now().Add(time.Hour)
	set := func(v, until int64) {
		if err := a.SetPolicy(3, &edgepolicy.Policy{Version: v, BrowserCheck: true, AttackUntil: until}); err != nil {
			t.Fatal(err)
		}
	}
	set(2, end.Unix())
	if _, seen := send(t, "GET", "https://a.example.com/", "", withPass(pass)); seen != nil {
		t.Error("a pass from before the attack still works")
	}
	if passOf(post(t, checkedHost, "t="+s.seed+"&n="+solve(s.puzzle))) != "" {
		t.Error("a seed from before the attack still works")
	}
	during := earn(t, checkedHost, "/")
	if _, seen := send(t, "GET", "https://a.example.com/", "", withPass(during)); seen == nil {
		t.Fatal("a pass of the attack does not work")
	}
	challengeNow = func() time.Time { return end.Add(time.Second) }
	if _, seen := send(t, "GET", "https://a.example.com/", "", withPass(during)); seen != nil {
		t.Error("a pass of the attack outlived it")
	}
}

// 4. A changed address gets a page that says why, and the script waits the second time.
func TestAMismatchSaysWhy(t *testing.T) {
	checked(t, nil)
	pass := earn(t, checkedHost, "/")
	w, _ := send(t, "GET", "https://a.example.com/", "", from("94.1.1.1:9"), withPass(pass))
	if !strings.Contains(w.Body.String(), "network address changed") || !strings.Contains(w.Body.String(), " data-again>") {
		t.Errorf("the page says nothing:\n%s", w.Body)
	}
	w, _ = send(t, "GET", "https://a.example.com/deep", "")
	if strings.Contains(w.Body.String(), " data-again>") {
		t.Error("a first visit is called a mismatch")
	}
	s := parsePage(t, w.Body.String())
	w = post(t, checkedHost, "t="+s.seed+"&n="+solve(s.puzzle), from("94.1.1.1:9"))
	if passOf(w) != "" || !strings.Contains(w.Body.String(), " data-again>") {
		t.Fatalf("%d", w.Code)
	}
	again := parsePage(t, w.Body.String())
	w = post(t, checkedHost, "t="+again.seed+"&n="+solve(again.puzzle), from("94.1.1.1:9"))
	if w.Header().Get("Location") != "/deep" {
		t.Errorf("sent to %q", w.Header().Get("Location"))
	}
}

// 5. Exactly one pass cookie.
func TestOnlyOnePassCookie(t *testing.T) {
	checked(t, nil)
	pass := earn(t, checkedHost, "/")
	for name, c := range map[string]string{
		"twice":       passCookie + "=" + pass + "; " + passCookie + "=" + pass,
		"junk after":  passCookie + "=" + pass + "; " + passCookie + "=junk",
		"junk before": passCookie + "=junk; " + passCookie + "=" + pass,
		"a flood":     strings.Repeat(passCookie+"="+pass+"; ", 500),
		"too long":    passCookie + "=" + pass + "A",
		"too short":   passCookie + "=" + pass[1:],
	} {
		if _, seen := send(t, "GET", "https://a.example.com/", "", func(r *http.Request) { r.Header.Set("Cookie", c) }); seen != nil {
			t.Errorf("%s: opened", name)
		}
	}
	_, seen := send(t, "GET", "https://a.example.com/api/x", "", func(r *http.Request) { r.Header.Set("Cookie", passCookie+"=a; x=1; "+passCookie+"=b") })
	if got := seen.Header.Get("Cookie"); got != "x=1" {
		t.Errorf("the app got %q", got)
	}
}

// 6. The MAC covers every field: the app, the name, the end of the attack, the visitor, and
// each byte of the token.
func TestTheMACCoversEveryField(t *testing.T) {
	v := Visit{Addr: netip.MustParseAddr("93.184.216.34"), Via: ViaDirect}
	p := &appPolicy{service: 3, own: &edgepolicy.Policy{}}
	body := []byte("\x01day!0123456789abcdef/path")
	base := p.tokenMAC(labelSeed, "a.example.com", v, body)
	attack := &appPolicy{service: 3, own: &edgepolicy.Policy{AttackUntil: time.Now().Add(time.Hour).Unix()}}
	other := map[string][32]byte{
		"label":   p.tokenMAC(labelForm, "a.example.com", v, body),
		"service": (&appPolicy{service: 4, own: p.own}).tokenMAC(labelSeed, "a.example.com", v, body),
		"host":    p.tokenMAC(labelSeed, "b.example.com", v, body),
		"attack":  attack.tokenMAC(labelSeed, "a.example.com", v, body),
		"address": p.tokenMAC(labelSeed, "a.example.com", Visit{Addr: netip.MustParseAddr("93.184.217.34"), Via: ViaDirect}, body),
		"class":   p.tokenMAC(labelSeed, "a.example.com", Visit{Addr: v.Addr, Via: ViaTunnel}, body),
	}
	for i := range body {
		x := append([]byte(nil), body...)
		x[i] ^= 1
		other[fmt.Sprintf("byte %d", i)] = p.tokenMAC(labelSeed, "a.example.com", v, x)
	}
	for name, m := range other {
		if m == base {
			t.Errorf("%s is not covered", name)
		}
	}
	// And a token with any byte changed is refused.
	token, err := base64.RawURLEncoding.DecodeString(p.sign(labelSeed, "a.example.com", v, body))
	if err != nil {
		t.Fatal(err)
	}
	for i := range token {
		x := append([]byte(nil), token...)
		x[i] ^= 1
		if _, _, ok := p.open(labelSeed, "a.example.com", v, base64.RawURLEncoding.EncodeToString(x)); ok {
			t.Errorf("byte %d changed and taken", i)
		}
	}
}

// The check's path does not take anybody where another site points, and a page another site
// sent somebody to does not navigate on by itself (security review of 40-D, point 1).
func TestAnotherSiteCannotSteer(t *testing.T) {
	checked(t, nil)
	site := func(v string) func(*http.Request) {
		return func(r *http.Request) {
			if v != "" {
				r.Header.Set("Sec-Fetch-Site", v)
			}
		}
	}
	for from, want := range map[string]string{"same-origin": "/delete", "none": "/delete", "cross-site": "/", "same-site": "/", "": "/"} {
		w, _ := send(t, "GET", "https://a.example.com"+challengePath+"?to=%2Fdelete", "", site(from))
		s := parsePage(t, w.Body.String())
		for name, form := range map[string]string{"script": "t=" + s.seed + "&n=" + solve(s.puzzle)} {
			if got := post(t, checkedHost, form).Header().Get("Location"); got != want {
				t.Errorf("asked by %q, %s: sent to %q", from, name, got)
			}
		}
		// A page for another site's request is sandboxed, so that what it leads to stays
		// that site's request.
		w, _ = send(t, "GET", "https://a.example.com/delete?x=1", "", site(from))
		sandboxed := strings.HasSuffix(w.Header().Get("Content-Security-Policy"), "; sandbox allow-scripts allow-forms")
		if sandboxed != (want == "/") {
			t.Errorf("asked by %q: sandboxed %v", from, sandboxed)
		}
		challengeNow = time.Now
		postLimit.table = nil
	}
}

// Without a check, there is no page to be had at the check's path.
func TestNoPageWithoutACheck(t *testing.T) {
	a := testApplier(t, Domain{Host: checkedHost, Upstream: "10.0.0.2:80", Guard: 3})
	resetCounts(t)
	if err := a.SetPolicy(3, &edgepolicy.Policy{Version: 1, RequestID: edgepolicy.RequestIDSeparate}); err != nil {
		t.Fatal(err)
	}
	w, seen := send(t, "GET", "https://a.example.com"+challengePath+"?to=%2Fdelete", "", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") })
	if seen != nil || w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Errorf("%d %q", w.Code, w.Header().Get("Location"))
	}
}

// Behind a hop that says the visitor came over plain HTTP nobody could keep a pass: once to
// HTTPS, then words, never a loop.
func TestPlainHTTPBehindAHop(t *testing.T) {
	checked(t, nil)
	hop := func(header, value string) func(*http.Request) {
		return func(r *http.Request) {
			r.RemoteAddr = "104.16.0.1:443" // Cloudflare's edge
			r.Header.Set("CF-Connecting-IP", "93.184.216.34")
			r.Header.Set(header, value)
		}
	}
	for _, h := range []func(*http.Request){hop("X-Forwarded-Proto", "http"), hop("CF-Visitor", `{"scheme":"http"}`)} {
		w, seen := send(t, "GET", "https://p.example.com/a?b=1", "", h)
		if seen != nil || w.Code != http.StatusTemporaryRedirect || w.Header().Get("Location") != "https://p.example.com/a?b=1" {
			t.Fatalf("%d %q", w.Code, w.Header().Get("Location"))
		}
		again, _ := send(t, "GET", "https://p.example.com/a", "", h, func(r *http.Request) { r.Header.Set("Cookie", httpsTried+"=1") })
		if again.Code != http.StatusServiceUnavailable || !strings.Contains(again.Body.String(), "needs HTTPS") {
			t.Errorf("a second time: %d %s", again.Code, again.Body)
		}
		if w := post(t, "p.example.com", "t=x", h); passOf(w) != "" || !strings.Contains(w.Body.String(), "needs HTTPS") {
			t.Errorf("post: %d %s", w.Code, w.Body)
		}
	}
	// Anybody's own header on a direct request changes nothing.
	if w, _ := send(t, "GET", "https://a.example.com/", "", func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "http") }); w.Code != http.StatusServiceUnavailable {
		t.Errorf("direct: %d", w.Code)
	}
	// Through the server's own tunnel the socket redirects before the check is asked (plan 0041).
	w, seen := send(t, "GET", "https://t.example.com/a?b=1", "", func(r *http.Request) {
		r.TLS, r.RemoteAddr = nil, "@"
		r.Header.Set("X-Forwarded-Proto", "http")
	})
	if seen != nil || w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != "https://t.example.com/a?b=1" {
		t.Errorf("tunnel: %d %q", w.Code, w.Header().Get("Location"))
	}
}

// Claimed addresses, which anybody can make up, hold at most half of the form's places.
func TestClaimsTakeHalfOfTheFormQuota(t *testing.T) {
	q := quota{window: formQuota.window, net: formQuota.net, net48: formQuota.net48, noNet: formQuota.noNet}
	now := time.Unix(1_800_000_000, 0)
	for i := range 6000 {
		q.take(int64(i%8+1), "h", Visit{Addr: netip.AddrFrom4([4]byte{93, byte(i >> 8), byte(i), 1}), Via: ViaCloudflare}, now)
	}
	if n := q.claimedHeld(func(e *quotaEntry) bool { return e.count > 0 }); n > quotaPlaces/2 {
		t.Errorf("claims hold %d places", n)
	}
	got := 0
	for i := range 100 {
		if q.take(9, "h", Visit{Addr: netip.AddrFrom4([4]byte{94, 0, byte(i), 1}), Via: ViaDirect}, now) == 0 {
			got++
		}
	}
	if got < 50 {
		t.Errorf("direct visitors got %d of 100", got)
	}
}
