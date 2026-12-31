package agentops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/netprobe"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// ProbeArgs is the net_probe request: from the place of Source, resolve Target and open one
// connection to Port.
type ProbeArgs struct {
	Source string `json:"source"`
	Target string `json:"target"`
	Port   int    `json:"port"`
}

// NotTested is a result of the hub's and the agent's: nothing was tried.
const NotTested = "not_tested"

// ProbeResult is the net_probe result. Network is the network the answering address is on.
type ProbeResult struct {
	Result  string `json:"result"`
	Millis  int64  `json:"ms"`
	Network string `json:"network,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

const (
	probeBound     = 10 * time.Second
	probeOutputCap = 4 << 10
)

func (h *handlers) netProbe(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a ProbeArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if policy.ValidateName(a.Target) != nil && !policy.ValidSharedAlias(a.Target) {
		return nil, opErr(agent.CodeInvalid, "target must be a service name or service.project.internal")
	}
	if a.Port < 1 || a.Port > 65535 {
		return nil, opErr(agent.CodeInvalid, "port must be 1..65535")
	}
	info, _, err := h.appOrTask(ctx, agent.OpNetProbe, a.Source)
	if err != nil {
		return nil, err
	}
	if !info.State.Running {
		return ProbeResult{Result: NotTested, Detail: "the app is not running"}, nil
	}
	binary := h.ProbeBinary
	if binary == "" {
		if _, err := os.Stat("/.dockerenv"); err == nil {
			return ProbeResult{Result: NotTested, Detail: "ServerDock runs in a container, so it cannot run the test"}, nil
		}
		exe, err := os.Executable()
		if err == nil {
			exe, err = filepath.EvalSymlinks(exe)
		}
		if err != nil {
			return ProbeResult{Result: NotTested, Detail: "ServerDock could not find its own program"}, nil
		}
		binary = exe
	}
	within := []string{}
	for _, name := range slices.Sorted(mapsKeys(info.Networks)) {
		n, err := h.Docker.NetworkInspect(ctx, name)
		if err != nil {
			return nil, h.fail(ctx, agent.OpNetProbe, err)
		}
		if n.Subnet != "" {
			within = append(within, n.Subnet)
		}
	}
	if len(within) == 0 {
		return ProbeResult{Result: NotTested, Detail: "the app is on no network"}, nil
	}
	ranges := strings.Join(within, ",")
	// One at a time on a server.
	h.probeMu.Lock()
	defer h.probeMu.Unlock()
	h.removeProbes(ctx)
	img, err := h.helperImage(ctx, "")
	if err != nil {
		return nil, h.fail(ctx, agent.OpNetProbe, err)
	}
	spec := dockerapi.CreateSpec{
		Image: img, User: policy.ProbeUser,
		Entrypoint: []string{policy.ProbePath, "net-probe", a.Target, strconv.Itoa(a.Port), ranges},
		Labels:     map[string]string{LabelManaged: "1", LabelInstance: h.Instance, policy.LabelProbe: "1"},
		HostConfig: dockerapi.HostConfig{
			RestartPolicy: dockerapi.RestartPolicy{Name: "no"},
			LogConfig:     dockerapi.LogConfig{Type: "json-file", Config: map[string]string{}},
			NetworkMode:   "container:" + info.ID, PidsLimit: policy.ProbePids,
			Memory: policy.ProbeMemory, MemorySwap: policy.ProbeMemory, ReadonlyRootfs: true,
			Mounts:      []dockerapi.Mount{{Type: "bind", Source: binary, Target: policy.ProbePath, ReadOnly: true, BindOptions: &dockerapi.BindOptions{Propagation: "rprivate"}}},
			SecurityOpt: []string{"no-new-privileges:true"}, CapDrop: []string{"ALL"},
		},
		NetworkingConfig: dockerapi.NetworkingConfig{EndpointsConfig: map[string]dockerapi.EndpointConfig{}},
	}
	exp := policy.ProbeExpect{Instance: h.Instance, ImageID: img, Source: info.ID, Binary: binary, Target: a.Target, Port: a.Port, Within: ranges}
	pctx, cancel := context.WithTimeout(ctx, probeBound)
	defer cancel()
	id, err := h.Docker.ContainerCreate(pctx, "sd-"+h.Instance[:8]+"-net-probe", spec, func(body []byte) error { return policy.CheckNetProbe(body, exp) })
	if err != nil {
		return nil, h.fail(ctx, agent.OpNetProbe, err)
	}
	defer h.removeProbes(context.WithoutCancel(ctx))
	if err := h.Docker.ContainerStart(pctx, id); err != nil {
		return nil, h.fail(ctx, agent.OpNetProbe, err)
	}
	if _, err := h.Docker.ContainerWait(pctx, id); err != nil {
		if errors.Is(pctx.Err(), context.DeadlineExceeded) {
			return ProbeResult{Result: netprobe.Timeout, Millis: probeBound.Milliseconds()}, nil
		}
		return nil, h.fail(ctx, agent.OpNetProbe, err)
	}
	var out capped16
	if err := h.Docker.LogsFollow(pctx, id, 1, false, &out); err != nil {
		return nil, h.fail(ctx, agent.OpNetProbe, err)
	}
	return h.readProbe(ctx, info, out.Bytes())
}

// capped16 keeps the first probeOutputCap bytes written to it.
type capped16 struct{ bytes.Buffer }

func (c *capped16) Write(p []byte) (int, error) {
	if room := probeOutputCap - c.Len(); room > 0 {
		c.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// readProbe decodes the helper's line strictly. An answering address outside this
// install's networks of the source is "name not found": the name was somebody else's.
func (h *handlers) readProbe(ctx context.Context, info dockerapi.ContainerInfo, line []byte) (ProbeResult, error) {
	var r netprobe.Result
	dec := json.NewDecoder(strings.NewReader(strings.TrimSpace(string(line))))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil || r.Millis < 0 || r.Millis > 60_000 ||
		!slices.Contains([]string{netprobe.Reached, netprobe.NotFound, netprobe.Refused, netprobe.Timeout}, r.Result) {
		return ProbeResult{}, opErr(agent.CodeConflict, "the test gave no readable answer")
	}
	res := ProbeResult{Result: r.Result, Millis: r.Millis}
	if r.Addr == "" {
		return res, nil
	}
	addr, err := netip.ParseAddr(r.Addr)
	if err != nil {
		return ProbeResult{}, opErr(agent.CodeConflict, "the test gave no readable answer")
	}
	for name := range info.Networks {
		n, err := h.Docker.NetworkInspect(ctx, name)
		if err != nil || n.Labels[LabelInstance] != h.Instance {
			continue
		}
		if p, err := netip.ParsePrefix(n.Subnet); err == nil && p.Contains(addr) {
			res.Network = name
			return res, nil
		}
	}
	return ProbeResult{Result: netprobe.NotFound, Millis: r.Millis}, nil
}

// removeProbes removes this install's connection test helpers, also one a stop left behind.
func (h *handlers) removeProbes(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, probeBound)
	defer cancel()
	all, err := h.Docker.ContainerList(ctx, dockerapi.ListOptions{All: true, Labels: []string{h.labels[0], policy.LabelProbe + "=1"}})
	if err != nil {
		return
	}
	for _, c := range all {
		if c.Labels[LabelInstance] != h.Instance || c.Labels[policy.LabelProbe] != "1" {
			continue
		}
		if c.State == "running" {
			_ = h.Docker.Stop(ctx, c.ID, 0)
		}
		if err := h.Docker.ContainerRemove(ctx, c.ID); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
			h.Log.Warn("a connection test's helper could not be removed", "err", opLogText(ctx, err))
		}
	}
}
