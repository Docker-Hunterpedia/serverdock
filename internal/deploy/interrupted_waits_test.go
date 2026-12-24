package deploy

import (
	"context"
	"testing"
	"time"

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
