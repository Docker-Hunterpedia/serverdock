package deploy

import (
	"context"
	"fmt"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
)

// The hub's side of the Cloudflare tunnel (plan 0041, track 41-E).

// viaPart puts into a server's domain part how each name reaches it, and whether the server has
// a tunnel: the proxy then serves the tunnel's socket. A name being removed with its tunnel
// keeps its way in the database; the socket goes with the tunnel's state.
func (d *domainRoutes) viaPart(ctx context.Context, r *Routes, p *domainPart) error {
	var n int
	if err := r.db.R.QueryRowContext(ctx, `SELECT count(*) FROM tunnels WHERE ifnull(server_name, '') = ? COLLATE NOCASE AND state = 'on'`, r.server).Scan(&n); err != nil {
		return fmt.Errorf("reading the tunnel: %w", err)
	}
	p.tunnel = n > 0
	rows, err := r.db.R.QueryContext(ctx, `SELECT name, via FROM domains WHERE via <> 'direct'`)
	if err != nil {
		return fmt.Errorf("reading the domains' way in: %w", err)
	}
	defer rows.Close()
	via := map[string]string{}
	for rows.Next() {
		var name, v string
		if err := rows.Scan(&name, &v); err != nil {
			return err
		}
		via[name] = v
	}
	for i := range p.specs {
		if !p.specs[i].Block {
			p.specs[i].Via = via[p.specs[i].Host]
		}
	}
	return rows.Err()
}

// viaAddIn is the way-in part of domains.add.
type viaAddIn struct{}

func registerTunnelActions(*actions.Registry, *svcDeps) {}

// ensureTunnel makes a server's tunnel match what is wanted, after its sync.
func (ss *ServerSync) ensureTunnel(context.Context, string, *Lease) {}

// TunnelsTask is the daily ensure of every tunnel.
func (h *Housekeeping) TunnelsTask(context.Context) (string, error) {
	return "", housekeeping.ErrSkipped
}
