package proxy

import (
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/connproof"
)

// Plan 0004 step 6b, ADR 0004 addendum A: every app port is a listener of ONE
// Caddy server whose route is this handler followed by one reverse_proxy that
// dials {http.vars.sd_upstream}. What a request gets is decided here, from an
// immutable table keyed by the local port it arrived on, so a deploy switch is
// one atomic pointer store and no Caddy reload.

// appHandlerName is the module name; its ID is http.handlers.serverdock_app.
const (
	appHandlerName = "serverdock_app"
	// upstreamVar is the request variable the reverse_proxy dials. Only server
	// side code can set an http.vars entry: the map is created per request in
	// caddyhttp.Server.ServeHTTP (server.go:1412, VarsCtxKey) and no client input
	// is ever copied into it.
	upstreamVar = "sd_upstream"
	// upstreamDial is the placeholder form of the variable, replaced per request
	// (reverseproxy/hosts.go:117, fillDialInfo).
	upstreamDial = "{http.vars." + upstreamVar + "}"
	// modeHost is Handler.Mode for the host-keyed handler.
	modeHost = "host"
)

// appEntry is one port's answer: a static page (upstream == "") or an upstream.
type appEntry struct {
	status     int
	body       []byte // converted once when the table is built: no per-response allocation
	retryAfter string // "" = no header
	upstream   string // "ip:port"
	pool       *pool  // several containers to share requests between; nil: only upstream
	rules      *siteRules
	site       *SiteRef // a static site (plan 0043)
	guardRef            // plan 0040
}

// pool is the addresses a route's requests are shared between, taken in turn. The counter
// is in the table, so a new table starts again from the first.
type pool struct {
	addrs []string
	n     atomic.Uint32
}

// newPool is nil for fewer than two addresses.
func newPool(addrs []string) *pool {
	if len(addrs) < 2 {
		return nil
	}
	return &pool{addrs: addrs}
}

// next is where the next request goes: the entry's upstream, or the pool's next address.
func (p *pool) next(upstream string) string {
	if p == nil {
		return upstream
	}
	return p.addrs[(p.n.Add(1)-1)%uint32(len(p.addrs))]
}

// appTable maps a public port to its entry. A table is never modified after it
// is stored.
type appTable map[int]appEntry

// table is the only package-level state besides the module registration: the
// table the handler reads. The zero value (nil) means "no app routes".
//
// Exactly one Applier may write it per process, and it does: Caddy itself is a
// process singleton (caddy.Load replaces the one running config), so a second
// Applier would replace the first one's config as well. Only Applier.commit
// stores it (Start and Stop, every successful load and the store-only switch all
// go through it). Server mode only; the
// remote agent never builds an Applier with a panel, so it never stores it and
// its config (golden test) carries no app server.
var table atomic.Pointer[appTable]

func newTable(routes []AppRoute) *appTable {
	t := make(appTable, len(routes))
	for _, r := range routes {
		if r.Site != nil {
			t[r.Port] = appEntry{site: r.Site, rules: newSiteRules(r.Rules), guardRef: newGuardRef(r.Guard, r.Closed)}
		} else if r.Static != nil {
			e := appEntry{status: r.Static.Status, body: []byte(r.Static.Body), rules: newSiteRules(r.Rules), guardRef: newGuardRef(r.Guard, r.Closed)}
			if r.Static.RetryAfter > 0 {
				e.retryAfter = strconv.Itoa(r.Static.RetryAfter)
			}
			t[r.Port] = e
		} else {
			t[r.Port] = appEntry{upstream: r.Upstream, pool: newPool(r.Pool), rules: newSiteRules(r.Rules), guardRef: newGuardRef(r.Guard, r.Closed)}
		}
	}
	return &t
}

var registerApp sync.Once

// registerAppHandler registers the module on first use, not at package load
// (the remote agent never needs it); the same path as the redact encoder.
func registerAppHandler() { registerApp.Do(func() { caddy.RegisterModule(Handler{}) }) }

// Handler is the http.handlers.serverdock_app module. Mode "" keys the answer by
// the local port (the public-port server); Mode "host" keys it by the request's
// Host (route B of the HTTPS server, plan 0006 D2).
type Handler struct {
	Mode string `json:"mode,omitempty"`
	// Tunnel marks the handler of the tunnel socket's server (plan 0041): it comes from the
	// configuration, never from a request.
	Tunnel bool `json:"tunnel,omitempty"`
}

// CaddyModule implements caddy.Module.
func (Handler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "http.handlers." + appHandlerName, New: func() caddy.Module { return new(Handler) }}
}

// ServeHTTP answers a static entry itself and never calls next for it. For an
// upstream entry it sets sd_upstream and calls next (the reverse_proxy). It
// never calls next without setting the variable: an unset one expands to ""
// and Caddy would fail the dial by accident, which this code does not rely on.
func (h Handler) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	// The panel proxy's own word about a connection never reaches an app (plan 0050 D5).
	r.Header.Del(connproof.HeaderAccepted)
	if h.Mode == modeHost {
		return serveHost(w, r, next, h.Tunnel)
	}
	e := lookup(table.Load(), localPort(r)) // the table is loaded once per request
	visit := Visitor(r, ClientEdge{})       // once per request; a public port is never marked
	noteCountry(e.seen, &visit)
	if e.app != nil {
		return serveGuardedPort(w, r, next, e, visit)
	}
	return answerPort(w, r, next, e, visit)
}

// serveGuardedPort is answerPort behind the app's protection (plan 0040), as serveGuardedHost.
func serveGuardedPort(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler, e appEntry, visit Visit) (err error) {
	w2, done := e.app.before(w, r, visit)
	if w2 == nil {
		if done {
			return nil
		}
		return answerPort(w, r, next, e, visit)
	}
	finished := false
	defer func() { w2.after(err, finished) }()
	if !done {
		err = answerPort(w2, r, next, e, visit)
	}
	finished = true
	return err
}

// answerPort is what the public port answers with: its site rules, its page or its app.
func answerPort(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler, e appEntry, visit Visit) error {
	if serveWait(w, r, waitText(e.rules, e.upstream, e.site != nil, e.body)) || e.rules.answer(w, r, visit) {
		return nil
	}
	if e.site != nil {
		return serveSite(w, r, *e.site, visit)
	}
	if e.upstream == "" {
		writeNoApp(w, r, e.status, e.body, e.retryAfter)
		return nil
	}
	caddyhttp.SetVar(r.Context(), upstreamVar, e.pool.next(e.upstream))
	StripForged(r, visit)
	return serveUpstream(w, r, next, e.guard)
}

// lookup returns the entry for port; an unknown port or no table is "not running".
func lookup(t *appTable, port int) appEntry {
	if t != nil {
		if e, ok := (*t)[port]; ok {
			return e
		}
	}
	s := NotRunning()
	return appEntry{status: s.Status, body: []byte(s.Body)} // the rare path (no entry): one small allocation
}

// localPort is the port the connection arrived on (http.LocalAddrContextKey is
// set by net/http for every connection). 0 when it cannot be read.
func localPort(r *http.Request) int {
	switch a := r.Context().Value(http.LocalAddrContextKey).(type) {
	case *net.TCPAddr:
		return a.Port
	case net.Addr:
		if _, p, err := net.SplitHostPort(a.String()); err == nil {
			n, _ := strconv.Atoi(p)
			return n
		}
	}
	return 0
}

var _ caddyhttp.MiddlewareHandler = Handler{}
