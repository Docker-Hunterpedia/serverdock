package agentops

import (
	"context"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// Public ports (plan 0043, D) are track 43-D's: everything here is its stub.

// portsMayStart refuses to start a container made with NET_RAW while database access is
// open on this server.
func (h *handlers) portsMayStart(_ context.Context, _ dockerapi.ContainerInfo) error { return nil }

// portOps are ports_apply, ports_read and db_ca_read.
func (h *handlers) portOps() map[string]agent.Handler {
	return notBuilt("public ports are not available on this server", agent.OpPortsApply, agent.OpPortsRead, agent.OpDBCaRead)
}
