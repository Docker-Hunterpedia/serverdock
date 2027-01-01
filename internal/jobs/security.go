package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// Plan 0059: the download and reading of the security lists. Plan 0061: the check of one
// app's dependencies. Both are system jobs and long kinds; two waiting ones of one lock
// key are one job. They are of low priority: a build or a backup that a person
// started waits for at most the one that runs.
const (
	KindSecurityCheck = "security_check"
	SecurityLockKey   = "install:security"
	KindDepsCheck     = "deps_check"

	SecurityTimeoutS = 15 * 60
	DepsTimeoutS     = 5 * 60
)

// DepsLockKey is the lock key of one app's dependency check.
func DepsLockKey(service int64) string { return fmt.Sprintf("deps:%d", service) }

// SecurityPayload says what a security_check does.
type SecurityPayload struct {
	// Download false: only read the kept list again (after an update).
	Download bool `json:"download"`
}

// DepsPayload says what a deps_check does.
type DepsPayload struct {
	Service int64 `json:"service"`
	// Read true: read the lock file again; false: ask with the stored list.
	Read bool `json:"read"`
}

// EnqueueSecurity queues the job, or makes the waiting one do as much.
func (s *Scheduler) EnqueueSecurity(ctx context.Context, p SecurityPayload) error {
	return s.enqueueMerged(ctx, KindSecurityCheck, SecurityLockKey, SecurityTimeoutS, func(old []byte) (any, error) {
		var o SecurityPayload
		if old != nil {
			if err := json.Unmarshal(old, &o); err != nil {
				return nil, err
			}
		}
		return SecurityPayload{Download: p.Download || o.Download}, nil
	})
}

// EnqueueDeps queues the check of one app, or makes the waiting one do as much.
func (s *Scheduler) EnqueueDeps(ctx context.Context, p DepsPayload) error {
	if p.Service <= 0 {
		return invalid("service id")
	}
	return s.enqueueMerged(ctx, KindDepsCheck, DepsLockKey(p.Service), DepsTimeoutS, func(old []byte) (any, error) {
		var o DepsPayload
		if old != nil {
			if err := json.Unmarshal(old, &o); err != nil {
				return nil, err
			}
		}
		return DepsPayload{Service: p.Service, Read: p.Read || o.Read}, nil
	})
}

func (s *Scheduler) enqueueMerged(ctx context.Context, kind, lockKey string, timeoutS int, merge func(old []byte) (any, error)) error {
	st := s.cfg.Store
	now := st.now()
	err := st.st.WriteTx(ctx, func(tx *sql.Tx) error {
		var id int64
		var old string
		err := tx.QueryRowContext(ctx, `SELECT id, payload_json FROM jobs WHERE kind = ? AND lock_key = ? AND state = 'queued' ORDER BY id LIMIT 1`, kind, lockKey).Scan(&id, &old)
		found := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var prev []byte
		if found {
			prev = []byte(old)
		}
		v, err := merge(prev)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if found {
			_, err = tx.ExecContext(ctx, `UPDATE jobs SET payload_json = ? WHERE id = ?`, string(raw), id)
			return err
		}
		if err := pruneFinished(ctx, tx, now); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts,
			run_after, timeout_s, created_at, low_priority) VALUES (?, ?, 'queued', ?, ?, ?, ?, ?, 1, 1, ?, ?, ?, 1)`,
			kind, lockKey, systemActor, systemActor, systemActor, FormatTime(now), string(raw), FormatTime(now), timeoutS, FormatTime(now))
		return err
	})
	if err == nil {
		s.Notify()
	}
	return err
}

// Active reports whether a job of the lock key is queued or running.
func (s *Store) Active(ctx context.Context, lockKey string) (bool, error) {
	var n int
	err := s.st.R.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE lock_key = ? AND state IN ('queued', 'running')`, lockKey).Scan(&n)
	return n > 0, err
}
