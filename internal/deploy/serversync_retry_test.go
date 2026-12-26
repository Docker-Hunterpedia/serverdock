package deploy

// An enrolled server whose Docker goes away and comes back while its agent stays connected:
// nothing says so, so the hub has to look again (plan 0046).

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

func (g *syncRig) docker(down bool) {
	g.box.mu.Lock()
	defer g.box.mu.Unlock()
	g.box.failList = nil
	if down {
		g.box.failList = errors.New("the Docker request failed")
	}
}

func (g *syncRig) running(t *testing.T, id string) bool {
	t.Helper()
	g.box.mu.Lock()
	defer g.box.mu.Unlock()
	c := g.box.find(id)
	return c != nil && c.state == "running"
}

// waiting is whether a sync of web1 is due.
func (g *syncRig) waiting() bool {
	g.ss.mu.Lock()
	defer g.ss.mu.Unlock()
	r := g.ss.retries["web1"]
	return r != nil && r.timer != nil
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

// The app is left stopped by a job that ends while Docker is away: it is started once Docker is
// back, without a reconnect and without anybody asking, and then nothing waits any more.
func TestAServerIsSettledAgainOnceItsDockerIsBack(t *testing.T) {
	g := newSyncRig(t)
	g.ss.cfg.RetryDelays = []time.Duration{20 * time.Millisecond}
	svc := g.service(t, "web1", "shop", "api")
	var dep int64
	if err := g.DB.R.QueryRow(`SELECT active_deploy_id FROM services WHERE id = ?`, svc).Scan(&dep); err != nil {
		t.Fatal(err)
	}
	id := ctrID(1)
	g.box.list = []fakeCtr{{id: id, svc: svc, dep: dep, att: 1, state: "running"}}
	g.start(t, "web1")
	if g.waiting() {
		t.Fatal("a server in order waits for something")
	}

	g.box.mu.Lock()
	g.box.find(id).state = "exited"
	g.box.mu.Unlock()
	g.docker(true)
	g.ss.AfterJob(context.Background(), "web1", svc)
	if !g.waiting() || g.running(t, id) {
		t.Fatal("nothing is due after a job's settling failed")
	}
	// Still away: it goes on being tried.
	time.Sleep(100 * time.Millisecond)
	eventually(t, "no further try", g.waiting)
	g.docker(false)
	eventually(t, "the app was not started again", func() bool { return g.running(t, id) })
	eventually(t, "the waiting did not end", func() bool { return !g.waiting() })
}

// The sync of a connect that fails is one of these too, and a session that ends takes its wait
// with it.
func TestAWaitEndsWithItsSession(t *testing.T) {
	g := newSyncRig(t)
	g.ss.cfg.RetryDelays = []time.Duration{time.Hour}
	g.docker(true)
	g.EnrolledAgent(t, "web1", g.box.handlers(), nil)
	eventually(t, "a failed sync on connect is not tried again", g.waiting)
	s := g.WaitSession(t, "web1", 0)
	eventually(t, "the sync did not end", func() bool { return !s.Syncing() })
	g.ss.OnDetach(s)
	if g.waiting() {
		t.Fatal("the wait outlived the session")
	}
}

// The waits grow and the last repeats; a server that was long in order starts again.
func TestTheWaitsGrowAndAreForgotten(t *testing.T) {
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	g := newSyncRig(t)
	g.ss.cfg.Now = func() time.Time { return now }
	g.ss.cfg.RetryDelays = []time.Duration{time.Hour, 2 * time.Hour}
	tries := func() int {
		g.ss.mu.Lock()
		defer g.ss.mu.Unlock()
		return g.ss.retries["web1"].tries
	}
	g.ss.Unsettled("web1")
	g.ss.Unsettled("web1") // said twice, one wait
	if tries() != 1 {
		t.Fatalf("tries %d", tries())
	}
	g.ss.inOrder("web1")
	if g.waiting() {
		t.Fatal("still waiting")
	}
	now = now.Add(time.Minute)
	g.ss.Unsettled("web1") // at once again: the ladder goes on
	if tries() != 2 {
		t.Fatalf("tries %d", tries())
	}
	g.ss.inOrder("web1")
	now = now.Add(retryForget + time.Second)
	g.ss.Unsettled("web1")
	if tries() != 1 {
		t.Fatalf("after a long calm: %d", tries())
	}
	g.ss.Forget("web1")
	if g.waiting() {
		t.Fatal("a removed server is waited for")
	}
}

func failingStart() map[string]agent.Handler {
	return map[string]agent.Handler{agent.OpContainerStart: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
		return nil, &agent.OpError{Code: agent.CodeDocker, Msg: "the Docker request failed"}
	}}
}

// A start that fails inside a sync that otherwise ends well is left undone.
func TestAFailedStartKeepsTheServerDue(t *testing.T) {
	g := newSyncRig(t)
	g.ss.cfg.RetryDelays = []time.Duration{time.Hour}
	svc := g.service(t, "web1", "shop", "api")
	var dep int64
	if err := g.DB.R.QueryRow(`SELECT active_deploy_id FROM services WHERE id = ?`, svc).Scan(&dep); err != nil {
		t.Fatal(err)
	}
	g.box.list = []fakeCtr{{id: ctrID(1), svc: svc, dep: dep, att: 1, state: "exited"}}
	g.box.extra = failingStart()
	g.start(t, "web1")
	eventually(t, "a start that failed is forgotten", g.waiting)
}

// A copy the hub was cut off from gets its one later look also when it is a retry, not the
// connect's own sync, that first succeeds.
func TestARetryLooksAgainAfterACutOffCopy(t *testing.T) {
	g := newSyncRig(t)
	g.ss.cfg.RetryDelays = []time.Duration{20 * time.Millisecond}
	g.ss.cfg.CutStopWait = 20 * time.Millisecond
	svc := g.service(t, "web1", "shop", "api")
	mustExec(t, g.DB, `INSERT INTO volume_backups(service_id, service_ref, volume, part, kind, mode, state, object_key, started_at, finished_at)
		VALUES (?, 'shop/api', 'data', '', 'manual', 'stop', 'failed', 'k', 'x', ?)`, svc, jobs.FormatTime(time.Now()))
	g.docker(true)
	g.EnrolledAgent(t, "web1", g.box.handlers(), nil)
	eventually(t, "a failed sync on connect is not tried again", g.waiting)
	g.docker(false)
	eventually(t, "no second look", func() bool {
		g.ss.mu.Lock()
		defer g.ss.mu.Unlock()
		r := g.ss.retries["web1"]
		return r != nil && r.cut && r.timer == nil
	})
}

// The new app of a failed move, or of a failed first deploy, has no version that is live: its
// container, which the job could not remove while Docker was away, goes once Docker is back.
func TestAFailedFirstDeploysCandidateGoesOnceDockerIsBack(t *testing.T) {
	g := newSyncRig(t)
	g.ss.cfg.RetryDelays = []time.Duration{20 * time.Millisecond}
	svc := g.service(t, "web1", "shop", "api")
	var dep int64
	if err := g.DB.R.QueryRow(`SELECT active_deploy_id FROM services WHERE id = ?`, svc).Scan(&dep); err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.DB, `UPDATE services SET active_deploy_id = NULL WHERE id = ?`, svc)
	mustExec(t, g.DB, `UPDATE deploys SET status = 'failed', committed_at = NULL WHERE id = ?`, dep)
	g.start(t, "web1")
	id := ctrID(1)
	g.box.mu.Lock()
	g.box.list = []fakeCtr{{id: id, svc: svc, dep: dep, att: 1, state: "running"}}
	g.box.mu.Unlock()
	g.docker(true)
	g.ss.AfterJob(context.Background(), "web1", svc)
	g.docker(false)
	eventually(t, "the new app's container still runs", func() bool { return !g.running(t, id) })
	eventually(t, "the waiting did not end", func() bool { return !g.waiting() })
}
