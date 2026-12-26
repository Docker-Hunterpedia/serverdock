package deploy

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
)

func siteLocalRig(t *testing.T) (*domRig, *proxy.SiteCerts) {
	t.Helper()
	sites := proxy.OpenSiteCerts(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	return newDomRigCfg(t, func(c *DomainConfig) { c.Certs = siteLocalCerts{c.Certs.(*fakeAgentCerts), sites} }), sites
}

func installSite(t *testing.T, g *domRig, host string) {
	t.Helper()
	out := g.must(g.user(true), "certificates.site_request", m{"name": host}).(SiteCertRequestOut)
	g.must(g.user(true), "certificates.site_install", m{"name": host, "chain_pem": signSite(t, out.CSR, g.clock(), nil)})
}

// A certificate made on the server is an upload too: a token can neither remove its domain
// nor switch it away.
func TestAServerMadeCertificateGatesItsDomain(t *testing.T) {
	g, _ := siteLocalRig(t)
	const host = "app.example.org"
	g.add(host)
	installSite(t, g, host)
	for _, action := range []string{"domains.remove", "domains.use_automatic"} {
		if _, err := g.invoke(domAdmin, action, m{"name": host}); err == nil || !strings.Contains(err.Error(), UploadGateMessage) {
			t.Errorf("%s: %v", action, err)
		}
	}
	if d := g.domain(host); d.CertSource != "upload" {
		t.Fatalf("%+v", d)
	}
}

// An own certificate takes the place of a stored one, on the panel's server too.
func TestOwnCertificateReplacesAStoredOne(t *testing.T) {
	g, sites := siteLocalRig(t)
	const host = "app.example.org"
	g.add(host)
	stored := g.addCert("bought", []string{host}, 90*24*time.Hour)
	g.useCert(host, stored.ID)
	if d := g.domain(host); d.CertificateID != stored.ID {
		t.Fatalf("%+v", d)
	}
	// What this server's proxy holds in memory for the name comes before a certificate of
	// its own, so the install has to drop it.
	chain, key := g.selfSignedFor([]string{host}, 90*24*time.Hour)
	if _, err := proxy.PutCertificate(host, []byte(chain), []byte(key)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { proxy.DropCertificate(host) })
	installSite(t, g, host)
	held := slices.ContainsFunc(proxy.ListCertificates(), func(c proxy.UploadedCert) bool { return c.Host == host })
	if d := g.domain(host); d.CertificateID != 0 || d.CertSource != "upload" || held || !sites.Has(host) {
		t.Fatalf("%+v, the stored one still in memory: %v", d, held)
	}
	if calls := g.px.calls(); !slices.Contains(calls[len(calls)-1].Uploaded, host) {
		t.Error("the name is not served as an upload")
	}
	shown, err := g.ds.ShownUploads(context.Background())
	if err != nil || !shown[host].Site {
		t.Fatalf("%+v %v", shown[host], err)
	}
}

// What was said about a name ends with it: the expiry alert's and the "not signed again" one.
func TestRemovingADomainEndsItsNotSignedAlert(t *testing.T) {
	g := newDomRig(t)
	const host = "app.example.org"
	g.add(host)
	g.must(g.user(true), "domains.remove", m{"name": host})
	if keys := g.resolvedKeys(); !slices.Contains(keys, alerts.InternalCAServedDiffers(host).Key) {
		t.Fatal(keys)
	}
}
