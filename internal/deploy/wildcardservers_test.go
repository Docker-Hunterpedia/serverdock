package deploy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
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
	if err != nil || !strings.Contains(out.(DomainChangeOut).Notice, "A wildcard on this server was not updated yet") {
		t.Errorf("%+v %v", out, err)
	}
}

// A list with no room for the block rows is refused with its reason, never sent without them.
func TestNoRoomForBlockRowsIsAnError(t *testing.T) {
	g := newDomRig(t)
	wildcardRow(t, g, "*.example.com")
	mustExec(t, g.st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('web1', 'pending', 'x', 'x')`)
	mustExec(t, g.st, `INSERT INTO projects(id, name, server_name, created_at) VALUES (9, 'far', 'web1', 'x')`)
	far := addServiceTo(t, g.st, 9, "app")
	for i := range 200 {
		mustExec(t, g.st, `INSERT INTO domains(name, kind, service_id, created_at) VALUES (?, 'app', ?, 'x')`, fmt.Sprintf("n%d.example.com", i), far)
	}
	_, err := g.routes.dom.build(context.Background(), g.routes, false)
	if !errors.Is(err, errTooManyNames) {
		t.Fatalf("%v", err)
	}
}
