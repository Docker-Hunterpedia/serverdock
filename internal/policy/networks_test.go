package policy

import "testing"

func TestInternalDNSSafe(t *testing.T) {
	for v, want := range map[string]bool{
		"23.0.11": true, "23.0.10": false, "24.0.9": false, "25.0.4": false, "25.0.5": true, "25.0.5+dfsg1": true, "25.1.0": true,
		"26.0.0": true, "29.10.2": true, "29.1.0-rc.1": true, "20.10.24": false, "": false, "dev": false, "25.0": false,
	} {
		if got := InternalDNSSafe(v); got != want {
			t.Errorf("%q: %v", v, got)
		}
	}
}

func TestSharedAliasIsNeverSomebodyElsesName(t *testing.T) {
	for a, want := range map[string]bool{
		"db.shop.internal": true, "db": false, "db.shop": false, "db.shop.com": false, "a.b.c.internal": false,
		"metadata.google.internal": false, ".shop.internal": false, "db..internal": false,
	} {
		if got := ValidSharedAlias(a); got != want {
			t.Errorf("%q: %v", a, got)
		}
	}
}

func TestOwnNetworkNames(t *testing.T) {
	const inst = "0123456789abcdef"
	name := OwnNetworkName(inst, 7)
	if id, ok := ParseOwnNetworkName(inst, name); !ok || id != 7 {
		t.Fatalf("%q: %d %v", name, id, ok)
	}
	for _, bad := range []string{AppNetworkName(inst), OffNetworkName(inst), ProjectNetworkName(inst, 7), name + "0x", AppNetworkName(inst) + "-n07", AppNetworkName(inst) + "-n-1"} {
		if _, ok := ParseOwnNetworkName(inst, bad); ok {
			t.Errorf("%q was read as an own network", bad)
		}
	}
}
