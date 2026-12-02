package deploy

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func waitFlag(t *testing.T, f *atomic.Bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !f.Load() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func stays(t *testing.T, f *atomic.Bool, what string) {
	t.Helper()
	time.Sleep(40 * time.Millisecond)
	if f.Load() {
		t.Fatalf("%s", what)
	}
}

// Deploys share a project's lock; a delete (exclusive) waits for them all, and once it
// waits, a deploy that arrives later queues behind it.
func TestProjectLockSharedAndExclusive(t *testing.T) {
	defer lockCheckExempt()() // the test takes two projects' locks to test the lock itself
	var l ProjectLocks
	ctx := context.Background()
	u1, err := l.RLock(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	u2, err := l.RLock(ctx, 1) // two deploys of one project at once (taken by test goroutines, so not the checker's concern)
	if err != nil {
		t.Fatal(err)
	}
	// Another project is not affected.
	uo, ok := l.TryLock(2)
	if !ok {
		t.Fatal("project 2 was busy")
	}
	uo()
	if _, ok := l.TryLock(1); ok {
		t.Fatal("TryLock took a project that deploys hold")
	}
	var got, late atomic.Bool
	var release func()
	go func() {
		un, err := l.Lock(ctx, 1)
		if err != nil {
			t.Error(err)
			return
		}
		release = un
		got.Store(true)
	}()
	time.Sleep(20 * time.Millisecond) // the writer waits
	go func() {
		un, err := l.RLock(ctx, 1)
		if err != nil {
			t.Error(err)
			return
		}
		late.Store(true)
		un()
	}()
	stays(t, &got, "the delete ran while deploys held the project")
	if late.Load() {
		t.Fatal("a deploy that arrived after the waiting delete went ahead of it")
	}
	u1()
	stays(t, &got, "the delete ran while one deploy still held the project")
	u2()
	waitFlag(t, &got, "the delete")
	stays(t, &late, "a deploy ran inside the delete")
	release()
	waitFlag(t, &late, "the queued deploy")
	// Unlock is idempotent; the map is empty again.
	u1()
	deadline := time.Now().Add(2 * time.Second)
	for l.Len() != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if n := l.Len(); n != 0 {
		t.Errorf("%d entries left", n)
	}
}

func TestProjectLockWaitEndsWithTheContext(t *testing.T) {
	defer lockCheckExempt()()
	var l ProjectLocks
	hold, err := l.Lock(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	for name, try := range map[string]func(ctx context.Context) error{
		"a deploy": func(ctx context.Context) error { _, err := l.RLock(ctx, 7); return err },
		"a delete": func(ctx context.Context) error { _, err := l.Lock(ctx, 7); return err },
	} {
		ctx, cancel := context.WithTimeoutCause(context.Background(), 20*time.Millisecond, errors.New("gave up"))
		err := try(ctx)
		cancel()
		if err == nil || err.Error() != "gave up" {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A writer that gave up lets readers queued behind it go on.
	rd := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	// Take the reader first: a writer that ran first would hold project 8
	// and this RLock on a background context would wait forever.
	h8, err := l.RLock(context.Background(), 8)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = l.Lock(ctx, 8); close(rd) }()
	time.Sleep(20 * time.Millisecond) // the writer waits for h8
	var third atomic.Bool
	go func() {
		un, err := l.RLock(context.Background(), 8)
		if err == nil {
			third.Store(true)
			un()
		}
	}()
	stays(t, &third, "a reader passed a waiting writer")
	cancel() // the writer gives up
	<-rd
	waitFlag(t, &third, "the reader behind the writer that gave up")
	h8()
	hold()
	if n := l.Len(); n != 0 {
		t.Errorf("%d entries left", n)
	}
}
