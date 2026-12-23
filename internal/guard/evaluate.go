package guard

import (
	"iter"
	"math/bits"
	"net/netip"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/netdata"
)

// Class is how far the visitor's address can be believed.
type Class uint8

// The classes.
const (
	Proven  Class = iota + 1 // direct, or through the admin's own proxy
	Claimed                  // Cloudflare or a tunnel says so
	NoAddr                   // undeclared or unknown
)

// Request is what the guard is told of one request. The proxy fills it.
type Request struct {
	Service int64
	Domain  string // the configured name; "" on a public port
	Port    bool   // on a public port
	// Name is the configured host or ":port", for service 0 only.
	Name    string
	Method  string
	Path    string // URL.Path
	RawPath string // URL.EscapedPath()
	Agent   string // User-Agent
	// Sec-Fetch-Site and Sec-Fetch-Dest.
	FetchSite, FetchDest string

	Addr   netip.Addr
	Class  Class
	Local  bool // the peer is this machine or a private network
	FromCF bool // the connection is Cloudflare's or the tunnel's
	Tunnel bool // the address is claimed through this server's own tunnel
	Passed bool // a pass of this app for this visitor
	Pass   [16]byte
	ByPass bool // counted on the pass number, and in the domain's total for pass holders
	Now    time.Time

	cleaned, lowered string
	engine           int8 // 0 not asked, 1 yes, -1 no
	country          string
	asked, failed    bool // the country was looked for, and could not be
}

func (r *Request) forms() (raw, clean string) {
	if r.cleaned == "" {
		r.cleaned, r.lowered = cleanPath(r.Path), strings.ToLower(r.RawPath)
	}
	return r.lowered, r.cleaned
}

// under is restricting matching: the raw form or the cleaned form is under one of the
// prefixes.
func (r *Request) under(prefixes []string) bool {
	raw, clean := r.forms()
	past := afterScript(clean)
	for _, p := range prefixes {
		if under(clean, p) || under(raw, p) || past != "" && under(past, p) {
			return true
		}
	}
	return false
}

// afterScript is the path without its script, "" when it has none: PHP apps answer
// /sub/index.php/admin as /sub/admin.
func afterScript(clean string) string {
	i := strings.Index(clean, ".php/")
	if i < 0 {
		return ""
	}
	return clean[:strings.LastIndexByte(clean[:i], '/')] + clean[i+4:]
}

// name keeps apart the apps that have no policy of their own, which all are service 0.
func (r *Request) name(domain string) string {
	if r.Service == 0 {
		return r.Name
	}
	return domain
}

// Verdict is what the guard says. Status 0: the request goes on.
type Verdict struct {
	Status int
	Retry  time.Duration
	Reason string
	Rule   int64
	// Allowed: always allowed or a verified search engine, so no browser check and not the
	// app's limit.
	Allowed bool
	// Check: a rule or the sign-in detection asks for a pass; Every: of every request.
	Check, Every bool
}

func (s *State) refuse(r *Request, status int, reason string, rule int64, retry time.Duration) Verdict {
	s.Refused(r.Service, reason)
	return Verdict{Status: status, Reason: reason, Rule: rule, Retry: retry}
}

// enforcing: on, and past its hours of watch.
func enforcing(p *edgepolicy.Phase, now time.Time) bool {
	return p != nil && p.Mode == edgepolicy.ModeOn && now.Unix() >= p.WatchUntil
}

var noPolicy edgepolicy.Policy

func (s *Set) policy() *edgepolicy.Policy {
	if s == nil {
		return &noPolicy
	}
	return s.p
}

// each goes over the rules for all apps and then the app's own.
func each(all, own *Set) iter.Seq[*rule] {
	return func(yield func(*rule) bool) {
		for _, set := range [2]*Set{all, own} {
			if set == nil {
				continue
			}
			for i := range set.rules {
				if !yield(&set.rules[i]) {
					return
				}
			}
		}
	}
}

// Before applies everything up to the browser check, in the plan's order. all is the rules
// for all apps and own the app's; either may be nil.
func (s *State) Before(all, own *Set, r *Request) Verdict {
	o := own.policy()
	if r.Class == NoAddr || r.Local {
		s.app(r.Service).partly.Store(r.Now.Unix())
	}
	sets := [2]*Set{all, own}
	// 2. The way in.
	if o.CloudflareOnly && (r.Port || !r.FromCF) {
		return s.refuse(r, 403, edgepolicy.ReasonCloudflareOnly, 0, 0)
	}
	// 3. Always allow by address: only an address that proves itself.
	for c := range each(sets[0], sets[1]) {
		if c.action == edgepolicy.ActionAllow && c.hasCIDRs && r.Class == Proven && s.matches(c, r, true) {
			if !c.watch {
				return Verdict{Allowed: true}
			}
			s.watched(r.Service, edgepolicy.ActionAllow)
		}
	}
	// 4. Block.
	for c := range each(sets[0], sets[1]) {
		if c.action != edgepolicy.ActionBlock || !s.matches(c, r, false) {
			continue
		}
		switch {
		case c.watch:
			s.watched(r.Service, edgepolicy.ReasonBlock)
		case c.not && r.failed:
			return s.refuse(r, 503, edgepolicy.ReasonCountry, c.id, 30*time.Second)
		default:
			return s.refuse(r, 403, edgepolicy.ReasonBlock, c.id, 0)
		}
	}
	// 5. Only these; and Always allow by path, which skips what comes after.
	restricted, listed, watching, watchListed, allowPath := false, false, false, false, false
	for c := range each(sets[0], sets[1]) {
		switch {
		case c.action == edgepolicy.ActionOnly:
			// An ended rule still restricts: its end must not open the app.
			in := r.Class == Proven && s.matches(c, r, true)
			if c.watch {
				watching, watchListed = true, watchListed || in
			} else {
				restricted, listed = true, listed || in
			}
		case c.action == edgepolicy.ActionAllow && !c.hasCIDRs && s.matches(c, r, true):
			if c.watch {
				s.watched(r.Service, edgepolicy.ActionAllow)
			} else {
				allowPath = true
			}
		}
	}
	if restricted && !listed {
		return s.refuse(r, 403, edgepolicy.ReasonOnly, 0, 0)
	}
	if watching && !watchListed {
		s.watched(r.Service, edgepolicy.ReasonOnly)
	}

	// 6. An active ban. Excluded prefixes are not covered; limits still count there.
	if !allowPath && s.bans.n.Load() != 0 && !Loose(o.Excluded, r.Path, r.RawPath) {
		if refused, ok := s.banned(o, r); ok {
			return refused
		}
	}
	// 7. Sensitive paths and the probe pack.
	if own != nil {
		if x := o.Sensitive; x != nil && len(own.sensitive) > 0 && r.under(own.sensitive) {
			tool := false
			if x.Tools {
				for _, t := range toolAgents {
					tool = tool || containsFold(r.Agent, t)
				}
			}
			if x.Tor && s.listed(netdata.Tor, r) || (x.Hosting && s.listed(netdata.Hosting, r) || tool) && !s.engine(r) {
				return s.refuse(r, 403, edgepolicy.ReasonSensitive, 0, 0)
			}
		}
		if o.Probes != nil {
			if i := own.probe(r); i >= 0 {
				if enforcing(o.Probes, r.Now) {
					s.strikeProbe(all, own, r, i)
					return s.refuse(r, 404, edgepolicy.ReasonProbe, 0, 0)
				}
				s.watched(r.Service, edgepolicy.ReasonProbe)
			}
		}
	}
	// 8. Limits.
	v := Verdict{Allowed: allowPath}
	if !allowPath {
		// Claimed search engines are only claimed: they share one bucket of the domain.
		engine := r.Class == Claimed && !r.Tunnel && s.engine(r)
		if d, id := s.limits(sets, o, r, engine); d > 0 {
			return s.refuse(r, 429, edgepolicy.ReasonLimit, id, d)
		}
		v.Allowed = engine || (r.Class == Proven || r.Tunnel) && asksForPasses(all, own, r) && s.engine(r)
	}
	// 9. The rules that ask for the check.
	if !v.Allowed {
		for c := range each(sets[0], sets[1]) {
			if c.action != edgepolicy.ActionCheck || !s.matches(c, r, false) {
				continue
			}
			if c.watch {
				s.watched(r.Service, edgepolicy.ReasonCheck)
				continue
			}
			v.Check, v.Rule, v.Every = true, c.id, v.Every || len(c.paths) > 0
		}
		if o.SigninDetect && enforcing(o.Bans, r.Now) && s.signinActive(own, r) {
			v.Check, v.Every = true, true
		}
	}
	return v
}

// asksForPasses says whether this app may ask a visitor for a pass at all, so that the
// lookup for a search engine is only made then.
func asksForPasses(all, own *Set, r *Request) bool {
	if o := own.policy(); o.BrowserCheck || o.Attacked(r.Now) || o.SigninDetect {
		return true
	}
	for c := range each(all, own) {
		if c.action == edgepolicy.ActionCheck {
			return true
		}
	}
	return false
}

// banned is the answer of a ban that is in force for this request.
func (s *State) banned(o *edgepolicy.Policy, r *Request) (Verdict, bool) {
	if !enforcing(o.Bans, r.Now) || r.Class == NoAddr || r.Local || !r.Addr.IsValid() {
		return Verdict{}, false
	}
	net := banNet(r.Addr)
	domains := []string{"", r.Domain}
	switch {
	case r.Port:
		domains = []string{"", portDomain}
	// What was learned from a claim never touches direct traffic.
	case r.Domain == "" || r.Class != Claimed:
		domains = domains[:1]
	}
	for _, d := range domains {
		perMin, left, ok := s.bans.hit(banKey{r.Service, d, net}, r.Now.Unix())
		if !ok {
			continue
		}
		if perMin == 0 {
			return s.refuse(r, 403, edgepolicy.ReasonBanned, 0, left), true
		}
		// A slowing came from claims or a port: somebody who passed the check is left alone.
		if r.Class == Claimed && r.Passed || s.engine(r) {
			continue
		}
		var wait time.Duration
		ms := r.Now.UnixMilli()
		s.visitorTable().at(s.key(keySlowed, r.Service, d, 0, net.Addr(), [16]byte{}), ms, func(b *bucket) { wait = b.take(perMin, perMin, 0, ms) })
		if wait > 0 {
			return s.refuse(r, 429, edgepolicy.ReasonSlowed, 0, wait), true
		}
	}
	return Verdict{}, false
}

// The kinds of a key.
const (
	keyAddr uint8 = iota + 1
	keyNet
	keyPass
	keySlowed
	keyCountry
	keyPath
)

// The limit ids that are not rules.
const (
	limitVisitor int64 = 0
	limitAttack  int64 = -1
)

const (
	defaultPerMin, defaultBurst = 600, 100
	attackPerMin, attackBurst   = 60, 30
	localTimes                  = 10
	netTimes                    = 10
	sharedTimes                 = 10
	totalTimes                  = 100
)

// limits takes the request from every limit that counts it; 0: none is reached.
func (s *State) limits(sets [2]*Set, o *edgepolicy.Policy, r *Request, engine bool) (time.Duration, int64) {
	attack := o.Attacked(r.Now)
	rate, burst := o.VisitorPerMin, o.VisitorBurst
	if attack && rate == 0 {
		rate, burst = defaultPerMin, defaultBurst
	}
	if engine {
		if rate == 0 {
			return 0, 0
		}
		return s.app(r.Service).total(totalKey{r.name(r.Domain), limitVisitor, totalEngines}, rate, burst, 0, r.Now.UnixMilli()), 0
	}
	if rate > 0 {
		if d := s.limit(r, limitVisitor, rate, burst); d > 0 {
			return d, 0
		}
	} else if o.BrowserCheck && r.Class == NoAddr && !r.Passed {
		// Without an address the check alone already shares one bucket.
		if d := s.limit(r, limitVisitor, defaultPerMin, defaultBurst); d > 0 {
			return d, 0
		}
	}
	for c := range each(sets[0], sets[1]) {
		if c.action != edgepolicy.ActionLimit || !s.matches(c, r, false) {
			continue
		}
		if d := s.limit(r, c.id, c.perMin, min(c.perMin, defaultBurst)); d > 0 {
			if !c.watch {
				return d, c.id
			}
			s.watched(r.Service, edgepolicy.ReasonLimit)
		}
	}
	if attack && !r.Passed {
		if d := s.limit(r, limitAttack, attackPerMin, attackBurst); d > 0 {
			return d, 0
		}
	}
	return 0, 0
}

// limit counts one request on one limit, on what stands for this visitor.
func (s *State) limit(r *Request, id int64, rate, burst int) time.Duration {
	ms := r.Now.UnixMilli()
	visitor := func(key uint64, rate, burst int) (wait time.Duration) {
		s.visitorTable().at(key, ms, func(b *bucket) { wait = b.take(rate, burst, 0, ms) })
		return wait
	}
	network := func(domain string) (wait time.Duration) {
		if !r.Addr.Is6() || r.Addr.Is4In6() {
			return 0
		}
		p, _ := r.Addr.WithZone("").Prefix(48)
		s.netTable().at(s.key(keyNet, r.Service, r.name(domain), id, p.Addr(), [16]byte{}), ms, func(b *bucket) {
			wait = b.take(netTimes*rate, netTimes*burst, 0, ms)
		})
		return wait
	}
	total := func(domain string, kind uint8, times int) time.Duration {
		return s.app(r.Service).total(totalKey{r.name(domain), id, kind}, times*rate, times*burst, 0, ms)
	}
	address := func(domain string) uint64 {
		return s.key(keyAddr, r.Service, r.name(domain), id, banNet(r.Addr).Addr(), [16]byte{})
	}
	// A pass never opens a new limit for a proven address: it is counted as without one.
	if r.Class == Proven && !r.Local {
		if d := visitor(address(""), rate, burst); d > 0 {
			return d
		}
		return network("")
	}
	if r.Passed && r.ByPass {
		if d := visitor(s.key(keyPass, r.Service, r.name(r.Domain), id, netip.Addr{}, r.Pass), rate, burst); d > 0 {
			return d
		}
		return total(r.Domain, totalHolders, totalTimes)
	}
	switch r.Class {
	case Proven: // local: one person at home, or a whole site behind a proxy
		return visitor(address(""), localTimes*rate, localTimes*burst)
	case Claimed:
		if d := visitor(address(r.Domain), rate, burst); d > 0 {
			return d
		}
		if d := network(r.Domain); d > 0 {
			return d
		}
		return total(r.Domain, totalClaimed, totalTimes)
	}
	return total("", totalShared, sharedTimes)
}

// AppLimit is the limit of the whole app, which comes last and counts only what passed
// everything before. While the check is on, a quarter is kept for visitors with a pass.
func (s *State) AppLimit(own *Set, r *Request, v Verdict) Verdict {
	o := own.policy()
	// What is always allowed is not counted; a verified search engine is.
	if o.AppPerMin == 0 || v.Allowed && r.engine <= 0 {
		return Verdict{}
	}
	burst := min(max(o.AppPerMin/10, 20), maxBurst) // the reserve must fit in the bucket
	var keep float32
	if (o.BrowserCheck || o.Attacked(r.Now)) && !r.Passed {
		keep = float32(burst / 4)
	}
	if d := s.app(r.Service).total(totalKey{kind: totalApp}, o.AppPerMin, burst, keep, r.Now.UnixMilli()); d > 0 {
		return s.refuse(r, 429, edgepolicy.ReasonAppLimit, 0, d)
	}
	return Verdict{}
}

// ---- conditions ----

// matches reports whether every condition of the rule holds. loose: the rule lets somebody
// through, so anything that cannot be told does not match.
func (s *State) matches(c *rule, r *Request, loose bool) bool {
	if c.until != 0 && over(c.until, r.Now, c.born, r.Now.Sub(c.born)) {
		return false
	}
	if len(c.methods) > 0 {
		found := false
		// A rule that restricts takes "post" for POST, as some apps do; one that lets
		// through does not.
		for _, m := range c.methods {
			found = found || m == r.Method || !loose && strings.EqualFold(m, r.Method)
		}
		if !found {
			return false
		}
	}
	if len(c.agents) > 0 {
		found := false
		for _, a := range c.agents {
			found = found || containsFold(r.Agent, a)
		}
		if !found {
			return false
		}
	}
	if len(c.paths) > 0 {
		if loose && !Loose(c.written, r.Path, r.RawPath) || !loose && !r.under(c.paths) {
			return false
		}
	}
	if c.hasCIDRs && (r.Class == NoAddr || !r.Addr.IsValid() || !c.cidrs.has(r.Addr.Unmap())) {
		return false
	}
	if c.countries != nil {
		switch cc := s.Country(r); {
		case cc == "":
			// An unknown country is never one of the named ones. "Every country but these"
			// refuses it; for a limit or a check a lookup that failed does not count.
			if loose || !c.not || r.failed && c.action != edgepolicy.ActionBlock {
				return false
			}
		case c.countries[cc] == c.not:
			return false
		}
	}
	if c.tor || c.hosting {
		return c.tor && s.listed(netdata.Tor, r) || c.hosting && s.listed(netdata.Hosting, r) && !s.engine(r)
	}
	return true
}

// over reports whether a rule with an end is past it. The second test counts the time since
// the rule was read, on the monotonic clock, so that a clock set back keeps no rule.
func over(until int64, now, born time.Time, elapsed time.Duration) bool {
	return now.Unix() >= until || elapsed >= time.Unix(until, 0).Sub(born)
}

// ---- lookups ----

func (s *State) source() netdata.Source {
	if d := s.data.Load(); d != nil {
		return *d
	}
	return nil
}

func (s *State) lookup(kind netdata.Kind, r *Request) (netdata.Answer, bool) {
	var a netdata.Answer
	err := netdata.ErrUnavailable
	if d := s.source(); d != nil {
		a, err = d.Lookup(kind, r.Addr)
	}
	if err != nil {
		s.app(r.Service).missing[kind].Store(r.Now.Unix())
		return netdata.Answer{}, false
	}
	return a, true
}

// listed reports whether the address is a Tor exit or in a hosting network. Missing data
// lists nobody.
func (s *State) listed(kind netdata.Kind, r *Request) bool {
	if r.Class == NoAddr || !r.Addr.IsValid() {
		return false
	}
	a, _ := s.lookup(kind, r)
	return a.Listed
}

// engine reports whether the address is a verified search engine's.
func (s *State) engine(r *Request) bool {
	if r.engine == 0 {
		r.engine = -1
		if d := s.source(); d != nil && r.Class != NoAddr && r.Addr.IsValid() {
			if a, err := d.Lookup(netdata.Search, r.Addr); err == nil && a.Listed {
				r.engine = 1
			}
		}
	}
	return r.engine > 0
}

// Country is the visitor's country, "" when unknown; an unproven or unknown address has
// none. It is asked once per visitor: the answer is kept with their buckets.
func (s *State) Country(r *Request) string {
	if r.asked {
		return r.country
	}
	r.asked = true
	if r.Class == NoAddr || !r.Addr.IsValid() {
		return ""
	}
	key := s.key(keyCountry, 0, "", 0, r.Addr, [16]byte{})
	ms := r.Now.UnixMilli()
	var cached [2]byte
	s.visitorTable().at(key, ms, func(b *bucket) { cached = b.cc })
	switch {
	case cached == [2]byte{'-', '-'}:
		return ""
	case cached != [2]byte{}:
		r.country = countryName(cached)
		return r.country
	}
	a, ok := s.lookup(netdata.Country, r)
	if !ok {
		r.failed = true
		return ""
	}
	cc := [2]byte{'-', '-'}
	if len(a.Country) == 2 {
		cc, r.country = [2]byte{a.Country[0], a.Country[1]}, a.Country
	}
	s.visitorTable().at(key, ms, func(b *bucket) { b.cc = cc })
	return r.country
}

// countryName is the two letters as a text, without an allocation.
func countryName(cc [2]byte) string {
	i := int(cc[0]-'A')*26 + int(cc[1]-'A')
	if i < 0 || i >= 26*26 {
		return ""
	}
	return countryPairs()[2*i : 2*i+2]
}

// ---- probes and strikes ----

// probe is the index of the pack's path that is asked for, -1 for none.
func (s *Set) probe(r *Request) int {
	raw, clean := r.forms()
	for i, p := range probePack {
		if !s.probeOff[i] && (under(clean, p) || under(raw, p)) {
			return i
		}
	}
	return -1
}

// The numbers of strikes. Different missing pages are counted in 128 bits, where some fall
// on the same bit: 27 bits are about 30 pages, 48 about 60.
const (
	probeStrikes  = 10
	missStrikes   = 27
	slowStrikes   = 48
	probeWindow   = 10 * 60
	missWindow    = 60 * 60
	slowWindow    = 24 * 60 * 60
	signinAnswers = 100
	signinNets    = 20
	signinProven  = 5
	signinWindow  = 10 * 60
	signinCheck   = 30 * 60
)

// counts reports whether this request can give a strike at all: a page the visitor asked
// for, not something a hostile page (a sibling subdomain included) loads for them, and not on an excluded prefix.
func counts(o *edgepolicy.Policy, r *Request) bool {
	return o.Bans != nil && r.Class != NoAddr && !r.Local && r.Addr.IsValid() && r.FetchSite != "cross-site" && r.FetchSite != "same-site" &&
		(r.FetchDest == "" || r.FetchDest == "document" || r.FetchDest == "empty") && !Loose(o.Excluded, r.Path, r.RawPath)
}

// Observe is told the status the app answered to a request that passed Before.
func (s *State) Observe(all, own *Set, r *Request, status int) {
	o := own.policy()
	if o.SigninDetect && (status == 401 || status == 403) {
		s.signinSeen(own, r)
	}
	if status != 404 && status != 405 && status != 410 || !counts(o, r) || s.neverBanned(all, own, r) {
		return
	}
	bit := s.pathBit(r)
	now := uint32(r.Now.Unix())
	reason, n := "", 0
	s.strikeTable().at(s.strikeKey(r), func(x *strike) {
		if !within(now, x.hourT, missWindow) {
			x.hourT, x.hour = now, [2]uint64{}
		}
		if !within(now, x.dayT, slowWindow) {
			x.dayT, x.day = now, [2]uint64{}
		}
		x.hour[bit/64] |= 1 << (bit % 64)
		x.day[bit/64] |= 1 << (bit % 64)
		if h := bits.OnesCount64(x.hour[0]) + bits.OnesCount64(x.hour[1]); h >= missStrikes {
			reason, n = edgepolicy.BanMissing, h
		} else if d := bits.OnesCount64(x.day[0]) + bits.OnesCount64(x.day[1]); d >= slowStrikes {
			reason, n = edgepolicy.BanSlowScan, d
		}
		if reason != "" {
			*x = strike{key: x.key}
		}
	})
	if reason != "" {
		s.ban(o, r, reason, n)
	}
}

func (s *State) strikeProbe(all, own *Set, r *Request, index int) {
	o := own.p
	if !counts(o, r) || s.neverBanned(all, own, r) {
		return
	}
	now := uint32(r.Now.Unix())
	n := 0
	s.strikeTable().at(s.strikeKey(r), func(x *strike) {
		if !within(now, x.probeT, probeWindow) {
			x.probeT, x.probes = now, 0
		}
		x.probes |= 1 << (index % 64)
		if c := bits.OnesCount64(x.probes); c >= probeStrikes {
			n = c
			*x = strike{key: x.key}
		}
	})
	if n > 0 {
		s.ban(o, r, edgepolicy.BanProbes, n)
	}
}

// neverBanned: always allowed, this machine or network, a verified search engine.
func (s *State) neverBanned(all, own *Set, r *Request) bool {
	if r.Local || s.engine(r) {
		return true
	}
	for c := range each(all, own) {
		if c.action == edgepolicy.ActionAllow && !c.watch && (!c.hasCIDRs || r.Class == Proven) && s.matches(c, r, true) {
			return true
		}
	}
	return false
}

// scope is where a ban of this request holds, and how: a proven address is refused on the
// whole app, a tunnel's on its domain, Cloudflare's and a public port are only slowed.
func (r *Request) scope() (domain string, perMin int) {
	switch {
	case r.Port:
		return portDomain, portBanPerMin
	case r.Class == Proven:
		return "", 0
	case r.Tunnel:
		return r.Domain, 0
	}
	return r.Domain, slowedPerMin
}

func (s *State) strikeKey(r *Request) uint64 {
	domain, _ := r.scope()
	return s.key(keyAddr, r.Service, domain, 0, banNet(r.Addr).Addr(), [16]byte{})
}

func (s *State) pathBit(r *Request) int {
	_, clean := r.forms()
	return int(s.key(keyPath, r.Service, clean, 0, netip.Addr{}, [16]byte{}) % 128)
}

func (s *State) ban(o *edgepolicy.Policy, r *Request, reason string, strikes int) {
	domain, perMin := r.scope()
	if !enforcing(o.Bans, r.Now) {
		s.watched(r.Service, edgepolicy.ReasonBan)
		return
	}
	if !s.bans.add(banKey{r.Service, domain, banNet(r.Addr)}, reason, perMin, strikes, r.Now.Unix()) {
		s.app(r.Service).full.Store(r.Now.Unix())
	}
}

// Unban removes the ban of exactly this app, domain and address, and what was counted
// against it. Nothing to remove is not an error.
func (s *State) Unban(k edgepolicy.BanKey) {
	p, err := netip.ParsePrefix(k.Address)
	if err != nil {
		return
	}
	s.bans.mu.Lock()
	s.bans.drop(banKey{k.Service, k.Domain, p})
	s.bans.mu.Unlock()
	if t := s.strikes.Load(); t != nil {
		t.forget(s.key(keyAddr, k.Service, k.Domain, 0, p.Addr(), [16]byte{}))
	}
}

// ---- distributed sign-in abuse ----

type signin struct {
	start, n uint32
	nets     [2]uint64
	proven   [2]uint64
	until    int64
}

func (s *Set) sensitiveIndex(r *Request) int {
	if s == nil {
		return -1
	}
	raw, clean := r.forms()
	for i, p := range s.sensitive {
		if i < signinPaths && (under(clean, p) || under(raw, p) || under(afterScript(clean), p)) {
			return i
		}
	}
	return -1
}

func (s *State) signinSeen(own *Set, r *Request) {
	i := own.sensitiveIndex(r)
	if i < 0 || r.Class == NoAddr || !r.Addr.IsValid() {
		return
	}
	size := 24
	if r.Addr.Is6() {
		size = 48
	}
	p, _ := r.Addr.Prefix(size)
	bit := s.key(keyNet, 0, "", 0, p.Addr(), [16]byte{}) % 128
	now := uint32(r.Now.Unix())
	a := s.app(r.Service)
	a.mu.Lock()
	defer a.mu.Unlock()
	x := &a.signin[i]
	if !within(now, x.start, signinWindow) {
		x.start, x.n, x.nets, x.proven = now, 0, [2]uint64{}, [2]uint64{}
	}
	x.n++
	x.nets[bit/64] |= 1 << (bit % 64)
	// Claimed addresses are anybody's to make up: some networks must have proven theirs. The
	// tunnel's come from Cloudflare to this server alone.
	if (r.Class == Proven || r.Tunnel) && !r.Local {
		x.proven[bit/64] |= 1 << (bit % 64)
	}
	if x.n >= signinAnswers && bits.OnesCount64(x.nets[0])+bits.OnesCount64(x.nets[1]) >= signinNets &&
		bits.OnesCount64(x.proven[0])+bits.OnesCount64(x.proven[1]) >= signinProven {
		x.until = r.Now.Unix() + signinCheck
		a.signinUntil.Store(x.until)
	}
}

func (s *State) signinActive(own *Set, r *Request) bool {
	a := s.app(r.Service)
	if !running(a.signinUntil.Load(), r.Now.Unix()) {
		return false
	}
	i := own.sensitiveIndex(r)
	if i < 0 {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return running(a.signin[i].until, r.Now.Unix())
}

// running: not over, and not further off than it can be unless the clock was set back.
func running(until, now int64) bool { return until > now && until-now < signinCheck+late }
