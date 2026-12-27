package shield

import (
	"net/netip"
	"reflect"
	"slices"
	"time"
)

// The one weakening check (plan 0018 E1 to E5, ADR 0022). Classify compares the stored
// state of ShieldDock's settings with a proposed one and says whether the change
// weakens protection. The two-factor gate, the audit row and the alert all read this one
// result; no other code decides it.
//
// Classify is a pure function. Its caller must read the stored state inside the same
// lock and transaction as the write (Access does, under a.mu; the channel and task
// writes read their rows inside their own WriteTx), so a verdict is never about a state
// that has since changed.

// Reason codes of a verdict (fixed words, safe to store and show).
const (
	ReasonAllowlistWidened    = "allowlist.widened"
	ReasonAllowlistOff        = "allowlist.off"
	ReasonLeaveUnreadable     = "allowlist.leave_unreadable"
	ReasonHooksSignatureOnly  = "hooks.signature_only"
	ReasonChannelRemoved      = "delivery.channel_removed"
	ReasonChannelDisabled     = "delivery.channel_disabled"
	ReasonChannelRetargeted   = "delivery.channel_retargeted"
	ReasonChannelNarrowed     = "delivery.channel_narrowed"
	ReasonDigestOff           = "delivery.digest_off"
	ReasonUnknown             = "unknown"
	maxVerdictReasonsRendered = 8
)

// AllowMode is one of the allowlist's four states.
type AllowMode uint8

// The four states of the panel allowlist (plan 0018 E4). The zero value is off.
const (
	// AllowOff: no list; every address can reach the sign-in page.
	AllowOff AllowMode = iota
	// AllowActive: a list is kept.
	AllowActive
	// AllowTrial: an active list (possibly none) plus a pending list that applies now
	// and reverts at the deadline unless it is confirmed.
	AllowTrial
	// AllowUnreadable: the stored state could not be read; only loopback passes, the
	// tightest state.
	AllowUnreadable
)

// AllowlistState is the allowlist as the classifier sees it.
type AllowlistState struct {
	Mode            AllowMode
	Active, Pending []netip.Prefix
	// Deadline is when a trial reverts. The classifier does not compare it.
	Deadline time.Time
}

// DeliveryChannel is one notification channel as the classifier sees it: its name, its
// kind, whether it is on, and a hash of its target (the webhook URL, the Telegram chat
// id, the SMTP host and recipients). A label or a secret that leaves the target as it
// was is not a difference.
type DeliveryChannel struct {
	Name    string
	Kind    string
	Enabled bool
	Target  string
	// Projects and Services are the ids of the projects and apps whose alerts it gets, and
	// Limited that a list was set even if nothing on it exists. None of them: every alert.
	Projects []int64
	Services []int64
	Limited  bool
}

// narrowed reports whether a channel that received the alerts of was no longer receives
// all of them with next.
func narrowed(was, next DeliveryChannel) bool {
	everything := func(c DeliveryChannel) bool { return !c.Limited && len(c.Projects) == 0 && len(c.Services) == 0 }
	if everything(next) {
		return false
	}
	lost := func(was, next []int64) bool {
		return slices.ContainsFunc(was, func(id int64) bool { return !slices.Contains(next, id) })
	}
	return everything(was) || lost(was.Projects, next.Projects) || lost(was.Services, next.Services)
}

// DeliveryState is how alerts reach the admin: the channels and the daily digest switch.
type DeliveryState struct {
	Channels []DeliveryChannel
	DigestOn bool
}

// Settings is everything the classifier judges. A field here needs a rule in rules
// (TestEveryFieldHasARule); a field without one weakens (E2).
type Settings struct {
	Allowlist   AllowlistState
	HooksStrict bool
	Delivery    DeliveryState
	Guard       GuardView
}

// Verdict is the answer of Classify.
type Verdict struct {
	// Weakens is true when the change removes or loosens protection, or when the
	// classifier cannot prove it does not (unknown counts as weakening).
	Weakens bool
	// Tightens is true when some part got stricter. A change can do both.
	Tightens bool
	// Reasons are fixed codes, sorted, without duplicates.
	Reasons []string
}

// result is what one rule says about one field.
type result struct {
	reasons  []string
	tightens bool
}

type rule func(stored, proposed Settings) result

// rules is the field to rule table: one entry per field of Settings, keyed by name.
var rules = map[string]rule{
	"Allowlist":   ruleAllowlist,
	"HooksStrict": ruleHooksStrict,
	"Delivery":    ruleDelivery,
	"Guard":       ruleGuard,
}

// Classify compares stored with proposed.
func Classify(stored, proposed Settings) Verdict { return classifyWith(rules, stored, proposed) }

// classifyWith walks Settings' fields at run time and applies the rule of each. A field
// with no rule gives "unknown", whether or not it changed.
func classifyWith(table map[string]rule, stored, proposed Settings) Verdict {
	var v Verdict
	t := reflect.TypeFor[Settings]()
	for i := 0; i < t.NumField(); i++ {
		r, ok := table[t.Field(i).Name]
		if !ok || r == nil {
			v.Reasons = append(v.Reasons, ReasonUnknown)
			continue
		}
		res := r(stored, proposed)
		v.Reasons = append(v.Reasons, res.reasons...)
		v.Tightens = v.Tightens || res.tightens
	}
	slices.Sort(v.Reasons)
	v.Reasons = slices.Compact(v.Reasons)
	if len(v.Reasons) > maxVerdictReasonsRendered {
		v.Reasons = v.Reasons[:maxVerdictReasonsRendered]
	}
	v.Weakens = len(v.Reasons) > 0
	return v
}

// ---- the allowlist ----

// normalise unmaps an IPv4-mapped prefix (96 fewer bits) and masks it. ok is false for
// a prefix that is not valid.
func normalise(p netip.Prefix) (netip.Prefix, bool) {
	if !p.IsValid() {
		return netip.Prefix{}, false
	}
	a := p.Addr()
	if a.Is4In6() {
		p = netip.PrefixFrom(a.Unmap(), max(0, p.Bits()-96))
	}
	return p.Masked(), true
}

// normaliseList normalises a list as a set: sorted, without duplicates. ok is false when
// an entry is not valid (a malformed stored value, which is unknown).
func normaliseList(in []netip.Prefix) (out []netip.Prefix, ok bool) {
	out = make([]netip.Prefix, 0, len(in))
	for _, p := range in {
		n, good := normalise(p)
		if !good {
			return nil, false
		}
		out = append(out, n)
	}
	slices.SortFunc(out, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	return slices.Compact(out), true
}

// coveredByOne reports whether p lies inside a single prefix of list. A prefix covered
// only by the union of several is not provably covered (E4).
func coveredByOne(p netip.Prefix, list []netip.Prefix) bool {
	for _, b := range list {
		if b.Bits() <= p.Bits() && b.Contains(p.Addr()) {
			return true
		}
	}
	return false
}

// overlapsAny reports whether p contains a prefix of list (so p is wider than it).
func containsAny(p netip.Prefix, list []netip.Prefix) bool {
	for _, b := range list {
		if p.Bits() <= b.Bits() && p.Contains(b.Addr()) {
			return true
		}
	}
	return false
}

// effectiveList is the list a request is judged against: the pending list of a trial,
// else the active one.
func (a AllowlistState) effectiveList() []netip.Prefix {
	if a.Mode == AllowTrial && len(a.Pending) > 0 {
		return a.Pending
	}
	return a.Active
}

func ruleAllowlist(stored, proposed Settings) result {
	sa, pa := stored.Allowlist, proposed.Allowlist
	if sa.Mode == AllowUnreadable {
		if pa.Mode == AllowUnreadable {
			return result{}
		}
		// Leaving the unreadable state: whatever comes next admits more than loopback.
		return result{reasons: []string{ReasonLeaveUnreadable}}
	}
	if pa.Mode == AllowUnreadable {
		return result{tightens: true}
	}
	prop, okP := normaliseList(pa.effectiveList())
	if !okP {
		return result{reasons: []string{ReasonUnknown}}
	}
	if len(prop) == 0 {
		// Proposed off: it weakens when something is enforced now (the pending list of a
		// trial counts: it applies at once).
		cur, ok := normaliseList(sa.effectiveList())
		if !ok {
			return result{reasons: []string{ReasonUnknown}}
		}
		if len(cur) > 0 {
			return result{reasons: []string{ReasonAllowlistOff}}
		}
		return result{}
	}
	// A list is compared with the ACTIVE list, whatever trial is pending: that is what
	// comes back at the revert (E4).
	base, ok := normaliseList(sa.Active)
	if !ok {
		return result{reasons: []string{ReasonUnknown}}
	}
	if len(base) == 0 {
		return result{tightens: true} // off to a list
	}
	if slices.Equal(base, prop) {
		return result{} // the same set: labels, order and times are ignored
	}
	var reasons []string
	for _, p := range prop {
		if coveredByOne(p, base) {
			continue
		}
		if containsAny(p, base) {
			reasons = append(reasons, ReasonUnknown) // covered, if at all, only by a union
		} else {
			reasons = append(reasons, ReasonAllowlistWidened)
		}
	}
	if len(reasons) > 0 {
		return result{reasons: reasons}
	}
	return result{tightens: true} // every entry sits inside one entry of the active list
}

// ---- hooks_strict ----

func ruleHooksStrict(stored, proposed Settings) result {
	switch {
	case stored.HooksStrict && !proposed.HooksStrict:
		return result{reasons: []string{ReasonHooksSignatureOnly}}
	case !stored.HooksStrict && proposed.HooksStrict:
		return result{tightens: true}
	}
	return result{}
}

// ---- alert delivery (E18) ----

func ruleDelivery(stored, proposed Settings) result {
	var res result
	s, p := stored.Delivery, proposed.Delivery
	next := make(map[string]DeliveryChannel, len(p.Channels))
	for _, c := range p.Channels {
		next[c.Name] = c
	}
	for _, c := range s.Channels {
		if !c.Enabled {
			continue // it delivered nothing, so changing it loosens nothing
		}
		n, ok := next[c.Name]
		switch {
		case !ok:
			res.reasons = append(res.reasons, ReasonChannelRemoved)
		case !n.Enabled:
			res.reasons = append(res.reasons, ReasonChannelDisabled)
		case n.Kind != c.Kind || n.Target != c.Target:
			res.reasons = append(res.reasons, ReasonChannelRetargeted)
		}
		if ok && n.Enabled {
			if narrowed(c, n) {
				res.reasons = append(res.reasons, ReasonChannelNarrowed)
			}
			if narrowed(n, c) {
				res.tightens = true // it gets more than before
			}
		}
	}
	was := make(map[string]bool, len(s.Channels))
	for _, c := range s.Channels {
		was[c.Name] = c.Enabled
	}
	for _, c := range p.Channels {
		if c.Enabled && !was[c.Name] {
			res.tightens = true // added or switched on
		}
	}
	switch {
	case s.DigestOn && !p.DigestOn:
		res.reasons = append(res.reasons, ReasonDigestOff)
	case !s.DigestOn && p.DigestOn:
		res.tightens = true
	}
	return res
}

// ---- building Settings from what Access stores ----

// prefixesOf parses stored entries; one that does not parse becomes the zero Prefix,
// which the classifier treats as unknown.
func prefixesOf(es []AccessEntry) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(es))
	for _, e := range es {
		p, err := netip.ParsePrefix(e.CIDR)
		if err != nil {
			p = netip.Prefix{}
		}
		out = append(out, p)
	}
	return out
}

// settingsOf builds the classifier's view of an allowlist state. A pending list whose
// deadline passed counts as gone (it is what the next request reverts).
func settingsOf(st AccessState, unreadable, hooksStrict bool, now time.Time) Settings {
	al := AllowlistState{Active: prefixesOf(st.Active)}
	switch {
	case unreadable:
		al = AllowlistState{Mode: AllowUnreadable}
	case len(st.Pending) > 0 && now.Before(st.Deadline):
		al.Mode, al.Pending, al.Deadline = AllowTrial, prefixesOf(st.Pending), st.Deadline
	case len(st.Active) > 0:
		al.Mode = AllowActive
	}
	return Settings{Allowlist: al, HooksStrict: hooksStrict}
}

// alwaysLoud says a weakening must be announced loudly whoever makes it (E5): an
// unknown reason, because the classifier could not tell what changed.
func (v Verdict) hasUnknown() bool { return slices.Contains(v.Reasons, ReasonUnknown) }
