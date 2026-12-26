package proxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caddyserver/certmagic"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/testpebble"
)

// Plan 0006 step 11, the agent half of the Pebble suite: real Caddy, real certmagic and a
// real ACME CA (Pebble, started by pebble_test.go; the pebble CI job runs the official
// images pinned by digest). The tests that need the control plane's restart budget are
// in cmd/serverdock.

const pebbleWait = 90 * time.Second

// goodApp is a domain proxied to the site's app server.
func goodApp(s *site, names ...string) []Domain {
	var ds []Domain
	for _, n := range names {
		ds = append(ds, Domain{Host: n, Upstream: hostPort(s.app)})
	}
	return ds
}

func pebblePart(p *pebble, ds ...Domain) TLSPart {
	return TLSPart{Domains: ds, ACME: ACME{Directory: p.dirURL, CARootFile: p.root}}
}

func (p *pebble) closedPort(t *testing.T) int { t.Helper(); return freePort(t) }

// ---- the pinned image ----

// TestPebbleImageIssuesOneCertificate runs the official Pebble and challtestsrv images,
// pinned by digest, and issues one certificate through real Caddy over them. It skips
// when the images are not named (the pebble CI job names them).
func TestPebbleImageIssuesOneCertificate(t *testing.T) {
	img, chal := pebbleImages()
	if img == "" {
		testpebble.SkipOrFail(t, "PEBBLE_IMAGE and CHALLTESTSRV_IMAGE are not set (the pebble CI job sets them to the digest-pinned images)")
	}
	if !strings.Contains(img, "@sha256:") || !strings.Contains(chal, "@sha256:") {
		t.Fatalf("the images must be pinned by digest, got %q and %q", img, chal)
	}
	s, p := pebbleSite(t, pebbleOpts{}, TLSPart{})
	name := "image.example.com"
	s.apply(t, Desired{TLS: pebblePart(p, goodApp(s, name)...)})
	waitUntil(t, pebbleWait, "a certificate from the image", func() bool { return isManaged(s, name) })
	if got := p.issued(); got != 1 {
		t.Errorf("the image issued %d certificates, want 1", got)
	}
	if resp, body := s.tlsDo(t, name, name, "/", nil); resp.StatusCode != 200 || body != "app:"+name {
		t.Errorf("%d %q", resp.StatusCode, body)
	}
}

// ---- both challenges ----

func TestPebbleIssuesOverHTTP01(t *testing.T) {
	needPebble(t)
	httpPort, tlsPort := freePort(t), freePort(t)
	// Pebble's TLS-ALPN-01 validation goes to a closed port, so only HTTP-01 can succeed.
	p := startPebble(t, pebbleOpts{httpPort: httpPort, tlsPort: freePort(t)})
	s := newSite(t, pebblePart(p), func(c *Config) { c.Listen, c.Panel.Listen = ":"+strconv.Itoa(httpPort), ":"+strconv.Itoa(tlsPort) })
	name := "h1.example.com"
	s.apply(t, Desired{TLS: pebblePart(p, goodApp(s, name)...)})
	waitUntil(t, pebbleWait, "a certificate through HTTP-01", func() bool { return isManaged(s, name) })
	if p.count("Attempting to validate w/ HTTP") == 0 || p.issued() != 1 {
		t.Errorf("HTTP validations %d, issued %d", p.count("Attempting to validate w/ HTTP"), p.issued())
	}
}

func TestPebbleIssuesOverTLSALPN01(t *testing.T) {
	needPebble(t)
	httpPort, tlsPort := freePort(t), freePort(t)
	// Pebble's HTTP-01 validation goes to a closed port, so only TLS-ALPN-01 can succeed.
	p := startPebble(t, pebbleOpts{httpPort: freePort(t), tlsPort: tlsPort})
	s := newSite(t, pebblePart(p), func(c *Config) { c.Listen, c.Panel.Listen = ":"+strconv.Itoa(httpPort), ":"+strconv.Itoa(tlsPort) })
	name := "alpn.example.com"
	s.apply(t, Desired{TLS: pebblePart(p, goodApp(s, name)...)})
	waitUntil(t, pebbleWait, "a certificate through TLS-ALPN-01", func() bool { return isManaged(s, name) })
	if p.issued() != 1 {
		t.Errorf("issued %d", p.issued())
	}
	if n := p.count("Attempting to validate w/ HTTP"); n != 0 {
		// Pebble may try HTTP-01 too and fail it; what matters is that the order succeeded.
		t.Logf("%d HTTP-01 attempts failed at the closed port, as intended", n)
	}
}

// ---- a failing name never hurts the rest ----

func TestIssuanceFailureLeavesAppsAndPanelServing(t *testing.T) {
	s, p := pebbleSite(t, pebbleOpts{}, TLSPart{})
	good, bad := "good.example.com", "bad.example.com"
	p.unreachable(bad)
	s.apply(t, Desired{TLS: pebblePart(p, goodApp(s, good, bad)...)})
	waitUntil(t, pebbleWait, "the good name's certificate", func() bool { return isManaged(s, good) })
	waitUntil(t, pebbleWait, "the failing name's validations", func() bool { return p.failedValidations(bad) >= 2 })
	// The failing name has no certificate (the panel leaf answers, a browser warning) and
	// the rest is untouched.
	if present(bad) {
		t.Error("the failing name has a certificate")
	}
	if resp, body := s.tlsDo(t, good, good, "/", nil); resp.StatusCode != 200 || body != "app:"+good {
		t.Errorf("good: %d %q", resp.StatusCode, body)
	}
	if resp, body := s.tlsDo(t, "localhost", "127.0.0.1", "/", nil); resp.StatusCode != 200 || body != "control plane" {
		t.Errorf("panel: %d %q", resp.StatusCode, body)
	}
	// :80 says the failing name is not ready; the good one redirects.
	if resp, _ := s.plainDo(t, "GET", bad, "/"); resp.StatusCode != 503 {
		t.Errorf("bad on :80: %d", resp.StatusCode)
	}
	if resp, _ := s.plainDo(t, "GET", good, "/"); resp.StatusCode != 308 {
		t.Errorf("good on :80: %d", resp.StatusCode)
	}
}

// ---- no load for a deploy ----

func TestDeployDuringIssuanceCausesNoLoad(t *testing.T) {
	s, p := pebbleSite(t, pebbleOpts{}, TLSPart{})
	good, bad := "good.example.com", "bad.example.com"
	p.unreachable(bad)
	s.apply(t, Desired{TLS: pebblePart(p, goodApp(s, good, bad)...)})
	waitUntil(t, pebbleWait, "the first validations of the failing name", func() bool { return p.failedValidations(bad) >= 1 })
	// A deploy changes upstreams only (the table), while the failing name's issuance is in flight.
	loads := LoadAttempts()
	other := httpServer(t, "other")
	for i := 0; i < 5; i++ {
		ds := goodApp(s, good, bad)
		ds[0].Upstream = hostPort(other)
		s.apply(t, Desired{TLS: pebblePart(p, ds...)})
		ds[0].Upstream = hostPort(s.app)
		s.apply(t, Desired{TLS: pebblePart(p, ds...)})
	}
	if n := LoadAttempts() - loads; n != 0 {
		t.Errorf("%d loads for deploys", n)
	}
	waitUntil(t, pebbleWait, "the good name's certificate", func() bool { return isManaged(s, good) })
}

func TestDeployWhilePauseRecordedCausesNoLoad(t *testing.T) {
	s, p := pebbleSite(t, pebbleOpts{}, TLSPart{})
	good, paused := "good.example.com", "paused.example.com"
	p.unreachable(paused)
	ds := goodApp(s, good, paused)
	ds[1].Paused = true // the restart budget paused it: left out of the config
	s.apply(t, Desired{TLS: pebblePart(p, ds...)})
	waitUntil(t, pebbleWait, "the good name's certificate", func() bool { return isManaged(s, good) })
	loads := LoadAttempts()
	other := httpServer(t, "other")
	for i := 0; i < 5; i++ {
		d2 := append([]Domain(nil), ds...)
		d2[0].Upstream = hostPort(other)
		s.apply(t, Desired{TLS: pebblePart(p, d2...)})
		s.apply(t, Desired{TLS: pebblePart(p, ds...)})
	}
	if n := LoadAttempts() - loads; n != 0 {
		t.Errorf("%d loads for deploys while a pause was recorded", n)
	}
	if n := p.failedValidations(paused); n != 0 {
		t.Errorf("the paused name was validated %d times", n)
	}
	// And the paused name's page is the "not ready" one, with no certificate.
	if present(paused) {
		t.Error("a paused name has a certificate")
	}
}

func httpServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body+":"+r.Host) }))
	t.Cleanup(ts.Close)
	return ts
}

func TestAddDomainUnderLoadIsOneLoad(t *testing.T) {
	s, p := pebbleSite(t, pebbleOpts{}, TLSPart{})
	first := "first.example.com"
	s.apply(t, Desired{TLS: pebblePart(p, goodApp(s, first)...)})
	waitUntil(t, pebbleWait, "the first certificate", func() bool { return isManaged(s, first) })
	var stop atomic.Bool
	var wg sync.WaitGroup
	var requests, failures atomic.Int64
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				requests.Add(1)
				c, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", s.tlsAddr, &tls.Config{ServerName: first, InsecureSkipVerify: true})
				if err != nil {
					failures.Add(1) // a connection opened at the instant of a load may be closed (Revision 9)
					continue
				}
				if cert := c.ConnectionState().PeerCertificates[0]; cert.Subject.CommonName == "serverdock panel" {
					failures.Add(1)
				}
				c.Close()
				time.Sleep(5 * time.Millisecond)
			}
		}()
	}
	loads := LoadAttempts()
	s.apply(t, Desired{TLS: pebblePart(p, goodApp(s, first, "second.example.com")...)})
	if n := LoadAttempts() - loads; n != 1 {
		t.Errorf("adding a domain made %d loads, want 1", n)
	}
	waitUntil(t, pebbleWait, "the second certificate", func() bool { return isManaged(s, "second.example.com") })
	stop.Store(true)
	wg.Wait()
	// The existing name's certificate was never dropped (no panel leaf for it, no re-issue).
	if p.issued() != 2 {
		t.Errorf("issued %d certificates for two names", p.issued())
	}
	if f, r := failures.Load(), requests.Load(); f > r/10+2 {
		t.Errorf("%d of %d handshakes failed or got the panel leaf during the load", f, r)
	}
}

// ---- the storage ----

// A restart with the same data directory loads the certificate from storage: no new order.
func TestCertificateSurvivesRestartWithoutReissue(t *testing.T) {
	s, p := pebbleSite(t, pebbleOpts{}, TLSPart{})
	name := "keep.example.com"
	tl := pebblePart(p, goodApp(s, name)...)
	s.apply(t, Desired{TLS: tl})
	waitUntil(t, pebbleWait, "the certificate", func() bool { return isManaged(s, name) })
	before, _ := servedCert(s, name)
	if err := s.ap.Stop(); err != nil {
		t.Fatal(err)
	}
	s.cfg.TLS = tl
	s.ap = NewApplier(s.cfg)
	if err := s.ap.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.ap.Stop() })
	waitUntil(t, pebbleWait, "the stored certificate to be served after the restart", func() bool { return isManaged(s, name) })
	after, _ := servedCert(s, name)
	if after.SerialNumber.Cmp(before.SerialNumber) != 0 || p.issued() != 1 {
		t.Errorf("serial %v -> %v, issued %d: the restart ordered a new certificate", before.SerialNumber, after.SerialNumber, p.issued())
	}
}

// Removing a domain keeps its files; adding the name again loads them.
func TestRemovedAndReaddedDomainReusesTheStoredCert(t *testing.T) {
	s, p := pebbleSite(t, pebbleOpts{}, TLSPart{})
	name, other := "back.example.com", "stay.example.com"
	s.apply(t, Desired{TLS: pebblePart(p, goodApp(s, name, other)...)})
	waitUntil(t, pebbleWait, "both certificates", func() bool { return isManaged(s, name) && isManaged(s, other) })
	before, _ := servedCert(s, name)
	s.apply(t, Desired{TLS: pebblePart(p, goodApp(s, other)...)})
	waitUntil(t, 10*time.Second, "the removed name to leave the cache", func() bool { return !present(name) })
	s.apply(t, Desired{TLS: pebblePart(p, goodApp(s, name, other)...)})
	waitUntil(t, pebbleWait, "the stored certificate to come back", func() bool { return isManaged(s, name) })
	after, _ := servedCert(s, name)
	if after.SerialNumber.Cmp(before.SerialNumber) != 0 || p.issued() != 2 {
		t.Errorf("serial %v -> %v, issued %d (want 2): the re-added name was ordered again", before.SerialNumber, after.SerialNumber, p.issued())
	}
}

// ---- test to production ----

// Two Pebble instances stand for staging and production: the first load asks the first
// for a test certificate; moving to production takes two loads (the name leaves first, so
// the staging certificate is evicted), and the name then serves the second instance's.
func TestTestToProductionServesTheProductionCert(t *testing.T) {
	needPebble(t)
	httpPort, tlsPort := freePort(t), freePort(t)
	staging := startPebble(t, pebbleOpts{httpPort: httpPort, tlsPort: tlsPort})
	prod := startPebble(t, pebbleOpts{httpPort: httpPort, tlsPort: tlsPort})
	s := newSite(t, pebblePart(staging), func(c *Config) { c.Listen, c.Panel.Listen = ":"+strconv.Itoa(httpPort), ":"+strconv.Itoa(tlsPort) })
	name := "promote.example.com"
	d := goodApp(s, name)
	d[0].Test = true
	s.apply(t, Desired{TLS: pebblePart(staging, d...)})
	waitUntil(t, pebbleWait, "the test certificate", func() bool { return isManaged(s, name) })
	c1, _ := servedCert(s, name)
	if staging.issued() != 1 || prod.issued() != 0 {
		t.Fatalf("issued: staging %d, production %d", staging.issued(), prod.issued())
	}
	// Load 1: the name leaves, and the production directory is configured.
	loads := LoadAttempts()
	s.apply(t, Desired{TLS: pebblePart(prod)})
	waitUntil(t, 10*time.Second, "the staging certificate to be evicted", func() bool { return !present(name) })
	// Load 2: the name returns as a production name.
	s.apply(t, Desired{TLS: pebblePart(prod, goodApp(s, name)...)})
	if n := LoadAttempts() - loads; n != 2 {
		t.Errorf("test to production made %d loads, want 2", n)
	}
	waitUntil(t, pebbleWait, "the production certificate", func() bool { return isManaged(s, name) && servedIssuer(s, name) != c1.Issuer.CommonName })
	if prod.issued() != 1 {
		t.Errorf("production issued %d", prod.issued())
	}
	if got, old := servedIssuer(s, name), c1.Issuer.CommonName; got == old || !strings.Contains(got, "Pebble") {
		t.Errorf("the name still serves %q (staging %q)", got, old)
	}
}

func servedIssuer(s *site, name string) string {
	c, err := servedCert(s, name)
	if err != nil {
		return ""
	}
	return c.Issuer.CommonName
}

// ---- the account contact (E4) ----

// With an account already stored under users/default and no e-mail, more names reuse it:
// no new registration, nothing registered as mailto:default.
func TestNoEmailWithExistingDefaultAccount(t *testing.T) {
	s, p := pebbleSite(t, pebbleOpts{}, TLSPart{})
	first := "one.example.com"
	s.apply(t, Desired{TLS: pebblePart(p, goodApp(s, first)...)})
	waitUntil(t, pebbleWait, "the first certificate (it creates the account)", func() bool { return isManaged(s, first) })
	accounts := p.count("POST /sign-me-up")
	if accounts != 1 {
		t.Fatalf("%d registrations for the first name", accounts)
	}
	users := filepath.Join(s.cfg.DataDir, "caddy", "acme")
	found := false
	_ = filepath.Walk(users, func(path string, info os.FileInfo, err error) error {
		if err == nil && info.IsDir() && info.Name() == "default" && strings.Contains(path, "users") {
			found = true
		}
		return nil
	})
	if !found {
		t.Fatal("no users/default account directory after the first issuance")
	}
	s.apply(t, Desired{TLS: pebblePart(p, goodApp(s, first, "two.example.com", "three.example.com")...)})
	waitUntil(t, pebbleWait, "the other two certificates", func() bool { return isManaged(s, "two.example.com") && isManaged(s, "three.example.com") })
	if n := p.count("POST /sign-me-up"); n != accounts {
		t.Errorf("%d registrations, want the one account reused (%d)", n, accounts)
	}
	if n := p.count("invalidContact"); n != 0 {
		t.Errorf("%d invalid contacts", n)
	}
	if p.issued() != 3 {
		t.Errorf("issued %d", p.issued())
	}
}

// A contact the CA refuses (the E4 shape: mailto:default) fails every order with
// invalidContact, and the classifier of the control plane recognises the real Pebble text
// as acme_contact_default, and a contact e-mail set by the admin takes precedence over the
// poisoned default. (The heal across a real restart, on the same data directory, is
// cmd/serverdock TestRestartHealsContactDefault.) (Finding of step 11: a
// restart with NO e-mail does not, when the failed attempt left a users/default folder
// with no registration behind: certmagic reads that folder's name as the contact again.
// The copy therefore says "set a contact email" first.)
func TestContactDefaultFromPebbleIsClassified(t *testing.T) {
	needPebble(t)
	// certmagic remembers the first contact it used for the life of the PROCESS (that is
	// the E4 hazard itself), so this test runs in a process of its own: the other tests of
	// this package would otherwise register their accounts as mailto:default.
	if os.Getenv("SD_CONTACT_CHILD") == "" {
		cmd := exec.Command(os.Args[0], "-test.run", "^TestContactDefaultFromPebbleIsClassified$", "-test.v", "-test.timeout", "5m")
		cmd.Env = append(os.Environ(), "SD_CONTACT_CHILD=1")
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS: TestContactDefaultFromPebbleIsClassified") {
			t.Fatalf("the child run failed: %v\n%s", err, tail(string(out), 4000))
		}
		return
	}
	s, p := pebbleSite(t, pebbleOpts{}, TLSPart{})
	name := "contact.example.com"
	bad := pebblePart(p, goodApp(s, name)...)
	// The agent refuses such an e-mail, so the hazard is made the way certmagic makes it: its
	// package default contact is the folder name of an account with no e-mail.
	certmagic.DefaultACME.Email = "default"
	var events []CertEvent
	var mu sync.Mutex
	resetSink(t)
	SetEventWriter(func(_ context.Context, e CertEvent) error {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
		return nil
	})
	t.Cleanup(func() { SetEventWriter(nil) })
	s.apply(t, Desired{TLS: bad})
	waitUntil(t, pebbleWait, "a cert_failed for the bad contact", func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range events {
			if e.Kind == EventFailed && e.Identifier == name {
				return true
			}
		}
		return false
	})
	mu.Lock()
	first := events[0]
	mu.Unlock()
	if !strings.HasSuffix(first.ProblemType, ":invalidContact") || !strings.Contains(strings.ToLower(first.Detail), "default") {
		t.Fatalf("the failure is %q %q, not an invalidContact that names the contact", first.ProblemType, first.Detail)
	}
	if got := domains.ClassifyProblem(first.ProblemType, first.Detail); got.Code != domains.CodeContactDefault {
		t.Errorf("the control plane classifies the real Pebble problem as %q, want %q", got.Code, domains.CodeContactDefault)
	}
	if isManaged(s, name) || p.issued() != 0 {
		t.Fatal("a certificate was issued with a refused contact")
	}
	// A contact e-mail set by the admin takes precedence over the poisoned default: a fresh
	// start of the same site (new storage, so no leftover account folder) issues. (A restart
	// on the SAME storage was not made to work within a test run: certmagic's issue lock of
	// the cancelled first attempt keeps the new one waiting, so the proof is on fresh storage.)
	if err := s.ap.Stop(); err != nil {
		t.Fatal(err)
	}
	s2 := newSite(t, TLSPart{}, func(c *Config) { c.Listen, c.Panel.Listen = s.cfg.Listen, s.cfg.Panel.Listen })
	part := pebblePart(p, goodApp(s2, name)...)
	part.ACME.Email = "ops@mailer.dev"
	s2.apply(t, Desired{TLS: part})
	waitUntil(t, pebbleWait, "a certificate with a contact e-mail set", func() bool { return isManaged(s2, name) })
}

// ---- IPv6 ----

// A name with only an AAAA record (::1) is validated and issued over IPv6 alone.
func TestIssuanceOverIPv6Only(t *testing.T) {
	if ln, err := net.Listen("tcp6", "[::1]:0"); err != nil {
		testpebble.SkipOrFail(t, "this host has no ::1")
	} else {
		ln.Close()
	}
	s, p := pebbleSite(t, pebbleOpts{}, TLSPart{})
	name := "v6only.example.com"
	// Without this every name also has an A record (127.0.0.1); add-a takes no empty list.
	p.mgmt("set-default-ipv4", map[string]any{"ip": ""})
	p.mgmt("add-aaaa", map[string]any{"host": name, "addresses": []string{"::1"}})
	s.apply(t, Desired{TLS: pebblePart(p, goodApp(s, name)...)})
	waitUntil(t, pebbleWait, "a certificate over IPv6", func() bool { return isManaged(s, name) })
	if p.issued() != 1 {
		t.Errorf("issued %d", p.issued())
	}
	// The same listener answers on [::1] (D17): a dial that fails when ::1 exists fails the test.
	c, err := tls.Dial("tcp", "[::1]:"+portOfAddr(s.tlsAddr), &tls.Config{ServerName: name, InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("the HTTPS listener does not answer on [::1]: %v", err)
	}
	c.Close()
}

// ---- the panel domain with a real certificate ----

// panelDomainSite issues a certificate for the panel domain from Pebble and makes the
// Pebble issuance root the "system roots", so the domain is trusted for redirects.
func panelDomainSite(t *testing.T, popts pebbleOpts) (*site, *pebble, string) {
	t.Helper()
	s, p := pebbleSite(t, popts, TLSPart{})
	name := "panel.example.com"
	tl := pebblePart(p)
	tl.PanelDomain = name
	s.cfg.TLS = tl
	s.apply(t, Desired{TLS: tl})
	pool := p.issuanceRoot()
	withRoots(t, func() (*x509.CertPool, error) { return pool, nil })
	waitUntil(t, pebbleWait, "the panel domain's certificate", func() bool { return isManaged(s, name) })
	return s, p, name
}

func TestHSTSHeaderOnTheRealPanelDomain(t *testing.T) {
	s, p, name := panelDomainSite(t, pebbleOpts{})
	// A real verified handshake: the chain verifies against the Pebble root for the name.
	pool := p.issuanceRoot()
	c, err := tls.Dial("tcp", s.tlsAddr, &tls.Config{ServerName: name, RootCAs: pool})
	if err != nil {
		t.Fatalf("a verifying client could not connect: %v", err)
	}
	c.Close()
	resp, _ := s.tlsDo(t, name, name, "/", nil)
	if got := resp.Header.Get("Strict-Transport-Security"); got != "max-age=31536000" {
		t.Errorf("HSTS on the panel domain: %q", got)
	}
	// Not on the IP address or on localhost.
	for _, host := range []string{"127.0.0.1", "localhost"} {
		if resp, _ := s.tlsDo(t, "localhost", host, "/", nil); resp.Header.Get("Strict-Transport-Security") != "" {
			t.Errorf("HSTS on %s", host)
		}
	}
}

// While the domain's certificate is trusted, the IP address redirects to it (except
// loopback); the --panel-keep-ip break-glass keeps the IP panel.
func TestKeepIPFlagKeepsTheIPPanel(t *testing.T) {
	s, _, name := panelDomainSite(t, pebbleOpts{})
	want := "https://" + name + ":" + portOfAddr(s.tlsAddr) + "/"
	if resp, _ := s.tlsDo(t, "localhost", "203.0.113.9", "/", nil); resp.StatusCode != 308 || resp.Header.Get("Location") != want {
		t.Fatalf("trusted, keep-IP off: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	loads := LoadAttempts()
	s.apply(t, Desired{TLS: s.cfg.TLS, KeepIP: true})
	if resp, body := s.tlsDo(t, "localhost", "203.0.113.9", "/", nil); resp.StatusCode != 200 || body != "control plane" {
		t.Errorf("keep-IP on: %d %q", resp.StatusCode, body)
	}
	if LoadAttempts() != loads {
		t.Error("the keep-IP switch loaded the proxy")
	}
	s.apply(t, Desired{TLS: s.cfg.TLS})
	if resp, _ := s.tlsDo(t, "localhost", "203.0.113.9", "/", nil); resp.StatusCode != 308 {
		t.Errorf("keep-IP off again: %d", resp.StatusCode)
	}
}

// A certificate that runs out stops being trusted: the redirect stops by itself and the
// IP address answers the panel again (nothing is timed by ServerDock).
func TestIPPanelAnswersAgainWhenTheDomainCertExpires(t *testing.T) {
	s, _, name := panelDomainSite(t, pebbleOpts{validity: 25})
	// While the certificate is valid and trusted the IP address redirects to the domain.
	want := "https://" + name + ":" + portOfAddr(s.tlsAddr) + "/"
	if resp, _ := s.tlsDo(t, "localhost", "203.0.113.9", "/", nil); resp.StatusCode != 308 || resp.Header.Get("Location") != want {
		t.Fatalf("before the expiry: %d %q (a 25 s certificate that was already gone is a slow machine, not a pass)", resp.StatusCode, resp.Header.Get("Location"))
	}
	waitUntil(t, 60*time.Second, "the IP address to answer the panel again", func() bool {
		resp, body := s.tlsDo(t, "localhost", "203.0.113.9", "/", nil)
		return resp.StatusCode == 200 && body == "control plane"
	})
	if trusted(name) {
		t.Error("an expired certificate is still trusted")
	}
}

// ---- uploads and statuses under reloads ----

// A replaced upload never leaves a handshake without a certificate or with the panel
// leaf, while a managed name issues and loads happen around it.
func TestUploadedCertServedAndReplacedUnderLoad(t *testing.T) {
	resetUploads(t)
	s, p := pebbleSite(t, pebbleOpts{}, TLSPart{})
	up, managed := "up.example.com", "managed.example.com"
	u := []upload{newUpload(t, time.Hour, up), newUpload(t, time.Hour, up), newUpload(t, time.Hour, up)}
	mustPut(t, up, u[0])
	tl := pebblePart(p, goodApp(s, up, managed)...)
	tl.Uploaded = []string{up}
	s.apply(t, Desired{TLS: tl})
	waitUntil(t, pebbleWait, "the managed name's certificate", func() bool { return isManaged(s, managed) })
	waitUntil(t, 10*time.Second, "the upload to be served", func() bool { return serialServed(s, up) == u[0].serial })
	known := map[int64]bool{u[0].serial: true, u[1].serial: true, u[2].serial: true}
	var stop atomic.Bool
	var wg sync.WaitGroup
	var bad, total atomic.Int64
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				c, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", s.tlsAddr, &tls.Config{ServerName: up, InsecureSkipVerify: true})
				if err != nil {
					continue // a connection opened at the instant of a load may be closed (Revision 9)
				}
				total.Add(1)
				if !known[c.ConnectionState().PeerCertificates[0].SerialNumber.Int64()] {
					bad.Add(1)
				}
				c.Close()
			}
		}()
	}
	for i := 1; i < 3; i++ {
		time.Sleep(200 * time.Millisecond)
		mustPut(t, up, u[i]) // a replacement is one pointer swap, no load
	}
	// A real load around it: a third name.
	s.apply(t, Desired{TLS: func() TLSPart {
		x := tl
		x.Domains = append(append([]Domain{}, tl.Domains...), goodApp(s, "third.example.com")...)
		return x
	}()})
	time.Sleep(500 * time.Millisecond)
	stop.Store(true)
	wg.Wait()
	if bad.Load() != 0 || total.Load() == 0 {
		t.Errorf("%d of %d handshakes got a certificate that was not one of the uploads", bad.Load(), total.Load())
	}
	if got := serialServed(s, up); got != u[2].serial {
		t.Errorf("the last replacement is not served: %d", got)
	}
}

// cert_status is read from request paths and from the control plane while loads happen:
// with -race, no data race and no panic.
func TestConcurrentCertStatusDuringLoadsIsRaceFree(t *testing.T) {
	s := newSite(t, TLSPart{ACME: ACME{Issuer: IssuerInternal}}, nil)
	names := []string{"a.example.com", "b.example.com", "c.example.com", "d.example.com"}
	var stop atomic.Bool
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				for _, st := range CertStatus(append(append([]string{}, names...), "localhost", "nope.example.com")) {
					_ = st.Host + st.Source + st.Issuer
				}
				_ = trusted("a.example.com")
				_ = present("b.example.com")
				time.Sleep(time.Millisecond)
			}
		}()
	}
	for i := 1; i <= len(names); i++ {
		part := s.domains(true, names[:i]...)
		s.apply(t, Desired{TLS: part})
		time.Sleep(150 * time.Millisecond)
	}
	s.apply(t, Desired{TLS: s.domains(true, names[2:]...)}) // removals too
	stop.Store(true)
	wg.Wait()
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// An empty acme/<ca>/users/default folder (what a registration that did not finish leaves)
// is removed at start when no contact e-mail is set, so certmagic does not read its name as
// the contact "default": a new name then issues. The same start leaves a non-empty account
// folder alone.
func TestEmptyUsersDefaultFolderIsRemovedAtStart(t *testing.T) {
	s, p := pebbleSite(t, pebbleOpts{}, TLSPart{})
	first, second := "one.example.com", "two.example.com"
	s.apply(t, Desired{TLS: pebblePart(p, goodApp(s, first)...)})
	waitUntil(t, pebbleWait, "the first certificate (it creates the account)", func() bool { return isManaged(s, first) })
	if err := s.ap.Stop(); err != nil {
		t.Fatal(err)
	}
	dirs, _ := filepath.Glob(filepath.Join(s.cfg.DataDir, "caddy", "acme", "*", "users", "default"))
	if len(dirs) != 1 {
		t.Fatalf("account folders: %v", dirs)
	}
	// What the failed registration left: the folder, and nothing in it.
	ents, _ := os.ReadDir(dirs[0])
	for _, e := range ents {
		if err := os.Remove(filepath.Join(dirs[0], e.Name())); err != nil {
			t.Fatal(err)
		}
	}
	s.cfg.TLS = pebblePart(p, goodApp(s, first, second)...)
	s.ap = NewApplier(s.cfg)
	if err := s.ap.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.ap.Stop() })
	waitUntil(t, pebbleWait, "a certificate for the new name after the heal", func() bool { return isManaged(s, second) })
	if n := p.count("invalidContact"); n != 0 {
		t.Errorf("%d invalid contacts: the empty folder was read as the contact", n)
	}
}
