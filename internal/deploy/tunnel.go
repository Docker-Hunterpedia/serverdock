package deploy

import (
	"context"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
)

// The hub's side of the Cloudflare tunnel (plan 0041, track 41-E). Until that track fills
// them, these do nothing.

// viaAddIn is the way-in part of domains.add.
type viaAddIn struct{}

func registerTunnelActions(*actions.Registry, *svcDeps) {}

// ensureTunnel makes a server's tunnel match what is wanted, after its sync.
func (ss *ServerSync) ensureTunnel(context.Context, string, *Lease) {}

// TunnelsTask is the daily ensure of every tunnel.
func (h *Housekeeping) TunnelsTask(context.Context) (string, error) {
	return "", housekeeping.ErrSkipped
}
