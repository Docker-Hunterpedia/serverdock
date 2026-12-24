package deploy

import (
	"context"
	"slices"
	"testing"
	"time"
)

// ServerDock was killed while Docker was still stopping the app, and started again within the
// grace time: the container is "running" at boot and exits afterwards. It runs again after the
// late look, whatever had been stopping it.
func TestAStopThatEndsAfterTheBootIsRepaired(t *testing.T) {
	for _, kind := range []string{"volume_backup", "restart", "deploy"} {
		for _, busy := range []bool{false, true} {
			name := kind
			if busy {
				name += " with the lock held at first"
			}
			t.Run(name, func(t *testing.T) {
				var looks map[int64]time.Duration
				var id string
				g := newRecRig(t, func(r *recRig, c *ReconcilerConfig) {
					_, id = r.activeDeploy(r.svc, 1, "10.250.0.2", true)
					mustExec(t, r.st, `UPDATE services SET stop_grace_s = 30 WHERE id = ?`, r.svc)
					_, job := r.deploy(r.svc, stopFirstSnap)
					mustExec(t, r.st, `UPDATE jobs SET kind = ?, state = 'running', boot_id = 'old', request_id = 'job-1-a1' WHERE id = ?`, kind, job)
					var err error
					if looks, err = InterruptedStops(context.Background(), r.st, "new"); err != nil {
						t.Fatal(err)
					}
					if looks[r.svc] != 30*time.Second+lateMargin || len(looks) != 1 {
						t.Fatal(looks)
					}
					if _, err := ResolveInterrupted(context.Background(), r.st, "new", time.Now(), nil); err != nil {
						t.Fatal(err)
					}
					c.Late = map[int64]time.Duration{r.svc: 300 * time.Millisecond}
					c.LateRetry = 50 * time.Millisecond
				})
				g.run()
				g.waitUp()
				if !g.runningC(id) {
					t.Fatal("not running at boot")
				}
				g.stopContainers(id) // the old stop finishes
				if busy {
					unlock, err := g.runner.cfg.Locks.Lock(context.Background(), g.svc)
					if err != nil {
						t.Fatal(err)
					}
					time.Sleep(600 * time.Millisecond)
					if g.runningC(id) {
						t.Error("started while the service's lock was held")
					}
					unlock()
				}
				g.until("the container runs again", func() bool { return g.runningC(id) })
			})
		}
	}
}

// With no job cut off there is nothing to look at again, and no timer.
func TestNoLateLookWithoutAnInterruptedJob(t *testing.T) {
	g := newRecRig(t, nil)
	looks, err := InterruptedStops(context.Background(), g.st, "new")
	if err != nil || len(looks) != 0 {
		t.Fatal(looks, err)
	}
}

// While the lock stays held (a long copy) the look waits twice as long each time, up to a
// minute, and one timer is kept for a service.
func TestLateLookBacksOffWhileTheLockIsHeld(t *testing.T) {
	g := newRecRig(t, nil)
	rc := g.rec
	defer rc.stopLate()
	var got []time.Duration
	for range 7 {
		rc.svcMu.Lock()
		rc.late.due = map[int64]bool{g.svc: true}
		rc.svcMu.Unlock()
		rc.lateBusy(g.svc)
		got = append(got, rc.late.wait[g.svc])
	}
	want := []time.Duration{3 * time.Second, 6 * time.Second, 12 * time.Second, 24 * time.Second, 48 * time.Second, time.Minute, time.Minute}
	if !slices.Equal(got, want) || len(rc.late.timers) != 1 {
		t.Fatal(got, len(rc.late.timers))
	}
	rc.lateDone(g.svc)
	if len(rc.late.wait) != 0 {
		t.Fatal(rc.late.wait)
	}
}

// A timer that has fired is not kept.
func TestAFiredLateTimerIsDropped(t *testing.T) {
	g := newRecRig(t, nil)
	rc := g.rec
	defer rc.stopLate()
	rc.lookAfter(g.svc, time.Millisecond)
	g.until("the timer is gone", func() bool {
		rc.svcMu.Lock()
		defer rc.svcMu.Unlock()
		return rc.late.due[g.svc] && len(rc.late.timers) == 0
	})
}
