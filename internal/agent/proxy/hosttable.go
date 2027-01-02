package proxy

import (
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// The host table (plan 0006 D2): what each app domain answers on :443 and :80,
// swapped as one immutable value beside the port table (app.go), so a deploy
// switch, a move or the keep-IP toggle never loads a Caddy config. Server mode
// only; the remote agent never stores one.

// hostEntry is one domain's answer: a static page (upstream == "") or an upstream.
type hostEntry struct {
	status     int
	body       []byte
	retryAfter string
	upstream   string // "ip:port"
	test       bool   // the domain asks for test certificates
	rules      *siteRules
	redirect   *HostRedirect
	pool       *pool    // as in appEntry
	site       *SiteRef // a static site (plan 0043)
	proxied    bool     // the name is marked as behind Cloudflare
	via        string   // "" direct, "tunnel" or "moving" (plan 0041)
	block      bool     // only keeps a wildcard from answering for the name (plan 0041)
	guardRef            // plan 0040
}

// hostTable is never modified after it is stored.
type hostTable struct {
	apps map[string]hostEntry // key: the domain's ASCII name
	// wild holds the wildcards, keyed by the name under the star (nil: none).
	wild map[string]hostEntry
	// own are the --panel-host names, which no wildcard answers (set beside wild).
	own map[string]bool
	// panelDomain is the panel's own name ("" = none) and keepIP is the break-glass
	// switch (D14). Neither is a config input of its own: the panel domain also
	// sits in the TLS part (certificate, HSTS), keepIP is table-only.
	panelDomain string
	keepIP      bool
	// failedAt is the control plane's record of the newest cert_failed of kind
	// unauthorized, dns or connection for the panel domain (zero: none).
	failedAt time.Time
}

// hosts is the table the host handlers read. nil means "no domains".
var hosts atomic.Pointer[hostTable]

func newHostTable(ds []Domain, panelDomain string, keepIP bool) *hostTable {
	t := &hostTable{apps: make(map[string]hostEntry, len(ds)), panelDomain: panelDomain, keepIP: keepIP}
	for _, d := range ds {
		e := hostEntry{test: d.Test, rules: newSiteRules(d.Rules), redirect: d.Redirect, proxied: d.Proxied, via: d.Via,
			guardRef: newGuardRef(d.Guard, d.Closed)}
		switch {
		case d.Block: // no app, rules or redirect, whatever the row holds
			s := NotRunning()
			e = hostEntry{block: true, status: s.Status, body: []byte(s.Body)}
		case d.Site != nil:
			e.site = d.Site
		case d.Upstream != "":
			e.upstream, e.pool = d.Upstream, newPool(d.Pool)
		case d.Static != nil:
			e.status, e.body = d.Static.Status, []byte(d.Static.Body)
			if d.Static.RetryAfter > 0 {
				e.retryAfter = strconv.Itoa(d.Static.RetryAfter)
			}
		default:
			s := NotRunning()
			e.status, e.body = s.Status, []byte(s.Body)
		}
		t.put(d.Host, e)
	}
	return t
}

func (t *hostTable) put(name string, e hostEntry) {
	base, wildcard := strings.CutPrefix(name, "*.")
	if !wildcard {
		t.apps[name] = e
		return
	}
	if t.wild == nil {
		t.wild = map[string]hostEntry{}
	}
	t.wild[base] = e
}

// lookup is the one rule of which entry a normalised Host gets, on every listener (plan 0041):
// the exact name, else the wildcard one label up, else none. A wildcard covers one label, never
// the name under its star, and never the panel's domain or a --panel-host name. It allocates
// nothing.
func (t *hostTable) lookup(key string) (hostEntry, bool) {
	e, ok := t.apps[key]
	if ok || t.wild == nil || key == t.panelDomain || t.own[key] {
		return e, ok
	}
	if i := strings.IndexByte(key, '.'); i > 0 {
		e, ok = t.wild[key[i+1:]]
	}
	return e, ok
}

// named reports whether key has an entry of its own, not only a wildcard's.
func (t *hostTable) named(key string) bool { _, ok := t.apps[key]; return ok }

// on reports whether the entry is served on the direct listeners or (tunnel) on the tunnel
// socket. It is compared after the lookup, so a name asked for on the wrong one never falls
// through to a wildcard. A block row serves no app and answers on both.
func (e hostEntry) on(tunnel bool) bool {
	switch {
	case e.block || e.via == proxyspec.ViaMoving:
		return true
	case tunnel:
		return e.via == proxyspec.ViaTunnel
	}
	return e.via != proxyspec.ViaTunnel
}

// BlockWanted keeps the names of a request that was refused before it reached ApplyDesired from
// a wildcard's app (plan 0041): those the table has no row for are answered "not running".
func (a *Applier) BlockWanted(names []string) {
	var d Desired
	for _, name := range names {
		if n, err := domains.ParseDomainName(name); err == nil && n.ASCII == name {
			d.TLS.Domains = append(d.TLS.Domains, Domain{Host: name})
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	blockUnserved(d)
}

// serveHost is the serverdock_app handler in host mode (route B on :443): a
// known name gets its upstream or page, anything else gets 421 and never reaches
// the control plane.
func serveHost(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler, tunnel bool) error {
	key, ok := domains.NormaliseHost(r.Host)
	var e hostEntry
	found := false
	if t := hosts.Load(); ok && t != nil {
		e, found = t.lookup(key)
	}
	if !found || !e.on(tunnel) {
		misdirected(w)
		return nil
	}
	if tunnel && toHTTPS(w, r, key) {
		return nil
	}
	visit := Visitor(r, e.edge(tunnel)) // once per request
	noteCountry(e.seen, &visit)
	if e.app != nil {
		return serveGuardedHost(w, r, next, e, visit)
	}
	return answerHost(w, r, next, e, visit)
}

// serveGuardedHost is answerHost behind the app's protection (plan 0040): it comes before the
// redirects and the site rules.
func serveGuardedHost(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler, e hostEntry, visit Visit) (err error) {
	w2, done := e.app.before(w, r, visit)
	if w2 == nil {
		if done {
			return nil
		}
		return answerHost(w, r, next, e, visit)
	}
	finished := false
	defer func() { w2.after(err, finished) }()
	if !done {
		err = answerHost(w2, r, next, e, visit)
	}
	finished = true
	return err
}

// answerHost is what the name answers with: its redirect, its site rules, its page or its app.
func answerHost(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler, e hostEntry, visit Visit) error {
	if e.redirect != nil {
		redirectTo(w, r, e.redirect.Host, askedPort(r.Host), redirectCode(e.redirect.Permanent))
		return nil
	}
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

// askedPort is ":<port>" when the visitor's address names a port (HTTPS is not on 443), so a
// redirect to another name stays on it; "" otherwise.
func askedPort(host string) string {
	_, p, err := net.SplitHostPort(host)
	if n, aerr := strconv.Atoi(p); err != nil || aerr != nil || n < 1 || n > 65535 || n == 443 {
		return ""
	} else {
		return ":" + strconv.Itoa(n)
	}
}

func writePage(w http.ResponseWriter, status int, body []byte, retryAfter string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	if retryAfter != "" {
		h.Set("Retry-After", retryAfter)
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func misdirected(w http.ResponseWriter) {
	writePage(w, http.StatusMisdirectedRequest, []byte("misdirected request\n"), "")
}
