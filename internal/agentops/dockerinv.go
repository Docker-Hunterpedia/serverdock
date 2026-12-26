package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// Plan 0022: the Docker page's agent ops. Facts only: no policy here, and nothing that
// can hold a secret is ever read (dockerapi's decode structs have no field for it).

// InventoryResult is the docker_inventory result: all four lists in one answer.
type InventoryResult struct {
	Containers dockerapi.InvList[dockerapi.InvContainer] `json:"containers"`
	Images     dockerapi.InvList[dockerapi.InvImage]     `json:"images"`
	Volumes    dockerapi.InvList[dockerapi.InvVolume]    `json:"volumes"`
	Networks   dockerapi.InvList[dockerapi.InvNetwork]   `json:"networks"`
	// Plan 0046 C: an enrolled server's mode and its own image list, only when asked for.
	Mode      string   `json:"mode,omitempty"`
	OwnImages []string `json:"own_images,omitempty"`
}

// InventoryArgs is the docker_inventory arguments.
type InventoryArgs struct {
	WantMode bool `json:"want_mode,omitempty"`
}

func readList[T any](ctx context.Context, f func(context.Context) (dockerapi.InvList[T], error)) (dockerapi.InvList[T], error) {
	l, err := f(ctx)
	if err != nil {
		return dockerapi.InvList[T]{Items: []T{}, Failed: true}, err
	}
	return l, nil
}

func where[T any](list func(context.Context, func(*T) bool) (dockerapi.InvList[T], error), keep func(*T) bool) func(context.Context) (dockerapi.InvList[T], error) {
	return func(ctx context.Context) (dockerapi.InvList[T], error) { return list(ctx, keep) }
}

func (h *handlers) dockerInventory(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a InventoryArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	var res InventoryResult
	var errs [4]error
	f := h.ownCut()
	res.Containers, errs[0] = readList(ctx, where(h.Docker.ContainerListWhere, f.container))
	res.Images, errs[1] = readList(ctx, where(h.Docker.ImageListWhere, f.image))
	res.Volumes, errs[2] = readList(ctx, where(h.Docker.VolumeListWhere, f.volume))
	res.Networks, errs[3] = readList(ctx, where(h.Docker.NetworkListWhere, f.network))
	if err := ctx.Err(); err != nil {
		return nil, h.fail(ctx, agent.OpDockerInventory, err)
	}
	if errs[0] != nil && errs[1] != nil && errs[2] != nil && errs[3] != nil {
		return nil, h.fail(ctx, agent.OpDockerInventory, errs[0])
	}
	for _, err := range errs {
		if err != nil {
			h.Log.Warn("docker inventory: a list failed", "err", err)
		}
	}
	spec, _ := agent.SpecFor(agent.OpDockerInventory)
	if fits(res, spec) != nil {
		return nil, opErr(agent.CodeConflict, "the Docker inventory is too large to list")
	}
	return res, nil
}

// ---- the control plane's side ----

// Inventory reads the four lists. Every element is checked again: an agent is trusted
// less than the code that decoded Docker's answer, so ids must have their shape, numbers
// must not be negative (the "unknown" marks excepted), the lists must be within their
// caps, and text is cleaned again. Anything else is a bad reply.
func (c *Client) Inventory(ctx context.Context) (InventoryResult, error) {
	return c.inventory(ctx, InventoryArgs{})
}

// InventoryWithMode is Inventory of an enrolled server: it also says what the server's root
// lets the panel see and remove, and which images the agent brought.
func (c *Client) InventoryWithMode(ctx context.Context) (InventoryResult, error) {
	r, err := c.inventory(ctx, InventoryArgs{WantMode: true})
	switch {
	case err != nil:
		return InventoryResult{}, err
	case r.Mode != DockerPageOwn && r.Mode != DockerPageView && r.Mode != DockerPageClean:
		return InventoryResult{}, bad(agent.OpDockerInventory, "mode")
	case len(r.OwnImages) > maxPulled+maxBuilt || slices.ContainsFunc(r.OwnImages, func(id string) bool { return !okImageID(id) }):
		return InventoryResult{}, bad(agent.OpDockerInventory, "own images")
	}
	return r, nil
}

func (c *Client) inventory(ctx context.Context, a InventoryArgs) (InventoryResult, error) {
	var r InventoryResult
	if err := c.call(ctx, agent.OpDockerInventory, a, &r, nil); err != nil {
		return InventoryResult{}, err
	}
	if err := checkInventory(&r); err != nil {
		return InventoryResult{}, err
	}
	return r, nil
}

func isHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// sdLabelKeys are the only serverdock.* labels the control plane reads.
var sdLabelKeys = []string{LabelManaged, LabelInstance, LabelProject, LabelService, "serverdock.builder", "serverdock.builder.config", "serverdock.tunnel"}

func cleanSD(f *dockerapi.SDFacts) {
	if len(f.Labels) == 0 {
		f.Labels = nil
		return
	}
	keep := map[string]string{}
	for _, k := range sdLabelKeys {
		if v, ok := f.Labels[k]; ok {
			if cv := agent.CleanText(v, 256); cv == v {
				keep[k] = cv
			} else {
				f.Dropped = true
			}
		}
	}
	f.Labels = keep
	if len(keep) > 0 {
		f.Any = true
	}
}

func checkList[T any](what string, l dockerapi.InvList[T], max int) error {
	if len(l.Items) > max || l.Total < len(l.Items) || (l.Truncated && l.Total <= len(l.Items)) || (!l.Truncated && !l.Failed && l.Total != len(l.Items)) {
		return bad(agent.OpDockerInventory, what+": list size")
	}
	return nil
}

func checkInventory(r *InventoryResult) error {
	if err := errors.Join(
		checkList("containers", r.Containers, dockerapi.InvMaxContainers),
		checkList("images", r.Images, dockerapi.InvMaxImages),
		checkList("volumes", r.Volumes, dockerapi.InvMaxVolumes),
		checkList("networks", r.Networks, dockerapi.InvMaxNetworks)); err != nil {
		return err
	}
	for i := range r.Containers.Items {
		e := &r.Containers.Items[i]
		if !isHex(e.ID, 64) || (e.ImageID != "" && !okImageID(e.ImageID)) || e.Created < 0 || e.SizeRw < -1 ||
			len(e.Ports) > dockerapi.InvMaxPorts || len(e.Volumes) > dockerapi.InvMaxJoin || len(e.Networks) > dockerapi.InvMaxJoin ||
			e.PortsMore < 0 || e.VolumesMore < 0 || e.NetworksMore < 0 {
			return bad(agent.OpDockerInventory, "container entry")
		}
		e.Name = agent.CleanText(e.Name, 128)
		e.Image = agent.CleanText(e.Image, 256)
		e.State = agent.CleanText(e.State, 32)
		e.Status = agent.CleanText(e.Status, 64)
		e.Compose.Project = agent.CleanText(e.Compose.Project, 128)
		e.Compose.Service = agent.CleanText(e.Compose.Service, 128)
		for j, p := range e.Ports {
			if p.Public < 1 || p.Public > 65535 || p.Private < 0 || p.Private > 65535 {
				return bad(agent.OpDockerInventory, "container port")
			}
			e.Ports[j].IP = agent.CleanText(p.IP, 45)
			e.Ports[j].Type = agent.CleanText(p.Type, 8)
		}
		for _, v := range e.Volumes {
			if v == "" || len(v) > 128 || strings.ContainsAny(v, "/\x00\n") {
				return bad(agent.OpDockerInventory, "container volume")
			}
		}
		for j, n := range e.Networks {
			if n.ID != "" && !isHex(n.ID, 64) {
				return bad(agent.OpDockerInventory, "container network")
			}
			e.Networks[j].Name = agent.CleanText(n.Name, 128)
		}
		cleanSD(&e.SD)
	}
	for i := range r.Images.Items {
		e := &r.Images.Items[i]
		if !okImageID(e.ID) || !isHex(e.TagsSHA, 64) || e.Size < 0 || e.SharedSize < -1 || e.Created < 0 || e.Digests < 0 || e.TagsMore < 0 || len(e.Tags) > dockerapi.InvMaxTags {
			return bad(agent.OpDockerInventory, "image entry")
		}
		for j, t := range e.Tags {
			e.Tags[j] = agent.CleanText(t, 256)
		}
		cleanSD(&e.SD)
	}
	for i := range r.Volumes.Items {
		e := &r.Volumes.Items[i]
		if e.Name == "" || len(e.Name) > 128 || strings.ContainsAny(e.Name, "/\x00\n") {
			return bad(agent.OpDockerInventory, "volume entry")
		}
		e.Driver = agent.CleanText(e.Driver, 32)
		e.Scope = agent.CleanText(e.Scope, 16)
		if e.CreatedAt != "" {
			if n, ok := dockerapi.NormTime(e.CreatedAt); !ok || n != e.CreatedAt {
				return bad(agent.OpDockerInventory, "volume time")
			}
		}
		cleanSD(&e.SD)
	}
	for i := range r.Networks.Items {
		e := &r.Networks.Items[i]
		if !isHex(e.ID, 64) {
			return bad(agent.OpDockerInventory, "network entry")
		}
		e.Name = agent.CleanText(e.Name, 128)
		e.Driver = agent.CleanText(e.Driver, 32)
		e.Scope = agent.CleanText(e.Scope, 16)
		if e.Created != "" {
			if n, ok := dockerapi.NormTime(e.Created); !ok || n != e.Created {
				return bad(agent.OpDockerInventory, "network time")
			}
		}
		cleanSD(&e.SD)
	}
	return nil
}
