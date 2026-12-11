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
		out, cerr = h.run(context.Background())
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

// A build whose deploy never runs (cancelled before it starts) leaves a recorded image
// that the next cleanup removes once nothing is busy.
func TestBuiltImageOfACancelledDeployIsCleaned(t *testing.T) {
	g := newBuildRig(t)
	sess := seedSession(t, g.svcRig, "sess-d2")
	g.createGit("web", nil)
	q, err := callAs[BuildStartOut](g.svcRig, sess, "builds.start", m{"service": "p/web", "commit": strings.Repeat("f", 40)})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.runJob(q.Job); err != nil {
		t.Fatal(err)
	}
	id := g.fb.res.ImageID
	if managedCount(t, g, id) != 1 {
		t.Fatal("the built image was not recorded at build success")
	}
	// The deploy is superseded and every job ended.
	mustExec(t, g.st, `UPDATE deploys SET status = 'superseded' WHERE status = 'queued'`)
	mustExec(t, g.st, `UPDATE jobs SET state = 'cancelled' WHERE state IN ('queued', 'running')`)
	h, ops := g.cleanupRig(id)
	out, err := h.run(context.Background())
	if err != nil || out.Skipped != "" {
		t.Fatalf("%+v %v", out, err)
	}
	if len(ops.removed) != 1 || ops.removed[0] != id || managedCount(t, g, id) != 0 {
		t.Fatalf("removed %v, managed %d", ops.removed, managedCount(t, g, id))
	}
}
