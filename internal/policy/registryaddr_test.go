package policy

import (
	"net/netip"
	"strings"
	"testing"
)

func addrs(s ...string) []netip.Addr {
	var out []netip.Addr
	for _, a := range s {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

func TestRegistryAddrRefusedIfAnyAddressIsBlocked(t *testing.T) {
	o := RegistryAddrOptions{HostAddrs: addrs("192.0.2.77", "172.17.0.1", "2001:db8::77")}
	if err := CheckRegistryAddrs("registry.example.com", addrs("93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"), o); err != nil {
		t.Fatalf("public addresses: %v", err)
	}
	blocked := map[string]string{
		"link-local":                  "169.254.10.10",
		"the EC2 metadata address":    "169.254.169.254",
		"link-local IPv6":             "fe80::1",
		"Alibaba metadata":            "100.100.100.200",
		"Oracle metadata":             "192.0.0.192",
		"Azure wire server":           "168.63.129.16",
		"AWS IPv6 metadata":           "fd00:ec2::254",
		"0.0.0.0/8":                   "0.1.2.3",
		"unspecified":                 "0.0.0.0",
		"unspecified IPv6":            "::",
		"240.0.0.0/4":                 "240.0.0.1",
		"broadcast":                   "255.255.255.255",
		"multicast":                   "224.0.0.251",
		"multicast IPv6":              "ff02::fb",
		"RFC 1918 10/8":               "10.1.2.3",
		"RFC 1918 172.16/12":          "172.20.0.5",
		"RFC 1918 192.168/16":         "192.168.1.1",
		"CGNAT":                       "100.64.0.1",
		"CGNAT top":                   "100.127.255.254",
		"ULA":                         "fd12:3456::1",
		"198.18.0.0/15":               "198.19.255.1",
		"the host's own address":      "192.0.2.77",
		"docker0":                     "172.17.0.1",
		"the host's own IPv6":         "2001:db8::77",
		"loopback":                    "127.0.0.1",
		"loopback IPv6":               "::1",
		"IPv4-mapped metadata":        "::ffff:169.254.169.254",
		"IPv4-mapped private":         "::ffff:10.0.0.1",
		"IPv4-compatible private":     "::10.0.0.1",
		"NAT64 link-local":            "64:ff9b::a9fe:a9fe",
		"NAT64 private":               "64:ff9b::a00:1",
		"local-use NAT64 (RFC 8215)":  "64:ff9b:1::a00:1",
		"mapped host address":         "::ffff:192.0.2.77",
		"zone-carrying link-local v6": "fe80::1%eth0",
	}
	for name, a := range blocked {
		addr, err := netip.ParseAddr(a)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := CheckRegistryAddrs("r.example.com", []netip.Addr{addr}, o); err == nil {
			t.Errorf("%s (%s) accepted", name, a)
		}
		// One blocked address among good ones refuses the host, wherever it is.
		good := addrs("93.184.216.34")
		for _, list := range [][]netip.Addr{append(good, addr), append([]netip.Addr{addr}, good...), append(append(good, addr), good...)} {
			if err := CheckRegistryAddrs("r.example.com", list, o); err == nil {
				t.Errorf("%s: a mixed list was accepted", name)
			}
		}
	}
	if CheckRegistryAddrs("r.example.com", nil, o) == nil {
		t.Error("no addresses accepted")
	}
	if CheckRegistryAddrs("r.example.com", []netip.Addr{{}}, o) == nil {
		t.Error("an invalid address accepted")
	}
	// allow_private opens private ranges and the host's own addresses, but never
	// link-local, metadata, reserved, multicast or loopback.
	p := o
	p.AllowPrivate = true
	for _, a := range []string{"10.1.2.3", "172.20.0.5", "192.168.1.1", "100.64.0.1", "fd12:3456::1", "198.19.255.1", "192.0.2.77", "172.17.0.1", "::ffff:10.0.0.1"} {
		if err := CheckRegistryAddrs("r.example.com", addrs(a), p); err != nil {
			t.Errorf("allow_private: %s refused: %v", a, err)
		}
	}
	for _, a := range []string{"169.254.169.254", "fe80::1", "100.100.100.200", "0.1.2.3", "240.0.0.1", "255.255.255.255", "224.0.0.1", "::", "127.0.0.1", "::1", "::ffff:169.254.169.254", "64:ff9b::a9fe:a9fe"} {
		if CheckRegistryAddrs("r.example.com", addrs(a), p) == nil {
			t.Errorf("allow_private: %s accepted", a)
		}
	}
	// Errors name the host (cleaned) and the address, nothing else.
	err := CheckRegistryAddrs("r\x1b[31m.example.com", addrs("10.0.0.1"), o)
	if err == nil || strings.Contains(err.Error(), "\x1b") {
		t.Errorf("error %q", err)
	}
}

func TestLoopbackRegistryNeedsTheFlagNotAllowPrivate(t *testing.T) {
	for _, a := range []string{"127.0.0.1", "127.5.5.5", "::1", "::ffff:127.0.0.1"} {
		for _, priv := range []bool{false, true} {
			if CheckRegistryAddrs("localhost", addrs(a), RegistryAddrOptions{AllowPrivate: priv}) == nil {
				t.Errorf("%s accepted with allow_private=%v and no flag", a, priv)
			}
		}
		if err := CheckRegistryAddrs("localhost", addrs(a), RegistryAddrOptions{AllowLoopback: true}); err != nil {
			t.Errorf("%s refused with the flag: %v", a, err)
		}
		if err := CheckRegistryAddrs("localhost", addrs(a), RegistryAddrOptions{AllowLoopback: true, AllowPrivate: true, HostAddrs: addrs("127.0.0.1", "::1")}); err != nil {
			t.Errorf("%s refused with both: %v", a, err)
		}
	}
	// The flag opens loopback only; it does not open private ranges, the host's
	// addresses or link-local.
	o := RegistryAddrOptions{AllowLoopback: true, HostAddrs: addrs("192.0.2.77")}
	for _, a := range []string{"10.0.0.1", "192.0.2.77", "169.254.169.254", "fd00::1"} {
		if CheckRegistryAddrs("r.example.com", addrs(a), o) == nil {
			t.Errorf("the loopback flag opened %s", a)
		}
	}
	// A loopback address alongside a blocked one is still refused.
	if CheckRegistryAddrs("r.example.com", addrs("127.0.0.1", "169.254.169.254"), o) == nil {
		t.Error("a mixed loopback and metadata list accepted")
	}
	if _, err := HostInterfaceAddrs(); err != nil {
		t.Errorf("HostInterfaceAddrs: %v", err)
	}
}

// teredoAddr builds 2001:0:<server>:<flags>:<port>:<client, every bit flipped>.
func teredoAddr(server, client [4]byte) netip.Addr {
	var b [16]byte
	b[0], b[1] = 0x20, 0x01
	copy(b[4:8], server[:])
	b[8], b[9] = 0x80, 0x00 // flags
	b[10], b[11] = ^byte(0x12), ^byte(0x34)
	for i, c := range client {
		b[12+i] = ^c
	}
	return netip.AddrFrom16(b)
}

// sixToFourAddr builds 2002:<v4>::1.
func sixToFourAddr(v4 [4]byte) netip.Addr {
	var b [16]byte
	b[0], b[1] = 0x20, 0x02
	copy(b[2:6], v4[:])
	b[15] = 1
	return netip.AddrFrom16(b)
}

// 6to4 and Teredo addresses carry an IPv4 address; one that is loopback, private or
// metadata is judged as such, and so is the deprecated site-local range.
func TestRegistryAddrJudgesTunnelAndSiteLocalForms(t *testing.T) {
	pub := [4]byte{93, 184, 216, 34}
	o := RegistryAddrOptions{}
	// A tunnel form of a public address is public: it passes.
	for name, a := range map[string]netip.Addr{"6to4 public": sixToFourAddr(pub), "teredo public": teredoAddr(pub, pub)} {
		if err := CheckRegistryAddrs("r.example.com", []netip.Addr{a}, o); err != nil {
			t.Errorf("%s (%s) refused: %v", name, a, err)
		}
	}
	type form struct {
		name string
		addr netip.Addr
	}
	var blocked []form
	for _, v4 := range []struct {
		name string
		ip   [4]byte
	}{{"loopback", [4]byte{127, 0, 0, 1}}, {"private 10/8", [4]byte{10, 0, 0, 5}}, {"private 192.168", [4]byte{192, 168, 1, 1}},
		{"metadata", [4]byte{169, 254, 169, 254}}, {"unspecified", [4]byte{0, 0, 0, 0}}, {"CGNAT", [4]byte{100, 64, 0, 1}}} {
		blocked = append(blocked,
			form{"6to4 " + v4.name, sixToFourAddr(v4.ip)},
			form{"teredo server " + v4.name, teredoAddr(v4.ip, pub)},
			form{"teredo client " + v4.name, teredoAddr(pub, v4.ip)})
	}
	blocked = append(blocked,
		form{"site-local", netip.MustParseAddr("fec0::1")},
		form{"site-local top of range", netip.MustParseAddr("feff:ffff::1")})
	for _, f := range blocked {
		if err := CheckRegistryAddrs("r.example.com", []netip.Addr{f.addr}, o); err == nil {
			t.Errorf("%s (%s) accepted", f.name, f.addr)
		}
		good := []netip.Addr{netip.MustParseAddr("93.184.216.34"), f.addr}
		if CheckRegistryAddrs("r.example.com", good, o) == nil {
			t.Errorf("%s: a mixed list was accepted", f.name)
		}
	}
	// allow_private opens the private and site-local forms; loopback and metadata stay
	// closed, and loopback opens only with its own flag.
	p := RegistryAddrOptions{AllowPrivate: true}
	for _, a := range []netip.Addr{sixToFourAddr([4]byte{10, 0, 0, 5}), teredoAddr(pub, [4]byte{192, 168, 1, 1}), netip.MustParseAddr("fec0::1"), sixToFourAddr([4]byte{100, 64, 0, 1})} {
		if err := CheckRegistryAddrs("r.example.com", []netip.Addr{a}, p); err != nil {
			t.Errorf("allow_private: %s refused: %v", a, err)
		}
	}
	for _, a := range []netip.Addr{sixToFourAddr([4]byte{127, 0, 0, 1}), teredoAddr(pub, [4]byte{127, 0, 0, 1}), sixToFourAddr([4]byte{169, 254, 169, 254}), teredoAddr([4]byte{169, 254, 169, 254}, pub)} {
		if CheckRegistryAddrs("r.example.com", []netip.Addr{a}, p) == nil {
			t.Errorf("allow_private: %s accepted", a)
		}
	}
	l := RegistryAddrOptions{AllowLoopback: true}
	if err := CheckRegistryAddrs("localhost", []netip.Addr{sixToFourAddr([4]byte{127, 0, 0, 1})}, l); err != nil {
		t.Errorf("the loopback flag refused a 6to4 loopback: %v", err)
	}
	if CheckRegistryAddrs("localhost", []netip.Addr{sixToFourAddr([4]byte{169, 254, 169, 254})}, l) == nil {
		t.Error("the loopback flag opened a 6to4 metadata address")
	}
	// The host's own addresses are matched through the tunnel form too.
	h := RegistryAddrOptions{HostAddrs: addrs("192.0.2.77")}
	if CheckRegistryAddrs("r.example.com", []netip.Addr{sixToFourAddr([4]byte{192, 0, 2, 77})}, h) == nil {
		t.Error("a 6to4 form of the host's own address was accepted")
	}
}

// Whatever the address, with no option a registry address that passes is a public one:
// not loopback, private, link-local, multicast, unspecified, reserved, a tunnel form of
// any of them, or an address of this host; and the options only ever open, never close.
func FuzzCheckRegistryAddrs(f *testing.F) {
	f.Add([]byte{93, 184, 216, 34}, uint8(0))
	f.Add([]byte{127, 0, 0, 1}, uint8(1))
	f.Add([]byte{0x20, 0x02, 10, 0, 0, 5, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}, uint8(0))
	f.Add([]byte{0x20, 0x01, 0, 0, 169, 254, 169, 254, 0x80, 0, 0, 0, 0xf5, 0xff, 0xff, 0xff}, uint8(2))
	f.Add([]byte{0xfe, 0xc0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}, uint8(2))
	f.Fuzz(func(t *testing.T, raw []byte, opts uint8) {
		var a netip.Addr
		switch {
		case len(raw) >= 16:
			a = netip.AddrFrom16([16]byte(raw[:16]))
		case len(raw) >= 4:
			a = netip.AddrFrom4([4]byte(raw[:4]))
		default:
			return
		}
		base := RegistryAddrOptions{HostAddrs: addrs("192.0.2.77")}
		strict := CheckRegistryAddrs("r.example", []netip.Addr{a}, base)
		open := base
		open.AllowPrivate, open.AllowLoopback = opts&1 != 0, opts&2 != 0
		loose := CheckRegistryAddrs("r.example", []netip.Addr{a}, open)
		if strict == nil && loose != nil {
			t.Fatalf("%s: refused with options (%v) that it passes without", a, loose)
		}
		if strict != nil {
			return
		}
		u := a.Unmap()
		if u.IsLoopback() || u.IsPrivate() || u.IsLinkLocalUnicast() || u.IsMulticast() || u.IsUnspecified() {
			t.Fatalf("%s passed with no option", a)
		}
		for _, e := range tunnelV4(u) {
			if e.IsLoopback() || e.IsPrivate() || e.IsLinkLocalUnicast() || e.IsUnspecified() {
				t.Fatalf("%s passed with no option, carrying %s", a, e)
			}
		}
	})
}
