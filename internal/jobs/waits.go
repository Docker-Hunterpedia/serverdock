package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// A deploy that names others in depends_on waits for their jobs (plan 0044, "Waiting for the
// database"): job_waits holds one row for each. Pick skips it until each has succeeded, a
// newer deploy takes over the followers of the one it replaces, and any other end of a job
// ends its followers, and theirs, in the same transaction. No timer: the end of the job that
// is waited for wakes the scheduler.

// NotStarted is why a deploy is not queued, or ends unstarted: the deploy of Ref that it
// waits for did not succeed.
type NotStarted struct{ Ref string }

func (e *NotStarted) Error() string { return "not started: " + e.Ref + " did not succeed" }

// notBlockedSQL is Pick's condition: no job it waits for is short of success.
const notBlockedSQL = ` AND NOT EXISTS (SELECT 1 FROM job_waits w JOIN jobs p ON p.id = w.after_job_id WHERE w.job_id = jobs.id AND p.state <> 'succeeded')`

// lockRef is "<project>/<service>" of a job's lock key, or the key itself.
func lockRef(ctx context.Context, tx *sql.Tx, lock string) string {
	ref := lock
	if id, ok := strings.CutPrefix(lock, "service:"); ok {
		_ = tx.QueryRowContext(ctx, `SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, id).Scan(&ref)
	}
	return ref
}

// addWaits records what job waits for, judged in the enqueue's own transaction: a
// predecessor that succeeded needs no row, one that was replaced stands for the newest deploy
// of its service, and one that ended any other way refuses the enqueue (*NotStarted).
func addWaits(ctx context.Context, tx *sql.Tx, job int64, after []int64) error {
	for _, p := range after {
		for {
			var state, lock string
			var reason sql.NullString
			err := tx.QueryRowContext(ctx, `SELECT state, lock_key, cancel_reason FROM jobs WHERE id = ?`, p).Scan(&state, &lock, &reason)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: the job %d that this deploy waits for is gone", ErrInvalid, p)
			}
			if err != nil {
				return err
			}
			// Replaced, or being replaced while it still runs.
			if (state == StateCancelled || state == StateRunning) && reason.String == ReasonSuperseded {
				var newest int64
				if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM jobs WHERE lock_key = ? AND kind = 'deploy' AND id <> ?`, lock, job).Scan(&newest); err != nil {
					return err
				}
				if newest > p {
					p = newest
					continue
				}
			}
			switch state {
			case StateSucceeded:
			case StateQueued, StateRunning:
				if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO job_waits(job_id, after_job_id) VALUES (?, ?)`, job, p); err != nil {
					return err
				}
			default:
				return &NotStarted{Ref: lockRef(ctx, tx, lock)}
			}
			break
		}
	}
	return nil
}

// moveFollowers gives the followers of a superseded job to the job that replaces it. A
// follower that the new job itself waits for, directly or through others, is not moved: the
// two would wait for each other for good. The newer file wins and that follower's wait is
// dropped. The new job's own waits are recorded before this runs (addWaits).
func moveFollowers(ctx context.Context, tx *sql.Tx, from, to int64) error {
	if _, err := tx.ExecContext(ctx, `WITH RECURSIVE ahead(id) AS (
			SELECT after_job_id FROM job_waits WHERE job_id = ?1
			UNION SELECT w.after_job_id FROM job_waits w JOIN ahead a ON w.job_id = a.id)
		DELETE FROM job_waits WHERE after_job_id = ?2 AND job_id IN (SELECT id FROM ahead)`, to, from); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE OR IGNORE job_waits SET after_job_id = ? WHERE after_job_id = ? AND job_id <> ?`, to, from, to); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM job_waits WHERE after_job_id = ?`, from)
	return err
}

// EndFollowersTx ends the jobs that wait for job, which ended without success; theirs end in
// turn. A follower has not started, so it is queued: a cancel of it ends its deploy row too.
func EndFollowersTx(ctx context.Context, tx *sql.Tx, job int64, now time.Time) error {
	rows, err := tx.QueryContext(ctx, `SELECT w.job_id FROM job_waits w JOIN jobs j ON j.id = w.job_id WHERE w.after_job_id = ? AND j.state = 'queued' ORDER BY w.job_id`, job)
	if err != nil {
		return err
	}
	defer rows.Close()
	var followers []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		followers = append(followers, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	if len(followers) == 0 {
		return nil
	}
	var lock string
	if err := tx.QueryRowContext(ctx, `SELECT lock_key FROM jobs WHERE id = ?`, job).Scan(&lock); err != nil {
		return err
	}
	why := (&NotStarted{Ref: lockRef(ctx, tx, lock)}).Error()
	for _, f := range followers {
		if err := cancelQueuedTx(ctx, tx, f, clip(why, 128), now); err != nil {
			return err
		}
	}
	return nil
}
