package deploy

import (
	"context"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0046 A: moving or copying an app to another server. Track A fills this file and adds
// moveplan.go, moverun.go, moveback.go, movedomains.go and movenames.go beside it. A move asks
// jobs.Held (is the app being adopted), ForkServer and the previews tables before it starts.

// WireMoves sets what a move needs of the deploy side's hooks, DataHooks.MayRun first.
func WireMoves(h *DataHooks) {}

// registerMoveActions adds moves.plan, list, get, copy, move, go_back and cancel.
func registerMoveActions(r *actions.Registry, d *svcDeps) {}

// moveGuard refuses what a move does not allow of its two apps.
func (d *svcDeps) moveGuard(ctx context.Context, name string, in any) error { return nil }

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
