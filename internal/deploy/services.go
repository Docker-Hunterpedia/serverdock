package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Docker-Hunterpedia/serverdock/internal/autoupdate"
	"log/slog"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// This file registers the service actions of plan 0004 step 7: projects and
// services (list, get, create, update, set_source, set_public_port, retry_port)
// and system.exposure. No deploy is queued here: services.create refuses
// deploy:true until step 8a, and nothing in this file enqueues a job.
//
// Token powers (plan 0004, QM3a-4 narrowed): the actions that choose WHAT runs
// or WHERE it is exposed (create, set_source, set_public_port, retry_port) need
// admin scope; update needs write and cannot change the repository.

// ExposureTTL is how long system.exposure keeps its answer. The cache is lazy:
// the age is checked on read, and there is no timer.
const ExposureTTL = 30 * time.Second

// exposureErrTTL is how long a failed Docker call is remembered.
const exposureErrTTL = 5 * time.Second

const timeLayout = "2006-01-02T15:04:05.000Z"

// PortLister is what system.exposure asks Docker: *agentops.Client.
type PortLister interface {
	ContainerPorts(ctx context.Context) (agentops.PortsResult, error)
}

// ServiceDeps are what the service actions need.
type ServiceDeps struct {
	// Audit takes the rows about a move itself (RecordMove). Nil: none.
	Audit audit.Appender
	// NetLook asks a server what its Docker can keep apart (plan 0053). Nil: not asked.
	NetLook func(ctx context.Context, server string) (agentops.NetworkSweepResult, error)
	// PreviewKit, when set, is filled for previews (plan 0045).
	PreviewKit *PreviewKit
	// TemplateResets says which variables a copy of a template's project starts over with,
	// by service (plan 0044): what a claim of the first account had written. May be nil.
	TemplateResets func(template string) map[string]map[string]string

	DB     *store.Store
	Routes *Routes
	// Boot opens Routes' boot gate when it is still closed (network_ensure, then
	// Sync): the actions call it before applying a route so that a Docker that was
	// down at start does not leave every later change "not applied". Nil in tests.
	Boot func(ctx context.Context) error
	// Kick asks the reconciler to reconnect now (Reconciler.Kick). ensureRoutes calls it
	// BEFORE Boot, outside Booter's single-flight: the start-up run may be blocked
	// waiting for the first resync, and a joiner would otherwise never skip the back-off.
	// Nil in tests.
	Kick func()
	// StreamUp reports whether the reconciler's events stream is open and resynced
	// (Reconciler.Up); while it is not, no service state is known (◌ unknown). Nil in
	// tests that have no reconciler: the stream is then taken as up.
	StreamUp func() bool
	// NoProxy is true under --proxy=false: there is no embedded proxy to serve an
	// app, so setting a public port is refused with a clear message instead of
	// being saved and never applied.
	NoProxy bool
	// EnsureBound bounds the lazy boot an action may run (default 10 s).
	EnsureBound time.Duration
	// Policy carries --allow-loopback-registry (image references are checked with
	// it here, and again at deploy time).
	Policy policy.Options
	// ReservedPorts are ServerDock's own ports (--agent-listen, --listen,
	// --https-listen): the same list the agent's proxy_apply uses.
	ReservedPorts []int
	// Exposure lists the containers that publish host ports (system.exposure).
	Exposure PortLister
	// Box seals the variables of services.create with env (the master key). Nil makes
	// a create with variables answer 503.
	Box *secretbox.Box
	// Binds are the bind rules (*policy.BindRules); nil, or with no bind root, means
	// bind mounts are off and services.set_volumes refuses a bind entry.
	Binds BindPolicy
	// Containers lists this install's containers (*agentops.Client): the overlap rule
	// counts every container's bind sources. Nil refuses a bind entry (no answer, no save).
	Containers ContainerLister
	// Images looks for a built image before it is deployed again. Nil: the deploy's own
	// pull stage finds out.
	Images ImageLooker
	// Host gives the Docker host's totals (*Engine) for services.set_resources, which
	// refuses a memory or CPU limit above them. Nil: a limit cannot be saved (503); a
	// request that clears the limits needs nothing.
	Host HostFactsSource
	// Hooks are plan 0042's data hooks (nil: none).
	Hooks *DataHooks
	// ResyncApp asks for the resync of one app on its server ("" : this one), so that what
	// should run is started and what should not is removed (plan 0046). Nil in tests.
	ResyncApp func(server string, service int64)
	// Jobs queues deploys (services.deploy, services.create with deploy:true) and
	// cancels them (deploys.cancel): *jobs.Scheduler. Nil means deploys are not
	// available: those actions answer 503.
	Jobs DeployQueue
	// Check runs domains.check (plan 0006 step 9). Nil: the action answers "unavailable".
	Check DomainChecker
	// DomainStore turns the domain actions on (plan 0006). Routes must have its domain
	// part set (Routes.SetDomains); with either missing they answer "not available".
	DomainStore *domainstore.Store
	// DNS is the DNS provider side of the domain actions (plan 0041); nil does nothing.
	DNS *DNS
	// PanelAddrs returns the addresses the panel is reachable on, for the
	// exposure check. It is called only when the cache is refreshed.
	PanelAddrs func() []netip.Addr
	// Builds turns on git sources, builds and webhooks (plan 0007). Nil: those actions
	// do not exist and a git service cannot be created.
	Builds *BuildEngine
	// AutoUpdate is where the auto-update policy actions send their alerts and audit rows
	// (plan 0021). Nil: they still work, without either.
	AutoUpdate *autoupdate.Hub
	// ResolveAlert ends an open alert by key at once (plan 0027, D12: a certificate's expiry
	// alert when it is deleted or its last domain leaves). Nil: the daily check does it.
	ResolveAlert func(key string)
	// Cron runs the scheduled jobs (plan 0037). Nil: they can be saved but do not run here.
	Cron *Cron
	// Gate is the queue-time look at an enrolled server (*Resolver.Check): a deploy, restart or
	// delete of a service on a server that is offline, revoked, pending, too old, changed or
	// still being checked answers 409 with the reason. Nil: a service on another server is refused.
	Gate ServerGate
	// Servers is where a domain of a service on another server is applied and read
	// (*ServerSync). Nil: a domain of such a service is refused.
	Servers DomainServers
	// LogRoot is DATA/deploy-logs: forgetting a service removes <LogRoot>/<service id> (the logs of
	// its deploys are kept on this server). Empty: no logs are kept.
	LogRoot string
	Now     func() time.Time
	Log     *slog.Logger
}

type svcDeps struct {
	ServiceDeps
	exp     exposureCache
	retries retryLimiter
}

type exposureCache struct {
	mu  sync.Mutex // guards at, val and ok; never held across a Docker call
	at  time.Time
	val ExposureOut
	ok  bool
	// errAt is when Docker last failed (valid with errOK): the failure is
	// remembered for exposureErrTTL, so waiters behind a hung Docker do not each
	// make a long call of their own. Age is checked on read; no timer.
	errAt time.Time
	errOK bool
	// sem lets one caller at a time ask Docker; the others wait on it in a select
	// against their own context, so a hung Docker call cannot make them pile up.
	sem chan struct{}
}

// ---- types ----

// ProjectOut is one entry of projects.list.
type ProjectOut struct {
	Name          string `json:"name"`
	Environment   string `json:"environment" doc:"production, or the name of the environment this project is"`
	EnvironmentOf string `json:"environment_of" doc:"the production project this is an environment of; empty for production"`
	Services      int    `json:"services"`
	Title         string `json:"title" doc:"the production project's title; empty when it has none"`
	CreatedAt     string `json:"created_at"`
}

// ProjectsOut is the output of projects.list.
type ProjectsOut struct {
	Projects []ProjectOut `json:"projects"`
}

// HealthIn is the health check of a service, in a request. Every field is
// optional: create fills in defaults, update keeps what it is not given.
type HealthIn struct {
	Kind     string  `json:"kind,omitempty" doc:"http, tcp, running or container (Docker's own health check); default: tcp with a container port, running without"`
	Path     *string `json:"path,omitempty" doc:"http only: starts with /, at most 256 bytes"`
	TimeoutS *int    `json:"timeout_s,omitempty" doc:"5 to 600, default 60"`
	Passes   *int    `json:"passes,omitempty" doc:"consecutive passes, 1 to 10, default 3"`
}

// HealthOut is a service's health check.
type HealthOut struct {
	Kind     string `json:"kind"`
	Path     string `json:"path,omitempty"`
	TimeoutS int    `json:"timeout_s"`
	Passes   int    `json:"passes"`
}

// Warning is something the caller should read though nothing failed.
type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// WarnSharesPanelAddress is the SEC6 warning code (plan 0004, "SEC6").
const WarnSharesPanelAddress = "shares_panel_address"

// ServiceOut is a service as services.get and services.list show it.
type ServiceOut struct {
	Service       string    `json:"service" doc:"<project>/<service>: the name every service action takes"`
	Project       string    `json:"project"`
	Name          string    `json:"name"`
	Environment   string    `json:"environment" doc:"production, or the name of the environment its project is"`
	EnvironmentOf string    `json:"environment_of" doc:"the production project its project is an environment of; empty for production"`
	ImageRef      string    `json:"image_ref" doc:"the image the next deploy uses"`
	ContainerPort *int      `json:"container_port" doc:"the port the app listens on; null for a worker"`
	PublicPort    *int      `json:"public_port" doc:"the host port the proxy serves; null when not exposed"`
	Health        HealthOut `json:"health"`
	Strategy      string    `json:"strategy" doc:"blue_green or stop_first"`
	DrainS        int       `json:"drain_s"`
	StopGraceS    int       `json:"stop_grace_s"`
	KeepVersions  int       `json:"keep_versions" doc:"how many older versions (images) cleanup keeps for rollback besides the live one (1 to 10)"`
	// State is what the control plane sees now: not_deployed, moved, running, restarting,
	// exited, missing, or unknown (the events stream is down, or the first resync
	// has not finished).
	State string `json:"state" doc:"not_deployed, moved (the app runs on another server now and its old version is kept for going back), running, restarting, exited, missing, stopping, stopped, stop_failed, starting, start_failed or unknown (the events stream is down or the first resync has not finished); a static site shows published, or missing while its files are gone"`
	// Stop is set while the service is wanted stopped, and while its last Start failed.
	Stop *StopOut `json:"stop,omitempty" doc:"set while the service is wanted stopped (services.stop), and after a Start that failed"`
	// Lock is set while the service's deploys are locked (plan 0074).
	Lock *LockOut `json:"lock,omitempty" doc:"set while the deploys of the service are locked (services.lock_deploys): no new version goes live until it is lifted"`
	// Static is set for a static site: it has no container.
	Static         *StaticSpec    `json:"static,omitempty" doc:"set for a static site: the folder it publishes and whether unknown paths get index.html"`
	ActiveDeploy   *int           `json:"active_deploy" doc:"the number of the live deploy, if any"`
	LastDeploy     *LastDeployOut `json:"last_deploy" doc:"the newest deploy of any kind and result; null when the service was never deployed"`
	NeedsAttention string         `json:"needs_attention,omitempty"`
	// EnvLost: the variables were deleted with a lost master key (admin reset
	// --forget-app-secrets); deploying is refused until they are saved again.
	EnvLost     bool            `json:"env_lost,omitempty" doc:"the service's environment variables were lost with the master key; save them again before deploying"`
	RestoreHeld bool            `json:"restore_held,omitempty" doc:"ServerDock was restored and this app was not seen running since: what would start by itself waits until services.confirm_restored or a deploy by hand"`
	MoveID      int64           `json:"move_id,omitempty" doc:"set on a moved app, one left by a failed move, and one whose move a restore ended: the move's id in moves.list"`
	MoveLeft    string          `json:"move_left,omitempty" doc:"set on the new app of a move that failed: it starts nothing and is removed, at once or when its server is connected again"`
	RefusedPush *RefusedPushOut `json:"refused_push,omitempty" doc:"a push that started nothing because a restore held the app or a move refused it, until a deploy other than a redeploy or a rollback goes live"`
	PushCheck   *PushCheckOut   `json:"push_check,omitempty" doc:"set when the look for missed pushes after this start found a newer commit, could not ask, or warns about the repository"`
	// DatabaseOpen stands beside NeedsAttention, not in it.
	DatabaseOpen bool `json:"database_open,omitempty" doc:"the database accepted a wrong password over the network: its own access rules let anyone in"`
	// DatabaseUnchecked is set until a recorded database answered the check.
	DatabaseUnchecked bool `json:"database_unchecked,omitempty" doc:"whether the database refuses a wrong password could not be checked yet"`
	// FilesLost is the same for the config files (plan 0038).
	FilesLost bool `json:"files_lost,omitempty" doc:"the service's config files were lost with the master key; save them again before deploying"`
	// Database: made by databases.create, so it is not promoted.
	Database bool `json:"database,omitempty" doc:"the service is a database that ServerDock manages (databases.list)"`
	// Engine of such a database.
	DatabaseEngine string `json:"database_engine,omitempty" doc:"the engine of such a database, as databases.list names it"`
	// DNSName is the name the project's other services reach this one at (its service
	// name: the alias on the project's network). A service gets it at its next deploy.
	DNSName string `json:"dns_name,omitempty" doc:"the name other services of the project reach this one at: its service name. It starts to answer at the service's next deploy; during a blue-green deploy it also answers from the new version until the old one stops"`
	// Volumes are the service's mounts as saved (the ones the next deploy uses); a
	// detached one is not listed.
	Volumes []VolumeOut `json:"volumes,omitempty" doc:"the mounts the next deploy uses (volumes and bind mounts)"`
	// DetachedVolumes are named volumes removed from the service whose data is still on
	// the server (a delete with delete_volumes removes them too). services.get only.
	DetachedVolumes []DetachedVolumeOut `json:"detached_volumes,omitempty" doc:"named volumes that were removed from the service and whose data is kept; a delete with delete_volumes removes them too (services.get only)"`
	// EffectiveStrategy is what the next deploy would run with; it differs from
	// strategy when a writable volume forces stop_first.
	EffectiveStrategy string           `json:"effective_strategy,omitempty" doc:"blue_green or stop_first: what the next deploy runs with (a writable volume forces stop_first)"`
	ContainersWanted  int              `json:"containers_wanted,omitempty" doc:"how many containers the live version has, when it has several and their state is known"`
	ContainersRunning *int             `json:"containers_running,omitempty" doc:"how many of them run now: 2 of 3 running"`
	Instances         []InstanceStatus `json:"instances,omitempty" doc:"each container of the live version, when it has several"`
	RestartEstimateS  int              `json:"restart_estimate_s,omitempty" doc:"about how many seconds a restart of several containers takes, one at a time"`
	Restart           *RestartStatus   `json:"restart,omitempty" doc:"set while a restart of several containers runs"`
	LastRestart       *LastRestart     `json:"last_restart,omitempty" doc:"services.get only: how the last restart ended; left out while one is queued or runs, and when there was none"`
	Replicas          int              `json:"replicas,omitempty" doc:"the saved copies of the web process; left out when it is 1"`
	Processes         []Process        `json:"processes,omitempty" doc:"the saved extra processes; left out when there are none"`
	// PendingChanges names what was changed since the live deploy and applies at the
	// next deploy: environment, storage, memory, cpus, no_new_privileges. Empty when
	// nothing is live.
	PendingChanges []string `json:"pending_changes,omitempty" doc:"what changed since the live deploy and applies at the next deploy: environment, files, storage, memory, cpus, no_new_privileges, command, run_options, shared variables"`
	// The limits as saved (the next deploy uses them; 0 is no limit) and the OOM entry.
	MemoryMB        int  `json:"memory_mb,omitempty" doc:"the memory limit the next deploy uses, in MB; absent when there is none"`
	CPUsMilli       int  `json:"cpus_milli,omitempty" doc:"the CPU limit the next deploy uses, in thousandths of a CPU (500 is half a CPU); absent when there is none"`
	NoNewPrivileges bool `json:"no_new_privileges,omitempty" doc:"the next deploy sets no-new-privileges: a process in the container cannot gain more rights than it started with"`
	// Command is the argv the next deploy runs (plan 0008), unexpanded; absent: the image's own.
	Command []string `json:"command,omitempty" doc:"the argv the next deploy runs instead of the image's own command; $(NAME) names one of the service's variables and is filled in at container create (the value is never shown)"`
	// Run is the run options the next deploy uses (plan 0044); absent: the image's own.
	Run *RunOptions `json:"run,omitempty"`
	// RecentMemoryMB is for the warning and the card of an out-of-memory deploy (plan 0067).
	RecentMemoryMB int `json:"recent_memory_mb,omitempty" doc:"the most memory one container of the app held in the last 7 days, in MB, without the file cache; left out of services.list and when too little was measured"`
	// LastOOMAt is when a process of the service last ran out of memory (the events
	// stream saw it; at most one write a minute). An out-of-memory event during a gap in
	// the stream is missed.
	LastOOMAt string `json:"last_oom_at,omitempty" doc:"when a process of this service last ran out of memory, as the Docker event stream reported it. An event during a gap in the stream is missed"`
	// OOM is the Overview entry: set while it shows, which is until the next successful
	// deploy or for 24 hours, decided when it is read.
	OOM         *OOMOut   `json:"oom,omitempty" doc:"set while the out-of-memory entry shows: until the next successful deploy, or for 24 hours"`
	RoutesStale bool      `json:"routes_stale" doc:"true while the proxy may not match the desired routes (the last apply failed); Try again"`
	RoutesReady bool      `json:"routes_ready" doc:"false until the first container list has finished: no app route is served before that"`
	RouteError  string    `json:"route_error,omitempty" doc:"set when the proxy could not open the public port"`
	Warnings    []Warning `json:"warnings"`
	// Server is the enrolled server the service runs on; "local" for this server.
	Server       string `json:"server" doc:"the server the service runs on: local, or the name of an enrolled server"`
	ClockOffsetS int64  `json:"clock_offset_s,omitempty" doc:"how many seconds the clock of the app's server is ahead of ServerDock's (negative: behind); absent when within 10 seconds or not known"`
	ServerStatus string `json:"server_status,omitempty" doc:"for a service on an enrolled server: connected, offline, revoked, syncing or another reason a deploy would be refused now"`
	// A service on another server shows "unknown" unless that server's current session has finished
	// its sync; the last state this process saw and its age say what was known.
	LastKnownState string `json:"last_known_state,omitempty" doc:"for a service on another server whose state is unknown: the last state ServerDock saw there"`
	StateAgeS      *int64 `json:"state_age_s,omitempty" doc:"how many seconds ago that last state was read (the server's last check)"`
	Metrics        string `json:"metrics,omitempty" doc:"not_available for a service on another server: CPU and memory are not read from it yet"`
	// Domains are the service's domains with their certificate states.
	Domains []DomainOut `json:"domains,omitempty"`
	// AutoUpdate is the service's auto-update policy and whether it can have one (plan
	// 0021).
	AutoUpdate *AutoUpdateOut `json:"auto_update,omitempty" doc:"the auto-update policy: whether the service can have one (available, why_not), its level, window, pause, the update found and the last result"`
	// Git is the service's git source (plan 0007): set when it builds from a
	// repository instead of deploying an image. services.get only.
	// Plan 0037. The rest of the site rules is services.site's.
	Maintenance  bool           `json:"maintenance,omitempty" doc:"maintenance mode is on: visitors see the maintenance page"`
	Protected    bool           `json:"protected,omitempty" doc:"visitors must sign in to open the app"`
	BeforeDeploy *DeployCommand `json:"before_deploy,omitempty" doc:"the command that runs in the new version before it takes traffic; when it fails the deploy stops"`
	AfterDeploy  *DeployCommand `json:"after_deploy,omitempty" doc:"the command that runs once the new version is live; when it fails the version stays and you get an alert"`
	Git          *GitSourceOut  `json:"git,omitempty" doc:"set when the service builds from a git repository (services.get only)"`
	CreatedAt    string         `json:"created_at"`
	UpdatedAt    string         `json:"updated_at"`
}

// OOMOut is the out-of-memory entry of a service. It makes no claim that the
// container restarted.
type OOMOut struct {
	At       string `json:"at" doc:"when the process ran out of memory (UTC)"`
	Deploy   int    `json:"deploy,omitempty" doc:"the number of the deploy whose container was killed; absent when the event named none, in which case nothing is known about its limit"`
	Live     bool   `json:"live,omitempty" doc:"that deploy is the service's live version (false: a candidate or an older version)"`
	MemoryMB int    `json:"memory_mb,omitempty" doc:"the memory limit that deploy ran with; absent when it had none. Only meaningful when deploy is set"`
	// The time around the kill by the clock of the app's server (plan 0069), for logs.search.
	LogsFrom  string `json:"logs_from,omitempty" doc:"from when to read the output before the kill, by the clock of the app's server; absent when that clock differs too much or is not known"`
	LogsUntil string `json:"logs_until,omitempty" doc:"until when"`
}

// LastDeployOut is the newest deploy of a service, enough for a list row and the
// Overview (deploys.get has the rest).
type LastDeployOut struct {
	Number     int    `json:"number"`
	Kind       string `json:"kind" doc:"deploy, redeploy, rollback or auto_update"`
	Status     string `json:"status" doc:"queued, running, succeeded, failed, cancelled or superseded"`
	ReasonCode string `json:"reason_code,omitempty"`
	AppSafe    string `json:"app_safe,omitempty" doc:"yes, no or unknown: did the previous version keep serving?"`
	ImageRef   string `json:"image_ref,omitempty"`
	CreatedAt  string `json:"created_at"`
	FinishedAt string `json:"finished_at,omitempty"`
}

// ServicesOut is the output of services.list.
type ServicesOut struct {
	Services []ServiceOut `json:"services"`
}

// ServiceChangeOut is the output of the actions that change a service. Applied
// is true when the proxy's routes reflect this change: nothing route-related is
// waiting. A change that involves no route (a service without a public port, a
// new tag, a health check) is applied by definition; "Saved. Deploy to apply."
// is the notice for update and set_source, whose effect comes with the next
// deploy. A public port that was set, changed, cleared or retried is applied
// only once the proxy has the list and could open the port. When Applied is
// false, Notice says why, in words for the user, and the change itself was saved.
type ServiceChangeOut struct {
	Service ServiceOut `json:"service"`
	Applied bool       `json:"applied" doc:"the proxy's routes reflect this change (nothing route-related is waiting)"`
	Notice  string     `json:"notice,omitempty"`
	// Deploy is set when services.create was asked to deploy (deploy:true): the
	// first deploy, queued.
	Deploy *DeployOut `json:"deploy,omitempty"`
	// Build is set when services.create made a git service with deploy:true: the
	// first build, queued (it deploys when it succeeds).
	Build *BuildStartOut `json:"build,omitempty"`
}

// ExposedPortOut is one host port a container publishes.
type ExposedPortOut struct {
	HostIP        string `json:"host_ip"`
	HostPort      int    `json:"host_port"`
	ContainerPort int    `json:"container_port"`
	Proto         string `json:"proto"`
}

// ExposedContainerOut is a container ServerDock did not create that publishes
// host ports on the panel's address.
type ExposedContainerOut struct {
	Name           string           `json:"name"`
	Ports          []ExposedPortOut `json:"ports"`
	PortsTruncated bool             `json:"ports_truncated,omitempty"`
}

// ExposureOut is the output of system.exposure.
type ExposureOut struct {
	Containers []ExposedContainerOut `json:"containers"`
	Truncated  bool                  `json:"truncated,omitempty"`
	// CheckedAt is when Docker was asked (the answer is kept for 30 seconds).
	CheckedAt time.Time `json:"checked_at"`
}

// ---- inputs ----

// ServiceRefIn names a service as "<project>/<service>".
type ServiceRefIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
}

// Validate implements actions.Validator.
func (in ServiceRefIn) Validate() error { _, _, err := splitRef(in.Service); return err }

// RedeployIn is the input of services.redeploy.
type RedeployIn struct {
	Start   bool   `json:"start,omitempty" doc:"of a stopped service: also start it. An API token has to say true; what an administrator stopped needs an administrator"`
	Service string `json:"service" doc:"<project>/<service>"`
	Deploy  int    `json:"deploy,omitempty" doc:"the number of the live deploy you saw; when another version runs now, nothing is deployed (409 live_changed). Without it, whatever runs when the call arrives is deployed again"`
}

// Validate implements actions.Validator.
func (in RedeployIn) Validate() error {
	if in.Deploy < 0 {
		return errors.New("deploy is a deploy's number")
	}
	_, _, err := splitRef(in.Service)
	return err
}

// splitRef parses "<project>/<service>".
func splitRef(s string) (project, service string, err error) {
	p, sv, ok := strings.Cut(s, "/")
	if !ok || strings.Contains(sv, "/") {
		return "", "", errors.New("service must look like <project>/<service>")
	}
	if err := policy.ValidateName(p); err != nil {
		return "", "", fmt.Errorf("project: %w", err)
	}
	if err := policy.ValidateName(sv); err != nil {
		return "", "", fmt.Errorf("service: %w", err)
	}
	return p, sv, nil
}

// ServiceCreateIn is the input of services.create.
type ServiceCreateIn struct {
	Project       string    `json:"project"`
	Name          string    `json:"name"`
	ImageRef      string    `json:"image_ref"`
	ContainerPort *int      `json:"container_port,omitempty"`
	PublicPort    *int      `json:"public_port,omitempty" doc:"needs a container port; exposes the app on this host port over plain HTTP"`
	Health        *HealthIn `json:"health,omitempty"`
	Strategy      string    `json:"strategy,omitempty" doc:"blue_green (default) or stop_first"`
	DrainS        *int      `json:"drain_s,omitempty" doc:"10 to 300, default 10"`
	StopGraceS    *int      `json:"stop_grace_s,omitempty" doc:"0 to 300, default 10"`
	KeepVersions  *int      `json:"keep_versions,omitempty" doc:"1 to 10, default 10: how many older versions (images) cleanup keeps for rollback besides the live one"`
	Deploy        bool      `json:"deploy,omitempty" doc:"true queues the service's first deploy right after it is created"`
	Server        string    `json:"server,omitempty" doc:"the enrolled server a new project runs on (default: this server). A project's server is fixed when it is created: naming another one for an existing project is refused. A static site and a public port are for this server only; an image built here is sent to that server, whose agent has to be new enough"`
	Domain        string    `json:"domain,omitempty" doc:"a domain to add with the service (automatic certificate); needs a container port. One transaction and one proxy configuration load"`
	// Env are the service's first variables, saved with the service as env version 1
	// in one transaction (no half-created service). The values are secrets as far as
	// the audit trail is concerned, plain ones too.
	Env []EnvVarIn `json:"env,omitempty" doc:"the service's environment variables (version 1); the same rules as services.env_set, without keep"`
	// Git makes a service that builds from a git repository (plan 0007) instead of
	// deploying image_ref, which must then be empty. With deploy:true the first build
	// is queued; it deploys when it succeeds.
	Git *GitSourceIn `json:"git,omitempty" doc:"build the service from a Dockerfile in this git repository instead of deploying an image (image_ref must then be empty); with deploy:true the first build is queued"`
	// Upload makes a service that has neither yet: "serverdock up" brings its first image.
	Upload bool `json:"upload,omitempty" doc:"make a service without an image or a repository; its first image comes from serverdock up (image_ref, git, server and deploy must then be empty)"`
	// StaticCreate is track 43-C's (static.go).
	StaticCreate
}

// Validate implements actions.Validator. It checks everything that does not
// need the install's options or the database.
func (in ServiceCreateIn) Validate() error {
	if in.Server != "" && !servers.ValidName(in.Server) {
		return errors.New("server: a server name is 1 to 64 letters, digits, '_', '.' or '-'")
	}
	if err := policy.ValidateName(in.Project); err != nil {
		return fmt.Errorf("project: %w", err)
	}
	if err := policy.ValidateName(in.Name); err != nil {
		return fmt.Errorf("name: %w", err)
	}
	if in.Upload && (in.ImageRef != "" || in.Git != nil || in.Server != "" || in.Deploy || in.staticSpec() != nil) {
		return errors.New("upload: give no image_ref, git, server, static or deploy: serverdock up brings the first version")
	}
	if in.Git != nil {
		if in.ImageRef != "" {
			return errors.New("image_ref: leave it empty for a service that builds from git")
		}
		if err := in.Git.Validate(); err != nil {
			return fmt.Errorf("git: %w", err)
		}
		if in.Git.Credential != "" {
			// Choosing where a stored token goes needs a signed-in session
			// (services.set_git_source): the repository's Dockerfile can read it.
			return errors.New("git: attach a stored git token with services.set_git_source (it needs a signed-in session)")
		}
		if in.Git.StatusCredential != "" || in.Git.statusProvider() != "" {
			return errors.New("git: set up commit statuses with services.set_git_source (it needs a signed-in session)")
		}
	} else if _, err := policy.ParseRef(in.ImageRef); err != nil && !in.Upload {
		return fmt.Errorf("image_ref: %w", err)
	}
	if _, err := in.settings(); err != nil {
		return err
	}
	if spec := in.staticSpec(); spec != nil {
		if err := spec.valid(); err != nil {
			return err
		}
		if in.ContainerPort != nil {
			return errors.New("container_port: a static site has no container")
		}
		if in.Server != "" {
			return errors.New("server: a static site runs on this server only")
		}
	}
	if in.Domain != "" {
		if in.ContainerPort == nil && in.staticSpec() == nil {
			return errors.New("domain: a domain needs a container port")
		}
		if strings.HasPrefix(strings.TrimSpace(in.Domain), "*.") {
			return errors.New("domain: a wildcard cannot be given here; create the service, then add the name on its Domains page")
		}
		if _, err := domains.ParseName(in.Domain); err != nil {
			return errors.New("domain: the domain name isn't valid")
		}
	}
	if len(in.Env) == 0 {
		return nil
	}
	vars := make([]policy.EnvVar, len(in.Env))
	for i, v := range in.Env {
		if v.Keep {
			return fmt.Errorf("variable %q: keep needs an existing secret, and a new service has none", shownName(v.Name))
		}
		vars[i] = policy.EnvVar{Name: v.Name, Value: v.Value, Secret: v.Secret}
	}
	return policy.ValidateEnvSet(vars)
}

func (in ServiceCreateIn) target() string { return in.Project + "/" + in.Name }

// svcSettings are the resolved, validated settings of a service.
type svcSettings struct {
	containerPort *int
	health        HealthOut
	strategy      string
	drainS        int
	stopGraceS    int
	keepVersions  int
}

// settings applies the defaults and validates the result.
func (in ServiceCreateIn) settings() (svcSettings, error) {
	s := svcSettings{containerPort: in.ContainerPort, strategy: "blue_green", drainS: 10, stopGraceS: 10, keepVersions: KeepRollbacks}
	if in.ContainerPort != nil {
		if err := policy.ValidateContainerPort(*in.ContainerPort); err != nil {
			return s, err
		}
	}
	if in.PublicPort != nil && in.ContainerPort == nil && in.staticSpec() == nil {
		return s, errors.New("public_port needs a container_port: say which port the app listens on")
	}
	base := HealthOut{Kind: "running", TimeoutS: 60, Passes: 3}
	if in.ContainerPort != nil {
		base.Kind = "tcp"
	}
	h, err := mergeHealth(base, in.Health, in.ContainerPort != nil)
	if err != nil {
		return s, err
	}
	s.health = h
	if in.Strategy != "" {
		s.strategy = in.Strategy
	}
	if err := checkStrategy(s.strategy); err != nil {
		return s, err
	}
	if in.DrainS != nil {
		s.drainS = *in.DrainS
	}
	if in.StopGraceS != nil {
		s.stopGraceS = *in.StopGraceS
	}
	if in.KeepVersions != nil {
		s.keepVersions = *in.KeepVersions
	}
	if err := checkKeepVersions(s.keepVersions); err != nil {
		return s, err
	}
	if err := policy.ValidateDrainS(s.drainS); err != nil {
		return s, err
	}
	return s, policy.ValidateStopGraceS(s.stopGraceS)
}

// LowerKeepMessage is why a token cannot lower versions kept.
const LowerKeepMessage = "lowering versions kept removes rollback images at the next cleanup: it needs a signed-in admin session"

// checkKeepVersions validates the versions-kept setting (plan 0019 D2).
func checkKeepVersions(n int) error {
	if n < 1 || n > KeepRollbacks {
		return fmt.Errorf("keep_versions must be 1 to %d", KeepRollbacks)
	}
	return nil
}

func checkStrategy(s string) error {
	if s != "blue_green" && s != "stop_first" {
		return errors.New("strategy must be blue_green or stop_first")
	}
	return nil
}

// mergeHealth overlays in on base and validates the result. hasPort says
// whether the service has a container port (http and tcp checks need one).
func mergeHealth(base HealthOut, in *HealthIn, hasPort bool) (HealthOut, error) {
	h := base
	if in != nil {
		if in.Kind != "" && in.Kind != h.Kind {
			h.Kind = in.Kind
			if in.Path == nil {
				h.Path = "" // a path belongs to the http kind only
			}
		}
		if in.Path != nil {
			h.Path = *in.Path
		}
		if in.TimeoutS != nil {
			h.TimeoutS = *in.TimeoutS
		}
		if in.Passes != nil {
			h.Passes = *in.Passes
		}
	}
	switch h.Kind {
	case "http":
		if err := policy.ValidateHealthPath(h.Path); err != nil {
			return h, fmt.Errorf("health.path: %w", err)
		}
		if !hasPort {
			return h, errors.New("an http health check needs a container port")
		}
	case "tcp":
		if !hasPort {
			return h, errors.New("a tcp health check needs a container port")
		}
		if h.Path != "" {
			return h, errors.New("health.path is for the http kind only")
		}
	case "running", HealthContainer:
		if h.Path != "" {
			return h, errors.New("health.path is for the http kind only")
		}
	default:
		return h, errors.New("health.kind must be http, tcp, running or container")
	}
	if err := policy.ValidateHealthTimeoutS(h.TimeoutS); err != nil {
		return h, err
	}
	return h, policy.ValidateHealthPasses(h.Passes)
}

// ServiceUpdateIn is the input of services.update: only the fields given change.
type ServiceUpdateIn struct {
	Service       string    `json:"service" doc:"<project>/<service>"`
	ImageRef      *string   `json:"image_ref,omitempty" doc:"another tag or digest of the same repository (changing the repository needs services.set_source)"`
	ContainerPort *int      `json:"container_port,omitempty"`
	Health        *HealthIn `json:"health,omitempty"`
	Strategy      *string   `json:"strategy,omitempty"`
	DrainS        *int      `json:"drain_s,omitempty"`
	StopGraceS    *int      `json:"stop_grace_s,omitempty"`
	KeepVersions  *int      `json:"keep_versions,omitempty" doc:"1 to 10: how many older versions (images) cleanup keeps for rollback besides the live one. A token may raise it; lowering it needs a signed-in admin session, because the next cleanup removes the older images"`
}

// Validate implements actions.Validator.
func (in ServiceUpdateIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.ImageRef == nil && in.ContainerPort == nil && in.Health == nil && in.Strategy == nil && in.DrainS == nil && in.StopGraceS == nil && in.KeepVersions == nil {
		return errors.New("nothing to change: give at least one field")
	}
	if in.ImageRef != nil {
		if _, err := policy.ParseRef(*in.ImageRef); err != nil {
			return fmt.Errorf("image_ref: %w", err)
		}
	}
	if in.ContainerPort != nil {
		if err := policy.ValidateContainerPort(*in.ContainerPort); err != nil {
			return err
		}
	}
	if in.Strategy != nil {
		if err := checkStrategy(*in.Strategy); err != nil {
			return err
		}
	}
	if in.DrainS != nil {
		if err := policy.ValidateDrainS(*in.DrainS); err != nil {
			return err
		}
	}
	if in.StopGraceS != nil {
		if err := policy.ValidateStopGraceS(*in.StopGraceS); err != nil {
			return err
		}
	}
	if in.KeepVersions != nil {
		if err := checkKeepVersions(*in.KeepVersions); err != nil {
			return err
		}
	}
	if h := in.Health; h != nil {
		if h.Kind != "" && h.Kind != "http" && h.Kind != "tcp" && h.Kind != "running" && h.Kind != HealthContainer {
			return errors.New("health.kind must be http, tcp, running or container")
		}
		if h.Path != nil && *h.Path != "" {
			if err := policy.ValidateHealthPath(*h.Path); err != nil {
				return fmt.Errorf("health.path: %w", err)
			}
		}
		if h.TimeoutS != nil {
			if err := policy.ValidateHealthTimeoutS(*h.TimeoutS); err != nil {
				return err
			}
		}
		if h.Passes != nil {
			if err := policy.ValidateHealthPasses(*h.Passes); err != nil {
				return err
			}
		}
	}
	return nil
}

// ServiceSourceIn is the input of services.set_source.
type ServiceSourceIn struct {
	Service  string `json:"service" doc:"<project>/<service>"`
	ImageRef string `json:"image_ref" doc:"the new image, any repository or registry"`
}

// Validate implements actions.Validator.
func (in ServiceSourceIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if _, err := policy.ParseRef(in.ImageRef); err != nil {
		return fmt.Errorf("image_ref: %w", err)
	}
	return nil
}

// PublicPortIn is the input of services.set_public_port: a port to set or
// change, or clear:true to stop exposing the service. Exactly one of the two.
type PublicPortIn struct {
	Service    string `json:"service" doc:"<project>/<service>"`
	PublicPort *int   `json:"public_port,omitempty" doc:"1024 to 65535, never 80, 443 or one of ServerDock's own ports"`
	Clear      bool   `json:"clear,omitempty" doc:"true stops exposing the service"`
}

// Validate implements actions.Validator.
func (in PublicPortIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if (in.PublicPort == nil) == !in.Clear {
		return errors.New("give either public_port or clear:true")
	}
	return nil
}

// ---- registration ----

// RegisterServiceActions registers the step 7 actions. It panics on a missing
// database or Routes (a wiring bug fails at start).
func RegisterServiceActions(r *actions.Registry, deps ServiceDeps) CreateEnvironment {
	if deps.DB == nil || deps.Routes == nil {
		panic("deploy: RegisterServiceActions needs a database and Routes")
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Log == nil {
		deps.Log = slog.New(slog.DiscardHandler)
	}
	d := &svcDeps{ServiceDeps: deps, exp: exposureCache{sem: make(chan struct{}, 1)}}
	if deps.PreviewKit != nil {
		deps.PreviewKit.d = d
	}
	r.SetGuard(d.heldGuard) // an adoption's services (plan 0044)
	registerConfirmRestored(r, d)
	r.SetGuard(d.moveGuard) // plan 0046 A
	registerMoveActions(r, d)
	refTarget := func(in ServiceRefIn) string { return in.Service }

	actions.Register(r, actions.Def[actions.None, ProjectsOut]{
		Name: "projects.list", Summary: "List the projects and how many services each has.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (ProjectsOut, error) { return d.projects(ctx) },
	})
	actions.Register(r, actions.Def[actions.None, ServicesOut]{
		Name: "services.list", Summary: "List the services with their state, live deploy, route problems and warnings.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, c actions.Call, _ actions.None) (ServicesOut, error) {
			out, err := d.list(ctx)
			for i := range out.Services {
				d.nameLocker(ctx, c.Actor, &out.Services[i])
			}
			return out, err
		},
	})
	actions.Register(r, actions.Def[ServiceRefIn, ServiceOut]{
		Name: "services.get", Summary: "One service: settings, state, live deploy, route problems and warnings.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, c actions.Call, in ServiceRefIn) (ServiceOut, error) {
			row, err := d.load(ctx, d.DB.R, in.Service)
			if err != nil {
				return ServiceOut{}, err
			}
			o, err := d.out(ctx, row)
			if err == nil {
				d.nameLocker(ctx, c.Actor, &o)
			}
			if err != nil || o.Restart != nil {
				return o, err
			}
			o.LastRestart, err = d.lastRestart(ctx, row.id)
			return o, err
		},
	})
	d.registerAutoUpdate(r)
	registerInvestigate(r, d)
	registerPromoteActions(r, d)
	registerEnvironmentActions(r, d)
	registerProjectDelete(r, d)
	actions.Register(r, actions.Def[ServiceCreateIn, ServiceChangeOut]{
		Name: "services.create", Summary: "Create a service from an image (creates the project if it is new). With deploy:true it also queues the first deploy.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: ServiceCreateIn.target,
		Execute: func(ctx context.Context, c actions.Call, in ServiceCreateIn) (ServiceChangeOut, error) {
			return d.create(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[ServiceUpdateIn, ServiceChangeOut]{
		Name: "services.update", Summary: "Change a service's health check, strategy, timings, container port or image tag (the same repository only). Takes effect at the next deploy.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: func(in ServiceUpdateIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in ServiceUpdateIn) (ServiceChangeOut, error) {
			return d.update(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[SetVolumesIn, ServiceChangeOut]{
		Name: "services.set_volumes", Summary: "Set a service's named volumes and bind mounts (the complete list). A volume that is left out is detached and its data kept; a writable one makes the service's deploys stop-first. Takes effect at the next deploy. Needs a signed-in session; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in SetVolumesIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in SetVolumesIn) (ServiceChangeOut, error) {
			return d.setVolumes(ctx, in)
		},
	})
	actions.Register(r, actions.Def[SetResourcesIn, ServiceChangeOut]{
		Name: "services.set_resources", Summary: "Set a service's memory limit, CPU limit and no-new-privileges switch (the complete set: a limit that is left out is removed). Takes effect at the next deploy. A limit above the host's memory or CPUs is refused.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in SetResourcesIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in SetResourcesIn) (ServiceChangeOut, error) {
			return d.setResources(ctx, in)
		},
	})
	registerSetCommand(r, d)
	registerSetRunOptions(r, d)
	registerProcessActions(r, d)
	registerStaticActions(r, d)
	registerPortActions(r, d)
	registerDatabaseAccess(r, d)
	registerDeployCommandActions(r, d)
	registerFileActions(r, d)
	registerSiteActions(r, d)
	registerCronActions(r, d)
	registerOneOffActions(r, d)
	actions.Register(r, actions.Def[ServiceSourceIn, ServiceChangeOut]{
		Name: "services.set_source", Summary: "Change which image repository or registry a service deploys. Takes effect at the next deploy.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in ServiceSourceIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in ServiceSourceIn) (ServiceChangeOut, error) {
			return d.setSource(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[PublicPortIn, ServiceChangeOut]{
		Name: "services.set_public_port", Summary: "Set, change or clear the host port the proxy serves a service on. Applies now and exposes the app on this server's address over plain HTTP.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in PublicPortIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in PublicPortIn) (ServiceChangeOut, error) {
			return d.setPublicPort(ctx, in)
		},
	})
	actions.Register(r, actions.Def[ServiceRefIn, ServiceChangeOut]{
		Name: "services.retry_port", Summary: "Try again: send the route list to the proxy again (after another program let go of a port, or a change was not applied). Same power as services.set_public_port.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: refTarget,
		Execute: func(ctx context.Context, _ actions.Call, in ServiceRefIn) (ServiceChangeOut, error) {
			return d.retryPort(ctx, in)
		},
	})
	registerDeployActions(r, d)
	if deps.Builds != nil {
		registerBuildActions(r, d, deps.Builds)
		registerGitTokenActions(r, deps.Builds)
		registerWebhookActions(r, d, deps.Builds)
	}
	registerDomainActions(r, d)
	registerCertificateActions(r, d)
	registerACMEActions(r, d)
	registerPanelActions(r, d)
	registerDomainCheck(r, d)
	actions.Register(r, actions.Def[actions.None, ExposureOut]{
		Name: "system.exposure", Summary: "Containers ServerDock did not create that publish host ports on the panel's address (SEC6). Kept for 30 seconds.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (ExposureOut, error) { return d.exposure(ctx) },
	})
	return d.createEnvironment
}

// ---- reading ----

const serviceCols = `s.id, p.name, s.name, s.image_ref, s.container_port, s.public_port, s.health_kind, s.health_path,
	s.health_timeout_s, s.health_passes, s.strategy, s.drain_s, s.stop_grace_s,
	s.active_deploy_id, d.number, d.ip, s.needs_attention, s.created_at, s.updated_at,
	ld.number, ld.kind, ld.status, ld.reason_code, ld.app_safe, json_extract(ld.snapshot_json, '$.image_ref'), ld.created_at, ld.finished_at,
	d.snapshot_json, s.env_lost, s.memory_mb, s.cpus_milli, s.no_new_privileges, s.env_version_id, ev.version,
	s.last_oom_at, (SELECT MAX(x.finished_at) FROM deploys x WHERE x.service_id = s.id AND x.status = 'succeeded'),
	s.last_oom_deploy_id, od.number, od.snapshot_json, s.command_json, s.keep_versions, p.server_name,
	s.maintenance, s.maintenance_message, s.before_deploy_json, s.after_deploy_json, (SELECT COUNT(*) FROM site_logins sl WHERE sl.service_id = s.id),
	s.file_version_id, s.files_lost, COALESCE((SELECT engine FROM databases db WHERE db.service_id = s.id), ''),
	p.environment, COALESCE(p.environment_of, ''), s.replicas, s.processes_json, s.static_json, s.database_open, EXISTS(SELECT 1 FROM databases db WHERE db.service_id = s.id AND db.open_unchecked), s.run_json, ` + instancesColumn + `,
	EXISTS(SELECT 1 FROM app_moves m WHERE m.from_service_id = s.id AND m.state IN ` + appWaits + `), s.restore_hold,
	(SELECT COALESCE(m.to_server, '') FROM app_moves m WHERE m.to_service_id = s.id AND m.state = 'failed' AND m.reason_code IS NOT 'restored' LIMIT 1),
	s.refused_push_at, s.refused_push_commit, s.refused_push_reason,
	(SELECT m.id FROM app_moves m WHERE m.from_service_id = s.id AND (m.state = 'switched' AND m.mode = 'move' OR m.state = 'failed' AND m.reason_code = 'restored')
		OR m.to_service_id = s.id AND m.state = 'failed' ORDER BY m.id DESC LIMIT 1),
	s.stopped_at, s.stopped_by_admin, s.refused_push_stopped, ` + restoredStop + `,
	s.locked_at, COALESCE(s.lock_reason, ''), COALESCE(s.locked_by, ''), s.locked_by_admin, s.refused_push_locked,
	(SELECT j.kind || char(31) || j.state || char(31) || EXISTS(SELECT 1 FROM jobs k WHERE k.lock_key = j.lock_key AND k.id > j.id
		AND k.state = 'succeeded' AND k.kind IN ('deploy', 'restart', 'data_deploy')) || char(31) || COALESCE(j.error, '') FROM jobs j WHERE j.lock_key = 'service:' || s.id
		AND j.kind IN ('service_stop', 'service_start') ORDER BY j.id DESC LIMIT 1),
	(SELECT j.kind FROM jobs j WHERE j.lock_key = 'service:' || s.id AND j.state = 'running' LIMIT 1),
	EXISTS(SELECT 1 FROM jobs j WHERE j.lock_key = 'service:' || s.id AND j.kind = 'deploy' AND j.state IN ('queued', 'running') AND j.id > s.stop_job_id)`

const serviceFrom = ` FROM services s JOIN projects p ON p.id = s.project_id LEFT JOIN deploys d ON d.id = s.active_deploy_id
	LEFT JOIN service_env_versions ev ON ev.id = s.env_version_id AND ev.service_id = s.id
	LEFT JOIN deploys od ON od.id = s.last_oom_deploy_id AND od.service_id = s.id
	LEFT JOIN deploys ld ON ld.id = (SELECT x.id FROM deploys x WHERE x.service_id = s.id ORDER BY x.number DESC LIMIT 1)`

// svcRow is a service row.
type svcRow struct {
	id                         int64
	project, name, imageRef    string
	containerPort, publicPort  sql.NullInt64
	healthKind                 string
	healthPath                 sql.NullString
	timeoutS, passes           int
	strategy                   string
	drainS, graceS             int
	activeDeploy, activeNumber sql.NullInt64
	activeIP, attention        sql.NullString
	created, updated           string
	last                       lastRow
	// M3b: what the live deploy's snapshot records (activeSnap, "" when none is live)
	// and the configuration now, for pending_changes and effective_strategy.
	activeSnap sql.NullString
	envLost    bool
	memoryMB   sql.NullInt64
	cpusMilli  sql.NullInt64
	nnp        bool
	envID      sql.NullInt64
	envNumber  sql.NullInt64
	// lastOOM is services.last_oom_at; lastOK is when the service's newest succeeded
	// deploy finished (the OOM entry hides after it).
	lastOOM, lastOK sql.NullString
	// oomDeploy is the deploy whose container was killed, with its number and snapshot.
	oomDeploy, oomNumber sql.NullInt64
	oomSnap              sql.NullString
	// command is services.command_json (plan 0008).
	command sql.NullString
	// Plan 0043.
	replicas          int
	processes, static sql.NullString
	run               sql.NullString // services.run_json (plan 0044)
	instances         sql.NullString // instancesColumn
	// keepVersions is services.keep_versions (plan 0019).
	keepVersions int
	// server is projects.server_name: null when the service runs on this server.
	server sql.NullString
	// Plan 0037: maintenance mode, the commands around a deploy, how many logins protect the app.
	maintenance               bool
	maintenanceMsg            string
	beforeDeploy, afterDeploy sql.NullString
	logins                    int
	// Plan 0038: the config files.
	fileID       sql.NullInt64
	filesLost    bool
	database     bool
	engine       string
	databaseOpen bool // services.database_open (plan 0042)
	unchecked    bool // databases.open_unchecked (plan 0044)
	// Plan 0039: the project's environment.
	environment, environmentOf string
	// Plan 0046: the app was moved and is kept for the way back; a restore holds it.
	moved, restoreHeld bool
	// leftOn is set for the new app of a failed move: its server, "" is this one.
	leftOn sql.NullString
	// A push that started nothing (refusedpush.go).
	refusedAt, refusedCommit, refusedReason sql.NullString
	// moveID is the move that says why the app is moved, left behind or restored.
	moveID sql.NullInt64
	// Plan 0052: the wanted state, the newest Stop or Start job (its kind, state and error),
	// the kind of the job that runs now, and whether a deploy queued after the Stop waits or runs.
	stoppedAt, power, runningJob               sql.NullString
	stoppedByAdmin, refusedStopped, startingUp bool
	restoredStop                               bool
	// Plan 0074: the deploy lock, and whether it is why a push started nothing.
	lockedAt                     sql.NullString
	lockReason, lockedBy         string
	lockedByAdmin, refusedLocked bool
}

// lastRow is the newest deploy of a service (every field null when there is none).
type lastRow struct {
	number                                      sql.NullInt64
	kind, status, reasonCode, appSafe, imageRef sql.NullString
	created, finished                           sql.NullString
}

type rowScanner interface{ Scan(dest ...any) error }

func scanService(s rowScanner) (svcRow, error) {
	var r svcRow
	var lost, nnp, maint int
	err := s.Scan(&r.id, &r.project, &r.name, &r.imageRef, &r.containerPort, &r.publicPort, &r.healthKind, &r.healthPath,
		&r.timeoutS, &r.passes, &r.strategy, &r.drainS, &r.graceS, &r.activeDeploy, &r.activeNumber, &r.activeIP, &r.attention, &r.created, &r.updated,
		&r.last.number, &r.last.kind, &r.last.status, &r.last.reasonCode, &r.last.appSafe, &r.last.imageRef, &r.last.created, &r.last.finished,
		&r.activeSnap, &lost, &r.memoryMB, &r.cpusMilli, &nnp, &r.envID, &r.envNumber, &r.lastOOM, &r.lastOK, &r.oomDeploy, &r.oomNumber, &r.oomSnap, &r.command, &r.keepVersions, &r.server,
		&maint, &r.maintenanceMsg, &r.beforeDeploy, &r.afterDeploy, &r.logins, &r.fileID, &r.filesLost, &r.engine,
		&r.environment, &r.environmentOf, &r.replicas, &r.processes, &r.static, &r.databaseOpen, &r.unchecked, &r.run, &r.instances, &r.moved, &r.restoreHeld, &r.leftOn, &r.refusedAt, &r.refusedCommit, &r.refusedReason, &r.moveID,
		&r.stoppedAt, &r.stoppedByAdmin, &r.refusedStopped, &r.restoredStop,
		&r.lockedAt, &r.lockReason, &r.lockedBy, &r.lockedByAdmin, &r.refusedLocked, &r.power, &r.runningJob, &r.startingUp)
	r.envLost, r.nnp, r.maintenance = lost == 1, nnp == 1, maint == 1
	r.database = r.engine != ""
	if r.database { // plan 0042: the older ones too
		r.timeoutS = max(r.timeoutS, databaseHealthTimeoutS)
	}
	return r, err
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// load reads one service by "<project>/<service>".
func (d *svcDeps) load(ctx context.Context, q rowQuerier, ref string) (svcRow, error) {
	project, name, err := splitRef(ref)
	if err != nil {
		return svcRow{}, actions.InvalidInput("%v", err)
	}
	r, err := scanService(q.QueryRowContext(ctx, `SELECT `+serviceCols+serviceFrom+` WHERE p.name = ? AND s.name = ?`, project, name))
	if errors.Is(err, sql.ErrNoRows) {
		return svcRow{}, actions.NotFound("no service %s/%s", project, name)
	}
	return r, err
}

func intPtr(n sql.NullInt64) *int {
	if !n.Valid {
		return nil
	}
	v := int(n.Int64)
	return &v
}

// out turns a row into the API shape, with the state and the warnings.
func (d *svcDeps) out(ctx context.Context, r svcRow) (ServiceOut, error) {
	mounts, err := loadMounts(ctx, d.DB.R, r.id)
	if err != nil {
		return ServiceOut{}, err
	}
	o := d.outWith(ctx, r, mounts)
	rows, err := d.DB.R.QueryContext(ctx, `SELECT name, target FROM service_volumes WHERE service_id = ? AND kind = 'volume' AND detached_at IS NOT NULL ORDER BY id`, r.id)
	if err != nil {
		return ServiceOut{}, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var v DetachedVolumeOut
		if err := rows.Scan(&v.Name, &v.Target); err != nil {
			return ServiceOut{}, err
		}
		if !seen[v.Name] {
			seen[v.Name] = true
			o.DetachedVolumes = append(o.DetachedVolumes, v)
		}
	}
	if err := rows.Err(); err != nil {
		return ServiceOut{}, err
	}
	rows.Close() // before fillDomains reads: the reader pool has two connections
	d.fillDomains(ctx, []*ServiceOut{&o})
	if err := d.fillAutoUpdate(ctx, []svcRow{r}, []*ServiceOut{&o}); err != nil {
		return ServiceOut{}, err
	}
	if err := d.fillPushChecks(ctx, []svcRow{r}, []*ServiceOut{&o}); err != nil {
		return ServiceOut{}, err
	}
	if d.Builds != nil {
		g, ok, err := loadGit(ctx, d.DB.R, r.id)
		if err != nil {
			return ServiceOut{}, err
		}
		if ok {
			o.Git = g.out()
		}
	}
	// Every answer with the whole service says it, so that no dialog loses the warning after
	// another setting was saved; services.list does not (plan 0067 D10).
	d.fillMemoryUse(ctx, &o, r.id)
	return o, nil
}

// DetachedVolumeOut is a volume removed from a service, its data kept.
type DetachedVolumeOut struct {
	Name   string `json:"name" doc:"the volume's short name"`
	Target string `json:"target" doc:"where it appeared inside the container"`
}

// frozenOf is the service's configuration as its row (and its mounts) say, with no
// further query.
func frozenOf(r svcRow, mounts []SnapMount) frozen {
	// Like the command, what cannot be read is shown as not set; a deploy refuses it.
	var processes []Process
	var static *StaticSpec
	if r.processes.Valid {
		_ = json.Unmarshal([]byte(r.processes.String), &processes)
	}
	if r.static.Valid {
		_ = json.Unmarshal([]byte(r.static.String), &static)
	}
	run, _ := parseRunOptions(r.run)
	preload := ""
	if r.engine != "" {
		preload = preloadOf(r.activeSnap.String)
	}
	return frozen{run: run, replicas: r.replicas, processes: processes, static: static, envID: r.envID.Int64, envNumber: int(r.envNumber.Int64), lost: r.envLost, mounts: mounts,
		memoryMB: int(r.memoryMB.Int64), cpusMilli: int(r.cpusMilli.Int64), nnp: r.nnp, command: commandOf(r.command), preload: preload,
		before: storedDeployCommand(r.beforeDeploy), after: storedDeployCommand(r.afterDeploy),
		fileID: r.fileID.Int64, filesLost: r.filesLost}
}

// outWith is out with the service's mounts already read (services.list reads them
// for every service in one query, after its own cursor is closed).
func (d *svcDeps) outWith(ctx context.Context, r svcRow, mounts []SnapMount) ServiceOut {
	o := ServiceOut{
		Service: r.project + "/" + r.name, Project: r.project, Name: r.name, ImageRef: r.imageRef,
		Environment: r.environment, EnvironmentOf: r.environmentOf,
		ContainerPort: intPtr(r.containerPort), PublicPort: intPtr(r.publicPort),
		Health:   HealthOut{Kind: r.healthKind, Path: r.healthPath.String, TimeoutS: r.timeoutS, Passes: r.passes},
		Strategy: r.strategy, DrainS: r.drainS, StopGraceS: r.graceS, KeepVersions: r.keepVersions,
		ActiveDeploy: intPtr(r.activeNumber), NeedsAttention: r.attention.String,
		RoutesReady: d.Routes.Ready(), RoutesStale: d.Routes.Stale(), Warnings: []Warning{}, CreatedAt: r.created, UpdatedAt: r.updated,
	}
	o.Server = "local"
	if r.server.Valid {
		o.State, o.LastKnownState, o.StateAgeS = d.remoteState(ctx, r)
	} else {
		o.State = d.state(r)
		// Another reason stays as it is: the state says "missing" whatever the reason says.
		if o.NeedsAttention == "" && r.static.Valid && d.Routes.State().FilesGone(r.id) {
			o.NeedsAttention = AttentionSiteMissing
		}
	}
	d.powerState(ctx, &o, r)
	d.fillInstances(ctx, &o, r)
	if r.server.Valid {
		o.Server = r.server.String
		o.Metrics = "not_available"
		o.ServerStatus = d.serverStatus(r.server.String)
	}
	var offset time.Duration
	offsetKnown := !r.server.Valid
	if r.server.Valid && d.Servers != nil {
		v := d.Servers.View(ctx, r.server.String)
		offset, offsetKnown = v.Offset, v.OffsetKnown
		if offsetKnown && offset.Abs() > 10*time.Second {
			o.ClockOffsetS = int64(offset / time.Second)
		}
	}
	o.EnvLost, o.FilesLost, o.Database = r.envLost, r.filesLost, r.database
	o.DatabaseEngine = r.engine
	o.RestoreHeld = r.restoreHeld
	if r.refusedAt.Valid {
		o.RefusedPush = &RefusedPushOut{At: r.refusedAt.String, Commit: r.refusedCommit.String, Reason: r.refusedReason.String}
		if r.refusedStopped {
			o.RefusedPush.Reason = RefusedStopped
		}
		if r.refusedLocked {
			o.RefusedPush.Reason = RefusedLocked
		}
	}
	if r.lockedAt.Valid {
		o.Lock = &LockOut{At: r.lockedAt.String, ByAdmin: r.lockedByAdmin, Reason: r.lockReason, byID: r.lockedBy}
	}
	o.MoveID = r.moveID.Int64
	if r.leftOn.Valid {
		o.MoveLeft = "from a move that failed, will be removed"
		if r.leftOn.String != "" {
			o.MoveLeft += " when " + agent.CleanText(r.leftOn.String, 64) + " is back"
		}
	}
	// Before the first deploy there is nothing to check.
	o.DatabaseOpen, o.DatabaseUnchecked = r.databaseOpen, r.unchecked && r.activeDeploy.Valid
	o.Volumes = volumesOf(mounts)
	o.DNSName = r.name
	o.EffectiveStrategy = r.strategy
	f := frozenOf(r, mounts)
	o.EffectiveStrategy, _ = effectiveStrategy(r.strategy, f.mounts)
	o.PendingChanges = pendingChanges(d.asTheFileSays(ctx, r.id, f, r.activeSnap), r.activeSnap)
	if pending, _ := sharedPending(ctx, d.DB.R, d.Box, r.id, r.activeSnap); pending {
		o.PendingChanges = append(o.PendingChanges, "shared variables")
	}
	o.MemoryMB, o.CPUsMilli, o.NoNewPrivileges = f.memoryMB, f.cpusMilli, f.nnp
	if f.replicas > 1 {
		o.Replicas = f.replicas
	}
	o.Processes = f.processes
	o.Static = f.static
	o.Command = f.command
	o.Run = f.run
	o.Maintenance, o.Protected = r.maintenance, r.logins > 0
	o.BeforeDeploy, o.AfterDeploy = f.before, f.after
	if r.lastOOM.Valid {
		o.LastOOMAt = r.lastOOM.String
		if at, ok := OOMEntry(r.lastOOM.String, r.lastOK.String, d.Now()); ok {
			o.OOM = oomOut(r, at)
			if from, until, ok := crashWindow(at, offset, offsetKnown); ok {
				o.OOM.LogsFrom, o.OOM.LogsUntil = from.UTC().Format(timeLayout), until.UTC().Format(timeLayout)
			}
		}
	}
	if r.last.number.Valid {
		o.LastDeploy = &LastDeployOut{Number: int(r.last.number.Int64), Kind: r.last.kind.String, Status: r.last.status.String,
			ReasonCode: r.last.reasonCode.String, AppSafe: r.last.appSafe.String, ImageRef: r.last.imageRef.String,
			CreatedAt: r.last.created.String, FinishedAt: r.last.finished.String}
	}
	if r.publicPort.Valid {
		port := int(r.publicPort.Int64)
		o.RouteError = d.Routes.BindStatus(port)
		if o.RouteError == "" && d.Routes.Stale() {
			o.RouteError = StaleMessage
		}
		o.Warnings = append(o.Warnings, Warning{Code: WarnSharesPanelAddress, Message: SharesPanelAddressMessage(port)})
	}
	return o
}

// oomOut names the killed container's deploy: its number, whether it is the live version,
// and the memory limit ITS snapshot carried. When the event named no deploy (or the deploy
// is gone, or its snapshot cannot be read) nothing is claimed about the limit: Deploy is 0
// and MemoryMB is 0, and a reader must not take that for "no limit".
func oomOut(r svcRow, at time.Time) *OOMOut {
	o := &OOMOut{At: at.UTC().Format(timeLayout)}
	if !r.oomDeploy.Valid || !r.oomNumber.Valid || !r.oomSnap.Valid {
		return o
	}
	snap, err := ParseSnapshot(r.oomSnap.String)
	if err != nil {
		return o
	}
	o.Deploy = int(r.oomNumber.Int64)
	o.MemoryMB = snap.MemoryMB
	o.Live = r.activeDeploy.Valid && r.activeDeploy.Int64 == r.oomDeploy.Int64
	return o
}

// pendingChanges compares the service's configuration now with the live deploy's
// snapshot (not with the previous deploy: a variable saved and saved back is no
// change). Nothing live, or a snapshot that cannot be read, means no comparison.
func pendingChanges(f frozen, active sql.NullString) []string {
	out := []string{}
	if !active.Valid {
		return out
	}
	snap, err := ParseSnapshot(active.String)
	if err != nil {
		return out
	}
	if f.envID != snap.EnvVersionID {
		out = append(out, "environment")
	}
	if f.fileID != snap.FileVersionID {
		out = append(out, "files")
	}
	same := len(f.mounts) == len(snap.Mounts)
	for i := 0; same && i < len(f.mounts); i++ {
		same = f.mounts[i] == snap.Mounts[i]
	}
	if !same {
		out = append(out, "storage")
	}
	if f.memoryMB != snap.MemoryMB {
		out = append(out, "memory")
	}
	if f.cpusMilli != snap.CPUsMilli {
		out = append(out, "cpus")
	}
	if f.nnp != snap.NoNewPrivileges {
		out = append(out, "no_new_privileges")
	}
	if !slices.Equal(f.argv(), snap.Command) {
		out = append(out, "command")
	}
	if !f.run.equal(snap.Run) {
		out = append(out, "run_options")
	}
	if max(f.replicas, 1) != max(snap.Replicas, 1) {
		out = append(out, "copies")
	}
	if !slices.EqualFunc(f.processes, snap.Processes, Process.equal) {
		out = append(out, "processes")
	}
	if !f.static.equal(snap.Static) {
		out = append(out, "static")
	}
	return out
}

// SharesPanelAddressMessage is the SEC6 wording (plan 0004). The action layer
// knows no host name (the panel may be reached by IP, name or tunnel), so the
// message says "this server's address" and the SPA adds the one it was opened on.
func SharesPanelAddressMessage(port int) string {
	return fmt.Sprintf("This app is reachable on the same address as the panel, on port %d. "+
		"Browsers share cookies by host name, not by port. ServerDock serves this app over plain HTTP, "+
		"so the panel's secure cookies are never sent to it. Don't run any other HTTPS service on this address. "+
		"Once domains arrive, give the panel and your apps their own names.", port)
}

// fillInstances lists the containers of a live version that has several, and counts the ones
// that run. It needs a state that was read now: for unknown there is nothing to count.
func (d *svcDeps) fillInstances(ctx context.Context, o *ServiceOut, r svcRow) {
	wanted := parseInstances(r.instances.String)
	if len(wanted) < 2 || o.State == ServiceUnknown || !r.activeDeploy.Valid || r.stoppedAt.Valid { // a stopped service is not "0 of 2 running"
		return
	}
	routes := d.Routes
	if r.server.Valid {
		if routes = d.Servers.View(ctx, r.server.String).Routes; routes == nil {
			return
		}
	}
	o.Instances = instanceStatuses(routes.State().snapshot(), r.id, r.activeDeploy.Int64, wanted)
	if at, ok := routes.restartOf(r.id); ok {
		o.Restart = &RestartStatus{Container: at.container, Of: at.of}
		for i, w := range wanted {
			if w.ip == at.resting {
				o.Instances[i].Visitors = VisitorsResting
			}
		}
	}
	running := runningCount(o.Instances)
	o.ContainersWanted, o.ContainersRunning = len(wanted), &running
	o.RestartEstimateS = restartEstimate(ctx, d.DB.R, r.id, wanted, o.DrainS)
}

// notRunning is the state of a service without a live version.
func notRunning(r svcRow) string {
	if r.moved {
		return "moved"
	}
	return "not_deployed"
}

// state is the service's state as the control plane sees it: from the state map
// (a container of this service and its live deploy at the deploy's address).
func (d *svcDeps) state(r svcRow) string {
	if !r.activeDeploy.Valid {
		return notRunning(r)
	}
	if d.StreamUp != nil && !d.StreamUp() {
		return ServiceUnknown
	}
	return stateFromMap(d.Routes, r)
}

// remoteState is the state of a service on an enrolled server (plan 0031 R-1): read from THAT
// server's state map, and only while its current session has finished its sync. Otherwise the
// state is unknown, with the last state this process knew and how old it is (the age of the last
// sync; none when the server has not synced since the start). It never shows this server's map.
func (d *svcDeps) remoteState(ctx context.Context, r svcRow) (state, last string, ageS *int64) {
	if !r.activeDeploy.Valid {
		return notRunning(r), "", nil
	}
	if d.Servers == nil {
		return ServiceUnknown, "", nil
	}
	v := d.Servers.View(ctx, r.server.String)
	if v.Routes == nil {
		return ServiceUnknown, "", nil
	}
	if v.Synced {
		return stateFromMap(v.Routes, r), "", nil
	}
	if v.AsOf.IsZero() || !v.Routes.Ready() {
		return ServiceUnknown, "", nil
	}
	age := int64(d.Now().Sub(v.AsOf).Seconds())
	if age < 0 {
		age = 0
	}
	return ServiceUnknown, stateFromMap(v.Routes, r), &age
}

// stateFromMap derives a service's state from one server's state map.
func stateFromMap(routes *Routes, r svcRow) string {
	if !routes.Ready() || routes.State().Unknown(r.id) {
		return ServiceUnknown
	}
	if r.static.Valid { // no container: the files are there, or the resync said they are not
		switch {
		case !r.activeDeploy.Valid:
			return ServiceMissing
		case routes.State().FilesGone(r.id):
			return ServiceMissing
		case routes.State().FilesUnseen(r.id):
			return ServiceUnknown
		}
		return ServicePublished
	}
	if wanted := parseInstances(r.instances.String); len(wanted) > 1 {
		return overallState(instanceStatuses(routes.State().snapshot(), r.id, r.activeDeploy.Int64, wanted))
	}
	seen := false
	for _, c := range routes.State().snapshot() {
		if c.Service != r.id || c.Deploy != r.activeDeploy.Int64 {
			continue
		}
		seen = true
		if c.IP != "" && c.IP == r.activeIP.String {
			switch c.State {
			case StateRunning:
				return ServiceRunning
			case StateRestarting:
				return ServiceRestarting
			}
		}
	}
	if seen {
		return ServiceExited
	}
	return ServiceMissing
}

func (d *svcDeps) projects(ctx context.Context) (ProjectsOut, error) {
	rs, err := d.DB.R.QueryContext(ctx, `SELECT p.name, p.environment, COALESCE(p.environment_of, ''), p.created_at,
		(SELECT COUNT(*) FROM services s WHERE s.project_id = p.id),
		COALESCE((SELECT title FROM projects b WHERE b.name = p.environment_of), p.title) FROM projects p ORDER BY p.name`)
	if err != nil {
		return ProjectsOut{}, err
	}
	defer rs.Close()
	out := ProjectsOut{Projects: []ProjectOut{}}
	for rs.Next() {
		var p ProjectOut
		if err := rs.Scan(&p.Name, &p.Environment, &p.EnvironmentOf, &p.CreatedAt, &p.Services, &p.Title); err != nil {
			return ProjectsOut{}, err
		}
		out.Projects = append(out.Projects, p)
	}
	return out, rs.Err()
}

func (d *svcDeps) list(ctx context.Context) (ServicesOut, error) {
	// The reader pool has two connections: a cursor that is held open while another
	// query runs on the same pool can deadlock two concurrent lists. So the service
	// rows are read and the cursor closed, then the mounts of ALL services in one
	// query, and the rest is done in memory.
	rows, err := d.listRows(ctx)
	if err != nil {
		return ServicesOut{}, err
	}
	mounts, err := loadAllMounts(ctx, d.DB.R)
	if err != nil {
		return ServicesOut{}, err
	}
	out := ServicesOut{Services: make([]ServiceOut, 0, len(rows))}
	for _, r := range rows {
		out.Services = append(out.Services, d.outWith(ctx, r, mounts[r.id]))
	}
	ptrs := make([]*ServiceOut, len(out.Services))
	for i := range out.Services {
		ptrs[i] = &out.Services[i]
	}
	d.fillDomains(ctx, ptrs)
	if err := d.fillAutoUpdate(ctx, rows, ptrs); err != nil {
		return ServicesOut{}, err
	}
	if err := d.fillPushChecks(ctx, rows, ptrs); err != nil {
		return ServicesOut{}, err
	}
	return out, nil
}

func (d *svcDeps) listRows(ctx context.Context) ([]svcRow, error) {
	rs, err := d.DB.R.QueryContext(ctx, `SELECT `+serviceCols+serviceFrom+` ORDER BY p.name, s.name`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var rows []svcRow
	for rs.Next() {
		r, err := scanService(rs)
		if err != nil {
			return nil, err
		}
		rows = append(rows, r)
	}
	return rows, rs.Err()
}

// ---- writing ----

func (d *svcDeps) stamp() string { return d.Now().UTC().Format(timeLayout) }

// checkImage validates a reference with the install's options (the loopback
// registry switch). The text it returns is policy's, which echoes only a cleaned,
// shortened part of the input.
func (d *svcDeps) checkImage(ref string) (string, error) {
	pull, err := policy.ValidateImageRef(ref, d.Policy)
	if err != nil {
		return "", actions.InvalidInput("image_ref: %v", err)
	}
	if r, err := policy.ParseRef(pull); err == nil && strings.EqualFold(r.Host, build.ImageHost) {
		return "", actions.InvalidInput("image_ref: %s is reserved for images ServerDock builds", build.ImageHost)
	}
	return pull, nil
}

// checkPort validates a public port and that no other service has it.
func (d *svcDeps) checkPort(ctx context.Context, q rowQuerier, port int, self int64) error {
	if err := policy.ValidatePublicPort(port, d.ReservedPorts...); err != nil {
		return actions.InvalidInput("%v", err)
	}
	var owner string
	err := q.QueryRowContext(ctx, `SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id
		WHERE s.public_port = ? AND s.id <> ?`, port, self).Scan(&owner)
	switch {
	case err == nil:
		return actions.Conflict("port %d is already used by %s", port, owner)
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	err = q.QueryRowContext(ctx, `SELECT p.name || '/' || s.name FROM port_forwards f JOIN services s ON s.id = f.service_id
		JOIN projects p ON p.id = s.project_id WHERE f.proto = 'tcp' AND f.public_port = ?`, port).Scan(&owner)
	switch {
	case err == nil:
		return actions.Conflict("port %d is a public port of %s", port, owner)
	case errors.Is(err, sql.ErrNoRows):
		return nil
	}
	return err
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func (d *svcDeps) create(ctx context.Context, c actions.Call, in ServiceCreateIn) (ServiceChangeOut, error) {
	var pull string
	var inst int64
	var err error
	if in.Git != nil {
		if d.Builds == nil {
			return ServiceChangeOut{}, actions.Unavailable("builds are not available on this server")
		}
		pull = placeholderImage
		if inst, err = d.Builds.githubInstallation(ctx, *in.Git); err != nil {
			return ServiceChangeOut{}, err
		}
	} else if in.Upload {
		pull = placeholderImage
	} else if pull, err = d.checkImage(in.ImageRef); err != nil {
		return ServiceChangeOut{}, err
	}
	var static sql.NullString
	if spec := in.staticSpec(); spec != nil {
		if err := d.checkStaticCreate(ctx, in); err != nil {
			return ServiceChangeOut{}, err
		}
		b, err := json.Marshal(spec)
		if err != nil {
			return ServiceChangeOut{}, err
		}
		static = sql.NullString{String: string(b), Valid: true}
	}
	if in.Deploy && d.Jobs == nil {
		return ServiceChangeOut{}, actions.Unavailable("deploys are not available on this server")
	}
	set, err := in.settings()
	if err != nil {
		return ServiceChangeOut{}, actions.InvalidInput("%v", err)
	}
	if len(in.Env) > 0 && d.Box == nil {
		return ServiceChangeOut{}, errEnvUnreadable()
	}
	if in.PublicPort != nil {
		if err := d.checkPort(ctx, d.DB.R, *in.PublicPort, 0); err != nil {
			return ServiceChangeOut{}, err
		}
	}
	if in.Domain != "" {
		if err := d.needDomains(); err != nil {
			return ServiceChangeOut{}, err
		}
	}
	if in.Git != nil || in.Upload {
		if err := d.builtImageGate(ctx, in.Project, in.Server); err != nil {
			return ServiceChangeOut{}, err
		}
	}
	routeInvolved := in.PublicPort != nil || in.Domain != ""
	var id int64
	insert := func() error {
		return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM services`).Scan(&n); err != nil {
				return err
			}
			if err := policy.CheckServiceCount(n); err != nil {
				return actions.Conflict("%v", err)
			}
			now := d.stamp()
			// The server is part of the project choice (plan 0031 D8, R0031-4): a new project
			// is created on the server named (NULL: this one); an existing project keeps the
			// server it has, and naming another one is refused. The project is read back after
			// the INSERT OR IGNORE, so two creates racing on one new name cannot split it.
			var named any
			canon := ""
			if in.Server != "" {
				var state string
				err := tx.QueryRowContext(ctx, `SELECT name, state FROM servers WHERE name = ?`, in.Server).Scan(&canon, &state)
				switch {
				case errors.Is(err, sql.ErrNoRows):
					return actions.InvalidInput("server: no server named %q (see servers.list)", in.Server)
				case err != nil:
					return err
				case state != servers.StateEnrolled:
					return actions.Conflict("server %s is not enrolled (its state is %s)", canon, state)
				}
				named = canon
			}
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO projects(name, created_at, server_name) VALUES (?, ?, ?)`, in.Project, now, named); err != nil {
				return err
			}
			var pid int64
			var have sql.NullString
			if err := tx.QueryRowContext(ctx, `SELECT id, server_name FROM projects WHERE name = ?`, in.Project).Scan(&pid, &have); err != nil {
				return err
			}
			if in.Server != "" && !strings.EqualFold(have.String, canon) {
				where := "this server"
				if have.Valid {
					where = have.String
				}
				return actions.Conflict("project %s is on %s; choose %s or another project name", in.Project, where, where)
			}
			if have.Valid {
				// A project on another server has no static sites and no public ports:
				// the checks hold whether the server was named or came from the project.
				switch {
				case in.staticSpec() != nil:
					return actions.Conflict("%s cannot publish static sites: they run on this server", have.String)
				case in.PublicPort != nil:
					return actions.Conflict("public ports are not available on %s: its apps are served on their own domains", have.String)
				case in.Domain != "":
					return actions.Conflict("add the domain after the service exists (domains.add): a domain of an app on %s is served by that server", have.String)
				}
			}
			var dup int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM services WHERE project_id = ? AND name = ?`, pid, in.Name).Scan(&dup); err != nil {
				return err
			}
			if dup > 0 {
				return actions.Conflict("service %s/%s already exists", in.Project, in.Name)
			}
			var path any
			if set.health.Path != "" {
				path = set.health.Path
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO services(project_id, name, image_ref, container_port, public_port, health_kind, health_path,
				health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, keep_versions, static_json, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				pid, in.Name, pull, in.ContainerPort, in.PublicPort, set.health.Kind, path,
				set.health.TimeoutS, set.health.Passes, set.strategy, set.drainS, set.stopGraceS, set.keepVersions, static, now, now)
			if err != nil {
				if isUnique(err) {
					return actions.Conflict("service %s/%s or its public port is already taken", in.Project, in.Name)
				}
				return err
			}
			id, err = res.LastInsertId()
			if err != nil {
				return err
			}
			if err := newAppGuard(ctx, tx, id, d.Now()); err != nil {
				return err
			}
			if in.PublicPort != nil || in.Domain != "" {
				if err := keptShut(ctx, tx, id); err != nil {
					return err
				}
			}
			var toRailpack bool
			if in.Git != nil {
				if toRailpack, err = d.Builds.saveGit(ctx, tx, id, *in.Git, inst, now); err != nil {
					return err
				}
			}
			if in.Domain != "" {
				// The domain belongs to the service's transaction: both or neither.
				if _, err := d.DomainStore.AddTx(ctx, tx, domainstore.AddIn{Raw: in.Domain, ServiceID: id, PanelHosts: d.Routes.dom.cfg.PanelHosts()}); err != nil {
					return mapDomainErr(err)
				}
			}
			// After the variables of the request, so that a PORT of theirs is kept.
			port := func() error {
				if !toRailpack {
					return nil
				}
				_, err := addPort(ctx, tx, d.Box, id, c.Actor, now)
				return err
			}
			if len(in.Env) == 0 {
				return port()
			}
			// The variables, in the same transaction: the service row first (the version
			// belongs to it), then version 1, then the pointer (a trigger refuses a
			// pointer to another service's version, so it is set by an UPDATE).
			vars := make([]envDocVar, len(in.Env))
			for i, v := range in.Env {
				vars[i] = envDocVar{Name: v.Name, Value: v.Value, Secret: v.Secret}
			}
			// As services.env_set: a value with the syntax is a reference, which only a signed-in
			// administrator adds. Unmarked, the app would run the text itself.
			if markRefs(nil, vars) && !signedInAdmin(c.Actor) {
				return actions.Conflict("a value that refers to a shared variable is set by a signed-in administrator; a token cannot add or change one")
			}
			vid, err := insertEnvVersion(ctx, tx, d.Box, id, 1, vars, c.Actor, now)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE services SET env_version_id = ? WHERE id = ?`, vid, id); err != nil {
				return err
			}
			return port()
		})
	}
	var routeErr error
	if !routeInvolved {
		// No route is involved: the service is saved and nothing waits to be applied,
		// whether or not the routes are ready.
		if err := insert(); err != nil {
			return ServiceChangeOut{}, err
		}
	} else {
		if err := d.needProxy(); err != nil {
			return ServiceChangeOut{}, err
		}
		d.ensureRoutes(ctx)
		routeErr = d.Routes.ApplyRoutes(ctx, insert)
		var me *MutateError
		if errors.As(routeErr, &me) {
			return ServiceChangeOut{}, me.Err // refused: nothing was built or sent
		}
	}
	row, err := d.loadID(ctx, id)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	applied, notice := d.outcome(routeInvolved, row.publicPort, routeErr)
	if in.Domain != "" {
		if n, err := domains.ParseDomainName(in.Domain); err == nil {
			notice = strings.TrimSpace(notice + " " + d.applyWildcardServers(ctx, "", []string{n.ASCII}, nil))
		}
	}
	so, oerr := d.out(ctx, row)
	if oerr != nil {
		return ServiceChangeOut{}, oerr
	}
	out := ServiceChangeOut{Service: so, Applied: applied, Notice: notice}
	if in.Deploy && in.Git != nil {
		q, err := d.Builds.start(ctx, c, d, BuildStartIn{Service: so.Service}, jobs.TriggerUser)
		if err != nil {
			var ue *actions.UserError
			if errors.As(err, &ue) {
				return ServiceChangeOut{}, &actions.UserError{Kind: ue.Kind, Msg: ue.Msg + " (the service was created but not built)"}
			}
			return ServiceChangeOut{}, fmt.Errorf("the service was created but not built: %w", err)
		}
		out.Build = &q
		return out, nil
	}
	if in.Deploy {
		q, err := d.queueDeploy(ctx, c, row, row.imageRef)
		if err != nil {
			// The service exists; only the deploy was not queued. Say both, whatever the reason.
			var de *actions.DeniedError
			var ue *actions.UserError
			switch {
			case errors.As(err, &de) && de.Reason == SessionGoneMessage:
				return ServiceChangeOut{}, &actions.DeniedError{Reason: SessionGoneMessage + " (the service was created but not deployed)"}
			case errors.As(err, &ue):
				return ServiceChangeOut{}, &actions.UserError{Kind: ue.Kind, Msg: ue.Msg + " (the service was created but not deployed)"}
			}
			return ServiceChangeOut{}, fmt.Errorf("the service was created but not deployed: %w", err)
		}
		out.Deploy = &q
	}
	return out, nil
}

// needProxy refuses a public port when the embedded proxy is off.
func (d *svcDeps) needProxy() error {
	if d.NoProxy {
		return actions.Conflict("the embedded proxy is off on this server (--proxy=false): public ports are not available")
	}
	return nil
}

func (d *svcDeps) loadID(ctx context.Context, id int64) (svcRow, error) {
	r, err := scanService(d.DB.R.QueryRowContext(ctx, `SELECT `+serviceCols+serviceFrom+` WHERE s.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return svcRow{}, actions.NotFound("the service no longer exists")
	}
	return r, err
}

func (d *svcDeps) update(ctx context.Context, c actions.Call, in ServiceUpdateIn) (ServiceChangeOut, error) {
	var pull string
	if in.ImageRef != nil {
		p, err := d.checkImage(*in.ImageRef)
		if err != nil {
			return ServiceChangeOut{}, err
		}
		pull = p
	}
	var id int64
	var before savedSettings
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		cur, err := d.load(ctx, tx, in.Service)
		if err != nil {
			return err
		}
		id = cur.id
		if in.ContainerPort != nil || in.Health != nil || in.Strategy != nil {
			if err := refuseStatic(ctx, tx, cur.id); err != nil {
				return err
			}
		}
		image := cur.imageRef
		if in.ImageRef != nil {
			if git, err := hasGit(ctx, tx, cur.id); err != nil {
				return err
			} else if git {
				return actions.InvalidInput("%s", gitServiceMessage)
			}
			// The write-token rule (QM3a-4): a tag or digest of the repository the
			// service already deploys, never another repository or registry.
			if !policy.SameRepository(cur.imageRef, pull) {
				return actions.InvalidInput("changing the image repository needs services.set_source")
			}
			if pull != cur.imageRef { // an image change (a new tag or digest): QM3b-11
				if err := d.bindGate(ctx, tx, c, cur.id); err != nil {
					return err
				}
				if err := accessGate(ctx, tx, c, cur.id, d.Now()); err != nil {
					return err
				}
			}
			image = pull
		}
		cport := cur.containerPort
		if in.ContainerPort != nil {
			// The container port decides where an exposed service's traffic goes:
			// for a service that has a public port or a domain, changing it is a "where
			// is it exposed" decision, so it needs admin scope (a write token may not).
			if (!cur.containerPort.Valid || cur.containerPort.Int64 != int64(*in.ContainerPort)) && c.Actor.Scope() < actions.ScopeAdmin {
				exposed := cur.publicPort.Valid
				if !exposed {
					if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM domains WHERE service_id = ?)`, cur.id).Scan(&exposed); err != nil {
						return err
					}
				}
				if exposed {
					return &actions.DeniedError{Reason: "changing the container port of a service that has a public port or a domain needs an administrator"}
				}
			}
			cport = sql.NullInt64{Int64: int64(*in.ContainerPort), Valid: true}
		}
		base := HealthOut{Kind: cur.healthKind, Path: cur.healthPath.String, TimeoutS: cur.timeoutS, Passes: cur.passes}
		h, err := mergeHealth(base, in.Health, cport.Valid)
		if err != nil {
			return actions.InvalidInput("%v", err)
		}
		strategy, drain, grace := cur.strategy, cur.drainS, cur.graceS
		if in.Strategy != nil {
			strategy = *in.Strategy
		}
		if in.DrainS != nil {
			drain = *in.DrainS
		}
		if in.StopGraceS != nil {
			grace = *in.StopGraceS
		}
		keep := cur.keepVersions
		if in.KeepVersions != nil {
			keep = *in.KeepVersions
			// Lowering makes the next cleanup remove rollback images (for a git-built
			// version, for good): it needs a signed-in admin session; no token may do it, an admin token included (plan 0019, security
			// review 3). Raising is a write.
			if keep < cur.keepVersions {
				switch {
				case c.Actor.Kind() != actions.KindUser || c.Actor.Scope() < actions.ScopeAdmin:
					return &actions.DeniedError{Reason: LowerKeepMessage}
				case !c.Actor.TwoFactorUntil().After(d.Now()):
					return &actions.DeniedError{Reason: "a signed-in session is required: " + LowerKeepMessage, Code: "mfa_required"}
				}
			}
		}
		if cport.Valid && cport != cur.containerPort {
			// A forwarded port must not become the web port (plan 0043, D).
			exposed := cur.publicPort.Valid
			if !exposed {
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM domains WHERE service_id = ?)`, cur.id).Scan(&exposed); err != nil {
					return err
				}
			}
			if exposed {
				if err := checkWebPort(ctx, tx, cur.id, int(cport.Int64)); err != nil {
					return err
				}
			}
		}
		var path any
		if h.Path != "" {
			path = h.Path
		}
		if err := checkDatabaseRef(ctx, tx, cur.id, image); err != nil {
			return err
		}
		before, _ = d.savedSettings(ctx, cur.id) // what is committed: this write is not yet
		_, err = tx.ExecContext(ctx, `UPDATE services SET image_ref = ?, container_port = ?, health_kind = ?, health_path = ?,
			health_timeout_s = ?, health_passes = ?, strategy = ?, drain_s = ?, stop_grace_s = ?, keep_versions = ?, updated_at = ? WHERE id = ?`,
			image, cport, h.Kind, path, h.TimeoutS, h.Passes, strategy, drain, grace, keep, d.stamp(), cur.id)
		if err != nil {
			return err
		}
		return checkSavedGate(ctx, tx, cur.id)
	})
	if err != nil {
		return ServiceChangeOut{}, err
	}
	row, err := d.loadID(ctx, id)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	so, oerr := d.out(ctx, row)
	if oerr != nil {
		return ServiceChangeOut{}, oerr
	}
	notice := d.savedNotice(ctx, id, before, "Saved. Deploy to apply.")
	if drift := portDrift(ctx, d.DB.R, d.Box, id, 0); drift != "" {
		notice += " " + drift + "."
	}
	return ServiceChangeOut{Service: so, Applied: true, Notice: notice}, nil
}

func (d *svcDeps) setSource(ctx context.Context, c actions.Call, in ServiceSourceIn) (ServiceChangeOut, error) {
	pull, err := d.checkImage(in.ImageRef)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	var id int64
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		cur, err := d.load(ctx, tx, in.Service)
		if err != nil {
			return err
		}
		if err := d.bindGate(ctx, tx, c, cur.id); err != nil {
			return err
		}
		if err := accessGate(ctx, tx, c, cur.id, d.Now()); err != nil {
			return err
		}
		id = cur.id
		if err := checkDatabaseRef(ctx, tx, cur.id, pull); err != nil {
			return err
		}
		if cur.static.Valid {
			var spec StaticSpec
			if err := json.Unmarshal([]byte(cur.static.String), &spec); err != nil {
				return errors.New("the stored static setting cannot be read")
			}
			if folderSite(spec) {
				return actions.Conflict("%s", staticSourceMessage)
			}
		}
		// Setting an image ends building from git (plan 0007): the git source and the
		// webhook go with it, in the same transaction.
		if _, err := tx.ExecContext(ctx, `DELETE FROM webhooks WHERE service_id = ?`, cur.id); err != nil {
			return err
		}
		// A serverdock.toml switched off stays off when a Git source comes back (plan 0044).
		if _, err := tx.ExecContext(ctx, `UPDATE services SET config_file_off = (SELECT g.config_path IS NULL FROM git_sources g WHERE g.service_id = services.id)
			WHERE id = ? AND EXISTS(SELECT 1 FROM git_sources WHERE service_id = services.id)`, cur.id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM git_sources WHERE service_id = ?`, cur.id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE services SET image_ref = ?, updated_at = ? WHERE id = ?`, pull, d.stamp(), cur.id)
		return err
	})
	if err != nil {
		return ServiceChangeOut{}, err
	}
	row, err := d.loadID(ctx, id)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	so, oerr := d.out(ctx, row)
	if oerr != nil {
		return ServiceChangeOut{}, oerr
	}
	return ServiceChangeOut{Service: so, Applied: true, Notice: "Saved. Deploy to apply."}, nil
}

// ensureBound bounds the lazy boot an action may run: a hung Docker must not
// hold the request for long.
const ensureBound = 10 * time.Second

// ensureRoutes opens the boot gate if it is closed (one bounded, single-flight
// Booter.Run). A failure is logged by the booter; the caller then finds the
// routes not ready and says so.
func (d *svcDeps) ensureRoutes(ctx context.Context) {
	if d.Boot == nil || d.Routes.Ready() {
		return
	}
	bound := d.EnsureBound
	if bound <= 0 {
		bound = ensureBound
	}
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	if d.Kick != nil {
		d.Kick()
	}
	_ = d.Boot(ctx)
}

// outcome says honestly whether the change is applied, in the sense of
// ServiceChangeOut.Applied. A change with no route involvement is applied; one
// that involved a route is not while the routes are not ready, the proxy failed,
// or the port could not be opened. The change itself is saved in every case.
func (d *svcDeps) outcome(routeInvolved bool, port sql.NullInt64, err error) (applied bool, notice string) {
	if !routeInvolved {
		return true, ""
	}
	switch {
	case errors.Is(err, ErrRoutesNotReady) || (err == nil && !d.Routes.Ready()):
		return false, "Saved, but not applied yet: ServerDock has not finished listing the containers on this server (is Docker running?). Use Try again once it is."
	case err != nil:
		d.Log.Warn("applying the app routes failed", "err", err.Error())
		return false, "Saved, but the proxy could not apply the change; the previous routes keep running. Use Try again."
	case port.Valid:
		if msg := d.Routes.BindStatus(int(port.Int64)); msg != "" {
			return false, "Saved, but " + msg + ". Use Try again once it is free."
		}
	}
	return true, ""
}

func (d *svcDeps) setPublicPort(ctx context.Context, in PublicPortIn) (ServiceChangeOut, error) {
	cur, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	var want sql.NullInt64
	if !in.Clear {
		if err := d.needProxy(); err != nil {
			return ServiceChangeOut{}, err
		}
		if !hasWebPort(ctx, d.DB.R, cur) {
			return ServiceChangeOut{}, actions.InvalidInput("the service has no container port: set one with services.update first, or deploy a version whose serverdock.toml names one")
		}
		if err := d.checkPort(ctx, d.DB.R, *in.PublicPort, cur.id); err != nil {
			return ServiceChangeOut{}, err
		}
		if err := checkWebPort(ctx, d.DB.R, cur.id, 0); err != nil {
			return ServiceChangeOut{}, err
		}
		want = sql.NullInt64{Int64: int64(*in.PublicPort), Valid: true}
	}
	if !want.Valid && !cur.publicPort.Valid {
		// Clearing a port that is not set: nothing to write and no route involved.
		so, oerr := d.out(ctx, cur)
		if oerr != nil {
			return ServiceChangeOut{}, oerr
		}
		return ServiceChangeOut{Service: so, Applied: true}, nil
	}
	if d.NoProxy {
		// Clearing a port with no proxy: only the setting changes, no route exists.
		if err := d.writePort(ctx, cur.id, want); err != nil {
			return ServiceChangeOut{}, err
		}
		row, err := d.loadID(ctx, cur.id)
		so, oerr := d.out(ctx, row)
		if oerr != nil {
			return ServiceChangeOut{}, oerr
		}
		return ServiceChangeOut{Service: so, Applied: true}, err
	}
	d.ensureRoutes(ctx)
	var routeErr error
	if want == cur.publicPort {
		// The same port again: nothing to write, but a port that could not be opened
		// (or a change the proxy never got) is sent again.
		routeErr = d.Routes.Refresh(ctx)
	} else {
		routeErr = d.Routes.ApplyRoutes(ctx, func() error { return d.writePort(ctx, cur.id, want) })
		var me *MutateError
		if errors.As(routeErr, &me) {
			return ServiceChangeOut{}, me.Err // refused: nothing was built or sent
		}
	}
	row, err := d.loadID(ctx, cur.id)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	applied, notice := d.outcome(true, row.publicPort, routeErr)
	so, oerr := d.out(ctx, row)
	if oerr != nil {
		return ServiceChangeOut{}, oerr
	}
	return ServiceChangeOut{Service: so, Applied: applied, Notice: notice}, nil
}

// writePort is the DB write that ApplyRoutes runs as its mutate function: it
// opens and commits its own transaction (no write transaction is open while the
// route lock is taken) and takes no service or allocation lock.
func (d *svcDeps) writePort(ctx context.Context, id int64, port sql.NullInt64) error {
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if port.Valid {
			if err := keptShut(ctx, tx, id); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE services SET public_port = ?, updated_at = ? WHERE id = ?`, port, d.stamp(), id)
		return err
	})
	if isUnique(err) {
		return actions.Conflict("that public port is already used by another service")
	}
	return portRefusal(err)
}

// retryPort is "Try again": it sends the route list again (Routes.Refresh). The
// resend is global (one list for every service), so the service need not have a
// public port; it only has to exist.
func (d *svcDeps) retryPort(ctx context.Context, in ServiceRefIn) (ServiceChangeOut, error) {
	cur, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	if err := d.needProxy(); err != nil {
		return ServiceChangeOut{}, err
	}
	d.ensureRoutes(ctx)
	routeErr := d.Routes.Refresh(ctx)
	applied, notice := d.outcome(true, cur.publicPort, routeErr)
	so, oerr := d.out(ctx, cur)
	if oerr != nil {
		return ServiceChangeOut{}, oerr
	}
	return ServiceChangeOut{Service: so, Applied: applied, Notice: notice}, nil
}

// ---- exposure ----

// exposure answers system.exposure from a 30-second cache. The age is checked
// here, on read: there is no timer, and Docker is asked only when someone asks
// and the answer is older than the TTL. A failure is remembered for 5 s
// (unless it was the caller's own context ending): after a failed refresh the
// next 5 s answer 503, not the last good answer. That is deliberate: a stale
// exposure list would be reported as current, and a hung Docker must not make
// every caller make its own long call.
func (d *svcDeps) exposure(ctx context.Context) (ExposureOut, error) {
	if d.Exposure == nil {
		return ExposureOut{}, actions.Unavailable("the exposure check needs the local agent")
	}
	if v, failed, ok := d.cachedExposure(); ok {
		if failed {
			return ExposureOut{}, actions.Unavailable("could not ask Docker which containers publish ports")
		}
		return v, nil
	}
	// One caller asks Docker; the others wait here in a select against their own
	// context (and then find the answer in the cache), so a hung Docker call does
	// not make them pile up behind it.
	select {
	case d.exp.sem <- struct{}{}:
	case <-ctx.Done():
		return ExposureOut{}, actions.Unavailable("could not ask Docker which containers publish ports")
	}
	defer func() { <-d.exp.sem }()
	if v, failed, ok := d.cachedExposure(); ok {
		if failed {
			return ExposureOut{}, actions.Unavailable("could not ask Docker which containers publish ports")
		}
		return v, nil
	}
	res, err := d.Exposure.ContainerPorts(ctx)
	if err != nil {
		d.Log.Warn("exposure check failed", "err", err.Error())
		// Remember the failure for a few seconds (age checked on read, no timer), so
		// callers behind a hung Docker do not each make a long call of their own.
		// Not when the failure is the caller's own context ending: a client that
		// disconnects must not make everyone else get a 503.
		if ctx.Err() == nil {
			d.exp.mu.Lock()
			d.exp.errAt, d.exp.errOK = d.Now(), true
			d.exp.mu.Unlock()
		}
		return ExposureOut{}, actions.Unavailable("could not ask Docker which containers publish ports")
	}
	var panel []netip.Addr
	if d.PanelAddrs != nil {
		panel = d.PanelAddrs()
	}
	out := ExposureOut{Containers: []ExposedContainerOut{}, Truncated: res.Truncated, CheckedAt: d.Now().UTC()}
	for _, c := range res.Containers {
		e := ExposedContainerOut{Name: c.Name, Ports: []ExposedPortOut{}, PortsTruncated: c.PortsTruncated}
		for _, p := range c.Ports {
			if sharesPanelAddress(p.HostIP, panel) {
				e.Ports = append(e.Ports, ExposedPortOut{HostIP: p.HostIP, HostPort: p.HostPort, ContainerPort: p.ContainerPort, Proto: p.Proto})
			}
		}
		if len(e.Ports) > 0 {
			out.Containers = append(out.Containers, e)
		}
	}
	sort.Slice(out.Containers, func(i, j int) bool { return out.Containers[i].Name < out.Containers[j].Name })
	d.exp.mu.Lock()
	d.exp.at, d.exp.val, d.exp.ok = d.Now(), out, true
	d.exp.errOK = false
	d.exp.mu.Unlock()
	return out, nil
}

// cachedExposure returns a fresh answer, or (failed=true) a remembered recent
// failure; ok is false when Docker must be asked.
func (d *svcDeps) cachedExposure() (v ExposureOut, failed, ok bool) {
	d.exp.mu.Lock()
	defer d.exp.mu.Unlock()
	now := d.Now()
	if d.exp.errOK && now.Sub(d.exp.errAt) < exposureErrTTL && !d.exp.errAt.After(now) {
		return ExposureOut{}, true, true
	}
	if d.exp.ok && now.Sub(d.exp.at) < ExposureTTL && !d.exp.at.After(now) {
		return d.exp.val, false, true
	}
	return ExposureOut{}, false, false
}

// sharesPanelAddress is true for a port published on every interface or on one
// of the panel's addresses (a loopback-only port is not reachable from outside).
func sharesPanelAddress(hostIP string, panel []netip.Addr) bool {
	if hostIP == "" {
		return true
	}
	a, err := netip.ParseAddr(hostIP)
	if err != nil {
		return false
	}
	a = a.Unmap()
	if a.IsUnspecified() {
		return true
	}
	for _, p := range panel {
		if p.Unmap() == a {
			return true
		}
	}
	return false
}

// commandOf decodes a stored command for display and comparison; a value that does
// not decode (never written by ServerDock) reads as none: the deploy's own read
// (loadFrozen) refuses it.
func commandOf(s sql.NullString) []string {
	if !s.Valid {
		return nil
	}
	cmd, err := ParseCommandJSON(s.String)
	if err != nil {
		return nil
	}
	return cmd
}

// serverStatus is a remote service's server as the queue-time gate sees it now: "connected" or
// the refusal's code word. It never waits.
func (d *svcDeps) serverStatus(name string) string {
	if d.Gate == nil {
		return "offline"
	}
	err := d.Gate.Check(context.Background(), RemoteServer(name))
	if err == nil {
		return "connected"
	}
	return codeWord(err)
}
