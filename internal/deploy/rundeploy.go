package deploy

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/autoupdate"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// This file is the pre-switch half of a deploy (plan 0004 step 8a): pull, check,
// start and the health gate, with the per-service lock, the address allocation,
// supersede and cancel, transient retries, the pre-switch deadline and the
// failure clean-up. It NEVER calls proxy_apply and never touches a route: the
// switch, commit, drain and stop of the old version are step 8b (switch.go),
// entered through afterHealth, which this file only calls. The source-scan test
// keeps the route calls out of this file and out of runner.go.

// Failure codes a deploy ends with (deploys.reason_code), besides the allocator's
// (docker, ip_pool_exhausted, app_subnet).
const (
	CodePullFailed    = "pull_failed"
	CodePullStalled   = "pull_stalled"
	CodeDiskFull      = "disk_full"
	CodePolicy        = "policy"
	CodeNetwork       = "network"
	CodeNameConflict  = "name_conflict"
	CodeStartFailed   = "start_failed"
	CodeHealthTimeout = "health_timeout"
	CodeExited        = "exited"
	CodeOOM           = "oom"
	CodeSuperseded    = "superseded"
	CodeCancelled     = "cancelled"
	CodeShutdown      = "shutdown"
	CodeTimeout       = "timeout"
	CodeDB            = "db"
	CodeDenied        = "denied"
	CodeVersionsKept  = "versions_kept" // refused at run time: two versions of the service may be running (stop-first)
	CodeSwitchFailed  = "switch_failed" // the proxy could not switch traffic to the candidate (the old routes were put back)
	CodeCommitFailed  = "commit_failed" // the commit transaction failed (the old routes were put back)
	CodeBadSnapshot   = "bad_snapshot"
	CodeImageMismatch = "image_mismatch" // an automatic update pulled another digest than the one it was checked against
	CodeMajorVersion  = "major_version"  // an automatic update's image says it is a new major version
	CodeWrongArch     = "wrong_arch"     // the image is for another processor than the server's
	CodeEnvLost       = "env_lost"       // the service's variables were lost with the master key
	CodeEnvGone       = "env_gone"       // the env version the deploy runs with no longer exists (or is not this service's)
	CodeEnvUnreadable = "env_unreadable" // the variables cannot be decrypted right now (the key, or the stored version)
	// CodeConfigUnreadable: the serverdock.toml of the version is gone or cannot be opened (plan 0044).
	CodeConfigUnreadable = "config_unreadable"
	CodeInternal         = "internal"
	CodeImageGone        = "image_gone"  // the image of an earlier version is no longer on the server
	CodeInterrupted      = "interrupted" // ServerDock stopped while the deploy or build was running
	// The reasons a deploy on an enrolled server ends for (plan 0031 D10).
	CodeServerOffline      = "server_offline"
	CodeServerRevoked      = "server_revoked"
	CodeServerDisconnected = "server_disconnected"
	CodeServerSyncing      = "server_syncing"
	CodeAgentTooOld        = "agent_too_old"
	CodeInstanceChanged    = "instance_changed"
)

// app_safe values (deploys.app_safe).
const (
	AppSafeYes     = "yes"
	AppSafeNo      = "no"
	AppSafeUnknown = "unknown"
)

// Deploy statuses the runner sets (the queue sets queued and superseded-while-queued).
const (
	StatusQueued     = "queued"
	StatusRunning    = "running"
	StatusSucceeded  = "succeeded"
	StatusFailed     = "failed"
	StatusCancelled  = "cancelled"
	StatusSuperseded = "superseded"
)

var (
	errWatchdog    = errors.New("deploy: the job's time budget ran out before the switch")
	errPreSwitch   = errors.New("deploy: pull, check and start took longer than their bound")
	errShutdownCtx = jobs.ErrShutdown
)

// failure ends a deploy. It is an error so a stage can return it directly.
type failure struct {
	code, msg string
	appSafe   string // "" means: yes when a version is live, else unknown
	status    string // "" means failed
	retry     bool   // transient: the scheduler may try again while attempts remain
	by        int64  // superseded_by
	noRecord  bool   // the deploy had already ended: write nothing (the end state is the store's)
	keep      bool   // do not remove the candidate: the routes may still point at it (a failed re-apply), or the commit's outcome is unknown
	left      bool   // a candidate could not be removed (stop-first: the previous version stays stopped)
}

func (f *failure) Error() string { return f.msg }

// RunnerOps is what the runner asks of the agent: *agentops.Client. There is
// deliberately no proxy_apply here: the runner of step 8a cannot call it.
type RunnerOps interface {
	// ImagePullAuth pulls ref with an X-Registry-Auth value ("" sends none). The
	// value is a secret: it is sent on this one pull and never logged or kept.
	// allowPrivate is the registry's own allow_private, for a remote agent's check.
	ImagePullAuth(ctx context.Context, ref, auth string, allowPrivate bool, stall time.Duration, onProgress func(agentops.PullProgress)) (agentops.PullResult, error)
	ImageInspect(ctx context.Context, refOrID string, byID bool) (agentops.ImageInfo, error)
	ContainerCreate(ctx context.Context, name string, spec dockerapi.CreateSpec, ip, imageID string) (agentops.CreateResult, error)
	// FilesPut writes config files into a container that was created and never started
	// (plan 0038).
	FilesPut(ctx context.Context, id string, files []agentops.FileMount) error
	ContainerStart(ctx context.Context, id string) error
	ContainerStop(ctx context.Context, id string, grace int) error
	ContainerRemove(ctx context.Context, id string) error
	ContainerInspect(ctx context.Context, id string) (agentops.ContainerState, error)
	ContainerList(ctx context.Context) (agentops.ListResult, error)
	ContainerRestart(ctx context.Context, id string, grace int) error
	DBReady(ctx context.Context, a agentops.DBReadyArgs) (agentops.DBReadyResult, error)
	HealthCheck(ctx context.Context, a agentops.HealthArgs) (agentops.HealthResult, error)
	// VolumeEnsure and VolumeRemove are the named volumes of a service (plan 0005
	// step 8): ensured at the check stage under the service lock, removed by a delete
	// that asked for it (never forced; a volume in use is a conflict).
	VolumeEnsure(ctx context.Context, name string, service int64) (agentops.VolumeResult, error)
	VolumeRemove(ctx context.Context, name string, service int64) error
	// VolumeMustExist is for a volume with a part (plan 0042): it is never created here.
	VolumeMustExist(ctx context.Context, name string, service int64) error
	// VolumeCreateNew makes a volume that must not exist yet: a move's (plan 0046).
	VolumeCreateNew(ctx context.Context, name string, service int64) error
	// DBCheck signs in to a database over the network (checkOpen).
	DBCheck(ctx context.Context, a agentops.DBCheckArgs) (agentops.DBCheckResult, error)
	// TaskOps are the commands around a deploy and the scheduled jobs (plan 0037).
	TaskOps
	SiteOps // static sites (static.go)
}

// StateTracker records the candidate in the control plane's state map without
// applying routes: *Routes (Track, Untrack, MarkUnknown, ClearUnknown).
type StateTracker interface {
	Track(c Container)
	Untrack(id string)
	State() *StateMap
}

// NetControl is the app network's status and its (re-)ensure: *Booter.
type NetControl interface {
	NetworkStatus() NetStatus
	Run(ctx context.Context) error
	NetworkGone()
}

// AddressAllocator is the allocator: *Allocator.
type AddressAllocator interface {
	Allocate(ctx context.Context, deployID int64) (netip.Addr, error)
	AllocateAll(ctx context.Context, deployID int64, slots []slot) ([]netip.Addr, error)
}

// svcInfo is the service and project a deploy belongs to.
type svcInfo struct {
	id, projectID         int64
	project, name         string
	hasActive             bool
	activeDeploy          int64
	deployNumber          int
	status, snapshot, ip  string
	jobID                 sql.NullInt64
	kind                  string
	imageIDPin, digestPin string
}

// run is one execution (one attempt) of a deploy job.
type run struct {
	unconfirmed bool // the proxy did not confirm the routes after the commit
	r           *Runner
	job         jobs.Job
	deploy      int64
	svc         svcInfo
	snap        Snapshot
	attempt     int

	stage   string // the stage in progress ("" before the first)
	ip      string // container 1's address
	imageID string
	// shellImage: the image was built by Railpack (CreateInput.ShellImage).
	shellImage bool
	digest     string
	subnet     string
	cid        string // the container being worked on, once known (putFiles)
	reused     bool   // a create found this attempt's container
	createSent bool   // a create was sent: candidates may exist that no id is known of
	cands      []*member
	failedOne  *member // the container a failure is about, nil: none in particular
	memoryNote string  // memoryWarning, for the check stage's detail
	usedNote   string  // the limit is below what the app used (memused.go), for the same detail
	archNote   string  // that the image runs here only through emulation, for the same detail
	started    bool
	failedDB   bool // a database write failed (logged once)
	stopFirst  bool // the snapshot's strategy is stop_first (stopfirst.go)
	moveBack   bool // the deploy is a way back (plan 0046)
	gap        bool // the maintenance override was set (stop-first): finish takes the page down again
	stopSent   bool // a stop of the previous container was sent: finish starts it again on any failure (stopfirst.go)
	oldDown    bool // every stop of the previous version was confirmed (stopfirst.go)
	old        *oldVersion
	switched   bool // the switch was started: the routes may point at the candidate
	reverted   bool // the routes were put back (revert ran)
	committed  bool // the commit transaction succeeded: from here the candidate is the live version and is never removed
	// stoppedOutside: stopOutside stopped containers (plan 0054).
	stoppedOutside bool
	warnings       []string
	noLogs         bool   // a panic happened: finish keeps no log
	logNote        string // "log not kept: <reason>" when the candidate's log could not be written (it goes in the failed stage's detail)
	switchDetail   string // the switch stage's detail, written in the commit transaction
	incomplete     bool   // a write after the commit failed ("record incomplete")
	jobCtx         context.Context
	snapErr        error
	rd             *redact.Redactor // the deploy's secrets, loaded on first use (redactor)
	rdLoaded       bool
	rdFailed       bool
	input          CreateInput // what container 1 was built from: a command around the deploy runs in the same

	// srvErr is the last resolver refusal an op returned (the server dropped or was revoked).
	srvErr error

	// unlockProject releases the shared project lock (nil: not held, or already released).
	unlockProject func()

	gate dbGate // plan 0042
}

// releaseProject lets go of the shared project lock; calling it again does nothing.
func (rn *run) releaseProject() {
	if rn.unlockProject != nil {
		rn.unlockProject()
		rn.unlockProject = nil
	}
}

func (r *Runner) runDeploy(ctx context.Context, c actions.Call, jobID int64) (out RunDeployOut, err error) {
	if !r.bundled && r.cfg.Servers != nil {
		r.awaitMoveServers(ctx, jobID)
		srv, service, serr := r.serverOfJobDeploy(ctx, jobID)
		if serr != nil {
			return RunDeployOut{}, errors.New("the deploy could not be read, so nothing was run")
		}
		if !srv.Local {
			rr, release := r.pick(ctx, srv)
			defer release()
			out, err = rr.runDeploy(rr.leaseCtx(ctx), c, jobID)
			rr.afterJob(ctx, service) // the job's locks are let go: the resync takes its own
			if err == nil && out.Status == StatusSucceeded {
				rr.removeOldBuilt(ctx, service)
			}
			return out, err
		}
	}
	if r.cfg.Ops == nil || r.cfg.Alloc == nil || r.cfg.Net == nil || r.cfg.Tracker == nil || r.cfg.Routes == nil || r.cfg.AppNet == nil || r.cfg.Instance == "" {
		return RunDeployOut{}, errors.New("deploys are not wired on this server")
	}
	// An error that ends the run before the deploy is known (the job or the deploy
	// cannot be read) leaves the deploy row to the queue's backstop: when the job
	// ends failed, jobs.Store.Finish ends its deploy too.
	j, err := r.cfg.Jobs.Get(ctx, jobID)
	if err != nil {
		return RunDeployOut{}, errors.New("the job could not be read")
	}
	rn := &run{r: r, job: j, attempt: j.Attempt, jobCtx: ctx}
	if err := rn.load(ctx); err != nil {
		return RunDeployOut{}, err
	}
	if r.pickErr != nil {
		// The server cannot be used now (offline, revoked, still syncing, ...): the deploy ends
		// with that reason before anything is asked of it.
		f := rn.serverFailure(r.pickErr)
		return RunDeployOut{Deploy: rn.svc.deployNumber, Status: rn.statusOf(f)}, rn.finish(f)
	}
	// The project's lock comes first (lock order: project, service, allocator, route),
	// shared: it is held until this deploy's container is created, so the project's
	// network that the check stage ensures and the create joins is never removed in
	// between (a service delete and reconciler.remove_network take it exclusively).
	if r.cfg.Projects != nil {
		u, err := r.cfg.ProjectLocks.RLock(ctx, rn.svc.projectID)
		if err != nil {
			return RunDeployOut{}, rn.finish(rn.ctxFailure(ctx))
		}
		rn.unlockProject = u
		defer rn.releaseProject()
	}
	unlock, err := r.cfg.Locks.Lock(ctx, rn.svc.id)
	if err != nil {
		return RunDeployOut{}, rn.finish(rn.ctxFailure(ctx))
	}
	defer unlock()
	// An adoption may have taken the service back while this job waited for the lock.
	switch err := jobs.Held(ctx, r.cfg.DB.R, rn.svc.id, jobID); {
	case errors.Is(err, jobs.ErrHeld):
		return RunDeployOut{}, rn.finish(&failure{code: CodePolicy, msg: agent.CleanText(err.Error(), 240)})
	case err != nil:
		return RunDeployOut{}, rn.finish(&failure{code: CodeDB, msg: "ServerDock's database could not be read, so the deploy stopped before changing anything"})
	}
	// Plan 0052: a deploy queued before a Stop never starts the service.
	if err := stoppedCheck(ctx, r.cfg.DB.R, rn.svc.id, jobID, deploys); err != nil {
		if errors.Is(err, actions.ErrConflict) {
			return RunDeployOut{}, rn.finish(&failure{code: CodeCancelled, status: StatusCancelled, msg: refusal(err)})
		}
		return RunDeployOut{}, rn.finish(&failure{code: CodeDB, msg: "ServerDock's database could not be read, so the deploy stopped before changing anything"})
	}
	defer r.dropProgress(rn.deploy)
	// A panic in a stage must not leave the candidate running or the row live: the
	// clean-up runs on a fresh context, the row ends, and the job fails. It is
	// registered after the lock, so it runs while the service lock is still held.
	defer func() {
		if p := recover(); p != nil {
			r.cfg.Log.Error("a deploy panicked", "job", jobID, "deploy", rn.deploy, "panic", p)
			rn.noLogs = true // the clean-up must not depend on anything that may have caused the panic
			f := &failure{code: CodeInternal, appSafe: AppSafeUnknown, msg: "ServerDock hit an internal error while deploying"}
			status := rn.statusOf(&failure{})
			out, err = RunDeployOut{Deploy: rn.svc.deployNumber, Status: status}, rn.finish(f)
			if r.cfg.OnFinished != nil && !f.noRecord {
				r.cfg.OnFinished(rn.svc.id, rn.svc.deployNumber, status, rn.stage, CodeInternal, true)
			}
		}
	}()

	f := rn.execute(ctx)
	if f != nil && rn.releaseStarted() {
		f.retry, f.msg = false, releaseNote(f.msg) // the command may have changed the database: never run it again by itself
	}
	status := rn.statusOf(f)
	ferr := rn.finish(f)
	if r.cfg.OnFinished != nil && (f == nil || !f.noRecord) {
		// Plan 0011 (M8): the alert hook. Only fixed words go out: the stage and the
		// reason code, never the reason text (it can quote app output).
		final := f == nil || !f.retry || rn.job.Attempt >= rn.job.MaxAttempts
		code := ""
		if f != nil {
			code = f.code
		}
		r.cfg.OnFinished(rn.svc.id, rn.svc.deployNumber, status, rn.stage, code, final)
	}
	if rn.svc.kind == jobs.KindAutoUpdateDeploy && r.cfg.AutoUpdate != nil && (f == nil || !f.noRecord) {
		final := f == nil || !f.retry || rn.job.Attempt >= rn.job.MaxAttempts
		code, appSafe := "", AppSafeYes
		if f != nil {
			code = f.code
			switch {
			case f.appSafe != "":
				appSafe = f.appSafe
			case !rn.svc.hasActive:
				appSafe = AppSafeUnknown
			}
		}
		r.recordAutoUpdate(ctx, rn, status, code, appSafe, final)
	}
	return RunDeployOut{Deploy: rn.svc.deployNumber, Status: status}, ferr
}

// load reads the job's deploy, its service and snapshot.
func (rn *run) load(ctx context.Context) error {
	var payload struct {
		Deploy int64 `json:"deploy"`
		// The step of a preview's job (jobs.PreviewStep; the strict decoder reads no embedded struct).
		Preview int64  `json:"preview,omitempty"`
		Commit  string `json:"commit,omitempty"`
	}
	if err := agent.DecodeArgs(rn.job.Payload, &payload); err != nil || payload.Deploy < 1 {
		return errors.New("the job has no deploy")
	}
	rn.deploy = payload.Deploy
	var s svcInfo
	var active sql.NullInt64
	err := rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT s.id, s.project_id, p.name, s.name, s.active_deploy_id, d.number, d.status, d.snapshot_json, d.kind,
		d.job_id FROM deploys d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id WHERE d.id = ?`, rn.deploy).
		Scan(&s.id, &s.projectID, &s.project, &s.name, &active, &s.deployNumber, &s.status, &s.snapshot, &s.kind, &s.jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("the deploy no longer exists")
	}
	if err != nil {
		return errors.New("the deploy could not be read")
	}
	if !s.jobID.Valid || s.jobID.Int64 != rn.job.ID {
		return errors.New("the deploy does not belong to this job")
	}
	s.hasActive, s.activeDeploy = active.Valid, active.Int64
	rn.svc = s
	snap, err := ParseSnapshot(s.snapshot)
	if err != nil {
		rn.snapErr = err
		return nil
	}
	rn.snap = snap
	return nil
}

func (rn *run) appSafe(f *failure) string {
	if f != nil && f.appSafe != "" {
		return f.appSafe
	}
	if rn.activeServing() {
		return AppSafeYes
	}
	return AppSafeUnknown
}

// activeServing: the state map shows the service's live deploy running (or
// restarting at its address). Without it app_safe is unknown, not yes: ServerDock
// does not claim the old version kept serving when it cannot see it.
func (rn *run) activeServing() bool {
	if !rn.svc.hasActive {
		return false
	}
	if rn.snap.Static != nil {
		return rn.r.sitePresent(rn.jobCtx, rn.svc.id, rn.svc.activeDeploy)
	}
	running := map[string]bool{}
	for _, c := range rn.r.cfg.Tracker.State().snapshot() {
		if c.Service == rn.svc.id && c.Deploy == rn.svc.activeDeploy && (c.State == StateRunning || c.State == StateRestarting) {
			running[c.IP] = true
		}
	}
	if len(running) == 0 {
		return false
	}
	// A worker that runs serves no visitor.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(rn.jobCtx), ApplyBound)
	defer cancel()
	recorded, err := recordedContainers(ctx, rn.r.cfg.DB.R, rn.svc.activeDeploy)
	return err == nil && webServes(recorded, running)
}

func (rn *run) statusOf(f *failure) string {
	if rn.committed {
		return StatusSucceeded // the commit is the point of no return: the deploy is succeeded whatever came after
	}
	if f == nil {
		return StatusFailed
	}
	if f.status != "" {
		return f.status
	}
	return StatusFailed
}

// moveWhy is why a move or a way back ended.
func (rn *run) moveWhy(err error) string {
	why := rn.opText(err, "no answer")
	var said *actions.UserError // written for the person, and holds no secret
	if errors.As(err, &said) {
		why = said.Msg
	}
	var mode string
	_ = rn.r.cfg.DB.R.QueryRow(`SELECT mode FROM app_moves WHERE id = ?`, rn.snap.Move).Scan(&mode)
	if mode == modeCopy {
		return "the app could not be copied: " + why
	}
	return "the app could not be moved: " + why
}

// execute runs the stages and returns why the deploy ended: a failure, or nil
// when it was committed (rn.committed) and ran through drain and stop_old.
func (rn *run) execute(ctx context.Context) *failure {
	if rn.snapErr != nil {
		return &failure{code: CodeBadSnapshot, msg: "the deploy's settings could not be read: " + agent.CleanText(rn.snapErr.Error(), 200)}
	}
	if f := rn.begin(ctx); f != nil {
		return f
	}
	if rn.r.cfg.OnDeployStarted != nil {
		rn.r.cfg.OnDeployStarted(rn.svc.id, rn.deploy, rn.svc.deployNumber, rn.svc.kind)
	}
	// The first thing a move or a way back does (plan 0046): nothing is sent to a machine
	// that is not the one that was confirmed.
	if rn.snap.Move != 0 {
		h := rn.r.cfg.Hooks
		if h == nil || h.MoveCheck == nil {
			return &failure{code: CodePolicy, msg: "this ServerDock cannot move an app"}
		}
		back, err := h.MoveCheck(ctx, rn.dataDeploy())
		if err != nil {
			return &failure{code: CodePolicy, msg: rn.moveWhy(err)}
		}
		rn.moveBack = back
	}
	// The watchdog (jobs.timeout_s) is enforced only before the switch: all of
	// 8a is before it. If it fires the deploy ends like a supersede: candidate
	// removed, old version kept.
	watchdog := time.Duration(rn.job.TimeoutS) * time.Second
	if rn.r.cfg.Watchdog > 0 {
		watchdog = rn.r.cfg.Watchdog // tests
	}
	pctx, cancelW := context.WithTimeoutCause(ctx, watchdog, errWatchdog)
	defer cancelW()
	// Pull, check and start share one 10-minute bound; stop-first adds the stop of
	// the previous container (stop_grace_s + 15 s, plan 0004 "Deadlines and contexts").
	rn.stopFirst = rn.snap.Strategy == jobs.StrategyStopFirst
	if rn.stopFirst {
		// Read again now that the service lock is held: the flag may have been set by
		// the job that ran before this one, after this one was queued. Nothing is
		// started, stopped or routed. Fail closed: a database error refuses the deploy
		// too (before the pull), because the flag cannot be ruled out.
		kept, err := rn.versionsKept(ctx)
		if err == nil && kept {
			// Unless a restore is all there is to it (plan 0054, outside.go).
			var restored bool
			if restored, err = rn.keptByRestore(ctx); restored {
				kept = false
			}
		}
		switch {
		case err != nil && ctx.Err() != nil:
			return rn.ctxFailure(ctx)
		case err != nil:
			rn.failedDB = true
			rn.r.cfg.Log.Error("a deploy could not read the service's attention flag", "deploy", rn.deploy, "err", err.Error())
			return &failure{code: CodeDB, msg: "ServerDock's database could not be read, so the deploy stopped before changing anything"}
		case kept:
			return &failure{code: CodeVersionsKept, appSafe: AppSafeUnknown, msg: versionsKeptMessage}
		}
	}
	bound := rn.r.cfg.PreSwitchBound
	if rn.stopFirst {
		bound += time.Duration(rn.stopBatches(ctx)) * (time.Duration(rn.snap.StopGraceS)*time.Second + StopExtra)
	}
	sctx, cancelS := context.WithTimeoutCause(pctx, bound, errPreSwitch)
	defer cancelS()
	began := time.Now()
	if f := rn.needTasks(); f != nil {
		return f
	}
	if f := rn.needFiles(sctx); f != nil {
		return f
	}
	if f := rn.needEnvironment(sctx); f != nil {
		return f
	}
	if f := rn.needInstances(); f != nil {
		return f
	}
	if f := rn.needRun(); f != nil {
		return f
	}

	// A deploy that records a bind mount while no bind root is configured is refused
	// before anything is pulled.
	for _, m := range rn.snap.Mounts {
		if m.Kind == policy.MountBind && (rn.r.cfg.Binds == nil || !rn.r.cfg.Binds.On()) {
			return &failure{code: CodePolicy, msg: BindsOffMessage}
		}
	}
	pausePoint("pull:before")
	if f := rn.pull(sctx); f != nil {
		return f
	}
	pausePoint("pull:after")
	if rn.snap.Static != nil { // no container: its own path to the end (static.go)
		return rn.static(pctx)
	}
	pausePoint("check:before")
	if f := rn.check(sctx); f != nil {
		return f
	}
	pausePoint("check:after")
	bound -= time.Since(began)
	// Plan 0054: what runs outside ServerDock since a restore stops before anything of the new
	// version starts, the command before a deploy included.
	if f := rn.stopOutside(pctx); f != nil {
		return f
	}
	if rn.snap.Before != nil {
		// The command has its own time limit: the shared bound does not count while it runs.
		pausePoint("before_deploy:before")
		if f := rn.before(pctx); f != nil {
			return f
		}
		pausePoint("before_deploy:after")
	}
	return rn.goLive(pctx, bound)
}

// goLive is the second half of execute: from the first thing that changes what runs to the end.
// bound is what is left of the time the pull, the check and the start share.
func (rn *run) goLive(pctx context.Context, bound time.Duration) *failure {
	sctx, cancelS := context.WithTimeoutCause(pctx, bound, errPreSwitch)
	defer cancelS()
	if rn.snap.Switch != nil {
		release, f := rn.holdCommands(sctx)
		if f != nil {
			return f
		}
		defer release() // on every way out; a kill ends the hold with the process
	}
	if rn.stopFirst {
		// Not for a move: a container made for an empty volume fills it with what the image
		// has at that path, and the copy wants it empty. It is made after the copy, when the
		// files also go only to the machine that was just compared again.
		if len(rn.input.Files) > 0 && (rn.snap.Move == 0 || rn.moveBack) {
			// Whether a file can be written depends on the image (a symlink in its path, its
			// user), so the container is made and gets its files while the old version still
			// serves: a path that cannot work must not cost an outage. It starts after the stop.
			if f := rn.createWithFiles(sctx); f != nil {
				_ = rn.enter(context.WithoutCancel(sctx), StageStart) // the stage this work belongs to shows as failed
				return f
			}
		}
		pausePoint("maintenance:before")
		if f := rn.maintenance(sctx); f != nil {
			return f
		}
		pausePoint("maintenance:after")
		pausePoint("stop_old_first:before")
		if f := rn.stopOldFirst(sctx); f != nil {
			return f
		}
		pausePoint("stop_old_first:after")
	}
	if rn.snap.Switch != nil {
		cancelS()
		if f := rn.helpersFailure(pctx); f != nil {
			return f
		}
		if rn.snap.Switch.Reason == SwitchUpgrade {
			// A dump and a load take as long as the data needs: the job's limit holds, not
			// the one of the steps before a switch.
			if f := rn.convert(pctx); f != nil {
				return f
			}
			// Docker would make an empty volume for a container that names a missing one.
			sw := rn.snap.Switch
			if f := rn.ensureVolume(pctx, sw.Volume, sw.ToPart, volumeName(rn.r.cfg.Instance, rn.svc.id, sw.Volume, sw.ToPart)); f != nil {
				return f
			}
		} else if h := rn.r.cfg.Hooks; h.BeforeStart != nil {
			if err := h.BeforeStart(pctx, rn.dataDeploy()); err != nil {
				if pctx.Err() != nil {
					return rn.ctxFailure(pctx)
				}
				return &failure{code: CodeDocker, msg: "the data could not be prepared: " + rn.opText(err, "no answer")}
			}
		}
		sctx, cancelS = context.WithTimeoutCause(pctx, bound, errPreSwitch)
		defer cancelS()
	}
	if rn.snap.Move != 0 {
		// Plan 0046: the copy takes as long as the data needs; the job's limit holds, not the
		// one of the steps before a switch.
		cancelS()
		release, err := rn.r.cfg.Hooks.MoveTransfer(pctx, rn.dataDeploy())
		if release != nil {
			defer release()
		}
		if err != nil {
			if pctx.Err() != nil {
				return rn.ctxFailure(pctx)
			}
			return &failure{code: CodeDocker, msg: rn.moveWhy(err)}
		}
		sctx, cancelS = context.WithTimeoutCause(pctx, bound, errPreSwitch)
		defer cancelS()
	}
	pausePoint("start:before")
	if f := rn.start(sctx); f != nil {
		return f
	}
	cancelS()
	pausePoint("start:after")
	pausePoint("health:before")
	if f := rn.health(pctx); f != nil {
		return f
	}
	pausePoint("health:after")
	rn.trace("health:done")
	if pctx.Err() != nil { // the watchdog fired between the gate and the switch: it still applies before the switch
		f := rn.ctxFailure0(pctx)
		f.appSafe = rn.appSafe(nil)
		return f
	}
	// Switch, commit, drain and stop_old run on a context cut off from the job's
	// cancellation and watchdog (plan 0004, "Deadlines and contexts"), each with
	// its own bound (switch.go); the job context stays in rn.jobCtx only so they
	// can read why it was cancelled (a shutdown ends the drain).
	return rn.afterHealth(context.WithoutCancel(rn.jobCtx))
}

// ---- stage bookkeeping ----

func (rn *run) now() string { return jobs.FormatTime(rn.r.cfg.Now()) }

// begin marks the deploy running and writes every stage as pending (a retry
// attempt starts the list over).
func (rn *run) begin(ctx context.Context) *failure {
	if rn.svc.status != "queued" && rn.svc.status != StatusRunning {
		return &failure{code: CodeCancelled, status: StatusCancelled, msg: "the deploy had already ended", noRecord: true}
	}
	err := rn.r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE deploys SET status = 'running', started_at = COALESCE(started_at, ?), stage = NULL, ip = NULL,
			reason_code = NULL, reason = NULL WHERE id = ?`, rn.now(), rn.deploy); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM deploy_stages WHERE deploy_id = ?`, rn.deploy); err != nil {
			return err
		}
		for _, s := range stagesFor(rn.snap) {
			if _, err := tx.ExecContext(ctx, `INSERT INTO deploy_stages(deploy_id, stage, state) VALUES (?, ?, 'pending')`, rn.deploy, s); err != nil {
				return err
			}
		}
		return nil
	})
	return rn.dbFailure(ctx, err)
}

// dbFailure turns a failed database write into the deploy's failure (before the
// switch a deploy that cannot be recorded must not go on: the candidate is
// removed by finish).
func (rn *run) dbFailure(ctx context.Context, err error) *failure {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return rn.ctxFailure(ctx)
	}
	rn.failedDB = true
	rn.r.cfg.Log.Error("a deploy could not be recorded", "deploy", rn.deploy, "err", err.Error())
	return &failure{code: CodeDB, msg: "ServerDock's database could not be written, so the deploy stopped before changing anything"}
}

func (rn *run) enter(ctx context.Context, stage string) *failure {
	rn.stage = stage
	err := rn.r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE deploys SET stage = ? WHERE id = ?`, stage, rn.deploy); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE deploy_stages SET state = 'running', started_at = ? WHERE deploy_id = ? AND stage = ?`, rn.now(), rn.deploy, stage)
		return err
	})
	return rn.dbFailure(ctx, err)
}

func (rn *run) leave(ctx context.Context, stage, detail string) *failure {
	err := rn.r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE deploy_stages SET state = 'ok', finished_at = ?, detail = ? WHERE deploy_id = ? AND stage = ?`,
			rn.now(), agent.CleanText(detail, agent.MaxDetailText), rn.deploy, stage)
		return err
	})
	return rn.dbFailure(ctx, err)
}

// ctxFailure says why a cancelled context ended the deploy.
func (rn *run) ctxFailure(ctx context.Context) *failure {
	f := rn.ctxFailure0(ctx)
	if rn.stage == StageHealth {
		return rn.unhealthyBy(f) // a supersede or cancel during the health gate is an unhealthy result
	}
	return f
}

func (rn *run) ctxFailure0(ctx context.Context) *failure {
	cause := context.Cause(ctx)
	var cc jobs.CancelCause
	switch {
	case errors.As(cause, &cc) && cc.Reason == "superseded":
		return &failure{code: CodeSuperseded, status: StatusSuperseded, msg: "superseded by a newer deploy", by: rn.newerDeploy()}
	case errors.As(cause, &cc):
		return &failure{code: CodeCancelled, status: StatusCancelled, msg: agent.CleanText(cc.Reason, 200)}
	case errors.Is(cause, errShutdownCtx):
		return &failure{code: CodeShutdown, msg: "ServerDock was stopped while this deploy was running"}
	case errors.Is(cause, errWatchdog):
		return &failure{code: CodeTimeout, msg: "the deploy ran out of time before switching traffic"}
	case errors.Is(cause, errPreSwitch):
		return &failure{code: CodeTimeout, msg: "pulling, checking and starting the new version took too long"}
	}
	return &failure{code: CodeCancelled, status: StatusCancelled, msg: "the deploy was cancelled"}
}

// newerDeploy is the deploy that superseded this one: the service's newest.
func (rn *run) newerDeploy() int64 {
	var id sql.NullInt64
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT MAX(id) FROM deploys WHERE service_id = ? AND id > ?`, rn.svc.id, rn.deploy).Scan(&id)
	return id.Int64
}

// ---- operations ----

// op records the outcome of one agent operation for the service's state: a docker
// or timeout failure makes it unknown (until an operation succeeds); success clears it.
func (rn *run) op(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return // the stage's own context ended (a cancel, a deadline, a shutdown): the op says nothing about Docker
	}
	st := rn.r.cfg.Tracker.State()
	switch {
	case err == nil:
		st.ClearUnknown(rn.svc.id)
	case isDockerTrouble(err):
		st.MarkUnknown(rn.svc.id)
	}
	if isServerErr(err) {
		rn.srvErr = err
	}
}

// serverErrCode is the failure code of a refusal from an enrolled server's resolver.
func serverErrCode(err error) string {
	switch {
	case errors.Is(err, ErrServerRevoked):
		return CodeServerRevoked
	case errors.Is(err, ErrServerDisconnected):
		return CodeServerDisconnected
	case errors.Is(err, ErrServerSyncing), errors.Is(err, ErrServerBusy):
		return CodeServerSyncing
	case errors.Is(err, ErrServerPending):
		return CodeServerOffline
	case errors.Is(err, errNoCredentialGate):
		return CodePolicy
	case errors.Is(err, ErrAgentTooOld):
		return CodeAgentTooOld
	case errors.Is(err, ErrInstanceChanged):
		return CodeInstanceChanged
	}
	return CodeServerOffline
}

func isServerErr(err error) bool {
	var se *ServerError
	return errors.As(err, &se)
}

// serverFailure is the failure for a refusal from the resolver (before or during the deploy).
func (rn *run) serverFailure(err error) *failure {
	f := &failure{code: serverErrCode(err), msg: agent.CleanText(err.Error(), 300)}
	f.retry = Transient(err) && rn.canRetry()
	return f
}

// ErrAgentDown is what a caller returns when the local agent is not connected.
var ErrAgentDown = errors.New("the local agent is not connected")

// isDockerTrouble: the op ended in a docker or timeout error from the agent, or
// could not reach the agent at all (the op's own timeout, the local agent down).
// A refusal, a cancelled or expired job context and database errors are NOT
// trouble: they say nothing about Docker, and a state marked unknown stays so until
// an op succeeds.
func isDockerTrouble(err error) bool {
	var oe *agent.OpError
	switch {
	case errors.As(err, &oe):
		return oe.Code == agent.CodeDocker || oe.Code == agent.CodeTimeout
	case errors.Is(err, hub.ErrOpTimeout), errors.Is(err, ErrAgentDown):
		return true
	case isServerErr(err):
		return true // the server dropped, or cannot be used now: what is there is not known
	}
	return false
}

var transientRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)\b(429|5\d\d)\b|too ?many ?requests|time(d)? ?out|connection refused|unavailable|temporar|reset by peer|\beof\b|the docker request failed`)
})

// authDeniedRe matches a registry saying the credentials are missing or wrong. Such
// a pull is never retried: Docker reports it as "status 500", which transientRe
// would take for a registry fault, and three attempts with a wrong password are
// three failed logins (some registries lock the account).
var authDeniedRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)unauthorized|access denied|authorization failed|authentication required|no basic auth credentials|incorrect username or password|denied: `)
})

// transientPull: a pull failure worth another attempt (plan 0004: registry 429 or
// 5xx, timeout, connection refused, daemon unavailable). A stall, a full disk, a
// refusal and "manifest unknown" are permanent.
func transientPull(err error) bool {
	var oe *agent.OpError
	if !errors.As(err, &oe) {
		return true // the agent or Docker could not be reached at all
	}
	switch oe.Code {
	case agent.CodeTimeout:
		return true
	case agent.CodeDocker:
		return !authDeniedRe().MatchString(oe.Msg) && transientRe().MatchString(oe.Msg)
	}
	return false
}

// secretsBound bounds gathering a deploy's secrets (a database read and a few
// decryptions).
const secretsBound = 5 * time.Second

// redactor returns the deploy's secrets, gathered once per run, and false when they
// cannot be (the caller then withholds the text). With no Secrets hook it returns
// an empty Redactor: the M3a behaviour.
func (rn *run) redactor() (*redact.Redactor, bool) {
	if rn.r.cfg.Secrets == nil {
		return nil, true
	}
	if !rn.rdLoaded {
		rn.rdLoaded = true
		// Not the job's own context: a cancelled or timed-out deploy must still say why
		// it ended, so the secrets are loaded under a short bound of their own.
		base := rn.jobCtx
		if base == nil {
			base = context.Background()
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(base), secretsBound)
		defer cancel()
		id := rn.deploy
		if id == 0 {
			id = rn.svc.activeDeploy // a restart has no deploy of its own: the live one's secrets
		}
		rd, err := rn.r.cfg.Secrets(ctx, id)
		rn.rd, rn.rdFailed = rd, err != nil
	}
	return rn.rd, !rn.rdFailed
}

// opText is the text of an agent error for a reason or a detail. The deploy's
// secrets are removed BEFORE the text is cut to 240 bytes: a cut first could split
// a secret and keep its start. When the secrets cannot be gathered the text is a
// fixed one (fail closed).
func (rn *run) opText(err error, fallback string) string {
	var ours *refusedStart
	if errors.As(err, &ours) {
		return cleanRedactCut(nil, ours.msg, 240) // ServerDock's own refusal says why
	}
	if isServerErr(err) {
		return agent.CleanText(err.Error(), 240) // names the server and the reason; no request text
	}
	var oe *agent.OpError
	if errors.As(err, &oe) && oe.Msg != "" {
		rd, ok := rn.redactor()
		if !ok {
			return "details withheld: secrets unavailable"
		}
		return cleanRedactCut(rd, oe.Msg, 240)
	}
	return fallback
}

// serviceOpText is opText for work that has no deploy of its own (a delete, the
// reconciler's container actions): the same order, clean with a wide cap, redact,
// then cut to 240 bytes, with the secrets of the SERVICE (its current and live env
// versions and the registry passwords of its images). hook nil keeps the M3a
// behaviour; a hook that fails gives a fixed text (fail closed).
func serviceOpText(ctx context.Context, hook ServiceSecretsFunc, service int64, err error, fallback string) string {
	var ours *refusedStart
	if errors.As(err, &ours) {
		return cleanRedactCut(nil, ours.msg, 240)
	}
	var oe *agent.OpError
	if !errors.As(err, &oe) || oe.Msg == "" {
		return fallback
	}
	var rd *redact.Redactor
	if hook != nil {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), secretsBound)
		defer cancel()
		var herr error
		if rd, herr = hook(c, service); herr != nil {
			return "details withheld: secrets unavailable"
		}
	}
	return cleanRedactCut(rd, oe.Msg, 240)
}

func (rn *run) canRetry() bool { return rn.attempt < rn.job.MaxAttempts && !rn.releaseStarted() }

// ---- stage 1: pull ----

func (rn *run) pull(ctx context.Context) *failure {
	if f := rn.enter(ctx, StagePull); f != nil {
		return f
	}
	// The install's registry rules, now: the flag or the host's name may have
	// changed since the service was saved (plan 0004 Revision 8). The agent
	// applies them again to the pull itself.
	pullRef, err := policy.ValidateImageRef(rn.snap.ImageRef, rn.r.cfg.Policy)
	if err != nil {
		return &failure{code: CodePolicy, msg: "the image reference is not allowed: " + agent.CleanText(err.Error(), 200)}
	}
	if rn.snap.PinDigest != "" {
		// An automatic update pulls the exact image the policy's check found, by
		// digest, so a tag that moved since is never what runs (plan 0021 D10).
		ref, perr := policy.ParseRef(rn.snap.ImageRef)
		if perr != nil {
			return &failure{code: CodePolicy, msg: "the image reference is not allowed: " + agent.CleanText(perr.Error(), 200)}
		}
		if pullRef, err = policy.ValidateImageRef(ref.Repository()+"@"+rn.snap.PinDigest, rn.r.cfg.Policy); err != nil {
			return &failure{code: CodePolicy, msg: "the image reference is not allowed: " + agent.CleanText(err.Error(), 200)}
		}
	}
	if rn.snap.ImageID != "" && rn.r.bundled && rn.elsewhere() && rn.snap.RepoDigest != "" {
		// On another server the agent creates containers only from images it pulled itself, so
		// an image that is merely present there may be refused at create (its record of pulled
		// ids is bounded). A pull by digest is cheap when the layers are there and records the
		// id; the same registry rules apply as for the tag, now (plan 0031 R-4).
		if pullRef, err = policy.ValidateImageRef(rn.snap.RepoDigest, rn.r.cfg.Policy); err != nil {
			return &failure{code: CodePolicy, msg: "the image reference is not allowed: " + agent.CleanText(err.Error(), 200)}
		}
	} else if rn.snap.ImageID != "" { // redeploy or rollback: the pinned image, if it is still here
		info, err := rn.r.cfg.Ops.ImageInspect(ctx, rn.snap.ImageID, true)
		rn.op(ctx, err)
		if err == nil {
			rn.imageID, rn.digest = info.ID, rn.snap.RepoDigest
			return rn.recordImage(ctx, "image present, not pulled")
		}
		if ctx.Err() != nil {
			return rn.ctxFailure(ctx)
		}
		var oe *agent.OpError
		if !errors.As(err, &oe) || oe.Code != agent.CodeNotFound {
			return &failure{code: CodeDocker, msg: "Docker could not look for the image: " + rn.opText(err, "no answer"), retry: rn.canRetry()}
		}
		// The first deploy of an adopted app runs the image its old container ran: it is
		// never pulled, on this server or any (plan 0044 D4-3).
		step, serr := stepDeploy(ctx, rn.r.cfg.DB.R, rn.job.ID)
		if serr != nil {
			return &failure{code: CodeDB, msg: "ServerDock's database could not be read, so the deploy stopped before changing anything"}
		}
		if step {
			return &failure{code: CodeImageGone, msg: "the image of the old container is no longer on this server"}
		}
		if rn.snap.RepoDigest == "" {
			if rn.elsewhere() && strings.HasPrefix(rn.snap.ImageRef, build.ImageHost+"/") {
				return &failure{code: CodeImageGone, msg: "the image of that build is no longer on " + rn.r.server.String() + ": build this commit again"}
			}
			where := "this server"
			if rn.elsewhere() {
				where = rn.r.server.Name
			}
			return &failure{code: CodeImageGone, msg: "the image of that deploy is no longer on " + where}
		}
		// By digest: the same registry rules as for the tag, now.
		if pullRef, err = policy.ValidateImageRef(rn.snap.RepoDigest, rn.r.cfg.Policy); err != nil {
			return &failure{code: CodePolicy, msg: "the image reference is not allowed: " + agent.CleanText(err.Error(), 200)}
		}
	}
	// The registry's addresses are checked and its credential is built for THIS pull,
	// for the host of the reference being pulled (the tag, or the digest of a
	// rollback): read now, so a credential changed since the deploy was queued is the
	// one used. Nothing is kept: the header lives in this call.
	auth, allowPrivate, f := rn.pullAuth(ctx, pullRef)
	if f != nil {
		return f
	}
	res, err := rn.r.cfg.Ops.ImagePullAuth(ctx, pullRef, auth, allowPrivate, rn.r.cfg.StallTimeout, func(p agentops.PullProgress) { rn.r.setProgress(rn.deploy, p) })
	auth = ""
	rn.op(ctx, err)
	if err != nil {
		if ctx.Err() != nil {
			return rn.ctxFailure(ctx)
		}
		var oe *agent.OpError
		if errors.As(err, &oe) {
			switch oe.Code {
			case agent.CodeDiskFull:
				return &failure{code: CodeDiskFull, msg: "the server's disk is full: " + rn.opText(err, "no space left")}
			case agent.CodeStalled:
				return &failure{code: CodePullStalled, msg: "the pull stopped making progress: " + rn.opText(err, "stalled")}
			case agent.CodePolicy, agent.CodeInvalid:
				return &failure{code: CodePolicy, msg: "the image reference is not allowed: " + rn.opText(err, "refused")}
			}
		}
		f := &failure{code: CodePullFailed, msg: "the image could not be pulled: " + rn.opText(err, "Docker or the registry did not answer")}
		if transientPull(err) {
			f.retry = rn.canRetry()
		}
		return f
	}
	// The server says which digest it pulled, and later deploys and moves pull by what is
	// recorded here: one of another repository would run another image with this app's secrets.
	// A digest that is no reference (a long name takes it past what one may be) is not
	// recorded; only one that reads as another repository's refuses the deploy.
	digest := ""
	if ref, err := policy.ParseRef(res.RepoDigest); err == nil && ref.Digest != "" {
		if !policy.SameRepository(pullRef, res.RepoDigest) {
			return &failure{code: CodePolicy, msg: "the server reported a digest of another repository than the one it was asked to pull; nothing was changed"}
		}
		digest = res.RepoDigest
	}
	rn.imageID, rn.digest = res.ImageID, digest
	if rn.snap.PinDigest != "" && !strings.HasSuffix(res.RepoDigest, "@"+rn.snap.PinDigest) {
		return &failure{code: CodeImageMismatch, msg: "the pulled image is not the one that was checked; nothing was changed"}
	}
	p, _ := rn.r.progressOf(rn.deploy)
	detail := "pulled"
	if p.Layers > 0 {
		detail = fmt.Sprintf("pulled %d layers, %d bytes", p.Layers, p.Bytes)
	}
	return rn.recordImage(ctx, detail)
}

// pullAuth asks the registry resolver (rule 10) to check the registry host's
// addresses and build the credential header for ref. Nil Registries keeps the M3a
// behaviour: no check beyond the reference's own, no credential.
func (rn *run) pullAuth(ctx context.Context, ref string) (auth string, allowPrivate bool, f *failure) {
	if rn.r.cfg.Registries == nil {
		return "", false, nil
	}
	auth, allowPrivate, err := rn.r.cfg.Registries.ForPull(ctx, ref)
	if err == nil {
		var none bool
		if p := rn.r.cfg.Preview; p != nil && p.NoCredential != nil {
			none, err = p.NoCredential(ctx, rn.svc.id, ref)
		} else {
			err = rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services s JOIN previews v ON v.project_id = s.project_id WHERE s.id = ?)`, rn.svc.id).Scan(&none)
		}
		if none {
			auth, allowPrivate = "", false
		}
	}
	if err == nil {
		return auth, allowPrivate, nil
	}
	if ctx.Err() != nil {
		return "", false, rn.ctxFailure(ctx)
	}
	var re *RegistryError
	if errors.As(err, &re) {
		if re.Transient {
			return "", false, &failure{code: CodePullFailed, msg: "the registry could not be checked: " + re.Msg, retry: rn.canRetry()}
		}
		return "", false, &failure{code: CodePolicy, msg: "the registry is not allowed: " + re.Msg}
	}
	return "", false, &failure{code: CodePullFailed, msg: "the registry credentials could not be prepared"}
}

func (rn *run) recordImage(ctx context.Context, detail string) *failure {
	err := rn.r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE deploys SET image_id = ?, repo_digest = ? WHERE id = ?`, rn.imageID, nullStr(rn.digest), rn.deploy)
		return err
	})
	if f := rn.dbFailure(ctx, err); f != nil {
		return f
	}
	return rn.leave(ctx, StagePull, detail)
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ---- stage 2: check ----

// elsewhere reports that this run is for an enrolled server. The runner of this server's own
// apps has no server set at all.
func (rn *run) elsewhere() bool { return !rn.r.server.Local && rn.r.server.Name != "" }

// runsBeside reports the 32-bit images a 64-bit processor runs itself.
func runsBeside(image, server string) bool {
	return image == "386" && server == "amd64" || image == "arm" && server == "arm64"
}

// ranHere reports that this server has run an image of this processor for the app: this very
// image was a version once, or the live version's image is for it.
func (rn *run) ranHere(ctx context.Context, arch string) bool {
	var was bool
	var live sql.NullString
	if err := rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deploys WHERE service_id = s.id AND image_id = ?2 AND committed_at IS NOT NULL),
		(SELECT image_id FROM deploys WHERE id = s.active_deploy_id) FROM services s WHERE s.id = ?1`, rn.svc.id, rn.imageID).Scan(&was, &live); err != nil {
		return false
	}
	if was || !live.Valid {
		return was
	}
	info, err := rn.r.cfg.Ops.ImageInspect(ctx, live.String, true)
	return err == nil && info.Arch == arch
}

// serverArch is the processor of the server this run is for, "" when it is not known.
func (rn *run) serverArch(ctx context.Context) string {
	if !rn.elsewhere() {
		return runtime.GOARCH
	}
	var arch string
	// An unreadable record is "not known", like one the agent never sent.
	_ = rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT ifnull(json_extract(info_json, '$.arch'), '') FROM servers
		WHERE name = ? COLLATE NOCASE AND json_valid(info_json)`, rn.r.server.Name).Scan(&arch)
	return arch
}

// judgeImage inspects the pulled image and applies the image rules, the major version guard
// of an automatic update among them: the one judgement of an app and of a static site.
func (rn *run) judgeImage(ctx context.Context) (policy.ImageReport, agentops.ImageInfo, *failure) {
	var none policy.ImageReport
	var noInfo agentops.ImageInfo
	info, err := rn.r.cfg.Ops.ImageInspect(ctx, rn.imageID, true)
	rn.op(ctx, err)
	if err != nil {
		if ctx.Err() != nil {
			return none, noInfo, rn.ctxFailure(ctx)
		}
		return none, noInfo, &failure{code: CodeDocker, msg: "Docker could not inspect the image: " + rn.opText(err, "no answer"), retry: rn.canRetry()}
	}
	// Before the old version is touched (plan 0045). An older agent names no processor, and a
	// server that never told its own is not judged: Docker's own start says it then.
	// It refuses only what this server has never run: an app that runs today through
	// emulation goes on deploying, with a warning.
	if want := rn.serverArch(ctx); info.Arch != "" && want != "" && info.Arch != want && !runsBeside(info.Arch, want) {
		where := "this server"
		if rn.elsewhere() {
			where = rn.r.server.Name
		}
		if !rn.ranHere(ctx, info.Arch) {
			return none, noInfo, &failure{code: CodeWrongArch, msg: fmt.Sprintf("This image is for %s; %s is %s. Deploy an image built for %s.", info.Arch, where, want, want)}
		}
		rn.archNote = fmt.Sprintf("warning: this image is for %s and %s is %s: it runs only through emulation, as this app's version already does", info.Arch, where, want)
	}
	rn.shellImage = info.Railpack
	rep, err := policy.CheckImage(policy.ImageFacts{LabelKeys: info.ReservedLabelKeys, Volumes: info.Volumes, ExposedPorts: info.ExposedPorts})
	if err != nil {
		return none, noInfo, &failure{code: CodePolicy, msg: agent.CleanText(err.Error(), 240)}
	}
	if rn.snap.PinDigest != "" {
		// An update the policy allows is never a new major version, whatever the tag says
		// (plan 0021 D10): the image's own version label is checked once it is pulled.
		// The old image's own version label is compared with the new one; when the old
		// image cannot be inspected or has no label, the old tag stands in. A label that is
		// missing or not a version never refuses: only a known major bump does.
		old := ""
		if from, err := policy.ParseRef(rn.snap.FromRef); err == nil {
			old = from.Tag
		}
		var oldID sql.NullString
		if err := rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT d.image_id FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, rn.svc.id).Scan(&oldID); err == nil && oldID.Valid {
			if oi, err := rn.r.cfg.Ops.ImageInspect(ctx, oldID.String, true); err == nil {
				if _, ok := autoupdate.ImageVersion(oi.Version); ok {
					old = oi.Version
				}
			}
		}
		leave := false // a template's update of its app may move on; a database never does
		if rn.snap.MajorOK {
			engine, err := databaseEngine(ctx, rn.r.cfg.DB.R, rn.svc.id)
			// Nor does a database image that nobody registered.
			leave = err == nil && engine == "" && len(info.Engines) == 0
		}
		if !leave && autoupdate.MajorDiffers(old, info.Version) {
			return none, noInfo, &failure{code: CodeMajorVersion, msg: "the image says it is version " + agent.CleanText(info.Version, 64) + ", a new major version, which this deploy never installs", appSafe: AppSafeYes}
		}
	}
	return rep, info, nil
}

func (rn *run) check(ctx context.Context) *failure {
	if f := rn.enter(ctx, StageCheck); f != nil {
		return f
	}
	if _, err := policy.ValidateImageRef(rn.snap.ImageRef, rn.r.cfg.Policy); err != nil { // again, at the check stage
		return &failure{code: CodePolicy, msg: "the image reference is not allowed: " + agent.CleanText(err.Error(), 200)}
	}
	if f := rn.checkHostLimits(ctx); f != nil {
		return f
	}
	if f := rn.networkReady(ctx); f != nil {
		return f
	}
	if f := rn.ensureProjectNetwork(ctx); f != nil {
		return f
	}
	if rn.r.cfg.Nets != nil {
		if err := rn.r.cfg.Nets.Prepare(ctx, rn.r.server.Name, rn.svc.id); err != nil {
			if ctx.Err() != nil {
				return rn.ctxFailure(ctx)
			}
			return &failure{code: CodeDocker, msg: rn.opText(err, "the networks of this service could not be made"), retry: rn.canRetry()}
		}
	}
	rep, info, f := rn.judgeImage(ctx)
	if f != nil {
		return f
	}
	subnet, err := rn.r.cfg.AppNet.Subnet(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return rn.ctxFailure(ctx)
		}
		return &failure{code: CodeDocker, msg: "the app subnet is not known yet: Docker did not answer", retry: rn.canRetry()}
	}
	rn.subnet = subnet.String()

	// The variables of this deploy, read and decrypted now from the version the snapshot
	// froze: nothing else decides what the container gets.
	env, f := rn.loadEnv(ctx)
	if f != nil {
		return f
	}

	files, f := rn.loadFiles(ctx) // read again now: its first read was before the pull
	if f != nil {
		return f
	}

	if f := rn.checkData(ctx, RunImage{ID: rn.imageID, Engines: info.Engines}); f != nil { // before any volume is looked at or made
		return f
	}

	// The mounts the snapshot froze: bind sources judged by the bind rules and the
	// overlap rule (before any volume is made), then each named volume ensured. The
	// service lock is held, so no other volume operation of this service runs.
	mounts, f := rn.buildMounts(ctx)
	if f != nil {
		return f
	}

	environment, f := rn.environment(ctx) // SD_ENV: the project's, as it is when the container is made
	if f != nil {
		return f
	}

	slots := slotsOf(rn.snap.Replicas, rn.snap.Processes)
	if len(slots) > 1 { // the limits may have been passed since the deploy was queued
		if err := containerLimits(ctx, rn.r.cfg.DB.R, rn.svc.id, len(slots)); err != nil {
			if ctx.Err() != nil {
				return rn.ctxFailure(ctx)
			}
			var ae *actions.UserError
			if !errors.As(err, &ae) {
				return rn.dbFailure(ctx, err)
			}
			return &failure{code: CodePolicy, msg: agent.CleanText(err.Error(), 240)}
		}
	}

	// The addresses, under the allocator's lock, from a fresh container_list plus the DB.
	addrs, f := rn.allocate(ctx, slots)
	if f != nil {
		return f
	}
	rn.ip = addrs[0].String()
	fqdn := rn.fqdn(ctx)
	rn.input = CreateInput{
		ProjectName: rn.svc.project, ServiceName: rn.svc.name, ProjectID: rn.svc.projectID, ServiceID: rn.svc.id,
		DeployID: rn.deploy, Attempt: rn.attempt, ImageID: rn.imageID, IP: rn.ip, ContainerPort: rn.snap.ContainerPort,
		Network: agentops.NetworkName(rn.r.cfg.Instance), Subnet: rn.subnet,
		Instance: rn.r.cfg.Instance, Env: env, FQDN: fqdn, Commit: rn.snap.Commit, Mounts: mounts, ProjectNetwork: rn.r.cfg.Projects != nil,
		MemoryMB: rn.snap.MemoryMB, CPUsMilli: rn.snap.CPUsMilli, NoNewPrivileges: rn.snap.NoNewPrivileges,
		NoRaw:   rn.r.dropsNetRaw(),
		Command: rn.snap.Command, Files: files, Environment: environment, Run: rn.snap.Run, ShellImage: rn.shellImage,
	}
	rn.cands = nil
	ips := make([]string, len(slots))
	for i, sl := range slots {
		in := rn.input
		in.K, in.IP, ips[i] = sl.k, addrs[i].String(), addrs[i].String()
		health := rn.snap.Health
		if sl.process != "" {
			// An extra process: its own command and limits, no port, no DNS name.
			p := rn.process(sl.process)
			in.Command, in.MemoryMB, in.CPUsMilli, in.ContainerPort, in.Process = p.Command, p.MemoryMB, p.CPUsMilli, 0, p.Name
			health = SnapHealth{Kind: p.Health.Kind, TimeoutS: p.Health.TimeoutS, Passes: p.Health.Passes}
		}
		args, err := BuildCreate(in)
		if err != nil {
			return &failure{code: CodePolicy, msg: agent.CleanText(err.Error(), 240)}
		}
		rn.cands = append(rn.cands, &member{slot: sl, name: args.Name, ip: in.IP, create: args, health: health, port: in.ContainerPort, memory: in.MemoryMB})
	}
	detail := "address " + rn.ip
	if len(ips) > 1 {
		detail = "addresses " + strings.Join(ips, ", ")
	}
	if len(rep.Warnings) > 0 {
		detail += "; " + rep.Warnings[0]
	}
	if rn.memoryNote != "" {
		detail += "; " + rn.memoryNote
	}
	if rn.archNote != "" {
		detail += "; " + rn.archNote
	}
	if rn.usedNote != "" {
		detail = rn.usedNote + "; " + detail // first: the detail is cut at its end
	}
	return rn.leave(ctx, StageCheck, detail)
}

// environment is the name of the environment the service's project is.
func (rn *run) environment(ctx context.Context) (string, *failure) {
	var name string
	if err := rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT environment FROM projects WHERE id = ?`, rn.svc.projectID).Scan(&name); err != nil {
		if ctx.Err() != nil {
			return "", rn.ctxFailure(ctx)
		}
		return "", &failure{code: CodeDB, msg: "ServerDock's database could not be read, so the deploy stopped before changing anything"}
	}
	return name, nil
}

// needEnvironment refuses, before anything is pulled, an environment whose containers the server's
// agent would refuse.
func (rn *run) needEnvironment(ctx context.Context) *failure {
	name, f := rn.environment(ctx)
	if f != nil || rn.r.canRunEnvironment(name) {
		return f
	}
	return &failure{code: CodeAgentTooOld, msg: "this app is in the " + name + " environment, and the agent on " + rn.r.server.String() + " is too old to run one: upgrade it on the Servers page"}
}

// dropsNetRaw: the server's agent accepts a container without NET_RAW. Without noraw/1
// the request is what it was before plan 0043.
func (r *Runner) dropsNetRaw() bool {
	return !r.bundled || r.server.Local || r.lease == nil || r.lease.HasCap(agent.CapNoRaw)
}

// canRunEnvironment: every agent accepts production; another name needs one that lists it.
func (r *Runner) canRunEnvironment(name string) bool {
	return cmp.Or(name, policy.EnvProduction) == policy.EnvProduction || !r.bundled || r.server.Local || r.lease == nil || r.lease.HasCap(agent.CapEnvironments)
}

// fqdn is SD_FQDN: the service's oldest app domain that serves the app itself (one that sends
// its visitors to another domain comes last), read now (D20); domain changes apply at the next
// deploy. A read error leaves it empty rather than failing a deploy.
func (rn *run) fqdn(ctx context.Context) string {
	var name string
	if err := rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT name FROM domains WHERE service_id = ? AND kind = 'app' ORDER BY redirect_to_id IS NOT NULL, id LIMIT 1`, rn.svc.id).Scan(&name); err != nil {
		return ""
	}
	return name
}

// checkHostLimits refuses a memory or CPU limit that is more than the host has (plan
// 0005 step 10; the same helpers as services.set_resources, called again here because
// the host may have changed since the limit was saved). The totals come from the
// engine facts. A deploy with no limit asks for nothing. When the totals cannot be had
// the deploy fails closed: a transient Docker trouble is retried, a server with no
// source is a policy failure.
func (rn *run) checkHostLimits(ctx context.Context) *failure {
	type limit struct{ mem, cpus int }
	limits := []limit{{rn.snap.MemoryMB, rn.snap.CPUsMilli}}
	for _, p := range rn.snap.Processes {
		limits = append(limits, limit{p.MemoryMB, p.CPUsMilli})
	}
	limits = slices.DeleteFunc(limits, func(l limit) bool { return l == limit{} })
	if len(limits) == 0 {
		return nil
	}
	if rn.r.cfg.Host == nil {
		return &failure{code: CodePolicy, msg: "this deploy has a memory or CPU limit, and this server cannot read the host's totals to check it"}
	}
	f, err := rn.r.cfg.Host.Facts(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return rn.ctxFailure(ctx)
		}
		return &failure{code: CodeDocker, msg: "Docker did not answer, so the memory and CPU limits could not be checked against the host", retry: rn.canRetry()}
	}
	for _, l := range limits {
		if l.mem != 0 {
			if err := policy.ValidateMemoryAgainstHost(l.mem, f.MemTotal); err != nil {
				return &failure{code: CodePolicy, msg: agent.CleanText(err.Error(), 240)}
			}
		}
		if l.cpus != 0 {
			if err := policy.ValidateCPUsAgainstHost(l.cpus, f.NCPU); err != nil {
				return &failure{code: CodePolicy, msg: agent.CleanText(err.Error(), 240)}
			}
		}
	}
	if w := memoryWarning(rn.snap.Replicas, rn.snap.MemoryMB, rn.snap.Processes, rn.snap.Strategy, f.MemTotal); w != "" {
		rn.warn(w)
		rn.memoryNote = w
	}
	// The limit this deploy froze against what the app used lately (plan 0067 D11): a line,
	// never a stop.
	if limit := rn.snap.MemoryMB; limit > 0 {
		if u, ok := recentMemory(ctx, rn.r.cfg.DB.R, rn.svc.id, rn.r.cfg.Now()); ok && u.below(limit) {
			rn.warn(u.warning(limit))
			rn.usedNote = u.short(limit)
		}
	}
	return nil
}

// process is the snapshot's extra process of that name.
func (rn *run) process(name string) Process {
	for _, p := range rn.snap.Processes {
		if p.Name == name {
			return p
		}
	}
	return Process{}
}

// needInstances refuses, before anything is pulled, several containers on a server whose agent
// is too old to make them.
func (rn *run) needInstances() *failure {
	if len(slotsOf(rn.snap.Replicas, rn.snap.Processes)) == 1 || rn.r.canRunInstances() {
		return nil
	}
	return &failure{code: CodeAgentTooOld, msg: "this app has several containers, and the agent on " + rn.r.server.String() + " is too old to run them: upgrade it on the Servers page"}
}

// needRun refuses, before anything is pulled, run options or Docker's health check on a
// server whose agent is too old for them.
func (rn *run) needRun() *failure {
	r := rn.r
	if !rn.snap.needsRunCap() || !r.bundled || r.server.Local || r.lease == nil || r.lease.HasCap(agent.CapRun) {
		return nil
	}
	return &failure{code: CodeAgentTooOld, msg: "this app sets how its containers are started, which the agent on " + r.server.String() + " is too old to do: update the agent on " + r.server.String()}
}

// canRunInstances: the server's agent makes several containers of a deploy and shares requests
// between them.
func (r *Runner) canRunInstances() bool {
	return !r.bundled || r.server.Local || r.lease == nil || r.lease.HasCap(agent.CapInstances)
}

// stopBatches is how many rounds of stops a stop-first deploy may need: containers are
// stopped up to parallelContainers at a time.
func (rn *run) stopBatches(ctx context.Context) int {
	n := len(slotsOf(rn.snap.Replicas, rn.snap.Processes))
	var old int
	if rn.svc.hasActive {
		if err := rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM deploy_instances WHERE deploy_id = ?`, rn.svc.activeDeploy).Scan(&old); err == nil {
			n = max(n, old)
		}
	}
	return (n + parallelContainers - 1) / parallelContainers
}

// loadEnv is what the containers of this version get: the panel's variables and, for names
// the panel does not set, the [env] of the version's serverdock.toml.
func (rn *run) loadEnv(ctx context.Context) ([]policy.EnvVar, *failure) {
	env, f := rn.panelEnv(ctx)
	if f != nil || rn.snap.ConfigFileID == 0 {
		return env, f
	}
	file, err := readStored(ctx, rn.r.cfg.DB.R, rn.r.cfg.Box, rn.svc.id, rn.snap.ConfigFileID)
	if err != nil {
		if ctx.Err() != nil {
			return nil, rn.ctxFailure(ctx)
		}
		var ue *actions.UserError
		if !errors.As(err, &ue) {
			return nil, rn.dbFailure(ctx, err)
		}
		return nil, &failure{code: CodeConfigUnreadable, msg: agent.CleanText(ue.Msg, 240)}
	}
	set := map[string]bool{}
	for _, v := range env {
		set[v.Name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(file.Env)) {
		if !set[name] {
			env = append(env, policy.EnvVar{Name: name, Value: file.Env[name]})
		}
	}
	return env, nil
}

// panelEnv decrypts the env version the snapshot froze. It fails closed: a service
// whose variables were lost (checked again now, so a deploy queued before an
// `admin reset --forget-app-secrets` does not start with none), a version that is
// gone or belongs to another service (the row is read WHERE id = ? AND service_id =
// ?, and its AAD names both), or one that cannot be opened. No error carries a value
// or a cause.
func (rn *run) panelEnv(ctx context.Context) ([]policy.EnvVar, *failure) {
	// One query: the service's env_lost flag and, joined, the version the snapshot names
	// (only when it is this service's: id = ? AND service_id = ?).
	var lost int
	var version sql.NullInt64
	var ct []byte
	err := rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT s.env_lost, v.version, v.ciphertext FROM services s
		LEFT JOIN service_env_versions v ON v.id = ? AND v.service_id = s.id WHERE s.id = ?`, rn.snap.EnvVersionID, rn.svc.id).Scan(&lost, &version, &ct)
	if err != nil {
		if ctx.Err() != nil {
			return nil, rn.ctxFailure(ctx)
		}
		return nil, rn.dbFailure(ctx, err)
	}
	if lost == 1 {
		return nil, &failure{code: CodeEnvLost, msg: EnvLostMessage}
	}
	if rn.snap.EnvVersionID == 0 {
		return nil, nil
	}
	if !version.Valid {
		return nil, &failure{code: CodeEnvGone, msg: "the variables this deploy was queued with no longer exist; save them again or deploy again"}
	}
	doc, err := decodeEnvVersion(rn.r.cfg.Box, rn.svc.id, int(version.Int64), ct)
	if err != nil {
		return nil, &failure{code: CodeEnvUnreadable, msg: "the variables cannot be read right now (the master key or the stored version)"}
	}
	if hasRefs(doc.Vars) {
		_, preview, err := currentSharedIDs(ctx, rn.r.cfg.DB.R, rn.svc.id)
		if err != nil {
			return nil, rn.dbFailure(ctx, err)
		}
		if doc.Vars, err = resolveShared(ctx, rn.r.cfg.DB.R, rn.r.cfg.Box, doc.Vars, preview, rn.snap.sharedIDs()); err != nil {
			var ue *actions.UserError
			if !errors.As(err, &ue) {
				return nil, rn.dbFailure(ctx, err)
			}
			return nil, &failure{code: CodeEnvGone, msg: agent.CleanText(ue.Msg, 240)}
		}
	}
	env := make([]policy.EnvVar, len(doc.Vars))
	for i, v := range doc.Vars {
		// A short shared value is allowed and is not searched for (ADR 0065): the rule that a
		// secret has 8 bytes is for what env_set takes.
		env[i] = policy.EnvVar{Name: v.Name, Value: v.Value, Secret: v.Secret && !(v.Ref && len(v.Value) < policy.MinSecretLen)}
	}
	return env, nil
}

// networkReady refuses the deploy when the app network has a problem. Whenever the
// state is not ok (unknown, or a problem the user may have fixed since: a foreign
// network removed, a VPN overlap gone) it ensures the network again, once per
// deploy: one network_ensure, no timer, so a fixed problem never needs a restart.
func (rn *run) networkReady(ctx context.Context) *failure {
	st := rn.r.cfg.Net.NetworkStatus()
	if st.State != NetOK {
		_ = rn.r.cfg.Net.Run(ctx)
		st = rn.r.cfg.Net.NetworkStatus()
	}
	switch st.State {
	case NetProblem:
		return &failure{code: CodeNetwork, msg: agent.CleanText(st.Reason, 400)}
	case NetUnknown:
		if ctx.Err() != nil {
			return rn.ctxFailure(ctx)
		}
		return &failure{code: CodeDocker, msg: "the app network could not be checked: Docker did not answer", retry: rn.canRetry()}
	}
	return nil
}

// allocate takes the deploy's addresses. A network that was pruned after ServerDock
// created it is ensured again once.
func (rn *run) allocate(ctx context.Context, slots []slot) ([]netip.Addr, *failure) {
	for try := 0; ; try++ {
		addrs, err := rn.r.cfg.Alloc.AllocateAll(ctx, rn.deploy, slots)
		if err == nil {
			rn.op(ctx, nil)
			return addrs, nil
		}
		if ctx.Err() != nil {
			return nil, rn.ctxFailure(ctx)
		}
		if agentops.IsNetworkMissing(err) && try == 0 {
			rn.r.cfg.Net.NetworkGone()
			_ = rn.r.cfg.Net.Run(ctx)
			continue
		}
		var de *Error
		if errors.As(err, &de) {
			switch de.Code {
			case CodeIPPoolExhausted:
				return nil, &failure{code: CodeIPPoolExhausted, msg: de.Msg}
			case CodeAppSubnet:
				return nil, &failure{code: CodeNetwork, msg: agent.CleanText(de.Msg, 400)}
			case CodeDocker:
				rn.op(ctx, de.Err)
				return nil, &failure{code: CodeDocker, msg: de.Msg, retry: rn.canRetry()}
			}
		}
		rn.op(ctx, err)
		if isDockerTrouble(err) {
			return nil, &failure{code: CodeDocker, msg: "Docker could not allocate an address: " + rn.opText(err, "no answer"), retry: rn.canRetry()}
		}
		return nil, &failure{code: CodeDB, msg: "an address could not be recorded"}
	}
}

// ---- stage 3: start ----

func (rn *run) start(ctx context.Context) *failure {
	if f := rn.enter(ctx, StageStart); f != nil {
		return f
	}
	// A stop-first app with files has its containers already (goLive).
	if f := rn.createWithFiles(ctx); f != nil {
		return f
	}
	if f := rn.keepNewData(ctx); f != nil {
		return f
	}
	if err := stoppedCheck(ctx, rn.r.cfg.DB.R, rn.svc.id, rn.job.ID, deploys); err != nil {
		if errors.Is(err, actions.ErrConflict) {
			return &failure{code: CodeCancelled, status: StatusCancelled, msg: refusal(err)}
		}
		return rn.dbFailure(ctx, err)
	}
	for _, c := range rn.cands {
		if err := rn.r.cfg.Ops.ContainerStart(ctx, c.cid); err != nil {
			rn.op(ctx, err)
			if ctx.Err() != nil {
				return rn.ctxFailure(ctx)
			}
			return rn.about(c, &failure{code: CodeStartFailed, msg: "the new version could not be started: " + rn.opText(err, "Docker did not answer")})
		}
		rn.op(ctx, nil)
		// Right away: the restart count the health gate starts from must not already hold the
		// crashes of the time the other containers took to start.
		if f := rn.confirm(ctx, c); f != nil {
			return rn.about(c, f)
		}
	}
	detail := "started at " + rn.ip
	if rn.reused {
		detail = "reused this attempt's container, started at " + rn.ip
	}
	if n := len(rn.cands); n > 1 {
		detail = fmt.Sprintf("started %d containers, the first at %s", n, rn.ip)
	}
	return rn.leave(ctx, StageStart, detail)
}

// deployKindRollback is deploys.kind of a rollback.
const deployKindRollback = "rollback"

// about marks f as being about container c: its log is the one kept, and with several
// containers the message names it. A failure that is the job's own (a cancel, a shutdown)
// is about no container.
func (rn *run) about(c *member, f *failure) *failure {
	if f.code == CodeCancelled || f.code == CodeSuperseded || f.code == CodeShutdown {
		return f
	}
	rn.failedOne = c
	if len(rn.cands) > 1 {
		f.msg = c.label() + ": " + f.msg
	}
	// A rollback runs today's processes on the old image.
	if rn.svc.kind == deployKindRollback && c.process != "" {
		f.msg += "; this version may not have the command of " + c.process + ": remove the process or set another command, then roll back again"
	}
	return f
}

// createWithFiles creates this attempt's containers that do not exist yet and writes the
// config files into each. It does not start them.
func (rn *run) createWithFiles(ctx context.Context) *failure {
	ops := rn.r.cfg.Ops
	projectTried := false
	for i, c := range rn.cands {
		if c.cid != "" {
			continue
		}
		var res agentops.CreateResult
		var err error
		for try := 0; ; try++ {
			before := c.sent
			rn.createSent, c.sent = true, true
			res, err = ops.ContainerCreate(ctx, c.create.Name, c.create.Spec, c.create.IP, c.create.ImageID)
			rn.op(ctx, err)
			if errors.Is(err, ErrNotSent) {
				c.sent = before // the server was gone already: this call made no container
			}
			if err == nil {
				break
			}
			if agentops.IsNetworkMissing(err) && try == 0 && ctx.Err() == nil {
				rn.r.cfg.Net.NetworkGone()
				if rn.r.cfg.Net.Run(ctx); rn.r.cfg.Net.NetworkStatus().State == NetOK {
					continue
				}
			}
			// The agent inspected the project network and it is gone (a prune, or someone
			// removed it since the check stage): ensure it again, once, and create once more.
			// The shared project lock is still held, so ServerDock itself did not remove it.
			if agentops.IsProjectNetworkMissing(err) && rn.r.cfg.Projects != nil && !projectTried && ctx.Err() == nil {
				projectTried = true
				if f := rn.ensureProjectNetwork(ctx); f != nil {
					if rn.stopSent || rn.gap {
						// The old version was stopped for the gap: a retry would run the whole
						// job again over a service that is down. The failure ends the deploy, and
						// finish starts the old container again (restoreOld).
						f.retry = false
					}
					return f
				}
				continue
			}
			return rn.about(c, rn.createFailure(ctx, err))
		}
		// With the last container made, a network that is removed would be refused by the
		// agent (a project's network is never removed while one of its containers exists).
		if i == len(rn.cands)-1 {
			rn.releaseProject()
		}
		rn.cid, c.cid, rn.reused = res.ID, res.ID, rn.reused || res.Existed
		if f := rn.putFiles(ctx); f != nil {
			return rn.about(c, f)
		}
	}
	return nil
}

func (rn *run) createFailure(ctx context.Context, err error) *failure {
	if ctx.Err() != nil {
		return rn.ctxFailure(ctx)
	}
	var oe *agent.OpError
	if errors.As(err, &oe) {
		switch oe.Code {
		case agent.CodeConflict:
			return &failure{code: CodeNameConflict, msg: rn.opText(err, "the container name is taken")}
		case agent.CodePolicy, agent.CodeInvalid:
			return &failure{code: CodePolicy, msg: "the create request was refused: " + rn.opText(err, "refused")}
		case agent.CodeDiskFull:
			return &failure{code: CodeDiskFull, msg: "the server's disk is full"}
		case agent.CodeNotFound:
			if agentops.IsNetworkMissing(err) {
				return &failure{code: CodeNetwork, msg: "the app network does not exist and could not be created again"}
			}
		}
	}
	// Outcome unknown (a timeout, Docker erroring): finish looks the container up
	// by its labels, not by an id that never arrived.
	return &failure{code: CodeStartFailed, msg: "the new version could not be created: " + rn.opText(err, "Docker did not answer")}
}

// confirm is the runner's own inspect of a candidate: it trusts the answer only
// when the agent says the container is ours AND its labels are this service, deploy
// and attempt; then it checks the address and records the container in the state
// map itself (it does not wait for the watcher).
func (rn *run) confirm(ctx context.Context, c *member) *failure {
	st, err := rn.r.cfg.Ops.ContainerInspect(ctx, c.cid)
	rn.op(ctx, err)
	if err != nil {
		if ctx.Err() != nil {
			return rn.ctxFailure(ctx)
		}
		return &failure{code: CodeStartFailed, msg: "the new version could not be inspected: " + rn.opText(err, "Docker did not answer")}
	}
	if !rn.ours(st, c) {
		c.cid = "" // not trusted: the clean-up goes by labels, never by this id
		return &failure{code: CodeStartFailed, msg: "the container that was started is not the one this deploy created"}
	}
	if st.ConfiguredIP != c.ip || (st.IP != "" && st.IP != c.ip) {
		return &failure{code: CodeStartFailed, msg: fmt.Sprintf("the new version is at %s, not at its allocated address %s", shownAddr(st.ConfiguredIP, st.IP), c.ip)}
	}
	tracked, ok := ContainerFromInspect(st)
	if !ok || tracked.Service != rn.svc.id || tracked.Deploy != rn.deploy {
		c.cid = ""
		return &failure{code: CodeStartFailed, msg: "the container that was started is not the one this deploy created"}
	}
	if c.restartKnown {
		// A second look (right before the switch): the baseline from the first one stands, so
		// a restart since the gate began is a failure, never forgotten.
		if st.RestartCount > c.restartBase {
			return rn.restarted(ctx, c, st, true)
		}
	} else {
		c.restartBase, c.restartKnown = st.RestartCount, true // the health gate begins here
	}
	rn.r.cfg.Tracker.Track(tracked)
	rn.started = true
	return nil
}

// waitOOMEvent waits until the events stream has an oom event for the candidate, the
// deadline passes or ctx ends. Docker sends the event before its restart, but the stream
// can deliver it well after (a loaded host, the agent channel), so a restart is only
// called a crash once this wait is over.
func (rn *run) waitOOMEvent(ctx context.Context, cid string, deadline time.Time) {
	step := min(rn.r.cfg.HealthInterval, 50*time.Millisecond)
	for !rn.r.cfg.OOM.Seen(cid) {
		left := time.Until(deadline)
		if left <= 0 {
			return
		}
		t := time.NewTimer(min(step, left))
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return
		}
	}
}

// restarted is the failure of a candidate that Docker restarted after the baseline: oom,
// naming the limit, when the events stream saw an oom event for the container, else a
// crash. wait gives the event one health interval to arrive when it has not yet (the
// event leaves Docker before the restart, so this is the slow-pipe case).
func (rn *run) restarted(ctx context.Context, c *member, st agentops.ContainerState, wait bool) *failure {
	if wait && !st.OOMKilled {
		rn.waitOOMEvent(ctx, c.cid, time.Now().Add(rn.r.cfg.OOMEventWait))
	}
	if st.OOMKilled || rn.r.cfg.OOM.Seen(c.cid) {
		return &failure{code: CodeOOM, msg: oomReason(c.memory)}
	}
	return &failure{code: CodeExited, msg: fmt.Sprintf("the new version keeps crashing (it restarted %d time(s); the last exit code was %d)", st.RestartCount-c.restartBase, st.ExitCode)}
}

func shownAddr(cfg, live string) string {
	if cfg != "" {
		return cfg
	}
	if live != "" {
		return live
	}
	return "no address"
}

// ours is the trust rule for an inspect result: owned AND the labels name this
// service, deploy and attempt.
func (rn *run) ours(st agentops.ContainerState, c *member) bool {
	return st.Owned && st.ID == c.cid &&
		st.Labels[agentops.LabelService] == strconv.FormatInt(rn.svc.id, 10) &&
		st.Labels[agentops.LabelDeploy] == strconv.FormatInt(rn.deploy, 10) &&
		st.Labels[agentops.LabelAttempt] == strconv.Itoa(rn.attempt)
}

// ---- stage 4: health ----

// health is the gate: one loop asks every container that has not passed, once per
// interval, until each had its passes in a row or the longest timeout ran out. All must
// pass.
func (rn *run) health(ctx context.Context) *failure {
	if f := rn.enter(ctx, StageHealth); f != nil {
		return f
	}
	timeout := rn.snap.Settings().HealthTimeoutS
	hctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	for _, c := range rn.cands {
		c.passes, c.passed, c.lastErr = 0, false, ""
	}
	for {
		var ask []*member // inspected fine, to be probed
		ok := map[*member]bool{}
		for _, c := range rn.cands {
			if c.passed {
				continue
			}
			f, inspected := rn.unhealthy(hctx, ctx, c)
			if f != nil {
				if ctx.Err() != nil {
					return f
				}
				return rn.about(c, f)
			}
			switch {
			case !inspected:
			case c.health.Kind == "running":
				ok[c] = true // unhealthy() just saw it running
			default:
				ask = append(ask, c)
			}
		}
		if len(ask) > 0 {
			// The checks run beside each other, so one that hangs does not hold up the
			// others; their answers are judged in order.
			results, errs := make([]agentops.HealthResult, len(ask)), make([]error, len(ask))
			inParallel(len(ask), func(i int) {
				results[i], errs[i] = rn.healthCall(hctx, ask[i].cid, net.JoinHostPort(ask[i].ip, strconv.Itoa(ask[i].port)), ask[i].health)
			})
			for i, c := range ask {
				good, f := rn.judge(hctx, ctx, results[i], errs[i], &c.lastErr)
				if f != nil {
					if ctx.Err() != nil {
						return f
					}
					return rn.about(c, f)
				}
				ok[c] = good
			}
		}
		// A database (always one container) has to answer on its network address too.
		for _, c := range rn.cands {
			if c.passed || !ok[c] {
				continue
			}
			ok[c] = rn.databaseAnswers(hctx, c.cid, &c.lastErr)
			if rn.gate.refused { // plan 0042: waiting does not change a password
				return &failure{code: CodeHealthTimeout, msg: agent.CleanText(c.lastErr, 400)}
			}
		}
		var waiting *member
		for _, c := range rn.cands {
			switch {
			case c.passed:
				continue
			case ok[c]:
				c.passes++
				c.passed = c.passes >= c.health.Passes
			default:
				c.passes = 0
			}
			if !c.passed && waiting == nil {
				waiting = c
			}
		}
		if waiting == nil {
			detail := fmt.Sprintf("healthy: %d consecutive checks passed", rn.snap.Health.Passes)
			if len(rn.cands) > 1 {
				detail = fmt.Sprintf("healthy: all %d containers passed their checks", len(rn.cands))
			}
			return rn.leave(ctx, StageHealth, detail)
		}
		t := time.NewTimer(rn.r.cfg.HealthInterval)
		select {
		case <-hctx.Done():
			t.Stop()
			if ctx.Err() != nil {
				return rn.unhealthyBy(rn.ctxFailure(ctx))
			}
			msg := fmt.Sprintf("the new version was not healthy within %d seconds", timeout)
			if waiting.lastErr != "" {
				msg += " (" + waiting.lastErr + ")"
			}
			return rn.about(waiting, &failure{code: CodeHealthTimeout, msg: agent.CleanText(msg, 400)})
		case <-t.C:
		}
	}
}

// unhealthyBy: a supersede or cancel during the health gate counts as an
// unhealthy result of this candidate (plan 0004, Blue-green table).
func (rn *run) unhealthyBy(f *failure) *failure {
	if f.status != "" && !strings.HasPrefix(f.msg, "unhealthy: ") {
		f.msg = "unhealthy: " + f.msg
	}
	return f
}

// unhealthy is the fail-fast check of a candidate: an inspect showing it exited,
// is restarting or was killed for memory fails the gate at once.
func (rn *run) unhealthy(hctx, ctx context.Context, c *member) (f *failure, inspected bool) {
	lastErr := &c.lastErr
	if ctx.Err() != nil {
		return rn.unhealthyBy(rn.ctxFailure(ctx)), false
	}
	st, err := rn.r.cfg.Ops.ContainerInspect(hctx, c.cid)
	rn.op(hctx, err)
	if err != nil {
		if ctx.Err() != nil {
			return rn.unhealthyBy(rn.ctxFailure(ctx)), false
		}
		if hctx.Err() != nil {
			return nil, false // the gate's own deadline: it says nothing about the app or Docker; the loop reports the timeout
		}
		if f := rn.gateSessionGone(err); f != nil {
			return f, false
		}
		if agentops.IsCode(err, agent.CodeNotFound) {
			// The candidate is gone (removed by hand): waiting out the timeout helps nobody.
			c.cid = ""
			return &failure{code: CodeStartFailed, msg: "the new version's container disappeared while it was being checked (it was removed)"}, true
		}
		// One failed inspect is one failed check, not the end of the gate: Docker
		// may answer the next one. Only the deadline ends it.
		if isDockerTrouble(err) {
			*lastErr = "Docker did not answer the inspect"
		} else {
			*lastErr = rn.opText(err, "the container could not be inspected")
		}
		return nil, false
	}
	if !rn.ours(st, c) {
		c.cid = ""
		return &failure{code: CodeStartFailed, msg: "the container is not the one this deploy created"}, true
	}
	if !c.restartKnown {
		c.restartBase, c.restartKnown = st.RestartCount, true
	}
	grew := st.RestartCount > c.restartBase
	if grew && !st.OOMKilled && !rn.r.cfg.OOM.Seen(c.cid) {
		// The count grew and no oom event has arrived: the event left Docker before the
		// restart, so it may be on its way. Keep waiting (no check these rounds) until
		// OOMEventWait has passed since the restart was first seen, then decide.
		if c.grewAt.IsZero() {
			c.grewAt = time.Now()
		}
		if time.Since(c.grewAt) < rn.r.cfg.OOMEventWait {
			return nil, false
		}
	}
	switch {
	case grew || st.OOMKilled:
		// Docker restarts an OOM-killed candidate and clears OOMKilled, so the reason is
		// oom only when the events stream saw the event for this container (or the
		// inspect still shows the flag, the backstop). The reason names the limit.
		return rn.restarted(ctx, c, st, false), true
	case st.Restarting:
		return &failure{code: CodeExited, msg: fmt.Sprintf("the new version keeps crashing (it restarted after exit code %d)", st.ExitCode)}, true
	case !st.Running:
		return &failure{code: CodeExited, msg: fmt.Sprintf("the new version exited with code %d", st.ExitCode)}, true
	}
	return nil, true
}

// gateSessionGone ends the health gate at once (plan 0036 D3) when an op failed because the
// server's session is gone: a *ServerError that is ErrServerRevoked or ErrServerDisconnected.
// An agent's own error, a registry outage, an op timeout or a protocol error stay one failed
// check. The failure is final (no retry: a retry of a blue-green job would end server_offline and
// hide the real reason, and a stop-first job would run again over a service restoreOld has just
// started); its app_safe follows the usual rule for a failure before the switch.
func (rn *run) gateSessionGone(err error) *failure {
	var se *ServerError
	if !errors.As(err, &se) || !(errors.Is(err, ErrServerRevoked) || errors.Is(err, ErrServerDisconnected)) {
		return nil
	}
	f := rn.serverFailure(err)
	f.retry = false
	return f
}

func (rn *run) probe(hctx, ctx context.Context, target string, h SnapHealth, lastErr *string) (bool, *failure) {
	if h.Kind == "running" {
		return true, nil // the caller just saw it running
	}
	res, err := rn.healthCall(hctx, "", target, h)
	return rn.judge(hctx, ctx, res, err, lastErr)
}

// healthCall asks the agent to check one container: at its address, or, for Docker's own
// check, by its id.
func (rn *run) healthCall(hctx context.Context, cid, target string, h SnapHealth) (agentops.HealthResult, error) {
	if h.Kind == HealthContainer {
		return rn.r.cfg.Ops.HealthCheck(hctx, agentops.HealthArgs{Target: cid, Kind: agentops.KindContainer})
	}
	kind := agentops.KindTCP
	if h.Kind == "http" {
		kind = agentops.KindHTTP
	}
	return rn.r.cfg.Ops.HealthCheck(hctx, agentops.HealthArgs{Target: target, Kind: kind, Path: h.Path, TimeoutMS: agentops.MaxHealthMS})
}

// judge reads the answer of one health check.
func (rn *run) judge(hctx, ctx context.Context, res agentops.HealthResult, err error, lastErr *string) (bool, *failure) {
	rn.op(ctx, err)
	if err != nil {
		if ctx.Err() != nil {
			return false, rn.unhealthyBy(rn.ctxFailure(ctx))
		}
		if hctx.Err() == nil {
			if f := rn.gateSessionGone(err); f != nil {
				return false, f
			}
			var oe *agent.OpError
			if errors.As(err, &oe) && (oe.Code == agent.CodePolicy || oe.Code == agent.CodeRefusedUnowned) {
				return false, &failure{code: CodeNetwork, msg: "ServerDock cannot reach the app network to check the new version: " + rn.opText(err, "refused")}
			}
			*lastErr = rn.opText(err, "the check could not run")
		}
		return false, nil
	}
	if !res.OK && res.Err == agentops.NoHealthCheck { // waiting does not give it one
		return false, &failure{code: CodeHealthTimeout, msg: "there is no Docker health check to wait for: the image has none and the service sets none"}
	}
	if !res.OK {
		if res.Status != 0 {
			*lastErr = fmt.Sprintf("the app answered HTTP %d", res.Status)
		} else {
			*lastErr = res.Err
		}
	}
	return res.OK, nil
}

// ---- the end of a deploy ----

// finish ends the attempt: it removes the candidate (on a FRESH context, so a
// cancelled job context cannot stop the clean-up), records the outcome and returns
// the job's error. A transient failure with attempts left returns a Retryable error
// and leaves the deploy running ("waiting to retry"); anything else is final. A
// job whose context was cancelled (a cancel, a supersede, a session revoke, a
// shutdown) never retries: the scheduler would refuse the requeue and end the job
// cancelled, and the row must not be left "waiting".
func (rn *run) finish(f *failure) error {
	if rn.committed {
		// Past the commit the candidate is the live version: it is never removed, and
		// nothing that happened after it can fail the deploy (switch.go).
		return rn.finishCommitted(f)
	}
	if f == nil {
		f = &failure{code: CodeStartFailed, msg: "the deploy ended without a result"}
	}
	if rn.srvErr != nil && f.status == "" && f.code != CodeSuperseded && f.code != CodeCancelled {
		// The server dropped (or was revoked) during the job: that is the reason, whatever
		// stage noticed it. A revoked server is never retried.
		f.code = serverErrCode(rn.srvErr)
		if errors.Is(rn.srvErr, ErrServerRevoked) {
			f.retry = false
		}
		if !strings.Contains(f.msg, rn.svcServerName()) {
			f.msg = agent.CleanText(rn.srvErr.Error(), 120) + ": " + f.msg
		}
	}
	bound := rn.cleanupBound() // 30 s, or 5 s when the process is going away
	if rn.switched {
		// The routes may point at the candidate (a panic, or any early return, after
		// the switch): put them back BEFORE it is removed, so no route names a
		// container that is gone and whose address may be handed out again.
		f = rn.unwindSwitch(f)
	}
	fctx, cancel := context.WithTimeout(context.WithoutCancel(rn.jobCtx), bound)
	defer cancel()
	// Stop-first starts the previous version again only when no candidate is left.
	left := false
	if !f.keep {
		left = rn.removeCandidates(fctx, f)
	}
	if left && (rn.gap || rn.stopSent) {
		f.keep, f.left = true, true
	}
	if rn.gap || rn.stopSent {
		// Stop-first. If the candidate is KEPT (the proxy may still point at it, or the
		// commit's outcome is unknown) the previous container is never started: two
		// versions would run, one possibly serving. Everything is left for the resync.
		// Otherwise the page comes down and the previous container comes back, on its
		// own fresh context (stopfirst.go).
		if f.keep {
			f = rn.leaveKept(f)
		} else {
			f = rn.restoreOld(f)
		}
	}
	if rn.stoppedOutside && !f.keep && !left {
		rn.startOutsideAgain(f)
	}
	if f.noRecord {
		return errors.New(rn.errText(f))
	}
	// The end of the row gets its own fresh, short budget: a removal that used up
	// its own must not stop the deploy from being recorded as ended.
	rbound := min(bound, 10*time.Second)
	rctx, rcancel := context.WithTimeout(context.WithoutCancel(rn.jobCtx), rbound)
	defer rcancel()

	if f.retry && rn.jobCtx.Err() != nil {
		// The transient failure lost the race against a cancel, a supersede, a revoke
		// or a shutdown: the deploy reads that, not the pull error.
		f = rn.ctxFailure(rn.jobCtx)
	}
	if f.retry && rn.canRetry() {
		rn.recordRetry(rctx, f)
		return jobs.Retryable(errors.New(rn.errText(f)))
	}
	rn.recordFinal(rctx, f)
	return errors.New(rn.errText(f))
}

// errText is the text of the error the run returns, which the scheduler writes to
// jobs.error: the failure's message with the deploy's secrets removed (clean, then
// redact; the store cuts it afterwards), or the fixed text when they cannot be
// gathered. The same rule as the deploy's own reason.
func (rn *run) errText(f *failure) string { return rn.safeMsg(context.Background(), f.msg) }

// removeCandidates stops and removes this attempt's containers, beside each other: those
// known by id and, when a create was sent, every container of this install carrying this
// service, deploy and attempt in its labels (a create whose answer never arrived leaves one
// that no id is known of). A candidate the switch never reached never served traffic and is
// stopped with no grace; one the routes pointed at (rn.switched) may have, and gets
// stop_grace_s. Each is forgotten (Untrack) only after its removal succeeded. It reports
// whether one may still be running.
func (rn *run) removeCandidates(ctx context.Context, f *failure) (left bool) {
	ops := rn.r.cfg.Ops
	names := map[string]string{} // id -> container name
	for _, c := range rn.cands {
		if c.cid != "" {
			names[c.cid] = c.name
		}
	}
	if rn.createSent {
		if list, err := ops.ContainerList(ctx); err == nil {
			rn.op(ctx, nil)
			for _, c := range list.Containers {
				if !c.Unowned && c.Labels.Service == strconv.FormatInt(rn.svc.id, 10) && c.Labels.Deploy == strconv.FormatInt(rn.deploy, 10) &&
					c.Labels.Attempt == strconv.Itoa(rn.attempt) {
					names[c.ID] = c.Name
				}
			}
		} else {
			rn.op(ctx, err)
			rn.r.cfg.Log.Warn("could not look for a candidate by its labels; the next resync removes it", "deploy", rn.deploy)
			// A container made by a create with no answer would not be seen.
			left = slices.ContainsFunc(rn.cands, func(c *member) bool { return c.sent && c.cid == "" })
		}
	}
	if len(names) == 0 {
		return left
	}
	want := ""
	switch {
	case rn.failedOne != nil:
		want = rn.failedOne.name
	case len(rn.cands) > 0:
		want = rn.cands[0].name
	}
	rn.keepCandidateLog(ctx, logContainer(names, want), f)
	ids := slices.Sorted(maps.Keys(names))
	stops, removals := make([]error, len(ids)), make([]error, len(ids))
	inParallel(len(ids), func(i int) {
		stops[i] = rn.stopCandidate(ctx, ids[i])
		if agentops.IsCode(stops[i], agent.CodeNotFound) {
			return
		}
		// The removal has its own bound: a switched candidate stopped with a long
		// grace must not be left behind because the clean-up context ran out.
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), RemoveBound)
		if rn.shuttingDown() {
			rcancel()
			rctx, rcancel = context.WithTimeout(context.WithoutCancel(ctx), rn.r.cfg.ShutdownCleanupBound)
		}
		defer rcancel()
		removals[i] = ops.ContainerRemove(rctx, ids[i])
	})
	for i, id := range ids {
		stopErr, rmErr := stops[i], removals[i]
		if agentops.IsCode(stopErr, agent.CodeNotFound) {
			rn.r.cfg.Tracker.Untrack(id)
			continue
		}
		if stopErr != nil {
			rn.op(ctx, stopErr)
			rn.r.cfg.Log.Warn("the candidate could not be stopped; the next resync removes it", "deploy", rn.deploy)
		}
		switch {
		case rmErr == nil || agentops.IsCode(rmErr, agent.CodeNotFound):
			if stopErr == nil {
				rn.op(ctx, nil) // both succeeded: Docker answers
			}
			rn.r.cfg.Tracker.Untrack(id)
		default:
			rn.op(ctx, rmErr)
			rn.r.cfg.Log.Warn("the candidate could not be removed; the next resync removes it", "deploy", rn.deploy)
			left = left || stopErr != nil
		}
	}
	return left
}

// safeMsg removes the deploy's secrets from a failure message. It runs BEFORE the
// message is cut to MaxReasonText or MaxDetailText: a cut first could split a
// secret and leave its start in the row. If the secrets cannot be gathered the
// message is replaced by a fixed text that names the stage (fail closed).
func (rn *run) safeMsg(_ context.Context, msg string) string {
	rd, ok := rn.redactor()
	if !ok {
		return fmt.Sprintf("the %s stage failed (details withheld: secrets unavailable)", orDefault(rn.stage, "deploy"))
	}
	return rd.String(agent.CleanText(msg, wideCap(len(msg)))) // clean first: see cleanRedactCut
}

func (rn *run) recordRetry(ctx context.Context, f *failure) {
	detail := fmt.Sprintf("waiting to retry (attempt %d of %d): %s", rn.attempt+1, rn.job.MaxAttempts, rn.safeMsg(ctx, f.msg))
	err := rn.r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE deploy_stages SET state = 'pending', detail = ? WHERE deploy_id = ? AND stage = ?`,
			agent.CleanText(detail, agent.MaxDetailText), rn.deploy, orDefault(rn.stage, StagePull))
		return err
	})
	if err != nil {
		rn.r.cfg.Log.Error("a retry could not be recorded", "deploy", rn.deploy, "err", err.Error())
	}
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func (rn *run) recordFinal(ctx context.Context, f *failure) {
	msg := rn.safeMsg(ctx, f.msg)
	status := rn.statusOf(f)
	safe := rn.appSafe(f)
	err := rn.r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var by any
		if f.by > 0 {
			by = f.by
		}
		// Only a row that is still live: an end state the queue wrote (a cancel, a
		// supersede of a queued deploy) is not rewritten.
		if sw := rn.snap.Switch; sw != nil {
			note, query, arg := store.NewDataNote, `SELECT EXISTS (SELECT 1 FROM spare_volumes WHERE job_id = ? AND state = 'ready' AND reason = 'upgrade')`, rn.job.ID
			if sw.Reason != SwitchUpgrade {
				note, query, arg = store.OtherDataNote, `SELECT EXISTS (SELECT 1 FROM deploy_stages WHERE deploy_id = ? AND stage IN ('before_deploy', 'start') AND state IN ('running', 'ok', 'failed'))`, rn.deploy
			}
			var ran bool
			if err := tx.QueryRowContext(ctx, query, arg).Scan(&ran); err != nil {
				return err
			}
			if ran && status != StatusSucceeded {
				msg = note + "; " + msg
			}
		}
		// Plan 0052 D3: a failed deploy of a stopped service says that it is still stopped.
		if status == StatusFailed && !strings.Contains(msg, deployFailedStopped) {
			// A lookup that fails only leaves the sentence out: the end of the deploy is
			// recorded whatever else can be read.
			if down, err := keptDown(ctx, tx, rn.svc.id); err == nil && down {
				msg += "; " + deployFailedStopped
			}
		}
		res, err := tx.ExecContext(ctx, `UPDATE deploys SET status = ?, reason_code = ?, reason = ?, app_safe = ?, superseded_by = COALESCE(?, superseded_by),
			finished_at = ? WHERE id = ? AND status IN ('queued', 'running')`, status, f.code, agent.CleanText(msg, agent.MaxReasonText), safe, by, rn.now(), rn.deploy)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		if rn.stage != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE deploy_stages SET state = 'failed', finished_at = ?, detail = ? WHERE deploy_id = ? AND stage = ? AND state IN ('running', 'pending')`,
				rn.now(), rn.failDetail(msg), rn.deploy, rn.stage); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE deploy_stages SET state = 'skipped' WHERE deploy_id = ? AND state = 'pending'`, rn.deploy)
		return err
	})
	if err != nil {
		rn.r.cfg.Log.Error("the end of a deploy could not be recorded (the boot pass settles it)", "deploy", rn.deploy, "err", err.Error())
		return
	}
	if _, err := PruneDeploys(ctx, rn.r.cfg.DB, rn.svc.id); err != nil {
		rn.r.cfg.Log.Warn("old deploys could not be pruned", "err", err.Error())
	}
	rn.pruneLogs(ctx)
}

// failDetail is the failed stage's detail: the failure, then (if the candidate's log
// could not be kept) the note, which is never the part that gets cut.
func (rn *run) failDetail(msg string) string {
	if rn.logNote == "" {
		return agent.CleanText(msg, agent.MaxDetailText)
	}
	note := agent.CleanText(rn.logNote, 140)
	return agent.CleanText(msg, agent.MaxDetailText-len(note)-2) + "; " + note
}

// pruneLogs deletes the service's deploy logs beyond its newest ten (lazy: it runs
// when a deploy finishes, never on a timer).
func (rn *run) pruneLogs(ctx context.Context) {
	if rn.r.cfg.PruneLogs != nil {
		rn.r.cfg.PruneLogs(ctx, rn.svc.id)
	}
}

// keepBound and gapKeepBound bound the time spent keeping a log where something is
// waiting for it: a deploy's own clean-up, and the stop-first gap, where the app shows
// the maintenance page until the previous container is started again (variables so a
// test can shorten them).
var (
	keepBound    = recordBound
	gapKeepBound = 3 * time.Second
)

// logBound is how long keeping a log may take now, and false when it must be skipped:
// never at shutdown (the clean-up has 5 s for the stop and the removal, and the next
// start's resync keeps the log of a candidate that is left), at most a third of what
// is left of the clean-up context otherwise, and 3 s in the stop-first gap.
func (rn *run) logBound(ctx context.Context) (time.Duration, bool) {
	if rn.shuttingDown() {
		return 0, false
	}
	b := keepBound
	if dl, ok := ctx.Deadline(); ok {
		b = min(b, time.Until(dl)/3)
	}
	if rn.gap || rn.stopSent {
		b = min(b, gapKeepBound)
	}
	return b, b > 0
}

// keepCandidateLog keeps the tail of the candidate's output before it is stopped (a
// candidate that was never live has nothing to wait for, and in the stop-first gap
// the previous version must come back at once, so the stop is not put off by it).
// When the log is not kept the failed stage's detail says so (rn.logNote).
func (rn *run) keepCandidateLog(ctx context.Context, id string, f *failure) {
	if id == "" || rn.noLogs {
		return
	}
	keep := rn.r.cfg.KeepLog
	if rn.r.cfg.KeepLogNote != nil {
		keep = func(ctx context.Context, d int64, c string) error { return rn.r.cfg.KeepLogNote(ctx, d, c, f.msg) }
	}
	if keep == nil {
		return
	}
	b, ok := rn.logBound(ctx)
	if !ok {
		return
	}
	kctx, cancel := context.WithTimeout(ctx, b)
	defer cancel()
	if err := keep(kctx, rn.deploy, id); err != nil && !errors.Is(err, ErrOlderDeploy) {
		rn.logNote = "log not kept: " + agent.CleanText(err.Error(), 120)
		rn.r.cfg.Log.Warn("the candidate's log was not kept", "deploy", rn.deploy, "err", rn.logNote)
	}
}

func (rn *run) svcServerName() string {
	var se *ServerError
	if errors.As(rn.srvErr, &se) {
		return se.Server
	}
	return "\x00"
}
