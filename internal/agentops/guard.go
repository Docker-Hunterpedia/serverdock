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

// GuardDir holds the saved policies below the data directory.
const GuardDir = "guard"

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

// maxGuard is the largest service id that JSON readers keep exactly.
const maxGuard = 1 << 53

// checkGuard refuses an app that is to be protected or closed where nothing here can do it:
// ignoring the wish would serve the app open.
func (h *handlers) checkGuard(guard int64, closed bool) error {
	switch {
	case guard < 0 || guard > maxGuard:
		return opErr(agent.CodeInvalid, "the protected app's number is not valid")
	case closed && guard == 0:
		return opErr(agent.CodeInvalid, "a closed app needs its number")
	case guard != 0 && !h.canGuard():
		return opErr(agent.CodeConflict, "this server cannot protect apps yet: update its agent")
	}
	return nil
}

// canGuard reports whether policies can reach this agent; only then is guard/1 listed.
func (h *handlers) canGuard() bool {
	return h.Guard != nil && h.Guard.Handlers()[agent.OpGuardPut] != nil
}
