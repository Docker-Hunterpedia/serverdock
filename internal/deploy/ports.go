package deploy

import (
	"context"
	"database/sql"
	"slices"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Public ports (plan 0043, D) are track 43-D's: everything here is its stub.

// forward is one saved port forward that may be opened.
type forward struct {
	id       int64
	database bool
}

// forwardsToOpen lists the forwards that may be open. A held one (since a state restore,
// until an admin confirms it) is never among them. An error means none may be opened.
func forwardsToOpen(ctx context.Context, q queryer) ([]forward, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, mode <> 'plain' FROM port_forwards WHERE held = 0 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []forward
	for rows.Next() {
		var f forward
		if err := rows.Scan(&f.id, &f.database); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// DatabaseAccessOpen reports whether any database of this server may be reached from
// outside. The local agent asks before it starts a container made with raw sockets.
func DatabaseAccessOpen(ctx context.Context, db *sql.DB) (bool, error) {
	list, err := forwardsToOpen(ctx, db)
	return slices.ContainsFunc(list, func(f forward) bool { return f.database }), err
}

// registerPortActions registers ports.list, ports.set, ports.close, ports.confirm and
// ports.activity.
func registerPortActions(_ *actions.Registry, _ *svcDeps) {}

// portsBefore runs before a proxy_apply, under the route lock: forwards that are gone or
// lost their target are closed first. portsAfter sends the full list after it.
func (r *Routes) portsBefore(_ context.Context) error { return nil }
func (r *Routes) portsAfter(_ context.Context) error  { return nil }

// portsConfirm returns nil only when the agent's forwards no longer name a container of
// the service that is about to be stopped or removed. A service without a forward always
// confirms.
func (r *Runner) portsConfirm(_ context.Context, _ int64) error { return nil }
