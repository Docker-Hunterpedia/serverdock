package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0046 A: moving an app to another server. A move makes a new app there, copies the data
// while the old app is stopped, and switches in the new app's first deploy commit. The rows of
// app_moves alone decide which of the two may run (mayRunMove). moveplan.go judges a move,
// moverun.go runs it, goback.go goes back. Domains are not built yet.

// WireMoves sets what a move needs of the deploy side's hooks: DataHooks.MayRun here, and
// WireMoveRunner the two stages once there is a runner.
func WireMoves(h *DataHooks) { h.MayRun = mayRunMove }

// mayRunMove is DataHooks.MayRun: the plan's table "Which app may run". It holds for every row
// that names the app, since an app can be the new one of one move and the old one of the next.
func mayRunMove(ctx context.Context, q jobs.RowQuerier, service, job int64) error {
	var reason string
	// One query, the first row that refuses. job 0 is never a move's job.
	err := q.QueryRowContext(ctx, `SELECT CASE WHEN m.from_service_id = ?1 THEN
			CASE WHEN m.state = 'switched' THEN 'moved' ELSE 'moving' END ELSE
			CASE m.state WHEN 'returned' THEN 'returned' WHEN 'failed' THEN 'left' ELSE CASE m.mode WHEN 'copy' THEN 'copying' ELSE 'arriving' END END END
		FROM app_moves m WHERE
		(m.from_service_id = ?1 AND (m.state = 'switched' OR m.mode = 'move' AND (
			m.state = 'returning' AND (?2 = 0 OR m.job_id IS NOT ?2) OR
			m.state = 'running' AND m.stopped_at IS NOT NULL))) OR
		(m.to_service_id = ?1 AND (m.state IN ('returning', 'returned') OR
			-- A failed move's new app is deleted; a restore may have failed it with the only
			-- current data, so that one stays usable.
			m.state = 'failed' AND m.reason_code IS NOT 'restored' OR
			m.state IN ('preparing', 'running') AND (?2 = 0 OR m.job_id IS NOT ?2 AND NOT EXISTS
				(SELECT 1 FROM jobs j WHERE j.id = ?2 AND j.kind = 'build' AND j.lock_key = 'service:' || ?1))))
		LIMIT 1`, service, job).Scan(&reason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return actions.Conflict("%s", map[string]string{
		"moved":    "this app was moved to another server",
		"moving":   "this app is being moved, and waits",
		"returned": "this app was given back to the one it was moved from",
		"arriving": "this app is being moved here, and only the move may start it",
		"left":     "this app is what a move that failed left behind: it is removed when its server is connected, or delete it",
		"copying":  "this app is being copied here, and only the copy may start it",
	}[reason])
}

// movingRefusal refuses a deploy that is being queued for an app of an open move: while the
// move prepares the old app still runs, so MayRun lets it, but a deploy would change what
// moves.
func movingRefusal(ctx context.Context, q jobs.RowQuerier, service int64) error {
	var open bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_moves WHERE from_service_id = ? AND mode = 'move' AND state IN ('preparing', 'running', 'returning'))`, service).Scan(&open); err != nil {
		return err
	}
	if open {
		return actions.Conflict("%s", movingMessage)
	}
	return nil
}

const movingMessage = "the app is being moved; try again when the move has ended"

// preparingMay is what may still be done with the old app while the move prepares: it runs
// it, or runs something in it. Everything else that changes something is refused, a new action
// too: the new app was copied when the move was queued, so a change would be lost.
func preparingMay(name string) bool {
	switch name {
	case "services.restart", "services.run_command", "cron.run", "cron.stop":
		return true
	}
	return false
}

// keptGuard refuses what may not be done with an app that is not the live one any more: the
// old app of a switched move, and the new one that a failed move left behind.
func (d *svcDeps) keptGuard(ctx context.Context, name string, id int64) error {
	var ref, to, state string
	var swapped bool
	err := d.DB.R.QueryRowContext(ctx, `SELECT p.name || '/' || s.name, COALESCE(m.to_server, ''), m.state, m.swapped FROM app_moves m
		JOIN services s ON s.id = ?1 JOIN projects p ON p.id = s.project_id
		WHERE m.mode = 'move' AND m.state = 'switched' AND m.from_service_id = ?1
			OR m.state = 'failed' AND m.reason_code IS NOT 'restored' AND m.to_service_id = ?1
		ORDER BY m.id DESC LIMIT 1`, id).Scan(&ref, &to, &state, &swapped)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	case state == "failed":
		if leftMay(name) {
			return nil
		}
		return actions.Conflict("%s is what a move that failed left behind: it can only be deleted", ref)
	// An environment is named after its project: one made of the given-up name would be
	// left with it after going back.
	case swapped && name == "environments.create":
		return actions.Conflict("%s is kept for going back and its project's name was swapped: go back or delete it first", ref)
	case switchedOldMay(name):
		return nil
	}
	repair, err := d.repairs(ctx, name, id)
	if err != nil || repair {
		return err
	}
	return actions.Conflict("%s was moved to %s and is kept for going back: delete it or go back first", ref, serverShown(to))
}

// repairs says whether name puts right a state of the app that would keep the way back from
// working, while the app is in that state.
func (d *svcDeps) repairs(ctx context.Context, name string, id int64) (bool, error) {
	var query string
	switch name {
	case "volumes.keep_current": // a switch needs a live version: it waits until the app is back
		query = `SELECT EXISTS (SELECT 1 FROM spare_volumes WHERE service_id = ? AND state = 'found')`
	case "services.env_set":
		query = `SELECT env_lost FROM services WHERE id = ?`
	case "services.files_set":
		query = `SELECT files_lost FROM services WHERE id = ?`
	default:
		return false, nil
	}
	var yes bool
	err := d.DB.R.QueryRowContext(ctx, query, id).Scan(&yes)
	return yes, err
}

// leftMay is what may be done with the app a failed move left behind besides reading it: it
// is deleted, and nothing put into it, which the clean-up would delete unasked. The rest
// adds to its project or copies from it.
func leftMay(name string) bool {
	switch name {
	case "services.delete", "projects.delete", "environments.delete",
		"services.create", "databases.create", "templates.install", "compose.deploy", "environments.create", "projects.clone", "templates.claimed":
		return true
	}
	return false
}

// moveFree are the actions a move never refuses: they end things.
func moveFree(name string) bool {
	return name == "deploys.cancel" || name == "builds.cancel" || name == "services.command_stop" || strings.HasPrefix(name, "jobs.")
}

// switchedOldMay is what may still be done with the old app of a switched move besides
// reading it: everything else would be lost on the way back, or make it impossible. A new
// action is refused until it is listed. moves.move and moves.copy are not: the app that runs
// is the new one.
func switchedOldMay(name string) bool {
	switch name {
	case "services.delete", "projects.delete", "environments.delete", "moves.go_back",
		// Removing an address it should not have, so that going back is possible.
		"webhooks.delete", "image_hooks.delete",
		// These make something new beside it.
		"services.create", "databases.create", "templates.install",
		// Of its project: they add to it or copy from it. What compose.deploy does to an app
		// that is there runs as that app's own action, which is refused here.
		"compose.deploy", "environments.create", "projects.clone", "templates.claimed":
		return true
	}
	return false
}

// moveGuard refuses what an open move does not allow of its two apps.
func (d *svcDeps) moveGuard(ctx context.Context, name string, in any) error {
	if moveFree(name) {
		return nil
	}
	if name == "services.delete" || name == "projects.delete" || name == "environments.delete" {
		ids, err := d.actionServices(ctx, name, in)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := movedDelete(ctx, d.DB.R, id); err != nil {
				return err
			}
		}
	}
	if err := d.swapGuard(ctx, in); err != nil {
		return err
	}
	services, err := d.actionServices(ctx, name, in)
	if err != nil {
		return err
	}
	for _, id := range services {
		if err := d.keptGuard(ctx, name, id); err != nil {
			return err
		}
		// A Compose file is applied step by step: judged as a whole, so that no step saves a
		// part of it for an app that must not start.
		if name == "compose.deploy" {
			if err := mayRunMove(ctx, d.DB.R, id, 0); err != nil {
				return err
			}
		}
		var state, mode string
		var old bool
		// The original of a copy goes on as before; only the copy waits.
		err = d.DB.R.QueryRowContext(ctx, `SELECT state, mode, from_service_id IS ?1 FROM app_moves WHERE state IN ('preparing', 'running', 'returning')
			AND (mode = 'move' AND from_service_id = ?1 OR to_service_id = ?1) LIMIT 1`, id).Scan(&state, &mode, &old)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if state == "preparing" && old && preparingMay(name) {
			continue
		}
		if mode == modeCopy {
			return actions.Conflict("the app is being copied here; try again when the copy has ended")
		}
		return actions.Conflict("%s", movingMessage)
	}
	return nil
}

// MovedApp is one app of a move and its server ("": this one).
type MovedApp struct {
	Server  string
	Service int64
}

// MoveAppsOfJob are both apps of the move that the job worked for, none for any other job.
// When such a job ends each is settled by its own server's resync: the job's own service is
// only one of them.
func MoveAppsOfJob(ctx context.Context, db *store.Store, job int64) ([]MovedApp, error) {
	rows, err := db.R.QueryContext(ctx, `SELECT s.id, COALESCE(p.server_name, '') FROM app_moves m
		JOIN services s ON s.id IN (m.from_service_id, m.to_service_id) JOIN projects p ON p.id = s.project_id
		WHERE m.job_id = ? ORDER BY s.id`, job)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MovedApp
	for rows.Next() {
		var a MovedApp
		if err := rows.Scan(&a.Service, &a.Server); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// MoveDeleter queues the delete of the new app of a move that failed.
type MoveDeleter interface {
	EnqueueMoveCleanup(ctx context.Context, n jobs.NewDelete, move int64) (jobs.Deleted, error)
}

// MoveCleanupReason is why the system may run jobs.run_move_cleanup.
const MoveCleanupReason = "delete the new app that a move an administrator started left behind when it failed"

// SettleMoves ends every move that nothing works on any more and that did not commit: it is
// failed, and its new app is deleted with the volumes the move made. The old app and its
// volumes are never touched. It runs when a job of a move ends and at the start, after the
// cut-off jobs were settled: never while a move is being queued, whose rows and job are made in
// one transaction. job is the job that ended, 0 for all.
func SettleMoves(ctx context.Context, db *store.Store, del MoveDeleter, job int64, now time.Time) error {
	// A way back that nothing works on any more and that did not commit: the new app is the
	// live one again (K11). A queued one stays and simply runs.
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE app_moves SET state = 'switched', step = '',
				reason = 'Going back did not happen: ' || COALESCE((SELECT d.reason FROM deploys d WHERE d.job_id = app_moves.job_id AND d.reason_code IS NOT 'interrupted'), 'it was interrupted')
			WHERE state = 'returning' AND (?1 = 0 OR job_id = ?1)
			AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.id = app_moves.job_id AND j.state IN ('queued', 'running'))`, job)
		return err
	}); err != nil {
		return err
	}
	rows, err := db.R.QueryContext(ctx, `SELECT m.id, m.to_service_id, m.to_ref, COALESCE(m.to_server, ''), m.mode, `+machineGone+` FROM app_moves m
		WHERE m.state IN ('preparing', 'running') AND (?1 = 0 OR m.job_id = ?1 OR EXISTS
			(SELECT 1 FROM jobs j WHERE j.id = ?1 AND j.lock_key = 'service:' || m.to_service_id))
		AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.lock_key = 'service:' || m.to_service_id AND j.state IN ('queued', 'running'))`, job)
	if err != nil {
		return err
	}
	type cut struct {
		id     int64
		to     sql.NullInt64
		ref    string
		server string
		mode   string
		gone   bool
	}
	var all []cut
	for rows.Next() {
		var c cut
		if err := rows.Scan(&c.id, &c.to, &c.ref, &c.server, &c.mode, &c.gone); err != nil {
			rows.Close()
			return err
		}
		all = append(all, c)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	var errs error
	for _, c := range all {
		var why string
		err := db.R.QueryRowContext(ctx, `SELECT COALESCE(
			(SELECT reason FROM deploys WHERE service_id = ?1 AND reason IS NOT NULL ORDER BY id DESC LIMIT 1),
			(SELECT reason FROM builds WHERE service_id = ?1 AND reason IS NOT NULL ORDER BY id DESC LIMIT 1), ?2)`, c.to, "the "+c.mode+" was interrupted").Scan(&why)
		if err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		var failed bool
		if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, `UPDATE app_moves SET state = 'failed', step = '', reason = ?, finished_at = ? WHERE id = ? AND state IN ('preparing', 'running')`,
				agent.CleanText(why, 500), jobs.FormatTime(now), c.id)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			failed = n == 1
			return err
		}); err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		if !failed || !c.to.Valid || c.gone {
			continue
		}
		// A server that cannot be asked now is asked when it is synced (RetryMoveCleanup).
		if up, ok := del.(interface{ ServerReady(string) bool }); !ok || up.ServerReady(c.server) {
			errs = errors.Join(errs, removeLeft(ctx, del, leftApp{move: c.id, service: c.to.Int64, ref: c.ref}))
		}
	}
	var logs string
	if l, ok := del.(interface{ Logs() string }); ok {
		logs = l.Logs()
	}
	return errors.Join(errs, ForgetRevokedMoves(ctx, db, logs, now))
}

// SettleLostMoves settles the moves whose job is over and whose end was not written, and
// answers the apps to resync. It runs at the start and when a server is synced, this one or an
// enrolled one.
func SettleLostMoves(ctx context.Context, db *store.Store, del MoveDeleter, log audit.Appender, now time.Time) ([]MovedApp, error) {
	rows, err := db.R.QueryContext(ctx, `SELECT m.job_id FROM app_moves m WHERE m.state IN ('preparing', 'running', 'returning') AND m.job_id IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.id = m.job_id AND j.state IN ('queued', 'running'))`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var lost []int64
	for rows.Next() {
		var job int64
		if err := rows.Scan(&job); err != nil {
			return nil, err
		}
		lost = append(lost, job)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	var apps []MovedApp
	var errs error
	for _, job := range lost {
		if err := SettleMoves(ctx, db, del, job, now); err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		errs = errors.Join(errs, RecordMove(ctx, db, log, job, false))
		a, err := MoveAppsOfJob(ctx, db, job)
		errs = errors.Join(errs, err)
		apps = append(apps, a...)
	}
	return apps, errs
}

// registerMoveActions adds moves.plan, list, get, move, copy, go_back and cancel.
func registerMoveActions(r *actions.Registry, d *svcDeps) {
	if d.Hooks != nil {
		// The records and the old servers' pages: after a job of a move and after a resync.
		d.Hooks.MoveSettle = d.afterMoveSync
		prev := d.Hooks.Resynced
		d.Hooks.Resynced = func(ctx context.Context) {
			if prev != nil {
				prev(ctx)
			}
			d.afterMoveSync(ctx)
		}
	}
	if e := d.Builds; e != nil {
		if e.FollowUps == nil {
			e.FollowUps = map[string]FollowUp{}
		}
		e.FollowUps[nextMove] = d.moveBuilt
		if e.BeforeBuild == nil {
			e.BeforeBuild = map[string]func(context.Context, jobs.BuildNext) error{}
		}
		e.BeforeBuild[nextMove] = func(ctx context.Context, next jobs.BuildNext) error { return movePins(ctx, d.DB.R, next.ID) }
	}
	actions.Register(r, actions.Def[MoveIn, MovePlanOut]{
		Name: "moves.plan", Summary: "What moving an app to another server would do and what blocks it. It changes nothing.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, Target: func(in MoveIn) string { return in.Service },
		Execute: d.planMove,
	})
	actions.Register(r, actions.Def[actions.None, AppMovesOut]{
		Name: "moves.list", Summary: "The moves of apps between servers, newest first.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Execute: d.listMoves,
	})
	actions.Register(r, actions.Def[MoveRefIn, MoveGetOut]{
		Name: "moves.get", Summary: "One move of an app between servers, and the numbers of its deploy and build.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Execute: d.getMove,
	})
	actions.Register(r, actions.Def[MoveRefIn, MoveCancelOut]{
		Name: "moves.cancel", Summary: "Cancel a move, or a way back, before it has switched. The app that ran before goes on.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in MoveRefIn) string { return fmt.Sprintf("move %d", in.Move) },
		Execute: d.cancelMove,
	})
	actions.Register(r, actions.Def[MoveIn, MoveOut]{
		Name: "moves.move", Summary: "Move an app to another server: a new app is made there, the old one is stopped, its volumes are copied, and the new one takes over. The old volumes are kept.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, SessionOnly: true, Target: func(in MoveIn) string { return in.Service },
		Execute: d.startMove,
	})
	actions.Register(r, actions.Def[CopyIn, MoveOut]{
		Name: "moves.copy", Summary: "Copy an app to another server: a new app with its settings, variables and volumes, without domains, webhooks or switched-on jobs. The original keeps running.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, Target: func(in CopyIn) string { return in.Service },
		Execute: d.startCopy,
	})
	actions.Register(r, actions.Def[GoBackPlanIn, GoBackPlanOut]{
		Name: "moves.back_plan", Summary: "What going back would leave behind and what blocks it. It changes nothing.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, Target: func(in GoBackPlanIn) string { return in.Service },
		Execute: d.planBack,
	})
	actions.Register(r, actions.Def[GoBackIn, GoBackOut]{
		Name: "moves.go_back", Summary: "Give a moved app back to the server it came from: the old version is deployed there on its kept data. What was changed on the new server since the move stays there.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, SessionOnly: true, Target: func(in GoBackIn) string { return in.Service },
		Execute: d.goBack,
	})
}

// NotePushMissed records on an open move of the app target (<project>/<service>) that a push
// for it arrived and was not deployed. An app that is not being moved has none.
func NotePushMissed(ctx context.Context, db *store.Store, target string, now time.Time) error {
	project, service, ok := strings.Cut(target, "/")
	if !ok {
		return nil
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE app_moves SET choices_json = json_set(choices_json, '$.push_missed_at', ?1)
			WHERE mode = 'move' AND state IN ('preparing', 'running', 'returning')
			AND (SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ?2 AND s.name = ?3) IN (from_service_id, to_service_id)`,
			jobs.FormatTime(now), project, service)
		return err
	})
}
