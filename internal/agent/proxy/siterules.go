package proxy

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"html"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// The site rules (plan 0037), answered from the port and host tables before the upstream:
// maintenance page, then the login, then the path redirects. A nil *siteRules has no rule.

type siteRules struct {
	maintenance bool
	message     string
	logins      map[string]string // name -> password hash
	waiting     chan struct{}     // the sign-ins of this app that wait for a check
	app         string            // what tells this app's logins apart from another's
	redirects   map[string]proxyspec.Redirect
}

func newSiteRules(e *proxyspec.SiteRules) *siteRules {
	if e == nil || e.Empty() {
		return nil
	}
	r := &siteRules{maintenance: e.Maintenance, message: e.Message}
	if len(e.Logins) > 0 {
		r.logins = make(map[string]string, len(e.Logins))
		r.waiting = make(chan struct{}, appQueue)
		for _, l := range e.Logins {
			r.logins[l.User] = l.Hash
		}
		r.app = appOf(r.logins)
	}
	if len(e.Redirects) > 0 {
		r.redirects = make(map[string]proxyspec.Redirect, len(e.Redirects))
		for _, x := range e.Redirects {
			r.redirects[x.From] = x
		}
	}
	return r
}

// appOf is a digest of the password hashes: each has its own salt, so the set belongs to one
// app, and it stays the same when the table is built again.
func appOf(logins map[string]string) string {
	h := sha256.New()
	for _, hash := range slices.Sorted(maps.Values(logins)) {
		h.Write([]byte(hash))
		h.Write([]byte{0})
	}
	return string(h.Sum(nil))
}

// answer applies the rules and reports whether it wrote the response.
func (e *siteRules) answer(w http.ResponseWriter, r *http.Request, visit Visit) bool {
	if e == nil {
		return false
	}
	if e.maintenance {
		writeMaintenance(w, r, e.message)
		return true
	}
	if len(e.logins) > 0 {
		if !e.signIn(w, r, visit) {
			return true
		}
		// The app never sees the visitor's site password.
		r.Header.Del("Authorization")
	}
	if x, ok := e.redirects[trimPath(r.URL.Path)]; ok {
		h := w.Header()
		h.Set("Location", x.Location(r.URL.RawQuery))
		h.Set("Cache-Control", "no-store")
		w.WriteHeader(redirectCode(x.Permanent))
		return true
	}
	return false
}

func trimPath(p string) string {
	if t := strings.TrimRight(p, "/"); t != "" {
		return t
	}
	return "/"
}

// redirectCode keeps the method and the body: 308, or 307 for a temporary one.
func redirectCode(permanent bool) int {
	if permanent {
		return http.StatusPermanentRedirect
	}
	return http.StatusTemporaryRedirect
}

const defaultMaintenance = "We're doing some maintenance and will be back soon."

func writeMaintenance(w http.ResponseWriter, r *http.Request, msg string) {
	if msg == "" {
		msg = defaultMaintenance
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Retry-After", "300")
	h.Set("X-Content-Type-Options", "nosniff")
	if !strings.Contains(r.Header.Get("Accept"), "text/html") {
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(msg + "\n"))
		return
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex"><title>Down for maintenance</title><style>:root{color-scheme:light dark}body{margin:0;min-height:100vh;display:grid;place-items:center;font:1.125rem/1.6 system-ui,sans-serif}main{max-width:34rem;padding:2rem}h1{font-size:1.5rem;margin:0 0 .5rem}p{margin:0;white-space:pre-line}</style></head><body><main><h1>Down for maintenance</h1><p dir="auto">` +
		html.EscapeString(msg) + `</p></main></body></html>`))
}

// ---- logins (HTTP Basic) ----

// signIn checks the request's name and password and writes the refusal when they fail.
func (e *siteRules) signIn(w http.ResponseWriter, r *http.Request, visit Visit) bool {
	user, pass, ok := r.BasicAuth()
	if !ok || len(user) > 4*proxyspec.MaxLoginUser || len(pass) > proxyspec.MaxPassword {
		askLogin(w)
		return false
	}
	hash, known := e.logins[user]
	if !known {
		hash = proxyspec.DummyHash
	}
	gate := loginGateNow()
	by := e.signer(r, visit)
	key := gate.key(by, user, hash, pass)
	if known && !gate.shutFor(by) && gate.seen(by, key) {
		return true
	}
	if wait := gate.waitFor(by); wait > 0 {
		gate.refused(by)
		writePage(w, http.StatusTooManyRequests, []byte("Too many wrong passwords. Try again in a few minutes.\n"), strconv.Itoa(int(wait/time.Second)+1))
		return false
	}
	match, busy := gate.check(r, e.waiting, by, key, hash, pass)
	if busy {
		writePage(w, http.StatusServiceUnavailable, []byte("Too many sign-ins at once. Try again in a moment.\n"), "2")
		return false
	}
	if !known || !match {
		gate.wrongTry(by)
		askLogin(w)
		return false
	}
	gate.remember(by, key)
	return true
}

// signer is whom a sign-in is counted on (plan 0041, section D, rule 4). One field group is
// set, by the way the visitor came in:
//
//   - Direct, Proxy and Undeclared: addr alone, as before;
//   - Cloudflare and Tunnel: name and addr, since the address is only a claim. It has maps of
//     its own, so it never touches what is known about a direct address;
//   - Unknown: app alone.
type signer struct {
	addr netip.Prefix
	name string // the domain
	app  string
}

func (e *siteRules) signer(r *http.Request, v Visit) signer {
	switch v.Via {
	case ViaDirect, ViaProxy, ViaUndeclared:
		return signer{addr: clientNet(v.Addr)}
	case ViaCloudflare, ViaTunnel:
		return signer{addr: clientNet(v.Addr), name: siteName(r.Host)}
	default:
		return signer{app: e.app}
	}
}

// siteName is the configured name that answers host. A name that is not in the table itself is
// served by a wildcard of one level, and all names of that wildcard share one count.
func siteName(host string) string {
	name, _ := domains.NormaliseHost(host)
	if t := hosts.Load(); t != nil {
		if _, ok := t.apps[name]; !ok {
			if i := strings.IndexByte(name, '.'); i > 0 {
				return "*" + name[i:]
			}
		}
	}
	return name
}

func askLogin(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="Protected site", charset="UTF-8"`)
	writePage(w, http.StatusUnauthorized, []byte("Sign in to see this site.\n"), "")
}

// loginGate bounds what a stranger can make the proxy spend on passwords: one check at a
// time with a short queue, and an address that got too many wrong waits. A right password is
// remembered for the address that gave it (as a keyed digest, in memory only), so a page's
// other requests cost nothing.
//
// A claimed address (through Cloudflare or a tunnel) can be changed on every request, so a
// domain also has one count for all of them. When it is full, new sign-ins wait and
// remembered passwords go on.
//
// Behind a CDN or a shared office line, visitors share an address and so an entry. Someone
// there who keeps guessing while the address waits closes it for the remembered ones too
// (maxShut), so quick guesses against an entry are few.
type loginGate struct {
	slot  chan struct{}
	queue chan struct{}
	now   func() time.Time

	mu     sync.Mutex
	secret [32]byte
	ready  bool
	good   map[[32]byte]struct{}
	wrong  map[netip.Prefix]wrongCount

	// Claimed addresses, kept apart: they never push a direct address out.
	claimGood  map[[32]byte]claim
	claimHeld  map[claim]int // how many remembered passwords each has
	claimWrong map[claim]wrongCount
	// One count for each domain (claimed addresses) and app (no address) of this server.
	// Addresses never push them out.
	sites map[siteKey]wrongCount
}

// claim is a claimed address on one domain.
type claim struct {
	name string
	addr netip.Prefix
}

type siteKey struct{ name, app string }

type wrongCount struct {
	n     int
	since time.Time
}

const (
	loginQueue    = 16
	appQueue      = 8 // of one app, so one app under attack leaves room for the others
	loginWait     = 5 * time.Second
	maxGood       = 2048
	maxWrongAddrs = 4096
	maxWrong      = 10  // of one address, then it waits
	maxWrongNet   = 50  // of one IPv6 /48, which one person can hold
	maxShut       = 200 // of one address, then remembered passwords wait too
	maxName       = 100 // of all claimed addresses on one domain
	maxNoAddr     = 50  // of all visitors of an app whose address is unknown
	wrongWindow   = 5 * time.Minute
)

func newLoginGate() *loginGate {
	return &loginGate{slot: make(chan struct{}, 1), queue: make(chan struct{}, loginQueue), now: time.Now,
		good: map[[32]byte]struct{}{}, wrong: map[netip.Prefix]wrongCount{},
		claimGood: map[[32]byte]claim{}, claimHeld: map[claim]int{}, claimWrong: map[claim]wrongCount{},
		sites: map[siteKey]wrongCount{}}
}

// theGate is made at the first sign-in: a server without a protected app has none.
var theGate atomic.Pointer[loginGate]

func loginGateNow() *loginGate {
	if g := theGate.Load(); g != nil {
		return g
	}
	theGate.CompareAndSwap(nil, newLoginGate())
	return theGate.Load()
}

// key is a digest of who signs in (the address, and the domain for a claimed one), the user
// name, the stored hash and the password under a random key of this process: a changed
// password or a removed login never matches an old entry.
func (g *loginGate) key(by signer, user, hash, pass string) [32]byte {
	g.mu.Lock()
	if !g.ready {
		_, _ = rand.Read(g.secret[:]) // never fails (crypto/rand aborts the process instead)
		g.ready = true
	}
	secret := g.secret
	g.mu.Unlock()
	h := sha256.New()
	h.Write(secret[:])
	for _, s := range []string{by.addr.String(), by.name, user, hash, pass} {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	var k [32]byte
	h.Sum(k[:0])
	return k
}

// seen reports whether this password was right for this signer. Without an address nothing is
// remembered.
func (g *loginGate) seen(by signer, k [32]byte) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	var ok bool
	switch {
	case by.name != "":
		_, ok = g.claimGood[k]
	case by.app == "":
		_, ok = g.good[k]
	}
	return ok
}

func (g *loginGate) remember(by signer, k [32]byte) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case by.name != "":
		if _, ok := g.claimGood[k]; ok {
			return
		}
		if len(g.claimGood) >= maxGood {
			for old, c := range g.claimGood { // any one, as below
				delete(g.claimGood, old)
				if g.claimHeld[c]--; g.claimHeld[c] <= 0 {
					delete(g.claimHeld, c)
				}
				break
			}
		}
		c := claim{by.name, by.addr}
		g.claimGood[k] = c
		g.claimHeld[c]++
	case by.app == "":
		if len(g.good) >= maxGood {
			for old := range g.good { // any one: it only costs its owner one more check
				delete(g.good, old)
				break
			}
		}
		g.good[k] = struct{}{}
	}
}

// check runs one password check, or reports busy when the queue is full or too slow.
func (g *loginGate) check(r *http.Request, app chan struct{}, by signer, key [32]byte, hash, pass string) (match, busy bool) {
	select {
	case app <- struct{}{}:
		defer func() { <-app }()
	default:
		return false, true
	}
	select {
	case g.queue <- struct{}{}:
		defer func() { <-g.queue }()
	default:
		return false, true
	}
	t := time.NewTimer(loginWait)
	defer t.Stop()
	select {
	case g.slot <- struct{}{}:
		defer func() { <-g.slot }()
	case <-t.C:
		return false, true
	case <-r.Context().Done():
		return false, true
	}
	if g.seen(by, key) { // another request of the same page was checked meanwhile
		return true, false
	}
	return proxyspec.CheckPassword(hash, pass), false
}

// waitFor is how long the signer still waits, or 0.
func (g *loginGate) waitFor(by signer) time.Duration {
	if by.name == "" && by.app == "" {
		return g.blocked(by.addr)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if by.app != "" {
		return waits(g.sites, siteKey{app: by.app}, maxNoAddr, now)
	}
	return max(waits(g.sites, siteKey{name: by.name}, maxName, now),
		waits(g.claimWrong, claim{by.name, by.addr}, maxWrong, now),
		waits(g.claimWrong, claim{by.name, wideNet(by.addr)}, maxWrongNet, now))
}

// shutFor reports whether a remembered password of this signer waits as well.
func (g *loginGate) shutFor(by signer) bool {
	switch {
	case by.app != "":
		return false // nothing is remembered
	case by.name == "":
		return g.shut(by.addr)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return waits(g.claimWrong, claim{by.name, by.addr}, maxShut, g.now()) > 0
}

// wrongTry counts a password that was checked and was wrong.
func (g *loginGate) wrongTry(by signer) { g.countTry(by, true) }

// refused counts a try that was turned away without a check, while the signer waits.
func (g *loginGate) refused(by signer) { g.countTry(by, false) }

func (g *loginGate) countTry(by signer, checked bool) {
	if by.name == "" && by.app == "" {
		g.fail(by.addr)
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	site := siteKey{name: by.name, app: by.app}
	full := by.name != "" && waits(g.sites, site, maxName, now) > 0
	if checked {
		if _, ok := g.sites[site]; !ok {
			for k, v := range g.sites { // a removed name or changed logins: at most one window long
				if now.Sub(v.since) >= wrongWindow {
					delete(g.sites, k)
				}
			}
		}
		bump(g.sites, site, now)
	}
	if by.name == "" {
		return
	}
	// While the domain is full, a try adds no address. The exception is an address with a
	// remembered password: its guesses must still end (maxShut).
	at := claim{by.name, by.addr}
	g.countClaim(at, now, !full || g.claimHeld[at] > 0)
	if w := wideNet(by.addr); w.IsValid() {
		g.countClaim(claim{by.name, w}, now, !full)
	}
}

// countClaim is called with mu held. add says whether a new entry may be made.
func (g *loginGate) countClaim(c claim, now time.Time, add bool) {
	if _, ok := g.claimWrong[c]; !ok {
		if !add {
			return
		}
		if len(g.claimWrong) >= maxWrongAddrs {
			// A count with a remembered password is never dropped to make room.
			makeRoom(g.claimWrong, now, func(k claim) bool { return g.claimHeld[k] > 0 })
		}
	}
	bump(g.claimWrong, c, now)
}

// blocked is how long the address still waits, or 0.
func (g *loginGate) blocked(a netip.Prefix) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	return max(waits(g.wrong, a, maxWrong, now), waits(g.wrong, wideNet(a), maxWrongNet, now))
}

// shut reports whether the address made so many wrong tries that a remembered password from
// it waits as well.
func (g *loginGate) shut(a netip.Prefix) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return waits(g.wrong, a, maxShut, g.now()) > 0
}

// waits is called with mu held.
func waits[K comparable](m map[K]wrongCount, k K, limit int, now time.Time) time.Duration {
	c, ok := m[k]
	if !ok || c.n < limit {
		return 0
	}
	return max(wrongWindow-now.Sub(c.since), 0)
}

// bump is called with mu held.
func bump[K comparable](m map[K]wrongCount, k K, now time.Time) {
	c, ok := m[k]
	if !ok || now.Sub(c.since) >= wrongWindow {
		c = wrongCount{since: now}
	}
	c.n++
	m[k] = c
}

// fail counts a wrong try, or a try while the address waits.
func (g *loginGate) fail(a netip.Prefix) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.count(a)
	if w := wideNet(a); w.IsValid() {
		g.count(w)
	}
}

// count is called with mu held.
func (g *loginGate) count(a netip.Prefix) {
	now := g.now()
	if _, ok := g.wrong[a]; !ok && len(g.wrong) >= maxWrongAddrs {
		makeRoom(g.wrong, now, nil)
	}
	bump(g.wrong, a, now)
}

// makeRoom drops what is over, or else the oldest entry that may go: a stranger with many
// addresses must not lift the wait of all the others.
func makeRoom[K comparable](m map[K]wrongCount, now time.Time, keep func(K) bool) {
	var oldest K
	var since time.Time
	for k, v := range m {
		switch {
		case now.Sub(v.since) >= wrongWindow:
			delete(m, k)
		case keep != nil && keep(k):
		case since.IsZero() || v.since.Before(since):
			oldest, since = k, v.since
		}
	}
	if len(m) >= maxWrongAddrs && !since.IsZero() {
		delete(m, oldest)
	}
}

// wideNet is the /48 of an IPv6 address, which one person can hold. IPv4 has none.
func wideNet(a netip.Prefix) netip.Prefix {
	if !a.IsValid() || !a.Addr().Is6() {
		return netip.Prefix{}
	}
	p, _ := a.Addr().Prefix(48)
	return p
}

// clientNet is the net a visitor's address is counted as: a whole /64 for IPv6. The address
// is Visitor's answer.
func clientNet(a netip.Addr) netip.Prefix {
	a = a.WithZone("")
	bits := 32
	if a.Is6() {
		bits = 64
	}
	p, _ := a.Prefix(bits)
	return p
}
