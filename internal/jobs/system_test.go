package jobs

import (
	"context"
	"testing"
	"time"
)

func TestEnqueueSystemKeepsOneQueuedRowAndTheEarlierTime(t *testing.T) {
	st := newEnv(t).st
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	js := NewStore(st, func() time.Time { return now })
	ctx := context.Background()
	id, ins, err := js.EnqueueSystem(ctx, KindDomainsPause, now.Add(2*time.Minute))
	if err != nil || !ins {
		t.Fatal(id, ins, err)
	}
	// A later request is debounced into the queued one; an earlier one moves it up.
	id2, ins, err := js.EnqueueSystem(ctx, KindDomainsPause, now.Add(10*time.Minute))
	if err != nil || ins || id2 != id {
		t.Fatalf("%d %v %v", id2, ins, err)
	}
	at, ok, _ := js.QueuedSystem(ctx, KindDomainsPause)
	if !ok || !at.Equal(now.Add(2*time.Minute)) {
		t.Errorf("%v", at)
	}
	if _, _, err := js.EnqueueSystem(ctx, KindDomainsPause, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if at, _, _ := js.QueuedSystem(ctx, KindDomainsPause); !at.Equal(now.Add(time.Minute)) {
		t.Errorf("%v", at)
	}
	// The two kinds are separate rows; a plain kind is refused.
	if _, ins, err := js.EnqueueSystem(ctx, KindDomainsResume, now.Add(time.Hour)); err != nil || !ins {
		t.Errorf("%v %v", ins, err)
	}
	if _, _, err := js.EnqueueSystem(ctx, KindDeploy, now); err == nil {
		t.Error("a user kind was queued as a system job")
	}
	// The scheduler's own queries see it: NextDue and Pick.
	if due, ok, err := js.NextDue(ctx, now); err != nil || !ok || !due.Equal(now.Add(time.Minute)) {
		t.Errorf("%v %v %v", due, ok, err)
	}
}
