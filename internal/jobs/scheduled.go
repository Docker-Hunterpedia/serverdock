package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Scheduled backups (plan 0008 D14): the next run of a database's backup schedule is
// one queued job of kind backup_scheduled, run as the system, holding the service's
// lock key (so it never runs beside a deploy, a restart or a restore of it). It
// waits on the scheduler's one "next due" timer like every other job: there is no
// cron timer of its own. When it ends, the backup code queues the next one.

// ScheduledPayload is the payload of a backup_scheduled job.
type ScheduledPayload struct {
	Service int64 `json:"service"`
}

// BackupJobTimeoutS bounds a backup or restore job: the agent op's own bound (6 h)
// twice (a restore runs a pre-restore backup first), plus a margin.
const BackupJobTimeoutS = 13 * 3600

// EnqueueScheduledBackup queues the next scheduled backup of a service at runAfter.
// At most one is queued per service: when one already is, it is moved to runAfter
// (a schedule change) and the bool is false.
func (s *Store) EnqueueScheduledBackup(ctx context.Context, service int64, runAfter time.Time) (int64, bool, error) {
	if service < 1 {
		return 0, false, invalid("service must be a positive id")
	}
	now := s.now()
	if runAfter.Before(now) {
		runAfter = now
	}
	lock := LockKey(service)
	payload, _ := json.Marshal(ScheduledPayload{Service: service})
	var id int64
	inserted := false
	err := s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		qerr := tx.QueryRowContext(ctx, `SELECT id FROM jobs WHERE kind = ? AND lock_key = ? AND state = 'queued' ORDER BY id LIMIT 1`, KindBackupScheduled, lock).Scan(&id)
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
			KindBackupScheduled, lock, systemActor, systemActor, systemActor, FormatTime(now), string(payload), FormatTime(runAfter), BackupJobTimeoutS, FormatTime(now))
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		inserted = err == nil
		return err
	})
	return id, inserted, err
}

// DropScheduledBackup removes the queued scheduled backup of a service (the schedule
// was cleared). A running one is left to finish.
func (s *Store) DropScheduledBackup(ctx context.Context, service int64) error {
	return s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM jobs WHERE kind = ? AND lock_key = ? AND state = 'queued'`, KindBackupScheduled, LockKey(service))
		return err
	})
}

// QueuedScheduledBackup returns when the next scheduled backup of a service is due.
func (s *Store) QueuedScheduledBackup(ctx context.Context, service int64) (time.Time, bool, error) {
	var v string
	err := s.st.R.QueryRowContext(ctx, `SELECT run_after FROM jobs WHERE kind = ? AND lock_key = ? AND state = 'queued' ORDER BY id LIMIT 1`, KindBackupScheduled, LockKey(service)).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	t, err := ParseTime(v)
	return t, err == nil, err
}

// EnqueueScheduledBackup on the scheduler wakes it so its timer is re-armed.
func (s *Scheduler) EnqueueScheduledBackup(ctx context.Context, service int64, runAfter time.Time) (int64, bool, error) {
	id, ins, err := s.cfg.Store.EnqueueScheduledBackup(ctx, service, runAfter)
	if err == nil {
		s.Notify()
	}
	return id, ins, err
}

// DropScheduledBackup on the scheduler (no wake needed: one fewer timer).
func (s *Scheduler) DropScheduledBackup(ctx context.Context, service int64) error {
	return s.cfg.Store.DropScheduledBackup(ctx, service)
}

// Store returns the scheduler's store.
func (s *Scheduler) Store() *Store { return s.cfg.Store }
