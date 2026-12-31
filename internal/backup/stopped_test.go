package backup

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Plan 0052, D7: a stopped database is not dumped, and that is recorded, never as a success.
func TestAStoppedDatabaseIsNotDumped(t *testing.T) {
	g := newRig(t)
	g.database("mysql")
	g.target()
	out, err := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.st.W.Exec("UPDATE services SET stopped_at = 'x', stop_job_id = 999999 WHERE name = 'db'"); err != nil {
		t.Fatal(err)
	}
	_ = g.runJob(out.(QueuedOut).Job)
	var state, msg string
	if err := g.st.R.QueryRow("SELECT state, error FROM backups ORDER BY id DESC LIMIT 1").Scan(&state, &msg); err != nil {
		t.Fatal(err)
	}
	if state != "failed" || !strings.Contains(msg, "skipped: the database is stopped") || len(g.ops.runs) != 0 {
		t.Fatalf("%s %q, %d dumps", state, msg, len(g.ops.runs))
	}
}

// Stop keeps the schedule: the waiting run is not the Stop's to cancel. A run that falls due
// while the database is stopped is recorded as skipped and queues the next.
func TestStopKeepsTheBackupSchedule(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	g.target()
	if _, err := g.call(admin(), "backups.schedule_set", map[string]any{"service": "shop/db", "schedule": "30 3 * * *", "timezone": "UTC", "keep": 3}); err != nil {
		t.Fatal(err)
	}
	var service, id int64
	if err := g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'db'`).Scan(&service); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	power := jobs.PowerJob{ServiceID: service, Actor: jobs.ActorOf(admin()), TimeoutS: 60, ByAdmin: true}
	if _, err := g.sched.EnqueueStop(ctx, power); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := g.sched.Store().QueuedScheduledBackup(ctx, service); err != nil || !ok {
		t.Fatalf("the next backup is gone after Stop: %v %v", ok, err)
	}
	if err := g.st.R.QueryRow(`SELECT id FROM jobs WHERE kind = ? AND state = 'queued'`, jobs.KindBackupScheduled).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := g.st.W.Exec(`UPDATE jobs SET state = 'running' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	g.now = time.Date(2026, 12, 11, 4, 0, 0, 0, time.UTC)
	_ = g.runJob(id)
	var msg, next string
	if err := g.st.R.QueryRow(`SELECT error FROM backups WHERE kind = 'scheduled'`).Scan(&msg); err != nil || !strings.Contains(msg, "skipped") {
		t.Fatalf("%v %q", err, msg)
	}
	if err := g.st.R.QueryRow(`SELECT run_after FROM jobs WHERE kind = ? AND state = 'queued'`, jobs.KindBackupScheduled).Scan(&next); err != nil || next != "2026-12-12T03:30:00.000Z" {
		t.Fatalf("the next run: %v %q", err, next)
	}
}

// Only the skipped dump is silent: a dump that was running and failed on its own, while a
// Stop waits for it, is told.
func TestAFailedDumpIsToldWhileAStopWaits(t *testing.T) {
	g := newRig(t)
	g.database("mysql")
	g.target()
	var told []bool
	g.deps.OnFinished = func(_ int64, _, failed bool, _ int64) { told = append(told, failed) }
	// The first dump fails on its own while the Stop is pressed; the second finds the
	// database stopped.
	var queued []int64
	for range 2 {
		out, err := g.call(admin(), "backups.run", map[string]any{"service": "shop/db"})
		if err != nil {
			t.Fatal(err)
		}
		queued = append(queued, out.(QueuedOut).Job)
	}
	g.ops.runErr = &agent.OpError{Code: agent.CodeDocker, Msg: "no space"}
	g.ops.during = func() { g.st.W.Exec(`UPDATE services SET stopped_at = 'x', stop_job_id = 999999 WHERE name = 'db'`) }
	for _, job := range queued {
		_ = g.runJob(job)
	}
	if len(told) != 1 || !told[0] {
		t.Fatalf("told: %v", told)
	}
}
