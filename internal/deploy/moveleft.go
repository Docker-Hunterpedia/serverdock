package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0046: the new app that a failed move left behind. Its delete needs its server: it is
// queued at once when that server is there, and otherwise waits for it and is queued again
// each time the server is synced, after days too. For a revoked server nothing will ever
// come back, so only ServerDock's rows go. No timer.

// MoveCleaner is the scheduler as a MoveDeleter that knows which servers can be asked now.
type MoveCleaner struct {
	*jobs.Scheduler
	// Ready says whether the server ("": this one) can be asked now; nil: every one.
	Ready func(server string) bool
	// LogRoot holds the deploy logs, for the apps whose rows go without a job.
	LogRoot string
}

// Logs is where the deploy logs are.
func (c MoveCleaner) Logs() string { return c.LogRoot }

// ServerReady implements the question SettleMoves asks.
func (c MoveCleaner) ServerReady(server string) bool { return c.Ready == nil || c.Ready(server) }

// machineGone says that the machine the new app was made on will never be asked again: its
// server was revoked, or is another machine now. A renewed certificate is not that.
const machineGone = `EXISTS (SELECT 1 FROM servers s WHERE s.name = m.to_server AND (s.state = 'revoked' OR s.instance_id <> m.to_instance))`

// leftCondition picks the rows whose new app is still to be removed: never one that a restore
// ended, and none with a job queued or running.
const leftCondition = ` m.mode IN ('move', 'copy') AND m.state = 'failed' AND m.reason_code IS NOT 'restored' AND m.to_service_id IS NOT NULL
	AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.lock_key = 'service:' || m.to_service_id AND j.state IN ('queued', 'running'))`

type leftApp struct {
	move, service int64
	ref, server   string
}

func leftApps(ctx context.Context, db *store.Store, cond string, args ...any) ([]leftApp, error) {
	rows, err := db.R.QueryContext(ctx, `SELECT m.id, m.to_service_id, m.to_ref, COALESCE(m.to_server, '') FROM app_moves m WHERE`+leftCondition+cond, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []leftApp
	for rows.Next() {
		var a leftApp
		if err := rows.Scan(&a.move, &a.service, &a.ref, &a.server); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func removeLeft(ctx context.Context, del MoveDeleter, a leftApp) error {
	if _, err := del.EnqueueMoveCleanup(ctx, jobs.NewDelete{ServiceID: a.service, Target: a.ref, StopGraceS: 10}, a.move); err != nil && !errors.Is(err, jobs.ErrServiceDeleting) {
		return fmt.Errorf("the new app %s of a failed move stays and can be deleted by hand: %w", a.ref, err)
	}
	return nil
}

// cleanupHeld is whether the last two delete jobs of the service failed with the same words,
// the later one within retrySlow: another one now would only write the same audit rows. One
// failure holds nothing back, so a clean-up that met a Docker that was away is tried at once.
func cleanupHeld(ctx context.Context, db *store.Store, service int64, now time.Time) (bool, error) {
	var n int
	err := db.R.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT state, error, finished_at FROM jobs
		WHERE lock_key = ? AND kind = ? ORDER BY id DESC LIMIT 2) WHERE state = 'failed'
		HAVING count(*) = 2 AND count(DISTINCT COALESCE(error, '')) = 1 AND max(finished_at) > ?`,
		jobs.LockKey(service), jobs.KindServiceDelete, jobs.FormatTime(now.Add(-retrySlow))).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// RetryMoveCleanup queues what waits for server ("": this one), which has just been synced.
// What was left on a machine that the name does not mean any more is forgotten first. held
// says that a clean-up waits, because it has been failing the same way (cleanupHeld).
func RetryMoveCleanup(ctx context.Context, db *store.Store, del MoveDeleter, server string) (held bool, errs error) {
	var logs string
	if l, ok := del.(interface{ Logs() string }); ok {
		logs = l.Logs()
	}
	errs = ForgetRevokedMoves(ctx, db, logs, time.Now())
	all, err := leftApps(ctx, db, ` AND COALESCE(m.to_server, '') = ? COLLATE NOCASE AND NOT `+machineGone, server)
	if err != nil {
		return false, errors.Join(errs, err)
	}
	for _, a := range all {
		wait, err := cleanupHeld(ctx, db, a.service, time.Now())
		if err != nil || wait {
			held, errs = held || wait, errors.Join(errs, err)
			continue
		}
		errs = errors.Join(errs, removeLeft(ctx, del, a))
	}
	return held, errs
}

// ForgetRevokedMoves removes ServerDock's rows of the apps that failed moves left on a server
// that was revoked or is another machine now, with their deploy logs under logRoot, and says
// on the move what stays on the machine. Nothing is sent there.
func ForgetRevokedMoves(ctx context.Context, db *store.Store, logRoot string, now time.Time) error {
	all, err := leftApps(ctx, db, ` AND `+machineGone)
	if err != nil {
		return err
	}
	var errs error
	for _, a := range all {
		errs = errors.Join(errs, db.WriteTx(ctx, func(tx *sql.Tx) error {
			var project int64
			err := tx.QueryRowContext(ctx, `SELECT project_id FROM services WHERE id = ?`, a.service).Scan(&project)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE app_moves SET reason = substr(COALESCE(reason || '. ', '') || ?, 1, 500) WHERE id = ?`,
				agent.CleanText(a.server, 64)+" was revoked or enrolled as another machine: the new app was removed from ServerDock. Its containers and the volumes this move made are still on the machine it was", a.move); err != nil {
				return err
			}
			if err := noteBuiltGone(ctx, tx, a.service, now); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM services WHERE id = ?`, a.service); err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `DELETE FROM projects WHERE id = ? AND NOT EXISTS (SELECT 1 FROM services WHERE project_id = ?)`, project, project)
			return err
		}))
		if logRoot != "" {
			errs = errors.Join(errs, removeLogs(logRoot, a.service))
		}
	}
	return errs
}
