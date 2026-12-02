package proxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// Tests that need a real ACME CA (Pebble, pebble_test.go). They skip, with the
// reason, when Pebble is not available. Plan 0006 step 11 adds the pinned CI image.

// pebbleSite is a site whose listeners are the ports Pebble validates against.
func pebbleSite(t *testing.T, popts pebbleOpts, base TLSPart) (*site, *pebble) {
	t.Helper()
	needPebble(t)
	httpPort, tlsPort := freePort(t), freePort(t)
	if popts.httpPort == 0 {
		popts.httpPort = httpPort
	}
	if popts.tlsPort == 0 {
		popts.tlsPort = tlsPort
	}
	p := startPebble(t, popts)
	base.ACME.Directory, base.ACME.CARootFile = p.dirURL, p.root
	s := newSite(t, base, func(c *Config) {
		c.Listen, c.Panel.Listen = ":"+strconv.Itoa(httpPort), ":"+strconv.Itoa(tlsPort)
	})
	return s, p
}

// servedCert returns the leaf the :443 listener presents for sni.
func servedCert(s *site, sni string) (*x509.Certificate, error) {
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", "127.0.0.1:"+portOfAddr(s.cfg.Panel.Listen),
		&tls.Config{ServerName: sni, InsecureSkipVerify: true})
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return c.ConnectionState().PeerCertificates[0], nil
}

func isManaged(s *site, name string) bool {
	c, err := servedCert(s, name)
	return err == nil && len(c.DNSNames) > 0 && c.DNSNames[0] == name && c.Issuer.CommonName != "localhost"
}

func waitUntil(t *testing.T, d time.Duration, what string, f func() bool) {
	t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if f() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// HTTP-01 reaches the HTTPS server (Cloudflare follows its own redirect there):
// Pebble's HTTP-01 port is a redirector to https://name:<our 443>, and the
// TLS-ALPN-01 port is closed, so only HTTP-01 over :443 can succeed.
func TestChallengeAnsweredOnTheHTTPSServer(t *testing.T) {
	needPebble(t)
	httpsPort := freePort(t)
	redirectHits := new(atomic.Int64)
	// A wildcard listener, like every other listener the Pebble tests give Pebble: Pebble
	// resolves the AAAA record (::1, challtestsrv's default) before the A record and dials
	// only the FIRST address, with no fall-back to IPv4 (pebble va.go fetchHTTP). On a host
	// with ::1 (the CI runner) a listener on 127.0.0.1 alone is never reached.
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	name := "redir.example.com"
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectHits.Add(1)
		http.Redirect(w, r, fmt.Sprintf("https://%s:%d%s", name, httpsPort, r.URL.Path), http.StatusPermanentRedirect)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	closedTLS := freePort(t)
	p := startPebble(t, pebbleOpts{httpPort: ln.Addr().(*net.TCPAddr).Port, tlsPort: closedTLS})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Pebble log:\n%s", p.Log())
		}
	})
	tl := TLSPart{Domains: []Domain{{Host: name, Static: NotRunning()}}, ACME: ACME{Directory: p.dirURL, CARootFile: p.root}}
	s := newSite(t, tl, func(c *Config) {
		c.Listen, c.Panel.Listen = ":"+strconv.Itoa(freePort(t)), ":"+strconv.Itoa(httpsPort)
	})
	waitUntil(t, 60*time.Second, "a certificate through HTTP-01 on :443", func() bool { return isManaged(s, name) })
	if redirectHits.Load() == 0 || p.issued() != 1 {
		t.Errorf("redirector hits %d, issued %d", redirectHits.Load(), p.issued())
	}
}

// A failed domain change keeps the working domains and their certificates
// serving, with zero evictions (D3). The CA root file is removed after the
// precheck, the one load-time failure the spike found (V5).
func TestFailedDomainChangeKeepsWorkingDomainsServing(t *testing.T) {
	s, p := pebbleSite(t, pebbleOpts{}, TLSPart{})
	good := "good.example.com"
	tl := TLSPart{Domains: []Domain{{Host: good, Upstream: hostPort(s.app)}}, ACME: ACME{Directory: p.dirURL, CARootFile: p.root}}
	s.apply(t, Desired{TLS: tl})
	waitUntil(t, 60*time.Second, "the first certificate", func() bool { return isManaged(s, good) })
	before, _ := servedCert(s, good)
	issued := p.issued()

	// The root file disappears after the precheck: Caddy's load fails.
	root := p.root
	data, _ := os.ReadFile(root)
	realLoad := s.ap.load
	s.ap.load = func(c Config) error {
		_ = os.Rename(root, root+".gone")
		defer func() { _ = os.Rename(root+".gone", root) }()
		return realLoad(c)
	}
	_ = data
	tl2 := tl
	tl2.Domains = append(append([]Domain{}, tl.Domains...), Domain{Host: "new.example.com", Upstream: hostPort(s.app)})
	res, err := s.ap.ApplyDesired(context.Background(), Desired{TLS: tl2}, false)
	if err != nil || res.ConfigError == "" {
		t.Fatalf("%v %+v", err, res)
	}
	// The working domain still serves its certificate and its app.
	after, err := servedCert(s, good)
	if err != nil || after.SerialNumber.Cmp(before.SerialNumber) != 0 {
		t.Fatalf("the certificate changed or vanished: %v", err)
	}
	if resp, body := s.tlsDo(t, good, good, "/", nil); resp.StatusCode != 200 || body != "app:"+good {
		t.Errorf("%d %q", resp.StatusCode, body)
	}
	if !present(good) || p.issued() != issued {
		t.Errorf("present %v, issued %d -> %d (a re-issue is an eviction)", present(good), issued, p.issued())
	}
	// And the panel keeps serving.
	if resp, body := s.tlsDo(t, "localhost", "127.0.0.1", "/", nil); resp.StatusCode != 200 || body != "control plane" {
		t.Errorf("panel: %d %q", resp.StatusCode, body)
	}
}
