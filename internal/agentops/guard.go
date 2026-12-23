package agentops

import (
	"context"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// Guard is what protects this server's apps (internal/guardops, plan 0040). Its handlers
// decode and check their own arguments. Without it the guard ops are not served and
// guard/1 is not listed; the slim agent never has one.
type Guard interface {
	// Load puts the saved policies in force. It is called before the saved routes.
	Load(ctx context.Context)
	// Handlers are the guard's ops by op name.
	Handlers() map[string]agent.Handler
	// Close writes out what is buffered, within a bound, at a normal stop.
	Close()
}

// guardOps are the only names taken from Guard.Handlers.
var guardOps = []string{agent.OpGuardPut, agent.OpGuardRead, agent.OpGuardUnban, agent.OpRequestsRead, agent.OpRequestsPrune, agent.OpNetdataPut}
