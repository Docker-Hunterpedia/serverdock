package deploy

import (
	"context"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// holdQueue wraps the deploy queue: before a deploy is enqueued it runs hook, which is
// "after the build recorded its image and before queueBuilt" (plan 0026 D).
type holdQueue struct {
	DeployQueue
	hook func()
}

func (h holdQueue) EnqueueDeploy(ctx context.Context, n jobs.NewDeploy) (jobs.Enqueued, error) {
	if h.hook != nil {
		h.hook()
	}
	return h.DeployQueue.EnqueueDeploy(ctx, n)
}

func managedCount(t *testing.T, g *buildRig, id string) int {
	t.Helper()
	var n int
	if err := g.st.R.QueryRow(`SELECT count(*) FROM managed_images WHERE image_id = ?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (g *buildRig) cleanupRig(img string) (*Housekeeping, *fakeHK) {
	f := &fakeHK{inUse: map[string]bool{}}
	f.images = []agentops.ImageEntry{{ID: img, RepoTags: []string{}, Size: 1 << 20}}
	return &Housekeeping{DB: g.st, Ops: f, Now: g.clk.Now}, f
}

// Cleanup that runs after the image is recorded and before the deploy is queued reports
// skipped (the build job holds the busy rule) and removes nothing.
func TestCleanupSkipsWhileTheBuildJobRuns(t *testing.T) {
	g := newBuildRig(t)
	sess := seedSession(t, g.svcRig, "sess-d1")
	g.createGit("web", nil)
	q, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web", "commit": strings.Repeat("f", 40)})
	if err != nil {
		t.Fatal(err)
	}
	id := g.fb.res.ImageID
	h, ops := g.cleanupRig(id)
	var out CleanupOut
	var cerr error
	var recorded int
	g.e.svc.Jobs = holdQueue{DeployQueue: g.e.svc.Jobs, hook: func() {
		recorded = managedCount(t, g, id)
		out, cerr = h.run(context.Background(), "")
	}}
	if err := g.runJob(q.Job); err != nil {
		t.Fatal(err)
	}
	if recorded != 1 {
		t.Fatalf("the image was not recorded before the deploy was queued (%d)", recorded)
	}
	if cerr != nil || out.Skipped == "" || len(out.Images) != 0 || len(ops.removed) != 0 {
		t.Fatalf("cleanup during the build job: %+v %v removed %v", out, cerr, ops.removed)
	}
}

// Two real builds: the second supersedes the first's queued deploy, then both end. Both
// images were recorded at build success, so the next cleanup removes both.
func TestBuiltImagesOfSupersededAndCancelledDeploysAreCleaned(t *testing.T) {
	g := newBuildRig(t)
	sess := seedSession(t, g.svcRig, "sess-d2")
	g.createGit("web", nil)
	start := func() int64 {
		q, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web", "commit": strings.Repeat("f", 40)})
		if err != nil {
			t.Fatal(err)
		}
		return q.Job
	}
	img1 := g.fb.res.ImageID
	if err := g.runJob(start()); err != nil {
		t.Fatal(err)
	}
	img2 := "sha256:" + strings.Repeat("c", 64)
	g.fb.res.ImageID = img2
	if err := g.runJob(start()); err != nil {
		t.Fatal(err)
	}
	if managedCount(t, g, img1) != 1 || managedCount(t, g, img2) != 1 {
		t.Fatal("a built image was not recorded at build success")
	}
	var sup int
	if err := g.st.R.QueryRow(`SELECT count(*) FROM deploys WHERE status = 'superseded'`).Scan(&sup); err != nil || sup != 1 {
		t.Fatalf("superseded deploys %d %v", sup, err)
	}
	mustExec(t, g.st, `UPDATE deploys SET status = 'cancelled' WHERE status = 'queued'`)
	mustExec(t, g.st, `UPDATE jobs SET state = 'cancelled' WHERE state IN ('queued', 'running')`)
	h, ops := g.cleanupRig(img1)
	ops.images = append(ops.images, agentops.ImageEntry{ID: img2, RepoTags: []string{}, Size: 1 << 20})
	out, err := h.run(context.Background(), "")
	if err != nil || out.Skipped != "" {
		t.Fatalf("%+v %v", out, err)
	}
	if len(ops.removed) != 2 || managedCount(t, g, img1) != 0 || managedCount(t, g, img2) != 0 {
		t.Fatalf("removed %v", ops.removed)
	}
}

// A build whose deploy cannot be queued still leaves its image recorded, so cleanup can
// remove it later; and a recorded image Docker no longer lists loses its row when no
// deploy references it.
func TestDeployNotQueuedStillRecordsTheImage(t *testing.T) {
	g := newBuildRig(t)
	sess := seedSession(t, g.svcRig, "sess-d3")
	g.createGit("web", nil)
	q, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web", "commit": strings.Repeat("f", 40)})
	if err != nil {
		t.Fatal(err)
	}
	g.e.svc.Jobs = failQueue{g.e.svc.Jobs}
	_ = g.runJob(q.Job)
	b := must[BuildGetOut](g.svcRig, "builds.get", m{"service": "p/web", "number": 1})
	id := g.fb.res.ImageID
	if b.Build.Status != "failed" || b.Build.Deploy != nil || managedCount(t, g, id) != 1 {
		t.Fatalf("%+v managed %d", b.Build, managedCount(t, g, id))
	}
	mustExec(t, g.st, `UPDATE jobs SET state = 'failed' WHERE state IN ('queued', 'running')`)
	// Docker no longer lists it: the repair drops the row (no deploy references it).
	h, ops := g.cleanupRig(id)
	ops.images = nil
	if _, err := h.run(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if managedCount(t, g, id) != 0 {
		t.Fatal("the stale managed_images row stayed")
	}
}

type failQueue struct{ DeployQueue }

func (failQueue) EnqueueDeploy(context.Context, jobs.NewDeploy) (jobs.Enqueued, error) {
	return jobs.Enqueued{}, jobs.ErrServiceDeleting
}
