package agentops

import "github.com/Docker-Hunterpedia/serverdock/internal/agent"

// IPv6 for the app network (plan 0043, E) is track 43-E's: everything here is its stub.

// ipv6State is what initIPv6 decided; track 43-E fills it.
type ipv6State struct{}

// initIPv6 decides, once per start, whether the app network gets IPv6 (Deps.AppIPv6).
func (h *handlers) initIPv6() {
	if h.AppIPv6 {
		h.Log.Warn("--app-ipv6=on has no effect yet: the app network uses IPv4")
	}
}

// ipv6Status is what server_info says about it; nil when nobody asked for IPv6.
func (h *handlers) ipv6Status() *agent.IPv6Status {
	if !h.AppIPv6 {
		return nil
	}
	return &agent.IPv6Status{Reason: "IPv6 for apps is not available in this version"}
}
