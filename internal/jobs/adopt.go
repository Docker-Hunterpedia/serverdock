package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// Plan 0044, D: the one way a job adopt is queued. It does not wait its turn: the person's
// fresh two-factor confirmation has to still count when it runs, and an outage must not start
// at a moment nobody chose (SHOULD 1).

// AdoptPayload is the payload of a job adopt. It holds nothing else: what the person chose is
// in the adoption's rows.
type AdoptPayload struct {
	Adoption int64 `json:"adoption"`
}

// ErrAdoptBusy says why an adoption cannot start now.
var ErrAdoptBusy = errors.New("jobs: an adoption cannot start now")

// BusyError is ErrAdoptBusy with what is in the way.
type BusyError struct{ What string }

func (e *BusyError) Error() string {
	return e.What + ": an adoption cannot start now, try again when it has finished"
}

// Is matches ErrAdoptBusy.
func (e *BusyError) Is(t error) bool { return t == ErrAdoptBusy }

// adoptBusy refuses while another adoption is under way, or a long job or an update job runs
// or is queued and due. A job queued for later does not count: housekeeping and schedules
// always are.
func adoptBusy(ctx context.Context, tx *sql.Tx, adoption int64, now string) error {
	var other bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM adoptions WHERE id <> ? AND state IN `+WorkingAdoptionSQL+`)`, adoption).Scan(&other)
	if err != nil {
		return err
	}
	if other {
		return &BusyError{"another adoption is under way"}
	}
	var kind string
	err = tx.QueryRowContext(ctx, `SELECT kind FROM jobs WHERE (kind IN `+longKindsSQL()+` OR kind IN (?, ?, ?))
		AND (state = 'running' OR state = 'queued' AND run_after <= ?) LIMIT 1`, KindUpdate, KindHostUpdate, KindAdoptReturn, now).Scan(&kind)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	return &BusyError{"a job of kind " + kind + " is running or waiting to run"}
}

// EnqueueAdoptTx queues the job of adoption, whose row the caller inserted in this
// transaction, and writes its id to adoptions.job_id. confirm is what the person typed.
func EnqueueAdoptTx(ctx context.Context, s *Store, tx *sql.Tx, adoption int64, actor Actor, confirm string, timeoutS int) (int64, error) {
	payload, err := json.Marshal(AdoptPayload{adoption})
	if err != nil {
		return 0, err
	}
	n := NewJob{Kind: KindAdopt, LockKey: AdoptLockKey, Actor: actor, Confirm: confirm, Payload: payload, MaxAttempts: 1, TimeoutS: timeoutS}
	if err := n.validate(); err != nil {
		return 0, err
	}
	now := s.now()
	if err := adoptBusy(ctx, tx, adoption, FormatTime(now)); err != nil {
		return 0, err
	}
	if err := pruneFinished(ctx, tx, now); err != nil {
		return 0, err
	}
	job, err := insertJob(ctx, tx, n, now)
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE adoptions SET job_id = ? WHERE id = ?`, job, adoption)
	return job, err
}
