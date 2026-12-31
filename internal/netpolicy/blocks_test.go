package netpolicy

import (
	"net/netip"
	"testing"
)

func TestFreeBlocksSkipsWhatOverlaps(t *testing.T) {
	var got []string
	FreeBlocks(netip.MustParsePrefix("10.0.0.0/23"), 25, []netip.Prefix{netip.MustParsePrefix("10.0.0.128/25"), netip.MustParsePrefix("10.0.1.7/32")}, func(p netip.Prefix) bool {
		got = append(got, p.String())
		return true
	})
	if len(got) != 2 || got[0] != "10.0.0.0/25" || got[1] != "10.0.1.128/25" {
		t.Errorf("%v", got)
	}
}

func TestSameHost(t *testing.T) {
	p := netip.MustParsePrefix
	for _, c := range []struct{ addr, from, to, want string }{
		{"10.250.0.9", "10.250.0.0/24", "10.250.7.0/24", "10.250.7.9"},
		{"10.9.3.200", "10.9.0.0/20", "10.9.16.0/20", "10.9.19.200"},
		{"10.250.1.9", "10.250.0.0/24", "10.250.7.0/24", ""},
		{"10.250.0.9", "10.250.0.0/24", "10.250.8.0/25", ""},
	} {
		got, ok := SameHost(netip.MustParseAddr(c.addr), p(c.from), p(c.to))
		if ok != (c.want != "") || ok && got.String() != c.want {
			t.Errorf("%s from %s to %s: %v %v", c.addr, c.from, c.to, got, ok)
		}
	}
}
