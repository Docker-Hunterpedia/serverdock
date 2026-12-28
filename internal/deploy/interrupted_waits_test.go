package deploy

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// The boot pass ends a job that was cut off, and with it the jobs that wait for it (plan 0044).
func TestBootEndsTheFollowersOfACutOffJob(t *testing.T) {
	g := newRRig(t)
	_, first := g.deploy(g.svc)
	other := g.service("web2")
	_, second := g.deploy(other)
	mustExec(t, g.st, `INSERT INTO job_waits(job_id, after_job_id) VALUES (?, ?)`, second, first)
	mustExec(t, g.st, `UPDATE jobs SET state = 'running', boot_id = 'old', request_id = 'job-1-a1' WHERE id = ?`, first)
	if _, err := ResolveInterrupted(context.Background(), g.st, "new", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	if got := g.jobState(second); got != jobs.StateCancelled {
		t.Fatal(got)
	}
}

// Every adoption that was under way at a restart goes back (plan 0044).
func TestBootSendsAWorkingAdoptionBack(t *testing.T) {
	g := newRRig(t)
	for _, state := range []string{"copying", "starting", "adopted", "attention", "returned"} {
		holdService(t, g.st, g.svc, state)
	}
	if _, err := ResolveInterrupted(context.Background(), g.st, "new", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := g.st.R.QueryRow(`SELECT group_concat(a.state || ':' || COALESCE(j.kind, ''), ' ') FROM adoptions a LEFT JOIN jobs j ON j.id = a.job_id`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "returning:adopt_return returning:adopt_return adopted: attention: returned:" {
		t.Fatal(got)
	}
}

// A caller inside ServerDock can make a deploy wait for another; no input of an action can.
func TestADeployQueuedAfterAnother(t *testing.T) {
	c := newCfgRig(t)
	first := c.deployVia(rigWrite)
	other := c.service("web2")
	mustExec(t, c.st, `UPDATE services SET container_port = 8080 WHERE id = ?`, other)
	raw, err := json.Marshal(m{"service": "p/web2"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.svcRig().reg.Invoke(WithAfter(context.Background(), first.Job), adminTok, "services.deploy", raw, actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var after int64
	if err := c.st.R.QueryRow(`SELECT after_job_id FROM job_waits WHERE job_id = ?`, res.Out.(DeployOut).Job).Scan(&after); err != nil || after != first.Job {
		t.Fatal(after, err)
	}
	// The queued deploy says what it waits for.
	reads := &deployReads{DeployReadDeps{DB: c.st}}
	got, err := reads.get(context.Background(), DeploysGetIn{Service: "p/web2", Number: res.Out.(DeployOut).Deploy})
	if err != nil || !slices.Equal(got.WaitsFor, []string{"p/web"}) {
		t.Fatal(got.WaitsFor, err)
	}
	mustExec(t, c.st, `UPDATE jobs SET state = 'failed' WHERE id = ?`, first.Job)
	if _, err := c.svcRig().reg.Invoke(WithAfter(context.Background(), first.Job), adminTok, "services.deploy", raw, actions.Options{}); err == nil || !strings.Contains(err.Error(), "not started: p/web did not succeed") {
		t.Fatal(err)
	}
}

// A server job is settled from root's record, not by the boot pass (plan 0049 D3).
func TestBootLeavesAServerJobRunning(t *testing.T) {
	g := newRRig(t)
	_, id := g.deploy(g.svc)
	mustExec(t, g.st, `UPDATE jobs SET kind = ?, state = 'running', boot_id = 'old' WHERE id = ?`, jobs.KindHostJob, id)
	if _, err := ResolveInterrupted(context.Background(), g.st, "new", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	if got := g.jobState(id); got != jobs.StateRunning {
		t.Fatal(got)
	}
}
