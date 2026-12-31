package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// BuildKit is what a builder server's agent does with its *build.Builder.
type BuildKit interface {
	Run(ctx context.Context, req build.Request, log *build.LogBuffer, onStage func(string)) (build.Result, error)
	ReadRepoFile(ctx context.Context, req build.Request, path string, log *build.LogBuffer) (data []byte, found bool, err error)
	Sweep(ctx context.Context)
	Remove(ctx context.Context) error
}

// Deps is what the agent-side handlers need. Docker, Instance and CheckCreate
// are required: there is no default policy, and a nil CheckCreate is refused at
// construction rather than treated as "allow".
type Deps struct {
	// ProbeBinary is the program the connection test mounts (plan 0053 D6); "" means this one.
	ProbeBinary string
	// DiskFree reads the free space and size of the disks image_in fills (nil: the real one).
	// Tests set it, so that they do not depend on how full the machine's disk is.
	DiskFree  build.DiskFree
	imageWait time.Duration // tests
	Docker    *dockerapi.Client
	// Instance is this install's id (lowercase hex). The agent sets
	// serverdock.instance to it itself and derives the app network's name from
	// it; the caller never names either.
	Instance string
	// CheckCreate runs on the exact bytes sent to Docker for container_create.
	CheckCreate CheckCreateFunc
	// CheckTask is CheckCreate for task_start (policy.CheckTaskAgent, also when nil: there is
	// nothing to choose, and no value turns the check off).
	CheckTask CheckCreateFunc
	// AllowLoopbackRegistry is --allow-loopback-registry: image_pull may use a
	// registry on this machine. Link-local and metadata registries are refused
	// whatever it says.
	AllowLoopbackRegistry bool
	// Proxy applies app routes (proxy_apply). Nil when the embedded proxy is off:
	// the op then fails with "the proxy is not running".
	Proxy RouteApplier
	// ReservedPorts are ServerDock's own listen ports besides --listen and
	// --https-listen (the proxy knows those two): today --agent-listen's. An app
	// route may not use them.
	ReservedPorts []int
	// Data is the data folder, for what the server's own agent keeps there (plan 0043: the
	// published static sites and the ports CA). Empty on an enrolled server.
	Data string
	// AppIPv6 is --app-ipv6=on (plan 0043, E).
	AppIPv6 bool
	// OnIPv6, on the panel's own server, gets the app network's IPv6 state whenever it was
	// looked at; nil means none. It must not block or call back.
	OnIPv6 func(*agent.IPv6Status)
	// DatabaseAccess says whether a database of this server may be reached from outside
	// (plan 0043, D); the server's own agent only.
	DatabaseAccess func(context.Context) (bool, error)
	// AdoptFolder judges a host path that an adoption reads (policy.BindRules.Copyable). Set
	// only for this server's own agent; nil: none of the ops of plan 0044, D, that change
	// something.
	AdoptFolder func(string) (string, error)
	// DatabaseCA returns the certificate of the database CA, nil before there is one;
	// the server's own agent only.
	DatabaseCA func() ([]byte, error)
	// Forwarder opens the public ports (plan 0043, D); the server's own agent only.
	Forwarder Forwarder
	// ProjectPool is the range project networks are made from: its addresses may never
	// use a public port.
	ProjectPool netip.Prefix
	// AppSubnet returns the recorded app subnet (meta.app_subnet), or "" while
	// none is recorded. proxy_apply calls it on every request that carries an
	// upstream and checks the upstreams against it, with no Docker call. It must
	// read the record each time (no cache, no timer): the subnet is recorded
	// lazily, after the agent starts. Nil means none is recorded.
	AppSubnet func(ctx context.Context) (string, error)
	// CheckBindSource judges the resolved real path of a bind mount's source (the
	// bind roots and the denied set, plan 0005 step 4). The agent calls it, after
	// EvalSymlinks, right before it creates a container. Nil means bind mounts are
	// off: a create with a bind mount is refused.
	CheckBindSource func(resolved string) error
	// BindCheck, if set, takes the place of CheckBindSource: it is called ONCE for
	// each create that has a bind mount and returns the check for that create, so
	// whatever the rules need from Docker (the data root) is read once per create
	// and not once per mount. A nil result refuses every bind source.
	BindCheck func() func(resolved string) error
	// S3Dial returns the dialer the backup ops reach an S3 target with (plan 0008):
	// netpolicy-checked, with private addresses only when allowPrivate. Nil means
	// backups are off on this agent: the backup ops are refused.
	S3Dial func(allowPrivate bool) stream.DialFunc
	// OpenTarget opens any backup target (plan 0042): the server gives it, the slim agent
	// has none.
	OpenTarget func(TargetArgs) (stream.Target, error)
	// Log receives internal errors that are not sent to the control plane.
	Log *slog.Logger
	// Remote turns on the remote-only rules (plan 0031 D2, D3): the agent serves an
	// enrolled server and assumes the hub may be compromised. See remote.go.
	Remote bool
	// Version is this binary's version, reported by server_info.
	Version string
	// ProxyFacts says whether the edge proxy runs and its listen addresses
	// (server_info). The zero value is off.
	ProxyFacts ProxyFacts
	// ProxyState reports whether the last applied route list was saved to
	// DATA/proxy-state.json and why not (server_info). Nil means "saved".
	ProxyState func() (saved bool, reason string)
	// ProxyStore, if set, saves the state of each successful proxy_apply (plan 0031 D7) and
	// puts saved and save_reason in the result. ProxyState defaults to its Status.
	ProxyStore *ProxyStateStore
	// PulledFile is where a remote agent keeps the ids of the images it pulled (mode 0600, the
	// last 256). Empty: they are kept in memory only.
	PulledFile string

	// Builder is this enrolled server's own BuildKit (plan 0045). It builds only while the
	// console said `builder on`. Nil: build_run is not served and no build/1 is listed.
	Builder    BuildKit
	buildAlive time.Duration // tests; 0: the package's
	buildEnded func()        // tests: after build_run's last frame

	// Upgrade is the agent's own upgrade (plan 0032 D5): set only for an enrolled agent that
	// serverdock installed. Nil: agent_upgrade is not served and server_info lists no upgrade/1.
	Upgrade Upgrader

	// Identity makes the key and installs the certificate of a renewal (plan 0033): set only for
	// an enrolled remote agent. Nil: identity_csr and identity_install are not served and
	// server_info lists no identity/1.
	Identity IdentityRenewer

	// Tunnel runs this server's tunnel (plan 0041). Nil: the tunnel ops are not served, a
	// tunnel name is refused and server_info lists no tunnel/1.
	Tunnel TunnelRunner

	// Guard is the protection of this server's apps (plan 0040). Nil: its ops are not served
	// and server_info lists no guard/1.
	Guard Guard

	// SiteCerts keeps the keys of certificates made here (plan 0046 D). Nil: its ops are not
	// served and an enrolled proxy takes no uploaded certificate.
	SiteCerts SiteCerts
	// DockerPage is --docker-page of an enrolled agent (plan 0046 C): DockerPageOwn (also ""),
	// DockerPageView or DockerPageClean.
	DockerPage string

	// PanelOps adds the ops only the panel's own agent serves: the server passes the function
	// PanelOps, the agent nothing. A function, not a flag, so that the slim agent's linker
	// drops their code. Never used with Remote.
	PanelOps func(*handlers, map[string]agent.Handler)

	// Test hooks (zero in production).
	freeBytes  func(path string) (uint64, error)
	freeInodes func(path string) (uint64, bool)

	diskEvery     time.Duration // how often a restore test's load looks at the free space (0: restoreTestDiskEvery)
	progressEvery time.Duration
	lookup        func(ctx context.Context, host string) ([]netip.Addr, error)
	dial          func(ctx context.Context, network, addr string) (net.Conn, error)
	// addrs are this server's addresses (tests change it).
	addrs func() ([]netip.Addr, error)
	// pulledSeed is the image ids a test says were pulled.
	pulledSeed []string
}

var instanceRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{16,64}$`) })

// NetworkName is the app network's name for an install id.
func NetworkName(instance string) string { return "serverdock-" + instance[:8] }

// containerName is the name every container ServerDock creates carries:
// sd-<project>-<service>-d<deploy id>-a<attempt>, and -i<k> (2 to 20) for the further
// containers of a deploy with several (plan 0043).
// Project and service segments start with a letter, never end in "-" and never
// contain "--". The deploy and attempt must equal the labels (checked in create).
var containerName = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^sd-([a-z][a-z0-9]*(?:-[a-z0-9]+)*)-([a-z][a-z0-9]*(?:-[a-z0-9]+)*)-d([0-9]{1,18})-a([0-9]{1,9})(?:-i(?:[2-9]|1[0-9]|20))?$`)
})

// maxContainerName is 3 + 30 + 1 + 30 + 1 + 19 + 1 + 10 + 4 plus some slack.
const maxContainerName = 100

var imageIDRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^sha256:[0-9a-f]{64}$`) })

// defaultProgressEvery is the minimum gap between forwarded pull progress
// lines: two a second.
const defaultProgressEvery = 500 * time.Millisecond

type handlers struct {
	Deps
	network string
	labels  []string // the label filter that selects this install's containers
	// pulled is the image ids a remote agent pulled (nil on a local one).
	pulled *pulledSet
	// own is the pulled images that were not there before (plan 0046 C).
	own *pulledSet
	// acmeExtra is the test hook's one extra ACME directory (plan 0036 D2); "" in a shipped build.
	acmeExtra string
	// applyMu serialises proxy_apply from the proxy's load to the saved file.
	applyMu sync.Mutex
	// netMu makes choosing a network's range and creating the network one step on an enrolled server.
	netMu sync.Mutex
	// probeMu lets one connection test run at a time.
	probeMu sync.Mutex
	// recovered: the helpers a cut-off volume copy left were dealt with (recoverCopies).
	recoverMu sync.Mutex
	recovered bool
	// leftHelpers are the ids of volume copy helpers whose removal failed; the next container
	// list tries them again.
	leftHelpers sync.Map

	// built is what image_in loaded (a remote agent's); imageLock is held by image_in and
	// built_images_remove, one at a time.
	built     *builtSet
	imageLock chan struct{}
	imageWait time.Duration // how long image_in waits for it
	// building holds the one build_run that runs.
	building chan struct{}

	// ports and ipv6 are the state of plan 0043's tracks D (ports.go) and E (network6.go).
	forwarded portState
	ipv6      ipv6State
}

// Handlers builds the agent-side handlers of the local-only ops (everything in
// the op table that is not RemoteOK; those no enrolled server serves come with Deps.PanelOps),
// keyed by op name, for agent.Config.Ops.
func Handlers(d Deps) (map[string]agent.Handler, error) {
	switch {
	case d.Docker == nil:
		return nil, errors.New("agentops: a Docker client is required")
	case !instanceRe().MatchString(d.Instance):
		return nil, errors.New("agentops: the install id must be 16 to 64 lowercase hex characters")
	case d.CheckCreate == nil:
		return nil, errors.New("agentops: a CheckCreate policy is required")
	}
	if d.Remote {
		if err := checkRemoteDeps(d); err != nil {
			return nil, err
		}
	}
	if d.freeBytes == nil {
		d.freeBytes = freeBytes
	}
	if d.freeInodes == nil {
		d.freeInodes = freeInodes
	}
	if d.diskEvery <= 0 {
		d.diskEvery = restoreTestDiskEvery
	}
	if d.CheckTask == nil {
		d.CheckTask = policy.CheckTaskAgent
	}
	if d.addrs == nil {
		d.addrs = interfaceAddrs
	}
	if d.progressEvery <= 0 {
		d.progressEvery = defaultProgressEvery
	}
	if d.dial == nil {
		d.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	if d.ProxyStore != nil && d.ProxyState == nil {
		d.ProxyState = d.ProxyStore.Status
	}
	if d.imageWait <= 0 {
		d.imageWait = imageBusy
	}
	if d.buildAlive <= 0 {
		d.buildAlive = buildAlive
	}
	if d.buildEnded == nil {
		d.buildEnded = func() {}
	}
	h := &handlers{Deps: d, building: make(chan struct{}, 1), imageLock: make(chan struct{}, 1), imageWait: d.imageWait, network: NetworkName(d.Instance), labels: []string{LabelInstance + "=" + d.Instance}}
	if d.Remote {
		h.acmeExtra = extraACMEDirectory(d.Log)
		h.pulled = loadPulled(d.PulledFile)
		h.own = loadPulled(ownImagesFile(d.PulledFile))
		built := ""
		if d.PulledFile != "" {
			built = filepath.Join(filepath.Dir(d.PulledFile), "built.json")
		}
		var err error
		if h.built, err = loadBuilt(built); err != nil {
			d.Log.Warn("the list of built images could not be read: what it named is neither started nor removed; build again", "err", agent.CleanText(err.Error(), 128))
		}
		for _, id := range d.pulledSeed {
			_ = h.pulled.add(id)
		}
	}
	table := map[string]agent.Handler{
		agent.OpImagePull:        h.pull,
		agent.OpImageInspect:     h.imageInspect,
		agent.OpContainerCreate:  h.create,
		agent.OpContainerStart:   h.start,
		agent.OpContainerRestart: h.restart,
		agent.OpContainerInspect: h.inspect,
		agent.OpContainerStop:    h.stop,
		agent.OpContainerRemove:  h.remove,
		agent.OpContainerList:    h.list,
		agent.OpNetworkEnsure:    h.networkEnsure,
		agent.OpNetworkInspect:   h.networkInspect,
		agent.OpHealthCheck:      h.health,
		agent.OpProxyApply:       h.proxyApply,
		agent.OpServerInfo:       h.serverInfo,

		agent.OpTaskStart: h.taskStart,
		agent.OpTaskWait:  h.taskWait,
		agent.OpTaskEnd:   h.taskEnd,
		agent.OpTaskList:  h.taskList,

		agent.OpFilesPut:   h.filesPut,
		agent.OpTaskCreate: h.taskCreate,
		agent.OpTaskBegin:  h.taskBegin,

		agent.OpVolumeEnsure:         h.volumeEnsure,
		agent.OpVolumeOut:            h.volumeOut,
		agent.OpVolumeIn:             h.volumeIn,
		agent.OpVolumeRemove:         h.volumeRemove,
		agent.OpProjectNetworkEnsure: h.projectNetworkEnsure,
		agent.OpNetworkRemove:        h.networkRemove,

		agent.OpOwnNetworkEnsure: h.ownNetworkEnsure,
		agent.OpNetworkApply:     h.networkApply,
		agent.OpNetworkSweep:     h.networkSweep,
		agent.OpNetProbe:         h.netProbe,

		agent.OpCertStatus: h.certStatus,

		agent.OpImageRemove:        h.imageRemove,
		agent.OpDiskUsage:          h.diskUsage,
		agent.OpDockerInventory:    h.dockerInventory,
		agent.OpDockerVolumeSizes:  h.dockerVolumeSizes,
		agent.OpDockerPrunePreview: h.dockerPrunePreview,
		agent.OpDockerRemove:       h.dockerRemoveForeign,
	}
	h.initIPv6()
	maps.Copy(table, h.siteCertOps()) // plan 0046 D, before the redaction below
	h.enrolledDockerOps(table)        // plan 0046 C
	if d.Remote {                     // plan 0045: an enrolled server receives built images; the panel loads its own
		table[agent.OpImageIn] = h.imageIn
		table[agent.OpBuiltImagesRemove] = h.builtImagesRemove
	}
	if d.Remote && d.Builder != nil {
		table[agent.OpBuildRun] = h.buildRun
	}
	if d.Remote && d.Upgrade != nil {
		table[agent.OpAgentUpgrade] = h.agentUpgrade
	}
	if d.Remote && d.Identity != nil {
		table[agent.OpIdentityCSR] = h.identityCSR
		table[agent.OpIdentityInstall] = h.identityInstall
	}
	// Plan 0041, each only with what answers it.
	if _, ok := d.Proxy.(DNS01Source); ok && d.Remote {
		table[agent.OpDNS01Next] = h.dns01Next
	}
	if d.Tunnel != nil { // this server's own agent serves them too
		// Redacted here too: its error may quote the secret, and only a remote agent's ops
		// are all redacted below.
		table[agent.OpTunnelApply] = h.redacting(agent.OpTunnelApply, h.tunnelApply)
		table[agent.OpTunnelStatus] = h.tunnelStatus
	}
	if d.Guard != nil && d.Proxy != nil { // plan 0040: only beside the proxy
		own := d.Guard.Handlers()
		for _, op := range guardOps {
			if fn := own[op]; fn != nil {
				table[op] = fn
			}
		}
	}
	if d.Remote {
		for op, fn := range table {
			table[op] = h.redacting(op, fn)
		}
	}
	if d.PanelOps != nil && !d.Remote {
		d.PanelOps(h, table)
	}
	return table, nil
}

// opErr builds a protocol error.
func opErr(code, format string, a ...any) *agent.OpError {
	return &agent.OpError{Code: code, Msg: fmt.Sprintf(format, a...)}
}

// quietDocker in a context makes fail keep Docker's own words out of the answer: in a volume
// copy they may name a file of the app, and the answer is stored and alerted.
type quietDocker struct{}

// msgDockerFailed is what is said instead.
const msgDockerFailed = "Docker failed; see ServerDock's log"

// fail maps an error from the Docker client or the context to a protocol error.
// Docker's own message (already cleaned and capped) is kept for an API error;
// anything else (a dial error naming the socket, say) is logged here and sent
// as a generic line.
func (h *handlers) fail(ctx context.Context, op string, err error) error {
	var oe *agent.OpError
	switch {
	case errors.As(err, &oe):
		return oe
	case ctx.Value(quietDocker{}) != nil && !errors.Is(err, dockerapi.ErrDiskFull) && !errors.Is(err, dockerapi.ErrNotFound) &&
		!errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled):
		h.Log.Warn("docker call failed", "op", op, "err", opLogText(ctx, err))
		if errors.Is(err, dockerapi.ErrConflict) {
			return opErr(agent.CodeConflict, msgDockerFailed)
		}
		return opErr(agent.CodeDocker, msgDockerFailed)
	case errors.Is(err, dockerapi.ErrDiskFull):
		return opErr(agent.CodeDiskFull, "no space left on device")
	case errors.Is(err, dockerapi.ErrNotFound):
		return opErr(agent.CodeNotFound, "not found")
	case errors.Is(err, dockerapi.ErrConflict),
		errors.Is(err, dockerapi.ErrForeignNetwork), errors.Is(err, dockerapi.ErrSubnetMismatch),
		errors.Is(err, dockerapi.ErrNetworkSettings), errors.Is(err, dockerapi.ErrSubnetOverlap):
		return opErr(agent.CodeConflict, "%s", strings.TrimPrefix(err.Error(), "dockerapi: "))
	case errors.Is(err, context.DeadlineExceeded):
		return opErr(agent.CodeTimeout, "timed out")
	case errors.Is(err, context.Canceled):
		return opErr(agent.CodeCancelled, "cancelled")
	}
	var pe *dockerapi.PullError
	if errors.As(err, &pe) {
		return opErr(agent.CodeDocker, "%s", pe.Msg)
	}
	var ae *dockerapi.APIError
	if errors.As(err, &ae) {
		return opErr(agent.CodeDocker, "%s", strings.TrimPrefix(ae.Error(), "dockerapi: "))
	}
	// A remote agent's op has its request's secrets in the context: the line is redacted and
	// cut like the error the serving wrapper returns.
	h.Log.Warn("docker call failed", "op", op, "err", opLogText(ctx, err))
	return opErr(agent.CodeDocker, "the Docker request failed")
}

// noRawHint is added when a program cannot start because of the dropped capability: the
// kernel refuses to run a file that asks for one the container does not have.
const noRawHint = " (ServerDock makes containers without the NET_RAW capability: a program file that asks for it, as some ping builds do, cannot start)"

// startFail is fail for a start or a restart of a container made without capDrop.
func (h *handlers) startFail(ctx context.Context, op string, capDrop []string, err error) error {
	out := h.fail(ctx, op, err)
	var oe *agent.OpError
	if len(capDrop) != 0 && strings.Contains(err.Error(), "operation not permitted") && errors.As(out, &oe) {
		return opErr(oe.Code, "%s%s", oe.Msg, noRawHint)
	}
	return out
}

func decode(raw json.RawMessage, dst any) error {
	if err := agent.DecodeArgs(raw, dst); err != nil {
		return opErr(agent.CodeInvalid, "%v", err)
	}
	return nil
}

// labelValueRe is the shape of the four id labels: the decimal ids policy.CheckCreate
// writes (^[1-9][0-9]{0,17}$). No release created deploy containers before this
// shape was fixed, so the ownership rule needs no looser form.
var labelValueRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[1-9][0-9]{0,17}$`) })

// ownedLabels is the ownership rule: exactly our six labels, none dropped, with
// the expected shape and this install's instance id.
func ownedLabels(labels map[string]string, dropped bool, instance string) bool {
	if dropped || len(labels) != 6 || labels[LabelManaged] != "1" || labels[LabelInstance] != instance {
		return false
	}
	for _, k := range callerLabels[1:] {
		if !labelValueRe().MatchString(labels[k]) {
			return false
		}
	}
	return true
}

// owned inspects a container named by its full id and returns it if it is ours.
// Every op that changes a container goes through it and then acts on the
// inspected id (info.ID), never on the caller's string.
func (h *handlers) owned(ctx context.Context, op, id string) (dockerapi.ContainerInfo, error) {
	if !dockerapi.ValidFullID(id) {
		return dockerapi.ContainerInfo{}, opErr(agent.CodeInvalid, "id must be a full 64-character hex container id")
	}
	info, err := h.Docker.ContainerInspect(ctx, id)
	if err != nil {
		return dockerapi.ContainerInfo{}, h.fail(ctx, op, err)
	}
	if info.ID != id {
		return dockerapi.ContainerInfo{}, opErr(agent.CodeInvalid, "id must be a full 64-character hex container id")
	}
	if !ownedLabels(info.Labels, info.LabelsDropped, h.Instance) {
		return dockerapi.ContainerInfo{}, opErr(agent.CodeRefusedUnowned, "this container is not owned by this ServerDock install")
	}
	return info, nil
}

// noHelper refuses to start a service's container while a database helper of that service
// exists (plan 0042): the helper may have the same data open, and two servers on one volume
// can destroy it. It is the last of three guards, for every path that starts a container.
func (h *handlers) noHelper(ctx context.Context, op string, info dockerapi.ContainerInfo) error {
	service := info.Labels[LabelService]
	all, err := h.Docker.ContainerList(ctx, dockerapi.ListOptions{All: true, Labels: []string{h.labels[0], LabelConvertService + "=" + service}})
	if err != nil {
		return h.fail(ctx, op, err)
	}
	for _, c := range all {
		if c.Labels[LabelInstance] == h.Instance && c.Labels[LabelConvertService] == service { // the filter is Docker's; check anyway
			return opErr(agent.CodeConflict, "a database helper of this service exists; it is not started until the helper is gone")
		}
	}
	return nil
}

// ---- images ----

func (h *handlers) pull(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
	var a PullArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if !dockerapi.ValidPullRef(a.Ref) {
		return nil, opErr(agent.CodeInvalid, "ref must name one image by tag or sha256 digest")
	}
	// The agent judges the registry's name itself (loopback, link-local and metadata
	// addresses are refused here, as this agent resolves them). That does not cover DNS
	// rebinding between this check and the pull, a registry's redirects, or the token
	// realms: dockerd resolves and follows those itself.
	pr, err := policy.ParseRef(a.Ref)
	if err == nil {
		err = policy.CheckRegistry(pr.Host, policy.Options{AllowLoopbackRegistry: h.AllowLoopbackRegistry})
	}
	if err != nil {
		return nil, opErr(agent.CodePolicy, "registry refused: %v", err)
	}
	if h.Remote {
		// The hub's check ran on another machine: resolve the host here and judge the
		// addresses this agent would connect to.
		if err := h.checkPullRegistry(ctx, pr.Host, a.AllowPrivate); err != nil {
			return nil, err
		}
	}
	if a.Auth != "" {
		if err := checkAuthHost(a.Auth, pr.Host); err != nil {
			return nil, err
		}
	}
	if a.Auth != "" && !dockerapi.ValidRegistryAuth(a.Auth) {
		// Never echo the value, not even a prefix.
		return nil, opErr(agent.CodeInvalid, "auth must be base64url text of at most %d bytes", dockerapi.MaxRegistryAuth)
	}
	if a.StallS == 0 {
		a.StallS = DefaultStallS
	}
	if a.StallS < 1 || a.StallS > MaxStallS {
		return nil, opErr(agent.CodeInvalid, "stall_s must be 1..%d", MaxStallS)
	}
	stall := time.Duration(a.StallS) * time.Second

	// Free space first: one statfs of Docker's data root. Unreadable (ServerDock
	// in a container, say) is not a reason to refuse; say so and go on.
	root, err := h.Docker.DataRoot(ctx)
	if err != nil {
		return nil, h.fail(ctx, agent.OpImagePull, err)
	}
	free, ferr := uint64(0), errors.New("no data root")
	if root != "" {
		free, ferr = h.freeBytes(root)
	}
	switch {
	case ferr != nil:
		_ = out.Progress(PullProgress{Status: "free disk space unknown"})
	case policy.CheckFreeDisk(free) != nil:
		return nil, opErr(agent.CodeDiskFull, "less than 1 GiB free on Docker's data root")
	}

	pctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	errStalled := errors.New("stalled")
	timer := time.AfterFunc(stall, func() { cancel(errStalled) })
	defer timer.Stop()

	var latest dockerapi.PullProgress
	var haveLatest, unsent bool
	var lastSent time.Time
	send := func() {
		p := latest
		_ = out.Progress(PullProgress{Layers: p.Layers, LayersDone: p.LayersDone, Bytes: p.Bytes, BytesTotal: p.BytesTotal, Status: p.Status})
		lastSent, unsent = time.Now(), false
	}
	var before map[string]bool
	var beforeKnown bool
	if h.own != nil {
		before, beforeKnown = h.imagesBefore(pctx)
	}
	err = h.Docker.ImagePullAuth(pctx, a.Ref, a.Auth, func(p dockerapi.PullProgress) {
		if !haveLatest || p != latest {
			// Anything new (bytes, a status, a layer) restarts the stall clock.
			timer.Reset(stall)
		}
		latest, haveLatest, unsent = p, true, true
		// Forwarding is throttled: Docker sends a line per layer chunk.
		if time.Since(lastSent) >= h.progressEvery {
			send()
		}
	})
	if err != nil {
		if errors.Is(context.Cause(pctx), errStalled) && ctx.Err() == nil {
			return nil, opErr(agent.CodeStalled, "the pull made no progress for %d seconds", a.StallS)
		}
		return nil, h.fail(ctx, agent.OpImagePull, err)
	}
	if unsent {
		send() // the final line
	}
	// The pull said "done": prove the image is there before reporting it.
	info, err := h.Docker.ImageInspect(ctx, a.Ref)
	if err != nil {
		return nil, h.fail(ctx, agent.OpImagePull, err)
	}
	if h.pulled != nil {
		if err := h.pulled.add(info.ID); err != nil {
			h.Log.Warn("the pulled image ids could not be saved", "err", agent.CleanText(err.Error(), 128))
		}
		// An image that was there before the pull is not ServerDock's.
		if h.own.has(info.ID) || beforeKnown && !before[info.ID] {
			if err := h.own.add(info.ID); err != nil {
				h.Log.Warn("the own image ids could not be saved", "err", agent.CleanText(err.Error(), 128))
			}
		}
	}
	return PullResult{ImageID: info.ID, RepoDigest: pickRepoDigest(a.Ref, info.RepoDigests)}, nil
}

// repoName strips the registry's default names, the tag and the digest.
func repoName(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	for _, p := range []string{"index.docker.io/", "docker.io/", "library/"} {
		ref = strings.TrimPrefix(ref, p)
	}
	return ref
}

// pickRepoDigest chooses the digest that belongs to ref's repository. An image
// can carry digests for several repositories; a wrong one would pull another
// image later, so with no match it returns none.
func pickRepoDigest(ref string, digests []string) string {
	want := repoName(ref)
	for _, d := range digests {
		if name, _, ok := strings.Cut(d, "@"); ok && repoName(name) == want {
			return d
		}
	}
	return ""
}

func (h *handlers) imageInspect(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a ImageInspectArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	var which string
	switch {
	case (a.Ref == "") == (a.ImageID == ""):
		return nil, opErr(agent.CodeInvalid, "give exactly one of ref and image_id")
	case a.ImageID != "":
		if !imageIDRe().MatchString(a.ImageID) {
			return nil, opErr(agent.CodeInvalid, "image_id must be sha256:<64 hex>")
		}
		which = a.ImageID
	case h.Remote && h.dockerMode() == DockerPageOwn:
		// A name can be guessed, so it would tell what else this machine holds.
		return nil, opErr(agent.CodeInvalid, "this server answers for an image by its id only")
	default:
		which = a.Ref
	}
	info, err := h.Docker.ImageInspect(ctx, which)
	if err != nil {
		return nil, h.fail(ctx, agent.OpImageInspect, err)
	}
	return ImageInfo{
		ID:                info.ID,
		RepoDigests:       capped(info.RepoDigests, maxRepoDigests),
		ExposedPorts:      capped(info.ExposedPorts, maxImageLists),
		Volumes:           capped(info.Volumes, maxImageLists),
		ReservedLabelKeys: capped(info.ReservedLabelKeys, maxReserved),
		Version:           info.Version,
		Engines:           info.Engines,
		Arch:              info.Architecture,
		Railpack:          info.Railpack,
	}, nil
}

// capped returns at most n entries, never nil (the result lists are arrays).
func capped(in []string, n int) []string {
	if len(in) > n {
		in = in[:n]
	}
	if in == nil {
		return []string{}
	}
	return in
}

// ---- containers ----

// ourNetwork inspects the app network and requires it to carry this install's
// label: the agent never trusts a network just because of its name.
func (h *handlers) ourNetwork(ctx context.Context, op string) (dockerapi.NetworkInfo, error) {
	n, err := h.Docker.NetworkInspect(ctx, h.network)
	if errors.Is(err, dockerapi.ErrNotFound) {
		return dockerapi.NetworkInfo{}, opErr(agent.CodeNotFound, MsgNetworkMissing)
	}
	if err != nil {
		return dockerapi.NetworkInfo{}, h.fail(ctx, op, err)
	}
	if n.Labels[LabelInstance] != h.Instance {
		return dockerapi.NetworkInfo{}, opErr(agent.CodeRefusedUnowned, "the app network is not this install's")
	}
	return n, nil
}

func (h *handlers) create(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a CreateArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	nm := containerName().FindStringSubmatch(a.Name)
	if nm == nil || len(a.Name) > maxContainerName {
		return nil, opErr(agent.CodeInvalid, "name must be sd-<project>-<service>-d<deploy>-a<attempt>[-i<2..20>]")
	}
	if nm[3] != a.Spec.Labels[LabelDeploy] || nm[4] != a.Spec.Labels[LabelAttempt] {
		return nil, opErr(agent.CodePolicy, "the name's deploy and attempt must equal the labels")
	}
	if !imageIDRe().MatchString(a.ImageID) {
		return nil, opErr(agent.CodeInvalid, "image_id must be sha256:<64 hex>")
	}
	ip, err := netip.ParseAddr(a.IP)
	if err != nil || !ip.Is4() || ip.String() != a.IP {
		return nil, opErr(agent.CodeInvalid, "ip must be a canonical IPv4 address")
	}
	// The agent sets the instance label itself and takes only the other five.
	for k := range a.Spec.Labels {
		if k == LabelInstance {
			return nil, opErr(agent.CodePolicy, "the caller may not set serverdock.instance")
		}
		if k != LabelProcess && !contains(callerLabels, k) {
			return nil, opErr(agent.CodePolicy, "label %q is not allowed", agent.CleanText(k, 64))
		}
	}
	if a.Spec.Image != a.ImageID {
		return nil, opErr(agent.CodePolicy, "the image must be the expected image id")
	}
	if !h.mayRun(a.ImageID) {
		return nil, opErr(agent.CodePolicy, "this agent did not pull that image: pull it first")
	}
	if h.Remote {
		if err := refuseRemoteBinds(a.Spec.HostConfig.Mounts); err != nil {
			return nil, err
		}
	}
	if a.Spec.HostConfig.NetworkMode != h.network {
		return nil, opErr(agent.CodePolicy, "the container must join the app network")
	}
	n, err := h.ourNetwork(ctx, agent.OpContainerCreate)
	if err != nil {
		return nil, err
	}
	if err := StaticAddr(n, ip); err != nil {
		return nil, opErr(agent.CodePolicy, "%v", err)
	}
	// A second endpoint is the project network: the agent inspects it first (as it does
	// the app network) and requires it to be this install's, for the container's own
	// project, and internal. Nothing is trusted by its name.
	projectNet, err := h.checkProjectEndpoint(ctx, a.Spec)
	if err != nil {
		return nil, err
	}
	// An image with serverdock.* labels would merge them into the container
	// (making it fail the ownership rule, so it could never be removed).
	img, err := h.Docker.ImageInspect(ctx, a.ImageID)
	if err != nil {
		return nil, h.fail(ctx, agent.OpContainerCreate, err)
	}
	if img.HasReservedLabel {
		return nil, opErr(agent.CodePolicy, "the image carries serverdock.* labels")
	}

	spec := a.Spec
	// Bind sources are re-resolved now and the real path is what Docker gets.
	mounts, err := h.resolveBinds(a.Spec.HostConfig.Mounts)
	if err != nil {
		return nil, err
	}
	if mounts != nil {
		spec.HostConfig.Mounts = mounts
	}
	spec.Labels = make(map[string]string, len(a.Spec.Labels)+1)
	for k, v := range a.Spec.Labels {
		spec.Labels[k] = v
	}
	spec.Labels[LabelInstance] = h.Instance
	// Docker creates an unlabelled volume for a named volume that does not exist,
	// and would use one that is not ours. Every volume mount is inspected and must
	// be this service's own ServerDock volume before Docker is asked to create.
	if err := h.checkVolumeMounts(ctx, spec); err != nil {
		return nil, err
	}
	exp := CreateExpect{Instance: h.Instance, Network: h.network, IP: a.IP, ImageID: a.ImageID,
		Subnet: n.Subnet, Gateway: n.Gateway, IPRange: n.IPRange}

	var refused error
	id, err := h.Docker.ContainerCreate(ctx, a.Name, spec, func(body []byte) error {
		// The exact bytes that go to Docker.
		refused = h.CheckCreate(body, exp)
		return refused
	})
	switch {
	case err == nil:
		return CreateResult{ID: id}, nil
	case refused != nil:
		// The client's error carries the check's text with every env value
		// removed (in every encoded form); never use `refused` itself.
		return nil, opErr(agent.CodePolicy, "create refused: %s", strings.TrimPrefix(err.Error(), "dockerapi: create refused: "))
	case errors.Is(err, dockerapi.ErrNotFound) && projectNet != "":
		// The network was there a moment ago. A 404 may be the image's or the network's
		// own: ask again, and only a network that is really gone gets the distinct answer.
		if _, ierr := h.Docker.NetworkInspect(ctx, projectNet); errors.Is(ierr, dockerapi.ErrNotFound) {
			return nil, opErr(agent.CodeNotFound, MsgProjectNetworkMissing)
		}
		return nil, h.fail(ctx, agent.OpContainerCreate, err)
	case !errors.Is(err, dockerapi.ErrConflict):
		return nil, h.fail(ctx, agent.OpContainerCreate, err)
	}

	// 409: the name is taken. It is a repeat of this create only if the
	// container is ours, for this deploy attempt, on this image.
	info, err := h.Docker.ContainerInspect(ctx, a.Name)
	if errors.Is(err, dockerapi.ErrNotFound) {
		return nil, opErr(agent.CodeConflict, "the container name was in use and is gone now; retry")
	}
	if err != nil {
		return nil, h.fail(ctx, agent.OpContainerCreate, err)
	}
	if !ownedLabels(info.Labels, info.LabelsDropped, h.Instance) || !sameLabels(info.Labels, serverdockLabels(spec.Labels)) {
		return nil, opErr(agent.CodeConflict, "a container ServerDock does not own uses this name")
	}
	if info.ImageID != a.ImageID {
		return nil, opErr(agent.CodeConflict, "the container with this name belongs to this deploy attempt but runs another image")
	}
	h.appView(ctx, info.Networks)
	if info.Networks[h.network].ConfiguredIPv4 != a.IP {
		return nil, opErr(agent.CodeConflict, "the container with this name has another address")
	}
	return CreateResult{ID: info.ID, Existed: true}, nil
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// serverdockLabels is what an inspect keeps of labels: the serverdock.* ones.
func serverdockLabels(labels map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range labels {
		if strings.HasPrefix(k, "serverdock.") {
			out[k] = v
		}
	}
	return out
}

func sameLabels(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func (h *handlers) start(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a IDArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	info, err := h.owned(ctx, agent.OpContainerStart, a.ID)
	if err != nil {
		return nil, err
	}
	if err := h.noHelper(ctx, agent.OpContainerStart, info); err != nil {
		return nil, err
	}
	if err := h.portsMayStart(ctx, info); err != nil {
		return nil, err
	}
	// Already running (304) is the state the caller wanted.
	if err := h.Docker.ContainerStart(ctx, info.ID); err != nil && !errors.Is(err, dockerapi.ErrNotModified) {
		return nil, h.startFail(ctx, agent.OpContainerStart, info.CapDrop, err)
	}
	return Empty{}, nil
}

func checkGrace(g int) error {
	if g < 0 || g > MaxGraceS {
		return opErr(agent.CodeInvalid, "grace must be 0..%d", MaxGraceS)
	}
	return nil
}

func (h *handlers) restart(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a GraceArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := checkGrace(a.Grace); err != nil {
		return nil, err
	}
	info, err := h.owned(ctx, agent.OpContainerRestart, a.ID)
	if err != nil {
		return nil, err
	}
	if err := h.noHelper(ctx, agent.OpContainerRestart, info); err != nil {
		return nil, err
	}
	if err := h.portsMayStart(ctx, info); err != nil {
		return nil, err
	}
	if err := h.Docker.ContainerRestart(ctx, info.ID, a.Grace); err != nil {
		return nil, h.startFail(ctx, agent.OpContainerRestart, info.CapDrop, err)
	}
	return Empty{}, nil
}

func (h *handlers) stop(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a GraceArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := checkGrace(a.Grace); err != nil {
		return nil, err
	}
	info, err := h.owned(ctx, agent.OpContainerStop, a.ID)
	if err != nil {
		return nil, err
	}
	if err := h.Docker.Stop(ctx, info.ID, a.Grace); err != nil {
		return nil, h.fail(ctx, agent.OpContainerStop, err)
	}
	return Empty{}, nil
}

func (h *handlers) remove(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a IDArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	info, err := h.owned(ctx, agent.OpContainerRemove, a.ID)
	if err != nil {
		return nil, err
	}
	if err := h.Docker.ContainerRemove(ctx, info.ID); err != nil {
		return nil, h.fail(ctx, agent.OpContainerRemove, err)
	}
	return Empty{}, nil
}

func (h *handlers) inspect(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a InspectArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if !dockerapi.ValidFullID(a.ID) {
		return nil, opErr(agent.CodeInvalid, "id must be a full 64-character hex container id")
	}
	info, err := h.Docker.ContainerInspect(ctx, a.ID)
	if err != nil {
		return nil, h.fail(ctx, agent.OpContainerInspect, err)
	}
	// A remote agent tells nothing about a container that is not its own (plan 0031 review C6).
	if h.Remote && !ownedLabels(info.Labels, info.LabelsDropped, h.Instance) {
		return nil, opErr(agent.CodeRefusedUnowned, "this container is not owned by this ServerDock install")
	}
	r := ContainerState{
		ID: info.ID, State: info.State.Status, Running: info.State.Running, Restarting: info.State.Restarting,
		ExitCode: info.State.ExitCode, OOMKilled: info.State.OOMKilled, RestartCount: info.RestartCount,
		ImageID: info.ImageID, Labels: info.Labels,
		Owned: ownedLabels(info.Labels, info.LabelsDropped, h.Instance),
	}
	h.appView(ctx, info.Networks)
	if n, ok := info.Networks[h.network]; ok {
		r.IP, r.ConfiguredIP = n.IPAddress, n.ConfiguredIPv4
	}
	// The raw name (leading "/" already removed by the Docker layer) is checked against
	// the strict pattern before anything else; no other name ever leaves the agent.
	if len(info.Name) <= maxContainerName && containerName().MatchString(info.Name) {
		r.Name = info.Name
	}
	if !info.State.StartedAt.IsZero() {
		r.StartedAt = info.State.StartedAt.UTC().Format(time.RFC3339Nano)
	}
	if !h.Remote {
		r.Process = info.Process
	}
	// An enrolled server's agent says it only when asked: an older hub reads nothing new.
	if (!h.Remote || a.Volumes) && r.Owned {
		for _, m := range info.Mounts {
			if m.Name != "" && !m.Anonymous && len(m.Name) <= 128 && len(m.Target) <= 1024 && len(r.Volumes) < 32 {
				r.Volumes = append(r.Volumes, StateVolume{Name: m.Name, Target: m.Target})
			}
		}
	}
	return r, nil
}

func (h *handlers) list(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	h.recoverCopies(ctx, false)
	if err := decode(raw, &Empty{}); err != nil {
		return nil, err
	}
	all, err := h.Docker.ContainerList(ctx, dockerapi.ListOptions{All: true, Labels: h.labels})
	if err != nil {
		return nil, h.fail(ctx, agent.OpContainerList, err)
	}
	res := ListResult{Containers: []ListedContainer{}}
	view := h.offView(ctx)
	for _, s := range all {
		if s.Labels[LabelInstance] != h.Instance { // the filter is Docker's; check anyway
			continue
		}
		e := ListedContainer{
			ID: s.ID, ImageID: s.ImageID, State: s.State,
			Labels: ListedLabels{Project: s.Labels[LabelProject], Service: s.Labels[LabelService],
				Deploy: s.Labels[LabelDeploy], Attempt: s.Labels[LabelAttempt]},
			Unowned: !ownedLabels(s.Labels, s.LabelsDropped, h.Instance),
		}
		if len(s.Names) > 0 {
			e.Name = agent.CleanText(s.Names[0], 128)
		}
		view(s.Networks)
		if n, ok := s.Networks[h.network]; ok {
			e.IP, e.ConfiguredIP = n.IPAddress, n.ConfiguredIPv4
		}
		res.Containers = append(res.Containers, e)
	}
	sort.Slice(res.Containers, func(i, j int) bool { return res.Containers[i].ID < res.Containers[j].ID })
	// Never a partial list: the allocator's "held" rule and the orphan sweep
	// would act on a list missing containers.
	spec, _ := agent.SpecFor(agent.OpContainerList)
	if len(res.Containers) > MaxList || fits(res, spec) != nil {
		return nil, opErr(agent.CodeConflict, "too many containers to list (more than %d, or the list is too large)", MaxList)
	}
	return res, nil
}

func (h *handlers) ports(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	if err := decode(raw, &Empty{}); err != nil {
		return nil, err
	}
	all, err := h.Docker.ContainerPorts(ctx)
	if err != nil {
		return nil, h.fail(ctx, agent.OpContainerPorts, err)
	}
	res := PortsResult{Containers: []PublishingContainer{}}
	for _, c := range all {
		if c.Instance != "" && c.Instance == h.Instance {
			continue // this install's own containers are not "foreign"; the exposure banner is about the others
		}
		e := PublishingContainer{Name: agent.CleanText(c.Name, MaxNameText), Ports: []PublishedPort{}}
		e.Ports, e.PortsTruncated = pickPorts(c.Ports)
		res.Containers = append(res.Containers, e)
	}
	if len(res.Containers) > MaxList {
		res.Containers, res.Truncated = res.Containers[:MaxList], true
	}
	spec, _ := agent.SpecFor(agent.OpContainerPorts)
	for fits(res, spec) != nil && len(res.Containers) > 0 {
		res.Containers, res.Truncated = res.Containers[:len(res.Containers)*3/4], true
	}
	return res, nil
}

// hostRank orders host addresses: all interfaces first (the exposure that
// matters), then other non-loopback addresses, then loopback.
func hostRank(ip string) int {
	a, err := netip.ParseAddr(ip)
	switch {
	case err != nil || a.IsUnspecified() || ip == "":
		return 0
	case a.IsLoopback():
		return 2
	}
	return 1
}

// pickPorts dedupes a container's published ports (Docker lists an IPv4 and an
// IPv6 entry for the same port) keeping the most exposed host address, orders
// them most exposed first, and keeps at most MaxPortsEach. The flag says some
// were left out.
func pickPorts(in []dockerapi.PublishedPort) ([]PublishedPort, bool) {
	type key struct {
		host, cont int
		proto      string
	}
	best := map[key]dockerapi.PublishedPort{}
	for _, p := range in {
		k := key{p.HostPort, p.ContainerPt, p.Proto}
		if old, ok := best[k]; !ok || hostRank(p.HostIP) < hostRank(old.HostIP) {
			best[k] = p
		}
	}
	list := make([]dockerapi.PublishedPort, 0, len(best))
	for _, p := range best {
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool {
		if ri, rj := hostRank(list[i].HostIP), hostRank(list[j].HostIP); ri != rj {
			return ri < rj
		}
		if list[i].HostPort != list[j].HostPort {
			return list[i].HostPort < list[j].HostPort
		}
		return list[i].Proto < list[j].Proto
	})
	out := []PublishedPort{}
	for _, p := range list {
		if len(out) == MaxPortsEach {
			return out, true
		}
		out = append(out, PublishedPort{HostIP: agent.CleanText(p.HostIP, 45), HostPort: p.HostPort,
			ContainerPort: p.ContainerPt, Proto: agent.CleanText(p.Proto, 8)})
	}
	return out, false
}

// fits reports an error when v would not fit the op's result cap.
func fits(v any, spec agent.OpSpec) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > spec.MaxResult-64 {
		return errors.New("too large")
	}
	return nil
}

// ---- networks ----

func (h *handlers) networkEnsure(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a NetworkArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if a.Name != h.network {
		return nil, opErr(agent.CodePolicy, "the agent manages only the network %s", h.network)
	}
	if h.Remote {
		h.netMu.Lock()
		defer h.netMu.Unlock()
		// The agent picks (or keeps) its own subnet; a subnet from the hub must equal it.
		picked, err := h.pickAppSubnet(ctx)
		if err != nil {
			return nil, err
		}
		if a.Subnet != "" && a.Subnet != picked {
			return nil, opErr(agent.CodeConflict, "the app network's subnet is chosen by this server (%s)", picked)
		}
		a.Subnet = picked
	}
	n, err := h.ensureAppNetwork(ctx, dockerapi.NetworkSpec{
		Name: a.Name, Subnet: a.Subnet, Labels: map[string]string{LabelInstance: h.Instance},
	})
	if err != nil {
		if errors.Is(err, dockerapi.ErrInvalidSubnet) {
			return nil, opErr(agent.CodeInvalid, "subnet must be a canonical IPv4 CIDR from /16 to /26")
		}
		return nil, h.fail(ctx, agent.OpNetworkEnsure, err)
	}
	return NetworkResult{ID: n.ID, Subnet: n.Subnet, Gateway: n.Gateway}, nil
}

func (h *handlers) networkInspect(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	if err := decode(raw, &Empty{}); err != nil {
		return nil, err
	}
	n, err := h.ourNetwork(ctx, agent.OpNetworkInspect)
	if err != nil {
		return nil, err
	}
	used := make([]string, 0, len(n.Used))
	for ip := range n.Used {
		used = append(used, ip)
	}
	sort.Strings(used)
	if len(used) > MaxUsedAddrs {
		// Silently dropping an address could let the allocator reuse it.
		return nil, opErr(agent.CodeConflict, "more than %d addresses in use", MaxUsedAddrs)
	}
	return UsedAddrs{Subnet: n.Subnet, Gateway: n.Gateway, IPRange: n.IPRange, Used: used}, nil
}

// ---- events ----

func (h *handlers) events(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
	if err := decode(raw, &Empty{}); err != nil {
		return nil, err
	}
	err := h.Docker.EventsOpen(ctx, h.labels, func() { _ = out.Progress(EventsOpen{}) }, func(e dockerapi.Event) error {
		if e.Task {
			return nil // never a version of the app: its exits and restarts say nothing about the service
		}
		return out.Event(Event{Action: e.Action, ID: e.ID, Service: e.Service, Deploy: e.Deploy, ExitCode: e.ExitCode, Time: e.Time})
	})
	if err != nil {
		return nil, h.fail(ctx, agent.OpEvents, err)
	}
	return Empty{}, nil // Docker ended the stream: the watcher resyncs
}

// ---- health ----

// dockerHealth answers the health check of kind container (plan 0044): what Docker's own
// check of one of this install's containers says. Nothing of the check's output is read.
func (h *handlers) dockerHealth(ctx context.Context, a HealthArgs) (any, error) {
	if !dockerapi.ValidFullID(a.Target) || a.Path != "" {
		return nil, opErr(agent.CodeInvalid, "target must be a full container id, with no path")
	}
	info, err := h.Docker.ContainerInspect(ctx, a.Target)
	if err != nil {
		return nil, h.fail(ctx, agent.OpHealthCheck, err)
	}
	if !ownedLabels(info.Labels, info.LabelsDropped, h.Instance) {
		return nil, opErr(agent.CodeRefusedUnowned, "this container is not owned by this ServerDock install")
	}
	// Named because a gate shorter than it can never pass, and an image's own is not known
	// before it runs.
	every := fmt.Sprintf("; it runs every %d s", int(info.HealthInterval/time.Second))
	switch info.State.Health {
	case "healthy":
		return HealthResult{OK: true}, nil
	case "":
		return HealthResult{Err: NoHealthCheck}, nil
	case "starting":
		return HealthResult{Err: HealthStarting + every}, nil
	}
	return HealthResult{Err: "Docker's health check says unhealthy" + every}, nil
}

func (h *handlers) health(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a HealthArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if a.Kind == KindContainer {
		return h.dockerHealth(ctx, a)
	}
	ap, err := netip.ParseAddrPort(a.Target)
	if err != nil || ap.Port() == 0 || ap.String() != a.Target {
		return nil, opErr(agent.CodeInvalid, "target must be a canonical ip:port")
	}
	switch a.Kind {
	case KindHTTP:
		if policy.ValidateHealthPath(a.Path) != nil {
			return nil, opErr(agent.CodeInvalid, "path must start with / and be printable ASCII (at most 256 bytes)")
		}
	case KindTCP:
		if a.Path != "" {
			return nil, opErr(agent.CodeInvalid, "path is for http checks only")
		}
	default:
		return nil, opErr(agent.CodeInvalid, "kind must be http, tcp or container")
	}
	if a.TimeoutMS == 0 {
		a.TimeoutMS = MaxHealthMS
	}
	if a.TimeoutMS < 1 || a.TimeoutMS > MaxHealthMS {
		return nil, opErr(agent.CodeInvalid, "timeout_ms must be 1..%d", MaxHealthMS)
	}
	// Only ServerDock's own static addresses: the check must not become a way
	// to probe the network, the gateway (the host) or anything else.
	n, err := h.ourNetwork(ctx, agent.OpHealthCheck)
	if err != nil {
		return nil, err
	}
	if err := StaticAddr(n, ap.Addr()); err != nil {
		return nil, opErr(agent.CodePolicy, "target refused: %v", err)
	}
	if h.Remote {
		own, err := h.ownRunningAddrs(ctx, agent.OpHealthCheck)
		if err != nil {
			return nil, err
		}
		if err := checkOwnTarget(own, ap.Addr(), "target refused"); err != nil {
			return nil, err
		}
	}
	timeout := time.Duration(a.TimeoutMS) * time.Millisecond
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// A service without internet holds its app address only on paper: dial the real one.
	if real := h.realAddr(ctx, ap.Addr()); real != ap.Addr() {
		ap = netip.AddrPortFrom(real, ap.Port())
		a.Target = ap.String()
	}
	start := time.Now()
	res := HealthResult{}
	if a.Kind == KindTCP {
		conn, err := h.dial(cctx, "tcp", a.Target)
		if err == nil {
			conn.Close()
			res.OK = true
		} else {
			res.Err = reason(err)
		}
	} else {
		res.Status, res.Err = h.httpGet(cctx, ap, a.Path)
		res.OK = res.Status >= 200 && res.Status < 400
	}
	res.MS = int(time.Since(start) / time.Millisecond)
	return res, nil
}

// httpGet does one GET: no redirects, no proxy (the transport has none, and
// never reads the environment), no keep-alive, Host set to the IP, at most 4 KiB
// of the body read and discarded.
func (h *handlers) httpGet(ctx context.Context, ap netip.AddrPort, path string) (int, string) {
	tr := &http.Transport{Proxy: nil, DialContext: h.dial, DisableKeepAlives: true, DisableCompression: true,
		MaxResponseHeaderBytes: 16 << 10, ResponseHeaderTimeout: 2 * time.Second}
	defer tr.CloseIdleConnections()
	cl := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+ap.String()+path, nil)
	if err != nil {
		return 0, "bad request"
	}
	req.Host = ap.Addr().String()
	req.Header.Set("User-Agent", "ServerDock-health/1")
	resp, err := cl.Do(req)
	if err != nil {
		return 0, reason(err)
	}
	defer resp.Body.Close()
	_, _ = io.CopyN(io.Discard, resp.Body, healthReadCap)
	return resp.StatusCode, ""
}

// reason is a short, fixed description of a failed probe (never the error text:
// it can name local addresses and is of no use to the caller).
func reason(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return "unreachable"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	}
	return "request failed"
}

// checkProjectEndpoint inspects the project network a create joins, if it names
// one: the endpoint key (other than the app network) must be exactly this
// install's name for the container's own serverdock.project label, and the
// network must exist, carry managed=1, this install's instance label and that
// project, and be internal. It returns the network's name ("" when the create has
// only the app network). Anything else about the endpoints is the create check's.
func (h *handlers) checkProjectEndpoint(ctx context.Context, spec dockerapi.CreateSpec) (string, error) {
	var name string
	for k := range spec.NetworkingConfig.EndpointsConfig {
		if k == h.network {
			continue
		}
		if name != "" {
			return "", opErr(agent.CodePolicy, "a container may join the app network and one project network only")
		}
		name = k
	}
	if name == "" {
		return "", nil
	}
	project, ok := policy.ParseProjectNetworkName(h.Instance, name)
	if !ok {
		return "", opErr(agent.CodePolicy, "the second network must be this install's project network (%s-p<project>)", NetworkName(h.Instance))
	}
	ps := strconv.FormatInt(project, 10)
	if spec.Labels[LabelProject] != ps {
		return "", opErr(agent.CodePolicy, "the project network is not the container's own project's")
	}
	n, err := h.Docker.NetworkInspect(ctx, name)
	if errors.Is(err, dockerapi.ErrNotFound) {
		return "", opErr(agent.CodeNotFound, MsgProjectNetworkMissing)
	}
	if err != nil {
		return "", h.fail(ctx, agent.OpContainerCreate, err)
	}
	if n.Labels[LabelManaged] != "1" || n.Labels[LabelInstance] != h.Instance || n.Labels[LabelProject] != ps {
		return "", opErr(agent.CodeRefusedUnowned, "the project network is not this install's network for project %s", ps)
	}
	if !n.Internal {
		return "", opErr(agent.CodeRefusedUnowned, "the project network is not internal")
	}
	return name, nil
}
