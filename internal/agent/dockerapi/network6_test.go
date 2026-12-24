package dockerapi

import "testing"

func TestIsAppSubnet6(t *testing.T) {
	for s, want := range map[string]bool{
		"fd12:3456:789a::/64": true, "fd12:3456:789a::1/64": false, "fd12:3456:789a::/48": false, "fc00::/64": false,
		"2001:db8::/64": false, "fe80::/64": false, "10.0.0.0/24": false, "FD12::/64": false, "": false,
	} {
		if got := IsAppSubnet6(s); got != want {
			t.Errorf("%q: %v", s, got)
		}
	}
}
