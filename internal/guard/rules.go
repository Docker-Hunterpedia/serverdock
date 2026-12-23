// Package guard is the protection of apps (plan 0040, section C): rules, limits, the probe
// pack, strikes and timed bans, and the detections. It holds what lasts between requests in
// tables of fixed sizes, in memory only, so a restart forgets bans and counts. It writes no
// response and reads no header for a visitor's address: the proxy does both. The worker agent
// does not link it.
package guard

import (
	"net/netip"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
)

// Set is one policy made ready for requests. It is never modified.
type Set struct {
	p         *edgepolicy.Policy
	rules     []rule
	sensitive []string // cleaned, as paths of rules
	probeOff  []bool   // by index of probePack
	// The data its rules and settings look up.
	country, tor, hosting bool
}

type rule struct {
	id     int64
	action string
	watch  bool
	until  int64
	born   time.Time // when until was read, with the monotonic clock
	perMin int
	// Conditions; an empty one holds for everyone.
	cidrs     ranges
	hasCIDRs  bool
	countries map[string]bool
	not       bool
	tor       bool
	hosting   bool
	paths     []string // cleaned, lower case: for a rule that restricts
	written   []string // as written: for a rule that loosens
	methods   []string
	agents    []string // lower case
}

// Compile makes p ready, nil for no policy.
func Compile(p *edgepolicy.Policy) *Set {
	if p == nil {
		return nil
	}
	s := &Set{p: p}
	if l := p.Log; l != nil {
		s.country = l.Country
	}
	if x := p.Sensitive; x != nil {
		s.sensitive = cleanPrefixes(x.Paths)
		s.tor, s.hosting = x.Tor, x.Hosting
	}
	if p.Probes != nil {
		s.probeOff = make([]bool, len(probePack))
		for i, name := range probePack {
			s.probeOff[i] = slices.ContainsFunc(p.ProbesSkip, func(skip string) bool { return strings.EqualFold(skip, name) })
		}
	}
	for _, r := range p.Rules {
		m := r.Match
		c := rule{id: r.ID, action: r.Action, watch: r.State == edgepolicy.ModeWatch, until: r.Until, born: time.Now(), perMin: r.PerMin,
			not: m.CountriesNot, methods: m.Methods, written: m.Paths, paths: cleanPrefixes(m.Paths),
			cidrs: newRanges(m.CIDRs), hasCIDRs: len(m.CIDRs) > 0}
		for _, cc := range m.Countries {
			if c.countries == nil {
				c.countries = map[string]bool{}
			}
			c.countries[cc] = true
			s.country = true
		}
		for _, n := range m.Networks {
			c.tor = c.tor || n == edgepolicy.NetworkTor
			c.hosting = c.hosting || n == edgepolicy.NetworkHosting
		}
		s.tor, s.hosting = s.tor || c.tor, s.hosting || c.hosting
		for _, u := range m.UserAgent {
			c.agents = append(c.agents, strings.ToLower(u))
		}
		s.rules = append(s.rules, c)
	}
	return s
}

// Needs says which data the set looks up.
func (s *Set) Needs() (country, tor, hosting bool) {
	if s == nil {
		return false, false, false
	}
	return s.country, s.tor, s.hosting
}

// ---- paths ----

// cleanPath is the form that restricting rules match: backslashes as slashes, every segment
// cut at ";", dot segments and doubled slashes resolved, lower case.
func cleanPath(p string) string {
	if strings.IndexByte(p, '\\') >= 0 {
		p = strings.ReplaceAll(p, `\`, "/")
	}
	if strings.IndexByte(p, ';') >= 0 {
		segments := strings.Split(p, "/")
		for i, s := range segments {
			segments[i], _, _ = strings.Cut(s, ";")
		}
		p = strings.Join(segments, "/")
	}
	if p == "" || p[0] != '/' {
		p = "/" + p
	}
	return strings.ToLower(path.Clean(p))
}

func cleanPrefixes(l []string) []string {
	var out []string
	for _, p := range l {
		out = append(out, cleanPath(p))
	}
	return out
}

// under reports whether p is the prefix or below it, by whole segments.
func under(p, prefix string) bool {
	if prefix == "/" {
		return true
	}
	rest, ok := strings.CutPrefix(p, prefix)
	return ok && (rest == "" || rest[0] == '/')
}

// Loose reports whether the path is under one of the prefixes, for a use that lets something
// through: a path that an app could read in two ways matches nothing. decoded is URL.Path,
// escaped URL.EscapedPath.
func Loose(prefixes []string, decoded, escaped string) bool {
	if len(prefixes) == 0 {
		return false
	}
	raw := strings.ToLower(escaped)
	for _, s := range [...]string{"%25", "%2f", "%5c", "%2e", ";", `\`, "//"} {
		if strings.Contains(raw, s) {
			return false
		}
	}
	trimmed := strings.TrimRight(decoded, "/")
	if trimmed == "" {
		trimmed = "/"
	}
	if strings.ContainsAny(decoded, `;\`) || path.Clean(decoded) != trimmed {
		return false
	}
	for _, pre := range prefixes {
		pre = strings.TrimRight(pre, "/")
		if rest, ok := strings.CutPrefix(decoded, pre); ok && (rest == "" || rest[0] == '/') {
			return true
		}
	}
	return false
}

// ---- addresses ----

type span struct{ from, to netip.Addr }

// ranges are CIDRs as sorted, merged ranges. IPv4 sorts before IPv6 and no range spans both.
type ranges []span

func newRanges(cidrs []string) ranges {
	var all ranges
	for _, c := range cidrs {
		p, err := netip.ParsePrefix(c)
		if err != nil {
			continue // Validate refused it
		}
		p = p.Masked()
		last := p.Addr().AsSlice()
		for i := p.Bits(); i < len(last)*8; i++ {
			last[i/8] |= 0x80 >> (i % 8)
		}
		to, _ := netip.AddrFromSlice(last)
		all = append(all, span{p.Addr(), to})
	}
	slices.SortFunc(all, func(a, b span) int { return a.from.Compare(b.from) })
	out := all[:0]
	for _, s := range all {
		if n := len(out); n > 0 && s.from.BitLen() == out[n-1].to.BitLen() && (s.from.Compare(out[n-1].to) <= 0 || s.from == out[n-1].to.Next()) {
			if s.to.Compare(out[n-1].to) > 0 {
				out[n-1].to = s.to
			}
			continue
		}
		out = append(out, s)
	}
	return out
}

func (r ranges) has(a netip.Addr) bool {
	i, found := slices.BinarySearchFunc(r, a, func(s span, a netip.Addr) int { return s.from.Compare(a) })
	return found || i > 0 && r[i-1].to.Compare(a) >= 0
}

// containsFold is strings.Contains for a lower-case sub, ignoring the case of ASCII in s,
// without a copy of s.
func containsFold(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		j := 0
		for ; j < len(sub); j++ {
			c := s[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != sub[j] {
				break
			}
		}
		if j == len(sub) {
			return true
		}
	}
	return false
}
