// Package agentops holds the local-only agent ops of plan 0004 (ADR 0012) on
// both sides of the op protocol: the typed request and result structs shared by
// both, the agent-side handlers (Handlers, built over the Docker client), and
// the control plane's typed client (Client, over hub.Session.Call).
//
// Every request is decoded with agent.DecodeArgs (strict keys, no duplicates,
// no trailing bytes); every reply is decoded the same way and its text cleaned
// with agent.CleanText before anything else sees it.
package agentops

import (
	"fmt"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Limits shared by the handlers and the client.
const (
	// MinFreeBytes is the free space image_pull needs on Docker's data root.
	MinFreeBytes = policy.MinFreeBytes
	// DefaultStallS is the image_pull stall limit when the request leaves it out.
	DefaultStallS = 120
	MaxStallS     = 600

	MaxGraceS = 300 // longest stop grace (data model: stop_grace_s 0..300)

	MaxList       = 1000 // container_list and container_ports entries
	MaxUsedAddrs  = 1024 // network_inspect addresses
	MaxPortsEach  = 4    // published ports kept per container in container_ports
	MaxNameText   = 64   // container name in container_ports
	MaxHealthMS   = 2000 // health_check timeout
	healthReadCap = 4 << 10
)

// Our label keys.
const (
	LabelManaged  = policy.LabelManaged
	LabelInstance = policy.LabelInstance
	LabelProject  = policy.LabelProject
	LabelService  = policy.LabelService
	LabelDeploy   = policy.LabelDeploy
	LabelAttempt  = policy.LabelAttempt
	LabelProcess  = policy.LabelProcess
)

// CreateExpect is what the agent hands the create check (see policy).
type CreateExpect = policy.CreateExpect

// CheckCreateFunc is the policy hook: it gets the exact bytes about to be sent
// to Docker and returns nil only if every part of the body is allowed. The
// server plugs policy.CheckCreateAgent in here. There is deliberately no "allow
// all" implementation: Deps.CheckCreate is required.
type CheckCreateFunc func(body []byte, exp CreateExpect) error

// callerLabels are the five keys a caller may send; the agent adds the sixth
// (LabelInstance) itself.
var callerLabels = []string{LabelManaged, LabelProject, LabelService, LabelDeploy, LabelAttempt}

// PullArgs is the image_pull request. StallS 0 means DefaultStallS.
//
// Auth is an optional X-Registry-Auth value (base64url of the credential JSON,
// at most dockerapi.MaxRegistryAuth bytes). It is a secret: the agent sends it
// on this one pull and never logs it, echoes it or returns it. The control plane
// builds it per pull and stores it nowhere.
type PullArgs struct {
	Ref    string `json:"ref"`
	StallS int    `json:"stall_s,omitempty"`
	Auth   string `json:"auth,omitempty"`
	// AllowPrivate lets a remote agent pull from a registry on a private address (the
	// registry host's own setting on the hub). It never covers loopback, link-local or
	// metadata addresses.
	AllowPrivate bool `json:"allow_private,omitempty"`
}

// PullProgress is one image_pull progress line.
type PullProgress struct {
	Layers     int    `json:"layers"`
	LayersDone int    `json:"layers_done"`
	Bytes      int64  `json:"bytes"`
	BytesTotal int64  `json:"bytes_total"`
	Status     string `json:"status"`
}

// PullResult is the image_pull result. The image id comes from an inspect made
// after the pull, so the image is known to be there.
type PullResult struct {
	ImageID    string `json:"image_id"`
	RepoDigest string `json:"repo_digest,omitempty"`
}

// ImageInspectArgs names the image by exactly one of Ref or ImageID.
type ImageInspectArgs struct {
	Ref     string `json:"ref,omitempty"`
	ImageID string `json:"image_id,omitempty"`
}

// Caps on the image_inspect result lists.
const (
	maxRepoDigests = 8
	maxImageLists  = 32
	maxReserved    = 8
)

// ImageInfo is the image_inspect result. It never carries label values.
type ImageInfo struct {
	ID                string   `json:"id"`
	RepoDigests       []string `json:"repo_digests"`
	ExposedPorts      []string `json:"exposed_ports"`
	Volumes           []string `json:"volumes"`
	ReservedLabelKeys []string `json:"reserved_label_keys"`
	// Version is the image's org.opencontainers.image.version label (at most 64
	// bytes): the one label value that leaves the agent, for the auto-update
	// major-version check.
	Version string `json:"version,omitempty"`
	// Engines is what a database image says it runs, by engine (dockerapi.ImageInfo).
	Engines map[string]string `json:"engines,omitempty"`
	// Railpack says that the image was built by Railpack (dockerapi.ImageInfo).
	Railpack bool `json:"railpack,omitempty"`
	// Arch is the processor the image is for, in Docker's words; "" from an older agent.
	Arch string `json:"arch,omitempty"`
}

// CreateArgs is the container_create request: the typed spec (Labels carry the
// five caller keys, never serverdock.instance), the expected static address and
// the expected image id (the one the control plane inspected).
type CreateArgs struct {
	Name    string               `json:"name"`
	Spec    dockerapi.CreateSpec `json:"spec"`
	IP      string               `json:"ip"`
	ImageID string               `json:"image_id"`
}

// CreateResult is the container_create result. Existed is true when Docker
// answered 409 and the container with that name is ours, for this very deploy
// attempt and image.
type CreateResult struct {
	ID      string `json:"id"`
	Existed bool   `json:"existed"`
}

// IDArgs names a container by its full 64-hex id.
type IDArgs struct {
	ID string `json:"id"`
}

// GraceArgs is IDArgs plus a stop grace in seconds (0..MaxGraceS).
type GraceArgs struct {
	ID    string `json:"id"`
	Grace int    `json:"grace"`
}

// Empty is a result with no fields.
type Empty struct{}

// InspectArgs is the request of container_inspect. Volumes asks an enrolled server's agent for
// the volumes the container mounts (only one that lists volume_stream/1 knows the field).
type InspectArgs struct {
	ID      string `json:"id"`
	Volumes bool   `json:"volumes,omitempty"`
}

// ContainerState is the container_inspect result. Labels are ours only.
type ContainerState struct {
	ID           string `json:"id"`
	State        string `json:"state"`
	Running      bool   `json:"running"`
	Restarting   bool   `json:"restarting"`
	ExitCode     int    `json:"exit_code"`
	OOMKilled    bool   `json:"oom_killed"`
	RestartCount int    `json:"restart_count"`
	IP           string `json:"ip"`
	ConfiguredIP string `json:"configured_ip,omitempty"`
	ImageID      string `json:"image_id"`
	StartedAt    string `json:"started_at,omitempty"`
	// Name is the container's Docker name, sent only when the raw name matches the
	// strict name ServerDock gives its containers (plan 0020 D10); otherwise absent.
	Name   string            `json:"name,omitempty"`
	Labels map[string]string `json:"labels"`
	// Owned is true when the container passes the ownership rule: exactly our
	// six labels and nothing dropped.
	Owned bool `json:"owned"`
	// Volumes are the named volumes an owned container mounts (plan 0042), from the local
	// agent, and from an enrolled one that is asked only: ServerDock looks for data its records do not know.
	Volumes []StateVolume `json:"volumes,omitempty"`
	// Process names the extra process (plan 0043) a container is of. From the local agent only:
	// only this server's containers are measured (plan 0067 D6).
	Process string `json:"process,omitempty"`
}

// LabelConvert (the deploy) and LabelConvertService (the service) mark a database helper of an
// upgrade or a password reset (plan 0042). Neither is a service label, so nothing takes a helper
// for the live database.
const (
	LabelConvert        = policy.LabelConvert
	LabelConvertService = policy.LabelConvertService
)

// StateVolume is one named volume of a container.
type StateVolume struct {
	Name   string `json:"name"`
	Target string `json:"target"`
}

// ListedLabels are the four labels of a listed container that vary.
type ListedLabels struct {
	Project string `json:"project"`
	Service string `json:"service"`
	Deploy  string `json:"deploy"`
	Attempt string `json:"attempt"`
}

// ListedContainer is one container_list entry (a container with our instance
// label, in any state). Unowned is true when it fails the ownership rule (an
// extra or odd serverdock.* label): the agent will not stop or remove it, and
// the allocator still counts its address as held.
type ListedContainer struct {
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	ImageID      string       `json:"image_id"`
	State        string       `json:"state"`
	IP           string       `json:"ip,omitempty"`
	ConfiguredIP string       `json:"configured_ip,omitempty"`
	Labels       ListedLabels `json:"labels"`
	Unowned      bool         `json:"unowned,omitempty"`
}

// ListResult is the container_list result. It is always the complete set: the
// op fails (conflict) rather than return a partial list, because the allocator
// and the orphan sweep must never act on a list that is missing containers.
type ListResult struct {
	Containers []ListedContainer `json:"containers"`
}

// PublishedPort is one host port a container publishes.
type PublishedPort struct {
	HostIP        string `json:"host_ip"`
	HostPort      int    `json:"host_port"`
	ContainerPort int    `json:"container_port"`
	Proto         string `json:"proto"`
}

// PublishingContainer is a container that publishes host ports.
type PublishingContainer struct {
	Name  string          `json:"name"`
	Ports []PublishedPort `json:"ports"`
	// PortsTruncated is true when the container publishes more distinct ports
	// than MaxPortsEach (all-interfaces ports are listed first).
	PortsTruncated bool `json:"ports_truncated,omitempty"`
}

// PortsResult is the container_ports result. Truncated means more containers
// than fit: the banner says "and more".
type PortsResult struct {
	Containers []PublishingContainer `json:"containers"`
	Truncated  bool                  `json:"truncated,omitempty"`
}

// NetworkArgs is the network_ensure request. The agent manages one network, the
// one named after its install id; any other name is refused.
type NetworkArgs struct {
	Name   string `json:"name"`
	Subnet string `json:"subnet"`
}

// NetworkResult is the network_ensure result.
type NetworkResult struct {
	ID      string `json:"id"`
	Subnet  string `json:"subnet"`
	Gateway string `json:"gateway"`
}

// UsedAddrs is the network_inspect result: the addresses of the endpoints
// connected to our network now (a stopped container is absent) and the network's
// shape.
type UsedAddrs struct {
	Subnet  string   `json:"subnet"`
	Gateway string   `json:"gateway"`
	IPRange string   `json:"ip_range"`
	Used    []string `json:"used"`
}

// Event is one events line.
type Event struct {
	Action   string `json:"action"`
	ID       string `json:"id"`
	Service  string `json:"service"`
	Deploy   string `json:"deploy"`
	ExitCode string `json:"exit_code"`
	Time     int64  `json:"time"`
}

// EventsOpen is the one progress line the events op sends once Docker's stream
// is open: from then on no event can be missed.
type EventsOpen = Empty

// Health check kinds.
const (
	KindHTTP = "http"
	KindTCP  = "tcp"
	// KindContainer asks what Docker's own health check says; Target is the container's id
	// (run/1).
	KindContainer = "container"
	// HealthStarting begins the answer for a container whose own check has not passed or
	// failed yet.
	HealthStarting = "Docker's health check has not passed yet"
)

// NoHealthCheck is the answer for a container that has no health check of Docker's.
const NoHealthCheck = "the container has no health check"

// HealthArgs is the health_check request. TimeoutMS 0 means MaxHealthMS.
type HealthArgs struct {
	Target    string `json:"target"`
	Kind      string `json:"kind"`
	Path      string `json:"path,omitempty"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
}

// HealthResult is the health_check result. OK is true for a TCP connect, or an
// HTTP status of 200 to 399 (redirects are not followed). Err is a short,
// cleaned reason when OK is false and no status was read.
type HealthResult struct {
	OK     bool   `json:"ok"`
	Status int    `json:"status,omitempty"`
	MS     int    `json:"ms"`
	Err    string `json:"err,omitempty"`
}

// Route pages (the static answers of a route with no upstream).
const (
	PageNotRunning  = "not_running"
	PageMaintenance = "maintenance"
)

// MaxRoutes is the most app routes one proxy_apply carries (the service cap).
const MaxRoutes = 100

// Route is one exposed app: plain HTTP on Port, proxied to Upstream ("ip:port"
// on the app network) or answered with a static Page. Exactly one of the two.
type Route struct {
	Port     int    `json:"port"`
	Upstream string `json:"upstream,omitempty"`
	Page     string `json:"page,omitempty"`
	// Site, Pool and ApplyArgs.Pools are plan 0043's. Pool is the index in Pools of the
	// addresses to share requests between (Upstream stays the first); nil: only Upstream.
	// An agent without instances/1 gets neither Pools nor Pool.
	Site *proxyspec.SiteRef `json:"site,omitempty"`
	Pool *int               `json:"pool,omitempty"`
	// Rules is the 1-based place of the app's site rules in ApplyArgs.Rules; 0: none.
	Rules int `json:"rules,omitempty"`
	// Guard is the service whose protection applies (plan 0040); 0: none. Closed: that policy
	// restricts who may visit, so without it the app answers 503. Only for an agent with
	// agent.CapGuard.
	Guard  int64 `json:"guard,omitempty"`
	Closed bool  `json:"closed,omitempty"`
}

// ApplyArgs is the proxy_apply request: the complete route list.
type ApplyArgs struct {
	Routes []Route `json:"routes"`
	// Pools are the address lists that a route or a domain names (plan 0043).
	Pools [][]string `json:"pools,omitempty"`
	// RetryFailed asks the agent to try again the ports it could not bind. Without
	// it a route change that keeps the same set of ports (plus the failed ones)
	// swaps the agent's route table and loads nothing (plan 0004 step 6b). Additive:
	// an agent that ignores it behaves as step 6.
	RetryFailed bool `json:"retry_failed,omitempty"`
	// Domains, Panel, ACME and Uploaded are the domain part (plan 0006 D13). They are
	// the complete state too: an omitted list means "no domains".
	Domains  []DomainSpec `json:"domains,omitempty"`
	Panel    *PanelSpec   `json:"panel,omitempty"`
	ACME     *ACMESpec    `json:"acme,omitempty"`
	Uploaded []string     `json:"uploaded,omitempty"`
	// Rules are the site rules of the apps that have any (plan 0037), each once however many
	// domains the app has. Sent only to an agent with agent.CapRules: an older one refuses
	// the field.
	Rules []proxyspec.SiteRules `json:"rules,omitempty"`
	// Tunnel: this server has a tunnel (plan 0041). Only for an agent with agent.CapTunnel.
	Tunnel bool `json:"tunnel,omitempty"`
}

// protects reports whether any rule asks for a login.
func (a ApplyArgs) protects() bool {
	for _, r := range a.Rules {
		if len(r.Logins) > 0 {
			return true
		}
	}
	return false
}

// MaxDomains is the most domains one proxy_apply carries (D16).
const MaxDomains = proxyspec.MaxDomains

// DomainSpec is one app domain: its ASCII name and exactly one of an upstream
// ("ip:port" on the app network) and a Page; neither means "not running". Test
// asks for test certificates, Paused leaves the name out of the config (D10a).
type DomainSpec struct {
	Host     string `json:"host"`
	Upstream string `json:"upstream,omitempty"`
	Page     string `json:"page,omitempty"`
	Test     bool   `json:"test,omitempty"`
	Paused   bool   `json:"paused,omitempty"`
	// As in Route.
	Site *proxyspec.SiteRef `json:"site,omitempty"`
	Pool *int               `json:"pool,omitempty"`
	// Rules is as in Route. Redirect sends the whole name to another one instead.
	Rules    int                     `json:"rules,omitempty"`
	Redirect *proxyspec.HostRedirect `json:"redirect,omitempty"`
	// Plan 0041, as in proxyspec.Domain. An agent without dns01/1 gets none of them.
	Challenge string `json:"challenge,omitempty"`
	Via       string `json:"via,omitempty"`
	Proxied   bool   `json:"proxied,omitempty"`
	Block     bool   `json:"block,omitempty"`
	// Plan 0040, as in Route.
	Guard  int64 `json:"guard,omitempty"`
	Closed bool  `json:"closed,omitempty"`
}

// PanelSpec is the panel's own domain and the break-glass switch.
type PanelSpec struct {
	Domain string `json:"domain,omitempty"`
	KeepIP bool   `json:"keep_ip,omitempty"`
	// Paused leaves the panel domain out of automation (the restart budget, D10a); it
	// stays a panel host.
	Paused bool `json:"paused,omitempty"`
	// FailedAt (RFC 3339) is when the control plane last recorded a cert_failed of kind
	// unauthorized, dns or connection for the panel domain. It only seeds the redirect's
	// failure rule (a table value, never part of the config hash).
	FailedAt string `json:"failed_at,omitempty"`
}

// ACMESpec is the certificate-authority part (D9). Everything is optional.
type ACMESpec struct {
	Directory  string `json:"directory,omitempty"`
	Email      string `json:"email,omitempty"`
	CARootFile string `json:"ca_root_file,omitempty"`
	Issuer     string `json:"issuer,omitempty"`
}

// ApplyResult is the proxy_apply result. FailedPorts are the ports Caddy could
// not bind (another program has them); every other route is live.
type ApplyResult struct {
	Applied     bool  `json:"applied"`
	FailedPorts []int `json:"failed_ports"`
	// ConfigError is a fixed sentence when the domain part could not be loaded and
	// the previous one keeps serving (D3); empty otherwise. Loads is how many Caddy
	// loads the apply made.
	ConfigError string `json:"config_error,omitempty"`
	Loads       int    `json:"loads,omitempty"`
	// LeftOut is how many members of pools were left out as not running (remote servers
	// only, plan 0043): the hub then sends the list again with its next change of state.
	LeftOut int `json:"left_out,omitempty"`
	// NoCert are uploaded names left out because this server holds no certificate for them
	// (remote servers only, plan 0046 D).
	NoCert []string `json:"no_cert,omitempty"`
	// Saved and SaveReason (remote servers only, plan 0031 D7) say whether the applied
	// state was written to DATA/proxy-state.json, and why not. Nil: no state file is kept.
	Saved      *bool  `json:"saved,omitempty"`
	SaveReason string `json:"save_reason,omitempty"`
}

// VolumeArgs is the volume_ensure and volume_remove request. Name is the Docker
// volume name, sd-<install id[:8]>-s<service id>-<name> (see VolumeName), and
// Service is the service id it must belong to.
type VolumeArgs struct {
	Name    string `json:"name"`
	Service int64  `json:"service"`
	// MustExist: never create; a missing volume is not_found. MustBeNew: the name must not
	// exist yet. Only volume_ensure takes them, at most one, and each is sent only when true
	// (plan 0042), so an older agent is asked nothing it does not know.
	MustExist bool `json:"must_exist,omitempty"`
	MustBeNew bool `json:"must_be_new,omitempty"`
}

// VolumeResult is the volume_ensure result. Created is false when the volume
// already existed (and passed the ownership check).
//
// Created is ADVISORY (for a log line, say): the agent inspects first and then
// creates, so another creator may have won in between and the flag can be wrong.
// It must never drive cleanup or rollback (never "remove what we created").
//
// One accepted exception (plan 0046): the clean-up of a failed move removes a volume of the
// app that move made only if ensure said Created. The other creator would have to make the
// same name with our three labels, for an app that is seconds old, within the milliseconds
// between the inspect and the create, and only the move itself asks for it.
type VolumeResult struct {
	Name    string `json:"name"`
	Created bool   `json:"created"`
}

// ProjectNetworkArgs is the project_network_ensure request. Name must be
// ProjectNetworkName(install id, Project) and Subnet a canonical IPv4 /25.
type ProjectNetworkArgs struct {
	Name    string `json:"name"`
	Subnet  string `json:"subnet"`
	Project int64  `json:"project"`
	// Avoid are recorded ranges the agent keeps clear of when it picks one (plan 0053).
	Avoid []string `json:"avoid,omitempty"`
}

// ProjectNetworkResult is the project_network_ensure result.
type ProjectNetworkResult struct {
	ID string `json:"id"`
	// Subnet is the /25 of the network. A remote agent picks it itself (plan 0031 D3), so
	// the control plane records what it reports.
	Subnet string `json:"subnet,omitempty"`
}

// NetworkRemoveArgs is the network_remove request: a project network by name.
type NetworkRemoveArgs struct {
	Name string `json:"name"`
}

// Uploaded certificates and certificate state (plan 0006 D13). All four ops are
// local-only.

// CertPutArgs is the tls_cert_put request. KeyPEM is a secret: it is never echoed,
// logged or returned, and the type prints without it.
type CertPutArgs struct {
	Host     string `json:"host"`
	ChainPEM string `json:"chain_pem"`
	KeyPEM   string `json:"key_pem"`
}

// String, GoString and Format keep the key out of any log line or error that prints
// the arguments.
func (a CertPutArgs) String() string   { return "tls_cert_put " + a.Host }
func (a CertPutArgs) GoString() string { return a.String() }
func (a CertPutArgs) Format(f fmt.State, _ rune) {
	_, _ = f.Write([]byte(a.String()))
}

// CertPutResult is the tls_cert_put result: the SHA-256 of the leaf (hex).
type CertPutResult struct {
	SHA256 string `json:"sha256"`
}

// CertDropArgs is the tls_cert_drop request.
type CertDropArgs struct {
	Host string `json:"host"`
}

// CertListed is one tls_cert_list entry.
type CertListed struct {
	Host   string `json:"host"`
	SHA256 string `json:"sha256"`
	// Stale: the proxy holds the entry but does not serve it (the name left the
	// committed part since the put); the control plane puts it again (plan 0006 step 6).
	Stale bool `json:"stale,omitempty"`
}

// CertListResult is the tls_cert_list result: the boot comparison.
type CertListResult struct {
	Certs []CertListed `json:"certs"`
}

// CertStatusArgs is the cert_status request (at most MaxDomains hosts).
type CertStatusArgs struct {
	Hosts []string `json:"hosts"`
	// Failures asks for each name's covering wildcard and last failure too (plan 0041). Sent only to an agent with
	// agent.CapDNS01: an older one refuses the field.
	Failures bool `json:"failures,omitempty"`
}

// HostCertStatus is one cert_status entry: public data only.
type HostCertStatus struct {
	Host      string `json:"host"`
	Source    string `json:"source"` // "upload", "managed" or "none"
	Present   bool   `json:"present"`
	Trusted   bool   `json:"trusted"`
	NotBefore string `json:"not_before,omitempty"` // RFC 3339, UTC
	NotAfter  string `json:"not_after,omitempty"`
	Issuer    string `json:"issuer,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	// CoveredBy is the wildcard whose certificate serves the name while it has none of its
	// own (plan 0041).
	CoveredBy string `json:"covered_by,omitempty"`
	// FailCode and FailedAt (RFC 3339) are the last failed order, only when asked for.
	FailCode string `json:"fail_code,omitempty"`
	FailedAt string `json:"failed_at,omitempty"`
}

// CertStatusResult is the cert_status result.
type CertStatusResult struct {
	Hosts []HostCertStatus `json:"hosts"`
}

// Plan 0046 D, a certificate whose key is made where it is used. No key is in either direction.

// SiteCertRequestArgs asks for a new key and a signing request for exactly Host.
type SiteCertRequestArgs struct {
	Host string `json:"host"`
}

// SiteCertRequestResult is the request, PEM.
type SiteCertRequestResult struct {
	CSR string `json:"csr"`
}

// SiteCertInstallArgs is the signed chain for Host, PEM. An empty chain removes the name.
type SiteCertInstallArgs struct {
	Host  string `json:"host"`
	Chain string `json:"chain,omitempty"`
}

// SiteCertInstallResult acknowledges an install or a removal.
type SiteCertInstallResult struct {
	OK bool `json:"ok"`
}
