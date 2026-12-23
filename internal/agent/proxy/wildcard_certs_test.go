package proxy

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// Plan 0041, real Caddy with the internal issuer: which certificate answers which name, for
// each pair of policies. A wildcard covers one label and is one certificate from the list.

// certFor is the names on the certificate a handshake with sni gets ("panel" for the leaf,
// "none" when the handshake fails) and its serial.
func certFor(s *site, sni string) (string, int64) {
	c, err := servedCert(s, sni)
	for i := 0; err != nil && i < 10; i++ {
		time.Sleep(100 * time.Millisecond)
		c, err = servedCert(s, sni)
	}
	switch {
	case err != nil:
		return "none", 0
	case c.Subject.CommonName == "serverdock panel":
		return "panel", 0
	}
	return strings.Join(c.DNSNames, " "), c.SerialNumber.Int64()
}

func waitOwn(t *testing.T, s *site, names ...string) {
	t.Helper()
	waitUntil(t, 20*time.Second, "certificates for "+strings.Join(names, " "), func() bool {
		return !slices.ContainsFunc(CertStatus(names), func(h HostStatus) bool { return !h.Present })
	})
}

func TestWildcardCertificatePolicyPairs(t *testing.T) {
	t.Run("managed wildcard and exact names", func(t *testing.T) {
		resetUploads(t)
		s := newSite(t, TLSPart{}, nil)
		part := s.domains(true, "*.example.com", "shop.example.com", "wait.example.com")
		part.Domains[2].Paused = true // no certificate of its own yet
		up := newUpload(t, time.Hour, "up.example.com")
		mustPut(t, "up.example.com", up)
		part.Domains = append(part.Domains, Domain{Host: "up.example.com", Upstream: hostPort(s.app)})
		part.Uploaded = []string{"up.example.com"}
		s.apply(t, Desired{TLS: part})
		waitOwn(t, s, "*.example.com", "shop.example.com")
		for sni, want := range map[string]string{"shop.example.com": "shop.example.com", "other.example.com": "*.example.com",
			"wait.example.com": "*.example.com", "up.example.com": "up.example.com"} {
			if got, _ := certFor(s, sni); got != want {
				t.Errorf("%s: %q, want %q", sni, got, want)
			}
		}
		if _, serial := certFor(s, "up.example.com"); serial != up.serial {
			t.Errorf("the upload was not served under a wildcard: %d", serial)
		}
		// Two questions: the redirect asks for any certificate, the page for the name's own.
		st := CertStatus([]string{"wait.example.com", "shop.example.com"})
		if st[0].Present || st[0].CoveredBy != "*.example.com" || !st[1].Present || st[1].CoveredBy != "" {
			t.Errorf("%+v", st)
		}
		for _, host := range []string{"wait.example.com", "other.example.com"} {
			if resp, _ := s.plainDo(t, "GET", host, "/"); resp.StatusCode < 300 || resp.StatusCode > 399 {
				t.Errorf(":80 %s: %d", host, resp.StatusCode)
			}
		}
	})

	t.Run("uploaded wildcard", func(t *testing.T) {
		resetUploads(t)
		s := newSite(t, TLSPart{}, nil)
		wild, exact := newUpload(t, time.Hour, "*.example.com"), newUpload(t, time.Hour, "up.example.com")
		mustPut(t, "*.example.com", wild)
		mustPut(t, "up.example.com", exact)
		part := s.domains(true, "*.example.com", "shop.example.com", "up.example.com")
		part.Uploaded = []string{"*.example.com", "up.example.com"}
		s.apply(t, Desired{TLS: part})
		waitOwn(t, s, "shop.example.com")
		waitUntil(t, 10*time.Second, "the wildcard upload", func() bool { _, n := certFor(s, "other.example.com"); return n == wild.serial })
		if _, n := certFor(s, "up.example.com"); n != exact.serial {
			t.Errorf("the exact upload: %d", n)
		}
		if got, n := certFor(s, "shop.example.com"); got != "shop.example.com" || n == wild.serial {
			t.Errorf("an exact name under the uploaded wildcard: %q %d", got, n)
		}
		if resp, _ := s.plainDo(t, "GET", "other.example.com", "/"); resp.StatusCode < 300 || resp.StatusCode > 399 {
			t.Errorf(":80 under an uploaded wildcard: %d", resp.StatusCode)
		}
	})
}

// No handshake ever orders: a name one level down is served by the one listed certificate, a
// name two levels down gets none, and neither adds a certificate.
func TestWildcardHandshakeNeverOrders(t *testing.T) {
	resetUploads(t)
	s := newSite(t, TLSPart{}, nil)
	s.apply(t, Desired{TLS: s.domains(true, "*.example.com")})
	waitOwn(t, s, "*.example.com")
	_, serial := certFor(s, "*.example.com")
	for _, sni := range []string{"a.example.com", "b.example.com"} {
		if got, n := certFor(s, sni); got != "*.example.com" || (serial != 0 && n != serial) {
			t.Errorf("%s: %q %d", sni, got, n)
		}
	}
	for _, sni := range []string{"a.b.example.com", "example.com"} {
		if got, _ := certFor(s, sni); got != "panel" && got != "none" {
			t.Errorf("%s: %q", sni, got)
		}
	}
	for _, h := range CertStatus([]string{"a.example.com", "a.b.example.com", "example.com"}) {
		if h.Present {
			t.Errorf("a certificate was made for %s", h.Host)
		}
	}
}

// txtServer is the DNS01 of the Pebble test: the records go to Pebble's challenge DNS.
type txtServer struct {
	p       *pebble
	mu      sync.Mutex
	present []string
	left    map[string]int
	fail    bool
}

func (d *txtServer) PresentTXT(_ context.Context, name, value string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fail {
		return errors.New("refused")
	}
	d.present = append(d.present, name)
	d.left[name+" "+value] = 1
	d.p.mgmt("/set-txt", map[string]any{"host": name + ".", "value": value})
	return nil
}

func (d *txtServer) CleanUpTXT(_ context.Context, name, value string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.left, name+" "+value)
	d.p.mgmt("/clear-txt", map[string]any{"host": name + "."})
	return nil
}

// zoneDNS is the resolver certmagic asks: the challenge server has no SOA, which certmagic
// needs to find the zone, so this answers that and passes every other question on.
func zoneDNS(t *testing.T, upstream string) string {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &dns.Server{PacketConn: pc, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		r := new(dns.Msg).SetReply(q)
		if q.Question[0].Qtype == dns.TypeSOA {
			if q.Question[0].Name == "example.com." {
				r.Answer = []dns.RR{&dns.SOA{Hdr: dns.RR_Header{Name: "example.com.", Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: 1},
					Ns: "ns.example.com.", Mbox: "a.example.com.", Serial: 1, Refresh: 1, Retry: 1, Expire: 1, Minttl: 1}}
			}
		} else if a, err := dns.Exchange(q, upstream); err == nil {
			r = a
		}
		_ = w.WriteMsg(r)
	})}
	started := make(chan struct{})
	srv.NotifyStartedFunc = func() { close(started) }
	done := make(chan error, 1)
	go func() { done <- srv.ActivateAndServe() }()
	<-started
	t.Cleanup(func() { _ = srv.Shutdown(); <-done })
	return pc.LocalAddr().String()
}

// A wildcard is ordered by DNS-01 through dns.providers.serverdock, and its record is removed.
func TestPebbleIssuesAWildcardOverDNS01(t *testing.T) {
	needPebble(t)
	p := startPebble(t, pebbleOpts{})
	d := &txtServer{p: p, left: map[string]int{}}
	SetDNS01(d)
	dns01Resolvers = []string{zoneDNS(t, p.DNS)}
	t.Cleanup(func() { SetDNS01(nil); dns01Resolvers = nil })
	resetUploads(t)
	s := newSite(t, TLSPart{}, nil)
	part := s.domains(false, "*.example.com")
	part.ACME = ACME{Directory: p.dirURL, CARootFile: p.root}
	part.Domains[0].Challenge = "dns"
	s.apply(t, Desired{TLS: part})
	waitUntil(t, 90*time.Second, "the wildcard certificate", func() bool { return CertStatus([]string{"*.example.com"})[0].Present })
	if got, _ := certFor(s, "shop.example.com"); got != "*.example.com" {
		t.Errorf("served %q", got)
	}
	waitUntil(t, 20*time.Second, "the record to be removed", func() bool { d.mu.Lock(); defer d.mu.Unlock(); return len(d.left) == 0 })
	d.mu.Lock()
	defer d.mu.Unlock()
	if !slices.Contains(d.present, "_acme-challenge.example.com") {
		t.Errorf("presented %v", d.present)
	}
}
