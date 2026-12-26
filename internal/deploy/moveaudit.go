package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The audit log's rows about a move itself (plan 0046): the start, the switch and the end, of
// the way back too. An action's own row has only the name that was typed; these have both
// apps by id, their names before and now, the servers and the size.

// RecordMove writes what the move of job has come to: nothing for a job that is no move, or
// while it is still to run again. started is for the moment it was queued.
func RecordMove(ctx context.Context, db *store.Store, log audit.Appender, job int64, started bool) error {
	if log == nil {
		return nil
	}
	var id, from, to, bytes int64
	var state, fromWas, toWas, fromNow, toNow, fromServer, toServer, reason, kind, actor string
	var mode string
	var back, swapped bool
	err := db.R.QueryRowContext(ctx, `SELECT m.id, COALESCE(m.from_service_id, 0), COALESCE(m.to_service_id, 0), COALESCE(m.raw_bytes, 0), m.state,
			m.from_ref, m.to_ref, COALESCE(fp.name || '/' || f.name, ''), COALESCE(tp.name || '/' || t.name, ''),
			COALESCE(m.from_server, 'local'), COALESCE(m.to_server, 'local'), COALESCE(m.reason, ''), j.actor_kind, j.actor_id,
			json_type(m.choices_json, '$.back') IS NOT NULL, m.swapped, m.mode
		FROM app_moves m JOIN jobs j ON j.id = m.job_id
		LEFT JOIN services f ON f.id = m.from_service_id LEFT JOIN projects fp ON fp.id = f.project_id
		LEFT JOIN services t ON t.id = m.to_service_id LEFT JOIN projects tp ON tp.id = t.project_id
		WHERE m.job_id = ?`, job).Scan(&id, &from, &to, &bytes, &state, &fromWas, &toWas, &fromNow, &toNow, &fromServer, &toServer, &reason, &kind, &actor, &back, &swapped, &mode)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	action, result := "", audit.ResultOK
	switch {
	case started && back:
		action = "moves.going_back"
	case started:
		action = "moves.started"
	case state == "switched" && back:
		action, result = "moves.back_failed", audit.ResultError
	case state == "switched":
		action = "moves.switched"
	case state == "done" && mode == modeCopy:
		action = "moves.copied"
	case state == "returned":
		action = "moves.returned"
	case state == "failed":
		action, result = "moves.failed", audit.ResultError
	default:
		return nil
	}
	e := audit.Entry{ActorKind: kind, ActorID: actor, Executor: "system", Action: action, Risk: "mutate", Phase: audit.PhaseIntent, Result: audit.ResultPending,
		Target: fmt.Sprintf("move:%d service:%d %s@%s (now %s) to service:%d %s@%s (now %s) bytes=%d names_swapped=%t",
			id, from, fromWas, fromServer, fromNow, to, toWas, toServer, toNow, bytes, swapped)}
	intent, err := log.Append(ctx, e)
	if err != nil {
		return err
	}
	e.Phase, e.IntentID, e.Result = audit.PhaseOutcome, intent, result
	if result == audit.ResultError {
		e.Error = reason
	}
	_, err = log.Append(ctx, e)
	return err
}
