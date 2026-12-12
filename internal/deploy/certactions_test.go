package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

func (g *domRig) addCert(name string, names []string, valid time.Duration) CertificateOut {
	g.t.Helper()
	chain, key := g.selfSignedFor(names, valid)
	out := g.must(g.user(true), "certificates.add", CertificateAddIn{Name: name, ChainPEM: chain, KeyPEM: key}).(CertificateChangeOut)
	return out.Certificate
}

func (g *domRig) useCert(domain string, id int64) DomainChangeOut {
	g.t.Helper()
	return g.must(g.user(true), "domains.use_certificate", DomainUseCertIn{Name: domain, CertificateID: id}).(DomainChangeOut)
}

func (g *domRig) invokeOpts(a actions.Actor, name string, in any, o actions.Options) (any, error) {
	g.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		g.t.Fatal(err)
	}
	res, err := g.reg.Invoke(context.Background(), a, name, raw, o)
	return res.Out, err
}

// Every stored-certificate action that writes is Sensitive: a stale second factor is refused,
// and tokens, MCP and webhooks are always denied. Read tokens may list and get; inspect is
// session only.
func TestCertificatePolicyMatrix(t *testing.T) {
	g := newDomRig(t)
	g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
	c := g.addCert("up.example.com", []string{"up.example.com"}, 90*24*time.Hour)
	chain, key := g.selfSigned("up.example.com", 90*24*time.Hour)
	writes := map[string]any{
		"certificates.add":        CertificateAddIn{Name: "other", ChainPEM: chain, KeyPEM: key},
		"certificates.replace":    CertificateAddIn{Name: "up.example.com", ChainPEM: chain, KeyPEM: key},
		"certificates.delete":     CertificateRefIn{Name: "up.example.com"},
		"domains.use_certificate": DomainUseCertIn{Name: "up.example.com", CertificateID: c.ID},
	}
	for name, in := range writes {
		for _, a := range []actions.Actor{domAdmin, domWrite, domReadTok, domMCP} {
			if _, err := g.invokeOpts(a, name, in, actions.Options{Confirm: "up.example.com"}); !errors.Is(err, actions.ErrDenied) {
				t.Errorf("%s by %v: %v", name, a.Kind(), err)
			}
		}
		_, err := g.invokeOpts(g.user(false), name, in, actions.Options{Confirm: "up.example.com"})
		var de *actions.DeniedError
		if !errors.As(err, &de) || de.Code != "mfa_required" {
			t.Errorf("%s with a stale second factor: %v", name, err)
		}
	}
	for _, name := range []string{"certificates.list"} {
		for _, a := range []actions.Actor{domReadTok, domWrite, domAdmin, g.user(false)} {
			if _, err := g.invoke(a, name, struct{}{}); err != nil {
				t.Errorf("%s by %v: %v", name, a.Kind(), err)
			}
		}
	}
	for _, a := range []actions.Actor{domReadTok, domAdmin} {
		if _, err := g.invoke(a, "certificates.get", CertificateRefIn{Name: "up.example.com"}); err != nil {
			t.Errorf("get by %v: %v", a.Kind(), err)
		}
	}
	for _, a := range []actions.Actor{domReadTok, domAdmin, domMCP} {
		if _, err := g.invoke(a, "certificates.inspect", CertificateInspectIn{ChainPEM: chain}); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("inspect by %v: %v", a.Kind(), err)
		}
	}
	if _, err := g.invoke(g.user(false), "certificates.inspect", CertificateInspectIn{ChainPEM: chain}); err != nil {
		t.Errorf("inspect by a session: %v", err)
	}
	// list and get carry no key material.
	out, _ := g.invoke(domReadTok, "certificates.list", struct{}{})
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "PRIVATE") || strings.Contains(string(b), "BEGIN") || strings.Contains(strings.ToLower(string(b)), "key") {
		t.Errorf("list output: %.300s", b)
	}
}

func TestCertificateAddRefusals(t *testing.T) {
	g := newDomRig(t)
	good, goodKey := g.selfSigned("up.example.com", 90*24*time.Hour)
	_, otherKey := g.selfSigned("other.example.com", 90*24*time.Hour)
	expired, expiredKey := g.selfSigned("old.example.com", -time.Minute)
	noSAN, noSANKey := g.selfSignedFor([]string{}, 90*24*time.Hour)
	_ = noSAN
	cases := []struct {
		what string
		in   CertificateAddIn
		want string
	}{
		{"a key that doesn't match", CertificateAddIn{Name: "a", ChainPEM: good, KeyPEM: otherKey}, "doesn't match the certificate"},
		{"an expired certificate", CertificateAddIn{Name: "b", ChainPEM: expired, KeyPEM: expiredKey}, "expired"},
		{"no names", CertificateAddIn{Name: "c", ChainPEM: noSAN, KeyPEM: noSANKey}, "names no domains"},
		{"a bad name", CertificateAddIn{Name: "Bad Name", ChainPEM: good, KeyPEM: goodKey}, "name isn't valid"},
		{"too large", CertificateAddIn{Name: "d", ChainPEM: good + strings.Repeat(" ", 33<<10), KeyPEM: goodKey}, "too large"},
		{"a key in the chain field", CertificateAddIn{Name: "e", ChainPEM: goodKey, KeyPEM: goodKey}, ""},
	}
	for _, c := range cases {
		_, err := g.invoke(g.user(true), "certificates.add", c.in)
		if err == nil {
			t.Errorf("%s: accepted", c.what)
			continue
		}
		if !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("%s: %v", c.what, err)
		}
		if c.want != "" && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %q lacks %q", c.what, err, c.want)
		}
		if strings.Contains(err.Error(), "PRIVATE") || strings.Contains(err.Error(), "BEGIN") {
			t.Errorf("%s: the refusal echoes PEM", c.what)
		}
	}
	// A taken name is a conflict.
	g.must(g.user(true), "certificates.add", CertificateAddIn{Name: "up", ChainPEM: good, KeyPEM: goodKey})
	if _, err := g.invoke(g.user(true), "certificates.add", CertificateAddIn{Name: "up", ChainPEM: good, KeyPEM: goodKey}); !errors.Is(err, actions.ErrConflict) {
		t.Errorf("a taken name: %v", err)
	}
}

func TestInspectReadsTheChainAndNamesTheCoveredDomains(t *testing.T) {
	g := newDomRig(t)
	g.add("api.example.com")
	g.add("example.com")
	g.add("a.b.example.com")
	chain, _ := g.selfSignedFor([]string{"*.example.com"}, 90*24*time.Hour)
	out, err := g.invoke(g.user(false), "certificates.inspect", CertificateInspectIn{ChainPEM: chain})
	if err != nil {
		t.Fatal(err)
	}
	o := out.(CertificateInspectOut)
	if strings.Join(o.Covers, ",") != "api.example.com" || len(o.SANs) != 1 || o.SANs[0] != "*.example.com" || o.SHA256 == "" || o.Expired || o.Issuer == "" {
		t.Errorf("%+v", o)
	}
	// Nothing was stored and nothing was audited as a write.
	if list := g.must(domReadTok, "certificates.list", struct{}{}).(CertificatesOut); len(list.Certificates) != 0 {
		t.Errorf("inspect stored something: %+v", list)
	}
	if _, err := g.invoke(g.user(false), "certificates.inspect", CertificateInspectIn{ChainPEM: "junk"}); !errors.Is(err, actions.ErrInvalidInput) {
		t.Errorf("junk: %v", err)
	}
}

func TestUseCertificateNeedsCoverageAndAnAppDomain(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.add("b.other.org", func(in *DomainAddIn) { in.Source = "upload" })
	c := g.addCert("wild", []string{"*.example.com"}, 90*24*time.Hour)
	if _, err := g.invoke(g.user(true), "domains.use_certificate", DomainUseCertIn{Name: "b.other.org", CertificateID: c.ID}); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "doesn't cover b.other.org") {
		t.Errorf("not covered: %v", err)
	}
	mustExec(t, g.st, `INSERT INTO domains(name, kind, created_at) VALUES ('panel.example.com', 'panel', 'x')`)
	if _, err := g.invoke(g.user(true), "domains.use_certificate", DomainUseCertIn{Name: "panel.example.com", CertificateID: c.ID}); !errors.Is(err, actions.ErrConflict) {
		t.Errorf("panel: %v", err)
	}
	if _, err := g.invoke(g.user(true), "domains.use_certificate", DomainUseCertIn{Name: "a.example.com", CertificateID: c.ID + 9}); !errors.Is(err, actions.ErrNotFound) {
		t.Errorf("missing certificate: %v", err)
	}
	// An automatic domain switches to the upload source with the choice, and is served.
	out := g.useCert("a.example.com", c.ID)
	if !out.Applied || out.Domain.Source != "upload" || out.Domain.CertificateName != "wild" || out.Domain.State != "secure" {
		t.Errorf("%+v", out)
	}
	if _, ok := g.certs.serving("a.example.com"); !ok {
		t.Error("the proxy does not hold the certificate")
	}
	// get names the domain with its state; list shows used_by and covers.
	got := g.must(domReadTok, "certificates.get", CertificateRefIn{Name: "wild"}).(CertificateGetOut)
	if len(got.Domains) != 1 || got.Domains[0].Domain.Name != "a.example.com" || strings.Join(got.Certificate.UsedBy, ",") != "a.example.com" ||
		strings.Join(got.Certificate.Covers, ",") != "a.example.com" {
		t.Errorf("%+v", got)
	}
}

// Replace puts every domain that uses the certificate, in name order, and then applies once.
func TestReplacePutsEveryUsingDomainThenAppliesOnce(t *testing.T) {
	g := newDomRig(t)
	g.add("b.example.com")
	g.add("a.example.com")
	c := g.addCert("wild", []string{"*.example.com"}, 90*24*time.Hour)
	g.useCert("b.example.com", c.ID)
	g.useCert("a.example.com", c.ID)
	g.certs.mu.Lock()
	g.certs.puts = nil
	g.certs.lists = 0
	g.certs.mu.Unlock()
	callsBefore := len(g.px.calls())
	chain, key := g.selfSignedFor([]string{"*.example.com", "example.com"}, 120*24*time.Hour)
	out := g.must(g.user(true), "certificates.replace", CertificateAddIn{Name: "wild", ChainPEM: chain, KeyPEM: key}).(CertificateChangeOut)
	if !out.Applied || out.Switched != 2 || out.Certificate.ID != c.ID || out.Certificate.SHA256 == c.SHA256 {
		t.Fatalf("%+v", out)
	}
	// The route list is unchanged by a replace, so the one pass through the apply path sends
	// nothing (the hash short-circuit): never more than one apply, and here exactly none.
	// Each put reached the agent before that pass, in name order, after ONE certificate list read.
	g.certs.mu.Lock()
	lists := g.certs.lists
	g.certs.mu.Unlock()
	if lists != 1 {
		t.Errorf("%d certificate list reads for one replace, want 1", lists)
	}
	calls := g.px.calls()
	if len(calls)-callsBefore != 0 {
		t.Fatalf("%d applies for one replace, want 0 (the route list is unchanged)", len(calls)-callsBefore)
	}
	g.certs.mu.Lock()
	puts := append([]string(nil), g.certs.puts...)
	g.certs.mu.Unlock()
	// One reconcile, then one put per domain, in name order. The reconcile may also put what
	// differs from the database, so the last two puts are the pair.
	if n := len(puts); n < 2 || strings.Join(puts[n-2:], ",") != "a.example.com,b.example.com" {
		t.Errorf("puts in name order: %v", puts)
	}
	for _, d := range []string{"a.example.com", "b.example.com"} {
		if sha, ok := g.certs.serving(d); !ok || sha == "" {
			t.Errorf("%s is not served", d)
		}
	}
	// The key keeps its AAD: it still opens through the domain.
	if lc, err := g.ds.LoadCertificate(context.Background(), "a.example.com"); err != nil || lc.SHA256 != out.Certificate.SHA256 {
		t.Errorf("load: %v", err)
	}
}

func TestReplaceRefusedWhenItWouldUncoverADomainAndReportsARefusedPut(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.add("b.example.com")
	c := g.addCert("wild", []string{"*.example.com"}, 90*24*time.Hour)
	g.useCert("a.example.com", c.ID)
	g.useCert("b.example.com", c.ID)
	before, _ := g.ds.GetStored(context.Background(), "wild")
	chain, key := g.selfSignedFor([]string{"a.example.com"}, 120*24*time.Hour)
	_, err := g.invoke(g.user(true), "certificates.replace", CertificateAddIn{Name: "wild", ChainPEM: chain, KeyPEM: key})
	if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "b.example.com") || strings.Contains(err.Error(), "a.example.com,") {
		t.Fatalf("%v", err)
	}
	if after, _ := g.ds.GetStored(context.Background(), "wild"); after.SHA256 != before.SHA256 {
		t.Error("a refused replace reached the store")
	}
	// A put the agent refuses: applied false, the notice names the domain, the flag is set.
	g.certs.mu.Lock()
	g.certs.putRefuse = true
	g.certs.mu.Unlock()
	chain, key = g.selfSignedFor([]string{"*.example.com"}, 120*24*time.Hour)
	out := g.must(g.user(true), "certificates.replace", CertificateAddIn{Name: "wild", ChainPEM: chain, KeyPEM: key}).(CertificateChangeOut)
	if out.Applied || !strings.Contains(out.Notice, "a.example.com") || !strings.Contains(out.Notice, "b.example.com") || !strings.Contains(out.Notice, "526") {
		t.Errorf("%+v", out)
	}
	for _, n := range []string{"a.example.com", "b.example.com"} {
		if d, err := g.ds.Get(context.Background(), n); err != nil || !d.CertPutRefused {
			t.Errorf("%s: cert_put_refused not set: %+v %v", n, d, err)
		}
	}
}

// delete: Target = the name; a wrong or missing Confirm is refused before anything runs; in use is a conflict.
func TestCertificateDeletePolicy(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	c := g.addCert("wild", []string{"*.example.com"}, 90*24*time.Hour)
	in := CertificateRefIn{Name: "wild"}
	for _, confirm := range []string{"", "wrong", "WILD", "wild "} {
		_, err := g.invokeOpts(g.user(true), "certificates.delete", in, actions.Options{Confirm: confirm})
		if !errors.Is(err, actions.ErrDenied) {
			t.Errorf("confirm %q: %v", confirm, err)
		}
		if _, err := g.ds.GetStored(context.Background(), "wild"); err != nil {
			t.Fatalf("confirm %q deleted the row: %v", confirm, err)
		}
	}
	g.useCert("a.example.com", c.ID)
	_, err := g.invokeOpts(g.user(true), "certificates.delete", in, actions.Options{Confirm: "wild"})
	if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "a.example.com") {
		t.Fatalf("in use: %v", err)
	}
	for _, k := range g.resolvedKeys() {
		if k == certAlertKey(c.ID) {
			t.Errorf("resolved %v for a refused delete", g.resolvedKeys())
		}
	}
	// Detach the last domain, then delete with the name as the confirmation: it runs and
	// resolves the certificate's alert at once.
	g.must(g.user(true), "domains.use_automatic", DomainRefIn{Name: "a.example.com"})
	if _, err := g.invokeOpts(g.user(true), "certificates.delete", in, actions.Options{Confirm: "wild"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ds.GetStored(context.Background(), "wild"); err == nil {
		t.Error("the row is still there")
	}
	key := certAlertKey(c.ID)
	got := 0
	for _, k := range g.resolvedKeys() {
		if k == key {
			got++
		}
	}
	if got != 2 { // once by use_automatic (the last domain left), once by delete
		t.Errorf("resolved %v, want %q twice", g.resolvedKeys(), key)
	}
}

// use_automatic only detaches: the stored certificate stays, and a kept old-table row is
// deleted in the same transaction (cases from step 6's populated database).
func TestUseAutomaticDetachesAndHandlesKeptOldRows(t *testing.T) {
	for _, mode := range []string{"plain", "refused put", "damaged row"} {
		t.Run(mode, func(t *testing.T) {
			g := newDomRig(t)
			g.add("up.example.com", func(in *DomainAddIn) { in.Source = "upload" })
			c := g.addCert("up", []string{"up.example.com"}, 90*24*time.Hour)
			if mode == "damaged row" {
				// What the move leaves for a row it could not open: no certificate, a flag, the old row.
				mustExec(t, g.st, `UPDATE domains SET cert_key_lost = 1 WHERE name = 'up.example.com'`)
			} else {
				g.useCert("up.example.com", c.ID)
			}
			if mode != "plain" {
				mustExec(t, g.st, `INSERT INTO domain_certificates(domain_id, chain_pem, key_ciphertext, sha256, issuer, sans_json, not_before, not_after, cloudflare_origin, actor_kind, actor_id, uploaded_at)
					VALUES ((SELECT id FROM domains WHERE name = 'up.example.com'), 'x', x'00', 'sha', 'i', '[]', 'x', 'x', 0, 'user', '1', 'x')`)
			}
			if mode == "refused put" {
				mustExec(t, g.st, `UPDATE domains SET cert_put_refused = 1 WHERE name = 'up.example.com'`)
			}
			// Tokens are still denied while a certificate or old row is held.
			if _, err := g.invoke(domAdmin, "domains.use_automatic", DomainRefIn{Name: "up.example.com"}); mode != "damaged row" && !errors.Is(err, actions.ErrDenied) {
				t.Errorf("a token detached it: %v", err)
			}
			out := g.must(g.user(true), "domains.use_automatic", DomainRefIn{Name: "up.example.com"}).(DomainChangeOut)
			if out.Domain.Source != "automatic" {
				t.Errorf("%+v", out.Domain)
			}
			d := g.domain("up.example.com")
			if d.CertSource != "acme" || d.CertificateID != 0 || d.CertKeyLost || d.CertPutRefused {
				t.Errorf("%+v", d)
			}
			var n int
			if err := g.st.R.QueryRow(`SELECT count(*) FROM domain_certificates`).Scan(&n); err != nil || n != 0 {
				t.Errorf("%d old rows left %v", n, err)
			}
			if _, err := g.ds.GetStored(context.Background(), "up"); err != nil {
				t.Errorf("the stored certificate was deleted: %v", err)
			}
		})
	}
}

// Detach, then resolve: the certificate's alert is resolved at once when its last domain leaves.
func TestDetachResolvesTheCertificateAlertAtOnce(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	g.add("b.example.com")
	c := g.addCert("wild", []string{"*.example.com"}, 10*24*time.Hour)
	g.useCert("a.example.com", c.ID)
	g.useCert("b.example.com", c.ID)
	g.must(g.user(true), "domains.use_automatic", DomainRefIn{Name: "a.example.com"})
	for _, k := range g.resolvedKeys() {
		if k == certAlertKey(c.ID) {
			t.Fatalf("resolved while b still uses it: %v", g.resolvedKeys())
		}
	}
	g.must(g.user(true), "domains.use_automatic", DomainRefIn{Name: "b.example.com"})
	found := false
	for _, k := range g.resolvedKeys() {
		found = found || k == certAlertKey(c.ID)
	}
	if !found {
		t.Errorf("not resolved: %v", g.resolvedKeys())
	}
	// Moving a domain to another certificate resolves the one it left.
	c2 := g.addCert("wild2", []string{"*.example.com"}, 90*24*time.Hour)
	g.useCert("a.example.com", c.ID)
	g.useCert("a.example.com", c2.ID)
	n := 0
	for _, k := range g.resolvedKeys() {
		if k == certAlertKey(c.ID) {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%v", g.resolvedKeys())
	}
}

func TestCertificateStatesAndAuditNeverHoldPEM(t *testing.T) {
	g := newDomRig(t)
	g.addCert("soon", []string{"soon.example.com"}, 10*24*time.Hour)
	g.addCert("fine", []string{"fine.example.com"}, 90*24*time.Hour)
	list := g.must(domReadTok, "certificates.list", struct{}{}).(CertificatesOut)
	st := map[string]string{}
	for _, c := range list.Certificates {
		st[c.Name] = c.State
	}
	if st["soon"] != "expiring" || st["fine"] != "valid" {
		t.Errorf("%v", st)
	}
	rows, err := g.st.R.Query(`SELECT args_json || COALESCE(error, '') FROM audit_log WHERE action LIKE 'certificates.%' OR action LIKE 'domains.use_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		if strings.Contains(s, "BEGIN") || strings.Contains(s, "PRIVATE") {
			t.Errorf("audit row holds PEM: %.200s", s)
		}
	}
}

// A replace with a certificate that is not near its end resolves the certificate's alert, and
// removing the last domain that uses a certificate resolves it too (review fix 7).
func TestReplaceAndRemoveResolveTheCertificateAlert(t *testing.T) {
	g := newDomRig(t)
	g.add("a.example.com")
	c := g.addCert("wild", []string{"*.example.com"}, 10*24*time.Hour) // near its end
	g.useCert("a.example.com", c.ID)
	count := func() int {
		n := 0
		for _, k := range g.resolvedKeys() {
			if k == certAlertKey(c.ID) {
				n++
			}
		}
		return n
	}
	before := count()
	chain, key := g.selfSignedFor([]string{"*.example.com"}, 10*24*time.Hour)
	g.must(g.user(true), "certificates.replace", CertificateAddIn{Name: "wild", ChainPEM: chain, KeyPEM: key})
	if count() != before {
		t.Error("a replace that is still near expiry resolved the alert")
	}
	chain, key = g.selfSignedFor([]string{"*.example.com"}, 120*24*time.Hour)
	g.must(g.user(true), "certificates.replace", CertificateAddIn{Name: "wild", ChainPEM: chain, KeyPEM: key})
	if count() != before+1 {
		t.Errorf("a replace with a fresh certificate did not resolve the alert: %v", g.resolvedKeys())
	}
	g.must(g.user(true), "domains.remove", DomainRefIn{Name: "a.example.com"})
	if count() != before+2 {
		t.Errorf("removing the last user did not resolve the alert: %v", g.resolvedKeys())
	}
	if _, err := g.ds.GetStored(context.Background(), "wild"); err != nil {
		t.Errorf("the stored certificate must stay: %v", err)
	}
}
