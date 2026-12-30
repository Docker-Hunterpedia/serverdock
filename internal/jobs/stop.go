package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Stop and Start of a service (plan 0052). The wanted state is written in the transaction
// that queues the job, before any container is touched, so that nothing brings the service
// up between the two. The last wish wins: a waiting Stop or Start is replaced.

// ReasonStopped is the cancel reason of the work a Stop cancels.
const ReasonStopped = "the service was stopped"

// reasonReplaced is the cancel reason of a waiting Stop or Start that a newer one replaced.
const reasonReplaced = "replaced by a newer stop or start"

// ErrBusyData refuses a Stop while the service's data is being restored or switched.
var ErrBusyData = errors.New("jobs: the service's data is being restored or switched")

const stopAlreadyWaits = "an administrator already stopped this service and the Stop is waiting to run; there is nothing more to do"

// stopAttempts is how often a Stop is tried before it shows as failed.
const stopAttempts = 3

// StoppedMessage refuses work that needs a stopped service's containers.
const StoppedMessage = "the service is stopped: start it first"

// RefuseStopped is StoppedMessage for a service that is wanted stopped.
func RefuseStopped(ctx context.Context, q RowQuerier, service int64) error {
	var stopped bool
	err := q.QueryRowContext(ctx, `SELECT stopped_at IS NOT NULL FROM services WHERE id = ?`, service).Scan(&stopped)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if stopped {
		return actions.Conflict("%s", StoppedMessage)
	}
	return nil
}

// refuseStoppedLock is RefuseStopped for the service a lock key names.
func refuseStoppedLock(ctx context.Context, q RowQuerier, lock string) error {
	id, err := strconv.ParseInt(strings.TrimPrefix(lock, "service:"), 10, 64)
	if err != nil {
		return invalid("lock key must be service:<id>")
	}
	return RefuseStopped(ctx, q, id)
}

// PowerJob is a Stop or a Start to queue.
type PowerJob struct {
	ServiceID int64
	Actor     Actor
	TimeoutS  int
	// ByAdmin, of a Stop: an administrator asked (or an administrator's admin token).
	ByAdmin bool
	// InTx runs inside the write transaction before anything is changed; an error from it
	// rolls everything back.
	InTx func(ctx context.Context, tx *sql.Tx) error
}

// Powered is the result of EnqueueStop and EnqueueStart.
type Powered struct {
	JobID int64
	// CancelRunning are running jobs flagged cancel_requested; the caller closes their
	// in-memory cancel.
	CancelRunning []int64
	// Cancelled are queued jobs that ended.
	Cancelled []int64
}

func (s *Store) enqueuePower(ctx context.Context, kind string, n PowerJob) (Powered, error) {
	lock := LockKey(n.ServiceID)
	nj := NewJob{Kind: kind, LockKey: lock, Actor: n.Actor, TimeoutS: n.TimeoutS, Payload: powerPayload(n.ServiceID)}
	if kind == KindServiceStop {
		nj.MaxAttempts = stopAttempts
	}
	var out Powered
	if err := nj.validate(); err != nil {
		return out, err
	}
	err := s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		out = Powered{}
		now := s.now()
		if err := refusePending(ctx, tx, kind, lock); err != nil {
			return err
		}
		if kind == KindServiceStop {
			var busy bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM jobs WHERE lock_key = ? AND state IN ('queued', 'running')
				AND kind IN ('data_deploy', 'restore', 'volume_restore', 'database_load', 'volume_load'))`, lock).Scan(&busy); err != nil {
				return err
			}
			if busy {
				return ErrBusyData
			}
			// A member's Stop never takes the place of an administrator's that still waits:
			// the job, its audit entry and its notice would name the member.
			if !n.ByAdmin {
				var waits bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM jobs j, services s WHERE j.lock_key = ?1 AND j.kind = 'service_stop'
					AND j.state = 'queued' AND s.id = ?2 AND s.stopped_by_admin = 1)`, lock, n.ServiceID).Scan(&waits); err != nil {
					return err
				}
				if waits {
					return actions.Conflict("%s", stopAlreadyWaits)
				}
			}
		}
		if n.InTx != nil {
			if err := n.InTx(ctx, tx); err != nil {
				return err
			}
		}
		if err := pruneFinished(ctx, tx, now); err != nil {
			return err
		}
		if err := s.clearWay(ctx, tx, kind, lock, now, &out); err != nil {
			return err
		}
		id, err := insertJob(ctx, tx, nj, now)
		if err != nil {
			return err
		}
		out.JobID = id
		if kind == KindServiceStart {
			_, err = tx.ExecContext(ctx, `UPDATE services SET stopped_at = NULL, stop_job_id = NULL, stopped_by_kind = NULL,
				stopped_by_id = NULL, stopped_by_admin = 0 WHERE id = ?`, n.ServiceID)
			return err
		}
		// A member's Stop never replaces the record of an administrator's.
		_, err = tx.ExecContext(ctx, `UPDATE services SET
			stopped_at = COALESCE(stopped_at, ?2), stop_job_id = ?3,
			stopped_by_kind = CASE WHEN stopped_by_admin = 1 AND ?6 = 0 THEN COALESCE(stopped_by_kind, ?4) ELSE ?4 END,
			stopped_by_id = CASE WHEN stopped_by_admin = 1 AND ?6 = 0 THEN stopped_by_id ELSE ?5 END,
			stopped_by_admin = max(stopped_by_admin, ?6),
			needs_attention = CASE WHEN needs_attention = 'previous_version_down' THEN NULL ELSE needs_attention END
			WHERE id = ?1`, n.ServiceID, FormatTime(now), id, n.Actor.Kind, n.Actor.ID, n.ByAdmin)
		return err
	})
	if err != nil {
		return Powered{}, err
	}
	return out, nil
}

func powerPayload(service int64) json.RawMessage {
	raw, _ := json.Marshal(struct {
		Service int64 `json:"service"`
	}{service})
	return raw
}

// clearWay ends what the new job replaces. A Stop cancels every waiting deploy, build,
// restart, Stop and Start, and asks a running build, deploy or
// Start to cancel (a deploy past its switch finishes; the stop runs after it). A Start only
// replaces a waiting Stop or Start: a running Stop sees the cleared flag and ends early.
func (s *Store) clearWay(ctx context.Context, tx *sql.Tx, kind, lock string, now time.Time, out *Powered) error {
	queued := `('service_stop', 'service_start')`
	running := `('')`
	if kind == KindServiceStop {
		queued = `('deploy', 'build', 'restart', 'service_stop', 'service_start')`
		running = `('deploy', 'build', 'service_start')`
	}
	ids := func(query string) ([]int64, error) {
		rows, err := tx.QueryContext(ctx, query, lock)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			out = append(out, id)
		}
		return out, rows.Err()
	}
	waiting, err := ids(`SELECT id FROM jobs WHERE lock_key = ? AND state = 'queued' AND kind IN ` + queued + ` ORDER BY id`)
	if err != nil {
		return err
	}
	reason := ReasonStopped
	if kind == KindServiceStart {
		reason = reasonReplaced
	}
	for _, id := range waiting {
		if err := cancelQueuedTx(ctx, tx, id, reason, now); err != nil {
			return err
		}
		out.Cancelled = append(out.Cancelled, id)
	}
	if out.CancelRunning, err = ids(`SELECT id FROM jobs WHERE lock_key = ? AND state = 'running' AND kind IN ` + running + ` ORDER BY id`); err != nil {
		return err
	}
	for _, id := range out.CancelRunning {
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET cancel_requested = 1, cancel_reason = COALESCE(cancel_reason, ?) WHERE id = ?`, reason, id); err != nil {
			return err
		}
	}
	return nil
}

// EnqueueStop writes that the service is wanted stopped and queues the job that stops it.
func (s *Scheduler) EnqueueStop(ctx context.Context, n PowerJob) (Powered, error) {
	return s.enqueuePower(ctx, KindServiceStop, n)
}

// EnqueueStart writes that the service is wanted running and queues the job that starts it.
func (s *Scheduler) EnqueueStart(ctx context.Context, n PowerJob) (Powered, error) {
	return s.enqueuePower(ctx, KindServiceStart, n)
}

func (s *Scheduler) enqueuePower(ctx context.Context, kind string, n PowerJob) (Powered, error) {
	out, err := s.cfg.Store.enqueuePower(ctx, kind, n)
	if err != nil {
		return out, err
	}
	for _, id := range out.CancelRunning {
		s.cancelRunning(id, ReasonStopped)
	}
	s.ended(ctx, out.Cancelled...)
	s.Notify()
	return out, nil
}
