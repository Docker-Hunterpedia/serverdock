package hostfw

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// ufwWaits applies a change that replaces ufw, on a server where Docker had set FORWARD to
// DROP for IPv4.
func ufwWaits(t *testing.T) *fake {
	t.Helper()
	f := newFake(t)
	f.ufw = true
	f.forward["iptables"] = "DROP"
	f.out["ufw show added"] = "Added user rules (see 'ufw status' for running firewall):\nufw allow 22/tcp\nufw allow 80/tcp\nufw allow 443/tcp\nufw allow 8443/tcp\n"
	f.out["ufw status verbose"] = "Status: active\nDefault: deny (incoming), allow (outgoing), disabled (routed)\n"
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
	return f
}

func (f *fake) settled(t *testing.T) {
	t.Helper()
	s, err := f.h.settings()
	if err != nil || s.ReplaceUFW || len(s.ForwardDrop) != 0 || f.forward["iptables"] != "DROP" || f.forward["ip6tables"] != "ACCEPT" {
		t.Errorf("settings %+v %v, FORWARD %v", s, err, f.forward)
	}
}

// ufw stays on until Keep. `ufw disable` leaves FORWARD at ACCEPT, so what was DROP is put
// back (plan 0050 D9).
func TestUFWIsTurnedOffAtKeepAndForwardStaysDrop(t *testing.T) {
	f := ufwWaits(t)
	if slices.Contains(f.calls, "ufw disable") {
		t.Fatal("ufw was turned off before Keep")
	}
	if reason := f.h.Keep(context.Background(), idA, "sess1"); reason != "" {
		t.Fatal(reason)
	}
	f.settled(t)
}

// `ufw disable` that fails after it flushed still gets DROP back (security review 3).
func TestForwardIsPutBackWhenDisableFails(t *testing.T) {
	f := ufwWaits(t)
	f.disableDies = true
	f.h.Keep(context.Background(), idA, "sess1")
	if f.forward["iptables"] != "DROP" {
		t.Errorf("FORWARD %v", f.forward)
	}
}

// Killed right after `ufw disable`: the wanted policy was written down before, and the next
// run puts it back.
func TestForwardIsSettledByTheNextRun(t *testing.T) {
	for name, next := range map[string]func(f *fake) string{
		"a second Keep": func(f *fake) string { return f.h.Keep(context.Background(), idA, "sess1") },
		"a sync": func(f *fake) string {
			_, reason := f.h.Sync(context.Background())
			return reason
		},
		"turning off": func(f *fake) string { return f.apply(idB, rule(f.t, false, SSHEverybody, nil, nil)) },
	} {
		t.Run(name, func(t *testing.T) {
			f := ufwWaits(t)
			f.h.Hook = func(step string) error {
				if step != "ufw-disabled" {
					return nil
				}
				if s, err := f.h.settings(); err != nil || !slices.Equal(s.ForwardDrop, []string{"iptables"}) {
					t.Errorf("not written down before: %+v %v", s, err)
				}
				return errors.New("killed")
			}
			if reason := f.h.Keep(context.Background(), idA, "sess1"); reason == "" {
				t.Fatal("success was reported")
			}
			f.h.Hook = nil
			if reason := next(f); reason != "" {
				t.Fatal(reason)
			}
			f.settled(t)
		})
	}
}

// The request's own limit does not cancel the putting back.
func TestForwardIsPutBackAfterTheRequestEnded(t *testing.T) {
	f := ufwWaits(t)
	ctx, cancel := context.WithCancel(context.Background())
	f.h.Hook = func(step string) error {
		if step == "ufw-disabled" {
			cancel()
		}
		return nil
	}
	if reason := f.h.Keep(ctx, idA, "sess1"); reason != "" {
		t.Fatal(reason)
	}
	f.settled(t)
}

// Success only after the policy was read back.
func TestKeepReadsTheForwardPolicyBack(t *testing.T) {
	f := ufwWaits(t)
	f.stubborn = true
	if reason := f.h.Keep(context.Background(), idA, "sess1"); reason != ReasonUFWForward {
		t.Errorf("%q", reason)
	}
	if s, err := f.h.settings(); err != nil || len(s.ForwardDrop) != 1 {
		t.Errorf("forgotten: %+v %v", s, err)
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
