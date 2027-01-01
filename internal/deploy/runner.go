package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/autoupdate"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// ActorRefresher re-checks, at run time, the actor that queued a job against the
// database: *auth.Store (RefreshJobActor).
type ActorRefresher interface {
	RefreshJobActor(ctx context.Context, a actions.Actor, enqueuedAt time.Time) (actions.Actor, error)
}

// RunnerConfig is what the deploy runner needs.
type RunnerConfig struct {
	DB      *store.Store
	Jobs    *jobs.Store
	Inv     *actions.SystemInvoker
	Refresh ActorRefresher
	Locks   *ServiceLocks
	Log     *slog.Logger

	// The deploy pipeline's dependencies (all required to run a deploy; the actor
	// hook above works without them).
	Ops      RunnerOps
	Alloc    AddressAllocator
	Tracker  StateTracker
	Routes   RouteControl // the route calls of the switch and the commit (step 8b); *Routes
	Net      NetControl
	AppNet   SubnetSource
	Instance string // the install id: it names the app network
	Policy   policy.Options

	// Tunables (zero means the default; tests shorten them).
	Now            func() time.Time
	HealthInterval time.Duration // 1 s between health checks
	OOMEventWait   time.Duration // how long a restart waits for its oom event: 3 s
	StallTimeout   time.Duration // the pull's stall limit (0: the agent's 120 s)
	PreSwitchBound time.Duration // pull + check + start: 10 min
	Watchdog       time.Duration // overrides jobs.timeout_s (tests only)
	ServerWait     time.Duration // how long a move waits for its servers: DefaultSyncWait
	// HoldNewTasks is Cron.HoldNew: a move holds before it waits for what runs. Nil: no hold.
	HoldNewTasks         func(service int64) (release func())
	CleanupBound         time.Duration // candidate removal and the end-of-deploy writes: 30 s
	ShutdownCleanupBound time.Duration // the same at shutdown: 5 s

	// Step 8b (switch.go). Zero means the plan's value; tests shorten them.
	SwitchBound time.Duration // the switch, route lock wait included: 30 s
	CommitBound time.Duration // the commit, route lock wait included: 10 s
	DrainUnit   time.Duration // one second of drain_s: 1 s
	// KeepLog is the deploy-log hook of step 11: it is called with the previous
	// container's id after that container has stopped and before it is removed, to
	// keep the tail of its output in its deploy's log (*DeployLogs.Keep); the
	// candidate of a failed deploy gets the same before it is stopped. A failure never fails the deploy:
	// the stage detail says "log not kept: <reason>".
	// Stopping, if set, returns a channel closed when the process is shutting down
	// (*jobs.Scheduler.Stopping). It is independent of the job's cancel cause, which
	// keeps only the first cause (a supersede hides a later shutdown).
	Stopping func() <-chan struct{}
	// DeleteSignal returns the channel a queued service delete closes for a running
	// job (*jobs.Scheduler.DeleteSignal): a deploy in its drain stops waiting.
	DeleteSignal func(job int64) <-chan struct{}
	// CancelWork cancels the queued and running jobs of a service that a delete job takes
	// along with its own (*jobs.Scheduler.CancelServiceWork).
	CancelWork func(ctx context.Context, service int64) error
	// LogRoot is DATA/deploy-logs: a service delete removes <LogRoot>/<service id>.
	// Empty means no deploy logs are kept on this server.
	LogRoot string
	KeepLog func(ctx context.Context, deploy int64, container string) error
	// KeepLogNote, if set, is KeepLog for a failed deploy's candidate, with the
	// failure's message for the log's header (*DeployLogs.KeepWithNote).
	KeepLogNote func(ctx context.Context, deploy int64, container, note string) error
	// PruneLogs, if set, deletes the deploy logs of the service beyond its newest
	// LogKeep deploys; it runs when a deploy finishes (*DeployLogs.Prune).
	PruneLogs func(ctx context.Context, service int64)
	// Secrets, if set, gives the Redactor of a deploy (*Secrets.For). The reason
	// and the stage details a deploy ends with are redacted with it BEFORE they
	// are cut to 512 or 256 bytes; when it fails they fall back to a fixed text
	// that names the stage. Nil keeps the M3a behaviour; step 7 sets it.
	Secrets SecretsFunc
	// ServiceSecrets is Secrets for the work that has no deploy of its own: the text
	// of a service delete's Docker errors (*Secrets.ForService). Nil keeps the M3a
	// behaviour.
	ServiceSecrets ServiceSecretsFunc
	// Registries, if set, checks each pull's registry addresses and builds its
	// credential header (*RegistryResolver). Nil keeps the M3a behaviour.
	Registries PullAuther
	// Projects, if set, gives every project its own internal network (plan 0005 step 9): the
	// check stage ensures it and the container joins it at create with its service name
	// as the alias. Nil keeps the M3a behaviour (only the app network).
	Projects *ProjectNets
	// Nets removes a gone project's own networks (plan 0053); nil: the resync does.
	Nets *Nets
	// ProjectLocks is the per-project lock (see locks.go): a deploy holds it shared until
	// its container is created, a delete and reconciler.remove_network hold it exclusively.
	// It must be the one the Reconciler is given. Nil means the Runner makes its own.
	ProjectLocks *ProjectLocks
	// Binds are the bind rules (*policy.BindRules): the control plane's second check of
	// the snapshot's bind sources. Nil, or no bind root, means bind mounts are off and
	// a deploy that records one fails with the reason.
	Binds BindPolicy
	// Box opens the env versions at the check stage. Nil means a deploy with
	// variables fails closed ("the variables cannot be read right now").
	Box *secretbox.Box
	// Host gives the Docker host's totals (*Engine). The check stage refuses a memory or
	// CPU limit above them. Nil means a deploy that carries a limit fails closed (a deploy
	// with no limit never asks).
	Host HostFactsSource
	// OOM answers the health gate's "did an oom event arrive for this container" and is
	// told when a service is deleted (*OOMTracker; the Reconciler is given the same one).
	// Nil: a restarted candidate is reported as crashing, never as out of memory.
	OOM *OOMTracker
	// ServiceDeleted is told that an app was deleted, after its row went (plan 0047: its
	// terminals end). May be nil.
	ServiceDeleted func(service int64)
	// OnFinished, if set, is told how each deploy run ended (plan 0011, M8: the alert
	// hook): the service, the deploy's number, its status, the stage it ended in, the
	// failure's reason code ("" for none) and whether no retry follows. It must not block.
	OnFinished func(service int64, number int, status, stage, code string, final bool)
	// AutoUpdate and AfterAutoUpdate (plan 0021): the hub the outcome of an automatic
	// update is reported to, and a hook that queues the next one when an update ends.
	AutoUpdate      *autoupdate.Hub
	AfterAutoUpdate func(ctx context.Context)
	// Preview are the steps of preview work that the runner does not do itself (plan 0045).
	Preview *PreviewHooks
	// Servers gives a job on an enrolled server its bundle (plan 0031 D6 item 2): its ops
	// bound to one session, routes, allocator, networks and credential gate. Nil: every job
	// runs on this server.
	Servers JobServers
	// OnTask, if set, is told how a command after a deploy or a scheduled job ended (plan
	// 0037: the alert hook). It must not block.
	OnTask func(TaskEvent)
	// HoldTasks, if set, stops the scheduled jobs of a service that is being deleted and
	// keeps new ones from starting until release is called (*Cron.Hold).
	HoldTasks func(ctx context.Context, service int64) (release func())
	// Hooks are plan 0042's data hooks (nil: none).
	Hooks *DataHooks
	// OnStop, if set, is told how a Stop ended (plan 0052: the notice and the alert): ok is
	// false when the service is wanted stopped and could not be. by is who asked (the actor
	// kind). It must not block.
	OnStop func(service int64, ok bool, by string)
	// OnDeployStarted, if set, is told that a try of a deploy began (plan 0067):
	// the service, the deploy's row, its number and deploys.kind. It must not block.
	OnDeployStarted func(service, deploy int64, number int, kind string)
	// OnStarted, if set, is told a Start that succeeded: an alert about a failed Stop is past.
	OnStarted func(service int64)
	// TaskRetry is the first pause after a failed look at a running command: 2 s.
	TaskRetry time.Duration
}

// HostFactsSource is the Docker host's facts: *Engine.
type HostFactsSource interface {
	Facts(ctx context.Context) (dockerapi.HostFacts, error)
}

// PullAuther is what the runner asks of the registry settings for each pull:
// *RegistryResolver. auth is a secret. allowPrivate is the registry's own stored
// allow_private: a remote agent judges the registry's addresses itself and refuses a
// private one unless the pull says so.
type PullAuther interface {
	ForPull(ctx context.Context, ref string) (auth string, allowPrivate bool, err error)
}

// Runner runs the jobs of the scheduler (jobs.RunFunc). Every run, and every
// retry attempt, starts the same way (plan 0004 Revision 7): rebuild the actor
// that queued the job from its stored blob, refresh it against the database, and
// only then invoke the JobOnly action for the job's kind as that actor. A job is
// never run on an error from either step.
type Runner struct {
	cfg RunnerConfig
	// exec is what jobs.run_deploy does once its policy passed; tests replace it.
	exec func(ctx context.Context, c actions.Call, job int64) (RunDeployOut, error)
	// trace, if set (tests only), is told the phase boundaries of the switch, commit,
	// drain and stop_old, so a test can record the exact order against the ops.
	trace func(event string)

	// bundled is true for the per-job copy of a Runner made for an enrolled server; pickErr is
	// why that server could not be used (the job then ends failed before it touches anything).
	bundled bool
	// lost, set on a copy of the runner that holds an app of an enrolled server, is closed when
	// that server's session ends.
	lost    <-chan struct{}
	pickErr error
	server  Server
	lease   *Lease // the bundle's lease: route applies made under the job's context use it

	progMu   *sync.Mutex                     // a pointer: the per-job copy shares it with the original
	progress map[int64]agentops.PullProgress // latest pull progress of each running deploy; bounded (maxProgress), removed when the deploy ends
}

// maxProgress bounds the progress map: at most two jobs run at once, so it is
// never close; a deploy that would be the 17th is simply not tracked.
const maxProgress = 16

// errNoCredentialGate fails a remote job closed (code policy, not server_offline: the server is fine).
var errNoCredentialGate = errors.New("the registry credential gate for this server is not available, so nothing was pulled")

func (r *Runner) setProgress(deploy int64, p agentops.PullProgress) {
	r.progMu.Lock()
	defer r.progMu.Unlock()
	if _, ok := r.progress[deploy]; !ok && len(r.progress) >= maxProgress {
		return
	}
	r.progress[deploy] = p
}

func (r *Runner) progressOf(deploy int64) (agentops.PullProgress, bool) {
	r.progMu.Lock()
	defer r.progMu.Unlock()
	p, ok := r.progress[deploy]
	return p, ok
}

func (r *Runner) dropProgress(deploy int64) {
	r.progMu.Lock()
	delete(r.progress, deploy)
	r.progMu.Unlock()
}

// pick returns the Runner a job on srv runs with: r itself for this server, else a copy whose
// config is that server's bundle. The copy is taken BEFORE any lock (the resolver's wait comes
// first in the lock order). release ends the lease. A server that cannot be used gives a copy
// with pickErr set: the deploy ends failed with the reason before any op.
func (r *Runner) pick(ctx context.Context, srv Server) (rr *Runner, release func()) {
	if srv.Local || r.bundled || r.cfg.Servers == nil {
		return r, func() {}
	}
	cp := *r
	cp.bundled, cp.server = true, srv
	b, err := r.cfg.Servers.ForJob(ctx, srv.Name)
	if err != nil {
		cp.pickErr = err
		return &cp, func() {}
	}
	cp.lease = b.Lease
	c := &cp.cfg
	c.Ops, c.Alloc, c.Tracker, c.Routes, c.Net, c.AppNet = b.Ops, b.Alloc, b.Tracker, b.Routes, b.Net, b.AppNet
	c.Instance, c.Projects, c.Host, c.OOM = b.Instance, b.Projects, b.Host, nil
	// The credential gate is the server's own (per-server allow list). The local resolver is never
	// kept for a remote job: a bundle without a gate while this runner has one fails closed.
	if b.Registries == nil && r.cfg.Registries != nil {
		b.Release()
		cp.lease, cp.pickErr = nil, errNoCredentialGate
		return &cp, func() {}
	}
	c.Registries = b.Registries
	c.KeepLog, c.KeepLogNote = b.KeepLog, b.KeepNote
	return &cp, b.Release
}

// leaseCtx makes ops calls of the job's route applier use the job's own lease.
func (r *Runner) leaseCtx(ctx context.Context) context.Context {
	if r.lease != nil {
		return WithLease(ctx, r.lease)
	}
	return ctx
}

// serverOfJobDeploy is the server of the deploy a job runs (copied onto the deploy at queue time).
// A job with no deploy row runs on this server; any other read error is returned, so the job
// fails instead of running on the wrong server (R-3).
func (r *Runner) serverOfJobDeploy(ctx context.Context, job int64) (Server, int64, error) {
	var n sql.NullString
	var service int64
	err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT server_name, service_id FROM deploys WHERE job_id = ?`, job).Scan(&n, &service)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return LocalServer(), 0, nil
	case err != nil:
		return Server{}, 0, err
	}
	return OfProject(n.String, n.Valid), service, nil
}

// serverOfService is the server a service's project runs on (the project's never changes). A
// service with no row is this server's; any other read error is returned (R-3).
func (r *Runner) serverOfService(ctx context.Context, service int64) (Server, error) {
	var n sql.NullString
	err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT p.server_name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, service).Scan(&n)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return LocalServer(), nil
	case err != nil:
		return Server{}, err
	}
	return OfProject(n.String, n.Valid), nil
}

// ServiceServer is the server of a service (this server when it has no row).
func (r *Runner) ServiceServer(ctx context.Context, service int64) (Server, error) {
	return r.serverOfService(ctx, service)
}

// afterJob is the per-service resync that ends a job on an enrolled server.
func (r *Runner) afterJob(ctx context.Context, service int64) {
	if r.bundled && !r.server.Local && r.cfg.Servers != nil {
		r.cfg.Servers.AfterJob(ctx, r.server.Name, service)
	}
}

// Progress is the latest pull progress of a running deploy (for deploys.get, step
// 11); ok is false when the deploy is not pulling.
func (r *Runner) Progress(deploy int64) (agentops.PullProgress, bool) { return r.progressOf(deploy) }

// NewRunner returns a Runner; it panics on a missing dependency (a wiring bug).
func NewRunner(cfg RunnerConfig) *Runner {
	if cfg.DB == nil || cfg.Jobs == nil || cfg.Inv == nil || cfg.Refresh == nil || cfg.Locks == nil {
		panic("deploy: NewRunner needs DB, Jobs, Inv, Refresh and Locks")
	}
	// A runner that can decrypt variables must redact them and check registries: a
	// missing hook would fail open (raw error text, no address check), so wiring that
	// forgets one is a start-up panic, not a quiet leak. A runner with no Box (tests,
	// M3a behaviour) keeps the nil hooks.
	if cfg.Box != nil && (cfg.Secrets == nil || cfg.ServiceSecrets == nil || cfg.Registries == nil) {
		panic("deploy: NewRunner with a Box needs Secrets, ServiceSecrets and Registries")
	}
	if cfg.ProjectLocks == nil {
		cfg.ProjectLocks = &ProjectLocks{}
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.HealthInterval == 0 {
		cfg.HealthInterval = time.Second
	}
	if cfg.OOMEventWait == 0 {
		cfg.OOMEventWait = 3 * time.Second
	}
	if cfg.PreSwitchBound == 0 {
		cfg.PreSwitchBound = 10 * time.Minute
	}
	if cfg.CleanupBound == 0 {
		cfg.CleanupBound = 30 * time.Second
	}
	if cfg.ShutdownCleanupBound == 0 {
		cfg.ShutdownCleanupBound = 5 * time.Second
	}
	if cfg.SwitchBound == 0 {
		cfg.SwitchBound = SwitchBound
	}
	if cfg.CommitBound == 0 {
		cfg.CommitBound = CommitBound
	}
	if cfg.TaskRetry == 0 {
		cfg.TaskRetry = 2 * time.Second
	}
	if cfg.DrainUnit == 0 {
		cfg.DrainUnit = time.Second
	}
	r := &Runner{cfg: cfg, progMu: &sync.Mutex{}, progress: map[int64]agentops.PullProgress{}}
	r.exec = r.runDeploy
	return r
}

// RunDeployIn is the input of jobs.run_deploy.
type RunDeployIn struct {
	Job int64 `json:"job"`
	// Service is set only for a deploy a webhook queued (through a build, plan 0007):
	// it is then the target, so the registry checks the webhook's binding at run time,
	// and the run refuses a job whose deploy is of another service.
	Service string `json:"service,omitempty"`
}

// Validate implements actions.Validator.
func (in RunDeployIn) Validate() error {
	if in.Job < 1 {
		return errors.New("job must be a job id")
	}
	if in.Service != "" {
		if _, _, err := splitRef(in.Service); err != nil {
			return err
		}
	}
	return nil
}

// RunDeployOut is what jobs.run_deploy returns (the audit outcome's output).
type RunDeployOut struct {
	Deploy int    `json:"deploy"`
	Status string `json:"status"`
}

// Run is the jobs.RunFunc. The action it invokes is registered by
// RegisterJobActions; its policy is the queuing actor's, now.
func (r *Runner) Run(ctx context.Context, j jobs.Job) error {
	if j.Actor.Kind == string(actions.KindSystem) {
		if isPreviewJob(j) {
			return r.runSystemPreview(ctx, j)
		}
		if moveCleanupOf(j) != 0 {
			return r.runSystemCleanup(ctx, j)
		}
		return r.runSystemDeploy(ctx, j)
	}
	var action string
	switch j.Kind {
	case jobs.KindDeploy:
		action = "jobs.run_deploy"
	case jobs.KindDataDeploy:
		action = "jobs.run_data_deploy"
	case jobs.KindRestart:
		action = "jobs.run_restart"
	case jobs.KindServiceDelete:
		action = "jobs.run_service_delete"
	case jobs.KindServiceStop:
		action = "jobs.run_stop"
	case jobs.KindServiceStart:
		action = "jobs.run_start"
	default:
		return fmt.Errorf("deploy: jobs of kind %q are not supported", j.Kind)
	}
	in, _ := json.Marshal(RunDeployIn{Job: j.ID})
	var deleteService int64
	if j.Kind == jobs.KindServiceDelete {
		// The target (the Confirm value) is in the job's payload.
		var p deletePayload
		if err := agent.DecodeArgs(j.Payload, &p); err != nil {
			return errors.New("the delete job has no target")
		}
		deleteService = p.Service
		in, _ = json.Marshal(RunDeleteIn{Job: j.ID, Service: p.Target})
	}
	reqID := jobs.RequestID(j.ID, j.Attempt)
	rebuilt, err := j.RebuildActor(r.cfg.Inv)
	if err != nil {
		// A bad blob or a blob that disagrees with the row's kind, id and session is a
		// tamper signal: audited as a denial (the actor is empty, so the row says
		// "invalid"; nothing from the blob is echoed), logged, and the deploy ends
		// denied through the one sentinel actions.ErrDenied.
		r.cfg.Log.Warn("a job's actor could not be rebuilt; the job does not run", "job", j.ID, "attempt", j.Attempt, "actor_kind", j.Actor.Kind)
		if aerr := r.cfg.Inv.RecordDenied(ctx, actions.Actor{}, action, in, "the job's stored actor is not valid", reqID); aerr != nil {
			r.cfg.Log.Error("the refusal could not be audited", "job", j.ID, "err", aerr.Error())
		}
		return fmt.Errorf("%w: the job's stored actor is not valid", actions.ErrDenied)
	}
	actor, err := r.cfg.Refresh.RefreshJobActor(ctx, rebuilt, j.EnqueuedAt)
	if err != nil {
		// The actor that queued the job may no longer run it (token revoked or
		// expired, credentials changed, no longer an administrator). Nothing runs. The
		// refusal is audited like any denial (the job's actor, executor system) and
		// logged; the job fails "denied" and the queue ends the deploy row with it
		// (jobs.Store.Finish), on this attempt and on a retry attempt alike.
		if errors.Is(err, actions.ErrDenied) {
			r.cfg.Log.Warn("a queued job was refused at run time: its actor may no longer run it", "job", j.ID, "attempt", j.Attempt, "actor_kind", j.Actor.Kind)
			if aerr := r.cfg.Inv.RecordDenied(ctx, rebuilt, action, in, agent.CleanText(err.Error(), 240), reqID); aerr != nil {
				r.cfg.Log.Error("the refusal could not be audited", "job", j.ID, "err", aerr.Error())
			}
		}
		return err
	}
	if j.Kind == jobs.KindDeploy && actor.Kind() == actions.KindWebhook {
		in, _ = json.Marshal(RunDeployIn{Job: j.ID, Service: actor.BoundTarget()})
	}
	_, err = r.cfg.Inv.InvokeAs(ctx, actor, action, in, actions.Options{Confirm: j.Confirm, RequestID: reqID})
	var de *actions.DeniedError
	if j.Kind == jobs.KindServiceDelete && errors.As(err, &de) && de.Code == "mfa_required" {
		// The sign-in that queued it ended while the service was stopping: nothing
		// was deleted, and the user is told to confirm again (the service page reads it
		// from needs_attention: the job's error is not visible to the SPA).
		r.flagConfirmAgain(deleteService)
		return confirmAgainError{}
	}
	return err
}

// RegisterJobActions registers the JobOnly actions the runner invokes.
func RegisterJobActions(reg *actions.Registry, r *Runner) {
	actions.Register(reg, actions.Def[RunDeleteIn, RunDeleteOut]{
		Name: "jobs.run_service_delete", Summary: "Run a queued service delete (only the job runner can invoke this, as the actor that queued it; its rights are checked again).",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, JobOnly: true,
		Target: func(in RunDeleteIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in RunDeleteIn) (RunDeleteOut, error) {
			return r.runDelete(ctx, c, in.Job)
		},
	})
	actions.Register(reg, actions.Def[RunRestartIn, RunRestartOut]{
		Name: "jobs.run_restart", Summary: "Run a queued restart (only the job runner can invoke this, as the actor that queued it).",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, JobOnly: true,
		Target: func(in RunRestartIn) string { return fmt.Sprintf("job:%d", in.Job) },
		Execute: func(ctx context.Context, c actions.Call, in RunRestartIn) (RunRestartOut, error) {
			return r.runRestart(ctx, c, in.Job)
		},
	})
	actions.Register(reg, actions.Def[RunPowerIn, RunPowerOut]{
		Name: "jobs.run_stop", Summary: "Stop the containers of a stopped service (only the job runner can invoke this, as the actor that queued it).",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, JobOnly: true,
		Target: func(in RunPowerIn) string { return fmt.Sprintf("job:%d", in.Job) },
		Execute: func(ctx context.Context, _ actions.Call, in RunPowerIn) (RunPowerOut, error) {
			return r.runStop(ctx, in.Job)
		},
	})
	actions.Register(reg, actions.Def[RunPowerIn, RunPowerOut]{
		Name: "jobs.run_start", Summary: "Start a service again and check it (only the job runner can invoke this, as the actor that queued it).",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, JobOnly: true,
		Target: func(in RunPowerIn) string { return fmt.Sprintf("job:%d", in.Job) },
		Execute: func(ctx context.Context, _ actions.Call, in RunPowerIn) (RunPowerOut, error) {
			return r.runStart(ctx, in.Job)
		},
	})
	actions.Register(reg, actions.Def[RunDeployIn, RunDeployOut]{
		Name: "jobs.run_auto_update", Summary: "Run a queued automatic update (only the job runner can invoke this, as the system, for a deploy of kind auto_update that the system queued). The policy's approver, repository and state are checked again first.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true, System: AutoUpdateRunReason,
		Target: func(in RunDeployIn) string { return fmt.Sprintf("job:%d", in.Job) },
		Execute: func(ctx context.Context, c actions.Call, in RunDeployIn) (RunDeployOut, error) {
			return r.runAutoUpdate(ctx, c, in.Job)
		},
	})
	actions.Register(reg, actions.Def[RunPreviewIn, RunPreviewOut]{
		Name: "jobs.run_preview_step", Summary: "Run a queued step of a preview (only the job runner can invoke this, as the system). The preview, the commit and the person who switched previews on are checked again first.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true, System: PreviewRunReason,
		Target: func(in RunPreviewIn) string { return fmt.Sprintf("job:%d", in.Job) },
		Execute: func(ctx context.Context, c actions.Call, in RunPreviewIn) (RunPreviewOut, error) {
			return r.runPreviewStep(ctx, c, in.Job)
		},
	})
	actions.Register(reg, actions.Def[RunDeleteIn, RunDeleteOut]{
		Name: "previews.remove_closed", Summary: "Delete a service of a preview that is being removed, with its volumes (only the job runner can invoke this, as the system). Only a project made for that pull request is touched.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, ConsoleOnly: true, System: PreviewRunReason,
		Target: func(in RunDeleteIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in RunDeleteIn) (RunDeleteOut, error) {
			return r.removeClosed(ctx, c, in.Job)
		},
	})
	actions.Register(reg, actions.Def[RunDeleteIn, RunDeleteOut]{
		Name: "jobs.run_move_cleanup", Summary: "Delete the new app that a failed move left behind, with the volumes that move made (only the job runner can invoke this, as the system).",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, ConsoleOnly: true, System: MoveCleanupReason,
		Target: func(in RunDeleteIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in RunDeleteIn) (RunDeleteOut, error) {
			return r.moveCleanup(ctx, c, in.Job)
		},
	})
	// The data deploy of plan 0042 has an action of its own: it is not one a member or a
	// webhook may run.
	actions.Register(reg, actions.Def[RunDeployIn, RunDeployOut]{
		Name: "jobs.run_data_deploy", Summary: "Run a queued data deploy (only the job runner can invoke this, as the actor that queued it).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, JobOnly: true,
		Target: func(in RunDeployIn) string { return fmt.Sprintf("job:%d", in.Job) },
		Execute: func(ctx context.Context, c actions.Call, in RunDeployIn) (RunDeployOut, error) {
			return r.exec(ctx, c, in.Job)
		},
	})
	actions.Register(reg, actions.Def[RunDeployIn, RunDeployOut]{
		Name: "jobs.run_deploy", Summary: "Run a queued deploy (only the job runner can invoke this, as the actor that queued it).",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, JobOnly: true, WebhookAllowed: true,
		Target: func(in RunDeployIn) string {
			if in.Service != "" {
				return in.Service
			}
			return fmt.Sprintf("job:%d", in.Job)
		},
		Execute: func(ctx context.Context, c actions.Call, in RunDeployIn) (RunDeployOut, error) {
			if in.Service != "" {
				var ref string
				err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT p.name || '/' || s.name FROM deploys d JOIN services s ON s.id = d.service_id
					JOIN projects p ON p.id = s.project_id WHERE d.job_id = ?`, in.Job).Scan(&ref)
				if err != nil || ref != in.Service {
					return RunDeployOut{}, fmt.Errorf("%w: the deploy is not of the service the webhook is bound to", actions.ErrDenied)
				}
			}
			return r.exec(ctx, c, in.Job)
		},
	})
}
