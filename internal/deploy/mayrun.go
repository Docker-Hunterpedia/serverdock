package deploy

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Plan 0046, "Which app may run". Everything that starts an app, or works beside it, asks one of
// the two functions here: mayRun for what a person asked for, mayRunUnattended for what starts
// by itself (the resync's start, scheduled jobs, webhooks, CI deploy hooks, automatic updates).
// While a restore holds an app, only a signed-in administrator may queue anything that starts it.

// RestoreHeldMessage is why an app of a restored ServerDock waits.
const RestoreHeldMessage = "ServerDock was restored, and this app was not running then. It may have been moved since: confirm it, or deploy it by hand"

// appWaits lists the states of a move in which the old app is kept for the way back: its version
// counts as live and it is shown as moved. keptVersion is that version of the app named by the
// expression, NULL without one.
const appWaits = `('switched', 'returning')`

func keptVersion(service string) string {
	return `(SELECT from_deploy_id FROM app_moves WHERE from_service_id = ` + service + ` AND state IN ` + appWaits + `)`
}

// keptDeploys are all of them, for a NOT IN list.
const keptDeploys = `SELECT from_deploy_id FROM app_moves WHERE from_deploy_id IS NOT NULL AND state IN ` + appWaits

// mayRun is nil when the service may run for the job asking (0: none). A move's own job passes
// for its own apps. The rule itself is DataHooks.MayRun (track A); its error is an
// actions.UserError whose text is shown. by is who queues the work now, and nil for work that
// is queued already.
func mayRun(ctx context.Context, q jobs.RowQuerier, h *DataHooks, service, job int64, by *actions.Actor) error {
	if by != nil {
		if err := RestoreRefusal(ctx, q, service, *by); err != nil {
			return err
		}
	}
	if h != nil && h.MayRun != nil {
		return h.MayRun(ctx, q, service, job)
	}
	// Without the rule nothing can say which of a move's apps may run: an app that any move
	// names does not.
	var moved bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_moves WHERE from_service_id = ?1 OR to_service_id = ?1)`, service).Scan(&moved); err != nil {
		return err
	}
	if moved {
		return actions.Conflict("this app was part of a move, which this ServerDock cannot judge")
	}
	return nil
}

// mayRunUnattended also refuses an app that a restore holds (services.restore_hold).
func mayRunUnattended(ctx context.Context, q jobs.RowQuerier, h *DataHooks, service, job int64) error {
	// No actor at all: held is held.
	if err := RestoreRefusal(ctx, q, service, actions.Actor{}); err != nil {
		return err
	}
	return mayRun(ctx, q, h, service, job, nil)
}

// RestoreRefusal is RestoreHeldMessage for a held app unless by is a signed-in administrator:
// what a token, a member or an MCP client queues would end the hold without anyone having
// looked at which copy of the data is the newer one.
func RestoreRefusal(ctx context.Context, q jobs.RowQuerier, service int64, by actions.Actor) error {
	if by.Kind() == actions.KindUser && by.Role() == actions.RoleAdmin {
		return nil
	}
	var held bool
	err := q.QueryRowContext(ctx, `SELECT restore_hold FROM services WHERE id = ?`, service).Scan(&held)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if held {
		return actions.Conflict("%s", RestoreHeldMessage)
	}
	return nil
}

// refusal is the text of an error of mayRun for a job or a task: its own words when it is a
// refusal, else that the app could not be read.
func refusal(err error) string {
	var ue *actions.UserError
	if errors.As(err, &ue) {
		return ue.Msg
	}
	return "the app could not be read"
}
