package deploy

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// Plan 0041: a proxy_apply that was lost leaves the proxy as it was, so the name is not reported
// as served, and the next apply carries it.
func TestALostApplyIsNotReportedAsServedAndIsSentAgain(t *testing.T) {
	g := newDomRig(t)
	g.px.failWith = errors.New("the connection was lost")
	out := g.add("shop.example.com")
	if out.Applied || g.routes.DomainStatus().Applied["shop.example.com"] {
		t.Fatalf("reported as served: %+v", out)
	}
	g.px.failWith = nil
	before := len(g.px.calls())
	if err := g.routes.RefreshNoRetry(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(g.px.calls()) != before+1 || !slices.Contains(hostsOf(lastArgs(t, g)), "shop.example.com") || !g.routes.DomainStatus().Applied["shop.example.com"] {
		t.Errorf("not repaired: %d calls, %+v", len(g.px.calls())-before, g.routes.DomainStatus())
	}
}
