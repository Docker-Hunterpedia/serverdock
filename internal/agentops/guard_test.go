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

// An agent without a guard refuses an app that is to be protected, instead of serving it open.
func TestAGuardedAppNeedsAGuard(t *testing.T) {
	for name, d := range map[string]DomainSpec{
		"guard":  {Host: "a.example.com", Page: PageNotRunning, Guard: 7},
		"closed": {Host: "a.example.com", Page: PageNotRunning, Closed: true},
	} {
		px := &fakeApplier{}
		rg := remoteProxyRig(t, px, nil)
		if _, err := rg.cl.ProxyApplyArgs(ctx5(t), ApplyArgs{Domains: []DomainSpec{d}}); err == nil || !strings.Contains(err.Error(), "update its agent") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if !(ApplyArgs{Routes: []Route{{Port: 8080, Closed: true}}}).guarded() || (ApplyArgs{Routes: []Route{{Port: 8080}}}).guarded() {
		t.Error("a public port counts as a domain does")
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
