package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// An adoption (plan 0044, D) holds the services it made: from the row that makes each one
// until the adoption is adopted or closed, nothing but the adoption's own jobs may queue
// work for them, run it, or change them. An adoption that did not finish is given back by one
// job, adopt_return, and there is one way to get there: ReturnTx. No timer: the end of the
// job adopt, or the next start, is what calls it.

// The states of an adoption.
const (
	AdoptionQueued    = "queued"
	AdoptionCreating  = "creating"
	AdoptionStopping  = "stopping"
	AdoptionCopying   = "copying"
	AdoptionStarting  = "starting"
	AdoptionAdopted   = "adopted"
	AdoptionReturning = "returning"
	AdoptionReturned  = "returned"
	AdoptionAttention = "attention"
	AdoptionClosed    = "closed"
)

// WorkingAdoptionSQL lists the states in which an adoption has work to do.
const WorkingAdoptionSQL = `('queued', 'creating', 'stopping', 'copying', 'starting', 'returning')`

func workingAdoption(state string) bool {
	switch state {
	case AdoptionQueued, AdoptionCreating, AdoptionStopping, AdoptionCopying, AdoptionStarting, AdoptionReturning:
		return true
	}
	return false
}

// AdoptLockKey is the lock of both adoption jobs: one adoption moves at a time. No service's
// lock: the step deploy takes that one.
const AdoptLockKey = "adopt"

// ReturnAttempts is how often a return is tried before the adoption wants attention.
const ReturnAttempts = 10

const returnTimeoutS = 3600

// ReturnPayload is the payload of a job adopt_return. From is the state a person asked from
// (adopted or attention): the adoption has it again when the job ends before it ever ran.
type ReturnPayload struct {
	Adoption int64  `json:"adoption"`
	From     string `json:"from,omitempty"`
}

// HeldError says that a service belongs to an adoption.
type HeldError struct {
	Adoption      int64
	State, Source string
}

// ErrHeld matches every HeldError.
var ErrHeld = errors.New("jobs: the app belongs to an adoption")

func (e *HeldError) Is(t error) bool { return t == ErrHeld }

func (e *HeldError) Error() string {
	what := "the adoption of " + agent.CleanText(e.Source, 64)
	switch e.State {
	case AdoptionReturned:
		return "this app was given back to " + agent.CleanText(e.Source, 64) + ": all that is left is to delete it"
	case AdoptionAttention:
		return what + " needs attention: finish or close it on its page first"
	}
	return what + " is not finished (" + e.State + "): wait until it ends"
}

// RowQuerier is *sql.DB or *sql.Tx.
type RowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Held is nil unless service belongs to an adoption that is neither adopted nor closed and
// job (0: none) is not one of that adoption's own, its job_id or step_job_id. Then it is a
// *HeldError.
func Held(ctx context.Context, q RowQuerier, service, job int64) error {
	e := &HeldError{}
	err := q.QueryRowContext(ctx, `SELECT a.id, a.state, a.source_name FROM adoption_containers c JOIN adoptions a ON a.id = c.adoption_id
		WHERE c.service_id = ?1 AND a.state NOT IN ('adopted', 'closed') AND NOT (?2 <> 0 AND (a.job_id IS ?2 OR a.step_job_id IS ?2)) LIMIT 1`, service, job).
		Scan(&e.Adoption, &e.State, &e.Source)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	return e
}

// notHeldSQL is Pick's condition: the job's service is not held, or the job is the
// adoption's own. A returned service can be deleted.
const notHeldSQL = ` AND NOT EXISTS (SELECT 1 FROM adoption_containers c JOIN adoptions a ON a.id = c.adoption_id
	WHERE 'service:' || c.service_id = jobs.lock_key AND a.state NOT IN ('adopted', 'closed') AND a.job_id IS NOT jobs.id AND a.step_job_id IS NOT jobs.id
	AND NOT (a.state = 'returned' AND jobs.kind = 'service_delete'))`

// returnFirstSQL is Pick's order: a return first, then the deploy an adoption waits for, so
// that other apps do not lengthen an outage.
const returnFirstSQL = `kind <> 'adopt_return', NOT EXISTS (SELECT 1 FROM adoptions a WHERE a.step_job_id = jobs.id), `

// AdoptionUnderWay says that an adoption is in a working state: a ServerDock update waits,
// since a paused scheduler would never run its next deploy.
func AdoptionUnderWay(ctx context.Context, q RowQuerier) (bool, error) {
	var yes bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM adoptions WHERE state IN `+WorkingAdoptionSQL+`)`).Scan(&yes)
	return yes, err
}

// ReturnTx sends adoption the way back, in the caller's transaction: the state becomes
// returning, the queued jobs of all its services are cancelled, the running ones flagged,
// and a job adopt_return is queued, by the person by (the zero Actor: the system). from the
// states adopted and attention it can only be a person's or a restart's. It returns the
// running jobs it flagged, for the scheduler to cancel after the commit. Calling it again
// while the return is queued or running changes nothing.
func ReturnTx(ctx context.Context, tx *sql.Tx, adoption int64, by Actor, now time.Time) (running []int64, err error) {
	var state string
	var old sql.NullInt64
	var oldKind, oldState sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT a.state, a.job_id, j.kind, j.state FROM adoptions a LEFT JOIN jobs j ON j.id = a.job_id WHERE a.id = ?`, adoption).
		Scan(&state, &old, &oldKind, &oldState)
	if err != nil {
		return nil, err
	}
	if state == AdoptionReturned || state == AdoptionClosed {
		return nil, invalid("adoption %d is %s", adoption, state)
	}
	if oldKind.String == KindAdoptReturn && (oldState.String == StateQueued || oldState.String == StateRunning) {
		return nil, nil
	}
	p := ReturnPayload{Adoption: adoption}
	system := by == (Actor{})
	if system {
		by = Actor{Kind: "system", ID: "system", Blob: SystemActorBlob}
	} else {
		if err := by.validate(); err != nil {
			return nil, err
		}
		if state == AdoptionAdopted || state == AdoptionAttention {
			p.From = state
		}
	}
	payload, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	n := NewJob{Kind: KindAdoptReturn, LockKey: AdoptLockKey, Actor: by, Payload: payload, MaxAttempts: ReturnAttempts, TimeoutS: returnTimeoutS}
	job, err := insertJob(ctx, tx, n, now)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE adoptions SET state = 'returning', step_job_id = NULL, job_id = ? WHERE id = ?`, job, adoption); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, state, kind FROM jobs WHERE state IN ('queued', 'running') AND (id = ?1 OR lock_key IN
		(SELECT 'service:' || service_id FROM adoption_containers WHERE adoption_id = ?2 AND service_id IS NOT NULL)) ORDER BY id`, old.Int64, adoption)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type found struct {
		id          int64
		state, kind string
	}
	var jobs []found
	for rows.Next() {
		var f found
		if err := rows.Scan(&f.id, &f.state, &f.kind); err != nil {
			return nil, err
		}
		jobs = append(jobs, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	const why = "the adoption is going back"
	for _, f := range jobs {
		if f.state == StateRunning {
			if _, err := tx.ExecContext(ctx, `UPDATE jobs SET cancel_requested = 1, cancel_reason = COALESCE(cancel_reason, ?) WHERE id = ?`, why, f.id); err != nil {
				return nil, err
			}
			running = append(running, f.id)
			continue
		}
		// A queued scheduled backup stays: Pick refuses it while the service is held, and
		// cancelling it would switch the schedule off until the next start.
		if f.kind == KindBackupScheduled || f.kind == KindVolumeBackupScheduled {
			continue
		}
		// One may have ended as the follower of an earlier one.
		var still string
		if err := tx.QueryRowContext(ctx, `SELECT state FROM jobs WHERE id = ?`, f.id).Scan(&still); err != nil {
			return nil, err
		}
		if still == StateQueued {
			if err := cancelQueuedTx(ctx, tx, f.id, why, now); err != nil {
				return nil, err
			}
		}
	}
	return running, nil
}

// ReturnWorkingTx is the start's rule: every adoption in a working state goes back, by the
// system, before the scheduler runs. One whose return is still queued keeps it.
func ReturnWorkingTx(ctx context.Context, tx *sql.Tx, now time.Time) error {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM adoptions WHERE state IN `+WorkingAdoptionSQL+` ORDER BY id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, id := range ids {
		// After a hard kill nobody could say why.
		if _, err := tx.ExecContext(ctx, `UPDATE adoptions SET reason = COALESCE(reason, 'ServerDock was restarted') WHERE id = ? AND state != 'returning'`, id); err != nil {
			return err
		}
		if _, err := ReturnTx(ctx, tx, id, Actor{}, now); err != nil {
			return fmt.Errorf("jobs: returning adoption %d: %w", id, err)
		}
	}
	return nil
}

// endAdoptionJobTx is what the end of an adoption's job means, in the transaction that ends
// it, however it ends: an error, a panic, the limit, a cancel while queued.
//
//   - adopt, leaving a working state: the adoption goes back.
//   - adopt_return that ends with the adoption still returning, however it ends (one that
//     succeeded has set returned first): attention, and the services stay held. One a person
//     asked for that never ran gives the adoption its earlier state again.
func endAdoptionJobTx(ctx context.Context, tx *sql.Tx, job int64, now time.Time) ([]int64, error) {
	var kind, actor, payload, state string
	var attempt int
	var adoption int64
	err := tx.QueryRowContext(ctx, `SELECT j.kind, j.actor_kind, j.payload_json, j.attempt, a.id, a.state FROM jobs j JOIN adoptions a ON a.job_id = j.id WHERE j.id = ?`, job).
		Scan(&kind, &actor, &payload, &attempt, &adoption, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	switch {
	case kind == KindAdopt && workingAdoption(state):
		return ReturnTx(ctx, tx, adoption, Actor{}, now)
	case kind == KindAdoptReturn && state == AdoptionReturning:
		to := AdoptionAttention
		var p ReturnPayload
		// Never ran: still its first attempt and no start.
		var ran bool
		if err := tx.QueryRowContext(ctx, `SELECT started_at IS NOT NULL FROM jobs WHERE id = ?`, job).Scan(&ran); err != nil {
			return nil, err
		}
		if !ran && attempt == 1 && actor != "system" && json.Unmarshal([]byte(payload), &p) == nil && (p.From == AdoptionAdopted || p.From == AdoptionAttention) {
			to = p.From
		}
		_, err := tx.ExecContext(ctx, `UPDATE adoptions SET state = ?1, finished_at = CASE WHEN ?1 = 'attention' THEN ?2 ELSE finished_at END WHERE id = ?3`,
			to, FormatTime(now), adoption)
		if err != nil || to != AdoptionAttention {
			return nil, err
		}
		return nil, RecordAttentionTx(ctx, tx, adoption, now)
	}
	return nil, nil
}
