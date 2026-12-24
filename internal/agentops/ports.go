package agentops

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Public ports (plan 0043, D) are track 43-D's: everything here is its stub.

// forwarderState is what the agent keeps about its forwarder; track 43-D fills it.
type forwarderState struct{}

// portsMayStart refuses to start a container made with NET_RAW while database access is
// open on this server, and when that cannot be read. An enrolled agent (h.Remote) has no
// server beside it and never has a port forward; a local one without Deps.DatabaseAccess
// cannot read it.
func (h *handlers) portsMayStart(ctx context.Context, info dockerapi.ContainerInfo) error {
	// Docker reports the capability as NET_RAW or CAP_NET_RAW.
	if slices.ContainsFunc(info.CapDrop, func(c string) bool { return strings.HasSuffix(c, policy.NetRaw) }) || h.DatabaseAccess == nil && h.Remote {
		return nil
	}
	open, err := false, errors.New("no way to read it")
	if h.DatabaseAccess != nil {
		open, err = h.DatabaseAccess(ctx)
	}
	switch {
	case err != nil:
		return opErr(agent.CodeConflict, "it cannot be read whether database access is open, so a container made with raw sockets is not started; try again")
	case open:
		return opErr(agent.CodeConflict, "database access is open on this server and this container was made with raw sockets: redeploy the app")
	}
	return nil
}

// portOps are ports_apply, ports_read and db_ca_read.
func (h *handlers) portOps() map[string]agent.Handler {
	return notBuilt("public ports are not available on this server", agent.OpPortsApply, agent.OpPortsRead, agent.OpDBCaRead)
}
