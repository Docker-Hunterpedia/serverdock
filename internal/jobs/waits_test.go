package jobs

import (
	"context"
	"errors"
	"strconv"
	"testing"
)

// waits is a chain: db, then web which names it, then app which names web, and other, which
// names nobody.
type waits struct {
	*env
	db, web, app, other   Enqueued
	sdb, sweb, sapp, soth int64
}

func newWaits(t *testing.T) *waits {
	t.Helper()
	w := &waits{env: newEnv(t)}
	w.sdb, w.sweb, w.sapp, w.soth = w.service(t, "db"), w.service(t, "web"), w.service(t, "app"), w.service(t, "other")
	w.db = w.queue(t, w.sdb)
	w.web = w.queue(t, w.sweb, w.db.JobID)
	w.app = w.queue(t, w.sapp, w.web.JobID)
	w.other = w.queue(t, w.soth)
	return w
}

func (w *waits) queue(t *testing.T, svc int64, after ...int64) Enqueued {
	t.Helper()
	n := deploy(svc)
	n.After = after
	out, err := w.js.EnqueueDeploy(context.Background(), n)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// picked is what the two workers would get now.
func (w *waits) picked(t *testing.T) []int64 {
	t.Helper()
	var ids []int64
	for {
		j, ok, err := w.js.Pick(context.Background(), "boot")
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return ids
		}
		ids = append(ids, j.ID)
	}
}

func (w *waits) deployEnd(t *testing.T, id int64) (s string) {
	t.Helper()
	if err := w.st.R.QueryRow(`SELECT status || ': ' || COALESCE(reason, '') FROM deploys WHERE id = ?`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func (w *waits) waitsOf(t *testing.T, job int64) (s string) {
	t.Helper()
	if err := w.st.R.QueryRow(`SELECT COALESCE(group_concat(after_job_id), '') FROM job_waits WHERE job_id = ?`, job).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func same(a []int64, b ...int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestAJobStartsAfterTheOneItWaitsFor(t *testing.T) {
	w := newWaits(t)
	ctx := context.Background()
	if got := w.picked(t); !same(got, w.db.JobID, w.other.JobID) {
		t.Fatal(got)
	}
	// An unrelated service that fails stops nothing.
	if err := w.js.Finish(ctx, w.other.JobID, StateFailed, "no"); err != nil {
		t.Fatal(err)
	}
	if got := w.state(t, w.web.JobID); got != StateQueued {
		t.Fatal(got)
	}
	if err := w.js.Finish(ctx, w.db.JobID, StateSucceeded, ""); err != nil {
		t.Fatal(err)
	}
	if got := w.picked(t); !same(got, w.web.JobID) {
		t.Fatal(got)
	}
}

func TestAnEndWithoutSuccessEndsTheFollowers(t *testing.T) {
	for name, end := range map[string]func(*waits) error{
		"failed": func(w *waits) error {
			w.js.Pick(context.Background(), "boot")
			return w.js.Finish(context.Background(), w.db.JobID, StateFailed, "no image")
		},
		"cancelled while queued": func(w *waits) error { _, err := w.js.cancel(context.Background(), w.db.JobID, "asked"); return err },
		"its service deleted": func(w *waits) error {
			_, err := w.js.EnqueueDelete(context.Background(), NewDelete{ServiceID: w.sdb, Target: "p/db", Actor: testActor})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWaits(t)
			if err := end(w); err != nil {
				t.Fatal(err)
			}
			for job, dep := range map[int64]int64{w.web.JobID: w.web.DeployID, w.app.JobID: w.app.DeployID} {
				if got := w.state(t, job); got != StateCancelled {
					t.Errorf("job %d: %s", job, got)
				}
				want := "cancelled: not started: p/db did not succeed"
				if job == w.app.JobID {
					want = "cancelled: not started: p/web did not succeed"
				}
				if got := w.deployEnd(t, dep); got != want {
					t.Errorf("deploy %d: %q", dep, got)
				}
			}
			if got := w.state(t, w.other.JobID); got != StateQueued {
				t.Error("an unrelated job ended:", got)
			}
		})
	}
}

func TestANewerDeployTakesOverTheFollowers(t *testing.T) {
	for name, running := range map[string]bool{"a queued one": false, "a running one": true} {
		t.Run(name, func(t *testing.T) {
			w := newWaits(t)
			ctx := context.Background()
			if running {
				w.picked(t)
			}
			newer := w.queue(t, w.sdb)
			if running { // the superseded one ends, and has no follower left
				if err := w.js.Finish(ctx, w.db.JobID, StateCancelled, "superseded"); err != nil {
					t.Fatal(err)
				}
			}
			if got := w.state(t, w.web.JobID); got != StateQueued {
				t.Fatal(got)
			}
			if got, want := w.waitsOf(t, w.web.JobID), itoa(newer.JobID); got != want {
				t.Fatalf("web waits for %s, want %s", got, want)
			}
		})
	}
}

func TestQueuingBehindAJobThatEnded(t *testing.T) {
	w := newWaits(t)
	ctx := context.Background()
	w.picked(t)
	newer := w.queue(t, w.sdb)
	// Behind a replaced one: the service's newest deploy.
	if err := w.js.Finish(ctx, w.db.JobID, StateCancelled, "superseded"); err != nil {
		t.Fatal(err)
	}
	s := w.service(t, "late")
	late := w.queue(t, s, w.db.JobID)
	if got := w.waitsOf(t, late.JobID); got != itoa(newer.JobID) {
		t.Fatal(got)
	}
	// Behind one that succeeded: no wait.
	if err := w.js.Finish(ctx, w.other.JobID, StateSucceeded, ""); err != nil {
		t.Fatal(err)
	}
	if got := w.waitsOf(t, w.queue(t, w.service(t, "free"), w.other.JobID).JobID); got != "" {
		t.Fatal(got)
	}
	// Behind one that failed before the follower was queued: nothing is queued.
	if _, err := w.js.cancel(ctx, newer.JobID, "asked"); err != nil {
		t.Fatal(err)
	}
	n := deploy(w.service(t, "never"))
	n.After = []int64{newer.JobID}
	_, err := w.js.EnqueueDeploy(ctx, n)
	var ns *NotStarted
	if !errors.As(err, &ns) || ns.Ref != "p/db" || err.Error() != "not started: p/db did not succeed" {
		t.Fatal(err)
	}
	var rows int
	if err := w.st.R.QueryRow(`SELECT count(*) FROM deploys WHERE service_id = ?`, n.ServiceID).Scan(&rows); err != nil || rows != 0 {
		t.Fatal(rows, err)
	}
}

// A data deploy neither replaces a deploy nor takes its followers.
func TestADataDeployTakesNoFollowers(t *testing.T) {
	w := newWaits(t)
	ctx := context.Background()
	s := w.service(t, "data")
	sw, err := w.js.EnqueueDataDeploy(ctx, NewDataDeploy{ServiceID: s, Actor: testActor, Snapshot: []byte(`{"strategy":"stop_first","switch":{}}`)})
	if err != nil {
		t.Fatal(err)
	}
	if got := w.waitsOf(t, w.web.JobID); got != itoa(w.db.JobID) {
		t.Fatal(got)
	}
	f := w.queue(t, w.service(t, "behind"), sw.JobID)
	if got := w.waitsOf(t, f.JobID); got != itoa(sw.JobID) {
		t.Fatal(got)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// A new file turns a dependency round: the queued follower must not end up waiting for a
// deploy that waits for it. The newer file wins.
func TestASupersedeNeverClosesACircle(t *testing.T) {
	for name, chain := range map[string]bool{"two services": false, "three services": true} {
		t.Run(name, func(t *testing.T) {
			w := newWaits(t) // db <- web <- app
			ctx := context.Background()
			behind := w.web.JobID
			if chain {
				behind = w.app.JobID // db now names app, which waits for web, which waits for db
			}
			newer := w.queue(t, w.sdb, behind)
			if got := w.waitsOf(t, w.web.JobID); got != "" {
				t.Fatalf("web still waits for %s", got)
			}
			var order []int64
			for i := 0; i < 6; i++ {
				got := w.picked(t)
				for _, id := range got {
					order = append(order, id)
					if err := w.js.Finish(ctx, id, StateSucceeded, ""); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, id := range []int64{w.web.JobID, w.app.JobID, newer.JobID} {
				if got := w.state(t, id); got != StateSucceeded {
					t.Errorf("job %d: %s (ran %v)", id, got, order)
				}
			}
		})
	}
}

// While a replaced job still runs, a follower of it stands for the newer deploy at once.
func TestQueuingBehindAJobThatIsBeingReplaced(t *testing.T) {
	w := newWaits(t)
	ctx := context.Background()
	w.picked(t)
	newer := w.queue(t, w.sdb)
	late := w.queue(t, w.service(t, "late"), w.db.JobID)
	if got := w.waitsOf(t, late.JobID); got != itoa(newer.JobID) {
		t.Fatalf("late waits for %s, want %d", got, newer.JobID)
	}
	if err := w.js.Finish(ctx, w.db.JobID, StateCancelled, ReasonSuperseded); err != nil {
		t.Fatal(err)
	}
	if got := w.state(t, late.JobID); got != StateQueued {
		t.Fatal(got)
	}
}

// Two applies that overlap and name each other the other way round: the order that once left
// two deploys waiting for each other.
func TestOverlappingAppliesDoNotWaitForEachOther(t *testing.T) {
	w := &waits{env: newEnv(t)}
	ctx := context.Background()
	a, b := w.service(t, "a"), w.service(t, "b")
	b1 := w.queue(t, b)
	a2 := w.queue(t, a)
	a1 := w.queue(t, a, b1.JobID)
	b2 := w.queue(t, b, a2.JobID)
	for range 4 {
		for _, id := range w.picked(t) {
			if err := w.js.Finish(ctx, id, StateSucceeded, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, id := range []int64{a1.JobID, b2.JobID} {
		if got := w.state(t, id); got != StateSucceeded {
			t.Errorf("job %d: %s", id, got)
		}
	}
}
