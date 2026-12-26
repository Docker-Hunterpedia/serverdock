package api

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Docker-Hunterpedia/serverdock/web"
)

func gz(t *testing.T, s string) []byte {
	t.Helper()
	var b bytes.Buffer
	w, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
	w.Write([]byte(s))
	w.Close()
	return b.Bytes()
}

func spaFS(t *testing.T) fstest.MapFS {
	js := strings.Repeat("console.log('app');\n", 50)
	css := strings.Repeat("body{margin:0}\n", 50)
	return fstest.MapFS{
		"index.html":                           {Data: []byte(`<!doctype html><html><body><script>start()</script></body></html>`)},
		"_app/immutable/entry/app.abc.js.gz":   {Data: gz(t, js)},
		"_app/immutable/assets/app.abc.css":    {Data: []byte(css)},
		"_app/immutable/assets/app.abc.css.gz": {Data: gz(t, css)},
		"_app/immutable/chunks/nogz.js":        {Data: []byte("x=1")}, // no pre-compressed twin
		"_app/version.json":                    {Data: []byte(`{"version":"1"}`)},
	}
}

func serve(t *testing.T, h http.Handler, path string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("GET", path, nil)
	r.Host = "127.0.0.1:8443"
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestSPAServesPreCompressedAssets(t *testing.T) {
	fsys := spaFS(t)
	h := New(Config{SPA: fsys}).Handler()
	js := strings.Repeat("console.log('app');\n", 50) // the program carries only its .gz

	// A client that accepts gzip gets the .gz as it is, with the right type and Vary.
	rec := serve(t, h, "/_app/immutable/entry/app.abc.js", map[string]string{"Accept-Encoding": "gzip, deflate, br"})
	if rec.Code != 200 || rec.Header().Get("Content-Encoding") != "gzip" || rec.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("content type %q", ct)
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(zr); string(got) != js {
		t.Error("the gzip body does not decompress to the asset")
	}
	// Without gzip: the plain text, still Vary (a cache must not mix them up).
	for name, ae := range map[string]string{"none": "", "identity": "identity", "q=0": "gzip;q=0", "br only": "br"} {
		rec := serve(t, h, "/_app/immutable/entry/app.abc.js", map[string]string{"Accept-Encoding": ae})
		if rec.Code != 200 || rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != js || rec.Header().Get("Vary") != "Accept-Encoding" {
			t.Errorf("%s: %d enc=%q vary=%q", name, rec.Code, rec.Header().Get("Content-Encoding"), rec.Header().Get("Vary"))
		}
	}
	if ct := serve(t, h, "/_app/immutable/entry/app.abc.js", nil).Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("unpacked: content type %q", ct)
	}
	// CSS likewise; a file without a .gz is served plain even to gzip clients, without Vary.
	if rec := serve(t, h, "/_app/immutable/assets/app.abc.css", map[string]string{"Accept-Encoding": "gzip"}); rec.Header().Get("Content-Encoding") != "gzip" || !strings.Contains(rec.Header().Get("Content-Type"), "css") {
		t.Errorf("css: %v", rec.Header())
	}
	if rec := serve(t, h, "/_app/immutable/chunks/nogz.js", map[string]string{"Accept-Encoding": "gzip"}); rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != "x=1" {
		t.Errorf("a file without a twin: %v %q", rec.Header(), rec.Body)
	}
	// The .gz files themselves are not routes of their own that bypass negotiation...
	// they are plain files (a request for one gets the bytes), never marked as encoded.
	if rec := serve(t, h, "/_app/immutable/entry/app.abc.js.gz", nil); rec.Header().Get("Content-Encoding") != "" {
		t.Errorf("a .gz asked for by name is labelled as encoded: %v", rec.Header())
	}
}

func TestSPACacheHeaders(t *testing.T) {
	h := New(Config{SPA: spaFS(t)}).Handler()
	for path, want := range map[string]string{
		"/_app/immutable/entry/app.abc.js":   "public, max-age=31536000, immutable",
		"/_app/immutable/assets/app.abc.css": "public, max-age=31536000, immutable",
		"/_app/immutable/chunks/nogz.js":     "public, max-age=31536000, immutable",
		"/":                                  "no-store",
		"/settings/security":                 "no-store", // the fallback
		"/_app/version.json":                 "no-cache",
	} {
		rec := serve(t, h, path, map[string]string{"Accept-Encoding": "gzip"})
		if rec.Code != 200 || rec.Header().Get("Cache-Control") != want {
			t.Errorf("%s: %d Cache-Control %q, want %q", path, rec.Code, rec.Header().Get("Cache-Control"), want)
		}
	}
}

// A domain name has dots; its pages are client-side routes, and nothing else that looks like a file falls back.
func TestSPADomainPagesFallBackToIndex(t *testing.T) {
	h := New(Config{SPA: spaFS(t)}).Handler()
	for path, want := range map[string]int{
		"/services/shop/api/domains/shop.example.com":             200,
		"/services/shop/api/domains/shop.example.com/certificate": 200,
		"/services/shop/api/domains/xn--bcher-kva.example":        200,
		"/services/shop/api/deploys/1.png":                        404,
		"/services/shop/api/domains/shop.example.com/other.png":   404,
		"/settings/security.png":                                  404,
		"/_app/immutable/missing.js":                              404,
	} {
		rec := serve(t, h, path, nil)
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
			continue
		}
		if want == 200 {
			// The same headers as any SPA page: HTML, never cached, with the CSP.
			if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
				t.Errorf("%s: Content-Type %q", path, ct)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Errorf("%s: Cache-Control %q, want no-store", path, cc)
			}
			if rec.Header().Get("Content-Security-Policy") == "" {
				t.Errorf("%s: no Content-Security-Policy", path)
			}
		}
	}
	// A dotted name under the API prefix is still the JSON 404, never the page.
	rec := serve(t, h, "/api/v1/services/shop/api/domains/shop.example.com", nil)
	if rec.Code != 404 || !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
		t.Errorf("the API path answered %d %q, want the JSON 404", rec.Code, rec.Header().Get("Content-Type"))
	}
}

var inlineHandler = regexp.MustCompile(`(?i)\son[a-z]+\s*=`)

// The CSP comes from the embedded index.html's inline scripts, has no
// 'unsafe-inline' and no 'unsafe-eval', and index.html has no inline event handler
// or inline style attribute that the policy would block.
func TestEmbeddedIndexMeetsTheCSP(t *testing.T) {
	raw, err := fs.ReadFile(web.FS(), "index.html")
	if err != nil {
		t.Fatal(err)
	}
	index := string(raw)
	if inlineHandler.MatchString(index) {
		t.Errorf("index.html has an inline event handler: %s", inlineHandler.FindString(index))
	}
	if strings.Contains(strings.ToLower(index), " style=") {
		t.Error("index.html has an inline style attribute, which style-src 'self' blocks")
	}
	h := New(Config{SPA: web.FS()}).Handler()
	csp := serve(t, h, "/", nil).Header().Get("Content-Security-Policy")
	for _, bad := range []string{"unsafe-inline", "unsafe-eval", "*"} {
		if strings.Contains(csp, bad) {
			t.Errorf("CSP contains %q: %s", bad, csp)
		}
	}
	// One hash per inline script of the embedded file, computed from it.
	if want := len(inlineScriptHashes(index)); strings.Count(csp, "'sha256-") != want {
		t.Errorf("CSP has %d script hashes, index.html has %d inline scripts: %s", strings.Count(csp, "'sha256-"), want, csp)
	}
}

// If the real build is on disk (make web), check it too (CI runs this with it present).
func TestBuiltSPAIsServedAndMeetsTheCSP(t *testing.T) {
	dir := filepath.Join("..", "..", "web", "build")
	if _, err := os.Stat(filepath.Join(dir, "index.html")); err != nil {
		t.Skip("web/build is not built (make web)")
	}
	fsys := os.DirFS(dir)
	h := New(Config{SPA: fsys}).Handler()
	raw, _ := os.ReadFile(filepath.Join(dir, "index.html"))
	if inlineHandler.MatchString(string(raw)) || strings.Contains(strings.ToLower(string(raw)), " style=") {
		t.Error("the built index.html has an inline handler or style attribute")
	}
	rec := serve(t, h, "/", nil)
	csp := rec.Header().Get("Content-Security-Policy")
	if rec.Code != 200 || strings.Contains(csp, "unsafe-") || strings.Count(csp, "'sha256-") != len(inlineScriptHashes(string(raw))) || len(inlineScriptHashes(string(raw))) == 0 {
		t.Fatalf("%d %s", rec.Code, csp)
	}
	// The theme script (plan 0020 D4): the exact text in web/src/app.html is hashed in the CSP, so the hash is the one
	// the browser computes for it.
	if app, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "app.html")); err == nil {
		a := string(app)
		i := strings.Index(a, "<script>try{var t=localStorage.getItem('sd-theme')")
		if i < 0 {
			t.Fatal("app.html has no theme script")
		}
		body := a[i+len("<script>") : i+strings.Index(a[i:], "</script>")]
		sum := sha256.Sum256([]byte(body))
		if want := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"; !strings.Contains(csp, want) {
			t.Errorf("the CSP does not hash the theme script (%s): %s", want, csp)
		}
	}
	// The favicon: linked from index.html, served as an SVG image (img-src 'self' allows it), and the
	// apple-touch-icon beside it.
	if !strings.Contains(string(raw), `<link rel="icon" href="/favicon.svg" type="image/svg+xml"`) {
		t.Error("index.html does not link /favicon.svg")
	}
	for p, ct := range map[string]string{"/favicon.svg": "image/svg+xml", "/apple-touch-icon.png": "image/png"} {
		if rec := serve(t, h, p, nil); rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), ct) {
			t.Errorf("%s: %d %q", p, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	if !strings.Contains(csp, "img-src 'self'") {
		t.Errorf("the CSP does not allow the favicon: %s", csp)
	}
	// The build keeps every .js and .css as its .gz alone (web/scripts/drop-plain.mjs). Each is served as it is to a
	// client that accepts gzip and unpacked to one that does not, under the name without .gz.
	n := 0
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.HasSuffix(p, ".js") || strings.HasSuffix(p, ".css") {
			if _, err := os.Stat(p + ".gz"); err != nil {
				t.Errorf("%s has no .gz", p)
			}
			return nil
		}
		name, ok := strings.CutSuffix(p, ".gz")
		if !ok || !(strings.HasSuffix(name, ".js") || strings.HasSuffix(name, ".css")) {
			return nil
		}
		n++
		gzb, _ := os.ReadFile(p)
		zr, err := gzip.NewReader(bytes.NewReader(gzb))
		if err != nil {
			t.Errorf("%s: %v", p, err)
			return nil
		}
		plain, err := io.ReadAll(zr)
		if err != nil || len(plain) == 0 {
			t.Errorf("%s: %d bytes, %v", p, len(plain), err)
		}
		if left, err := os.ReadFile(name); err == nil && !bytes.Equal(left, plain) {
			t.Errorf("%s does not match its .gz", name)
		}
		rel, _ := filepath.Rel(dir, name)
		cache := "public, max-age=31536000, immutable"
		if !strings.HasPrefix(filepath.ToSlash(rel), "_app/immutable/") { // the service worker and the offline page's style
			cache = "no-cache"
		}
		for accept, want := range map[string][]byte{"gzip": gzb, "identity": plain} {
			r := serve(t, h, "/"+filepath.ToSlash(rel), map[string]string{"Accept-Encoding": accept})
			if r.Code != 200 || !bytes.Equal(r.Body.Bytes(), want) || (r.Header().Get("Content-Encoding") == "gzip") != (accept == "gzip") ||
				r.Header().Get("Cache-Control") != cache || r.Header().Get("Vary") != "Accept-Encoding" {
				t.Errorf("%s with %s: %d, %d bytes, %v", rel, accept, r.Code, r.Body.Len(), r.Header())
			}
		}
		return nil
	})
	if n == 0 {
		t.Error("no compressed js or css in the build")
	}
	// A deep link falls back to index.html with the CSP; an API-looking path does not.
	if r := serve(t, h, "/settings/security", nil); r.Code != 200 || r.Header().Get("Content-Security-Policy") != csp {
		t.Errorf("the fallback: %d", r.Code)
	}
}

// The installable app (plan 0047, 47-E): the manifest's type, the worker and its policy, the offline page, and the two
// directives without which a browser loads neither manifest nor worker.
func TestSPAServesTheAppFiles(t *testing.T) {
	h := spaHandler(fstest.MapFS{
		"index.html":           {Data: []byte("<!doctype html>")},
		"sw.js":                {Data: []byte("'use strict';")},
		"manifest.webmanifest": {Data: []byte("{}")},
		"offline.html":         {Data: []byte("<!doctype html>")},
		"offline.css":          {Data: []byte("a{}")},
	})
	get := func(path string) http.Header {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 {
			t.Fatal(path, w.Code)
		}
		return w.Header()
	}
	for _, directive := range []string{"manifest-src 'self'", "worker-src 'self'", "default-src 'none'"} {
		if !strings.Contains(get("/").Get("Content-Security-Policy"), directive) {
			t.Error("the page's policy lacks", directive)
		}
	}
	sw := get("/sw.js")
	if sw.Get("Cache-Control") != "no-cache" || sw.Get("Content-Security-Policy") != "default-src 'none'; connect-src 'self'" || !strings.Contains(sw.Get("Content-Type"), "javascript") {
		t.Error("sw.js:", sw)
	}
	// The build keeps sw.js only as sw.js.gz: its policy is set all the same.
	var packed bytes.Buffer
	zw := gzip.NewWriter(&packed)
	_, _ = zw.Write([]byte("'use strict';"))
	_ = zw.Close()
	built := spaHandler(fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}, "sw.js.gz": {Data: packed.Bytes()}})
	for _, accept := range []string{"gzip", "identity"} {
		r := serve(t, built, "/sw.js", map[string]string{"Accept-Encoding": accept})
		if h := r.Header(); r.Code != 200 || h.Get("Content-Security-Policy") != "default-src 'none'; connect-src 'self'" || h.Get("Cache-Control") != "no-cache" {
			t.Errorf("sw.js.gz with %s: %d %v", accept, r.Code, h)
		}
	}
	if got := get("/manifest.webmanifest").Get("Content-Type"); got != "application/manifest+json" {
		t.Error("manifest:", got)
	}
	if get("/offline.html").Get("Content-Security-Policy") == "" {
		t.Error("the offline page has no policy")
	}
}
