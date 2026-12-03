package policy

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
)

// RegistryAddrOptions are the switches CheckRegistryAddrs needs.
type RegistryAddrOptions struct {
	// AllowPrivate is the registry host's own allow_private setting. It covers
	// private ranges and this host's interface addresses, never loopback.
	AllowPrivate bool
	// AllowLoopback is --allow-loopback-registry. It is the only thing that
	// permits a loopback address.
	AllowLoopback bool
	// HostAddrs are the addresses on this host's own interfaces (docker0,
	// br-*, ServerDock's gateways included); see HostInterfaceAddrs.
	HostAddrs []netip.Addr
}

var (
	zeroNet    = sync.OnceValue(func() netip.Prefix { return netip.MustParsePrefix("0.0.0.0/8") })
	reservedV4 = sync.OnceValue(func() netip.Prefix { return netip.MustParsePrefix("240.0.0.0/4") })
	cgnat      = sync.OnceValue(func() netip.Prefix { return netip.MustParsePrefix("100.64.0.0/10") })
	benchNet   = sync.OnceValue(func() netip.Prefix { return netip.MustParsePrefix("198.18.0.0/15") })
	siteLocal  = sync.OnceValue(func() netip.Prefix { return netip.MustParsePrefix("fec0::/10") })
	sixToFour  = sync.OnceValue(func() netip.Prefix { return netip.MustParsePrefix("2002::/16") })
	teredo     = sync.OnceValue(func() netip.Prefix { return netip.MustParsePrefix("2001::/32") })
)

// tunnelV4 returns the IPv4 addresses a 6to4 (2002::/16, RFC 3056) or Teredo
// (2001::/32, RFC 4380) address carries: 6to4 the gateway's, Teredo the server's
// and the client's (stored with every bit flipped). Each is judged as an address of
// its own, so a tunnel form of a loopback, private or metadata IPv4 address is not
// a way around the checks.
func tunnelV4(a netip.Addr) []netip.Addr {
	if !a.Is6() {
		return nil
	}
	b := a.As16()
	switch {
	case sixToFour().Contains(a):
		return []netip.Addr{netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})}
	case teredo().Contains(a):
		return []netip.Addr{
			netip.AddrFrom4([4]byte{b[4], b[5], b[6], b[7]}),
			netip.AddrFrom4([4]byte{^b[12], ^b[13], ^b[14], ^b[15]}),
		}
	}
	return nil
}

// CheckRegistryAddrs judges the addresses a registry host resolved to. It
// refuses if ANY of them is blocked, so a host with one public and one blocked
// record is refused.
//
// Always refused: link-local and cloud-metadata addresses, 0.0.0.0/8,
// 240.0.0.0/4 (which holds 255.255.255.255), multicast, the unspecified address.
// IPv4-mapped, IPv4-compatible and NAT64 forms are judged as the IPv4 address
// they carry; 6to4 and Teredo addresses are judged as the IPv4 addresses they
// carry as well (every one of them must pass).
//
// Loopback needs AllowLoopback and nothing else. These need AllowPrivate: RFC
// 1918, CGNAT (100.64.0.0/10), ULA (fc00::/7), the deprecated site-local
// fec0::/10, 198.18.0.0/15 and every address on
// the host's own interfaces.
//
// host is for messages only. Errors never echo more than an address.
func CheckRegistryAddrs(host string, addrs []netip.Addr, o RegistryAddrOptions) error {
	if len(addrs) == 0 {
		return fmt.Errorf("registry %s has no address", shown(host))
	}
	for _, raw := range addrs {
		if err := checkRegistryAddr(raw, o); err != nil {
			return fmt.Errorf("registry %s: %w", shown(host), err)
		}
	}
	return nil
}

func checkRegistryAddr(raw netip.Addr, o RegistryAddrOptions) error {
	if !raw.IsValid() {
		return errors.New("an address is not valid")
	}
	a := raw.WithZone("").Unmap()
	if v4, ok := embeddedV4(a); ok {
		a = v4
	}
	s := shown(a.String())
	for _, e := range tunnelV4(a) {
		if err := checkRegistryAddr(e, o); err != nil {
			return fmt.Errorf("address %s carries an IPv4 address that is refused: %w", s, err)
		}
	}
	switch {
	case a.IsUnspecified():
		return fmt.Errorf("address %s is the unspecified address", s)
	case a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsInterfaceLocalMulticast():
		return fmt.Errorf("address %s is link-local, which is refused", s)
	case a.IsMulticast():
		return fmt.Errorf("address %s is a multicast address", s)
	case a.Is4() && (zeroNet().Contains(a) || reservedV4().Contains(a)):
		return fmt.Errorf("address %s is in a reserved range", s)
	}
	for _, m := range metadataAddrs() {
		if a == m {
			return fmt.Errorf("address %s is a cloud metadata address, which is refused", s)
		}
	}
	if a.IsLoopback() {
		if !o.AllowLoopback {
			return fmt.Errorf("address %s is on loopback; that needs --allow-loopback-registry (allow_private does not cover it)", s)
		}
		return nil
	}
	if o.AllowPrivate {
		return nil
	}
	switch {
	case a.IsPrivate() || siteLocal().Contains(a):
		return fmt.Errorf("address %s is private; the registry needs allow_private", s)
	case a.Is4() && (cgnat().Contains(a) || benchNet().Contains(a)):
		return fmt.Errorf("address %s is in a shared or benchmarking range; the registry needs allow_private", s)
	}
	for _, h := range o.HostAddrs {
		if h.WithZone("").Unmap() == a {
			return fmt.Errorf("address %s is one of this host's own; the registry needs allow_private", s)
		}
	}
	return nil
}

// HostInterfaceAddrs returns the addresses on this host's interfaces. The
// caller reads it for each pull (no cache).
func HostInterfaceAddrs() ([]netip.Addr, error) {
	as, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	out := make([]netip.Addr, 0, len(as))
	for _, a := range as {
		if p, err := netip.ParsePrefix(a.String()); err == nil {
			out = append(out, p.Addr())
		}
	}
	return out, nil
}

// HostInterfacePrefixes returns the on-link network of every address on this host's
// interfaces, masked (203.0.113.5/24 gives 203.0.113.0/24), public ones included: an
// address that is on a network this host is directly connected to is not one to send a
// request to on a caller's behalf. A /0 is skipped. Routes (static routes, WireGuard
// AllowedIPs) are not read.
func HostInterfacePrefixes() ([]netip.Prefix, error) {
	as, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	out := make([]netip.Prefix, 0, len(as))
	for _, a := range as {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Bits() > 0 {
			out = append(out, p.Masked())
		}
	}
	return out, nil
}
