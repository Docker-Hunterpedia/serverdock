package deploy

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// poolProxy is a proxy that takes the full request, and keeps the pools of each.
type poolProxy struct {
	*fakeProxy
	last    []agentops.ApplyArgs
	leftOut int // what the agent says it left out of the pools
}

func (p *poolProxy) ProxyApplyArgs(ctx context.Context, a agentops.ApplyArgs) (agentops.ApplyResult, error) {
	res, err := p.fakeProxy.ProxyApply(ctx, a.Routes, a.RetryFailed)
	res.LeftOut = p.leftOut
	if err == nil {
		p.mu.Lock()
		p.last = append(p.last, a)
		p.mu.Unlock()
	}
	return res, err
}

func (p *poolProxy) ProxyApply(ctx context.Context, routes []agentops.Route, retry bool) (agentops.ApplyResult, error) {
	return p.ProxyApplyArgs(ctx, agentops.ApplyArgs{Routes: routes, RetryFailed: retry})
}

// sentRoute is the route of the last request as "upstream [pool]".
func sentRoute(a agentops.ApplyArgs) string {
	if len(a.Routes) == 0 {
		return ""
	}
	r := a.Routes[0]
	out := r.Upstream + r.Page
	if r.Pool != nil {
		out += " [" + strings.Join(a.Pools[*r.Pool], " ") + "]"
	}
	return out
}

func newPoolRig(t *testing.T) (*rrig, *poolProxy) {
	t.Helper()
	g := newRRig(t)
	p := &poolProxy{fakeProxy: g.px}
	g.routes.px = p
	return g, p
}

func (p *poolProxy) newest() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return sentRoute(p.last[len(p.last)-1])
}

func TestTheRouteOfSeveralCopiesHasAPoolOfTheOnesThatRun(t *testing.T) {
	g, p := newPoolRig(t)
	_, ids := g.liveFour(g.svc)
	g.expose(g.svc, 9000)
	if got := p.newest(); got != "10.250.0.2:8080 [10.250.0.2:8080 10.250.0.3:8080 10.250.0.4:8080]" {
		t.Fatal(got) // the worker (.5) receives no visitors
	}
	ctx := context.Background()
	stop := func(i int, state string) {
		t.Helper()
		c, _ := g.routes.State().Get(ids[i])
		c.State = state
		if err := g.routes.SetContainer(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	stop(0, "exited")
	if got := p.newest(); got != "10.250.0.3:8080 [10.250.0.3:8080 10.250.0.4:8080]" {
		t.Fatal(got)
	}
	stop(1, StateRestarting)
	if got := p.newest(); got != "10.250.0.4:8080" {
		t.Fatal(got)
	}
	stop(2, "exited")
	if got := p.newest(); got != "10.250.0.3:8080" { // the only one left, restarting
		t.Fatal(got)
	}
	stop(1, "exited")
	if got := p.newest(); got != agentops.PageNotRunning {
		t.Fatal(got)
	}
}

func TestOneCopyOfTheAppSendsNoPool(t *testing.T) {
	g, p := newPoolRig(t)
	g.live(g.svc, 1, "10.250.0.2")
	g.expose(g.svc, 9000)
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, a := range p.last {
		if len(a.Pools) != 0 || len(a.Routes) > 0 && a.Routes[0].Pool != nil {
			t.Fatal(a)
		}
	}
	if len(p.last) == 0 {
		t.Fatal("nothing was sent")
	}
}

// A deploy switches the whole pool at once: every list sent holds either the old copies or the
// new ones, never a mix or none.
func TestASwitchMovesThePoolAtOnce(t *testing.T) {
	g, p := newPoolRig(t)
	g.liveFour(g.svc)
	g.expose(g.svc, 9000)
	g.start(false)
	d, job := g.deploy(g.svc, web3)
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatal(s, g.row(d))
	}
	old := "10.250.0.2:8080 [10.250.0.2:8080 10.250.0.3:8080 10.250.0.4:8080]"
	next := "10.250.0.6:8080 [10.250.0.6:8080 10.250.0.7:8080 10.250.0.8:8080]"
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, a := range p.last {
		if s := sentRoute(a); s != "" && s != old && s != next {
			t.Error("sent", s)
		}
	}
	if sentRoute(p.last[len(p.last)-1]) != next {
		t.Error("ended with", sentRoute(p.last[len(p.last)-1]))
	}
}

func TestAnOlderAgentGetsNoPoolAndAClosedRouteNone(t *testing.T) {
	zero := 0
	a := agentops.ApplyArgs{Pools: [][]string{{"10.0.0.2:80", "10.0.0.3:80"}},
		Routes:  []agentops.Route{{Port: 1, Upstream: "10.0.0.2:80", Pool: &zero}, {Port: 2, Page: agentops.PageNotRunning, Pool: &zero}},
		Domains: []agentops.DomainSpec{{Host: "a.example.com", Upstream: "10.0.0.2:80", Pool: &zero}, {Host: "b.example.com", Pool: &zero}}}
	got := dropStrayPools(a)
	if got.Routes[0].Pool == nil || got.Routes[1].Pool != nil || got.Domains[0].Pool == nil || got.Domains[1].Pool != nil {
		t.Fatal(got)
	}
	got = withoutPools(a)
	if got.Pools != nil || got.Routes[0].Pool != nil || got.Domains[0].Pool != nil || got.Routes[0].Upstream != "10.0.0.2:80" {
		t.Fatal(got)
	}
	if a.Routes[0].Pool == nil || a.Domains[0].Pool == nil {
		t.Fatal("the request that was passed in was changed")
	}
}

// An agent that left a copy out of a pool is sent the list again with the next apply, also when
// nothing about the list changed here.
func TestAListWithACopyLeftOutIsSentAgain(t *testing.T) {
	g, px := newPoolRig(t)
	g.liveFour(g.svc)
	g.expose(g.svc, 9000)
	apply := func() int {
		if err := g.routes.ApplyRoutesNoRetry(context.Background(), func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		px.mu.Lock()
		defer px.mu.Unlock()
		return len(px.last)
	}
	first := apply()
	if second := apply(); second != first {
		t.Fatal("an unchanged list was sent again", first, second)
	}
	px.leftOut = 1
	g.routes.ForgetApplied(context.Background())
	a := apply()
	if b := apply(); b != a+1 {
		t.Error("not sent again after a copy was left out", a, b)
	}
}

// A copy is put back even when the route lock cannot be had: the mark goes first, and the next
// apply has the copy again.
func TestARestedCopyIsNeverLeftOut(t *testing.T) {
	g, p := newPoolRig(t)
	g.liveFour(g.svc)
	g.expose(g.svc, 9000)
	ctx := context.Background()
	if err := g.routes.Rest(ctx, g.svc, "10.250.0.3"); err != nil || strings.Contains(p.newest(), "10.250.0.3") {
		t.Fatal(err, p.newest())
	}
	if err := g.routes.acquire(ctx); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	if err := g.routes.Rest(short, g.svc, ""); err == nil {
		t.Fatal("applied without the route lock")
	}
	g.routes.release()
	if err := g.routes.ApplyRoutes(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.newest(), "10.250.0.3") {
		t.Fatal("still left out:", p.newest())
	}
}
