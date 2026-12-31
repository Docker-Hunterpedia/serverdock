package agentops

import (
	"context"
	"encoding/base64"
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

func (h *handlers) checkVolumeName(a VolumeArgs) error {
	if !policy.ValidObjectID(a.Service) {
		return opErr(agent.CodeInvalid, "service must be a positive id")
	}
	if err := policy.CheckDataVolumeName(h.Instance, a.Service, a.Name); err != nil {
		return opErr(agent.CodePolicy, "%v", err)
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
	return CheckOwnVolume(v, h.Instance, service)
}

// CheckOwnVolume is the ownership rule of a service's volume, also for package localops.
func CheckOwnVolume(v dockerapi.VolumeInfo, instance string, service int64) error {
	switch {
	case v.Driver != "local":
		return opErr(agent.CodeRefusedUnowned, "the volume does not use the local driver")
	case v.HasOptions:
		return opErr(agent.CodeRefusedUnowned, "the volume has driver options")
	case v.LabelsDropped || len(v.Labels) != 3 ||
		v.Labels[LabelManaged] != "1" || v.Labels[LabelInstance] != instance ||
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
	if a.MustExist && a.MustBeNew {
		return nil, opErr(agent.CodeInvalid, "must_exist and must_be_new exclude each other")
	}
	if strings.Contains(a.Name, ".") && !a.MustExist && !a.MustBeNew {
		return nil, opErr(agent.CodeInvalid, "a volume with a part is checked or made new, never ensured")
	}
	v, err := h.Docker.VolumeInspect(ctx, a.Name)
	created := false
	switch {
	case errors.Is(err, dockerapi.ErrNotFound) && a.MustExist:
		return nil, opErr(agent.CodeNotFound, "the volume does not exist")
	case errors.Is(err, dockerapi.ErrNotFound):
		// Docker's create is idempotent for a name that exists, so the result is
		// checked like an existing volume (another creator may have won).
		if v, err = h.Docker.VolumeCreate(ctx, a.Name, h.volumeLabels(a.Service)); err != nil {
			return nil, h.fail(ctx, agent.OpVolumeEnsure, err)
		}
		created = true
	case err != nil:
		return nil, h.fail(ctx, agent.OpVolumeEnsure, err)
	case a.MustBeNew:
		return nil, opErr(agent.CodeConflict, "the volume already exists")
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
	if a.MustExist || a.MustBeNew {
		return nil, opErr(agent.CodeInvalid, "must_exist and must_be_new are for volume_ensure")
	}
	v, err := h.Docker.VolumeInspect(ctx, a.Name)
	if err != nil {
		return nil, h.fail(ctx, agent.OpVolumeRemove, err)
	}
	if err := h.checkOurVolume(v, a.Service); err != nil {
		return nil, err
	}
	// Never forced: a volume that is in use comes back as a conflict.
	if err := h.Docker.VolumeRemove(ctx, a.Name); err != nil {
		return nil, h.fail(ctx, agent.OpVolumeRemove, err)
	}
	return Empty{}, nil
}

func (h *handlers) projectNetworkEnsure(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a ProjectNetworkArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if !policy.ValidObjectID(a.Project) || a.Name != policy.ProjectNetworkName(h.Instance, a.Project) {
		return nil, opErr(agent.CodePolicy, "the network name must be %s-p<project>", NetworkName(h.Instance))
	}
	if h.Remote {
		h.netMu.Lock()
		defer h.netMu.Unlock()
		picked, err := h.pickProjectSubnet(ctx, a.Name, a.Subnet, a.Avoid)
		if err != nil {
			return nil, err
		}
		if a.Subnet != "" && a.Subnet != picked {
			return nil, opErr(agent.CodeConflict, "the project network's subnet is chosen by this server (%s)", picked)
		}
		a.Subnet = picked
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
		return nil, h.fail(ctx, agent.OpProjectNetworkEnsure, err)
	}
	return ProjectNetworkResult{ID: agent.CleanText(n.ID, 80), Subnet: a.Subnet}, nil
}

func (h *handlers) networkRemove(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a NetworkRemoveArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if _, own := policy.ParseOwnNetworkName(h.Instance, a.Name); own {
		if err := h.removeOwnNetwork(ctx, a.Name); err != nil {
			return nil, h.fail(ctx, agent.OpNetworkRemove, err)
		}
		return Empty{}, nil
	}
	project, ok := policy.ParseProjectNetworkName(h.Instance, a.Name)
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
		return nil, h.fail(ctx, agent.OpNetworkRemove, err)
	}
	return Empty{}, nil
}

// checkVolumeMounts runs, for each volume mount of a create, the same ownership
// check volume_ensure runs: the Docker name is exactly this install's name for
// the container's own service (the serverdock.service label), and the volume
// exists, uses the local driver, has no options and carries our three labels. A
// missing volume is refused (the control plane ensures it first): Docker would
// otherwise create it unlabelled. Nothing is changed. Mounts of other types are
// left to resolveBinds and the create check.
func (h *handlers) checkVolumeMounts(ctx context.Context, spec dockerapi.CreateSpec) error {
	var service int64
	for _, m := range spec.HostConfig.Mounts {
		if m.Type != policy.MountVolume {
			continue
		}
		if service == 0 {
			n, err := strconv.ParseInt(spec.Labels[LabelService], 10, 64)
			if err != nil || !policy.ValidObjectID(n) {
				return opErr(agent.CodePolicy, "the service label must be a positive id")
			}
			service = n
		}
		if err := policy.CheckDataVolumeName(h.Instance, service, m.Source); err != nil {
			return opErr(agent.CodePolicy, "volume mount refused: %v", err)
		}
		v, err := h.Docker.VolumeInspect(ctx, m.Source)
		if errors.Is(err, dockerapi.ErrNotFound) {
			return opErr(agent.CodeNotFound, "the volume %q does not exist; it must be ensured before the container is created", agent.CleanText(m.Source, 64))
		}
		if err != nil {
			return h.fail(ctx, agent.OpContainerCreate, err)
		}
		if err := h.checkOurVolume(v, service); err != nil {
			return err
		}
	}
	return nil
}

// resolveBinds re-resolves every bind source right before create: the real path
// (EvalSymlinks) must be an existing directory, still pass the source shape
// rules and the CheckBindSource hook (the bind roots and the denied set; with no
// hook, bind mounts are off), and it replaces the source in a copy of the
// mounts, so Docker and the create check see the resolved path and no symlink
// is followed by the daemon at this create. Any mount type other than volume
// and bind is refused here too (defence in depth; the create check says the same).
//
// What this does not close: Docker mounts a bind source by path at every start
// of the container, so a directory swapped for a symlink after this re-resolve is
// followed at any later start. The window runs from the re-resolve to the last
// start of the container. Who could swap it, and the rules that narrow it (no
// writable bind covering the path, owner and mode on every ancestor of the
// source), are in plan 0005, Policy, Bind mounts.
func (h *handlers) resolveBinds(in []dockerapi.Mount) ([]dockerapi.Mount, error) {
	out := make([]dockerapi.Mount, len(in))
	copy(out, in)
	var check func(string) error // chosen at the first bind mount: BindCheck runs once per create
	for i, m := range out {
		switch m.Type {
		case policy.MountVolume:
			continue
		case policy.MountBind:
		default:
			return nil, opErr(agent.CodePolicy, "a mount must be a volume or a bind")
		}
		if check == nil {
			switch {
			case h.BindCheck != nil:
				check = h.BindCheck()
			case h.CheckBindSource != nil:
				check = h.CheckBindSource
			}
			if check == nil {
				return nil, opErr(agent.CodePolicy, "bind mounts are not enabled on this agent")
			}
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
		// The control plane sends the real path it judged and recorded. A source that is
		// not its own real path (a link, or one retargeted since) is refused, not swapped
		// for another directory: what was recorded must be what is mounted.
		if real != m.Source {
			return nil, opErr(agent.CodePolicy, "bind source %q is not a real path (it resolves to %q); save the real path", agent.CleanText(m.Source, 64), agent.CleanText(real, 64))
		}
		if err := check(real); err != nil {
			return nil, opErr(agent.CodePolicy, "bind source %q refused: %v", agent.CleanText(m.Source, 64), err)
		}
		out[i].Source = real // equal to m.Source: kept so Docker and the create check get the same bytes
	}
	return out, nil
}

// registryKey normalises a registry host for comparison: no scheme, no path,
// lowercase, and every Docker Hub name as docker.io.
func registryKey(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	for _, p := range []string{"https://", "http://"} {
		h = strings.TrimPrefix(h, p)
	}
	if i := strings.IndexByte(h, '/'); i >= 0 {
		h = h[:i]
	}
	switch h {
	case "index.docker.io", "registry-1.docker.io", "registry.hub.docker.com":
		return "docker.io"
	}
	return h
}

// checkAuthHost requires the pull's auth to be for the image's own registry: the
// auth's serveraddress, normalised, must equal the reference's host (a reference
// with no host is Docker Hub; Docker Hub's serveraddress is
// https://index.docker.io/v1/). So a credential built for one registry is never
// sent to another, whatever the control plane asked. The message never echoes
// the value.
func checkAuthHost(auth, refHost string) error {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(auth, "="))
	if err != nil {
		return opErr(agent.CodeInvalid, "auth is not base64url")
	}
	var cred struct {
		ServerAddress string `json:"serveraddress"`
	}
	if json.Unmarshal(raw, &cred) != nil || cred.ServerAddress == "" {
		return opErr(agent.CodeInvalid, "auth must carry a serveraddress")
	}
	if refHost == "" {
		refHost = "docker.io"
	}
	if registryKey(cred.ServerAddress) != registryKey(refHost) {
		return opErr(agent.CodePolicy, "auth is not for this image's registry")
	}
	return nil
}
