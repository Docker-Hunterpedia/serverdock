package agentops

import (
	"context"
	"encoding/json"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/probe"
)

// probe_run (plan 0063 D3): the addresses of uptime checks, asked once from this server.
// The limits and the address rule are here, on the asking server, whatever the panel sends.

// ProbeArgs is the request.
type ProbeArgs struct {
	Checks []probe.Request `json:"checks"`
}

// ProbeResults is the answer, in the order of the request.
type ProbeResults struct {
	Results []probe.Result `json:"results"`
}

func (h *handlers) probeRun(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a ProbeArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if len(a.Checks) == 0 || len(a.Checks) > probe.MaxChecks {
		return nil, opErr(agent.CodeInvalid, "1 to %d checks in one call", probe.MaxChecks)
	}
	for _, c := range a.Checks {
		if err := c.Validate(); err != nil {
			return nil, opErr(agent.CodeInvalid, "%v", err)
		}
	}
	if !h.probing.TryLock() {
		return nil, opErr(agent.CodeConflict, "checks are still being asked")
	}
	defer h.probing.Unlock()
	return ProbeResults{Results: probe.Prober{Rule: h.probeRule}.Run(ctx, a.Checks)}, nil
}

// probeRule reads this server's addresses and networks, now. false: they cannot all be
// read, and then nothing is asked.
func (h *handlers) probeRule(ctx context.Context) (netpolicy.ProbeRule, bool) {
	var r netpolicy.ProbeRule
	var err error
	if r.Own, err = policy.HostInterfaceAddrs(); err != nil {
		return r, false
	}
	if r.OnLink, err = policy.HostInterfacePrefixes(); err != nil {
		return r, false
	}
	nets, err := h.Docker.NetworkSubnetsAllFamilies(ctx)
	if err != nil {
		return r, false
	}
	for _, n := range nets {
		r.Containers = append(append(r.Containers, n.Subnets...), n.Subnets6...)
	}
	return r, true
}
