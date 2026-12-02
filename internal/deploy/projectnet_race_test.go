//go:build testhooks

package deploy

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The delete of a project's last service races a new service's deploy. The delete takes
// NO project lock while it works; it takes the project's lock exclusively only at the
// end, after its service lock is let go, to remove the network. The testhooks seam stops
// it at the points where a deploy could land:
//
//   - before the rows go: a new service appears in the same project (so the project
//     stays) and its deploy runs at once, on the network, which the delete then leaves
//     alone because the project still has a service (decided in the delete's own
//     transaction);
//   - after the rows went, before the network is removed: a service created now gets a
//     new project (new id, new network, new lock) and deploys at once; and a deploy that
//     holds the old project's lock (shared) makes the removal WAIT until it is done.
func TestDeleteOfLastServiceRacesANewServiceDeploy(t *testing.T) {
	name := func(project int64) string { return policy.ProjectNetworkName(instance, project) }
	setup := func(t *testing.T) *rrig {
		locks := &ProjectLocks{}
		g := newRRig(t, withProjectNets(&fakeNets{}, &fakeHost{}, ""), func(c *RunnerConfig) { c.ProjectLocks = locks })
		g.start(false)
		g.services()
		if _, job := g.deploy(g.svc); g.wait(job) != jobs.StateSucceeded {
			t.Fatal("the first deploy")
		}
		g.ops.mu.Lock()
		_, ok := g.ops.pnets[name(1)]
		g.ops.mu.Unlock()
		if !ok {
			t.Fatal("no network after the first deploy")
		}
		return g
	}

	t.Run("the project stays: the new deploy does not wait and the network stays", func(t *testing.T) {
		g := setup(t)
		var bDeploy, bJob int64
		var bDoneInSeam bool
		enqueueSeam = func(point string) {
			if point != "delete:before_rows" {
				return
			}
			b := addServiceTo(t, g.st, 1, "b")
			bDeploy, bJob = g.deploy(b)
			g.until("the new deploy to finish", func() bool { s := g.jobState(bJob); return s != jobs.StateQueued && s != jobs.StateRunning })
			bDoneInSeam = g.jobState(bJob) == jobs.StateSucceeded
		}
		t.Cleanup(func() { enqueueSeam = nil })
		sess := g.adminSession("sess-r", time.Now().Add(time.Hour))
		out, err := g.deleteAs(sess, "p/web", "p/web")
		if err != nil {
			t.Fatal(err)
		}
		if s := g.wait(out.Job); s != jobs.StateSucceeded {
			t.Fatalf("the delete: %s %s", s, g.jobError(out.Job))
		}
		enqueueSeam = nil
		if !bDoneInSeam {
			t.Fatalf("the sibling's deploy was held up by the delete: %+v", g.row(bDeploy))
		}
		if len(g.ops.pnetRemoveSeq) != 0 {
			t.Errorf("the project's network was removed although a service was created in it: %v", g.ops.pnetRemoveSeq)
		}
		g.ops.mu.Lock()
		_, there := g.ops.pnets[name(1)]
		g.ops.mu.Unlock()
		if !there || g.rows(`SELECT COUNT(*) FROM projects`) != 1 {
			t.Errorf("network %v, projects %d", there, g.rows(`SELECT COUNT(*) FROM projects`))
		}
		if c := g.containerOf(bDeploy); c == nil || !c.running {
			t.Error("the new service's container is not running")
		}
	})

	t.Run("a deploy that holds the project's lock makes the removal wait", func(t *testing.T) {
		g := setup(t)
		var released atomic.Bool
		var early atomic.Bool
		g.ops.pnetRemoveFn = func(string) error {
			if !released.Load() {
				early.Store(true)
			}
			return nil
		}
		enqueueSeam = func(point string) {
			if point != "delete:before_network_remove" {
				return
			}
			held := make(chan struct{})
			go func() { // a deploy of its own goroutine, between its ensure and its create
				un, err := g.runner.cfg.ProjectLocks.RLock(context.Background(), 1)
				if err != nil {
					t.Error(err)
					close(held)
					return
				}
				close(held)
				time.Sleep(200 * time.Millisecond)
				released.Store(true)
				un()
			}()
			<-held
		}
		t.Cleanup(func() { enqueueSeam = nil })
		sess := g.adminSession("sess-r", time.Now().Add(time.Hour))
		out, err := g.deleteAs(sess, "p/web", "p/web")
		if err != nil {
			t.Fatal(err)
		}
		if s := g.wait(out.Job); s != jobs.StateSucceeded {
			t.Fatalf("the delete: %s %s", s, g.jobError(out.Job))
		}
		enqueueSeam = nil
		if early.Load() {
			t.Error("the network was removed while a deploy held the project's lock")
		}
		if len(g.ops.pnetRemoveSeq) != 1 {
			t.Errorf("removed: %v", g.ops.pnetRemoveSeq)
		}
	})

	t.Run("the project went: the new service has its own project and is not held up", func(t *testing.T) {
		g := setup(t)
		var bDeploy, bJob, newProject int64
		var bDoneInSeam bool
		enqueueSeam = func(point string) {
			if point != "delete:before_network_remove" {
				return
			}
			newProject = addProject(t, g.st, "p") // the name is free again: a new project, a new id
			b := addServiceTo(t, g.st, newProject, "b")
			bDeploy, bJob = g.deploy(b)
			g.until("the new deploy to finish", func() bool { s := g.jobState(bJob); return s != jobs.StateQueued && s != jobs.StateRunning })
			bDoneInSeam = g.jobState(bJob) == jobs.StateSucceeded
		}
		t.Cleanup(func() { enqueueSeam = nil })
		sess := g.adminSession("sess-r", time.Now().Add(time.Hour))
		out, err := g.deleteAs(sess, "p/web", "p/web")
		if err != nil {
			t.Fatal(err)
		}
		if s := g.wait(out.Job); s != jobs.StateSucceeded {
			t.Fatalf("the delete: %s %s", s, g.jobError(out.Job))
		}
		enqueueSeam = nil
		if newProject == 1 || newProject == 0 {
			t.Fatalf("the new project reused id %d", newProject)
		}
		if !bDoneInSeam {
			t.Errorf("the other project's deploy was held up by the delete: %+v", g.row(bDeploy))
		}
		g.ops.mu.Lock()
		_, oldThere := g.ops.pnets[name(1)]
		_, newThere := g.ops.pnets[name(newProject)]
		g.ops.mu.Unlock()
		if oldThere || !newThere {
			t.Errorf("the old network exists %v, the new one %v", oldThere, newThere)
		}
		if len(g.ops.pnetRemoveSeq) != 1 || g.ops.pnetRemoveSeq[0] != name(1) {
			t.Errorf("removed: %v", g.ops.pnetRemoveSeq)
		}
	})
}
