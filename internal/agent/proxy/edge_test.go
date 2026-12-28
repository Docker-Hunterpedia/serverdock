package proxy

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/internalca"
)

// Plan 0031 step 5: the edge mode of a remote server.

func edgeCfg(tls TLSPart) Config {
	return Config{DataDir: "/data", Listen: ":80", Edge: &Edge{HTTPSListen: ":443"}, TLS: tls}
}

func TestEdgeConfigGolden(t *testing.T) {
	b := golden(t, "edge_domains.golden.json", edgeCfg(TLSPart{
		Domains: []Domain{
			{Host: "app.example.com", Upstream: "10.200.0.2:8080"},
			{Host: "try.example.com", Test: true, Upstream: "10.200.0.3:80"},
			{Host: "paused.example.com", Paused: true},
		},
		ACME: ACME{Email: "ops@example.com"},
	}))
	s := string(b)
	// No panel anywhere: no leaf file, no panel handler, no control-plane upstream, no
	// default or fallback SNI. The events are subscribed (plan 0041: why an order failed).
	for _, bad := range []string{"load_files", "serverdock_panel", "default_sni", "fallback_sni", "cp.sock", "probe"} {
		if strings.Contains(s, bad) {
			t.Errorf("the edge config holds %q", bad)
		}
	}
	golden(t, "edge_nodomain.golden.json", edgeCfg(TLSPart{}))
	// A certificate of this server: its name has a policy of its own and is never asked for.
	golden(t, "edge_uploaded.golden.json", edgeCfg(TLSPart{
		Domains:  []Domain{{Host: "own.example.com", Upstream: "10.200.0.2:8080"}, {Host: "app.example.com", Upstream: "10.200.0.2:8080"}},
		Uploaded: []string{"own.example.com"},
		ACME:     ACME{Email: "ops@example.com"},
	}))
}

func TestEdgeConfigValidation(t *testing.T) {
	bad := map[string]func(*Config){
		"same listen":  func(c *Config) { c.Edge.HTTPSListen = c.Listen },
		"bad https":    func(c *Config) { c.Edge.HTTPSListen = "nowhere" },
		"panel":        func(c *Config) { c.Panel = &Panel{Listen: ":8443", CertFile: "/x.pem"} },
		"app routes":   func(c *Config) { c.Apps = []AppRoute{{Port: 9000, Static: NotRunning()}} },
		"upstream":     func(c *Config) { c.Upstream = "127.0.0.1:1" },
		"panel domain": func(c *Config) { c.TLS = TLSPart{PanelDomain: "p.example.com"} },
		"brace email": func(c *Config) {
			c.TLS = TLSPart{ACME: ACME{Email: "{env.X}@example.com"}, Domains: []Domain{{Host: "a.example.com"}}}
		},
	}
	for name, edit := range bad {
		c := edgeCfg(TLSPart{})
		edit(&c)
		if _, err := BuildConfig(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := BuildConfig(edgeCfg(TLSPart{Domains: []Domain{{Host: "a.example.com"}}})); err != nil {
		t.Errorf("a valid edge config: %v", err)
	}
	// HTTPS on another port: the redirect carries it.
	c := edgeCfg(TLSPart{})
	c.Edge.HTTPSListen = ":8443"
	b, err := BuildConfig(c)
	if err != nil || !strings.Contains(string(b), `"https_port":":8443"`) {
		t.Errorf("https_port: %v %s", err, b)
	}
}

// TestGeneratorInvariants (domains_test.go) also runs over the edge shapes: this is the
// edge half, plus the catch-all and the deny permission.
func TestEdgeGeneratorInvariants(t *testing.T) {
	for name, c := range map[string]Config{
		"none":     edgeCfg(TLSPart{}),
		"domains":  edgeCfg(sampleTLS),
		"internal": edgeCfg(TLSPart{Domains: sampleTLS.Domains, ACME: ACME{Issuer: IssuerInternal}}),
		"custom":   edgeCfg(TLSPart{Domains: sampleTLS.Domains, ACME: ACME{Directory: "https://acme-v02.api.letsencrypt.org/directory", Email: "a@example.net"}}),
	} {
		b, err := BuildConfig(c)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var cfg map[string]any
		_ = json.Unmarshal(b, &cfg)
		tlsApp := cfg["apps"].(map[string]any)["tls"].(map[string]any)
		if tlsApp["disable_ocsp_stapling"] != true || tlsApp["disable_storage_clean"] != true {
			t.Errorf("%s: the tls app lost a M4a rule", name)
		}
		if auto, ok := tlsApp["automation"].(map[string]any); ok {
			checkCatchAll(t, auto["policies"].([]any))
			perm := auto["on_demand"].(map[string]any)["permission"].(map[string]any)
			if perm["module"] != denyModuleName {
				t.Errorf("%s: on-demand permission %v", name, perm)
			}
		}
		// Every ACME challenge lands on the edge's own listen ports.
		if strings.Contains(string(b), "alternate_port") && !strings.Contains(string(b), `"alternate_port":80`) {
			t.Errorf("%s: challenge ports", name)
		}
	}
}

func edgeSite(t *testing.T, part TLSPart) *site {
	t.Helper()
	s := &site{}
	s.app = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "app:"+r.Host) }))
	t.Cleanup(s.app.Close)
	httpAddr, tlsAddr := freeAddr(t), freeAddr(t)
	for tlsAddr == httpAddr {
		tlsAddr = freeAddr(t)
	}
	s.httpAddr, s.tlsAddr = httpAddr, tlsAddr
	s.cfg = Config{DataDir: lateTempDir(t), Listen: httpAddr, Edge: &Edge{HTTPSListen: tlsAddr}, TLS: part}
	s.ap = NewApplier(s.cfg)
	if err := s.ap.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.ap.Stop() })
	return s
}

func TestEdgeServesItsDomainsAndNothingElse(t *testing.T) {
	s := edgeSite(t, TLSPart{})
	part := s.domains(true, "app.example.com")
	part.Domains = append(part.Domains, Domain{Host: "off.example.com", Static: NotRunning(), Paused: true})
	s.apply(t, Desired{TLS: part})
	// An app domain with a certificate (the internal issuer) reaches its upstream.
	resp0, body := s.tlsDo(t, "app.example.com", "app.example.com", "/", nil)
	if resp0.StatusCode != 200 {
		t.Fatalf("app domain: %d", resp0.StatusCode)
	}
	if !strings.HasPrefix(body, "app:app.example.com") {
		t.Fatalf("app domain: %q", body)
	}
	// Another Host on :443 is 421, an unknown name gets no certificate (the handshake
	// fails), and there is no panel or fallback certificate for an IP literal.
	if resp, _ := s.tlsDo(t, "app.example.com", "nobody.example.com", "/", nil); resp.StatusCode != 421 {
		t.Errorf("unknown Host: %d", resp.StatusCode)
	}
	for _, sni := range []string{"nobody.example.com", "", "localhost"} {
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", s.tlsAddr, &tls.Config{InsecureSkipVerify: true, ServerName: sni})
		if err == nil {
			_ = conn.Close()
			t.Errorf("SNI %q: the handshake succeeded", sni)
		}
	}
	// :80: a name with a certificate redirects; one without is "being set up"; the rest is
	// 421, IP literals and "localhost" included; there is no probe path.
	if resp, _ := s.plainDo(t, "GET", "app.example.com", "/x?y=1"); resp.StatusCode != 308 || resp.Header.Get("Location") != "https://app.example.com:"+portOfAddr(s.tlsAddr)+"/x?y=1" {
		t.Errorf("redirect: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ := s.plainDo(t, "GET", "off.example.com", "/"); resp.StatusCode != 503 {
		t.Errorf("no certificate: %d", resp.StatusCode)
	}
	for _, host := range []string{"nobody.example.com", "127.0.0.1", "localhost", "203.0.113.9", "[::1]"} {
		if resp, _ := s.plainDo(t, "GET", host, "/"); resp.StatusCode != 421 {
			t.Errorf("%s on :80: %d", host, resp.StatusCode)
		}
	}
	resp, _ := s.plainDo(t, "GET", "app.example.com", "/.well-known/serverdock/probe/"+strings.Repeat("a", 32))
	if resp.StatusCode != 308 {
		t.Errorf("the probe path must be an ordinary path of the app: %d", resp.StatusCode)
	}
}

// Plan 0046 D: the real edge proxy serves a certificate made on its server, across a
// renewal and a restart without the panel.
func TestEdgeServesACertificateOfThisServer(t *testing.T) {
	data, ca := t.TempDir(), newSiteCA(t)
	certs := openSites(t, data)
	const host = "own.example.com"
	install := func() {
		t.Helper()
		csr, err := certs.Request(host)
		if err != nil {
			t.Fatal(err)
		}
		if err := certs.Install(host, ca.sign(t, csr, nil)); err != nil {
			t.Fatal(err)
		}
	}
	install()
	s := edgeSite(t, TLSPart{})
	part := s.domains(true, "app.example.com")
	part.Domains = append(part.Domains, Domain{Host: host, Upstream: part.Domains[0].Upstream})
	part.Uploaded = []string{host}
	served := func() string {
		t.Helper()
		// As tlsDo: a connection that arrives while the listener is swapped can be reset.
		var last error
		for i := 0; i < 30; i++ {
			conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", s.tlsAddr, &tls.Config{ServerName: host, InsecureSkipVerify: true})
			if err == nil {
				defer conn.Close()
				return conn.ConnectionState().PeerCertificates[0].SerialNumber.String()
			}
			last = err
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal(last)
		return ""
	}
	s.apply(t, Desired{TLS: part})
	first := served()
	// The daily check reads it here: the panel has only its record.
	if st := CertStatus([]string{host}); len(st) != 1 || st[0].Source != SourceUpload || !st[0].Present || len(st[0].SHA256) != 64 || st[0].NotAfter.IsZero() {
		t.Fatalf("%+v", st)
	}
	if want := servedSerial(host); first != want {
		t.Fatalf("served %s, installed %s", first, want)
	}
	if resp, body := s.tlsDo(t, host, host, "/", nil); resp.StatusCode != 200 || body != "app:"+host {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	if resp, _ := s.tlsDo(t, "app.example.com", "app.example.com", "/", nil); resp.StatusCode != 200 {
		t.Fatalf("the other app: %d", resp.StatusCode)
	}
	install() // a renewal needs no apply
	second := served()
	if second == first || second != servedSerial(host) {
		t.Fatal("the renewed certificate is not served")
	}
	// The program starts again: the files are read, then the saved routes applied.
	if err := s.ap.Stop(); err != nil {
		t.Fatal(err)
	}
	siteMap.Store(nil)
	certs = openSites(t, data)
	s.ap = NewApplier(s.cfg)
	if err := s.ap.Start(); err != nil {
		t.Fatal(err)
	}
	s.apply(t, Desired{TLS: part})
	if served() != second {
		t.Fatal("after a restart the certificate is not served")
	}
}

// A private name (plan 0046 G) is served with the internal CA's certificate, and a device that has the
// root accepts it; no authority is asked for it, and without a certificate nothing answers.
func TestEdgeServesAPrivateNameOfTheInternalCA(t *testing.T) {
	certs := openSites(t, t.TempDir())
	const host, bare = "wiki.corp.internal", "nas.lan"
	ca, err := internalca.New("home", []string{"corp.internal", "lan"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	csr, err := certs.Request(host)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := pem.Decode([]byte(csr))
	req, err := x509.ParseCertificateRequest(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	chain, err := internalca.Sign(ca.IssuerPEM, ca.IssuerKey, req.PublicKey, host, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := certs.Install(host, chain); err != nil {
		t.Fatal(err)
	}
	s := edgeSite(t, TLSPart{})
	part := s.domains(true, "app.example.com")
	up := part.Domains[0].Upstream
	part.Domains = append(part.Domains, Domain{Host: host, Upstream: up}, Domain{Host: bare, Block: true, Static: NotRunning()})
	part.Uploaded = []string{host}
	if prod, test, left := part.Automated(nil); slices.Contains(append(prod, test...), host) || slices.Contains(append(prod, test...), bare) || len(left) != 0 {
		t.Fatalf("automated %v %v, left out %v", prod, test, left)
	}
	// A list that names a private name without its certificate is refused as a whole.
	bad := part
	bad.Uploaded = nil
	if err := bad.Validate(); err == nil {
		t.Fatal("a private name without a certificate was accepted")
	}
	s.apply(t, Desired{TLS: part})
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(ca.RootPEM))
	// At the instant of a reload the configuration before it, which has no such name, may still answer (as in tlsDo).
	var conn *tls.Conn
	for i := 0; i < 30; i++ {
		if conn, err = tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", s.tlsAddr, &tls.Config{ServerName: host, RootCAs: roots}); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if resp, body := s.tlsDo(t, host, host, "/", nil); resp.StatusCode != 200 || body != "app:"+host {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	if conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", s.tlsAddr, &tls.Config{ServerName: bare, InsecureSkipVerify: true}); err == nil {
		conn.Close()
		t.Error("a private name with no certificate shows one")
	}
}

// Which certificate a client of the edge proxy gets once it takes uploaded names: an uploaded one only for
// the names it covers, and no certificate at all for any other question.
func TestEdgeUploadedNamesAndNothingElse(t *testing.T) {
	certs, ca := openSites(t, t.TempDir()), newSiteCA(t)
	const exact, wild, auto, held = "own.example.com", "*.wild.example.com", "auto.wild.example.com", "held.example.com"
	for _, host := range []string{exact, wild, held} {
		csr, err := certs.Request(host)
		if err != nil {
			t.Fatal(err)
		}
		if err := certs.Install(host, ca.sign(t, csr, nil)); err != nil {
			t.Fatal(err)
		}
	}
	s := edgeSite(t, TLSPart{})
	part := s.domains(true, auto)
	up := part.Domains[0].Upstream
	part.Domains = append(part.Domains, Domain{Host: exact, Upstream: up}, Domain{Host: wild, Upstream: up},
		Domain{Host: "blocked.wild.example.com", Block: true, Static: NotRunning()},
		Domain{Host: "listed.wild.example.com", Block: true, Static: NotRunning()})
	part.Uploaded = []string{exact, wild, "listed.wild.example.com"}
	s.apply(t, Desired{TLS: part})
	if resp, _ := s.tlsDo(t, auto, auto, "/", nil); resp.StatusCode != 200 { // issued when this returns
		t.Fatalf("the automatic name: %d", resp.StatusCode)
	}

	// served is the serial of the certificate for sni, "" when the handshake fails.
	served := func(sni string) string {
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", s.tlsAddr, &tls.Config{ServerName: sni, InsecureSkipVerify: true})
		if err != nil {
			return ""
		}
		defer conn.Close()
		return conn.ConnectionState().PeerCertificates[0].SerialNumber.String()
	}
	for sni, want := range map[string]string{
		exact:                     servedSerial(exact),
		"OWN.Example.COM":         servedSerial(exact),
		"one.wild.example.com":    servedSerial(wild),
		"listed.wild.example.com": servedSerial(wild),
	} {
		if got := served(sni); got != want || want == "" {
			t.Errorf("%s: certificate %q, want %q", sni, got, want)
		}
	}
	if got := served(auto); got == "" || got == servedSerial(wild) {
		t.Errorf("the automatic name under the wildcard got certificate %q", got)
	}
	// "" is a client that sends no name, as is an address.
	for _, sni := range []string{"", "127.0.0.1", "other.example.org", "sub." + exact, "two.one.wild.example.com", "wild.example.com", held} {
		if got := served(sni); got != "" {
			t.Errorf("%q: the handshake showed certificate %s", sni, got)
		}
	}
	for _, host := range []string{"blocked.wild.example.com", "listed.wild.example.com"} {
		if resp, body := s.tlsDo(t, host, host, "/", nil); resp.StatusCode != 503 || strings.HasPrefix(body, "app:") {
			t.Errorf("%s is a block row under an uploaded wildcard: %d %q", host, resp.StatusCode, body)
		}
	}
	// A block row is chosen by the Host header, also behind another name's handshake.
	if resp, _ := s.tlsDo(t, "one.wild.example.com", "blocked.wild.example.com", "/", nil); resp.StatusCode != 503 {
		t.Errorf("a blocked Host behind another name: %d", resp.StatusCode)
	}
	if resp, _ := s.tlsDo(t, exact, "other.example.org", "/", nil); resp.StatusCode != 421 {
		t.Errorf("an unknown Host: %d", resp.StatusCode)
	}
}
