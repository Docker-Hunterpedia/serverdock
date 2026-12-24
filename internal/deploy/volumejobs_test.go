package deploy

import (
	"context"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// The job kinds of plan 0042 that a restart cut off are ended like every other job, so none
// holds its service's lock or the long slot for ever. What a data_deploy's deploy row and
// helpers need beyond that comes with step 0b.
func TestBootPassEndsTheVolumeJobKinds(t *testing.T) {
	st := openStore(t)
	kinds := []string{jobs.KindVolumeBackup, jobs.KindVolumeBackupScheduled, jobs.KindVolumeRestore, jobs.KindDataDeploy}
	for i, k := range kinds {
		mustExec(t, st, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts, run_after, timeout_s, created_at, boot_id)
			VALUES (?, ?, 'running', 'user', '1', '{}', 'x', '{}', 1, 1, 'x', 60, 'x', 'old')`, k, jobs.LockKey(int64(i+1)))
	}
	n, err := ResolveInterrupted(context.Background(), st, "new", time.Now(), nil)
	if err != nil || n != len(kinds) {
		t.Fatal(n, err)
	}
	var left int
	if err := st.R.QueryRow(`SELECT count(*) FROM jobs WHERE state = 'failed' AND error = 'interrupted by restart'`).Scan(&left); err != nil || left != len(kinds) {
		t.Fatal(left, err)
	}
}

// A restore or a copy that a restart cut off leaves no row filling or running, so the next
// restore of the same volume gets past the one-restore index.
func TestBootPassEndsVolumeRowsSoTheNextRestoreRuns(t *testing.T) {
	st := openStore(t)
	mustExec(t, st, `INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	mustExec(t, st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 's', 'i', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`)
	job := func(id int64, kind string) {
		mustExec(t, st, `INSERT INTO jobs(id, kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts, run_after, timeout_s, created_at, boot_id)
			VALUES (?, ?, ?, 'running', 'user', '1', '{}', 'x', '{}', 1, 1, 'x', 60, 'x', 'old')`, id, kind, jobs.LockKey(id))
	}
	restore := func(part string, jobID any) error {
		_, err := st.W.Exec(`INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, job_id, created_at, since)
			VALUES (1, 'data', ?, 'filling', 'restore', '/data', ?, 'x', 'x')`, part, jobID)
		return err
	}
	job(1, jobs.KindVolumeRestore)
	job(2, jobs.KindVolumeBackup)
	if err := restore("aaaaaaaa", 1); err != nil {
		t.Fatal(err)
	}
	mustExec(t, st, `INSERT INTO volume_backups(id, service_id, service_ref, volume, kind, mode, state, object_key, job_id, started_at)
		VALUES (1, 1, 'p/s', 'data', 'manual', 'live', 'running', 'k', 2, 'x')`)
	if _, err := ResolveInterrupted(context.Background(), st, "new", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	if err := restore("bbbbbbbb", nil); err != nil {
		t.Fatal("the next restore:", err)
	}
	var copies, spares int
	if err := st.R.QueryRow(`SELECT (SELECT count(*) FROM volume_backups WHERE state = 'failed' AND finished_at IS NOT NULL),
		(SELECT count(*) FROM spare_volumes WHERE state = 'failed' AND part = 'aaaaaaaa')`).Scan(&copies, &spares); err != nil || copies != 1 || spares != 1 {
		t.Fatal(copies, spares, err)
	}
}

// The copy an upgrade was making when ServerDock was stopped does not say "running" for ever.
func TestBootPassEndsTheCopyOfACutOffUpgrade(t *testing.T) {
	st := openStore(t)
	mustExec(t, st, `INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	mustExec(t, st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 's', 'i', 'tcp', 60, 3, 'stop_first', 10, 10, 'x', 'x')`)
	mustExec(t, st, `INSERT INTO jobs(id, kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts, run_after, timeout_s, created_at, boot_id)
		VALUES (1, ?, ?, 'running', 'user', '1', '{}', 'x', '{}', 1, 1, 'x', 60, 'x', 'old')`, jobs.KindDataDeploy, jobs.LockKey(1))
	mustExec(t, st, `INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, job_id, started_at) VALUES (1, 'p/s', 'postgres', 'pre_upgrade', 'running', 'k', 1, 'x')`)
	if _, err := ResolveInterrupted(context.Background(), st, "new", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.R.QueryRow(`SELECT count(*) FROM backups WHERE state = 'failed' AND finished_at IS NOT NULL`).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}
