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

func TestResolvedCleanupFailedIsSentAgainWhenItRecurs(t *testing.T) {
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

// A send that failed is retried by the next occurrence, also after a resolve.
func TestFailedSendIsRetriedByTheNextOccurrence(t *testing.T) {
	e, f, c, _ := rig(t)
	a := Alert{Key: "high_cpu:1", Kind: KindHighCPU, Title: "CPU high", Detail: "d"}
	e.Notice(a)
	e.Resolve(a.Key)
	e.Wait()
	c.add(2 * time.Hour)
	f.fail = true
	e.Notice(a) // new occurrence; delivery fails
	e.Wait()
	if f.count() != 1 {
		t.Fatalf("sent %d", f.count())
	}
	f.fail = false
	c.add(2 * time.Hour)
	e.Notice(a) // still open, never told: sent now
	e.Wait()
	if f.count() != 2 {
		t.Fatalf("a failed send was not retried: %d", f.count())
	}
	c.add(2 * time.Hour)
	e.Notice(a) // delivered: told
	e.Wait()
	if f.count() != 2 {
		t.Fatalf("resent after delivery: %d", f.count())
	}
}

func TestQuietChangedDetailWhoseSendFailedIsRetried(t *testing.T) {
	e, f, c, _ := rig(t)
	a := Alert{Key: "update_available", Kind: KindUpdateAvailable, Title: "u", Detail: "a", Quiet: true}
	e.Notice(a)
	e.Wait()
	c.add(2 * time.Hour)
	f.fail = true
	a.Detail = "a, b"
	e.Notice(a)
	e.Wait()
	f.fail = false
	c.add(2 * time.Hour)
	e.Notice(a) // same detail as the failed one: the failed one never reached anyone
	e.Wait()
	if f.count() != 2 || f.sent[1].Text != "a, b" {
		t.Fatalf("%d %+v", f.count(), f.sent)
	}
}

// Two different failed pushes hours apart both send: each is a new event.
func TestEventAlertsSendEveryNewDetail(t *testing.T) {
	e, f, c, st := rig(t)
	seedService(t, st)
	e.DeployFinished(1, 2, "failed", "build", "x", true)
	e.Wait()
	c.add(4 * time.Hour)
	e.DeployFinished(1, 3, "failed", "build", "x", true)
	e.Wait()
	if f.count() != 2 {
		t.Fatalf("sent %d, want 2", f.count())
	}
	c.add(10 * time.Minute)
	e.DeployFinished(1, 4, "failed", "build", "x", true) // another deploy: not a repeat
	e.Wait()
	if f.count() != 3 {
		t.Fatalf("a second failed deploy within the hour: sent %d, want 3", f.count())
	}
	e.BackupFinished(1, true, true, 0)
	e.Wait()
	c.add(3 * time.Hour)
	e.BackupFinished(1, true, true, 0)
	e.Wait()
	if f.count() != 5 {
		t.Fatalf("two failed backups: %d", f.count())
	}
}

// A daily check that raises slightly early still reminds.
func TestReminderHasSlack(t *testing.T) {
	e, f, c, _ := rig(t)
	a := Alert{Key: "disk_low:data", Kind: KindDiskLow, Title: "Disk low", Detail: "d"}
	e.Notice(a)
	e.Wait()
	c.add(23*time.Hour + 59*time.Minute)
	e.Notice(a)
	e.Wait()
	if f.count() != 2 || !f.sent[1].Repeat {
		t.Fatalf("%d", f.count())
	}
}

func TestThreadIsPerInstall(t *testing.T) {
	e, f, _, _ := rig(t)
	e.Install = "aaaa"
	e.Notice(Alert{Key: "disk_low:data", Kind: KindDiskLow, Title: "x"})
	e.Wait()
	e2, f2, _, _ := rig(t)
	e2.Install = "bbbb"
	e2.Notice(Alert{Key: "disk_low:data", Kind: KindDiskLow, Title: "x"})
	e2.Wait()
	if f.sent[0].Thread == "" || f.sent[0].Thread == f2.sent[0].Thread {
		t.Fatalf("%q %q", f.sent[0].Thread, f2.sent[0].Thread)
	}
}
