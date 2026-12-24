package agentops

import "github.com/Docker-Hunterpedia/serverdock/internal/agent"

// Public ports (plan 0043, D) are track 43-D's: everything here is its stub.

// portOps are ports_apply, ports_read and db_ca_read.
func (h *handlers) portOps() map[string]agent.Handler {
	return notBuilt("public ports are not available on this server", agent.OpPortsApply, agent.OpPortsRead, agent.OpDBCaRead)
}
