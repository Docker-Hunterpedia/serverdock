package deploy

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Findings of the systems and security reviews of plan 0052, each with the case that showed it.

// R1: a Stop of an app on a server that is away is not done, and nothing of it is asked of
// this server's Docker.
func TestAStopOnAServerThatIsAwayFails(t *testing.T) {
	var failed, done atomic.Int32
	fs := newFakeJobServers()
	g := newRRig(t, func(c *RunnerConfig) {
		fs.routes = NewServerRoutes(c.DB, fs.px, nil, "web1")
		c.Servers = fs
		c.OnStop = func(_ int64, ok bool, _ string) {
			if ok {
				done.Add(1)
			} else {
				failed.Add(1)
			}
		}
	})
	mustExec(t, g.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	mustExec(t, g.st, `DROP TRIGGER projects_server_fixed`)
	mustExec(t, g.st, `UPDATE projects SET server_name = 'web1' WHERE id = 1`)
	g.start(false)
	// The server is there when Stop is pressed and gone when the job runs.
	fs.err = errors.New("web1 is not connected")
	out, err := g.sched.EnqueueStop(context.Background(), jobs.PowerJob{ServiceID: g.svc, Actor: jobs.ActorOf(stopAdmin), TimeoutS: 60, ByAdmin: true})
	if err != nil {
		t.Fatal(err)
	}
	if s := g.wait(out.JobID); s != jobs.StateFailed {
		t.Errorf("the job %s", s)
	}
	if calls := g.ops.names(); len(calls) != 0 {
		t.Errorf("this server's Docker was asked: %v", calls)
	}
	g.until("the failure to be told", func() bool { return failed.Load() == 1 })
	if done.Load() != 0 {
		t.Error("the app was reported stopped")
	}
}
