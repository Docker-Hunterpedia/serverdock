package internalca

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestZones(t *testing.T) {
	panel := []string{"panel.example.com", "Admin.corp.lan"}
	for _, ok := range [][]string{{"corp.internal"}, {"internal"}, {"lan"}, {"home.arpa"}, {"my.home.arpa"}, {"Corp.Example.com."}, {"other.example.com", "x.local"}} {
		if _, err := Zones(ok, panel[:1]); err != nil {
			t.Errorf("%v: %v", ok, err)
		}
	}
	for _, bad := range [][]string{nil, {""}, {"com"}, {"co.uk"}, {"corp"}, {"github.io"}, {"*.corp.internal"}, {"10.0.0.1"}, {"a b.internal"}, {"corp.test"},
		{"panel.example.com"}, {"example.com"}, {"corp.lan"}, {"lan"}, {"kobe.jp"}, {"compute.amazonaws.com"}, make([]string, MaxZones+1)} {
		if z, err := Zones(bad, panel); err == nil {
			t.Errorf("%q: accepted as %v", bad, z)
		}
	}
	// The panel's name is found in any spelling, and a name that cannot be read refuses all.
	for _, h := range []string{"panel.münchen.de", "PANEL.münchen.de.", "panel.xn--mnchen-3ya.de:8443"} {
		if z, err := Zones([]string{"münchen.de"}, []string{h}); err == nil {
			t.Errorf("panel host %q: accepted %v", h, z)
		}
	}
	if z, err := Zones([]string{"corp.internal"}, []string{"not a host"}); err == nil {
		t.Errorf("unreadable panel host: accepted %v", z)
	}
	if _, err := Zones([]string{"corp.internal"}, []string{"localhost", "panel", "127.0.0.1:8443", "[::1]:8443"}); err != nil {
		t.Errorf("hosts no zone can hold: %v", err)
	}
	// A zone below the panel's domain is fine: the panel is not inside it.
	got, err := Zones([]string{"b.panel.example.com", "A.internal", "a.internal"}, panel)
	if err != nil || !slices.Equal(got, []string{"a.internal", "b.panel.example.com"}) {
		t.Errorf("%v %v", got, err)
	}
}

func parse(t *testing.T, chain string) []*x509.Certificate {
	t.Helper()
	var out []*x509.Certificate
	for b, rest := pem.Decode([]byte(chain)); b != nil; b, rest = pem.Decode(rest) {
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestCreateAndSign(t *testing.T) {
	now := time.Now()
	ca, err := New("home", []string{"corp.internal", "lan"}, now)
	if err != nil {
		t.Fatal(err)
	}
	root, issuer := parse(t, ca.RootPEM)[0], parse(t, ca.IssuerPEM)[0]
	for _, c := range []*x509.Certificate{root, issuer} {
		constraints := false
		for _, e := range c.Extensions {
			if e.Id.String() == "2.5.29.30" {
				constraints = e.Critical
			}
		}
		if !constraints || !c.IsCA || c.KeyUsage != x509.KeyUsageCertSign || !slices.Equal(c.ExtKeyUsage, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}) ||
			len(c.ExcludedIPRanges) != 2 || !slices.Equal(c.ExcludedEmailAddresses, []string{""}) || !slices.Equal(c.ExcludedURIDomains, []string{""}) {
			t.Errorf("%s: the limits are not all there", c.Subject.CommonName)
		}
		if !c.NotAfter.Equal(ca.NotAfter) || c.NotAfter.Sub(now) < CALifetime-time.Minute {
			t.Errorf("%s ends %v", c.Subject.CommonName, c.NotAfter)
		}
	}
	if issuer.MaxPathLen != 0 || !issuer.MaxPathLenZero || root.MaxPathLen != 1 {
		t.Errorf("path lengths %d %d", root.MaxPathLen, issuer.MaxPathLen)
	}
	// The key that is kept is the issuer's; nothing in the answer signs as the root.
	kb, _ := pem.Decode(ca.IssuerKey)
	if kb == nil || kb.Type != "PRIVATE KEY" {
		t.Fatal("the kept key is not PEM")
	}
	key, err := x509.ParsePKCS8PrivateKey(kb.Bytes)
	if err != nil || !key.(*ecdsa.PrivateKey).PublicKey.Equal(issuer.PublicKey) || key.(*ecdsa.PrivateKey).PublicKey.Equal(root.PublicKey) {
		t.Fatal("the kept key is not the issuer's", err)
	}

	roots := x509.NewCertPool()
	roots.AddCert(root)
	for _, host := range []string{"wiki.corp.internal", "*.corp.internal", "nas.lan", "a-very-long-name-of-a-service-that-needs-no-common-name.corp.internal"} {
		chain, err := Sign(ca.IssuerPEM, ca.IssuerKey, &newKey(t).PublicKey, host, now)
		if err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		certs := parse(t, chain)
		leaf := certs[0]
		if len(certs) != 2 || !slices.Equal(leaf.DNSNames, []string{host}) || leaf.IsCA || leaf.KeyUsage != x509.KeyUsageDigitalSignature ||
			!slices.Equal(leaf.ExtKeyUsage, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}) || len(leaf.IPAddresses)+len(leaf.URIs)+len(leaf.EmailAddresses) != 0 {
			t.Errorf("%s: %+v", host, leaf.DNSNames)
		}
		if d := leaf.NotAfter.Sub(now); d > LeafLifetime || d < LeafLifetime-time.Minute {
			t.Errorf("%s lasts %v", host, d)
		}
		inter := x509.NewCertPool()
		inter.AddCert(certs[1])
		name := strings.Replace(host, "*", "x", 1)
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, DNSName: name}); err != nil {
			t.Errorf("%s does not verify: %v", host, err)
		}
	}
	if _, err := Sign(ca.IssuerPEM, ca.IssuerKey, &newKey(t).PublicKey, "wiki.other.internal", now); err == nil {
		t.Error("a name outside the zones was signed")
	}
	// Near its end the authority signs no longer than it lasts.
	late := ca.NotAfter.Add(-time.Hour)
	chain, err := Sign(ca.IssuerPEM, ca.IssuerKey, &newKey(t).PublicKey, "nas.lan", late)
	if err != nil || !parse(t, chain)[0].NotAfter.Equal(ca.NotAfter) {
		t.Errorf("near the end: %v", err)
	}
	if _, err := Sign(ca.IssuerPEM, ca.IssuerKey, &newKey(t).PublicKey, "nas.lan", ca.NotAfter.Add(time.Hour)); err == nil {
		t.Error("an ended authority signed")
	}
}

// What a stolen issuer key could try: Go's verifier and OpenSSL refuse each.
func TestTheLimitsHoldForOtherSigners(t *testing.T) {
	now := time.Now()
	ca, err := New("home", []string{"corp.internal"}, now)
	if err != nil {
		t.Fatal(err)
	}
	root, issuer := parse(t, ca.RootPEM)[0], parse(t, ca.IssuerPEM)[0]
	kb, _ := pem.Decode(ca.IssuerKey)
	parsed, err := x509.ParsePKCS8PrivateKey(kb.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	issue := func(parent *x509.Certificate, signer *ecdsa.PrivateKey, pub any, tpl *x509.Certificate) *x509.Certificate {
		t.Helper()
		tpl.SerialNumber, tpl.NotBefore, tpl.NotAfter = big.NewInt(time.Now().UnixNano()), now.Add(-time.Minute), now.Add(time.Hour)
		der, err := x509.CreateCertificate(rand.Reader, tpl, parent, pub, signer)
		if err != nil {
			t.Fatal(err)
		}
		c, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	leaf := func(eku x509.ExtKeyUsage, edit func(*x509.Certificate)) []*x509.Certificate {
		tpl := &x509.Certificate{ExtKeyUsage: []x509.ExtKeyUsage{eku}, KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true}
		edit(tpl)
		return []*x509.Certificate{issue(issuer, parsed.(*ecdsa.PrivateKey), &newKey(t).PublicKey, tpl), issuer}
	}
	subKey := newKey(t)
	sub := issue(issuer, parsed.(*ecdsa.PrivateKey), &subKey.PublicKey, &x509.Certificate{Subject: pkix.Name{CommonName: "another"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign})
	uri, _ := url.Parse("spiffe://evil.example.com/x")
	server := x509.ExtKeyUsageServerAuth
	cases := []struct {
		name    string
		chain   []*x509.Certificate // the leaf first, then the authorities below the root
		eku     x509.ExtKeyUsage
		purpose string
		refused bool
	}{
		{"a name inside", leaf(server, func(c *x509.Certificate) { c.DNSNames = []string{"wiki.corp.internal"} }), server, "sslserver", false},
		{"a name outside the zones", leaf(server, func(c *x509.Certificate) { c.DNSNames = []string{"bank.example.com"} }), server, "sslserver", true},
		{"a second name outside", leaf(server, func(c *x509.Certificate) { c.DNSNames = []string{"wiki.corp.internal", "bank.example.com"} }), server, "sslserver", true},
		{"an IPv4 address", leaf(server, func(c *x509.Certificate) { c.IPAddresses = []net.IP{net.IPv4(192, 0, 2, 1)} }), server, "sslserver", true},
		{"an IPv6 address", leaf(server, func(c *x509.Certificate) { c.IPAddresses = []net.IP{net.ParseIP("2001:db8::1")} }), server, "sslserver", true},
		// An e-mail and a URI name go with their own purpose, which the authorities do not carry.
		{"an e-mail address", leaf(x509.ExtKeyUsageEmailProtection, func(c *x509.Certificate) { c.EmailAddresses = []string{"boss@example.com"} }), x509.ExtKeyUsageEmailProtection, "smimesign", true},
		{"a URI", leaf(x509.ExtKeyUsageClientAuth, func(c *x509.Certificate) { c.URIs = []*url.URL{uri} }), x509.ExtKeyUsageClientAuth, "sslclient", true},
		{"a code-signing certificate", leaf(x509.ExtKeyUsageCodeSigning, func(c *x509.Certificate) { c.Subject = pkix.Name{CommonName: "tool"} }), x509.ExtKeyUsageCodeSigning, "codesign", true},
		{"another CA below it", []*x509.Certificate{issue(sub, subKey, &newKey(t).PublicKey, &x509.Certificate{DNSNames: []string{"wiki.corp.internal"}, ExtKeyUsage: []x509.ExtKeyUsage{server}}), sub, issuer}, server, "sslserver", true},
	}
	openssl, _ := exec.LookPath("openssl")
	dir := t.TempDir()
	write := func(name string, certs ...*x509.Certificate) string {
		var b []byte
		for _, c := range certs {
			b = append(b, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	rootFile := write("root.pem", root)
	for _, c := range cases {
		roots, inter := x509.NewCertPool(), x509.NewCertPool()
		roots.AddCert(root)
		for _, x := range c.chain[1:] {
			inter.AddCert(x)
		}
		_, err := c.chain[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, KeyUsages: []x509.ExtKeyUsage{c.eku}})
		if (err != nil) != c.refused {
			t.Errorf("Go, %s: refused %v (%v), want %v", c.name, err != nil, err, c.refused)
		}
		if openssl == "" {
			continue
		}
		args := []string{"verify", "-x509_strict", "-CAfile", rootFile, "-untrusted", write("inter.pem", c.chain[1:]...), "-purpose", c.purpose, write("leaf.pem", c.chain[0])}
		out, err := exec.Command(openssl, args...).CombinedOutput()
		if (err != nil) != c.refused {
			t.Errorf("OpenSSL, %s: refused %v, want %v:\n%s", c.name, err != nil, c.refused, out)
		}
	}
	if openssl == "" {
		t.Skip("no openssl: only Go's verifier was asked")
	}
}
