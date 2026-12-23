package proxy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// ---- helpers ----

// upload is a self-signed certificate and its key as PEM.
type upload struct {
	chain, key []byte
	serial     int64
	sum        string
}

var serials atomic.Int64

// newUpload makes a self-signed certificate for names (valid for the given time from
// now; negative means already expired).
func newUpload(t *testing.T, valid time.Duration, names ...string) upload {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial := 5000 + serials.Add(1)
	nb, na := time.Now().Add(-time.Hour), time.Now().Add(valid)
	if valid < 0 {
		nb = na.Add(-time.Hour)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "upload-" + names[0]},
		NotBefore: nb, NotAfter: na, DNSNames: names, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalPKCS8PrivateKey(k)
	return upload{
		chain:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		key:    pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}),
		serial: serial,
	}
}

// resetUploads empties the process-wide map around a test.
func resetUploads(t *testing.T) {
	t.Helper()
	certMap.Store(nil)
	t.Cleanup(func() { certMap.Store(nil) })
}

// resetSink wires nothing and empties the buffer and the drop count.
func resetSink(t *testing.T) {
	t.Helper()
	clear := func() {
		sink.mu.Lock()
		sink.w, sink.buf = nil, nil
		sink.mu.Unlock()
		sink.dropped.Store(0)
	}
	clear()
	t.Cleanup(clear)
}

// uploadedSite is a site with one uploaded domain and whatever else is asked for.
func uploadedSite(t *testing.T, listed ...string) *site {
	t.Helper()
	// The site has the upload policy from its first config: one without it can stay open past
	// the next load on a loaded machine, and it answers with the panel leaf (see
	// TestUploadedCertNeverGetsThePanelLeafWhenTheOldConfigHasThePolicy).
	first := TLSPart{Uploaded: listed}
	for _, n := range listed {
		first.Domains = append(first.Domains, Domain{Host: n})
	}
	s := newSite(t, first, nil)
	tl := TLSPart{Uploaded: listed}
	for _, n := range listed {
		tl.Domains = append(tl.Domains, Domain{Host: n, Upstream: hostPort(s.app)})
	}
	s.apply(t, Desired{TLS: tl})
	// The previous config can answer for a few milliseconds after the load (see
	// TestUploadedCertServedFromTheFirstDomainLoad): wait until every name that has an
	// upload is served by the new one. A name with no upload answers the panel leaf in
	// both configs, so there is nothing to wait for.
	for _, n := range listed {
		if c := uploadedCert(n); c != nil && c.Leaf != nil {
			want := c.Leaf.SerialNumber.Int64()
			waitUntil(t, 10*time.Second, "the upload of "+n+" to be served by the new config", func() bool { return serialServed(s, n) == want })
		}
	}
	return s
}

func serialServed(s *site, sni string) int64 {
	// A connection opened at the instant of a load can be closed (Revision 9, accepted):
	// a few tries, so a loaded machine does not fail the test.
	c, err := servedCert(s, sni)
	for i := 0; err != nil && i < 10; i++ {
		time.Sleep(100 * time.Millisecond)
		c, err = servedCert(s, sni)
	}
	if err != nil {
		return -1
	}
	if c.Subject.CommonName == "serverdock panel" {
		return 0 // the panel leaf
	}
	return c.SerialNumber.Int64()
}

func mustPut(t *testing.T, host string, u upload) {
	t.Helper()
	if _, err := PutCertificate(host, u.chain, u.key); err != nil {
		t.Fatal(err)
	}
}

// ---- the manager and the map ----

func TestUploadedCertServedWithoutALoad(t *testing.T) {
	resetUploads(t)
	u1, u2 := newUpload(t, time.Hour, "up.example.com"), newUpload(t, time.Hour, "up.example.com")
	if _, err := PutCertificate("up.example.com", u1.chain, u1.key); err != nil {
		t.Fatal(err)
	}
	s := uploadedSite(t, "up.example.com")
	if got := serialServed(s, "up.example.com"); got != u1.serial {
		t.Fatalf("served %d, want %d", got, u1.serial)
	}
	loads := LoadAttempts()
	if _, err := PutCertificate("up.example.com", u2.chain, u2.key); err != nil {
		t.Fatal(err)
	}
	if got := serialServed(s, "up.example.com"); got != u2.serial {
		t.Fatalf("after the swap: served %d, want %d", got, u2.serial)
	}
	if LoadAttempts() != loads {
		t.Error("replacing an upload loaded the proxy")
	}
	// A deploy switch and a drop do not load either.
	DropCertificate("up.example.com")
	if got := serialServed(s, "up.example.com"); got != 0 {
		t.Errorf("after the drop: served %d, want the panel leaf", got)
	}
	if LoadAttempts() != loads {
		t.Error("dropping an upload loaded the proxy")
	}
}

func TestReplaceSwapsForNewHandshakesOnly(t *testing.T) {
	resetUploads(t)
	u1, u2 := newUpload(t, time.Hour, "up.example.com"), newUpload(t, time.Hour, "up.example.com")
	mustPut(t, "up.example.com", u1)
	s := uploadedSite(t, "up.example.com")
	// A connection right after a load can still meet the retiring server, which then closes it
	// (Revision 9, accepted): the one that matters is the first that is served the upload.
	var open *tls.Conn
	waitUntil(t, 10*time.Second, "the first upload to be served", func() bool {
		c, err := tls.Dial("tcp", s.tlsAddr, &tls.Config{ServerName: "up.example.com", InsecureSkipVerify: true})
		if err != nil {
			return false
		}
		if c.ConnectionState().PeerCertificates[0].SerialNumber.Int64() != u1.serial {
			c.Close()
			return false
		}
		open = c
		return true
	})
	defer open.Close()
	mustPut(t, "up.example.com", u2)
	if got := open.ConnectionState().PeerCertificates[0].SerialNumber.Int64(); got != u1.serial {
		t.Errorf("an open connection changed its certificate: %d", got)
	}
	if got := serialServed(s, "up.example.com"); got != u2.serial {
		t.Errorf("a new handshake got %d, want %d", got, u2.serial)
	}
}

type countingCA struct {
	*httptest.Server
	hits atomic.Int64
}

func newCountingCA(t *testing.T) *countingCA {
	c := &countingCA{}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.hits.Add(1)
		http.Error(w, "no", 500)
	}))
	t.Cleanup(c.Close)
	return c
}

func TestDenyPermissionNeverIssuesOnDemand(t *testing.T) {
	resetUploads(t)
	ca := newCountingCA(t)
	s := newSite(t, TLSPart{}, nil)
	s.apply(t, Desired{TLS: TLSPart{
		Domains:  []Domain{{Host: "waiting.example.com", Upstream: hostPort(s.app)}},
		Uploaded: []string{"waiting.example.com"},
		ACME:     ACME{Directory: ca.URL + "/dir"},
	}})
	// A listed name with no map entry, an unlisted name, a subdomain, no SNI, localhost:
	// all get the panel leaf and make no order.
	for _, sni := range []string{"waiting.example.com", "other.example.com", "sub.waiting.example.com", "", "localhost"} {
		if got := serialServed(s, sni); got != 0 {
			t.Errorf("sni %q: served %d, want the panel leaf", sni, got)
		}
	}
	time.Sleep(300 * time.Millisecond)
	if ca.hits.Load() != 0 {
		t.Errorf("%d requests reached the CA", ca.hits.Load())
	}
	// :80 gives 503 for the waiting name: it is not present.
	if resp, _ := s.plainDo(t, "GET", "waiting.example.com", "/"); resp.StatusCode != 503 {
		t.Errorf(":80 for a waiting upload name: %d", resp.StatusCode)
	}
}

func TestWaitingUploadNameServesFallbackLeaf(t *testing.T) {
	resetUploads(t)
	s := uploadedSite(t, "waiting.example.com")
	// The retrying helper: a connection opened at the instant of a load can be closed.
	if got := serialServed(s, "waiting.example.com"); got != 0 {
		t.Fatalf("served %d, want the panel leaf (0)", got)
	}
	// The app is still reachable behind the certificate warning (Cloudflare 526 case).
	if resp, body := s.tlsDo(t, "waiting.example.com", "waiting.example.com", "/", nil); resp.StatusCode != 200 || !strings.HasPrefix(body, "app:") {
		t.Errorf("%d %q", resp.StatusCode, body)
	}
}

func TestManagerMatchesExactNamesOnly(t *testing.T) {
	resetUploads(t)
	u := newUpload(t, time.Hour, "*.example.org", "up.example.com")
	mustPut(t, "up.example.com", u)
	s := uploadedSite(t, "up.example.com", "listed.example.com")
	for sni, want := range map[string]int64{
		"up.example.com": u.serial, "sub.up.example.com": 0, "example.com": 0, "listed.example.com": 0,
		"other.example.org": 0,
	} {
		if got := serialServed(s, sni); got != want {
			t.Errorf("sni %q: %d, want %d", sni, got, want)
		}
	}
}

func TestManagerCertHasLeafSet(t *testing.T) {
	resetUploads(t)
	u := newUpload(t, time.Hour, "up.example.com")
	if _, err := PutCertificate("up.example.com", u.chain, u.key); err != nil {
		t.Fatal(err)
	}
	c, err := Manager{}.GetCertificate(t.Context(), &tls.ClientHelloInfo{ServerName: "up.example.com"})
	if err != nil || c == nil || c.Leaf == nil || c.Leaf.SerialNumber.Int64() != u.serial {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestManagerNormalisesSNI(t *testing.T) {
	resetUploads(t)
	u := newUpload(t, time.Hour, "up.example.com")
	mustPut(t, "up.example.com", u)
	for _, sni := range []string{"UP.example.com", "up.example.com.", "Up.Example.Com.", "up.example.com"} {
		c, err := Manager{}.GetCertificate(t.Context(), &tls.ClientHelloInfo{ServerName: sni})
		if err != nil || c == nil || c.Leaf == nil || c.Leaf.SerialNumber.Int64() != u.serial {
			t.Errorf("sni %q: %+v %v", sni, c, err)
		}
	}
}

func TestManagerNeverReturnsNil(t *testing.T) {
	resetUploads(t)
	old := panelLeaf.Load()
	defer panelLeaf.Store(old)
	for _, haveLeaf := range []bool{true, false} {
		if haveLeaf {
			panelLeaf.Store(&tls.Certificate{Certificate: [][]byte{{1}}})
		} else {
			panelLeaf.Store(nil)
		}
		for _, hello := range []*tls.ClientHelloInfo{nil, {}, {ServerName: "nope.example.com"}, {ServerName: "bad name"}, {ServerName: "[::1]"}, {ServerName: strings.Repeat("a", 400)}} {
			c, err := Manager{}.GetCertificate(t.Context(), hello)
			if c == nil && err == nil {
				t.Errorf("leaf=%v hello=%+v: (nil, nil)", haveLeaf, hello)
			}
			if haveLeaf && (c == nil || err != nil) {
				t.Errorf("leaf=%v hello=%+v: %v %v", haveLeaf, hello, c, err)
			}
			if !haveLeaf && err == nil {
				t.Errorf("no leaf and no error")
			}
		}
	}
}

func TestNoUploadedNameHandshakesAgainstAnEmptyMapAtBoot(t *testing.T) {
	resetUploads(t)
	u := newUpload(t, time.Hour, "up.example.com")
	// The boot put pass runs before Start: the first load already has the upload.
	if _, err := PutCertificate("up.example.com", u.chain, u.key); err != nil {
		t.Fatal(err)
	}
	var first atomic.Int64
	first.Store(-2)
	var s *site
	s = newSite(t, TLSPart{Domains: []Domain{{Host: "up.example.com"}}, Uploaded: []string{"up.example.com"}}, nil)
	// newSite returns right after Start: the very first handshake must be the upload.
	first.Store(serialServed(s, "up.example.com"))
	if first.Load() != u.serial {
		t.Fatalf("the first handshake after boot got %d, want the upload %d", first.Load(), u.serial)
	}
}

func TestUploadedCertServedFromTheFirstDomainLoad(t *testing.T) {
	resetUploads(t)
	u := newUpload(t, time.Hour, "up.example.com")
	mustPut(t, "up.example.com", u)
	s := newSite(t, TLSPart{}, nil)
	s.apply(t, Desired{TLS: TLSPart{Domains: []Domain{{Host: "up.example.com", Upstream: hostPort(s.app)}}, Uploaded: []string{"up.example.com"}}})
	// A connection accepted in the few milliseconds after caddy.Load returns can still be
	// served by the PREVIOUS config, which here has no upload policy and so answers with the
	// panel leaf (Caddy's own comment in caddyhttp app.stop: the old servers may not have
	// started their shutdown yet; Revision 9, accepted, and measured in Revision 10, review
	// fixes, item 19: 3 panel-leaf answers in 1,500 first handshakes, never two in a row).
	// So the test waits for the new config, bounded, and then asserts it serves the upload.
	waitUntil(t, 10*time.Second, "the upload to be served by the new config", func() bool { return serialServed(s, "up.example.com") == u.serial })
	if got := serialServed(s, "up.example.com"); got != u.serial {
		t.Fatalf("served %d, want %d", got, u.serial)
	}
}

// When the previous config already has the upload policy for the name, no handshake right
// after a load ever gets the panel leaf: the window above is the previous config's answer
// and nothing the new config does (0 panel-leaf answers in 1,500 first handshakes; a
// connection closed at the instant of the swap is the other accepted case, and is retried
// by serialServed). The site starts with the policy: a first config without it can stay
// open past the next load on a loaded machine (Caddy's app.stop does not wait for it to
// close), and its answer is the panel leaf.
func TestUploadedCertNeverGetsThePanelLeafWhenTheOldConfigHasThePolicy(t *testing.T) {
	resetUploads(t)
	u := newUpload(t, time.Hour, "up.example.com")
	mustPut(t, "up.example.com", u)
	for i := 0; i < 25; i++ {
		part := TLSPart{Domains: []Domain{{Host: "up.example.com"}}, Uploaded: []string{"up.example.com"}, ACME: ACME{Issuer: IssuerInternal}}
		s := newSite(t, part, nil)
		if got := serialServed(s, "up.example.com"); got != u.serial {
			t.Fatalf("round %d: before the second load the name got %d, want %d", i, got, u.serial)
		}
		part.Domains = append(part.Domains, Domain{Host: "other.example.com", Upstream: hostPort(s.app)})
		s.apply(t, Desired{TLS: part})
		if got := serialServed(s, "up.example.com"); got != u.serial {
			t.Fatalf("round %d: right after the second load the name got %d, want %d", i, got, u.serial)
		}
		_ = s.ap.Stop()
	}
}

func TestManagerPolicyHasExplicitIssuersAndGlobalDeny(t *testing.T) {
	tl := TLSPart{
		Domains:  []Domain{{Host: "up.example.com", Upstream: "10.0.0.2:80"}, {Host: "auto.example.com", Upstream: "10.0.0.2:80"}},
		Uploaded: []string{"up.example.com"},
		ACME:     ACME{Email: "ops@example.com"},
	}
	b := golden(t, "server_uploaded.golden.json", serverCfg(tl))
	for name, c := range map[string]TLSPart{"only uploads": {Domains: []Domain{{Host: "up.example.com"}}, Uploaded: []string{"up.example.com"}}, "mixed": tl} {
		b, _ = BuildConfig(serverCfg(c))
		s := string(b)
		if !strings.Contains(s, `"get_certificate":[{"via":"serverdock"}]`) || !strings.Contains(s, `"module":"serverdock_deny"`) {
			t.Errorf("%s: the manager policy or the global deny is missing", name)
		}
	}
	// The manager policy lists the uploaded name only; automate lists the others.
	b, _ = BuildConfig(serverCfg(tl))
	if strings.Count(string(b), "up.example.com") != 1+1 { // policy subject + the domain's own route-less appearance: subjects only
		// up.example.com appears once in the subjects list; it is not in automate.
		if strings.Count(string(b), `"automate":["auto.example.com"]`) != 1 {
			t.Errorf("automate: %s", b)
		}
	}
	var parsed map[string]any
	_ = json.Unmarshal(b, &parsed)
	checkCatchAll(t, parsed["apps"].(map[string]any)["tls"].(map[string]any)["automation"].(map[string]any)["policies"].([]any))
	// The manager policy keeps explicit issuers (never used), and no policy without
	// issuers exists.
	if strings.Contains(string(b), `"issuers":[]`) {
		t.Error("an empty issuer list")
	}
}

// ---- cert_put ----

func TestCertPutChecksStructureOnly(t *testing.T) {
	resetUploads(t)
	good := newUpload(t, time.Hour, "up.example.com")
	other := newUpload(t, time.Hour, "up.example.com")
	expired := newUpload(t, -time.Hour, "up.example.com")
	otherName := newUpload(t, time.Hour, "elsewhere.example.net")
	// Dates, names and usage are not the agent's business: expired and wrong-name
	// certificates load.
	for name, u := range map[string]upload{"good": good, "expired": expired, "another name": otherName} {
		if _, err := PutCertificate("up.example.com", u.chain, u.key); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if !uploadedPresent("up.example.com") {
		t.Error("an expired upload is not present")
	}
	enc := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Headers: map[string]string{"Proc-Type": "4,ENCRYPTED"}, Bytes: []byte{1, 2, 3}})
	six := []byte(strings.Repeat(string(good.chain), 6))
	for name, c := range map[string]struct {
		host       string
		chain, key []byte
	}{
		"key does not match":  {"up.example.com", good.chain, other.key},
		"encrypted key":       {"up.example.com", good.chain, enc},
		"no key":              {"up.example.com", good.chain, nil},
		"no chain":            {"up.example.com", nil, good.key},
		"junk":                {"up.example.com", append([]byte("hello\n"), good.chain...), good.key},
		"six certificates":    {"up.example.com", six, good.key},
		"too large":           {"up.example.com", []byte(strings.Repeat("x", 40<<10)), good.key},
		"bad host":            {"UP.example.com", good.chain, good.key},
		"a brace in the host": {"{env.X}.example.com", good.chain, good.key},
		"an IP host":          {"10.0.0.1", good.chain, good.key},
	} {
		if _, err := PutCertificate(c.host, c.chain, c.key); !errors.Is(err, ErrCertRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The cap.
	resetUploads(t)
	for i := 0; i < MaxUploaded; i++ {
		host := "h" + string(rune('a'+i%26)) + string(rune('a'+i/26%26)) + string(rune('a'+i/676)) + ".example.com"
		if _, err := PutCertificate(host, good.chain, good.key); err != nil {
			t.Fatalf("%d: %v", i, err)
		}
	}
	if _, err := PutCertificate("one-more.example.com", good.chain, good.key); !errors.Is(err, ErrCertRefused) {
		t.Errorf("the cap: %v", err)
	}
	if _, err := PutCertificate("haaa.example.com", other.chain, other.key); err != nil {
		t.Errorf("replacing at the cap: %v", err)
	}
}

func TestPutErrorsNeverEchoTheKey(t *testing.T) {
	resetUploads(t)
	good := newUpload(t, time.Hour, "up.example.com")
	other := newUpload(t, time.Hour, "up.example.com")
	body := string(other.key)
	for _, key := range [][]byte{other.key, append([]byte("junk"), other.key...), []byte(body[:len(body)/2])} {
		_, err := PutCertificate("up.example.com", good.chain, key)
		if err == nil {
			t.Fatal("accepted")
		}
		for _, frag := range []string{body[40:100], "PRIVATE KEY", string(good.chain[40:100])} {
			if strings.Contains(err.Error(), frag) {
				t.Errorf("the error repeats %q: %v", frag[:8], err)
			}
		}
	}
}

func TestCertStatusReturnsPublicDataOnly(t *testing.T) {
	resetUploads(t)
	u := newUpload(t, time.Hour, "up.example.com")
	mustPut(t, "up.example.com", u)
	withCerts(t, nil)
	got := CertStatus([]string{"up.example.com", "none.example.com"})
	if len(got) != 2 || got[0].Source != SourceUpload || !got[0].Present || got[0].Trusted || len(got[0].SHA256) != 64 ||
		got[0].Issuer != "upload-up.example.com" || got[1].Source != SourceNone || got[1].Present {
		t.Fatalf("%+v", got)
	}
	// The struct holds no key, no PEM and no path: by type.
	for _, f := range []string{"Key", "PEM", "Chain", "Path", "Private", "Certificate"} {
		if _, ok := reflectField(got[0], f); ok {
			t.Errorf("HostStatus has a %s field", f)
		}
	}
	if strings.Contains(strings.ToLower(string(u.key)), "private") && strings.Contains(formatStatus(got), "PRIVATE") {
		t.Error("the status holds key text")
	}
	// A managed certificate (stubbed lookup): source, trust and dates come from it.
	p := newTestPKI(t)
	withCerts(t, map[string][]certmagic_Certificate{"m.example.com": {p.cert(t, "m.example.com", time.Hour)}})
	withRoots(t, func() (*x509_CertPool, error) { return p.pool, nil })
	st := CertStatus([]string{"m.example.com"})[0]
	if st.Source != SourceManaged || !st.Present || !st.Trusted || st.NotAfter.IsZero() || st.Issuer != "test root" {
		t.Errorf("%+v", st)
	}
}

func TestRemovedDomainLeavesCacheAndMap(t *testing.T) {
	resetUploads(t)
	u := newUpload(t, time.Hour, "up.example.com")
	mustPut(t, "up.example.com", u)
	s := newSite(t, TLSPart{}, nil)
	tl := TLSPart{Domains: []Domain{{Host: "auto.example.com", Upstream: hostPort(s.app)}, {Host: "up.example.com", Upstream: hostPort(s.app)}},
		Uploaded: []string{"up.example.com"}, ACME: ACME{Issuer: IssuerInternal}}
	s.apply(t, Desired{TLS: tl})
	waitUntil(t, 20*time.Second, "an internal certificate", func() bool { return len(matchingCerts("auto.example.com")) > 0 })
	// Remove both: certmagic's Cleanup drops the managed certificate from the cache, and the
	// control plane drops the upload (tls_cert_drop).
	s.apply(t, Desired{TLS: TLSPart{ACME: ACME{Issuer: IssuerInternal}}})
	DropCertificate("up.example.com")
	waitUntil(t, 10*time.Second, "the cache to drop the name", func() bool { return len(matchingCerts("auto.example.com")) == 0 })
	if uploadedPresent("up.example.com") || len(ListCertificates()) != 0 {
		t.Error("the upload is still in the map")
	}
	if got := serialServed(s, "up.example.com"); got != 0 {
		t.Errorf("served %d after the removal", got)
	}
}

func reflectField(v any, name string) (any, bool) {
	t := strings.ToLower(name)
	rv := structFields(v)
	for _, f := range rv {
		if strings.Contains(strings.ToLower(f), t) {
			return nil, true
		}
	}
	return nil, false
}

var _ = net.IPv4len

func TestSafeIssuerKeepsASmallCharacterSet(t *testing.T) {
	got := safeIssuer("R3 <b>\"Let's\" & \\ Encrypt‮\n(2026), é/x.y-z_"+strings.Repeat("a", 300), 128)
	if len(got) > 128 || strings.ContainsAny(got, "<>&\"\\\n‮") || !strings.HasPrefix(got, "R3 bLet's") || !strings.Contains(got, "Encrypt(2026), /x.y-z_") {
		t.Errorf("%q", got)
	}
}

// A put that lands before an apply that does not list the name (a deploy in between)
// leaves the entry stale: it is not served, and tls_cert_list says so, so the control
// plane puts it again (plan 0006 step 6, security's probe).
func TestListReportsStaleEntriesAfterAPutThenAnApplyWithoutTheName(t *testing.T) {
	resetUploads(t)
	s := newSite(t, TLSPart{}, nil)
	base := TLSPart{Domains: []Domain{{Host: "app.example.com", Upstream: hostPort(s.app)}}, ACME: ACME{Issuer: IssuerInternal}}
	s.apply(t, Desired{TLS: base})
	u := newUpload(t, time.Hour, "up.example.com")
	mustPut(t, "up.example.com", u)
	if l := ListCertificates(); len(l) != 1 || l[0].Stale {
		t.Fatalf("%+v", l)
	}
	s.apply(t, Desired{TLS: base}) // a deploy that does not list the name
	withUp := base
	withUp.Domains = append(append([]Domain{}, base.Domains...), Domain{Host: "up.example.com", Upstream: hostPort(s.app)})
	withUp.Uploaded = []string{"up.example.com"}
	s.apply(t, Desired{TLS: withUp})
	l := ListCertificates()
	if len(l) != 1 || !l[0].Stale {
		t.Fatalf("the stale entry is not reported: %+v", l)
	}
	mustPut(t, "up.example.com", u) // the re-put the control plane makes
	if l := ListCertificates(); len(l) != 1 || l[0].Stale {
		t.Errorf("a new put left it stale: %+v", l)
	}
	if got := serialServed(s, "up.example.com"); got != u.serial {
		t.Errorf("served %d, want the upload %d", got, u.serial)
	}
}
