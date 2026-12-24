package agentops

// IPv6 for the app network (plan 0043, E). Only the app network, only outgoing, and off unless
// --app-ipv6=on. The agent decides alone, once per start; the hub sends nothing. A network
// with containers is never changed. One that vanishes is made again, with IPv6 only when the
// firewall checks pass: none is made, or kept new, with IPv6 while they fail.

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"strings"
	"sync"
	"syscall"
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
	// seen: the network exists, or existed since this start.
	seen bool
	// subnet is the /64 a missing network is made with, or the existing one's; "": IPv4 only.
	subnet string
	// reason is why there is no IPv6, or the warning about a network that has it.
	reason string
	// held is set when the record of Docker's filter could not be used.
	held error

	// shown is what was last told, under its own lock: a status never waits for Docker.
	shownMu sync.Mutex
	shown   *agent.IPv6Status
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

// Changed is the later of the name's own change time and, for a link, its target's: a link
// that was switched to an older file is a change.
func (osFiles) Changed(name string) (time.Time, error) {
	var last time.Time
	for _, stat := range [...]func(string) (os.FileInfo, error){os.Lstat, os.Stat} {
		st, err := stat(name)
		if err != nil {
			return time.Time{}, err
		}
		sys, ok := st.Sys().(*syscall.Stat_t)
		if !ok {
			return time.Time{}, fs.ErrInvalid
		}
		if t := time.Unix(int64(sys.Ctim.Sec), int64(sys.Ctim.Nsec)); t.After(last) {
			last = t
		}
	}
	return last, nil
}

func (osFiles) ReadDir(name string) ([]string, error) {
	entries, err := os.ReadDir(name)
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Name()
	}
	return out, err
}

// initIPv6 looks at every start, also with the option off, whether Docker's filter is turned
// off, and decides when IPv6 is asked for. If Docker does not answer yet, that
// happens when the app network is first asked for. With the option off, a network with IPv6 is
// seen, and checked again, by whoever first asks for it (network_ensure, server_info).
func (h *handlers) initIPv6() {
	why := h.rememberFilter()
	if errors.Is(why, errFilterRecord) {
		h.ipv6.held = why
	}
	if why != nil && h.Data != "" { // only tests have no data folder
		h.Log.Warn("IPv6 is refused for what was seen of Docker's settings", "reason", why)
	}
	if !h.AppIPv6 {
		return
	}
	h.ipv6.mu.Lock()
	defer h.ipv6.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), ipv6DecideTimeout)
	defer cancel()
	if err := h.decideIPv6(ctx); err != nil {
		h.Log.Debug("IPv6: Docker did not answer; deciding when the app network is first needed", "err", err)
	}
}

// decideIPv6 needs h.ipv6.mu. An error means that nothing is decided yet.
func (h *handlers) decideIPv6(ctx context.Context) error {
	if h.ipv6.decided {
		return nil
	}
	n, err := h.Docker.NetworkInspect(ctx, h.network)
	switch {
	case err == nil && n.Labels[LabelInstance] != h.Instance:
		// Not decided: network_ensure refuses it, and it is looked at again.
		h.ipv6.reason = "A Docker network with the app network's name exists and is not ServerDock's."
		h.tellIPv6()
		return nil
	case err == nil:
		h.ipv6.reason = ""
		h.sawNetwork(ctx, n)
	case errors.Is(err, dockerapi.ErrNotFound):
		h.ipv6.reason = ""
		engine, ferr := h.engine(ctx)
		if ferr != nil {
			return ferr
		}
		if why := h.held(checks.IPv6Host(hostFS, engine)); why != nil {
			h.ipv6.reason = sentence(why.Error())
			h.Log.Warn("--app-ipv6=on is refused: the app network will use IPv4", "reason", h.ipv6.reason)
		} else {
			h.ipv6.subnet = randomSubnet6()
		}
	default:
		return err
	}
	h.ipv6.decided = true
	h.tellIPv6()
	return nil
}

// engine is what Docker says about itself, for the checks.
func (h *handlers) engine(ctx context.Context) (checks.Engine, error) {
	f, err := h.Docker.Facts(ctx)
	return checks.Engine{Version: f.Version, API: f.DaemonAPIVersion, Firewall: f.FirewallBackend}, err
}

// observeIPv6 takes note of the app network another op has read, once per start. While
// network_ensure runs it does nothing: that op records what it finds.
func (h *handlers) observeIPv6(ctx context.Context, n dockerapi.NetworkInfo) {
	if !n.EnableIPv6 && !h.AppIPv6 || !h.ipv6.mu.TryLock() {
		return
	}
	defer h.ipv6.mu.Unlock()
	if h.ipv6.seen {
		return
	}
	h.sawNetwork(ctx, n)
	h.ipv6.decided = true
	h.tellIPv6()
}

// tellIPv6 records the state for ipv6Status and gives it to this server's own panel
// (Deps.OnIPv6). It needs h.ipv6.mu.
func (h *handlers) tellIPv6() {
	st := &agent.IPv6Status{On: h.ipv6.seen && h.ipv6.subnet != "", Reason: h.ipv6.reason, Subnet: h.ipv6.subnet}
	if !st.On && !h.AppIPv6 && st.Reason == "" {
		st = nil
	} else if !st.On && st.Reason == "" {
		st.Reason = "The app network is not made yet."
	}
	h.ipv6.shownMu.Lock()
	h.ipv6.shown = st
	h.ipv6.shownMu.Unlock()
	if h.OnIPv6 != nil {
		h.OnIPv6(st)
	}
}

// sawNetwork records an app network that exists and, when it has IPv6, checks again that
// Docker filters it. A failed check warns; the network stays.
func (h *handlers) sawNetwork(ctx context.Context, n dockerapi.NetworkInfo) {
	wasIPv4 := h.ipv6.subnet == ""
	h.ipv6.seen = true
	if !n.EnableIPv6 {
		h.ipv6.subnet = ""
		// Why there is no IPv6, once said, stays for this start.
		if h.AppIPv6 && !(wasIPv4 && h.ipv6.reason != "") {
			h.ipv6.reason = "The app network was made without IPv6 and is not changed: see Gateway mode recovery in docs/architecture.md."
		}
		return
	}
	h.ipv6.subnet, h.ipv6.reason = n.Subnet6, ""
	if h.ipv6.subnet == "" { // IPv6 on with a range that is not ours: a new one if it vanishes
		h.ipv6.subnet = randomSubnet6()
	}
	engine, err := h.engine(ctx)
	if err != nil {
		h.Log.Warn("IPv6: Docker did not say its version", "err", err)
		err = errors.New("Docker did not answer")
	} else {
		err = h.held(checks.IPv6Firewall(hostFS, engine))
	}
	if err == nil {
		err = checks.BridgeFilter6(hostFS)
	}
	if err != nil {
		h.ipv6.reason = "The app network has IPv6, but a check of Docker's firewall failed: " + agent.CleanText(err.Error(), 110) + "."
		h.Log.Warn("the app network has IPv6 and a firewall check failed", "err", err)
	}
}

// ensureAppNetwork is NetworkEnsure for the app network, with what was decided about IPv6.
// A network is made with IPv6 only when the firewall checks pass directly before, and is
// removed again when the kernel then does not filter its bridge traffic; it is then made
// without IPv6.
func (h *handlers) ensureAppNetwork(ctx context.Context, spec dockerapi.NetworkSpec) (dockerapi.NetworkInfo, error) {
	h.ipv6.mu.Lock()
	defer h.ipv6.mu.Unlock()
	defer h.tellIPv6()
	var none dockerapi.NetworkInfo
	if h.AppIPv6 {
		if err := h.decideIPv6(ctx); err != nil {
			return none, err
		}
	}
	spec.Subnet6 = h.ipv6.subnet
	refusal := ""
	if spec.Subnet6 != "" {
		engine, err := h.engine(ctx)
		if err != nil {
			return none, err
		}
		if why := h.held(checks.IPv6Firewall(hostFS, engine)); why != nil {
			// An existing network is not judged by the spec; a missing one is made IPv4.
			refusal, spec.Subnet6 = sentence(why.Error()), ""
		}
	}
	n, err := h.Docker.NetworkEnsure(ctx, spec)
	var ae *dockerapi.APIError
	if err != nil && spec.Subnet6 != "" && (errors.As(err, &ae) || errors.Is(err, dockerapi.ErrSubnetOverlap) || errors.Is(err, dockerapi.ErrNetworkSettings)) {
		h.Log.Warn("Docker did not make the app network with IPv6", "err", err)
		refusal, spec.Subnet6 = "Docker did not make the network with IPv6. ServerDock's log has Docker's answer.", ""
		n, err = h.Docker.NetworkEnsure(ctx, spec)
	}
	if err != nil {
		return n, err // nothing is recorded: the next call tries again
	}
	// A network that fails the bridge check is removed when nothing was ever on it: it was made
	// just now, or ServerDock stopped before it could check it.
	if why := checks.BridgeFilter6(hostFS); n.EnableIPv6 && why != nil {
		unused, err := h.unusedNetwork(ctx, spec.Name, n)
		if err != nil {
			return none, err
		}
		if unused {
			rerr := h.Docker.NetworkRemoveIf(ctx, spec.Name, func(x dockerapi.NetworkInfo) error {
				if x.ID != n.ID || len(x.Used) != 0 {
					return errors.New("the network is in use")
				}
				return nil
			})
			if rerr != nil { // the next call tries again
				h.ipv6.reason = sentence(why.Error())
				return none, fmt.Errorf("the app network has IPv6, %w; removing it failed: %w", why, rerr)
			}
			refusal, spec.Subnet6 = sentence(why.Error()), ""
			if n, err = h.Docker.NetworkEnsure(ctx, spec); err != nil {
				return n, err
			}
		}
	}
	h.sawNetwork(ctx, n)
	if refusal != "" && !n.EnableIPv6 {
		h.ipv6.reason = refusal
		h.Log.Warn("the app network uses IPv4", "reason", refusal)
	}
	return n, nil
}

// unusedNetwork says whether no container, running or stopped, is on the network.
func (h *handlers) unusedNetwork(ctx context.Context, name string, n dockerapi.NetworkInfo) (bool, error) {
	if n.Created {
		return true, nil
	}
	if len(n.Used) != 0 {
		return false, nil
	}
	list, err := h.Docker.ContainerList(ctx, dockerapi.ListOptions{All: true})
	if err != nil {
		return false, err
	}
	for _, c := range list {
		if _, on := c.Networks[name]; on {
			return false, nil
		}
	}
	return true, nil
}

// ipv6Status is what server_info says about it; nil when IPv6 was not asked for and the app
// network has none. On means that the network has it, not that it was asked for. A reason
// with On true is a warning.
func (h *handlers) ipv6Status() *agent.IPv6Status {
	h.ipv6.shownMu.Lock()
	defer h.ipv6.shownMu.Unlock()
	if h.ipv6.shown == nil && h.AppIPv6 {
		return &agent.IPv6Status{Reason: "The app network is not made yet."}
	}
	return h.ipv6.shown
}

// sentence makes a check's text one to show.
func sentence(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

// randomSubnet6 is a random private /64 (RFC 4193: fd and 40 random bits).
func randomSubnet6() string {
	var a [16]byte
	a[0] = 0xfd
	_, _ = rand.Read(a[1:6]) // crypto/rand does not fail
	return netip.PrefixFrom(netip.AddrFrom16(a), 64).String()
}
