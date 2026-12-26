package dockerview

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0046 C: the Docker page of an enrolled server. What the page may see and remove there
// is decided by that server's agent (agent --docker-page); the panel only words it. One
// view of an enrolled server is kept, so choosing another drops what was read of the last.

// notCleanNote says why nothing is offered on a server that keeps others' objects.
const notCleanNote = "This server does not let the panel remove what ServerDock does not manage. Its root decides that with serverdock agent --docker-page=clean."

// enrolled is FullOps of an enrolled server: one lease per call, bound to its session.
type enrolled struct {
	servers deploy.ServerLeases
	server  string
}

func (e enrolled) lease(ctx context.Context) (*deploy.Lease, error) {
	return deploy.LeaseDockerServer(ctx, e.servers, e.server)
}

func leased[T any](ctx context.Context, e enrolled, f func(*agentops.Client) (T, error)) (T, error) {
	l, err := e.lease(ctx)
	if err != nil {
		var zero T
		return zero, err
	}
	defer l.Release()
	return f(l.Ops)
}

func (e enrolled) Inventory(ctx context.Context) (agentops.InventoryResult, error) {
	return leased(ctx, e, func(c *agentops.Client) (agentops.InventoryResult, error) { return c.InventoryWithMode(ctx) })
}

func (e enrolled) VolumeSizes(ctx context.Context) (agentops.VolumeSizesResult, error) {
	return leased(ctx, e, func(c *agentops.Client) (agentops.VolumeSizesResult, error) { return c.VolumeSizes(ctx) })
}

func (e enrolled) PreviewStopped(ctx context.Context) (dockerapi.InvList[dockerapi.InvContainer], error) {
	return leased(ctx, e, func(c *agentops.Client) (dockerapi.InvList[dockerapi.InvContainer], error) {
		return c.PreviewStopped(ctx)
	})
}

func (e enrolled) PreviewBuildCache(ctx context.Context, cutoff time.Time) (agentops.BuildCacheSummary, error) {
	return leased(ctx, e, func(c *agentops.Client) (agentops.BuildCacheSummary, error) { return c.PreviewBuildCache(ctx, cutoff) })
}

func (e enrolled) RemoveForeign(ctx context.Context, a agentops.RemoveForeignArgs) (agentops.RemoveForeignResult, error) {
	return leased(ctx, e, func(c *agentops.Client) (agentops.RemoveForeignResult, error) { return c.RemoveForeign(ctx, a) })
}

func (e enrolled) PreviewUsers(ctx context.Context, kind string, refs []string) ([]agentops.RefUsers, error) {
	return leased(ctx, e, func(c *agentops.Client) ([]agentops.RefUsers, error) { return c.PreviewUsers(ctx, kind, refs) })
}

// On is the view of this server ("") or of an enrolled one that is connected now: a server
// that is not connected shows no old list.
func (v *View) On(ctx context.Context, server string) (*View, error) {
	if server == "" {
		return v, nil
	}
	if v.Servers == nil {
		return nil, actions.Unavailable("the Docker page of other servers is not wired")
	}
	e := enrolled{v.Servers, server}
	l, err := e.lease(ctx)
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.other != nil && (err != nil || v.other.server != server) {
		v.other.Invalidate()
		v.other = nil
	}
	if err != nil {
		return nil, err
	}
	l.Release()
	// The server's agent labels what it makes with its own install id, not the panel's.
	var instance string
	if err := v.DB.R.QueryRowContext(ctx, `SELECT COALESCE(instance_id, '') FROM servers WHERE name = ? COLLATE NOCASE`, server).Scan(&instance); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if len(instance) < 8 {
		return nil, actions.Unavailable("%s is still being checked: try again in a moment", server)
	}
	if v.other != nil && v.other.Install != instance { // enrolled again
		v.other.Invalidate()
		v.other = nil
	}
	if v.other == nil {
		d := v.Deps
		d.Install = instance
		d.Servers, d.Ops, d.Full = nil, e, e
		d.Gate = v.Gate.For(server)
		// managed_images names this server's images only: there, what a deploy ran is
		// ServerDock's. It is read again before each removal.
		d.Managed = func(ctx context.Context) (map[string]string, error) { return ranOn(ctx, v.DB, server) }
		v.other = New(d)
		v.other.server = server
	}
	return v.other, nil
}

// ranOn are the images that deploys on an enrolled server ran.
func ranOn(ctx context.Context, db *store.Store, server string) (map[string]string, error) {
	rows, err := db.R.QueryContext(ctx, `SELECT DISTINCT image_id FROM deploys WHERE image_id IS NOT NULL AND server_name = ? COLLATE NOCASE`, server)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = ""
	}
	return out, rows.Err()
}
