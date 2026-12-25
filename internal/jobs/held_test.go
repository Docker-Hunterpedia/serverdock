package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// adoptionRig is an adoption made by hand: two services, its job adopt running.
type adoptionRig struct {
	*env
	id, job, web, db, other int64
}

func newAdoption(t *testing.T, state string) *adoptionRig {
	t.Helper()
	r := &adoptionRig{env: newEnv(t)}
	r.web, r.db, r.other = r.service(t, "web"), r.service(t, "db"), r.service(t, "other")
	var err error
	r.job, err = r.js.Enqueue(context.Background(), NewJob{Kind: KindAdopt, LockKey: AdoptLockKey, Actor: testActor, Payload: json.RawMessage(`{}`), TimeoutS: 60})
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.st.W.Exec(`INSERT INTO adoptions(project_id, project_name, source_name, digest, choices_json, state, job_id, created_at) VALUES (1, 'p', 'shop', 'd', '{}', ?, ?, 'x')`, state, r.job)
	if err != nil {
		t.Fatal(err)
	}
	r.id, _ = res.LastInsertId()
	for i, svc := range []int64{r.web, r.db} {
		r.exec(t, `INSERT INTO adoption_containers(adoption_id, container_id, container_name, created, started_at, position, service_id, image_id, image_digest, was_running, restart_name)
			VALUES (?, ?, 'c', 'x', 'x', ?, ?, 'i', 'd', 1, 'always')`, r.id, strings.Repeat(string(rune('a'+i)), 64), i, svc)
	}
	return r
}

func (r *adoptionRig) run(t *testing.T) Job {
	t.Helper()
	j, ok, err := r.js.Pick(context.Background(), "boot")
	if err != nil || !ok {
		t.Fatal("nothing to run", err)
	}
	return j
}

// adoption returns its state and its job's kind, state and actor.
func (r *adoptionRig) adoption(t *testing.T) (state, job string) {
	t.Helper()
	if err := r.st.R.QueryRow(`SELECT a.state, COALESCE(j.kind || ' ' || j.state || ' ' || j.actor_kind, '') FROM adoptions a LEFT JOIN jobs j ON j.id = a.job_id WHERE a.id = ?`, r.id).Scan(&state, &job); err != nil {
		t.Fatal(err)
	}
	return state, job
}

// step queues a deploy as the adoption does, and sets step_job_id.
func (r *adoptionRig) step(t *testing.T, svc int64) Enqueued {
	t.Helper()
	n := deploy(svc)
	n.Adoption = r.id
	out, err := r.js.EnqueueDeploy(context.Background(), n)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestHeld(t *testing.T) {
	ctx := context.Background()
	for _, state := range []string{AdoptionQueued, AdoptionCreating, AdoptionStopping, AdoptionCopying, AdoptionStarting, AdoptionReturning, AdoptionReturned, AdoptionAttention, AdoptionAdopted, AdoptionClosed} {
		t.Run(state, func(t *testing.T) {
			r := newAdoption(t, state)
			held := state != AdoptionAdopted && state != AdoptionClosed
			err := Held(ctx, r.st.R, r.web, 0)
			if errors.Is(err, ErrHeld) != held || !held && err != nil {
				t.Fatal(err)
			}
			if err := Held(ctx, r.st.R, r.web, r.job); err != nil {
				t.Error("its own job:", err)
			}
			if err := Held(ctx, r.st.R, r.other, 0); err != nil {
				t.Error("another app:", err)
			}
			// Queuing: everything is refused while held; a returned app can be deleted.
			_, derr := r.js.EnqueueDeploy(ctx, deploy(r.web))
			_, jerr := r.js.Enqueue(ctx, job(LockKey(r.web)))
			_, berr := r.js.EnqueueBuild(ctx, NewBuild{ServiceID: r.db, Actor: testActor})
			_, ins, serr := r.js.EnqueueScheduledBackup(ctx, r.db, time.Now())
			_, vins, verr := r.js.EnqueueScheduledVolumeBackup(ctx, r.db, "data", time.Now())
			for what, err := range map[string]error{"deploy": derr, "restart": jerr} {
				if errors.Is(err, ErrHeld) != held {
					t.Errorf("%s: %v", what, err)
				}
			}
			if held && berr == nil {
				t.Error("a build was queued")
			}
			if serr != nil || verr != nil || held && (ins || vins) {
				t.Error("scheduled:", ins, vins, serr, verr)
			}
			_, xerr := r.js.EnqueueDelete(ctx, NewDelete{ServiceID: r.db, Target: "p/db", Actor: testActor})
			if errors.Is(xerr, ErrHeld) != (held && state != AdoptionReturned) {
				t.Errorf("delete: %v", xerr)
			}
		})
	}
}

// A job of a held service is not started; the step deploy is, before anything else.
func TestPickAndTheStepDeploy(t *testing.T) {
	r := newAdoption(t, AdoptionQueued)
	ctx := context.Background()
	r.run(t) // the job adopt
	r.exec(t, `UPDATE adoptions SET state = 'starting' WHERE id = ?`, r.id)
	early, err := r.js.EnqueueDeploy(ctx, deploy(r.other))
	if err != nil {
		t.Fatal(err)
	}
	first := r.step(t, r.web)
	if j := r.run(t); j.ID != first.JobID {
		t.Fatalf("ran %d, not the step deploy (%d, other %d)", j.ID, first.JobID, early.JobID)
	}
	if err := Held(ctx, r.st.R, r.web, first.JobID); err != nil {
		t.Fatal(err)
	}
	// Once the adoption waits for another one, a queued deploy of the first is not picked.
	second := r.step(t, r.db)
	if err := Held(ctx, r.st.R, r.web, first.JobID); !errors.Is(err, ErrHeld) {
		t.Fatal("an earlier step is still let through")
	}
	r.exec(t, `UPDATE jobs SET state = 'queued' WHERE id = ?`, first.JobID)
	if j := r.run(t); j.ID != second.JobID {
		t.Fatal("ran", j.ID)
	}
}

// However the job adopt ends in a working state, a return is queued.
func TestAdoptEndingAlwaysQueuesAReturn(t *testing.T) {
	ctx := context.Background()
	for name, end := range map[string]func(*adoptionRig) error{
		"an error": func(r *adoptionRig) error { r.run(t); return r.js.Finish(ctx, r.job, StateFailed, "boom") },
		"cancelled": func(r *adoptionRig) error {
			r.run(t)
			return r.js.Finish(ctx, r.job, StateCancelled, "the outage limit")
		},
		"deferred":      func(r *adoptionRig) error { r.run(t); return r.js.Finish(ctx, r.job, StateDeferred, "later") },
		"ended as done": func(r *adoptionRig) error { r.run(t); return r.js.Finish(ctx, r.job, StateSucceeded, "") },
		"cancel while queued": func(r *adoptionRig) error {
			_, err := r.js.cancel(ctx, r.job, "asked")
			return err
		},
		"the session revoked": func(r *adoptionRig) error {
			return r.st.WriteTx(ctx, func(tx *sql.Tx) error {
				_, _, err := r.js.CancelSessionJobsTx(ctx, tx, []string{"sess1"}, "revoked")
				return err
			})
		},
		"the next start": func(r *adoptionRig) error {
			r.run(t)
			r.exec(t, `UPDATE jobs SET state = 'failed' WHERE id = ?`, r.job) // the boot pass's own write
			return r.st.WriteTx(ctx, func(tx *sql.Tx) error { return ReturnWorkingTx(ctx, tx, time.Now()) })
		},
		"the next start, still queued": func(r *adoptionRig) error {
			return r.st.WriteTx(ctx, func(tx *sql.Tx) error { return ReturnWorkingTx(ctx, tx, time.Now()) })
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAdoption(t, AdoptionCopying)
			if err := end(r); err != nil {
				t.Fatal(err)
			}
			if state, job := r.adoption(t); state != AdoptionReturning || job != "adopt_return queued system" {
				t.Fatal(state, "/", job)
			}
			if got := r.state(t, r.job); got == StateQueued {
				t.Error("the job adopt is still queued")
			}
			// Again changes nothing.
			if err := r.st.WriteTx(ctx, func(tx *sql.Tx) error { return ReturnWorkingTx(ctx, tx, time.Now()) }); err != nil {
				t.Fatal(err)
			}
			var n int
			if err := r.st.R.QueryRow(`SELECT count(*) FROM jobs WHERE kind = 'adopt_return'`).Scan(&n); err != nil || n != 1 {
				t.Fatal(n, err)
			}
		})
	}
}

// After a hard kill the adoption has no reason: the next start writes one, and keeps one
// that is there.
func TestReturnWorkingSaysTheRestart(t *testing.T) {
	ctx := context.Background()
	for had, want := range map[string]string{"": "ServerDock was restarted", "boom": "boom"} {
		r := newAdoption(t, AdoptionCopying)
		r.exec(t, `UPDATE adoptions SET reason = nullif(?, '')`, had)
		if err := r.st.WriteTx(ctx, func(tx *sql.Tx) error { return ReturnWorkingTx(ctx, tx, time.Now()) }); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := r.st.R.QueryRow(`SELECT reason FROM adoptions`).Scan(&got); err != nil || got != want {
			t.Errorf("%q: %q %v", had, got, err)
		}
	}
}

// A return cancels the queued deploys of every service of the adoption and flags the running.
func TestAReturnWhileDeploysAreUnderWay(t *testing.T) {
	r := newAdoption(t, AdoptionQueued)
	ctx := context.Background()
	r.run(t)
	r.exec(t, `UPDATE adoptions SET state = 'starting' WHERE id = ?`, r.id)
	running := r.step(t, r.web)
	r.run(t)
	queued := r.step(t, r.db)
	var flagged []int64
	if err := r.st.WriteTx(ctx, func(tx *sql.Tx) (err error) {
		flagged, err = ReturnTx(ctx, tx, r.id, Actor{}, time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !same(flagged, r.job, running.JobID) {
		t.Fatal(flagged)
	}
	if got := r.state(t, queued.JobID); got != StateCancelled {
		t.Fatal(got)
	}
	var step sql.NullInt64
	if err := r.st.R.QueryRow(`SELECT step_job_id FROM adoptions`).Scan(&step); err != nil || step.Valid {
		t.Fatal(step, err)
	}
	// A step queued too late is refused.
	n := deploy(r.db)
	n.Adoption = r.id
	if _, err := r.js.EnqueueDeploy(ctx, n); !errors.Is(err, ErrHeld) {
		t.Fatal(err)
	}
}

func TestAReturnThatDoesNotSucceed(t *testing.T) {
	ctx := context.Background()
	person := func(t *testing.T) *adoptionRig {
		r := newAdoption(t, AdoptionAdopted)
		r.exec(t, `UPDATE jobs SET state = 'succeeded' WHERE id = ?`, r.job)
		if err := r.st.WriteTx(ctx, func(tx *sql.Tx) error { _, err := ReturnTx(ctx, tx, r.id, testActor, time.Now()); return err }); err != nil {
			t.Fatal(err)
		}
		return r
	}
	returnJob := func(t *testing.T, r *adoptionRig) (id int64) {
		if err := r.st.R.QueryRow(`SELECT job_id FROM adoptions`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	t.Run("cancelled before it ran", func(t *testing.T) {
		r := person(t)
		if _, err := r.js.cancel(ctx, returnJob(t, r), "revoked"); err != nil {
			t.Fatal(err)
		}
		if state, _ := r.adoption(t); state != AdoptionAdopted {
			t.Fatal(state)
		}
	})
	t.Run("a retry is the system's and cannot be cancelled", func(t *testing.T) {
		r := person(t)
		id := returnJob(t, r)
		r.run(t)
		if _, err := r.js.cancel(ctx, id, "no"); !errors.Is(err, ErrNotCancellable) {
			t.Fatal("running:", err)
		}
		if ok, err := r.js.Requeue(ctx, id, 0, "busy"); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if _, job := r.adoption(t); job != "adopt_return queued system" {
			t.Fatal(job)
		}
		if _, err := r.js.cancel(ctx, id, "no"); !errors.Is(err, ErrNotCancellable) {
			t.Fatal("queued again:", err)
		}
		if err := r.st.WriteTx(ctx, func(tx *sql.Tx) error {
			_, _, err := r.js.CancelSessionJobsTx(ctx, tx, []string{"sess1"}, "revoked")
			return err
		}); err != nil {
			t.Fatal("revoking a session:", err)
		}
	})
	// A return that ends as done and set no state must not leave the services held by a job
	// that is over.
	t.Run("done with no state set", func(t *testing.T) {
		r := person(t)
		id := returnJob(t, r)
		r.run(t)
		if err := r.js.Finish(ctx, id, StateSucceeded, ""); err != nil {
			t.Fatal(err)
		}
		if state, _ := r.adoption(t); state != AdoptionAttention {
			t.Fatal(state)
		}
	})
	t.Run("failed", func(t *testing.T) {
		r := person(t)
		id := returnJob(t, r)
		r.run(t)
		if err := r.js.Finish(ctx, id, StateFailed, "no"); err != nil {
			t.Fatal(err)
		}
		if state, _ := r.adoption(t); state != AdoptionAttention {
			t.Fatal(state)
		}
		var ended sql.NullString
		if err := r.st.R.QueryRow(`SELECT finished_at FROM adoptions`).Scan(&ended); err != nil || !ended.Valid {
			t.Fatal("attention has no end time", err)
		}
		// The next start leaves attention alone.
		if err := r.st.WriteTx(ctx, func(tx *sql.Tx) error { return ReturnWorkingTx(ctx, tx, time.Now()) }); err != nil {
			t.Fatal(err)
		}
		if state, _ := r.adoption(t); state != AdoptionAttention || !errors.Is(Held(ctx, r.st.R, r.web, 0), ErrHeld) {
			t.Fatal(state)
		}
	})
}

// The queued scheduled backups of the services stay: Pick refuses them while the service is
// held, and a return that is cancelled leaves the schedule as it was.
func TestAReturnLeavesScheduledBackupsQueued(t *testing.T) {
	ctx := context.Background()
	r := newAdoption(t, AdoptionAdopted)
	r.exec(t, `UPDATE jobs SET state = 'succeeded' WHERE id = ?`, r.job)
	var ids []int64
	for _, kind := range []string{KindBackupScheduled, KindVolumeBackupScheduled} {
		id, err := r.js.Enqueue(ctx, NewJob{Kind: KindRestart, LockKey: LockKey(r.web), Actor: testActor, Payload: json.RawMessage(`{}`), TimeoutS: 60})
		if err != nil {
			t.Fatal(err)
		}
		r.exec(t, `UPDATE jobs SET kind = ?, run_after = '2099-01-01T00:00:00Z' WHERE id = ?`, kind, id)
		ids = append(ids, id)
	}
	if err := r.st.WriteTx(ctx, func(tx *sql.Tx) error { _, err := ReturnTx(ctx, tx, r.id, testActor, time.Now()); return err }); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if got := r.state(t, id); got != StateQueued {
			t.Errorf("job %d: %s", id, got)
		}
	}
}

func TestAReturnRunsFirst(t *testing.T) {
	r := newAdoption(t, AdoptionCopying)
	ctx := context.Background()
	if _, err := r.js.EnqueueDeploy(ctx, deploy(r.other)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.js.cancel(ctx, r.job, "asked"); err != nil {
		t.Fatal(err)
	}
	if j := r.run(t); j.Kind != KindAdoptReturn {
		t.Fatal(j.Kind)
	}
}

// A step deploy that still runs when the job adopt ends is cancelled, and the return runs.
func TestTheEndOfAdoptCancelsItsRunningDeploy(t *testing.T) {
	r := newAdoption(t, AdoptionQueued)
	r.exec(t, `UPDATE adoptions SET state = 'starting' WHERE id = ?`, r.id)
	deployRuns, fail := make(chan struct{}), make(chan struct{})
	var cancelled, returned atomic.Bool
	s, stop := start(t, r.env, func(ctx context.Context, j Job) error {
		switch j.Kind {
		case KindAdopt:
			<-fail
			return errors.New("boom")
		case KindAdoptReturn:
			returned.Store(true)
			return nil
		}
		close(deployRuns)
		<-ctx.Done()
		cancelled.Store(true)
		return ctx.Err()
	}, nil)
	defer stop()
	r.step(t, r.web)
	s.OpenGate()
	s.Notify()
	<-deployRuns
	close(fail)
	waitFor(t, "the cancel and the return", func() bool { return cancelled.Load() && returned.Load() })
}

// SHOULD 4: the end of an adoption's job is what starts the way back, so a failing write is
// tried again until it holds.
func TestAdoptEndIsWrittenInTheEnd(t *testing.T) {
	r := newAdoption(t, AdoptionCopying)
	r.exec(t, `CREATE TRIGGER no_end BEFORE UPDATE OF state ON jobs WHEN new.state = 'failed' BEGIN SELECT RAISE(ABORT, 'disk'); END`)
	sched, err := NewScheduler(Config{Store: r.js, Run: func(_ context.Context, j Job) error {
		if j.Kind == KindAdopt {
			return errors.New("boom")
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { sched.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	sched.OpenGate()
	time.Sleep(500 * time.Millisecond)
	if got := r.state(t, r.job); got != StateRunning {
		t.Fatalf("job %s", got)
	}
	r.exec(t, `DROP TRIGGER no_end`)
	deadline := time.Now().Add(15 * time.Second)
	for r.state(t, r.job) == StateRunning && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if state, job := r.adoption(t); r.state(t, r.job) != StateFailed || state == AdoptionCopying {
		t.Errorf("job %s, adoption %s, %s", r.state(t, r.job), state, job)
	}
}

// SHOULD 6: whatever leaves an adoption to a person records its alert, once: a return that
// panicked as much as one that failed, and a second time changes nothing.
func TestAttentionRecordsOneAlert(t *testing.T) {
	ctx := context.Background()
	r := newAdoption(t, AdoptionCopying)
	alerts := func() (n, unsent int) {
		if err := r.st.R.QueryRow(`SELECT count(*), count(*) FILTER (WHERE send_state IS NULL) FROM alerts WHERE key = ?`, AdoptionAlertKey(r.id)).Scan(&n, &unsent); err != nil {
			t.Fatal(err)
		}
		return n, unsent
	}
	sched, err := NewScheduler(Config{Store: r.js, Run: func(context.Context, Job) error { panic("boom") }})
	if err != nil {
		t.Fatal(err)
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { sched.Run(run); close(done) }()
	defer func() { cancel(); <-done }()
	sched.OpenGate()
	deadline := time.Now().Add(15 * time.Second)
	for state := ""; state != AdoptionAttention; state, _ = r.adoption(t) {
		if time.Now().After(deadline) {
			t.Fatal("still", state)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n, unsent := alerts(); n != 1 || unsent != 1 {
		t.Fatal(n, unsent)
	}
	r.exec(t, `UPDATE alerts SET send_state = 'sent'`)
	if err := r.st.WriteTx(ctx, func(tx *sql.Tx) error { return RecordAttentionTx(ctx, tx, r.id, time.Now()) }); err != nil {
		t.Fatal(err)
	}
	if n, unsent := alerts(); n != 1 || unsent != 0 {
		t.Error("a second alert was recorded", n, unsent)
	}
}

// The end of an adoption's job that could be written only later still cancels the step deploy
// that the way back flagged.
func TestAdoptLateEndStillCancelsTheStep(t *testing.T) {
	r := newAdoption(t, AdoptionStarting)
	r.exec(t, `CREATE TRIGGER no_end BEFORE UPDATE OF state ON jobs WHEN new.state = 'failed' BEGIN SELECT RAISE(ABORT, 'disk'); END`)
	running, cancelled, fail := make(chan struct{}), make(chan struct{}), make(chan struct{})
	sched, err := NewScheduler(Config{Store: r.js, Run: func(ctx context.Context, j Job) error {
		switch j.Kind {
		case KindAdopt:
			<-fail
			return errors.New("boom")
		case KindDeploy:
			close(running)
			<-ctx.Done()
			close(cancelled)
			return ctx.Err()
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { sched.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	sched.OpenGate()
	for r.state(t, r.job) != StateRunning {
		time.Sleep(10 * time.Millisecond)
	}
	r.step(t, r.web)
	sched.Notify()
	<-running
	close(fail)
	time.Sleep(300 * time.Millisecond) // the write is being tried again
	r.exec(t, `DROP TRIGGER no_end`)
	select {
	case <-cancelled:
	case <-time.After(15 * time.Second):
		t.Error("the step deploy runs on")
	}
}
