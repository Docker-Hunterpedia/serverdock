package netpolicy

import (
	"net/netip"
	"testing"
)

func TestPublicRange(t *testing.T) {
	for _, c := range []struct {
		first, last string
		want        bool
	}{
		{"9.0.0.0", "9.255.255.255", true},
		{"9.0.0.0", "11.0.0.0", false},
		{"11.0.0.0", "9.0.0.0", false},
		{"2600::", "2600::ffff", true},
		{"9.0.0.0", "2600::", false},
		{"::ffff:9.0.0.0", "::ffff:11.0.0.0", false},
		{"::ffff:9.0.0.0", "::ffff:9.0.0.1", false},
	} {
		if got := PublicRange(netip.MustParseAddr(c.first), netip.MustParseAddr(c.last)); got != c.want {
			t.Error(c.first, c.last, got)
		}
	}
}
