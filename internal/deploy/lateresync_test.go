package deploy

import (
	"context"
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
