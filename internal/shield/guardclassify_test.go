package shield

import (
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
)

func TestAppProtectionRules(t *testing.T) {
	m := func(cidrs ...string) edgepolicy.Match { return edgepolicy.Match{CIDRs: cidrs} }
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
		"block new condition":  {p(block), p(rule(1, "block", edgepolicy.Match{CIDRs: []string{"a", "b"}, Methods: []string{"POST"}})), true},
		"block less condition": {p(rule(1, "block", edgepolicy.Match{CIDRs: []string{"a"}, Methods: []string{"POST"}})), p(rule(1, "block", m("a"))), false},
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
