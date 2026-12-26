package proxy

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"hash"
	"hash/maphash"
	"html/template"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/cfranges"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
)

// The browser check and "Under attack" (plan 0040, track 40-D). The tokens are described in
// section D of the plan. Nothing is kept about a visitor; only the form without JavaScript
// counts what it gave out. No token or cookie value is ever logged or put in an error.

const (
	challengePath = probePrefix + "challenge"
	passCookie    = "__Host-sd_pass"

	powBits   = 16 // leading zero bits of the proof of work
	tokenLife = time.Hour
	tokenSkew = time.Minute
	formWait  = 8 * time.Second
	maxReturn = 1024
	maxForm   = 2 << 10

	tokenVersion = 1
	numberLen    = 16
	headLen      = 1 + 4 + numberLen // version, time, pass number
	passLen      = headLen + sha256.Size

	labelSeed = "sd seed v1"
	labelForm = "sd form v1"
	labelPass = "sd pass v1"

	classProven  = 1 // an address that proved itself
	classClaimed = 2 // Cloudflare or a tunnel says so
	classNone    = 3 // undeclared or unknown: no address
)

// passNumber is what a pass holder's limit is counted on.
type passNumber [numberLen]byte

var b64 = base64.RawURLEncoding

var challengeNow = time.Now // tests move it

// challengeKey is made at the first token and lives as long as the process.
var challengeKey = sync.OnceValue(func() []byte {
	k := make([]byte, 32)
	_, _ = rand.Read(k) // never fails (crypto/rand aborts the process instead)
	return k
})

// ---- what a request needs ----

// check asks for a pass where the whole app needs one and reports whether it wrote the
// response. It also answers the check's own path, and takes the pass cookie off the request.
// The guard calls it after Block, "Only these" and "Only through Cloudflare", and after the
// limits. For a visitor that is always allowed or a verified search engine it is called for
// challengePath only.
func (p *appPolicy) check(w http.ResponseWriter, r *http.Request, visit Visit) bool {
	if r.URL.Path == challengePath {
		p.serveChallenge(w, r, visit)
		return true
	}
	passed, again := p.takePass(r, visit)
	o := p.own
	if passed || o == nil || !o.BrowserCheck && p.attack() == 0 {
		return false
	}
	if !secure(r, visit) { // the public port: a pass needs HTTPS
		if !hasDomain(p.service) {
			return false // an app with only a port has the limits
		}
		refusePort(w)
		return true
	}
	if !pageView(r) || loosePrefix(r, o.Excluded) {
		return false
	}
	p.servePage(w, r, visit, http.StatusServiceUnavailable, returnTo(r), again)
	return true
}

// checkRule is check for a matched rule of the kind "browser check", and for the sign-in
// detection. every: the rule names a path, so no request passes without a pass; else only
// page views are asked.
func (p *appPolicy) checkRule(w http.ResponseWriter, r *http.Request, visit Visit, every bool) bool {
	if r.URL.Path == challengePath {
		p.serveChallenge(w, r, visit)
		return true
	}
	passed, again := p.takePass(r, visit)
	if passed {
		return false
	}
	view := pageView(r)
	if !every && (!view || p.own != nil && loosePrefix(r, p.own.Excluded)) {
		return false
	}
	switch {
	case !secure(r, visit):
		refusePort(w)
	case !every:
		p.servePage(w, r, visit, http.StatusServiceUnavailable, returnTo(r), again)
	case view:
		p.servePage(w, r, visit, http.StatusForbidden, returnTo(r), again)
	default:
		link := challengePath + "?to=" + url.QueryEscape(returnTo(r))
		if strings.Contains(r.Header.Get("Accept"), "text/html") {
			writeChallenge(w, r, http.StatusForbidden, challengePage{Link: link, Status: "This address needs the check."})
		} else {
			writePage(w, http.StatusForbidden, []byte("This address needs a browser check: "+link+"\n"), "")
		}
	}
	return true
}

// ownNavigation reports whether the browser says that this site, or the visitor, asked for
// the request. A browser that does not say so is treated as if another site had.
func ownNavigation(r *http.Request) bool {
	s := r.Header.Get("Sec-Fetch-Site")
	return s == "same-origin" || s == "none"
}

// asked reports whether a pass is asked for anywhere on this app.
func (p *appPolicy) asked() bool {
	if o := p.own; o != nil && (o.BrowserCheck || o.SigninDetect || p.attack() != 0) {
		return true
	}
	for _, o := range []*edgepolicy.Policy{p.own, p.all} {
		if o != nil && slices.ContainsFunc(o.Rules, func(r edgepolicy.Rule) bool { return r.Action == edgepolicy.ActionCheck }) {
			return true
		}
	}
	return false
}

// secure reports whether the request came over HTTPS or the tunnel, whose socket has no
// peer address.
func secure(r *http.Request, v Visit) bool { return r.TLS != nil || !v.Peer.IsValid() }

// pageView is a person opening a page. Everything else is left to the limits, since a
// visitor chooses these headers.
func pageView(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead ||
		r.Header.Get("Authorization") != "" || r.Header.Get("Upgrade") != "" {
		return false
	}
	return r.Header.Get("Sec-Fetch-Mode") == "navigate" || strings.Contains(r.Header.Get("Accept"), "text/html")
}

// loosePrefix reports whether the path is under one of the prefixes, for a use that lets
// something through: any form that an app could read differently matches nothing.
func loosePrefix(r *http.Request, prefixes []string) bool {
	if len(prefixes) == 0 {
		return false
	}
	p := r.URL.Path
	raw := strings.ToLower(r.URL.EscapedPath())
	for _, s := range []string{"%25", "%2f", "%5c", "%2e", ";", `\`, "//"} {
		if strings.Contains(raw, s) {
			return false
		}
	}
	trimmed := trimPath(p)
	if strings.ContainsAny(p, `;\`) || path.Clean(p) != trimmed {
		return false
	}
	for _, pre := range prefixes {
		pre = strings.TrimRight(pre, "/")
		if rest, ok := strings.CutPrefix(p, pre); ok && (rest == "" || rest[0] == '/') {
			return true
		}
	}
	return false
}

// domainSet are the services that have a name, of one host table.
type domainSet struct {
	of  *hostTable
	has map[int64]bool
}

var domainServices atomic.Pointer[domainSet]

// hasDomain is read once per host table, not once per request.
func hasDomain(service int64) bool {
	t := hosts.Load()
	if t == nil || service == 0 {
		return false
	}
	s := domainServices.Load()
	if s == nil || s.of != t {
		s = &domainSet{of: t, has: map[int64]bool{}}
		for _, m := range []map[string]hostEntry{t.apps, t.wild} {
			for _, e := range m {
				s.has[e.guard] = true
			}
		}
		domainServices.Store(s)
	}
	return s.has[service]
}

func refusePort(w http.ResponseWriter) {
	writePage(w, http.StatusForbidden, []byte("This app is checking visitors. Use its domain over HTTPS.\n"), "")
}

// ---- plain HTTP behind a hop ----

// httpsTried marks a visitor that was sent to HTTPS once.
const httpsTried = "sd_https"

// plainHTTP reports whether a hop that may say so (the tunnel, Cloudflare, the admin's own
// proxy) says the visitor came over plain HTTP, where a browser keeps no Secure cookie.
func plainHTTP(r *http.Request, v Visit) bool {
	if v.Peer.IsValid() && v.Via != ViaProxy && !cfranges.Contains(v.Peer) {
		return false
	}
	return r.Header.Get("X-Forwarded-Proto") == "http" || strings.Contains(r.Header.Get("Cf-Visitor"), `"scheme":"http"`)
}

// needHTTPS sends a visitor who opened a page to HTTPS, once. Where that does not help (the
// hop says "http" again, or it was not a page) it says so, so nothing loops. An app with no
// HTTPS at all gives the browser's own connection error after the redirect.
func needHTTPS(w http.ResponseWriter, r *http.Request, host string) {
	_, err := r.Cookie(httpsTried)
	if err != nil && (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.URL.Path != challengePath {
		http.SetCookie(w, &http.Cookie{Name: httpsTried, Value: "1", Path: "/", MaxAge: 20, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		h := w.Header()
		h.Set("Location", "https://"+host+returnTo(r))
		h.Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusTemporaryRedirect)
		return
	}
	writePage(w, http.StatusServiceUnavailable, []byte("This site checks its visitors, which needs HTTPS. Open it with https:// in the address.\n"), "")
}

// ---- tokens ----

// visitorID is a visitor's class and, where there is one, network: an IPv4 prefix of v4
// bits, an IPv6 /64. Tokens are bound to it with the /24, since mobile networks move people
// inside one; limits count the address. A claimed address has a class of its own, so it never
// yields a pass for the direct way.
func visitorID(buf []byte, v Visit, v4 int) []byte {
	buf = append(buf, visitorClass(v))
	if buf[len(buf)-1] == classNone || !v.Addr.IsValid() {
		return buf
	}
	if v.Addr.Is4() {
		b := v.Addr.As4()
		return append(buf, b[:v4/8]...)
	}
	b := v.Addr.As16()
	return append(buf, b[:8]...)
}

func visitorClass(v Visit) byte {
	switch v.Via {
	case ViaDirect, ViaProxy:
		return classProven
	case ViaCloudflare, ViaTunnel:
		return classClaimed
	}
	return classNone
}

// attack is the end of "Under attack", 0 while it is off. It is part of every MAC, so that
// switching it on ends every token made before.
func (p *appPolicy) attack() int64 {
	if o := p.own; o != nil && o.Attacked(challengeNow()) {
		return o.AttackUntil
	}
	return 0
}

type macState struct {
	h   hash.Hash
	buf []byte
	sum [sha256.Size]byte
}

var macPool = sync.Pool{New: func() any {
	return &macState{h: hmac.New(sha256.New, challengeKey()), buf: make([]byte, 0, 1536)}
}}

// tokenMAC signs the label and every field, each with its length in front: the app, the
// name, the end of "Under attack", the visitor and the body, which is all of the token.
func (p *appPolicy) tokenMAC(label, host string, v Visit, body []byte) [sha256.Size]byte {
	m := macPool.Get().(*macState)
	defer macPool.Put(m)
	var id [9]byte
	who := visitorID(id[:0], v, 24)
	b := m.buf[:0]
	b = append(binary.BigEndian.AppendUint16(b, uint16(len(label))), label...)
	b = binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint16(b, 8), uint64(p.service))
	b = append(binary.BigEndian.AppendUint16(b, uint16(len(host))), host...)
	b = binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint16(b, 8), uint64(p.attack()))
	b = append(binary.BigEndian.AppendUint16(b, uint16(len(who))), who...)
	b = append(binary.BigEndian.AppendUint16(b, uint16(len(body))), body...)
	m.buf = b
	m.h.Reset()
	m.h.Write(b)
	m.h.Sum(m.sum[:0])
	return m.sum
}

// The body of a seed and of a form token is version, issued, number, return path; the body
// of a pass is version, day, number. A token is its body and the MAC over it, and the body's
// parts have fixed lengths but the last.
func (p *appPolicy) sign(label, host string, v Visit, body []byte) string {
	mac := p.tokenMAC(label, host, v, body)
	return b64.EncodeToString(append(body, mac[:]...))
}

// open checks a token and returns its body and MAC.
func (p *appPolicy) open(label, host string, v Visit, token string) (body []byte, mac [sha256.Size]byte, ok bool) {
	if len(token) > maxForm {
		return nil, mac, false
	}
	b, err := b64.DecodeString(token)
	if err != nil || len(b) < passLen || b[0] != tokenVersion {
		return nil, mac, false
	}
	body = b[:len(b)-sha256.Size]
	mac = p.tokenMAC(label, host, v, body)
	return body, mac, hmac.Equal(mac[:], b[len(body):])
}

// puzzle is what the proof of work is done on: from the seed's MAC, so nobody has it before
// the page was made.
func puzzle(mac [sha256.Size]byte) string { return b64.EncodeToString(mac[:16]) }

// solved reports whether SHA-256 of puzzle ":" n starts with powBits zero bits.
func solved(c, n string) bool {
	if len(n) < 1 || len(n) > 16 || strings.Trim(n, "0123456789") != "" {
		return false
	}
	var buf [64]byte
	sum := sha256.Sum256(append(append(append(buf[:0], c...), ':'), n...))
	return binary.BigEndian.Uint32(sum[:4])>>(32-powBits) == 0
}

// ---- the pass cookie ----

// passHolder is what the limits are told about a request with a pass.
type passHolder struct {
	number passNumber
	class  byte // classProven, classClaimed or classNone
	// byNumber: count on the pass number, and in the domain's total for pass holders, which
	// is always on under "Under attack". Otherwise count on the address: a pass is cheap to
	// make and never opens a new limit.
	byNumber bool
}

// passHolder reports whether the request carries a pass of this app for this visitor. It
// changes nothing: the limits ask before check does.
func (p *appPolicy) passHolder(r *http.Request, v Visit) (h passHolder, ok bool) {
	value, n := passCookies(r)
	// Exactly one, of the one length, before anything is computed.
	if n != 1 || len(value) != b64.EncodedLen(passLen) {
		return h, false
	}
	var raw [passLen + 2]byte
	if got, err := b64.Decode(raw[:], []byte(value)); err != nil || got != passLen || raw[0] != tokenVersion {
		return h, false
	}
	today := uint32(challengeNow().Unix() / 86400)
	if day := binary.BigEndian.Uint32(raw[1:5]); day != today && day+1 != today {
		return h, false
	}
	host, ok := domains.NormaliseHost(r.Host)
	if !ok {
		return h, false
	}
	mac := p.tokenMAC(labelPass, host, v, raw[:headLen])
	if !hmac.Equal(mac[:], raw[headLen:passLen]) {
		return h, false
	}
	h = passHolder{number: passNumber(raw[5:headLen]), class: visitorClass(v)}
	h.byNumber = h.class != classProven || v.Local
	return h, true
}

// passCookies counts the pass cookies of the request and returns the last one's value.
func passCookies(r *http.Request) (value string, n int) {
	for _, line := range r.Header["Cookie"] {
		for more := true; more; {
			var part string
			part, line, more = strings.Cut(line, ";")
			name, v, _ := strings.Cut(part, "=")
			if strings.TrimSpace(name) == passCookie {
				value, n = strings.TrimSpace(v), n+1
			}
		}
	}
	return value, n
}

// takePass says whether the request passed, and takes the cookie off it: the app never sees
// it. refused: a pass cookie was sent and not accepted.
func (p *appPolicy) takePass(r *http.Request, v Visit) (passed, refused bool) {
	_, n := passCookies(r)
	if n == 0 {
		return false, false
	}
	_, passed = p.passHolder(r, v)
	stripPass(r)
	return passed, !passed
}

// stripPass removes the pass cookie and leaves the others as they were.
func stripPass(r *http.Request) {
	lines := r.Header["Cookie"]
	found := false
	for _, l := range lines {
		found = found || strings.Contains(l, passCookie)
	}
	if !found {
		return
	}
	var keep []string
	for _, l := range lines {
		var parts []string
		for _, part := range strings.Split(l, ";") {
			name, _, _ := strings.Cut(strings.TrimSpace(part), "=")
			if strings.TrimSpace(name) != passCookie && strings.TrimSpace(part) != "" {
				parts = append(parts, strings.TrimSpace(part))
			}
		}
		if len(parts) > 0 {
			keep = append(keep, strings.Join(parts, "; "))
		}
	}
	if len(keep) == 0 {
		delete(r.Header, "Cookie")
		return
	}
	r.Header["Cookie"] = keep
}

// ---- the return path ----

// safePath reports whether s is a path on this site and nothing else: one "/" at the start,
// not followed by "/" or "\", and no character a browser would drop or read as "/".
func safePath(s string) bool {
	if len(s) == 0 || len(s) > maxReturn || s[0] != '/' || len(s) > 1 && s[1] == '/' {
		return false
	}
	for i := range len(s) {
		if c := s[i]; c <= ' ' || c >= 0x7f || c == '\\' {
			return false
		}
	}
	return true
}

// returnTo is where the visitor goes after the check: the address asked for, else without
// its query, else "/".
func returnTo(r *http.Request) string {
	if s := r.URL.RequestURI(); safePath(s) {
		return s
	}
	if s := r.URL.EscapedPath(); safePath(s) {
		return s
	}
	return "/"
}

// ---- the page ----

//go:embed challenge.html
var challengeHTML string

type challengePage struct {
	Status, Action, Puzzle, Seed, Form, Link string
	Wait                                     int
	Again                                    bool // the last pass or answer did not match
}

type challengeTemplate struct {
	t   *template.Template
	csp string
}

// theChallenge is read at the first page: a server without the check never pays for it.
var theChallenge = sync.OnceValue(func() challengeTemplate {
	t := template.Must(template.New("check").Parse(challengeHTML))
	// The hashes are of what is served, not of the file: the template drops comments.
	var b bytes.Buffer
	if err := t.Execute(&b, challengePage{}); err != nil {
		panic("proxy: the check page: " + err.Error())
	}
	hashOf := func(tag string) string {
		_, rest, _ := strings.Cut(b.String(), "<"+tag+">")
		inner, _, _ := strings.Cut(rest, "</"+tag+">")
		sum := sha256.Sum256([]byte(inner))
		return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}
	return challengeTemplate{t, "default-src 'none'; script-src " + hashOf("script") + "; style-src " + hashOf("style") +
		"; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"}
})

// writeChallenge serves the page. When the browser does not say that this site or the
// visitor asked for it, the page is sandboxed: it then has an origin of its own, so what it
// leads to is another site's request too. The app's SameSite=Strict cookies stay away and
// Sec-Fetch-Site says "cross-site", as if the other site's link had gone to the app itself.
func writeChallenge(w http.ResponseWriter, r *http.Request, status int, data challengePage) {
	c := theChallenge()
	var b bytes.Buffer
	b.Grow(len(challengeHTML) + 3<<10)
	if err := c.t.Execute(&b, data); err != nil {
		writePage(w, http.StatusServiceUnavailable, []byte("The browser check is not available.\n"), "30")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	csp := c.csp
	if !ownNavigation(r) {
		csp += "; sandbox allow-scripts allow-forms"
	}
	h.Set("Content-Security-Policy", csp)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Robots-Tag", "noindex")
	h.Set("Referrer-Policy", "same-origin")
	if h.Get("Retry-After") == "" && status == http.StatusServiceUnavailable {
		h.Set("Retry-After", "30")
	}
	h.Set("Content-Length", strconv.Itoa(b.Len()))
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes())
}

// servePage makes a new seed and form token, with one pass number between them, and serves
// the page.
func (p *appPolicy) servePage(w http.ResponseWriter, r *http.Request, v Visit, status int, to string, again bool) {
	host, ok := domains.NormaliseHost(r.Host)
	if !ok {
		misdirected(w)
		return
	}
	if plainHTTP(r, v) {
		needHTTPS(w, r, host)
		return
	}
	body := make([]byte, headLen, headLen+len(to)+sha256.Size)
	body[0] = tokenVersion
	binary.BigEndian.PutUint32(body[1:], uint32(challengeNow().Unix()))
	_, _ = rand.Read(body[5:headLen])
	message := "Press Continue if this page does not go on by itself."
	if again {
		message = "The check has to run again: your network address changed, or the site tightened its check."
	}
	p.pageFor(w, r, v, host, append(body, to...), status,
		challengePage{Status: message, Wait: int(formWait / time.Second), Again: again})
}

// pageFor fills data with the tokens of this body and serves the page.
func (p *appPolicy) pageFor(w http.ResponseWriter, r *http.Request, v Visit, host string, body []byte, status int, data challengePage) {
	seed := p.tokenMAC(labelSeed, host, v, body)
	data.Action, data.Puzzle = challengePath, puzzle(seed)
	data.Seed = b64.EncodeToString(append(body[:len(body):len(body)], seed[:]...))
	data.Form = p.sign(labelForm, host, v, body[:len(body):len(body)])
	writeChallenge(w, r, status, data)
}

// serveChallenge is the check's own path: GET shows the page for "to", POST takes an answer.
func (p *appPolicy) serveChallenge(w http.ResponseWriter, r *http.Request, v Visit) {
	stripPass(r)
	if !secure(r, v) {
		refusePort(w)
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		// "to" counts only when this site or the visitor asked: otherwise another site's
		// link would make this one navigate where it says.
		to := r.URL.Query().Get("to")
		if !safePath(to) || !ownNavigation(r) {
			to = "/"
		}
		if !p.asked() {
			seeOther(w, to)
			return
		}
		p.servePage(w, r, v, http.StatusServiceUnavailable, to, false)
	case http.MethodPost:
		p.redeem(w, r, v)
	default:
		w.Header().Set("Allow", "GET, HEAD, POST")
		writePage(w, http.StatusMethodNotAllowed, []byte("method not allowed\n"), "")
	}
}

// redeem checks a posted answer and gives the pass: "t" is the seed with "n", the proof of
// work, or the form token without it.
func (p *appPolicy) redeem(w http.ResponseWriter, r *http.Request, v Visit) {
	host, ok := domains.NormaliseHost(r.Host)
	if !ok {
		misdirected(w)
		return
	}
	now := challengeNow()
	if wait := postLimit.take(p.service, host, v, now); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)+1))
		smallPage(w, r, http.StatusTooManyRequests, "Too many attempts", "Your connection tried too often. Wait a minute, then try again.",
			"Too many attempts. Try again in a minute.\n")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxForm)
	if err := r.ParseForm(); err != nil {
		writePage(w, http.StatusBadRequest, []byte("bad request\n"), "")
		return
	}
	if plainHTTP(r, v) { // the browser would drop the pass
		needHTTPS(w, r, host)
		return
	}
	n, label := r.PostForm.Get("n"), labelSeed
	if n == "" {
		label = labelForm
	}
	body, mac, ok := p.open(label, host, v, r.PostForm.Get("t"))
	if len(body) < headLen {
		p.servePage(w, r, v, http.StatusServiceUnavailable, "/", false)
		return
	}
	to := string(body[headLen:])
	if !safePath(to) {
		to = "/"
	}
	if !ok {
		// Another address, another end of "Under attack", or a restart. The path is not
		// signed here, but "?to=" offers any path of this site too.
		p.servePage(w, r, v, http.StatusServiceUnavailable, to, true)
		return
	}
	issued := int64(binary.BigEndian.Uint32(body[1:5]))
	age := now.Sub(time.Unix(issued, 0))
	switch {
	case age > tokenLife || age < -tokenSkew || n != "" && !solved(puzzle(mac), n):
		p.servePage(w, r, v, http.StatusServiceUnavailable, to, false)
		return
	case n == "" && age < formWait:
		wait := int((formWait - age + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", strconv.Itoa(wait))
		p.pageFor(w, r, v, host, body, http.StatusServiceUnavailable,
			challengePage{Status: "Too early. Please wait " + strconv.Itoa(wait) + " seconds, then press Continue again.", Wait: wait})
		return
	case n == "":
		if wait := formQuota.take(p.service, host, v, now); wait > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)+1))
			writeChallenge(w, r, http.StatusTooManyRequests, challengePage{Link: challengePath + "?to=" + url.QueryEscape(to),
				Status: "Too many visitors from your network passed this way in the last minutes. Try again in 10 minutes, or turn JavaScript on."})
			return
		}
	}
	pass := make([]byte, headLen, passLen)
	pass[0] = tokenVersion
	day := uint32(issued / 86400)
	binary.BigEndian.PutUint32(pass[1:], day)
	copy(pass[5:], body[5:headLen])
	http.SetCookie(w, &http.Cookie{
		Name: passCookie, Value: p.sign(labelPass, host, v, pass), Path: "/",
		MaxAge: int(max((int64(day)+2)*86400-now.Unix(), 1)), Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
	seeOther(w, to)
}

func seeOther(w http.ResponseWriter, to string) {
	h := w.Header()
	h.Set("Location", to)
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusSeeOther)
}

// ---- the counts of the check: the form's quota and the limit of the POST ----

const (
	quotaPlaces = 1024
	quotaWays   = 4
)

type quotaEntry struct {
	key, app     uint64
	start, count uint32 // count 0: free
	claimed      bool
}

// quota counts per network in a window, in a table of a fixed size.
type quota struct {
	window            time.Duration
	net, net48, noNet uint32 // one /32 or /64, one IPv6 /48, an app's visitors without an address
	// open: a full table lets through. The form's quota gives no pass then, so that a flood
	// cannot reset anybody's count.
	open bool

	mu    sync.Mutex
	table *[quotaPlaces]quotaEntry // made at the first count
	seed  maphash.Seed
}

var (
	formQuota = quota{window: 10 * time.Minute, net: 5, net48: 20, noNet: 60}
	postLimit = quota{window: time.Minute, net: 30, net48: 300, noNet: 600, open: true}
)

// take counts one, or returns how long to wait.
// inWindow reports whether now is in the window that began at start. A request that took its
// time just before the window's first one is in it too; 10 seconds or more back is a clock
// that was set back.
func inWindow(now, start, window uint32) bool {
	d := int32(now - start)
	return d < int32(window) && d > -10
}

func (q *quota) take(service int64, host string, v Visit, now time.Time) time.Duration {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.table == nil {
		q.table, q.seed = new([quotaPlaces]quotaEntry), maphash.MakeSeed()
	}
	// The app is the service; an app that only has the rules of all apps is its name.
	claimed := uint64(0)
	if visitorClass(v) == classClaimed {
		claimed = 1
	}
	name := strconv.FormatInt(service, 10)
	if service == 0 {
		name = host
	}
	app := maphash.String(q.seed, name)
	type want struct {
		key   uint64
		limit uint32
		e     *quotaEntry
	}
	key := func(kind byte, net []byte) uint64 {
		var h maphash.Hash
		h.SetSeed(q.seed)
		h.WriteString(name)
		h.WriteByte(0)
		h.WriteByte(kind)
		h.Write(net)
		return h.Sum64()
	}
	var id [9]byte
	who := visitorID(id[:0], v, 32)
	wants := []want{{key: key(1, who), limit: q.net}}
	switch len(who) {
	case 1:
		wants[0] = want{key: key(3, who), limit: q.noNet}
	case 9:
		wants = append(wants, want{key: key(2, who[:7]), limit: q.net48})
	}
	t, window := uint32(now.Unix()), uint32(q.window/time.Second)
	live := func(e *quotaEntry) bool { return e.count > 0 && inWindow(t, e.start, window) }
	for i := range wants {
		w := &wants[i]
		set := q.table[w.key%(quotaPlaces/quotaWays)*quotaWays:][:quotaWays]
		var free *quotaEntry
		for j := range set {
			switch e := &set[j]; {
			case live(e) && e.key == w.key:
				w.e = e
			case !live(e) && free == nil && (i == 0 || e != wants[0].e):
				free = e
			}
		}
		switch {
		case w.e != nil && w.e.count >= w.limit:
			return time.Duration(w.e.start+window-t) * time.Second
		case w.e != nil:
			continue
		case free == nil || q.held(app, live)+i >= quotaPlaces/2 || // one app, half of the places
			claimed == 1 && !q.open && q.claimedHeld(live)+i >= quotaPlaces/2: // claims, half of them
			if q.open {
				return 0
			}
			return q.window
		}
		w.e = free
	}
	for _, w := range wants {
		if !live(w.e) || w.e.key != w.key {
			*w.e = quotaEntry{key: w.key, app: app, start: t, claimed: claimed == 1}
		}
		w.e.count++
	}
	return 0
}

func (q *quota) held(app uint64, live func(*quotaEntry) bool) (n int) {
	for i := range q.table {
		if e := &q.table[i]; e.app == app && live(e) {
			n++
		}
	}
	return n
}

func (q *quota) claimedHeld(live func(*quotaEntry) bool) (n int) {
	for i := range q.table {
		if e := &q.table[i]; e.claimed && live(e) {
			n++
		}
	}
	return n
}

// release drops the table when every count in it has ended.
func (q *quota) release(now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.table == nil {
		return
	}
	for _, e := range q.table {
		if e.count > 0 && inWindow(uint32(now.Unix()), e.start, uint32(q.window/time.Second)) {
			return
		}
	}
	q.table = nil
}
