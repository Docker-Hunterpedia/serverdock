package deploy

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// services.stop and services.start (plan 0052): the actions that queue them and the jobs
// that run them.

// PowerQueue queues a Stop or a Start: *jobs.Scheduler.
type PowerQueue interface {
	EnqueueStop(ctx context.Context, n jobs.PowerJob) (jobs.Powered, error)
	EnqueueStart(ctx context.Context, n jobs.PowerJob) (jobs.Powered, error)
}

// PowerOut is the output of services.stop and services.start: queued, not done.
type PowerOut struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Job     int64  `json:"job"`
	Status  string `json:"status" doc:"queued: it runs when the service's other work has ended; poll services.get"`
	// Deploy is set when Start deploys the live version again, because its containers are gone.
	Deploy int `json:"deploy,omitempty" doc:"set when the containers were gone, so the live version is deployed again"`
}

// RunPowerIn is the input of jobs.run_stop and jobs.run_start.
type RunPowerIn struct {
	Job int64 `json:"job"`
}

// Validate implements actions.Validator.
func (in RunPowerIn) Validate() error {
	if in.Job < 1 {
		return errors.New("job must be a job id")
	}
	return nil
}

// RunPowerOut is what they return.
type RunPowerOut struct {
	Service string `json:"service"`
	Status  string `json:"status"`
}

// RefusedStopped is the reason of a refused push to a stopped service.
const RefusedStopped = "stopped"

// StopOut is what is known of a Stop, or of a Start that failed.
type StopOut struct {
	At      string `json:"at,omitempty" doc:"when it was stopped; left out for a failed Start"`
	ByAdmin bool   `json:"by_admin,omitempty" doc:"an administrator stopped it: only an administrator starts it"`
	// WaitingFor is the job that holds the service while the app still runs.
	WaitingFor string `json:"waiting_for,omitempty" doc:"while stopping: the kind of job the Stop waits for (backup, deploy, build, ...); the app still runs"`
	Reason     string `json:"reason,omitempty" doc:"why the Stop or the Start failed"`
	// Progress is set only while Docker is stopping the containers.
	Progress *StopProgressOut `json:"progress,omitempty" doc:"while Docker stops the containers: the seconds passed and the longest wait"`
}

// StopProgressOut counts a stop (plan 0069). All three are always there, so one number never
// comes alone.
type StopProgressOut struct {
	ElapsedS int  `json:"elapsed_s" doc:"seconds since Docker was asked, at most longest_s"`
	LongestS int  `json:"longest_s" doc:"the longest Docker waits before it ends the containers"`
	Over     bool `json:"over" doc:"that time has passed"`
}

// stopProgress is what is said of a stop that runs.
func stopProgress(at stopAt, now time.Time) *StopProgressOut {
	passed, longest := now.Sub(at.start), int(at.longest/time.Second)
	return &StopProgressOut{ElapsedS: min(max(int(passed/time.Second), 0), longest), LongestS: longest, Over: passed >= at.longest}
}

// powerState puts the wanted state into o.State (plan 0052). "stopped" is said only when the
// service is wanted stopped and no container of it runs.
func (d *svcDeps) powerState(ctx context.Context, o *ServiceOut, r svcRow) {
	work := strings.SplitN(r.power.String, "\x1f", 4)
	for len(work) < 4 {
		work = append(work, "")
	}
	// overtaken: a deploy or restart queued after that job has succeeded since.
	kind, state, overtaken, reason := work[0], work[1], work[2] == "1", work[3]
	waits := state == jobs.StateQueued || state == jobs.StateRunning
	if !r.stoppedAt.Valid {
		// A Start is not over before its health check is, whatever the containers do.
		if kind != jobs.KindServiceStart || o.State == ServiceUnknown {
			return
		}
		switch {
		case waits:
			o.State = ServiceStarting
		// A static site is what the proxy says: once it has the routes, the failure is past.
		case state == jobs.StateFailed && !overtaken && (!r.static.Valid || d.Routes == nil || d.Routes.Stale()):
			o.State, o.Stop = ServiceStartFailed, &StopOut{Reason: reason}
		}
		return
	}
	o.Stop = &StopOut{At: r.stoppedAt.String, ByAdmin: r.stoppedByAdmin}
	routes := d.Routes
	if r.server.Valid {
		routes = nil
		if d.Servers != nil && (d.Gate == nil || !errors.Is(d.Gate.Check(ctx, RemoteServer(r.server.String), agent.CapStop), ErrAgentTooOld)) {
			routes = d.Servers.View(ctx, r.server.String).Routes
		} else {
			o.State = ServiceUnknown
		}
	}
	if o.State == ServiceUnknown || routes == nil {
		// Last known: what was wanted, and seen when it was.
		if r.server.Valid {
			o.State, o.LastKnownState = ServiceUnknown, ServiceStopped
		}
		return
	}
	// A static site has no container: the proxy's answer is its whole stop, so only the Stop
	// job's own end says it is stopped.
	if r.static.Valid {
		switch {
		case r.startingUp:
			o.State = ServiceStarting
		case kind == jobs.KindServiceStop && waits:
			o.State = ServiceStopping
			if state == jobs.StateQueued {
				o.Stop.WaitingFor = r.runningJob.String
			}
		// Also a Stop that was cut off (cancelled): until the proxy has the change it may still serve.
		case kind == jobs.KindServiceStop && state != jobs.StateSucceeded && routes.Stale():
			if state != jobs.StateFailed {
				reason = stoppedMaybeServed
			}
			o.State, o.Stop.Reason = ServiceStopFailed, reason
		default:
			o.State = ServiceStopped
		}
		return
	}
	runs := slices.ContainsFunc(routes.State().snapshot(), func(c Container) bool {
		return c.Service == r.id && (c.State == StateRunning || c.State == StateRestarting || c.State == "paused")
	})
	switch {
	case r.startingUp:
		o.State = ServiceStarting
	case !runs:
		o.State = ServiceStopped
	case r.restoredStop:
		// Both are offered: Start keeps it running, Retry stop stops it.
		o.State, o.Stop.Reason = ServiceStopFailed, stoppedInBackup
	case kind == jobs.KindServiceStop && state == jobs.StateFailed:
		o.State, o.Stop.Reason = ServiceStopFailed, reason
	case kind != jobs.KindServiceStop || !waits:
		// Nothing is going to stop it: say so, and offer the Stop again.
		o.State, o.Stop.Reason = ServiceStopFailed, stoppedRunsAgain
	default:
		o.State = ServiceStopping
		if kind == jobs.KindServiceStop && state == jobs.StateQueued {
			o.Stop.WaitingFor = r.runningJob.String
		} else if at, ok := routes.stopOf(r.id); ok {
			o.Stop.Progress = stopProgress(at, time.Now())
		}
	}
}

// The last power work of a service, as a failed or waiting state names it.
const (
	ServiceStopping    = "stopping"
	ServiceStopped     = "stopped"
	ServiceStopFailed  = "stop_failed"
	ServiceStarting    = "starting"
	ServiceStartFailed = "start_failed"
)

// stopTimeoutSlack is added to the grace time of a Stop's job.
const stopTimeoutSlack = 30

const (
	stoppedMaybeServed = "the proxy did not take the change yet, so the site may still be served"
	stoppedRunsAgain   = "it was stopped and runs again: something outside ServerDock started it; press Retry stop"
	stoppedInBackup    = "the restored backup says it was stopped, but it runs: press Start to keep it running, or Retry stop to stop it"
	stopNeverDeployed  = "%s was never deployed: there is nothing to stop"
	stopRunningTask    = "a scheduled job or a one-off command of this service is running: wait for it, or stop it"
	stopBusyData       = "the service's data is being restored or switched: stop it when that has ended"
	memberNoDatabase   = "only an administrator stops or starts a database"
	startNeedsUnlock   = "Its containers are gone, so Start would have to deploy. Lift the lock first."
)

func (d *svcDeps) powerQueue() (PowerQueue, error) {
	q, ok := d.Jobs.(PowerQueue)
	if !ok {
		return nil, actions.Unavailable("stopping and starting are not available on this server")
	}
	return q, nil
}

// powerGate is what Stop and Start both check: a server that is away or whose agent is too
// old, and a member at a database.
func (d *svcDeps) powerGate(ctx context.Context, c actions.Call, r svcRow) error {
	if c.Actor.Role() == actions.RoleMember {
		var pooler bool
		if err := d.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM db_poolers WHERE service_id = ?)`, r.id).Scan(&pooler); err != nil {
			return err
		}
		if r.database || pooler {
			return &actions.DeniedError{Reason: memberNoDatabase}
		}
	}
	if r.moved {
		return actions.Conflict("this app was moved: it cannot be stopped or started here")
	}
	if !r.server.Valid {
		return nil
	}
	if d.Gate == nil {
		return actions.Conflict("this service runs on %s, which is not available here", agent.CleanText(r.server.String, 64))
	}
	if err := d.Gate.Check(ctx, RemoteServer(r.server.String), agent.CapDeploy, agent.CapStop); err != nil {
		return gateConflict(err)
	}
	return nil
}

// stopTimeout is the job's recorded budget.
func (d *svcDeps) stopTimeout(ctx context.Context, r svcRow) (int, error) {
	n, err := d.restartBudget(ctx, r)
	return n + stopTimeoutSlack, err
}

func enqueueError(err error) error {
	var held *jobs.HeldError
	switch {
	case errors.As(err, &held):
		return actions.Conflict("%s", held.Error())
	case errors.Is(err, jobs.ErrBusyData):
		return actions.Conflict("%s", stopBusyData)
	case errors.Is(err, jobs.ErrDataSwitching):
		return actions.Conflict("%s", dataSwitchingMessage)
	case errors.Is(err, jobs.ErrServiceDeleting):
		return actions.Conflict("the service is being deleted")
	case errors.Is(err, jobs.ErrActorSessionGone):
		return &actions.DeniedError{Reason: SessionGoneMessage}
	case errors.Is(err, jobs.ErrInvalid):
		return actions.InvalidInput("%v", strings.TrimPrefix(err.Error(), "jobs: invalid request: "))
	}
	return err
}

func (d *svcDeps) stop(ctx context.Context, c actions.Call, in ServiceRefIn) (PowerOut, error) {
	q, err := d.powerQueue()
	if err != nil {
		return PowerOut{}, err
	}
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return PowerOut{}, err
	}
	if !r.activeDeploy.Valid {
		return PowerOut{}, actions.Conflict(stopNeverDeployed, in.Service)
	}
	if err := d.powerGate(ctx, c, r); err != nil {
		return PowerOut{}, err
	}
	budget, err := d.stopTimeout(ctx, r)
	if err != nil {
		return PowerOut{}, err
	}
	out, err := q.EnqueueStop(ctx, jobs.PowerJob{ServiceID: r.id, Actor: jobs.ActorOf(c.Actor), TimeoutS: budget, ByAdmin: c.Actor.Admin(),
		InTx: func(ctx context.Context, tx *sql.Tx) error {
			if err := movingRefusal(ctx, tx, r.id); err != nil {
				return err
			}
			if kept, err := serviceVersionsKept(ctx, tx, r.id); err != nil {
				return err
			} else if kept {
				return actions.Conflict("%s", versionsKeptMessage)
			}
			var busy bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM task_runs WHERE service_id = ? AND state = 'running' AND kind IN ('cron', 'run'))`, r.id).Scan(&busy); err != nil {
				return err
			}
			if busy {
				return actions.Conflict("%s", stopRunningTask)
			}
			return nil
		}})
	if err != nil {
		return PowerOut{}, enqueueError(err)
	}
	d.ensureRoutes(ctx)
	return PowerOut{Service: r.project + "/" + r.name, Job: out.JobID, Status: jobs.StateQueued}, nil
}

func (d *svcDeps) start(ctx context.Context, c actions.Call, in ServiceRefIn) (PowerOut, error) {
	q, err := d.powerQueue()
	if err != nil {
		return PowerOut{}, err
	}
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return PowerOut{}, err
	}
	stopped, err := loadStop(ctx, d.DB.R, r.id)
	if err != nil {
		return PowerOut{}, err
	}
	if !stopped.stopped {
		last, err := lastPower(ctx, d.DB.R, r.id)
		if err != nil {
			return PowerOut{}, err
		}
		if last.kind != jobs.KindServiceStart || last.state != jobs.StateFailed {
			return PowerOut{}, actions.Conflict("%s is not stopped", in.Service)
		}
	}
	if err := d.powerGate(ctx, c, r); err != nil {
		return PowerOut{}, err
	}
	// Starting it is the whole point, so a token needs no start: true here.
	if err := mayStart(ctx, d.DB.R, r.id, c.Actor, true); err != nil {
		return PowerOut{}, err
	}
	if err := mayRun(ctx, d.DB.R, d.Hooks, r.id, 0, &c.Actor); err != nil {
		return PowerOut{}, err
	}
	if !r.activeDeploy.Valid {
		return PowerOut{}, actions.Conflict("%s has no live version to start; deploy it first", in.Service)
	}
	// Containers that are gone (removed by hand, pruned) cannot be started: the live version
	// is deployed again.
	if d.state(r) == ServiceMissing && !isStatic(ctx, d.DB.R, r.id) && !r.server.Valid {
		// Plan 0074: that would be a deploy, and one would also apply the saved changes.
		var locked *jobs.LockedError
		switch err := jobs.RefuseLocked(ctx, d.DB.R, r.id, "redeploy", false); {
		case errors.As(err, &locked):
			return PowerOut{}, actions.Conflict("%s", startNeedsUnlock)
		case err != nil:
			return PowerOut{}, err
		}
		out, err := d.redeploy(withStart(ctx, true), c, RedeployIn{Service: in.Service})
		if err != nil {
			return PowerOut{}, err
		}
		return PowerOut{Service: out.Service, Job: out.Job, Status: out.Status, Deploy: out.Deploy}, nil
	}
	budget, err := d.restartBudget(ctx, r)
	if err != nil {
		return PowerOut{}, err
	}
	out, err := q.EnqueueStart(ctx, jobs.PowerJob{ServiceID: r.id, Actor: jobs.ActorOf(c.Actor), TimeoutS: budget,
		InTx: func(ctx context.Context, tx *sql.Tx) error {
			// Asked again with the write: an administrator may have stopped it meanwhile.
			return mayStart(ctx, tx, r.id, c.Actor, true)
		}})
	if err != nil {
		return PowerOut{}, enqueueError(err)
	}
	d.ensureRoutes(ctx)
	return PowerOut{Service: r.project + "/" + r.name, Job: out.JobID, Status: jobs.StateQueued}, nil
}

// powerWork is the newest Stop or Start job of a service.
type powerWork struct {
	kind, state, reason string
}

func lastPower(ctx context.Context, q rowQuerier, service int64) (powerWork, error) {
	var w powerWork
	err := q.QueryRowContext(ctx, `SELECT kind, state, COALESCE(error, '') FROM jobs WHERE lock_key = ? AND kind IN ('service_stop', 'service_start') ORDER BY id DESC LIMIT 1`,
		jobs.LockKey(service)).Scan(&w.kind, &w.state, &w.reason)
	if errors.Is(err, sql.ErrNoRows) {
		return powerWork{}, nil
	}
	return w, err
}

// powerJob reads the job of a Stop or a Start, and picks the runner of the service's server.
func (r *Runner) powerJob(ctx context.Context, jobID int64) (jobs.Job, int64, error) {
	if r.cfg.Ops == nil || r.cfg.Tracker == nil || r.cfg.Routes == nil {
		return jobs.Job{}, 0, errors.New("stopping and starting are not wired on this server")
	}
	j, err := r.cfg.Jobs.Get(ctx, jobID)
	if err != nil {
		return jobs.Job{}, 0, errors.New("the job could not be read")
	}
	var p restartPayload
	if err := agent.DecodeArgs(j.Payload, &p); err != nil || p.Service < 1 {
		return jobs.Job{}, 0, errors.New("the job has no service")
	}
	return j, p.Service, nil
}

func (r *Runner) serviceName(ctx context.Context, service int64) string {
	var ref string
	_ = r.cfg.DB.R.QueryRowContext(ctx, `SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, service).Scan(&ref)
	return ref
}

// applyStoppedRoutes makes the proxy follow the database: the 503 of a stopped service, or
// the app again. A proxy that is not up yet reads the same from the database when it is.
func (r *Runner) applyStoppedRoutes(ctx context.Context) error {
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ApplyBound)
	defer cancel()
	routes, ok := r.cfg.Routes.(interface {
		ApplyRoutes(context.Context, func() error) error
	})
	if !ok {
		return nil
	}
	err := routes.ApplyRoutes(actx, func() error { return nil })
	if errors.Is(err, ErrRoutesNotReady) {
		return nil
	}
	if err != nil {
		r.cfg.Log.Warn("the routes could not be applied; the next change does it", "err", err.Error())
	}
	return err
}

func (r *Runner) isStatic(ctx context.Context, service int64) bool {
	return isStatic(ctx, r.cfg.DB.R, service)
}

// awayError is that the service's server cannot be used now: nothing was done there.
type awayError string

func (e awayError) Error() string { return string(e) }

// onServer runs do with the runner of the service's server.
func (r *Runner) onServer(ctx context.Context, service int64, do func(context.Context, *Runner) (RunPowerOut, error)) (RunPowerOut, error) {
	if !r.bundled && r.cfg.Servers != nil {
		srv, err := r.serverOfService(ctx, service)
		if err != nil {
			return RunPowerOut{}, errors.New("the service could not be read, so nothing was changed")
		}
		if !srv.Local {
			rr, release := r.pick(ctx, srv)
			defer release()
			// A runner for a server that cannot be used still holds this server's Ops: nothing
			// may be asked of them, and nothing was done there.
			if rr.pickErr != nil {
				return RunPowerOut{}, awayError(agent.CleanText(rr.pickErr.Error(), 240))
			}
			out, err := do(rr.leaseCtx(ctx), rr)
			rr.afterJob(ctx, service)
			return out, err
		}
	}
	if r.pickErr != nil {
		return RunPowerOut{}, awayError(agent.CleanText(r.pickErr.Error(), 240))
	}
	return do(ctx, r)
}

// runStop is jobs.run_stop's Execute.
func (r *Runner) runStop(ctx context.Context, jobID int64) (RunPowerOut, error) {
	j, service, err := r.powerJob(ctx, jobID)
	if err != nil {
		return RunPowerOut{}, err
	}
	out, err := r.onServer(ctx, service, func(ctx context.Context, r *Runner) (RunPowerOut, error) {
		unlock, err := r.cfg.Locks.Lock(ctx, service)
		if err != nil {
			return RunPowerOut{}, context.Cause(ctx)
		}
		defer unlock()
		out := RunPowerOut{Service: r.serviceName(ctx, service)}
		s, err := loadStop(ctx, r.cfg.DB.R, service)
		if err != nil {
			return out, jobs.Retryable(errors.New("the service could not be read, so nothing was stopped"))
		}
		if !s.stopped {
			out.Status = "not stopped: it was started again"
			return out, nil
		}
		// The 503 first, so that visitors are not sent to containers that are going away. For a
		// static site it is the whole stop, so a refusal fails the job.
		if err := r.applyStoppedRoutes(ctx); err != nil && r.isStatic(ctx, service) {
			return out, jobs.Retryable(errors.New("the proxy did not take the change, so the site is still served: " + agent.CleanText(err.Error(), 160)))
		}
		if err := r.stopContainers(ctx, service); err != nil {
			return out, jobs.Retryable(err)
		}
		out.Status = "stopped"
		return out, nil
	})
	final := err == nil || !jobs.IsRetryable(err) || j.Attempt >= j.MaxAttempts
	// A job cut off because ServerDock is shutting down has not failed: the next start and the
	// resync finish it.
	if r.cfg.OnStop != nil && final && ctx.Err() == nil && (err != nil || out.Status == "stopped") {
		r.cfg.OnStop(service, err == nil, j.Actor.Kind+":"+j.Actor.ID)
	}
	return out, err
}

// stopContainers stops every running container of the service, of any version, and looks
// again: it is nil only when none of them runs.
func (r *Runner) stopContainers(ctx context.Context, service int64) error {
	var graceS int
	if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT MAX(s.stop_grace_s, COALESCE(CASE WHEN json_valid(d.snapshot_json) THEN json_extract(d.snapshot_json, '$.stop_grace_s') END, 0))
		FROM services s LEFT JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, service).Scan(&graceS); err != nil {
		return errors.New("the service could not be read, so nothing was stopped")
	}
	list, err := r.ownList(ctx, service)
	if err != nil {
		return errors.New("Docker could not look for the containers: " + serviceOpText(ctx, r.cfg.ServiceSecrets, service, err, "no answer"))
	}
	ids, longest := stopOrder(list, graceS)
	if longest > 0 {
		r.cfg.Routes.StopProgress(service, longest)
		defer r.cfg.Routes.StopProgress(service, 0)
	}
	errs := make([]error, len(ids))
	inParallel(len(ids), func(i int) {
		// Not cancellable: a cancel in the middle would leave the app signalled and dying.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(graceS)*time.Second+StopExtra)
		defer cancel()
		if err := r.cfg.Ops.ContainerStop(sctx, ids[i], graceS); err != nil && !agentops.IsCode(err, agent.CodeNotFound) {
			errs[i] = err
		}
	})
	var still error
	for i, id := range ids {
		st, err := r.cfg.Ops.ContainerInspect(context.WithoutCancel(ctx), id)
		if agentops.IsCode(err, agent.CodeNotFound) {
			r.cfg.Tracker.Untrack(id)
			continue
		}
		if err != nil {
			still = cmp.Or(errs[i], err)
			continue
		}
		if c, ok := ContainerFromInspect(st); ok {
			r.cfg.Tracker.Track(c)
		}
		if st.Running || st.Restarting {
			still = cmp.Or(errs[i], errors.New("it still runs"))
		}
	}
	if still == nil {
		return nil
	}
	var said *agent.OpError
	if errors.As(still, &said) {
		return errors.New("Docker could not stop a container: " + serviceOpText(ctx, r.cfg.ServiceSecrets, service, still, "no answer"))
	}
	return errors.New("a container could not be stopped: Docker says it still runs, or did not answer")
}

// ownList are this install's containers of the service, of every version. A command's
// container is not one: a running command refuses a Stop.
func (r *Runner) ownList(ctx context.Context, service int64) ([]agentops.ListedContainer, error) {
	lctx, cancel := context.WithTimeout(ctx, RemoveBound)
	defer cancel()
	list, err := r.cfg.Ops.ContainerList(lctx)
	if err != nil {
		return nil, err
	}
	svc := strconv.FormatInt(service, 10)
	var out []agentops.ListedContainer
	for _, c := range list.Containers {
		if !c.Unowned && c.Labels.Service == svc && c.Labels.Deploy != "" {
			out = append(out, c)
		}
	}
	return out, nil
}

// stopOrder gives the containers to stop, those that run first (Docker is asked for five at
// once), and how long the stop may take: the grace time for each round of those that run. It
// is 0, so no number is shown, without a grace time or when a state is not one Docker has.
func stopOrder(list []agentops.ListedContainer, graceS int) (ids []string, longest time.Duration) {
	var idle []string
	known := true
	for _, c := range list {
		switch c.State {
		case "running", "restarting", "paused":
			ids = append(ids, c.ID)
		case "created", "exited", "dead", "removing":
			idle = append(idle, c.ID)
		default:
			known, idle = false, append(idle, c.ID)
		}
	}
	rounds := (len(ids) + parallelContainers - 1) / parallelContainers
	if known {
		longest = time.Duration(rounds*graceS) * time.Second
	}
	return append(ids, idle...), longest
}

// runStart is jobs.run_start's Execute.
func (r *Runner) runStart(ctx context.Context, jobID int64) (RunPowerOut, error) {
	j, service, err := r.powerJob(ctx, jobID)
	if err != nil {
		return RunPowerOut{}, err
	}
	out, err := r.onServer(ctx, service, func(ctx context.Context, r *Runner) (RunPowerOut, error) {
		unlock, err := r.cfg.Locks.Lock(ctx, service)
		if err != nil {
			return RunPowerOut{}, context.Cause(ctx)
		}
		defer unlock()
		return r.startLive(ctx, j, service)
	})
	// The stop is cleared already, and the server's resync starts the app when it is back:
	// the Start waits for that, it did not fail.
	var away awayError
	if errors.As(err, &away) {
		return out, jobs.Deferred(away.Error())
	}
	if err == nil && r.cfg.OnStarted != nil {
		r.cfg.OnStarted(service)
	}
	return out, err
}

func (r *Runner) startLive(ctx context.Context, j jobs.Job, service int64) (RunPowerOut, error) {
	out := RunPowerOut{Service: r.serviceName(ctx, service)}
	if err := stoppedCheck(ctx, r.cfg.DB.R, service, j.ID, startsNow); err != nil {
		return out, errors.New(refusal(err) + ", so nothing was started")
	}
	if err := mayRun(ctx, r.cfg.DB.R, r.cfg.Hooks, service, j.ID, nil); err != nil {
		return out, errors.New(refusal(err) + ", so nothing was started")
	}
	if kept, err := serviceVersionsKept(ctx, r.cfg.DB.R, service); err != nil {
		return out, errors.New("the service could not be read, so nothing was started")
	} else if kept {
		return out, errors.New(versionsKeptMessage)
	}
	var (
		active  sql.NullInt64
		ip, raw sql.NullString
	)
	if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT s.active_deploy_id, d.ip, d.snapshot_json FROM services s LEFT JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, service).
		Scan(&active, &ip, &raw); err != nil || !active.Valid {
		return out, errors.New("the service has no live version to start (it was deleted or never deployed)")
	}
	snap, err := ParseSnapshot(raw.String)
	if err != nil {
		return out, errors.New("the live version's settings could not be read: " + agent.CleanText(err.Error(), 200))
	}
	if snap.Static != nil { // no container: the proxy's answer was the whole stop
		if err := r.applyStoppedRoutes(ctx); err != nil {
			return out, errors.New("the proxy did not take the change, so the site may still answer that it is stopped: " + agent.CleanText(err.Error(), 160))
		}
		out.Status = "started"
		return out, nil
	}
	rn := &run{r: r, job: j, jobCtx: ctx, snap: snap, attempt: j.Attempt,
		svc: svcInfo{id: service, hasActive: true, activeDeploy: active.Int64}}
	live, err := r.liveVersion(ctx, service, active.Int64)
	if err != nil {
		return out, errors.New("Docker could not look for the containers: " + rn.opText(err, "no answer"))
	}
	o := &oldVersion{ip: ip.String, port: snap.ContainerPort, health: snap.gated(), addr: map[string]string{}, extra: map[string]bool{}, down: map[string]string{}}
	for _, c := range live {
		o.ids = append(o.ids, c.ID)
		o.addr[c.ID], o.extra[c.ID] = c.IP, c.Process != ""
	}
	if !slices.ContainsFunc(live, func(c liveContainer) bool { return c.Process == "" }) {
		return out, errors.New("the live version's container is missing; use Redeploy to create it again")
	}
	rn.old = o
	// A cancel (a new Stop) ends the health wait; the Stop then runs.
	reason, unverified, partly := rn.startOld(ctx)
	applied := r.applyStoppedRoutes(ctx)
	switch {
	case ctx.Err() != nil:
		return out, context.Cause(ctx)
	case reason != "":
		return out, errors.New("the app did not start: " + reason)
	case unverified:
		return out, errors.New("the app was started, but ServerDock stopped before it could check it")
	case partly != "":
		return out, fmt.Errorf("the app was started only in part: %s", partly)
	}
	out.Status = "started"
	if applied != nil {
		out.Status = "started; the proxy did not confirm the routes, so visitors may get \"This service is stopped\" until the next change"
	}
	return out, nil
}
