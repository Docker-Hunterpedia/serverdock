package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Texts that must never be in an answer: a file outside the site and hidden files in it.
const (
	outsideText = "OUTSIDE-SECRET"
	hiddenText  = "HIDDEN-SECRET"
)

var siteRef = SiteRef{Service: 7, Deploy: 3}

// publishTest makes a data folder with one published site and names it as the site root.
func publishTest(t testing.TB, ref SiteRef, files map[string]string) (dir string) {
	t.Helper()
	data := t.TempDir()
	dir = SiteDir(data, ref.Service, ref.Deploy)
	write := func(name, text string) {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range files {
		write(name, text)
	}
	// Beside and above the site, what no request may reach.
	write("../secret.txt", outsideText)
	write("../../secret.txt", outsideText)
	write("../d4/index.html", outsideText)
	old := siteRoot.Load()
	SetSiteRoot(data)
	t.Cleanup(func() { siteRoot.Store(old) })
	return dir
}

func siteFiles() map[string]string {
	return map[string]string{
		"index.html": "<h1>home</h1>", "app.js": "let a = 1", "docs/index.html": "docs page",
		"empty/.keep": hiddenText, ".env": hiddenText, ".git/config": hiddenText, "docs/.secret": hiddenText,
		".well-known/security.txt": "contact", ".well-known/.hidden": hiddenText, "data/noext": "raw",
	}
}

// get asks the handler for a path, as it arrives decoded.
func siteGet(t testing.TB, ref SiteRef, method, p string, edit func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "http://site.example.com/", nil)
	r.Method, r.URL.Path = method, p
	if edit != nil {
		edit(r)
	}
	w := httptest.NewRecorder()
	if err := serveSite(w, r, ref, Visit{}); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestSiteServing(t *testing.T) {
	publishTest(t, siteRef, siteFiles())
	for _, c := range []struct {
		path  string
		code  int
		body  string
		ctype string
	}{
		{"/", 200, "<h1>home</h1>", "text/html; charset=utf-8"},
		{"/index.html", 200, "<h1>home</h1>", "text/html; charset=utf-8"},
		{"/app.js", 200, "let a = 1", "text/javascript; charset=utf-8"},
		{"/docs/", 200, "docs page", "text/html; charset=utf-8"},
		{"/.well-known/security.txt", 200, "contact", "text/plain; charset=utf-8"},
		{"/data/noext", 200, "raw", "application/octet-stream"},
		{"/nothing", 404, "not found\n", ""},
		{"/empty/", 404, "not found\n", ""}, // never a listing
		{"/empty", 404, "not found\n", ""},
		{"/data/", 404, "not found\n", ""},
		{"/.well-known/", 404, "not found\n", ""},
		{"/app.js/", 404, "not found\n", ""},
		{"/app.js/x", 404, "not found\n", ""},
	} {
		w := siteGet(t, siteRef, "GET", c.path, nil)
		if w.Code != c.code || w.Body.String() != c.body {
			t.Errorf("%s: %d %q", c.path, w.Code, w.Body)
		}
		if c.ctype != "" && (w.Header().Get("Content-Type") != c.ctype || w.Header().Get("X-Content-Type-Options") != "nosniff") {
			t.Errorf("%s: headers %v", c.path, w.Header())
		}
	}
	// A folder with a page gets its slash; the query stays.
	w := siteGet(t, siteRef, "GET", "/docs", func(r *http.Request) { r.URL.RawQuery = "a=1" })
	if w.Code != 307 || w.Header().Get("Location") != "/docs/?a=1" {
		t.Errorf("redirect: %d %q", w.Code, w.Header().Get("Location"))
	}
	for _, m := range []string{"POST", "PUT", "DELETE", "OPTIONS", "TRACE", "CONNECT", "get"} {
		if w := siteGet(t, siteRef, m, "/", nil); w.Code != 405 || w.Header().Get("Allow") != "GET, HEAD" {
			t.Errorf("%s: %d", m, w.Code)
		}
	}
	// HEAD: the same headers, no body.
	if w := siteGet(t, siteRef, "HEAD", "/app.js", nil); w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Content-Length") != "9" {
		t.Errorf("head: %d %d %v", w.Code, w.Body.Len(), w.Header())
	}
}

func TestSiteHiddenAndWrongNames(t *testing.T) {
	publishTest(t, siteRef, siteFiles())
	bad := []string{
		"", "*", "x", "//", "//evil.example.com/", "/./", "/.", "/..", "/../secret.txt", "/../../secret.txt", "/docs/../.env",
		"/docs/..", "/docs/./", "/docs//", "//docs/", "/.env", "/.git/config", "/.git/", "/docs/.secret", "/.well-known/.hidden",
		"/a/.well-known/security.txt", "/.well-known/../.env", "/empty/.keep", "/\x00", "/index.html\x00", "/\xff",
		"/" + strings.Repeat("a", maxSitePath+1), strings.Repeat("/a", maxSiteDepth+1),
		`/..\secret.txt`, `/docs\..\..\secret.txt`,
	}
	// Neither a hidden nor a wrong name ever gets the app's index.html.
	for _, spa := range []bool{false, true} {
		ref := siteRef
		ref.SPA = spa
		for _, p := range bad {
			w := siteGet(t, ref, "GET", p, nil)
			body := w.Body.String()
			// A backslash is an ordinary letter of a name here: the single-page app answers it.
			plain := strings.Contains(p, `\`) && !strings.HasPrefix(p, "/..")
			if strings.Contains(body, "SECRET") || w.Code != 404 && !(spa && plain && w.Code == 200) {
				t.Errorf("spa=%v %q: %d %q", spa, p, w.Code, body)
			}
		}
	}
}

func TestSiteLinksAndSpecialFilesAreNotServed(t *testing.T) {
	dir := publishTest(t, siteRef, siteFiles())
	for name, target := range map[string]string{
		"out": "../secret.txt", "abs": filepath.Join(dir, "../secret.txt"), "hide": ".env", "updir": "..", "inside": "app.js",
		"dirlink": "docs", "404.html": ".env",
	} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	mkfifo(t, filepath.Join(dir, "pipe"))
	for _, p := range []string{"/out", "/abs", "/hide", "/updir/secret.txt", "/updir/", "/inside", "/dirlink/", "/dirlink/index.html", "/pipe", "/nothing"} {
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- siteGet(t, siteRef, "GET", p, nil) }()
		select {
		case w := <-done:
			if w.Code != 404 || w.Body.String() != "not found\n" {
				t.Errorf("%s: %d %q", p, w.Code, w.Body)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s hangs", p)
		}
	}
}

func TestSiteSPAAndOwn404(t *testing.T) {
	files := siteFiles()
	files["404.html"] = "<p>lost</p>"
	publishTest(t, siteRef, files)
	spa := siteRef
	spa.SPA = true
	for _, p := range []string{"/users/12", "/users/", "/docs/deep/link", "/empty"} {
		if w := siteGet(t, spa, "GET", p, nil); w.Code != 200 || w.Body.String() != "<h1>home</h1>" || w.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("spa %s: %d %q", p, w.Code, w.Body)
		}
	}
	// A missing file with an extension is missing.
	for _, ref := range []SiteRef{spa, siteRef} {
		w := siteGet(t, ref, "GET", "/missing.js", nil)
		if w.Code != 404 || w.Body.String() != "<p>lost</p>" || w.Header().Get("Content-Type") != "text/html; charset=utf-8" || w.Header().Get("Etag") != "" {
			t.Errorf("404.html: %d %q %v", w.Code, w.Body, w.Header())
		}
	}
	if w := siteGet(t, siteRef, "HEAD", "/missing", nil); w.Code != 404 || w.Body.Len() != 0 || w.Header().Get("Content-Length") != "11" {
		t.Errorf("head 404: %d %d %v", w.Code, w.Body.Len(), w.Header())
	}
}

func TestSiteCachingAndRanges(t *testing.T) {
	dir := publishTest(t, siteRef, siteFiles())
	w := siteGet(t, siteRef, "GET", "/app.js", nil)
	tag := w.Header().Get("Etag")
	if len(tag) < 3 || tag[0] != '"' || w.Header().Get("Cache-Control") != "" || w.Header().Get("Last-Modified") != "" || w.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatalf("%v", w.Header())
	}
	if c := siteGet(t, siteRef, "GET", "/", nil).Header().Get("Cache-Control"); c != "no-cache" {
		t.Errorf("html: %q", c)
	}
	if w := siteGet(t, siteRef, "GET", "/app.js", func(r *http.Request) { r.Header.Set("If-None-Match", tag) }); w.Code != 304 || w.Body.Len() != 0 {
		t.Errorf("if-none-match: %d", w.Code)
	}
	for hdr, want := range map[string]struct {
		code int
		body string
	}{
		"bytes=0-2": {206, "let"}, "bytes=-1": {206, "1"}, "bytes=4-": {206, "a = 1"},
		"bytes=50-60": {416, ""}, "nonsense": {416, ""},
	} {
		w := siteGet(t, siteRef, "GET", "/app.js", func(r *http.Request) { r.Header.Set("Range", hdr) })
		if w.Code != want.code || want.body != "" && w.Body.String() != want.body {
			t.Errorf("%s: %d %q", hdr, w.Code, w.Body)
		}
	}
	// A range of another version gets the whole file.
	w = siteGet(t, siteRef, "GET", "/app.js", func(r *http.Request) { r.Header.Set("Range", "bytes=0-1"); r.Header.Set("If-Range", `"old"`) })
	if w.Code != 200 || w.Body.String() != "let a = 1" {
		t.Errorf("if-range: %d %q", w.Code, w.Body)
	}
	// The next deploy changes the tag, though size and time stay.
	next := siteRef
	next.Deploy = 5
	nextDir := filepath.Join(filepath.Dir(dir), "d5")
	if err := os.Rename(dir, nextDir); err != nil {
		t.Fatal(err)
	}
	if got := siteGet(t, next, "GET", "/app.js", nil).Header().Get("Etag"); got == "" || got == tag {
		t.Errorf("same tag after a deploy: %q", got)
	}
	// The folder that is gone is "not running", never another site.
	if w := siteGet(t, siteRef, "GET", "/", nil); w.Code != 503 || w.Body.String() != BodyNotRunning {
		t.Errorf("missing folder: %d %q", w.Code, w.Body)
	}
	for _, ref := range []SiteRef{{Service: 7}, {Deploy: 5}, {Service: 8, Deploy: 5}} {
		if w := siteGet(t, ref, "GET", "/", nil); w.Code != 503 {
			t.Errorf("%+v: %d", ref, w.Code)
		}
	}
}

func FuzzSitePath(f *testing.F) {
	for _, p := range []string{"/", "/a", "/a/", "//a", "/../x", "/a/../b", "/.well-known/x", "/.env", "/a\x00", `/a\..`, "/%2e%2e/", "*"} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p string) {
		name, slash, ok := sitePath(p)
		if !ok {
			return
		}
		if name == "." {
			if p != "/" {
				t.Fatalf("%q names the root", p)
			}
			return
		}
		want := "/" + name
		if slash {
			want += "/"
		}
		if want != p || !filepath.IsLocal(name) || filepath.Clean(name) != name || strings.Contains(name, "\x00") {
			t.Fatalf("%q -> %q", p, name)
		}
		for i, e := range strings.Split(name, "/") {
			if e == "" || strings.HasPrefix(e, ".") && (i > 0 || e != ".well-known") {
				t.Fatalf("%q -> element %q", p, e)
			}
		}
	})
}

func FuzzServeSite(f *testing.F) {
	for _, p := range []string{"/", "/docs", "/../secret.txt", "/.env", "/docs/..%2f..%2fsecret.txt", "/out", "/updir/secret.txt", `/..\secret.txt`, "/.well-known/security.txt"} {
		f.Add(p, "bytes=0-", false)
		f.Add(p, "bytes=0-1,3-", true)
	}
	dir := publishTest(f, siteRef, siteFiles())
	for name, target := range map[string]string{"out": "../secret.txt", "updir": "..", "hide": ".env"} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			f.Fatal(err)
		}
	}
	f.Fuzz(func(t *testing.T, p, rng string, spa bool) {
		ref := siteRef
		ref.SPA = spa
		w := siteGet(t, ref, "GET", p, func(r *http.Request) { r.Header.Set("Range", rng) })
		if strings.Contains(w.Body.String(), "SECRET") {
			t.Fatalf("%q %q: %q", p, rng, w.Body)
		}
		if loc := w.Header().Get("Location"); loc != "" && (!strings.HasPrefix(loc, "/") || strings.HasPrefix(loc, "//") || strings.Contains(loc, `\`)) {
			t.Fatalf("%q: redirect to %q", p, loc)
		}
	})
}

// ---- everything in front of an app holds for a site ----

func siteTables(t *testing.T, ds ...Domain) *Applier {
	t.Helper()
	a := testApplier(t, ds...)
	oldGate := theGate.Swap(newLoginGate())
	t.Cleanup(func() { theGate.Store(oldGate) })
	return a
}

// askSite sends one request through the host handler; next must never run.
func askSite(t *testing.T, target string, edit func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	r := visit("GET", target)
	r = r.WithContext(context.WithValue(r.Context(), caddyhttp.VarsCtxKey, map[string]any{}))
	if edit != nil {
		edit(r)
	}
	w, err := do(r, func(http.ResponseWriter, *http.Request) error { t.Error("a site was proxied"); return nil })
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestSiteBehindTheRules(t *testing.T) {
	publishTest(t, siteRef, siteFiles())
	rules := &proxyspec.SiteRules{Logins: []proxyspec.Login{{User: "sam", Hash: hashOf(t, "sams password")}},
		Redirects: []proxyspec.Redirect{{From: "/old", To: "/docs/"}}}
	siteTables(t,
		Domain{Host: "a.example.com", Site: &siteRef, Rules: rules},
		Domain{Host: "m.example.com", Site: &siteRef, Rules: &proxyspec.SiteRules{Maintenance: true}},
		Domain{Host: "r.example.com", Site: &siteRef, Redirect: &HostRedirect{Host: "a.example.com"}},
		Domain{Host: "open.example.com", Site: &siteRef},
	)
	signIn := func(r *http.Request) { r.SetBasicAuth("sam", "sams password") }
	for _, p := range []string{"/", "/app.js", "/docs", "/old", "/nothing"} {
		if w := askSite(t, "https://a.example.com"+p, nil); w.Code != 401 || strings.Contains(w.Body.String(), "home") || w.Header().Get("Etag") != "" || w.Header().Get("Location") != "" {
			t.Errorf("%s without a login: %d %q %v", p, w.Code, w.Body, w.Header())
		}
	}
	// Signed in: the files are for this browser only.
	for p, want := range map[string]string{"/": "private, no-cache", "/app.js": "private", "/nothing.js": ""} {
		if c := askSite(t, "https://a.example.com"+p, signIn).Header().Get("Cache-Control"); want != "" && c != want {
			t.Errorf("%s: %q", p, c)
		}
	}
	if w := askSite(t, "https://a.example.com/old", signIn); w.Code != 308 && w.Code != 307 || w.Header().Get("Location") != "/docs/" {
		t.Errorf("redirect rule: %d %v", w.Code, w.Header())
	}
	if w := askSite(t, "https://open.example.com/app.js", nil); w.Code != 200 || w.Header().Get("Cache-Control") != "" {
		t.Errorf("open: %d %v", w.Code, w.Header())
	}
	if w := askSite(t, "https://m.example.com/", nil); w.Code != 503 || strings.Contains(w.Body.String(), "home") {
		t.Errorf("maintenance: %d %q", w.Code, w.Body)
	}
	if w := askSite(t, "https://r.example.com/x", nil); w.Code != 307 || w.Header().Get("Location") != "https://a.example.com/x" {
		t.Errorf("domain redirect: %d %v", w.Code, w.Header())
	}
}

// A maintenance switch, a delete (its route goes first, then its folder) and the requests
// that come meanwhile: every answer is a whole file or a page that says the site is not there.
func TestSiteDeleteAndMaintenanceWhileRequested(t *testing.T) {
	dir := publishTest(t, siteRef, siteFiles())
	ds := []Domain{{Host: "a.example.com", Site: &siteRef}}
	a := siteTables(t, ds...)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var ok, away atomic.Int64
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				switch w := askSite(t, "https://a.example.com/app.js", nil); {
				case w.Code == 200 && w.Body.String() == "let a = 1":
					ok.Add(1)
				case w.Code == 503:
					away.Add(1)
				default:
					t.Errorf("%d %q", w.Code, w.Body)
					return
				}
			}
		}()
	}
	wait := func(n *atomic.Int64) {
		for from := n.Load(); n.Load() < from+20 && !t.Failed(); {
			runtime.Gosched()
		}
	}
	wait(&ok)
	a.storeHosts(newHostTable([]Domain{{Host: "a.example.com", Site: &siteRef, Rules: &proxyspec.SiteRules{Maintenance: true}}}, "", false))
	wait(&away)
	a.storeHosts(newHostTable(ds, "", false))
	wait(&ok)
	a.storeHosts(newHostTable([]Domain{{Host: "a.example.com"}}, "", false))
	wait(&away)
	a.storeHosts(newHostTable(ds, "", false))
	wait(&ok)
	// The folder goes while requests are under way, whatever the table says.
	if err := os.Rename(dir, dir+"-gone"); err != nil {
		t.Fatal(err)
	}
	wait(&away)
	close(stop)
	wg.Wait()
}

func TestSiteBehindTheGuardAndInTheLog(t *testing.T) {
	publishTest(t, siteRef, siteFiles())
	a := siteTables(t, Domain{Host: "a.example.com", Site: &siteRef, Guard: 3})
	t.Cleanup(CloseRequestLogs)
	RequestLogs(a.base.DataDir)
	p := &edgepolicy.Policy{Version: 1, Log: logAll(), RequestID: edgepolicy.RequestIDSeparate,
		Headers: &edgepolicy.Headers{Frame: "deny"},
		Rules:   []edgepolicy.Rule{{ID: 1, Name: "b", Action: edgepolicy.ActionBlock, Match: edgepolicy.Match{Paths: []string{"/docs"}}}}}
	if err := a.SetPolicy(3, p); err != nil {
		t.Fatal(err)
	}
	w := askSite(t, "https://a.example.com/app.js", nil)
	if w.Code != 200 || w.Header().Get("X-Frame-Options") != "DENY" || w.Header().Get(requestIDHeader) == "" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	if w := askSite(t, "https://a.example.com/docs/", nil); w.Code != 403 || strings.Contains(w.Body.String(), "docs page") {
		t.Errorf("block rule: %d %q", w.Code, w.Body)
	}
	lines := logged(t, a)
	if len(lines) != 2 || lines[0].Status+lines[1].Status != 603 || lines[0].Bytes+lines[1].Bytes == 0 {
		t.Errorf("log: %+v", lines)
	}

	// Only some visitors may: no shared cache keeps a file.
	if err := a.SetPolicy(3, &edgepolicy.Policy{Version: 2, Rules: []edgepolicy.Rule{
		{ID: 2, Name: "o", Action: edgepolicy.ActionOnly, Match: edgepolicy.Match{CIDRs: []string{"8.8.4.0/24"}}}}}); err != nil {
		t.Fatal(err)
	}
	if w := askSite(t, "https://a.example.com/app.js", nil); w.Code != 200 || w.Header().Get("Cache-Control") != "private" {
		t.Errorf("restricted: %d %v", w.Code, w.Header())
	}
	if w := askSite(t, "https://a.example.com/app.js", func(r *http.Request) { r.RemoteAddr = "9.9.9.9:1" }); w.Code != 403 {
		t.Errorf("not listed: %d", w.Code)
	}
}

// Unknown paths of a site count towards a ban, as an app's 404 does.
func TestSiteNotFoundCountsForBans(t *testing.T) {
	publishTest(t, siteRef, siteFiles())
	a := siteTables(t, Domain{Host: "a.example.com", Site: &siteRef, Guard: 3})
	old := guardMemory.Swap(nil)
	t.Cleanup(func() { guardMemory.Store(old) })
	if err := a.SetPolicy(3, &edgepolicy.Policy{Version: 1, Bans: &edgepolicy.Phase{Mode: edgepolicy.ModeOn}}); err != nil {
		t.Fatal(err)
	}
	for i := range 200 {
		if w := askSite(t, "https://a.example.com/missing-"+strconv.Itoa(i)+".php", nil); w.Code == 403 {
			return
		}
	}
	t.Error("a scan of a site is never banned")
}

// Through the real proxy: a public port and a domain serve the site with its certificate.
func TestSiteThroughCaddy(t *testing.T) {
	publishTest(t, siteRef, siteFiles())
	s := newSite(t, TLSPart{}, nil)
	port := freePort(t)
	s.apply(t, Desired{
		Routes: []AppRoute{{Port: port, Site: &siteRef}},
		TLS:    TLSPart{ACME: ACME{Issuer: IssuerInternal}, Domains: []Domain{{Host: "site.example.com", Site: &siteRef}}},
	})
	url := "http://127.0.0.1:" + strconv.Itoa(port)
	for p, want := range map[string]string{"/": "<h1>home</h1>", "/docs/": "docs page", "/docs": "docs page"} {
		if got := body(t, url+p); got != want {
			t.Errorf("%s: %q", p, got)
		}
	}
	// The path as sent, without a client that tidies it.
	for _, p := range []string{"/..%2f..%2fsecret.txt", "/%2e%2e/secret.txt", "/.env", "/%2eenv", "//..//secret.txt"} {
		req, _ := http.NewRequest("GET", url, nil)
		req.URL.Opaque = p
		resp, err := freshConn.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == 200 || strings.Contains(string(b), "SECRET") {
			t.Errorf("%s: %d %q", p, resp.StatusCode, b)
		}
	}
	waitUntil(t, 20*time.Second, "a certificate for the site", func() bool { return len(matchingCerts("site.example.com")) > 0 })
	resp, got := s.tlsDo(t, "site.example.com", "site.example.com", "/app.js", map[string]string{"Range": "bytes=0-2"})
	if resp.StatusCode != 206 || got != "let" || resp.TLS == nil {
		t.Errorf("https: %d %q", resp.StatusCode, got)
	}
}

// What a site costs while nobody asks: its table entry, nothing else.
func TestSiteIdleFootprint(t *testing.T) {
	const n = 1000
	publishTest(t, siteRef, siteFiles())
	heap := func() uint64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	fds := func() int {
		e, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			return 0
		}
		return len(e)
	}
	table := func(site bool) *hostTable {
		ds := make([]Domain, n)
		for i := range ds {
			ds[i] = Domain{Host: "s" + strconv.Itoa(i) + ".example.com", Upstream: "10.200.0.2:8080"}
			if site {
				ds[i].Upstream, ds[i].Site = "", &SiteRef{Service: int64(i + 1), Deploy: 1}
			}
		}
		return newHostTable(ds, "", false)
	}
	start := heap()
	apps := table(false)
	withApps := heap()
	sites := table(true)
	withSites := heap()
	perApp, perSite := int(withApps-start)/n, int(withSites-withApps)/n
	runtime.KeepAlive(apps)
	runtime.KeepAlive(sites)
	t.Logf("heap per entry: app %d B, site %d B", perApp, perSite)
	if perSite > perApp+128 {
		t.Errorf("a site entry costs %d B, an app's %d B", perSite, perApp)
	}
	siteGet(t, siteRef, "GET", "/app.js", nil) // one-time loads (types of the system)
	g, f := runtime.NumGoroutine(), fds()
	for range 100 {
		siteGet(t, siteRef, "GET", "/app.js", nil)
		siteGet(t, siteRef, "GET", "/docs", nil)
		siteGet(t, siteRef, "GET", "/nothing", nil)
	}
	if runtime.NumGoroutine() > g || fds() > f {
		t.Errorf("left after 300 requests: goroutines %d -> %d, files %d -> %d", g, runtime.NumGoroutine(), f, fds())
	}
}

// site_put (agentops) writes to s<service>/d<deploy>; this is the other side of that.
func TestSiteDir(t *testing.T) {
	if got := SiteDir("/data/sites", 7, 3); got != filepath.Join("/data/sites", "s7", "d3") {
		t.Error(got)
	}
}

// A status page (plan 0063, D7): its one file at "/", with a policy that allows its one style
// sheet and nothing else; every other path, and a page with no file, is not found.
func TestStatusPageServing(t *testing.T) {
	data := t.TempDir()
	dir := StatusDir(data, 4)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"index.html": "<p>all up</p>", ".new-index": hiddenText, "other.txt": hiddenText, "../secret.txt": outsideText} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old := statusRoot.Load()
	SetStatusRoot(data)
	t.Cleanup(func() { statusRoot.Store(old) })
	ref := SiteRef{Page: 4}
	for _, p := range []string{"/", "/index.html"} {
		w := siteGet(t, ref, "GET", p, nil)
		if w.Code != 200 || w.Body.String() != "<p>all up</p>" {
			t.Fatalf("%s: %d %q", p, w.Code, w.Body)
		}
		h := w.Header()
		for name, want := range map[string]string{
			"Content-Type":            "text/html; charset=utf-8",
			"Content-Security-Policy": "default-src 'none'; style-src " + proxyspec.StatusStyleHash + "; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
			"X-Content-Type-Options":  "nosniff",
			"Referrer-Policy":         "no-referrer",
			"Cache-Control":           "max-age=30",
		} {
			if h.Get(name) != want {
				t.Errorf("%s %s: %q", p, name, h.Get(name))
			}
		}
		if h.Get("Set-Cookie") != "" {
			t.Errorf("a cookie: %v", h)
		}
	}
	for _, p := range []string{"/other.txt", "/.new-index", "/../secret.txt", "/index.html/", "/x", "//"} {
		if w := siteGet(t, ref, "GET", p, nil); w.Code != 404 || w.Body.String() != "not found\n" {
			t.Errorf("%s: %d %q", p, w.Code, w.Body)
		}
	}
	if w := siteGet(t, ref, "POST", "/", nil); w.Code != 405 {
		t.Errorf("POST: %d", w.Code)
	}
	if err := os.Remove(filepath.Join(dir, "index.html")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../secret.txt", filepath.Join(dir, "index.html")); err != nil {
		t.Fatal(err)
	}
	for _, r := range []SiteRef{ref, {Page: 9}} {
		if w := siteGet(t, r, "GET", "/", nil); w.Code != 404 {
			t.Errorf("page %d without its file: %d %q", r.Page, w.Code, w.Body)
		}
	}
}
