package deploy

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// This file is the stop-first strategy (plan 0004 step 9, "Stop-first"): for apps
// that must never run twice. The stages are pull, check, maintenance,
// stop_old_first, start, health, switch, commit, stop_old:
//
//	maintenance     the route shows "Deploying, back in a moment" (503, Retry-After)
//	stop_old_first  the previous container is stopped (kept, not removed)
//	start, health   the candidate, exactly as in blue-green
//	switch, commit  exactly as in blue-green (switch.go), no drain
//	stop_old        the already stopped previous container is removed
//
// Any failure or cancel after the maintenance page went up takes it down again, and
// any failure or cancel after the stop starts the previous container again
// (restoreOld, from finish): remove the candidate, start the old one, run its
// health gate, clear the override. Routes are only ever touched through switch.go
// (setMaintenance, routesBack, revert): the whole path is table swaps, never a
// Caddy load.

// RestartExtra is added to health_timeout_s for "restart the old container": the
// start, the health gate and the route back (plan 0004, "Deadlines and contexts").
const RestartExtra = 30 * time.Second

// Codes of the stop-first stages.
const (
	CodeMaintenanceFailed = "maintenance_failed" // the proxy could not show the maintenance page
	CodeStopFailed        = "stop_failed"        // the previous container could not be stopped
)

// AttentionPreviousDown is services.needs_attention after a stop-first deploy
// failed and the previous version did not come back: the service shows ◆ "Needs
// attention" until a deploy commits.
const AttentionPreviousDown = "previous_version_down"

// AttentionVersionsKept is services.needs_attention when a stop-first deploy ended
// with its candidate kept (the proxy could not confirm the routes, or the commit's
// outcome is unknown) after the previous container was stopped: ServerDock did not
// start the previous container again (two versions must never run), so the service
// waits for the resync (step 10) to settle which one serves.
const AttentionVersionsKept = "versions_kept"

// oldVersion is the version a stop-first deploy replaces: its containers that were
// running when the gap began, and what its health gate needs.
type oldVersion struct {
	ip     string
	port   int
	health SnapHealth
	ids    []string
	// The address of each container, by id, and whether it is an extra process's (those
	// need only run; the others are asked like the app).
	addr  map[string]string
	extra map[string]bool
	// down, when not nil, lets the gate go on without a container that fails, as long as a
	// copy of the web process is left; it then holds why each of those failed.
	down map[string]string
}

// skipStage marks a stage that does not apply to this deploy.
func (rn *run) skipStage(stage, detail string) {
	rn.soft("a stage record", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE deploy_stages SET state = 'skipped', detail = ? WHERE deploy_id = ? AND stage = ?`,
			agent.CleanText(detail, agent.MaxDetailText), rn.deploy, stage)
		return err
	})
}

// maintenance is stage 3: the page goes up. A deploy with nothing running to stop
// (a first deploy, or a previous container that is already down) has no gap: both
// stop-first stages are skipped and it goes on like a blue-green deploy.
func (rn *run) maintenance(ctx context.Context) *failure {
	if !rn.svc.hasActive {
		rn.skipStage(StageMaintenance, "no previous version")
		rn.skipStage(StageStopOldFirst, "no previous version")
		return nil
	}
	if f := rn.enter(ctx, StageMaintenance); f != nil {
		return f
	}
	old, f := rn.findOld(ctx)
	if f != nil {
		return f
	}
	if len(old.ids) == 0 {
		rn.skipStage(StageMaintenance, "the previous version is not running, so there is no gap")
		rn.skipStage(StageStopOldFirst, "the previous version is not running")
		return nil
	}
	rn.old = old
	detail := "the maintenance page is up (503, Retry-After 10)"
	if err := rn.setMaintenance(ctx); err != nil {
		switch {
		case errors.Is(err, ErrRoutesNotReady):
			detail = "no routes were applied (the proxy is not ready)"
		case ctx.Err() != nil:
			return rn.ctxFailure(ctx)
		default:
			rn.r.cfg.Log.Warn("the maintenance page could not be put up", "deploy", rn.deploy, "err", err.Error())
			return &failure{code: CodeMaintenanceFailed, msg: "the proxy could not show the maintenance page: " + routeErrText(err)}
		}
	}
	return rn.leave(ctx, StageMaintenance, detail)
}

// findOld looks for the previous version's running containers (a fresh list, each
// one inspected and trusted only when it is ours and carries this service and
// deploy). A Docker failure here changes nothing yet, so it simply fails the deploy.
func (rn *run) findOld(ctx context.Context) (*oldVersion, *failure) {
	ids, _, err := rn.oldContainers(ctx, rn.svc.activeDeploy)
	if err != nil {
		if ctx.Err() != nil {
			return nil, rn.ctxFailure(ctx)
		}
		return nil, &failure{code: CodeDocker, msg: "Docker could not look for the running version: " + rn.opText(err, "no answer")}
	}
	o := &oldVersion{port: rn.snap.ContainerPort, health: rn.snap.gated(), addr: map[string]string{}, extra: map[string]bool{}}
	extraAt, perr := rn.extraAddresses(ctx, rn.svc.activeDeploy)
	if perr != nil {
		return nil, rn.dbFailure(ctx, perr)
	}
	var raw string
	var ip sql.NullString
	if err := rn.r.cfg.DB.R.QueryRowContext(ctx, `SELECT ip, snapshot_json FROM deploys WHERE id = ?`, rn.svc.activeDeploy).Scan(&ip, &raw); err == nil {
		o.ip = ip.String
		if s, perr := ParseSnapshot(raw); perr == nil {
			o.port, o.health = s.ContainerPort, s.gated() // what the old container was built for
		}
	}
	for _, id := range ids {
		st, err := rn.r.cfg.Ops.ContainerInspect(ctx, id)
		rn.op(ctx, err)
		if err != nil {
			if ctx.Err() != nil {
				return nil, rn.ctxFailure(ctx)
			}
			if agentops.IsCode(err, agent.CodeNotFound) {
				continue
			}
			return nil, &failure{code: CodeDocker, msg: "Docker could not inspect the running version: " + rn.opText(err, "no answer")}
		}
		if !rn.oldOurs(st, id) || !(st.Running || st.Restarting) {
			continue
		}
		o.ids = append(o.ids, id)
		o.addr[id], o.extra[id] = st.ConfiguredIP, extraAt[st.ConfiguredIP]
		if o.ip == "" {
			o.ip = st.ConfiguredIP
		}
	}
	return o, nil
}

// extraAddresses are the addresses of the deploy's extra processes.
func (rn *run) extraAddresses(ctx context.Context, deploy int64) (map[string]bool, error) {
	rows, err := rn.r.cfg.DB.R.QueryContext(ctx, `SELECT ip FROM deploy_instances WHERE deploy_id = ? AND process <> ''`, deploy)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var ip string
		if err := rows.Scan(&ip); err != nil {
			return nil, err
		}
		out[ip] = true
	}
	return out, rows.Err()
}

// oldOurs is the trust rule for the previous version's container: owned, and its
// labels name this service and the deploy that is live.
func (rn *run) oldOurs(st agentops.ContainerState, id string) bool {
	return st.Owned && st.ID == id &&
		st.Labels[agentops.LabelService] == strconv.FormatInt(rn.svc.id, 10) &&
		st.Labels[agentops.LabelDeploy] == strconv.FormatInt(rn.svc.activeDeploy, 10)
}

// stopOldFirst is stage 4: stop (not remove) the previous containers, up to five at a time. It is
// cancellable: a cancel at any point leaves finish to start it again.
func (rn *run) stopOldFirst(ctx context.Context) *failure {
	if rn.old == nil {
		return nil // no gap (skipped by maintenance)
	}
	if f := rn.enter(ctx, StageStopOldFirst); f != nil {
		return f
	}
	if err := rn.r.cfg.Routes.portsConfirm(ctx, rn.svc.id); err != nil {
		return &failure{code: CodeStopFailed, msg: "the previous version was not stopped: a public port could not be moved away from it"}
	}
	grace := rn.snap.StopGraceS
	// The stop is NOT cancellable: a cancel in the middle of the grace would leave
	// the app SIGTERMed and dying while ServerDock believes it still runs. It runs
	// to its own bound (the grace + 15 s; 5 s at shutdown) and the cancel is read
	// right after. Known limit: a SIGTERM to ServerDock during a long stop can outrun
	// the 10 s process grace; the job is then left running, the boot pass settles it
	// and the boot resync (step 10, rule 3) starts the stopped previous container.
	bound := time.Duration(grace)*time.Second + StopExtra
	if rn.shuttingDown() {
		bound = rn.r.cfg.ShutdownCleanupBound
	}
	rn.stopSent = true // from here finish starts them again on any failure
	errs := make([]error, len(rn.old.ids))
	ctxs := make([]context.Context, len(rn.old.ids))
	inParallel(len(rn.old.ids), func(i int) {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bound)
		defer cancel()
		errs[i] = rn.r.cfg.Ops.ContainerStop(sctx, rn.old.ids[i], grace)
		ctxs[i] = context.WithoutCancel(ctx)
	})
	var failed error
	for i, err := range errs {
		rn.op(ctxs[i], err)
		if err != nil && !agentops.IsCode(err, agent.CodeNotFound) && failed == nil {
			failed = err
		}
	}
	if failed != nil {
		if ctx.Err() != nil {
			return rn.ctxFailure(ctx)
		}
		return &failure{code: CodeStopFailed, msg: "the previous version could not be stopped: " + rn.opText(failed, "Docker did not answer")}
	}
	rn.oldDown = true
	rn.trackOld(context.WithoutCancel(ctx))
	if ctx.Err() != nil { // a cancel that arrived during the stop: the stop finished, the previous version comes back
		return rn.ctxFailure(ctx)
	}
	return rn.leave(ctx, StageStopOldFirst, "the previous container is stopped and kept until the new version is live")
}

// trackOld refreshes the state map with what Docker says about the previous
// containers now (stopped after the stop, running after the restart), so the
// service's state and the routes are honest.
func (rn *run) trackOld(ctx context.Context) {
	if rn.old == nil {
		return
	}
	for _, id := range rn.old.ids {
		st, err := rn.r.cfg.Ops.ContainerInspect(ctx, id)
		rn.op(ctx, err)
		if err != nil {
			continue
		}
		if c, ok := ContainerFromInspect(st); ok && rn.oldOurs(st, id) {
			rn.r.cfg.Tracker.Track(c)
		}
	}
}

// restoreOld ends a stop-first deploy that did not commit: the maintenance page
// comes down and, if the previous container was stopped, it is started again and
// must pass its health gate before the routes go back to it. It runs from finish on
// a FRESH context bounded by health_timeout_s + 30 s (5 s at shutdown), after the
// candidate was removed. app_safe is yes when the previous version is serving
// again, no (and the service needs attention) when it is not, unknown when the
// proxy could not confirm the routes.
func (rn *run) restoreOld(f *failure) *failure {
	// The time the previous version needs, which is its own health timeout, not the new one's.
	timeoutS := rn.snap.gated().TimeoutS
	if rn.old != nil && rn.old.health.TimeoutS > 0 {
		timeoutS = rn.old.health.TimeoutS
	}
	bound := time.Duration(timeoutS)*time.Second + RestartExtra
	if rn.shuttingDown() {
		bound = rn.r.cfg.ShutdownCleanupBound
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(rn.jobCtx), bound)
	defer cancel()
	rn.trace("restore_old")
	partly := ""

	reason, unverified, deleting := "", false, false
	// Plan 0052: a stopped service was not serving before this deploy, and stays stopped.
	// A look that fails leaves it to startOldOne, which looks again for each container.
	stopped, _ := keptDown(ctx, rn.r.cfg.DB.R, rn.svc.id)
	switch {
	case stopped:
	case rn.stopSent && rn.deleteRequested():
		// A delete is queued: the service is going away, so do not wait behind a full
		// restore. The page comes down; the delete removes everything.
		deleting = true
	case rn.stopSent:
		reason, unverified, partly = rn.startOld(ctx)
		if reason != "" && ctx.Err() != nil && rn.shuttingDown() {
			// The process is stopping and the bound ran out: neither proven nor failed.
			reason, unverified = "", true
		}
	}
	routesOK := true
	if err := rn.routesBack(ctx); err != nil && !errors.Is(err, ErrRoutesNotReady) {
		routesOK = false
		rn.r.cfg.Log.Warn("the routes could not be put back after a stop-first failure", "deploy", rn.deploy, "err", err.Error())
	}
	switch {
	case stopped:
		f.appSafe = AppSafeNo
		f.msg += "; " + deployFailedStopped
	case deleting:
		f.appSafe = AppSafeNo
		rn.setAttention(AttentionPreviousDown) // honest if the delete then fails: the previous version is down
		f.msg += "; the service is being deleted, so the previous version was not started again"
	case reason != "":
		f.appSafe = AppSafeNo
		f.msg += "; the previous version did not come back: " + reason
		rn.setAttention(AttentionPreviousDown)
	case unverified:
		f.appSafe = AppSafeUnknown
		f.msg += "; the previous version was started again but ServerDock stopped before it could check it"
	case !routesOK:
		f.appSafe = AppSafeUnknown
		f.keep = true
		f.msg += "; ServerDock could not confirm that the routes are back"
	case partly != "":
		f.appSafe = AppSafeYes // a copy of the web process passed its check
		f.msg += "; " + partly
		rn.setAttention(AttentionPreviousDown)
	case rn.stopSent:
		f.appSafe = AppSafeYes
		f.msg += "; the previous version is serving again (it passed its health check)"
		rn.setAttention("")
	default:
		// Never stopped: it kept serving behind the page.
		if f.appSafe == "" || f.appSafe == AppSafeUnknown {
			f.appSafe = rn.appSafe(nil)
		}
	}
	return f
}

// leaveKept is finish's answer for a stop-first deploy whose candidate is kept: the
// previous container is NOT started (the candidate may be serving, or the commit may
// have succeeded), the override is dropped from memory (the next apply follows the
// database), and the service is flagged when the previous version is down. The
// resync (step 10) settles it.
func (rn *run) leaveKept(f *failure) *failure {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(rn.jobCtx), rn.cleanupBound())
	defer cancel()
	_ = rn.routesBack(ctx) // best effort: the override is deleted first, whatever the apply does
	f.appSafe = AppSafeUnknown
	switch {
	case rn.stopSent && f.left && !rn.oldDown:
		f.msg += "; ServerDock could not confirm that the previous version stopped, and the new version could not be removed: nothing was started"
		rn.setAttention(AttentionVersionsKept)
	case rn.stopSent && f.left:
		f.appSafe = AppSafeNo // the previous version is down, and the new one never got traffic
		f.msg += "; the previous version is stopped and was not started again: the new version could not be removed, and two versions must never run"
		rn.setAttention(AttentionVersionsKept)
	case rn.stopSent:
		f.msg += "; the previous version is stopped and was not started again: the new version is kept because ServerDock could not confirm the routes or the commit, and two versions must never run"
		rn.setAttention(AttentionVersionsKept)
	}
	return f
}

// deleteRequested: a service delete asked this job to stop.
func (rn *run) deleteRequested() bool {
	var cc jobs.CancelCause
	if errors.As(context.Cause(rn.jobCtx), &cc) && cc.Reason == jobs.ReasonDeleted {
		return true
	}
	if ch := rn.deleteChan(); ch != nil {
		select {
		case <-ch:
			return true
		default:
		}
	}
	return false
}

// setAttention sets (code) or clears ("") the service's needs_attention for this
// feature; it never overwrites another reason.
func (rn *run) setAttention(code string) {
	rn.soft("the service's attention flag", func(ctx context.Context, tx *sql.Tx) error {
		if code == "" {
			_, err := tx.ExecContext(ctx, `UPDATE services SET needs_attention = NULL WHERE id = ? AND needs_attention IN (?, ?)`, rn.svc.id, AttentionPreviousDown, AttentionVersionsKept)
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE services SET needs_attention = ? WHERE id = ? AND needs_attention IS NULL`, code, rn.svc.id)
		return err
	})
}

// startOld starts the previous containers that are down, then runs the health gate on the ones
// that started. reason is why the previous version did not come back ("" if it does serve);
// partly says which of several containers are not serving. unverified is true when ServerDock
// ran out of time because the process is stopping, with the container running: neither proven
// nor failed.
func (rn *run) startOld(ctx context.Context) (reason string, unverified bool, partly string) {
	o := rn.old
	defer func() {
		// Whatever happened, the state map shows what Docker says now.
		rn.old = o
		rn.trackOld(ctx)
	}()
	if err := rn.r.cfg.Hooks.helpersGone(ctx, rn.svc.id); err != nil {
		rn.setAttention(AttentionVersionsKept)
		return "an upgrade's helper could not be stopped: " + rn.opText(err, "no answer"), false, ""
	}
	// Side by side, within one bound; one that does not come back does not stop the others.
	whys, errs := make([]string, len(o.ids)), make([]error, len(o.ids))
	inParallel(len(o.ids), func(i int) { whys[i], errs[i] = rn.startOldOne(ctx, o.ids[i]) })
	started := *o
	started.ids, started.down = nil, map[string]string{}
	web := false
	for i, id := range o.ids {
		rn.op(ctx, errs[i])
		if whys[i] == "" {
			started.ids = append(started.ids, id)
			web = web || !o.extra[id]
			continue
		}
		if errs[i] != nil {
			whys[i] += ": " + rn.opText(errs[i], "Docker did not answer")
		}
		reason = cmp.Or(reason, whys[i])
		started.down[id] = whys[i]
	}
	if !web {
		return cmp.Or(reason, "it has no container to start"), false, ""
	}
	rn.old = &started
	if reason, unverified = rn.gateOld(ctx); reason != "" || unverified {
		return reason, unverified, ""
	}
	return "", false, rn.partlyServing(ctx, o, &started)
}

// partlyServing says how many of the previous version's containers serve, which are not
// running and why, "" when all serve.
func (rn *run) partlyServing(ctx context.Context, all, started *oldVersion) string {
	wanted, err := versionInstances(ctx, rn.r.cfg.DB.R, rn.svc.activeDeploy)
	if err != nil || len(wanted) < 2 {
		return ""
	}
	at := map[string]string{} // the container that was stopped, by address
	for _, id := range all.ids {
		at[all.addr[id]] = id
	}
	var not []string
	for _, w := range wanted {
		id, had := at[w.ip]
		why, down := started.down[id]
		switch {
		case !had:
			not = append(not, w.label()+" is not running: its container no longer exists")
		case down:
			not = append(not, w.label()+" is not running: "+agent.CleanText(why, 160))
		}
	}
	if len(not) == 0 {
		return ""
	}
	return fmt.Sprintf("%d of %d containers of the previous version are serving; %s", len(wanted)-len(not), len(wanted), strings.Join(not, "; "))
}

// startOldOne starts one previous container if it is down and says why it cannot; err is what
// Docker said, for the caller to record.
func (rn *run) startOldOne(ctx context.Context, id string) (why string, err error) {
	ops := rn.r.cfg.Ops
	if down, serr := keptDown(ctx, rn.r.cfg.DB.R, rn.svc.id); serr != nil {
		return "the service could not be read", serr
	} else if down {
		return stoppedMessage, nil // plan 0052: it stays down
	}
	st, err := ops.ContainerInspect(ctx, id)
	switch {
	case agentops.IsCode(err, agent.CodeNotFound):
		return "its container no longer exists", nil
	case err != nil:
		return "Docker did not answer", err
	case !rn.oldOurs(st, id):
		return "its container is not the one that was stopped", nil
	}
	if st.Running || st.Restarting {
		return "", nil
	}
	if err = ops.ContainerStart(ctx, id); err != nil {
		return "it could not be started", err
	}
	return "", nil
}

// gateOld is the health gate of the previous version's containers (rn.old): every
// check inspects them (fail fast on an exit, a crash loop or an OOM kill) and
// probes the app, until health.passes in a row pass or health_timeout_s runs out.
// It returns why the version is not healthy ("" if it is). With rn.old.down set, a
// container that fails is left out while a copy of the web process is left.
func (rn *run) gateOld(ctx context.Context) (reason string, unverified bool) {
	o := rn.old
	ops := rn.r.cfg.Ops
	h := o.health
	hctx, hcancel := context.WithTimeout(ctx, time.Duration(h.TimeoutS)*time.Second)
	defer hcancel()
	left := slices.Clone(o.ids)
	passes := map[string]int{}
	lastErr := ""
	// lose leaves a failed container out, and reports whether that ends the gate.
	lose := func(id, why string) bool {
		if o.down == nil {
			return true
		}
		o.down[id] = why
		left = slices.DeleteFunc(left, func(x string) bool { return x == id })
		return !slices.ContainsFunc(left, func(x string) bool { return !o.extra[x] })
	}
	for {
		ids := slices.Clone(left)
		sts, errs := make([]agentops.ContainerState, len(ids)), make([]error, len(ids))
		inParallel(len(ids), func(i int) { sts[i], errs[i] = ops.ContainerInspect(hctx, ids[i]) })
		ok := map[string]bool{}
		for i, id := range ids {
			st, err := sts[i], errs[i]
			rn.op(hctx, err)
			why := ""
			switch {
			case err != nil && hctx.Err() == nil && agentops.IsCode(err, agent.CodeNotFound):
				why = "its container disappeared"
			case err != nil:
				lastErr = "Docker did not answer the inspect"
				continue
			case st.OOMKilled:
				why = "it was killed for using too much memory"
			case st.Restarting:
				why = fmt.Sprintf("it keeps crashing (it restarted after exit code %d)", st.ExitCode)
			case !st.Running:
				why = fmt.Sprintf("it exited with code %d", st.ExitCode)
			default:
				ok[id] = true
				continue
			}
			if lose(id, why) {
				return why, false
			}
		}
		// Every container of the app is asked, not one address; an extra process only has to run.
		var ask []string
		if h.Kind != "running" {
			for _, id := range left {
				if ok[id] && !o.extra[id] {
					ask = append(ask, id)
				}
			}
		}
		res, herrs := make([]agentops.HealthResult, len(ask)), make([]error, len(ask))
		inParallel(len(ask), func(i int) {
			res[i], herrs[i] = rn.healthCall(hctx, ask[i], net.JoinHostPort(cmp.Or(o.addr[ask[i]], o.ip), strconv.Itoa(o.port)), h)
		})
		for i, id := range ask {
			good, pf := rn.judge(hctx, ctx, res[i], herrs[i], &lastErr)
			if pf != nil {
				return pf.msg, false
			}
			ok[id] = good
		}
		done := true
		for _, id := range left {
			if ok[id] {
				passes[id]++
			} else {
				passes[id] = 0
			}
			done = done && passes[id] >= h.Passes
		}
		if done {
			return "", false
		}
		t := time.NewTimer(rn.r.cfg.HealthInterval)
		select {
		case <-hctx.Done():
			t.Stop()
			if rn.shuttingDown() {
				return "", true
			}
			msg := fmt.Sprintf("it was not healthy within %d seconds", h.TimeoutS)
			if lastErr != "" {
				msg += " (" + lastErr + ")"
			}
			msg = agent.CleanText(msg, 300)
			var late []string
			web := false
			for _, id := range left {
				if passes[id] >= h.Passes {
					web = web || !o.extra[id]
				} else {
					late = append(late, id)
				}
			}
			if o.down == nil || !web {
				if o.down != nil { // which ones, for a caller that names them
					for _, id := range late {
						o.down[id] = msg
					}
				}
				return msg, false
			}
			for _, id := range late {
				lose(id, msg)
			}
			return "", false
		case <-t.C:
		}
	}
}

// versionsKept reports whether the service is flagged versions_kept right now (a
// failed stop-first deploy left its candidate running beside the stopped previous
// version). It is read at RUN time under the service lock, because the flag is set
// by a job that may have run after this one was queued. It fails closed: a database
// error is an error, never "not flagged" (the caller refuses to go on).
func (rn *run) versionsKept(ctx context.Context) (bool, error) {
	return serviceVersionsKept(ctx, rn.r.cfg.DB.R, rn.svc.id)
}

func serviceVersionsKept(ctx context.Context, q rowQuerier, service int64) (bool, error) {
	var attention sql.NullString
	if err := q.QueryRowContext(ctx, `SELECT needs_attention FROM services WHERE id = ?`, service).Scan(&attention); err != nil {
		return false, err
	}
	return attention.Valid && attention.String == AttentionVersionsKept, nil
}
