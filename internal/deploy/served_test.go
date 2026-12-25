package deploy

import (
	"context"
	"slices"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Plan 0045, B4: a preview's name that a stored wildcard serves is a route and nothing of the
// certificate machinery, in all six places of plan 0041.
func TestServedNamesAreOutOfTheCertificateMachinery(t *testing.T) {
	g := wildRig(t)
	ctx := context.Background()
	g.add("own.example.org")
	g.add("pr.example.com")
	mustExec(t, g.st, `UPDATE domains SET served_by_id = (SELECT id FROM domains WHERE name = '*.example.com') WHERE name = 'pr.example.com'`)

	_, p := built(t, g.domRig)
	if got := p.autoNames(); slices.Contains(got, "pr.example.com") || !slices.Contains(got, "own.example.org") {
		t.Errorf("budget: %v", got)
	}
	var tls proxyspec.TLSPart
	for _, s := range p.specs {
		d, ok := agentops.DomainFromSpec(s, nil)
		if !ok {
			t.Fatal(s)
		}
		tls.Domains = append(tls.Domains, d)
	}
	if !slices.ContainsFunc(tls.Domains, func(d proxyspec.Domain) bool { return d.Host == "pr.example.com" && !d.Block }) {
		t.Errorf("no route: %+v", tls.Domains)
	}
	if prod, test, _ := tls.Automated(nil); slices.Contains(append(prod, test...), "pr.example.com") {
		t.Errorf("automate: %v %v", prod, test)
	}
	d := &svcDeps{DomainStore: g.ds}
	if got, err := d.eligibleNames(ctx); err != nil || slices.Contains(got, "pr.example.com") {
		t.Errorf("eligible: %v %v", got, err)
	}
	mustExec(t, g.st, `UPDATE domains SET cert_fail_times = '["2026-12-02T11:50:00Z","2026-12-02T11:51:00Z","2026-12-02T11:52:00Z","2026-12-02T11:53:00Z","2026-12-02T11:54:00Z"]'`)
	if got, err := g.ds.PauseEligible(ctx, map[string]bool{}); err != nil || slices.Contains(got, "pr.example.com") {
		t.Errorf("pause: %v %v", got, err)
	}
	certs, err := g.routes.CertExpiries(ctx, g.st, g.ds, nil)
	if err != nil || slices.ContainsFunc(certs, func(c CertExpiry) bool { return c.Domain == "pr.example.com" }) {
		t.Errorf("expiries: %+v %v", certs, err)
	}
	// The page shows the wildcard's state as the name's own.
	all := g.must(domReadTok, "domains.list", DomainListIn{}).(DomainsOut).Domains
	of := func(name string) DomainOut {
		return all[slices.IndexFunc(all, func(o DomainOut) bool { return o.Name == name })]
	}
	// Removing the wildcard would give this many names a certificate of their own (L4).
	if got := of("*.example.com").Serves; got != 1 || of("own.example.org").Serves != 0 {
		t.Error("serves: ", got)
	}
	if w, pr := of("*.example.com"), of("pr.example.com"); pr.State != w.State || pr.Message == nil || pr.Message.Heading == "" {
		t.Errorf("page: %+v, the wildcard %+v", pr, w)
	}
	// A wildcard removed between the two reads fails no list: the name waits (systems L2), and
	// the wildcard is looked up once per list (L1).
	seen := map[string]DomainOut{}
	for _, name := range []string{"a.gone.example", "b.gone.example"} {
		o := DomainOut{Name: name}
		if err := d.asWildcard(ctx, &o, seen); err != nil || o.Message == nil || o.State == "secure" || len(seen) != 1 {
			t.Fatal(o, err, len(seen))
		}
	}
}
