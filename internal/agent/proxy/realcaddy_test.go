package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caddyserver/certmagic"

	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

// Tests against a real embedded Caddy with domains (plan 0006 step 4). They use
// Caddy's internal issuer (install_trust false) wherever a certificate is needed
// and no network: the ones that need an ACME CA use Pebble (pebble_test.go).

type site struct {
	ap       *Applier
	cfg      Config
	cpHits   atomic.Int64
	cpXFF    atomic.Value // the X-Forwarded-For the control plane saw last
	cpHost   atomic.Value
	app      *httptest.Server
	httpAddr string // :80 listener, host:port
	tlsAddr  string // :443 listener, host:port
}

func newSite(t *testing.T, tlsPart TLSPart, edit func(*Config)) *site {
	t.Helper()
	s := &site{}
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.cpHits.Add(1)
		s.cpXFF.Store(strings.Join(r.Header.Values("X-Forwarded-For"), ","))
		s.cpHost.Store(r.Host)
		fmt.Fprint(w, "control plane")
	}))
	t.Cleanup(cp.Close)
	s.app = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "app:"+r.Host) }))
	t.Cleanup(s.app.Close)
	dir := lateTempDir(t)
	leaf, err := pki.EnsurePanelLeaf(pki.PanelOptions{Dir: filepath.Join(dir, "pki")})
	if err != nil {
		t.Fatal(err)
	}
	s.httpAddr, s.tlsAddr = freeAddr(t), freeAddr(t)
	for s.tlsAddr == s.httpAddr { // freeAddr closes its listener, so two calls can return the same port
		s.tlsAddr = freeAddr(t)
	}
	s.cfg = Config{DataDir: dir, Listen: s.httpAddr, Upstream: hostPort(cp),
		Panel: &Panel{Listen: s.tlsAddr, CertFile: leaf.CertFile, Hosts: []string{"panel.lan.example"}}, TLS: tlsPart}
	if edit != nil {
		edit(&s.cfg)
	}
	// The addresses tests dial: a wildcard listener is dialed on loopback.
	dial := func(l string) string {
		if h, p, _ := net.SplitHostPort(l); h == "" {
			return "127.0.0.1:" + p
		}
		return l
	}
	s.httpAddr, s.tlsAddr = dial(s.cfg.Listen), dial(s.cfg.Panel.Listen)
	s.ap = NewApplier(s.cfg)
	if err := s.ap.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.ap.Stop() })
	return s
}

// appDomains is a TLS part whose every domain proxies to the site's app server.
func (s *site) domains(internal bool, names ...string) TLSPart {
	p := TLSPart{}
	if internal {
		p.ACME.Issuer = IssuerInternal
	}
	for _, n := range names {
		p.Domains = append(p.Domains, Domain{Host: n, Upstream: hostPort(s.app)})
	}
	return p
}

func (s *site) apply(t *testing.T, d Desired) Result {
	t.Helper()
	res, err := s.ap.ApplyDesired(context.Background(), d, false)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// tlsDo sends one request over HTTPS to the site's :443 with the given SNI and Host.
func (s *site) tlsDo(t *testing.T, sni, host, path string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", s.tlsAddr)
		},
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true, ServerName: sni},
	}
	defer tr.CloseIdleConnections()
	req, _ := http.NewRequest("GET", "https://"+host+path, nil)
	req.Host = host
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	var last error
	for i := 0; i < 30; i++ {
		resp, err := (&http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
		if err == nil {
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			return resp, string(b)
		}
		last = err
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("GET https://%s%s: %v", host, path, last)
	return nil, ""
}

// plainDo sends one request to :80 with the given Host and no redirect following.
func (s *site) plainDo(t *testing.T, method, host, path string) (*http.Response, string) {
	t.Helper()
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", s.httpAddr)
	}}
	defer tr.CloseIdleConnections()
	req, _ := http.NewRequest(method, "http://"+host+path, nil)
	req.Host = host
	var last error
	for i := 0; i < 30; i++ {
		resp, err := (&http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
		if err == nil {
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			return resp, string(b)
		}
		last = err
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s http://%s%s: %v", method, host, path, last)
	return nil, ""
}

func portOfAddr(addr string) string { _, p, _ := net.SplitHostPort(addr); return p }

func TestUnknownHostIs421FromCaddy(t *testing.T) {
	s := newSite(t, TLSPart{}, nil)
	s.apply(t, Desired{TLS: s.domains(false, "app.example.com")})
	for _, host := range []string{"nobody.example.com", "app.example.com.evil.example", "xn--bad", "a_b.example.com"} {
		resp, body := s.tlsDo(t, "app.example.com", host, "/", nil)
		if resp.StatusCode != 421 || !strings.Contains(body, "misdirected") {
			t.Errorf("%s: %d %q", host, resp.StatusCode, body)
		}
	}
	// Also with only a panel domain (no route B): 421 from the handler itself.
	s2 := newSite(t, TLSPart{PanelDomain: "panel.example.com", ACME: ACME{Issuer: IssuerInternal}}, nil)
	if resp, _ := s2.tlsDo(t, "x", "nobody.example.com", "/", nil); resp.StatusCode != 421 {
		t.Errorf("no route B: %d", resp.StatusCode)
	}
	if s.cpHits.Load() != 0 || s2.cpHits.Load() != 0 {
		t.Error("an unknown host reached the control plane")
	}
}

func TestAppDomainNeverReachesTheControlPlane(t *testing.T) {
	s := newSite(t, TLSPart{}, nil)
	s.apply(t, Desired{TLS: s.domains(false, "app.example.com", "other.example.com")})
	for _, host := range []string{"app.example.com", "other.example.com", "APP.EXAMPLE.COM", "app.example.com.", "app.example.com:443"} {
		resp, body := s.tlsDo(t, "app.example.com", host, "/x", nil)
		if resp.StatusCode != 200 || !strings.HasPrefix(body, "app:") {
			t.Errorf("%s: %d %q", host, resp.StatusCode, body)
		}
	}
	// Every panel host reaches the control plane: an IP literal, localhost, a
	// --panel-host name.
	for _, host := range []string{"127.0.0.1", "localhost", "[::1]", "panel.lan.example", "203.0.113.9"} {
		resp, body := s.tlsDo(t, "localhost", host, "/", nil)
		if resp.StatusCode != 200 || body != "control plane" {
			t.Errorf("%s: %d %q", host, resp.StatusCode, body)
		}
	}
	if got := s.cpHits.Load(); got != 5 {
		t.Errorf("control plane saw %d requests, want the 5 panel-host ones", got)
	}
	// A client cannot reach the control plane by sending a panel host in a header
	// that is not Host, nor with an app SNI.
	before := s.cpHits.Load()
	s.tlsDo(t, "localhost", "app.example.com", "/", map[string]string{"X-Forwarded-Host": "127.0.0.1", "Forwarded": "host=127.0.0.1"})
	if s.cpHits.Load() != before {
		t.Error("a forwarded header chose route A")
	}
}

func TestForgedXFFOnSocketIgnoredByCaddyOverHTTPS(t *testing.T) {
	s := newSite(t, TLSPart{}, nil)
	s.apply(t, Desired{TLS: s.domains(false, "app.example.com")})
	s.tlsDo(t, "localhost", "127.0.0.1", "/", map[string]string{"X-Forwarded-For": "1.2.3.4", "X-Real-IP": "5.6.7.8"})
	if got := s.cpXFF.Load(); got != "127.0.0.1" {
		t.Errorf("the control plane saw X-Forwarded-For %q: Caddy must replace it with the peer", got)
	}
}

func TestHSTSOnlyOnThePanelDomainWithoutIncludeSubDomainsOrPreload(t *testing.T) {
	tl := TLSPart{PanelDomain: "panel.example.com", ACME: ACME{Issuer: IssuerInternal}}
	tl.Domains = []Domain{{Host: "app.example.com", Upstream: "10.0.0.1:80"}}
	s := newSite(t, tl, nil)
	resp, _ := s.tlsDo(t, "panel.example.com", "panel.example.com", "/", nil)
	if got := resp.Header.Get("Strict-Transport-Security"); got != "max-age=31536000" {
		t.Errorf("panel domain HSTS %q", got)
	}
	for _, host := range []string{"127.0.0.1", "localhost", "panel.lan.example", "app.example.com", "203.0.113.4"} {
		resp, _ := s.tlsDo(t, "localhost", host, "/", nil)
		if resp.Header.Get("Strict-Transport-Security") != "" {
			t.Errorf("%s got HSTS", host)
		}
	}
	h := resp.Header.Get("Strict-Transport-Security")
	if strings.Contains(strings.ToLower(h), "includesubdomains") || strings.Contains(strings.ToLower(h), "preload") {
		t.Error(h)
	}
}

func TestProbeAnswersOnlyTheNonceShape(t *testing.T) {
	s := newSite(t, TLSPart{}, nil)
	s.apply(t, Desired{TLS: s.domains(false, "app.example.com")})
	nonce := strings.Repeat("ab12", 8)
	resp, body := s.plainDo(t, "GET", "app.example.com", "/.well-known/serverdock/probe/"+nonce)
	if resp.StatusCode != 200 || body != ProbeAnswer(nonce, "app.example.com") || len(body) != 64 {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	// The answer is bound to the host and the nonce.
	if body == ProbeAnswer(nonce, "other.example.com") || body == ProbeAnswer(strings.Repeat("cd34", 8), "app.example.com") {
		t.Error("the answer does not depend on host and nonce")
	}
	for _, bad := range []string{
		"/.well-known/serverdock/probe/" + nonce[:31],             // short
		"/.well-known/serverdock/probe/" + nonce + "0",            // long
		"/.well-known/serverdock/probe/" + strings.ToUpper(nonce), // not lowercase hex
		"/.well-known/serverdock/probe/" + strings.Repeat("g", 32),
		"/.well-known/serverdock/probe/" + nonce + "/x",
		"/.well-known/serverdock/probe/",
		"/.well-known/serverdock/other",
		"/.well-known/serverdock/",
		"/.well-known/serverdock/probe/../probe/" + nonce,
	} {
		if resp, body := s.plainDo(t, "GET", "app.example.com", bad); resp.StatusCode != 404 || strings.Contains(body, ProbeAnswer(nonce, "app.example.com")) {
			t.Errorf("%s: %d %q", bad, resp.StatusCode, body)
		}
	}
	// POST is not the probe.
	if resp, _ := s.plainDo(t, "POST", "app.example.com", "/.well-known/serverdock/probe/"+nonce); resp.StatusCode != 404 {
		t.Errorf("POST: %d", resp.StatusCode)
	}
}

// M2's redirect behaviour on :80, now Go code (plan 0003; plan 0006 D14).
func TestPlainHTTPRedirectsForPanelHostsAnd421ForTheRest(t *testing.T) {
	s := newSite(t, TLSPart{}, nil)
	port := portOfAddr(s.tlsAddr)
	for _, c := range []struct{ host, want string }{
		{"127.0.0.1", "https://127.0.0.1:" + port + "/p/q?x=1"},
		{"localhost", "https://localhost:" + port + "/p/q?x=1"},
		{"[::1]", "https://[::1]:" + port + "/p/q?x=1"},
		{"203.0.113.9", "https://203.0.113.9:" + port + "/p/q?x=1"},
		{"[2001:db8::1]", "https://[2001:db8::1]:" + port + "/p/q?x=1"},
		{"PANEL.lan.example", "https://panel.lan.example:" + port + "/p/q?x=1"},
		{"panel.lan.example.", "https://panel.lan.example:" + port + "/p/q?x=1"},
	} {
		resp, _ := s.plainDo(t, "GET", c.host, "/p/q?x=1")
		if resp.StatusCode != 308 || resp.Header.Get("Location") != c.want {
			t.Errorf("%s: %d %q, want %q", c.host, resp.StatusCode, resp.Header.Get("Location"), c.want)
		}
	}
	for _, host := range []string{"evil.example.com", "nobody.example.com", "xn--x", "01.2.3.4"} {
		if resp, _ := s.plainDo(t, "GET", host, "/"); resp.StatusCode != 421 {
			t.Errorf("%s: %d", host, resp.StatusCode)
		}
	}
	if s.cpHits.Load() != 0 {
		t.Error(":80 reached the control plane")
	}
}

func rawRequest(t *testing.T, addr, req string) (status, location string) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprint(c, req)
	r := bufio.NewReader(c)
	line, _ := r.ReadString('\n')
	for {
		h, err := r.ReadString('\n')
		if err != nil || strings.TrimSpace(h) == "" {
			break
		}
		if strings.HasPrefix(strings.ToLower(h), "location:") {
			location = strings.TrimSpace(h[len("location:"):])
		}
	}
	f := strings.Fields(line)
	if len(f) >= 2 {
		status = f[1]
	}
	return
}

func TestRedirectTargetsIgnoreAbsoluteFormAndDoubleSlash(t *testing.T) {
	tl := TLSPart{PanelDomain: "panel.example.com", ACME: ACME{Issuer: IssuerInternal}}
	s := newSite(t, tl, nil)
	port := portOfAddr(s.tlsAddr)
	// A double slash stays in the path, after the fixed authority.
	st, loc := rawRequest(t, s.httpAddr, "GET //evil.example.net/x HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")
	if st != "308" || loc != "https://127.0.0.1:"+port+"//evil.example.net/x" {
		t.Errorf("double slash: %s %q", st, loc)
	}
	// An absolute-form target names another host: Go takes it as the Host, so it is
	// never a panel host (421), and no Location is built from it.
	st, loc = rawRequest(t, s.httpAddr, "GET http://evil.example.net/x HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")
	if st != "421" || loc != "" {
		t.Errorf("absolute form: %s %q", st, loc)
	}
	// Whatever the request carries, the panel domain redirect is built from the
	// configured name only (checked with the trust verdict forced).
	defer func(f func(string) []certmagic.Certificate) { matchingCerts = f }(matchingCerts)
	matchingCerts = func(string) []certmagic.Certificate { return nil }
	st, loc = rawRequest(t, s.httpAddr, "GET /a%2Fb?q=%7B HTTP/1.1\r\nHost: panel.example.com\r\nConnection: close\r\n\r\n")
	if st != "503" || loc != "" {
		t.Errorf("an untrusted panel domain: %s %q", st, loc)
	}
}

var listenerPorts = regexp.MustCompile(`:(\d+)$`)

func TestListenersAcceptIPv6(t *testing.T) {
	if ln, err := net.Listen("tcp6", "[::1]:0"); err != nil {
		t.Skipf("this host has no ::1: %v", err)
	} else {
		ln.Close()
	}
	s := newSite(t, TLSPart{}, func(c *Config) {
		c.Listen = ":" + strconv.Itoa(freePort(t))
		c.Panel.Listen = ":" + strconv.Itoa(freePort(t))
	})
	for _, c := range []struct{ addr, port string }{{"127.0.0.1", portOfAddr(s.cfg.Panel.Listen)}, {"[::1]", portOfAddr(s.cfg.Panel.Listen)}} {
		// When ::1 exists but the dial fails, this fails: it never skips.
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", c.addr+":"+c.port, &tls.Config{InsecureSkipVerify: true, ServerName: "localhost"})
		if err != nil {
			t.Errorf("%s: %v", c.addr, err)
			continue
		}
		conn.Close()
	}
	for _, c := range []string{"127.0.0.1", "[::1]"} {
		conn, err := net.DialTimeout("tcp", c+":"+portOfAddr(s.cfg.Listen), 3*time.Second)
		if err != nil {
			t.Errorf(":80 on %s: %v", c, err)
			continue
		}
		conn.Close()
	}
}

// The :80 answers for an app domain, with presence stubbed (no CA needed).
func TestHTTPRedirectOnlyWhenPresent(t *testing.T) {
	tl := TLSPart{Domains: []Domain{
		{Host: "ready.example.com", Upstream: "10.0.0.1:80"},
		{Host: "waiting.example.com", Upstream: "10.0.0.1:80"},
		{Host: "upload.example.com", Upstream: "10.0.0.1:80"},
		{Host: "test.example.com", Upstream: "10.0.0.1:80", Test: true},
		{Host: "paused.example.com", Upstream: "10.0.0.1:80", Paused: true},
	}}
	s := newSite(t, tl, nil)
	pki := newTestPKI(t)
	defer func(f func(string) []certmagic.Certificate) { matchingCerts = f }(matchingCerts)
	matchingCerts = func(name string) []certmagic.Certificate {
		switch name {
		case "ready.example.com", "test.example.com":
			return []certmagic.Certificate{pki.cert(t, name, time.Hour)}
		}
		return nil
	}
	// An expired upload still redirects; a waiting upload name (no map entry) does not.
	expired := pki.cert(t, "upload.example.com", -time.Hour).Certificate
	m := map[string]*tls.Certificate{"upload.example.com": &expired}
	certMap.Store(&m)
	defer certMap.Store(nil)
	port := portOfAddr(s.tlsAddr)

	resp, _ := s.plainDo(t, "GET", "ready.example.com", "/a?b=c")
	if resp.StatusCode != 308 || resp.Header.Get("Location") != "https://ready.example.com:"+port+"/a?b=c" {
		t.Errorf("ready: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ := s.plainDo(t, "GET", "upload.example.com", "/"); resp.StatusCode != 308 {
		t.Errorf("an expired upload must still redirect: %d", resp.StatusCode)
	}
	for _, host := range []string{"waiting.example.com", "paused.example.com"} {
		resp, body := s.plainDo(t, "GET", host, "/")
		if resp.StatusCode != 503 || resp.Header.Get("Retry-After") != "60" || !strings.Contains(body, "HTTPS for this address isn't ready yet") {
			t.Errorf("%s: %d %q %v", host, resp.StatusCode, body, resp.Header)
		}
	}
	// A test domain gets the test variant even though a certificate is present.
	resp, body := s.plainDo(t, "GET", "test.example.com", "/")
	if resp.StatusCode != 503 || !strings.Contains(body, "test certificates that browsers don't trust") || resp.Header.Get("Location") != "" {
		t.Errorf("test: %d %q", resp.StatusCode, body)
	}
	if resp, _ := s.plainDo(t, "GET", "unknown.example.com", "/"); resp.StatusCode != 421 {
		t.Errorf("unknown: %d", resp.StatusCode)
	}
}

// ---- tickers ----

func TestAppTickerCountsPerState(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, TLSPart{}, nil)
	waitTickers(t, 1) // the panel's, since M1
	d := Desired{}
	check := func(name string, want int) {
		t.Helper()
		if _, err := s.ap.ApplyDesired(ctx, d, false); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		waitTickers(t, want)
	}
	check("no port, no domain", 1)
	d.Routes = []AppRoute{{Port: freePort(t), Static: NotRunning()}}
	check("public ports only", 2)
	d.Routes = nil
	d.TLS = TLSPart{Domains: []Domain{{Host: "wait.example.com"}}} // a waiting-upload domain counts
	check("app domains only", 2)
	d.Routes = []AppRoute{{Port: freePort(t), Static: NotRunning()}}
	check("both", 3)
	// A panel domain alone adds no route B and so no ticker.
	d = Desired{TLS: TLSPart{PanelDomain: "panel.example.com", ACME: ACME{Issuer: IssuerInternal}}}
	check("panel domain only", 1)
	// A deploy switch, a host swap and a keep-IP toggle never rebuild a ticker.
	d = Desired{TLS: TLSPart{Domains: []Domain{{Host: "a.example.com", Upstream: "10.0.0.2:80"}}}, Routes: []AppRoute{{Port: freePort(t), Upstream: "10.0.0.2:81"}}}
	check("both again", 3)
	before := tickerGoroutineIDs()
	d.TLS.Domains[0].Upstream = "10.0.0.3:80"
	d.Routes[0].Upstream = "10.0.0.3:81"
	d.KeepIP = true
	check("a swap", 3)
	if after := tickerGoroutineIDs(); !sameSet(before, after) {
		t.Error("a table swap rebuilt a ticker goroutine")
	}
	// The tunnel's socket server has one of its own (plan 0041).
	d = Desired{TLS: TLSPart{Tunnel: true}}
	check("tunnel only", 2)
	d = Desired{TLS: TLSPart{Tunnel: true, Domains: []Domain{{Host: "a.example.com", Upstream: "10.0.0.2:80"}}}, Routes: []AppRoute{{Port: freePort(t), Upstream: "10.0.0.2:81"}}}
	check("all four", 4)
}

var gid = regexp.MustCompile(`goroutine (\d+) \[`)

func tickerGoroutineIDs() map[string]bool {
	buf := make([]byte, 1<<20)
	buf = buf[:runtimeStack(buf)]
	out := map[string]bool{}
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "metricsUpstreamsHealthyUpdater).init.func1") {
			if m := gid.FindStringSubmatch(g); m != nil {
				out[m[1]] = true
			}
		}
	}
	return out
}

func sameSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// ---- the production shape, under -race ----

// Deny permission and internal-issued names, reloads without Stop, concurrent
// handshakes and AllMatchingCertificates reads (plan 0006 step 4; step 5 repeats
// it with the manager policy).
func TestProductionShapeReloadsRaceFree(t *testing.T) {
	ctx := context.Background()
	resetUploads(t)
	up := newUpload(t, time.Hour, "up.example.com")
	mustPut(t, "up.example.com", up) // the manager policy and its map take part in the reloads
	s := newSite(t, TLSPart{}, nil)
	names := []string{"a.example.com", "b.example.com", "c.example.com", "up.example.com"}
	withUpload := func(tl TLSPart) TLSPart {
		tl.Uploaded = []string{"up.example.com"}
		return tl
	}
	s.apply(t, Desired{TLS: withUpload(s.domains(true, names...))})
	var stop atomic.Bool
	var wg sync.WaitGroup
	var handshakes, matches atomic.Int64
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				c, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", s.tlsAddr, &tls.Config{InsecureSkipVerify: true, ServerName: names[int(handshakes.Load())%len(names)]})
				if err == nil {
					handshakes.Add(1)
					c.Close()
				}
				time.Sleep(time.Millisecond)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stop.Load() {
			for _, n := range names {
				matches.Add(int64(len(matchingCerts(n))))
				_ = trusted(n)
				_ = present(n)
			}
			time.Sleep(time.Millisecond)
		}
	}()
	// 12 reloads: add and remove names, change the e-mail, pause a name.
	for i := 0; i < 12; i++ {
		tl := withUpload(s.domains(true, names...))
		switch i % 4 {
		case 0:
			tl.ACME.Email = "ops" + strconv.Itoa(i) + "@example.com"
		case 1:
			tl.Domains = append(tl.Domains, Domain{Host: "extra" + strconv.Itoa(i) + ".example.com", Upstream: hostPort(s.app)})
		case 2:
			tl.Domains[0].Paused = true
		}
		if _, err := s.ap.ApplyDesired(ctx, Desired{TLS: tl}, false); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	stop.Store(true)
	wg.Wait()
	if handshakes.Load() == 0 {
		t.Error("no handshake completed during the reloads")
	}
	if got := serialServed(s, "up.example.com"); got != up.serial {
		t.Errorf("the upload was not served after the reloads: %d", got)
	}
	t.Logf("%d handshakes, %d certificate matches during 12 reloads", handshakes.Load(), matches.Load())
}

// ---- lint ----

// HasCertificateForSubject reads an unlocked map (caddytls.TLS.managing, written
// by Manage and Cleanup): D6 never calls it.
func TestNeverReadsTLSManaging(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(f)
		for i, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			if strings.Contains(line, "HasCertificateForSubject(") || strings.Contains(line, ".managing") {
				t.Errorf("%s:%d reads caddytls.TLS.managing: %s", f, i+1, line)
			}
		}
	}
}

// The bench's burst (S2 and its M4a siblings) requests the server by IP address,
// with and without a port in Host: that must stay a panel host with domains present
// (plan 0006 step 4; the S4 burst itself goes through the remote agent's Caddy, whose
// config is unchanged, TestAgentBuildConfigGolden).
func TestS4BurstHostIsAPanelHost(t *testing.T) {
	s := newSite(t, TLSPart{}, nil)
	s.apply(t, Desired{TLS: s.domains(false, "app.example.com")})
	port := portOfAddr(s.tlsAddr)
	for _, host := range []string{"127.0.0.1", "127.0.0.1:" + port, "172.17.0.1:443", "[::1]:" + port} {
		if resp, body := s.tlsDo(t, "localhost", host, "/healthz?n=1", nil); resp.StatusCode != 200 || body != "control plane" {
			t.Errorf("%s: %d %q", host, resp.StatusCode, body)
		}
	}
}

// lateTempDir is t.TempDir for a directory Caddy may still write to for a moment after
// Stop returns (certmagic's storage setup is asynchronous): the removal is retried
// instead of failing the test on "directory not empty".
func lateTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sdproxy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 40; i++ {
			if os.RemoveAll(dir) == nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	return dir
}

// The IP to panel-domain redirect (D14), with the trust verdict stubbed: it applies to
// GET and HEAD on affected hosts only, never to loopback Hosts or /api/, and only
// while the panel domain's certificate is trusted and keep-IP is off.
func TestIPRedirectsToThePanelDomainOnlyWhileTrusted(t *testing.T) {
	s := newSite(t, TLSPart{PanelDomain: "panel.example.com", ACME: ACME{Issuer: IssuerInternal}}, nil)
	p := newTestPKI(t)
	withCerts(t, map[string][]certmagic.Certificate{"panel.example.com": {p.cert(t, "panel.example.com", time.Hour)}})
	withRoots(t, func() (*x509.CertPool, error) { return p.pool, nil })
	port := portOfAddr(s.tlsAddr)
	want := "https://panel.example.com:" + port + "/a/b?x=1"
	for _, host := range []string{"203.0.113.9", "panel.lan.example", "[2001:db8::1]"} {
		resp, _ := s.tlsDo(t, "localhost", host, "/a/b?x=1", nil)
		if resp.StatusCode != 308 || resp.Header.Get("Location") != want {
			t.Errorf("https %s: %d %q", host, resp.StatusCode, resp.Header.Get("Location"))
		}
		if resp, _ := s.plainDo(t, "GET", host, "/a/b?x=1"); resp.StatusCode != 308 || resp.Header.Get("Location") != want {
			t.Errorf("http %s: %d %q", host, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	// On :80 the same rule: /api/ paths and non-GET methods get the plain redirect to
	// https on the same host, never to the panel domain.
	plain := "https://203.0.113.9:" + port
	if resp, _ := s.plainDo(t, "GET", "203.0.113.9", "/api/v1/x"); resp.StatusCode != 308 || resp.Header.Get("Location") != plain+"/api/v1/x" {
		t.Errorf("GET /api/ on :80: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	for _, method := range []string{"POST", "PUT", "DELETE"} {
		if resp, _ := s.plainDo(t, method, "203.0.113.9", "/a/b"); resp.StatusCode != 308 || resp.Header.Get("Location") != plain+"/a/b" {
			t.Errorf("%s on :80: %d %q", method, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	if resp, _ := s.plainDo(t, "HEAD", "203.0.113.9", "/a/b"); resp.StatusCode != 308 || resp.Header.Get("Location") != want[:len(want)-len("/a/b?x=1")]+"/a/b" {
		t.Errorf("HEAD on :80: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	// Loopback Hosts and /api/ paths are not redirected.
	for _, host := range []string{"127.0.0.1", "localhost", "[::1]"} {
		if resp, body := s.tlsDo(t, "localhost", host, "/", nil); resp.StatusCode != 200 || body != "control plane" {
			t.Errorf("%s: %d %q", host, resp.StatusCode, body)
		}
	}
	if resp, body := s.tlsDo(t, "localhost", "203.0.113.9", "/api/v1/x", nil); resp.StatusCode != 200 || body != "control plane" {
		t.Errorf("/api/: %d %q", resp.StatusCode, body)
	}
	// Keep-IP (the break-glass) turns the redirect off with no load; an untrusted
	// certificate does too.
	loads := LoadAttempts()
	s.apply(t, Desired{TLS: s.cfg.TLS, KeepIP: true})
	if resp, _ := s.tlsDo(t, "localhost", "203.0.113.9", "/", nil); resp.StatusCode != 200 || LoadAttempts() != loads {
		t.Errorf("keep-IP: %d, %d loads", resp.StatusCode, LoadAttempts()-loads)
	}
	s.apply(t, Desired{TLS: s.cfg.TLS})
	withRoots(t, func() (*x509.CertPool, error) { return newTestPKI(t).pool, nil })
	if resp, _ := s.tlsDo(t, "localhost", "203.0.113.9", "/", nil); resp.StatusCode != 200 {
		t.Errorf("untrusted: %d", resp.StatusCode)
	}
}
