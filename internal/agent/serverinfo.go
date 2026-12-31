package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"sync"
)

// server_info (plan 0031 D2, D4): an enrolled agent's own facts. The hub decodes the
// result strictly (DecodeServerInfo) and treats every string as untrusted text.
const (
	// MaxServerInfoResult bounds the server_info result payload.
	MaxServerInfoResult = 4 << 10
	// CapDeploy is the capability of the network, container, volume, health and pull ops.
	CapDeploy = "deploy/1"
	// CapProxy is the capability of proxy_apply and cert_status (edge mode on).
	CapProxy = "proxy/1"
	// CapTasks is the capability of the task ops (scheduled jobs, commands around a deploy).
	CapTasks = "tasks/1"
	// CapFiles is the capability of files_put, task_create and task_begin (config files).
	CapFiles = "files/1"
	// CapRules is the capability of the site rules in proxy_apply (redirects, logins,
	// maintenance), listed when the proxy is on.
	CapRules = "rules/1"
	// CapUpgrade is the capability of agent_upgrade and the last_upgrade field of server_info.
	CapUpgrade = "upgrade/1"
	// CapEnvironments is the capability of running a container whose SD_ENV is not
	// "production" (plan 0039).
	CapEnvironments = "environments/1"
	// CapDNS01 is the capability of dns01_next and of plan 0041's fields in proxy_apply and
	// cert_status; CapTunnel that of the tunnel ops and tunnel names. Both need proxy/1.
	CapDNS01  = "dns01/1"
	CapTunnel = "tunnel/1"
	// CapGuard (plan 0040) is the capability of the guard ops and of guard and closed in
	// proxy_apply. It needs proxy/1.
	CapGuard = "guard/1"
	// CapVolumeStream is the capability of volume_out and volume_in on an enrolled server
	// (plan 0042 B7). Such an agent also says, when asked, which volumes a container mounts.
	CapVolumeStream = "volume_stream/1"
	// CapInstances (plan 0043): several containers of one deploy (names that end in -i<k>)
	// and pools in proxy_apply.
	CapInstances = "instances/1"
	// CapNoRaw (plan 0043): a create or task request may drop NET_RAW.
	CapNoRaw = "noraw/1"
	// CapIPv6 (plan 0043, E): the agent was started with --app-ipv6=on and answers the
	// field app_ipv6 when a hub asks for it (ServerInfoArgs).
	CapIPv6 = "app_ipv6/1"
	// CapRun (plan 0044): a create request may carry the run options (entrypoint, user,
	// working directory, init, shared memory, health check), and an inspect tells the health.
	CapRun = "run/1"
	// CapStop (plan 0052): the agent is new enough to keep a stopped service stopped. It names
	// no operation: ServerDock refuses Stop on a server whose agent does not send it.
	CapStop = "stop/1"
	// CapBuild (plan 0045) is the capability of build_run, CapImage that of image_in and
	// built_images_remove. No agent lists build/1 yet (track 45-C).
	CapBuild = "build/1"
	CapImage = "image/1"
	// CapDockerID (plan 0045): the agent answers the field docker_id when a hub asks for it.
	CapDockerID = "docker_id/1"
	// CapServerOps (plan 0046 C) is the capability of the Docker page's ops on an enrolled
	// server; no agent lists it until all of them work. CapSiteCerts (plan 0046 D) is that of
	// site_cert_request and site_cert_install and needs proxy/1.
	CapServerOps = "server_ops/1"
	CapSiteCerts = "site_certs/1"
	// CapLogs (plan 0047): the one-shot logs op takes since, until and timestamps.
	CapLogs = "logs/1"
	// CapNetworks (plan 0053): own and shared networks, "no internet" and the connection test.
	CapNetworks = "networks/1"
	// MaxCaps and MaxCapLen bound the capability list. A hub refuses the whole answer of an
	// agent that lists more, so the limit has to be raised a release before it is needed.
	MaxCaps   = 32
	MaxCapLen = 32
	// FreeUnknown is docker_root_free_bytes when the agent could not read it.
	FreeUnknown = -1
)

// ServerInfoResult is the server_info result.
type ServerInfoResult struct {
	Instance string   `json:"instance"`
	Agent    string   `json:"agent"`
	Caps     []string `json:"caps"`
	Docker   struct {
		Engine string `json:"engine"`
		API    string `json:"api"`
	} `json:"docker"`
	OS                  string `json:"os"`
	Arch                string `json:"arch"`
	MemBytes            int64  `json:"mem_bytes"`
	CPUs                int    `json:"cpus"`
	DockerRootFreeBytes int64  `json:"docker_root_free_bytes"`
	Proxy               struct {
		On    bool   `json:"on"`
		HTTP  string `json:"http"`
		HTTPS string `json:"https"`
	} `json:"proxy"`
	AppSubnet  string `json:"app_subnet"`
	ProxyState struct {
		Saved  bool   `json:"saved"`
		Reason string `json:"reason"`
	} `json:"proxy_state"`
	NowMS int64 `json:"now_ms"`
	// LastUpgrade is the agent's last self-upgrade, sent only with CapUpgrade.
	LastUpgrade *LastUpgrade `json:"last_upgrade,omitempty"`
	// IPv6 is sent only when asked for (ServerInfoArgs): a hub from before plan 0043
	// refuses the whole answer for a field it does not know, and it never asks.
	IPv6 *IPv6Status `json:"app_ipv6,omitempty"`
	// DockerID is Docker's own id, sent only when asked for. Two agents that report the same
	// one stand on one machine (plan 0045).
	DockerID string `json:"docker_id,omitempty"`
	// DockerRootTotalBytes is the size of that disk, sent only when asked for, like the two
	// above: the margin a built image must leave depends on it (plan 0045). 0: not known.
	DockerRootTotalBytes int64 `json:"docker_root_total_bytes,omitempty"`
	// Builder is the builder's own limits, set on its console; sent only when asked for and
	// only while it is on (plan 0045).
	Builder *BuilderFacts `json:"builder,omitempty"`
}

// BuilderFacts are the limits a builder server's builds run under.
type BuilderFacts struct {
	MemoryMB  int `json:"memory_mb"`
	CPUsMilli int `json:"cpus_milli"`
	CacheMB   int `json:"cache_mb"`
}

// ServerInfoArgs is the server_info request: a hub asks for app_ipv6 once the agent has
// listed CapIPv6, and for docker_id once it has listed CapDockerID.
type ServerInfoArgs struct {
	IPv6     bool `json:"app_ipv6,omitempty"`
	DockerID bool `json:"docker_id,omitempty"`
	DiskSize bool `json:"disk_size,omitempty"`
	Builder  bool `json:"builder,omitempty"` // asked once the agent listed CapBuild
}

// IPv6Status says whether the app network has IPv6, and if not why.
type IPv6Status struct {
	On     bool   `json:"on"`
	Reason string `json:"reason,omitempty"`
	// Subnet is the private /64 the app network has or would be made with: the hub counts it
	// among the ranges containers can have.
	Subnet string `json:"subnet,omitempty"`
}

// LastUpgrade is upgrade.json as the hub sees it (plan 0032 D5).
type LastUpgrade struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Phase  string `json:"phase"`
	Reason string `json:"reason,omitempty"`
	At     string `json:"at,omitempty"`
}

// UpgradeResult is the agent_upgrade result.
type UpgradeResult struct {
	Accepted bool   `json:"accepted"`
	From     string `json:"from"`
	To       string `json:"to"`
}

// UpgradeArgs is the agent_upgrade request: only a version. Where the program comes from is
// the agent's own record, never the hub's word.
type UpgradeArgs struct {
	Version string `json:"version"`
}

var upgradePhases = map[string]bool{"trial": true, "done": true, "hub_timeout": true, "rolled_back": true, "kept_below_floor_risk": true}

var capRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[a-z][a-z0-9_]{0,15}/[0-9]{1,3}$`)
})

// HasCap reports whether the agent listed capability c.
func (r ServerInfoResult) HasCap(c string) bool {
	for _, x := range r.Caps {
		if x == c {
			return true
		}
	}
	return false
}

// DecodeServerInfo decodes a server_info result strictly and checks every field's
// range. The text fields are cleaned (control and bidirectional characters removed)
// and cut; a malformed or out-of-range result is an error, never a partial value.
func DecodeServerInfo(raw json.RawMessage) (ServerInfoResult, error) {
	var r ServerInfoResult
	if len(raw) > MaxServerInfoResult {
		return r, errors.New("server_info result too large")
	}
	if err := DecodeArgs(raw, &r); err != nil {
		return ServerInfoResult{}, err
	}
	if !ValidInstanceID(r.Instance) {
		return ServerInfoResult{}, errors.New("server_info: instance is not 32 lowercase hex characters")
	}
	if len(r.Caps) > MaxCaps {
		return ServerInfoResult{}, errors.New("server_info: too many capabilities")
	}
	seen := map[string]bool{}
	for _, c := range r.Caps {
		if len(c) > MaxCapLen || !capRe().MatchString(c) || seen[c] {
			return ServerInfoResult{}, errors.New("server_info: bad capability")
		}
		seen[c] = true
	}
	switch {
	case r.MemBytes < 0 || r.MemBytes > 1<<50:
		return ServerInfoResult{}, errors.New("server_info: mem_bytes out of range")
	case r.CPUs < 0 || r.CPUs > 4096:
		return ServerInfoResult{}, errors.New("server_info: cpus out of range")
	case r.DockerRootFreeBytes < FreeUnknown || r.DockerRootFreeBytes > 1<<60:
		return ServerInfoResult{}, errors.New("server_info: docker_root_free_bytes out of range")
	case r.DockerRootTotalBytes < 0 || r.DockerRootTotalBytes > 1<<60:
		return ServerInfoResult{}, errors.New("server_info: docker_root_total_bytes out of range")
	case r.NowMS < 0 || r.NowMS > 1<<53:
		return ServerInfoResult{}, errors.New("server_info: now_ms out of range")
	}
	if r.AppSubnet != "" {
		p, err := netip.ParsePrefix(r.AppSubnet)
		if err != nil || !p.Addr().Is4() || p.Masked() != p {
			return ServerInfoResult{}, errors.New("server_info: app_subnet is not an IPv4 network")
		}
	}
	r.Agent = CleanText(r.Agent, MaxAgentVersion)
	r.Docker.Engine = CleanText(r.Docker.Engine, 64)
	r.Docker.API = CleanText(r.Docker.API, 16)
	r.DockerID = CleanText(r.DockerID, 64)
	r.OS = CleanText(r.OS, 16)
	r.Arch = CleanText(r.Arch, 16)
	r.Proxy.HTTP = CleanText(r.Proxy.HTTP, 64)
	r.Proxy.HTTPS = CleanText(r.Proxy.HTTPS, 64)
	r.ProxyState.Reason = CleanText(r.ProxyState.Reason, 200)
	if r.Caps == nil {
		r.Caps = []string{}
	}
	if r.IPv6 != nil {
		r.IPv6.Reason, r.IPv6.Subnet = CleanText(r.IPv6.Reason, 200), CleanText(r.IPv6.Subnet, 64)
	}
	if b := r.Builder; b != nil {
		if !r.HasCap(CapBuild) || min(b.MemoryMB, b.CPUsMilli, b.CacheMB) < 0 || max(b.MemoryMB, b.CPUsMilli, b.CacheMB) > 1<<24 {
			return ServerInfoResult{}, errors.New("server_info: builder limits without the capability or out of range")
		}
	}
	if r.LastUpgrade != nil {
		u := r.LastUpgrade
		if !r.HasCap(CapUpgrade) || !upgradePhases[u.Phase] {
			return ServerInfoResult{}, errors.New("server_info: last_upgrade without the capability or with an unknown phase")
		}
		u.From, u.To = CleanText(u.From, MaxAgentVersion), CleanText(u.To, MaxAgentVersion)
		u.Reason, u.At = CleanText(u.Reason, 200), CleanText(u.At, 40)
	}
	if r.HasCap(CapProxy) != r.Proxy.On {
		return ServerInfoResult{}, fmt.Errorf("server_info: capability %s and proxy.on disagree", CapProxy)
	}
	if r.HasCap(CapSiteCerts) && !r.Proxy.On {
		return ServerInfoResult{}, fmt.Errorf("server_info: capability %s needs %s", CapSiteCerts, CapProxy)
	}
	return r, nil
}
