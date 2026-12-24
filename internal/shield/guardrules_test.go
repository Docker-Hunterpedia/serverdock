package shield_test

import (
	"fmt"
	"math/rand/v2"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/guard"
	"github.com/Docker-Hunterpedia/serverdock/internal/netdata"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
)

// Random pairs of policies, judged by asking the real evaluator about sample requests:
// whatever admits more than before is classed as weaker. The second security review's way
// of testing.

type sample struct {
	method, path, agent string
	view, port, passed  bool // view: a person opening a page; passed: has a pass
	addr                netip.Addr
	class               guard.Class
}

type world struct {
	now   int64
	state *guard.State
	next  int64 // a service per question, so that every visitor is new
}

func (w *world) ask(all, own *guard.Set, p *edgepolicy.Policy, q sample, service int64, at time.Time) bool {
	r := guard.Request{Service: service, Domain: "a.example.com", Port: q.port, Method: q.method, Path: q.path, RawPath: q.path,
		Agent: q.agent, Addr: q.addr, Class: q.class, FromCF: q.class == guard.Claimed, Passed: q.passed, Now: at}
	v := w.state.Before(all, own, &r)
	if v.Status != 0 {
		return false
	}
	// As the proxy asks for the browser check.
	excluded := guard.Loose(p.Excluded, q.path, q.path)
	if !v.Allowed && !q.passed && (v.Check && (v.Every || q.view && !excluded) || (p.BrowserCheck || p.Attacked(at)) && q.view && !excluded) {
		return false
	}
	return w.state.AppLimit(own, &r, v).Status == 0
}

// flood is how many of 200 requests in four seconds pass.
func (w *world) flood(all, own *guard.Set, p *edgepolicy.Policy, q sample) (n int) {
	w.next++
	start := time.Unix(w.now+1, 0)
	for i := range 200 {
		if w.ask(all, own, p, q, w.next, start.Add(time.Duration(i)*20*time.Millisecond)) {
			n++
		}
	}
	return n
}

func TestNoLooseningIsHarmless(t *testing.T) {
	for seed := range uint64(4) { // side by side: about a second in all
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			tryRandomChanges(t, seed)
		})
	}
}

func tryRandomChanges(t *testing.T, seed uint64) {
	now := time.Now().Unix()
	rng := rand.New(rand.NewPCG(1, seed))
	one := func(l ...string) []string { return []string{l[rng.IntN(len(l))]} }
	maybe := func(n int) bool { return rng.IntN(n) == 0 }
	cidrs := func() []string {
		l := one("198.51.100.0/24", "198.51.100.0/25", "198.51.100.128/25", "198.51.100.7/32", "203.0.113.0/24", "0.0.0.0/0")
		if maybe(3) {
			l = append(l, one("198.51.100.200/32", "192.0.2.0/24")...)
		}
		return l
	}
	paths := func() []string { return one("/a", "/login", "/login/x", "/b") }
	// condition adds or removes one condition.
	condition := func(m *edgepolicy.Match) {
		switch rng.IntN(6) {
		case 0:
			if m.CIDRs = nil; maybe(2) {
				m.CIDRs = cidrs()
			}
		case 1:
			if m.Paths = nil; maybe(2) {
				m.Paths = paths()
			}
		case 2:
			if m.Countries, m.CountriesNot = nil, false; maybe(2) {
				m.Countries, m.CountriesNot = one("DE", "FR"), maybe(2)
			}
		case 3:
			if m.Networks = nil; maybe(2) {
				m.Networks = one(edgepolicy.NetworkTor, edgepolicy.NetworkHosting)
			}
		case 4:
			if m.Methods = nil; maybe(2) {
				m.Methods = one("GET", "POST")
			}
		default:
			if m.UserAgent = nil; maybe(2) {
				m.UserAgent = one("curl", "bot")
			}
		}
	}
	// drop takes away one condition the rule has.
	drop := func(m *edgepolicy.Match) {
		var have []func()
		for _, c := range []struct {
			n     int
			clear func()
		}{{len(m.CIDRs), func() { m.CIDRs = nil }}, {len(m.Paths), func() { m.Paths = nil }}, {len(m.Countries), func() { m.Countries, m.CountriesNot = nil, false }},
			{len(m.Networks), func() { m.Networks = nil }}, {len(m.Methods), func() { m.Methods = nil }}, {len(m.UserAgent), func() { m.UserAgent = nil }}} {
			if c.n > 0 {
				have = append(have, c.clear)
			}
		}
		if len(have) > 0 {
			have[rng.IntN(len(have))]()
		}
	}
	// valid keeps a rule to what its action takes.
	valid := func(r *edgepolicy.Rule) {
		m := &r.Match
		switch r.Action {
		case edgepolicy.ActionOnly:
			*m = edgepolicy.Match{CIDRs: m.CIDRs}
			if len(m.CIDRs) == 0 {
				m.CIDRs = cidrs()
			}
		case edgepolicy.ActionAllow:
			if len(m.CIDRs)+len(m.Paths) == 0 {
				m.CIDRs = cidrs()
			}
		case edgepolicy.ActionCheck:
			if len(m.Paths)+len(m.Countries)+len(m.Networks) == 0 {
				m.Paths = paths()
			}
		case edgepolicy.ActionBlock:
			if len(m.CIDRs)+len(m.Paths)+len(m.Countries)+len(m.Networks)+len(m.Methods)+len(m.UserAgent) == 0 {
				m.Paths = paths()
			}
		}
		r.PerMin = 0
		if r.Action == edgepolicy.ActionLimit {
			r.PerMin = []int{5, 100, 1000, 100000}[rng.IntN(4)]
		}
	}
	rule := func(id int64, forAll bool) edgepolicy.Rule {
		actions := []string{"allow", "block", "check", "limit", "only"}
		if forAll {
			actions = actions[:4] // "only these" is a rule of one app
		}
		r := edgepolicy.Rule{ID: id, Name: "r", Action: actions[rng.IntN(len(actions))]}
		if maybe(5) {
			r.State = edgepolicy.ModeWatch
		}
		r.Until = []int64{0, 0, 0, 0, now - 100, now + 100, now + 200}[rng.IntN(7)]
		for range 1 + rng.IntN(3) {
			condition(&r.Match)
		}
		if maybe(3) { // a path and somebody: the narrow rules that are easy to widen wrongly
			r.Match.Paths = paths()
			if maybe(2) {
				r.Match.Networks = one(edgepolicy.NetworkTor, edgepolicy.NetworkHosting)
			} else {
				r.Match.Countries = one("DE", "FR")
			}
		}
		valid(&r)
		return r
	}
	setting := func(p *edgepolicy.Policy) {
		switch rng.IntN(8) {
		case 0:
			p.CloudflareOnly = !p.CloudflareOnly
		case 1:
			p.BrowserCheck = !p.BrowserCheck
		case 2:
			p.AttackUntil = []int64{0, now + 1000, now + 2000}[rng.IntN(3)]
		case 3:
			if p.Excluded = nil; maybe(2) {
				p.Excluded = paths()
			}
		case 4:
			p.Sensitive = &edgepolicy.Sensitive{Paths: paths(), Tor: maybe(2), Hosting: maybe(2), Tools: maybe(2)}
			if maybe(3) {
				p.Sensitive = nil
			}
		case 5:
			p.Probes, p.ProbesSkip = []*edgepolicy.Phase{nil, {Mode: "watch"}, {Mode: "on"}}[rng.IntN(3)], nil
			if maybe(3) {
				p.ProbesSkip = []string{"/.env"}
			}
		case 6:
			p.VisitorPerMin = []int{0, 0, 60, 600, 100000}[rng.IntN(5)]
			p.VisitorBurst = 0
			if p.VisitorPerMin != 0 {
				p.VisitorBurst = []int{10, 100, 180}[rng.IntN(3)]
			}
		default:
			p.AppPerMin = []int{0, 60, 100000}[rng.IntN(3)]
		}
	}
	// change makes one change, seldom two: what also tightens or weakens something else
	// says nothing about the one that stays quiet.
	change := func(p edgepolicy.Policy, forAll bool) edgepolicy.Policy {
		p.Rules = slices.Clone(p.Rules)
		times := 1
		if maybe(6) {
			times = 2
		}
		for range times {
			i := 0
			if len(p.Rules) > 0 {
				i = rng.IntN(len(p.Rules))
			}
			switch k := rng.IntN(12); {
			case !forAll && k < 3:
				setting(&p)
			case len(p.Rules) == 0 || k == 3:
				p.Rules = append(p.Rules, rule(int64(50+len(p.Rules)), forAll))
			case k == 4:
				p.Rules = slices.Delete(p.Rules, i, i+1)
			default:
				r := p.Rules[i]
				other := rule(r.ID, forAll)
				switch rng.IntN(8) {
				case 0:
					r.Until = other.Until
				case 1:
					r.State = other.State
				case 2:
					r.Action = other.Action
					valid(&r)
				case 3, 4, 5:
					drop(&r.Match)
					valid(&r)
				default:
					condition(&r.Match)
					valid(&r)
				}
				p.Rules[i] = r
			}
		}
		return p
	}

	addr := netip.MustParseAddr
	data := netdata.Fake{
		netdata.Country: {addr("198.51.100.7"): {Country: "DE"}, addr("198.51.100.9"): {Country: "FR"}},
		netdata.Tor:     {addr("198.51.100.200"): {Listed: true}},
		netdata.Hosting: {addr("203.0.113.5"): {Listed: true}},
		netdata.Search:  {},
	}
	var samples []sample
	for _, who := range []struct {
		addr, agent string
		class       guard.Class
		port        bool
	}{
		{"198.51.100.7", "", guard.Proven, false}, {"198.51.100.9", "curl/8", guard.Proven, false},
		{"198.51.100.200", "a bot", guard.Proven, false}, {"203.0.113.5", "", guard.Proven, false},
		{"192.0.2.1", "curl/8", guard.Claimed, false}, {"198.51.100.7", "", guard.NoAddr, false}, {"192.0.2.1", "", guard.Proven, true},
	} {
		for _, path := range []string{"/", "/a", "/login", "/login/x", "/b", "/.env"} {
			for _, how := range []struct {
				method string
				view   bool
			}{{"GET", true}, {"GET", false}, {"POST", false}} {
				samples = append(samples, sample{method: how.method, path: path, agent: who.agent, view: how.view, port: who.port, addr: addr(who.addr), class: who.class})
			}
		}
	}
	floods := []sample{{method: "POST", path: "/", addr: addr("198.51.100.7"), class: guard.Proven},
		{method: "GET", path: "/login", addr: addr("203.0.113.5"), class: guard.Proven},
		{method: "GET", path: "/", passed: true, addr: addr("198.51.100.9"), class: guard.Proven}}

	w := &world{now: now, state: guard.New()}
	w.state.SetData(data)
	limited := func(all, own edgepolicy.Policy) bool {
		return own.VisitorPerMin != 0 || own.AppPerMin != 0 || own.AttackUntil != 0 ||
			slices.ContainsFunc(slices.Concat(all.Rules, own.Rules), func(r edgepolicy.Rule) bool { return r.Action == edgepolicy.ActionLimit })
	}
	limitsDiffer := func(a, b edgepolicy.Policy) bool {
		of := func(p edgepolicy.Policy) string {
			var limits []edgepolicy.Rule
			for _, r := range p.Rules {
				if r.Action == edgepolicy.ActionLimit {
					limits = append(limits, r)
				}
			}
			return fmt.Sprint(p.VisitorPerMin, p.VisitorBurst, p.AppPerMin, p.AttackUntil, p.BrowserCheck, limits)
		}
		return of(a) != of(b)
	}
	looser, harmless := 0, 0
	for pair := range 1500 {
		var all, own edgepolicy.Policy
		for i := range rng.IntN(3) {
			all.Rules = append(all.Rules, rule(int64(1+i), true))
		}
		for i := range rng.IntN(4) {
			own.Rules = append(own.Rules, rule(int64(10+i), false))
		}
		for range rng.IntN(5) {
			setting(&own)
		}
		forAll := maybe(3)
		old, others := own, all.Rules
		if forAll {
			old, others = all, nil
		}
		changed := change(old, forAll)
		newAll, newOwn := all, changed
		if forAll {
			newAll, newOwn = changed, own
		}
		view := func(p edgepolicy.Policy) shield.Settings {
			return shield.Settings{Guard: shield.GuardView{Policy: &p, Now: now, Others: others}}
		}
		if shield.Classify(view(old), view(changed)).Weakens {
			continue
		}
		harmless++
		w.state.Changed(0, nil)
		if pair%200 == 0 { // what is counted per service does not pile up
			w.state = guard.New()
			w.state.SetData(data)
		}
		a, o, na, no := guard.Compile(&all), guard.Compile(&own), guard.Compile(&newAll), guard.Compile(&newOwn)
		worse := ""
		instants := []int64{now + 1}
		if slices.ContainsFunc(slices.Concat(all.Rules, own.Rules, changed.Rules), func(r edgepolicy.Rule) bool { return r.Until > now }) {
			instants = append(instants, now+150, now+300)
		}
		// A visitor is new for every question; where nothing is counted, one app serves.
		counted := limited(all, own) || limited(newAll, newOwn)
		service := func() int64 {
			if counted {
				w.next++
				return w.next
			}
			return 1
		}
		for _, at := range instants {
			for _, q := range samples {
				if !w.ask(a, o, &own, q, service(), time.Unix(at, 0)) && w.ask(na, no, &newOwn, q, service(), time.Unix(at, 0)) {
					worse = fmt.Sprintf("%+v at +%d", q, at-now)
				}
			}
		}
		if worse == "" && (limited(all, own) || limited(newAll, newOwn)) && limitsDiffer(old, changed) {
			for _, q := range floods {
				if was, is := w.flood(a, o, &own, q), w.flood(na, no, &newOwn, q); is > was {
					worse = fmt.Sprintf("%+v: %d of 200 passed, before %d", q, is, was)
				}
			}
		}
		if worse != "" {
			looser++
			if looser < 4 {
				t.Errorf("admitted more, pair %d, all apps %v: %s\nall %+v\nown %+v\nnew %+v", pair, forAll, worse, all, own, changed)
			}
		}
	}
	if looser > 0 {
		t.Errorf("%d pairs in all", looser)
	}
	if harmless < 200 {
		t.Errorf("only %d harmless pairs were tried", harmless)
	}
}
