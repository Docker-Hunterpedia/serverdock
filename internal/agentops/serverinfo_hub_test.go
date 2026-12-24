package agentops

import (
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// The previous release refuses a whole server_info answer for a field it does not know, so
// app_ipv6 is sent only to a hub that asks for it.
func TestServerInfoHidesIPv6FromAnOlderHub(t *testing.T) {
	rg := newRig(t, func(d *Deps) { d.AppIPv6 = true })
	infoDocker(rg.fd)
	raw, err := rg.rawCall(agent.OpServerInfo, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The previous release's type: today's without IPv6, decoded as strictly.
	var old struct {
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
		NowMS       int64              `json:"now_ms"`
		LastUpgrade *agent.LastUpgrade `json:"last_upgrade,omitempty"`
	}
	if err := agent.DecodeArgs(raw, &old); err != nil {
		t.Fatalf("an older hub refuses the answer: %v", err)
	}
	info, _, err := rg.cl.ServerInfo(ctx5(t))
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasCap(agent.CapIPv6) || info.IPv6 == nil || info.IPv6.On || info.IPv6.Reason == "" {
		t.Errorf("caps %v, ipv6 %+v", info.Caps, info.IPv6)
	}
}
