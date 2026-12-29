package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/probe"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Caller runs one v1 op on the local agent. *hub.Session implements it.
type Caller interface {
	Call(ctx context.Context, op string, args any, onLine func(agent.Line)) (json.RawMessage, error)
}

// ErrBadReply marks a reply that arrived intact (the protocol layer accepted it)
// but does not decode into the op's result type, or holds a value that cannot
// be right (a short container id, an address that is not an address). The agent
// is untrusted: the control plane never uses such a reply.
var ErrBadReply = errors.New("agentops: malformed reply from the agent")

// Client is the typed control-plane side of the local agent ops. Every reply is
// decoded with agent.DecodeArgs (unknown and duplicate keys refused) and its
// text cleaned before it is returned.
type Client struct {
	c Caller
	// buildIdle is how long a build_run may go on after its image was delivered; 0: the
	// default.
	buildIdle time.Duration
}

// NewClient returns a Client over c.
func NewClient(c Caller) *Client { return &Client{c: c} }

// IsCode reports whether err is a failed result with the given protocol code.
func IsCode(err error, code string) bool {
	var oe *agent.OpError
	return errors.As(err, &oe) && oe.Code == code
}

// MsgNetworkMissing is the message of the not_found error an op that needs the app
// network returns when it does not exist (a prune removed it, or someone did).
const MsgNetworkMissing = "the app network does not exist"

// IsNetworkMissing reports whether err is that error: the control plane then
// ensures the network again (deploy.Booter.NetworkGone) instead of failing the
// deploy for a reason that a retry fixes.
func IsNetworkMissing(err error) bool {
	var oe *agent.OpError
	return errors.As(err, &oe) && oe.Code == agent.CodeNotFound && oe.Msg == MsgNetworkMissing
}

// MsgProjectNetworkMissing is the message of the not_found error container_create
// returns when the container is to join a project network that does not exist (the
// agent inspects it first, so the answer never depends on Docker's error text: a
// 404 from a create also means a missing image). The control plane then runs
// project_network_ensure and creates once more.
const MsgProjectNetworkMissing = "the project network does not exist"

// IsProjectNetworkMissing reports whether err is that error.
func IsProjectNetworkMissing(err error) bool {
	var oe *agent.OpError
	return errors.As(err, &oe) && oe.Code == agent.CodeNotFound && oe.Msg == MsgProjectNetworkMissing
}

func bad(op string, why string) error { return fmt.Errorf("%w: %s: %s", ErrBadReply, op, why) }

// call runs op and decodes its result into dst.
func (c *Client) call(ctx context.Context, op string, args, dst any, onLine func(agent.Line)) error {
	if w, ok := args.(interface{ wire() any }); ok {
		args = w.wire() // the only place a Hidden secret is written out
	}
	raw, err := c.c.Call(ctx, op, args, onLine)
	if err != nil {
		return err
	}
	if err := agent.DecodeArgs(raw, dst); err != nil {
		return bad(op, err.Error())
	}
	return nil
}

var (
	fullIDRe  = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{64}$`) })
	stateWord = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z]{0,16}$`) })
)

func okID(id string) bool      { return fullIDRe().MatchString(id) }
func okImageID(id string) bool { return imageIDRe().MatchString(id) }

// okAddr accepts "" or a canonical IPv4 address.
func okAddr(s string) bool {
	if s == "" {
		return true
	}
	a, err := netip.ParseAddr(s)
	return err == nil && a.Is4() && a.String() == s
}

// ImagePull pulls ref and returns the image id (from an inspect the agent made
// after the pull). stall 0 means the agent's default. onProgress (may be nil) is
// called for each forwarded progress line, at most two a second.
func (c *Client) ImagePull(ctx context.Context, ref string, stall time.Duration, onProgress func(PullProgress)) (PullResult, error) {
	return c.ImagePullAuth(ctx, ref, "", false, stall, onProgress)
}

// ImagePullAuth is ImagePull with an X-Registry-Auth value ("" sends none): the
// base64url credential JSON, at most dockerapi.MaxRegistryAuth bytes. The agent
// sends it on this one pull and never returns it; a failed pull's text is cleaned
// by value before it reaches the caller. The caller must not log auth. allowPrivate is
// the registry's own allow_private on the hub: a remote agent refuses a registry on a
// private address without it (the local agent leaves that check to the hub).
func (c *Client) ImagePullAuth(ctx context.Context, ref, auth string, allowPrivate bool, stall time.Duration, onProgress func(PullProgress)) (PullResult, error) {
	if auth != "" && !dockerapi.ValidRegistryAuth(auth) {
		return PullResult{}, errors.New("agentops: invalid registry auth value")
	}
	stallS := 0
	if stall > 0 {
		stallS = int((stall + time.Second - 1) / time.Second) // round up: never 0 for a short stall
	}
	args := PullArgs{Ref: ref, StallS: stallS, Auth: auth, AllowPrivate: allowPrivate}
	var r PullResult
	err := c.call(ctx, agent.OpImagePull, args, &r, func(l agent.Line) {
		if l.T != agent.LineProgress || onProgress == nil {
			return
		}
		var p PullProgress
		if agent.DecodeArgs(l.P, &p) != nil {
			return // a bad progress line is cosmetic: drop it
		}
		p.Status = agent.CleanText(p.Status, agent.MaxDetailText)
		onProgress(p)
	})
	if err != nil {
		return PullResult{}, err
	}
	if !okImageID(r.ImageID) {
		return PullResult{}, bad(agent.OpImagePull, "image id")
	}
	r.RepoDigest = agent.CleanText(r.RepoDigest, 256)
	return r, nil
}

// ImageInspect inspects an image by reference or, with byID, by id.
func (c *Client) ImageInspect(ctx context.Context, refOrID string, byID bool) (ImageInfo, error) {
	args := ImageInspectArgs{Ref: refOrID}
	if byID {
		args = ImageInspectArgs{ImageID: refOrID}
	}
	var r ImageInfo
	if err := c.call(ctx, agent.OpImageInspect, args, &r, nil); err != nil {
		return ImageInfo{}, err
	}
	if !okImageID(r.ID) || len(r.RepoDigests) > maxRepoDigests || len(r.ExposedPorts) > maxImageLists ||
		len(r.Volumes) > maxImageLists || len(r.ReservedLabelKeys) > maxReserved {
		return ImageInfo{}, bad(agent.OpImageInspect, "image info")
	}
	r.RepoDigests = cleanAll(r.RepoDigests, 256)
	r.ExposedPorts = cleanAll(r.ExposedPorts, 256)
	r.Volumes = cleanAll(r.Volumes, 256)
	r.ReservedLabelKeys = cleanAll(r.ReservedLabelKeys, 256)
	r.Version = agent.CleanText(r.Version, 64)
	r.Arch = agent.CleanText(r.Arch, 16)
	if len(r.Engines) > 8 {
		return ImageInfo{}, bad(agent.OpImageInspect, "image info")
	}
	for k, v := range r.Engines {
		r.Engines[k] = agent.CleanText(v, 32)
	}
	return r, nil
}

func cleanAll(in []string, max int) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = agent.CleanText(s, max)
	}
	return out
}

// ContainerCreate creates a container. spec must carry the five caller labels
// only: the agent adds serverdock.instance itself and refuses a request that
// carries it.
func (c *Client) ContainerCreate(ctx context.Context, name string, spec dockerapi.CreateSpec, ip, imageID string) (CreateResult, error) {
	var r CreateResult
	if err := c.call(ctx, agent.OpContainerCreate, CreateArgs{Name: name, Spec: spec, IP: ip, ImageID: imageID}, &r, nil); err != nil {
		return CreateResult{}, err
	}
	if !okID(r.ID) {
		return CreateResult{}, bad(agent.OpContainerCreate, "container id")
	}
	return r, nil
}

func (c *Client) idOp(ctx context.Context, op, id string, args any) error {
	if !okID(id) {
		return errors.New("agentops: id must be a full 64-character hex container id")
	}
	var r Empty
	return c.call(ctx, op, args, &r, nil)
}

// ContainerStart starts a container (already running is success).
func (c *Client) ContainerStart(ctx context.Context, id string) error {
	return c.idOp(ctx, agent.OpContainerStart, id, IDArgs{ID: id})
}

// ContainerRestart restarts a container with a stop grace of grace seconds.
func (c *Client) ContainerRestart(ctx context.Context, id string, grace int) error {
	return c.idOp(ctx, agent.OpContainerRestart, id, GraceArgs{ID: id, Grace: grace})
}

// ContainerStop stops a container with a grace of grace seconds.
func (c *Client) ContainerStop(ctx context.Context, id string, grace int) error {
	return c.idOp(ctx, agent.OpContainerStop, id, GraceArgs{ID: id, Grace: grace})
}

// ContainerRemove removes a stopped container and its anonymous volumes.
func (c *Client) ContainerRemove(ctx context.Context, id string) error {
	return c.idOp(ctx, agent.OpContainerRemove, id, IDArgs{ID: id})
}

// ContainerInspect inspects a container by full id.
func (c *Client) ContainerInspect(ctx context.Context, id string) (ContainerState, error) {
	if !okID(id) {
		return ContainerState{}, errors.New("agentops: id must be a full 64-character hex container id")
	}
	var r ContainerState
	if err := c.call(ctx, agent.OpContainerInspect, InspectArgs{ID: id, Volumes: c.ReportsVolumes()}, &r, nil); err != nil {
		return ContainerState{}, err
	}
	if r.ID != id || !stateWord().MatchString(r.State) || !okAddr(r.IP) || !okAddr(r.ConfiguredIP) ||
		(r.ImageID != "" && !okImageID(r.ImageID)) || len(r.Labels) > 16 {
		return ContainerState{}, bad(agent.OpContainerInspect, "container state")
	}
	r.Labels = cleanLabels(r.Labels)
	r.StartedAt = agent.CleanText(r.StartedAt, 40)
	if len(r.Name) > maxContainerName || !containerName().MatchString(r.Name) {
		r.Name = "" // checked again here: a name that is not ours is dropped
	}
	return r, nil
}

func cleanLabels(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[agent.CleanText(k, 64)] = agent.CleanText(v, 256)
	}
	return out
}

// ReportsVolumes is true for an enrolled server whose agent says which volumes a container
// mounts.
func (c *Client) ReportsVolumes() bool {
	w, ok := c.c.(interface{ WantsVolumes() bool })
	return ok && w.WantsVolumes()
}

// ContainerList lists this install's containers in every state.
func (c *Client) ContainerList(ctx context.Context) (ListResult, error) {
	var r ListResult
	if err := c.call(ctx, agent.OpContainerList, nil, &r, nil); err != nil {
		return ListResult{}, err
	}
	if len(r.Containers) > MaxList {
		return ListResult{}, bad(agent.OpContainerList, "too many entries") // never a partial list
	}
	for i := range r.Containers {
		e := &r.Containers[i]
		if !okID(e.ID) || !okAddr(e.IP) || !okAddr(e.ConfiguredIP) || (e.ImageID != "" && !okImageID(e.ImageID)) {
			return ListResult{}, bad(agent.OpContainerList, "container entry")
		}
		e.Name = agent.CleanText(e.Name, 128)
		e.State = agent.CleanText(e.State, 16)
		e.Labels = ListedLabels{
			Project: agent.CleanText(e.Labels.Project, 64), Service: agent.CleanText(e.Labels.Service, 64),
			Deploy: agent.CleanText(e.Labels.Deploy, 64), Attempt: agent.CleanText(e.Labels.Attempt, 64),
		}
	}
	return r, nil
}

// ContainerPorts lists every container that publishes a host port.
func (c *Client) ContainerPorts(ctx context.Context) (PortsResult, error) {
	var r PortsResult
	if err := c.call(ctx, agent.OpContainerPorts, nil, &r, nil); err != nil {
		return PortsResult{}, err
	}
	if len(r.Containers) > MaxList {
		return PortsResult{}, bad(agent.OpContainerPorts, "too many entries")
	}
	for i := range r.Containers {
		e := &r.Containers[i]
		if len(e.Ports) > MaxPortsEach || (e.PortsTruncated && len(e.Ports) == 0) {
			return PortsResult{}, bad(agent.OpContainerPorts, "too many ports")
		}
		e.Name = agent.CleanText(e.Name, MaxNameText)
		for j := range e.Ports {
			p := &e.Ports[j]
			p.HostIP, p.Proto = agent.CleanText(p.HostIP, 45), agent.CleanText(p.Proto, 8)
		}
	}
	return r, nil
}

// NetworkEnsure creates the app network if it is missing (idempotent).
func (c *Client) NetworkEnsure(ctx context.Context, name, subnet string) (NetworkResult, error) {
	var r NetworkResult
	if err := c.call(ctx, agent.OpNetworkEnsure, NetworkArgs{Name: name, Subnet: subnet}, &r, nil); err != nil {
		return NetworkResult{}, err
	}
	if !okAddr(r.Gateway) || r.Gateway == "" {
		return NetworkResult{}, bad(agent.OpNetworkEnsure, "gateway")
	}
	if _, err := netip.ParsePrefix(r.Subnet); err != nil {
		return NetworkResult{}, bad(agent.OpNetworkEnsure, "subnet")
	}
	// An empty request on an enrolled server means "the agent picks" (plan 0031 D2): any
	// valid subnet is the answer. Otherwise it must be the one asked for.
	if subnet != "" && r.Subnet != subnet {
		return NetworkResult{}, bad(agent.OpNetworkEnsure, "subnet is not the one asked for")
	}
	r.ID = agent.CleanText(r.ID, 80)
	return r, nil
}

// NetworkInspect returns the addresses in use on the app network.
func (c *Client) NetworkInspect(ctx context.Context) (UsedAddrs, error) {
	var r UsedAddrs
	if err := c.call(ctx, agent.OpNetworkInspect, nil, &r, nil); err != nil {
		return UsedAddrs{}, err
	}
	if len(r.Used) > MaxUsedAddrs || r.Gateway == "" || !okAddr(r.Gateway) {
		return UsedAddrs{}, bad(agent.OpNetworkInspect, "addresses")
	}
	for _, a := range r.Used {
		if a == "" || !okAddr(a) {
			return UsedAddrs{}, bad(agent.OpNetworkInspect, "address")
		}
	}
	if _, err := netip.ParsePrefix(r.Subnet); err != nil {
		return UsedAddrs{}, bad(agent.OpNetworkInspect, "subnet")
	}
	if r.IPRange != "" {
		if _, err := netip.ParsePrefix(r.IPRange); err != nil {
			return UsedAddrs{}, bad(agent.OpNetworkInspect, "ip range")
		}
	}
	return r, nil
}

// HealthCheck probes target (ip:port) once. A failed probe is a result with
// OK false, not an error; an error means the op itself failed or was refused.
func (c *Client) HealthCheck(ctx context.Context, a HealthArgs) (HealthResult, error) {
	var r HealthResult
	if err := c.call(ctx, agent.OpHealthCheck, a, &r, nil); err != nil {
		return HealthResult{}, err
	}
	if r.Status < 0 || r.Status > 999 || r.MS < 0 {
		return HealthResult{}, bad(agent.OpHealthCheck, "result")
	}
	r.Err = agent.CleanText(r.Err, 128)
	return r, nil
}

// ProbeRun asks at most probe.MaxChecks addresses once (probe_run, plan 0063). The answer
// is checked: one result for each check, in order, with a known reason.
func (c *Client) ProbeRun(ctx context.Context, checks []probe.Request) ([]probe.Result, error) {
	var r ProbeResults
	if err := c.call(ctx, agent.OpProbeRun, ProbeArgs{Checks: checks}, &r, nil); err != nil {
		return nil, err
	}
	if len(r.Results) != len(checks) {
		return nil, bad(agent.OpProbeRun, "result")
	}
	for i, x := range r.Results {
		if x.ID != checks[i].ID || !probe.KnownReason(x.Reason) || x.OK != (x.Reason == "") || x.MS < 0 || x.MS > 600_000 || x.Status < 0 || x.Status > 999 {
			return nil, bad(agent.OpProbeRun, "result")
		}
	}
	return r.Results, nil
}

// AppPassword replaces the published password of one app (app_password).
func (c *Client) AppPassword(ctx context.Context, a AppPasswordArgs) (AppPasswordResult, error) {
	var r AppPasswordResult
	if err := c.call(ctx, agent.OpAppPassword, a, &r, nil); err != nil {
		return AppPasswordResult{}, err
	}
	if r.State != PasswordOurs && r.State != PasswordOther && r.State != PasswordUnclear {
		return AppPasswordResult{}, bad(agent.OpAppPassword, "result")
	}
	r.Err = agent.CleanText(r.Err, 128)
	return r, nil
}

// Events streams this install's container events to fn until ctx ends, the
// stream ends (nil: the caller resyncs and reconnects) or fn returns an error
// (which stops the stream and is returned). onReady (may be nil) is called once
// when Docker's stream is open, so a caller can list state without missing an
// event. A line that does not decode, or
// whose id is not a full id, is skipped.
func (c *Client) Events(ctx context.Context, onReady func(), fn func(Event) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var fnErr error
	var r Empty
	ready := false
	err := c.call(ctx, agent.OpEvents, nil, &r, func(l agent.Line) {
		if l.T == agent.LineProgress && !ready {
			ready = true // Docker's stream is open: nothing after this is missed
			if onReady != nil {
				onReady()
			}
			return
		}
		if l.T != agent.LineEvent || fnErr != nil {
			return
		}
		var e Event
		if agent.DecodeArgs(l.E, &e) != nil || !okID(e.ID) {
			return
		}
		e.Action, e.Service = agent.CleanText(e.Action, 64), agent.CleanText(e.Service, 64)
		e.Deploy, e.ExitCode = agent.CleanText(e.Deploy, 64), agent.CleanText(e.ExitCode, 16)
		if fnErr = fn(e); fnErr != nil {
			cancel()
		}
	})
	if fnErr != nil {
		return fnErr
	}
	return err
}

// PortsApply makes forwards the complete set of public ports.
func (c *Client) PortsApply(ctx context.Context, forwards []PortForward, retry bool) ([]PortStatus, error) {
	var r PortsApplyResult
	if err := c.call(ctx, agent.OpPortsApply, PortsApplyArgs{Forwards: forwards, Retry: retry}, &r, nil); err != nil {
		return nil, err
	}
	if len(r.Ports) != len(forwards) {
		return nil, bad(agent.OpPortsApply, "result")
	}
	for i, p := range r.Ports {
		if p.Proto != forwards[i].Proto || p.Port != forwards[i].Port {
			return nil, bad(agent.OpPortsApply, "port")
		}
		r.Ports[i].Error = agent.CleanText(p.Error, 200)
	}
	return r.Ports, nil
}

// PortsRead is the state and activity of the public ports.
func (c *Client) PortsRead(ctx context.Context) ([]PortTrace, error) {
	var r PortsReadResult
	if err := c.call(ctx, agent.OpPortsRead, struct{}{}, &r, nil); err != nil {
		return nil, err
	}
	if len(r.Ports) > MaxPortForwards {
		return nil, bad(agent.OpPortsRead, "result")
	}
	for i := range r.Ports {
		r.Ports[i].Error = agent.CleanText(r.Ports[i].Error, 200)
	}
	return r.Ports, nil
}

// ProxyApply makes routes the complete set of app routes. The result's
// FailedPorts are ports the agent could not bind; every other route is live.
// An error means the routes were not applied (the previous ones keep running).
// retryFailed asks the agent to try the failed ports again (and so to load); a
// change that keeps the set of ports never reloads without it.
func (c *Client) ProxyApply(ctx context.Context, routes []Route, retryFailed bool) (ApplyResult, error) {
	return c.ProxyApplyArgs(ctx, ApplyArgs{Routes: routes, RetryFailed: retryFailed})
}

// ProxyApplyArgs is ProxyApply with the domain part (plan 0006 D13): the complete
// desired state in one call.
func (c *Client) ProxyApplyArgs(ctx context.Context, a ApplyArgs) (ApplyResult, error) {
	routes := a.Routes
	var r ApplyResult
	if err := c.call(ctx, agent.OpProxyApply, a, &r, nil); err != nil {
		return ApplyResult{}, err
	}
	sent := map[int]bool{}
	for _, rt := range routes {
		sent[rt.Port] = true
	}
	if !r.Applied || len(r.FailedPorts) > len(routes) {
		return ApplyResult{}, bad(agent.OpProxyApply, "result")
	}
	seen := map[int]bool{}
	for _, p := range r.FailedPorts {
		if !sent[p] || seen[p] { // only a port we asked for, once
			return ApplyResult{}, bad(agent.OpProxyApply, "failed port")
		}
		seen[p] = true
	}
	r.ConfigError = agent.CleanText(r.ConfigError, 200)
	if r.Loads < 0 || r.Loads > 1000 {
		return ApplyResult{}, bad(agent.OpProxyApply, "loads")
	}
	return r, nil
}

// VolumeEnsure makes sure a service's named volume exists (idempotent). name is
// VolumeName(install id, service, short name). An existing volume that is not
// this service's ServerDock volume, or has another driver or any option, is
// refused (refused_unowned).
func (c *Client) VolumeEnsure(ctx context.Context, name string, service int64) (VolumeResult, error) {
	var r VolumeResult
	if err := c.call(ctx, agent.OpVolumeEnsure, VolumeArgs{Name: name, Service: service}, &r, nil); err != nil {
		return VolumeResult{}, err
	}
	if r.Name != name {
		return VolumeResult{}, bad(agent.OpVolumeEnsure, "volume name")
	}
	return r, nil
}

// VolumeMustExist checks that the volume is there and is this service's; it never creates it
// (plan 0042: a switch, an undo, a backup and a deploy with a hidden volume part).
func (c *Client) VolumeMustExist(ctx context.Context, name string, service int64) error {
	var r VolumeResult
	if err := c.call(ctx, agent.OpVolumeEnsure, VolumeArgs{Name: name, Service: service, MustExist: true}, &r, nil); err != nil {
		return err
	}
	if r.Name != name || r.Created {
		return bad(agent.OpVolumeEnsure, "volume")
	}
	return nil
}

// VolumeCreateNew creates a volume whose name must not exist yet (plan 0042: a restore or a
// convert fills only a volume it made).
func (c *Client) VolumeCreateNew(ctx context.Context, name string, service int64) error {
	var r VolumeResult
	if err := c.call(ctx, agent.OpVolumeEnsure, VolumeArgs{Name: name, Service: service, MustBeNew: true}, &r, nil); err != nil {
		return err
	}
	if r.Name != name || !r.Created {
		return bad(agent.OpVolumeEnsure, "volume")
	}
	return nil
}

// VolumeRemove removes a service's volume without force. A volume in use is a
// conflict error; a volume that is missing is not_found.
func (c *Client) VolumeRemove(ctx context.Context, name string, service int64) error {
	var r Empty
	return c.call(ctx, agent.OpVolumeRemove, VolumeArgs{Name: name, Service: service}, &r, nil)
}

// ProjectNetworkEnsure makes sure a project's internal network exists with the
// given /25 (idempotent). name is ProjectNetworkName(install id, project).
func (c *Client) ProjectNetworkEnsure(ctx context.Context, name, subnet string, project int64) (ProjectNetworkResult, error) {
	var r ProjectNetworkResult
	if err := c.call(ctx, agent.OpProjectNetworkEnsure, ProjectNetworkArgs{Name: name, Subnet: subnet, Project: project}, &r, nil); err != nil {
		return ProjectNetworkResult{}, err
	}
	r.ID = agent.CleanText(r.ID, 80)
	if r.ID == "" {
		return ProjectNetworkResult{}, bad(agent.OpProjectNetworkEnsure, "network id")
	}
	return r, nil
}

// NetworkRemove removes a project network without force. It is refused while
// any container of the project exists, in any state (conflict), or while
// endpoints are connected (conflict); a missing network is not_found.
func (c *Client) NetworkRemove(ctx context.Context, name string) error {
	var r Empty
	return c.call(ctx, agent.OpNetworkRemove, NetworkRemoveArgs{Name: name}, &r, nil)
}

// CertPut stores an uploaded certificate for host in the proxy's map (plan 0006
// D13). The key is sent once, in this request; the agent re-checks structure and
// safety and returns the SHA-256 of the leaf, which must be the one the control
// plane validated. A refusal (CodeInvalid) sets cert_put_refused at the caller.
func (c *Client) CertPut(ctx context.Context, host, chainPEM, keyPEM string) (string, error) {
	var r CertPutResult
	if err := c.call(ctx, agent.OpTLSCertPut, CertPutArgs{Host: host, ChainPEM: chainPEM, KeyPEM: keyPEM}, &r, nil); err != nil {
		return "", err
	}
	if len(r.SHA256) != 64 || !isLowerHex(r.SHA256) {
		return "", bad(agent.OpTLSCertPut, "sha256")
	}
	return r.SHA256, nil
}

// CertDrop removes host's uploaded certificate from the proxy's map.
func (c *Client) CertDrop(ctx context.Context, host string) error {
	var r Empty
	return c.call(ctx, agent.OpTLSCertDrop, CertDropArgs{Host: host}, &r, nil)
}

// CertList is the uploaded names the proxy holds, with the SHA-256 of each leaf (the
// boot comparison).
func (c *Client) CertList(ctx context.Context) ([]CertListed, error) {
	var r CertListResult
	if err := c.call(ctx, agent.OpTLSCertList, Empty{}, &r, nil); err != nil {
		return nil, err
	}
	if len(r.Certs) > MaxDomains {
		return nil, bad(agent.OpTLSCertList, "too many certificates")
	}
	for _, e := range r.Certs {
		if len(e.SHA256) != 64 || !isLowerHex(e.SHA256) {
			return nil, bad(agent.OpTLSCertList, "sha256")
		}
	}
	return r.Certs, nil
}

// CertStatus reads the certificate state of hosts (at most MaxDomains).
func (c *Client) CertStatus(ctx context.Context, hostNames []string) ([]HostCertStatus, error) {
	return c.certStatus(ctx, CertStatusArgs{Hosts: hostNames})
}

// CertStatusFailures is CertStatus with each name's last failure. Only for an agent with
// agent.CapDNS01.
func (c *Client) CertStatusFailures(ctx context.Context, hostNames []string) ([]HostCertStatus, error) {
	return c.certStatus(ctx, CertStatusArgs{Hosts: hostNames, Failures: true})
}

func (c *Client) certStatus(ctx context.Context, args CertStatusArgs) ([]HostCertStatus, error) {
	hostNames := args.Hosts
	var r CertStatusResult
	if err := c.call(ctx, agent.OpCertStatus, args, &r, nil); err != nil {
		return nil, err
	}
	asked := map[string]bool{}
	for _, h := range hostNames {
		asked[h] = true
	}
	if len(r.Hosts) > len(hostNames) {
		return nil, bad(agent.OpCertStatus, "hosts")
	}
	for i := range r.Hosts {
		e := &r.Hosts[i]
		if !asked[e.Host] || (e.Source != proxyspec.SourceUpload && e.Source != proxyspec.SourceManaged && e.Source != proxyspec.SourceNone) {
			return nil, bad(agent.OpCertStatus, "host")
		}
		e.Issuer = agent.CleanText(e.Issuer, 128)
		e.CoveredBy, e.FailCode, e.FailedAt = agent.CleanText(e.CoveredBy, 253), agent.CleanText(e.FailCode, 32), agent.CleanText(e.FailedAt, 40)
	}
	return r.Hosts, nil
}

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// DNS01Next asks an enrolled agent for the next DNS-01 record (plan 0041). Only the answer's
// shape is checked here; whether the server may have that record is the hub's own check.
func (c *Client) DNS01Next(ctx context.Context, args DNS01NextArgs) (proxyspec.DNS01Request, error) {
	var r proxyspec.DNS01Request
	if err := c.call(ctx, agent.OpDNS01Next, args, &r, nil); err != nil {
		return proxyspec.DNS01Request{}, err
	}
	if r == (proxyspec.DNS01Request{}) {
		return r, nil
	}
	if r.ID <= 0 || (r.Op != proxyspec.DNS01Present && r.Op != proxyspec.DNS01Cleanup) || len(r.Name) > 253 ||
		!isDNS01Name(r.Name) || !isDNS01Value(r.Value) {
		return proxyspec.DNS01Request{}, bad(agent.OpDNS01Next, "request")
	}
	return r, nil
}

// isDNS01Name reports whether s is a challenge record's name: _acme-challenge. and then the
// characters of a lowercase host name.
func isDNS01Name(s string) bool {
	rest, ok := strings.CutPrefix(s, "_acme-challenge.")
	if !ok || rest == "" {
		return false
	}
	for i := 0; i < len(rest); i++ {
		if c := rest[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

// isDNS01Value reports whether s is 43 base64url characters: a SHA-256, unpadded.
func isDNS01Value(s string) bool {
	if len(s) != 43 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// TunnelApply sends the wanted tunnel of an enrolled server (nil: none).
func (c *Client) TunnelApply(ctx context.Context, wanted *TunnelWanted) error {
	return c.call(ctx, agent.OpTunnelApply, TunnelApplyArgs{Wanted: wanted}, &Empty{}, nil)
}

// TunnelStatus asks an enrolled server how its tunnel is.
func (c *Client) TunnelStatus(ctx context.Context) (TunnelStatusResult, error) {
	var r TunnelStatusResult
	if err := c.call(ctx, agent.OpTunnelStatus, Empty{}, &r, nil); err != nil {
		return TunnelStatusResult{}, err
	}
	if r.State != TunnelConnected && r.State != TunnelStarting && r.State != TunnelNotConnected {
		return TunnelStatusResult{}, bad(agent.OpTunnelStatus, "state")
	}
	r.Reason, r.Version = agent.CleanText(r.Reason, 200), agent.CleanText(r.Version, 32)
	return r, nil
}

// ServerInfo asks an enrolled agent for its facts (plan 0031 D2): strictly decoded, every
// field range-checked, text cleaned. raw is the result as received (at most 4 KiB), for the
// registry to keep. An agent older than M10b answers "unknown op": IsTooOld reports that.
func (c *Client) ServerInfo(ctx context.Context) (info agent.ServerInfoResult, raw json.RawMessage, err error) {
	raw, err = c.c.Call(ctx, agent.OpServerInfo, nil, nil)
	if err != nil {
		return agent.ServerInfoResult{}, nil, err
	}
	info, err = agent.DecodeServerInfo(raw)
	if args := (agent.ServerInfoArgs{IPv6: info.HasCap(agent.CapIPv6), DockerID: info.HasCap(agent.CapDockerID), DiskSize: info.HasCap(agent.CapImage), Builder: info.HasCap(agent.CapBuild)}); err == nil && args != (agent.ServerInfoArgs{}) {
		// Asked again: only an agent that listed the capability knows the argument.
		if raw, err = c.c.Call(ctx, agent.OpServerInfo, args, nil); err != nil {
			return agent.ServerInfoResult{}, nil, err
		}
		info, err = agent.DecodeServerInfo(raw)
	}
	if err != nil {
		return agent.ServerInfoResult{}, nil, bad(agent.OpServerInfo, err.Error())
	}
	return info, raw, nil
}

// IsTooOld reports whether err means the agent does not know server_info: an agent older than
// M10b answers "invalid: unknown op", and a v0 agent (logs only) never negotiated v1.
func IsTooOld(err error) bool {
	var oe *agent.OpError
	if errors.As(err, &oe) {
		return oe.Code == agent.CodeInvalid && strings.Contains(oe.Msg, "unknown op")
	}
	return false
}

// AgentUpgrade asks the agent to upgrade itself to version (plan 0032 D5). The request holds the
// version and nothing else: where the program comes from is the agent's own record. The agent has
// verified and swapped the program when this returns accepted; its session then ends.
func (c *Client) AgentUpgrade(ctx context.Context, version string) (agent.UpgradeResult, error) {
	raw, err := c.c.Call(ctx, agent.OpAgentUpgrade, agent.UpgradeArgs{Version: version}, nil)
	if err != nil {
		return agent.UpgradeResult{}, err
	}
	var r agent.UpgradeResult
	if err := agent.DecodeArgs(raw, &r); err != nil {
		return agent.UpgradeResult{}, bad(agent.OpAgentUpgrade, err.Error())
	}
	r.From, r.To = agent.CleanText(r.From, agent.MaxAgentVersion), agent.CleanText(r.To, agent.MaxAgentVersion)
	return r, nil
}
