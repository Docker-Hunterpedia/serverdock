package shield

import (
	"net/netip"
	"slices"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
)

// Rules are judged by what they do, not rule by rule: a change is weaker when at some
// moment from now on the new lists admit a request that the old ones refuse. Numbers,
// order, watch rules and ended rules therefore hide nothing.

// loosens reports whether n admits more than o. others are the rules enforced together
// with the judged ones: those for all apps when an app's are judged ("only these" is never
// among them, so it does not add up across the two).
func loosens(o, n, others []edgepolicy.Rule, now int64) (reason string) {
	a, b := slices.Concat(o, others), slices.Concat(n, others)
	// A rule changes nothing at a moment unless one ends, so these are all moments.
	instants := []int64{now}
	for _, r := range slices.Concat(a, b) {
		if r.Until > now {
			instants = append(instants, r.Until)
		}
	}
	slices.Sort(instants)
	for _, t := range slices.Compact(instants) {
		was, is := enforcedAt(a, t), enforcedAt(b, t)
		// An "only these" rule restricts even when it has ended.
		if restricts(a) && (!restricts(b) || !allCovered(is[edgepolicy.ActionOnly], was[edgepolicy.ActionOnly])) {
			return ReasonAppAllow
		}
		if !allCovered(is[edgepolicy.ActionAllow], was[edgepolicy.ActionAllow]) {
			return ReasonAppAllow
		}
		for _, r := range was[edgepolicy.ActionBlock] {
			if !covered(r, is[edgepolicy.ActionBlock]) {
				return ReasonAppRule
			}
		}
		for _, r := range was[edgepolicy.ActionCheck] {
			if !covered(r, slices.Concat(is[edgepolicy.ActionCheck], is[edgepolicy.ActionBlock])) {
				return ReasonAppRule
			}
		}
		for _, r := range was[edgepolicy.ActionLimit] {
			by := slices.Clone(is[edgepolicy.ActionBlock])
			for _, l := range is[edgepolicy.ActionLimit] {
				if l.PerMin <= r.PerMin {
					by = append(by, l)
				}
			}
			if !covered(r, by) {
				return ReasonAppRule
			}
		}
	}
	return ""
}

// enforcedAt are the rules that act at t, by action: on, and not ended.
func enforcedAt(rules []edgepolicy.Rule, t int64) map[string][]edgepolicy.Rule {
	out := map[string][]edgepolicy.Rule{}
	for _, r := range rules {
		if r.State == "" && (r.Until == 0 || r.Until > t) {
			out[r.Action] = append(out[r.Action], r)
		}
	}
	return out
}

func restricts(rules []edgepolicy.Rule) bool {
	return slices.ContainsFunc(rules, func(r edgepolicy.Rule) bool { return r.State == "" && r.Action == edgepolicy.ActionOnly })
}

func allCovered(rules, by []edgepolicy.Rule) bool {
	return !slices.ContainsFunc(rules, func(r edgepolicy.Rule) bool { return !covered(r, by) })
}

// covered reports whether every request r matches is matched by one of by. The addresses of
// several rules with fitting other conditions count together.
func covered(r edgepolicy.Rule, by []edgepolicy.Rule) bool {
	var cidrs []string
	for _, w := range by {
		// A check that names a path asks every request for a pass, one without only
		// page views: it does not stand in for it.
		if w.Action == edgepolicy.ActionCheck && r.Action == edgepolicy.ActionCheck && len(w.Match.Paths) == 0 && len(r.Match.Paths) > 0 {
			continue
		}
		wide, narrow := w.Match, r.Match
		wide.CIDRs, narrow.CIDRs = nil, nil
		if !covers(wide, narrow) {
			continue
		}
		if len(w.Match.CIDRs) == 0 {
			// "Always allow" by path alone skips less than one by address: it does not
			// stand in for it.
			if r.Action == edgepolicy.ActionAllow && len(r.Match.CIDRs) > 0 {
				continue
			}
			return true
		}
		cidrs = append(cidrs, w.Match.CIDRs...)
	}
	return len(r.Match.CIDRs) > 0 && within(r.Match.CIDRs, cidrs)
}

// within reports whether every address of inner is in outer. What cannot be read is not.
func within(inner, outer []string) bool {
	type span struct{ from, to netip.Addr }
	read := func(c string) (span, bool) {
		p, err := netip.ParsePrefix(c)
		if err != nil {
			a, aerr := netip.ParseAddr(c)
			if aerr != nil {
				return span{}, false
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		p = p.Masked()
		last := p.Addr().AsSlice()
		for i := p.Bits(); i < len(last)*8; i++ {
			last[i/8] |= 0x80 >> (i % 8)
		}
		to, _ := netip.AddrFromSlice(last)
		return span{p.Addr(), to}, true
	}
	var all []span
	for _, c := range outer {
		if s, ok := read(c); ok {
			all = append(all, s)
		}
	}
	slices.SortFunc(all, func(a, b span) int { return a.from.Compare(b.from) })
	merged := all[:0]
	for _, s := range all {
		if n := len(merged); n > 0 && s.from.BitLen() == merged[n-1].to.BitLen() && (s.from.Compare(merged[n-1].to) <= 0 || s.from == merged[n-1].to.Next()) {
			if s.to.Compare(merged[n-1].to) > 0 {
				merged[n-1].to = s.to
			}
			continue
		}
		merged = append(merged, s)
	}
	for _, c := range inner {
		s, ok := read(c)
		if !ok {
			return false
		}
		i, found := slices.BinarySearchFunc(merged, s.from, func(m span, a netip.Addr) int { return m.from.Compare(a) })
		if !found {
			i--
		}
		if i < 0 || merged[i].to.Compare(s.to) < 0 || merged[i].from.BitLen() != s.from.BitLen() {
			return false
		}
	}
	return true
}
