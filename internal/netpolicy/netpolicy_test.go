package netpolicy

import (
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func ip(s string) netip.Addr { return netip.MustParseAddr(s) }

// Every entry of the IANA special-purpose registries that is not globally reachable is
// refused at its first, a middle and its last address; the address just outside each
// range is public (the table has no off-by-one at either end).
func TestNetpolicySpecialPurposeTable(t *testing.T) {
	type rng struct{ name, first, mid, last, before, after string }
	for _, r := range []rng{
		{"this network", "0.0.0.0", "0.1.2.3", "0.255.255.255", "", "1.0.0.0"},
		{"private 10/8", "10.0.0.0", "10.20.30.40", "10.255.255.255", "9.255.255.255", "11.0.0.0"},
		{"shared address space", "100.64.0.0", "100.100.100.200", "100.127.255.255", "100.63.255.255", "100.128.0.0"},
		{"loopback", "127.0.0.0", "127.0.0.1", "127.255.255.255", "126.255.255.255", "128.0.0.0"},
		{"link local and metadata", "169.254.0.0", "169.254.169.254", "169.254.255.255", "169.253.255.255", "169.255.0.0"},
		{"private 172.16/12", "172.16.0.0", "172.20.0.1", "172.31.255.255", "172.15.255.255", "172.32.0.0"},
		{"IETF protocol assignments", "192.0.0.0", "192.0.0.192", "192.0.0.255", "191.255.255.255", "192.0.1.0"},
		{"TEST-NET-1", "192.0.2.0", "192.0.2.77", "192.0.2.255", "192.0.1.255", "192.0.3.0"},
		{"6to4 relay anycast", "192.88.99.0", "192.88.99.1", "192.88.99.255", "192.88.98.255", "192.88.100.0"},
		{"private 192.168/16", "192.168.0.0", "192.168.1.1", "192.168.255.255", "192.167.255.255", "192.169.0.0"},
		{"benchmarking", "198.18.0.0", "198.19.0.1", "198.19.255.255", "198.17.255.255", "198.20.0.0"},
		{"TEST-NET-2", "198.51.100.0", "198.51.100.9", "198.51.100.255", "198.51.99.255", "198.51.101.0"},
		{"TEST-NET-3", "203.0.113.0", "203.0.113.9", "203.0.113.255", "203.0.112.255", "203.0.114.0"},
		{"multicast", "224.0.0.0", "232.1.2.3", "239.255.255.255", "223.255.255.255", ""},
		{"reserved and broadcast", "240.0.0.0", "250.1.1.1", "255.255.255.255", "", ""},
		{"unspecified", "::", "::", "::", "", ""},
		{"loopback v6", "::1", "::1", "::1", "", ""},
		{"NAT64", "64:ff9b::", "64:ff9b::808:808", "64:ff9b::ffff:ffff", "", ""},
		{"NAT64 local", "64:ff9b:1::", "64:ff9b:1:1::1", "64:ff9b:1:ffff:ffff:ffff:ffff:ffff", "", ""},
		{"discard only", "100::", "100::1", "100::ffff:ffff:ffff:ffff", "", ""},
		{"Teredo", "2001::", "2001:0:4136:e378:8000:63bf:3fff:fdd2", "2001:0:ffff:ffff:ffff:ffff:ffff:ffff", "", ""},
		{"IETF protocol assignments v6", "2001:1::", "2001:20::1", "2001:1ff:ffff:ffff:ffff:ffff:ffff:ffff", "", "2001:200::"},
		{"documentation v6", "2001:db8::", "2001:db8:1234::1", "2001:db8:ffff:ffff:ffff:ffff:ffff:ffff", "2001:db7:ffff:ffff:ffff:ffff:ffff:ffff", "2001:db9::"},
		{"6to4", "2002::", "2002:808:808::1", "2002:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "2001:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "2003::"},
		{"documentation 3fff", "3fff::", "3fff:abc::1", "3fff:fff:ffff:ffff:ffff:ffff:ffff:ffff", "", "3fff:1000::"},
		{"SRv6", "5f00::", "5f00::1", "5f00:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "", ""},
		{"ULA", "fc00::", "fd00:ec2::254", "fdff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "", ""},
		{"link local v6", "fe80::", "fe80::1", "febf:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "", ""},
		{"site local", "fec0::", "fec0::1", "feff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "", ""},
		{"multicast v6", "ff00::", "ff02::1", "ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "", ""},
		{"not global unicast", "0100::", "1000::1", "1fff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "", "2000::"},
		{"cloud metadata Azure", "168.63.129.16", "168.63.129.16", "168.63.129.16", "168.63.129.15", "168.63.129.17"},
	} {
		for _, a := range []string{r.first, r.mid, r.last} {
			if Public(ip(a)) {
				ok, why := Classify(ip(a))
				t.Errorf("%s: %s is public (%v, %s)", r.name, a, ok, why)
			}
		}
		for _, a := range []string{r.before, r.after} {
			if a != "" && !Public(ip(a)) {
				_, why := Classify(ip(a))
				t.Errorf("%s: the neighbour %s is refused (%s)", r.name, a, why)
			}
		}
	}
	for _, a := range []string{"8.8.8.8", "1.1.1.1", "93.184.216.34", "64.233.160.0", "192.0.1.1", "2606:4700:4700::1111", "2a00:1450:4001::",
		"2620:fe::fe", "2001:4860:4860::8888", "2001:200::1", "2000::1", "2a06:98c0::1", "2c0f:f248::1"} {
		if !Public(ip(a)) {
			_, why := Classify(ip(a))
			t.Errorf("%s is refused (%s)", a, why)
		}
	}
	if Public(netip.Addr{}) {
		t.Error("the zero address is public")
	}
}

// IPv4-mapped IPv6 addresses are judged as the IPv4 address; NAT64, 6to4 and Teredo are
// refused even when they carry a public IPv4 address (they can carry any).
func TestNetpolicyUnmapsAndRefusesNAT64SixToFourTeredo(t *testing.T) {
	for _, a := range []string{"::ffff:10.0.0.1", "::ffff:127.0.0.1", "::ffff:169.254.169.254", "::ffff:192.168.1.1", "::ffff:100.64.0.1", "::ffff:0.0.0.0", "::ffff:255.255.255.255", "::ffff:224.0.0.1"} {
		if Public(ip(a)) {
			t.Errorf("%s is public", a)
		}
	}
	for _, a := range []string{"8.8.8.8", "93.184.216.34", "1.1.1.1"} {
		if m := "::ffff:" + a; Public(ip(m)) != Public(ip(a)) || !Public(ip(m)) {
			t.Errorf("%s and %s are judged differently", m, a)
		}
	}
	for name, a := range map[string]string{
		"NAT64 with a public IPv4":  "64:ff9b::808:808",
		"NAT64 with a private IPv4": "64:ff9b::a00:1",
		"NAT64 metadata":            "64:ff9b::a9fe:a9fe",
		"NAT64 local-use":           "64:ff9b:1::1",
		"6to4 with a public IPv4":   "2002:808:808::1",
		"6to4 with a private IPv4":  "2002:a00:1::1",
		"6to4 loopback":             "2002:7f00:1::",
		"Teredo":                    "2001:0:4136:e378:8000:63bf:3fff:fdd2",
		"Teredo with a private one": "2001:0:a00:1:8000:0:f5ff:fffe",
		"IPv4-compatible":           "::8.8.8.8",
		"IPv4-compatible private":   "::10.0.0.1",
		"link local with a zone":    "fe80::1%eth0",
	} {
		if Public(ip(a)) {
			t.Errorf("%s (%s) is public", name, a)
		}
	}
	if !Public(ip("2001:4860:4860::8888%eth0")) {
		t.Error("a zone changed a public address")
	}
}

func TestPolicyOwnAddressesAndNetworks(t *testing.T) {
	p := Policy{
		Own:  []netip.Addr{ip("93.184.216.34"), ip("2606:4700::7")},
		Nets: []netip.Prefix{netip.MustParsePrefix("8.8.0.0/16"), netip.MustParsePrefix("2a00:1450::/32"), netip.MustParsePrefix("::ffff:1.1.1.0/120"), {}},
	}
	for name, a := range map[string]string{
		"own v4": "93.184.216.34", "own v4 mapped": "::ffff:93.184.216.34", "own v6": "2606:4700::7", "a network address": "8.8.8.8", "a network, mapped": "::ffff:8.8.4.4",
		"a v6 network": "2a00:1450:4001::1", "a mapped prefix": "1.1.1.9",
	} {
		if err := p.Check(ip(a)); !errors.Is(err, ErrNotPublic) {
			t.Errorf("%s (%s): %v", name, a, err)
		}
	}
	for _, a := range []string{"93.184.216.35", "8.9.0.1", "2a01:1450::1", "1.1.2.1", "2606:4700::8"} {
		if err := p.Check(ip(a)); err != nil {
			t.Errorf("%s refused: %v", a, err)
		}
	}
	if p.Public(ip("10.0.0.1")) {
		t.Error("the registries do not apply to a policy")
	}
	if (Policy{}).String() == "" {
		t.Error("no description")
	}
}

// Control judges the IP the dialer is about to connect to, after unmapping, and fails
// closed on anything it does not understand.
func TestDialControlRechecksAfterUnmapping(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan struct{}, 8)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- struct{}{}
			c.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	d := Policy{}.Dialer(2 * time.Second)
	for _, addr := range []string{"127.0.0.1:" + port, "[::ffff:127.0.0.1]:" + port} {
		c, err := d.Dial("tcp", addr)
		if c != nil {
			c.Close()
		}
		if !errors.Is(err, ErrNotPublic) {
			t.Errorf("dial %s: %v", addr, err)
		}
	}
	select {
	case <-accepted:
		t.Error("a dial reached the loopback listener")
	case <-time.After(100 * time.Millisecond):
	}
	// The unmapped form of a public address passes; everything else fails closed.
	p := Policy{}
	for addr, ok := range map[string]bool{
		"93.184.216.34:80": true, "[::ffff:93.184.216.34]:80": true, "[2606:4700:4700::1111]:443": true,
		"[::ffff:10.0.0.1]:80": false, "[::ffff:169.254.169.254]:80": false, "10.0.0.1:80": false, "[64:ff9b::808:808]:80": false, "[2002:808:808::1]:80": false,
		"example.com:80": false, "93.184.216.34": false, "": false, "[fe80::1%eth0]:80": false,
	} {
		for _, network := range []string{"tcp", "tcp4", "tcp6"} {
			if err := p.Control(network, addr, nil); (err == nil) != ok {
				t.Errorf("Control(%s, %q) = %v, want ok=%v", network, addr, err, ok)
			}
		}
	}
	for _, network := range []string{"unix", "ip", "unixgram", ""} {
		if err := p.Control(network, "93.184.216.34:80", nil); err == nil {
			t.Errorf("network %q accepted", network)
		}
	}
	if err := (Policy{Own: []netip.Addr{ip("93.184.216.34")}}).Control("tcp", "[::ffff:93.184.216.34]:80", nil); err == nil {
		t.Error("an own address was dialed through its mapped form")
	}
}

func TestErrNotPublicNamesNothing(t *testing.T) {
	if s := ErrNotPublic.Error(); len(s) > 40 {
		t.Errorf("%q", s)
	}
}

// netpolicy is at least as strict as the registry host check of plan 0005 (policy
// package) run with every allow switch off: a public address here is accepted there.
// The two share their special cases (mapped, NAT64, 6to4, Teredo, link local, metadata);
// this keeps them aligned.
func TestNetpolicyIsNoLooserThanTheRegistryCheck(t *testing.T) {
	corpus := []string{"8.8.8.8", "0.0.0.0", "10.1.1.1", "100.64.1.1", "127.0.0.1", "169.254.169.254", "172.16.0.1", "192.168.0.1", "198.18.0.1", "224.0.0.1", "240.0.0.1",
		"255.255.255.255", "::", "::1", "::ffff:10.0.0.1", "::ffff:8.8.8.8", "64:ff9b::a00:1", "64:ff9b::808:808", "2002:a00:1::", "2002:808:808::", "2001:0:a00:1:8000:0:f5ff:fffe",
		"fc00::1", "fd00:ec2::254", "fe80::1", "fec0::1", "ff02::1", "2606:4700:4700::1111", "::10.0.0.1", "2001:db8::1", "192.0.2.1", "100.100.100.200", "168.63.129.16"}
	for _, s := range corpus {
		a := ip(s)
		if Public(a) {
			if err := policy.CheckRegistryAddrs("x.example.com", []netip.Addr{a}, policy.RegistryAddrOptions{}); err != nil {
				t.Errorf("%s is public here and refused by the registry check: %v", s, err)
			}
		}
	}
}

// FuzzNetpolicyClassify: for any address, the verdict is deterministic, ignores the zone,
// is the same for an IPv4 address and its mapped form, agrees with independent checks,
// is no looser than the registry host check, and is overridden by a Policy that lists
// the address.
func FuzzNetpolicyClassify(f *testing.F) {
	for _, s := range []string{"8.8.8.8", "10.0.0.1", "127.0.0.1", "169.254.169.254", "::ffff:127.0.0.1", "::ffff:8.8.8.8", "64:ff9b::808:808", "2002:808:808::1",
		"2001:0:4136:e378:8000:63bf:3fff:fdd2", "fe80::1", "ff02::1", "2606:4700:4700::1111", "::", "::1", "255.255.255.255", "0.0.0.0", "100.64.0.1", "192.0.0.192",
		"168.63.129.16", "fd00:ec2::254", "2001:db8::1", "3fff::1", "5f00::1", "::8.8.8.8"} {
		a := ip(s)
		f.Add(a.AsSlice(), "")
	}
	f.Add(ip("fe80::1").AsSlice(), "eth0")
	f.Fuzz(func(t *testing.T, b []byte, zone string) {
		a, ok := netip.AddrFromSlice(b)
		if !ok {
			return
		}
		if len(zone) > 0 && len(zone) < 16 {
			a = a.WithZone(zone)
		}
		pub, _ := Classify(a)
		if again, _ := Classify(a); again != pub {
			t.Fatal("not deterministic")
		}
		if Public(a.WithZone("")) != pub {
			t.Fatalf("%v: the zone changed the verdict", a)
		}
		n := Normalise(a)
		if n.Is4() {
			if Public(netip.AddrFrom16(n.As16())) != pub { // the mapped form
				t.Fatalf("%v: mapped and plain forms differ", n)
			}
		}
		if pub {
			// Independent checks (the standard library's own predicates).
			if n.IsLoopback() || n.IsPrivate() || n.IsLinkLocalUnicast() || n.IsLinkLocalMulticast() || n.IsInterfaceLocalMulticast() || n.IsMulticast() || n.IsUnspecified() {
				t.Fatalf("%v is public but special", n)
			}
			if n.Is6() {
				x := n.As16()
				if x[0]&0xe0 != 0x20 { // not 2000::/3
					t.Fatalf("%v is public but not global unicast", n)
				}
				if x[0] == 0x20 && x[1] == 0x02 { // 6to4
					t.Fatalf("%v is public but 6to4", n)
				}
				if x[0] == 0x20 && x[1] == 0x01 && x[2] == 0 && x[3] == 0 { // Teredo
					t.Fatalf("%v is public but Teredo", n)
				}
			} else {
				x := n.As4()
				switch {
				case x[0] == 0, x[0] == 10, x[0] == 127, x[0] >= 224,
					x[0] == 100 && x[1]&0xc0 == 64, x[0] == 169 && x[1] == 254, x[0] == 172 && x[1]&0xf0 == 16, x[0] == 192 && x[1] == 168,
					x[0] == 198 && x[1]&0xfe == 18, x[0] == 192 && x[1] == 0 && x[2] == 0:
					t.Fatalf("%v is public but a special IPv4 range", n)
				}
			}
			if err := policy.CheckRegistryAddrs("x.example.com", []netip.Addr{a}, policy.RegistryAddrOptions{}); err != nil {
				t.Fatalf("%v is public but the registry check refuses it: %v", a, err)
			}
		}
		// A policy that names the address, or a network around it, always refuses it.
		if (Policy{Own: []netip.Addr{a}}).Check(a) == nil || (Policy{Nets: []netip.Prefix{netip.PrefixFrom(n, n.BitLen())}}).Check(a) == nil {
			t.Fatalf("%v: a policy that lists it still allows it", a)
		}
	})
}
