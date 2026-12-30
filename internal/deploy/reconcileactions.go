package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The reconciler's two actions (plan 0004 step 10). They are the only way the
// reconciler touches a container, and they are system-only: ConsoleOnly means every
// actor except the SystemInvoker is denied, REST answers 404 and OpenAPI omits them.
// Each run is audited as the system actor (intent first, then the outcome); a pass
// that has nothing to do runs none, so it writes no audit row.

// Action names.
const (
	ActionRemoveContainer = "reconciler.remove_container"
	ActionFinishDeploy    = "reconciler.finish_deploy"
	ActionStopStopped     = "reconciler.stop_stopped"
	ActionRemoveNetwork   = "reconciler.remove_network"
	ActionStartOutside    = "reconciler.start_outside"
)

// RemoveNetworkIn is the input of reconciler.remove_network.
type RemoveNetworkIn struct {
	Project int64 `json:"project" doc:"the id of the project whose network is removed; it has no row"`
}

// Validate implements actions.Validator.
func (in RemoveNetworkIn) Validate() error {
	if !policy.ValidObjectID(in.Project) {
		return errors.New("project must be an id")
	}
	return nil
}

// RemoveNetworkOut is the output of reconciler.remove_network.
type RemoveNetworkOut struct {
	Removed bool `json:"removed" doc:"false when the network was already gone"`
}

// RemoveContainerIn is the input of reconciler.remove_container.
type RemoveContainerIn struct {
	Container string `json:"container" doc:"the full container id"`
	Service   int64  `json:"service" doc:"the service the container is labelled with"`
	Deploy    int64  `json:"deploy" doc:"the deploy the container is labelled with"`
	Grace     int    `json:"grace" doc:"seconds the container gets to stop (the service's stop grace; 10 if the service is gone)"`
}

// Validate implements actions.Validator.
func (in RemoveContainerIn) Validate() error {
	switch {
	case !dockerapi.ValidFullID(in.Container):
		return errors.New("container must be a full container id")
	case in.Service < 1 || in.Deploy < 1:
		return errors.New("service and deploy must be ids")
	case in.Grace < 0 || in.Grace > agentops.MaxGraceS:
		return fmt.Errorf("grace must be 0..%d", agentops.MaxGraceS)
	}
	return nil
}

// RemoveContainerOut is the output of reconciler.remove_container.
type RemoveContainerOut struct {
	Removed bool `json:"removed"`
	// LogKept is true only when the deploy's log tail was kept; false also when it was
	// not attempted (no hook until step 11) or could not be kept (the removal goes on).
	LogKept bool `json:"log_kept"`
}

// FinishDeployIn is the input of reconciler.finish_deploy.
type FinishDeployIn struct {
	Service int64 `json:"service"`
	Deploy  int64 `json:"deploy" doc:"the service's active deploy"`
}

// Validate implements actions.Validator.
func (in FinishDeployIn) Validate() error {
	if in.Service < 1 || in.Deploy < 1 {
		return errors.New("service and deploy must be ids")
	}
	return nil
}

// FinishDeployOut is the output of reconciler.finish_deploy.
type FinishDeployOut struct {
	Started int `json:"started" doc:"how many stopped containers of the deploy were started"`
}

// StartOutsideIn is the input of reconciler.start_outside (plan 0054).
type StartOutsideIn struct {
	Service int64 `json:"service" doc:"the service whose containers a failed deploy had stopped"`
}

// Validate implements actions.Validator.
func (in StartOutsideIn) Validate() error {
	if in.Service < 1 {
		return errors.New("service must be an id")
	}
	return nil
}

// StartOutsideOut is the output of reconciler.start_outside.
type StartOutsideOut struct {
	Started int `json:"started" doc:"how many containers were started"`
}

func (rc *Reconciler) startOutside(ctx context.Context, in StartOutsideIn) (StartOutsideOut, error) {
	var attention sql.NullString
	if err := rc.cfg.DB.R.QueryRowContext(ctx, `SELECT needs_attention FROM services WHERE id = ?`, in.Service).Scan(&attention); err != nil {
		return StartOutsideOut{}, errors.New("the service could not be read")
	}
	if attention.String == AttentionDeleteInterrupted || rc.cfg.Routes.State().DeleteFailed(in.Service) {
		return StartOutsideOut{}, errors.New("the service is being deleted")
	}
	n, err := startStoppedOutside(ctx, rc.cfg.Ops, splitDB{rc.cfg.DB.R, rc.cfg.DB.W}, in.Service)
	if err != nil {
		err = errors.New(serviceOpText(ctx, rc.cfg.ServiceSecrets, in.Service, err, "the containers could not be started"))
	}
	return StartOutsideOut{Started: n}, err
}

// RegisterReconcilerActions registers the reconciler's system-only actions.
func RegisterReconcilerActions(reg *actions.Registry, rc *Reconciler) {
	actions.Register(reg, actions.Def[RemoveContainerIn, RemoveContainerOut]{
		Name: ActionRemoveContainer, Summary: "Remove a container of this install that no deploy owns (only the reconciler can run this, as the system).",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System: "reconciler: removes a container of this install whose service is gone or whose deploy is not the service's live one (the candidate of an interrupted deploy, the old version of a deploy that committed before a restart), after the proxy was confirmed not to route to it; anonymous volumes only",
		Target: func(in RemoveContainerIn) string {
			if len(in.Container) >= 12 {
				return "container:" + in.Container[:12]
			}
			return "container:invalid"
		},
		Execute: func(ctx context.Context, _ actions.Call, in RemoveContainerIn) (RemoveContainerOut, error) {
			return rc.removeContainer(ctx, in)
		},
	})
	actions.Register(reg, actions.Def[StartOutsideIn, StartOutsideOut]{
		Name: ActionStartOutside, Summary: "Start the containers that a failed deploy had stopped after a restore (only the reconciler can run this, as the system).",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, ConsoleOnly: true,
		System: "reconciler: starts the containers from before a state restore that a deploy stopped and did not replace (plan 0054)",
		Target: func(in StartOutsideIn) string { return fmt.Sprintf("service:%d", in.Service) },
		Execute: func(ctx context.Context, _ actions.Call, in StartOutsideIn) (StartOutsideOut, error) {
			return rc.startOutside(ctx, in)
		},
	})
	actions.Register(reg, actions.Def[RemoveNetworkIn, RemoveNetworkOut]{
		Name: ActionRemoveNetwork, Summary: "Remove the network of a project that no longer exists (only the reconciler can run this, as the system).",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System: "crash reconciliation: remove a project network labelled with this install whose project no longer exists (never forced)",
		Target: func(in RemoveNetworkIn) string { return fmt.Sprintf("project:%d", in.Project) },
		Execute: func(ctx context.Context, _ actions.Call, in RemoveNetworkIn) (RemoveNetworkOut, error) {
			return rc.removeNetwork(ctx, in)
		},
	})
	actions.Register(reg, actions.Def[StopStoppedIn, StopStoppedOut]{
		Name: ActionStopStopped, Summary: "Stop the containers of a service that is wanted stopped and still runs (only the reconciler can run this, as the system).",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, ConsoleOnly: true,
		System: "reconciler: stops the containers of a service that a person stopped (services.stopped_at), when one runs after a failed or cut-off Stop; nothing is removed",
		Target: func(in StopStoppedIn) string { return fmt.Sprintf("service:%d", in.Service) },
		Execute: func(ctx context.Context, _ actions.Call, in StopStoppedIn) (StopStoppedOut, error) {
			return rc.stopStopped(ctx, in)
		},
	})
	actions.Register(reg, actions.Def[FinishDeployIn, FinishDeployOut]{
		Name: ActionFinishDeploy, Summary: "Start the stopped container of a service's live deploy again (only the reconciler can run this, as the system).",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, ConsoleOnly: true,
		System: "reconciler: starts the live deploy's container when it exists and is stopped (a crash during a stop-first deploy, a Docker restart), never on a service flagged delete_interrupted",
		Target: func(in FinishDeployIn) string { return fmt.Sprintf("service:%d", in.Service) },
		Execute: func(ctx context.Context, _ actions.Call, in FinishDeployIn) (FinishDeployOut, error) {
			return rc.finishDeploy(ctx, in)
		},
	})
}

// removeContainer: stop with the grace, keep the log tail (*DeployLogs.Keep; nil in
// tests), remove (anonymous volumes only: the agent's removal never takes a named
// volume), and forget it. The agent refuses any container that is not this
// install's, so a look-alike is never touched.
func (rc *Reconciler) removeContainer(ctx context.Context, in RemoveContainerIn) (RemoveContainerOut, error) {
	var out RemoveContainerOut
	// The deploy must not be the service's live one, whatever called this.
	var active sql.NullInt64
	if err := rc.cfg.DB.R.QueryRowContext(ctx, `SELECT active_deploy_id FROM services WHERE id = ?`, in.Service).Scan(&active); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, errors.New("the service could not be read")
	}
	if active.Valid && active.Int64 == in.Deploy {
		return out, errors.New("the container belongs to the service's live deploy")
	}
	// The freed address is given out again first, so no public port may still name it.
	if err := rc.cfg.Routes.portsConfirm(ctx, in.Service); err != nil {
		return out, errors.New("a public port of the service could not be moved away from the container, so it is kept")
	}
	ictx, icancel := context.WithTimeout(ctx, gapKeepBound)
	st, ierr := rc.cfg.Ops.ContainerInspect(ictx, in.Container)
	icancel()
	further := ierr == nil && furtherName().MatchString(st.Name)
	sctx, cancel := context.WithTimeout(ctx, time.Duration(in.Grace)*time.Second+StopExtra)
	stopErr := rc.cfg.Ops.ContainerStop(sctx, in.Container, in.Grace)
	cancel()
	if stopErr != nil && !agentops.IsCode(stopErr, agent.CodeNotFound) {
		return out, fmt.Errorf("the container could not be stopped: %s", serviceOpText(ctx, rc.cfg.ServiceSecrets, in.Service, stopErr, "Docker did not answer"))
	}
	if !agentops.IsCode(stopErr, agent.CodeNotFound) {
		// Stopped, not yet removed: keep what the container printed, including while it
		// stopped. A short bound: the resync has other containers to settle, and a
		// removal with a capped grace must stay within its promise.
		// One log per deploy, so only container 1's is kept here (logContainer): which one
		// failed is not known any more.
		if rc.cfg.KeepLog != nil && !further {
			var exists bool
			if err := rc.cfg.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deploys WHERE id = ?)`, in.Deploy).Scan(&exists); err == nil && exists {
				kctx, kcancel := context.WithTimeout(ctx, gapKeepBound)
				err := rc.cfg.KeepLog(kctx, in.Deploy, in.Container)
				out.LogKept = err == nil
				kcancel()
				if err != nil && !errors.Is(err, ErrOlderDeploy) {
					rc.cfg.Log.Warn("an orphan's log was not kept", "deploy", in.Deploy, "err", agent.CleanText(err.Error(), 120))
				}
			}
		}
		rctx, rcancel := context.WithTimeout(ctx, RemoveBound)
		err := rc.cfg.Ops.ContainerRemove(rctx, in.Container)
		rcancel()
		if err != nil && !agentops.IsCode(err, agent.CodeNotFound) {
			return out, fmt.Errorf("the container could not be removed: %s", serviceOpText(ctx, rc.cfg.ServiceSecrets, in.Service, err, "Docker did not answer"))
		}
	}
	rc.cfg.Routes.Untrack(in.Container)
	out.Removed = true
	return out, nil
}

// finishDeploy starts the stopped containers of the service's live deploy. It
// refuses unless the deploy is still the service's live one and the service is not
// being deleted: the state may have changed since the resync read it.
func (rc *Reconciler) finishDeploy(ctx context.Context, in FinishDeployIn) (FinishDeployOut, error) {
	var out FinishDeployOut
	// Plan 0052: refused here, whatever called it.
	if err := refuseStopped(ctx, rc.cfg.DB.R, in.Service); err != nil {
		return out, errors.New(refusal(err))
	}
	var active sql.NullInt64
	var attention sql.NullString
	if err := rc.cfg.DB.R.QueryRowContext(ctx, `SELECT active_deploy_id, needs_attention FROM services WHERE id = ?`, in.Service).Scan(&active, &attention); err != nil {
		return out, errors.New("the service could not be read")
	}
	if !active.Valid || active.Int64 != in.Deploy {
		return out, errors.New("the deploy is not the service's live one")
	}
	if (attention.Valid && attention.String == AttentionDeleteInterrupted) || rc.cfg.Routes.State().DeleteFailed(in.Service) {
		return out, errors.New("the service is being deleted")
	}
	list, err := rc.cfg.Ops.ContainerList(ctx)
	if err != nil {
		return out, fmt.Errorf("listing containers: %s", serviceOpText(ctx, rc.cfg.ServiceSecrets, in.Service, err, "Docker did not answer"))
	}
	svc, dep := strconv.FormatInt(in.Service, 10), strconv.FormatInt(in.Deploy, 10)
	type cand struct{ id string }
	var toStart []cand
	for _, c := range list.Containers {
		if c.Unowned || c.Labels.Service != svc {
			continue
		}
		st, err := rc.cfg.Ops.ContainerInspect(ctx, c.ID)
		if agentops.IsCode(err, agent.CodeNotFound) {
			continue
		}
		if err != nil {
			return out, fmt.Errorf("inspecting a container: %s", serviceOpText(ctx, rc.cfg.ServiceSecrets, in.Service, err, "Docker did not answer"))
		}
		if !st.Owned {
			continue
		}
		if c.Labels.Deploy != dep {
			if st.Running || st.Restarting {
				// Two versions must never run: refuse, whatever flag or caller said so.
				return out, errors.New("another version of the service is running")
			}
			continue
		}
		if !st.Running && !st.Restarting {
			toStart = append(toStart, cand{c.ID})
		}
	}
	// One that cannot start does not keep the others down (plan 0043); the first error is
	// reported after all were tried.
	var failed error
	for _, c := range toStart {
		sctx, cancel := context.WithTimeout(ctx, RemoveBound)
		err = rc.cfg.Ops.ContainerStart(sctx, c.id)
		cancel()
		if err != nil {
			if failed == nil {
				failed = fmt.Errorf("the container could not be started: %s", serviceOpText(ctx, rc.cfg.ServiceSecrets, in.Service, err, "Docker did not answer"))
			}
			continue
		}
		out.Started++
	}
	return out, failed
}

// StopStoppedIn is the input of reconciler.stop_stopped.
type StopStoppedIn struct {
	Service int64 `json:"service"`
}

// Validate implements actions.Validator.
func (in StopStoppedIn) Validate() error {
	if in.Service < 1 {
		return errors.New("service must be a service id")
	}
	return nil
}

// StopStoppedOut is the output of reconciler.stop_stopped.
type StopStoppedOut struct {
	Stopped int `json:"stopped"`
}

// stopStopped stops what runs of a service that is wanted stopped (plan 0052: a Stop that
// failed or was cut off, a container started by hand). Nothing is removed.
func (rc *Reconciler) stopStopped(ctx context.Context, in StopStoppedIn) (StopStoppedOut, error) {
	var out StopStoppedOut
	s, err := loadStop(ctx, rc.cfg.DB.R, in.Service)
	if err != nil {
		return out, errors.New("the service could not be read")
	}
	if !s.stopped {
		return out, errors.New("the service is not stopped")
	}
	var graceS int
	if err := rc.cfg.DB.R.QueryRowContext(ctx, `SELECT stop_grace_s FROM services WHERE id = ?`, in.Service).Scan(&graceS); err != nil {
		return out, errors.New("the service could not be read")
	}
	list, err := rc.cfg.Ops.ContainerList(ctx)
	if err != nil {
		return out, fmt.Errorf("listing containers: %s", serviceOpText(ctx, rc.cfg.ServiceSecrets, in.Service, err, "Docker did not answer"))
	}
	svc := strconv.FormatInt(in.Service, 10)
	var ids []string
	for _, c := range list.Containers {
		if !c.Unowned && c.Labels.Service == svc && c.Labels.Deploy != "" {
			ids = append(ids, c.ID)
		}
	}
	// Side by side: each may take its whole grace time, and the full resync waits for this.
	var mu sync.Mutex
	var failed error
	inParallel(len(ids), func(i int) {
		st, err := rc.cfg.Ops.ContainerInspect(ctx, ids[i])
		if agentops.IsCode(err, agent.CodeNotFound) || err == nil && !st.Running && !st.Restarting {
			return
		}
		if err == nil {
			sctx, cancel := context.WithTimeout(ctx, time.Duration(graceS)*time.Second+StopExtra)
			err = rc.cfg.Ops.ContainerStop(sctx, ids[i], graceS)
			cancel()
		}
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			if failed == nil {
				failed = fmt.Errorf("a container could not be stopped: %s", serviceOpText(ctx, rc.cfg.ServiceSecrets, in.Service, err, "Docker did not answer"))
			}
			return
		}
		out.Stopped++
	})
	return out, failed
}

// removeNetwork removes one project network of this install, never forced, and only
// when the project has no row (the check is inside the action, whatever called it: a
// project that came back is never touched). The resync takes the project's exclusive
// lock with TryLock before it calls this, so a deploy cannot be creating a container on
// the network; with that lock a network that is already gone (not_found) counts as done.
// The agent refuses a network that is not exactly serverdock-<id8>-p<N> with the managed,
// instance and project labels, and while any container labelled with the project exists
// in any state, or an endpoint is connected (a conflict, reported as an error here: the
// next resync tries again).
func (rc *Reconciler) removeNetwork(ctx context.Context, in RemoveNetworkIn) (RemoveNetworkOut, error) {
	var out RemoveNetworkOut
	if rc.cfg.Projects == nil {
		return out, errors.New("project networks are not enabled on this server")
	}
	exists, err := rc.cfg.Projects.ProjectExists(ctx, in.Project)
	if err != nil {
		return out, errors.New("the project could not be read")
	}
	if exists {
		return out, errors.New("the project exists")
	}
	rctx, cancel := context.WithTimeout(ctx, RemoveBound)
	defer cancel()
	err = rc.cfg.Projects.Remove(rctx, in.Project)
	switch {
	case err == nil:
		out.Removed = true
		return out, nil
	case agentops.IsCode(err, agent.CodeNotFound):
		return out, nil
	}
	return out, fmt.Errorf("the project's network could not be removed: %s", agent.CleanText(err.Error(), 200))
}
