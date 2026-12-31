package agentops

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Own and shared networks, and "no internet" (plan 0053). The control plane says what a
// container should be on; the agent checks every network and container itself and never
// trusts either by name.

// The phases of network_apply. A change is applied as "connect" for every container it
// touches and only then "disconnect", so that pairs which stay connected never lose each
// other. "internet" is the one disconnect that may run after a failed connect elsewhere.
const (
	PhaseConnect    = "connect"
	PhaseDisconnect = "disconnect"
	PhaseInternet   = "internet"
	PhaseRead       = "read"
)

// MaxContainerNetworks bounds the networks of one network_apply: 5 own, 5 shared, the project's.
const MaxContainerNetworks = 11

// MsgDockerTooOld refuses "no internet" on an engine that lets name lookups out.
const MsgDockerTooOld = "\"no internet\" needs Docker 25.0.5 or later on this server: an older engine can still send name lookups out"

// OwnNetworkArgs is the own_network_ensure request.
type OwnNetworkArgs struct {
	Name string `json:"name"`
	// Subnet is the recorded /25, or "" to have an enrolled server's agent pick one.
	Subnet  string `json:"subnet,omitempty"`
	Project int64  `json:"project,omitempty"` // 0: a shared network
	// New: the row has never been made. A network of this name that has containers is refused.
	New bool `json:"new,omitempty"`
	// Avoid are the ranges the control plane has recorded, for a range the agent picks, and
	// Reserve how many free /25 it must leave for new projects.
	Avoid   []string `json:"avoid,omitempty"`
	Reserve int      `json:"reserve,omitempty"`
}

// NetworkJoin is one network a container should be on, and the name it has there ("" none).
type NetworkJoin struct {
	Name  string `json:"name"`
	Alias string `json:"alias,omitempty"`
}

// NetworkApplyArgs is the network_apply request.
type NetworkApplyArgs struct {
	Phase      string        `json:"phase"`
	Container  string        `json:"container"`
	Networks   []NetworkJoin `json:"networks,omitempty"` // project, own and shared; never the app bridges
	NoInternet bool          `json:"no_internet,omitempty"`
}

// NetworkOn is one network a container is on.
type NetworkOn struct {
	Name string `json:"name"`
	// Ours: one of this install's. Internal: it has no way out. IPv6: the endpoint has an
	// IPv6 address, so inter-container rules do not hold.
	Ours     bool `json:"ours,omitempty"`
	Internal bool `json:"internal,omitempty"`
	IPv6     bool `json:"ipv6,omitempty"`
}

// NetworkApplyResult is the network_apply result: what the container is on afterwards.
type NetworkApplyResult struct {
	On []NetworkOn `json:"on"`
	// KeepsNetRaw: the container was made without dropping NET_RAW, so it may not join a
	// shared network.
	KeepsNetRaw bool      `json:"keeps_net_raw,omitempty"`
	Filtering   Filtering `json:"filtering"`
}

// Filtering is what speaks against Docker keeping containers apart, read each time.
type Filtering struct {
	// Engine is Docker's version: the floor of "no internet".
	Engine string `json:"engine,omitempty"`
	// FilterOff: why it certainly does not. FilterUnknown: why it could not be checked.
	FilterOff     string `json:"filter_off,omitempty"`
	FilterUnknown string `json:"filter_unknown,omitempty"`
}

const msgIPv6Engine = "Docker 26.0.0 and 26.0.1 leave IPv6 on inside containers, which nothing separates (update Docker)"

func (h *handlers) filtering(ctx context.Context) Filtering {
	var f Filtering
	f.FilterOff, f.FilterUnknown = checks.IPv4Filtering(hostFS)
	engine, _, err := h.Docker.Info(ctx)
	f.Engine = engine
	switch v, _, _ := strings.Cut(engine, "-"); {
	case err != nil:
		f.FilterUnknown = "Docker did not say its version"
	case v == "26.0.0" || v == "26.0.1":
		f.FilterOff = msgIPv6Engine
	}
	return f
}

// appFiltered reports whether the app network's IPv6 passed the check of --app-ipv6 (plan
// 0043): then its addresses are filtered like the IPv4 ones.
func (h *handlers) appFiltered() bool {
	st := h.ipv6Status()
	return st != nil && st.On && st.Reason == ""
}

// NetworkSweepArgs lists the own and shared networks the control plane still has. With
// Look nothing is removed: only what is there is told.
type NetworkSweepArgs struct {
	Keep []int64 `json:"keep"`
	Look bool    `json:"look,omitempty"`
	// Room asks how much is free, without the ranges in Avoid (recorded, maybe not made).
	Room  bool     `json:"room,omitempty"`
	Avoid []string `json:"avoid,omitempty"`
	// MakeOff makes the bridge without internet if it is missing, before a deploy stops
	// anything.
	MakeOff bool `json:"make_off,omitempty"`
}

// NetworkMember is a container on an own or shared network, or on the bridge without
// internet. Service is its serverdock.service label, "" for one ServerDock did not make.
type NetworkMember struct {
	Network   string `json:"network"`
	Container string `json:"container"`
	Service   string `json:"service,omitempty"`
}

// NetworkSweepResult counts the networks removed and lists who is on the others.
type NetworkSweepResult struct {
	Removed   int             `json:"removed"`
	Members   []NetworkMember `json:"members"`
	Filtering Filtering       `json:"filtering"`
	// Asked with Room: the free /25 of the pool, at most maxRoom, and whether the bridge
	// without internet is there or has a range.
	Room    int  `json:"room"`
	OffRoom bool `json:"off_room"`
}

// OthersNetwork stands for the name of a network that may not be told.
const OthersNetwork = "a network ServerDock did not make"

// MaxSweepMembers bounds the list. A list this long may be cut off.
const MaxSweepMembers = 100

// maxRoom bounds the free ranges that are counted: more than any change asks for.
const maxRoom = 1024

// pool is where this agent looks for the range of a network: the control plane's
// --project-pool where it runs in it, else the default.
func (h *handlers) pool() netip.Prefix {
	if h.ProjectPool.IsValid() {
		return h.ProjectPool
	}
	return netip.MustParsePrefix(netpolicy.DefaultPool)
}

// offRange is a free range for the bridge without internet, as large as the app network's.
func (h *handlers) offRange(ctx context.Context, app dockerapi.NetworkInfo) (netip.Prefix, error) {
	var free netip.Prefix
	appNet, err := netip.ParsePrefix(app.Subnet)
	if err != nil {
		return free, opErr(agent.CodeConflict, "the app network has no usable range")
	}
	avoid, err := h.avoidRanges(ctx, policy.OffNetworkName(h.Instance), agent.OpNetworkApply)
	if err != nil {
		return free, err
	}
	netpolicy.FreeBlocks(h.pool(), appNet.Bits(), avoid, func(p netip.Prefix) bool {
		free = p
		return false
	})
	if !free.IsValid() {
		return free, opErr(agent.CodeConflict, "no free range for the network without internet in %s", h.pool())
	}
	return free, nil
}

// room fills in what a change that is about to be saved would have to fit in.
func (h *handlers) room(ctx context.Context, recorded []string, res *NetworkSweepResult) error {
	app, err := h.Docker.NetworkInspect(ctx, h.network)
	if err != nil {
		return h.fail(ctx, agent.OpNetworkSweep, err)
	}
	if n, err := h.offNetwork(ctx, app, false); err != nil {
		return err
	} else if n.ID != "" {
		res.OffRoom = true
	} else if _, err := h.offRange(ctx, app); err == nil {
		res.OffRoom = true
	} else if !hasOpCode(err, agent.CodeConflict) {
		return err
	}
	avoid, err := h.avoidRanges(ctx, "", agent.OpNetworkSweep)
	if err != nil {
		return err
	}
	for _, s := range recorded {
		if p, err := netip.ParsePrefix(s); err == nil {
			avoid = append(avoid, p)
		}
	}
	netpolicy.FreeBlocks(h.pool(), netpolicy.ProjectBits, avoid, func(netip.Prefix) bool {
		res.Room++
		return res.Room < maxRoom
	})
	return nil
}

func (h *handlers) ownNetworkEnsure(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a OwnNetworkArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	id, ok := policy.ParseOwnNetworkName(h.Instance, a.Name)
	if !ok || id <= 0 {
		return nil, opErr(agent.CodePolicy, "the network name must be %s-n<id>", NetworkName(h.Instance))
	}
	owner := policy.SharedNetworkProject
	if a.Project != 0 {
		if !policy.ValidObjectID(a.Project) {
			return nil, opErr(agent.CodeInvalid, "project must be a positive id")
		}
		owner = strconv.FormatInt(a.Project, 10)
	}
	h.netMu.Lock()
	defer h.netMu.Unlock()
	if h.Remote {
		picked, err := h.pickOwnSubnet(ctx, a)
		if err != nil {
			return nil, err
		}
		a.Subnet = picked
	}
	p, err := netip.ParsePrefix(a.Subnet)
	if err != nil || !p.Addr().Is4() || p.Bits() != netpolicy.ProjectBits || p.Masked() != p || p.String() != a.Subnet {
		return nil, opErr(agent.CodeInvalid, "subnet must be a canonical IPv4 /25")
	}
	if a.New {
		if used, err := h.onNetwork(ctx, a.Name); err != nil {
			return nil, h.fail(ctx, agent.OpOwnNetworkEnsure, err)
		} else if used {
			return nil, opErr(agent.CodeConflict, "a network with this name already has containers: it is left as it is")
		}
	}
	n, err := h.Docker.ProjectNetworkEnsure(ctx, dockerapi.ProjectNetworkSpec{
		Name: a.Name, Subnet: a.Subnet,
		Labels: map[string]string{LabelManaged: "1", LabelInstance: h.Instance, LabelProject: owner},
	})
	if err != nil {
		return nil, h.fail(ctx, agent.OpOwnNetworkEnsure, err)
	}
	return ProjectNetworkResult{ID: agent.CleanText(n.ID, 80), Subnet: a.Subnet}, nil
}

// onNetwork reports whether any container, running or not, is on the named network.
func (h *handlers) onNetwork(ctx context.Context, name string) (bool, error) {
	all, err := h.Docker.ContainerList(ctx, dockerapi.ListOptions{All: true})
	if err != nil {
		return false, err
	}
	for _, c := range all {
		if _, on := c.Networks[name]; on {
			return true, nil
		}
	}
	return false, nil
}

// pickOwnSubnet is the range of an own or shared network on an enrolled server: the
// existing network's, else the recorded one while it is free, else the first free /25 that
// leaves a.Reserve free for new projects.
func (h *handlers) pickOwnSubnet(ctx context.Context, a OwnNetworkArgs) (string, error) {
	n, err := h.Docker.NetworkInspect(ctx, a.Name)
	switch {
	case err == nil:
		return n.Subnet, nil // the ensure that follows checks that the network is ours
	case !errors.Is(err, dockerapi.ErrNotFound):
		return "", h.fail(ctx, agent.OpOwnNetworkEnsure, err)
	}
	avoid, err := h.avoidRanges(ctx, a.Name, agent.OpOwnNetworkEnsure)
	if err != nil {
		return "", err
	}
	for _, s := range a.Avoid {
		if p, err := netip.ParsePrefix(s); err == nil && s != a.Subnet {
			avoid = append(avoid, p)
		}
	}
	pool := h.pool()
	if w, err := netip.ParsePrefix(a.Subnet); err == nil && w.Bits() == netpolicy.ProjectBits && w == w.Masked() && pool.Contains(w.Addr()) &&
		!slices.ContainsFunc(avoid, w.Overlaps) {
		return w.String(), nil
	}
	var first netip.Prefix
	free := 0
	netpolicy.FreeBlocks(pool, netpolicy.ProjectBits, avoid, func(p netip.Prefix) bool {
		if free == 0 {
			first = p
		}
		free++
		return free <= a.Reserve
	})
	if free <= a.Reserve {
		return "", opErr(agent.CodeConflict, "no free range is left for another network: the rest is kept for new projects")
	}
	return first.String(), nil
}

// appOrTask inspects a container by full id and returns it if it is an app or task
// container of this install.
func (h *handlers) appOrTask(ctx context.Context, op, id string) (dockerapi.ContainerInfo, bool, error) {
	if !dockerapi.ValidFullID(id) {
		return dockerapi.ContainerInfo{}, false, opErr(agent.CodeInvalid, "id must be a full 64-character hex container id")
	}
	info, err := h.Docker.ContainerInspect(ctx, id)
	if err != nil {
		return info, false, h.fail(ctx, op, err)
	}
	switch {
	case info.ID != id:
	case ownedLabels(info.Labels, info.LabelsDropped, h.Instance):
		return info, false, nil
	case taskLabels(info.Labels, info.LabelsDropped, h.Instance):
		return info, true, nil
	}
	return info, false, opErr(agent.CodeRefusedUnowned, "this container is not owned by this ServerDock install")
}

// ourNetworkName reports whether name is one of this install's project, own or shared
// networks, by its shape alone.
func (h *handlers) ourNetworkName(name string) bool {
	if _, ok := policy.ParseProjectNetworkName(h.Instance, name); ok {
		return true
	}
	_, ok := policy.ParseOwnNetworkName(h.Instance, name)
	return ok
}

// joinable is the agent's own check of one wanted network for a container of project
// (plan 0053 D3): this install's, internal, and the container's project network, an own
// network of its project, or a shared one, which has its own rules.
func (h *handlers) joinable(ctx context.Context, info dockerapi.ContainerInfo, j NetworkJoin) (dockerapi.NetworkInfo, error) {
	none := dockerapi.NetworkInfo{}
	project := info.Labels[LabelProject]
	pid, isProject := policy.ParseProjectNetworkName(h.Instance, j.Name)
	_, isOwn := policy.ParseOwnNetworkName(h.Instance, j.Name)
	if !isProject && !isOwn || isProject && strconv.FormatInt(pid, 10) != project {
		return none, opErr(agent.CodePolicy, "this container may not join that network")
	}
	n, err := h.Docker.NetworkInspect(ctx, j.Name)
	if errors.Is(err, dockerapi.ErrNotFound) {
		return none, opErr(agent.CodeNotFound, MsgProjectNetworkMissing)
	}
	if err != nil {
		return none, h.fail(ctx, agent.OpNetworkApply, err)
	}
	owner := n.Labels[LabelProject]
	if n.Labels[LabelManaged] != "1" || n.Labels[LabelInstance] != h.Instance || !n.Internal || n.Driver != "bridge" {
		return none, opErr(agent.CodeRefusedUnowned, "the network is not an internal network of this ServerDock install")
	}
	switch {
	case owner == project:
		if j.Alias != "" && policy.ValidateName(j.Alias) != nil {
			return none, opErr(agent.CodePolicy, "the name in this network must be a service name")
		}
	case isOwn && owner == policy.SharedNetworkProject:
		// Without NET_RAW a member cannot pose as another project's service.
		if !dropsNetRaw(info.CapDrop) {
			return none, opErr(agent.CodePolicy, "%s", MsgSharedNeedsNoRaw)
		}
		if j.Alias != "" && !policy.ValidSharedAlias(j.Alias) {
			return none, opErr(agent.CodePolicy, "the name in a shared network must be service.project.internal")
		}
	default:
		return none, opErr(agent.CodePolicy, "the network belongs to another project")
	}
	return n, nil
}

// MsgSharedNeedsNoRaw refuses a shared join of a container that keeps NET_RAW.
const MsgSharedNeedsNoRaw = "a shared network needs a container without NET_RAW: deploy the service again"

func (h *handlers) networkApply(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a NetworkApplyArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	switch a.Phase {
	case PhaseConnect, PhaseDisconnect, PhaseInternet, PhaseRead:
	default:
		return nil, opErr(agent.CodeInvalid, "unknown phase")
	}
	if len(a.Networks) > MaxContainerNetworks {
		return nil, opErr(agent.CodeInvalid, "at most %d networks", MaxContainerNetworks)
	}
	info, task, err := h.appOrTask(ctx, agent.OpNetworkApply, a.Container)
	if err != nil {
		return nil, err
	}
	switch a.Phase {
	case PhaseConnect:
		err = h.connectAll(ctx, info, task, a)
	case PhaseDisconnect:
		err = h.disconnectOld(ctx, info, a)
		if err == nil {
			err = h.internetDisconnect(ctx, info, a.NoInternet)
		}
	case PhaseInternet:
		err = h.internetDisconnect(ctx, info, a.NoInternet)
	}
	if err != nil {
		return nil, err
	}
	res, err := h.networksOf(ctx, a.Container)
	if err != nil {
		return nil, err
	}
	res.KeepsNetRaw = !dropsNetRaw(info.CapDrop)
	res.Filtering = h.filtering(ctx)
	return res, nil
}

func dropsNetRaw(capDrop []string) bool {
	return slices.ContainsFunc(capDrop, func(c string) bool { return c == policy.NetRaw || c == "CAP_"+policy.NetRaw || c == "ALL" })
}

// connectAll joins what the container should be on and is not: the bridge for its way out
// (or the one without), then each wanted network. Nothing is disconnected, except to give
// an endpoint another name.
func (h *handlers) connectAll(ctx context.Context, info dockerapi.ContainerInfo, task bool, a NetworkApplyArgs) error {
	// Every network is judged before anything changes.
	nets := make([]dockerapi.NetworkInfo, len(a.Networks))
	for i, j := range a.Networks {
		n, err := h.joinable(ctx, info, j)
		if err != nil {
			return err
		}
		nets[i] = n
	}
	if err := h.internetConnect(ctx, info, task, a.NoInternet); err != nil {
		return err
	}
	for i, j := range a.Networks {
		e, on := info.Networks[j.Name]
		old := on && stale(e, nets[i])
		if on && !old && (j.Alias == "" || slices.Contains(e.Aliases, j.Alias)) {
			continue
		}
		if on { // another name, or the network was made again: the endpoint is taken off first
			var err error
			if old {
				err = h.Docker.NetworkLeave(ctx, j.Name, info.ID)
			} else {
				err = h.Docker.NetworkDisconnect(ctx, nets[i].ID, info.ID)
			}
			if err != nil {
				return h.fail(ctx, agent.OpNetworkApply, err)
			}
		}
		if err := h.Docker.NetworkConnect(ctx, nets[i].ID, info.ID, j.Alias, netip.Addr{}); err != nil {
			return h.fail(ctx, agent.OpNetworkApply, err)
		}
	}
	return nil
}

// internetConnect puts the container on the app network, or, without internet, on the
// bridge that has no way out, at the same host number.
func (h *handlers) internetConnect(ctx context.Context, info dockerapi.ContainerInfo, task, noInternet bool) error {
	off := policy.OffNetworkName(h.Instance)
	from, to := off, h.network
	if noInternet {
		from, to = h.network, off
	}
	// An endpoint on a network that was removed (by hand) keeps the container from starting:
	// it is taken off and made again.
	var left netip.Addr
	again := false
	if e, on := info.Networks[to]; on {
		n, err := h.Docker.NetworkInspect(ctx, to)
		switch {
		case errors.Is(err, dockerapi.ErrNotFound) && !noInternet:
			return nil // the app network is made again by the resync, and this runs again
		case err != nil && !errors.Is(err, dockerapi.ErrNotFound):
			return h.fail(ctx, agent.OpNetworkApply, err)
		case err == nil && !stale(e, n):
			return nil
		}
		again = true
		left, _ = netip.ParseAddr(e.ConfiguredIPv4)
	}
	if noInternet {
		engine, _, err := h.Docker.Info(ctx)
		if err != nil {
			return h.fail(ctx, agent.OpNetworkApply, err)
		}
		if !policy.InternalDNSSafe(engine) {
			return opErr(agent.CodePolicy, "%s", MsgDockerTooOld)
		}
	}
	app, err := h.ourNetwork(ctx, agent.OpNetworkApply)
	if err != nil {
		return err
	}
	target := app
	var offNet dockerapi.NetworkInfo
	if offNet, err = h.offNetwork(ctx, app, noInternet); err != nil {
		return err
	}
	if noInternet {
		target = offNet
	}
	var ip netip.Addr
	if !task {
		// The static address it has on the bridge it comes from, at the same host number.
		if old, err := netip.ParseAddr(info.Networks[from].ConfiguredIPv4); err == nil {
			fp, tp := app.Subnet, offNet.Subnet
			if !noInternet {
				fp, tp = offNet.Subnet, app.Subnet
			}
			fs, err1 := netip.ParsePrefix(fp)
			ts, err2 := netip.ParsePrefix(tp)
			var ok bool
			if ip, ok = netpolicy.SameHost(old, fs, ts); err1 != nil || err2 != nil || !ok {
				return opErr(agent.CodeConflict, "the container's address cannot be carried over: deploy the service again")
			}
		}
		// The same host number as on the removed network.
		if left.IsValid() && !task {
			if ts, err := netip.ParsePrefix(target.Subnet); err == nil {
				if at, ok := netpolicy.SameHost(left, netip.PrefixFrom(left, ts.Bits()).Masked(), ts); ok {
					ip = at
				}
			}
		}
	}
	if again { // only now: the network it moves to is there
		if err := h.Docker.NetworkLeave(ctx, to, info.ID); err != nil {
			return h.fail(ctx, agent.OpNetworkApply, err)
		}
	}
	if err := h.Docker.NetworkConnect(ctx, target.ID, info.ID, "", ip); err != nil {
		return h.fail(ctx, agent.OpNetworkApply, err)
	}
	return nil
}

// stale: the endpoint was made on another network than the one that has the name now.
func stale(e dockerapi.ContainerNet, n dockerapi.NetworkInfo) bool {
	return e.NetworkID != "" && n.ID != "" && e.NetworkID != n.ID
}

// offNetwork is the bridge for services without internet: internal, inter-container traffic
// off, the size of the app network. With make it is created; without, it must exist if the
// caller needs it (its zero value is returned when it does not).
func (h *handlers) offNetwork(ctx context.Context, app dockerapi.NetworkInfo, create bool) (dockerapi.NetworkInfo, error) {
	name := policy.OffNetworkName(h.Instance)
	h.netMu.Lock()
	defer h.netMu.Unlock()
	n, err := h.Docker.NetworkInspect(ctx, name)
	switch {
	case err == nil:
		if n.Labels[LabelManaged] != "1" || n.Labels[LabelInstance] != h.Instance || !n.Internal || n.ICC != "false" {
			return n, opErr(agent.CodeRefusedUnowned, "the network for services without internet is not as ServerDock made it")
		}
		return n, nil
	case !errors.Is(err, dockerapi.ErrNotFound):
		return n, h.fail(ctx, agent.OpNetworkApply, err)
	case !create:
		return dockerapi.NetworkInfo{}, nil
	}
	free, err := h.offRange(ctx, app)
	if err != nil {
		return n, err
	}
	n, err = h.Docker.NetworkEnsure(ctx, dockerapi.NetworkSpec{Name: name, Subnet: free.String(), Internal: true,
		Labels: map[string]string{LabelManaged: "1", LabelInstance: h.Instance}})
	if err != nil {
		return n, h.fail(ctx, agent.OpNetworkApply, err)
	}
	return n, nil
}

// internetDisconnect takes the container off the bridge it should not be on, only once it
// is on the other one: it is never left without an address.
func (h *handlers) internetDisconnect(ctx context.Context, info dockerapi.ContainerInfo, noInternet bool) error {
	off := policy.OffNetworkName(h.Instance)
	drop, keep := off, h.network
	if noInternet {
		drop, keep = h.network, off
	}
	// What the container is on now, not what it was on before the connects.
	now, err := h.Docker.ContainerInspect(ctx, info.ID)
	if err != nil {
		return h.fail(ctx, agent.OpNetworkApply, err)
	}
	if _, on := now.Networks[drop]; !on {
		return nil
	}
	if _, on := now.Networks[keep]; !on {
		return opErr(agent.CodeConflict, "the container is not yet on the network it moves to")
	}
	return h.disconnect(ctx, drop, info.ID)
}

// disconnectOld leaves this install's project, own and shared networks that are not wanted.
// Endpoints on any other network are left alone and reported.
func (h *handlers) disconnectOld(ctx context.Context, info dockerapi.ContainerInfo, a NetworkApplyArgs) error {
	now, err := h.Docker.ContainerInspect(ctx, info.ID)
	if err != nil {
		return h.fail(ctx, agent.OpNetworkApply, err)
	}
	for _, name := range slices.Sorted(mapsKeys(now.Networks)) {
		if !h.ourNetworkName(name) || slices.ContainsFunc(a.Networks, func(j NetworkJoin) bool { return j.Name == name }) {
			continue
		}
		if err := h.disconnect(ctx, name, info.ID); err != nil {
			return err
		}
	}
	return nil
}

func (h *handlers) disconnect(ctx context.Context, network, container string) error {
	n, err := h.Docker.NetworkInspect(ctx, network)
	if errors.Is(err, dockerapi.ErrNotFound) {
		// Removed by hand: there is nothing to reach through it, and the endpoint that is
		// left would keep the container from starting.
		if err := h.Docker.NetworkLeave(ctx, network, container); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
			return h.fail(ctx, agent.OpNetworkApply, err)
		}
		return nil
	}
	if err != nil {
		return h.fail(ctx, agent.OpNetworkApply, err)
	}
	if err := h.Docker.NetworkDisconnect(ctx, n.ID, container); err != nil {
		return h.fail(ctx, agent.OpNetworkApply, err)
	}
	return nil
}

// networksOf is what the container is on, for the control plane to judge and show.
func (h *handlers) networksOf(ctx context.Context, id string) (NetworkApplyResult, error) {
	res := NetworkApplyResult{On: []NetworkOn{}}
	info, err := h.Docker.ContainerInspect(ctx, id)
	if err != nil {
		return res, h.fail(ctx, agent.OpNetworkApply, err)
	}
	for _, name := range slices.Sorted(mapsKeys(info.Networks)) {
		if len(res.On) == MaxContainerNetworks+4 {
			break
		}
		on := NetworkOn{Name: agent.CleanText(name, 64), IPv6: info.Networks[name].IPv6}
		n, err := h.Docker.NetworkInspect(ctx, name)
		switch {
		case errors.Is(err, dockerapi.ErrNotFound):
		case err != nil:
			return res, h.fail(ctx, agent.OpNetworkApply, err)
		default:
			on.Internal = n.Internal
			on.Ours = n.Labels[LabelInstance] == h.Instance
		}
		if on.Ours && name == policy.AppNetworkName(h.Instance) && h.appFiltered() {
			on.IPv6 = false
		}
		// The panel is told no names of others' things (--docker-page own).
		if !on.Ours && h.Remote && h.dockerMode() == DockerPageOwn {
			on.Name = OthersNetwork
		}
		res.On = append(res.On, on)
	}
	return res, nil
}

func (h *handlers) networkSweep(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a NetworkSweepArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	nets, err := h.Docker.NetworkSubnets(ctx)
	if err != nil {
		return nil, h.fail(ctx, agent.OpNetworkSweep, err)
	}
	res := NetworkSweepResult{Members: []NetworkMember{}, Filtering: h.filtering(ctx)}
	if !a.Look {
		h.probeMu.Lock()
		h.removeProbes(ctx) // left by a stop
		h.probeMu.Unlock()
	}
	if a.MakeOff {
		app, err := h.Docker.NetworkInspect(ctx, h.network)
		if err != nil {
			return nil, h.fail(ctx, agent.OpNetworkSweep, err)
		}
		if _, err := h.offNetwork(ctx, app, true); err != nil {
			return nil, err
		}
	}
	if a.Room {
		if err := h.room(ctx, a.Avoid, &res); err != nil {
			return nil, err
		}
	}
	all, err := h.Docker.ContainerList(ctx, dockerapi.ListOptions{All: true})
	if err != nil {
		return nil, h.fail(ctx, agent.OpNetworkSweep, err)
	}
	for _, c := range all {
		for name := range c.Networks {
			if _, own := policy.ParseOwnNetworkName(h.Instance, name); !own && name != policy.OffNetworkName(h.Instance) {
				continue
			}
			m := NetworkMember{Network: name}
			if len(c.Names) > 0 {
				m.Container = agent.CleanText(c.Names[0], 128)
			}
			if c.Labels[LabelInstance] != h.Instance && h.Remote && h.dockerMode() == DockerPageOwn {
				m.Container = "a container ServerDock did not make"
			}
			if c.Labels[LabelInstance] == h.Instance {
				m.Service = c.Labels[LabelService]
			}
			if len(res.Members) < MaxSweepMembers {
				res.Members = append(res.Members, m)
			}
		}
	}
	slices.SortFunc(res.Members, func(a, b NetworkMember) int { return cmp.Compare(a.Network+"/"+a.Container, b.Network+"/"+b.Container) })
	sort.Slice(nets, func(i, j int) bool { return nets[i].Name < nets[j].Name })
	for _, n := range nets {
		if a.Look {
			break
		}
		id, ok := policy.ParseOwnNetworkName(h.Instance, n.Name)
		if !ok || slices.Contains(a.Keep, id) || n.Labels[LabelInstance] != h.Instance || n.Labels[LabelManaged] != "1" {
			continue
		}
		err := h.removeOwnNetwork(ctx, n.Name)
		switch {
		case err == nil:
			res.Removed++
		case errors.Is(err, dockerapi.ErrNotFound) || errors.Is(err, dockerapi.ErrConflict) || hasOpCode(err, agent.CodeConflict):
			// Gone, or still used: tried again at the next resync.
		default:
			return nil, h.fail(ctx, agent.OpNetworkSweep, err)
		}
	}
	return res, nil
}

// removeOwnNetwork removes an own or shared network of this install that no container, in
// any state, is on. Never forced.
func (h *handlers) removeOwnNetwork(ctx context.Context, name string) error {
	return h.Docker.NetworkRemoveIf(ctx, name, func(n dockerapi.NetworkInfo) error {
		if n.Labels[LabelManaged] != "1" || n.Labels[LabelInstance] != h.Instance {
			return opErr(agent.CodeRefusedUnowned, "the network is not this install's")
		}
		used, err := h.onNetwork(ctx, name)
		if err != nil {
			return err
		}
		if used {
			return opErr(agent.CodeConflict, "containers are still on the network")
		}
		return nil
	})
}

func hasOpCode(err error, code string) bool {
	var oe *agent.OpError
	return errors.As(err, &oe) && oe.Code == code
}

func mapsKeys(m map[string]dockerapi.ContainerNet) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// ---- the app address of a container without internet ----

// offView returns a function that shows a container which is on the bridge without internet
// instead of the app network at the app address with the same host number, so that the
// control plane's addresses, allocator and checks stay as they are. It reads the two ranges
// once, and only when it meets such a container.
func (h *handlers) offView(ctx context.Context) func(map[string]dockerapi.ContainerNet) {
	off := policy.OffNetworkName(h.Instance)
	var app, offNet netip.Prefix
	loaded := false
	return func(nets map[string]dockerapi.ContainerNet) {
		e, isOff := nets[off]
		if _, on := nets[h.network]; on || !isOff {
			return
		}
		if !loaded {
			loaded = true
			app, offNet = h.rangeOf(ctx, h.network), h.rangeOf(ctx, off)
		}
		tr := func(s string) string {
			a, err := netip.ParseAddr(s)
			if err != nil {
				return ""
			}
			if b, ok := netpolicy.SameHost(a, offNet, app); ok {
				return b.String()
			}
			return ""
		}
		nets[h.network] = dockerapi.ContainerNet{IPAddress: tr(e.IPAddress), ConfiguredIPv4: tr(e.ConfiguredIPv4)}
	}
}

func (h *handlers) appView(ctx context.Context, nets map[string]dockerapi.ContainerNet) {
	h.offView(ctx)(nets)
}

func (h *handlers) rangeOf(ctx context.Context, name string) netip.Prefix {
	n, err := h.Docker.NetworkInspect(ctx, name)
	if err != nil {
		return netip.Prefix{}
	}
	p, _ := netip.ParsePrefix(n.Subnet)
	return p
}

// realAddr is the address to dial for the app address a: the one on the bridge without
// internet when a running container there holds a on paper, else a.
func (h *handlers) realAddr(ctx context.Context, a netip.Addr) netip.Addr {
	offName := policy.OffNetworkName(h.Instance)
	offNet := h.rangeOf(ctx, offName)
	if !offNet.IsValid() {
		return a
	}
	b, ok := netpolicy.SameHost(a, h.rangeOf(ctx, h.network), offNet)
	if !ok {
		return a
	}
	all, err := h.Docker.ContainerList(ctx, dockerapi.ListOptions{Labels: h.labels})
	if err != nil {
		return a
	}
	for _, c := range all {
		if _, onApp := c.Networks[h.network]; !onApp && c.Labels[LabelInstance] == h.Instance && c.Networks[offName].IPAddress == b.String() {
			return b
		}
	}
	return a
}

// DialAddr is the address at which the server itself reaches a container of this install:
// on the app network, or on the bridge without internet. "" when it has none.
func DialAddr(nets map[string]dockerapi.ContainerNet, instance string) string {
	if ip := nets[NetworkName(instance)].IPAddress; ip != "" {
		return ip
	}
	return nets[policy.OffNetworkName(instance)].IPAddress
}

// ---- the control plane's side ----

// OwnNetworkEnsure makes an own or shared network and returns its range.
func (c *Client) OwnNetworkEnsure(ctx context.Context, a OwnNetworkArgs) (ProjectNetworkResult, error) {
	var r ProjectNetworkResult
	if err := c.call(ctx, agent.OpOwnNetworkEnsure, a, &r, nil); err != nil {
		return ProjectNetworkResult{}, err
	}
	p, err := netip.ParsePrefix(r.Subnet)
	if r.ID = agent.CleanText(r.ID, 80); err != nil || r.ID == "" || !p.Addr().Is4() || p.Bits() != netpolicy.ProjectBits || p.Masked() != p {
		return ProjectNetworkResult{}, bad(agent.OpOwnNetworkEnsure, "network")
	}
	return r, nil
}

// NetworkApply runs one phase of a container's networks and returns what it is on.
func (c *Client) NetworkApply(ctx context.Context, a NetworkApplyArgs) (NetworkApplyResult, error) {
	var r NetworkApplyResult
	if err := c.call(ctx, agent.OpNetworkApply, a, &r, nil); err != nil {
		return NetworkApplyResult{}, err
	}
	if len(r.On) > MaxContainerNetworks+4 {
		return NetworkApplyResult{}, bad(agent.OpNetworkApply, "networks")
	}
	for i := range r.On {
		r.On[i].Name = agent.CleanText(r.On[i].Name, 64)
	}
	return r, nil
}

// NetworkSweep removes the own and shared networks that are not in a.Keep and, with
// a.Look, only reports.
func (c *Client) NetworkSweep(ctx context.Context, a NetworkSweepArgs) (NetworkSweepResult, error) {
	var r NetworkSweepResult
	if err := c.call(ctx, agent.OpNetworkSweep, a, &r, nil); err != nil {
		return NetworkSweepResult{}, err
	}
	for i := range r.Members {
		m := &r.Members[i]
		m.Network, m.Container, m.Service = agent.CleanText(m.Network, 64), agent.CleanText(m.Container, 128), agent.CleanText(m.Service, 20)
	}
	return r, nil
}

// NetProbe tests one connection.
func (c *Client) NetProbe(ctx context.Context, a ProbeArgs) (ProbeResult, error) {
	var r ProbeResult
	if err := c.call(ctx, agent.OpNetProbe, a, &r, nil); err != nil {
		return ProbeResult{}, err
	}
	r.Result, r.Network, r.Detail = agent.CleanText(r.Result, 20), agent.CleanText(r.Network, 64), agent.CleanText(r.Detail, 200)
	return r, nil
}
