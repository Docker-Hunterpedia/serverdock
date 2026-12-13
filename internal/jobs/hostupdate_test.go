package jobs

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
)

// G19
func TestEnqueueHostUpdateOneAtATime(t *testing.T) {
	g := newRCRig(t)
	ctx := context.Background()
	p := json.RawMessage(`{"kind":"check","seq_before":0,"boot_id":"x","requested_by":"1"}`)
	id, ins, err := g.s.EnqueueHostUpdate(ctx, p)
	if err != nil || !ins || id == 0 {
		t.Fatalf("first: %d %v %v", id, ins, err)
	}
	if _, ins, err := g.s.EnqueueHostUpdate(ctx, p); err != nil || ins {
		t.Errorf("a queued row did not stop a second one: %v %v", ins, err)
	}
	if active, _ := g.js.HostUpdateActive(ctx); !active {
		t.Error("HostUpdateActive says no")
	}
	// A running row counts too.
	if _, err := g.st.W.Exec(`UPDATE jobs SET state = 'running' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if _, ins, _ := g.s.EnqueueHostUpdate(ctx, p); ins {
		t.Error("a running row did not stop a second one")
	}
	// A finished row does not.
	if _, err := g.st.W.Exec(`UPDATE jobs SET state = 'failed', finished_at = ? WHERE id = ?`, FormatTime(g.now), id); err != nil {
		t.Fatal(err)
	}
	if _, ins, err := g.s.EnqueueHostUpdate(ctx, p); err != nil || !ins {
		t.Errorf("after the first ended: %v %v", ins, err)
	}
	if _, _, err := g.s.EnqueueHostUpdate(ctx, json.RawMessage(`not json`)); err == nil {
		t.Error("a payload that is not JSON was queued")
	}
	if !IsSystemKind(KindHostUpdate) || systemLockKey(KindHostUpdate) != HostUpdateLockKey {
		t.Error("the kind is not a system kind with its own lock key")
	}
}

func TestEnqueueHostUpdateRace(t *testing.T) {
	g := newRCRig(t)
	p := json.RawMessage(`{"kind":"upgrade","seq_before":0,"boot_id":"x","requested_by":"1"}`)
	var inserted atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, ins, err := g.s.EnqueueHostUpdate(context.Background(), p); err == nil && ins {
				inserted.Add(1)
			}
		}()
	}
	wg.Wait()
	if inserted.Load() != 1 {
		t.Fatalf("%d of 20 concurrent enqueues inserted", inserted.Load())
	}
	var n int
	g.st.R.QueryRow(`SELECT count(*) FROM jobs WHERE kind = ?`, KindHostUpdate).Scan(&n)
	if n != 1 {
		t.Errorf("%d rows", n)
	}
}

// G26 (the update's quiesce check): a running server update is "another running job" for
// the self-update, which waits for it by the generic rule.
func TestSelfUpdateWaitsForHostUpdate(t *testing.T) {
	g := newRCRig(t)
	ctx := context.Background()
	id, _, _ := g.s.EnqueueHostUpdate(ctx, json.RawMessage(`{"kind":"upgrade","seq_before":0,"boot_id":"x","requested_by":"1"}`))
	if _, err := g.st.W.Exec(`UPDATE jobs SET state = 'running', boot_id = 'b1' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	others, err := g.js.OtherRunning(ctx, "b1", 999)
	if err != nil || len(others) != 1 || others[0].Kind != KindHostUpdate {
		t.Fatalf("%v %v", others, err)
	}
	rows, err := g.js.RunningHostUpdates(ctx, "b2")
	if err != nil || len(rows) != 1 || rows[0].ID != id {
		t.Errorf("the boot pass does not find it: %v %v", rows, err)
	}
	if rows, _ := g.js.RunningHostUpdates(ctx, "b1"); len(rows) != 0 {
		t.Error("a job of this boot was offered to the boot pass")
	}
}
