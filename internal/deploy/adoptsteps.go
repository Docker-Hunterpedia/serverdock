package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0044, D4: what an adoption asks of deploys. It queues the first deploy of each service
// it made, from the image the old container ran, and when it goes back it takes away what
// those deploys started. Neither goes through an action: the services are held, and only the
// adoption's own jobs may touch them.

// AdoptDeploys is what a step deploy is queued with.
type AdoptDeploys struct {
	DB    *store.Store
	Queue DeployQueue
	Box   *secretbox.Box
	Hooks *DataHooks
}

// AdoptStep is the next deploy of an adoption: a service and the image its old container ran.
type AdoptStep struct {
	Adoption            int64
	Service             string // <project>/<service>
	ImageID, RepoDigest string
	Actor               actions.Actor
}

// QueueAdopted queues the step deploy and returns its job. The snapshot names the old image
// id, so nothing is pulled; it has one attempt, so that its end always means the end.
func QueueAdopted(ctx context.Context, a AdoptDeploys, s AdoptStep) (int64, error) {
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: a.DB, Box: a.Box, Hooks: a.Hooks}}
	r, err := d.load(ctx, a.DB.R, s.Service)
	if err != nil {
		return 0, err
	}
	f, err := loadFrozen(ctx, a.DB.R, r.id)
	if err != nil {
		return 0, err
	}
	if err := f.refuseLost(); err != nil {
		return 0, err
	}
	snap := d.snapshotOf(r, r.imageRef, f)
	snap.ImageID, snap.RepoDigest = s.ImageID, s.RepoDigest
	if err := snap.Validate(); err != nil {
		return 0, fmt.Errorf("the settings of the first deploy are not valid: %w", err)
	}
	raw, err := snap.Marshal()
	if err != nil {
		return 0, err
	}
	out, err := a.Queue.EnqueueDeploy(ctx, jobs.NewDeploy{ServiceID: r.id, Kind: "deploy", Snapshot: raw, Settings: snap.Settings(),
		Actor: jobs.ActorOf(s.Actor), Adoption: s.Adoption,
		InTx: func(ctx context.Context, tx *sql.Tx) error {
			if err := d.queueCheck(ctx, tx, r.id, snap, s.Actor); err != nil {
				return err
			}
			_, err := checkFrozen(ctx, tx, r.id, f, true)
			return err
		}})
	return out.JobID, err
}

// stepDeploy says whether job is the deploy an adoption waits for.
func stepDeploy(ctx context.Context, q rowQuerier, job int64) (bool, error) {
	var yes bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM adoptions WHERE step_job_id = ?)`, job).Scan(&yes)
	return yes, err
}

// ClearAdopted takes away what an adoption's deploys started, for its way back (M3): for each
// service, under its lock (so a deploy that is past cancelling is waited for), its public
// ports are closed, its scheduled jobs switched off, and every container of it stopped and
// removed. No row of the service and no volume is touched. err means that something may
// still run, or a port may still be taken, so the old app must not be started; left names
// what is stopped and could not be removed.
// done is called for each stop and each removal of a container, with what became of it.
// ran, if set, is called before anything of a service is removed when one of its containers
// had ever started (it may have written, whatever the deploy's rows say after a power loss); its
// error keeps everything of that service.
func (r *Runner) ClearAdopted(ctx context.Context, services []int64, done func(action, container string, err error), ran func() error) (left []string, err error) {
	for _, service := range services {
		notes, cerr := r.clearAdopted(ctx, service, done, ran)
		left = append(left, notes...)
		if cerr != nil {
			err = errors.Join(err, fmt.Errorf("%s: %w", r.appName(ctx, service), cerr))
		}
	}
	return left, err
}

// appName is what an error calls service: it ends up in the adoption's reason and alert.
func (r *Runner) appName(ctx context.Context, service int64) string {
	var name string
	if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT name FROM services WHERE id = ?`, service).Scan(&name); err != nil {
		return "an app of the adoption"
	}
	return shownName(name)
}

func (r *Runner) clearAdopted(ctx context.Context, service int64, done func(action, container string, err error), ran func() error) (left []string, err error) {
	unlock, err := r.cfg.Locks.Lock(ctx, service)
	if err != nil {
		return nil, err
	}
	defer unlock()
	grace := 10
	switch err := r.cfg.DB.R.QueryRowContext(ctx, stopGraceSQL, service).Scan(&grace); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil // deleted: nothing of it is left to run
	case err != nil:
		return nil, errors.New("its records could not be read")
	}
	// With nothing to switch off nothing is written: a full disk does not keep the old app down.
	var open bool
	if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM port_forwards WHERE service_id = ?1)
		OR EXISTS (SELECT 1 FROM services WHERE id = ?1 AND public_port IS NOT NULL)
		OR EXISTS (SELECT 1 FROM cron_jobs WHERE service_id = ?1 AND (enabled <> 0 OR next_at IS NOT NULL))`, service).Scan(&open); err != nil {
		return nil, errors.New("its records could not be read")
	}
	off := func(tx *sql.Tx) error {
		for _, q := range []string{
			`DELETE FROM port_forwards WHERE service_id = ?`,
			`UPDATE services SET public_port = NULL WHERE id = ?`,
			`UPDATE cron_jobs SET enabled = 0, next_at = NULL WHERE service_id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, service); err != nil {
				return err
			}
		}
		return nil
	}
	if open {
		err = r.cfg.DB.WriteTx(ctx, off)
	}
	if err != nil {
		return nil, errors.New("its ports and scheduled jobs could not be switched off")
	}
	step := stepContext(ctx)
	rctx, cancel := step(SwitchBound)
	oerr := r.cfg.Routes.ReplaceOverride(rctx, service, Override{Kind: OverrideNotRunning})
	cancel()
	if oerr != nil && !errors.Is(oerr, ErrRoutesNotReady) {
		r.cfg.Log.Warn("the route of an adopted service could not be taken away", "service", service, "err", agent.CleanText(oerr.Error(), 200))
	}
	if err := r.cfg.Routes.portsConfirm(ctx, service); err != nil {
		return nil, errors.New("a public port of it could not be closed")
	}
	if r.cfg.HoldTasks != nil {
		defer r.cfg.HoldTasks(ctx, service)()
	}
	if err := r.endServiceTasks(ctx, service); err != nil {
		return nil, errors.New("a command of it could not be stopped")
	}
	lctx, lcancel := step(RemoveBound)
	list, err := r.cfg.Ops.ContainerList(lctx)
	lcancel()
	if err != nil {
		return nil, errors.New("Docker could not list the containers")
	}
	ids := containersOfService(list, strconv.FormatInt(service, 10))
	if ran != nil && slices.ContainsFunc(list.Containers, func(c agentops.ListedContainer) bool { return c.State != "created" && slices.Contains(ids, c.ID) }) {
		if err := ran(); err != nil {
			return nil, errors.New("it could not be recorded that the new app had started")
		}
	}
	for _, id := range ids {
		name := id[:12]
		for _, c := range list.Containers {
			if c.ID == id && c.Name != "" {
				name = c.Name
			}
		}
		what, serr := r.stopAndRemove(step, id, grace)
		if done != nil {
			stopErr, removeErr := serr, error(nil)
			if what == "removed" {
				stopErr, removeErr = nil, serr
			}
			done("adopt.stop_new", name, stopErr)
			if stopErr == nil {
				done("adopt.remove_new", name, removeErr)
			}
		}
		switch {
		case serr == nil:
			r.cfg.Tracker.Untrack(id)
		case what == "removed": // stopped, so it runs on no port; a stopped one is not started again
			left = append(left, "a stopped container of the new app could not be removed: "+id[:12])
		default:
			err = errors.Join(err, fmt.Errorf("the container %s could not be stopped", id[:12]))
		}
	}
	return left, err
}

// stepContext gives each step its own bound.
func stepContext(ctx context.Context) func(time.Duration) (context.Context, context.CancelFunc) {
	return func(d time.Duration) (context.Context, context.CancelFunc) { return context.WithTimeout(ctx, d) }
}

// AdoptedRuns says whether service has containers and every one of them runs.
func (r *Runner) AdoptedRuns(ctx context.Context, service int64) (bool, error) {
	list, err := r.cfg.Ops.ContainerList(ctx)
	if err != nil {
		return false, err
	}
	n := 0
	for _, c := range list.Containers {
		if c.Unowned || c.Labels.Service != strconv.FormatInt(service, 10) {
			continue
		}
		if c.State != "running" {
			return false, nil
		}
		n++
	}
	return n > 0, nil
}
