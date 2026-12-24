package deploy

import (
	"context"
	"strings"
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

// With a web copy down, it is restarted first, so the app is never without one.
func TestARestartStartsTheCopyThatIsDownFirst(t *testing.T) {
	g := newRRig(t)
	g.deployedFour()
	byName := map[string]string{}
	for name, c := range g.containersOfLive(g.svc) {
		byName[name] = c.id
	}
	var second string
	for name, id := range byName {
		if strings.HasSuffix(name, "-i2") {
			second = id
		}
	}
	g.ops.mu.Lock()
	g.ops.cs[second].running = false
	g.ops.mu.Unlock()
	var order []string
	g.ops.restartFn = func(c *fcont, _ int) error {
		order = append(order, c.id)
		c.running = true
		return nil
	}
	job := g.restartJob()
	if s := g.wait(job); s != jobs.StateSucceeded {
		t.Fatal(s, g.jobError(job))
	}
	if len(order) != 4 || order[0] != second {
		t.Error("web.2 was not first:", order)
	}
}

// Without a domain or a public port there are no visitors' requests to wait for.
func TestARestartOfAnAppWithoutVisitorsDoesNotDrain(t *testing.T) {
	g := newRRig(t, func(c *RunnerConfig) { c.DrainUnit = time.Second }) // a drain would be ten seconds
	g.deployedFour()
	start := time.Now()
	job := g.restartJob()
	if s := g.wait(job); s != jobs.StateSucceeded || time.Since(start) > 5*time.Second {
		t.Fatal(s, time.Since(start), g.jobError(job))
	}
}

// The button can say about how long a restart takes: the drain counts only for an app that
// visitors reach.
func TestTheServiceSaysAboutHowLongARestartTakes(t *testing.T) {
	g := newRRig(t)
	g.deployedFour()
	estimate := func() int {
		out, err := g.invoke(rigWrite, "services.get", m{"service": "p/web"})
		if err != nil {
			t.Fatal(err)
		}
		return out.(ServiceOut).RestartEstimateS
	}
	if got := estimate(); got != 4*restartStartS {
		t.Error("without visitors:", got)
	}
	g.expose(g.svc, 9000)
	if got := estimate(); got != 4*restartStartS+3*10 {
		t.Error("with visitors:", got)
	}
}
