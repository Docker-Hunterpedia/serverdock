package hostfw

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func (f *fake) mark() error {
	f.write(OffMarker, "off")
	return nil
}

// An Apply that waits for the lock while the console turns the firewall off changes nothing
// (security review 2).
func TestOffWinsOverAWaitingApply(t *testing.T) {
	f := newFake(t)
	unlock, err := f.h.lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan string)
	go func() { done <- f.apply(idA, rule(t, true, SSHEverybody, nil, nil)) }()
	// Apply is past its first look at the marker and waits.
	time.Sleep(300 * time.Millisecond)
	_ = f.mark()
	unlock()
	if reason := <-done; reason != ReasonConsoleOff || f.loaded != "" || f.waiting() {
		t.Errorf("%q, loaded %q", reason, f.loaded)
	}
}

func TestOffWinsOverKeepAndSync(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	if reason := f.apply(idA, rule(t, true, SSHEverybody, nil, nil)); reason != "" {
		t.Fatal(reason)
	}
	_ = f.mark()
	if reason := f.h.Keep(ctx, idA, "sess1"); reason != ReasonConsoleOff {
		t.Errorf("keep: %q", reason)
	}
	if err := os.Remove(f.h.Sys.P(OffMarker)); err != nil {
		t.Fatal(err)
	}
	if reason := f.h.Keep(ctx, idA, "sess1"); reason != "" {
		t.Fatal(reason)
	}
	_ = f.mark()
	before := len(f.calls)
	if _, reason := f.h.Sync(ctx); reason != "" || len(f.calls) != before {
		t.Errorf("sync: %q %q", reason, f.calls[before:])
	}
}

// The marker is written while the console still holds the lock.
func TestOffWritesTheMarkerUnderTheLock(t *testing.T) {
	f := newFake(t)
	held := false
	err := f.h.ConsoleOff(context.Background(), func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		unlock, err := f.h.lock(ctx)
		if err == nil {
			unlock()
		}
		held = err != nil
		return f.mark()
	})
	if err != nil || !held || !f.h.marker() {
		t.Errorf("%v, held %v", err, held)
	}
}

// Ctrl-C or a dropped SSH session after the rules are gone still leaves the marker.
func TestOffThatIsInterruptedStillWritesTheMarker(t *testing.T) {
	f := kept(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.after("nft delete", cancel)
	if err := f.h.ConsoleOff(ctx, f.mark); err != nil || !f.h.marker() || f.loaded != "" {
		t.Fatalf("%v, marker %v", err, f.h.marker())
	}
}

func TestOffWithoutNftDoesNotSayTheRulesAreGone(t *testing.T) {
	f := kept(t)
	f.h.Sys.Has = func(string) bool { return false }
	err := f.h.ConsoleOff(context.Background(), f.mark)
	if !errors.Is(err, ErrUnseen) || !errors.Is(err, ErrLeft) || !f.h.marker() || !f.ran("systemctl disable "+Unit) {
		t.Fatal(err)
	}
}

// The guide's way without the command, its own lines in its order, with a change waiting over
// kept rules: nothing loads them again, neither what takes a lost change back, nor Go back,
// nor a sync, nor `firewall enable`.
func TestTheGuidesWayOffKeepsItOff(t *testing.T) {
	guide, err := os.ReadFile("../../docs/guides/firewall.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(guide), "this turns the firewall off without it:\n\n```sh\n")
	block, _, closed := strings.Cut(rest, "```")
	if !ok || !closed {
		t.Fatal("the guide's commands were not found")
	}
	ctx := context.Background()
	for name, after := range map[string]func(*fake){
		"the next job":  func(f *fake) { f.mono += 120e9; f.h.Overdue(ctx) },
		"go back":       func(f *fake) { f.h.Back(ctx, idB) },
		"a sync":        func(f *fake) { f.mono += 120e9; f.h.Sync(ctx) },
		"enable, a job": func(f *fake) { f.h.Forget(ctx); _ = os.Remove(f.h.Sys.P(OffMarker)); f.mono += 120e9; f.h.Overdue(ctx) },
	} {
		t.Run(name, func(t *testing.T) {
			f := kept(t)
			if reason := f.apply(idB, rule(t, true, SSHEverybody, nil, []string{"udp/53"})); reason != "" {
				t.Fatal(reason)
			}
			for _, line := range strings.Split(strings.TrimSpace(block), "\n") {
				argv := strings.Fields(strings.TrimPrefix(line, "sudo "))
				if argv[0] == "touch" {
					f.write(argv[1], "")
					continue
				}
				if _, err := f.run(ctx, argv...); err != nil {
					t.Fatal(line, err)
				}
			}
			after(f)
			if f.loaded != "" || f.waiting() {
				t.Fatalf("loaded %q, waiting %v", f.loaded, f.waiting())
			}
		})
	}
}

// After a restore the public ports wait for a confirm, so nothing listens on them: a sync
// closes them, and opens them again once ServerDock listens (plans 0050 and 0054).
func TestPortsARestoreHoldsAreClosedUntilTheyListen(t *testing.T) {
	f := newFake(t)
	f.listen("serverdock", "/var/lib/serverdock/bin/serverdock", 800, 9000, 998, "0.0.0.0")
	ctx := context.Background()
	if reason := f.apply(idA, rule(t, true, SSHEverybody, nil, nil)); reason != "" {
		t.Fatal(reason)
	}
	if reason := f.h.Keep(ctx, idA, "sess1"); reason != "" {
		t.Fatal(reason)
	}
	tcp, err := os.ReadFile(f.h.Sys.P("/proc/net/tcp"))
	if err != nil {
		t.Fatal(err)
	}
	var held []string
	for _, l := range strings.Split(string(tcp), "\n") {
		if !strings.Contains(l, ":2328 ") { // 9000
			held = append(held, l)
		}
	}
	f.write("/proc/net/tcp", strings.Join(held, "\n"))
	out, reason := f.h.Sync(ctx)
	if reason != "" || !slices.Equal(out.Closed, []string{"tcp/9000"}) || strings.Contains(f.loaded, "9000") {
		t.Fatal(out, reason)
	}
	f.write("/proc/net/tcp", string(tcp))
	if out, reason = f.h.Sync(ctx); reason != "" || !slices.Equal(out.Opened, []string{"tcp/9000"}) || !strings.Contains(f.loaded, "9000") {
		t.Fatal(out, reason)
	}
}
