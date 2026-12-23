package proxy

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"html"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// The site rules (plan 0037), answered from the port and host tables before the upstream:
// maintenance page, then the login, then the path redirects. A nil *siteRules has no rule.

type siteRules struct {
	maintenance bool
	message     string
	logins      map[string]string // name -> password hash
	waiting     chan struct{}     // the sign-ins of this app that wait for a check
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
	}
	if len(e.Redirects) > 0 {
		r.redirects = make(map[string]proxyspec.Redirect, len(e.Redirects))
		for _, x := range e.Redirects {
			r.redirects[x.From] = x
		}
	}
	return r
}

// answer applies the rules and reports whether it wrote the response.
// The visitor is not used yet: plan 0041 step 41-D1 counts wrong passwords by it.
func (e *siteRules) answer(w http.ResponseWriter, r *http.Request, _ Visit) bool {
	if e == nil {
		return false
	}
	if e.maintenance {
		writeMaintenance(w, r, e.message)
		return true
	}
	if len(e.logins) > 0 {
		if !e.signIn(w, r) {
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
func (e *siteRules) signIn(w http.ResponseWriter, r *http.Request) bool {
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
	addr := clientNet(r)
	// The address is part of the key: a password that was right from one address must not be
	// a quick answer for a stranger who guesses from another.
	key := gate.key(addr, user, hash, pass)
	if known && !gate.shut(addr) && gate.seen(key) {
		return true
	}
	if wait := gate.blocked(addr); wait > 0 {
		gate.fail(addr)
		writePage(w, http.StatusTooManyRequests, []byte("Too many wrong passwords. Try again in a few minutes.\n"), strconv.Itoa(int(wait/time.Second)+1))
		return false
	}
	match, busy := gate.check(r, e.waiting, key, hash, pass)
	if busy {
		writePage(w, http.StatusServiceUnavailable, []byte("Too many sign-ins at once. Try again in a moment.\n"), "2")
		return false
	}
	if !known || !match {
		gate.fail(addr)
		askLogin(w)
		return false
	}
	gate.remember(key)
	return true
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
}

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
	wrongWindow   = 5 * time.Minute
)

func newLoginGate() *loginGate {
	return &loginGate{slot: make(chan struct{}, 1), queue: make(chan struct{}, loginQueue), now: time.Now,
		good: map[[32]byte]struct{}{}, wrong: map[netip.Prefix]wrongCount{}}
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

// key is a digest of the address, the name, the stored hash and the password under a random
// key of this process: a changed password or a removed login never matches an old entry.
func (g *loginGate) key(a netip.Prefix, user, hash, pass string) [32]byte {
	g.mu.Lock()
	if !g.ready {
		_, _ = rand.Read(g.secret[:]) // never fails (crypto/rand aborts the process instead)
		g.ready = true
	}
	secret := g.secret
	g.mu.Unlock()
	h := sha256.New()
	h.Write(secret[:])
	for _, s := range []string{a.String(), user, hash, pass} {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	var k [32]byte
	h.Sum(k[:0])
	return k
}

func (g *loginGate) seen(k [32]byte) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, ok := g.good[k]
	return ok
}

func (g *loginGate) remember(k [32]byte) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.good) >= maxGood {
		for old := range g.good { // any one: it only costs its owner one more check
			delete(g.good, old)
			break
		}
	}
	g.good[k] = struct{}{}
}

// check runs one password check, or reports busy when the queue is full or too slow.
func (g *loginGate) check(r *http.Request, app chan struct{}, key [32]byte, hash, pass string) (match, busy bool) {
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
	if g.seen(key) { // another request of the same page was checked meanwhile
		return true, false
	}
	return proxyspec.CheckPassword(hash, pass), false
}

// blocked is how long the address still waits, or 0.
func (g *loginGate) blocked(a netip.Prefix) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return max(g.waits(a, maxWrong), g.waits(wideNet(a), maxWrongNet))
}

// shut reports whether the address made so many wrong tries that a remembered password from
// it waits as well.
func (g *loginGate) shut(a netip.Prefix) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.waits(a, maxShut) > 0
}

// waits is called with mu held.
func (g *loginGate) waits(a netip.Prefix, limit int) time.Duration {
	c, ok := g.wrong[a]
	if !ok || c.n < limit {
		return 0
	}
	return max(wrongWindow-g.now().Sub(c.since), 0)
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
	c, ok := g.wrong[a]
	if !ok || now.Sub(c.since) >= wrongWindow {
		if !ok && len(g.wrong) >= maxWrongAddrs {
			g.makeRoom(now)
		}
		c = wrongCount{since: now}
	}
	c.n++
	g.wrong[a] = c
}

// makeRoom drops what is over, or else the oldest address: a stranger with many addresses
// must not lift the wait of all the others.
func (g *loginGate) makeRoom(now time.Time) {
	var oldest netip.Prefix
	var since time.Time
	for k, v := range g.wrong {
		if now.Sub(v.since) >= wrongWindow {
			delete(g.wrong, k)
		} else if since.IsZero() || v.since.Before(since) {
			oldest, since = k, v.since
		}
	}
	if len(g.wrong) >= maxWrongAddrs {
		delete(g.wrong, oldest)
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

// clientNet is the visitor's address, a whole /64 for IPv6. It is the connection's address:
// a header a visitor can write is never used. Behind another proxy its visitors share one
// count.
func clientNet(r *http.Request) netip.Prefix {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Prefix{}
	}
	a = a.Unmap().WithZone("")
	bits := 32
	if a.Is6() {
		bits = 64
	}
	p, _ := a.Prefix(bits)
	return p
}
