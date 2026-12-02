//go:build testhooks

package deploy

import (
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The delete of a project's last service races a new service's deploy. The delete holds
// the project's lock exclusively for its whole run, and the testhooks seam stops it at
// the two points where a deploy could land:
//
//   - before the rows go: a new service appears in the same project (so the project
//     stays) and its deploy starts. It must WAIT: no ensure, no create, until the delete
//     is over; then it runs on the network, which the delete did not remove because the
//     project still has a service (decided in the delete's own transaction).
//   - after the rows went, before the network is removed: a service created now gets a
//     new project (new id, new network, new lock) and deploys at once, while the old
//     project's network is removed after.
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

	t.Run("the project stays: the new deploy waits for the delete", func(t *testing.T) {
		g := setup(t)
		var bDeploy, bJob int64
		var during []string
		enqueueSeam = func(point string) {
			if point != "delete:before_rows" {
				return
			}
			b := addServiceTo(t, g.st, 1, "b")
			bDeploy, bJob = g.deploy(b)
			g.until("the new deploy's job to be running", func() bool { return g.jobState(bJob) == jobs.StateRunning })
			time.Sleep(100 * time.Millisecond)
			during = g.ops.names()
		}
		t.Cleanup(func() { enqueueSeam = nil })
		sess := g.adminSession("sess-r", time.Now().Add(time.Hour))
		beforeEnsure, beforeCreate := g.ops.count("project_network_ensure"), g.ops.count("create")
		out, err := g.deleteAs(sess, "p/web", "p/web")
		if err != nil {
			t.Fatal(err)
		}
		if s := g.wait(out.Job); s != jobs.StateSucceeded {
			t.Fatalf("the delete: %s %s", s, g.jobError(out.Job))
		}
		enqueueSeam = nil
		// While the delete held the project, the new deploy had done nothing.
		var ensures, creates, pulls int
		for _, c := range during {
			switch {
			case strings.HasPrefix(c, "project_network_ensure:"):
				ensures++
			case strings.HasPrefix(c, "create:"):
				creates++
			case strings.HasPrefix(c, "pull:"):
				pulls++
			}
		}
		if ensures != beforeEnsure || creates != beforeCreate {
			t.Errorf("the new deploy ran under the delete's lock: ensures %d (was %d), creates %d (was %d)\n%v", ensures, beforeEnsure, creates, beforeCreate, during)
		}
		if s := g.wait(bJob); s != jobs.StateSucceeded {
			t.Fatalf("the new deploy: %s %+v", s, g.row(bDeploy))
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
