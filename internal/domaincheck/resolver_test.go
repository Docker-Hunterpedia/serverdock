package domaincheck

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// dnsServer runs a miekg server on loopback (UDP and TCP on one port) and writes a
// resolv.conf that points at it.
type dnsServer struct {
	port   string
	conf   string
	udpHit atomic.Int64
	tcpHit atomic.Int64
}

func startDNS(t *testing.T, h func(w dns.ResponseWriter, r *dns.Msg, tcp bool)) *dnsServer {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Skip("no loopback UDP:", err)
	}
	_, port, _ := net.SplitHostPort(pc.LocalAddr().String())
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		pc.Close()
		t.Skip("no loopback TCP on the UDP port:", err)
	}
	s := &dnsServer{port: port}
	udp := &dns.Server{PacketConn: pc, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) { s.udpHit.Add(1); h(w, r, false) })}
	tcp := &dns.Server{Listener: ln, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) { s.tcpHit.Add(1); h(w, r, true) })}
	started := make(chan struct{}, 2)
	udp.NotifyStartedFunc = func() { started <- struct{}{} }
	tcp.NotifyStartedFunc = func() { started <- struct{}{} }
	go udp.ActivateAndServe()
	go tcp.ActivateAndServe()
	<-started
	<-started
	t.Cleanup(func() { udp.Shutdown(); tcp.Shutdown() })
	s.conf = filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(s.conf, []byte("nameserver 127.0.0.1\nsearch evil.example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return s
}

func rr(t *testing.T, s string) dns.RR {
	t.Helper()
	r, err := dns.NewRR(s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSystemResolverAgainstALocalServer(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	s := startDNS(t, func(w dns.ResponseWriter, r *dns.Msg, tcp bool) {
		q := r.Question[0]
		mu.Lock()
		asked = append(asked, q.Name+" "+dns.TypeToString[q.Qtype])
		mu.Unlock()
		m := new(dns.Msg)
		m.SetReply(r)
		switch q.Name {
		case "a.example.com.":
			switch q.Qtype {
			case dns.TypeA:
				m.Answer = append(m.Answer, rr(t, "a.example.com. 60 IN A 203.0.113.9"), rr(t, "a.example.com. 60 IN A 203.0.113.10"))
			case dns.TypeAAAA:
				m.Answer = append(m.Answer, rr(t, "a.example.com. 60 IN AAAA 2001:db8::9"))
			case dns.TypeNS:
				m.Answer = append(m.Answer, rr(t, "a.example.com. 60 IN NS bob.ns.cloudflare.com."), rr(t, "other.example.com. 60 IN NS evil.ns.cloudflare.com."), rr(t, "example.com. 60 IN NS parent.ns.cloudflare.com."))
			case dns.TypeCAA:
				m.Answer = append(m.Answer, rr(t, `a.example.com. 60 IN CAA 0 issue "letsencrypt.org"`), rr(t, `a.example.com. 60 IN CAA 128 iodef "mailto:x@example.com"`))
			}
		case "cname.example.com.": // a CNAME chain: only the addresses count, whoever owns them
			m.Answer = append(m.Answer, rr(t, "cname.example.com. 60 IN CNAME target.example.net."))
			if q.Qtype == dns.TypeA {
				m.Answer = append(m.Answer, rr(t, "target.example.net. 60 IN A 198.51.100.1"))
			}
		case "mapped.example.com.":
			if q.Qtype == dns.TypeAAAA {
				m.Answer = append(m.Answer, rr(t, "mapped.example.com. 60 IN AAAA ::ffff:10.0.0.1"))
			}
		case "nodata.example.com.":
		case "gone.example.com.":
			m.Rcode = dns.RcodeNameError
		case "fail.example.com.":
			m.Rcode = dns.RcodeServerFailure
		case "refused.example.com.":
			m.Rcode = dns.RcodeRefused
		case "big.example.com.":
			if !tcp {
				m.Truncated = true // the answer is only whole over TCP
			} else {
				for i := 0; i < 5; i++ {
					m.Answer = append(m.Answer, rr(t, "big.example.com. 60 IN A 192.0.2."+strconv.Itoa(i+1)))
				}
			}
		}
		w.WriteMsg(m)
	})
	r := SystemResolver{Path: s.conf, Port: s.port}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a4, st, err := r.LookupAddrs(ctx, "a.example.com", false)
	if err != nil || st != StatusOK || len(a4) != 2 || a4[0] != netip.MustParseAddr("203.0.113.9") {
		t.Fatalf("%v %v %v", a4, st, err)
	}
	a6, _, err := r.LookupAddrs(ctx, "a.example.com", true)
	if err != nil || len(a6) != 1 || a6[0] != netip.MustParseAddr("2001:db8::9") {
		t.Fatalf("%v %v", a6, err)
	}
	mu.Lock()
	first := asked[0]
	mu.Unlock()
	if first != "a.example.com. A" { // absolute: the search line of resolv.conf is never applied
		t.Errorf("%v", first)
	}
	caa, err := r.LookupCAA(ctx, "a.example.com")
	if err != nil || len(caa) != 2 || caa[0].Tag != "issue" || caa[0].Value != "letsencrypt.org" || caa[1].Flag != 128 {
		t.Fatalf("%+v %v", caa, err)
	}
	if ns, err := r.LookupNS(ctx, "a.example.com"); err != nil || len(ns) != 1 || ns[0] != "bob.ns.cloudflare.com." { // records owned by other names are ignored
		t.Fatalf("NS %v %v", ns, err)
	}
	if ns, err := r.LookupNS(ctx, "gone.example.com"); err != nil || len(ns) != 0 {
		t.Errorf("NS of a missing name: %v %v", ns, err)
	}
	if _, err := r.LookupNS(ctx, "fail.example.com"); err == nil {
		t.Error("an NS failure was taken for an answer")
	}
	if got, _, err := r.LookupAddrs(ctx, "cname.example.com", false); err != nil || len(got) != 1 || got[0] != netip.MustParseAddr("198.51.100.1") {
		t.Errorf("%v %v", got, err)
	}
	if got, _, err := r.LookupAddrs(ctx, "mapped.example.com", true); err != nil || len(got) != 1 || got[0] != netip.MustParseAddr("10.0.0.1") {
		t.Errorf("a mapped address is returned unmapped: %v %v", got, err)
	}
	if got, st, err := r.LookupAddrs(ctx, "nodata.example.com", false); err != nil || st != StatusOK || len(got) != 0 {
		t.Errorf("%v %v %v", got, st, err)
	}
	if got, st, err := r.LookupAddrs(ctx, "gone.example.com", false); err != nil || st != StatusNXDomain || len(got) != 0 {
		t.Errorf("%v %v %v", got, st, err)
	}
	if caa, err := r.LookupCAA(ctx, "gone.example.com"); err != nil || len(caa) != 0 {
		t.Errorf("%v %v", caa, err)
	}
	for _, n := range []string{"fail.example.com", "refused.example.com"} {
		if _, _, err := r.LookupAddrs(ctx, n, false); err == nil {
			t.Errorf("%s: a failure was taken for an answer", n)
		}
		if _, err := r.LookupCAA(ctx, n); err == nil {
			t.Errorf("%s: a CAA failure was taken for an answer", n)
		}
	}
	if got, _, err := r.LookupAddrs(ctx, "big.example.com", false); err != nil || len(got) != 5 || s.tcpHit.Load() == 0 {
		t.Errorf("a truncated answer was not asked again over TCP: %v %v (%d TCP)", got, err, s.tcpHit.Load())
	}
}

func TestSystemResolverWithoutAResolverFails(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]*string{"missing": nil, "empty": ptr(""), "no nameserver": ptr("search example.com\n")} {
		p := filepath.Join(dir, name)
		if content != nil {
			os.WriteFile(p, []byte(*content), 0o600)
		}
		_, _, err := SystemResolver{Path: p}.LookupAddrs(context.Background(), "a.example.com", false)
		if !errors.Is(err, ErrNoResolver) {
			t.Errorf("%s: %v", name, err)
		}
		if got := cause(err); got != "no resolver is configured" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestSystemResolverTimeoutIsAFixedCause(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0") // nobody answers
	if err != nil {
		t.Skip(err)
	}
	defer pc.Close()
	_, port, _ := net.SplitHostPort(pc.LocalAddr().String())
	conf := filepath.Join(t.TempDir(), "resolv.conf")
	os.WriteFile(conf, []byte("nameserver 127.0.0.1\n"), 0o600)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, _, err = SystemResolver{Path: conf, Port: port}.LookupAddrs(ctx, "a.example.com", false)
	if err == nil || cause(err) != "timed out" {
		t.Errorf("%v (%q)", err, cause(err))
	}
	if cause(errors.New("<script>")) != "resolver error" {
		t.Error("a resolver's words are shown")
	}
}

func ptr(s string) *string { return &s }
