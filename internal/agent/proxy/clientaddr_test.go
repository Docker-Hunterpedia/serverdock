package proxy

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp/reverseproxy"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// Addresses of the tests. 9.9.9.0/24 and 8.8.8.8 stand for anybody on the internet.
const (
	pubPeer = "9.9.9.9:4711"
	cfPeer  = "173.245.48.7:4711"
	cfPeer6 = "[2606:4700::7]:4711"
	ownIP   = "9.9.9.10" // this machine's public address
	visitor = "8.8.8.8"
)

func visitReq(remote string, headers ...string) *http.Request {
	r := httptest.NewRequest("GET", "http://shop.example.com/", nil)
	r.RemoteAddr = remote
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Add(headers[i], headers[i+1])
	}
	return r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey,
		net.Addr(&net.TCPAddr{IP: net.ParseIP(ownIP), Port: 443})))
}

func TestVisitor(t *testing.T) {
	proxied := ClientEdge{Proxied: true}
	tunnel := ClientEdge{Tunnel: true}
	own := ClientEdge{Trusted: []netip.Prefix{netip.MustParsePrefix("9.9.9.0/24"), netip.MustParsePrefix("10.0.0.0/8")}, Header: "X-Forwarded-For"}
	realIP := ClientEdge{Trusted: own.Trusted, Header: "X-Real-Ip"}
	const cip, cip6, worker, xff = "CF-Connecting-IP", "CF-Connecting-IPv6", "CF-Worker", "X-Forwarded-For"
	for _, c := range []struct {
		name    string
		remote  string
		edge    ClientEdge
		headers []string
		via     Via
		addr    string // "" = none
	}{
		{"direct", pubPeer, ClientEdge{}, []string{cip, "1.1.1.1", xff, "1.1.1.1", "X-Real-IP", "1.1.1.1"}, ViaDirect, "9.9.9.9"},
		{"direct on a proxied name went around Cloudflare", pubPeer, proxied, []string{cip, "1.1.1.1"}, ViaDirect, "9.9.9.9"},
		{"direct, IPv4 mapped", "[::ffff:9.9.9.9]:1", proxied, nil, ViaDirect, "9.9.9.9"},
		{"direct, zone", "[fe80::1%eth0]:1", proxied, nil, ViaDirect, "fe80::1"},
		{"no address", "@", proxied, []string{cip, visitor}, ViaUnknown, ""},
		{"no port", "9.9.9.9", proxied, nil, ViaUnknown, ""},

		{"Cloudflare", cfPeer, proxied, []string{cip, visitor}, ViaCloudflare, visitor},
		{"Cloudflare over IPv6", cfPeer6, proxied, []string{cip, "2620:fe::fe"}, ViaCloudflare, "2620:fe::fe"},
		{"not marked", cfPeer, ClientEdge{}, []string{cip, visitor}, ViaUndeclared, "173.245.48.7"},
		{"tunnel", "@", tunnel, []string{cip, visitor}, ViaTunnel, visitor},
		{"tunnel believes no other header", "@", tunnel, []string{xff, visitor}, ViaUnknown, ""},

		{"header removed by the zone", cfPeer, proxied, nil, ViaUnknown, ""},
		{"empty", cfPeer, proxied, []string{cip, ""}, ViaUnknown, ""},
		{"doubled", cfPeer, proxied, []string{cip, visitor, cip, visitor}, ViaUnknown, ""},
		{"a list", cfPeer, proxied, []string{cip, visitor + ", 1.1.1.1"}, ViaUnknown, ""},
		{"with a port", cfPeer, proxied, []string{cip, visitor + ":80"}, ViaUnknown, ""},
		{"with a zone", cfPeer, proxied, []string{cip, "2620:fe::fe%x"}, ViaUnknown, ""},
		{"not an address", cfPeer, proxied, []string{cip, "nobody"}, ViaUnknown, ""},
		{"private", cfPeer, proxied, []string{cip, "10.0.0.1"}, ViaUnknown, ""},
		{"loopback", cfPeer, proxied, []string{cip, "127.0.0.1"}, ViaUnknown, ""},
		{"the Worker's fixed address", cfPeer, proxied, []string{cip, "2a06:98c0:3600::103"}, ViaUnknown, ""},
		{"underscores are not read", cfPeer, proxied, []string{"CF_Connecting_IP", visitor}, ViaUnknown, ""},
		{"tunnel, doubled", "@", tunnel, []string{cip, visitor, cip, "1.1.1.1"}, ViaUnknown, ""},

		{"the second header alone is not read", cfPeer, proxied, []string{cip, visitor, cip6, "2620:fe::fe"}, ViaCloudflare, visitor},
		{"the second header without the first", cfPeer, proxied, []string{cip6, "2620:fe::fe"}, ViaUnknown, ""},
		{"Pseudo IPv4", cfPeer, proxied, []string{cip, "241.1.2.3", cip6, "2620:fe::fe"}, ViaCloudflare, "2620:fe::fe"},
		{"Pseudo IPv4 without the second", cfPeer, proxied, []string{cip, "241.1.2.3"}, ViaUnknown, ""},
		{"Pseudo IPv4, doubled", cfPeer, proxied, []string{cip, "241.1.2.3", cip6, "2620:fe::fe", cip6, "2620:fe::9"}, ViaUnknown, ""},
		{"Pseudo IPv4, an IPv4 second", cfPeer, proxied, []string{cip, "241.1.2.3", cip6, visitor}, ViaUnknown, ""},
		{"Pseudo IPv4, private second", cfPeer, proxied, []string{cip, "241.1.2.3", cip6, "fd00::1"}, ViaUnknown, ""},
		{"Pseudo IPv4, the Worker's address", cfPeer, proxied, []string{cip, "241.1.2.3", cip6, "2a06:98c0:3600::103"}, ViaUnknown, ""},

		{"Worker of the same zone", cfPeer, proxied, []string{cip, visitor, worker, "example.com"}, ViaCloudflare, visitor},
		{"Worker zone equal to the name", cfPeer, proxied, []string{cip, visitor, worker, "SHOP.example.com"}, ViaCloudflare, visitor},
		{"foreign Worker", cfPeer, proxied, []string{cip, visitor, worker, "attacker.example"}, ViaUnknown, ""},
		{"a zone that only ends the same", cfPeer, proxied, []string{cip, visitor, worker, "ple.com"}, ViaUnknown, ""},
		{"a longer zone", cfPeer, proxied, []string{cip, visitor, worker, "a.shop.example.com"}, ViaUnknown, ""},
		{"two Worker lines", cfPeer, proxied, []string{cip, visitor, worker, "example.com", worker, "example.com"}, ViaUnknown, ""},
		{"empty Worker", cfPeer, proxied, []string{cip, visitor, worker, ""}, ViaUnknown, ""},
		{"foreign Worker through the tunnel", "@", tunnel, []string{cip, visitor, worker, "attacker.example"}, ViaUnknown, ""},

		{"own proxy", pubPeer, own, []string{xff, "1.1.1.1, " + visitor}, ViaProxy, visitor},
		{"own proxy, from the right over two lines", pubPeer, own, []string{xff, "junk, 1.1.1.1", xff, visitor + " , 10.0.0.2, 9.9.9.1"}, ViaProxy, visitor},
		{"own proxy, a LAN visitor", pubPeer, own, []string{xff, "192.168.1.5"}, ViaProxy, "192.168.1.5"},
		{"own proxy, one header", pubPeer, realIP, []string{"X-Real-IP", visitor, xff, "1.1.1.1"}, ViaProxy, visitor},
		{"own proxy, no header", pubPeer, own, []string{cip, visitor}, ViaUnknown, ""},
		{"own proxy, no header name", pubPeer, ClientEdge{Trusted: own.Trusted}, []string{xff, visitor}, ViaUnknown, ""},
		{"own proxy, not an address", pubPeer, own, []string{xff, visitor + ", unknown"}, ViaUnknown, ""},
		{"own proxy, trailing comma", pubPeer, own, []string{xff, visitor + ","}, ViaUnknown, ""},
		{"own proxy, only trusted", pubPeer, own, []string{xff, "10.0.0.2, 9.9.9.1"}, ViaUnknown, ""},
		{"own proxy, unspecified", pubPeer, own, []string{xff, "0.0.0.0"}, ViaUnknown, ""},
		{"own proxy, 32 entries", pubPeer, own, []string{xff, strings.Repeat("1.1.1.1,", 31) + visitor}, ViaProxy, visitor},
		{"own proxy, 33 entries", pubPeer, own, []string{xff, strings.Repeat("1.1.1.1,", 32) + visitor}, ViaUnknown, ""},
		{"own proxy before Cloudflare", cfPeer, ClientEdge{Proxied: true, Trusted: []netip.Prefix{netip.MustParsePrefix("173.245.48.0/24")}, Header: "X-Forwarded-For"},
			[]string{xff, visitor, cip, "1.1.1.1"}, ViaProxy, visitor},
		{"a stranger past the own proxy", "8.8.4.4:1", own, []string{xff, visitor}, ViaDirect, "8.8.4.4"},
	} {
		v := Visitor(visitReq(c.remote, c.headers...), c.edge)
		addr := ""
		if v.Addr.IsValid() {
			addr = v.Addr.String()
		}
		if v.Via != c.via || addr != c.addr {
			t.Errorf("%s: via %d, address %q; want %d, %q", c.name, v.Via, addr, c.via, c.addr)
		}
		if c.edge.Tunnel && (v.Peer.IsValid() || v.Local) {
			t.Errorf("%s: a peer on the socket: %+v", c.name, v)
		}
	}
}

func TestVisitorLocal(t *testing.T) {
	for remote, want := range map[string]bool{
		"127.0.0.1:1": true, "[::1]:1": true, "10.1.2.3:1": true, "172.17.0.2:1": true, "192.168.0.9:1": true, "[fd00::1]:1": true,
		ownIP + ":1": true, "[::ffff:" + ownIP + "]:1": true, pubPeer: false, cfPeer: false,
		"[2002:808:808::1]:1": false, "[2001:0:4136:e378::1]:1": false, "[2001:2::1]:1": true,
	} {
		if v := Visitor(visitReq(remote), ClientEdge{}); v.Local != want {
			t.Errorf("%s: local %v", remote, v.Local)
		}
	}
}

func TestEdgeFacts(t *testing.T) {
	for _, c := range []struct {
		headers []string
		want    EdgeFacts
	}{
		{[]string{"CF-IPCountry", "DE", "Cf-Ray", "230b030023ae2822-SJC"}, EdgeFacts{"DE", "230b030023ae2822-SJC"}},
		{[]string{"CF-IPCountry", "XX"}, EdgeFacts{Country: "XX"}},
		{[]string{"CF-IPCountry", "T1"}, EdgeFacts{Country: "T1"}},
		{[]string{"CF-IPCountry", "de", "Cf-Ray", "230B-SJC"}, EdgeFacts{}},
		{[]string{"CF-IPCountry", "DEU", "Cf-Ray", "230b-sjc"}, EdgeFacts{}},
		{[]string{"CF-IPCountry", "1D", "Cf-Ray", "-SJC"}, EdgeFacts{}},
		{[]string{"CF-IPCountry", "DE", "CF-IPCountry", "FR", "Cf-Ray", "ab-SJC", "Cf-Ray", "ab-SJC"}, EdgeFacts{}},
		{[]string{"Cf-Ray", strings.Repeat("a", 33) + "-SJC"}, EdgeFacts{}},
		{[]string{"Cf-Ray", "<script>-SJC"}, EdgeFacts{}},
	} {
		h := append([]string{"CF-Connecting-IP", visitor}, c.headers...)
		if v := Visitor(visitReq(cfPeer, h...), ClientEdge{Proxied: true}); v.Facts != c.want {
			t.Errorf("%q: %+v", c.headers, v.Facts)
		}
		// No facts without a claim: direct, undeclared and unknown.
		for _, v := range []Visit{
			Visitor(visitReq(pubPeer, h...), ClientEdge{Proxied: true}),
			Visitor(visitReq(cfPeer, h...), ClientEdge{}),
			Visitor(visitReq(cfPeer, c.headers...), ClientEdge{Proxied: true}),
		} {
			if v.Facts != (EdgeFacts{}) {
				t.Errorf("%q: facts without a claim: %+v", c.headers, v)
			}
		}
	}
}

var fiveHeaders = []string{"CF-Connecting-IP", "CF-Connecting-IPv6", "True-Client-IP", "CF-IPCountry", "Cf-Ray"}

// allForged is the five headers as Cloudflare spells them, with underscores and mixed.
func allForged(r *http.Request) []string {
	var keys []string
	for _, name := range fiveHeaders {
		under := strings.ReplaceAll(name, "-", "_")
		mixed := strings.Replace(name, "-", "_", 1)
		for _, n := range []string{name, under, strings.ToUpper(under), strings.ToLower(mixed)} {
			r.Header.Set(n, "1.1.1.1")
			keys = append(keys, http.CanonicalHeaderKey(n))
		}
	}
	return keys
}

// The upgrade must not take a header from an app behind its own proxy (plan 0041, D): through
// the real handlers, on a domain and on a public port.
func TestUpgradeKeepsHeaders(t *testing.T) {
	useSites(t, Domain{Host: "shop.example.com", Upstream: "10.0.0.2:80"}, Domain{Host: "px.example.com", Upstream: "10.0.0.2:80", Proxied: true})
	old := table.Load()
	t.Cleanup(func() { table.Store(old) })
	table.Store(newTable([]AppRoute{{Port: 443, Upstream: "10.0.0.2:80"}}))

	for _, c := range []struct {
		name, remote string
		keep         bool
	}{
		{"loopback", "127.0.0.1:1", true},
		{"loopback IPv6", "[::1]:1", true},
		{"a private network", "10.4.0.3:1", true},
		{"a container", "172.18.0.5:1", true},
		{"this machine's public address", ownIP + ":1", true},
		{"an unmarked Cloudflare", cfPeer, true},
		{"anybody else", pubPeer, false},
		{"6to4", "[2002:808:808::1]:1", false},
		{"Teredo", "[2001:0:4136:e378::1]:1", false},
		{"no address", "@", false},
	} {
		for _, way := range []struct {
			name  string
			serve Handler
			host  string
		}{{"domain", Handler{Mode: modeHost}, "shop.example.com"}, {"public port", Handler{}, "shop.example.com:8080"}} {
			r := visitReq(c.remote, "X-Own", "kept")
			r.Host = way.host
			keys := allForged(r)
			r = r.WithContext(context.WithValue(r.Context(), caddyhttp.VarsCtxKey, map[string]any{}))
			var seen *http.Request
			if err := way.serve.ServeHTTP(httptest.NewRecorder(), r, caddyhttp.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) error { seen = r; return nil })); err != nil || seen == nil {
				t.Fatalf("%s %s: %v", c.name, way.name, err)
			}
			for _, k := range keys {
				if got := seen.Header[k] != nil; got != c.keep {
					t.Errorf("%s, %s: %s kept: %v", c.name, way.name, k, got)
				}
			}
			if seen.RemoteAddr != c.remote || seen.Header.Get("X-Own") != "kept" {
				t.Errorf("%s, %s: changed %q %v", c.name, way.name, seen.RemoteAddr, seen.Header)
			}
		}
	}
}

func TestStripForged(t *testing.T) {
	for _, c := range []struct {
		name string
		v    Visit
		keep bool
		addr string // RemoteAddr afterwards
	}{
		{"Cloudflare", Visit{Via: ViaCloudflare, Addr: netip.MustParseAddr(visitor)}, true, visitor + ":0"},
		{"tunnel", Visit{Via: ViaTunnel, Addr: netip.MustParseAddr("2620:fe::fe")}, true, "[2620:fe::fe]:0"},
		{"own proxy", Visit{Via: ViaProxy, Addr: netip.MustParseAddr(visitor)}, true, visitor + ":0"},
		{"undeclared", Visit{Via: ViaUndeclared, Addr: netip.MustParseAddr("173.245.48.7")}, true, pubPeer},
		{"direct", Visit{Via: ViaDirect, Addr: netip.MustParseAddr("9.9.9.9")}, false, pubPeer},
		{"direct local", Visit{Via: ViaDirect, Local: true}, true, pubPeer},
		{"unknown", Visit{}, false, pubPeer},
		{"unknown local", Visit{Local: true}, true, pubPeer},
	} {
		r := visitReq(pubPeer)
		keys := allForged(r)
		StripForged(r, c.v)
		for _, k := range keys {
			if (r.Header[k] != nil) != c.keep {
				t.Errorf("%s: %s", c.name, k)
			}
		}
		if r.RemoteAddr != c.addr {
			t.Errorf("%s: RemoteAddr %q", c.name, r.RemoteAddr)
		}
	}
	for _, name := range []string{"Cf-Rays", "Cf-Connecting-Ip6", "Cf.Ray", "X-Forwarded-For", "Cf-Worker", "A-B-Cd", ""} {
		if cloudflareHeader(name) {
			t.Errorf("%q is not one of the five", name)
		}
	}
}

// What Caddy's reverse_proxy then tells the app: the visitor's address alone for a claim or an
// own proxy, the peer for the rest, nothing forged by the visitor, and on the tunnel's socket
// no address rather than a wrong one.
func TestForwardedForTheApp(t *testing.T) {
	var got http.Header
	up := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header.Clone() }))
	defer up.Close()
	base, err := caddy.ProvisionContext(&caddy.Config{Admin: &caddy.AdminConfig{Disabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := caddy.NewContext(base) // ends the proxy's metrics ticker, which other tests count
	defer cancel()
	rp := &reverseproxy.Handler{Upstreams: reverseproxy.UpstreamPool{{Dial: up.Listener.Addr().String()}}}
	if err := rp.Provision(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rp.Cleanup() }()
	for _, c := range []struct {
		name, remote string
		edge         ClientEdge
		want         string
	}{
		{"direct", pubPeer, ClientEdge{}, "9.9.9.9"},
		{"Cloudflare", cfPeer, ClientEdge{Proxied: true}, visitor},
		{"undeclared", cfPeer, ClientEdge{}, "173.245.48.7"},
		{"own proxy", pubPeer, ClientEdge{Trusted: []netip.Prefix{netip.MustParsePrefix("9.9.9.9/32")}, Header: "X-Real-Ip"}, visitor},
		{"tunnel", "@", ClientEdge{Tunnel: true}, visitor},
		{"unknown on the socket", "@", ClientEdge{Tunnel: true}, ""},
	} {
		r := visitReq(c.remote, "X-Forwarded-For", "6.6.6.6", "X-Forwarded-Host", "forged.example", "CF-Connecting-IP", visitor, "X-Real-IP", visitor)
		if c.name == "unknown on the socket" {
			r.Header.Del("CF-Connecting-IP")
		}
		w := httptest.NewRecorder()
		r = caddyhttp.PrepareRequest(r, caddy.NewReplacer(), w, &caddyhttp.Server{})
		StripForged(r, Visitor(r, c.edge))
		got = nil
		if err := rp.ServeHTTP(w, r, nil); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if x := strings.Join(got.Values("X-Forwarded-For"), "|"); x != c.want {
			t.Errorf("%s: X-Forwarded-For %q, want %q", c.name, x, c.want)
		}
		if h := got.Get("X-Forwarded-Host"); h == "forged.example" {
			t.Errorf("%s: a forged X-Forwarded-Host reached the app", c.name)
		}
	}
}

// An app server reads "_" and "." like "-", so such a name must never reach an app: Caddy drops
// them before our handler, on every way in. This goes through Load, on a domain and a public
// port, from a loopback peer (which keeps the dashed headers). It fails if a server of the
// configuration sets expected_underscore_headers or expected_dot_headers for one of them.
func TestAliasSpellingsNeverReachTheApp(t *testing.T) {
	var got atomic.Pointer[http.Header]
	app := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { h := r.Header.Clone(); got.Store(&h) }))
	defer app.Close()
	s := newSite(t, TLSPart{}, nil)
	port := freePort(t)
	s.apply(t, Desired{
		TLS:    TLSPart{ACME: ACME{Issuer: IssuerInternal}, Domains: []Domain{{Host: "a.example.com", Upstream: hostPort(app)}}},
		Routes: []AppRoute{{Port: port, Upstream: hostPort(app)}},
	})
	aliases := []string{"CF_Connecting_IP", "CF-Connecting_IP", "CF.Connecting.IP", "X_Forwarded_For", "True_Client_IP"}
	check := func(way string) {
		t.Helper()
		h := got.Swap(nil)
		if h == nil {
			t.Fatalf("%s: the app got no request", way)
		}
		if h.Get("X-Own") != "kept" || h.Get("True-Client-IP") != "1.1.1.1" {
			t.Errorf("%s: the ordinary headers are gone: %v", way, *h)
		}
		for _, a := range aliases {
			if v := (*h)[http.CanonicalHeaderKey(a)]; v != nil {
				t.Errorf("%s: %s reached the app: %q", way, a, v)
			}
		}
	}
	send := map[string]string{"X-Own": "kept", "True-Client-IP": "1.1.1.1"}
	raw := "GET / HTTP/1.1\r\nHost: a.example.com\r\nConnection: close\r\nX-Own: kept\r\nTrue-Client-IP: 1.1.1.1\r\n"
	for _, a := range aliases {
		send[a] = "1.1.1.1"
		raw += a + ": 1.1.1.1\r\n"
	}
	if resp, _ := s.tlsDo(t, "a.example.com", "a.example.com", "/", send); resp.StatusCode != 200 {
		t.Fatalf("domain: %d", resp.StatusCode)
	}
	check("domain")
	if status, _ := rawRequest(t, "127.0.0.1:"+strconv.Itoa(port), raw+"\r\n"); status != "200" {
		t.Fatalf("public port: %s", status)
	}
	check("public port")
}

func TestVisitorCost(t *testing.T) {
	for name, c := range visitCases() {
		most := 2.0
		if strings.HasPrefix(name, "direct") {
			most = 0
		}
		r, headers, remote := c.r, c.r.Header.Clone(), c.r.RemoteAddr
		if n := testing.AllocsPerRun(200, func() {
			r.RemoteAddr = remote
			StripForged(r, Visitor(r, c.edge))
		}); n > most {
			t.Errorf("%s: %v allocations a request, at most %v", name, n, most)
		}
		if len(r.Header) != len(headers) {
			t.Errorf("%s: the benchmark request loses headers, so it measures something else", name)
		}
	}
	if s := (Config{}).tunnelServer(nil); s != nil {
		t.Errorf("a tunnel server: %v", s)
	}
}

type visitCase struct {
	r    *http.Request
	edge ClientEdge
}

// visitCases are ordinary requests, with the headers a browser sends.
func visitCases() map[string]visitCase {
	req := func(remote string, headers ...string) *http.Request {
		return visitReq(remote, append([]string{"User-Agent", "Mozilla/5.0", "Accept", "text/html", "Accept-Encoding", "gzip",
			"Accept-Language", "de", "Cookie", "a=b", "Referer", "https://example.com/"}, headers...)...)
	}
	cf := []string{"CF-Connecting-IP", visitor, "CF-IPCountry", "DE", "Cf-Ray", "230b030023ae2822-SJC"}
	return map[string]visitCase{
		"direct IPv4": {req(pubPeer), ClientEdge{}},
		"direct IPv6": {req("[2620:fe::9]:4711"), ClientEdge{Proxied: true}},
		"undeclared":  {req(cfPeer, cf...), ClientEdge{}},
		"Cloudflare":  {req(cfPeer, cf...), ClientEdge{Proxied: true}},
		"tunnel":      {req("@", cf...), ClientEdge{Tunnel: true}},
		"own proxy": {req(pubPeer, "X-Forwarded-For", "1.1.1.1, "+visitor),
			ClientEdge{Trusted: []netip.Prefix{netip.MustParsePrefix("9.9.9.9/32")}, Header: "X-Forwarded-For"}},
	}
}

func BenchmarkVisitor(b *testing.B) {
	cases := visitCases()
	for _, name := range []string{"direct IPv4", "direct IPv6", "undeclared", "Cloudflare", "tunnel", "own proxy"} {
		c := cases[name]
		b.Run(name, func(b *testing.B) {
			remote := c.r.RemoteAddr
			b.ReportAllocs()
			for b.Loop() {
				c.r.RemoteAddr = remote
				StripForged(c.r, Visitor(c.r, c.edge))
			}
		})
	}
}

// FuzzVisitor: whatever stands in the headers, an answer keeps the rules.
func FuzzVisitor(f *testing.F) {
	f.Add(uint8(1), visitor, "", "", "example.com", "DE", "ab-SJC", "shop.example.com")
	f.Add(uint8(2), "241.0.0.1", "2620:fe::fe", "1.1.1.1, 10.0.0.1", "", "T1", "-", "shop.example.com:443")
	f.Add(uint8(3), "2a06:98c0:3600::103", "::ffff:127.0.0.1", ",,,", "com", "", "", "[::1]:80")
	f.Add(uint8(0), "::ffff:8.8.8.8%z", "x", "9.9.9.9", ".example.com", "é", "0-AAA", "")
	f.Fuzz(func(t *testing.T, way uint8, ip, ip6, forwarded, worker, country, ray, host string) {
		peers := []string{pubPeer, cfPeer, "127.0.0.1:1", "@"}
		edges := []ClientEdge{{}, {Proxied: true}, {Tunnel: true}, {Trusted: []netip.Prefix{netip.MustParsePrefix("9.9.9.9/32"), netip.MustParsePrefix("10.0.0.0/8")}, Header: "X-Forwarded-For"}}
		edge := edges[int(way)%len(edges)]
		r := visitReq(peers[int(way/4)%len(peers)], "CF-Connecting-IP", ip, "CF-Connecting-IPv6", ip6, "X-Forwarded-For", forwarded, "CF-IPCountry", country, "Cf-Ray", ray)
		if worker != "" {
			r.Header.Set("CF-Worker", worker)
		}
		r.Host = host
		v := Visitor(r, edge)
		claim := v.Via == ViaCloudflare || v.Via == ViaTunnel
		switch {
		case (v.Via == ViaUnknown) == v.Addr.IsValid():
			t.Fatalf("address and way disagree: %+v", v)
		case v.Via == ViaDirect && v.Addr != v.Peer:
			t.Fatalf("a header moved a direct visitor: %+v", v)
		case claim && (!netpolicy.Public(v.Addr) || v.Addr.Is4In6() || v.Addr.Zone() != "" || v.Addr.String() == workerAddr):
			t.Fatalf("an unusable claim: %+v", v)
		case claim && !edge.Proxied && !edge.Tunnel:
			t.Fatalf("a claim on a route that takes none: %+v", v)
		case !claim && v.Facts != (EdgeFacts{}):
			t.Fatalf("facts without a claim: %+v", v)
		case v.Via == ViaProxy && (edge.Trusted == nil || within(edge.Trusted, v.Addr)):
			t.Fatalf("own proxy: %+v", v)
		}
		StripForged(r, v)
		if (v.Via == ViaDirect || v.Via == ViaUnknown) && !v.Local && (r.Header.Get("CF-Connecting-IP") != "" || r.Header.Get("CF-IPCountry") != "") {
			t.Fatalf("a forged header stays: %+v", v)
		}
	})
}
