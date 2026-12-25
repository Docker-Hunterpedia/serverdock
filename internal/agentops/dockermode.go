package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0046 C: what an enrolled server shows of its Docker, and what it lets the panel remove,
// is decided by its root (serverdock agent --docker-page). The agent applies the mode in this
// one place, whatever the panel asks: no op sets it.

// The values of --docker-page. DockerPageOwn is the default.
const (
	DockerPageOwn   = "own"
	DockerPageView  = "view"
	DockerPageClean = "clean"
)

const msgNotClean = "this server does not let the panel remove what ServerDock does not manage: its root decides that with --docker-page=clean"

// dockerMode is the server's choice; anything that is not view or clean shows the least.
func (h *handlers) dockerMode() string {
	switch h.DockerPage {
	case DockerPageView, DockerPageClean:
		return h.DockerPage
	}
	return DockerPageOwn
}

// dockerCaps is server_ops/1: an enrolled agent serves the seven Docker ops, by its mode.
func (h *handlers) dockerCaps() []string {
	if !h.Remote {
		return nil
	}
	return []string{agent.CapServerOps}
}

// dockerPageOp: an op of the Docker page. A docker_ op added later is one of them.
func dockerPageOp(op string) bool {
	return strings.HasPrefix(op, "docker_") || op == agent.OpImageList || op == agent.OpImageRemove || op == agent.OpDiskUsage
}

// dockerGate puts the server's mode in front of one op.
type dockerGate func(inner agent.Handler) agent.Handler

// enrolledDockerOps puts the server's mode in front of the Docker ops of an enrolled agent.
// All of them are first taken out of the table, and only one with a gate here goes back: a
// forgotten op is not served, rather than served without a limit.
func (h *handlers) enrolledDockerOps(table map[string]agent.Handler) {
	if !h.Remote {
		return
	}
	held := map[string]agent.Handler{}
	for op, f := range table {
		if dockerPageOp(op) {
			held[op] = f
			delete(table, op)
		}
	}
	for op, gate := range h.dockerGates() {
		if inner := held[op]; inner != nil {
			table[op] = gate(inner)
		}
	}
}

// dockerGates is the mode gate of each Docker op. In view and clean the reads pass as they
// are.
func (h *handlers) dockerGates() map[string]dockerGate {
	mode := h.dockerMode()
	own := mode == DockerPageOwn
	// ownOnly filters an op's answer in the mode own.
	ownOnly := func(f dockerGate) dockerGate {
		return func(inner agent.Handler) agent.Handler {
			if !own {
				return inner
			}
			return f(inner)
		}
	}
	return map[string]dockerGate{
		agent.OpDockerInventory: func(inner agent.Handler) agent.Handler {
			return func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
				v, err := inner(ctx, raw, out)
				res, ok := v.(InventoryResult)
				if err != nil || !ok {
					return v, err
				}
				if own {
					h.keepOwn(&res)
				}
				var a InventoryArgs
				if decode(raw, &a) == nil && a.WantMode {
					res.Mode, res.OwnImages = mode, h.ownIDs()
				}
				return res, nil
			}
		},
		agent.OpDockerRemove: func(inner agent.Handler) agent.Handler {
			return func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
				if mode != DockerPageClean {
					return nil, opErr(agent.CodeConflict, msgNotClean)
				}
				return inner(ctx, raw, out)
			}
		},
		agent.OpImageRemove: func(inner agent.Handler) agent.Handler {
			return func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
				return h.removeBrought(ctx, raw, out, inner)
			}
		},
		agent.OpDockerVolumeSizes: ownOnly(func(inner agent.Handler) agent.Handler {
			return func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
				v, err := inner(ctx, raw, out)
				res, ok := v.(VolumeSizesResult)
				if err != nil || !ok {
					return v, err
				}
				mine, err := h.ownVolumes(ctx)
				if err != nil {
					return nil, h.fail(ctx, agent.OpDockerVolumeSizes, err)
				}
				res.Volumes = slices.DeleteFunc(res.Volumes, func(s dockerapi.VolumeSize) bool { return !mine[s.Name] })
				return res, nil
			}
		}),
		agent.OpDockerPrunePreview: ownOnly(func(inner agent.Handler) agent.Handler {
			return func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
				return h.ownPreview(ctx, raw, out, inner)
			}
		}),
		agent.OpDiskUsage: ownOnly(func(inner agent.Handler) agent.Handler {
			return func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
				v, err := inner(ctx, raw, out)
				if res, ok := v.(DiskUsageResult); err == nil && ok {
					res.Images = nil // every image's id
					return res, nil
				}
				return v, err
			}
		}),
		agent.OpImageList: ownOnly(func(inner agent.Handler) agent.Handler {
			return func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
				v, err := inner(ctx, raw, out)
				res, ok := v.(ImageListResult)
				if err != nil || !ok {
					return v, err
				}
				res.Images = slices.DeleteFunc(res.Images, func(i ImageEntry) bool { return !h.isOwnImage(i.ID, i.RepoTags) })
				return res, nil
			}
		}),
	}
}

// removeBrought is image_remove on an enrolled server: only an image this agent brought, and
// none that a load may still be giving.
func (h *handlers) removeBrought(ctx context.Context, raw json.RawMessage, out *agent.Out, inner agent.Handler) (any, error) {
	var a ImageRemoveArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if !imageIDRe().MatchString(a.ImageID) {
		return nil, opErr(agent.CodeInvalid, "image_id must be sha256:<64 hex>")
	}
	select { // no load begins or ends while the image is looked at and removed
	case h.imageLock <- struct{}{}:
		defer func() { <-h.imageLock }()
	default:
		return nil, opErr(agent.CodeConflict, msgImageBusy)
	}
	f, err := h.Docker.ImageFacts(ctx, a.ImageID)
	if err != nil {
		return nil, h.fail(ctx, agent.OpImageRemove, err)
	}
	switch {
	case !h.isOwnImage(a.ImageID, f.Tags):
		return nil, opErr(agent.CodeConflict, "ServerDock did not bring this image to this server")
	case h.loadingName(f.Tags):
		return nil, opErr(agent.CodeConflict, msgImageBusy)
	}
	v, err := inner(ctx, raw, out)
	if err == nil {
		if derr := h.own.drop(a.ImageID); derr != nil {
			h.Log.Warn("the list of pulled images could not be saved", "err", agent.CleanText(derr.Error(), 128))
		}
	}
	return v, err
}

// ---- what is ServerDock's, by what Docker says of it now ----

// ownLabels: this install's, by the labels ServerDock puts on what it makes.
func (h *handlers) ownLabels(sd dockerapi.SDFacts) bool {
	return !sd.Dropped && (sd.Labels[LabelInstance] == h.Instance || sd.Labels[build.LabelBuilder] == h.Instance || sd.Labels["serverdock.tunnel"] == h.Instance)
}

func (h *handlers) ownVolume(v dockerapi.InvVolume) bool {
	return h.ownLabels(v.SD) || build.IsCacheVolume(v.Name, h.Instance) || strings.HasPrefix(v.Name, "sd-"+h.Instance[:8]+"-s")
}

func (h *handlers) ownNetwork(n dockerapi.InvNetwork) bool {
	_, project := policy.ParseProjectNetworkName(h.Instance, n.Name)
	return h.ownLabels(n.SD) || project || n.Name == policy.AppNetworkName(h.Instance)
}

func (h *handlers) ownVolumes(ctx context.Context) (map[string]bool, error) {
	l, err := h.Docker.VolumeListAll(ctx)
	if err != nil {
		return nil, err
	}
	mine := map[string]bool{}
	for _, v := range l.Items {
		if h.ownVolume(v) {
			mine[v.Name] = true
		}
	}
	return mine, nil
}

// keep filters a list to ServerDock's objects. How many others there are is not told: a cut
// list stays marked as cut.
func keep[T any](l *dockerapi.InvList[T], mine func(*T) bool) {
	items := l.Items[:0]
	for i := range l.Items {
		if mine(&l.Items[i]) {
			items = append(items, l.Items[i])
		}
	}
	l.Items = items
	switch {
	case l.Failed:
		l.Total = len(items)
	case l.Truncated:
		l.Total = len(items) + 1
	default:
		l.Total = len(items)
	}
}

// ownPreview is docker_prune_preview in the mode own.
func (h *handlers) ownPreview(ctx context.Context, raw json.RawMessage, out *agent.Out, inner agent.Handler) (any, error) {
	var a PreviewArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	// The build cache is Docker's: nothing of it is ServerDock's to show.
	if a.What == "build_cache" {
		return PreviewResult{Cache: &BuildCacheSummary{}}, nil
	}
	mine, err := h.ownObjects(ctx)
	if err != nil {
		return nil, h.fail(ctx, agent.OpDockerPrunePreview, err)
	}
	// Asking who uses another's object would tell that it exists.
	if a.What == "users" && slices.ContainsFunc(a.Refs, func(ref string) bool { return !mine.refs[ref] }) {
		return nil, opErr(agent.CodeInvalid, "not one of ServerDock's objects on this server")
	}
	v, err := inner(ctx, raw, out)
	res, ok := v.(PreviewResult)
	if err != nil || !ok {
		return v, err
	}
	if res.Containers != nil {
		keep(res.Containers, func(c *dockerapi.InvContainer) bool {
			if !mine.refs[c.ID] {
				return false
			}
			mine.strip(c)
			return true
		})
	}
	for i := range res.Users {
		// Another program's container still counts as a user; its name is not told.
		res.Users[i].Names = slices.DeleteFunc(res.Users[i].Names, func(n string) bool { return !mine.containers[n] })
	}
	return res, nil
}

// owned is what of the server's Docker is ServerDock's, as it is now.
type owned struct {
	refs       map[string]bool // ids of containers, images and networks, names of volumes
	containers map[string]bool // names
	volumes    map[string]bool // names
	networks   map[string]bool // names
}

// strip leaves an own container only its joins to ServerDock's volumes and networks.
func (o owned) strip(c *dockerapi.InvContainer) {
	c.Volumes = slices.DeleteFunc(c.Volumes, func(v string) bool { return !o.volumes[v] })
	c.Networks = slices.DeleteFunc(c.Networks, func(n dockerapi.InvNet) bool { return !o.networks[n.Name] })
}

// ownObjects reads the four lists and says what in them is ServerDock's.
func (h *handlers) ownObjects(ctx context.Context) (owned, error) {
	var inv InventoryResult
	var errs [4]error
	inv.Containers, errs[0] = h.Docker.ContainerListAll(ctx)
	inv.Images, errs[1] = h.Docker.ImageListShared(ctx)
	inv.Volumes, errs[2] = h.Docker.VolumeListAll(ctx)
	inv.Networks, errs[3] = h.Docker.NetworkListAll(ctx)
	if err := errors.Join(errs[:]...); err != nil {
		return owned{}, err
	}
	return h.keepOwn(&inv), nil
}

// keepOwn filters an inventory to the mode own: ServerDock's containers, volumes and
// networks, and the images on the own list.
func (h *handlers) keepOwn(res *InventoryResult) owned {
	o := owned{refs: map[string]bool{}, containers: map[string]bool{}, volumes: map[string]bool{}, networks: map[string]bool{}}
	keep(&res.Volumes, func(v *dockerapi.InvVolume) bool {
		if !h.ownVolume(*v) {
			return false
		}
		o.volumes[v.Name], o.refs[v.Name] = true, true
		return true
	})
	keep(&res.Networks, func(n *dockerapi.InvNetwork) bool {
		if !h.ownNetwork(*n) {
			return false
		}
		o.networks[n.Name], o.refs[n.ID] = true, true
		return true
	})
	keep(&res.Containers, func(c *dockerapi.InvContainer) bool {
		if !h.ownLabels(c.SD) {
			return false
		}
		o.containers[c.Name], o.refs[c.ID] = true, true
		o.strip(c)
		return true
	})
	keep(&res.Images, func(i *dockerapi.InvImage) bool {
		if !h.isOwnImage(i.ID, i.Tags) {
			return false
		}
		o.refs[i.ID] = true
		return true
	})
	return o
}
