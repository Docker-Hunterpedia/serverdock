package jobs

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// System jobs (plan 0006 D10a): install-wide work nobody queued, run as the system
// actor through the existing scheduler and its one timer. There are two kinds, at most
// one queued row of each. They hold the lock key SystemLockKey, so they never run
// together, and a deploy never waits for them.
const (
	KindDomainsPause  = "domains_pause"
	KindDomainsResume = "domains_resume"
	SystemLockKey     = "install:domains"

	// systemActor is what the actor columns say: no user, token or session.
	systemActor = "system"
)

// IsSystemKind reports whether kind is a system job kind.
func IsSystemKind(kind string) bool {
	return kind == KindDomainsPause || kind == KindDomainsResume
}

// EnqueueSystem queues a system job of kind to run at runAfter. At most one row of a
// kind is queued: when one already is, the earlier of the two times wins (a debounce
// for the pause, "the earliest paused_until" for the resume), and the returned bool is
// false. Finished rows are pruned like every job's.
func (s *Store) EnqueueSystem(ctx context.Context, kind string, runAfter time.Time) (id int64, inserted bool, err error) {
	if !IsSystemKind(kind) {
		return 0, false, invalid("not a system job kind %q", kind)
	}
	now := s.now()
	if runAfter.IsZero() || runAfter.Before(now) {
		runAfter = now
	}
	err = s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		inserted = false
		var cur string
		qerr := tx.QueryRowContext(ctx, `SELECT id, run_after FROM jobs WHERE kind = ? AND state = 'queued' ORDER BY id LIMIT 1`, kind).Scan(&id, &cur)
		switch {
		case qerr == nil:
			if have, perr := ParseTime(cur); perr == nil && !runAfter.Before(have) {
				return nil
			}
			_, e := tx.ExecContext(ctx, `UPDATE jobs SET run_after = ? WHERE id = ?`, FormatTime(runAfter), id)
			return e
		case !errors.Is(qerr, sql.ErrNoRows):
			return qerr
		}
		if err := pruneFinished(ctx, tx, now); err != nil {
			return err
		}
		res, e := tx.ExecContext(ctx, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts,
			run_after, timeout_s, created_at) VALUES (?, ?, 'queued', ?, ?, ?, ?, '{}', 1, 1, ?, 300, ?)`,
			kind, SystemLockKey, systemActor, systemActor, systemActor, FormatTime(now), FormatTime(runAfter), FormatTime(now))
		if e != nil {
			return e
		}
		id, e = res.LastInsertId()
		inserted = e == nil
		return e
	})
	return id, inserted, err
}

// QueuedSystem returns the run_after of the queued job of kind, if there is one.
func (s *Store) QueuedSystem(ctx context.Context, kind string) (time.Time, bool, error) {
	var v string
	err := s.st.R.QueryRowContext(ctx, `SELECT run_after FROM jobs WHERE kind = ? AND state = 'queued' ORDER BY id LIMIT 1`, kind).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	t, err := ParseTime(v)
	return t, err == nil, err
}

// EnqueueSystem on the scheduler wakes it, so the timer is re-armed for the new time.
func (s *Scheduler) EnqueueSystem(ctx context.Context, kind string, runAfter time.Time) (int64, bool, error) {
	id, ins, err := s.cfg.Store.EnqueueSystem(ctx, kind, runAfter)
	if err == nil {
		s.Notify()
	}
	return id, ins, err
}
