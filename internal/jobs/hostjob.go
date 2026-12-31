package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// A job that changes the server through the root helper (plan 0049, D3), and the one check
// that it shares with a server update and the self-update: only one of the three at a time.

// HostBusyError says which of the three is queued or running.
type HostBusyError struct{ Kind string }

func (e *HostBusyError) Error() string {
	return fmt.Sprintf("jobs: a job of kind %s is queued or running", e.Kind)
}

// hostOpTx refuses when one of kinds is queued or running. It is asked inside the write
// transaction that inserts, so two requests at once insert one row.
func hostOpTx(ctx context.Context, tx *sql.Tx, kinds ...string) error {
	for _, k := range kinds {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE kind = ? AND state IN ('queued', 'running')`, k).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return &HostBusyError{Kind: k}
		}
	}
	return nil
}

// maxHostJobPayload holds a public SSH key of the largest RSA.
const maxHostJobPayload = 12 << 10

// EnqueueHostJob queues a host_job. It returns a *HostBusyError when another of the three is
// queued or running.
func (s *Scheduler) EnqueueHostJob(ctx context.Context, payload json.RawMessage) (id int64, err error) {
	if len(payload) > maxHostJobPayload || !json.Valid(payload) {
		return 0, invalid("the server job payload is not valid")
	}
	st := s.cfg.Store
	now := st.now()
	err = st.st.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := hostOpTx(ctx, tx, KindHostJob, KindHostUpdate, KindUpdate, KindStateRestore); err != nil {
			return err
		}
		if err := pruneFinished(ctx, tx, now); err != nil {
			return err
		}
		res, e := tx.ExecContext(ctx, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts,
			run_after, timeout_s, created_at) VALUES (?, ?, 'queued', ?, ?, ?, ?, ?, 1, 1, ?, ?, ?)`,
			KindHostJob, HostJobLockKey, systemActor, systemActor, systemActor, FormatTime(now), string(payload), FormatTime(now), systemTimeout(KindHostJob), FormatTime(now))
		if e != nil {
			return e
		}
		id, e = res.LastInsertId()
		return e
	})
	if err == nil {
		s.Notify()
	}
	return id, err
}

// RequeueHostJob puts a host_job that an earlier ServerDock left running back in the queue,
// with the payload that makes it follow root's record instead of asking again.
func (s *Store) RequeueHostJob(ctx context.Context, id int64, payload json.RawMessage) (bool, error) {
	if len(payload) > maxHostJobPayload || !json.Valid(payload) {
		return false, invalid("the server job payload is not valid")
	}
	var n int64
	err := s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE jobs SET state = 'queued', run_after = ?, boot_id = NULL, started_at = NULL, request_id = NULL, payload_json = ?
			WHERE id = ? AND kind = ? AND state = 'running'`, FormatTime(s.now()), string(payload), id, KindHostJob)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n == 1, err
}

// HostJobActive reports whether a host_job row is queued or running.
func (s *Store) HostJobActive(ctx context.Context) (bool, error) {
	var n int
	err := s.st.R.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE kind = ? AND state IN ('queued', 'running')`, KindHostJob).Scan(&n)
	return n > 0, err
}

// RunningHostJobs lists the host_job rows left running by an earlier boot.
func (s *Store) RunningHostJobs(ctx context.Context, bootID string) ([]RunningPayload, error) {
	rows, err := s.st.R.QueryContext(ctx, `SELECT id, payload_json FROM jobs WHERE kind = ? AND state = 'running' AND (boot_id IS NULL OR boot_id <> ?) ORDER BY id`, KindHostJob, bootID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunningPayload
	for rows.Next() {
		var r RunningPayload
		var p string
		if err := rows.Scan(&r.ID, &p); err != nil {
			return nil, err
		}
		r.Payload = []byte(p)
		out = append(out, r)
	}
	return out, rows.Err()
}

// HostJobRow is the newest host_job row.
type HostJobRow struct {
	ID      int64
	State   string
	Error   string
	Payload []byte
}

// LatestHostJob returns the newest host_job.
func (s *Store) LatestHostJob(ctx context.Context) (HostJobRow, bool, error) {
	var j HostJobRow
	var e sql.NullString
	var p string
	err := s.st.R.QueryRowContext(ctx, `SELECT id, state, error, payload_json FROM jobs WHERE kind = ? ORDER BY id DESC LIMIT 1`, KindHostJob).Scan(&j.ID, &j.State, &e, &p)
	if errors.Is(err, sql.ErrNoRows) {
		return HostJobRow{}, false, nil
	}
	j.Error, j.Payload = e.String, []byte(p)
	return j, err == nil, err
}
