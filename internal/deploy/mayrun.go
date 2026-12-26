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
// actions.UserError whose text is shown.
func mayRun(ctx context.Context, q jobs.RowQuerier, h *DataHooks, service, job int64) error {
	if h == nil || h.MayRun == nil {
		return nil
	}
	return h.MayRun(ctx, q, service, job)
}

// mayRunUnattended also refuses an app that a restore holds (services.restore_hold).
func mayRunUnattended(ctx context.Context, q jobs.RowQuerier, h *DataHooks, service, job int64) error {
	var held bool
	err := q.QueryRowContext(ctx, `SELECT restore_hold FROM services WHERE id = ?`, service).Scan(&held)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if held {
		return actions.Conflict("%s", RestoreHeldMessage)
	}
	return mayRun(ctx, q, h, service, job)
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
