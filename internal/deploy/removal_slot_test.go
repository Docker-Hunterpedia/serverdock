package deploy

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Plan 0022 D8: docker.prune can hold the removal slot for up to 10 minutes, so the user-run
// removals answer 409 at once, and the daily job waits bounded by its context.
func TestRemovalSlotSerialises(t *testing.T) {
	g := versionsFixture(t)
	unlock, ok := g.hk.TryLockRemovals()
	if !ok {
		t.Fatal("a free slot was busy")
	}
	if _, ok := g.hk.TryLockRemovals(); ok {
		t.Fatal("a second TryLock got the slot")
	}
	// A user's "Clean up now" and services.remove_versions get 409 with one text.
	if _, err := g.hk.run(context.Background()); !errors.Is(err, actions.ErrConflict) || err.Error() != RemovalBusy {
		t.Fatalf("cleanup.run: %v", err)
	}
	if _, err := g.removeVersions(adminActor(), m{"service": "shop/web", "all_but_live": true}, "shop/web"); !errors.Is(err, actions.ErrConflict) || err.Error() != RemovalBusy {
		t.Fatalf("services.remove_versions: %v", err)
	}
	if len(g.ops.removed) != 0 {
		t.Fatalf("a refused removal removed %v", g.ops.removed)
	}
	// The daily run waits; when its context ends first it removes nothing and says so.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	out, err := g.hk.runAs(ctx, true)
	if err != nil || out.Summary != SkippedRemoval || out.Skipped == "" || len(g.ops.removed) != 0 {
		t.Fatalf("daily run while busy: %+v %v", out, err)
	}
	// When the other removal ends first, the daily run takes the slot and runs normally.
	done := make(chan CleanupOut, 1)
	go func() {
		o, _ := g.hk.runAs(context.Background(), true)
		done <- o
	}()
	time.Sleep(50 * time.Millisecond)
	unlock()
	select {
	case o := <-done:
		if o.Summary == SkippedRemoval {
			t.Fatalf("the daily run skipped after the slot came free: %+v", o)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the daily run never got the slot")
	}
	// The slot is free again.
	if u, ok := g.hk.TryLockRemovals(); !ok {
		t.Fatal("the slot was not released")
	} else {
		u()
	}
}
