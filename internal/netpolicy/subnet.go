package netpolicy

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// Subnet choice (plan 0031 D3). The code that picks a free /24 for the app network and a
// free /25 for a project network moved here from internal/deploy so that the remote agent,
// which has no control plane, picks its own subnets with the same code the local path uses.

// DefaultPool is where the first-start choice looks for a free /24.
const DefaultPool = "10.250.0.0/16"

// ProjectBits is the size of a project's network (a /25: 125 addresses).
const ProjectBits = 25

// Used is a range that is already taken, and by what.
type Used struct {
	What   string
	Prefix netip.Prefix
}

// ChooseSubnet returns the first /24 of DefaultPool that overlaps none of avoid.
func ChooseSubnet(avoid []Used) (netip.Prefix, error) {
	pool := netip.MustParsePrefix(DefaultPool)
	base := pool.Addr().As4()
	for third := 0; third < 256; third++ {
		cand := netip.PrefixFrom(netip.AddrFrom4([4]byte{base[0], base[1], byte(third), 0}), 24)
		taken := false
		for _, u := range avoid {
			if u.Prefix.Overlaps(cand) {
				taken = true
				break
			}
		}
		if !taken {
			return cand, nil
		}
	}
	return netip.Prefix{}, fmt.Errorf("no free /24 in %s: set --app-subnet", DefaultPool)
}

// routeFile is the Linux routing table.
const routeFile = "/proc/net/route"

// HostNetworks lists the IPv4 ranges the host already uses: every interface
// address and, on Linux, every non-default route. Interfaces and routes named
// excludeIface (our own app network's bridge) are skipped, so the app network
// does not count as overlapping itself.
func HostNetworks(excludeIface string) ([]Used, error) {
	return HostNetworksFrom(routeFile, excludeIface)
}

func HostNetworksFrom(routes, excludeIface string) ([]Used, error) {
	var out []Used
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("list interfaces: %w", err)
	}
	for _, ifc := range ifaces {
		if excludeIface != "" && ifc.Name == excludeIface {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			return nil, fmt.Errorf("list addresses of %s: %w", ifc.Name, err)
		}
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok {
				if p, ok := netip.AddrFromSlice(ipn.IP); ok && p.Unmap().Is4() {
					ones, _ := ipn.Mask.Size()
					out = append(out, Used{What: "the address of host interface " + ifc.Name, Prefix: netip.PrefixFrom(p.Unmap(), ones).Masked()})
				}
			}
		}
	}
	f, err := os.Open(routes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out, nil // not Linux: interface addresses are all there is
		}
		return nil, err
	}
	defer f.Close()
	r, err := ParseRoutes(f, excludeIface)
	return append(out, r...), err
}

// ParseRoutes reads /proc/net/route. Destination and Mask are little-endian hex.
// The default route (mask 0) is not an overlap with anything in particular.
func ParseRoutes(r io.Reader, excludeIface string) ([]Used, error) {
	var out []Used
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), 64<<10)
	first := true
	for sc.Scan() {
		if first {
			first = false // header
			continue
		}
		f := strings.Fields(sc.Text())
		if len(f) < 8 {
			continue
		}
		iface := f[0]
		if excludeIface != "" && iface == excludeIface {
			continue
		}
		dest, err1 := strconv.ParseUint(f[1], 16, 32)
		mask, err2 := strconv.ParseUint(f[7], 16, 32)
		if err1 != nil || err2 != nil || mask == 0 {
			continue
		}
		m := bits.ReverseBytes32(uint32(mask)) // host order
		ones := bits.OnesCount32(m)
		if m != ^uint32(0)<<(32-ones) {
			continue // not a contiguous mask
		}
		d := bits.ReverseBytes32(uint32(dest))
		p := netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(d >> 24), byte(d >> 16), byte(d >> 8), byte(d)}), ones).Masked()
		out = append(out, Used{What: "the host route via " + iface, Prefix: p})
	}
	return out, sc.Err()
}

// FirstFree25 is the first /25 of pool that overlaps none of avoid.
func FirstFree25(pool netip.Prefix, avoid []netip.Prefix) (netip.Prefix, bool) {
	if pool.Bits() > ProjectBits || !pool.Addr().Is4() {
		return netip.Prefix{}, false
	}
	n := 1 << (ProjectBits - pool.Bits())
	base := pool.Masked().Addr().As4()
	start := uint32(base[0])<<24 | uint32(base[1])<<16 | uint32(base[2])<<8 | uint32(base[3])
	for i := 0; i < n; i++ {
		a := start + uint32(i)<<(32-ProjectBits)
		cand := netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(a >> 24), byte(a >> 16), byte(a >> 8), byte(a)}), ProjectBits)
		free := true
		for _, u := range avoid {
			if u.Overlaps(cand) {
				free = false
				break
			}
		}
		if free {
			return cand, true
		}
	}
	return netip.Prefix{}, false
}
