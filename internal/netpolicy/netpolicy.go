// Package netpolicy decides which IP addresses ServerDock may open a connection to on
// behalf of a caller (plan 0006, D8). It is minimal on purpose: milestone M5 extends it
// (https-only, redirects, per-target allow lists, the BuildKit pre-check); the first user
// is the domain probe of domains.check.
//
// An address is judged in this order:
//
//  1. its zone is dropped and an IPv4-mapped IPv6 address (::ffff:a.b.c.d) is unmapped, so
//     the IPv4 rules apply to it;
//  2. it must be in the public IPv4 space or in the IPv6 global unicast block 2000::/3;
//  3. it must be in no entry of the IANA IPv4 and IPv6 Special-Purpose Address Registries
//     that is not globally reachable (loopback, link-local, RFC 1918, shared address
//     space, documentation, benchmarking, unspecified, multicast and the rest), nor in
//     a cloud metadata address, nor NAT64 (64:ff9b::/96 and 64:ff9b:1::/48), 6to4
//     (2002::/16) or Teredo (2001::/32), which can all carry an IPv4 address that would
//     otherwise be refused;
//  4. it must not be one of this host's own addresses or inside a network this host
//     reaches directly (Docker networks, the app network, project networks), which the
//     caller reads just before and passes in a Policy.
//
// Public is the single yes. Everything else is no, including anything unparsable.
// A dial goes through Policy.Control, which judges the address the kernel is about to
// connect to, after unmapping, so a name that resolved to something else between the
// check and the dial still fails.
//
// Nothing here runs at package load: the range tables are built on first use.
package netpolicy

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"syscall"
	"time"
)

// ErrNotPublic is the refusal. Its text never names the address or the table entry: a
// caller that shows it to a user must not turn the policy into an oracle for what lives
// on the local network.
var ErrNotPublic = errors.New("netpolicy: not a public address")

type entry struct {
	name   string
	prefix netip.Prefix
}

func mk(name, p string) entry { return entry{name: name, prefix: netip.MustParsePrefix(p)} }

// v4Special is the IANA IPv4 Special-Purpose Address Registry, every entry that is not
// marked globally reachable, plus multicast, plus entries refused wholesale where only
// a few addresses are reachable (192.0.0.0/24 holds the PCP and TURN anycast addresses
// 192.0.0.9 and 192.0.0.10, which are refused too), plus cloud metadata addresses that
// the ranges above do not already hold.
var v4Special = sync.OnceValue(func() []entry {
	return []entry{
		mk("this network", "0.0.0.0/8"),
		mk("private use (RFC 1918)", "10.0.0.0/8"),
		mk("shared address space (CGNAT)", "100.64.0.0/10"),
		mk("loopback", "127.0.0.0/8"),
		mk("link local (includes the cloud metadata address 169.254.169.254)", "169.254.0.0/16"),
		mk("private use (RFC 1918)", "172.16.0.0/12"),
		mk("IETF protocol assignments (includes the Oracle metadata address 192.0.0.192)", "192.0.0.0/24"),
		mk("documentation (TEST-NET-1)", "192.0.2.0/24"),
		mk("deprecated 6to4 relay anycast", "192.88.99.0/24"),
		mk("private use (RFC 1918)", "192.168.0.0/16"),
		mk("benchmarking", "198.18.0.0/15"),
		mk("documentation (TEST-NET-2)", "198.51.100.0/24"),
		mk("documentation (TEST-NET-3)", "203.0.113.0/24"),
		mk("multicast", "224.0.0.0/4"),
		mk("reserved (includes the limited broadcast address)", "240.0.0.0/4"),
		mk("cloud metadata (Azure wire server)", "168.63.129.16/32"),
		mk("cloud metadata (Alibaba)", "100.100.100.200/32"),
	}
})

// v6Special is the IANA IPv6 Special-Purpose Address Registry, every entry that is not
// marked globally reachable or that carries an IPv4 address, plus multicast and the
// deprecated site-local block. 2001::/23 is refused wholesale (it holds Teredo, the
// IETF protocol assignments, ORCHID, benchmarking and a few reachable anycast blocks).
var v6Special = sync.OnceValue(func() []entry {
	return []entry{
		mk("unspecified", "::/128"),
		mk("loopback", "::1/128"),
		mk("IPv4-mapped (an address that stayed mapped is refused)", "::ffff:0:0/96"),
		mk("NAT64", "64:ff9b::/96"),
		mk("NAT64, local use", "64:ff9b:1::/48"),
		mk("discard only", "100::/64"),
		mk("Teredo", "2001::/32"),
		mk("IETF protocol assignments", "2001::/23"),
		mk("documentation", "2001:db8::/32"),
		mk("6to4", "2002::/16"),
		mk("documentation", "3fff::/20"),
		mk("SRv6 segment identifiers", "5f00::/16"),
		mk("unique local (ULA, includes the AWS metadata address fd00:ec2::254)", "fc00::/7"),
		mk("link local", "fe80::/10"),
		mk("site local (deprecated)", "fec0::/10"),
		mk("multicast", "ff00::/8"),
	}
})

// globalUnicast6 is the only IPv6 block the registry allocates from today. An address
// outside it is refused even if no table entry names it: failing closed costs nothing,
// since nothing publicly reachable lives there.
var globalUnicast6 = sync.OnceValue(func() netip.Prefix { return netip.MustParsePrefix("2000::/3") })

// Normalise returns the address in the form it is judged in: no zone and, for an
// IPv4-mapped IPv6 address, the IPv4 address.
func Normalise(a netip.Addr) netip.Addr { return a.WithZone("").Unmap() }

// Classify judges one address against the registries only and says why not. The reason
// is for tests and logs: never show it to a caller.
func Classify(a netip.Addr) (public bool, reason string) {
	if !a.IsValid() {
		return false, "not an address"
	}
	a = Normalise(a)
	if a.Is4() {
		for _, e := range v4Special() {
			if e.prefix.Contains(a) {
				return false, e.name
			}
		}
		return true, ""
	}
	for _, e := range v6Special() {
		if e.prefix.Contains(a) {
			return false, e.name
		}
	}
	if !globalUnicast6().Contains(a) {
		return false, "not global unicast"
	}
	return true, ""
}

// Public reports whether a is in the public address space, by the registries alone.
func Public(a netip.Addr) bool { ok, _ := Classify(a); return ok }

// Policy adds what the registries cannot know: this host's own addresses and the
// networks it reaches directly. The caller reads them just before the check (a Docker
// network can appear at any time) and builds a new Policy each time; a Policy is not
// changed after it is built, so it is safe to share.
type Policy struct {
	// Own are the addresses of this host's interfaces.
	Own []netip.Addr
	// Nets are ranges of networks this host is on or routes to directly: Docker
	// networks, the app network, project networks.
	Nets []netip.Prefix
}

// Public reports whether a may be dialed.
func (p Policy) Public(a netip.Addr) bool { return p.Check(a) == nil }

// Check returns nil for a public address and ErrNotPublic for anything else.
func (p Policy) Check(a netip.Addr) error {
	if !Public(a) {
		return ErrNotPublic
	}
	n := Normalise(a)
	for _, o := range p.Own {
		if Normalise(o) == n {
			return ErrNotPublic
		}
	}
	for _, np := range p.Nets {
		if !np.IsValid() {
			continue
		}
		// A prefix is compared in the same normal form: an IPv4-mapped prefix means the
		// IPv4 range.
		pa := Normalise(np.Addr())
		bits := np.Bits()
		if np.Addr().Is4In6() {
			bits -= 96
		}
		if bits < 0 {
			continue
		}
		if q, err := pa.Prefix(bits); err == nil && q.Contains(n) {
			return ErrNotPublic
		}
	}
	return nil
}

// Control is a net.Dialer.Control function. It judges the IP address the dialer is
// about to connect to, after unmapping, whatever the caller checked before. A network
// other than TCP or UDP, an address that does not parse and any non-public address are
// refused, so a dialer made with it can only ever reach public hosts.
func (p Policy) Control(network, address string, _ syscall.RawConn) error {
	switch network {
	case "tcp", "tcp4", "tcp6", "udp", "udp4", "udp6":
	default:
		return ErrNotPublic
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return ErrNotPublic
	}
	return p.Check(ap.Addr())
}

// Dialer returns a dialer that can only reach public addresses. The timeout bounds the
// connect; the caller's context bounds the rest.
func (p Policy) Dialer(timeout time.Duration) *net.Dialer {
	return &net.Dialer{Timeout: timeout, Control: p.Control}
}

// String describes the sizes of the policy for logs, never its contents.
func (p Policy) String() string {
	return fmt.Sprintf("netpolicy{%d own addresses, %d networks}", len(p.Own), len(p.Nets))
}
