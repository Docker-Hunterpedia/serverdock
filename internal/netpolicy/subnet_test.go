package netpolicy

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"
)

// TestNetpolicySameChoiceAsBefore pins the choices the local path made before the code moved
// here from internal/deploy (plan 0031 D3): internal/deploy's own tests still run through its
// wrappers, and these run the moved code directly.
func TestNetpolicySameChoiceAsBefore(t *testing.T) {
	got, err := ChooseSubnet(nil)
	if err != nil || got.String() != "10.250.0.0/24" {
		t.Fatalf("empty avoid: %v %v", got, err)
	}
	avoid := []Used{{What: "a", Prefix: netip.MustParsePrefix("10.250.0.0/24")}, {What: "b", Prefix: netip.MustParsePrefix("10.250.1.128/25")}, {What: "c", Prefix: netip.MustParsePrefix("10.250.3.0/24")}}
	if got, err := ChooseSubnet(avoid); err != nil || got.String() != "10.250.2.0/24" {
		t.Fatalf("with avoid: %v %v", got, err)
	}
	if _, err := ChooseSubnet([]Used{{What: "x", Prefix: netip.MustParsePrefix(DefaultPool)}}); err == nil || !strings.Contains(err.Error(), "--app-subnet") {
		t.Errorf("full pool: %v", err)
	}

	pool := netip.MustParsePrefix("10.250.0.0/16")
	if p, ok := FirstFree25(pool, nil); !ok || p.String() != "10.250.0.0/25" {
		t.Errorf("first /25: %v %v", p, ok)
	}
	if p, ok := FirstFree25(pool, []netip.Prefix{netip.MustParsePrefix("10.250.0.0/25")}); !ok || p.String() != "10.250.0.128/25" {
		t.Errorf("skips a taken /25: %v %v", p, ok)
	}
	if p, ok := FirstFree25(pool, []netip.Prefix{netip.MustParsePrefix("10.250.0.100/32")}); !ok || p.String() != "10.250.0.128/25" {
		t.Errorf("a /32 inside the first /25 takes it: %v %v", p, ok)
	}
	if _, ok := FirstFree25(pool, []netip.Prefix{netip.MustParsePrefix("10.250.0.0/16")}); ok {
		t.Error("a full pool gave a /25")
	}
	if _, ok := FirstFree25(netip.MustParsePrefix("10.0.0.0/26"), nil); ok {
		t.Error("a pool smaller than a /25 gave a /25")
	}
}

func TestParseRoutesReadsProcNetRoute(t *testing.T) {
	const table = `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
eth0	00000000	0102A8C0	0003	0	0	100	00000000	0	0	0
eth0	0000A8C0	00000000	0001	0	0	100	0000FFFF	0	0	0
br-aaaaaaaaaaaa	0000FA0A	00000000	0001	0	0	0	00FFFFFF	0	0	0
docker0	000011AC	00000000	0001	0	0	0	0000FFFF	0	0	0
weird	0000FA0A	00000000	0001	0	0	0	00FF00FF	0	0	0
short	1 2
`
	got, err := ParseRoutes(strings.NewReader(table), "br-aaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	var ps []string
	for _, u := range got {
		ps = append(ps, u.Prefix.String())
	}
	if fmt.Sprint(ps) != "[192.168.0.0/16 172.17.0.0/16]" {
		t.Errorf("routes %v: the default route, our bridge, a non-contiguous mask and short lines must be skipped", ps)
	}
	if _, err := HostNetworksFrom("/nonexistent/route", ""); err != nil {
		t.Errorf("a host without /proc/net/route: %v", err)
	}
}
