package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Plan 0046 A: one move, and cancelling it. A move, and a way back, can be cancelled until its
// commit: the job that works on it is cancelled, and SettleMoves says what is left.

// MoveRefIn names one move.
type MoveRefIn struct {
	Move int64 `json:"move" doc:"the move's id, as moves.list shows it"`
}

// Validate implements actions.Validator.
func (in MoveRefIn) Validate() error {
	if in.Move < 1 {
		return errors.New("move must be 1 or more")
	}
	return nil
}

// MoveGetOut is one move with where to follow it.
type MoveGetOut struct {
	AppMove
	Deploy     int    `json:"deploy,omitempty" doc:"the number of the move's deploy, of the app named by to; of the way back, of from"`
	Build      int    `json:"build,omitempty" doc:"the number of the new app's build, of an app that is built again"`
	MaxDownMin int    `json:"max_down_min,omitempty" doc:"of a move: how long the app may be down"`
	FinishedAt string `json:"finished_at,omitempty"`
}

// MoveCancelOut is the output of moves.cancel.
type MoveCancelOut struct {
	Move int64 `json:"move"`
	// Status is "cancelled" (nothing had started) or "cancelling" (the job stops at its next
	// safe point, and the old app runs again if it was stopped).
	Status string `json:"status" enum:"cancelled,cancelling"`
}

// appMoveColumns are one move's columns and the tables they come from: the apps are named
// as they are called now. A WHERE or ORDER BY names the move as m, and ?1 is leavingSince().
const appMoveColumns = `m.id, m.mode, COALESCE(fp.name || '/' || f.name, ''), COALESCE(tp.name || '/' || t.name, ''),
		COALESCE(f.id, 0), COALESCE(t.id, 0), CASE WHEN f.active_deploy_id IS NOT NULL AND t.active_deploy_id IS NOT NULL THEN 'both'
			WHEN f.active_deploy_id IS NOT NULL THEN 'from' WHEN t.active_deploy_id IS NOT NULL THEN 'to' ELSE '' END,
		m.from_ref, m.to_ref, COALESCE(m.from_server, 'local'), COALESCE(m.to_server, 'local'), m.state, m.step,
		COALESCE(m.reason_code, ''), COALESCE(m.reason, ''), m.created_at, COALESCE(m.stopped_at, ''), COALESCE(m.up_at, ''), COALESCE(m.raw_bytes, 0),
		(SELECT json_group_array(value) FROM json_each(m.choices_json, '$.domains') WHERE m.state IN ('switched', 'returned')
			AND value NOT IN (SELECT value FROM json_each(m.choices_json, '$.left'))
			AND (m.finished_at > ?1 OR value IN (SELECT value FROM json_each(m.choices_json, '$.unpointed'))))
		FROM app_moves m LEFT JOIN services f ON f.id = m.from_service_id LEFT JOIN projects fp ON fp.id = f.project_id
		LEFT JOIN services t ON t.id = m.to_service_id LEFT JOIN projects tp ON tp.id = t.project_id`

func (m *AppMove) fields() []any {
	return []any{&m.ID, &m.Mode, &m.From, &m.To, &m.FromID, &m.ToID, &m.Live, &m.FromWas, &m.ToWas, &m.FromServer, &m.ToServer,
		&m.State, &m.Step, &m.ReasonCode, &m.Reason, &m.CreatedAt, &m.StoppedAt, &m.UpAt, &m.Bytes, &m.waiting}
}

// leavingSince is when a move must have ended at the latest for its names still to be listed
// as waiting, pointed or not.
func leavingSince() string { return jobs.FormatTime(time.Now().Add(-leavingFor)) }

func (m *AppMove) readWaiting() error { return json.Unmarshal([]byte(m.waiting), &m.Waiting) }

func (d *svcDeps) getMove(ctx context.Context, _ actions.Call, in MoveRefIn) (MoveGetOut, error) {
	var out MoveGetOut
	// The move's own columns first: appMoveColumns ends with its tables.
	err := d.DB.R.QueryRowContext(ctx, `SELECT x.max_hold_min, COALESCE(x.finished_at, ''),
			COALESCE((SELECT number FROM deploys d WHERE d.id = x.deploy_id), 0),
			COALESCE((SELECT MIN(number) FROM builds b WHERE b.service_id = x.to_service_id
				AND (b.job_id = x.job_id OR b.deploy_id = x.deploy_id)), 0), q.*
		FROM app_moves x, (SELECT `+appMoveColumns+` WHERE m.id = ?2) q WHERE x.id = ?2`, leavingSince(), in.Move).Scan(append([]any{&out.MaxDownMin, &out.FinishedAt, &out.Deploy, &out.Build}, out.fields()...)...)
	if errors.Is(err, sql.ErrNoRows) {
		return out, actions.NotFound("no move %d", in.Move)
	}
	if err == nil {
		err = out.readWaiting()
	}
	if out.Mode == modeCopy {
		out.MaxDownMin = 0 // nothing is down
	}
	return out, err
}

func (d *svcDeps) cancelMove(ctx context.Context, _ actions.Call, in MoveRefIn) (MoveCancelOut, error) {
	out := MoveCancelOut{Move: in.Move, Status: "cancelled"}
	if d.Jobs == nil {
		return out, actions.Unavailable("moving apps is not available on this server")
	}
	var last int64
	var first string
	// A build that ends while it is being cancelled can have queued the move's deploy: the
	// move then names another job, which is cancelled too. There are no more than two. The
	// state is read again before every answer: a job can end while it is being cancelled.
	for tries := 0; ; tries++ {
		var state string
		var job sql.NullInt64
		err := d.DB.R.QueryRowContext(ctx, `SELECT state, job_id FROM app_moves WHERE id = ?`, in.Move).Scan(&state, &job)
		if errors.Is(err, sql.ErrNoRows) {
			return out, actions.NotFound("no move %d", in.Move)
		}
		if err != nil {
			return out, err
		}
		if first == "" {
			first = state
		}
		switch {
		case state == "preparing" || state == "running" || state == "returning":
		case state == "switched" && first != "returning":
			return out, actions.Conflict("the app has switched already: use Go back")
		case state == "returned" && (last == 0 || first == "returning"):
			return out, actions.Conflict("the app has gone back already: there is nothing to cancel")
		case last != 0:
			return out, nil // the cancel ended it
		default:
			return out, actions.Conflict("the move has ended (%s): there is nothing to cancel", state)
		}
		if !job.Valid {
			return out, actions.Conflict("the move has no job to cancel")
		}
		if job.Int64 == last || tries == 2 {
			return out, nil
		}
		last = job.Int64
		if err := d.cancelMoveJob(ctx, job.Int64, &out); err != nil {
			return out, err
		}
	}
}

// cancelMoveJob cancels the build or the deploy of a move. One that is queued, or that ended
// without the move being settled, is settled here.
func (d *svcDeps) cancelMoveJob(ctx context.Context, job int64, out *MoveCancelOut) error {
	var kind, was string
	err := d.DB.R.QueryRowContext(ctx, `SELECT kind, state FROM jobs WHERE id = ?`, job).Scan(&kind, &was)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if was == jobs.StateQueued || was == jobs.StateRunning {
		var now string
		if kind == jobs.KindBuild {
			if d.Builds == nil || d.Builds.Jobs == nil {
				return actions.Unavailable("builds are not available on this server")
			}
			now, err = was, d.Builds.Jobs.Cancel(ctx, job, "cancelled")
		} else {
			now, err = d.Jobs.CancelDeploy(ctx, job, "cancelled", nonCancellableStages)
		}
		switch {
		case errors.Is(err, jobs.ErrStageNotCancellable):
			return actions.Conflict("the app is switching and cannot be cancelled now (not_cancellable)")
		case errors.Is(err, jobs.ErrNotCancellable):
			// It ended meanwhile: the move's state says how.
			return nil
		case err != nil:
			return err
		}
		if now == jobs.StateRunning {
			out.Status = "cancelling"
			return nil
		}
		d.Builds.cancelled(ctx, job)
	}
	d.settleCancelled(ctx, job)
	return nil
}
