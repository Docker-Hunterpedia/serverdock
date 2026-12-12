package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// RestartPoint is one detected restart: what it was (docker, server or docker_connection)
// and when.
type RestartPoint struct {
	What string `json:"what"`
	At   string `json:"at"` // RFC 3339
	// Unknown is set when the time of the restart was not known: At is then when it was noticed.
	Unknown bool `json:"unknown,omitempty"`
}

// RestartCheckPayload is the payload of a restart_check job (plan 0023 D8).
type RestartCheckPayload struct {
	First  RestartPoint `json:"first"`
	Latest RestartPoint `json:"latest"`
	Events int          `json:"events"`
}

// EnqueueRestartCheck queues the check to run delay after now, in one write transaction.
//
//   - No restart_check row is queued: one is inserted, with first = latest = ev.
//   - One is queued (a second restart inside the window): it is updated in the same
//     transaction. run_after moves to now + delay, latest becomes ev, events grows by one
//     and first stays. The check therefore runs delay after the latest restart.
//   - A row that is already running is not touched: a new queued row is inserted (the same
//     lock key, so it runs after the running one), and the second restart gets its own check.
//
// The generic "earliest wins" rule of EnqueueSystem is wrong for this kind, so it is not used.
// The scheduler is woken, so its next-due timer moves to the later run_after.
func (s *Scheduler) EnqueueRestartCheck(ctx context.Context, ev RestartPoint, delay time.Duration) (id int64, inserted bool, err error) {
	if delay < 0 || delay > time.Hour {
		return 0, false, invalid("the restart check delay is out of range")
	}
	st := s.cfg.Store
	now := st.now()
	runAfter := now.Add(delay)
	err = st.st.WriteTx(ctx, func(tx *sql.Tx) error {
		var payload string
		qerr := tx.QueryRowContext(ctx, `SELECT id, payload_json FROM jobs WHERE kind = ? AND state = 'queued' ORDER BY id LIMIT 1`, KindRestartCheck).Scan(&id, &payload)
		switch {
		case qerr == nil:
			var p RestartCheckPayload
			if json.Unmarshal([]byte(payload), &p) != nil || p.First.What == "" {
				p = RestartCheckPayload{First: ev}
			}
			p.Latest, p.Events = ev, p.Events+1
			raw, _ := json.Marshal(p)
			_, e := tx.ExecContext(ctx, `UPDATE jobs SET run_after = ?, payload_json = ? WHERE id = ?`, FormatTime(runAfter), string(raw), id)
			inserted = false
			return e
		case !errors.Is(qerr, sql.ErrNoRows):
			return qerr
		}
		if err := pruneFinished(ctx, tx, now); err != nil {
			return err
		}
		raw, _ := json.Marshal(RestartCheckPayload{First: ev, Latest: ev, Events: 1})
		res, e := tx.ExecContext(ctx, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts,
			run_after, timeout_s, created_at) VALUES (?, ?, 'queued', ?, ?, ?, ?, ?, 1, 1, ?, ?, ?)`,
			KindRestartCheck, RestartCheckLockKey, systemActor, systemActor, systemActor, FormatTime(now), string(raw), FormatTime(runAfter), systemTimeout(KindRestartCheck), FormatTime(now))
		if e != nil {
			return e
		}
		id, e = res.LastInsertId()
		inserted = e == nil
		return e
	})
	if err == nil {
		s.Notify()
	}
	return id, inserted, err
}
