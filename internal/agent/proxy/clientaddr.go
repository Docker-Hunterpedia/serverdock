package proxy

import (
	"net/http"
	"net/netip"
)

// Who the visitor is (plan 0041, section D; plan 0040 uses the result). This file is the only
// place that reads a header for it. The app handler calls Visitor once per request and passes
// the result on. Until step 41-D1 the answer is the connection's own address, as before.

// Via is the way a visitor came in.
type Via uint8

// The ways in. ViaCloudflare and ViaTunnel are claims, not proof: they may be held against a
// visitor, never for them.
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
	Local bool       // the peer is this machine, or a loopback, private or special address
	Via   Via
	Facts EdgeFacts
}

// Visitor says who sent r. For now: the peer, directly (Local is not judged yet).
func Visitor(r *http.Request, _ ClientEdge) Visit {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return Visit{}
	}
	a := ap.Addr().Unmap()
	return Visit{Addr: a, Peer: a, Via: ViaDirect}
}

// StripForged removes the headers a visitor could have forged and sets the address the app is
// told. It changes nothing yet.
func StripForged(*http.Request, Visit) {}
