package hostfw

import (
	"context"
	"errors"
	"os"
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

// Untouched files of ufw, as the package ships them.
func (f *fake) ufwFiles() {
	for _, n := range []string{"before.rules", "before6.rules", "after.rules", "after6.rules"} {
		text := "# " + n + "\n*filter\n:ufw-before-input - [0:0]\n-A ufw-before-input -i lo -j ACCEPT\nCOMMIT\n"
		f.write("/usr/share/ufw/iptables/"+n, text)
		f.write("/etc/ufw/"+n, text)
	}
}

// What cannot be carried over exactly is named and ufw stays on (security review 4 and 5).
func TestWhatUFWHasBeyondItsRulesKeepsItOn(t *testing.T) {
	const drop = "-A ufw-before-input -s 198.51.100.9 -j DROP"
	for name, c := range map[string]struct {
		change func(f *fake)
		want   string
	}{
		"untouched": {func(*fake) {}, ""},
		"a line added": {func(f *fake) {
			f.write("/etc/ufw/before.rules", "*filter\n:ufw-before-input - [0:0]\n-A ufw-before-input -i lo -j ACCEPT\n"+drop+"\nCOMMIT\n")
		}, "before.rules: " + drop},
		"a line taken out": {func(f *fake) { f.write("/etc/ufw/after6.rules", "*filter\n:ufw-before-input - [0:0]\nCOMMIT\n") },
			"after6.rules, removed: -A ufw-before-input -i lo -j ACCEPT"},
		"lines moved": {func(f *fake) {
			f.write("/etc/ufw/after.rules", "*filter\n-A ufw-before-input -i lo -j ACCEPT\n:ufw-before-input - [0:0]\nCOMMIT\n")
		}, "after.rules: the lines are in another order"},
		"no template": {func(f *fake) { _ = os.Remove(f.h.Sys.P("/usr/share/ufw/iptables/before6.rules")) },
			"before6.rules: ufw's own copy to compare with is missing"},
		"a hook that runs": {func(f *fake) {
			f.write("/etc/ufw/before.init", "#!/bin/sh\n")
			_ = os.Chmod(f.h.Sys.P("/etc/ufw/before.init"), 0o750)
		}, "before.init runs its own commands"},
		"a hook that does not": {func(f *fake) {
			f.write("/etc/ufw/after.init", "#!/bin/sh\n")
			_ = os.Chmod(f.h.Sys.P("/etc/ufw/after.init"), 0o640)
		}, ""},
		"a source port": {func(f *fake) {
			f.out["ufw show added"] = "ufw allow from any port 53 to any port 5353 proto udp\n"
		}, "ufw allow from any port 53 to any port 5353 proto udp"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			ctx := context.Background()
			f.ufw = true
			f.ufwFiles()
			f.out["ufw show added"] = "ufw allow 22/tcp\n"
			f.out["ufw status verbose"] = "Default: deny (incoming)\n"
			scan, err := f.h.Sys.Scan(ctx)
			if err != nil {
				t.Fatal(err)
			}
			before, err := f.h.readUFW(ctx, scan)
			if err != nil || len(before.Blocked) != 0 {
				t.Fatal(before.Blocked, err)
			}
			c.change(f)
			u, err := f.h.readUFW(ctx, scan)
			if err != nil {
				t.Fatal(err)
			}
			if c.want == "" {
				if len(u.Blocked) != 0 {
					t.Fatal(u.Blocked)
				}
				return
			}
			if !slices.Contains(u.Blocked, c.want) {
				t.Errorf("%q", u.Blocked)
			}
			if u.Seen == before.Seen {
				t.Error("the digest did not change")
			}
			r := rule(t, true, SSHEverybody, nil, nil)
			if reason := f.h.Apply(ctx, ApplyInput{Rule: r, ID: idA, Session: "sess1", ReplaceUFW: true, UFWSeen: u.Seen,
				UFWLost: len(u.Lost), UFWWider: u.Wider(r, scan.Found.SSH)}); reason != ReasonUFWUnread {
				t.Errorf("apply: %q", reason)
			}
		})
	}
}

func TestSourcePortRulesAreNotEverybody(t *testing.T) {
	r := ParseUFWAdded([]byte("ufw allow from any port 53 to any port 5353 proto udp\nufw allow from any port 1000 to any port 22 proto tcp\n"))
	if len(r.Everybody) != 0 || len(r.From) != 0 || len(r.Lost) != 2 || len(r.Blocked) != 2 {
		t.Fatalf("%+v", r)
	}
}

// That this firewall turned ufw off is remembered, also over a later change, so that
// turning the firewall off can say that ufw is off too.
func TestItIsRememberedThatUFWWasTurnedOff(t *testing.T) {
	f := ufwWaits(t)
	ctx := context.Background()
	if f.h.UFWOff(ctx) {
		t.Fatal("before Keep")
	}
	if reason := f.h.Keep(ctx, idA, "sess1"); reason != "" {
		t.Fatal(reason)
	}
	if reason := f.apply(idB, rule(t, false, SSHEverybody, nil, nil)); reason != "" {
		t.Fatal(reason)
	}
	if !f.h.UFWOff(ctx) || !f.read().UFWOff {
		t.Fatal("forgotten")
	}
	// Turned on again by hand, it is no longer said.
	f.ufw = true
	if f.h.UFWOff(ctx) || f.read().UFWOff {
		t.Fatal("said while ufw is on")
	}
}

// ufw that a person turned off on our advice, after `ufw disable` failed at Keep, is said
// too; ufw that is gone, or cannot be asked, is not.
func TestUFWTurnedOffByHandIsSaid(t *testing.T) {
	f := ufwWaits(t)
	ctx := context.Background()
	f.fail["ufw disable"] = true
	if reason := f.h.Keep(ctx, idA, "sess1"); reason != ReasonUFWStillOn {
		t.Fatal(reason)
	}
	f.ufw, f.ufwOff = false, true
	if !f.h.UFWOff(ctx) || !f.read().UFWOff {
		t.Fatal("not said")
	}
	f.fail["ufw status"] = true
	if f.h.UFWOff(ctx) {
		t.Fatal("said without knowing")
	}
	delete(f.fail, "ufw status")
	if reason := f.apply(idB, rule(t, false, SSHEverybody, nil, nil)); reason != "" {
		t.Fatal(reason)
	}
	if !f.h.UFWOff(ctx) {
		t.Fatal("not carried over")
	}
	f.ufwOff = false
	if f.h.UFWOff(ctx) || f.read().UFWOff {
		t.Fatal("said without the package")
	}
}
