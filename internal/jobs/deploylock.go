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
