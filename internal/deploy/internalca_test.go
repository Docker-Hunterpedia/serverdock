package deploy

import (
	"bytes"
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// caRig is an enrolled server that can hold certificates, with a service on it.
// with may replace ops of the server before it connects.
func caRig(t *testing.T, with ...func(map[string]agent.Handler)) (*remoteDomRig, *proxy.SiteCerts) {
	t.Helper()
	g := newRemoteDomRig(t)
	sites := proxy.OpenSiteCerts(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	g.box.extra = siteAgentOps(sites)
	for _, f := range with {
		f(g.box.extra)
	}
	g.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapSiteCerts}
	g.start(t, "web1")
	// Enrolled a while ago, as any server that holds certificates was.
	mustExec(t, g.DB, `UPDATE servers SET enrolled_at = ? WHERE name = 'web1'`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	return g, sites
}

func (g *remoteDomRig) must(t *testing.T, name string, in any) any {
	t.Helper()
	out, err := g.call(name, in)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	// No answer holds a key.
	if b, _ := json.Marshal(out); strings.Contains(string(b), "PRIVATE") {
		t.Fatalf("%s answers a key", name)
	}
	return out
}

func (g *remoteDomRig) refused(t *testing.T, name string, in any, want string) {
	t.Helper()
	if _, err := g.call(name, in); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s %v: %v, want a refusal with %q", name, in, err, want)
	}
}

// installed is the certificate the panel recorded for a name, checked against the root.
func installed(t *testing.T, g *remoteDomRig, host, rootPEM string) *x509.Certificate {
	t.Helper()
	c, ok, err := g.ds.GetSiteCert(context.Background(), host)
	if err != nil || !ok || c.State != "installed" || c.Source != domainstore.SiteInternal {
		t.Fatalf("%+v %v %v", c, ok, err)
	}
	var certs []*x509.Certificate
	for b, rest := pem.Decode([]byte(c.Chain)); b != nil; b, rest = pem.Decode(rest) {
		x, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		certs = append(certs, x)
	}
	roots, inter := x509.NewCertPool(), x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(rootPEM))
	inter.AddCert(certs[1])
	if _, err := certs[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, DNSName: host}); err != nil {
		t.Fatal(err)
	}
	return certs[0]
}

func TestInternalCA(t *testing.T) {
	g, sites := caRig(t)
	const host = "wiki.corp.internal"
	add := m{"service": "shop/api", "name": host}
	g.refused(t, "domains.add", add, "internal CA")
	g.refused(t, "internal_ca.create", m{"name": "home", "zones": []string{"com"}}, "")
	ca := g.must(t, "internal_ca.create", m{"name": "home", "zones": []string{"corp.internal"}}).(InternalCAOut)
	if ca.State != "active" || ca.Fingerprint == "" || !strings.Contains(ca.RootPEM, "BEGIN CERTIFICATE") {
		t.Fatalf("%+v", ca)
	}
	g.refused(t, "internal_ca.create", m{"name": "two", "zones": []string{"lan"}}, "already")
	// The stored key is sealed: it is not a key as it lies there.
	var sealed []byte
	if err := g.DB.R.QueryRow(`SELECT issuer_key FROM internal_ca`).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sealed), "PRIVATE KEY") {
		t.Fatal("the issuer key is stored in the clear")
	}

	g.refused(t, "domains.add", m{"service": "shop/api", "name": "wiki.other.internal"}, "internal CA")
	g.refused(t, "domains.add", m{"service": "shop/api", "name": host, "source": "automatic"}, "private name")
	g.refused(t, "domains.add", m{"service": "shop/api", "name": host, "test_certs": true}, "private name")
	g.refused(t, "domains.add", m{"service": "shop/api", "name": host, "challenge": "dns"}, "")
	out := g.must(t, "domains.add", add).(DomainChangeOut)
	if out.Domain.Source != "upload" {
		t.Fatalf("%+v", out.Domain)
	}
	g.refused(t, "domains.use_automatic", m{"name": host}, "internal CA")
	g.refused(t, "domains.set_via", m{"name": host, "via": "tunnel"}, "private")

	got := g.must(t, "domains.use_internal_ca", m{"name": host}).(DomainChangeOut)
	if !got.Applied || got.Domain.NotAfter == "" || !slices.Equal(lastUploaded(g), []string{host}) || !sites.Has(host) {
		t.Fatalf("%+v %v", got, lastUploaded(g))
	}
	first := installed(t, g, host, ca.RootPEM)
	// A page tells this certificate from one the admin had signed elsewhere.
	if sc := got.Domain.SiteCertificate; sc == nil || !sc.InternalCA {
		t.Fatalf("%+v", sc)
	}

	// The root stays while a name uses it, and leaving the list takes the tick and the fingerprint.
	rm := m{"name": "home", "fingerprint": ca.Fingerprint, "removed_everywhere": true}
	g.refused(t, "internal_ca.remove", m{"name": "home", "fingerprint": ca.Fingerprint, "removed_everywhere": false}, "every device")
	g.refused(t, "internal_ca.remove", m{"name": "home", "fingerprint": strings.Repeat("0", 64), "removed_everywhere": true}, "no internal CA")
	g.refused(t, "internal_ca.remove", rm, "private name")

	// The daily run: nothing while the certificate is young; signed again when it ends soon or
	// the server lost it.
	var raised []string
	h := &Housekeeping{DB: g.DB, Run: g.reg.SystemInvoker(), Notice: func(kind, _, _, _ string) { raised = append(raised, kind) }}
	daily := func(after time.Duration) {
		t.Helper()
		h.Now = func() time.Time { return time.Now().Add(after) }
		if _, err := h.internalCADaily(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	serial := func() string { return installed(t, g, host, ca.RootPEM).SerialNumber.String() }
	daily(0)
	if serial() != first.SerialNumber.String() || len(raised) != 0 {
		t.Fatal("signed again too early", raised)
	}
	daily(61 * 24 * time.Hour)
	second := serial()
	if second == first.SerialNumber.String() {
		t.Fatal("not signed again at 30 days left")
	}
	if err := g.ds.LoseSiteCert(context.Background(), "web1", host); err != nil {
		t.Fatal(err)
	}
	daily(0)
	if serial() == second {
		t.Fatal("a lost certificate was not signed again")
	}
	// A request for the admin's own authority keeps its key for two weeks, and switching asks first.
	g.must(t, "certificates.site_request", m{"name": host})
	g.refused(t, "domains.use_internal_ca", m{"name": host}, "ask again with replace")
	g.must(t, "domains.use_internal_ca", m{"name": host, "replace": true})
	daily(5*365*24*time.Hour - 89*24*time.Hour)
	if !slices.Contains(raised, "internal_ca_ending") {
		t.Fatal("no alert 90 days before the authority ends", raised)
	}

	// Replace: the new one stands beside the old, which stays until no name uses it.
	g.refused(t, "internal_ca.replace", m{"name": "home", "zones": []string{"lan"}}, "outside these zones")
	next := g.must(t, "internal_ca.replace", m{"name": "home", "zones": []string{"corp.internal", "lan"}}).(InternalCAOut)
	g.refused(t, "internal_ca.replace", m{"name": "home", "zones": []string{"corp.internal"}}, "remove the old root")
	g.refused(t, "internal_ca.remove", rm, host)
	daily(61 * 24 * time.Hour) // the old authority signs no more
	g.must(t, "domains.use_internal_ca", m{"name": host})
	installed(t, g, host, next.RootPEM)
	list := g.must(t, "internal_ca.remove", rm).(InternalCAsOut)
	if len(list.CAs) != 1 || list.CAs[0].Fingerprint != next.Fingerprint || !slices.Equal(list.CAs[0].Names, []string{host}) {
		t.Fatalf("%+v", list)
	}

	// The key is lost (admin reset): nothing is signed, and a new authority is made beside it.
	mustExec(t, g.DB, `UPDATE internal_ca SET issuer_key = NULL, state = 'lost'`)
	daily(61 * 24 * time.Hour)
	g.refused(t, "domains.use_internal_ca", m{"name": host}, "no internal CA")
	g.must(t, "internal_ca.create", m{"name": "home", "zones": []string{"corp.internal"}})

	// No key in anything the panel recorded.
	if n := count(t, g, `SELECT count(*) FROM audit_log WHERE args_json || error LIKE '%PRIVATE KEY%'`); n != 0 {
		t.Fatal("a key is in the audit log")
	}
}

func TestInternalCANeedsAnAgentThatCan(t *testing.T) {
	g := newRemoteDomRig(t)
	g.start(t, "web1") // proxy, no site_certs/1
	g.must(t, "internal_ca.create", m{"name": "home", "zones": []string{"lan"}})
	g.refused(t, "domains.add", m{"service": "shop/api", "name": "nas.lan"}, "upgrade it")
	if n := count(t, g, `SELECT count(*) FROM domains WHERE name = 'nas.lan'`); n != 0 {
		t.Fatal("the row was made")
	}
}

// A server that was enrolled again gets nothing signed by itself: a stolen enrollment token must not yield a
// certificate without a person. One confirmation per server, and its sites are served again.
func TestInternalCAWaitsForAnAdminAfterANewEnrollment(t *testing.T) {
	g, sites := caRig(t)
	const host = "wiki.corp.internal"
	ca := g.must(t, "internal_ca.create", m{"name": "home", "zones": []string{"corp.internal"}}).(InternalCAOut)
	g.must(t, "domains.add", m{"service": "shop/api", "name": host})
	g.must(t, "domains.use_internal_ca", m{"name": host})
	first := installed(t, g, host, ca.RootPEM).SerialNumber.String()
	g.refused(t, "internal_ca.confirm_server", m{"server": "web1", "enrolled_at": "2020-01-01T00:00:00Z"}, "does not wait")

	var raised []string
	h := &Housekeeping{DB: g.DB, Run: g.reg.SystemInvoker(), Notice: func(kind, _, _, _ string) { raised = append(raised, kind) }}
	daily := func(after time.Duration) {
		t.Helper()
		h.Now = func() time.Time { return time.Now().Add(after) }
		if _, err := h.internalCADaily(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(t, g.DB, `UPDATE servers SET enrolled_at = ? WHERE name = 'web1'`, time.Now().Add(time.Minute).UTC().Format(time.RFC3339))
	// Due by age, and lost as on a new machine: neither is signed.
	daily(61 * 24 * time.Hour)
	if installed(t, g, host, ca.RootPEM).SerialNumber.String() != first {
		t.Fatal("signed for a server nobody confirmed")
	}
	if err := g.ds.LoseSiteCert(context.Background(), "web1", host); err != nil {
		t.Fatal(err)
	}
	daily(0)
	if c, _, _ := g.ds.GetSiteCert(context.Background(), host); c.Chain != "" {
		t.Fatal("a lost certificate was signed for a server nobody confirmed")
	}
	if !slices.Contains(raised, "internal_ca_confirm") {
		t.Fatal("nobody is told", raised)
	}
	if _, err := h.Run.Invoke(context.Background(), "certificates.renew_internal", json.RawMessage(`{"name":"`+host+`"}`), actions.Options{}); err == nil {
		t.Fatal("the system action signed")
	}
	got := g.must(t, "internal_ca.get", m{}).(InternalCAsOut)
	if len(got.Unconfirmed) != 1 || got.Unconfirmed[0].Server != "web1" || got.Unconfirmed[0].EnrolledAt == "" {
		t.Fatalf("%+v", got.Unconfirmed)
	}
	// Nothing is signed before the confirmation, an admin's own click included, for any name
	// of that server, and also not after the authority was replaced.
	const other = "nas.corp.internal"
	g.must(t, "domains.add", m{"service": "shop/api", "name": other})
	g.refused(t, "domains.use_internal_ca", m{"name": other}, "Confirm web1")
	g.refused(t, "domains.use_internal_ca", m{"name": host}, "Confirm web1")
	g.must(t, "domains.remove", m{"name": other})

	// As the server writes it: an enrollment in the past of what is signed from now on.
	mustExec(t, g.DB, `UPDATE servers SET enrolled_at = ? WHERE name = 'web1'`, time.Now().Add(-2*time.Second).UTC().Format(time.RFC3339))
	mustExec(t, g.DB, `UPDATE meta SET value = ? WHERE key = 'internal_ca_signed:web1'`, time.Now().Add(-time.Hour).UTC().Format(domainstore.TimeLayout))
	// The confirmation names the enrollment that was looked at.
	seen := g.must(t, "internal_ca.get", m{}).(InternalCAsOut).Unconfirmed[0].EnrolledAt
	g.refused(t, "internal_ca.confirm_server", m{"server": "web1", "enrolled_at": "2020-01-01T00:00:00Z"}, "since you looked")
	out := g.must(t, "internal_ca.confirm_server", m{"server": "web1", "enrolled_at": seen}).(InternalCAServerOut)
	if !slices.Equal(out.Signed, []string{host}) || len(out.Failed) != 0 || !sites.Has(host) {
		t.Fatalf("%+v", out)
	}
	installed(t, g, host, ca.RootPEM)
	if got := g.must(t, "internal_ca.get", m{}).(InternalCAsOut); len(got.Unconfirmed) != 0 {
		t.Fatal(got.Unconfirmed)
	}
	second := installed(t, g, host, ca.RootPEM).SerialNumber.String()
	daily(61 * 24 * time.Hour)
	if installed(t, g, host, ca.RootPEM).SerialNumber.String() == second {
		t.Fatal("a confirmed server is not renewed")
	}
}

// The wait is the server's, not a certificate's: neither a new authority nor removing every
// domain lifts it. A failed signing fails the daily task.
func TestInternalCAHoldsTheServerAndReportsWhatFailed(t *testing.T) {
	g, _ := caRig(t)
	const host = "wiki.corp.internal"
	g.must(t, "internal_ca.create", m{"name": "home", "zones": []string{"corp.internal"}})
	g.must(t, "domains.add", m{"service": "shop/api", "name": host})
	g.must(t, "domains.use_internal_ca", m{"name": host})
	h := &Housekeeping{DB: g.DB, Run: g.reg.SystemInvoker()}
	h.Now = func() time.Time { return time.Now().Add(61 * 24 * time.Hour) }
	mustExec(t, g.DB, `UPDATE internal_ca SET issuer_key = x'00'`)
	if _, err := h.internalCADaily(context.Background()); err == nil || !strings.Contains(err.Error(), "1 certificate") {
		t.Fatal("a failed signing is not reported:", err)
	}

	g.must(t, "internal_ca.replace", m{"name": "next", "zones": []string{"corp.internal"}})
	mustExec(t, g.DB, `UPDATE servers SET enrolled_at = ? WHERE name = 'web1'`, time.Now().Add(time.Minute).UTC().Format(time.RFC3339))
	g.refused(t, "domains.use_internal_ca", m{"name": host}, "Confirm web1")
	g.must(t, "domains.remove", m{"name": host})
	g.must(t, "domains.add", m{"service": "shop/api", "name": "nas.corp.internal"})
	g.refused(t, "domains.use_internal_ca", m{"name": "nas.corp.internal"}, "Confirm web1")
	if got := g.must(t, "internal_ca.get", m{}).(InternalCAsOut); len(got.Unconfirmed) != 1 {
		t.Fatalf("%+v", got.Unconfirmed)
	}
}

// No zone may hold the panel's name in any spelling, nor the address the admin is using.
func TestInternalCAZonesAndThePanelsName(t *testing.T) {
	g, _ := caRig(t)
	raw, _ := json.Marshal(m{"name": "home", "zones": []string{"corp.internal"}})
	admin := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)).WithHost("panel.corp.internal")
	if _, err := g.reg.Invoke(context.Background(), admin, "internal_ca.create", raw, actions.Options{}); err == nil || !strings.Contains(err.Error(), "address of the panel") {
		t.Fatal("the host in use may be signed:", err)
	}
	g.must(t, "internal_ca.create", m{"name": "home", "zones": []string{"münchen.de"}})
	for _, n := range []string{"panel.münchen.de", " Panel.xn--mnchen-3ya.de. "} {
		if ca, err := g.ds.ZoneOverName(context.Background(), n); err != nil || ca != "home" {
			t.Errorf("%q: %q %v", n, ca, err)
		}
	}
}

// What an admin chose while the server was signing stands.
func TestInternalCADoesNotUndoAChoiceMadeMeanwhile(t *testing.T) {
	const host = "wiki.example.org"
	var meanwhile func()
	g, _ := caRig(t, func(h map[string]agent.Handler) {
		install := h[agent.OpSiteCertInstall]
		h[agent.OpSiteCertInstall] = func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
			if meanwhile != nil {
				meanwhile()
			}
			return install(ctx, raw, out)
		}
	})
	g.must(t, "internal_ca.create", m{"name": "home", "zones": []string{"example.org"}})
	g.must(t, "domains.add", m{"service": "shop/api", "name": host})
	before, err := g.ds.Get(context.Background(), host)
	if err != nil {
		t.Fatal(err)
	}
	meanwhile = func() { mustExec(t, g.DB, `UPDATE domains SET cert_source = 'upload' WHERE name = ?`, host) }
	g.refused(t, "domains.use_internal_ca", m{"name": host}, "changed or removed meanwhile")
	if now, _ := g.ds.Get(context.Background(), host); now.CertSource != "upload" || before.CertSource != "acme" {
		t.Fatal(before.CertSource, now.CertSource)
	}
	if c, ok, _ := g.ds.GetSiteCert(context.Background(), host); ok && c.State == "installed" {
		t.Fatalf("recorded anyway: %+v", c)
	}

	// The certificate of the admin's own authority is recorded by the same rule.
	for why, change := range map[string]func(*domainstore.Domain){
		"removed and added again": func(d *domainstore.Domain) { d.ID++ },
		"moved to another app":    func(d *domainstore.Domain) { d.ServiceID++ },
		"another source":          func(d *domainstore.Domain) { d.CertSource = "acme" },
		"another certificate":     func(d *domainstore.Domain) { d.CertificateID = 7 },
		"removed":                 func(d *domainstore.Domain) { d.Name = "gone.example.org" },
	} {
		stale, err := g.ds.Get(context.Background(), host)
		if err != nil {
			t.Fatal(err)
		}
		change(&stale)
		err = g.DB.WriteTx(context.Background(), func(tx *sql.Tx) error {
			return g.ds.UseSiteCertTx(context.Background(), tx, stale, "web1", &domains.SiteChain{})
		})
		if !errors.Is(err, domainstore.ErrDomainChanged) {
			t.Error(why, err)
		}
	}
}

// What an admin changes on purpose while the daily run is signing is no failure of the run
// (proof of 46-G): nothing is left to sign. Each change comes while the server installs the
// first name's chain.
func TestInternalCADailyIsNotFailedByAChoiceMadeMeanwhile(t *testing.T) {
	const first, second = "a.example.org", "b.example.org"
	for _, c := range []struct {
		name   string
		change func(t *testing.T, g *remoteDomRig)
		signed int
	}{
		{"switched to automatic", func(t *testing.T, g *remoteDomRig) { g.must(t, "domains.use_automatic", m{"name": first}) }, 1},
		{"given a stored certificate", func(t *testing.T, g *remoteDomRig) {
			box, err := secretbox.New(bytes.Repeat([]byte{3}, 32)) // the rig's key, which its store lacks
			if err != nil {
				t.Fatal(err)
			}
			g.ds.Box = box
			chain, key := (&domRig{t: t, now: time.Now()}).selfSignedFor([]string{first}, 90*24*time.Hour)
			c := g.must(t, "certificates.add", CertificateAddIn{Name: "stored", ChainPEM: chain, KeyPEM: key}).(CertificateChangeOut)
			// No domain on an enrolled server can choose one through the actions: this is the row
			// as that choice leaves it.
			mustExec(t, g.DB, `UPDATE domains SET cert_source = 'upload', certificate_id = ? WHERE name = ?`, c.Certificate.ID, first)
		}, 1},
		{"removed", func(t *testing.T, g *remoteDomRig) { g.must(t, "domains.remove", m{"name": first}) }, 1},
		{"given a signing request of its own", func(t *testing.T, g *remoteDomRig) {
			g.must(t, "certificates.site_request", m{"name": first})
			// Made now, as the daily run's own clock reads it.
			mustExec(t, g.DB, `UPDATE site_certificates SET requested_at = ? WHERE state = 'requested'`, time.Now().Add(61*24*time.Hour).UTC().Format(time.RFC3339))
		}, 1},
		{"switched before its turn", func(t *testing.T, g *remoteDomRig) { g.must(t, "domains.use_automatic", m{"name": second}) }, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			var meanwhile func()
			g, _ := caRig(t, func(h map[string]agent.Handler) {
				install := h[agent.OpSiteCertInstall]
				h[agent.OpSiteCertInstall] = func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
					if f := meanwhile; f != nil {
						meanwhile = nil
						f()
					}
					return install(ctx, raw, out)
				}
			})
			g.must(t, "internal_ca.create", m{"name": "home", "zones": []string{"example.org"}})
			for _, host := range []string{first, second} {
				g.must(t, "domains.add", m{"service": "shop/api", "name": host})
				g.must(t, "domains.use_internal_ca", m{"name": host})
			}
			h := &Housekeeping{DB: g.DB, Run: g.reg.SystemInvoker()}
			h.Now = func() time.Time { return time.Now().Add(61 * 24 * time.Hour) }
			meanwhile = func() { c.change(t, g) }
			signed, err := h.internalCADaily(context.Background())
			if meanwhile != nil {
				t.Fatal("the change was never made")
			}
			if err != nil || signed != c.signed {
				t.Fatalf("signed %d, %v", signed, err)
			}
		})
	}
}

// A domain removed while its server was signing is said to be gone, not to be on the server
// and waiting for the same chain.
func TestInternalCASaysThatADomainWasRemovedMeanwhile(t *testing.T) {
	const host = "wiki.example.org"
	var meanwhile func()
	g, _ := caRig(t, func(h map[string]agent.Handler) {
		install := h[agent.OpSiteCertInstall]
		h[agent.OpSiteCertInstall] = func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
			if meanwhile != nil {
				meanwhile()
			}
			return install(ctx, raw, out)
		}
	})
	g.must(t, "internal_ca.create", m{"name": "home", "zones": []string{"example.org"}})
	g.must(t, "domains.add", m{"service": "shop/api", "name": host})
	meanwhile = func() { g.must(t, "domains.remove", m{"name": host}) }
	g.refused(t, "domains.use_internal_ca", m{"name": host}, "changed or removed meanwhile")
}

// Removing an authority keeps a signing request of the admin's own that still waits: its key
// is on the server.
func TestRemovingTheInternalCAKeepsAWaitingRequest(t *testing.T) {
	g, _ := caRig(t)
	const host = "wiki.example.org"
	ca := g.must(t, "internal_ca.create", m{"name": "home", "zones": []string{"example.org"}}).(InternalCAOut)
	g.must(t, "domains.add", m{"service": "shop/api", "name": host})
	g.must(t, "domains.use_internal_ca", m{"name": host})
	g.must(t, "domains.use_automatic", m{"name": host})
	g.must(t, "certificates.site_request", m{"name": host})
	g.must(t, "internal_ca.remove", m{"name": "home", "fingerprint": ca.Fingerprint, "removed_everywhere": true})
	c, ok, err := g.ds.GetSiteCert(context.Background(), host)
	if err != nil || !ok || c.State != "requested" || c.Source != domainstore.SiteOwn || c.Chain != "" {
		t.Fatalf("%+v %v %v", c, ok, err)
	}
}

// Another zone list may not leave out a name that the authority serves.
func TestReplacingTheInternalCAKeepsItsNamesInside(t *testing.T) {
	g, _ := caRig(t)
	const host = "wiki.example.org"
	g.must(t, "internal_ca.create", m{"name": "home", "zones": []string{"example.org"}})
	g.must(t, "domains.add", m{"service": "shop/api", "name": host})
	g.must(t, "domains.use_internal_ca", m{"name": host})
	g.refused(t, "internal_ca.replace", m{"name": "next", "zones": []string{"corp.internal"}}, host+" is served with the internal CA")
}

// The alert of a server that no longer waits ends with the daily run.
func TestInternalCAEndsTheAlertOfARevokedServer(t *testing.T) {
	g, _ := caRig(t)
	mustExec(t, g.DB, `INSERT INTO meta(key, value) VALUES ('internal_ca_signed:web1', ''), ('internal_ca_signed:gone', '')`)
	var resolved []string
	h := &Housekeeping{DB: g.DB, Resolve: func(k string) { resolved = append(resolved, k) }}
	daily := func() []string {
		resolved = nil
		if _, err := h.internalCADaily(context.Background()); err != nil {
			t.Fatal(err)
		}
		slices.Sort(resolved)
		return resolved
	}
	key := func(name string) string { return alerts.KindInternalCAConfirm + ":" + name }
	if got := daily(); !slices.Equal(got, []string{key("gone")}) {
		t.Fatal(got)
	}
	mustExec(t, g.DB, `UPDATE servers SET state = 'revoked', cert_serial = NULL, cert_sha256 = NULL, cert_not_after = NULL WHERE name = 'web1'`)
	if got := daily(); !slices.Equal(got, []string{key("gone"), key("web1")}) {
		t.Fatal(got)
	}
}
