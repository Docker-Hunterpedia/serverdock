package deploy

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// This file is services.restart (queuing) and jobs.run_restart (running), plan 0004
// step 9. A restart is container_restart on the live version's container with
// stop_grace_s: a short outage that keeps the container, its address and its route
// (no route call at all, so no Caddy load), followed by the same health gate a
// deploy uses. Honest: the job succeeds only when the app passed it.

// RestartOut is the output of services.restart: the restart was queued, not done.
type RestartOut struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Job     int64  `json:"job"`
	Status  string `json:"status" doc:"queued: the restart runs when the scheduler picks it; it causes a short outage (use Redeploy to avoid one)"`
}

// RunRestartIn is the input of jobs.run_restart.
type RunRestartIn struct {
	Job int64 `json:"job"`
}

// Validate implements actions.Validator.
func (in RunRestartIn) Validate() error {
	if in.Job < 1 {
		return errors.New("job must be a job id")
	}
	return nil
}

// RunRestartOut is what jobs.run_restart returns (the audit outcome's output).
type RunRestartOut struct {
	Service string `json:"service"`
	Status  string `json:"status"`
}

type restartPayload struct {
	Service int64 `json:"service"`
}

// restart queues a restart of the service's live version.
func (d *svcDeps) restart(ctx context.Context, c actions.Call, in ServiceRefIn) (RestartOut, error) {
	if d.Jobs == nil {
		return RestartOut{}, actions.Unavailable("restarts are not available on this server")
	}
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return RestartOut{}, err
	}
	if err := d.serverGate(ctx, r.id); err != nil {
		return RestartOut{}, err
	}
	if err := refuseStatic(ctx, d.DB.R, r.id); err != nil {
		return RestartOut{}, err
	}
	if err := mayRun(ctx, d.DB.R, d.Hooks, r.id, 0, &c.Actor); err != nil {
		return RestartOut{}, err
	}
	if stopped, err := loadStop(ctx, d.DB.R, r.id); err != nil {
		return RestartOut{}, err
	} else if stopped.stopped {
		return RestartOut{}, actions.Conflict("%s is stopped: use Start", in.Service)
	}
	if !r.activeDeploy.Valid {
		return RestartOut{}, actions.Conflict("%s has no live version to restart; deploy it first", in.Service)
	}
	if r.attention.Valid && r.attention.String == AttentionVersionsKept {
		// The stopped previous container would be started beside the kept candidate.
		return RestartOut{}, actions.Conflict("%s", versionsKeptMessage)
	}
	// timeout_s is the recorded budget (for each container the stop plus the health gate,
	// and the drain of each web copy); like every non-deploy job it is not enforced: each
	// step has its own bound.
	budget, err := d.restartBudget(ctx, r)
	if err != nil {
		return RestartOut{}, err
	}
	payload, _ := json.Marshal(restartPayload{Service: r.id})
	id, err := d.Jobs.Enqueue(ctx, jobs.NewJob{
		Kind: jobs.KindRestart, LockKey: jobs.LockKey(r.id), Actor: jobs.ActorOf(c.Actor), Payload: payload,
		MaxAttempts: 1, TimeoutS: budget,
	})
	switch {
	case errors.Is(err, jobs.ErrDataSwitching):
		return RestartOut{}, actions.Conflict("%s", dataSwitchingMessage)
	case errors.Is(err, jobs.ErrServiceDeleting):
		return RestartOut{}, actions.Conflict("the service is being deleted")
	case errors.Is(err, jobs.ErrActorSessionGone):
		return RestartOut{}, &actions.DeniedError{Reason: SessionGoneMessage}
	case errors.Is(err, jobs.ErrInvalid):
		return RestartOut{}, actions.InvalidInput("%v", strings.TrimPrefix(err.Error(), "jobs: invalid request: "))
	case err != nil:
		return RestartOut{}, err
	}
	d.ensureRoutes(ctx)
	return RestartOut{Service: r.project + "/" + r.name, Job: id, Status: jobs.StateQueued}, nil
}

// lastRestart is how the newest restart job of the service ended; nil when there is none, when
// it has not ended yet (its progress is gone a moment before the job is recorded), or when a
// later deploy succeeded, which replaced the containers it restarted.
func (d *svcDeps) lastRestart(ctx context.Context, service int64) (*LastRestart, error) {
	var kind, state, reason string
	err := d.DB.R.QueryRowContext(ctx, `SELECT kind, state, coalesce(error, '') FROM jobs WHERE lock_key = ? AND (kind = ? OR (kind = ? AND state = ?)) ORDER BY id DESC LIMIT 1`,
		jobs.LockKey(service), jobs.KindRestart, jobs.KindDeploy, jobs.StateSucceeded).Scan(&kind, &state, &reason)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, err
	case kind != jobs.KindRestart || (state != jobs.StateSucceeded && state != jobs.StateFailed && state != jobs.StateCancelled):
		return nil, nil
	}
	return &LastRestart{State: state, Reason: reason}, nil
}

// restartBudget is how long a restart of the live version may take, in seconds: its
// containers are restarted one after another.
func (d *svcDeps) restartBudget(ctx context.Context, r svcRow) (int, error) {
	var containers, web int
	if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE process = '') FROM deploy_instances WHERE deploy_id = ?`,
		r.activeDeploy.Int64).Scan(&containers, &web); err != nil {
		return 0, err
	}
	budget := max(containers, 1) * jobs.RestartTimeoutSeconds(r.graceS, r.timeoutS)
	if web > 1 {
		budget += web * r.drainS
	}
	return budget, nil
}

// runRestart is jobs.run_restart's Execute.
func (r *Runner) runRestart(ctx context.Context, c actions.Call, jobID int64) (RunRestartOut, error) {
	if r.cfg.Ops == nil || r.cfg.Tracker == nil {
		return RunRestartOut{}, errors.New("restarts are not wired on this server")
	}
	j, err := r.cfg.Jobs.Get(ctx, jobID)
	if err != nil {
		return RunRestartOut{}, errors.New("the job could not be read")
	}
	var p restartPayload
	if err := agent.DecodeArgs(j.Payload, &p); err != nil || p.Service < 1 {
		return RunRestartOut{}, errors.New("the job has no service")
	}
	if !r.bundled && r.cfg.Servers != nil {
		srv, serr := r.serverOfService(ctx, p.Service)
		if serr != nil {
			return RunRestartOut{}, errors.New("the service could not be read, so nothing was restarted")
		}
		if !srv.Local {
			rr, release := r.pick(ctx, srv)
			defer release()
			out, err := rr.runRestart(rr.leaseCtx(ctx), c, jobID)
			rr.afterJob(ctx, p.Service)
			return out, err
		}
	}
	if r.pickErr != nil {
		return RunRestartOut{}, errors.New(agent.CleanText(r.pickErr.Error(), 240))
	}
	unlock, err := r.cfg.Locks.Lock(ctx, p.Service)
	if err != nil {
		return RunRestartOut{}, context.Cause(ctx)
	}
	defer unlock()
	if err := mayRun(ctx, r.cfg.DB.R, r.cfg.Hooks, p.Service, j.ID, nil); err != nil {
		return RunRestartOut{}, errors.New(refusal(err) + ", so nothing was restarted")
	}
	if err := refuseStopped(ctx, r.cfg.DB.R, p.Service); err != nil {
		return RunRestartOut{}, errors.New(refusal(err) + ", so nothing was restarted")
	}
	kept, err := serviceVersionsKept(ctx, r.cfg.DB.R, p.Service)
	if err != nil {
		// Fail closed: the flag cannot be ruled out, so nothing is touched.
		return RunRestartOut{}, errors.New("the service could not be read, so nothing was restarted")
	}
	if kept {
		// Queued before a stop-first deploy left two versions: starting the stopped
		// container now would run both. Nothing is touched.
		return RunRestartOut{}, errors.New(versionsKeptMessage)
	}
	// Plan 0054: restarting the restored version would start it beside the newer one.
	cs, err := serviceContainers(ctx, r.cfg.Ops, r.cfg.DB.R, p.Service)
	if err != nil {
		return RunRestartOut{}, errors.New("Docker could not look for the app's containers, so nothing was restarted")
	}
	if slices.ContainsFunc(cs, func(c serviceContainer) bool { return c.outside }) {
		return RunRestartOut{}, errors.New(outsideMessage)
	}

	var (
		project, name, raw string
		active             int64
		ip                 sql.NullString
	)
	err = r.cfg.DB.R.QueryRowContext(ctx, `SELECT p.name, s.name, s.active_deploy_id, d.ip, d.snapshot_json FROM services s
		JOIN projects p ON p.id = s.project_id JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, p.Service).Scan(&project, &name, &active, &ip, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return RunRestartOut{}, errors.New("the service has no live version to restart (it was deleted or never deployed)")
	}
	if err != nil {
		return RunRestartOut{}, errors.New("the service could not be read")
	}
	snap, err := ParseSnapshot(raw)
	if err != nil {
		return RunRestartOut{}, errors.New("the live version's settings could not be read: " + agent.CleanText(err.Error(), 200))
	}
	out := RunRestartOut{Service: project + "/" + name}
	rn := &run{r: r, job: j, jobCtx: ctx, snap: snap, attempt: j.Attempt,
		svc: svcInfo{id: p.Service, project: project, name: name, hasActive: true, activeDeploy: active}}

	// The live version's containers: a fresh list, each inspected and trusted only when it
	// is ours and carries this service and its live deploy. The web copies come first.
	live, lerr := r.liveVersion(ctx, p.Service, active)
	rn.op(ctx, lerr)
	if lerr != nil {
		return out, errors.New("Docker could not look for the container: " + rn.opText(lerr, "no answer"))
	}
	o := &oldVersion{ip: ip.String, port: snap.ContainerPort, health: snap.gated(), addr: map[string]string{}, extra: map[string]bool{}}
	// A web copy that is down goes first: that adds a copy before one is taken away.
	rank := func(c liveContainer) int {
		switch {
		case c.Process != "":
			return 2
		case c.Running:
			return 1
		}
		return 0
	}
	slices.SortStableFunc(live, func(a, b liveContainer) int { return rank(a) - rank(b) })
	for _, c := range live {
		o.ids = append(o.ids, c.ID)
		o.addr[c.ID], o.extra[c.ID] = c.IP, c.Process != ""
	}
	exposed, err := hasVisitors(ctx, r.cfg.DB.R, p.Service)
	if err != nil {
		return out, errors.New("the service could not be read, so nothing was restarted")
	}
	wanted, err := versionInstances(ctx, r.cfg.DB.R, active)
	if err != nil {
		return out, errors.New("the service could not be read, so nothing was restarted")
	}
	// What a restart cannot make: the recorded containers Docker no longer has.
	var missing []string
	web := slices.ContainsFunc(live, func(c liveContainer) bool { return c.Process == "" })
	for _, w := range wanted {
		if !slices.ContainsFunc(live, func(c liveContainer) bool { return c.IP == w.ip }) {
			missing = append(missing, w.label())
		}
	}
	if len(o.ids) == 0 || !web {
		return out, errors.New("the live version's container is missing; use Redeploy to create it again")
	}
	rn.old = o

	// One container at a time, each healthy again before the next one is touched, so the
	// others keep serving (plan 0043). A copy of the web process is first taken out of the
	// pool and given the drain time, when another copy runs to take its visitors.
	grace := snap.StopGraceS
	rested := ""
	defer func() {
		r.cfg.Routes.RestartProgress(p.Service, 0, 0, "")
		if rested == "" {
			return
		}
		pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ApplyBound)
		defer cancel()
		if err := r.cfg.Routes.Rest(pctx, p.Service, ""); err != nil && !errors.Is(err, ErrRoutesNotReady) {
			r.cfg.Log.Warn("a restarted copy could not be put back into the pool; the next route change does it", "service", p.Service, "err", err.Error())
		}
	}()
	serving := func(but int) bool {
		for j, c := range live {
			// The ones before this one in the loop passed their check.
			if j != but && c.Process == "" && (c.Running || j < but) {
				return true
			}
		}
		return false
	}
	for i, id := range o.ids {
		rest := ""
		if len(o.ids) > 1 {
			rest = fmt.Sprintf(" (container %d of %d; the ones after it were not restarted)", i+1, len(o.ids))
		}
		want := ""
		if !o.extra[id] && serving(i) {
			want = o.addr[id]
		}
		if want != rested {
			previous := rested
			rested = want
			if err := r.cfg.Routes.Rest(ctx, p.Service, want); err != nil && !errors.Is(err, ErrRoutesNotReady) {
				rested = cmp.Or(want, previous)
				return out, errors.New("the proxy could not be told to leave the next copy out, so it was not restarted" + rest)
			}
		}
		r.cfg.Routes.RestartProgress(p.Service, i+1, len(o.ids), want)
		// The drain is for visitors' requests through the proxy: none go to a copy that was not
		// running, and an app with no domain and no public port has none.
		if want != "" && exposed && live[i].Running {
			// Nothing has been touched yet, so a cancel ends the wait at once.
			switch shutdown, deleted := rn.drain(true); {
			case deleted:
				return out, errors.New("the restart ended because the service is being deleted" + rest)
			case shutdown:
				return out, errors.New("the restart ended because ServerDock is stopping" + rest)
			}
		}
		if ctx.Err() != nil {
			return out, context.Cause(ctx)
		}
		// Not cancellable: a cancel in the middle would leave the app SIGTERMed and
		// dying. It runs to its own bound; the cancel is read right after.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(grace)*time.Second+StopExtra)
		err := r.cfg.Ops.ContainerRestart(sctx, id, grace)
		rn.op(sctx, err)
		cancel()
		if err == nil && ctx.Err() != nil {
			rn.trackOld(context.WithoutCancel(ctx))
			return out, context.Cause(ctx)
		}
		if err != nil {
			rn.trackOld(context.WithoutCancel(ctx))
			if ctx.Err() != nil {
				return out, context.Cause(ctx)
			}
			return out, errors.New("the container could not be restarted: " + rn.opText(err, "Docker did not answer") + rest)
		}
		one := *o
		one.ids = []string{id}
		rn.old = &one
		reason, unverified := rn.gateOld(ctx)
		rn.old = o
		if unverified {
			reason = "ServerDock was stopping before it could check the app"
		}
		if reason != "" {
			rn.trackOld(context.WithoutCancel(ctx))
			if ctx.Err() != nil {
				return out, context.Cause(ctx)
			}
			return out, fmt.Errorf("the app was restarted but is not healthy: %s%s", reason, rest)
		}
		rn.trackOld(ctx)
		if ctx.Err() != nil && i < len(o.ids)-1 {
			return out, context.Cause(ctx)
		}
	}
	if len(missing) > 0 {
		verb := " is"
		if len(missing) > 1 {
			verb = " are"
		}
		return out, fmt.Errorf("restarted %d of %d containers; %s%s missing, use Redeploy", len(o.ids), len(wanted), strings.Join(missing, ", "), verb)
	}
	rn.soft("the service's attention flag", func(ctx context.Context, tx *sql.Tx) error {
		// The previous version is serving again: a flag that said it was down is stale.
		_, err := tx.ExecContext(ctx, `UPDATE services SET needs_attention = NULL WHERE id = ? AND needs_attention = ?`, p.Service, AttentionPreviousDown)
		return err
	})
	out.Status = "restarted"
	return out, nil
}

// hasVisitors reports whether the proxy sends the service requests: it has a public port or a
// domain.
func hasVisitors(ctx context.Context, q rowQuerier, service int64) (has bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT public_port IS NOT NULL OR EXISTS (SELECT 1 FROM domains WHERE service_id = s.id) FROM services s WHERE id = ?`, service).Scan(&has)
	return has, err
}

// restartStartS is a rough time for one container to stop, start and pass its check.
const restartStartS = 5

// restartEstimate is about how long a restart of wanted takes: every container in turn, and
// the drain of each web copy when visitors come and another copy takes them. 0 when it cannot
// be said.
func restartEstimate(ctx context.Context, q rowQuerier, service int64, wanted []wantedInstance, drainS int) int {
	web := 0
	for _, w := range wanted {
		if w.process == "" {
			web++
		}
	}
	exposed, err := hasVisitors(ctx, q, service)
	if err != nil {
		return 0
	}
	n := len(wanted) * restartStartS
	if exposed && web > 1 {
		n += web * drainS
	}
	return n
}
