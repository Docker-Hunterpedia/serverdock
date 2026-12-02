package proxy

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/netip"
	"strings"
	"sync"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// The two request handlers of plan 0006 step 4:
//
//   - serverdock_http answers :80 (D5, D6, D8, D14). It has no reverse_proxy, so
//     nothing on :80 reaches the control plane.
//   - serverdock_panel is the first handler of the HTTPS server when domains exist
//     (D2): it decides whether the Host is a panel host (route A, the control
//     plane's socket) or not (route B, the host table), sets HSTS on the panel
//     domain only (D15) and does the IP to domain redirect (D14).
//
// Both read the host table (hosttable.go) and the trust functions (trust.go) per
// request; neither holds state of its own beyond its immutable config.

const (
	httpHandlerName  = "serverdock_http"
	panelHandlerName = "serverdock_panel"
	// panelVar is set to "1" for a panel host; route A matches it.
	panelVar = "sd_panel"

	probePrefix = "/.well-known/serverdock/"

	pageNotReady = "HTTPS for this address isn't ready yet. The site owner can see why in ServerDock.\n"
)

var (
	registerHTTPMods sync.Once
	probeKeyOnce     sync.Once
	probeKeyBytes    []byte
)

// registerDomainModules registers the :80 and :443 handlers and the deny
// permission on first use (server mode); the remote agent never needs them.
func registerDomainModules() {
	registerHTTPMods.Do(func() {
		caddy.RegisterModule(HTTPHandler{})
		caddy.RegisterModule(PanelHandler{})
		caddy.RegisterModule(Deny{})
		caddy.RegisterModule(Manager{})
	})
}

// probeKey is k of D8: random, created on the first :80 provision in server mode,
// memory only.
func probeKey() []byte {
	probeKeyOnce.Do(func() {
		probeKeyBytes = make([]byte, 32)
		if _, err := rand.Read(probeKeyBytes); err != nil {
			panic("proxy: no randomness for the probe key")
		}
	})
	return probeKeyBytes
}

// ProbeAnswer is what :80 answers to the probe path for nonce and host: the hex
// HMAC-SHA256(k, nonce|host). Exported for the control plane's probe check (step 9),
// which runs in the same process in server mode.
func ProbeAnswer(nonce, host string) string {
	mac := hmac.New(sha256.New, probeKey())
	mac.Write([]byte(nonce))
	mac.Write([]byte{'|'})
	mac.Write([]byte(host))
	return hex.EncodeToString(mac.Sum(nil))
}

func isNonce(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// ---- host classes ----

type hostClass int

const (
	classOther       hostClass = iota // an app domain, or a name nobody knows
	classLoopback                     // localhost, 127.0.0.0/8, ::1
	classAffected                     // a non-loopback IP literal or a --panel-host name
	classPanelDomain                  // the panel's own name
)

// panelSet is the normalised --panel-host names.
func panelSet(names []string) map[string]bool {
	set := map[string]bool{}
	for _, n := range names {
		if k, ok := domains.NormaliseHost(n); ok {
			set[k] = true
		}
	}
	return set
}

// classify puts a normalised Host into its class. An IP literal is unmapped first
// (an IPv4-mapped IPv6 loopback is loopback, plan 0006 step 2 departure 9).
func classify(key string, set map[string]bool, t *hostTable) hostClass {
	if t != nil && t.panelDomain != "" && key == t.panelDomain {
		return classPanelDomain
	}
	if key == "localhost" {
		return classLoopback
	}
	lit := strings.TrimSuffix(strings.TrimPrefix(key, "["), "]")
	if a, err := netip.ParseAddr(lit); err == nil {
		if a.Unmap().IsLoopback() {
			return classLoopback
		}
		return classAffected
	}
	if set[key] {
		return classAffected
	}
	return classOther
}

// trustedForRedirects: the panel domain has a trusted certificate and keep-IP is off
// (D14). The failure condition of D14 (a newer cert_failed of kind unauthorized,
// dns or connection) needs the control plane's events; step 10 adds it as a table
// field.
func trustedForRedirects(t *hostTable) bool {
	return t != nil && t.panelDomain != "" && !t.keepIP && trusted(t.panelDomain)
}

// redirect answers 308 to https://host+port with the request's escaped path and raw
// query. host is always a normalised key or the configured panel domain, never the
// raw Host header, and the path is appended after the authority, so a path such as
// "//evil.example" stays a path.
func redirect(w http.ResponseWriter, r *http.Request, host, port string) {
	loc := "https://" + host + port + r.URL.EscapedPath()
	if loc == "https://"+host+port { // an empty path ("OPTIONS *")
		loc += "/"
	}
	if r.URL.RawQuery != "" {
		loc += "?" + r.URL.RawQuery
	}
	h := w.Header()
	h.Set("Location", loc)
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusPermanentRedirect)
}

func getOrHead(r *http.Request) bool {
	return r.Method == http.MethodGet || r.Method == http.MethodHead
}

// ---- :80 ----

// HTTPHandler is http.handlers.serverdock_http.
type HTTPHandler struct {
	// HTTPSPort is ":<port>" when the HTTPS listener is not on 443, else "".
	HTTPSPort string `json:"https_port,omitempty"`
	// Hosts are the --panel-host names.
	Hosts []string `json:"hosts,omitempty"`

	set map[string]bool
}

// CaddyModule implements caddy.Module.
func (HTTPHandler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "http.handlers." + httpHandlerName, New: func() caddy.Module { return new(HTTPHandler) }}
}

// Provision builds the host set and makes sure the probe key exists.
func (h *HTTPHandler) Provision(caddy.Context) error {
	h.set = panelSet(h.Hosts)
	probeKey()
	return nil
}

// ServeHTTP never calls next: there is nothing behind it.
func (h *HTTPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request, _ caddyhttp.Handler) error {
	key, ok := domains.NormaliseHost(r.Host)
	if !ok {
		misdirected(w)
		return nil
	}
	if rest, found := strings.CutPrefix(r.URL.Path, probePrefix); found {
		// Only the exact probe shape is answered; every other path under the prefix
		// is 404 (D8). The nonce is the control plane's, 32 lowercase hex characters.
		if n, isProbe := strings.CutPrefix(rest, "probe/"); isProbe && isNonce(n) && getOrHead(r) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte(ProbeAnswer(n, key)))
			return nil
		}
		http.NotFound(w, r)
		return nil
	}
	t := hosts.Load()
	switch classify(key, h.set, t) {
	case classLoopback:
		redirect(w, r, key, h.HTTPSPort)
	case classAffected:
		// Never to the panel domain for /api/ paths (D14); they still get the M2
		// redirect to https on the same host.
		if getOrHead(r) && !strings.HasPrefix(r.URL.Path, "/api/") && trustedForRedirects(t) {
			redirect(w, r, t.panelDomain, h.HTTPSPort)
		} else {
			redirect(w, r, key, h.HTTPSPort)
		}
	case classPanelDomain:
		if trusted(key) {
			redirect(w, r, key, h.HTTPSPort)
		} else {
			writePage(w, http.StatusServiceUnavailable, []byte(pageNotReady), "60")
		}
	default:
		e, found := hostEntry{}, false
		if t != nil {
			e, found = t.apps[key]
		}
		switch {
		case !found:
			misdirected(w)
		case e.test:
			writePage(w, http.StatusServiceUnavailable, []byte("This address uses test certificates that browsers don't trust; open https://"+key+" directly to test it.\n"), "")
		case present(key):
			redirect(w, r, key, h.HTTPSPort)
		default:
			writePage(w, http.StatusServiceUnavailable, []byte(pageNotReady), "60")
		}
	}
	return nil
}

// ---- :443, route 0 ----

// PanelHandler is http.handlers.serverdock_panel.
type PanelHandler struct {
	HTTPSPort string   `json:"https_port,omitempty"`
	Hosts     []string `json:"hosts,omitempty"`
	// AppRoutes is true when route B exists; without it every host that is not a
	// panel host is answered here with 421.
	AppRoutes bool `json:"app_routes,omitempty"`

	set map[string]bool
}

// CaddyModule implements caddy.Module.
func (PanelHandler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "http.handlers." + panelHandlerName, New: func() caddy.Module { return new(PanelHandler) }}
}

// Provision builds the host set.
func (h *PanelHandler) Provision(caddy.Context) error { h.set = panelSet(h.Hosts); return nil }

// ServeHTTP marks a panel host with the variable route A matches, or leaves the
// request to route B. It answers itself only for a redirect, a malformed Host and
// (without route B) an unknown host.
func (h *PanelHandler) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	key, ok := domains.NormaliseHost(r.Host)
	if !ok {
		misdirected(w)
		return nil
	}
	t := hosts.Load()
	switch classify(key, h.set, t) {
	case classPanelDomain:
		// HSTS on the panel domain only, no includeSubDomains, no preload (D15).
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
	case classAffected:
		if getOrHead(r) && !strings.HasPrefix(r.URL.Path, "/api/") && trustedForRedirects(t) {
			redirect(w, r, t.panelDomain, h.HTTPSPort)
			return nil
		}
	case classLoopback:
	default:
		if !h.AppRoutes {
			misdirected(w)
			return nil
		}
		return next.ServeHTTP(w, r) // route B
	}
	caddyhttp.SetVar(r.Context(), panelVar, "1")
	return next.ServeHTTP(w, r)
}

var (
	_ caddyhttp.MiddlewareHandler = (*HTTPHandler)(nil)
	_ caddyhttp.MiddlewareHandler = (*PanelHandler)(nil)
	_ caddy.Provisioner           = (*HTTPHandler)(nil)
	_ caddy.Provisioner           = (*PanelHandler)(nil)
)
