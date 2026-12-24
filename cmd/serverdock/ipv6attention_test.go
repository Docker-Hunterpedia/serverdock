package main

import (
	"context"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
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
				return a.Severity == "warning" && a.Text == "A check failed." && a.DismissKey == ""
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
		g.m.appIPv6.Store(tc.st)
		if has() != tc.want {
			t.Errorf("%+v: want %v", tc.st, tc.want)
		}
	}
}
