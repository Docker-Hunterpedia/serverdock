package agentops

// IPv6 for the app network (plan 0043, E). Only the app network, only outgoing, and off unless
// --app-ipv6=on. The agent decides alone, once per start; the hub sends nothing. A network
// that exists is never changed, and one that vanishes is made again as it was.

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// ipv6DecideTimeout bounds the Docker calls of the decision at start.
const ipv6DecideTimeout = 10 * time.Second

// ipv6State is what was decided about the app network's IPv6 since this start.
type ipv6State struct {
	mu      sync.Mutex
	decided bool
	// seen: the network exists, or existed since this start; it is made again as it was.
	seen bool
	// subnet is the /64 a missing network is made with, or the existing one's; "": IPv4 only.
	subnet string
	// reason is why there is no IPv6, or the warning about a network that has it.
	reason string
}

// hostFS reads the host's files for the IPv6 checks; tests replace it.
var hostFS checks.IPv6FS = osFiles{}

type osFiles struct{}

func (osFiles) ReadFile(name string, limit int) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, fs.ErrInvalid
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err == nil && len(b) > limit {
		err = checks.ErrTooLarge
	}
	return b, err
}

func (osFiles) ReadDir(name string) ([]string, error) {
	entries, err := os.ReadDir(name)
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Name()
	}
	return out, err
}

// initIPv6 decides at start, when IPv6 is asked for. If Docker does not answer yet, the
// decision is taken when the app network is first asked for.
func (h *handlers) initIPv6() {
	if !h.AppIPv6 {
		return
	}
	h.ipv6.mu.Lock()
	defer h.ipv6.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), ipv6DecideTimeout)
	defer cancel()
	if err := h.decideIPv6(ctx); err != nil {
		h.Log.Warn("--app-ipv6=on: Docker did not answer; deciding when the app network is first needed", "err", err)
	}
}

// decideIPv6 needs h.ipv6.mu. An error means that nothing is decided yet.
func (h *handlers) decideIPv6(ctx context.Context) error {
	if h.ipv6.decided {
		return nil
	}
	n, err := h.Docker.NetworkInspect(ctx, h.network)
	switch {
	case err == nil:
		if n.Labels[LabelInstance] == h.Instance {
			h.sawNetwork(ctx, n)
		}
	case errors.Is(err, dockerapi.ErrNotFound):
		facts, ferr := h.Docker.Facts(ctx)
		if ferr != nil {
			return ferr
		}
		if why := checks.IPv6Host(hostFS, facts.Version); why != nil {
			h.ipv6.reason = why.Error()
			h.Log.Warn("--app-ipv6=on is refused: the app network will use IPv4", "reason", h.ipv6.reason)
		} else {
			h.ipv6.subnet = randomSubnet6()
		}
	default:
		return err
	}
	h.ipv6.decided = true
	return nil
}

// sawNetwork records an app network that exists and, when it has IPv6, checks again that
// Docker filters it. A failed check warns; the network stays.
func (h *handlers) sawNetwork(ctx context.Context, n dockerapi.NetworkInfo) {
	h.ipv6.seen, h.ipv6.subnet, h.ipv6.reason = true, "", ""
	if !n.EnableIPv6 {
		if h.AppIPv6 {
			h.ipv6.reason = "the app network was made without IPv6 and is not changed: see Gateway mode recovery in docs/architecture.md"
		}
		return
	}
	h.ipv6.subnet = n.Subnet6
	if h.ipv6.subnet == "" { // IPv6 on with a range that is not ours: a new one if it vanishes
		h.ipv6.subnet = randomSubnet6()
	}
	facts, err := h.Docker.Facts(ctx)
	if err == nil {
		err = checks.IPv6Firewall(hostFS, facts.Version)
	}
	if err == nil {
		err = checks.BridgeFilter6(hostFS)
	}
	if err != nil {
		h.ipv6.reason = "check Docker's IPv6 firewall: " + agent.CleanText(err.Error(), 160)
		h.Log.Warn("the app network has IPv6 and a firewall check failed", "reason", h.ipv6.reason)
	}
}

// ensureAppNetwork is NetworkEnsure for the app network, with what was decided about IPv6.
// A new network that Docker does not make with IPv6, or whose bridge traffic the kernel does
// not filter, is made without it.
func (h *handlers) ensureAppNetwork(ctx context.Context, spec dockerapi.NetworkSpec) (dockerapi.NetworkInfo, error) {
	h.ipv6.mu.Lock()
	defer h.ipv6.mu.Unlock()
	if h.AppIPv6 {
		if err := h.decideIPv6(ctx); err != nil {
			return dockerapi.NetworkInfo{}, err
		}
	}
	spec.Subnet6 = h.ipv6.subnet
	n, err := h.Docker.NetworkEnsure(ctx, spec)
	if h.ipv6.seen {
		return n, err
	}
	refusal := ""
	var ae *dockerapi.APIError
	switch {
	case err != nil && spec.Subnet6 != "" && (errors.As(err, &ae) || errors.Is(err, dockerapi.ErrSubnetOverlap) || errors.Is(err, dockerapi.ErrNetworkSettings)):
		refusal = "Docker did not make the network with IPv6: " + agent.CleanText(err.Error(), 140)
	case err != nil:
		return n, err
	case spec.Subnet6 != "" && n.Subnet6 == spec.Subnet6: // made just now
		why := checks.BridgeFilter6(hostFS)
		if why == nil {
			break
		}
		refusal = why.Error()
		rerr := h.Docker.NetworkRemoveIf(ctx, spec.Name, func(x dockerapi.NetworkInfo) error {
			if x.ID != n.ID || len(x.Used) != 0 {
				return errors.New("the network is in use")
			}
			return nil
		})
		if rerr != nil { // it stays, with a warning
			h.sawNetwork(ctx, n)
			return n, nil
		}
	case h.AppIPv6 && spec.Subnet6 == "": // made now without IPv6, as decided: the reason stays
		h.ipv6.seen = true
		return n, nil
	}
	if refusal != "" {
		spec.Subnet6 = ""
		if n, err = h.Docker.NetworkEnsure(ctx, spec); err != nil {
			return n, err // nothing is recorded: the next call tries again
		}
		h.sawNetwork(ctx, n)
		h.ipv6.reason = refusal
		h.Log.Warn("--app-ipv6=on is refused: the app network uses IPv4", "reason", refusal)
		return n, nil
	}
	h.sawNetwork(ctx, n)
	return n, nil
}

// ipv6Status is what server_info says about it; nil when nobody asked for IPv6. On means that
// the network has it, not that it was asked for.
func (h *handlers) ipv6Status() *agent.IPv6Status {
	if !h.AppIPv6 {
		return nil
	}
	h.ipv6.mu.Lock()
	defer h.ipv6.mu.Unlock()
	st := &agent.IPv6Status{On: h.ipv6.seen && h.ipv6.subnet != "", Reason: h.ipv6.reason}
	if !st.On && st.Reason == "" {
		st.Reason = "the app network is not made yet"
	}
	return st
}

// randomSubnet6 is a random private /64 (RFC 4193: fd and 40 random bits).
func randomSubnet6() string {
	var a [16]byte
	a[0] = 0xfd
	_, _ = rand.Read(a[1:6]) // crypto/rand does not fail
	return netip.PrefixFrom(netip.AddrFrom16(a), 64).String()
}
