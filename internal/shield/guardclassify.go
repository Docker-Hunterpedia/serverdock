package shield

import (
	"slices"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
)

// Reason codes of app protection (plan 0040, section G).
const (
	ReasonAppWayIn     = "app.way_in"     // "Only through Cloudflare" off, or a trusted proxy changed
	ReasonAppRule      = "app.rule"       // a rule removed, disabled, shortened or loosened
	ReasonAppAllow     = "app.allow"      // somebody new is let in
	ReasonAppLimit     = "app.limit"      // a limit removed or raised
	ReasonAppDetection = "app.detection"  // bans, probes, check or headers lower, fewer paths
	ReasonAppAttackEnd = "app.attack_end" // "Under attack" ended early
	ReasonAppLog       = "app.log"        // less is logged, or more about visitors is shown
	ReasonAppOff       = "app.off"        // switched off at the console
)

// Alert sources of app protection (track 40-G). One episode per source and key.
const (
	SourceAppSignin      = "app_signin_abuse"
	SourceAppBansFull    = "app_ban_table_full"
	SourceAppNotEnforced = "app_not_enforced"
	SourceAppLogDropping = "app_log_dropping"
	SourceAppCountry     = "app_country_missing"
)

// GuardView is the stored protection of one app, or of all apps, as the classifier sees it.
type GuardView struct {
	// Policy holds the settings and the rules that are not off. nil: nothing.
	Policy *edgepolicy.Policy
	// Off: `shield off`, the settings stay and nothing is refused.
	Off             bool
	MemberAddresses bool
	// Now decides whether "Under attack" is still running.
	Now int64
}

// ruleGuard: removing or loosening anything weakens; tightening asks for nothing.
func ruleGuard(stored, proposed Settings) result {
	s, p := stored.Guard, proposed.Guard
	var res result
	add := func(weaker, stricter bool, reason string) {
		if weaker {
			res.reasons = append(res.reasons, reason)
		}
		res.tightens = res.tightens || stricter
	}
	o, n := s.Policy, p.Policy
	if o == nil {
		o = &edgepolicy.Policy{}
	}
	if n == nil {
		n = &edgepolicy.Policy{}
	}
	add(!s.Off && p.Off, s.Off && !p.Off, ReasonAppOff)
	add(!s.MemberAddresses && p.MemberAddresses, s.MemberAddresses && !p.MemberAddresses, ReasonAppLog)
	add(o.CloudflareOnly && !n.CloudflareOnly, !o.CloudflareOnly && n.CloudflareOnly, ReasonAppWayIn)
	add(!sameProxy(o.Proxy, n.Proxy), false, ReasonAppWayIn)

	// A limit: 0 is none.
	for _, l := range [][2]int{{o.VisitorPerMin, n.VisitorPerMin}, {o.VisitorBurst, n.VisitorBurst}, {o.AppPerMin, n.AppPerMin}} {
		was, is := l[0], l[1]
		add(was != 0 && (is == 0 || is > was), is != 0 && (was == 0 || is < was), ReasonAppLimit)
	}

	rank := func(f *edgepolicy.Phase) int {
		switch {
		case f == nil:
			return 0
		case f.Mode == edgepolicy.ModeWatch:
			return 1
		}
		return 2
	}
	for _, f := range [][2]*edgepolicy.Phase{{o.Probes, n.Probes}, {o.Bans, n.Bans}} {
		add(rank(f[1]) < rank(f[0]), rank(f[1]) > rank(f[0]), ReasonAppDetection)
	}
	flag := func(was, is bool) { add(was && !is, !was && is, ReasonAppDetection) }
	list := func(was, is []string) { add(!subset(was, is), !subset(is, was), ReasonAppDetection) }
	var os, ns edgepolicy.Sensitive
	if o.Sensitive != nil {
		os = *o.Sensitive
	}
	if n.Sensitive != nil {
		ns = *n.Sensitive
	}
	flag(os.Tor, ns.Tor)
	flag(os.Hosting, ns.Hosting)
	flag(os.Tools, ns.Tools)
	list(os.Paths, ns.Paths)
	flag(o.SigninDetect, n.SigninDetect)
	flag(o.BrowserCheck, n.BrowserCheck)
	// More excluded prefixes and switched-off probe paths loosen, so the lists are the
	// other way round.
	list(n.Excluded, o.Excluded)
	list(n.ProbesSkip, o.ProbesSkip)
	var oh, nh edgepolicy.Headers
	if o.Headers != nil {
		oh = *o.Headers
	}
	if n.Headers != nil {
		nh = *n.Headers
	}
	for _, h := range [][2]string{{oh.Referrer, nh.Referrer}, {oh.Frame, nh.Frame}, {oh.Permissions, nh.Permissions}} {
		add(h[0] != "" && h[1] != h[0], h[1] != h[0] && h[0] == "", ReasonAppDetection)
	}
	flag(oh.NoSniff, nh.NoSniff)
	add(nh.HSTSDays < oh.HSTSDays, nh.HSTSDays > oh.HSTSDays, ReasonAppDetection)

	add(s.Now < o.AttackUntil && n.AttackUntil < o.AttackUntil, n.AttackUntil > max(o.AttackUntil, s.Now), ReasonAppAttackEnd)

	add(logWeaker(o.Log, n.Log), o.Log == nil && n.Log != nil, ReasonAppLog)
	add(o.LogMB != 0 && n.LogMB < o.LogMB, o.LogMB != 0 && n.LogMB > o.LogMB, ReasonAppLog)

	ruleRules(o.Rules, n.Rules, add)
	return res
}

func sameProxy(a, b *edgepolicy.OwnProxy) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Header == b.Header && subset(a.CIDRs, b.CIDRs) && subset(b.CIDRs, a.CIDRs)
}

// subset reports whether every value of a is in b.
func subset(a, b []string) bool {
	return !slices.ContainsFunc(a, func(v string) bool { return !slices.Contains(b, v) })
}

func logWeaker(o, n *edgepolicy.Log) bool {
	if o == nil {
		return false
	}
	if n == nil {
		return true
	}
	mode := func(m string) int {
		if m == edgepolicy.LogAll {
			return 1
		}
		return 0
	}
	address := func(a string) int {
		return slices.Index([]string{edgepolicy.AddressNone, edgepolicy.AddressShort, edgepolicy.AddressFull}, a)
	}
	return mode(n.Mode) < mode(o.Mode) || n.Days < o.Days || n.Sample > o.Sample || !subset(o.Hide, n.Hide) ||
		n.ShowUUIDs && !o.ShowUUIDs || address(n.Address) > address(o.Address)
}

// covers reports whether everything wide's conditions match, narrow's did too or more: a
// request that narrow matched, wide matches. An empty condition matches everything.
func covers(wide, narrow edgepolicy.Match) bool {
	if wide.CountriesNot != narrow.CountriesNot && len(wide.Countries) > 0 {
		return false
	}
	countries := [2][]string{narrow.Countries, wide.Countries}
	if wide.CountriesNot && narrow.CountriesNot { // "all but these": fewer names match more
		if !subset(wide.Countries, narrow.Countries) {
			return false
		}
		countries = [2][]string{}
	}
	for _, c := range [][2][]string{countries, {narrow.CIDRs, wide.CIDRs}, {narrow.Networks, wide.Networks},
		{narrow.Paths, wide.Paths}, {narrow.Methods, wide.Methods}, {narrow.UserAgent, wide.UserAgent}} {
		was, is := c[0], c[1]
		if len(is) > 0 && (len(was) == 0 || !subset(was, is)) {
			return false
		}
	}
	return true
}

func ruleRules(o, n []edgepolicy.Rule, add func(weaker, stricter bool, reason string)) {
	next := map[int64]edgepolicy.Rule{}
	for _, r := range n {
		next[r.ID] = r
	}
	on := func(r edgepolicy.Rule) bool { return r.State == "" }
	ends := func(was, is int64) bool { return is != 0 && (was == 0 || is < was) }
	var listed []string // who "only these" lets in now
	only := false
	seen := map[int64]bool{}
	for _, r := range o {
		if r.Action == edgepolicy.ActionOnly && on(r) {
			only, listed = true, append(listed, r.Match.CIDRs...)
		}
		m, ok := next[r.ID]
		seen[r.ID] = true
		if r.Action == edgepolicy.ActionAllow {
			// Loosening: more of it lets more in.
			add(ok && on(m) && (!on(r) || !covers(r.Match, m.Match) || r.Until != 0 && (m.Until == 0 || m.Until > r.Until)),
				on(r) && (!ok || !on(m)), ReasonAppAllow)
			continue
		}
		if !ok || m.Action != r.Action {
			add(true, ok, ReasonAppRule)
			continue
		}
		loose := on(r) && !on(m) || ends(r.Until, m.Until)
		if r.Action == edgepolicy.ActionOnly {
			loose = loose || !subset(m.Match.CIDRs, r.Match.CIDRs)
		} else {
			loose = loose || !covers(m.Match, r.Match) || r.Action == edgepolicy.ActionLimit && m.PerMin > r.PerMin
		}
		add(loose, !loose && (!on(r) && on(m) || !slices.Equal(r.Match.CIDRs, m.Match.CIDRs) || m.PerMin < r.PerMin), ReasonAppRule)
	}
	for _, m := range n {
		if seen[m.ID] {
			continue
		}
		switch m.Action {
		case edgepolicy.ActionAllow:
			add(on(m), false, ReasonAppAllow)
		case edgepolicy.ActionOnly:
			// A second "only these" list lets more in than the first did.
			add(only && on(m) && !subset(m.Match.CIDRs, listed), !only, ReasonAppAllow)
		default:
			add(false, true, ReasonAppRule)
		}
	}
}
