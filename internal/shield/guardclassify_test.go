package shield

import (
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
)

func TestAppProtectionRules(t *testing.T) {
	// Short names stand for ranges.
	ranges := map[string]string{"a": "198.51.100.1/32", "b": "198.51.100.2/32", "c": "198.51.100.3/32", "z": "203.0.113.9/32"}
	m := func(names ...string) edgepolicy.Match {
		var out []string
		for _, n := range names {
			out = append(out, ranges[n])
		}
		return edgepolicy.Match{CIDRs: out}
	}
	rule := func(id int64, action string, match edgepolicy.Match) edgepolicy.Rule {
		return edgepolicy.Rule{ID: id, Action: action, Match: match}
	}
	watch := func(r edgepolicy.Rule) edgepolicy.Rule { r.State = edgepolicy.ModeWatch; return r }
	until := func(r edgepolicy.Rule, u int64) edgepolicy.Rule { r.Until = u; return r }
	rate := func(r edgepolicy.Rule, n int) edgepolicy.Rule { r.PerMin = n; return r }
	block := rule(1, "block", m("a", "b"))
	only := rule(2, "only", m("a", "b"))
	allow := rule(3, "allow", m("a"))
	limit := rate(rule(4, "limit", edgepolicy.Match{Paths: []string{"/l"}}), 10)
	countries := func(not bool, c ...string) edgepolicy.Rule {
		return rule(5, "block", edgepolicy.Match{Countries: c, CountriesNot: not})
	}
	p := func(r ...edgepolicy.Rule) edgepolicy.Policy { return edgepolicy.Policy{Rules: r} }
	log := func(f func(*edgepolicy.Log)) edgepolicy.Policy {
		l := &edgepolicy.Log{Mode: "all", Sample: 1, Days: 7, Address: "short", Hide: []string{"/h"}}
		f(l)
		return edgepolicy.Policy{Log: l}
	}
	same := func(*edgepolicy.Log) {}
	for name, c := range map[string]struct {
		old, new edgepolicy.Policy
		weaker   bool
	}{
		"block removed":        {p(block), p(), true},
		"block narrowed":       {p(block), p(rule(1, "block", m("a"))), true},
		"block widened":        {p(block), p(rule(1, "block", m("a", "b", "c"))), false},
		"block new condition":  {p(block), p(rule(1, "block", edgepolicy.Match{CIDRs: m("a", "b").CIDRs, Methods: []string{"POST"}})), true},
		"block less condition": {p(rule(1, "block", edgepolicy.Match{CIDRs: m("a").CIDRs, Methods: []string{"POST"}})), p(rule(1, "block", m("a"))), false},
		"block to watch":       {p(block), p(watch(block)), true},
		"block gets an end":    {p(block), p(until(block, 9)), true},
		"block loses its end":  {p(until(block, 9)), p(block), false},
		"block to allow":       {p(block), p(rule(1, "allow", m("a", "b"))), true},
		"only added":           {p(), p(only), false},
		"only narrowed":        {p(only), p(rule(2, "only", m("a"))), false},
		"only widened":         {p(only), p(rule(2, "only", m("a", "b", "c"))), true},
		"only removed":         {p(only), p(), true},
		"a second only":        {p(only), p(only, rule(9, "only", m("z"))), true},
		"allow added":          {p(), p(allow), true},
		"allow in watch":       {p(), p(watch(allow)), false},
		"allow removed":        {p(allow), p(), false},
		"allow widened":        {p(allow), p(rule(3, "allow", m("a", "z"))), true},
		"limit raised":         {p(limit), p(rate(limit, 20)), true},
		"limit lowered":        {p(limit), p(rate(limit, 5)), false},
		"country fewer":        {p(countries(false, "DE", "FR")), p(countries(false, "DE")), true},
		"all but: more":        {p(countries(true, "DE")), p(countries(true, "DE", "FR")), true},
		"all but: fewer":       {p(countries(true, "DE", "FR")), p(countries(true, "DE")), false},
		"bans to watch":        {edgepolicy.Policy{Bans: &edgepolicy.Phase{Mode: "on"}}, edgepolicy.Policy{Bans: &edgepolicy.Phase{Mode: "watch"}}, true},
		"bans to on":           {edgepolicy.Policy{Bans: &edgepolicy.Phase{Mode: "watch"}}, edgepolicy.Policy{Bans: &edgepolicy.Phase{Mode: "on"}}, false},
		"check off":            {edgepolicy.Policy{BrowserCheck: true}, edgepolicy.Policy{}, true},
		"header off":           {edgepolicy.Policy{Headers: &edgepolicy.Headers{Frame: "deny"}}, edgepolicy.Policy{}, true},
		"hsts shorter":         {edgepolicy.Policy{Headers: &edgepolicy.Headers{HSTSDays: 9}}, edgepolicy.Policy{Headers: &edgepolicy.Headers{HSTSDays: 1}}, true},
		"sensitive fewer":      {edgepolicy.Policy{Sensitive: &edgepolicy.Sensitive{Paths: []string{"/a"}}}, edgepolicy.Policy{}, true},
		"excluded more":        {edgepolicy.Policy{}, edgepolicy.Policy{Excluded: []string{"/a"}}, true},
		"probe path off":       {edgepolicy.Policy{}, edgepolicy.Policy{ProbesSkip: []string{"/.env"}}, true},
		"cloudflare off":       {edgepolicy.Policy{CloudflareOnly: true}, edgepolicy.Policy{}, true},
		"log off":              {log(same), edgepolicy.Policy{}, true},
		"log on":               {edgepolicy.Policy{}, log(same), false},
		"fewer days":           {log(same), log(func(l *edgepolicy.Log) { l.Days = 1 }), true},
		"fewer hidden":         {log(same), log(func(l *edgepolicy.Log) { l.Hide = nil }), true},
		"uuids shown":          {log(same), log(func(l *edgepolicy.Log) { l.ShowUUIDs = true }), true},
		"fuller addresses":     {log(same), log(func(l *edgepolicy.Log) { l.Address = "full" }), true},
		"no addresses":         {log(same), log(func(l *edgepolicy.Log) { l.Address = "none" }), false},
		"unchanged":            {p(block, only, allow, limit), p(block, only, allow, limit), false},
	} {
		v := Classify(Settings{Guard: GuardView{Policy: &c.old}}, Settings{Guard: GuardView{Policy: &c.new}})
		if v.Weakens != c.weaker {
			t.Errorf("%s: %+v", name, v)
		}
	}
	if !Classify(Settings{}, Settings{Guard: GuardView{MemberAddresses: true}}).Weakens {
		t.Error("addresses for members")
	}
}

// The ways round the second factor that reviews found, and their likes for other rules.
func TestAppProtectionDetours(t *testing.T) {
	const now = 1000
	r := func(id int64, action, cidr string) edgepolicy.Rule {
		x := edgepolicy.Rule{ID: id, Action: action, Match: edgepolicy.Match{CIDRs: []string{cidr}}}
		if action == "limit" {
			x.PerMin = 10
		}
		return x
	}
	ended := func(x edgepolicy.Rule) edgepolicy.Rule { x.Until = now - 1; return x }
	watch := func(x edgepolicy.Rule) edgepolicy.Rule { x.State = edgepolicy.ModeWatch; return x }
	until := func(x edgepolicy.Rule, u int64) edgepolicy.Rule { x.Until = u; return x }
	checkRule := func(id int64, paths ...string) edgepolicy.Rule {
		return edgepolicy.Rule{ID: id, Action: "check", Match: edgepolicy.Match{Networks: []string{"hosting"}, Paths: paths}}
	}
	country := func(id int64) edgepolicy.Rule {
		return edgepolicy.Rule{ID: id, Action: "block", Match: edgepolicy.Match{Countries: []string{"DE"}, CountriesNot: true}}
	}
	const office, world = "198.51.100.0/24", "0.0.0.0/0"
	l := func(x ...edgepolicy.Rule) []edgepolicy.Rule { return x }
	for name, c := range map[string]struct {
		old, new []edgepolicy.Rule
		others   []edgepolicy.Rule
		weaker   bool
	}{
		"only: second added in watch":         {old: l(r(1, "only", office)), new: l(r(1, "only", office), watch(r(2, "only", world)))},
		"only: second switched on":            {old: l(r(1, "only", office), watch(r(2, "only", world))), new: l(r(1, "only", office), r(2, "only", world)), weaker: true},
		"only: end of an ended one removed":   {old: l(ended(r(1, "only", office))), new: l(r(1, "only", office)), weaker: true},
		"only: new list equal to an ended":    {old: l(ended(r(1, "only", office))), new: l(ended(r(1, "only", office)), r(2, "only", office)), weaker: true},
		"allow: switched on from watch":       {old: l(watch(r(1, "allow", office))), new: l(r(1, "allow", office)), weaker: true},
		"allow: end of an ended removed":      {old: l(ended(r(1, "allow", office))), new: l(r(1, "allow", office)), weaker: true},
		"allow: equal to an ended one":        {old: l(ended(r(1, "allow", office))), new: l(ended(r(1, "allow", office)), r(2, "allow", office)), weaker: true},
		"block: ended one removed":            {old: l(ended(r(1, "block", office))), new: l()},
		"block: end set in the past":          {old: l(r(1, "block", office)), new: l(ended(r(1, "block", office))), weaker: true},
		"block: replaced by a watching one":   {old: l(r(1, "block", office)), new: l(watch(r(2, "block", office))), weaker: true},
		"block: split in two":                 {old: l(r(1, "block", office)), new: l(r(2, "block", "198.51.100.0/25"), r(3, "block", "198.51.100.128/25"))},
		"limit: ended one removed":            {old: l(ended(r(1, "limit", office))), new: l()},
		"limit: replaced by an ended one":     {old: l(r(1, "limit", office)), new: l(ended(r(2, "limit", office))), weaker: true},
		"countries: moved to watch":           {old: l(country(1)), new: l(watch(country(1))), weaker: true},
		"app: a block that all apps have too": {old: l(r(1, "block", office)), new: l(), others: l(r(5, "block", office))},
		"app: an allow that all apps have":    {old: l(), new: l(r(1, "allow", office)), others: l(r(5, "allow", office))},
		"app: the one for all ends sooner":    {old: l(r(1, "block", office)), new: l(), others: l(until(r(5, "block", office), now+9)), weaker: true},
		"check: path condition dropped":       {old: l(checkRule(1, "/login")), new: l(checkRule(1)), weaker: true},
		"check: path condition added":         {old: l(checkRule(1)), new: l(checkRule(1, "/login"), checkRule(2))},
	} {
		view := func(x []edgepolicy.Rule) Settings {
			return Settings{Guard: GuardView{Policy: &edgepolicy.Policy{Rules: x}, Now: now, Others: c.others}}
		}
		if v := Classify(view(c.old), view(c.new)); v.Weakens != c.weaker {
			t.Errorf("%s: %+v", name, v)
		}
	}
	// Switched off at the console: switching on again is judged against what is enforced.
	view := func(off bool, x edgepolicy.Rule) Settings {
		return Settings{Guard: GuardView{Policy: &edgepolicy.Policy{Rules: l(x)}, Off: off, Now: now}}
	}
	if !Classify(view(true, r(1, "allow", world)), view(false, r(1, "allow", world))).Weakens {
		t.Error("switching on again let everybody through")
	}
	// Under attack 600 a minute apply although none is set.
	limit := func(per int) Settings {
		return Settings{Guard: GuardView{Policy: &edgepolicy.Policy{VisitorPerMin: per, VisitorBurst: min(per, 1000), AttackUntil: now + 60}, Now: now}}
	}
	if !Classify(limit(0), limit(100_000)).Weakens || Classify(limit(0), limit(60)).Weakens {
		t.Error("a limit set during an attack is judged against the one that applies")
	}
	if !Classify(Settings{}, Settings{Guard: GuardView{Policy: &edgepolicy.Policy{Log: &edgepolicy.Log{Mode: "all", ShowUUIDs: true}}}}).Weakens {
		t.Error("a log that starts with UUIDs shown")
	}
}
