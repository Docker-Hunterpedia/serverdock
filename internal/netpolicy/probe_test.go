package netpolicy

import (
	"errors"
	"net/netip"
	"testing"
)

func TestProbeRule(t *testing.T) {
	r := ProbeRule{
		Own:        []netip.Addr{netip.MustParseAddr("203.0.114.10"), netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("172.18.0.1")},
		OnLink:     []netip.Prefix{netip.MustParsePrefix("203.0.114.0/24"), netip.MustParsePrefix("10.0.0.0/24")},
		Containers: []netip.Prefix{netip.MustParsePrefix("172.18.0.0/16"), netip.MustParsePrefix("10.210.0.0/24"), netip.MustParsePrefix("fd12:3456::/64")},
	}
	ok, no, port := error(nil), ErrProbeRefused, ErrProbeOwnPort
	for _, c := range []struct {
		addr          string
		port          int
		without, with error
	}{
		{"93.184.216.34", 443, ok, ok},
		{"2606:4700:4700::1111", 443, ok, ok},
		// Never, tick or not.
		{"127.0.0.1", 443, no, no},
		{"::1", 443, no, no},
		{"::ffff:127.0.0.1", 80, no, no},
		{"0.0.0.0", 80, no, no},
		{"::", 80, no, no},
		{"169.254.169.254", 80, no, no},
		{"fe80::1", 80, no, no},
		{"224.0.0.1", 80, no, no},
		{"ff02::1", 80, no, no},
		{"240.0.0.1", 80, no, no},
		{"fd00:ec2::254", 80, no, no},
		{"100.100.100.200", 80, no, no},
		{"168.63.129.16", 80, no, no},
		{"192.0.0.192", 80, no, no},
		{"64:ff9b::a9fe:a9fe", 80, no, no},
		{"64:ff9b:1::1", 80, no, no},
		{"2002:7f00:1::", 80, no, no},
		{"2001::1", 80, no, no},
		{"192.0.2.1", 80, no, no},
		// Docker, app and project networks: never, also the gateway, which is an own address.
		{"172.18.0.1", 80, no, no},
		{"172.18.0.7", 5432, no, no},
		{"10.210.0.3", 80, no, no},
		{"fd12:3456::2", 80, no, no},
		// The server's own addresses: the web ports only.
		{"203.0.114.10", 443, ok, ok},
		{"203.0.114.10", 80, ok, ok},
		{"203.0.114.10", 22, port, port},
		{"203.0.114.10", 5432, port, port},
		{"10.0.0.5", 443, ok, ok},
		{"10.0.0.5", 9000, port, port},
		// Only with the tick.
		{"10.0.0.9", 443, no, ok},
		{"192.168.1.1", 80, no, ok},
		{"172.30.0.1", 80, no, ok},
		{"100.64.0.1", 80, no, ok},
		{"fd99::1", 80, no, ok},
		{"203.0.114.20", 443, no, ok}, // a neighbour on a public on-link network
	} {
		a := netip.MustParseAddr(c.addr)
		if got := r.Check(a, c.port, false); !errors.Is(got, c.without) || (c.without == nil) != (got == nil) {
			t.Errorf("%s:%d without the tick: %v, want %v", c.addr, c.port, got, c.without)
		}
		if got := r.Check(a, c.port, true); !errors.Is(got, c.with) || (c.with == nil) != (got == nil) {
			t.Errorf("%s:%d with the tick: %v, want %v", c.addr, c.port, got, c.with)
		}
	}
	if r.Check(netip.Addr{}, 80, true) == nil {
		t.Error("an invalid address is checked")
	}
}
