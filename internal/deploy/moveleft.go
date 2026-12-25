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
}

// ServerReady implements the question SettleMoves asks.
func (c MoveCleaner) ServerReady(server string) bool { return c.Ready == nil || c.Ready(server) }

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

// RetryMoveCleanup queues what waits for server ("": this one), which has just been synced.
func RetryMoveCleanup(ctx context.Context, db *store.Store, del MoveDeleter, server string) error {
	all, err := leftApps(ctx, db, ` AND COALESCE(m.to_server, '') = ? COLLATE NOCASE`, server)
	if err != nil {
		return err
	}
	var errs error
	for _, a := range all {
		errs = errors.Join(errs, removeLeft(ctx, del, a))
	}
	return errs
}

// ForgetRevokedMoves removes ServerDock's rows of the apps that failed moves left on a server
// that was revoked, and says on the move what stays on the machine. Nothing is sent there.
func ForgetRevokedMoves(ctx context.Context, db *store.Store, now time.Time) error {
	all, err := leftApps(ctx, db, ` AND EXISTS (SELECT 1 FROM servers s WHERE s.name = m.to_server AND s.state = 'revoked')`)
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
				agent.CleanText(a.server, 64)+" was revoked: the new app was removed from ServerDock. Its containers and the volumes this move made are still on that machine", a.move); err != nil {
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
	}
	return errs
}
