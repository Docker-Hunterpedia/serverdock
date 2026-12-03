package proxy

import (
	"crypto/x509"
	"errors"
	"testing"
	"time"

	"github.com/caddyserver/certmagic"
)

func withCerts(t *testing.T, certs map[string][]certmagic.Certificate) {
	t.Helper()
	old := matchingCerts
	matchingCerts = func(name string) []certmagic.Certificate { return certs[name] }
	resetTrust()
	t.Cleanup(func() { matchingCerts = old; resetTrust() })
}

func withRoots(t *testing.T, f func() (*x509.CertPool, error)) {
	t.Helper()
	old := systemRoots
	systemRoots = f
	resetTrust()
	t.Cleanup(func() { systemRoots = old; resetTrust() })
}

func TestTrustedNeedsSystemRootsAndTheName(t *testing.T) {
	p := newTestPKI(t)
	other := newTestPKI(t) // a root the system does not know
	good := p.cert(t, "app.example.com", time.Hour)
	withCerts(t, map[string][]certmagic.Certificate{
		"app.example.com":     {good},
		"wrong.example.com":   {good}, // a certificate for another name
		"private.example.com": {other.cert(t, "private.example.com", time.Hour)},
		"expired.example.com": {p.cert(t, "expired.example.com", -time.Hour)},
	})
	withRoots(t, func() (*x509.CertPool, error) { return p.pool, nil })
	for name, want := range map[string]bool{
		"app.example.com":     true,
		"wrong.example.com":   false, // DNSName must match the certificate
		"private.example.com": false, // present but not trusted
		"expired.example.com": false,
		"none.example.com":    false,
	} {
		if got := trusted(name); got != want {
			t.Errorf("trusted(%s) = %v, want %v", name, got, want)
		}
	}
	if !present("private.example.com") || present("expired.example.com") || present("none.example.com") {
		t.Error("present: a private certificate is present, an expired managed one and no certificate are not")
	}
	// A host with no system roots never trusts anything.
	withRoots(t, func() (*x509.CertPool, error) { return x509.NewCertPool(), nil })
	if trusted("app.example.com") || !NoSystemRoots() {
		t.Error("trusted with an empty pool")
	}
	withRoots(t, func() (*x509.CertPool, error) { return nil, errors.New("no roots") })
	if trusted("app.example.com") || !NoSystemRoots() {
		t.Error("trusted with no pool")
	}
}

func TestPanelLeafIsNeverAManagedCertificate(t *testing.T) {
	p := newTestPKI(t)
	c := p.cert(t, "app.example.com", time.Hour)
	withCerts(t, map[string][]certmagic.Certificate{"app.example.com": {c}})
	withRoots(t, func() (*x509.CertPool, error) { return p.pool, nil })
	der := c.Certificate.Certificate[0]
	panelLeafDER.Store(&der)
	defer panelLeafDER.Store(nil)
	if present("app.example.com") || trusted("app.example.com") {
		t.Error("the panel leaf counted as a managed certificate")
	}
}

func TestTrustCacheClearedOnLoad(t *testing.T) {
	p := newTestPKI(t)
	withCerts(t, map[string][]certmagic.Certificate{"app.example.com": {p.cert(t, "app.example.com", time.Hour)}})
	calls := 0
	withRoots(t, func() (*x509.CertPool, error) { calls++; return p.pool, nil })
	for i := 0; i < 5; i++ {
		if !trusted("app.example.com") {
			t.Fatal("not trusted")
		}
	}
	if calls != 1 || len(trustCache.m) != 1 {
		t.Fatalf("the pool was read %d times, the cache holds %d verdicts", calls, len(trustCache.m))
	}
	// A successful load through the Applier clears the verdicts and the pool.
	f := &fakeLoad{}
	ap := started(t, f, TLSPart{})
	if len(trustCache.m) != 0 {
		t.Error("Start left a verdict in the cache")
	}
	_ = trusted("app.example.com")
	if _, err := ap.ApplyDesired(t.Context(), domainDesired("10.0.0.2:80", "a.example.com"), false); err != nil {
		t.Fatal(err)
	}
	if len(trustCache.m) != 0 || trustCache.known {
		t.Error("a load left the trust cache filled")
	}
	// A failed load leaves it alone.
	_ = trusted("app.example.com")
	f.failTLS = func(Config) bool { return true }
	_, _ = ap.ApplyDesired(t.Context(), domainDesired("10.0.0.2:80", "a.example.com", "b.example.com"), false)
	if len(trustCache.m) != 1 {
		t.Error("a failed load cleared the cache")
	}
}
