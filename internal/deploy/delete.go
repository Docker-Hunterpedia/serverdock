package deploy

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// liveGrace is the time the containers of service s get to stop: the larger of the saved one
// and the live version's, which a serverdock.toml may have made longer (plan 0044).
const liveGrace = `MAX(s.stop_grace_s, COALESCE((SELECT CASE WHEN json_valid(a.snapshot_json) THEN json_extract(a.snapshot_json, '$.stop_grace_s') END
	FROM deploys a WHERE a.id = s.active_deploy_id), 0))`

const stopGraceSQL = `SELECT ` + liveGrace + ` FROM services s WHERE s.id = ?`

// This file is services.delete (queuing) and jobs.run_service_delete (running),
// plan 0004 step 9.
//
// Queuing (one transaction, jobs.Store.EnqueueDelete): every queued deploy or
// restart job of the service is cancelled, a running one is flagged (its deploy
// before the switch ends cancelled; one past its commit skips the rest of its drain
// and stops the old container with its normal grace), and the delete job is
// inserted. The job then waits for the service lock like any job.
//
// Running, every step idempotent so an interrupted delete is simply run again: stop
// and remove every container labelled with THIS service and THIS install (the agent
// refuses any other: a look-alike with another instance label is never touched, and
// the list marks it unowned), delete DATA/deploy-logs/<service id> (a validated
// path), then delete the rows (and the project if it was its last service) as the
// mutate of ApplyRoutes under the route lock: the route goes with the rows. Deleting
// an EXPOSED service changes the set of public ports, so that apply reloads Caddy:
// one of the documented reload cases, not a zero-drop one.

// deletePayload is the payload of a service delete job (jobs.Store.EnqueueDelete).
type deletePayload struct {
	Service       int64  `json:"service"`
	Target        string `json:"target"`
	DeleteVolumes bool   `json:"delete_volumes,omitempty"`
	// The step of a preview's job (jobs.PreviewStep; the strict decoder reads no embedded struct).
	Preview int64  `json:"preview,omitempty"`
	Commit  string `json:"commit,omitempty"`
	// Move is the failed move of a system clean-up (jobs.CheckMoveCleanup).
	Move int64 `json:"move,omitempty"`
}

// ConfirmAgainMessage is why a delete job fails when the sign-in that queued it ended
// while it waited (a long stop grace plus queueing behind other work).
const ConfirmAgainMessage = "Confirming again is needed: the sign-in that queued the delete ended while the service was stopping"

// AttentionDeleteInterrupted is services.needs_attention of a service whose delete
// did not finish.
const AttentionDeleteInterrupted = "delete_interrupted"

// AttentionDeleteConfirmAgain is services.needs_attention of a service whose delete
// job was refused at run time because the sign-in that queued it had ended. The refusal
// comes before the job ran, so nothing was deleted and the service was left as it
// was; the deploys and restarts that were queued, and a deploy that was running,
// were cancelled or told to stop when the delete was queued.
//
// The rule: it is only a hint for the page ("Delete again"). It may only be written
// over NULL, and it must never block versions_kept or previous_version_down (the
// boot pass and the stop-first runs treat it as absent). It exists only while no
// work is queued or running for the service: every enqueue (deploy, redeploy,
// rollback, restart, delete) clears it in the same transaction (jobs.insertJob).
// It is not delete_interrupted (the reconciler skips those services).
const AttentionDeleteConfirmAgain = jobs.AttentionDeleteConfirmAgain

// DeleteOut is the output of services.delete: the delete was queued, not done.
type DeleteOut struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Job     int64  `json:"job"`
	Status  string `json:"status" doc:"queued: the delete runs when the service's running work has ended; queued deploys and restarts of it were cancelled"`
	// Cancelled is how many queued deploys and restarts the request cancelled;
	// Flagged how many running ones it asked to stop.
	Cancelled int `json:"cancelled,omitempty"`
	Flagged   int `json:"flagged,omitempty"`
}

// RunDeleteIn is the input of jobs.run_service_delete. Service is the target the
// Confirm must equal.
type RunDeleteIn struct {
	Job     int64  `json:"job"`
	Service string `json:"service" doc:"<project>/<service>"`
}

// Validate implements actions.Validator.
func (in RunDeleteIn) Validate() error {
	if in.Job < 1 {
		return errors.New("job must be a job id")
	}
	_, _, err := splitRef(in.Service)
	return err
}

// RunDeleteOut is what jobs.run_service_delete returns (the audit outcome's output).
type RunDeleteOut struct {
	Service string `json:"service"`
	Status  string `json:"status"`
	// Containers is how many containers were removed.
	Containers int `json:"containers"`
	// Volumes says what happened to each named volume of the service: removed, kept
	// ("kept: in use by another container", "kept: delete_volumes was off") or already
	// gone. Detached volumes are listed too. Bind mounts are never touched.
	Volumes []string `json:"volumes,omitempty"`
}

// ServiceDeleteIn is the input of services.delete.
type ServiceDeleteIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	// DeleteVolumes also removes the service's named volumes (the detached ones too) and
	// their data. It is asked for each delete and never remembered: a "delete again" after
	// a refusal asks again. A volume that a container still uses is kept.
	DeleteVolumes bool `json:"delete_volumes,omitempty" doc:"also delete the service's named volumes, detached ones included, and their data (default false: they are kept; a preview's service has its volumes deleted whatever this says). A volume still in use by a container is kept. Bind mounts are never deleted"`
	// Volumes is what the caller was shown, so that delete_volumes takes no volume nobody saw.
	Volumes []string `json:"volumes,omitempty" doc:"with delete_volumes: the names of the volumes you saw (services.get: volumes and detached_volumes); when the service has others now, nothing is deleted (409 volumes_changed). A signed-in person has to send it; API tokens may not call this action at all"`
	// Forget removes the service's rows of a REVOKED server without touching that server: its
	// containers and volumes there are left as they are. Refused in any other state.
	Forget bool `json:"forget,omitempty" doc:"for a service on a revoked server only: remove it from ServerDock without touching the server (its containers and volumes there stay)"`
	// KeepDNS keeps the DNS records of the service's domains at Cloudflare. Asked for each
	// delete, like DeleteVolumes.
	KeepDNS bool `json:"keep_dns,omitempty" doc:"keep ServerDock's DNS records of the service's domains at Cloudflare; they stop being ServerDock's (default false: they are deleted)"`
	// OfProject says this delete is part of deleting the whole project (plan 0051 D13).
	OfProject bool `json:"of_project,omitempty" doc:"set when the whole project is being deleted: nothing is deleted while it has environments, or previews are on or open"`
}

// Validate implements actions.Validator.
func (in ServiceDeleteIn) Validate() error {
	if len(in.Volumes) > maxSeenNames {
		return fmt.Errorf("volumes: at most %d names", maxSeenNames)
	}
	if in.OfProject && in.Forget {
		return errors.New("of_project and forget do not go together: forget each service on its own")
	}
	_, _, err := splitRef(in.Service)
	return err
}

// maxSeenNames bounds a list of what the caller was shown.
const maxSeenNames = 500

// sameSet reports whether two lists name the same things.
func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(slices.Compact(a), slices.Compact(b))
}

// CodeVolumesChanged is the 409 code of a delete whose volumes are not the ones the caller saw.
const CodeVolumesChanged = "volumes_changed"

// volumesAsSeen refuses when the service's named volumes, as services.get lists them, are not
// the ones seen.
func volumesAsSeen(ctx context.Context, tx *sql.Tx, service int64, seen []string) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT name FROM service_volumes WHERE service_id = ? AND kind = 'volume'`, service)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var now []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return err
		}
		now = append(now, n)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !sameSet(now, seen) {
		return actions.ConflictCode(CodeVolumesChanged, "The service's volumes are not the ones you were shown: nothing was deleted. Look at them again")
	}
	return nil
}

func (d *svcDeps) delete(ctx context.Context, c actions.Call, in ServiceDeleteIn) (DeleteOut, error) {
	// A person confirms in a dialog, which names the volumes: one that does not send them (a page
	// loaded before an upgrade) deletes no data. environments.delete does not come through here.
	if c.Actor.Kind() == actions.KindUser && in.DeleteVolumes && !in.Forget && in.Volumes == nil {
		return DeleteOut{}, actions.ConflictCode(CodeVolumesChanged, "say which volumes you were shown (volumes), or reload the page: nothing was deleted")
	}
	return d.queueDelete(ctx, c, in, nil)
}

// queueDelete is services.delete; inTx, when set, can still refuse in the enqueue's transaction
// (environments.delete). Its errors keep jobs.ErrServiceDeleting.
func (d *svcDeps) queueDelete(ctx context.Context, c actions.Call, in ServiceDeleteIn, inTx func(context.Context, *sql.Tx, int64) error) (DeleteOut, error) {
	if d.Jobs == nil {
		return DeleteOut{}, actions.Unavailable("deletes are not available on this server")
	}
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return DeleteOut{}, err
	}
	target := r.project + "/" + r.name
	gerr := d.serverGate(ctx, r.id)
	if in.Forget {
		return d.forget(ctx, r, target, gerr, in.KeepDNS)
	}
	if gerr != nil {
		return DeleteOut{}, gerr
	}
	grace := r.graceS
	if err := d.DB.R.QueryRowContext(ctx, stopGraceSQL, r.id).Scan(&grace); err != nil {
		return DeleteOut{}, err
	}
	// A preview's volumes always go with their service: they can hold a copy of data, and
	// nothing would name them once the service is gone.
	preview, err := previewService(ctx, d.DB.R, r.id)
	if err != nil {
		return DeleteOut{}, err
	}
	n := jobs.NewDelete{ServiceID: r.id, Target: target, Actor: jobs.ActorOf(c.Actor), StopGraceS: grace, DeleteVolumes: in.DeleteVolumes || preview}
	n.InTx = func(ctx context.Context, tx *sql.Tx) error {
		if inTx != nil {
			if err := inTx(ctx, tx, r.id); err != nil {
				return err
			}
		}
		if in.OfProject {
			var project string
			if err := tx.QueryRowContext(ctx, `SELECT p.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, r.id).Scan(&project); err != nil {
				return err
			}
			if err := projectDeletable(ctx, tx, project); err != nil {
				return err
			}
		}
		if in.DeleteVolumes && in.Volumes != nil {
			if err := volumesAsSeen(ctx, tx, r.id, in.Volumes); err != nil {
				return err
			}
		}
		// The job's payload is the queue's own; what was asked about the records is kept beside
		// it until the rows go, and every new request says it again.
		v := ""
		if in.KeepDNS {
			v = "1"
		}
		return d.setMeta(ctx, tx, keepDNSKey(r.id), v)
	}
	out, err := d.Jobs.EnqueueDelete(ctx, n)
	switch {
	case errors.Is(err, jobs.ErrServiceDeleting):
		return DeleteOut{}, deletingError{actions.Conflict("%s is already being deleted", target)}
	case errors.Is(err, jobs.ErrActorSessionGone):
		return DeleteOut{}, &actions.DeniedError{Reason: SessionGoneMessage}
	case errors.Is(err, jobs.ErrInvalid):
		return DeleteOut{}, actions.InvalidInput("%v", strings.TrimPrefix(err.Error(), "jobs: invalid request: "))
	case err != nil:
		return DeleteOut{}, err
	}
	return DeleteOut{Service: target, Job: out.JobID, Status: jobs.StateQueued, Cancelled: len(out.Cancelled), Flagged: len(out.CancelRunning)}, nil
}

// auditDelete records that a preview's volumes go, though the request did not ask.
func (d *svcDeps) auditDelete(in ServiceDeleteIn) map[string]any {
	r, err := d.load(context.Background(), d.DB.R, in.Service)
	if err != nil {
		return nil
	}
	if preview, err := previewService(context.Background(), d.DB.R, r.id); err != nil || !preview {
		return nil
	}
	return map[string]any{"preview_volumes_deleted": true}
}

// deletingError is the refusal of a second delete; it keeps the reason apart for
// environments.delete, which counts it as done.
type deletingError struct{ error }

func (e deletingError) Unwrap() []error { return []error{e.error, jobs.ErrServiceDeleting} }

// confirmAgainError is the error of a delete job that the policy refused because
// its sign-in had ended: it reads as the plain sentence and is a denial.
type confirmAgainError struct{}

func (confirmAgainError) Error() string        { return ConfirmAgainMessage }
func (confirmAgainError) Is(target error) bool { return target == actions.ErrDenied }

// safeLogDir is the deploy-log directory of a service, validated: the root must be
// an absolute path, the service id a positive number, and the result exactly one
// level under the root (no traversal is possible: the name is a decimal id, and this
// checks it anyway).
func safeLogDir(root string, service int64) (string, error) {
	if root == "" || !filepath.IsAbs(root) {
		return "", errors.New("the deploy-log root is not an absolute path")
	}
	if service < 1 {
		return "", errors.New("not a service id")
	}
	root = filepath.Clean(root)
	dir := filepath.Join(root, strconv.FormatInt(service, 10))
	if filepath.Dir(dir) != root || filepath.Base(dir) != strconv.FormatInt(service, 10) {
		return "", errors.New("the deploy-log directory is outside its root")
	}
	return dir, nil
}

// removeLogs deletes a service's deploy-log directory (a symlink in its place is
// removed as a link, never followed).
func removeLogs(root string, service int64) error {
	if root == "" {
		return nil
	}
	dir, err := safeLogDir(root, service)
	if err != nil {
		return err
	}
	// The root itself must be a plain directory: through a link RemoveAll would delete
	// whatever the link points into.
	fi, err := os.Lstat(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return errors.New("the deploy-log root is not a plain directory")
	}
	return os.RemoveAll(dir)
}

// runDelete is jobs.run_service_delete's Execute.
func (r *Runner) runDelete(ctx context.Context, c actions.Call, jobID int64) (RunDeleteOut, error) {
	if r.cfg.Ops == nil || r.cfg.Tracker == nil || r.cfg.Routes == nil {
		return RunDeleteOut{}, errors.New("deletes are not wired on this server")
	}
	j, err := r.cfg.Jobs.Get(ctx, jobID)
	if err != nil {
		return RunDeleteOut{}, errors.New("the job could not be read")
	}
	var p deletePayload
	if err := agent.DecodeArgs(j.Payload, &p); err != nil || p.Service < 1 || p.Target == "" {
		return RunDeleteOut{}, errors.New("the job has no service")
	}
	if !r.bundled && r.cfg.Servers != nil {
		srv, serr := r.serverOfService(ctx, p.Service)
		if serr != nil {
			return RunDeleteOut{}, errors.New("the service could not be read, so nothing was deleted")
		}
		if !srv.Local {
			rr, release := r.pick(ctx, srv)
			defer release()
			out, err := rr.runDelete(rr.leaseCtx(ctx), c, jobID)
			if err == nil {
				rr.removeGoneBuilt(ctx, p.Service)
			}
			// The service's rows are gone after a delete: nothing is left to settle.
			return out, err
		}
	}
	out := RunDeleteOut{Service: p.Target}
	if r.pickErr != nil {
		return out, errors.New(agent.CleanText(r.pickErr.Error(), 240))
	}
	defer func() { r.saveDeleteResult(jobID, out.Volumes) }() // also on a failure: what was done to the volumes is told
	// The project of a service never changes. The delete takes NO project lock while it
	// works (a slow volume removal must not hold up the project's other services): the
	// project's exclusive lock is taken only at the end, after the service lock is let
	// go, to remove the network (lock order: project, then service; the delete holds only
	// one of them at a time).
	var project int64
	if r.cfg.Projects != nil {
		if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT project_id FROM services WHERE id = ?`, p.Service).Scan(&project); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return out, errors.New("the service could not be read")
		}
	}
	unlock, err := r.cfg.Locks.Lock(ctx, p.Service)
	if err != nil {
		return out, context.Cause(ctx)
	}
	defer unlock()
	// A preview's delete asks its three facts again after the wait for the lock, before
	// anything of the service is touched (plan 0045).
	if step, ok := ctx.Value(previewDeleteKey{}).(jobs.PreviewStep); ok {
		if err := jobs.CheckPreviewStep(ctx, r.cfg.DB.R, jobs.KindServiceDelete, p.Service, step); err != nil {
			return out, err
		}
	}
	if move, ok := ctx.Value(cleanupKey{}).(int64); ok {
		if err := jobs.CheckMoveCleanup(ctx, r.cfg.DB.R, p.Service, move); err != nil {
			return out, err
		}
	}
	// One last look at a cancel (a session revoke, a supersede-like flag) before anything
	// is touched: a cancelled delete that has not started changes nothing. From here on
	// the delete runs to its end on a context cut off from the job's: every step has its
	// own bound and is idempotent, and a delete stopped halfway would leave a service
	// with no container and no flag. Anything that fails flags the service.
	if ctx.Err() != nil {
		return out, context.Cause(ctx)
	}
	ctx = context.WithoutCancel(ctx)
	fail := func(msg string) (RunDeleteOut, error) {
		r.cfg.Tracker.State().MarkDeleteFailed(p.Service) // also in memory, in case the flag cannot be written
		r.setAttention(p.Service, AttentionDeleteInterrupted)
		// The "not running" override of step 0 must not outlive a failed delete: the
		// service's rows and its active deploy's address are still held, so the routes
		// can safely follow the database and the state map again (best effort, on a
		// fresh bounded context).
		cctx, ccancel := context.WithTimeout(ctx, SwitchBound)
		if err := r.cfg.Routes.ClearOverride(cctx, p.Service); err != nil && !errors.Is(err, ErrRoutesNotReady) {
			r.cfg.Log.Warn("the routes could not be re-applied after a failed delete", "service", p.Service, "err", err.Error())
		}
		ccancel()
		return out, errors.New(msg)
	}
	step := func(d time.Duration) (context.Context, context.CancelFunc) { return context.WithTimeout(ctx, d) }

	grace := 10
	var exists bool
	qctx, qcancel := step(recordBound)
	err = r.cfg.DB.R.QueryRowContext(qctx, stopGraceSQL, p.Service).Scan(&grace)
	qcancel()
	switch {
	case err == nil:
		exists = true
	case !errors.Is(err, sql.ErrNoRows):
		return fail("the service could not be read")
	}

	// 0. The route goes FIRST: the service's route is set to the "not running" page and
	// the apply must be confirmed (nothing routed counts as confirmed) before any
	// container is touched. A stale proxy can then only show a static page, never an
	// upstream to an address the allocator is about to hand out again.
	if exists {
		rctx, rcancel := step(SwitchBound)
		err = r.cfg.Routes.ReplaceOverride(rctx, p.Service, Override{Kind: OverrideNotRunning}) // the map first, then the apply
		rcancel()
		if err != nil && !errors.Is(err, ErrRoutesNotReady) {
			r.cfg.Log.Warn("the route of a service being deleted could not be taken away", "service", p.Service, "err", err.Error())
			return fail("the proxy could not confirm that the service's route was removed, so nothing was deleted; delete again to retry: " + routeErrText(err))
		}
	}

	// Nothing is stopped or removed while a public port may still name it (plan 0043).
	if err := r.cfg.Routes.portsConfirm(ctx, p.Service); err != nil {
		return fail("a public port of the service could not be closed, so nothing was deleted; delete again to retry")
	}
	if err := r.removeSite(ctx, p.Service); err != nil {
		return fail("the files of the static site could not be removed; delete again to retry")
	}

	// 0b. The commands of the service: its scheduled jobs are stopped and none starts until the
	// delete has ended, and what an earlier process left behind goes too (it holds volumes).
	if r.cfg.HoldTasks != nil {
		defer r.cfg.HoldTasks(ctx, p.Service)()
	}
	if err := r.endServiceTasks(ctx, p.Service); err != nil {
		return fail("a command of the service could not be stopped: " + serviceOpText(ctx, r.cfg.ServiceSecrets, p.Service, err, agent.CleanText(err.Error(), 160)))
	}

	// A database's pooler and upgrade helper go first (plan 0042): they hold the data.
	if h := r.cfg.Hooks; h != nil {
		if h.DeleteFirst != nil {
			first, err := h.DeleteFirst(ctx, p.Service)
			if err != nil {
				return fail("what belongs to the service could not be read: " + agent.CleanText(err.Error(), 160))
			}
			for _, id := range first {
				if err := r.removeFirst(ctx, p.Service, id); err != nil {
					return fail("what belongs to the service could not be removed: " + agent.CleanText(err.Error(), 160))
				}
			}
		}
		if err := h.helpersGone(ctx, p.Service); err != nil {
			return fail("an upgrade's helper could not be stopped: " + agent.CleanText(err.Error(), 160))
		}
	}

	// 1. Containers: labelled with this service and owned by this install (the list
	// marks anything else unowned, and the agent refuses it again on stop and remove).
	lctx, lcancel := step(RemoveBound)
	list, err := r.cfg.Ops.ContainerList(lctx)
	lcancel()
	if err != nil {
		r.cfg.Tracker.State().MarkUnknown(p.Service)
		return fail("Docker could not list the containers: " + serviceOpText(ctx, r.cfg.ServiceSecrets, p.Service, err, "no answer"))
	}
	svc := strconv.FormatInt(p.Service, 10)
	ids := containersOfService(list, svc)
	whys, errs := make([]string, len(ids)), make([]error, len(ids))
	inParallel(len(ids), func(i int) { whys[i], errs[i] = r.stopAndRemove(step, ids[i], grace) })
	failed := -1
	for i, id := range ids {
		if errs[i] != nil {
			if failed < 0 {
				failed = i
			}
			continue
		}
		r.cfg.Tracker.Untrack(id)
		out.Containers++
	}
	if failed >= 0 {
		return fail("a container of the service could not be " + whys[failed] + ": " + serviceOpText(ctx, r.cfg.ServiceSecrets, p.Service, errs[failed], "Docker did not answer"))
	}
	r.cfg.Tracker.State().ClearUnknown(p.Service)

	// 1b. The named volumes, AFTER the containers (a volume is not in use once its
	// container is gone) and BEFORE the rows (a failure leaves the rows, so the delete
	// can be run again). Under the service's lock like every volume operation.
	// A volume does not come back: a preview's three facts are read once more right here.
	if step, ok := ctx.Value(previewDeleteKey{}).(jobs.PreviewStep); ok && exists {
		if err := jobs.CheckPreviewStep(ctx, r.cfg.DB.R, jobs.KindServiceDelete, p.Service, step); err != nil {
			return fail(agent.CleanText(err.Error(), 160))
		}
	}
	if exists {
		notes, ferr := r.deleteVolumes(ctx, p.Service, p.DeleteVolumes)
		// What a failed move or copy made can still be held for a while by the agent's
		// helper of the cut transfer: looked for a few times before the delete gives up.
		_, left, err := madeByMove(ctx, r.cfg.DB.R, p.Service)
		if err != nil {
			return fail("the service could not be read")
		}
		held := func() bool {
			return p.DeleteVolumes && slices.ContainsFunc(notes, func(n string) bool { return strings.HasSuffix(n, volumeInUse) })
		}
		// ctx no longer ends with the process (above), and a stop must not wait these minutes.
		var stopping <-chan struct{}
		if r.cfg.Stopping != nil {
			stopping = r.cfg.Stopping()
		}
		for try := 1; left && ferr == nil && held() && try < leftTries; try++ {
			select {
			case <-stopping:
				return fail("ServerDock is stopping, and a volume that the move made is still in use")
			case <-time.After(leftWait):
			}
			notes, ferr = r.deleteVolumes(ctx, p.Service, p.DeleteVolumes)
		}
		out.Volumes = notes
		if ferr != nil {
			return fail(ferr.Error())
		}
		// A preview does not leave data behind: the delete fails and is tried again.
		if preview, err := previewService(ctx, r.cfg.DB.R, p.Service); err != nil {
			return fail("the service could not be read")
		} else if preview && slices.ContainsFunc(notes, func(n string) bool { return strings.HasSuffix(n, volumeInUse) }) {
			return fail("a volume of the preview is in use by another container, so its data is still there")
		} else if left && held() {
			// The rows stay, so it is tried again when the server is next synced.
			return fail("a volume that the move made is still in use, so its data is still there")
		}
	}

	// 2. The deploy logs (container output is not kept: the logs go too).
	if err := removeLogs(r.cfg.LogRoot, p.Service); err != nil {
		r.cfg.Log.Warn("the deploy logs of a deleted service could not be removed", "service", p.Service, "err", err.Error())
		return fail("the deploy logs could not be removed: " + agent.CleanText(err.Error(), 160))
	}

	if h := r.cfg.Preview; exists && h != nil && h.BeforeRemove != nil {
		hctx, hcancel := step(RemoveBound)
		err := h.BeforeRemove(hctx, p.Service)
		hcancel()
		if err != nil {
			return fail("the service's built images could not be removed: " + agent.CleanText(err.Error(), 160))
		}
	}

	// 3. The rows, as the mutate of ApplyRoutes: the route entry goes with them. Not a
	// retry of other services' failed ports (a failed port is not this delete's).
	if exists {
		seam("delete:before_rows")
		dctx, dcancel := step(SwitchBound + ApplyBound)
		var projectGone bool
		err = r.cfg.Routes.DeleteRoutes(dctx, p.Service, func() error {
			var derr error
			projectGone, derr = r.deleteRows(dctx, p.Service)
			return derr
		})
		dcancel()
		var me *MutateError
		switch {
		case err == nil, errors.Is(err, ErrRoutesNotReady):
		case errors.As(err, &me):
			return fail("the service's records could not be deleted: " + agent.CleanText(me.Err.Error(), 160))
		default:
			// Deleted, and the route already showed only a static page; the proxy did
			// not confirm the final list (Routes is marked stale: services.get says so).
			r.cfg.Log.Warn("the proxy did not confirm the routes after a service delete", "service", p.Service, "err", err.Error())
		}
		// The project's row went with its last service (decided in the same transaction as
		// the delete). The service is gone, so its lock is let go (idempotent), and the
		// network is removed after the commit under the project's EXCLUSIVE lock: a deploy
		// of a sibling that is between its network ensure and its create is waited for, and
		// a not_found counts as done because the lock is held. A project lock that cannot be
		// had in time leaves the network to the resync rule.
		if projectGone && r.cfg.Projects != nil {
			unlock()
			seam("delete:before_network_remove")
			lctx, lcancel := context.WithTimeout(ctx, SwitchBound)
			unlockP, lerr := r.cfg.ProjectLocks.Lock(lctx, project)
			lcancel()
			if lerr != nil {
				r.cfg.Log.Warn("a project's network was left in place: its lock was busy; the resync removes it", "project", project)
			} else {
				r.removeProjectNetwork(ctx, project)
				unlockP()
			}
		}
	}
	// Outside the route lock: Cloudflare can take its time.
	r.sweepRecords(ctx)
	r.cfg.Tracker.State().ClearDeleteFailed(p.Service)
	r.cfg.Tracker.State().SetFilesGone(p.Service, false)
	out.Status = "deleted"
	if len(out.Volumes) > 0 {
		// The outcome of each volume is in the action's output and here; the audit row
		// holds only ok or error, so the server log is where an operator reads that a
		// volume was kept.
		r.cfg.Log.Info("a service was deleted", "service", p.Target, "volumes", strings.Join(out.Volumes, "; "))
	}
	return out, nil
}

// firstLockBound is how long removeFirst waits for work of the other service that runs now.
const firstLockBound = 10 * time.Minute

// removeFirst deletes a service that goes with the one a delete job is deleting, inside that
// job: it needs no other worker. It takes the same steps in the same order, but no volumes
// (they are kept) and never the project, which still has the job's own service. Every step
// can be run again, so a delete that was cut off is finished by the next one.
func (r *Runner) removeFirst(ctx context.Context, held, service int64) error {
	// Queued work of it must not start; running work is waited for under its lock.
	if err := r.cfg.CancelWork(ctx, service); err != nil {
		return errors.New("its jobs could not be cancelled")
	}
	lctx, lcancel := context.WithTimeout(ctx, firstLockBound)
	unlock, err := r.cfg.Locks.LockAfter(lctx, held, service)
	lcancel()
	if err != nil {
		return errors.New("it is busy")
	}
	defer unlock()
	step := func(d time.Duration) (context.Context, context.CancelFunc) { return context.WithTimeout(ctx, d) }
	var grace int
	switch err := r.cfg.DB.R.QueryRowContext(ctx, stopGraceSQL, service).Scan(&grace); {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return errors.New("its records could not be read")
	}
	rctx, rcancel := step(SwitchBound)
	err = r.cfg.Routes.ReplaceOverride(rctx, service, Override{Kind: OverrideNotRunning})
	rcancel()
	if err != nil && !errors.Is(err, ErrRoutesNotReady) {
		return errors.New("the proxy could not confirm that its route was removed")
	}
	done := false
	defer func() {
		if !done { // as after a failed delete: the route follows the database again
			cctx, ccancel := step(SwitchBound)
			_ = r.cfg.Routes.ClearOverride(cctx, service)
			ccancel()
		}
	}()
	// As in runDelete: nothing of its container goes before the forwards and the site are gone.
	if err := r.cfg.Routes.portsConfirm(ctx, service); err != nil {
		return errors.New("its public ports could not be closed")
	}
	if err := r.removeSite(ctx, service); err != nil {
		return errors.New("its files could not be removed")
	}
	if r.cfg.HoldTasks != nil {
		defer r.cfg.HoldTasks(ctx, service)()
	}
	if err := r.endServiceTasks(ctx, service); err != nil {
		return errors.New("a command of it could not be stopped")
	}
	cctx, ccancel := step(RemoveBound)
	list, err := r.cfg.Ops.ContainerList(cctx)
	ccancel()
	if err != nil {
		return errors.New("Docker could not list the containers")
	}
	svc := strconv.FormatInt(service, 10)
	ids := containersOfService(list, svc)
	whys, errs := make([]string, len(ids)), make([]error, len(ids))
	inParallel(len(ids), func(i int) { whys[i], errs[i] = r.stopAndRemove(step, ids[i], grace) })
	var failed error
	for i, id := range ids {
		if errs[i] != nil {
			failed = cmp.Or(failed, errors.New("its container could not be "+whys[i]))
			continue
		}
		r.cfg.Tracker.Untrack(id)
	}
	if failed != nil {
		return failed
	}
	if err := removeLogs(r.cfg.LogRoot, service); err != nil {
		return errors.New("its deploy logs could not be removed")
	}
	if h := r.cfg.Preview; h != nil && h.BeforeRemove != nil {
		hctx, hcancel := step(RemoveBound)
		err := h.BeforeRemove(hctx, service)
		hcancel()
		if err != nil {
			return errors.New("its built images could not be removed")
		}
	}
	dctx, dcancel := step(SwitchBound + ApplyBound)
	defer dcancel()
	err = r.cfg.Routes.DeleteRoutes(dctx, service, func() error {
		_, derr := r.deleteRows(dctx, service)
		return derr
	})
	var me *MutateError
	switch {
	case errors.As(err, &me):
		return errors.New("its records could not be deleted")
	case err != nil && !errors.Is(err, ErrRoutesNotReady):
		r.cfg.Log.Warn("the proxy did not confirm the routes after a service delete", "service", service, "err", err.Error())
	}
	done = true
	r.cfg.Log.Info("a service was deleted with the one it belongs to", "service", svc)
	return nil
}

// deleteRows deletes the service (its deploys and stages go with it) and, when it
// was the last one, its project. One transaction. It reports whether the project row
// was deleted, decided inside that transaction: a service created in the same project
// meanwhile keeps the row, and then the network stays.
func (r *Runner) deleteRows(ctx context.Context, service int64) (projectGone bool, err error) {
	err = r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		projectGone = false
		var project int64
		if err := tx.QueryRowContext(ctx, `SELECT project_id FROM services WHERE id = ?`, service).Scan(&project); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		if step, ok := ctx.Value(previewDeleteKey{}).(jobs.PreviewStep); ok {
			if err := jobs.CheckPreviewStep(ctx, tx, jobs.KindServiceDelete, service, step); err != nil {
				return err
			}
		}
		if err := dropKeptRecords(ctx, tx, service); err != nil {
			return err
		}
		if err := noteBuiltGone(ctx, tx, service, time.Now()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM services WHERE id = ?`, service); err != nil {
			return err
		}
		projectGone, err = dropEmpty(ctx, tx, project)
		return err
	})
	if err != nil {
		return false, err
	}
	r.cfg.OOM.Forget(service) // the service's coalescing timestamp goes with it
	if r.cfg.ServiceDeleted != nil {
		r.cfg.ServiceDeleted(service)
	}
	return projectGone, nil
}

// removeProjectNetwork removes the network of a project whose row was just deleted,
// never forced. The caller holds the project's exclusive lock, so a not_found counts
// as done. A network that cannot be removed (a container of the project still exists
// in some state, or an endpoint of something else is connected) is left in place and
// logged: it is not this delete's failure, and the resync rule tries again when its
// owner is gone.
func (r *Runner) removeProjectNetwork(ctx context.Context, project int64) {
	rctx, cancel := context.WithTimeout(ctx, RemoveBound)
	defer cancel()
	err := r.cfg.Projects.Remove(rctx, project)
	switch {
	case err == nil, agentops.IsCode(err, agent.CodeNotFound):
		r.cfg.Log.Info("a project's network was removed with its last service", "project", project)
	default:
		r.cfg.Log.Warn("a project's network was left in place after its last service was deleted", "project", project, "err", agent.CleanText(err.Error(), 200))
	}
}

// setAttention records needs_attention on a service, best effort.
func (r *Runner) setAttention(service int64, code string) {
	ctx, cancel := context.WithTimeout(context.Background(), recordBound)
	defer cancel()
	if err := r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE services SET needs_attention = ? WHERE id = ?`, code, service)
		return err
	}); err != nil {
		r.cfg.Log.Error("a service's attention flag could not be written", "service", service, "err", err.Error())
	}
}

// flagConfirmAgain records AttentionDeleteConfirmAgain on a service that has no other
// reason (best effort).
func (r *Runner) flagConfirmAgain(service int64) {
	ctx, cancel := context.WithTimeout(context.Background(), recordBound)
	defer cancel()
	if err := r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE services SET needs_attention = ? WHERE id = ? AND needs_attention IS NULL`, AttentionDeleteConfirmAgain, service)
		return err
	}); err != nil {
		r.cfg.Log.Error("a service's attention flag could not be written", "service", service, "err", err.Error())
	}
}

// VolumeRemoveBound bounds one volume_remove from the control plane: the agent's op
// budget (an inspect and a remove of up to five minutes) plus a minute.
const VolumeRemoveBound = 6 * time.Minute

// deleteVolumes removes (or reports) the service's named volumes, detached ones
// included, and returns one sentence per volume. Without remove it only lists
// them. A volume that a container still uses is kept: that does not fail the
// delete. A timeout means the outcome is UNKNOWN (the volume may be gone): the
// removal is asked again once; "not found" then means it was removed, a conflict
// that it is in use, and another timeout fails the delete rather than guess (the
// service's rows are still there, so it can be run again). Bind host directories
// are never touched: they have no row here.
func (r *Runner) deleteVolumes(ctx context.Context, service int64, remove bool) ([]string, error) {
	qctx, cancel := context.WithTimeout(ctx, recordBound)
	defer cancel()
	// Every Docker volume the records name: the mounted ones (part and all) and the spare ones
	// a restore or an upgrade left (plan 0042).
	rows, err := r.cfg.DB.R.QueryContext(qctx, `SELECT name, part FROM service_volumes WHERE service_id = ?1 AND kind = 'volume'
		UNION SELECT volume, part FROM spare_volumes WHERE service_id = ?1 ORDER BY 1, 2`, service)
	if err != nil {
		return nil, errors.New("the service's volumes could not be read")
	}
	defer rows.Close()
	var names []string
	var shorts []string
	for rows.Next() {
		var short, part string
		if err := rows.Scan(&short, &part); err != nil {
			return nil, errors.New("the service's volumes could not be read")
		}
		names = append(names, volumeName(r.cfg.Instance, service, short, part))
		shorts = append(shorts, short)
	}
	if rows.Err() != nil || rows.Close() != nil {
		return nil, errors.New("the service's volumes could not be read")
	}
	var notes []string
	// What a failed move left behind gives up only the volumes that move made (plan 0046):
	// one of the same name that was there before is another app's data.
	made, left, err := madeByMove(qctx, r.cfg.DB.R, service)
	if err != nil {
		return nil, errors.New("the service's volumes could not be read")
	}
	if left {
		var own []string
		for i, name := range names {
			if made[shorts[i]] {
				own = append(own, name)
			} else {
				notes = append(notes, "volume "+name+" not touched: the move has no record of making it (when the answer was lost it may be an empty one of its own)")
			}
		}
		names = own
	}
	cancel()
	for _, name := range names {
		if !remove {
			notes = append(notes, "volume "+name+" kept: delete_volumes off")
			continue
		}
		note, err := r.removeVolume(ctx, service, name)
		if err != nil {
			notes = append(notes, "volume "+name+" unknown: Docker did not confirm it; delete again")
			return notes, err
		}
		notes = append(notes, note)
	}
	return notes, nil
}

const volumeInUse = " kept: in use by another container"

// About two minutes: as long as the agent gives itself to remove the helper of a cut copy.
var (
	leftTries = 9
	leftWait  = 15 * time.Second
)

// previewService reports whether the service is in a preview's project.
func previewService(ctx context.Context, q rowQuerier, service int64) (yes bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM previews v JOIN services s ON s.project_id = v.project_id WHERE s.id = ?)`, service).Scan(&yes)
	return yes, err
}

func (r *Runner) removeVolume(ctx context.Context, service int64, name string) (string, error) {
	var last error
	for try := 0; try < 2; try++ {
		vctx, cancel := context.WithTimeout(ctx, VolumeRemoveBound)
		err := r.cfg.Ops.VolumeRemove(vctx, name, service)
		cancel()
		switch {
		case err == nil:
			return "volume " + name + " removed", nil
		case agentops.IsCode(err, agent.CodeNotFound):
			if try == 0 {
				return "volume " + name + " was already gone", nil
			}
			return "volume " + name + " removed", nil // the first answer was a timeout: it is gone now
		case agentops.IsCode(err, agent.CodeConflict):
			return "volume " + name + volumeInUse, nil
		case agentops.IsCode(err, agent.CodeRefusedUnowned):
			return "volume " + name + " kept: not ServerDock's (no ServerDock labels, another driver, options or owner)", nil
		case isDockerTrouble(err):
			last = err // the outcome is unknown until it is asked again; the service's state is not touched
			continue
		}
		return "", fmt.Errorf("volume %s could not be removed: %s", name, serviceOpText(ctx, r.cfg.ServiceSecrets, service, err, "Docker did not answer"))
	}
	return "", fmt.Errorf("the state of volume %s is unknown: Docker did not answer in time (%s); delete again to retry", name, serviceOpText(ctx, r.cfg.ServiceSecrets, service, last, "no answer"))
}

// saveDeleteResult writes the per-volume sentences into jobs.result (a JSON array, at most
// 4 KiB: sentences are dropped from the end, and a last one says so). Best effort: a failed
// write is logged and never fails the delete.
func (r *Runner) saveDeleteResult(job int64, notes []string) {
	if len(notes) == 0 || r.cfg.Jobs == nil {
		return
	}
	out := append([]string(nil), notes...)
	enc := func() string { b, _ := json.Marshal(out); return string(b) }
	for len(enc()) > jobs.MaxResultBytes && len(out) > 1 {
		out = out[:len(out)-1]
		out[len(out)-1] = "more volumes: see the server log"
	}
	text := enc()
	if len(text) > jobs.MaxResultBytes {
		text = `["see the server log"]`
	}
	ctx, cancel := context.WithTimeout(context.Background(), recordBound)
	defer cancel()
	if err := r.cfg.Jobs.SetResult(ctx, job, text); err != nil {
		r.cfg.Log.Warn("a delete's volume result could not be saved", "job", job, "err", err.Error())
	}
}

// DeleteResultIn is the input of services.delete_result.
type DeleteResultIn struct {
	Job int64 `json:"job" doc:"the job number services.delete answered with"`
}

// Validate implements actions.Validator.
func (in DeleteResultIn) Validate() error {
	if in.Job < 1 {
		return errors.New("job must be a job number")
	}
	return nil
}

// DeleteResultOut is what a service delete did, read after the service is gone.
type DeleteResultOut struct {
	Service  string   `json:"service" doc:"<project>/<service>"`
	State    string   `json:"state" doc:"queued, running, succeeded, failed or cancelled"`
	Finished string   `json:"finished_at,omitempty"`
	Volumes  []string `json:"volumes,omitempty" doc:"one sentence per named volume: removed, kept (in use, not ServerDock's, delete_volumes off), or unknown (timed out)"`
}

func (d *svcDeps) deleteResult(ctx context.Context, in DeleteResultIn) (DeleteResultOut, error) {
	var out DeleteResultOut
	var payload string
	var fin, res sql.NullString
	err := d.DB.R.QueryRowContext(ctx, `SELECT state, finished_at, result, payload_json FROM jobs WHERE id = ? AND kind = 'service_delete'`, in.Job).Scan(&out.State, &fin, &res, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return out, actions.NotFound("no such delete")
	}
	if err != nil {
		return out, err
	}
	var p deletePayload
	if err := json.Unmarshal([]byte(payload), &p); err != nil {
		return out, errors.New("the delete's record cannot be read")
	}
	out.Service, out.Finished = p.Target, fin.String
	if res.Valid {
		_ = json.Unmarshal([]byte(res.String), &out.Volumes)
	}
	return out, nil
}

// forgetRows removes a service's rows, touching nothing on its server.
func forgetRows(ctx context.Context, tx *sql.Tx, service int64) error {
	if err := dropKeptRecords(ctx, tx, service); err != nil {
		return err
	}
	if err := noteBuiltGone(ctx, tx, service, time.Now()); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM services WHERE id = ?`, service)
	return err
}

// forgotten is what follows the commit of forgetRows. The rows are gone; so are the deploy
// logs kept for them (the directory is the service's id) and the DNS records.
func (d *svcDeps) forgotten(ctx context.Context, service int64) {
	if err := removeLogs(d.LogRoot, service); err != nil && d.Log != nil {
		d.Log.Warn("a forgotten service's deploy logs could not be removed", "service", service, "err", agent.CleanText(err.Error(), 120))
	}
	if d.DNS != nil && d.DNS.DB != nil {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordBudget)
		defer cancel()
		if _, err := d.DNS.sweep(rctx, ""); err != nil && d.Log != nil {
			d.Log.Warn("the DNS records of a forgotten service were not deleted yet", "err", agent.CleanText(err.Error(), 120))
		}
	}
}

// forget removes a service on a revoked server from ServerDock: its rows, and its project when it
// was the last service. Nothing is sent to the server. It is refused for any other state of the
// server (and for a service on this server), and while a job of the service is queued or running.
func (d *svcDeps) forget(ctx context.Context, r svcRow, target string, gate error, keepDNS bool) (DeleteOut, error) {
	if gate == nil || !errors.Is(gate, ErrServerRevoked) && !isRevokedConflict(gate) {
		return DeleteOut{}, actions.Conflict("forget is only for a service on a revoked server")
	}
	var names []any // of the service's domains, for what the answer says about their records
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		names = nil
		rows, err := tx.QueryContext(ctx, `SELECT name FROM domains WHERE service_id = ?`, r.id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				return err
			}
			names = append(names, n)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		var busy int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM deploys WHERE service_id = ? AND status IN ('queued', 'running')`, r.id).Scan(&busy); err != nil {
			return err
		}
		if busy > 0 {
			return actions.Conflict("%s has work queued or running; cancel it first", target)
		}
		var project int64
		if err := tx.QueryRowContext(ctx, `SELECT project_id FROM services WHERE id = ?`, r.id).Scan(&project); err != nil {
			return err
		}
		if keepDNS {
			if err := d.setMeta(ctx, tx, keepDNSKey(r.id), "1"); err != nil {
				return err
			}
		}
		if err := forgetRows(ctx, tx, r.id); err != nil {
			return err
		}
		_, err = dropEmpty(ctx, tx, project)
		return err
	})
	if err != nil {
		return DeleteOut{}, err
	}
	d.forgotten(ctx, r.id)
	status := "forgotten: the containers and volumes on the revoked server were not touched"
	return DeleteOut{Service: target, Status: status + d.recordsLeft(context.WithoutCancel(ctx), names)}, nil
}

// recordsLeft names the DNS records of names that are still at Cloudflare after a forget.
func (d *svcDeps) recordsLeft(ctx context.Context, names []any) string {
	if d.DNS == nil || d.DNS.DB == nil || len(names) == 0 {
		return ""
	}
	rows, err := domainstore.DNSRecords(ctx, d.DB.R, `name IN (?`+strings.Repeat(", ?", len(names)-1)+`)`, names...)
	if err != nil {
		return ""
	}
	var changed, pending []string
	for _, x := range rows {
		s := x.Type + " " + x.Name + " " + shown(x.Type, x.Content)
		switch x.State {
		case domainstore.RecordChangedOutside:
			changed = append(changed, s)
		case domainstore.RecordDeletePending:
			pending = append(pending, s)
		}
	}
	var out string
	if len(changed) > 0 {
		out += ". These DNS records were changed in Cloudflare and still point to the revoked server's address; delete them there: " + strings.Join(changed, ", ")
	}
	if len(pending) > 0 {
		out += ". These DNS records are not deleted yet; ServerDock tries again once a day: " + strings.Join(pending, ", ")
	}
	return out
}

func isRevokedConflict(err error) bool {
	var ue *actions.UserError
	return errors.As(err, &ue) && ue.Code == "server_revoked"
}

// keepDNSKey marks a service whose delete was asked to keep its DNS records.
func keepDNSKey(service int64) string { return "dns_keep_service:" + strconv.FormatInt(service, 10) }

// dropKeptRecords forgets the records of a service's domains before they are deleted, when the
// delete asked to keep them: the trigger on the domains would queue them otherwise.
func dropKeptRecords(ctx context.Context, tx *sql.Tx, service int64) error {
	res, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, keepDNSKey(service))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM dns_records WHERE kind <> 'challenge' AND domain_id IN (SELECT id FROM domains WHERE service_id = ?)`, service)
	return err
}

// sweepRecords deletes the DNS records a service delete has queued, as the daily run would. A
// failure leaves them for that run.
func (r *Runner) sweepRecords(ctx context.Context) {
	if r.cfg.Inv == nil {
		return
	}
	var pending int
	if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM dns_records WHERE state = 'delete_pending'`).Scan(&pending); err != nil || pending == 0 {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, recordBudget)
	defer cancel()
	if _, err := r.cfg.Inv.Invoke(sctx, "dns.sweep_records", []byte(`{}`), actions.Options{}); err != nil {
		r.cfg.Log.Warn("DNS records of a deleted service wait for the daily run", "err", agent.CleanText(err.Error(), 200))
	}
}

// containersOfService are the listed containers that are ours and belong to the service.
func containersOfService(list agentops.ListResult, service string) []string {
	var ids []string
	for _, c := range list.Containers {
		if !c.Unowned && c.Labels.Service == service {
			ids = append(ids, c.ID)
		}
	}
	return ids
}

// stopAndRemove stops one container and removes it; one that is already gone is done. what
// is the step that failed: stopped or removed.
func (r *Runner) stopAndRemove(step func(time.Duration) (context.Context, context.CancelFunc), id string, grace int) (what string, err error) {
	sctx, cancel := step(time.Duration(grace)*time.Second + StopExtra)
	defer cancel()
	err = r.cfg.Ops.ContainerStop(sctx, id, grace)
	if agentops.IsCode(err, agent.CodeNotFound) {
		return "", nil
	}
	if err != nil {
		return "stopped", err
	}
	rctx, rcancel := step(RemoveBound)
	defer rcancel()
	if err = r.cfg.Ops.ContainerRemove(rctx, id); err != nil && !agentops.IsCode(err, agent.CodeNotFound) {
		return "removed", err
	}
	return "", nil
}

// madeByMove says whether service is the new app a failed move left behind (not one that a
// restore ended: that one is a person's to judge), and if so which of its volumes the move
// made.
func madeByMove(ctx context.Context, db *sql.DB, service int64) (made map[string]bool, left bool, err error) {
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_moves WHERE mode IN ('move', 'copy') AND to_service_id = ? AND state = 'failed'
		AND reason_code IS NOT 'restored')`, service).Scan(&left); err != nil || !left {
		return nil, left, err
	}
	rows, err := db.QueryContext(ctx, `SELECT volume FROM spare_volumes WHERE service_id = ? AND reason = 'move' AND state = 'ready'`, service)
	if err != nil {
		return nil, true, err
	}
	defer rows.Close()
	made = map[string]bool{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, true, err
		}
		made[v] = true
	}
	return made, true, rows.Err()
}
