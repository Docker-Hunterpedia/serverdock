package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
)

// EnqueueHostUpdate queues a host_update job (plan 0030 D8) in one write transaction. It
// counts the rows of the kind that are queued OR running: when there is one, nothing is
// inserted and inserted is false (the action answers that as "a server update is already
// running"). Counting in the same transaction that inserts makes two concurrent requests
// insert exactly one row. The scheduler is woken for a new row.
func (s *Scheduler) EnqueueHostUpdate(ctx context.Context, payload json.RawMessage) (id int64, inserted bool, err error) {
	if len(payload) > 1024 || !json.Valid(payload) {
		return 0, false, invalid("the host update payload is not valid")
	}
	st := s.cfg.Store
	now := st.now()
	err = st.st.WriteTx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE kind = ? AND state IN ('queued', 'running')`, KindHostUpdate).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			inserted = false
			return nil
		}
		if err := pruneFinished(ctx, tx, now); err != nil {
			return err
		}
		res, e := tx.ExecContext(ctx, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts,
			run_after, timeout_s, created_at) VALUES (?, ?, 'queued', ?, ?, ?, ?, ?, 1, 1, ?, ?, ?)`,
			KindHostUpdate, HostUpdateLockKey, systemActor, systemActor, systemActor, FormatTime(now), string(payload), FormatTime(now), systemTimeout(KindHostUpdate), FormatTime(now))
		if e != nil {
			return e
		}
		id, e = res.LastInsertId()
		inserted = e == nil
		return e
	})
	if err == nil && inserted {
		s.Notify()
	}
	return id, inserted, err
}

// HostUpdateActive reports whether a host_update row is queued or running (the quick
// answer the actions give before they queue anything).
func (s *Store) HostUpdateActive(ctx context.Context) (bool, error) {
	var n int
	err := s.st.R.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE kind = ? AND state IN ('queued', 'running')`, KindHostUpdate).Scan(&n)
	return n > 0, err
}

// RunningHostUpdates lists the host_update rows left running by an earlier boot, with their
// payloads (the boot pass settles them, plan 0030 D8).
func (s *Store) RunningHostUpdates(ctx context.Context, bootID string) ([]RunningPayload, error) {
	rows, err := s.st.R.QueryContext(ctx, `SELECT id, payload_json FROM jobs WHERE kind = ? AND state = 'running' AND (boot_id IS NULL OR boot_id <> ?) ORDER BY id`, KindHostUpdate, bootID)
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

// RunningPayload is a running job's id and payload.
type RunningPayload struct {
	ID      int64
	Payload []byte
}
