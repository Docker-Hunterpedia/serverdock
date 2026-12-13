package jobs

import (
	"context"
	"testing"
	"time"
)

// TestOfflineCheckOneQueuedPerServer: a flapping agent costs one queued row per server (any
// case of the name), run five minutes after the first disconnect; a second server gets its own.
func TestOfflineCheckOneQueuedPerServer(t *testing.T) {
	g := newRCRig(t)
	ctx := context.Background()
	id1, ins, err := g.s.EnqueueServerOfflineCheck(ctx, "web1", ServerOfflineDelay)
	if err != nil || !ins {
		t.Fatalf("first: %v %v", ins, err)
	}
	for _, name := range []string{"web1", "WEB1", "Web1"} {
		g.advance(30 * time.Second)
		id, ins, err := g.s.EnqueueServerOfflineCheck(ctx, name, ServerOfflineDelay)
		if err != nil || ins || id != id1 {
			t.Fatalf("%s: id %d inserted %v err %v", name, id, ins, err)
		}
	}
	if _, ins, err := g.s.EnqueueServerOfflineCheck(ctx, "web2", ServerOfflineDelay); err != nil || !ins {
		t.Fatalf("second server: %v %v", ins, err)
	}
	var n int
	var runAfter string
	if err := g.st.R.QueryRow(`SELECT count(*), min(run_after) FROM jobs WHERE kind = ?`, KindServerOffline).Scan(&n, &runAfter); err != nil || n != 2 {
		t.Fatalf("rows %d %v", n, err)
	}
	if ra, _ := ParseTime(runAfter); !ra.Equal(g.now.Add(-90 * time.Second).Add(ServerOfflineDelay)) {
		t.Errorf("run_after %s", ra)
	}
	for _, bad := range []string{"", string(make([]byte, 70))} {
		if _, _, err := g.s.EnqueueServerOfflineCheck(ctx, bad, time.Minute); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if !IsSystemKind(KindServerOffline) {
		t.Error("not a system kind")
	}
}
