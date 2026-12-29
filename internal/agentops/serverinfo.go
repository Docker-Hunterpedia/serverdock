package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// ProxyFacts says whether this agent runs the embedded proxy in edge mode and where
// it listens (plan 0031 D1). The zero value is "off".
type ProxyFacts struct {
	On          bool
	HTTP, HTTPS string
}

// serverInfo is the server_info op (plan 0031 D2): the facts the hub's resolver and
// the Servers page use. It reads Docker's version and info, one statfs and the own
// app network, all bounded; it takes no argument and returns nothing secret.
func (h *handlers) serverInfo(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var args agent.ServerInfoArgs
	if err := decode(raw, &args); err != nil {
		return nil, err
	}
	facts, err := h.Docker.Facts(ctx)
	if err != nil {
		return nil, h.fail(ctx, agent.OpServerInfo, err)
	}
	var r agent.ServerInfoResult
	r.Instance = h.Instance
	r.Agent = agent.CleanText(h.Version, agent.MaxAgentVersion)
	r.Caps = []string{agent.CapDeploy, agent.CapTasks, agent.CapFiles, agent.CapEnvironments, agent.CapNoRaw, agent.CapRun, agent.CapVolumeStream, agent.CapImage, agent.CapLogs}
	r.Docker.Engine, r.Docker.API = facts.Version, facts.DaemonAPIVersion
	r.OS, r.Arch = runtime.GOOS, runtime.GOARCH
	r.MemBytes, r.CPUs = facts.MemTotal, facts.NCPU
	r.DockerRootFreeBytes = agent.FreeUnknown
	if root, err := h.Docker.DataRoot(ctx); err == nil && root != "" {
		if free, err := h.freeBytes(root); err == nil && free <= 1<<60 {
			r.DockerRootFreeBytes = int64(free)
		}
		if args.DiskSize {
			space := h.DiskFree
			if space == nil {
				space = build.DiskSpace
			}
			if _, total, err := space(root); err == nil && total <= 1<<60 {
				r.DockerRootTotalBytes = int64(total)
			}
		}
	}
	if h.Remote {
		r.Caps = append(r.Caps, agent.CapHostJob)
	}
	if instancesSupported {
		r.Caps = append(r.Caps, agent.CapInstances)
	}
	if n, err := h.Docker.NetworkInspect(ctx, h.network); err == nil && n.Labels[LabelInstance] == h.Instance {
		r.AppSubnet = n.Subnet
		h.observeIPv6(ctx, n)
	} else if err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
		h.Log.Debug("server_info: app network not readable", "err", err)
	}
	// Listed also with the option off when the network has IPv6: its warning must reach the hub.
	if st := h.ipv6Status(); st != nil {
		r.Caps = append(r.Caps, agent.CapIPv6)
		if args.IPv6 {
			r.IPv6 = st
		}
	}
	if h.Upgrade != nil {
		r.Caps = append(r.Caps, agent.CapUpgrade)
		r.LastUpgrade = h.Upgrade.Last()
	}
	if facts.ID != "" {
		r.Caps = append(r.Caps, agent.CapDockerID)
		if args.DockerID {
			r.DockerID = facts.ID
		}
	}
	if h.Identity != nil {
		r.Caps = append(r.Caps, agent.CapIdentity)
	}
	if h.ProxyFacts.On {
		r.Caps = append(r.Caps, agent.CapProxy, agent.CapRules)
		if _, ok := h.Proxy.(DNS01Source); ok {
			r.Caps = append(r.Caps, agent.CapDNS01)
		}
		if h.Tunnel != nil {
			r.Caps = append(r.Caps, agent.CapTunnel)
		}
		if h.canGuard() {
			r.Caps = append(r.Caps, agent.CapGuard)
		}
		r.Proxy.On, r.Proxy.HTTP, r.Proxy.HTTPS = true, h.ProxyFacts.HTTP, h.ProxyFacts.HTTPS
	}
	if h.Builder != nil {
		if l, on, _ := ReadBuilder(h.Data); on {
			r.Caps = append(r.Caps, agent.CapBuild)
			if args.Builder {
				r.Builder = &agent.BuilderFacts{MemoryMB: l.MemoryMB, CPUsMilli: l.CPUsMilli, CacheMB: l.CacheMB}
			}
		}
	}
	r.Caps = append(r.Caps, h.dockerCaps()...)   // plan 0046 C
	r.Caps = append(r.Caps, h.siteCertCaps()...) // plan 0046 D
	r.ProxyState.Saved = true
	if h.ProxyState != nil {
		r.ProxyState.Saved, r.ProxyState.Reason = h.ProxyState()
	}
	r.NowMS = time.Now().UnixMilli()
	return r, nil
}
