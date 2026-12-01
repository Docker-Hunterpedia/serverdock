package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// maxID is the largest id the id labels hold (^[1-9][0-9]{0,17}$).
const maxID = 999999999999999999

func validID(n int64) bool { return n >= 1 && n <= maxID }

// ProjectNetworkName is the name of a project's network: serverdock-<install
// id[:8]>-p<project id>. The control plane and the agent both derive it.
func ProjectNetworkName(instance string, project int64) string {
	return NetworkName(instance) + "-p" + strconv.FormatInt(project, 10)
}

// VolumeName is the Docker name of a service's named volume: sd-<install
// id[:8]>-s<service id>-<name>.
func VolumeName(instance string, service int64, name string) string {
	return volumePrefix(instance, service) + name
}

func volumePrefix(instance string, service int64) string {
	return "sd-" + instance[:8] + "-s" + strconv.FormatInt(service, 10) + "-"
}

// checkVolumeName requires name to be exactly VolumeName(instance, service, x)
// for a short name x that passes policy.ValidateVolumeName: so a volume op can
// only name a volume of the service it was given.
func (h *handlers) checkVolumeName(a VolumeArgs) error {
	if !validID(a.Service) {
		return opErr(agent.CodeInvalid, "service must be a positive id")
	}
	short, ok := strings.CutPrefix(a.Name, volumePrefix(h.Instance, a.Service))
	if !ok || policy.ValidateVolumeName(short) != nil {
		return opErr(agent.CodePolicy, "the volume name must be sd-<install>-s<service>-<name> for this service")
	}
	return nil
}

func (h *handlers) volumeLabels(service int64) map[string]string {
	return map[string]string{LabelManaged: "1", LabelInstance: h.Instance, LabelService: strconv.FormatInt(service, 10)}
}

// checkOurVolume requires the volume to be ServerDock's own and this service's:
// the local driver, no driver options, and exactly our three labels with this
// instance and service. A volume that fails is never touched.
func (h *handlers) checkOurVolume(v dockerapi.VolumeInfo, service int64) error {
	switch {
	case v.Driver != "local":
		return opErr(agent.CodeRefusedUnowned, "the volume does not use the local driver")
	case v.HasOptions:
		return opErr(agent.CodeRefusedUnowned, "the volume has driver options")
	case v.LabelsDropped || len(v.Labels) != 3 ||
		v.Labels[LabelManaged] != "1" || v.Labels[LabelInstance] != h.Instance ||
		v.Labels[LabelService] != strconv.FormatInt(service, 10):
		return opErr(agent.CodeRefusedUnowned, "the volume is not this service's ServerDock volume")
	}
	return nil
}

func (h *handlers) volumeEnsure(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a VolumeArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := h.checkVolumeName(a); err != nil {
		return nil, err
	}
	v, err := h.Docker.VolumeInspect(ctx, a.Name)
	created := false
	switch {
	case errors.Is(err, dockerapi.ErrNotFound):
		// Docker's create is idempotent for a name that exists, so the result is
		// checked like an existing volume (another creator may have won).
		if v, err = h.Docker.VolumeCreate(ctx, a.Name, h.volumeLabels(a.Service)); err != nil {
			return nil, h.fail(agent.OpVolumeEnsure, err)
		}
		created = true
	case err != nil:
		return nil, h.fail(agent.OpVolumeEnsure, err)
	}
	if err := h.checkOurVolume(v, a.Service); err != nil {
		return nil, err
	}
	return VolumeResult{Name: a.Name, Created: created}, nil
}

func (h *handlers) volumeRemove(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a VolumeArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := h.checkVolumeName(a); err != nil {
		return nil, err
	}
	v, err := h.Docker.VolumeInspect(ctx, a.Name)
	if err != nil {
		return nil, h.fail(agent.OpVolumeRemove, err)
	}
	if err := h.checkOurVolume(v, a.Service); err != nil {
		return nil, err
	}
	// Never forced: a volume that is in use comes back as a conflict.
	if err := h.Docker.VolumeRemove(ctx, a.Name); err != nil {
		return nil, h.fail(agent.OpVolumeRemove, err)
	}
	return Empty{}, nil
}

// projectOfNetwork returns N for a name that is exactly ProjectNetworkName(
// instance, N) with N a canonical positive id.
func (h *handlers) projectOfNetwork(name string) (int64, bool) {
	rest, ok := strings.CutPrefix(name, NetworkName(h.Instance)+"-p")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(rest, 10, 64)
	if err != nil || !validID(n) || strconv.FormatInt(n, 10) != rest {
		return 0, false
	}
	return n, true
}

func (h *handlers) projectNetworkEnsure(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a ProjectNetworkArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if !validID(a.Project) || a.Name != ProjectNetworkName(h.Instance, a.Project) {
		return nil, opErr(agent.CodePolicy, "the network name must be %s-p<project>", NetworkName(h.Instance))
	}
	p, err := netip.ParsePrefix(a.Subnet)
	if err != nil || !p.Addr().Is4() || p.Bits() != 25 || p.Masked() != p || p.String() != a.Subnet {
		return nil, opErr(agent.CodeInvalid, "subnet must be a canonical IPv4 /25")
	}
	n, err := h.Docker.ProjectNetworkEnsure(ctx, dockerapi.ProjectNetworkSpec{
		Name: a.Name, Subnet: a.Subnet,
		Labels: map[string]string{LabelManaged: "1", LabelInstance: h.Instance, LabelProject: strconv.FormatInt(a.Project, 10)},
	})
	if err != nil {
		if errors.Is(err, dockerapi.ErrInvalidSubnet) {
			return nil, opErr(agent.CodeInvalid, "subnet must be a canonical IPv4 /25")
		}
		return nil, h.fail(agent.OpProjectNetworkEnsure, err)
	}
	return ProjectNetworkResult{ID: agent.CleanText(n.ID, 80)}, nil
}

func (h *handlers) networkRemove(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a NetworkRemoveArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	project, ok := h.projectOfNetwork(a.Name)
	if !ok {
		return nil, opErr(agent.CodePolicy, "only a project network (%s-p<project>) can be removed", NetworkName(h.Instance))
	}
	ps := strconv.FormatInt(project, 10)
	// One inspection feeds both the ownership check and the removal (by id), and
	// a project network is never removed while any container of the project
	// exists, in any state: a stopped container cannot start on a network that
	// was removed and made again (plan 0005, Revision 3).
	err := h.Docker.NetworkRemoveIf(ctx, a.Name, func(n dockerapi.NetworkInfo) error {
		if n.Labels[LabelManaged] != "1" || n.Labels[LabelInstance] != h.Instance || n.Labels[LabelProject] != ps {
			return opErr(agent.CodeRefusedUnowned, "the network is not this install's network for project %s", ps)
		}
		cs, err := h.Docker.ContainerList(ctx, dockerapi.ListOptions{All: true, Labels: []string{LabelInstance + "=" + h.Instance, LabelProject + "=" + ps}})
		if err != nil {
			return err
		}
		if len(cs) > 0 {
			return opErr(agent.CodeConflict, "project %s still has containers; its network is kept", ps)
		}
		return nil
	})
	if err != nil {
		return nil, h.fail(agent.OpNetworkRemove, err)
	}
	return Empty{}, nil
}

// resolveBinds re-resolves every bind source right before create: the real path
// (EvalSymlinks) must be an existing directory, still pass the source shape
// rules and the CheckBindSource hook (the bind roots and the denied set; with no
// hook, bind mounts are off), and it replaces the source in a copy of the
// mounts, so Docker and the create check see the resolved path and no symlink
// is followed later by the daemon. The mounts of other types pass through.
func (h *handlers) resolveBinds(in []dockerapi.Mount) ([]dockerapi.Mount, error) {
	out := make([]dockerapi.Mount, len(in))
	copy(out, in)
	for i, m := range out {
		if m.Type != policy.MountBind {
			continue
		}
		if h.CheckBindSource == nil {
			return nil, opErr(agent.CodePolicy, "bind mounts are not enabled on this agent")
		}
		if err := policy.ValidateBindSourceShape(m.Source); err != nil {
			return nil, opErr(agent.CodePolicy, "bind source refused: %v", err)
		}
		real, err := filepath.EvalSymlinks(m.Source)
		if err != nil {
			return nil, opErr(agent.CodePolicy, "bind source %q cannot be resolved", agent.CleanText(m.Source, 64))
		}
		if st, err := os.Stat(real); err != nil || !st.IsDir() {
			return nil, opErr(agent.CodePolicy, "bind source %q is not a directory", agent.CleanText(m.Source, 64))
		}
		if err := policy.ValidateBindSourceShape(real); err != nil {
			return nil, opErr(agent.CodePolicy, "bind source refused: %v", err)
		}
		if err := h.CheckBindSource(real); err != nil {
			return nil, opErr(agent.CodePolicy, "bind source %q refused: %v", agent.CleanText(m.Source, 64), err)
		}
		out[i].Source = real
	}
	return out, nil
}
