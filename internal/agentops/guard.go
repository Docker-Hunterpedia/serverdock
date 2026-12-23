package agentops

import (
	"context"
	"fmt"
	"slices"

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

// GuardCall runs one guard op and decodes its answer into dst; internal/deploy owns the
// arguments and answers. Any other op is refused here: each has its own checked method.
func (c *Client) GuardCall(ctx context.Context, op string, args, dst any) error {
	if !slices.Contains(guardOps, op) {
		return fmt.Errorf("agentops: %s is not a guard op", agent.CleanText(op, 40))
	}
	return c.call(ctx, op, args, dst, nil)
}

// guarded reports a request that wants an app protected or closed.
func (a ApplyArgs) guarded() bool {
	return slices.ContainsFunc(a.Routes, func(r Route) bool { return r.Guard != 0 || r.Closed }) ||
		slices.ContainsFunc(a.Domains, func(d DomainSpec) bool { return d.Guard != 0 || d.Closed })
}
