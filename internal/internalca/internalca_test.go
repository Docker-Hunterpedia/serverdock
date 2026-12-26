package internalca

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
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
			len(c.ExcludedIPRanges) != 2 || !slices.Equal(c.PermittedEmailAddresses, []string{"invalid"}) || !slices.Equal(c.PermittedURIDomains, []string{"invalid"}) ||
			len(c.ExcludedEmailAddresses)+len(c.ExcludedURIDomains) != 0 {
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

// What a stolen issuer key could try, asked of Go, OpenSSL and Java.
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
	inside := func(c *x509.Certificate) { c.DNSNames = []string{"wiki.corp.internal"} }
	// openssl is the error numbers that count as this refusal; none means OpenSSL accepts.
	const notPermitted, excluded, tooLong = "47", "48", "25"
	cases := []struct {
		name    string
		chain   []*x509.Certificate // the leaf first, then the authorities below the root
		eku     x509.ExtKeyUsage
		purpose string
		goWant  string // a part of Go's error; empty: accepted
		openssl []string
	}{
		{"a name inside", leaf(server, inside), server, "sslserver", "", nil},
		{"a name outside the zones", leaf(server, func(c *x509.Certificate) { c.DNSNames = []string{"bank.example.com"} }), server, "sslserver", "not permitted", []string{notPermitted}},
		{"a second name outside", leaf(server, func(c *x509.Certificate) { c.DNSNames = []string{"wiki.corp.internal", "bank.example.com"} }), server, "sslserver", "not permitted", []string{notPermitted}},
		{"an IPv4 address", leaf(server, func(c *x509.Certificate) { inside(c); c.IPAddresses = []net.IP{net.IPv4(192, 0, 2, 1)} }), server, "sslserver", "excluded", []string{excluded}},
		{"an IPv6 address", leaf(server, func(c *x509.Certificate) { inside(c); c.IPAddresses = []net.IP{net.ParseIP("2001:db8::1")} }), server, "sslserver", "excluded", []string{excluded}},
		{"an e-mail address", leaf(server, func(c *x509.Certificate) { inside(c); c.EmailAddresses = []string{"boss@example.com"} }), server, "sslserver", "not permitted", []string{notPermitted}},
		{"a URI", leaf(server, func(c *x509.Certificate) { inside(c); c.URIs = []*url.URL{uri} }), server, "sslserver", "not permitted", []string{notPermitted}},
		// OpenSSL and Java do not check the authorities' purpose, only the last certificate's:
		// docs/security.md, row 14, says so.
		// Its common name has spaces: Java holds one that reads as a host name to the DNS zones,
		// which a signer need not choose.
		{"a code-signing certificate", leaf(x509.ExtKeyUsageCodeSigning, func(c *x509.Certificate) { c.Subject = pkix.Name{CommonName: "A Signed Tool"} }), x509.ExtKeyUsageCodeSigning, "codesign", "incompatible key usage", nil},
		{"another CA below it", []*x509.Certificate{issue(sub, subKey, &newKey(t).PublicKey, &x509.Certificate{DNSNames: []string{"wiki.corp.internal"}, ExtKeyUsage: []x509.ExtKeyUsage{server}}), sub, issuer}, server, "sslserver", "too many intermediates", []string{tooLong}},
	}
	dir := t.TempDir()
	write := func(name string, certs ...*x509.Certificate) string {
		t.Helper()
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
		if c.goWant == "" && err != nil || c.goWant != "" && (err == nil || !strings.Contains(err.Error(), c.goWant)) {
			t.Errorf("Go, %s: %v, want %q", c.name, err, c.goWant)
		}
	}

	t.Run("OpenSSL", func(t *testing.T) {
		openssl, err := exec.LookPath("openssl")
		if err != nil {
			t.Skip("no openssl")
		}
		for _, c := range cases {
			args := []string{"verify", "-x509_strict", "-CAfile", rootFile, "-untrusted", write("inter.pem", c.chain[1:]...), "-purpose", c.purpose, write("leaf.pem", c.chain[0])}
			out, err := exec.Command(openssl, args...).CombinedOutput()
			// An older OpenSSL does not know every purpose; that case is then not asked.
			if strings.Contains(strings.ToLower(string(out)), "invalid purpose") {
				t.Logf("%s: not asked, this openssl has no purpose %s", c.name, c.purpose)
				continue
			}
			if c.openssl == nil {
				if err != nil {
					t.Errorf("%s: refused, want accepted:\n%s", c.name, out)
				}
				continue
			}
			reason := slices.ContainsFunc(c.openssl, func(n string) bool { return strings.Contains(string(out), "error "+n+" at ") })
			if err == nil || !reason {
				t.Errorf("%s: %v, want error %v:\n%s", c.name, err, c.openssl, out)
			}
		}
	})

	t.Run("Java", func(t *testing.T) {
		keytool, err := exec.LookPath("keytool")
		if err != nil {
			t.Skip("no keytool")
		}
		java, err := exec.LookPath("java")
		if err != nil {
			t.Skip("no java")
		}
		store := filepath.Join(dir, "trust.p12")
		if out, err := exec.Command(keytool, "-importcert", "-noprompt", "-alias", "root", "-file", rootFile, "-keystore", store, "-storetype", "PKCS12", "-storepass", "changeit").CombinedOutput(); err != nil {
			t.Fatalf("keytool does not take the root: %v\n%s", err, out)
		}
		source := filepath.Join(dir, "Verify.java")
		if err := os.WriteFile(source, []byte(javaVerify), 0o600); err != nil {
			t.Fatal(err)
		}
		args := []string{source, store}
		for i, c := range cases {
			kind := "server"
			if c.eku == x509.ExtKeyUsageCodeSigning {
				kind = "code"
			}
			args = append(args, kind, write(fmt.Sprintf("chain%d.pem", i), c.chain...))
		}
		out, err := exec.Command(java, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("java: %v\n%s", err, out)
		}
		var lines []string
		for l := range strings.Lines(string(out)) {
			if v, ok := strings.CutPrefix(strings.TrimSpace(l), "result "); ok {
				lines = append(lines, v)
			}
		}
		if len(lines) != len(cases) {
			t.Fatalf("java answered %d of %d:\n%s", len(lines), len(cases), out)
		}
		for i, c := range cases {
			accepted := c.openssl == nil // Java accepts and refuses what OpenSSL does.
			if accepted && lines[i] != "accepted" || !accepted && !strings.HasPrefix(lines[i], javaReason(c.openssl[0])) {
				t.Errorf("%s: %s", c.name, lines[i])
			}
		}
	})
}

// javaReason is Java's name for the refusal that OpenSSL numbers.
func javaReason(opensslError string) string {
	if opensslError == "25" {
		return "PATH_TOO_LONG:"
	}
	return "INVALID_NAME:"
}

// javaVerify checks each chain (leaf first) against the trust store with Java's PKIX validator
// and prints one result line for each.
const javaVerify = `import java.io.*;
import java.security.*;
import java.security.cert.*;
import java.security.cert.Certificate;
import java.util.*;

public class Verify {
    public static void main(String[] args) throws Exception {
        KeyStore store = KeyStore.getInstance("PKCS12");
        try (InputStream in = new FileInputStream(args[0])) {
            store.load(in, "changeit".toCharArray());
        }
        CertificateFactory factory = CertificateFactory.getInstance("X.509");
        for (int i = 1; i < args.length; i += 2) {
            try (InputStream in = new FileInputStream(args[i + 1])) {
                List<Certificate> chain = new ArrayList<>(factory.generateCertificates(in));
                PKIXParameters parameters = new PKIXParameters(store);
                parameters.setRevocationEnabled(false);
                X509CertSelector leaf = new X509CertSelector();
                leaf.setExtendedKeyUsage(Set.of(args[i].equals("code") ? "1.3.6.1.5.5.7.3.3" : "1.3.6.1.5.5.7.3.1"));
                parameters.setTargetCertConstraints(leaf);
                CertPathValidator.getInstance("PKIX").validate(factory.generateCertPath(chain), parameters);
                System.out.println("result accepted");
            } catch (CertPathValidatorException e) {
                System.out.println("result " + e.getReason() + ": " + e.getMessage());
            }
        }
    }
}
`
