package agentops

import (
	"context"
	"encoding/json"
	"slices"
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
