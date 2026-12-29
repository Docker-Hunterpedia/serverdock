package probe

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// hostAddr is an address of this machine that the rule can allow with the tick: it refuses
// loopback and documentation ranges, so the test servers listen on a private address.
func hostAddr(t *testing.T) string {
	t.Helper()
	as, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range as {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
			ip := netip.MustParseAddr(n.IP.String())
			rule := netpolicy.ProbeRule{OnLink: []netip.Prefix{netip.PrefixFrom(ip, 32)}}
			if rule.Check(ip, 1234, true) != nil {
				continue
			}
			return n.IP.String()
		}
	}
	t.Skip("no private address")
	return ""
}

// allow is a rule that knows nothing of this machine but the test network, on link.
func allow(host string) func(context.Context) (netpolicy.ProbeRule, bool) {
	return func(context.Context) (netpolicy.ProbeRule, bool) {
		return netpolicy.ProbeRule{OnLink: []netip.Prefix{netip.PrefixFrom(netip.MustParseAddr(host), 32)}}, true
	}
}

func server(t *testing.T, host string, h http.HandlerFunc, cert *tls.Certificate) string {
	t.Helper()
	l, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Skip("cannot listen: ", err)
	}
	s := httptest.NewUnstartedServer(h)
	s.Listener.Close()
	s.Listener = l
	s.Config.ErrorLog = nil
	if cert != nil {
		s.TLS = &tls.Config{Certificates: []tls.Certificate{*cert}}
		s.StartTLS()
	} else {
		s.Start()
	}
	t.Cleanup(s.Close)
	return s.URL
}

func selfSigned(t *testing.T, ip string, notAfter time.Time) (*tls.Certificate, *x509.CertPool) {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "t"}, NotBefore: time.Now().Add(-48 * time.Hour),
		NotAfter: notAfter, IPAddresses: []net.IP{net.ParseIP(ip)}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(c)
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, pool
}

func ask(p Prober, r Request) Result {
	if r.Kind == "" {
		r.Kind = KindHTTP
	}
	if r.Kind == KindHTTP && r.StatusMin == 0 {
		r.StatusMin, r.StatusMax = 200, 399
	}
	r.Private = true
	return p.Run(context.Background(), []Request{r})[0]
}

func TestProbeHTTP(t *testing.T) {
	host := hostAddr(t)
	var followed atomic.Int32
	url := server(t, host, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "ServerDock-Check" || r.Header.Get("Accept-Encoding") != "identity" {
			w.WriteHeader(418)
			return
		}
		switch r.URL.Path {
		case "/ok":
			_, _ = io.WriteString(w, "hello world")
		case "/error":
			w.WriteHeader(500)
		case "/redirect":
			http.Redirect(w, r, "http://127.0.0.1:1/x", http.StatusFound)
		case "/followed":
			followed.Add(1)
		case "/slow":
			time.Sleep(time.Second)
		case "/endless":
			for {
				if _, err := io.WriteString(w, strings.Repeat("x", 4096)); err != nil {
					return
				}
			}
		case "/headers":
			w.Header().Set("X-Big", strings.Repeat("x", 64<<10))
		}
	}, nil)
	p := Prober{Rule: allow(host), Timeout: 500 * time.Millisecond}
	for _, c := range []struct {
		name   string
		req    Request
		reason string
		status int
	}{
		{"good", Request{Address: url + "/ok"}, "", 200},
		{"word", Request{Address: url + "/ok", Word: "world"}, "", 200},
		{"word missing", Request{Address: url + "/ok", Word: "absent"}, ReasonWordMissing, 200},
		{"status", Request{Address: url + "/error"}, ReasonStatus, 500},
		{"a redirect is an answer", Request{Address: url + "/redirect"}, "", 302},
		{"slow", Request{Address: url + "/slow"}, ReasonTimeout, 0},
		{"endless text", Request{Address: url + "/endless", Word: "absent"}, ReasonWordMissing, 200},
		{"huge headers", Request{Address: url + "/headers"}, ReasonBadResponse, 0},
	} {
		got := ask(p, c.req)
		if got.Reason != c.reason || got.Status != c.status || got.OK != (c.reason == "") {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
	if followed.Load() != 0 {
		t.Error("a redirect was followed")
	}
}

// A proxy in the environment is never used: it would be judged instead of the target.
func TestProbeIgnoresProxy(t *testing.T) {
	host := hostAddr(t)
	var proxied atomic.Int32
	proxy := server(t, host, func(http.ResponseWriter, *http.Request) { proxied.Add(1) }, nil)
	t.Setenv("HTTP_PROXY", proxy)
	t.Setenv("HTTPS_PROXY", proxy)
	t.Setenv("http_proxy", proxy)
	url := server(t, host, func(http.ResponseWriter, *http.Request) {}, nil)
	p := Prober{Rule: allow(host)}
	if got := ask(p, Request{Address: url}); !got.OK {
		t.Errorf("%+v", got)
	}
	// And a refused target is not reached through it.
	if got := ask(p, Request{Address: "http://127.0.0.1:80/"}); got.Reason != ReasonAddressRefused {
		t.Errorf("%+v", got)
	}
	if proxied.Load() != 0 {
		t.Error("the proxy was used")
	}
}

func TestProbeCertificates(t *testing.T) {
	host := hostAddr(t)
	for _, c := range []struct {
		name   string
		after  time.Duration
		reason string
		trust  bool
	}{
		{"good", 10*24*time.Hour + time.Hour, "", true},
		{"ended", -time.Hour, ReasonCertificateEnded, true},
		{"unknown authority", 10 * 24 * time.Hour, ReasonTLS, false},
	} {
		cert, pool := selfSigned(t, host, time.Now().Add(c.after))
		url := server(t, host, func(http.ResponseWriter, *http.Request) {}, cert)
		p := Prober{Rule: allow(host)}
		if c.trust {
			p.Roots = pool
		}
		got := ask(p, Request{Address: url})
		if got.Reason != c.reason {
			t.Errorf("%s: %+v", c.name, got)
		}
		if c.reason == "" && (got.CertDays == nil || *got.CertDays != 10) {
			t.Errorf("%s: days %v", c.name, got.CertDays)
		}
	}
}

func TestProbeTCPAndRefusals(t *testing.T) {
	host := hostAddr(t)
	l, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Skip(err)
	}
	addr := l.Addr().String()
	p := Prober{Rule: allow(host), Timeout: time.Second}
	if got := ask(p, Request{Kind: KindTCP, Address: addr}); !got.OK {
		t.Errorf("open: %+v", got)
	}
	l.Close()
	if got := ask(p, Request{Kind: KindTCP, Address: addr}); got.Reason != ReasonRefused {
		t.Errorf("closed: %+v", got)
	}
	own := Prober{Rule: func(context.Context) (netpolicy.ProbeRule, bool) {
		return netpolicy.ProbeRule{Own: []netip.Addr{netip.MustParseAddr(host)}}, true
	}}
	if got := ask(own, Request{Kind: KindTCP, Address: addr}); got.Reason != ReasonOwnPort {
		t.Errorf("own port: %+v", got)
	}
	unknown := Prober{Rule: func(context.Context) (netpolicy.ProbeRule, bool) { return netpolicy.ProbeRule{}, false }}
	if got := ask(unknown, Request{Kind: KindTCP, Address: addr}); got.Reason != ReasonNetworksUnknown || got.OK {
		t.Errorf("unknown networks: %+v", got)
	}
}

func TestParseAddress(t *testing.T) {
	for _, bad := range []string{"", "ftp://a.example", "https://user:pw@a.example/", "https://a.example/#x", "https://a.example/#", "https://", "https://a b/", "https://a.example:0/", "https://a.example:/"} {
		if _, err := ParseAddress(KindHTTP, bad); err == nil {
			t.Errorf("accepted %q", bad)
		} else if err != ErrAddress {
			t.Errorf("the error is not the fixed one for %q", bad)
		}
	}
	for _, good := range []string{"https://a.example/p?t=1", "http://10.0.0.1:8080", "https://[2606:4700::1]/"} {
		if _, err := ParseAddress(KindHTTP, good); err != nil {
			t.Errorf("refused %q: %v", good, err)
		}
	}
	if _, err := ParseAddress(KindTCP, "db.example:5432"); err != nil {
		t.Error(err)
	}
	if _, err := ParseAddress(KindTCP, "db.example"); err == nil {
		t.Error("a TCP address needs a port")
	}
}

// The word is found wherever it falls across the reads, and only when it is there.
func TestContainsAcrossReads(t *testing.T) {
	const word = "needle-in-the-page"
	for _, at := range []int{0, 4<<10 - 5, 4 << 10, 4<<10 + len(word) - 1, 3*(4<<10) - 1, 100_000} {
		page := strings.Repeat("a", at) + word + strings.Repeat("b", 9000)
		for name, r := range map[string]io.Reader{"whole": strings.NewReader(page), "in small pieces": iotest.OneByteReader(strings.NewReader(page))} {
			if name == "in small pieces" && at > 5000 {
				continue
			}
			if ok, err := contains(r, []byte(word)); !ok || err != nil {
				t.Errorf("%s, at %d: %v %v", name, at, ok, err)
			}
		}
	}
	if ok, err := contains(strings.NewReader(strings.Repeat("needle-in-the-pag ", 2000)), []byte(word)); ok || err != nil {
		t.Errorf("a word that is not there: %v %v", ok, err)
	}
	if ok, err := contains(iotest.ErrReader(io.ErrUnexpectedEOF), []byte(word)); ok || err == nil {
		t.Errorf("a broken answer: %v %v", ok, err)
	}
}
