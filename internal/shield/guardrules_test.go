package shield_test

import (
	"math/rand/v2"
	"net/netip"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/guard"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
)

// No change that lets the real guard admit a request it refused is classed as harmless:
// random lists for an app and for all apps, one of the two changed.
func TestNoLooseningIsHarmless(t *testing.T) {
	now := time.Now().Unix()
	cidrs := []string{"198.51.100.0/24", "198.51.100.0/25", "198.51.100.128/25", "198.51.100.7/32", "203.0.113.0/24", "0.0.0.0/0"}
	addrs := []string{"198.51.100.7", "198.51.100.9", "198.51.100.200", "203.0.113.5", "192.0.2.1"}
	rng := rand.New(rand.NewPCG(1, 2))
	pick := func(l []string) []string {
		out := []string{l[rng.IntN(len(l))]}
		if rng.IntN(3) == 0 {
			out = append(out, l[rng.IntN(len(l))])
		}
		return out
	}
	rule := func(id int64) edgepolicy.Rule {
		actions := []string{"allow", "block", "check", "only"}
		if id < 10 { // the rules for all apps have no "only these"
			actions = actions[:3]
		}
		r := edgepolicy.Rule{ID: id, Name: "r", Action: actions[rng.IntN(len(actions))]}
		if rng.IntN(4) == 0 {
			r.State = edgepolicy.ModeWatch
		}
		r.Until = []int64{0, 0, 0, now - 100, now + 100, now + 200}[rng.IntN(6)]
		switch {
		case r.Action == "only":
			r.Match.CIDRs = pick(cidrs)
		case r.Action == "check" || rng.IntN(3) == 0:
			r.Match.Paths = pick([]string{"/a", "/a/b", "/b"})
			if r.Action != "check" && rng.IntN(2) == 0 {
				r.Match.CIDRs = pick(cidrs)
			}
		default:
			r.Match.CIDRs = pick(cidrs)
		}
		return r
	}
	list := func(from int64) (out []edgepolicy.Rule) {
		for i := range rng.IntN(4) {
			out = append(out, rule(from+int64(i)))
		}
		return out
	}
	change := func(old []edgepolicy.Rule, from int64) []edgepolicy.Rule {
		n := append([]edgepolicy.Rule(nil), old...)
		switch {
		case len(n) == 0 || rng.IntN(4) == 0:
			return append(n, rule(from+8))
		case rng.IntN(3) == 0:
			i := rng.IntN(len(n))
			return append(n[:i], n[i+1:]...)
		}
		i := rng.IntN(len(n))
		r := rule(n[i].ID)
		switch rng.IntN(4) {
		case 0:
			n[i].Until = r.Until
		case 1:
			n[i].State = r.State
		case 2:
			n[i].Match = r.Match
			if n[i].Action != r.Action {
				n[i] = r
			}
		default:
			n[i] = r
		}
		return n
	}
	s := guard.New()
	admits := func(all, own *guard.Set, addr, path string, at int64) (bool, bool) {
		v := s.Before(all, own, &guard.Request{Service: 1, Domain: "a.example.com", Method: "GET", Path: path, RawPath: path,
			Addr: netip.MustParseAddr(addr), Class: guard.Proven, Now: time.Unix(at, 0)})
		return v.Status == 0 && !v.Check, v.Allowed
	}
	compile := func(r []edgepolicy.Rule) *guard.Set { return guard.Compile(&edgepolicy.Policy{Rules: r}) }
	looser := 0
	for range 40000 {
		all, own := list(1), list(10)
		scopeAll := rng.IntN(2) == 0
		old, others, from := own, all, int64(10)
		if scopeAll {
			old, others, from = all, nil, 1
		}
		n := change(old, from)
		newAll, newOwn := all, n
		if scopeAll {
			newAll, newOwn = n, own
		}
		view := func(r []edgepolicy.Rule) shield.Settings {
			return shield.Settings{Guard: shield.GuardView{Policy: &edgepolicy.Policy{Rules: r}, Now: now, Others: others}}
		}
		if shield.Classify(view(old), view(n)).Weakens {
			continue
		}
		a, o, na, no := compile(all), compile(own), compile(newAll), compile(newOwn)
		for _, at := range []int64{now + 1, now + 150, now + 300} {
			for _, addr := range addrs {
				for _, path := range []string{"/", "/a", "/a/b", "/b"} {
					was, wasAllowed := admits(a, o, addr, path, at)
					is, isAllowed := admits(na, no, addr, path, at)
					if !was && is || !wasAllowed && isAllowed {
						looser++
						if looser < 4 {
							t.Errorf("all apps %v: %s %s at +%d admitted more\nall %+v\nown %+v\nnew %+v", scopeAll, addr, path, at-now, all, own, n)
						}
					}
				}
			}
		}
	}
	if looser > 0 {
		t.Errorf("%d in all", looser)
	}
}
