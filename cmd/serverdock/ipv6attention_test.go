package main

import (
	"context"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// Plan 0043 E: this server's IPv6 warning is an item of Needs attention, and a start whose
// checks pass tells a status without one.
func TestIPv6WarningNeedsAttention(t *testing.T) {
	g := newOffRig(t)
	has := func() bool {
		t.Helper()
		out, err := g.m.statusRaw(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range out.Attention {
			if a.Code == "app_ipv6" {
				return a.Severity == "warning" && a.Text == "A check failed." && a.DismissKey == "" && a.Link == "/servers/local"
			}
		}
		return false
	}
	for _, tc := range []struct {
		st   *agent.IPv6Status
		want bool
	}{
		{nil, false},
		{&agent.IPv6Status{On: true, Reason: "A check failed."}, true},
		{&agent.IPv6Status{Reason: "This server has no IPv6 default route."}, false}, // off: Settings says why
		{&agent.IPv6Status{On: true}, false},
	} {
		g.m.noteIPv6(tc.st)
		if has() != tc.want {
			t.Errorf("%+v: want %v", tc.st, tc.want)
		}
	}
}

// The /64 the local agent tells is kept for the trusted-proxy check.
func TestIPv6SubnetIsRecorded(t *testing.T) {
	g := newOffRig(t)
	g.m.noteIPv6(&agent.IPv6Status{Reason: "The app network is not made yet.", Subnet: "fd11:2233:4455::/64"})
	g.m.noteIPv6(&agent.IPv6Status{Reason: "no"}) // a later one without keeps it
	g.m.noteIPv6(nil)
	if v, ok, err := g.m.getMeta(context.Background(), deploy.MetaAppSubnet6); err != nil || !ok || v != "fd11:2233:4455::/64" {
		t.Errorf("%q %v %v", v, ok, err)
	}
}
