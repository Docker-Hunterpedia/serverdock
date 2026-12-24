package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Public ports (plan 0043, D). The forwarder itself is agent/forward; it is reached through
// Forwarder, so that the slim agent, which forwards no port, does not link it.

// The bounds of ports_apply and ports_read.
const (
	MaxPortForwards = 50
	MaxPortRanges   = 200 // in all forwards together
)

// The states of a forwarded port.
const (
	PortOpen    = "open"    // the listener accepts
	PortWaiting = "waiting" // no target: closed
	PortFailed  = "failed"  // the port could not be bound: closed until it is tried again
	PortRefused = "refused" // the target is not a running container of the service: closed
)

// PortForward is one public port of ports_apply.
type PortForward struct {
	Proto   string `json:"proto"` // tcp or udp
	Port    int    `json:"port"`
	Service int64  `json:"service"`
	// Target is the running container the port's traffic goes to, "ip:port"; "" keeps the
	// port closed.
	Target string   `json:"target,omitempty"`
	Allow  []string `json:"allow,omitempty"` // ranges that may connect
	Public bool     `json:"public,omitempty"`
}

// PortsApplyArgs is the complete list: what it does not name is closed. Retry also binds
// the failed ports again.
type PortsApplyArgs struct {
	Forwards []PortForward `json:"forwards"`
	Retry    bool          `json:"retry,omitempty"`
}

// PortStatus is what became of one forward.
type PortStatus struct {
	Proto string `json:"proto"`
	Port  int    `json:"port"`
	State string `json:"state"`
	Error string `json:"error,omitempty"`
}

// PortsApplyResult answers ports_apply.
type PortsApplyResult struct {
	Ports []PortStatus `json:"ports"`
}

// PortSeen is one address that tried a port.
type PortSeen struct {
	Addr   string    `json:"addr"`
	Result string    `json:"result"`
	At     time.Time `json:"at"`
}

// PortTrace is one forwarded port's state and activity.
type PortTrace struct {
	Proto   string            `json:"proto"`
	Port    int               `json:"port"`
	State   string            `json:"state"`
	Error   string            `json:"error,omitempty"`
	Active  int               `json:"active"`
	Counts  map[string]uint64 `json:"counts,omitempty"`
	Dropped uint64            `json:"dropped,omitempty"`
	Last    []PortSeen        `json:"last,omitempty"`
}

// PortsReadResult answers ports_read.
type PortsReadResult struct {
	Ports []PortTrace `json:"ports"`
}

// Forwarder opens and closes the public ports. Apply's error means that nothing changed.
type Forwarder interface {
	// Apply takes a checked list; refuse are addresses that may never connect and targets
	// the ranges a target may be in.
	Apply(forwards []PortForward, refuse, targets []netip.Prefix, retry bool) ([]PortStatus, error)
	Read() []PortTrace
}

// forwarderState is what the agent keeps about its forwarder.
type forwarderState struct{}

// neverAPeer are refused on every port besides the containers' networks and this server's
// own addresses: loopback and link-local, where metadata services live.
func neverAPeer() []netip.Prefix {
	return []netip.Prefix{
		netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128"),
		netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("fe80::/10"),
	}
}

func (h *handlers) portsApply(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a PortsApplyArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := h.checkForwards(a.Forwards); err != nil {
		return nil, err
	}
	var refuse, targets []netip.Prefix
	refused := map[int]bool{}
	if slices.ContainsFunc(a.Forwards, func(f PortForward) bool { return f.Target != "" }) {
		// Only an open port needs Docker: closing works while it does not answer.
		subnet, err := h.recordedSubnet(ctx)
		if err != nil {
			return nil, err
		}
		app, err := netip.ParsePrefix(subnet)
		if err != nil {
			return nil, opErr(agent.CodeConflict, "the app network's recorded subnet cannot be read")
		}
		targets = []netip.Prefix{app}
		if refuse, err = h.refusedPeers(ctx); err != nil {
			return nil, err
		}
		own, err := h.runningByService(ctx)
		if err != nil {
			return nil, err
		}
		for i, f := range a.Forwards {
			if f.Target == "" {
				continue
			}
			to := netip.MustParseAddrPort(f.Target) // checkForwards parsed it
			// The hub names the target; this server checks that it is that service's.
			if !app.Contains(to.Addr()) || !own[f.Service][to.Addr()] {
				a.Forwards[i].Target, refused[i] = "", true
			}
		}
	}
	if h.Forwarder == nil {
		return nil, opErr(agent.CodeConflict, "public ports are not available on this server")
	}
	got, err := h.Forwarder.Apply(a.Forwards, refuse, targets, a.Retry)
	if err != nil {
		h.Log.Warn("the public ports could not be applied", "err", err)
		return nil, opErr(agent.CodeConflict, "the public ports could not be applied")
	}
	for i := range got {
		if refused[i] {
			got[i].State, got[i].Error = PortRefused, "the address is not a running container of the app"
		}
	}
	return PortsApplyResult{Ports: got}, nil
}

// checkForwards is the boundary of ports_apply: the hub's list is not trusted to be sane.
func (h *handlers) checkForwards(list []PortForward) error {
	if len(list) > MaxPortForwards {
		return opErr(agent.CodeInvalid, "at most %d forwarded ports", MaxPortForwards)
	}
	seen, ranges := map[string]bool{}, 0
	for _, f := range list {
		what := fmt.Sprintf("%s port %d", f.Proto, f.Port)
		if f.Proto != "tcp" && f.Proto != "udp" {
			return opErr(agent.CodeInvalid, "the protocol of a port is tcp or udp")
		}
		if err := policy.ValidatePublicPort(f.Port, h.ReservedPorts...); err != nil {
			return opErr(agent.CodePolicy, "%s: %v", what, err)
		}
		if seen[what] {
			return opErr(agent.CodeInvalid, "%s is listed twice", what)
		}
		seen[what] = true
		if f.Target != "" {
			if to, err := netip.ParseAddrPort(f.Target); err != nil || !to.Addr().Is4() || to.Port() == 0 {
				return opErr(agent.CodeInvalid, "%s: the target is not an address and a port", what)
			}
		}
		if ranges += len(f.Allow); ranges > MaxPortRanges {
			return opErr(agent.CodeInvalid, "at most %d address ranges in all", MaxPortRanges)
		}
	}
	return nil
}

// refusedPeers are the subnets of every Docker network (no container may use a public
// port), this server's own addresses and neverAPeer.
func (h *handlers) refusedPeers(ctx context.Context) ([]netip.Prefix, error) {
	nets, err := h.Docker.NetworkSubnetsAllFamilies(ctx)
	if err != nil {
		return nil, h.fail(ctx, agent.OpPortsApply, err)
	}
	out := neverAPeer()
	for _, n := range nets {
		out = append(append(out, n.Subnets...), n.Subnets6...)
	}
	own, err := h.addrs()
	if err != nil {
		return nil, opErr(agent.CodeConflict, "this server's addresses cannot be read")
	}
	for _, x := range own {
		out = append(out, netip.PrefixFrom(x, x.BitLen()))
	}
	return out, nil
}

func interfaceAddrs() ([]netip.Addr, error) {
	all, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, a := range all {
		if n, ok := a.(*net.IPNet); ok {
			if x, ok := netip.AddrFromSlice(n.IP); ok {
				out = append(out, x.Unmap())
			}
		}
	}
	return out, nil
}

// runningByService is the addresses of the running containers of each service on the app
// network.
func (h *handlers) runningByService(ctx context.Context) (map[int64]map[netip.Addr]bool, error) {
	all, err := h.Docker.ContainerList(ctx, dockerapi.ListOptions{Labels: h.labels})
	if err != nil {
		return nil, h.fail(ctx, agent.OpPortsApply, err)
	}
	out := map[int64]map[netip.Addr]bool{}
	for _, c := range all {
		svc, err := strconv.ParseInt(c.Labels[LabelService], 10, 64)
		n, on := c.Networks[h.network]
		if err != nil || !on || c.Labels[LabelInstance] != h.Instance || c.State != "running" && c.State != "restarting" {
			continue
		}
		for _, v := range []string{n.IPAddress, n.ConfiguredIPv4} {
			if a, err := netip.ParseAddr(v); err == nil && a.Is4() {
				if out[svc] == nil {
					out[svc] = map[netip.Addr]bool{}
				}
				out[svc][a] = true
			}
		}
	}
	return out, nil
}

func (h *handlers) portsRead(context.Context, json.RawMessage, *agent.Out) (any, error) {
	if h.Forwarder == nil {
		return nil, opErr(agent.CodeConflict, "public ports are not available on this server")
	}
	return PortsReadResult{Ports: h.Forwarder.Read()}, nil
}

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

// portOps are ports_apply, ports_read and db_ca_read (database access, not built yet).
func (h *handlers) portOps() map[string]agent.Handler {
	out := notBuilt("database access from outside is not available yet", agent.OpDBCaRead)
	out[agent.OpPortsApply], out[agent.OpPortsRead] = h.portsApply, h.portsRead
	return out
}
