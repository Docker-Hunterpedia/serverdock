package netpolicy

import (
	"errors"
	"net/netip"
	"sync"
)

// The rule of an uptime check (plan 0063 D3). It is not Policy: a check may reach the
// server's own web ports, and private networks when an administrator said so.

// The refusals of ProbeRule.Check.
var (
	ErrProbeRefused = errors.New("netpolicy: this address is never checked, or needs the tick for private networks")
	ErrProbeOwnPort = errors.New("netpolicy: on the server's own address only port 80 and 443 are checked")
)

// ProbeRule holds what the asking server knows about itself. It is built from fresh data for
// every call and not changed afterwards.
type ProbeRule struct {
	// Own are the addresses of this server's interfaces.
	Own []netip.Addr
	// OnLink are the networks the interfaces are on.
	OnLink []netip.Prefix
	// Containers are every Docker, app and project network.
	Containers []netip.Prefix
}

// probeNever are refused with and without the tick: loopback, link-local, unspecified,
// multicast, reserved, the address forms that carry another address, documentation and
// every cloud metadata address, also the ones inside a range the tick opens.
var probeNever = sync.OnceValue(func() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range []string{
		"0.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
		"168.63.129.16/32", "100.100.100.200/32",
		"::/128", "::1/128", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23",
		"2001:db8::/32", "2002::/16", "3fff::/20", "5f00::/16", "fe80::/10", "fec0::/10", "ff00::/8",
		"fd00:ec2::254/128",
	} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
})

// probeTick are the private ranges that only the tick opens.
var probeTick = sync.OnceValue(func() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "fc00::/7"} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
})

func inPrefixes(a netip.Addr, ps []netip.Prefix) bool {
	for _, p := range ps {
		if !p.IsValid() {
			continue
		}
		pa, bits := p.Addr(), p.Bits()
		if pa.Is4In6() {
			pa, bits = pa.Unmap(), bits-96
		}
		if bits < 0 {
			continue
		}
		if q, err := pa.Prefix(bits); err == nil && q.Contains(a) {
			return true
		}
	}
	return false
}

// Check judges the address a check is about to connect to. private is the administrator's
// tick on that check.
func (r ProbeRule) Check(a netip.Addr, port int, private bool) error {
	if !a.IsValid() {
		return ErrProbeRefused
	}
	a = Normalise(a)
	if inPrefixes(a, probeNever()) || inPrefixes(a, r.Containers) {
		return ErrProbeRefused
	}
	for _, o := range r.Own {
		if Normalise(o) == a {
			if port == 80 || port == 443 {
				return nil
			}
			return ErrProbeOwnPort
		}
	}
	if Public(a) && !inPrefixes(a, r.OnLink) {
		return nil
	}
	if private && (inPrefixes(a, probeTick()) || inPrefixes(a, r.OnLink)) {
		return nil
	}
	return ErrProbeRefused
}
