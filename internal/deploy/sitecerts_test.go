package deploy

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// signSite is the admin's authority: it answers a signing request with a chain.
func signSite(t *testing.T, csr string, now time.Time, edit func(*x509.Certificate)) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Company CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(2000 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := pem.Decode([]byte(csr))
	req, err := x509.ParseCertificateRequest(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: req.DNSNames, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(1000 * time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if edit != nil {
		edit(tpl)
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca, req.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})) + string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))
}

func siteAgentOps(s *proxy.SiteCerts) map[string]agent.Handler {
	return map[string]agent.Handler{
		agent.OpSiteCertRequest: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			var a agentops.SiteCertRequestArgs
			_ = json.Unmarshal(raw, &a)
			csr, err := s.Request(a.Host)
			return agentops.SiteCertRequestResult{CSR: csr}, err
		},
		agent.OpSiteCertInstall: func(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			var a agentops.SiteCertInstallArgs
			_ = json.Unmarshal(raw, &a)
			if err := s.Install(a.Host, a.Chain); err != nil {
				return nil, &agent.OpError{Code: agent.CodeInvalid, Msg: err.Error()}
			}
			return agentops.SiteCertInstallResult{OK: true}, nil
		},
	}
}

func lastUploaded(g *remoteDomRig) []string {
	g.box.mu.Lock()
	defer g.box.mu.Unlock()
	return g.box.applies[len(g.box.applies)-1].Uploaded
}

// count is the rows a query finds.
func count(t *testing.T, g *remoteDomRig, query string) (n int) {
	t.Helper()
	if err := g.DB.R.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSiteCertificateOnAnEnrolledServer(t *testing.T) {
	g := newRemoteDomRig(t)
	sites := proxy.OpenSiteCerts(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	g.box.extra = siteAgentOps(sites)
	g.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapSiteCerts}
	g.start(t, "web1")
	const host = "app.example.org"
	if _, err := g.call("domains.add", m{"service": "shop/api", "name": host}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.call("certificates.site_install", m{"name": host, "chain_pem": "x"}); err == nil {
		t.Fatal("installed without a signing request")
	}
	out, err := g.call("certificates.site_request", m{"name": host})
	if err != nil {
		t.Fatal(err)
	}
	req := out.(SiteCertRequestOut)
	if req.Server != "web1" || req.Name != host || strings.Contains(req.CSR, "PRIVATE") {
		t.Fatalf("%+v", req)
	}
	if _, err := g.call("certificates.site_request", m{"name": host}); err == nil || !strings.Contains(err.Error(), "already waiting") {
		t.Fatal("a waiting key was replaced without asking:", err)
	}
	// Until the signed one is in, the domain is as before.
	if d, err := g.ds.Get(context.Background(), host); err != nil || d.CertSource != "acme" || len(lastUploaded(g)) != 0 {
		t.Fatal(d.CertSource, err, lastUploaded(g))
	}

	now := time.Now()
	for name, chain := range map[string]string{
		"expired": signSite(t, req.CSR, now, func(c *x509.Certificate) {
			c.NotBefore, c.NotAfter = now.Add(-2*time.Hour), now.Add(-time.Hour)
		}),
		"another name": signSite(t, req.CSR, now, func(c *x509.Certificate) { c.DNSNames = []string{"other.example.org"} }),
		"a key":        "-----BEGIN PRIVATE KEY-----\nQUJD\n-----END PRIVATE KEY-----\n",
	} {
		if _, err := g.call("certificates.site_install", m{"name": host, "chain_pem": chain}); err == nil {
			t.Errorf("%s was installed", name)
		}
		if c, _, _ := g.ds.GetSiteCert(context.Background(), host); c.State != "requested" || c.Chain != "" {
			t.Errorf("%s: %+v", name, c)
		}
	}
	// Signed for another request: the server refuses, and the row says so.
	other, err := sites.Request("other.example.org")
	if err != nil {
		t.Fatal(err)
	}
	wrongKey := signSite(t, other, now, func(c *x509.Certificate) { c.DNSNames = []string{host} })
	if _, err := g.call("certificates.site_install", m{"name": host, "chain_pem": wrongKey}); err == nil {
		t.Fatal("a chain for another key was installed")
	}
	// The request stays with its key: a wrong paste must not let the next request replace it unasked.
	if c, _, _ := g.ds.GetSiteCert(context.Background(), host); c.State != "requested" || c.Chain != "" || c.Reason == "" {
		t.Fatalf("%+v", c)
	}
	if _, err := g.call("certificates.site_request", m{"name": host}); err == nil || !strings.Contains(err.Error(), "already waiting") {
		t.Fatal("the waiting key was replaced without asking:", err)
	}

	chain := signSite(t, req.CSR, now, nil)
	out, err = g.call("certificates.site_install", m{"name": host, "chain_pem": chain})
	if err != nil {
		t.Fatal(err)
	}
	got := out.(DomainChangeOut)
	if !got.Applied || got.Domain.Source != "upload" || got.Domain.NotAfter == "" || got.Domain.Issuer == "" || got.Domain.SiteCertificate == nil || !got.Domain.SiteCertificate.Installed {
		t.Fatalf("%+v", got)
	}
	if !slices.Equal(lastUploaded(g), []string{host}) || !sites.Has(host) {
		t.Fatal(lastUploaded(g), sites.Has(host))
	}
	for _, a := range g.local.args {
		if len(a.Uploaded) != 0 {
			t.Fatal("this server's proxy was told of the upload")
		}
	}
	exp, err := g.routes.CertExpiries(context.Background(), g.DB, g.ds, nil)
	if err != nil || len(exp) != 1 || !exp[0].Upload || exp[0].NotAfter.IsZero() {
		t.Fatal(exp, err)
	}
	// Nothing the panel keeps holds a key.
	if n := count(t, g, `SELECT count(*) FROM site_certificates WHERE chain_pem LIKE '%PRIVATE%'`) + count(t, g, `SELECT count(*) FROM audit_log WHERE args_json || error LIKE '%BEGIN%'`); n != 0 {
		t.Fatal("a key or a pasted text was kept")
	}

	// An agent rolled back would refuse the whole list: the name is left out of it instead.
	rr := g.ss.Routes("web1")
	if names, err := rr.siteCertNames(WithLease(context.Background(), &Lease{})); err != nil || len(names) != 0 {
		t.Fatal(names, err)
	}

	// All names of the installed certificate are answered, and an empty chain removes nothing.
	if !slices.Equal(got.Domain.SiteCertificate.Names, []string{host}) {
		t.Fatal(got.Domain.SiteCertificate.Names)
	}
	for _, in := range []m{{"name": host}, {"name": host, "chain_pem": ""}, {"name": host, "chain_pem": chain, "remove": true}} {
		if _, err := g.call("certificates.site_install", in); !errors.Is(err, actions.ErrInvalidInput) {
			t.Fatal(in, err)
		}
	}
	// Removing it while it serves is refused; after the switch back it goes from the server.
	if _, err := g.call("certificates.site_install", m{"name": host, "remove": true}); err == nil {
		t.Fatal("the certificate in use was removed")
	}
	if _, err := g.call("domains.use_automatic", m{"name": host}); err != nil {
		t.Fatal(err)
	}
	if d, _ := g.ds.Get(context.Background(), host); d.CertSource != "acme" || len(lastUploaded(g)) != 0 {
		t.Fatal(d.CertSource, lastUploaded(g))
	}
	if _, err := g.call("certificates.site_install", m{"name": host, "remove": true}); err != nil {
		t.Fatal(err)
	}
	if sites.Has(host) || count(t, g, `SELECT count(*) FROM site_certificates`) != 0 {
		t.Fatal("the certificate stayed")
	}
}

func TestSiteCertificateNeedsAnAgentThatCan(t *testing.T) {
	g := newRemoteDomRig(t)
	g.start(t, "web1") // proxy, no site_certs/1
	if _, err := g.call("domains.add", m{"service": "shop/api", "name": "app.example.org"}); err != nil {
		t.Fatal(err)
	}
	_, err := g.call("certificates.site_request", m{"name": "app.example.org"})
	if err == nil || !strings.Contains(err.Error(), "upgrade it") {
		t.Fatal(err)
	}
	if count(t, g, `SELECT count(*) FROM site_certificates`) != 0 {
		t.Fatal("a row was written")
	}
}

type siteLocalCerts struct {
	*fakeAgentCerts
	s *proxy.SiteCerts
}

func (c siteLocalCerts) SiteCertRequest(_ context.Context, host string) (string, error) {
	return c.s.Request(host)
}
func (c siteLocalCerts) SiteCertInstall(_ context.Context, host, chain string) error {
	return c.s.Install(host, chain)
}

// On the panel's own server the certificate is not one the panel can load: the reconcile of
// uploads leaves it alone and calls no key lost.
func TestSiteCertificateOnThisServer(t *testing.T) {
	sites := proxy.OpenSiteCerts(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	g := newDomRigCfg(t, func(c *DomainConfig) { c.Certs = siteLocalCerts{c.Certs.(*fakeAgentCerts), sites} })
	const host = "app.example.org"
	g.add(host)
	out := g.must(g.user(true), "certificates.site_request", m{"name": host}).(SiteCertRequestOut)
	got := g.must(g.user(true), "certificates.site_install", m{"name": host, "chain_pem": signSite(t, out.CSR, g.clock(), nil)}).(DomainChangeOut)
	if got.Domain.Source != "upload" || !sites.Has(host) {
		t.Fatalf("%+v", got)
	}
	g.add("second.example.org") // another apply, with its reconcile
	if d := g.domain(host); d.CertKeyLost || d.CertPutRefused {
		t.Fatalf("%+v", d)
	}
	// A restored database names a certificate whose files are not there: not installed.
	ctx := context.Background()
	if err := g.ds.DropMissingSiteCerts(ctx, sites.Has); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := g.ds.GetSiteCert(ctx, host); c.State != "installed" {
		t.Fatalf("one that is held was dropped: %+v", c)
	}
	defer func() {
		if err := g.ds.DropMissingSiteCerts(ctx, func(string) bool { return false }); err != nil {
			t.Fatal(err)
		}
		if c, _, err := g.ds.GetSiteCert(ctx, host); err != nil || c.State != "failed" || c.Chain != "" || c.Reason == "" {
			t.Errorf("%+v %v", c, err)
		}
	}()
	calls := g.px.calls()
	if !slices.Contains(calls[len(calls)-1].Uploaded, host) {
		t.Fatal("the name is not sent as an upload")
	}
	if _, err := g.invoke(g.user(false), "certificates.site_request", m{"name": host}); err == nil {
		t.Fatal("no second factor was asked for")
	}
}

// The server takes the certificate and its proxy update then fails: the answer and the page
// say it is not in use, and the next update sends it without anyone doing anything.
func TestSiteCertificateInstalledButNotApplied(t *testing.T) {
	g := newRemoteDomRig(t)
	sites := proxy.OpenSiteCerts(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	g.box.extra = siteAgentOps(sites)
	var fail atomic.Bool
	apply := g.box.handlers()[agent.OpProxyApply]
	g.box.extra[agent.OpProxyApply] = func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
		if fail.Load() {
			return nil, &agent.OpError{Code: agent.CodeConflict, Msg: "the proxy is busy"}
		}
		return apply(ctx, raw, out)
	}
	g.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapSiteCerts}
	g.start(t, "web1")
	const host = "app.example.org"
	if _, err := g.call("domains.add", m{"service": "shop/api", "name": host}); err != nil {
		t.Fatal(err)
	}
	out, err := g.call("certificates.site_request", m{"name": host})
	if err != nil {
		t.Fatal(err)
	}
	fail.Store(true)
	out, err = g.call("certificates.site_install", m{"name": host, "chain_pem": signSite(t, out.(SiteCertRequestOut).CSR, time.Now(), nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := out.(DomainChangeOut)
	if got.Applied || !strings.HasPrefix(got.Notice, siteNotInUse) || !strings.Contains(got.Notice, "same chain again") {
		t.Fatalf("%v %q", got.Applied, got.Notice)
	}
	if sc := got.Domain.SiteCertificate; sc == nil || sc.State != "waiting" || got.Domain.State == "secure" || got.Domain.Message == nil {
		t.Fatalf("the page reads as if it were in use, or as if nothing had happened: %+v %+v", got.Domain, sc)
	}
	// The next update of that server's proxy, for any reason, sends it.
	fail.Store(false)
	if _, err := g.call("domains.add", m{"service": "shop/api", "name": "second.example.org"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(lastUploaded(g), host) {
		t.Fatal("the next update did not send it", lastUploaded(g))
	}
	list, err := g.call("domains.list", m{})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range list.(DomainsOut).Domains {
		if d.Name == host && (d.SiteCertificate.State != "installed" || d.State != "secure") {
			t.Fatalf("%+v %+v", d, d.SiteCertificate)
		}
	}
}

// An agent that was rolled back cannot serve it: the page says that, not "installed".
func TestSiteCertificateOnARolledBackAgent(t *testing.T) {
	g := newRemoteDomRig(t)
	g.start(t, "web1") // proxy, no site_certs/1
	const host = "app.example.org"
	if _, err := g.call("domains.add", m{"service": "shop/api", "name": host}); err != nil {
		t.Fatal(err)
	}
	// What an earlier, newer agent left.
	mustExec(t, g.DB, `UPDATE domains SET cert_source = 'upload', test_certs = 0, acme_started_at = NULL WHERE name = 'app.example.org'`)
	mustExec(t, g.DB, `INSERT INTO site_certificates(domain_id, server_name, source, state, chain_pem, sha256, not_after, requested_at)
		SELECT id, 'web1', 'own', 'installed', 'x', 'x', '2099-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z' FROM domains WHERE name = 'app.example.org'`)
	list, err := g.call("domains.list", m{})
	if err != nil {
		t.Fatal(err)
	}
	ds := list.(DomainsOut).Domains
	if len(ds) != 1 || ds[0].SiteCertificate == nil || ds[0].SiteCertificate.State != "not_served" || ds[0].State != "needs_action" ||
		ds[0].Message == nil || !strings.Contains(ds[0].Message.Happened, "cannot serve") {
		t.Fatalf("%+v", ds)
	}
}

// The server lost a certificate's file: the rest of its routes still apply, and the panel
// says that this one is not installed.
func TestSiteCertificateLostOnItsServer(t *testing.T) {
	g := newRemoteDomRig(t)
	sites := proxy.OpenSiteCerts(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	g.box.extra = siteAgentOps(sites)
	var lost atomic.Bool
	const host = "app.example.org"
	apply := g.box.handlers()[agent.OpProxyApply]
	g.box.extra[agent.OpProxyApply] = func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
		res, err := apply(ctx, raw, out)
		if r, ok := res.(agentops.ApplyResult); ok && lost.Load() {
			r.NoCert = []string{host, "not-sent.example.org"}
			return r, err
		}
		return res, err
	}
	g.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapSiteCerts}
	g.start(t, "web1")
	if _, err := g.call("domains.add", m{"service": "shop/api", "name": host}); err != nil {
		t.Fatal(err)
	}
	out, err := g.call("certificates.site_request", m{"name": host})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.call("certificates.site_install", m{"name": host, "chain_pem": signSite(t, out.(SiteCertRequestOut).CSR, time.Now(), nil)}); err != nil {
		t.Fatal(err)
	}
	lost.Store(true)
	if _, err := g.call("domains.add", m{"service": "shop/api", "name": "second.example.org"}); err != nil {
		t.Fatal(err)
	}
	c, ok, err := g.ds.GetSiteCert(context.Background(), host)
	if err != nil || !ok || c.State != "failed" || c.Chain != "" || c.Reason == "" {
		t.Fatalf("%+v %v", c, err)
	}
	// The site is down, and the page says that, not that a certificate waits to be uploaded.
	listed, err := g.call("domains.list", m{})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(listed)
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Domains []DomainOut `json:"domains"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list.Domains, func(d DomainOut) bool { return d.Name == host })
	if i < 0 || list.Domains[i].State != "needs_action" || list.Domains[i].Code != "site_cert_failed" || list.Domains[i].Message == nil ||
		list.Domains[i].Message.Happened != c.Reason || !strings.Contains(list.Domains[i].Message.ToDo, "new signing request") {
		t.Fatalf("%s", b)
	}
	// The way out the row names: a new request and its certificate. The list is the one sent before the
	// loss was known, and it must go out again.
	lost.Store(false)
	out, err = g.call("certificates.site_request", m{"name": host})
	if err != nil {
		t.Fatal(err)
	}
	sent := func() int { g.box.mu.Lock(); defer g.box.mu.Unlock(); return len(g.box.applies) }
	before := sent()
	if _, err := g.call("certificates.site_install", m{"name": host, "chain_pem": signSite(t, out.(SiteCertRequestOut).CSR, time.Now(), nil)}); err != nil {
		t.Fatal(err)
	}
	if sent() == before || !slices.Contains(lastUploaded(g), host) {
		t.Fatalf("the name is not in a list sent after the new certificate: %d applies before, %d after, %v", before, sent(), lastUploaded(g))
	}
}

// A server that is enrolled again keeps its rows (plan 0046): what it holds says which machine it is. The
// same one has its files and serves on; a new one reports the names it has nothing for.
func TestSiteCertificateAfterANewEnrollment(t *testing.T) {
	for name, newMachine := range map[string]bool{"same machine": false, "new machine": true} {
		t.Run(name, func(t *testing.T) {
			g := newRemoteDomRig(t)
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			var held atomic.Pointer[proxy.SiteCerts]
			held.Store(proxy.OpenSiteCerts(t.TempDir(), log))
			g.box.extra = map[string]agent.Handler{}
			for op := range siteAgentOps(held.Load()) {
				g.box.extra[op] = func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
					return siteAgentOps(held.Load())[op](ctx, raw, out)
				}
			}
			apply := g.box.handlers()[agent.OpProxyApply]
			g.box.extra[agent.OpProxyApply] = func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
				var a agentops.ApplyArgs
				_ = json.Unmarshal(raw, &a)
				res, err := apply(ctx, raw, out)
				if r, ok := res.(agentops.ApplyResult); ok {
					for _, n := range a.Uploaded {
						if !held.Load().Has(n) {
							r.NoCert = append(r.NoCert, n)
						}
					}
					return r, err
				}
				return res, err
			}
			g.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapSiteCerts}
			g.start(t, "web1")
			const host = "app.example.org"
			if _, err := g.call("domains.add", m{"service": "shop/api", "name": host}); err != nil {
				t.Fatal(err)
			}
			out, err := g.call("certificates.site_request", m{"name": host})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := g.call("certificates.site_install", m{"name": host, "chain_pem": signSite(t, out.(SiteCertRequestOut).CSR, time.Now(), nil)}); err != nil {
				t.Fatal(err)
			}
			if newMachine {
				held.Store(proxy.OpenSiteCerts(t.TempDir(), log))
			}
			// The next list of this server, as after a connect.
			if _, err := g.call("domains.add", m{"service": "shop/api", "name": "second.example.org"}); err != nil {
				t.Fatal(err)
			}
			c, ok, err := g.ds.GetSiteCert(context.Background(), host)
			want := "installed"
			if newMachine {
				want = "failed"
			}
			if err != nil || !ok || c.State != want || (c.Chain == "") != newMachine || (c.Reason != "") != newMachine {
				t.Fatalf("%+v %v %v", c, ok, err)
			}
			// A request that waits when the server is enrolled again stays waiting; on a new machine the
			// certificate signed for it is refused, and only then does the row say so.
			const third = "third.example.org"
			if _, err := g.call("domains.add", m{"service": "shop/api", "name": third}); err != nil {
				t.Fatal(err)
			}
			out, err = g.call("certificates.site_request", m{"name": third})
			if err != nil {
				t.Fatal(err)
			}
			if newMachine {
				held.Store(proxy.OpenSiteCerts(t.TempDir(), log))
			}
			if _, err := g.call("domains.add", m{"service": "shop/api", "name": "fourth.example.org"}); err != nil {
				t.Fatal(err)
			}
			if c, _, err := g.ds.GetSiteCert(context.Background(), third); err != nil || c.State != "requested" || c.Reason != "" {
				t.Fatalf("a waiting request: %+v %v", c, err)
			}
			// The same machine still gets the first name; a new one does not, it holds nothing for it.
			if slices.Contains(lastUploaded(g), host) == newMachine {
				t.Fatal(lastUploaded(g))
			}
			_, err = g.call("certificates.site_install", m{"name": third, "chain_pem": signSite(t, out.(SiteCertRequestOut).CSR, time.Now(), nil)})
			c, _, _ = g.ds.GetSiteCert(context.Background(), third)
			if (err != nil) != newMachine || (c.State == "installed") == newMachine || (c.Reason != "") != newMachine {
				t.Fatalf("installing it: %v %+v", err, c)
			}
		})
	}
}

// The expiry check reads a certificate made on a server from that server (plan 0046 D): after a restore of the
// server, or of the panel, the record and what is served differ.
func TestSiteCertificateExpiryIsReadFromItsServer(t *testing.T) {
	g := newRemoteDomRig(t)
	sites := proxy.OpenSiteCerts(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	g.box.extra = siteAgentOps(sites)
	g.box.caps = []string{agent.CapDeploy, agent.CapProxy, agent.CapSiteCerts}
	g.start(t, "web1")
	const host = "app.example.org"
	if _, err := g.call("domains.add", m{"service": "shop/api", "name": host}); err != nil {
		t.Fatal(err)
	}
	out, err := g.call("certificates.site_request", m{"name": host})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.call("certificates.site_install", m{"name": host, "chain_pem": signSite(t, out.(SiteCertRequestOut).CSR, time.Now(), nil)}); err != nil {
		t.Fatal(err)
	}
	c, _, err := g.ds.GetSiteCert(context.Background(), host)
	if err != nil {
		t.Fatal(err)
	}
	for name, served := range map[string]struct {
		notAfter time.Time
		sha      string
		differs  bool
	}{
		"the recorded one":                {time.Now().Add(300 * time.Hour), c.SHA256, false},
		"the server was restored, older":  {time.Now().Add(48 * time.Hour), strings.Repeat("a", 64), true},
		"the panel was restored, renewed": {time.Now().Add(5000 * time.Hour), strings.Repeat("b", 64), true},
	} {
		var asked []string
		exp, err := g.routes.CertExpiries(context.Background(), g.DB, g.ds, func(_ context.Context, server string, hosts []string) ([]agentops.HostCertStatus, error) {
			asked = append(asked, hosts...)
			return []agentops.HostCertStatus{{Host: host, Source: proxyspec.SourceUpload, Present: true, SHA256: served.sha, NotAfter: served.notAfter.UTC().Format(time.RFC3339)}}, nil
		})
		if err != nil || len(exp) != 1 || !slices.Equal(asked, []string{host}) {
			t.Fatalf("%s: %+v %v %v", name, exp, asked, err)
		}
		if exp[0].Differs != served.differs || exp[0].NotAfter.Unix() != served.notAfter.Unix() {
			t.Errorf("%s: %+v", name, exp[0])
		}
	}
	h := &Housekeeping{DB: g.DB}
	names, err := h.serverCertNames(context.Background())
	if err != nil || !slices.Equal(names["web1"], []string{host}) {
		t.Fatal("the daily run does not ask about it", names, err)
	}
}
