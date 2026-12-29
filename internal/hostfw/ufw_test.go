package hostfw

import (
	"context"
	"slices"
	"testing"
)

// ufw stays on until Keep. `ufw disable` leaves FORWARD at ACCEPT, so what was DROP is put
// back (plan 0050 D9).
func TestUFWIsTurnedOffAtKeepAndForwardStaysDrop(t *testing.T) {
	f := newFake(t)
	f.ufw = true
	f.out["ufw show added"] = "Added user rules (see 'ufw status' for running firewall):\nufw allow 22/tcp\nufw allow 80/tcp\nufw allow 443/tcp\nufw allow 8443/tcp\n"
	f.out["ufw status verbose"] = "Status: active\nDefault: deny (incoming), allow (outgoing), disabled (routed)\n"
	f.out["iptables -S FORWARD"] = "-P FORWARD DROP\n-A FORWARD -j DOCKER-USER\n"
	f.out["ip6tables -S FORWARD"] = "-P FORWARD ACCEPT\n"
	ctx := context.Background()
	scan, err := f.h.Sys.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	u, err := f.h.readUFW(ctx, scan)
	if err != nil {
		t.Fatal(err)
	}
	r := rule(t, true, SSHEverybody, nil, nil)
	if reason := f.h.Apply(ctx, ApplyInput{Rule: r, ID: idA, Session: "sess1", ReplaceUFW: true, UFWSeen: u.Seen, UFWLost: len(u.Lost)}); reason != "" {
		t.Fatal(reason)
	}
	if slices.Contains(f.calls, "ufw disable") {
		t.Fatal("ufw was turned off before Keep")
	}
	if reason := f.h.Keep(ctx, idA, "sess1"); reason != "" {
		t.Fatal(reason)
	}
	off, drop := slices.Index(f.calls, "ufw disable"), slices.Index(f.calls, "iptables -P FORWARD DROP")
	if off < 0 || drop < off || slices.Contains(f.calls, "ip6tables -P FORWARD DROP") {
		t.Errorf("%q", f.calls)
	}
}

func TestUFWStaysWhenForwardCannotBeRead(t *testing.T) {
	f := newFake(t)
	f.ufw = true
	f.fail["iptables -S FORWARD"] = true
	if reason := f.h.dropUFW(context.Background(), Settings{ReplaceUFW: true}); reason != ReasonUFWStillOn || slices.Contains(f.calls, "ufw disable") {
		t.Errorf("%q %q", reason, f.calls)
	}
}
