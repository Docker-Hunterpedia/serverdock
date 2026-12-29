package agentops

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

// Remote-only rules (plan 0031 D2, D3, ADR 0030 decision 4). A remote agent assumes the
// hub may be compromised: it takes nothing from a request that it can decide itself.
// Every function here is reached only when Deps.Remote is set, so the local agent's
// behaviour is unchanged.

// checkRemoteDeps refuses a Deps that gives a remote agent more than it may have: bind
// mounts, S3 backups, loopback registries. The wiring test pins the same rule.
func checkRemoteDeps(d Deps) error {
	switch {
	case d.BindCheck != nil || d.CheckBindSource != nil:
		return errors.New("agentops: a remote agent takes no bind-mount check (bind mounts are off)")
	case d.S3Dial != nil || d.OpenTarget != nil:
		return errors.New("agentops: a remote agent takes no S3 dialer (backups are local-only)")
	case d.AllowLoopbackRegistry:
		return errors.New("agentops: a remote agent never allows a loopback registry")
	}
	return nil
}

// opSecrets returns the secret material of a request, for the per-op redactor: the Env
// values of container_create, the content of files_put and the auth value of image_pull. A request that does not
// decode has none (the handler refuses it before it could echo anything).
func opSecrets(op string, raw json.RawMessage) []string {
	switch op {
	case agent.OpBuildRun:
		var a build.RemoteArgs
		if json.Unmarshal(raw, &a) != nil {
			return nil
		}
		return a.Secrets()
	case agent.OpTunnelApply:
		var a struct {
			Wanted struct {
				Secret string `json:"secret"`
			} `json:"wanted"`
		}
		if json.Unmarshal(raw, &a) != nil || a.Wanted.Secret == "" {
			return nil
		}
		return []string{a.Wanted.Secret}
	case agent.OpFilesPut:
		var a FilePutArgs
		if json.Unmarshal(raw, &a) != nil || a.Content == "" {
			return nil
		}
		out := []string{a.Content}
		if dec, err := base64.StdEncoding.DecodeString(a.Content); err == nil {
			out = append(out, redact.FileLines(string(dec))...)
		}
		return out
	case agent.OpContainerCreate, agent.OpTaskStart, agent.OpTaskCreate:
		var a struct {
			Spec struct {
				Env []string `json:"Env"`
				Cmd []string `json:"Cmd"`
				Ent []string `json:"Entrypoint"`
			} `json:"spec"`
		}
		if json.Unmarshal(raw, &a) != nil {
			return nil
		}
		var out []string
		for _, e := range a.Spec.Env {
			if _, v, ok := strings.Cut(e, "="); ok && v != "" {
				out = append(out, v)
			}
		}
		// A command word that holds a variable's value (the hub expands $(NAME) before it
		// sends) is secret as a whole: a failure may quote the word, not just the value.
		for _, c := range append(a.Spec.Cmd, a.Spec.Ent...) {
			for _, v := range out[:len(out):len(out)] {
				if strings.Contains(c, v) {
					out = append(out, c)
					break
				}
			}
		}
		return out
	case agent.OpImagePull:
		var a struct {
			Auth string `json:"auth"`
		}
		if json.Unmarshal(raw, &a) != nil || a.Auth == "" {
			return nil
		}
		out := []string{a.Auth, strings.TrimRight(a.Auth, "=")}
		// What the header holds: the password and the tokens, as a failure of the registry's
		// own text could quote one of them without the encoded whole.
		if dec, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(a.Auth, "=")); err == nil {
			var c struct {
				Password      string `json:"password"`
				IdentityToken string `json:"identitytoken"`
				RegistryToken string `json:"registrytoken"`
			}
			if json.Unmarshal(dec, &c) == nil {
				for _, v := range []string{c.Password, c.IdentityToken, c.RegistryToken} {
					if v != "" {
						out = append(out, v)
					}
				}
			}
		}
		return out
	}
	return nil
}

type redactorKey struct{}

// opLogText is err as a log line for the op in ctx: with its request's secrets removed and cut,
// when the op runs on a remote agent; as it is otherwise.
func opLogText(ctx context.Context, err error) any {
	if red, ok := ctx.Value(redactorKey{}).(*redact.Redactor); ok && red != nil {
		return agent.CleanText(red.Err(err), maxErrText)
	}
	return err
}

// maxErrText bounds the text a remote agent logs or returns for a failed op.
const maxErrText = 256

// redacting wraps a remote handler with its per-op redactor: before any error is
// logged or returned, the request's own secrets are removed from it, and the text is
// cleaned and cut to 256 bytes. The `op failed` log line carries the op name and that
// text, never the arguments. A non-protocol error becomes a generic one here, so the
// serving loop never logs a raw error of a handler that held a secret.
func (h *handlers) redacting(op string, fn agent.Handler) agent.Handler {
	return func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
		red := redact.ForSecrets(opSecrets(op, raw)...)
		res, err := fn(context.WithValue(ctx, redactorKey{}, red), raw, out)
		if err == nil {
			return res, nil
		}
		var oe *agent.OpError
		if errors.As(err, &oe) {
			return nil, &agent.OpError{Code: oe.Code, Msg: agent.CleanText(red.String(oe.Msg), maxErrText)}
		}
		h.Log.Warn("op failed", "op", op, "err", agent.CleanText(red.Err(err), maxErrText))
		return nil, &agent.OpError{Code: agent.CodeDocker, Msg: "operation failed"}
	}
}

// lookupHost resolves a registry host (test hook: Deps.lookup).
func (h *handlers) lookupHost(ctx context.Context, host string) ([]netip.Addr, error) {
	if h.lookup != nil {
		return h.lookup(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// checkPullRegistry resolves the registry's host on this agent and judges every address
// (plan 0031 D2): loopback, link-local and metadata addresses are always refused here;
// private ones only when the hub says allow_private. It does not trust the hub's own
// check, which ran on a different machine.
func (h *handlers) checkPullRegistry(ctx context.Context, host string, allowPrivate bool) error {
	if host == "" {
		return nil // Docker Hub, by Docker's own default
	}
	bare := host
	if hp, _, err := net.SplitHostPort(host); err == nil {
		bare = hp
	}
	bare = strings.Trim(bare, "[]")
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(bare); err == nil {
		addrs = []netip.Addr{a}
	} else {
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		var lerr error
		if addrs, lerr = h.lookupHost(rctx, bare); lerr != nil {
			return opErr(agent.CodePolicy, "registry %s could not be resolved on this server", agent.CleanText(bare, 64))
		}
	}
	hostAddrs, err := policy.HostInterfaceAddrs()
	if err != nil {
		return opErr(agent.CodeConflict, "this server's addresses could not be read")
	}
	// AllowLoopback is never set on a remote agent.
	if err := policy.CheckRegistryAddrs(host, addrs, policy.RegistryAddrOptions{AllowPrivate: allowPrivate, HostAddrs: hostAddrs}); err != nil {
		return opErr(agent.CodePolicy, "registry refused: %v", err)
	}
	return nil
}

// ownRunningAddrs lists the addresses of the running containers that carry this agent's
// own instance label, on the app network (the address a container holds and the one it
// was configured with). The agent's own list, read once per request, never a value from
// the hub: a proxy upstream or a health target must be one of these.
func (h *handlers) ownRunningAddrs(ctx context.Context, op string) (map[netip.Addr]bool, error) {
	all, err := h.Docker.ContainerList(ctx, dockerapi.ListOptions{Labels: h.labels})
	if err != nil {
		return nil, h.fail(ctx, op, err)
	}
	out := map[netip.Addr]bool{}
	view := h.offView(ctx)
	for _, s := range all {
		if s.Labels[LabelInstance] != h.Instance || s.State != "running" {
			continue
		}
		view(s.Networks)
		n, ok := s.Networks[h.network]
		if !ok {
			continue
		}
		for _, v := range []string{n.IPAddress, n.ConfiguredIPv4} {
			if a, err := netip.ParseAddr(v); err == nil && a.Is4() {
				out[a] = true
			}
		}
	}
	return out, nil
}

// checkOwnTarget refuses an address that is not a running container of this agent.
func checkOwnTarget(own map[netip.Addr]bool, ip netip.Addr, what string) error {
	if !own[ip] {
		return opErr(agent.CodePolicy, "%s: the address is not a running container of this server", what)
	}
	return nil
}

// refuseRemoteBinds: a remote server takes no bind mounts, whatever the policy says
// (bind rules need agent-side --bind-root checks that a later plan adds).
func refuseRemoteBinds(mounts []dockerapi.Mount) error {
	for _, m := range mounts {
		if m.Type != "volume" {
			return opErr(agent.CodePolicy, "bind mounts are not available on a remote server")
		}
	}
	return nil
}

// ---- networks the agent picks itself ----

// pickAppSubnet returns the app network's subnet for a network_ensure whose subnet is
// empty: an existing own network's subnet, else the first free /24 of the pool that
// overlaps no host range and no Docker network.
func (h *handlers) pickAppSubnet(ctx context.Context) (string, error) {
	n, err := h.Docker.NetworkInspect(ctx, h.network)
	switch {
	case err == nil:
		if n.Labels[LabelInstance] != h.Instance {
			return "", opErr(agent.CodeRefusedUnowned, "the app network is not this install's")
		}
		return n.Subnet, nil
	case !errors.Is(err, dockerapi.ErrNotFound):
		return "", h.fail(ctx, agent.OpNetworkEnsure, err)
	}
	avoid, err := h.avoidRanges(ctx, "", agent.OpNetworkEnsure)
	if err != nil {
		return "", err
	}
	used := make([]netpolicy.Used, 0, len(avoid))
	for _, p := range avoid {
		used = append(used, netpolicy.Used{What: "a range in use", Prefix: p})
	}
	c, err := netpolicy.ChooseSubnet(used)
	if err != nil {
		return "", opErr(agent.CodeConflict, "no free /24 for the app network in %s", netpolicy.DefaultPool)
	}
	return c.String(), nil
}

// pickProjectSubnet is pickAppSubnet for a project network: an existing own network's
// subnet, else the wanted one (the range the hub recorded for a network that is gone) while
// it is a free /25 of the pool, else the first free one.
func (h *handlers) pickProjectSubnet(ctx context.Context, name, wanted string, recorded []string) (string, error) {
	n, err := h.Docker.NetworkInspect(ctx, name)
	switch {
	case err == nil:
		return n.Subnet, nil // the ensure that follows checks that the network is ours
	case !errors.Is(err, dockerapi.ErrNotFound):
		return "", h.fail(ctx, agent.OpProjectNetworkEnsure, err)
	}
	avoid, err := h.avoidRanges(ctx, name, agent.OpProjectNetworkEnsure)
	if err != nil {
		return "", err
	}
	for _, s := range recorded {
		if p, err := netip.ParsePrefix(s); err == nil {
			avoid = append(avoid, p)
		}
	}
	pool := netip.MustParsePrefix(netpolicy.DefaultPool)
	if w, err := netip.ParsePrefix(wanted); err == nil && w.Bits() == 25 && w == w.Masked() && pool.Contains(w.Addr()) &&
		!slices.ContainsFunc(avoid, w.Overlaps) {
		return w.String(), nil
	}
	c, ok := netpolicy.FirstFree25(pool, avoid)
	if !ok {
		return "", opErr(agent.CodeConflict, "no free /25 for the project network in %s", netpolicy.DefaultPool)
	}
	return c.String(), nil
}

// avoidRanges is every range a new network must not overlap: the host's interface
// addresses and routes, and every Docker network's subnets (except the named one).
func (h *handlers) avoidRanges(ctx context.Context, except, op string) ([]netip.Prefix, error) {
	nets, err := h.Docker.NetworkSubnets(ctx)
	if err != nil {
		return nil, h.fail(ctx, op, err)
	}
	host, err := netpolicy.HostNetworks("")
	if err != nil {
		h.Log.Warn("host networks not readable", "err", err)
		return nil, opErr(agent.CodeConflict, "the host's networks could not be read")
	}
	var avoid []netip.Prefix
	for _, u := range host {
		avoid = append(avoid, u.Prefix)
	}
	for _, n := range nets {
		if n.Name == except {
			continue
		}
		avoid = append(avoid, n.Subnets...)
	}
	return avoid, nil
}
