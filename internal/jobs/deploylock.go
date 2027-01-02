package jobs

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// A deploy lock (plan 0074). While a service is locked nothing may queue a build or a deploy for
// it; the one exception is a rollback by an administrator. The one place that decides is
// RefuseLocked, called in the queuing transaction by the four functions that make a build or a
// deploy row (TestEveryRowOfABuildOrADeployAsksForTheLock). Work that starts or stops what is
// already live is not asked.

const (
	// LockedMessage is all that anybody who is not a signed-in person or a token is told: a Git
	// host, a CI hook, a job, an alert, an AI client. It never holds the reason or the name.
	LockedMessage = "the service is locked"
	// LockedRollbackMessage refuses a rollback by somebody who is not an administrator.
	LockedRollbackMessage = "Only an administrator can roll back a locked service."
	// LockedCode is the error code of a refusal.
	LockedCode = "service_locked"
)

// LockedError refuses work of a locked service. Error is the fixed text: the reason and the name
// are added by the REST error writer only (api/rest.go), so a path that forgets says too little,
// not too much. It is also an *actions.UserError with that fixed text, so a hook or a job that
// asks errors.As for one needs no case of its own.
type LockedError struct {
	Service string // <project>/<service>
	By      string // the name of who set the lock ("" when unknown)
	At      string // when, as services.locked_at holds it
	Reason  string // a person's words: untrusted text
	// Rollback: the refused work is a rollback by somebody who is not an administrator.
	Rollback bool
}

func (e *LockedError) Error() string {
	if e.Rollback {
		return LockedRollbackMessage
	}
	return LockedMessage
}

// Is makes a LockedError a conflict.
func (e *LockedError) Is(target error) bool { return target == actions.ErrConflict }

// As gives the UserError with the fixed text.
func (e *LockedError) As(target any) bool {
	t, ok := target.(**actions.UserError)
	if !ok {
		return false
	}
	*t = &actions.UserError{Kind: actions.ErrConflict, Code: LockedCode, Msg: e.Error()}
	return true
}

// RefuseLocked is a *LockedError when the service is locked. kind is the deploys.kind that would be
// made ("build" for a build); byAdmin is Actor.Admin() and only counts for a rollback, so a caller
// that leaves it out is refused. A service that does not exist is not locked.
func RefuseLocked(ctx context.Context, q RowQuerier, service int64, kind string, byAdmin bool) error {
	if kind == "rollback" && byAdmin {
		return nil
	}
	e := &LockedError{Rollback: kind == "rollback"}
	err := q.QueryRowContext(ctx, `SELECT p.name || '/' || s.name, s.locked_at, COALESCE(s.lock_reason, ''), COALESCE(u.removed_name, u.username, '')
		FROM services s JOIN projects p ON p.id = s.project_id LEFT JOIN users u ON u.id = CAST(s.locked_by AS INTEGER)
		WHERE s.id = ? AND s.locked_at IS NOT NULL`, service).Scan(&e.Service, &e.At, &e.Reason, &e.By)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return e
}

// ReasonLocked is the cancel reason of the work a lock cancels.
const ReasonLocked = "the service was locked"

const (
	// LockAdminMessage refuses a member who would change or lift an administrator's lock.
	LockAdminMessage = "An administrator locked this service; ask one to lift it."
	// LockBusyMessage refuses a lock while work runs that cannot be left half done.
	LockBusyMessage = "the service's data is being switched, or it is being moved or adopted: wait until it has ended, then lock it"
)

// NewLock is a lock to set. The caller has checked Reason.
type NewLock struct {
	ServiceID int64
	Reason    string
	By        string // the user's id
	ByAdmin   bool
}

// Locked is what setting a lock did to the service's work.
type Locked struct {
	CancelledDeploys, CancelledBuilds []int // queued work that ended
	RunningDeploy, RunningBuild       int   // numbers of what goes on; 0: none
	jobs                              []int64
}

// LockDeploys sets or changes the lock and cancels the queued builds and deploys, in one write
// transaction (plan 0074, D4): after it no queued work is left that would need a second look when
// it starts. A queued rollback stays, it was allowed when it was queued. A running build goes on
// and its deploy is refused; a running deploy finishes, and so does a retry of it.
func (s *Store) lockDeploys(ctx context.Context, n NewLock) (Locked, error) {
	var out Locked
	lock := LockKey(n.ServiceID)
	err := s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		out = Locked{}
		now := s.now()
		var admins bool
		err := tx.QueryRowContext(ctx, `SELECT locked_at IS NOT NULL AND locked_by_admin = 1 FROM services WHERE id = ?`, n.ServiceID).Scan(&admins)
		if errors.Is(err, sql.ErrNoRows) {
			return actions.NotFound("the service no longer exists")
		}
		if err != nil {
			return err
		}
		// A member never changes an administrator's lock, and so can never make it their own.
		if admins && !n.ByAdmin {
			return &actions.DeniedError{Reason: LockAdminMessage}
		}
		if pending, err := deletePending(ctx, tx, lock); err != nil {
			return err
		} else if pending {
			return actions.Conflict("the service is being deleted")
		}
		// An adoption has one lock of its own, not the service's: its guard (deploy/held.go) refuses
		// the action before it gets here.
		var busy bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM jobs WHERE lock_key = ?1 AND kind = 'data_deploy' AND state IN ('queued', 'running'))
			OR EXISTS (SELECT 1 FROM app_moves WHERE state IN ('preparing', 'running', 'returning') AND (mode = 'move' AND from_service_id = ?2 OR to_service_id = ?2))`, lock, n.ServiceID).Scan(&busy); err != nil {
			return err
		}
		if busy {
			return actions.Conflict("%s", LockBusyMessage)
		}
		rows, err := tx.QueryContext(ctx, `SELECT j.id, j.state, j.kind, COALESCE(d.number, 0), COALESCE(b.number, 0), COALESCE(d.kind, '')
			FROM jobs j LEFT JOIN deploys d ON d.job_id = j.id LEFT JOIN builds b ON b.job_id = j.id
			WHERE j.lock_key = ? AND j.kind IN ('deploy', 'build') AND j.state IN ('queued', 'running') ORDER BY j.id`, lock)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				id                    int64
				state, kind, rollback string
				deploy, build         int
			)
			if err := rows.Scan(&id, &state, &kind, &deploy, &build, &rollback); err != nil {
				return err
			}
			switch {
			case state == StateRunning && kind == KindBuild:
				out.RunningBuild = build
			case state == StateRunning:
				out.RunningDeploy = deploy
			case rollback == "rollback":
			default:
				out.jobs = append(out.jobs, id)
				if kind == KindBuild {
					out.CancelledBuilds = append(out.CancelledBuilds, build)
				} else {
					out.CancelledDeploys = append(out.CancelledDeploys, deploy)
				}
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		for _, id := range out.jobs {
			if err := cancelQueuedTx(ctx, tx, id, ReasonLocked, now); err != nil {
				return err
			}
		}
		// locked_at stays as it was when only the reason or who holds it changes.
		_, err = tx.ExecContext(ctx, `UPDATE services SET locked_at = COALESCE(locked_at, ?), lock_reason = ?, locked_by = ?, locked_by_admin = ? WHERE id = ?`,
			FormatTime(now), n.Reason, n.By, n.ByAdmin, n.ServiceID)
		return err
	})
	if err != nil {
		return Locked{}, err
	}
	return out, nil
}

// LockDeploys locks the deploys of a service and says what ended with it.
func (s *Scheduler) LockDeploys(ctx context.Context, n NewLock) (Locked, error) {
	out, err := s.cfg.Store.lockDeploys(ctx, n)
	if err != nil {
		return out, err
	}
	s.ended(ctx, out.jobs...)
	s.Notify()
	return out, nil
}

// UnlockDeploys lifts the lock. What an administrator locked, only an administrator lifts; it
// is read again here, so a member whose page is older than the lock is refused. Nothing is
// queued.
func UnlockDeploys(ctx context.Context, tx *sql.Tx, service int64, byAdmin bool) error {
	var locked, admins bool
	err := tx.QueryRowContext(ctx, `SELECT locked_at IS NOT NULL, locked_by_admin FROM services WHERE id = ?`, service).Scan(&locked, &admins)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return actions.NotFound("the service no longer exists")
	case err != nil:
		return err
	case !locked:
		return actions.Conflict("the service is not locked")
	case admins && !byAdmin:
		return &actions.DeniedError{Reason: LockAdminMessage}
	}
	_, err = tx.ExecContext(ctx, `UPDATE services SET locked_at = NULL, lock_reason = NULL, locked_by = NULL, locked_by_admin = 0 WHERE id = ?`, service)
	return err
}
