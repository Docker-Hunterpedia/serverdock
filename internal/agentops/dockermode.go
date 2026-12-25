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

const msgNotBrought = "ServerDock did not bring this image to this server"

// KeptReason is why an agent kept an image that no container uses, "" for Docker's own refusal
// of one in use (and for anything that is no conflict).
func KeptReason(err error) string {
	var oe *agent.OpError
	if errors.As(err, &oe) && oe.Code == agent.CodeConflict && (oe.Msg == msgImageBusy || oe.Msg == msgNotBrought) {
		return oe.Msg
	}
	return ""
}

const msgNotClean = "this server does not let the panel remove what ServerDock does not manage: its root decides that with --docker-page=clean"

// dockerMode is the server's choice; anything that is not view or clean shows the least.
func (h *handlers) dockerMode() string {
	switch h.DockerPage {
	case DockerPageView, DockerPageClean:
		return h.DockerPage
	}
	return DockerPageOwn
}

// dockerCaps is server_ops/1: an enrolled agent serves the Docker ops, by its mode.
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

// answerOf is an op's answer in the type its gate filters. One of another type is refused,
// never passed on unfiltered.
func answerOf[T any](v any, err error) (T, error) {
	res, ok := v.(T)
	if err == nil && !ok {
		err = opErr(agent.CodeConflict, "the answer of this Docker op cannot be limited, so it is not given")
	}
	return res, err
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
				// What root removed by hand is no longer what ServerDock brought.
				h.forgetGone(ctx)
				res, err := answerOf[InventoryResult](inner(ctx, raw, out))
				if err != nil {
					return nil, err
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
				res, err := answerOf[VolumeSizesResult](inner(ctx, raw, out))
				if err != nil {
					return nil, err
				}
				mine, err := h.ownVolumes(ctx)
				if err != nil {
					return nil, h.fail(ctx, agent.OpDockerVolumeSizes, err)
				}
				res.Volumes = slices.DeleteFunc(res.Volumes, func(s dockerapi.VolumeSize) bool { return !mine[s.Name] })
				return res, nil
			}
		}),
		// The panel offers no removal in this mode, so there is nothing to preview.
		agent.OpDockerPrunePreview: ownOnly(func(agent.Handler) agent.Handler {
			return func(context.Context, json.RawMessage, *agent.Out) (any, error) {
				return nil, opErr(agent.CodeConflict, msgNotClean)
			}
		}),
		agent.OpDiskUsage: ownOnly(func(inner agent.Handler) agent.Handler {
			return func(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
				res, err := answerOf[DiskUsageResult](inner(ctx, raw, out))
				if err != nil {
					return nil, err
				}
				res.Images = nil // every image's id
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
	// Removed by hand or by this call: what comes back later was brought by somebody else.
	forget := func() {
		if derr := h.own.drop(a.ImageID); derr != nil {
			h.Log.Warn("the list of pulled images could not be saved", "err", agent.CleanText(derr.Error(), 128))
		}
	}
	f, err := h.Docker.ImageFacts(ctx, a.ImageID)
	if errors.Is(err, dockerapi.ErrNotFound) {
		forget()
	}
	if err != nil {
		return nil, h.fail(ctx, agent.OpImageRemove, err)
	}
	switch {
	case !h.isOwnImage(a.ImageID, f.Tags):
		return nil, opErr(agent.CodeConflict, msgNotBrought)
	case h.loadingName(f.Tags):
		return nil, opErr(agent.CodeConflict, msgImageBusy)
	}
	v, err := inner(ctx, raw, out)
	if err == nil || IsCode(err, agent.CodeNotFound) {
		forget()
	}
	return v, err
}

// ---- what is ServerDock's, by what Docker says of it now ----

// ownLabels: this install's, by the labels ServerDock puts on what it makes.
func (h *handlers) ownLabels(sd dockerapi.SDFacts) bool {
	return !sd.Dropped && (sd.Labels[LabelInstance] == h.Instance || sd.Labels[build.LabelBuilder] == h.Instance || sd.Labels["serverdock.tunnel"] == h.Instance)
}

func (h *handlers) ownVolume(v dockerapi.InvVolume) bool {
	return h.ownLabels(v.SD) || OwnVolumeName(h.Instance, v.Name)
}

func (h *handlers) ownNetwork(n dockerapi.InvNetwork) bool {
	return h.ownLabels(n.SD) || h.ownNetworkName(n.Name)
}

// OwnVolumeName: the name alone says it is this install's (a build cache or an app's volume).
func OwnVolumeName(install, name string) bool {
	return build.IsCacheVolume(name, install) || strings.HasPrefix(name, "sd-"+install[:8]+"-s")
}

func (h *handlers) ownNetworkName(name string) bool {
	_, project := policy.ParseProjectNetworkName(h.Instance, name)
	return project || name == policy.AppNetworkName(h.Instance)
}

func (h *handlers) ownVolumes(ctx context.Context) (map[string]bool, error) {
	l, err := h.Docker.VolumeListWhere(ctx, h.mine().volume)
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

// ownFilter keeps ServerDock's own, applied to a Docker list before it is cut to its cap: on
// a large server the cut must not hide them. The zero value keeps everything.
type ownFilter struct {
	container func(*dockerapi.InvContainer) bool
	image     func(*dockerapi.InvImage) bool
	volume    func(*dockerapi.InvVolume) bool
	network   func(*dockerapi.InvNetwork) bool
}

func (h *handlers) mine() ownFilter {
	return ownFilter{
		container: func(c *dockerapi.InvContainer) bool { return h.ownLabels(c.SD) },
		image:     func(i *dockerapi.InvImage) bool { return h.isOwnImage(i.ID, i.Tags) },
		volume:    func(v *dockerapi.InvVolume) bool { return h.ownVolume(*v) },
		network:   func(n *dockerapi.InvNetwork) bool { return h.ownNetwork(*n) },
	}
}

// ownCut is the filter of a list that this agent's mode limits to ServerDock's own.
func (h *handlers) ownCut() ownFilter {
	if h.Remote && h.dockerMode() == DockerPageOwn {
		return h.mine()
	}
	return ownFilter{}
}

// owned is the volumes and networks of the server that are ServerDock's, by name.
type owned struct{ volumes, networks map[string]bool }

// strip leaves an own container only its joins to ServerDock's volumes and networks.
func (o owned) strip(c *dockerapi.InvContainer) {
	c.Volumes = slices.DeleteFunc(c.Volumes, func(v string) bool { return !o.volumes[v] })
	c.Networks = slices.DeleteFunc(c.Networks, func(n dockerapi.InvNet) bool { return !o.networks[n.Name] })
}

// keepOwn filters an inventory to the mode own: ServerDock's containers, volumes and
// networks, and the images on the own list.
func (h *handlers) keepOwn(res *InventoryResult) {
	m, o := h.mine(), owned{volumes: map[string]bool{}, networks: map[string]bool{}}
	keep(&res.Volumes, func(v *dockerapi.InvVolume) bool {
		ok := m.volume(v)
		o.volumes[v.Name] = o.volumes[v.Name] || ok
		return ok
	})
	keep(&res.Networks, func(n *dockerapi.InvNetwork) bool {
		ok := m.network(n)
		o.networks[n.Name] = o.networks[n.Name] || ok
		return ok
	})
	keep(&res.Containers, func(c *dockerapi.InvContainer) bool {
		if !m.container(c) {
			return false
		}
		o.strip(c)
		return true
	})
	keep(&res.Images, m.image)
}
