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

// portsState is what one server's routes keep about its forwarder; track 43-D fills it.
// A nil func is "there is nothing to send, and so nothing left to close".
type portsState struct {
	before, after func(context.Context) error
	confirm       func(context.Context, int64) error
}

// portsBefore runs before a proxy_apply, under the route lock: forwards that are gone or
// lost their target are closed first. portsAfter sends the full list after it.
func (r *Routes) portsBefore(ctx context.Context) error {
	if r.ports.before == nil {
		return nil
	}
	return r.ports.before(ctx)
}

func (r *Routes) portsAfter(ctx context.Context) error {
	if r.ports.after == nil {
		return nil
	}
	return r.ports.after(ctx)
}

// portsConfirm returns nil only when the agent's forwards no longer name a container of
// the service other than the one its routes now point at, so the previous one may be
// stopped or removed. A service without a forward always confirms.
func (r *Routes) portsConfirm(ctx context.Context, service int64) error {
	if r.ports.confirm == nil {
		return nil
	}
	return r.ports.confirm(ctx, service)
}
