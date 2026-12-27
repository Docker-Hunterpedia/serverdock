package deploy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare/cftest"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

const (
	checkName = "_acme-challenge.example.com"
	valueOne  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	valueTwo  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// wildRig has a stored zone example.com and the wildcard under it.
func wildRig(t *testing.T) *dnsRig {
	t.Helper()
	x := newDNSRig(t)
	if _, err := x.set("example.com", zoneToken); err != nil {
		t.Fatal(err)
	}
	x.must(x.user(true), "domains.add", DomainAddIn{Service: "p/web", Name: "*.example.com"})
	return x
}

func (x *dnsRig) txt() []string {
	var out []string
	for _, r := range x.cf.Records("z1") {
		if r.Type == "TXT" {
			out = append(out, r.Name+"="+cloudflare.UnquoteTXT(r.Content))
		}
	}
	slices.Sort(out)
	return out
}

// Plan 0041: a wildcard is added by a person with a fresh second factor, gets its certificate
// by DNS-01 in the stored zone, or an uploaded one; nothing is stored on a refusal.
func TestAddingAWildcard(t *testing.T) {
	x := newDNSRig(t)
	in := DomainAddIn{Service: "p/web", Name: "*.example.com"}
	refused := func(what string, a actions.Actor, in DomainAddIn, want string) {
		t.Helper()
		if _, err := x.invoke(a, "domains.add", in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", what, err)
		}
		if _, err := x.ds.Get(context.Background(), "*.example.com"); !errors.Is(err, domainstore.ErrNotFound) {
			t.Fatalf("%s: stored (%v)", what, err)
		}
	}
	refused("no zone", x.user(true), in, "stored Cloudflare zone")
	if _, err := x.set("example.com", zoneToken); err != nil {
		t.Fatal(err)
	}
	refused("a token", domAdmin, in, "signed-in session")
	refused("an ended sign-in", x.user(false), in, "a signed-in session is required")
	mustExec(t, x.st, `INSERT INTO meta(key, value) VALUES ('cloudflare_hold', '2026-01-01T00:00:00Z')`)
	refused("the hold", x.user(true), in, "restored from a backup")
	mustExec(t, x.st, `DELETE FROM meta WHERE key = 'cloudflare_hold'`)
	mustExec(t, x.st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('web1', 'pending', 'x', 'x')`)
	mustExec(t, x.st, `INSERT INTO projects(id, name, server_name, created_at) VALUES (9, 'far', 'web1', 'x')`)
	addServiceTo(t, x.st, 9, "app")
	mustExec(t, x.st, `UPDATE services SET container_port = 80 WHERE project_id = 9`)
	refused("another server", x.user(true), DomainAddIn{Service: "far/app", Name: "*.example.com"}, "not available here")

	out := x.must(x.user(true), "domains.add", in).(DomainChangeOut)
	d, err := x.ds.Get(context.Background(), "*.example.com")
	if err != nil || d.Challenge != "dns" || x.count(`SELECT count(*) FROM domains WHERE name = '*.example.com' AND zone_id IS NOT NULL`) != 1 {
		t.Fatalf("%+v %v %+v", d, err, out)
	}
	sent := x.px.calls()
	if last := sent[len(sent)-1].Domains; !slices.ContainsFunc(last, func(s agentops.DomainSpec) bool {
		return s.Host == "*.example.com" && s.Challenge == proxyspec.ChallengeDNS
	}) {
		t.Errorf("sent %+v", last)
	}
	// An uploaded wildcard switched to automatic takes the zone with it.
	mustExec(t, x.st, `UPDATE domains SET cert_source = 'upload', challenge = 'http', zone_id = NULL WHERE name = '*.example.com'`)
	x.must(x.user(true), "domains.use_automatic", DomainRefIn{Name: "*.example.com"})
	if d, err := x.ds.Get(context.Background(), "*.example.com"); err != nil || d.Challenge != "dns" || d.CertSource != "acme" {
		t.Errorf("%+v %v", d, err)
	}
}

// Only this install's own TXT records are made and removed, for names that ask for them, and
// never under the hold.
func TestDNSCheckRecords(t *testing.T) {
	x := wildRig(t)
	ctx := context.Background()
	foreign := x.cf.Put("z1", cloudflare.Record{Type: "TXT", Name: checkName, Content: `"` + valueTwo + `x"`})
	for range 2 { // again is fine
		if err := x.dns.PresentTXT(ctx, checkName, valueOne); err != nil {
			t.Fatal(err)
		}
	}
	// A wildcard and its base need two values under one name.
	if err := x.dns.PresentTXT(ctx, checkName, valueTwo); err != nil {
		t.Fatal(err)
	}
	if got := x.txt(); len(got) != 3 || x.count(`SELECT count(*) FROM dns_records WHERE kind = 'challenge' AND state = 'ok'`) != 2 {
		t.Fatalf("%v", got)
	}
	for _, r := range x.cf.Records("z1") {
		if r.ID != foreign && !strings.HasPrefix(r.Comment, "serverdock:1a2b3c4d ") {
			t.Errorf("untagged: %+v", r)
		}
	}
	for _, v := range []string{valueOne, valueTwo} {
		if err := x.dns.CleanUpTXT(ctx, checkName, v); err != nil {
			t.Fatal(err)
		}
	}
	if got := x.txt(); len(got) != 1 || x.count(`SELECT count(*) FROM dns_records WHERE kind = 'challenge'`) != 0 {
		t.Fatalf("after cleanup %v", got)
	}
	writes := x.cf.Writes()
	for _, c := range [][2]string{
		{"_acme-challenge.other.example.com", valueOne}, {"example.com", valueOne}, {checkName, "short"}, {checkName, valueOne[:42] + `"`},
	} {
		if err := x.dns.PresentTXT(ctx, c[0], c[1]); err == nil {
			t.Errorf("accepted %v", c)
		}
	}
	// Somebody else's record with the value serves the check and is never removed.
	x.cf.Put("z1", cloudflare.Record{Type: "TXT", Name: checkName, Content: `"` + valueOne + `"`})
	if err := x.dns.PresentTXT(ctx, checkName, valueOne); err != nil {
		t.Fatal(err)
	}
	if err := x.dns.CleanUpTXT(ctx, checkName, valueOne); err != nil || len(x.txt()) != 2 {
		t.Errorf("%v %v", err, x.txt())
	}
	if x.cf.Writes() != writes {
		t.Errorf("writes: %d, want %d", x.cf.Writes(), writes)
	}
	mustExec(t, x.st, `INSERT INTO meta(key, value) VALUES ('cloudflare_hold', '2026-01-01T00:00:00Z')`)
	if err := x.dns.PresentTXT(ctx, checkName, valueTwo); err == nil || x.cf.Writes() != writes {
		t.Errorf("under the hold: %v", err)
	}
	leaks(t, "the log", x.logs.String())
}

// A record a crash left is removed by age, also one Cloudflare never confirmed; a younger one
// stays, since an order may wait for it.
func TestLeftOverCheckRecordsAreSwept(t *testing.T) {
	x := wildRig(t)
	ctx := context.Background()
	if err := x.dns.PresentTXT(ctx, checkName, valueOne); err != nil {
		t.Fatal(err)
	}
	mustExec(t, x.st, `UPDATE dns_records SET cf_record_id = NULL, state = 'creating'`) // stopped before the answer was stored
	x.dns.SweepChallenges(ctx)
	if len(x.txt()) != 1 {
		t.Fatal("a young record was removed")
	}
	x.dns.Now = func() time.Time { return x.clock().Add(16 * time.Minute) }
	x.cf.Fail(cftest.Failure{Method: "DELETE", Status: 500})
	x.dns.SweepChallenges(ctx)
	if len(x.txt()) != 1 || x.count(`SELECT count(*) FROM dns_records`) != 1 {
		t.Fatal("a failed removal must keep the row")
	}
	x.cf.Heal()
	hk := &Housekeeping{DNS: x.dns}
	_, _ = hk.SiteCertsTask(ctx)
	if len(x.txt()) != 0 || x.count(`SELECT count(*) FROM dns_records`) != 0 {
		t.Errorf("%v", x.txt())
	}
}

// Plan 0041: a tunnel name has no certificate here, in every place that asks.
func TestTunnelNamesAreOutOfTheCertificateMachinery(t *testing.T) {
	g := newDomRig(t)
	ctx := context.Background()
	g.add("direct.example.org")
	g.add("tun.example.org")
	mustExec(t, g.st, `UPDATE domains SET via = 'tunnel' WHERE name = 'tun.example.org'`)
	_, p := built(t, g)
	if got := p.autoNames(); !slices.Equal(got, []string{"direct.example.org"}) {
		t.Errorf("budget: %v", got)
	}
	var tls proxyspec.TLSPart
	tls.Domains = []proxyspec.Domain{{Host: "tun.example.org", Via: proxyspec.ViaTunnel}}
	if prod, test, _ := tls.Automated(nil); len(prod)+len(test) != 0 {
		t.Errorf("automate: %v %v", prod, test)
	}
	d := &svcDeps{DomainStore: g.ds}
	if got, err := d.eligibleNames(ctx); err != nil || !slices.Equal(got, []string{"direct.example.org"}) {
		t.Errorf("eligible: %v %v", got, err)
	}
	mustExec(t, g.st, `UPDATE domains SET cert_fail_times = '["2026-12-02T11:50:00Z","2026-12-02T11:51:00Z","2026-12-02T11:52:00Z","2026-12-02T11:53:00Z","2026-12-02T11:54:00Z"]'`)
	if got, err := g.ds.PauseEligible(ctx, map[string]bool{}); err != nil || slices.Contains(got, "tun.example.org") || !slices.Contains(got, "direct.example.org") {
		t.Errorf("pause: %v %v", got, err)
	}
	certs, err := g.routes.CertExpiries(ctx, g.st, g.ds, nil)
	if err != nil || len(certs) != 1 || certs[0].Domain != "direct.example.org" {
		t.Errorf("expiries: %+v %v", certs, err)
	}
	for _, o := range g.must(domReadTok, "domains.list", DomainListIn{}).(DomainsOut).Domains {
		if (o.Name == "tun.example.org") != (o.State == domains.StateUnknown && o.Message == nil) {
			t.Errorf("page: %+v", o)
		}
	}
}

// The start loads what the first apply sends, so a restart costs no second load.
func TestBootPartEqualsTheFirstApply(t *testing.T) {
	x := wildRig(t)
	x.add("www.example.org")
	_, p := built(t, x.domRig)
	var first proxyspec.TLSPart
	for _, s := range p.specs {
		dom, ok := agentops.DomainFromSpec(s, nil)
		if !ok {
			t.Fatal(s)
		}
		first.Domains = append(first.Domains, dom)
	}
	boot, _, err := x.routes.BootPart(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	first.ACME = boot.ACME
	if boot.Hash() != first.Hash() || !slices.ContainsFunc(boot.Domains, func(d proxyspec.Domain) bool { return d.Challenge == proxyspec.ChallengeDNS }) {
		t.Errorf("boot %+v\nfirst %+v", boot.Domains, first.Domains)
	}
}

// An uploaded certificate serves a wildcard domain through the same two steps as any name.
func TestAnUploadedWildcardIsAddedAndUsed(t *testing.T) {
	g := newDomRig(t)
	g.must(g.user(true), "domains.add", DomainAddIn{Service: "p/web", Name: "*.example.com", Source: "upload"})
	c := g.addCert("star", []string{"*.example.com"}, 90*24*time.Hour)
	g.useCert("*.example.com", c.ID)
	sent := g.px.calls()
	if last := sent[len(sent)-1]; !slices.Equal(last.Uploaded, []string{"*.example.com"}) {
		t.Errorf("sent %+v", last)
	}
}
