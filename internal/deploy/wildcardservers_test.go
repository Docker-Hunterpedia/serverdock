package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// blocked reports whether a list holds name as a block row.
func blocked(specs []agentops.DomainSpec, name string) bool {
	return slices.ContainsFunc(specs, func(s agentops.DomainSpec) bool { return s.Host == name && s.Block })
}

func (g *remoteDomRig) web1List() []agentops.DomainSpec {
	g.box.mu.Lock()
	defer g.box.mu.Unlock()
	if len(g.box.applies) == 0 {
		return nil
	}
	return g.box.applies[len(g.box.applies)-1].Domains
}

func (g *remoteDomRig) wildcardOn(t *testing.T, svc int64) {
	t.Helper()
	mustExec(t, g.DB, `INSERT INTO domains(name, kind, service_id, cert_source, created_at) VALUES ('*.example.com', 'app', ?, 'upload', 'x')`, svc)
}

// Plan 0041: a name of an app on this server, under a wildcard on web1, is a block row there:
// web1 is sent its list again, and its wildcard's app never gets the visitors or their cookies.
func TestAnotherServersWildcardKeepsFromThisServersNames(t *testing.T) {
	g := newRemoteDomRig(t)
	g.wildcardOn(t, g.svc)
	g.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapDNS01} // only such an agent has wildcards
	g.start(t, "web1")
	if _, err := g.call("domains.add", DomainAddIn{Service: "p/web", Name: "shop.example.com"}); err != nil {
		t.Fatal(err)
	}
	list := g.web1List()
	if !blocked(list, "shop.example.com") {
		t.Fatalf("web1 got %+v", list)
	}
	// What web1 got, through a real proxy (its upload is not sent to an enrolled server, so
	// the wildcard is put back here).
	list = slices.DeleteFunc(slices.Clone(list), func(s agentops.DomainSpec) bool { return s.Host == "*.example.com" })
	list = append(list, agentops.DomainSpec{Host: "*.example.com", Page: agentops.PageNotRunning})
	get, seen := realProxy(t, agentops.ApplyArgs{Domains: list})
	if code := get("shop.example.com"); code != 503 {
		t.Errorf("shop: %d", code)
	}
	if code := get("other.example.com"); code != 200 {
		t.Errorf("the wildcard: %d", code)
	}
	if got := seen(); !slices.Equal(got, []string{"other.example.com session=secret"}) {
		t.Errorf("web1's app saw %v", got)
	}
	// The name goes again: web1's list follows.
	if _, err := g.call("domains.remove", DomainRefIn{Name: "shop.example.com"}); err != nil {
		t.Fatal(err)
	}
	if blocked(g.web1List(), "shop.example.com") {
		t.Error("the block stayed")
	}
}

// The other direction: the wildcard is on this server, the name on web1.
func TestThisServersWildcardKeepsFromAnotherServersNames(t *testing.T) {
	g := newRemoteDomRig(t)
	g.wildcardOn(t, g.lsvc)
	g.start(t, "web1")
	for _, name := range []string{"shop.example.com", "a.b.example.com", "shop.example.org"} {
		if _, err := g.call("domains.add", DomainAddIn{Service: "shop/api", Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	calls := g.local.calls()
	if len(calls) == 0 {
		t.Fatal("this server was not sent its list again")
	}
	list := calls[len(calls)-1].Domains
	if !blocked(list, "shop.example.com") || blocked(list, "a.b.example.com") || blocked(list, "shop.example.org") {
		t.Errorf("this server got %+v", list)
	}
	// It could not be sent: the answer says so.
	g.local.failWith = errors.New("lost")
	out, err := g.call("domains.add", DomainAddIn{Service: "shop/api", Name: "cart.example.com"})
	if err != nil || !strings.Contains(out.(DomainChangeOut).Notice, "The wildcard on this server has not taken this change yet") {
		t.Errorf("%+v %v", out, err)
	}
}

// Plan 0041: only the server whose wildcard covers a changed name is contacted, and only a new
// name it did not take is said. web1 is away throughout.
func TestOnlyACoveringWildcardIsContactedAndOnlyANewNameIsSaid(t *testing.T) {
	g := newRemoteDomRig(t)
	g.wildcardOn(t, g.svc)
	change := func(action string, in any) string {
		t.Helper()
		out, err := g.call(action, in)
		if err != nil {
			t.Fatal(err)
		}
		return out.(DomainChangeOut).Notice
	}
	if n := change("domains.add", DomainAddIn{Service: "p/web", Name: "shop.example.org"}); strings.Contains(n, "wildcard") {
		t.Errorf("an unrelated name: %q", n)
	}
	if n := change("domains.add", DomainAddIn{Service: "p/web", Name: "shop.example.com"}); !strings.Contains(n, "Use Check now on web1.") {
		t.Errorf("a covered name: %q", n)
	}
	if n := change("domains.remove", DomainRefIn{Name: "shop.example.com"}); strings.Contains(n, "wildcard") {
		t.Errorf("a removal: %q", n)
	}
}

// A sync past its apply sends the list again before it is done, and says when that fails.
func TestASyncPastItsApplyTakesTheLaterNames(t *testing.T) {
	for _, fails := range []bool{false, true} {
		g := newRemoteDomRig(t)
		g.wildcardOn(t, g.svc)
		g.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapDNS01}
		sent := 0
		g.box.extra = map[string]agent.Handler{agent.OpProxyApply: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			var a agentops.ApplyArgs
			_ = json.Unmarshal(raw, &a)
			g.box.mu.Lock()
			g.box.applies = append(g.box.applies, a)
			sent++
			n := sent
			g.box.mu.Unlock()
			if n == 1 { // a name is added on this server while the sync is in its apply
				mustExec(t, g.DB, `INSERT INTO domains(name, kind, service_id, created_at) VALUES ('late.example.com', 'app', ?, 'x')`, g.lsvc)
			} else if fails {
				return nil, &agent.OpError{Code: agent.CodeInvalid, Msg: "no"}
			}
			return agentops.ApplyResult{Applied: true}, nil
		}}
		g.start(t, "web1")
		if !blocked(g.web1List(), "late.example.com") {
			t.Errorf("web1 got %+v", g.web1List())
		}
		st, _ := g.ss.Status("web1")
		if fails != strings.Contains(st.Reason, "the latest routes could not be applied") {
			t.Errorf("fails %v: %q", fails, st.Reason)
		}
	}
}

// With no room for the block rows the wildcard is switched off, with its reason, and every other
// name is still served: deploys go on.
func TestNoRoomForBlockRowsSwitchesTheWildcardOff(t *testing.T) {
	g := newDomRig(t)
	wildcardRow(t, g, "*.example.com")
	mustExec(t, g.st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('web1', 'pending', 'x', 'x')`)
	mustExec(t, g.st, `INSERT INTO projects(id, name, server_name, created_at) VALUES (9, 'far', 'web1', 'x')`)
	far := addServiceTo(t, g.st, 9, "app")
	for i := range 200 {
		mustExec(t, g.st, `INSERT INTO domains(name, kind, service_id, created_at) VALUES (?, 'app', ?, 'x')`, fmt.Sprintf("n%d.example.com", i), far)
	}
	reason := func() (got string) {
		if err := g.st.R.QueryRow(`SELECT COALESCE(route_error, '') FROM domains WHERE name = '*.example.com'`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	for range 2 {
		if got, _ := built(t, g); len(got) != 0 {
			t.Fatalf("%v", got)
		}
		if reason() != routeErrWildcardFull {
			t.Fatalf("%q", reason())
		}
		out := g.must(domReadTok, "domains.list", struct{}{}).(DomainsOut)
		i := slices.IndexFunc(out.Domains, func(o DomainOut) bool { return o.Name == "*.example.com" })
		if i < 0 || out.Domains[i].State != domains.StateNeedsAction || out.Domains[i].Message == nil || out.Domains[i].Message.Happened != routeErrWildcardFull {
			t.Fatalf("%+v", out.Domains)
		}
	}
	mustExec(t, g.st, `DELETE FROM domains WHERE service_id = ?`, far)
	if got, _ := built(t, g); !slices.Equal(got, []string{"*.example.com"}) || reason() != "" {
		t.Errorf("%v %q", got, reason())
	}
}
