package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
)

// runHK invokes cleanup.run as the daily job would: straight into the housekeeping action body.
type runHK struct{ h *Housekeeping }

func (r runHK) Invoke(ctx context.Context, _ string, _ json.RawMessage, _ actions.Options) (actions.Result, error) {
	out, err := r.h.run(ctx, "")
	return actions.Result{Out: out}, err
}

// Plan 0022 D8: docker.prune can hold the removal slot for up to 10 minutes, so every other
// removal (a user's, and the daily job) answers at once and never waits.
func TestRemovalSlotSerialises(t *testing.T) {
	g := versionsFixture(t)
	removedCalls := 0
	g.hk.OnRemoved = func() { removedCalls++ }
	unlock, err := g.hk.LockRemovals(context.Background(), false)
	if err != nil {
		t.Fatal("a free slot was busy")
	}
	if _, err := g.hk.LockRemovals(context.Background(), false); !errors.Is(err, actions.ErrConflict) {
		t.Fatalf("a second lock got the slot: %v", err)
	}
	if _, err := g.hk.run(context.Background(), ""); !errors.Is(err, actions.ErrConflict) || err.Error() != RemovalBusy {
		t.Fatalf("cleanup.run: %v", err)
	}
	if _, err := g.removeVersions(adminActor(), m{"service": "shop/web", "all_but_live": true}, "shop/web"); !errors.Is(err, actions.ErrConflict) || err.Error() != RemovalBusy {
		t.Fatalf("services.remove_versions: %v", err)
	}
	if len(g.ops.removed) != 0 {
		t.Fatalf("a refused removal removed %v", g.ops.removed)
	}
	unlock()
	if u, err := g.hk.LockRemovals(context.Background(), false); err != nil {
		t.Fatal("the slot was not released")
	} else {
		u()
	}
}

// The daily run tries the slot once: busy, it is skipped (not failed, no alert), recorded even if the
// server is shutting down, and nothing is removed.
func TestDailyCleanupSkipsWhenARemovalRuns(t *testing.T) {
	g := versionsFixture(t)
	g.hk.Run = runHK{g.hk}
	var notices []string
	g.hk.Notice = func(kind, _, _, _ string) { notices = append(notices, kind) }
	unlock, err := g.hk.LockRemovals(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	// a cancelled context: the record is still written (WithoutCancel)
	ctx, cancel := context.WithCancel(context.Background())
	task := housekeeping.Task{Name: housekeeping.TaskDiskCleanup, Run: g.hk.CleanupTask}
	done := make(chan error, 1)
	go func() {
		start := time.Now()
		err := housekeeping.Run(ctx, housekeeping.DB{R: g.st.R, W: g.st.W}, []housekeeping.Task{task}, nil, nil)
		if time.Since(start) > 2*time.Second {
			err = errors.New("it waited for the slot")
		}
		done <- err
	}()
	if err := <-done; err != nil {
		t.Fatalf("a skipped task is not a failure: %v", err)
	}
	cancel()
	res, ok, err := housekeeping.Last(context.Background(), g.st.R, housekeeping.TaskDiskCleanup)
	if err != nil || !ok || res.Outcome != housekeeping.Skipped || res.Message != SkippedRemoval {
		t.Fatalf("record %+v %v %v", res, ok, err)
	}
	if len(notices) != 0 || len(g.ops.removed) != 0 {
		t.Fatalf("notices %v removed %v", notices, g.ops.removed)
	}
	unlock()
}

func TestRemovalsRunTheOnRemovedHook(t *testing.T) {
	g := versionsFixture(t)
	n := 0
	g.hk.OnRemoved = func() { n++ }
	if _, err := g.hk.run(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("OnRemoved ran %d times after cleanup.run", n)
	}
	_, _ = g.removeVersions(adminActor(), m{"service": "shop/web", "all_but_live": true}, "shop/web")
	if n != 2 {
		t.Fatalf("OnRemoved ran %d times after remove_versions", n)
	}
}
