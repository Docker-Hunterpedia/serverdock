package proxy

import (
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Static sites (plan 0043, C): the files of a published folder, answered after the logins,
// rules and protection of the app, like any app. Nothing is kept between requests: a site
// that is not asked for costs its table entry and no open file, goroutine or cache. Files
// are not compressed.

// SiteRef is proxyspec.SiteRef.
type SiteRef = proxyspec.SiteRef

// The limits of a request's path, as site_put's of a tar entry.
const (
	maxSitePath  = 1024
	maxSiteDepth = 32
)

var siteRoot atomic.Pointer[string]

// SetSiteRoot names the folder the published sites are in. The server calls it at its start.
func SetSiteRoot(dir string) { siteRoot.Store(&dir) }

// SiteDir is the folder of one published deploy: <root>/s<service>/d<deploy>. site_put
// (agentops) writes there.
func SiteDir(root string, service, deploy int64) string {
	return filepath.Join(root, "s"+strconv.FormatInt(service, 10), "d"+strconv.FormatInt(deploy, 10))
}

// serveSite answers a request for a static site, after its logins and rules.
func serveSite(w http.ResponseWriter, r *http.Request, ref SiteRef, _ Visit) error {
	// The guard counts strikes (refused and unknown paths) only for answers of an app, which
	// it knows by this variable. There is no next handler, so nothing dials it.
	caddyhttp.SetVar(r.Context(), upstreamVar, "site")

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writePage(w, http.StatusMethodNotAllowed, []byte("method not allowed\n"), "")
		return nil
	}
	if ref.Page != 0 {
		serveStatusPage(w, r, ref.Page)
		return nil
	}
	var root *os.Root
	if dir := siteRoot.Load(); dir != nil && ref.Service > 0 && ref.Deploy > 0 {
		root, _ = os.OpenRoot(SiteDir(*dir, ref.Service, ref.Deploy))
	}
	if root == nil {
		s := NotRunning()
		writePage(w, s.Status, []byte(s.Body), "")
		return nil
	}
	defer root.Close()

	s := siteAnswer{w: w, r: r, root: root, ref: ref, private: sitePrivate(r, ref.Service)}
	name, slash, ok := sitePath(r.URL.Path)
	if !ok { // a hidden or wrong name: never the app's index.html
		s.notFound()
		return nil
	}
	switch info := s.stat(name); {
	case info == nil:
	case info.IsDir():
		index := path.Join(name, "index.html")
		if i := s.stat(index); i != nil && i.Mode().IsRegular() {
			if !slash {
				// Relative links of the page need the slash. url.URL encodes what a browser
				// could read as another host, such as a backslash.
				s.cache(false)
				w.Header().Set("Location", (&url.URL{Path: "/" + name + "/", RawQuery: r.URL.RawQuery}).String())
				w.WriteHeader(http.StatusTemporaryRedirect)
				return nil
			}
			if s.file(index) {
				return nil
			}
		}
	case !slash:
		if s.file(name) {
			return nil
		}
	}
	if ref.SPA && path.Ext(name) == "" && s.file("index.html") {
		return nil
	}
	s.notFound()
	return nil
}

var statusRoot atomic.Pointer[string]

// SetStatusRoot names the folder the status pages are in (plan 0063). The server calls it at
// its start. It is not the sites' folder, whose clean-up would take them.
func SetStatusRoot(dir string) { statusRoot.Store(&dir) }

// StatusDir is the folder of one status page: <root>/p<page>. Its file is index.html.
func StatusDir(root string, page int64) string {
	return filepath.Join(root, "p"+strconv.FormatInt(page, 10))
}

// serveStatusPage serves the one file of a status page, at "/" and "/index.html". Everything
// else, and a page that is not published (it has no file), is not found.
func serveStatusPage(w http.ResponseWriter, r *http.Request, page int64) {
	var root *os.Root
	if dir := statusRoot.Load(); dir != nil && page > 0 && (r.URL.Path == "/" || r.URL.Path == "/index.html") {
		root, _ = os.OpenRoot(StatusDir(*dir, page))
	}
	if root != nil {
		defer root.Close()
		s := siteAnswer{w: w, r: r, root: root}
		if f, info := s.open("index.html"); f != nil {
			defer f.Close()
			_ = root.Close()
			h := w.Header()
			h.Set("Content-Type", "text/html; charset=utf-8")
			h.Set("Content-Security-Policy", proxyspec.StatusCSP)
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("Cache-Control", "max-age=30")
			h.Set("Etag", fmt.Sprintf(`"%x-%x"`, info.Size(), info.ModTime().UnixNano()))
			http.ServeContent(w, r, "", time.Time{}, f)
			return
		}
	}
	writePage(w, http.StatusNotFound, []byte("not found\n"), "")
}

// sitePath is the name in the site's folder that a URL path asks for, and whether it ends in a
// slash. Only the one plain spelling is accepted: no "..", ".", empty or hidden element (the
// first may be ".well-known"), so a rule on a path cannot be passed by writing it another way.
func sitePath(p string) (name string, slash, ok bool) {
	if p == "/" {
		return ".", true, true
	}
	rest, found := strings.CutPrefix(p, "/")
	if !found || len(rest) > maxSitePath {
		return "", false, false
	}
	rest, slash = strings.CutSuffix(rest, "/")
	if !fs.ValidPath(rest) || strings.IndexByte(rest, 0) >= 0 {
		return "", false, false
	}
	depth := 0
	for e := range strings.SplitSeq(rest, "/") {
		if strings.HasPrefix(e, ".") && (depth > 0 || e != ".well-known") {
			return "", false, false
		}
		depth++
	}
	if depth > maxSiteDepth {
		return "", false, false
	}
	return rest, slash, true
}

type siteAnswer struct {
	w       http.ResponseWriter
	r       *http.Request
	root    *os.Root
	ref     SiteRef
	private bool
}

// stat is what is at name, or nil: a folder or a regular file reached through real folders.
// A link is not followed, and a pipe or a device is not opened.
func (s *siteAnswer) stat(name string) fs.FileInfo {
	if name == "." {
		info, err := s.root.Stat(".")
		if err != nil {
			return nil
		}
		return info
	}
	for i := 0; ; i++ {
		if i < len(name) && name[i] != '/' {
			continue
		}
		info, err := s.root.Lstat(name[:i])
		switch {
		case err != nil:
			return nil
		case i == len(name):
			if info.IsDir() || info.Mode().IsRegular() {
				return info
			}
			return nil
		case !info.IsDir():
			return nil
		}
	}
}

// open opens a regular file of the site.
func (s *siteAnswer) open(name string) (*os.File, fs.FileInfo) {
	if info := s.stat(name); info == nil || !info.Mode().IsRegular() {
		return nil, nil
	}
	f, err := s.root.Open(name)
	if err != nil {
		return nil, nil
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, nil
	}
	return f, info
}

// cache sets who may keep the answer. A page is asked for again every time, so a new deploy
// shows at once; with logins or a restriction no shared cache may keep anything.
func (s *siteAnswer) cache(page bool) {
	v := ""
	switch {
	case s.private && page:
		v = "private, no-cache"
	case s.private:
		v = "private"
	case page:
		v = "no-cache"
	default:
		return
	}
	s.w.Header().Set("Cache-Control", v)
}

func (s *siteAnswer) headers(name string) {
	t := siteType(name)
	h := s.w.Header()
	h.Set("Content-Type", t) // always set, so nothing is guessed from the content
	h.Set("X-Content-Type-Options", "nosniff")
	s.cache(strings.HasPrefix(t, "text/html"))
}

// file answers with the file at name, with ranges and If-None-Match; false: there is none.
func (s *siteAnswer) file(name string) bool {
	f, info := s.open(name)
	if f == nil {
		return false
	}
	defer f.Close()
	_ = s.root.Close() // the open file is all that is needed now; a slow visitor holds only it
	s.headers(name)
	// The deploy is part of the tag: builds often give every file the same time.
	s.w.Header().Set("Etag", fmt.Sprintf(`"%x-%x-%x"`, s.ref.Deploy, info.Size(), info.ModTime().UnixNano()))
	// No Last-Modified, so no browser guesses how long the file stays fresh.
	http.ServeContent(s.w, s.r, "", time.Time{}, f)
	return true
}

// notFound is the site's own 404.html, or a plain 404.
func (s *siteAnswer) notFound() {
	f, info := s.open("404.html")
	if f == nil {
		writePage(s.w, http.StatusNotFound, []byte("not found\n"), "")
		return
	}
	defer f.Close()
	_ = s.root.Close()
	s.headers("404.html")
	s.w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	s.w.WriteHeader(http.StatusNotFound)
	if s.r.Method != http.MethodHead {
		_, _ = io.CopyN(s.w, f, info.Size())
	}
}

// siteType is the content type by the name's extension. The types a web page needs are named
// here, since the standard library's list is short and a server's own list varies.
func siteType(name string) string {
	ext := strings.ToLower(path.Ext(name))
	switch ext {
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".json", ".map":
		return "application/json"
	case ".txt":
		return "text/plain; charset=utf-8"
	case ".webmanifest":
		return "application/manifest+json"
	case ".ico":
		return "image/x-icon"
	case ".woff":
		return "font/woff"
	case ".woff2":
		return "font/woff2"
	case ".ttf":
		return "font/ttf"
	case ".otf":
		return "font/otf"
	case ".mp4":
		return "video/mp4"
	case ".webm":
		return "video/webm"
	}
	if t := mime.TypeByExtension(ext); t != "" {
		return t
	}
	return "application/octet-stream"
}

// sitePrivate reports whether the way to this site has logins or a restriction on who may
// visit, so that no shared cache may keep its files. It reads the entry the request came to,
// by port and by name; either one is enough.
func sitePrivate(r *http.Request, service int64) bool {
	closed := func(site *SiteRef, rules *siteRules, g guardRef) bool {
		return site != nil && site.Service == service &&
			(rules != nil && len(rules.logins) > 0 || g.app != nil && g.app.own.Restricts())
	}
	if t := table.Load(); t != nil {
		if e, ok := (*t)[localPort(r)]; ok && closed(e.site, e.rules, e.guardRef) {
			return true
		}
	}
	if t := hosts.Load(); t != nil {
		if key, ok := domains.NormaliseHost(r.Host); ok {
			if e, ok := t.lookup(key); ok && closed(e.site, e.rules, e.guardRef) {
				return true
			}
		}
	}
	return false
}
