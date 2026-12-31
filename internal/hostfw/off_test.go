package hostfw

import (
	"context"
	"errors"
	"os"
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
