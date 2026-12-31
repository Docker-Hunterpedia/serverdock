package hostpanel

import (
	"net"
	"net/netip"
	"os"
	"strings"
)

// A sign-in from this server, or from a container on it, is no proof that the person can
// still get in from outside (plan 0060 D4): panels that run beside ServerDock sign in to
// their own host as root with a key, again and again.

// addressAmong says address is loopback or in one of the networks. What is not an address
// counts as among them: it proves nothing.
func addressAmong(address string, nets []netip.Prefix) bool {
	a, err := netip.ParseAddr(address)
	if err != nil {
		return true
	}
	a = a.Unmap().WithZone("")
	if a.IsLoopback() {
		return true
	}
	for _, n := range nets {
		if n.Contains(a) {
			return true
		}
	}
	return false
}

// containerBridge says an interface is a bridge that only containers hang on: one with a
// network card among its ports is a network of its own, and its machines are not this server.
func containerBridge(sys, name string) bool {
	dir := sys + "/" + name
	if _, err := os.Stat(dir + "/bridge"); err != nil {
		return false
	}
	ports, err := os.ReadDir(dir + "/brif")
	if err != nil {
		return false
	}
	for _, p := range ports {
		if !strings.HasPrefix(p.Name(), "veth") {
			return false
		}
	}
	return true
}

// ownNetworks are this server's own addresses and the networks of its containers.
func ownNetworks() ([]netip.Prefix, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []netip.Prefix
	for _, i := range ifaces {
		addrs, err := i.Addrs()
		if err != nil {
			return nil, err
		}
		whole := containerBridge("/sys/class/net", i.Name)
		for _, a := range addrs {
			p, err := netip.ParsePrefix(a.String())
			if err != nil {
				continue
			}
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits())
			if !whole || p.Addr().IsLinkLocalUnicast() {
				p = netip.PrefixFrom(p.Addr(), p.Addr().BitLen())
			}
			out = append(out, p.Masked())
		}
	}
	return out, nil
}

// fromThisServer says a sign-in came from here. When the addresses cannot be read, every one
// does: the tick stays.
func (d *Deps) fromThisServer() func(string) bool {
	read := d.OwnNetworks
	if read == nil {
		read = ownNetworks
	}
	nets, err := read()
	if err != nil {
		return func(string) bool { return true }
	}
	return func(a string) bool { return addressAmong(a, nets) }
}
