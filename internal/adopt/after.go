package adopt

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0044, "Afterwards": the two things a person can do with an adoption.

// GoBackIn is the input of adopt.go_back.
type GoBackIn struct {
	Project string `json:"project" doc:"the project the adoption made"`
	// AcceptGone: go back although these old containers are gone and will not run again.
	AcceptGone bool `json:"accept_gone,omitempty" doc:"go back although some old containers no longer exist"`
}

// Validate implements actions.Validator.
func (in GoBackIn) Validate() error { return projectName(in.Project) }

// GoBackOut says from when on the data stays behind.
type GoBackOut struct {
	Job   int64  `json:"job"`
	Since string `json:"since,omitempty" doc:"the old app continues with its data of this moment; what was written later stays in the new volumes"`
}

// CloseIn is the input of adopt.close.
type CloseIn struct {
	Project string `json:"project" doc:"the project the adoption made"`
	// State is which question was answered: closing means something else in each one.
	State string `json:"state,omitempty" doc:"the adoption's state you were shown (adopt.list); when it is another now, or left out, nothing is closed (409 state_changed)"`
}

// Validate implements actions.Validator.
func (in CloseIn) Validate() error { return projectName(in.Project) }

// codeStateChanged is the 409 code of a close of an adoption that is not as it was shown.
const codeStateChanged = "state_changed"

// CloseOut is empty.
type CloseOut struct{}

func projectName(s string) error {
	if policy.ValidateName(s) != nil {
		return errors.New("project: a project's name")
	}
	return nil
}

func registerAfter(r *actions.Registry, x *Runner) {
	actions.Register(r, actions.Def[GoBackIn, GoBackOut]{
		Name: "adopt.go_back", Summary: "Go back to the old app: the new app's containers are stopped and removed and the old containers started again, with their data as it was when they were stopped; what was written since stays in the new volumes. Needs a signed-in admin, fresh two-factor confirmation and the project's name typed.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in GoBackIn) string { return in.Project },
		Execute: func(ctx context.Context, c actions.Call, in GoBackIn) (GoBackOut, error) {
			return x.goBack(ctx, c.Actor, in)
		},
	})
	actions.Register(r, actions.Def[CloseIn, CloseOut]{
		Name: "adopt.close", Summary: "Finish an adoption: its record ends and nothing is deleted. The old containers stay stopped and are yours to remove. For one that needs attention the new apps become ordinary apps, and one may then start beside the old one: delete what should not run. For an old app that is back without some containers it only ends the alert. Needs a signed-in admin, fresh two-factor confirmation and the project's name typed.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in CloseIn) string { return in.Project },
		Execute: func(ctx context.Context, _ actions.Call, in CloseIn) (CloseOut, error) {
			return CloseOut{}, x.close(ctx, in)
		},
	})
}

// now is the clock.
func (x *Runner) now() time.Time { return time.Now() }

// open is the adoption of project that is not over.
func (x *Runner) open(ctx context.Context, project string) (id int64, job sql.NullInt64, state, stopped, chosen string, err error) {
	var at sql.NullString
	err = x.d.DB.R.QueryRowContext(ctx, `SELECT id, job_id, state, stopped_at, choices_json FROM adoptions WHERE project_name = ? AND state NOT IN ('returned', 'closed') ORDER BY id DESC LIMIT 1`, project).
		Scan(&id, &job, &state, &at, &chosen)
	if errors.Is(err, sql.ErrNoRows) {
		err = actions.NotFound("there is no open adoption of that name")
	}
	return id, job, state, at.String, chosen, err
}

func (x *Runner) goBack(ctx context.Context, actor actions.Actor, in GoBackIn) (GoBackOut, error) {
	id, _, state, stopped, chosen, err := x.open(ctx, in.Project)
	if err != nil {
		return GoBackOut{}, err
	}
	if state == jobs.AdoptionReturning {
		return GoBackOut{}, actions.Conflict("it is going back already")
	}
	// SHOULD 7: what is missing is said before the running app is removed.
	if (state == jobs.AdoptionAdopted || state == jobs.AdoptionAttention) && !in.AcceptGone {
		a := &adoption{Deps: x.d, x: x, id: id}
		if err := a.rows(ctx, chosen); err != nil {
			return GoBackOut{}, err
		}
		there, err := a.look(ctx)
		if err != nil {
			return GoBackOut{}, actions.Unavailable("%s", err.Error())
		}
		var gone []string
		for _, o := range a.old {
			if _, ok := there[o.ID]; !ok {
				gone = append(gone, o.Name)
			}
		}
		if len(gone) > 0 {
			return GoBackOut{}, actions.Conflict("these old containers no longer exist and would not run again: %s. Send accept_gone to go back all the same", strings.Join(gone, ", "))
		}
	}
	out := GoBackOut{Since: stopped}
	// Durable: a power loss must not bring back "adopted" while the old app runs.
	err = x.commit(ctx, func(tx *sql.Tx) error {
		var now string
		if err := tx.QueryRowContext(ctx, `SELECT state FROM adoptions WHERE id = ?`, id).Scan(&now); err != nil {
			return err
		}
		if now != state {
			return actions.Conflict("the adoption changed meanwhile; look at it again")
		}
		if _, err := jobs.ReturnTx(ctx, tx, id, jobs.ActorOf(actor), x.now()); err != nil {
			return err
		}
		// A way back that fails again says so again.
		if _, err := tx.ExecContext(ctx, `DELETE FROM alerts WHERE key = ?`, jobs.AdoptionAlertKey(id)); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT job_id FROM adoptions WHERE id = ?`, id).Scan(&out.Job)
	})
	if errors.Is(err, jobs.ErrActorSessionGone) {
		return GoBackOut{}, &actions.DeniedError{Reason: "your session ended"}
	}
	if err != nil {
		return GoBackOut{}, err
	}
	// The job adopt and a running step deploy were flagged; the scheduler closes them.
	if x.d.Flagged != nil {
		x.d.Flagged()
	}
	return out, nil
}

// closeGone ends the case of an old app that came back without some of its containers. The
// record stays returned: its new services stay held, so nothing can start beside the old app.
func (x *Runner) closeGone(ctx context.Context, project string) (bool, error) {
	var id int64
	err := x.d.DB.R.QueryRowContext(ctx, `SELECT id FROM adoptions WHERE project_name = ? AND state = 'returned' AND `+goneOpen+` ORDER BY id DESC LIMIT 1`, project).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	key := jobs.AdoptionGoneKey(id)
	if _, err := x.d.DB.W.ExecContext(ctx, `UPDATE alerts SET resolved_at = ? WHERE key = ? AND resolved_at IS NULL`, x.now().Unix(), key); err != nil {
		return false, err
	}
	if x.d.Resolve != nil {
		x.d.Resolve(key)
	}
	return true, nil
}

// goneOpen says of a row of adoptions that its "not fully back" alert is open.
const goneOpen = `EXISTS (SELECT 1 FROM alerts WHERE key = '` + alerts.KindAdoption + `:' || adoptions.id || ':gone' AND resolved_at IS NULL)`

func (x *Runner) close(ctx context.Context, in CloseIn) error {
	var latest string
	switch err := x.d.DB.R.QueryRowContext(ctx, `SELECT state FROM adoptions WHERE project_name = ? ORDER BY id DESC LIMIT 1`, in.Project).Scan(&latest); {
	case errors.Is(err, sql.ErrNoRows): // the reads below say that there is none
	case err != nil:
		return err
	case latest != in.State:
		return actions.ConflictCode(codeStateChanged, "the adoption is %s now, not as you were shown it: nothing was closed", latest)
	}
	id, job, state, _, _, err := x.open(ctx, in.Project)
	if err != nil {
		if done, gerr := x.closeGone(ctx, in.Project); done || gerr != nil {
			return gerr
		}
		return err
	}
	if state != jobs.AdoptionAdopted && state != jobs.AdoptionAttention {
		return actions.Conflict("an adoption that is %s cannot be finished: wait until it ends", state)
	}
	res, err := x.d.DB.W.ExecContext(ctx, `UPDATE adoptions SET state = 'closed', step_job_id = NULL, finished_at = ? WHERE id = ? AND job_id IS ? AND state = ?`,
		jobs.FormatTime(x.now()), id, job, in.State) // as it was shown, also if it moved since it was read
	if err := changed(res, err); err != nil {
		return actions.Conflict("the adoption changed meanwhile; look at it again")
	}
	_ = RemoveByHand(x.d.Data, id)
	x.d.resolve(id)
	return nil
}
