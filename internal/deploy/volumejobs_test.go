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
