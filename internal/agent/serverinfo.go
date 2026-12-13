package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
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
	// MaxCaps and MaxCapLen bound the capability list.
	MaxCaps   = 16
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
}

var capRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,15}/[0-9]{1,3}$`)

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
		if len(c) > MaxCapLen || !capRe.MatchString(c) || seen[c] {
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
	r.OS = CleanText(r.OS, 16)
	r.Arch = CleanText(r.Arch, 16)
	r.Proxy.HTTP = CleanText(r.Proxy.HTTP, 64)
	r.Proxy.HTTPS = CleanText(r.Proxy.HTTPS, 64)
	r.ProxyState.Reason = CleanText(r.ProxyState.Reason, 200)
	if r.Caps == nil {
		r.Caps = []string{}
	}
	if r.HasCap(CapProxy) != r.Proxy.On {
		return ServerInfoResult{}, fmt.Errorf("server_info: capability %s and proxy.on disagree", CapProxy)
	}
	return r, nil
}
