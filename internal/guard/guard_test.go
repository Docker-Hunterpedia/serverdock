package guard

import (
	"fmt"
	"math/rand/v2"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/netdata"
)

var start = time.Unix(1_900_000_000, 0)

const shop = int64(3)

func on() *edgepolicy.Phase { return &edgepolicy.Phase{Mode: edgepolicy.ModeOn} }

// setup is a state with one shop's policy.
func setup(p edgepolicy.Policy) (*State, *Set) {
	p.Version = 1
	s, set := New(), Compile(&p)
	s.SetData(netdata.Fake{netdata.Search: {}, netdata.Country: {}, netdata.Tor: {}, netdata.Hosting: {}})
	s.Changed(shop, set)
	return s, set
}

func visitor(ip, path string, change ...func(*Request)) *Request {
	r := &Request{Service: shop, Domain: "a.example.com", Method: "GET", Path: path, RawPath: path,
		Agent: "Mozilla/5.0", Addr: netip.MustParseAddr(ip), Class: Proven, Now: start}
	for _, c := range change {
		c(r)
	}
	return r
}

func claimed(r *Request) { r.Class, r.FromCF = Claimed, true }
func tunnel(r *Request)  { r.Class, r.FromCF, r.Tunnel = Claimed, true, true }
func port(r *Request)    { r.Port, r.Domain = true, "" }
func after(d time.Duration) func(*Request) {
	return func(r *Request) { r.Now = start.Add(d) }
}

func rules(l ...edgepolicy.Rule) edgepolicy.Policy {
	for i := range l {
		l[i].ID = int64(i + 1)
	}
	return edgepolicy.Policy{Rules: l}
}

func rl(action string, m edgepolicy.Match) edgepolicy.Rule {
	return edgepolicy.Rule{Action: action, Match: m}
}

func want(t *testing.T, s *State, all, own *Set, r *Request, status int, reason string) Verdict {
	t.Helper()
	v := s.Before(all, own, r)
	if v.Status != status || v.Reason != reason {
		t.Errorf("%s %s %s: %d %q, want %d %q", r.Addr, r.Method, r.Path, v.Status, v.Reason, status, reason)
	}
	return v
}

func TestTheOrder(t *testing.T) {
	const bad, friend = "93.0.0.1", "94.0.0.1"
	p := rules(
		rl(edgepolicy.ActionAllow, edgepolicy.Match{CIDRs: []string{friend + "/32"}}),
		rl(edgepolicy.ActionBlock, edgepolicy.Match{CIDRs: []string{bad + "/32", friend + "/32"}}),
		rl(edgepolicy.ActionOnly, edgepolicy.Match{CIDRs: []string{"93.0.0.0/8"}}),
		rl(edgepolicy.ActionCheck, edgepolicy.Match{Paths: []string{"/login"}}),
	)
	p.Probes = on()
	s, own := setup(p)
	// Always allow by address comes before Block; Block before Only; Only before the pack.
	if v := want(t, s, nil, own, visitor(friend, "/.env"), 0, ""); !v.Allowed {
		t.Error("not allowed")
	}
	want(t, s, nil, own, visitor(bad, "/.env"), 403, edgepolicy.ReasonBlock)
	want(t, s, nil, own, visitor("95.0.0.1", "/.env"), 403, edgepolicy.ReasonOnly)
	want(t, s, nil, own, visitor("93.0.0.2", "/.env"), 404, edgepolicy.ReasonProbe)
	if v := want(t, s, nil, own, visitor("93.0.0.2", "/login"), 0, ""); !v.Check || !v.Every || v.Rule != 4 {
		t.Errorf("%+v", v)
	}
	// A claimed address satisfies no list.
	want(t, s, nil, own, visitor(friend, "/", claimed), 403, edgepolicy.ReasonBlock)
	want(t, s, nil, own, visitor("93.0.0.2", "/", claimed), 403, edgepolicy.ReasonOnly)
	want(t, s, nil, own, visitor("93.0.0.2", "/", func(r *Request) { r.Class = NoAddr }), 403, edgepolicy.ReasonOnly)

	// Only through Cloudflare: not directly, not on a port.
	s, own = setup(edgepolicy.Policy{CloudflareOnly: true})
	want(t, s, nil, own, visitor(bad, "/"), 403, edgepolicy.ReasonCloudflareOnly)
	want(t, s, nil, own, visitor(bad, "/", claimed), 0, "")
	want(t, s, nil, own, visitor(bad, "/", claimed, port), 403, edgepolicy.ReasonCloudflareOnly)

	// The rules for all apps come before the shop's own.
	s, own = setup(rules(rl(edgepolicy.ActionLimit, edgepolicy.Match{})))
	all := Compile(&edgepolicy.Policy{Version: 1, Rules: []edgepolicy.Rule{{ID: 9, Action: edgepolicy.ActionBlock}}})
	if v := want(t, s, all, own, visitor(bad, "/"), 403, edgepolicy.ReasonBlock); v.Rule != 9 {
		t.Errorf("rule %d", v.Rule)
	}
}

// A rule that restricts matches any reading of a path; one that lets through only the plain one.
func TestPathsBothWays(t *testing.T) {
	s, own := setup(rules(
		rl(edgepolicy.ActionBlock, edgepolicy.Match{Paths: []string{"/admin", "/sub/admin"}}),
		rl(edgepolicy.ActionAllow, edgepolicy.Match{Paths: []string{"/open"}}),
		rl(edgepolicy.ActionBlock, edgepolicy.Match{CIDRs: []string{"0.0.0.0/0"}, Paths: []string{"/z"}}),
	))
	for _, c := range []struct {
		path, raw string
		blocked   bool
	}{
		{"/admin", "", true}, {"/Admin/x", "", true}, {"//admin", "", true}, {"/x/../admin", "", true},
		{"/admin;a=1/x", "", true}, {`\admin`, "%5Cadmin", true}, {"/admin/../x", "/admin/%2e%2e/x", true},
		{"/administrator", "", false}, {"/x/admin", "", false},
	} {
		raw := c.raw
		if raw == "" {
			raw = c.path
		}
		got := s.Before(nil, own, visitor("93.0.0.1", c.path, func(r *Request) { r.RawPath = raw })).Status == 403
		if got != c.blocked {
			t.Errorf("%q: blocked %v", c.path, got)
		}
	}
	for _, c := range []struct {
		path, raw string
		allowed   bool
	}{
		{"/open", "", true}, {"/open/a/", "", true}, {"/Open", "", false}, {"/open/../x", "", false}, {"/open//a", "", false},
		{"/open;x", "", false}, {"/open/a", "/open%2fa", false}, {"/open/.x", "/open/%2ex", false}, {"/openx", "", false},
	} {
		raw := c.raw
		if raw == "" {
			raw = c.path
		}
		if got := s.Before(nil, own, visitor("93.0.0.1", c.path, func(r *Request) { r.RawPath = raw })).Allowed; got != c.allowed {
			t.Errorf("%q: allowed %v", c.path, got)
		}
	}
}

func FuzzPaths(f *testing.F) {
	for _, p := range []string{"/a/b", "/a/../b", "//a", "/A;x/b", `/a\b`, "/a/%2e%2e"} {
		f.Add(p, p)
	}
	f.Fuzz(func(t *testing.T, decoded, escaped string) {
		if !strings.HasPrefix(decoded, "/") {
			return
		}
		// What is let through for a prefix is also under it for the rules that refuse.
		if Loose([]string{"/a"}, decoded, escaped) && !under(cleanPath(decoded), "/a") {
			t.Errorf("%q %q is loose but not under", decoded, escaped)
		}
		_ = cleanPath(escaped)
	})
}

func TestConditions(t *testing.T) {
	s, own := setup(rules(
		rl(edgepolicy.ActionBlock, edgepolicy.Match{Countries: []string{"RU"}}),
		rl(edgepolicy.ActionBlock, edgepolicy.Match{Networks: []string{edgepolicy.NetworkTor}, Methods: []string{"POST"}}),
		rl(edgepolicy.ActionBlock, edgepolicy.Match{UserAgent: []string{"BadBot"}}),
		edgepolicy.Rule{Action: edgepolicy.ActionBlock, Match: edgepolicy.Match{Paths: []string{"/old"}}, Until: start.Unix()},
		edgepolicy.Rule{Action: edgepolicy.ActionBlock, State: edgepolicy.ModeWatch, Match: edgepolicy.Match{Paths: []string{"/w"}}},
	))
	ru, tor := netip.MustParseAddr("93.0.0.1"), netip.MustParseAddr("93.0.0.2")
	s.SetData(netdata.Fake{netdata.Country: {ru: {Country: "RU"}}, netdata.Tor: {tor: {Listed: true}}, netdata.Search: {}})
	want(t, s, nil, own, visitor(ru.String(), "/"), 403, edgepolicy.ReasonBlock)
	want(t, s, nil, own, visitor(ru.String(), "/"), 403, edgepolicy.ReasonBlock) // from the cache
	want(t, s, nil, own, visitor("93.0.0.3", "/"), 0, "")                        // unknown is not one of them
	want(t, s, nil, own, visitor(tor.String(), "/"), 0, "")
	want(t, s, nil, own, visitor(tor.String(), "/", func(r *Request) { r.Method = "POST" }), 403, edgepolicy.ReasonBlock)
	want(t, s, nil, own, visitor("93.0.0.3", "/", func(r *Request) { r.Agent = "x badbot/1" }), 403, edgepolicy.ReasonBlock)
	want(t, s, nil, own, visitor("93.0.0.3", "/old"), 0, "")
	want(t, s, nil, own, visitor("93.0.0.3", "/old", after(-time.Second)), 403, edgepolicy.ReasonBlock)
	want(t, s, nil, own, visitor("93.0.0.3", "/w"), 0, "")
	if g := s.Apps(start); len(g) != 1 || g[0].Watched[edgepolicy.ReasonBlock] != 1 {
		t.Errorf("%+v", g)
	}

	// Only these countries: unknown is refused, and a lookup that fails answers 503.
	s, own = setup(rules(rl(edgepolicy.ActionBlock, edgepolicy.Match{Countries: []string{"DE"}, CountriesNot: true})))
	want(t, s, nil, own, visitor("93.0.0.1", "/"), 403, edgepolicy.ReasonBlock)
	s.SetData(netdata.Fake{})
	want(t, s, nil, own, visitor("93.0.0.9", "/"), 503, edgepolicy.ReasonCountry)
	if g := s.Apps(start); len(g) != 1 || len(g[0].Missing) != 1 {
		t.Errorf("missing data is not said: %+v", g)
	}
}

func TestSensitivePaths(t *testing.T) {
	s, own := setup(edgepolicy.Policy{Sensitive: &edgepolicy.Sensitive{Paths: []string{"/login"}, Tor: true, Hosting: true, Tools: true}})
	tor, host := netip.MustParseAddr("93.0.0.1"), netip.MustParseAddr("93.0.0.2")
	s.SetData(netdata.Fake{netdata.Tor: {tor: {Listed: true}}, netdata.Hosting: {host: {Listed: true}}, netdata.Search: {}})
	for _, ip := range []string{tor.String(), host.String()} {
		want(t, s, nil, own, visitor(ip, "/login"), 403, edgepolicy.ReasonSensitive)
		want(t, s, nil, own, visitor(ip, "/"), 0, "")
	}
	want(t, s, nil, own, visitor("93.0.0.3", "/LOGIN/x", func(r *Request) { r.Agent = "curl/8" }), 403, edgepolicy.ReasonSensitive)
	want(t, s, nil, own, visitor("93.0.0.3", "/login"), 0, "")
}

// ---- strikes ----

func probes(s *State, own *Set, ip string, n int, change ...func(*Request)) {
	for i := range n {
		s.Before(nil, own, visitor(ip, probePack[i], change...))
	}
}

func missing(s *State, own *Set, ip string, n int, change ...func(*Request)) {
	for i := range n {
		r := visitor(ip, fmt.Sprintf("/no/%d", i), change...)
		s.Observe(nil, own, r, 404)
	}
}

func banPolicy() edgepolicy.Policy {
	return edgepolicy.Policy{Probes: on(), Bans: on(), Excluded: []string{"/webhook"}}
}

func TestStrikes(t *testing.T) {
	const ip = "93.0.0.1"
	banned := func(s *State, own *Set, change ...func(*Request)) bool {
		return s.Before(nil, own, visitor(ip, "/", change...)).Status == 403
	}
	for name, c := range map[string]struct {
		change func(*Request)
		banned bool
	}{
		"a scanner":                   {func(r *Request) {}, true},
		"a sibling subdomain's fetch": {func(r *Request) { r.FetchSite, r.FetchDest = "same-site", "empty" }, false},
		"a hostile page's images":     {func(r *Request) { r.FetchSite, r.FetchDest = "cross-site", "image" }, false},
		"a hostile page's navigation": {func(r *Request) { r.FetchSite, r.FetchDest = "cross-site", "document" }, false},
		"a broken page's images":      {func(r *Request) { r.FetchSite, r.FetchDest = "same-origin", "image" }, false},
		"a page's own fetch":          {func(r *Request) { r.FetchSite, r.FetchDest = "same-origin", "empty" }, true},
		"local":                       {func(r *Request) { r.Local = true }, false},
		"no address":                  {func(r *Request) { r.Class = NoAddr }, false},
	} {
		s, own := setup(banPolicy())
		probes(s, own, ip, probeStrikes, c.change)
		if banned(s, own) != c.banned {
			t.Errorf("probes, %s: banned %v", name, !c.banned)
		}
		s, own = setup(banPolicy())
		missing(s, own, ip, 2*missStrikes, c.change)
		if banned(s, own) != c.banned {
			t.Errorf("missing pages, %s: banned %v", name, !c.banned)
		}
	}
	// A webhook's path gives no strike, and a ban does not cover it.
	s, own := setup(banPolicy())
	for i := range 2 * missStrikes {
		s.Observe(nil, own, visitor(ip, fmt.Sprintf("/webhook/%d", i)), 404)
	}
	if banned(s, own) {
		t.Error("a webhook's answers banned its sender")
	}
	probes(s, own, ip, probeStrikes)
	want(t, s, nil, own, visitor(ip, "/"), 403, edgepolicy.ReasonBanned)
	want(t, s, nil, own, visitor(ip, "/webhook"), 0, "")
	// The same page again and again is one strike, and so are probes of one path.
	s, own = setup(banPolicy())
	for range 3 * missStrikes {
		s.Observe(nil, own, visitor(ip, "/gone"), 404)
		s.Before(nil, own, visitor(ip, "/.env"))
	}
	if banned(s, own) {
		t.Error("one path banned")
	}
	// Outside the window it starts again.
	s, own = setup(banPolicy())
	probes(s, own, ip, probeStrikes-1)
	s.Before(nil, own, visitor(ip, probePack[probeStrikes], after(probeWindow*time.Second)))
	if banned(s, own) {
		t.Error("old strikes counted")
	}
	// The slow scan: 60 different pages in a day, under 30 an hour.
	s, own = setup(banPolicy())
	for i := range 100 { // one every 5 minutes: 12 an hour
		s.Observe(nil, own, visitor(ip, fmt.Sprintf("/slow/%d", i), after(time.Duration(i)*5*time.Minute)), 404)
	}
	if b := s.bans.list(start.Unix()); len(b) != 1 || b[0].Reason != edgepolicy.BanSlowScan {
		t.Errorf("no slow-scan ban: %+v", b)
	}
	// Always allowed is never banned.
	p := rules(rl(edgepolicy.ActionAllow, edgepolicy.Match{CIDRs: []string{ip + "/32"}}))
	p.Bans, p.Probes = on(), on()
	s, own = setup(p)
	missing(s, own, ip, 2*missStrikes)
	if len(s.bans.list(start.Unix())) != 0 {
		t.Error("an always allowed address is banned")
	}
}

func TestABanDoublesAndEnds(t *testing.T) {
	const ip = "93.0.0.1"
	s, own := setup(banPolicy())
	at := time.Duration(0)
	for _, length := range []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour} {
		probes(s, own, ip, probeStrikes, after(at))
		want(t, s, nil, own, visitor(ip, "/", after(at+length-time.Second)), 403, edgepolicy.ReasonBanned)
		want(t, s, nil, own, visitor(ip, "/", after(at+length)), 0, "")
		at += length
	}
	s.Unban(edgepolicy.BanKey{Service: shop, Address: ip + "/32"})
	probes(s, own, ip, probeStrikes, after(at))
	want(t, s, nil, own, visitor(ip, "/", after(at+time.Minute)), 403, edgepolicy.ReasonBanned)
	s.Unban(edgepolicy.BanKey{Service: shop, Address: ip + "/32"})
	want(t, s, nil, own, visitor(ip, "/", after(at+time.Minute)), 0, "")
	// IPv6 is banned by the /64.
	probes(s, own, "2a01:1:2:3::1", probeStrikes)
	want(t, s, nil, own, visitor("2a01:1:2:3:ffff::", "/"), 403, edgepolicy.ReasonBanned)
	want(t, s, nil, own, visitor("2a01:1:2:4::1", "/"), 0, "")
}

func TestWatchCountsAndDoesNothing(t *testing.T) {
	p := banPolicy()
	p.Bans = &edgepolicy.Phase{Mode: edgepolicy.ModeOn, WatchUntil: start.Unix() + 100}
	s, own := setup(p)
	probes(s, own, "93.0.0.1", probeStrikes) // the pack enforces, bans watch
	want(t, s, nil, own, visitor("93.0.0.1", "/.env"), 404, edgepolicy.ReasonProbe)
	want(t, s, nil, own, visitor("93.0.0.1", "/"), 0, "")
	if g := s.Apps(start); g[0].Watched[edgepolicy.ReasonBan] == 0 {
		t.Errorf("%+v", g[0])
	}
}

// Behind Cloudflare a ban only slows, a pass holder not at all, and nothing is a 403.
func TestOnTheCloudflarePath(t *testing.T) {
	const ip = "93.0.0.1"
	s, own := setup(banPolicy())
	probes(s, own, ip, probeStrikes, claimed)
	for i := range slowedPerMin {
		want(t, s, nil, own, visitor(ip, "/", claimed), 0, "")
		if t.Failed() {
			t.Fatal(i)
		}
	}
	want(t, s, nil, own, visitor(ip, "/", claimed), 429, edgepolicy.ReasonSlowed)
	want(t, s, nil, own, visitor(ip, "/", claimed, func(r *Request) { r.Passed = true }), 0, "")
	// Only on that domain, and direct traffic is not touched.
	want(t, s, nil, own, visitor(ip, "/", claimed, func(r *Request) { r.Domain = "b.example.com" }), 0, "")
	want(t, s, nil, own, visitor(ip, "/"), 0, "")

	// A tunnel's ban refuses, on its domain only.
	s, own = setup(banPolicy())
	probes(s, own, ip, probeStrikes, tunnel)
	want(t, s, nil, own, visitor(ip, "/", tunnel), 403, edgepolicy.ReasonBanned)
	want(t, s, nil, own, visitor(ip, "/", tunnel, func(r *Request) { r.Domain = "b.example.com" }), 0, "")
	want(t, s, nil, own, visitor(ip, "/"), 0, "")

	// A public port: no ban, slowed to 10 a minute.
	s, own = setup(banPolicy())
	probes(s, own, ip, probeStrikes, port)
	for range portBanPerMin {
		want(t, s, nil, own, visitor(ip, "/", port), 0, "")
	}
	want(t, s, nil, own, visitor(ip, "/", port), 429, edgepolicy.ReasonSlowed)
	want(t, s, nil, own, visitor(ip, "/"), 0, "")
}

func TestSearchEngines(t *testing.T) {
	g := netip.MustParseAddr("66.249.66.1")
	p := banPolicy()
	p.VisitorPerMin, p.VisitorBurst = 60, 5
	s, own := setup(p)
	s.SetData(netdata.Fake{netdata.Search: {g: {Listed: true}, netip.MustParseAddr("66.249.66.2"): {Listed: true}}})
	probes(s, own, g.String(), probeStrikes)
	missing(s, own, g.String(), 2*missStrikes)
	if len(s.bans.list(start.Unix())) != 0 {
		t.Error("a search engine is banned")
	}
	// Claimed ones share one bucket of the domain.
	for i := range 5 {
		want(t, s, nil, own, visitor(fmt.Sprintf("66.249.66.%d", 1+i%2), "/", claimed), 0, "")
	}
	want(t, s, nil, own, visitor("66.249.66.2", "/", claimed), 429, edgepolicy.ReasonLimit)
}

func TestLimits(t *testing.T) {
	p := edgepolicy.Policy{VisitorPerMin: 10, VisitorBurst: 10}
	s, own := setup(p)
	spend := func(n int, ip func(int) string, change ...func(*Request)) (ok int) {
		for i := range n {
			if s.Before(nil, own, visitor(ip(i), "/", change...)).Status == 0 {
				ok++
			}
		}
		return ok
	}
	one := func(ip string) func(int) string { return func(int) string { return ip } }
	if got := spend(20, one("93.0.0.1")); got != 10 {
		t.Errorf("one address: %d", got)
	}
	v := want(t, s, nil, own, visitor("93.0.0.1", "/"), 429, edgepolicy.ReasonLimit)
	if v.Retry <= 0 || v.Retry > 10*time.Second {
		t.Errorf("retry %s", v.Retry)
	}
	// A pass does not open a new limit for a proven address.
	if got := spend(1, one("93.0.0.1"), func(r *Request) { r.Passed, r.ByPass, r.Pass = true, true, [16]byte{1} }); got != 0 {
		t.Error("a pass opened a new limit")
	}
	// The /48 counts ten times as much.
	if got := spend(2000, func(i int) string { return fmt.Sprintf("2a01:1:2:%x::1", i) }); got != 100 {
		t.Errorf("one /48: %d", got)
	}
	// Visitors without an address share one bucket.
	if got := spend(200, one("93.0.0.2"), func(r *Request) { r.Class = NoAddr }); got != 100 {
		t.Errorf("shared: %d", got)
	}
	// A new claimed address for every request meets the total of the domain, also after many.
	for name, how := range map[string]func(*Request){"cloudflare": claimed, "tunnel": tunnel} {
		s, own = setup(p)
		fresh := func(i int) string { return fmt.Sprintf("%d.%d.%d.1", 20+i>>16, byte(i>>8), byte(i)) }
		if got := spend(20_000, fresh, how); got != 1000 {
			t.Errorf("%s: %d", name, got)
		}
		if got := spend(1, one("9.9.9.9"), how); got != 0 {
			t.Errorf("%s: after 20,000 addresses", name)
		}
		// Proven visitors and pass holders are not in that total.
		if got := spend(1, one("9.9.9.8")); got != 1 {
			t.Errorf("%s: a direct visitor", name)
		}
		if got := spend(1, one("9.9.9.7"), how, func(r *Request) { r.Passed, r.ByPass, r.Pass = true, true, [16]byte{2} }); got != 1 {
			t.Errorf("%s: a pass holder", name)
		}
	}
	// A path limit counts its paths only.
	s, own = setup(rules(edgepolicy.Rule{Action: edgepolicy.ActionLimit, PerMin: 2, Match: edgepolicy.Match{Paths: []string{"/login"}}}))
	for range 2 {
		want(t, s, nil, own, visitor("93.0.0.1", "/login"), 0, "")
	}
	want(t, s, nil, own, visitor("93.0.0.1", "/login/x"), 429, edgepolicy.ReasonLimit)
	want(t, s, nil, own, visitor("93.0.0.1", "/"), 0, "")
}

func TestUnderAttackAndTheAppsLimit(t *testing.T) {
	s, own := setup(edgepolicy.Policy{AttackUntil: start.Unix() + 100})
	ok := 0
	for range 100 {
		if s.Before(nil, own, visitor("93.0.0.1", "/")).Status == 0 {
			ok++
		}
	}
	if ok != attackBurst {
		t.Errorf("without a pass: %d", ok)
	}
	ok = 0
	for range 200 {
		if s.Before(nil, own, visitor("93.0.0.2", "/", func(r *Request) { r.Passed = true })).Status == 0 {
			ok++
		}
	}
	if ok != defaultBurst {
		t.Errorf("with a pass: %d", ok)
	}

	// The shop's limit keeps a quarter for pass holders while the check is on.
	s, own = setup(edgepolicy.Policy{AppPerMin: 400, BrowserCheck: true})
	take := func(passed bool) int {
		return s.AppLimit(own, visitor("93.0.0.1", "/", func(r *Request) { r.Passed = passed }), Verdict{}).Status
	}
	got := 0
	for take(false) == 0 {
		got++
	}
	rest := 0
	for take(true) == 0 {
		rest++
	}
	if got != 30 || rest != 10 {
		t.Errorf("%d without a pass, %d more with", got, rest)
	}
	if v := s.AppLimit(own, visitor("93.0.0.1", "/"), Verdict{Allowed: true}); v.Status != 0 {
		t.Error("an always allowed visitor meets the shop's limit")
	}
}

// ---- the ban table ----

func TestTheBanTable(t *testing.T) {
	s, own := setup(banPolicy())
	other := Compile(own.p)
	s.Changed(4, other)
	ban := func(service int64, i int, now int64) bool {
		a := netip.AddrFrom4([4]byte{93, byte(i >> 8), byte(i), 1})
		return s.bans.add(banKey{service: service, net: banNet(a)}, edgepolicy.BanProbes, 0, 10, now)
	}
	now := start.Unix()
	for i := range maxBans {
		ban(shop, i, now+int64(i))
	}
	if n := len(s.bans.list(now)); n != maxBans/2 {
		t.Errorf("one shop holds %d", n)
	}
	for i := range maxBans {
		ban(4, i, now+int64(i))
	}
	if n := s.bans.n.Load(); n != maxBans {
		t.Errorf("%d bans", n)
	}
	// Every ban is "still trying": no new one, and the shop's page is told.
	later := now + maxBans
	s.bans.mu.Lock()
	for _, b := range s.bans.m {
		b.until, b.hits, b.last = later+1000, 1, later
	}
	s.bans.mu.Unlock()
	if ban(shop, 9999, later) {
		t.Error("a ban that is being tried was replaced")
	}
	// Every ban, over all pages, once.
	seen, cursor := map[string]bool{}, edgepolicy.BanKey{}
	for pages := 0; ; pages++ {
		page, next := s.Bans(cursor, time.Unix(later, 0))
		for _, b := range page {
			seen[fmt.Sprint(b.Service, b.Address)] = true
		}
		if next == "" {
			break
		}
		var err error
		if cursor, err = edgepolicy.ParseCursor(next); err != nil || pages > 100 {
			t.Fatal(next, err)
		}
	}
	if len(seen) != maxBans {
		t.Errorf("%d bans over the pages", len(seen))
	}
	// Switching the shop's bans off drops them.
	s.Changed(shop, Compile(&edgepolicy.Policy{Version: 2}))
	if n := s.bans.n.Load(); n != maxBans/2 {
		t.Errorf("%d bans left", n)
	}
}

func TestTablesAreReleased(t *testing.T) {
	p := banPolicy()
	p.VisitorPerMin = 100
	s, own := setup(p)
	if s.visitors.Load() != nil || s.strikes.Load() != nil || s.nets.Load() != nil {
		t.Fatal("a table before its first use")
	}
	s.Before(nil, own, visitor("2a01::1", "/.env"))
	s.Before(nil, own, visitor("2a01::1", "/"))
	if s.visitors.Load() == nil || s.strikes.Load() == nil || s.nets.Load() == nil {
		t.Fatal("no table")
	}
	s.Release(start)
	if s.visitors.Load() == nil {
		t.Error("released while it counts")
	}
	s.Release(start.Add(25 * time.Hour))
	if s.visitors.Load() != nil || s.strikes.Load() != nil || s.nets.Load() != nil {
		t.Error("kept after the end")
	}
	s.Before(nil, own, visitor("2a01::1", "/.env"))
	s.Before(nil, own, visitor("2a01::1", "/"))
	s.Changed(shop, nil)
	if s.visitors.Load() != nil || s.strikes.Load() != nil || s.nets.Load() != nil || s.bans.n.Load() != 0 || len(s.Apps(start)) != 0 {
		t.Error("kept after the last shop turned it off")
	}
}

func TestRangeSuggestions(t *testing.T) {
	s, own := setup(banPolicy())
	for i := range rangeBans {
		probes(s, own, fmt.Sprintf("93.0.0.%d", i+1), probeStrikes)
		probes(s, own, fmt.Sprintf("94.0.0.%d", i+1), probeStrikes, claimed) // slowed: no suggestion
	}
	s.SetData(netdata.Fake{netdata.Search: {netip.MustParseAddr("93.0.0.200"): {Listed: true}}})
	got := s.Ranges(start)
	if len(got) != 1 || got[0].Range != "93.0.0.0/24" || got[0].Bans != rangeBans || !got[0].Search {
		t.Errorf("%+v", got)
	}
	if len(s.Ranges(start.Add(2*time.Hour))) != 0 {
		t.Error("an old suggestion")
	}
}

func TestSigninAbuse(t *testing.T) {
	p := edgepolicy.Policy{SigninDetect: true, Bans: on(), Sensitive: &edgepolicy.Sensitive{Paths: []string{"/login"}}}
	s, own := setup(p)
	func() {
		s, own := setup(p)
		// One forger's claimed addresses switch nothing on, however many.
		for i := range 3 * signinAnswers {
			s.Observe(nil, own, visitor(fmt.Sprintf("94.%d.0.1", i%100), "/login", claimed), 401)
		}
		if v := s.Before(nil, own, visitor("95.0.0.1", "/login")); v.Check {
			t.Error("claimed addresses switched it on")
		}
	}()
	answer := func(n, nets int) {
		for i := range n {
			s.Observe(nil, own, visitor(fmt.Sprintf("93.0.%d.1", i%nets), "/login"), 401)
		}
	}
	answer(signinAnswers*2, signinNets/2)
	if v := s.Before(nil, own, visitor("95.0.0.1", "/login")); v.Check {
		t.Error("from few networks")
	}
	answer(signinAnswers, 4*signinNets)
	// Visitors of this server's own tunnel are networks enough.
	func() {
		s, own := setup(p)
		for i := range signinAnswers {
			s.Observe(nil, own, visitor(fmt.Sprintf("96.%d.0.1", i%40), "/login", tunnel), 401)
		}
		if v := s.Before(nil, own, visitor("95.0.0.1", "/login")); !v.Check {
			t.Error("not for a tunnel's visitors")
		}
	}()
	// Nor does it stay on when the clock is set back.
	if v := s.Before(nil, own, visitor("95.0.0.1", "/login", after(-24*time.Hour))); v.Check {
		t.Error("on for ever after a clock set back")
	}
	if v := s.Before(nil, own, visitor("95.0.0.1", "/login")); !v.Check || !v.Every {
		t.Errorf("%+v", v)
	}
	if v := s.Before(nil, own, visitor("95.0.0.1", "/")); v.Check {
		t.Error("another path")
	}
	if g := s.Apps(start); len(g) != 1 || g[0].SigninUntil != start.Unix()+signinCheck {
		t.Errorf("%+v", g)
	}
	if v := s.Before(nil, own, visitor("95.0.0.1", "/login", after(signinCheck*time.Second))); v.Check {
		t.Error("no end")
	}
}

func TestManyAtOnce(t *testing.T) {
	p := banPolicy()
	p.VisitorPerMin, p.AppPerMin = 100, 10_000
	p.Rules = []edgepolicy.Rule{{ID: 1, Action: edgepolicy.ActionLimit, PerMin: 10, Match: edgepolicy.Match{Paths: []string{"/a"}}}}
	s, own := setup(p)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 2000 {
				ip := fmt.Sprintf("93.0.%d.%d", rand.IntN(4), rand.IntN(50))
				r := visitor(ip, []string{"/", "/a", "/.env", "/.git/head", "/x"}[rand.IntN(5)])
				if v := s.Before(nil, own, r); v.Status == 0 {
					s.AppLimit(own, r, v)
					s.Observe(nil, own, r, 404)
				}
				switch rand.IntN(200) {
				case 0:
					s.Release(start)
				case 1:
					s.Changed(shop, own)
				case 2:
					s.Bans(edgepolicy.BanKey{}, start)
					s.Apps(start)
					s.Ranges(start)
				case 3:
					s.Unban(edgepolicy.BanKey{Service: shop, Address: ip + "/32"})
				}
			}
		})
	}
	wg.Wait()
}

func TestMethodsAndScriptPaths(t *testing.T) {
	s, own := setup(rules(
		rl(edgepolicy.ActionBlock, edgepolicy.Match{Methods: []string{"POST"}, Paths: []string{"/login"}}),
		rl(edgepolicy.ActionBlock, edgepolicy.Match{Paths: []string{"/admin", "/sub/admin"}}),
		rl(edgepolicy.ActionAllow, edgepolicy.Match{Methods: []string{"GET"}, Paths: []string{"/open"}}),
	))
	for _, m := range []string{"POST", "post", "Post"} {
		want(t, s, nil, own, visitor("93.0.0.1", "/login", func(r *Request) { r.Method = m }), 403, edgepolicy.ReasonBlock)
	}
	// What lets through is not made wider by it.
	for m, allowed := range map[string]bool{"GET": true, "get": false} {
		if got := s.Before(nil, own, visitor("93.0.0.1", "/open", func(r *Request) { r.Method = m })).Allowed; got != allowed {
			t.Errorf("%s: allowed %v", m, got)
		}
	}
	for path, status := range map[string]int{"/index.php/admin": 403, "/App.PHP/admin/x": 403, "/index.html/admin": 0, "/a/index.php/admin": 0, "/sub/index.php/admin": 403} {
		if got := s.Before(nil, own, visitor("93.0.0.1", path)).Status; got != status {
			t.Errorf("%s: %d", path, got)
		}
	}
	if s.Before(nil, own, visitor("93.0.0.1", "/index.php/open")).Allowed {
		t.Error("allowed past a script")
	}
}

// A clock set back locks nobody out and makes nothing last for ever.
func TestAClockSetBack(t *testing.T) {
	p := banPolicy()
	p.VisitorPerMin, p.VisitorBurst, p.AppPerMin = 10, 10, 600
	s, own := setup(p)
	back := after(-10 * time.Minute)
	want(t, s, nil, own, visitor("93.0.0.1", "/"), 0, "")
	want(t, s, nil, own, visitor("93.0.0.1", "/", back), 0, "")
	for range 40 {
		s.AppLimit(own, visitor("93.0.0.2", "/"), Verdict{})
	}
	if v := s.AppLimit(own, visitor("93.0.0.2", "/", back), Verdict{}); v.Status != 0 {
		t.Errorf("the app's limit: %d for %s", v.Status, v.Retry)
	}
	// A ban lasts its length from the new time.
	probes(s, own, "94.0.0.1", probeStrikes)
	day := -24 * time.Hour
	want(t, s, nil, own, visitor("94.0.0.1", "/", after(day)), 403, edgepolicy.ReasonBanned)
	want(t, s, nil, own, visitor("94.0.0.1", "/", after(day+firstBan)), 0, "")

	born := start
	if !over(born.Unix()+60, born.Add(-time.Hour), born, time.Minute) || over(born.Unix()+60, born.Add(-time.Hour), born, time.Second) {
		t.Error("a rule's end depends on the wall clock alone")
	}
}

// Apps with only the rules for all apps are all service 0, and still count apart.
func TestRulesForAllKeepAppsApart(t *testing.T) {
	s := New()
	all := Compile(&edgepolicy.Policy{Version: 1, Rules: []edgepolicy.Rule{{ID: 1, Action: edgepolicy.ActionLimit, PerMin: 2}}})
	s.Changed(0, all)
	for name, how := range map[string]func(*Request){"direct": func(*Request) {}, "claimed": claimed, "no address": func(r *Request) { r.Class = NoAddr },
		"a pass": func(r *Request) { claimed(r); r.Passed, r.ByPass, r.Pass = true, true, [16]byte{1} }} {
		ip := fmt.Sprintf("93.0.0.%d", len(name))
		on := func(app string) int {
			return s.Before(all, nil, visitor(ip, "/", how, func(r *Request) { r.Service, r.Name, r.Domain = 0, app+name, "" })).Status
		}
		limit := 0
		for limit < 1000 && on("a.example.com/") == 0 {
			limit++
		}
		if got := on("b.example.com/"); got != 0 || limit == 1000 {
			t.Errorf("%s: %d after %d on the other app", name, got, limit)
		}
	}
}

// A huge app limit still keeps only what a bucket holds for pass holders.
func TestAHugeAppLimit(t *testing.T) {
	s, own := setup(edgepolicy.Policy{AppPerMin: 5_000_000, BrowserCheck: true})
	if v := s.AppLimit(own, visitor("93.0.0.1", "/"), Verdict{}); v.Status != 0 {
		t.Errorf("without a pass: %d", v.Status)
	}
}

// What was missing or full is not said for ever.
func TestWordsClearAgain(t *testing.T) {
	s, own := setup(rules(rl(edgepolicy.ActionBlock, edgepolicy.Match{Countries: []string{"DE"}})))
	s.SetData(netdata.Fake{})
	s.Before(nil, own, visitor("93.0.0.1", "/"))
	s.app(shop).full.Store(start.Unix())
	if g := s.Apps(start); len(g) != 1 || len(g[0].Missing) != 1 || !g[0].BansFull {
		t.Fatalf("%+v", g)
	}
	if g := s.Apps(start.Add(partlyFor * time.Second)); len(g) != 0 {
		t.Errorf("still said: %+v", g)
	}
}

// Room is found when only one of a full table's bans is not being tried.
func TestOneBanNotTried(t *testing.T) {
	var table banTable
	now := start.Unix()
	key := func(i int) banKey {
		return banKey{service: int64(1 + i%2), net: banNet(netip.AddrFrom4([4]byte{93, byte(i >> 8), byte(i), 1}))}
	}
	for i := range maxBans {
		table.add(key(i), edgepolicy.BanProbes, 0, 10, now)
	}
	for k, b := range table.m {
		if k != key(7) {
			b.hits, b.last = 1, now
		}
	}
	if !table.add(banKey{service: key(7).service, net: banNet(netip.MustParseAddr("94.0.0.1"))}, edgepolicy.BanProbes, 0, 10, now) || table.m[key(7)] != nil {
		t.Error("no room found")
	}
}

// "Under attack" holds on a server whose clock is behind, for 25 hours from the receipt.
func TestUnderAttackWithAClockBehind(t *testing.T) {
	p := &edgepolicy.Policy{AttackUntil: start.Add(27 * time.Hour).Unix()} // set for 24, the server 3 hours behind
	p.MarkReceived(start)
	if !p.Attacked(start) || !p.Attacked(start.Add(24*time.Hour)) {
		t.Error("silently off")
	}
	if p.Attacked(start.Add(25 * time.Hour)) {
		t.Error("longer than it can be set")
	}
}

// Requests reach a bucket's lock out of the order of their times: none of the time is
// earned twice.
func TestRequestsOutOfOrder(t *testing.T) {
	// One a millisecond. The span stays under the 10 seconds from which a time counts as a
	// clock set back, or a goroutine paused that long would be given its time again, rightly.
	const rate, burst, span = 60_000, 100, 9_000
	most := burst + span + 2
	tb := newBuckets(visitorPlaces)
	var granted atomic.Int64
	take := func(now int64) {
		tb.at(7, now, func(b *bucket) {
			if b.take(rate, burst, 0, now) == 0 {
				granted.Add(1)
			}
		})
	}
	for ms := range int64(span) {
		for range 3 {
			take(1_000_000 + ms)
			take(1_000_000 + ms - 1)
		}
	}
	if n := granted.Load(); n > int64(most) {
		t.Errorf("one late by 1 ms: %d of %d", n, most)
	}
	granted.Store(0)
	tb = newBuckets(visitorPlaces)
	var clock atomic.Int64
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for {
				now := clock.Add(1)
				if now > span {
					return
				}
				runtime.Gosched()
				take(2_000_000 + now)
				take(2_000_000 + now)
			}
		})
	}
	wg.Wait()
	if n := granted.Load(); n > int64(most) {
		t.Errorf("goroutines: %d of %d", n, most)
	}
}

// Between "a little late" and "set back": nobody is locked out and nobody earns twice.
func TestTheBorderOfLate(t *testing.T) {
	for _, back := range []int64{late*1000 - 1, late * 1000, 3_600_000} {
		b := &bucket{}
		at := int64(10_000_000)
		for b.take(60, 5, 0, at) == 0 {
		}
		if b.take(60, 5, 0, at-back) == 0 {
			t.Errorf("%d back: earned without time passing", back)
		}
		// One a second at 60 a minute; a clock set back is followed at once, a late
		// request's time is waited for, at most 10 seconds.
		next := at - back + 1000
		if back < late*1000 {
			next = at + 1000
		}
		if b.take(60, 5, 0, next) != 0 || b.take(60, 5, 0, next) == 0 {
			t.Errorf("%d back: not one request a second later", back)
		}
	}
}

// A late request starts no new window of strikes or of sign-in answers.
func TestStrikesOutOfOrder(t *testing.T) {
	s, own := setup(banPolicy())
	probes(s, own, "93.0.0.1", probeStrikes-1)
	s.Before(nil, own, visitor("93.0.0.1", probePack[probeStrikes], after(-time.Second)))
	want(t, s, nil, own, visitor("93.0.0.1", "/"), 403, edgepolicy.ReasonBanned)

	s, own = setup(banPolicy())
	for i := range 2 * missStrikes {
		s.Observe(nil, own, visitor("93.0.0.1", fmt.Sprintf("/no/%d", i), after(-time.Duration(i%2)*time.Second)), 404)
	}
	want(t, s, nil, own, visitor("93.0.0.1", "/"), 403, edgepolicy.ReasonBanned)

	p := edgepolicy.Policy{SigninDetect: true, Bans: on(), Sensitive: &edgepolicy.Sensitive{Paths: []string{"/login"}}}
	s, own = setup(p)
	for i := range signinAnswers {
		s.Observe(nil, own, visitor(fmt.Sprintf("93.0.%d.1", i%40), "/login", after(-time.Duration(i%2)*time.Second)), 401)
	}
	if v := s.Before(nil, own, visitor("95.0.0.1", "/login", after(-time.Second))); !v.Check {
		t.Error("late answers started the count again")
	}
}
