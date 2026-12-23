package agentops

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

type fakeGuard struct{ own map[string]agent.Handler }

func (fakeGuard) Load(context.Context)                 {}
func (g fakeGuard) Handlers() map[string]agent.Handler { return g.own }
func (fakeGuard) Close()                               {}

// Plan 0040: the guard ops and guard/1 come only with a guard, and every guard op is served.
func TestGuardOpsAndCapabilityOnlyWithAGuard(t *testing.T) {
	g := fakeGuard{own: map[string]agent.Handler{}}
	for _, op := range guardOps {
		g.own[op] = func(context.Context, json.RawMessage, *agent.Out) (any, error) { return Empty{}, nil }
	}
	for _, guard := range []Guard{nil, g} {
		rg := newRigMode(t, agent.ModeEnrolled, func(d *Deps) {
			d.Remote, d.Proxy, d.Guard, d.Version = true, &fakeApplier{}, guard, "9.9.9"
			d.ProxyFacts = ProxyFacts{On: true, HTTP: ":80", HTTPS: ":443"}
		})
		infoDocker(rg.fd)
		if got := slices.Contains(caps(t, rg), agent.CapGuard); got != (guard != nil) {
			t.Errorf("guard %v: guard/1 listed %v", guard != nil, got)
		}
		for _, op := range guardOps {
			if _, err := rg.rawCall(op, map[string]any{}); (err == nil) != (guard != nil) {
				t.Errorf("guard %v: %s: %v", guard != nil, op, err)
			}
		}
	}
}

// Plan 0040: a domain keeps guard and closed through the one conversion.
func TestADomainKeepsItsGuard(t *testing.T) {
	d, ok := DomainFromSpec(DomainSpec{Host: "a.example.com", Page: PageNotRunning, Guard: 7, Closed: true}, nil)
	if !ok || d.Guard != 7 || !d.Closed {
		t.Errorf("%+v %v", d, ok)
	}
}

// An app that is to be protected is refused where nothing can protect it, instead of being
// served open; a value that makes no sense is refused everywhere.
func TestAGuardedAppNeedsAGuard(t *testing.T) {
	put := func(context.Context, json.RawMessage, *agent.Out) (any, error) { return Empty{}, nil }
	full := fakeGuard{own: map[string]agent.Handler{agent.OpGuardPut: put}}
	for _, c := range []struct {
		name   string
		guard  Guard
		id     int64
		closed bool
		want   string
	}{
		{"no guard", nil, 7, false, "update its agent"},
		{"no guard, closed", nil, 7, true, "update its agent"},
		{"a guard without its op", fakeGuard{own: map[string]agent.Handler{}}, 7, true, "update its agent"},
		{"closed without a number", full, 0, true, "needs its number"},
		{"negative", full, -1, false, "not valid"},
		{"too large", full, maxGuard + 1, false, "not valid"},
		{"protected", full, 7, true, ""},
		{"plain", nil, 0, false, ""},
	} {
		rg := newRigMode(t, agent.ModeEnrolled, func(d *Deps) { d.Remote, d.Proxy, d.Guard = true, &fakeDesired{}, c.guard })
		_, err := rg.cl.ProxyApplyArgs(ctx5(t), ApplyArgs{Domains: []DomainSpec{{Host: "a.example.com", Page: PageNotRunning, Guard: c.id, Closed: c.closed}}})
		if (c.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	// The same for a public port, which only this server has.
	h := &handlers{Deps: Deps{}}
	if _, err := h.appRoutes(ApplyArgs{Routes: []Route{{Port: 8080, Page: PageNotRunning, Guard: 7}}}); err == nil || !strings.Contains(err.Error(), "update its agent") {
		t.Errorf("a public port: %v", err)
	}
}

func TestGuardCallTakesOnlyGuardOps(t *testing.T) {
	g := fakeGuard{own: map[string]agent.Handler{agent.OpGuardRead: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
		return map[string]int{"n": 3}, nil
	}}}
	rg := newRigMode(t, agent.ModeEnrolled, func(d *Deps) { d.Remote, d.Proxy, d.Guard = true, &fakeApplier{}, g })
	var got struct {
		N int `json:"n"`
	}
	if err := rg.cl.GuardCall(ctx5(t), agent.OpGuardRead, Empty{}, &got); err != nil || got.N != 3 {
		t.Errorf("%+v %v", got, err)
	}
	if err := rg.cl.GuardCall(ctx5(t), agent.OpContainerList, Empty{}, &got); err == nil || !strings.Contains(err.Error(), "not a guard op") {
		t.Errorf("another op: %v", err)
	}
}
