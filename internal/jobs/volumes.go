package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Scheduled volume copies (plan 0042): like a scheduled database backup, the next run of a
// volume's schedule is one queued job under the service's lock key, run as the system. There is
// at most one queued per service and volume, so a database's dump schedule and two volume
// schedules of one service do not push each other out.

// VolumePayload is the payload of a volume_backup_scheduled job.
type VolumePayload struct {
	Service int64  `json:"service"`
	Volume  string `json:"volume"`
}

const queuedVolumeSQL = ` FROM jobs WHERE kind = ? AND lock_key = ? AND state = 'queued' AND json_extract(payload_json, '$.volume') = ? ORDER BY id LIMIT 1`

func checkVolumeJob(service int64, volume string) error {
	if service < 1 || volume == "" || len(volume) > 64 {
		return invalid("a scheduled volume backup needs a service and a volume")
	}
	return nil
}

// EnqueueScheduledVolumeBackup queues the next scheduled copy of a volume at runAfter. When one
// is already queued it is moved to runAfter and the bool is false.
func (s *Store) EnqueueScheduledVolumeBackup(ctx context.Context, service int64, volume string, runAfter time.Time) (int64, bool, error) {
	if err := checkVolumeJob(service, volume); err != nil {
		return 0, false, err
	}
	now := s.now()
	if runAfter.Before(now) {
		runAfter = now
	}
	lock := LockKey(service)
	payload, _ := json.Marshal(VolumePayload{Service: service, Volume: volume})
	var id int64
	inserted := false
	err := s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		inserted = false
		if err := Held(ctx, tx, service, 0); errors.Is(err, ErrHeld) {
			return nil // nothing is scheduled for a held app
		} else if err != nil {
			return err
		}
		qerr := tx.QueryRowContext(ctx, `SELECT id`+queuedVolumeSQL, KindVolumeBackupScheduled, lock, volume).Scan(&id)
		switch {
		case qerr == nil:
			_, err := tx.ExecContext(ctx, `UPDATE jobs SET run_after = ? WHERE id = ?`, FormatTime(runAfter), id)
			return err
		case !errors.Is(qerr, sql.ErrNoRows):
			return qerr
		}
		if err := pruneFinished(ctx, tx, now); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts,
			run_after, timeout_s, created_at) VALUES (?, ?, 'queued', ?, ?, ?, ?, ?, 1, 1, ?, ?, ?)`,
			KindVolumeBackupScheduled, lock, systemActor, systemActor, systemActor, FormatTime(now), string(payload), FormatTime(runAfter), BackupJobTimeoutS, FormatTime(now))
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		inserted = err == nil
		return err
	})
	return id, inserted, err
}

// DropScheduledVolumeBackup removes the queued scheduled copy of a volume. A running one is left
// to finish.
func (s *Store) DropScheduledVolumeBackup(ctx context.Context, service int64, volume string) error {
	return s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM jobs WHERE kind = ? AND lock_key = ? AND state = 'queued' AND json_extract(payload_json, '$.volume') = ?`,
			KindVolumeBackupScheduled, LockKey(service), volume)
		return err
	})
}

// QueuedScheduledVolumeBackup returns when the next scheduled copy of a volume is due.
func (s *Store) QueuedScheduledVolumeBackup(ctx context.Context, service int64, volume string) (time.Time, bool, error) {
	var v string
	err := s.st.R.QueryRowContext(ctx, `SELECT run_after`+queuedVolumeSQL, KindVolumeBackupScheduled, LockKey(service), volume).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	t, err := ParseTime(v)
	return t, err == nil, err
}

// EnqueueScheduledVolumeBackup on the scheduler wakes it so its timer is re-armed.
func (s *Scheduler) EnqueueScheduledVolumeBackup(ctx context.Context, service int64, volume string, runAfter time.Time) (int64, bool, error) {
	id, ins, err := s.cfg.Store.EnqueueScheduledVolumeBackup(ctx, service, volume, runAfter)
	if err == nil {
		s.Notify()
	}
	return id, ins, err
}

// DropScheduledVolumeBackup on the scheduler (no wake needed).
func (s *Scheduler) DropScheduledVolumeBackup(ctx context.Context, service int64, volume string) error {
	return s.cfg.Store.DropScheduledVolumeBackup(ctx, service, volume)
}
