package jobs

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newBuild(svc int64) NewBuild {
	return NewBuild{ServiceID: svc, Ref: "main", Trigger: TriggerUser, Actor: testActor, TimeoutS: 1800}
}

func (e *env) buildStatus(t *testing.T, id int64) (status, reason string) {
	t.Helper()
	if err := e.st.R.QueryRow(`SELECT status, COALESCE(reason, '') FROM builds WHERE id = ?`, id).Scan(&status, &reason); err != nil {
		t.Fatal(err)
	}
	return
}

func TestEnqueueBuildValidates(t *testing.T) {
	e := newEnv(t)
	svc := e.service(t, "a")
	ctx := context.Background()
	for name, mod := range map[string]func(*NewBuild){
		"no service":       func(n *NewBuild) { n.ServiceID = 0 },
		"no ref":           func(n *NewBuild) { n.Ref = "" },
		"short commit":     func(n *NewBuild) { n.Commit = "abc" },
		"upper commit":     func(n *NewBuild) { n.Commit = strings.Repeat("A", 40) },
		"timeout too low":  func(n *NewBuild) { n.TimeoutS = 10 },
		"unknown trigger":  func(n *NewBuild) { n.Trigger = "cron" },
		"github no repo":   func(n *NewBuild) { n.Trigger = TriggerGitHub },
		"repo not github":  func(n *NewBuild) { n.StatusRepo = "o/r" },
		"system actor":     func(n *NewBuild) { n.Actor = Actor{Kind: "system", ID: "x", Blob: "x"} },
		"timeout too high": func(n *NewBuild) { n.TimeoutS = MaxBuildTimeoutS + 1 },
	} {
		n := newBuild(svc)
		mod(&n)
		if _, err := e.js.EnqueueBuild(ctx, n); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A newer build supersedes the queued ones (in the same transaction) and flags the
// running one; each build gets the next number.
func TestEnqueueBuildSupersedes(t *testing.T) {
	e := newEnv(t)
	svc := e.service(t, "a")
	ctx := context.Background()
	first, err := e.js.EnqueueBuild(ctx, newBuild(svc))
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.js.EnqueueBuild(ctx, newBuild(svc))
	if err != nil {
		t.Fatal(err)
	}
	if first.Number != 1 || second.Number != 2 || len(second.Superseded) != 1 || second.Superseded[0] != first.JobID {
		t.Fatalf("first %+v second %+v", first, second)
	}
	if st, reason := e.buildStatus(t, first.BuildID); st != "superseded" || !strings.Contains(reason, "newer build") {
		t.Fatalf("first build %s %q", st, reason)
	}
	if e.state(t, first.JobID) != StateCancelled {
		t.Fatal("the superseded job is not cancelled")
	}
	// The second is picked (running); a third flags it.
	j, ok, err := e.js.Pick(ctx, "boot")
	if err != nil || !ok || j.ID != second.JobID {
		t.Fatalf("pick %v %v %v", j.ID, ok, err)
	}
	third, err := e.js.EnqueueBuild(ctx, newBuild(svc))
	if err != nil {
		t.Fatal(err)
	}
	if len(third.CancelRunning) != 1 || third.CancelRunning[0] != second.JobID {
		t.Fatalf("third %+v", third)
	}
	got, _ := e.js.Get(ctx, second.JobID)
	if !got.CancelRequested || got.CancelReason != ReasonSuperseded {
		t.Fatalf("running job not flagged: %+v", got)
	}
}

// A commit already built or queued is not queued again when the caller asks.
func TestEnqueueBuildSkipsASeenCommit(t *testing.T) {
	e := newEnv(t)
	svc := e.service(t, "a")
	ctx := context.Background()
	n := newBuild(svc)
	n.Commit = strings.Repeat("a", 40)
	n.SkipSeenCommit = true
	first, err := e.js.EnqueueBuild(ctx, n)
	if err != nil || first.Duplicate {
		t.Fatal(first, err)
	}
	again, err := e.js.EnqueueBuild(ctx, n)
	if err != nil || !again.Duplicate || again.BuildID != first.BuildID || again.JobID != 0 {
		t.Fatalf("%+v %v", again, err)
	}
	if st, _ := e.buildStatus(t, first.BuildID); st != "queued" {
		t.Fatalf("the first build was touched: %s", st)
	}
}

// Long jobs share one slot, enforced at pick: while a build runs, a second service's
// build and a scheduled backup stay queued (holding no worker), a deploy of a third
// service is not held back, and when the build ends the next long job starts.
func TestPickRunsOneLongJobAtATime(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b, c := e.service(t, "a"), e.service(t, "b"), e.service(t, "c")
	ba, err := e.js.EnqueueBuild(ctx, newBuild(a))
	if err != nil {
		t.Fatal(err)
	}
	bb, err := e.js.EnqueueBuild(ctx, newBuild(b))
	if err != nil {
		t.Fatal(err)
	}
	bk, _, err := e.js.EnqueueScheduledBackup(ctx, c, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	dc, err := e.js.EnqueueDeploy(ctx, deploy(c))
	if err != nil {
		t.Fatal(err)
	}
	j1, ok, _ := e.js.Pick(ctx, "boot")
	if !ok || j1.ID != ba.JobID {
		t.Fatalf("first pick %d", j1.ID)
	}
	j2, ok, _ := e.js.Pick(ctx, "boot")
	if !ok || j2.ID != dc.JobID {
		t.Fatalf("second pick should be the deploy, got %d (%s)", j2.ID, j2.Kind)
	}
	if j, ok, _ := e.js.Pick(ctx, "boot"); ok {
		t.Fatalf("a second long job (%s) started beside the build", j.Kind)
	}
	if err := e.js.Finish(ctx, j1.ID, StateSucceeded, ""); err != nil {
		t.Fatal(err)
	}
	j3, ok, _ := e.js.Pick(ctx, "boot")
	if !ok || (j3.ID != bb.JobID && j3.ID != bk) {
		t.Fatalf("the next long job did not start after the build: %+v %v", j3, ok)
	}
	if _, ok, _ := e.js.Pick(ctx, "boot"); ok {
		t.Fatal("two long jobs run at once")
	}
}

// A restore test is a long job with a lock of its own: queued by a backup that still runs,
// it starts only after that backup, and then holds up no deploy of the same service.
func TestRestoreTestWaitsForItsBackupAndLocksNoService(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.service(t, "a")
	bk, _, err := e.js.EnqueueScheduledBackup(ctx, a, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if j, ok, _ := e.js.Pick(ctx, "boot"); !ok || j.ID != bk {
		t.Fatalf("picked %d", j.ID)
	}
	p := RestoreTestPayload{Service: a, Backup: 5}
	rt, ins, err := e.js.EnqueueScheduledRestoreTest(ctx, p)
	if err != nil || !ins {
		t.Fatalf("%v %v", ins, err)
	}
	if _, ins, err := e.js.EnqueueScheduledRestoreTest(ctx, p); err != nil || ins {
		t.Fatalf("a second test of the same service was queued: %v", err)
	}
	if _, ins, err := e.js.EnqueueScheduledRestoreTest(ctx, RestoreTestPayload{Service: a + 1, Backup: 6}); err != nil || !ins {
		t.Fatalf("another service's test: %v %v", ins, err)
	}
	if yes, err := e.js.RestoreTestPending(ctx, a); err != nil || !yes {
		t.Fatalf("pending: %v %v", yes, err)
	}
	if j, ok, _ := e.js.Pick(ctx, "boot"); ok {
		t.Fatalf("%s started while the backup ran", j.Kind)
	}
	if err := e.js.Finish(ctx, bk, StateSucceeded, ""); err != nil {
		t.Fatal(err)
	}
	j, ok, _ := e.js.Pick(ctx, "boot")
	if !ok || j.ID != rt || j.LockKey != RestoreTestLockKey || j.Kind != KindRestoreTestScheduled {
		t.Fatalf("%+v %v", j, ok)
	}
	d, err := e.js.EnqueueDeploy(ctx, deploy(a))
	if err != nil {
		t.Fatal(err)
	}
	if j, ok, _ := e.js.Pick(ctx, "boot"); !ok || j.ID != d.JobID {
		t.Fatalf("a deploy waits for the restore test: %+v", j)
	}
	if j, ok, _ := e.js.Pick(ctx, "boot"); ok {
		t.Fatalf("a second restore test runs beside the first: %+v", j)
	}
	if _, _, err := e.js.EnqueueScheduledRestoreTest(ctx, RestoreTestPayload{Service: a}); err == nil {
		t.Fatal("a test of no backup was queued")
	}
}

// Nobody waits for a restore test: a running one is stopped by a restore or a build, a queued
// one starts after every other due job, and a backup leaves both alone.
func TestRestoreTestGivesWay(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a, b := e.service(t, "a"), e.service(t, "b")
	var mu sync.Mutex
	var order []string
	free := make(chan struct{})
	s, _ := start(t, e, func(ctx context.Context, j Job) error {
		mu.Lock()
		order = append(order, j.Kind)
		mu.Unlock()
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-free:
			return nil
		}
	}, nil)
	first, _, err := e.js.EnqueueScheduledRestoreTest(ctx, RestoreTestPayload{Service: a, Backup: 5})
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := e.js.EnqueueScheduledRestoreTest(ctx, RestoreTestPayload{Service: b, Backup: 6})
	if err != nil {
		t.Fatal(err)
	}
	s.OpenGate()
	waitFor(t, "the first test", func() bool { return e.state(t, first) == StateRunning })
	if _, err := s.Enqueue(ctx, NewJob{Kind: KindBackup, LockKey: LockKey(b), Actor: testActor, Payload: json.RawMessage(`{}`), TimeoutS: 60}); err != nil {
		t.Fatal(err)
	}
	if j, _ := e.js.Get(ctx, first); j.State != StateRunning || j.CancelRequested {
		t.Fatalf("a backup stopped the test: %+v", j)
	}
	restore, err := s.Enqueue(ctx, NewJob{Kind: KindRestore, LockKey: LockKey(a), Actor: testActor, Payload: json.RawMessage(`{}`), TimeoutS: 60})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the test stopped", func() bool { return e.state(t, first) == StateCancelled })
	close(free)
	waitFor(t, "the rest", func() bool { return e.state(t, second) == StateSucceeded && e.state(t, restore) == StateSucceeded })
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 4 || order[3] != KindRestoreTestScheduled {
		t.Fatalf("order %v", order)
	}
}

// When a build job ends failed or cancelled, the same transaction ends its build row.
func TestBuildBackstopEndsTheRow(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	svc := e.service(t, "a")
	q, err := e.js.EnqueueBuild(ctx, newBuild(svc))
	if err != nil {
		t.Fatal(err)
	}
	var runs atomic.Int32
	s, _ := start(t, e, func(ctx context.Context, j Job) error {
		runs.Add(1)
		return context.DeadlineExceeded
	}, nil)
	s.OpenGate()
	waitFor(t, "job end", func() bool { return e.state(t, q.JobID) == StateFailed })
	st, reason := e.buildStatus(t, q.BuildID)
	if st != "failed" || reason == "" {
		t.Fatalf("build %s %q", st, reason)
	}
	// Cancel of a queued build ends it cancelled.
	s.Pause()
	q2, err := e.js.EnqueueBuild(ctx, newBuild(svc))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(ctx, q2.JobID, "cancelled by the user"); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.buildStatus(t, q2.BuildID); st != "cancelled" {
		t.Fatalf("queued build after cancel: %s", st)
	}
	_ = time.Now
}

// The scheduler's watchdog cuts off a long job at its timeout_s and records why; the
// other kinds keep their own bounds (watchdog is 0 for them).
func TestLongJobWatchdog(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	q, err := e.js.EnqueueBuild(ctx, newBuild(e.service(t, "a")))
	if err != nil {
		t.Fatal(err)
	}
	e.exec(t, `UPDATE jobs SET timeout_s = 1 WHERE id = ?`, q.JobID)
	s, _ := start(t, e, func(ctx context.Context, j Job) error { <-ctx.Done(); return ctx.Err() }, nil)
	s.OpenGate()
	waitFor(t, "the build cut off", func() bool { j, _ := e.js.Get(ctx, q.JobID); return j.State == StateFailed })
	var msg string
	e.st.R.QueryRow(`SELECT error FROM jobs WHERE id = ?`, q.JobID).Scan(&msg)
	if !strings.Contains(msg, "time limit") {
		t.Fatalf("error %q", msg)
	}
	for kind, want := range map[string]bool{KindBuild: true, KindBackup: true, KindBackupScheduled: true, KindRestore: true, KindRestoreTest: true, KindRestoreTestScheduled: true, KindHousekeeping: true,
		KindDeploy: false, KindRestart: false, KindServiceDelete: false, KindUpdate: false, KindDomainsPause: false} {
		if got := watchdog(Job{Kind: kind, TimeoutS: 60}) > 0; got != want {
			t.Errorf("%s: watchdog %v, want %v", kind, got, want)
		}
	}
}

// A build of an upload (plan 0044) names a whole archive, has no commit and is a person's
// or a token's, never a webhook's.
func TestNewBuildUploadIsChecked(t *testing.T) {
	good := newBuild(1)
	good.Upload = &BuildUpload{ID: strings.Repeat("a", 32), SHA256: strings.Repeat("b", 64), Bytes: 1}
	if err := good.validate(); err != nil {
		t.Fatal(err)
	}
	for name, spoil := range map[string]func(*NewBuild){
		"id":       func(n *NewBuild) { n.Upload.ID = "a" },
		"checksum": func(n *NewBuild) { n.Upload.SHA256 = "" },
		"size":     func(n *NewBuild) { n.Upload.Bytes = 0 },
		"commit":   func(n *NewBuild) { n.Commit = strings.Repeat("c", 40) },
		"webhook":  func(n *NewBuild) { n.Trigger = TriggerWebhook },
	} {
		n := good
		u := *good.Upload
		n.Upload = &u
		spoil(&n)
		if err := n.validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
