package dockerapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

// The one extra container ServerDock runs: cloudflared, for a server with a Cloudflare tunnel
// (plan 0041, section E). Its create body is written here, so that no caller can widen what it
// may do: no published port, no Docker socket, one read-only mount, no capability.

// The limits of the container. Provisional: cloudflared was not measured with a connected
// tunnel (plan 0041, step 41-E1).
const (
	TunnelMemory   = 128 << 20 // bytes, without swap
	TunnelNanoCPUs = 500_000_000
	TunnelPids     = 64
)

// TunnelContainer is what differs from one tunnel container to the next.
type TunnelContainer struct {
	Name    string
	Image   string // pinned by digest
	Cmd     []string
	Env     []string // no secret: `docker inspect` shows it
	Labels  map[string]string
	UID     int // never 0
	GID     int
	Dir     string // host directory, mounted read-only at Target
	Target  string
	Network string
}

type tunnelCreate struct {
	Image      string            `json:"Image"`
	User       string            `json:"User"`
	Cmd        []string          `json:"Cmd"`
	Env        []string          `json:"Env,omitempty"`
	Labels     map[string]string `json:"Labels"`
	HostConfig tunnelHost        `json:"HostConfig"`
}

type tunnelHost struct {
	NetworkMode    string        `json:"NetworkMode"`
	RestartPolicy  RestartPolicy `json:"RestartPolicy"`
	LogConfig      LogConfig     `json:"LogConfig"`
	Mounts         []Mount       `json:"Mounts"`
	Memory         int64         `json:"Memory"`
	MemorySwap     int64         `json:"MemorySwap"`
	NanoCpus       int64         `json:"NanoCpus"`
	PidsLimit      int64         `json:"PidsLimit"`
	CapDrop        []string      `json:"CapDrop"`
	SecurityOpt    []string      `json:"SecurityOpt"`
	ReadonlyRootfs bool          `json:"ReadonlyRootfs"`
}

// TunnelCreate creates the tunnel's container and returns its id.
func (c *Client) TunnelCreate(ctx context.Context, t TunnelContainer) (string, error) {
	switch {
	case !isName(t.Name, 128) || !isName(t.Network, 64):
		return "", errors.New("dockerapi: invalid tunnel container or network name")
	case !endsWithDigest(t.Image) && !validPullRef(t.Image):
		return "", errors.New("dockerapi: invalid tunnel image")
	case t.UID <= 0 || t.GID < 0:
		return "", errors.New("dockerapi: the tunnel container never runs as root")
	case t.Dir == "" || t.Dir[0] != '/' || t.Target == "":
		return "", errors.New("dockerapi: invalid tunnel directory")
	}
	body, err := json.Marshal(tunnelCreate{
		Image: t.Image, User: fmt.Sprintf("%d:%d", t.UID, t.GID), Cmd: t.Cmd, Env: t.Env, Labels: t.Labels,
		HostConfig: tunnelHost{
			NetworkMode:   t.Network,
			RestartPolicy: RestartPolicy{Name: "unless-stopped"},
			LogConfig:     LogConfig{Type: "local", Config: map[string]string{"max-size": "10m", "max-file": "3"}},
			Mounts:        []Mount{{Type: "bind", Source: t.Dir, Target: t.Target, ReadOnly: true}},
			Memory:        TunnelMemory, MemorySwap: TunnelMemory, NanoCpus: TunnelNanoCPUs, PidsLimit: TunnelPids,
			CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges"}, ReadonlyRootfs: true,
		},
	})
	if err != nil {
		return "", err
	}
	st, resp, err := c.call(ctx, c.short, http.MethodPost, "/containers/create?name="+url.QueryEscape(t.Name), body)
	if err != nil {
		return "", err
	}
	if st != http.StatusCreated {
		return "", newAPIError("container create", st, resp)
	}
	var r struct{ Id string }
	if err := json.Unmarshal(resp, &r); err != nil || !ValidFullID(r.Id) {
		return "", errors.New("dockerapi: container create: bad response")
	}
	return r.Id, nil
}

// TunnelNetworkEnsure makes the tunnel's own bridge network: inter-container traffic off, the
// subnet Docker's choice. An existing network of that name must carry labels and have it off.
func (c *Client) TunnelNetworkEnsure(ctx context.Context, name string, labels map[string]string) error {
	if !isName(name, 64) || len(labels) == 0 {
		return errors.New("dockerapi: invalid tunnel network")
	}
	check := func() error {
		info, err := c.NetworkInspect(ctx, name)
		if err != nil {
			return err
		}
		for k, v := range labels {
			if info.Labels[k] != v {
				return ErrForeignNetwork
			}
		}
		if info.Driver != "bridge" || info.ICC != "false" {
			return fmt.Errorf("%w: the tunnel's network must be a bridge without inter-container traffic", ErrNetworkSettings)
		}
		return nil
	}
	if err := check(); !errors.Is(err, ErrNotFound) {
		return err
	}
	body, _ := json.Marshal(struct {
		Name    string            `json:"Name"`
		Driver  string            `json:"Driver"`
		Options map[string]string `json:"Options"`
		Labels  map[string]string `json:"Labels"`
	}{name, "bridge", map[string]string{"com.docker.network.bridge.enable_icc": "false"}, labels})
	st, resp, err := c.call(ctx, c.short, http.MethodPost, "/networks/create", body)
	if err != nil {
		return err
	}
	if err := statusErr("network create", st, resp, http.StatusCreated); err != nil && !errors.Is(err, ErrConflict) {
		return err
	}
	return check()
}
