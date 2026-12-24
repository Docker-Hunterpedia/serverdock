package deploy

import (
	"context"
	"net/netip"
	"slices"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0043 E: the app network's IPv6 /64 is one of the ranges containers have, so a trusted
// proxy may not overlap it.
func TestContainerNetworksHaveTheIPv6Range(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	mustExec(t, st, `INSERT INTO meta(key, value) VALUES (?, 'fd11:2233:4455::/64')`, MetaAppSubnet6)
	mustExec(t, st, `INSERT INTO servers(name, state, created_at, updated_at, info_json) VALUES ('web1', 'pending', 'x', 'x', '{"app_ipv6":{"on":true,"subnet":"fd66:7788:99aa::/64"}}')`)
	mustExec(t, st, `INSERT INTO servers(name, state, created_at, updated_at, info_json) VALUES ('web2', 'pending', 'x', 'x', '{"app_ipv6":{"on":true,"subnet":"::/0"}}')`)
	for server, want := range map[string]string{"": "fd11:2233:4455::/64", "WEB1": "fd66:7788:99aa::/64", "web2": ""} {
		nets, err := containerNetworks(ctx, st.R, server)
		if err != nil {
			t.Fatal(err)
		}
		var v6 []netip.Prefix
		for _, p := range nets {
			if p.Addr().Is6() {
				v6 = append(v6, p)
			}
		}
		if want == "" && len(v6) != 0 || want != "" && !slices.Equal(v6, []netip.Prefix{netip.MustParsePrefix(want)}) {
			t.Errorf("%q: %v, want %q", server, v6, want)
		}
	}
}
