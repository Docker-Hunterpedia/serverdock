package deploy

import (
	"context"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Nothing has been touched while a restart waits for a copy's requests, so a cancel ends the
// wait at once.
func TestACancelEndsTheDrainOfARestart(t *testing.T) {
	g := newRRig(t, func(c *RunnerConfig) { c.DrainUnit = time.Second })
	g.deployedFour()
	g.expose(g.svc, 9000)
	restarted := 0
	g.ops.restartFn = func(*fcont, int) error { restarted++; return nil }
	job := g.restartJob()
	for range 1000 {
		if at, ok := g.routes.restartOf(g.svc); ok && at.resting != "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	start := time.Now()
	_ = g.sched.Cancel(context.Background(), job, "cancelled by the user")
	if s := g.wait(job); s != jobs.StateCancelled || restarted != 0 || time.Since(start) > 3*time.Second {
		t.Fatal(s, restarted, time.Since(start), g.jobError(job))
	}
}
