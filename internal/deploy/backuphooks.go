package deploy

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// What the database backups (plan 0008, internal/backup) need from the deploy side.

// ErrNotLive is returned when a service has no live version.
var ErrNotLive = errors.New("the service has no live version")

// LiveVersion is a service's live deploy as a backup needs it.
type LiveVersion struct {
	Deploy int64             // the live deploy's id (its containers carry it as serverdock.deploy)
	Env    map[string]string // the variables the live version runs with (secrets included)
}

// Live reads the live deploy of a service and opens the env version its snapshot
// names. The values are secrets: the caller passes them only to the local agent and
// never logs them.
func Live(ctx context.Context, db *store.Store, box *secretbox.Box, service int64) (LiveVersion, error) {
	var dep int64
	var raw string
	err := db.R.QueryRowContext(ctx, `SELECT d.id, d.snapshot_json FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, service).Scan(&dep, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return LiveVersion{}, ErrNotLive
	}
	if err != nil {
		return LiveVersion{}, err
	}
	snap, err := ParseSnapshot(raw)
	if err != nil {
		return LiveVersion{}, err
	}
	lv := LiveVersion{Deploy: dep, Env: map[string]string{}}
	if snap.EnvVersionID == 0 {
		return lv, nil
	}
	_, doc, err := openEnvVersion(ctx, db.R, box, service, snap.EnvVersionID)
	if err != nil {
		return LiveVersion{}, err
	}
	for _, v := range doc.Vars {
		lv.Env[v.Name] = v.Value
	}
	return lv, nil
}

// AttentionRestoreInterrupted flags a database whose restore was cut off by a restart
// (plan 0008 D17): it may be half-restored, so the user is told to restore again or
// check it. Like delete_interrupted it never overwrites a safety flag.
const AttentionRestoreInterrupted = "restore_interrupted"

// RestoreTestInterrupted is what a restore test that a stop of ServerDock cut off says.
const RestoreTestInterrupted = "ServerDock stopped while it was running"

// settleBackupJob is the boot pass's rule for the backup jobs (plan 0002, systems
// Revision 1): their run rows end failed, and a restore flags its service. A volume job's
// copy and new volume end too (plan 0042): a row left filling would refuse the next restore.
func settleBackupJob(ctx context.Context, tx *sql.Tx, job int64, kind, ts string) error {
	switch kind {
	case jobs.KindVolumeBackup, jobs.KindVolumeBackupScheduled, jobs.KindVolumeRestore, jobs.KindDataDeploy, jobs.KindVolumeLoad:
		if _, err := tx.ExecContext(ctx, `UPDATE volume_backups SET state = 'failed', error = 'interrupted by restart', finished_at = ? WHERE job_id = ? AND state = 'running'`, ts, job); err != nil {
			return err
		}
		if kind == jobs.KindDataDeploy { // the copy an upgrade was making
			if _, err := tx.ExecContext(ctx, `UPDATE backups SET state = 'failed', error = 'interrupted by restart', finished_at = ? WHERE job_id = ? AND state = 'running'`, ts, job); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE spare_volumes SET state = 'failed', error = 'interrupted by restart', since = ? WHERE job_id = ? AND state = 'filling'`, ts, job)
		return err
	case "backup", "backup_scheduled", "restore", "database_load": // a load's own end is settled from its row (plan 0057)
	case "restore_test", "restore_test_scheduled":
		_, err := tx.ExecContext(ctx, `UPDATE restore_tests SET state = 'not_run', detail = ?, finished_at = ? WHERE job_id = ? AND state = 'running'`, RestoreTestInterrupted, ts, job)
		return err
	default:
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE backups SET state = 'failed', error = 'interrupted by restart', finished_at = ? WHERE job_id = ? AND state = 'running'`, ts, job); err != nil {
		return err
	}
	if kind != "restore" {
		return nil
	}
	// Without the backup taken first, the load never began (backup.runRestore): the database is
	// untouched and is not flagged.
	var loading int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM restores WHERE job_id = ? AND state = 'running' AND pre_backup_id IS NOT NULL`, job).Scan(&loading); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE restores SET state = 'failed', finished_at = ?, error = CASE WHEN pre_backup_id IS NULL
		THEN 'interrupted by restart: nothing was restored' ELSE 'interrupted by restart: the database may be half-restored' END
		WHERE job_id = ? AND state = 'running'`, ts, job); err != nil {
		return err
	}
	if loading == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE services SET needs_attention = ? WHERE id = (SELECT json_extract(payload_json, '$.service') FROM jobs WHERE id = ?)
		AND (needs_attention IS NULL OR needs_attention = ?)`, AttentionRestoreInterrupted, job, AttentionDeleteConfirmAgain)
	return err
}
