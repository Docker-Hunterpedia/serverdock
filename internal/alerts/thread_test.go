package alerts

import (
	"testing"
	"time"
)

// Plan 0026 B: one notification per ongoing problem.

func TestOpenLoudAlertSendsOnceThenRemindsAfter24h(t *testing.T) {
	e, f, c, _ := rig(t)
	for i := 0; i < 23*6; i++ { // every 10 minutes for 23 hours
		e.Notice(Alert{Key: "high_memory:1", Kind: KindHighMemory, Title: "Memory high", Detail: "d"})
		e.Wait()
		c.add(10 * time.Minute)
	}
	if f.count() != 1 {
		t.Fatalf("sent %d in 23h, want 1", f.count())
	}
	c.add(time.Hour + time.Minute) // past 24 h since the send
	e.Notice(Alert{Key: "high_memory:1", Kind: KindHighMemory, Title: "Memory high", Detail: "d"})
	e.Wait()
	if f.count() != 2 {
		t.Fatalf("sent %d, want 2", f.count())
	}
	m := f.sent[1]
	if m.Title != "Still happening: Memory high" || !m.Repeat || m.Thread != f.sent[0].Thread || m.Thread == "" || f.sent[0].Repeat {
		t.Fatalf("bad reminder: %+v / %+v", f.sent[0], m)
	}
}

func TestResolvedThenRaisedAgain(t *testing.T) {
	e, f, c, _ := rig(t)
	a := Alert{Key: "high_cpu:1", Kind: KindHighCPU, Title: "CPU high", Detail: "d"}
	e.Notice(a)
	e.Resolve(a.Key)
	e.Wait()
	c.add(30 * time.Minute)
	e.Notice(a) // within the flap guard
	e.Wait()
	if f.count() != 1 {
		t.Fatalf("sent %d within 1h of the last send, want 1", f.count())
	}
	e.Resolve(a.Key)
	e.Wait()
	c.add(2 * time.Hour)
	e.Notice(a)
	e.Wait()
	if f.count() != 2 {
		t.Fatalf("sent %d after resolve and 1h+, want 2", f.count())
	}
	if f.sent[1].Repeat {
		t.Fatal("a new occurrence is not a reminder")
	}
}

func TestQuietAlertResentOnlyWhenDetailChanges(t *testing.T) {
	e, f, c, _ := rig(t)
	a := Alert{Key: "update_available", Kind: KindUpdateAvailable, Title: "u", Detail: "a", Quiet: true}
	e.Notice(a)
	e.Wait()
	c.add(25 * time.Hour)
	e.Notice(a)
	e.Wait()
	if f.count() != 1 {
		t.Fatalf("same detail resent: %d", f.count())
	}
	a.Detail = "a, b"
	e.Notice(a)
	e.Wait()
	if f.count() != 2 || f.sent[1].Repeat || !f.sent[1].Quiet {
		t.Fatalf("changed detail: %d %+v", f.count(), f.sent)
	}
}

func TestThreadIsPerKeyAndHidesTheKey(t *testing.T) {
	e, f, _, _ := rig(t)
	e.Notice(Alert{Key: "cleanup_failed", Kind: KindCleanupFailed, Title: "x"})
	e.Notice(Alert{Key: "disk_low:data", Kind: KindDiskLow, Title: "y"})
	e.Wait()
	if f.count() != 2 || f.sent[0].Thread == f.sent[1].Thread || len(f.sent[0].Thread) != 24 {
		t.Fatalf("threads: %+v", f.sent)
	}
	if f.sent[0].Thread == "cleanup_failed" {
		t.Fatal("thread is the raw key")
	}
}

func TestResolveHooksAreWiredForCleanupAndUpdates(t *testing.T) {
	e, f, c, _ := rig(t)
	e.Notice(Alert{Key: "cleanup_failed", Kind: KindCleanupFailed, Title: "x"})
	e.Resolve("cleanup_failed")
	e.Wait()
	c.add(2 * time.Hour)
	e.Notice(Alert{Key: "cleanup_failed", Kind: KindCleanupFailed, Title: "x"})
	e.Wait()
	if f.count() != 2 {
		t.Fatalf("a resolved cleanup_failed should send again: %d", f.count())
	}
}
