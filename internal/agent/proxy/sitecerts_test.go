package proxy

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io/fs"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type siteCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newSiteCA(t *testing.T) siteCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Company CA"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(240 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return siteCA{c, key}
}

// sign answers a signing request with a chain; edit changes what the CA puts in.
func (ca siteCA) sign(t *testing.T, csrPEM string, edit func(*x509.Certificate)) string {
	t.Helper()
	b, _ := pem.Decode([]byte(csrPEM))
	req, err := x509.ParseCertificateRequest(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: serial, DNSNames: req.DNSNames, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(100 * time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if edit != nil {
		edit(tpl)
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca.cert, req.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})) +
		string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw}))
}

func openSites(t *testing.T, data string) *SiteCerts {
	t.Helper()
	t.Cleanup(func() { siteMap.Store(nil); staleSites.Store(nil) })
	return OpenSiteCerts(data, slog.New(slog.DiscardHandler))
}

func servedSerial(name string) string {
	c := usableUpload(name)
	if c == nil {
		return ""
	}
	return c.Leaf.SerialNumber.String()
}

func TestSiteCertificates(t *testing.T) {
	data, ca := t.TempDir(), newSiteCA(t)
	s := openSites(t, data)
	const host = "app.corp.example.com"
	csr, err := s.Request(host)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(csr, "PRIVATE") {
		t.Fatal("the request holds a key")
	}
	if s.Has(host) || servedSerial(host) != "" {
		t.Fatal("a request alone serves nothing")
	}
	next := filepath.Join(data, "site-certs", siteHash(host)+".next")
	if fi, err := os.Stat(next); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatal(fi, err)
	}
	keyPEM, err := os.ReadFile(next)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Install(host, ca.sign(t, csr, nil)); err != nil {
		t.Fatal(err)
	}
	first := servedSerial(host)
	if first == "" || !s.Has(host) {
		t.Fatal("the installed certificate is not served")
	}
	if _, err := os.Stat(next); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the waiting key was kept")
	}
	pemFile := filepath.Join(data, "site-certs", siteHash(host)+".pem")
	if fi, err := os.Stat(pemFile); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatal(fi, err)
	}
	for _, u := range ListCertificates() {
		if u.Host == host {
			t.Error("a certificate of this server is listed as an upload: the panel would drop it")
		}
	}

	// The same chain again, as after a lost answer.
	b, err := os.ReadFile(pemFile)
	if err != nil {
		t.Fatal(err)
	}
	same := string(b[:bytes.Index(b, []byte("-----BEGIN PRIVATE KEY"))])
	if err := s.Install(host, same); err != nil || servedSerial(host) != first {
		t.Fatal("the same certificate again:", err)
	}

	// Renewal: the old one serves until the new one is in; every refusal leaves it.
	csr2, err := s.Request(host)
	if err != nil {
		t.Fatal(err)
	}
	if servedSerial(host) != first {
		t.Fatal("a new request changed what is served")
	}
	otherCSR, err := s.Request("other.corp.example.com")
	if err != nil {
		t.Fatal(err)
	}
	for name, chain := range map[string]string{
		"another key":  ca.sign(t, csr, nil),
		"another name": ca.sign(t, otherCSR, nil),
		"a CA":         ca.sign(t, csr2, func(c *x509.Certificate) { c.IsCA, c.BasicConstraintsValid = true, true }),
		"expired": ca.sign(t, csr2, func(c *x509.Certificate) {
			c.NotBefore, c.NotAfter = time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)
		}),
		"not yet":       ca.sign(t, csr2, func(c *x509.Certificate) { c.NotBefore = time.Now().Add(time.Hour) }),
		"a pasted key":  string(keyPEM),
		"not for a web": ca.sign(t, csr2, func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth} }),
	} {
		err := s.Install(host, chain)
		if !errors.Is(err, ErrCertRefused) {
			t.Errorf("%s: %v", name, err)
		} else if strings.Contains(err.Error(), "PRIVATE") || strings.Contains(err.Error(), strings.Split(string(keyPEM), "\n")[1]) {
			t.Errorf("%s: the error holds a key: %v", name, err)
		}
		if servedSerial(host) != first {
			t.Fatalf("%s: the certificate in use changed", name)
		}
	}
	if err := s.Install(host, ca.sign(t, csr2, nil)); err != nil || servedSerial(host) == first {
		t.Fatal("the renewed certificate is not served:", err)
	}
	second := servedSerial(host)

	// A restart, without the panel.
	siteMap.Store(nil)
	s = openSites(t, data)
	if servedSerial(host) != second || !s.Has(host) || s.Has("other.corp.example.com") {
		t.Fatal("after a restart:", servedSerial(host))
	}

	// A route list without the name stops it; listing it again serves it.
	markStaleUploads(nil)
	if servedSerial(host) != "" || !s.Has(host) {
		t.Fatal("a name that is no upload any more is still answered with it")
	}
	markStaleUploads([]string{host})
	if servedSerial(host) != second {
		t.Fatal("listing the name again does not serve it")
	}

	// Removing deletes both files.
	if err := s.Install(host, ""); err != nil || s.Has(host) || servedSerial(host) != "" {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(data, "site-certs", siteHash(host)+"*")); len(left) != 0 {
		t.Error(left)
	}
}

func TestSiteCertificateWildcardAndLimit(t *testing.T) {
	data, ca := t.TempDir(), newSiteCA(t)
	s := openSites(t, data)
	csr, err := s.Request("*.corp.example.com")
	if err != nil {
		t.Fatal(err)
	}
	// Exactly that wildcard.
	if err := s.Install("*.corp.example.com", ca.sign(t, csr, func(c *x509.Certificate) { c.DNSNames = []string{"a.corp.example.com"} })); !errors.Is(err, ErrCertRefused) {
		t.Fatal(err)
	}
	if err := s.Install("*.corp.example.com", ca.sign(t, csr, nil)); err != nil {
		t.Fatal(err)
	}
	s = openSites(t, data)
	if !s.Has("*.corp.example.com") {
		t.Fatal("the wildcard is not read back")
	}
	for i := range MaxSiteCerts - 1 {
		if err := os.WriteFile(filepath.Join(data, "site-certs", siteHash(strings.Repeat("a", 1+i%50)+string(rune('a'+i/50))+".example")+".next"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Request("one-more.example.com"); !errors.Is(err, ErrCertRefused) {
		t.Fatal(err)
	}
	if _, err := s.Request("*.corp.example.com"); err != nil {
		t.Fatal("a renewal at the limit:", err)
	}
	for _, bad := range []string{"", "../x", "a b", "A.Example"} {
		if _, err := s.Request(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// A kill during a write leaves a temporary file with a key; a request nobody signed leaves a
// waiting one. Neither stays for good.
func TestSiteCertificateLeftovers(t *testing.T) {
	data := t.TempDir()
	s := openSites(t, data)
	for _, h := range []string{"old.example.com", "new.example.com"} {
		if _, err := s.Request(h); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(data, "site-certs")
	tmp := filepath.Join(dir, ".tmp-123")
	if err := os.WriteFile(tmp, []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, siteHash("old.example.com")+".next")
	past := time.Now().Add(-91 * 24 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	openSites(t, data)
	for _, gone := range []string{tmp, old} {
		if _, err := os.Stat(gone); !errors.Is(err, fs.ErrNotExist) {
			t.Error("kept:", filepath.Base(gone), err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, siteHash("new.example.com")+".next")); err != nil {
		t.Error("a waiting key of today was dropped:", err)
	}
}

// Nothing removes the certificate of a removed domain: one that ended long ago goes by itself.
func TestSiteCertificateLongExpiredIsRemoved(t *testing.T) {
	data := t.TempDir()
	s := openSites(t, data)
	const host = "gone.example.com"
	csr, err := s.Request(host)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Install(host, newSiteCA(t).sign(t, csr, nil)); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(data, "site-certs", siteHash(host)+".pem")
	end := time.Now().Add(100 * time.Hour) // what sign gives
	for _, c := range []struct {
		after time.Duration
		kept  bool
	}{{89 * 24 * time.Hour, true}, {91 * 24 * time.Hour, false}} {
		s.now = func() time.Time { return end.Add(c.after) }
		s.sweep(false)
		if _, err := os.Stat(file); (err == nil) != c.kept || s.Has(host) != c.kept {
			t.Errorf("%v after its end: %v, served %v", c.after, err, s.Has(host))
		}
	}
}
