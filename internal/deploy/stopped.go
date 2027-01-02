package deploy

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Plan 0052: a stopped service stays stopped until a person starts or deploys it.
// services.stopped_at is the wanted state. Everything that starts or recreates a container
// asks stoppedCheck with what it is about to do; a new caller of ContainerStart,
// ContainerRestart or ContainerCreate fails TestEveryStartPathKnowsAboutStoppedServices until it does.

// stopPurpose is what a caller of stoppedCheck is about to do.
type stopPurpose int

const (
	// startsNow starts, restarts or recreates something of the live version. A stopped
	// service is refused, whoever asks.
	startsNow stopPurpose = iota + 1
	// deploys runs a deploy or a build of the job named: only one queued after the Stop
	// may bring a stopped service up.
	deploys
)

// The words of the refusals.
const (
	stoppedMessage      = "the service is stopped: start it first"
	stoppedByAdminText  = "An administrator stopped this service; ask one to start it."
	stoppedNotDeployed  = "not deployed: the service was stopped"
	stoppedNeedsStart   = "the service is stopped: say start: true to deploy and start it"
	stoppedUnattended   = "the service is stopped"
	deployFailedStopped = "The deploy failed. The service is still stopped."
)

// restoredStop is true of a Stop that came with a restored state and was not asked for since:
// the backup may be older than a Start, so nothing is stopped and no domain answers 503 on
// its word alone. HoldRestored forgets who asked (stopped_by_kind), and the next Stop by a
// person writes it again.
const restoredStop = `(s.restore_hold = 1 AND s.stopped_by_kind IS NULL)`

// StoppedNeedsStart refuses a deploy of a stopped service by somebody who has to say start: true.
const StoppedNeedsStart = stoppedNeedsStart

// stopState is the wanted state of one service.
type stopState struct {
	stopped bool
	job     int64 // services.stop_job_id
	byAdmin bool
}

func loadStop(ctx context.Context, q rowQuerier, service int64) (stopState, error) {
	var s stopState
	var job sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT stopped_at IS NOT NULL, stop_job_id, stopped_by_admin FROM services WHERE id = ?`, service).
		Scan(&s.stopped, &job, &s.byAdmin)
	if errors.Is(err, sql.ErrNoRows) {
		return stopState{}, nil
	}
	s.job = job.Int64
	return s, err
}

// stoppedCheck is nil when a service's stop does not stand in the way of purpose. job is the
// job that asks (0: none).
func stoppedCheck(ctx context.Context, q rowQuerier, service, job int64, purpose stopPurpose) error {
	s, err := loadStop(ctx, q, service)
	if err != nil || !s.stopped {
		return err
	}
	switch purpose {
	case deploys:
		if job > s.job {
			return nil
		}
		return actions.Conflict("%s", stoppedNotDeployed)
	}
	return actions.Conflict("%s", stoppedMessage)
}

// startKey marks a context whose caller said start: true.
type startKey struct{}

// withStart marks ctx when the input of a deploying action says start: true. A token or a CI
// job must say it to deploy a stopped service.
func withStart(ctx context.Context, start bool) context.Context {
	if !start {
		return ctx
	}
	return context.WithValue(ctx, startKey{}, true)
}

func saidStart(ctx context.Context) bool {
	said, _ := ctx.Value(startKey{}).(bool)
	return said
}

// mayStart reports why by may not bring the stopped service up (nil: it may, or the service
// is not stopped). Starting and deploying both do that. said is start: true.
func mayStart(ctx context.Context, q rowQuerier, service int64, by actions.Actor, said bool) error {
	s, err := loadStop(ctx, q, service)
	if err != nil || !s.stopped {
		return err
	}
	_, uploadOnly := by.UploadOnly()
	// Nobody is there to decide it: a webhook, a CI hook, ServerDock itself, an upload token.
	if (by.Kind() != actions.KindUser && by.Kind() != actions.KindToken) || uploadOnly {
		return actions.Conflict("%s", stoppedUnattended)
	}
	if s.byAdmin && !by.Admin() {
		return &actions.DeniedError{Reason: stoppedByAdminText}
	}
	if by.Kind() == actions.KindToken && !said {
		return actions.Conflict("%s", stoppedNeedsStart)
	}
	return nil
}

// keptDown is true of a service that must stay down: wanted stopped, and not only by the
// word of a restored state.
func keptDown(ctx context.Context, q rowQuerier, service int64) (bool, error) {
	var down bool
	err := q.QueryRowContext(ctx, `SELECT s.stopped_at IS NOT NULL AND NOT `+restoredStop+` FROM services s WHERE s.id = ?`, service).Scan(&down)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return down, err
}

// refuseStopped refuses work that needs the service's containers running.
func refuseStopped(ctx context.Context, q rowQuerier, service int64) error {
	return stoppedCheck(ctx, q, service, 0, startsNow)
}

// Why KeptBack keeps a service back.
const (
	KeptStopped = "stopped"
	KeptLocked  = "locked"
)

// KeptBack says why work that deploys as part of something else (a Compose file, a template, a
// pooler) leaves the service "<project>/<service>" alone and says so: it is wanted stopped
// (plan 0052) or its deploys are locked (plan 0074); "" for neither. The queuing transaction
// still decides.
func KeptBack(ctx context.Context, q rowQuerier, ref string) (string, error) {
	project, name, err := splitRef(ref)
	if err != nil {
		return "", err
	}
	var stopped, locked bool
	err = q.QueryRowContext(ctx, `SELECT s.stopped_at IS NOT NULL, s.locked_at IS NOT NULL FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name).Scan(&stopped, &locked)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", nil
	case err != nil:
		return "", err
	case stopped:
		return KeptStopped, nil
	case locked:
		return KeptLocked, nil
	}
	return "", nil
}
