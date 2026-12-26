package proxy

import (
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/cfranges"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// Who the visitor is (plan 0041, section D; plan 0040 uses the result). This file is the only
// place that reads a header for it. The app handler calls Visitor once per request and passes
// the result on.

// Via is the way a visitor came in.
type Via uint8

// The ways in. ViaCloudflare and ViaTunnel are claims, not proof: anyone with a Cloudflare
// account can send any address from Cloudflare's network. A claim may be held against a
// visitor, never for them: it never satisfies an address allowlist and never skips a login.
const (
	ViaUnknown    Via = iota // the zero value is the careful one
	ViaDirect                // the peer is the visitor
	ViaCloudflare            // a claim made by Cloudflare's network
	ViaTunnel                // the same claim, through this server's own tunnel
	ViaUndeclared            // the peer is Cloudflare, but the route does not say so
	ViaProxy                 // through another proxy the admin named
)

// ClientEdge is what the route says about the way in. It never comes from the request.
type ClientEdge struct {
	Proxied bool           // the domain is marked proxied
	Tunnel  bool           // set by the handler of the socket server, from its own configuration
	Trusted []netip.Prefix // the admin's own proxy: plan 0040 stores, checks and fills these two,
	Header  string         // and Visitor resolves them. Header is in Go's canonical spelling
}

// EdgeFacts are what Cloudflare says about the visitor: "" unless Via is Cloudflare or Tunnel,
// and "" for a value that does not have its fixed form.
type EdgeFacts struct {
	Country string // CF-IPCountry: two characters, XX (unknown) and T1 (Tor) included
	Ray     string // Cf-Ray: hex, a dash, a place code
}

// Visit is the answer about one request.
type Visit struct {
	Addr  netip.Addr // the visitor; the peer for ViaUndeclared; not valid for ViaUnknown
	Peer  netip.Addr // the connection's address; not valid on the tunnel's socket
	Local bool       // the peer is this machine, or a loopback, private or special address (6to4 and Teredo are not)
	Via   Via
	Facts EdgeFacts
}

// publicInTunnel reports whether a is a 6to4 or Teredo address. netpolicy refuses to dial them,
// but as a peer they can be anybody on the internet, so they are not Local.
func publicInTunnel(a netip.Addr) bool {
	if !a.Is6() {
		return false
	}
	b := a.As16()
	return b[0] == 0x20 && (b[1] == 0x02 || b[1] == 0x01 && b[2] == 0 && b[3] == 0) // 2002::/16, 2001::/32
}

const (
	// maxProxyEntries bounds the list read from the admin's own proxy.
	maxProxyEntries = 32
	// workerAddr is what Cloudflare sends when a Worker of another zone calls a proxied name:
	// it is no visitor.
	workerAddr = "2a06:98c0:3600::103"
)

// Visitor says who sent r.
func Visitor(r *http.Request, edge ClientEdge) Visit {
	// Our request ID header is never a visitor's to send, with IDs off too (plan 0040).
	delete(r.Header, requestIDHeader)
	var v Visit
	if !edge.Tunnel { // the tunnel's socket has no peer address
		ap, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil {
			return v
		}
		v.Peer = ap.Addr().WithZone("").Unmap()
		v.Local = !netpolicy.Public(v.Peer) && !publicInTunnel(v.Peer) || v.Peer == localAddr(r)
	}
	switch {
	case edge.Tunnel:
		v.Via, v.Addr = ViaTunnel, claimedAddr(r)
	case within(edge.Trusted, v.Peer):
		v.Via, v.Addr = ViaProxy, proxyAddr(r.Header[edge.Header], edge.Trusted)
	case !cfranges.Contains(v.Peer):
		v.Via, v.Addr = ViaDirect, v.Peer
	case edge.Proxied:
		v.Via, v.Addr = ViaCloudflare, claimedAddr(r)
	default:
		v.Via, v.Addr = ViaUndeclared, v.Peer
	}
	switch {
	case !v.Addr.IsValid():
		v.Via = ViaUnknown
	case v.Via == ViaCloudflare || v.Via == ViaTunnel:
		v.Facts = edgeFacts(r.Header)
	}
	return v
}

// StripForged removes Cloudflare's headers where only a forger sends them, and sets the address
// the app is told. It runs right before the app's reverse_proxy, which builds X-Forwarded-For
// from r.RemoteAddr and drops what the visitor sent.
//
// The headers stay for a Local peer (an own cloudflared or proxy beside ServerDock) and for an
// unmarked Cloudflare, so an app that reads them today keeps them. Caddy itself drops every
// header name with "_" or "." before any handler (we never set expected_underscore_headers or
// expected_dot_headers); matching "_" here is a second lock.
func StripForged(r *http.Request, v Visit) {
	switch v.Via {
	case ViaCloudflare, ViaTunnel, ViaProxy:
		if v.Addr.IsValid() {
			r.RemoteAddr = netip.AddrPortFrom(v.Addr, 0).String()
		}
	case ViaDirect, ViaUnknown:
		if v.Local {
			return
		}
		for name := range r.Header {
			if cloudflareHeader(name) {
				delete(r.Header, name)
			}
		}
	}
}

// localAddr is the address the connection arrived on; not valid when it cannot be told.
func localAddr(r *http.Request) netip.Addr {
	if a, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr); ok {
		return a.AddrPort().Addr().WithZone("").Unmap()
	}
	return netip.Addr{}
}

func within(ranges []netip.Prefix, a netip.Addr) bool {
	for _, p := range ranges {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// oneAddr is the address of a header that has exactly one line with one address.
func oneAddr(lines []string) netip.Addr {
	if len(lines) != 1 {
		return netip.Addr{}
	}
	a, err := netip.ParseAddr(lines[0])
	if err != nil || a.Zone() != "" {
		return netip.Addr{}
	}
	return a.Unmap()
}

// claimedAddr is the visitor's address as Cloudflare's network states it; not valid when the
// headers do not give a usable one.
func claimedAddr(r *http.Request) netip.Addr {
	if foreignWorker(r.Header["Cf-Worker"], r.Host) {
		return netip.Addr{}
	}
	a := oneAddr(r.Header["Cf-Connecting-Ip"])
	// Pseudo IPv4 with "Overwrite Headers": an invented address from 240.0.0.0/4 stands here,
	// and the real one in the second header. That header is read only then.
	if a.Is4() && a.As4()[0] >= 240 {
		if a = oneAddr(r.Header["Cf-Connecting-Ipv6"]); !a.Is6() {
			return netip.Addr{}
		}
	}
	// netpolicy.Public is false for no address too.
	if !netpolicy.Public(a) || a == netip.MustParseAddr(workerAddr) {
		return netip.Addr{}
	}
	return a
}

// foreignWorker reports whether CF-Worker names a zone that host is not in, or stands there
// more than once. This sorts out honest Workers; it is no protection.
func foreignWorker(lines []string, host string) bool {
	if len(lines) == 0 {
		return false
	}
	if i := strings.LastIndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	host = strings.TrimSuffix(host, ".")
	zone := lines[0]
	n := len(host) - len(zone)
	if len(lines) > 1 || zone == "" || n < 0 || !strings.EqualFold(host[n:], zone) {
		return true
	}
	return n > 0 && host[n-1] != '.'
}

// proxyAddr reads all lines of the admin's proxy header as one list, from the right: the first
// address outside the trusted ranges is the visitor. What stands left of it, the visitor may
// have written, and it is not looked at.
func proxyAddr(lines []string, trusted []netip.Prefix) netip.Addr {
	entries := 0
	for _, l := range lines {
		entries += strings.Count(l, ",") + 1
	}
	if entries > maxProxyEntries {
		return netip.Addr{}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		for rest, more := lines[i], true; more; {
			j := strings.LastIndexByte(rest, ',')
			a, err := netip.ParseAddr(strings.Trim(rest[j+1:], " \t"))
			if err != nil || a.Zone() != "" {
				return netip.Addr{}
			}
			if a = a.Unmap(); !within(trusted, a) {
				if a.IsUnspecified() {
					return netip.Addr{}
				}
				return a
			}
			if more = j >= 0; more {
				rest = rest[:j]
			}
		}
	}
	return netip.Addr{}
}

func edgeFacts(h http.Header) EdgeFacts {
	var f EdgeFacts
	if l := h["Cf-Ipcountry"]; len(l) == 1 && len(l[0]) == 2 && upper(l[0][0]) && (upper(l[0][1]) || digit(l[0][1])) {
		f.Country = l[0]
	}
	if l := h["Cf-Ray"]; len(l) == 1 && isRay(l[0]) {
		f.Ray = l[0]
	}
	return f
}

// isRay is 1 to 32 hex digits, a dash and a place code of three letters.
func isRay(s string) bool {
	n := len(s) - 4
	if n < 1 || n > 32 || s[n] != '-' || !upper(s[n+1]) || !upper(s[n+2]) || !upper(s[n+3]) {
		return false
	}
	for i := range n {
		if c := s[i]; !digit(c) && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func upper(c byte) bool { return c >= 'A' && c <= 'Z' }

func digit(c byte) bool { return c >= '0' && c <= '9' }

// cloudflareHeader reports whether an app may read name as one of Cloudflare's address or
// location headers: some app servers read "_" and "-" as the same.
func cloudflareHeader(name string) bool {
	switch len(name) {
	case len("cf-ray"):
		return sameHeader(name, "cf-ray")
	case len("cf-ipcountry"):
		return sameHeader(name, "cf-ipcountry")
	case len("true-client-ip"):
		return sameHeader(name, "true-client-ip")
	case len("cf-connecting-ip"):
		return sameHeader(name, "cf-connecting-ip")
	case len("cf-connecting-ipv6"):
		return sameHeader(name, "cf-connecting-ipv6")
	}
	return false
}

// sameHeader compares name with a lower-case, dashed name of the same length.
func sameHeader(name, want string) bool {
	for i := range len(want) {
		c := name[i]
		switch {
		case upper(c):
			c += 'a' - 'A'
		case c == '_':
			c = '-'
		}
		if c != want[i] {
			return false
		}
	}
	return true
}
