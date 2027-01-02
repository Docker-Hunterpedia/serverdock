package deploy

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/autoupdate"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The unattended path (plan 0021 D7, D9, ADR 0024): the daily task that queues the
// autoupdate system job, and autoupdate.run, which the job invokes as the system. It
// handles the services that are due one after another, stops at the first update it
// queues (one auto-update is in flight at a time), and never queues itself at or before
// now, so it cannot loop.

// AutoUpdateReason is the written reason autoupdate.run may run unattended
// (docs/security-unattended.md, "Unattended destructive actions").
const AutoUpdateReason = "auto-update: back up and queue the update a human-approved policy allows for one service (never a major version)"

// MaxProjectBackups is how many databases of an app's project are backed up before its
// update (plan 0021 D6).
const MaxProjectBackups = 5

// AutoUpdateBackups takes the backup before an update: *backup.Runner.
type AutoUpdateBackups interface {
	PreUpdate(ctx context.Context, service int64) (int64, error)
}

// SystemQueue queues the autoupdate job: *jobs.Scheduler.
type SystemQueue interface {
	EnqueueSystem(ctx context.Context, kind string, runAfter time.Time) (int64, bool, error)
}

// AutoUpdateRunOut is the output of autoupdate.run.
type AutoUpdateRunOut struct {
	Services []AutoUpdateAttemptOut `json:"services" doc:"what the run did for each service it looked at"`
	NextRun  string                 `json:"next_run,omitempty" doc:"when the job runs again"`
}

// AutoUpdateAttemptOut is one service's attempt.
type AutoUpdateAttemptOut struct {
	Service string   `json:"service"`
	From    string   `json:"from,omitempty"`
	To      string   `json:"to,omitempty"`
	Digest  string   `json:"digest,omitempty"`
	Base    string   `json:"base,omitempty"`
	Outcome string   `json:"outcome" doc:"running (the deploy was queued), skipped, held, paused or off"`
	Detail  string   `json:"detail,omitempty"`
	Backups []string `json:"backups,omitempty"`
}

// Fixed texts of an attempt (alerts and the policy's last result).
const (
	detailManual     = "a deploy or other job of this service was queued or running"
	detailBaseMoved  = "the service was deployed since the check"
	detailRemoval    = "a cleanup or another removal was running"
	detailNoApprover = "the admin who turned on auto-update can no longer approve it; turn it on again"
)

func tagOfRef(ref string) string {
	if r, err := policy.ParseRef(ref); err == nil && r.Tag != "" {
		return r.Tag
	}
	return ref
}

func shortDigest(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		return d[:12]
	}
	return d
}

// registerAutoUpdateRun registers autoupdate.run.
func (h *Housekeeping) registerAutoUpdateRun(r *actions.Registry) {
	actions.Register(r, actions.Def[actions.None, AutoUpdateRunOut]{
		Name: "autoupdate.run", Summary: "System only (the autoupdate job): for each service whose auto-update policy has an update that is due and whose window is open, check the policy still holds, take the backups, and queue the update as the system (never a major version). Queues itself again for the next due time, never at or before now.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true, System: AutoUpdateReason,
		Target: func(actions.None) string { return "auto-update" },
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (AutoUpdateRunOut, error) {
			return h.autoUpdateRun(ctx)
		},
	})
}

// ---- the daily task and the re-queue rule ----

// nextAutoUpdate is the earliest due time over the services whose update may be
// applied, and how many are due at or before now.
func (h *Housekeeping) nextAutoUpdate(ctx context.Context) (next time.Time, dueNow int, err error) {
	rows, err := h.DB.R.QueryContext(ctx, `SELECT `+autoupdate.Cols+` FROM auto_update_policies WHERE enabled = 1`)
	if err != nil {
		return time.Time{}, 0, err
	}
	defer rows.Close()
	now := h.now()
	for rows.Next() {
		p, err := autoupdate.Scan(rows)
		if err != nil {
			return time.Time{}, 0, err
		}
		due, ok := p.Due(now)
		if !ok {
			continue
		}
		if !due.After(now) {
			dueNow++
		}
		if next.IsZero() || due.Before(next) {
			next = due
		}
	}
	return next, dueNow, rows.Err()
}

// AutoUpdateTask runs right after UpdatesTask in the daily run: it queues the autoupdate
// job at the earliest time an update may start. It starts nothing itself.
func (h *Housekeeping) AutoUpdateTask(ctx context.Context) (string, error) {
	// A marker that says running while its deploy has ended would block every policy
	// (one update at a time): settle those first.
	if _, err := SettleAutoUpdateMarkers(ctx, h.DB, h.now()); err != nil {
		return "auto-update could not be planned", err
	}
	next, _, err := h.nextAutoUpdate(ctx)
	if err != nil {
		h.note(ctx, "auto-update could not be planned", false)
		return "auto-update could not be planned", err
	}
	if next.IsZero() {
		return "No automatic update is due.", nil
	}
	if h.Sched == nil {
		return "Automatic updates cannot be queued here.", housekeeping.ErrSkipped
	}
	if _, _, err := h.Sched.EnqueueSystem(ctx, jobs.KindAutoUpdate, next); err != nil {
		return "auto-update could not be queued", err
	}
	msg := "An automatic update is due " + next.UTC().Format("2006-01-02 15:04 UTC") + "."
	h.note(ctx, strings.TrimSuffix(msg, "."), true)
	return msg, nil
}

// requeueAutoUpdate queues the job at the earliest due time. A time at or before now is
// queued only when allowNow (a deploy just ended and a service is due and open); the run
// itself passes false, so it never queues at or before now.
func (h *Housekeeping) requeueAutoUpdate(ctx context.Context, allowNow bool) (time.Time, bool) {
	if h.Sched == nil {
		return time.Time{}, false
	}
	next, _, err := h.nextAutoUpdate(ctx)
	if err != nil || next.IsZero() {
		return time.Time{}, false
	}
	if !allowNow && !next.After(h.now()) {
		return time.Time{}, false
	}
	if _, _, err := h.Sched.EnqueueSystem(ctx, jobs.KindAutoUpdate, next); err != nil {
		h.log().Warn("housekeeping: the automatic update could not be queued", "err", agent.CleanText(err.Error(), 120))
		return time.Time{}, false
	}
	return next, true
}

// AfterAutoUpdate queues the next automatic update once one has ended: at the earliest due
// time, which may be now (a service that is due and open waits only for this deploy).
// It is the one place the job is queued at or before now, and it runs only at the end of
// a deploy, so it cannot loop.
func (h *Housekeeping) AfterAutoUpdate(ctx context.Context) { h.requeueAutoUpdate(ctx, true) }

// ---- autoupdate.run ----

type auService struct {
	id           int64
	project      int64
	ref          string
	imageRef     string
	activeDeploy int64
	activeDigest string
	liveRef      string
}

func (h *Housekeeping) auService(ctx context.Context, q queryer, id int64) (auService, error) {
	var s auService
	var snap sql.NullString
	err := q.QueryRowContext(ctx, `SELECT s.id, s.project_id, p.name || '/' || s.name, s.image_ref, COALESCE(s.active_deploy_id, 0),
		COALESCE(d.repo_digest, ''), json_extract(d.snapshot_json, '$.image_ref')
		FROM services s JOIN projects p ON p.id = s.project_id LEFT JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, id).
		Scan(&s.id, &s.project, &s.ref, &s.imageRef, &s.activeDeploy, &s.activeDigest, &snap)
	if i := strings.LastIndex(s.activeDigest, "@"); i >= 0 {
		s.activeDigest = s.activeDigest[i+1:]
	}
	s.liveRef = snap.String
	if s.liveRef == "" {
		s.liveRef = s.imageRef
	}
	return s, err
}

func (h *Housekeeping) autoUpdateRun(ctx context.Context) (AutoUpdateRunOut, error) {
	out := AutoUpdateRunOut{Services: []AutoUpdateAttemptOut{}}
	// One auto-update in flight at a time, on the whole server (D9 step 1).
	flying, err := h.settleOrFindRunning(ctx)
	if err != nil {
		return out, err
	}
	if flying {
		return out, nil // the outcome recorder queues the next one when that deploy ends
	}
	// A service is looked at once per run, whatever happens to its result: a write that
	// failed, or a clock that stepped back, cannot make this loop spin on one service.
	seen := map[int64]bool{}
	for {
		p, err := h.pickDue(ctx, seen)
		if err != nil {
			return out, err
		}
		if p == nil {
			break
		}
		seen[p.ServiceID] = true
		a, queued := h.attempt(ctx, p)
		out.Services = append(out.Services, a)
		if queued {
			break // one update at a time: the recorder re-queues when it ends
		}
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
	}
	if next, ok := h.requeueAutoUpdate(ctx, false); ok {
		out.NextRun = next.UTC().Format(time.RFC3339)
	}
	return out, nil
}

// pickDue is the first policy whose update is due now (the window is open), ordered by
// due time then service id; nil when there is none.
func (h *Housekeeping) pickDue(ctx context.Context, seen map[int64]bool) (*autoupdate.Policy, error) {
	rows, err := h.DB.R.QueryContext(ctx, `SELECT `+autoupdate.Cols+` FROM auto_update_policies WHERE enabled = 1 ORDER BY service_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := h.now()
	type due struct {
		p  autoupdate.Policy
		at time.Time
	}
	var list []due
	for rows.Next() {
		p, err := autoupdate.Scan(rows)
		if err != nil {
			return nil, err
		}
		if at, ok := p.Due(now); ok && !at.After(now) && !seen[p.ServiceID] {
			list = append(list, due{p, at})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].at.Before(list[j].at) })
	p := list[0].p
	return &p, nil
}

// recordLast writes the result of an attempt that queued no deploy (compare-and-swap on a
// marker that is not running, so a running update is never overwritten).
func (h *Housekeeping) recordLast(ctx context.Context, service int64, outcome, from, to, detail string) {
	now := h.now().Unix()
	err := h.DB.WriteTx(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE auto_update_policies SET last_at = MAX(?, COALESCE(candidate_checked_at, 0)), last_from = ?, last_to = ?, last_outcome = ?, last_detail = ?, last_deploy_id = NULL
			WHERE service_id = ? AND (last_outcome IS NULL OR last_outcome <> 'running')`, now, from, to, outcome, autoupdate.Clip(detail, 512), service)
		return err
	})
	if err != nil {
		h.log().Warn("housekeeping: an auto-update result was not recorded", "service", service)
	}
}

func (h *Housekeeping) pausePolicy(ctx context.Context, p *autoupdate.Policy, reason string) {
	err := h.DB.WriteTx(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
		return autoupdate.Pause(ctx, tx, p.ServiceID, reason, h.now())
	})
	if err != nil {
		h.log().Warn("housekeeping: a policy could not be paused", "service", p.ServiceID)
	}
}

func (h *Housekeeping) loud(kind string, svc auService, key, title, detail string) {
	h.AutoUpdate.Alert(autoupdate.Notice{Kind: kind, Key: key, Service: svc.id, Title: title, Detail: detail, Loud: true})
}

// attempt handles one due service. queued is true when it queued the update's deploy.
func (h *Housekeeping) attempt(ctx context.Context, p *autoupdate.Policy) (a AutoUpdateAttemptOut, queued bool) {
	ctx = context.WithoutCancel(ctx)
	svc, err := h.auService(ctx, h.DB.R, p.ServiceID)
	if err != nil {
		a.Outcome, a.Detail = autoupdate.OutcomeSkipped, "the service could not be read"
		h.recordLast(ctx, p.ServiceID, autoupdate.OutcomeSkipped, "", p.CandidateRef, a.Detail)
		return a, false
	}
	a.Service, a.From, a.To = svc.ref, tagOfRef(svc.liveRef), tagOfRef(p.CandidateRef)
	a.Digest, a.Base = shortDigest(p.CandidateDigest), shortDigest(p.CandidateBaseDigest)
	done := func(outcome, detail string) (AutoUpdateAttemptOut, bool) {
		a.Outcome, a.Detail = outcome, detail
		h.AutoUpdate.AuditSystem(ctx, "autoupdate.attempt", svc.ref, "mutate", map[string]any{
			"from": a.From, "to": a.To, "digest": a.Digest, "base": a.Base, "outcome": outcome, "detail": detail, "backups": a.Backups,
			"policy_set_by": p.SetByKind + ":" + p.SetByID, "policy_set_at": p.SetAt})
		return a, outcome == autoupdate.OutcomeRunning
	}

	// D9 step 3: the approver and the repository.
	if !h.approverIsAdmin(ctx, p) {
		h.pausePolicy(ctx, p, detailNoApprover)
		h.recordLast(ctx, p.ServiceID, autoupdate.OutcomeSkipped, a.From, a.To, detailNoApprover)
		h.loud(autoupdate.AlertKind, svc, fmt.Sprintf("%s:%d:approver", autoupdate.AlertKind, svc.id), "Auto-update paused: "+svc.ref,
			"Auto-update for "+svc.ref+" is paused: "+detailNoApprover+".")
		return done("paused", detailNoApprover)
	}
	if !autoupdate.SameRepo(p.ApprovedRepo, svc.imageRef) {
		reason := h.turnOffRepoChanged(ctx, p, svc)
		return done("off", reason)
	}
	f, err := loadAutoFacts(ctx, h.DB.R)
	if err == nil {
		f.target = true // a gone target skips the update at the backup step; it does not pause
		if why, _, _ := f.why(svc.id, svc.imageRef); why != "" {
			reason := "the service changed: " + why
			h.pausePolicy(ctx, p, reason)
			h.recordLast(ctx, p.ServiceID, autoupdate.OutcomeSkipped, a.From, a.To, reason)
			h.loud(autoupdate.AlertKind, svc, fmt.Sprintf("%s:%d:changed", autoupdate.AlertKind, svc.id), "Auto-update paused: "+svc.ref, "Auto-update for "+svc.ref+" is paused. "+reason)
			return done("paused", reason)
		}
	}
	skipped := func(detail string) (AutoUpdateAttemptOut, bool) {
		h.recordLast(ctx, p.ServiceID, autoupdate.OutcomeSkipped, a.From, a.To, detail)
		return done(autoupdate.OutcomeSkipped, detail)
	}
	// D9 step 4: respect manual work.
	var busy int
	if err := h.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE lock_key = ? AND state IN ('queued', 'running')`, jobs.LockKey(svc.id)).Scan(&busy); err != nil || busy > 0 {
		return skipped(detailManual)
	}
	// An app that may not run is not backed up for an update that cannot be queued: a stopped
	// database's backup fails loudly. The queueing transaction asks again.
	if err := mayRunUnattended(ctx, h.DB.R, h.Hooks, svc.id, 0); err != nil {
		return skipped(refusal(err))
	}
	// Plan 0074: the same for a locked one. The policy stays on and nothing counts as a failure.
	var locked *jobs.LockedError
	switch err := jobs.RefuseLocked(ctx, h.DB.R, svc.id, jobs.KindAutoUpdateDeploy, false); {
	case errors.As(err, &locked):
		return skipped(jobs.LockedMessage)
	case err != nil:
		return skipped("whether the service is locked could not be read")
	}
	// D9 step 5: the base must be unchanged.
	if svc.activeDeploy != p.CandidateBaseDeploy || (p.CandidateBaseDigest != "" && svc.activeDigest != p.CandidateBaseDigest) {
		return skipped(detailBaseMoved)
	}
	// D9 step 6: re-resolve the candidate tag.
	digest, err := h.resolveDigest(ctx, p.CandidateRef)
	if err != nil {
		return skipped("the registry did not answer when the update was about to start: " + h.cleanErr(err))
	}
	if digest != p.CandidateDigest {
		detail := "the tag " + a.To + " now points at another image than when it was found; ServerDock waits for it to settle"
		h.resetCandidate(ctx, p.ServiceID)
		h.recordLast(ctx, p.ServiceID, autoupdate.OutcomeHeld, a.From, a.To, detail)
		h.AutoUpdate.Alert(autoupdate.Notice{Kind: autoupdate.AlertKind, Key: fmt.Sprintf("%s:%d:held:%s", autoupdate.AlertKind, svc.id, shortDigest(digest)),
			Service: svc.id, Title: "Auto-update held: " + svc.ref, Detail: "The tag " + a.To + " of " + svc.ref + " changed while it was waiting to be applied, so ServerDock is waiting for it to settle.", Loud: false})
		return done(autoupdate.OutcomeHeld, detail)
	}
	// D9 step 7: backups.
	notes, berr := h.backupsBefore(ctx, svc)
	a.Backups = notes
	if berr != nil {
		detail := berr.Error()
		h.recordLast(ctx, p.ServiceID, autoupdate.OutcomeSkipped, a.From, a.To, detail)
		h.loud(autoupdate.AlertKind, svc, fmt.Sprintf("%s:%d:backup", autoupdate.AlertKind, svc.id), "Auto-update skipped: "+svc.ref,
			"The update of "+svc.ref+" to "+a.To+" was skipped because "+detail+". Nothing was changed.")
		return done(autoupdate.OutcomeSkipped, detail)
	}
	// D9 step 8: queue the deploy (D10) while holding the removal slot (plan 0022). The slot
	// is held across the enqueue only: a removal that starts afterwards sees the queued
	// deploy through the busy rule (no removal while a deploy is queued or running), and
	// one that runs now makes this update skip instead of wait.
	unlock, lerr := h.LockRemovals(ctx, false)
	if lerr != nil {
		return skipped(detailRemoval)
	}
	defer unlock()
	deployNumber, qerr := h.queueAutoUpdateDeploy(ctx, p, svc)
	switch {
	case qerr == nil:
		_ = deployNumber
		return done(autoupdate.OutcomeRunning, "the update was queued")
	case errors.Is(qerr, errAutoUpdateSkip):
		return skipped(strings.TrimPrefix(qerr.Error(), "skipped: "))
	default:
		return skipped("the update could not be queued: " + agent.CleanText(qerr.Error(), 160))
	}
}

var errAutoUpdateSkip = errors.New("skipped")

// approverIsAdmin: the user who turned the policy on still exists and is an admin.
func (h *Housekeeping) approverIsAdmin(ctx context.Context, p *autoupdate.Policy) bool {
	return autoupdateApprover(ctx, h.DB.R, p)
}

// turnOffRepoChanged turns the policy off because the service's image repository is not
// the one the admin approved, with a loud alert (D2).
func (h *Housekeeping) turnOffRepoChanged(ctx context.Context, p *autoupdate.Policy, svc auService) string {
	now, _ := autoupdate.NormaliseRepo(svc.imageRef)
	reason := fmt.Sprintf("the image repository changed from %s to %s since auto-update was turned on; turn it on again to approve the new repository", p.ApprovedRepo, agent.CleanText(now, 120))
	err := h.DB.WriteTx(ctx, func(tx *sql.Tx) error { return autoupdate.TurnOff(ctx, tx, p.ServiceID, reason) })
	if err != nil {
		h.log().Warn("housekeeping: a policy could not be turned off", "service", p.ServiceID)
	}
	h.loud(autoupdate.AlertKind, svc, fmt.Sprintf("%s:%d:repo", autoupdate.AlertKind, svc.id), "Auto-update turned off: "+svc.ref, "Auto-update for "+svc.ref+" was turned off: "+reason+".")
	h.AutoUpdate.AuditSystem(ctx, "autoupdate.outcome", svc.ref, "mutate", map[string]any{"outcome": "off", "reason": reason})
	return reason
}

// resolveDigest asks the registry for the digest a reference points at now.
func (h *Housekeeping) resolveDigest(ctx context.Context, ref string) (string, error) {
	if h.Ops == nil {
		return "", errors.New("the local agent is not available")
	}
	auth := ""
	if h.Registries != nil {
		a, _, err := h.Registries.ForPull(ctx, ref)
		if err != nil {
			return "", err
		}
		auth = a
	}
	cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return h.Ops.ImageDistribution(cctx, ref, auth)
}

// resetCandidate drops the stored candidate (it is found again by the next check).
func (h *Housekeeping) resetCandidate(ctx context.Context, service int64) {
	_ = h.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE auto_update_policies SET candidate_ref = NULL, candidate_digest = NULL, candidate_base_deploy_id = NULL,
			candidate_base_digest = NULL, candidate_seen_at = NULL WHERE service_id = ?`, service)
		return err
	})
}

// backupsBefore takes the backups an update needs (D6). A database service is backed up
// itself and needs a target; an app has its project's databases backed up (at most five,
// ordered by name) when a target exists, and the lines name any that were left out. It
// returns the lines for the audit row, and an error whose text completes "skipped
// because ...".
func (h *Housekeeping) backupsBefore(ctx context.Context, svc auService) ([]string, error) {
	f, err := loadAutoFacts(ctx, h.DB.R)
	if err != nil {
		return nil, errors.New("the backup target could not be read")
	}
	var targets []auService
	var notes []string
	if f.database[svc.id] {
		if !f.target {
			return nil, errors.New("the backup target is gone (a database is backed up before every automatic update)")
		}
		targets = []auService{svc}
	} else {
		rows, err := h.DB.R.QueryContext(ctx, `SELECT s.id FROM services s JOIN databases x ON x.service_id = s.id WHERE s.project_id = ? AND s.id <> ? ORDER BY s.name`, svc.project, svc.id)
		if err != nil {
			return nil, errors.New("the project's databases could not be listed")
		}
		var ids []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err == nil {
				ids = append(ids, id)
			}
		}
		rows.Close()
		if len(ids) == 0 {
			return nil, nil
		}
		if !f.target {
			return []string{"no backup was taken (no backup target)"}, nil
		}
		for i, id := range ids {
			t, err := h.auService(ctx, h.DB.R, id)
			if err != nil {
				continue
			}
			if i >= MaxProjectBackups {
				notes = append(notes, "not backed up (limit of "+fmt.Sprint(MaxProjectBackups)+"): "+t.ref)
				continue
			}
			targets = append(targets, t)
		}
	}
	if h.Backups == nil {
		return nil, errors.New("backups are not available on this server")
	}
	for _, t := range targets {
		if _, err := h.Backups.PreUpdate(ctx, t.id); err != nil {
			return notes, fmt.Errorf("the backup of %s failed (%s)", t.ref, agent.CleanText(err.Error(), 120))
		}
		notes = append(notes, "backed up "+t.ref)
	}
	return notes, nil
}

// settleOrFindRunning is D9 step 1: a policy whose marker says running has a deploy in
// flight (true: end without queuing anything, the outcome recorder queues the next one
// when that deploy ends), or one that already ended without a result (settled here
// first, so it cannot block the others).
func (h *Housekeeping) settleOrFindRunning(ctx context.Context) (bool, error) {
	if _, err := SettleAutoUpdateMarkers(ctx, h.DB, h.now()); err != nil {
		return false, err
	}
	var n int
	if err := h.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM auto_update_policies WHERE last_outcome = 'running'`).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// AutoUpdateQueue queues the update's deploy as the system: *jobs.Scheduler.
type AutoUpdateQueue interface {
	EnqueueAutoUpdateDeploy(ctx context.Context, n jobs.NewAutoUpdateDeploy) (jobs.Enqueued, error)
}

// queueAutoUpdateDeploy is D9 step 8: the one place the system queues a deploy. The
// snapshot is the service's own settings with the candidate's tag as the image and its
// digest as the pin; the guards are checked again in the enqueue's transaction.
func (h *Housekeeping) queueAutoUpdateDeploy(ctx context.Context, p *autoupdate.Policy, svc auService) (int, error) {
	if h.Queue == nil {
		return 0, errors.New("deploys are not available on this server")
	}
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: h.DB}}
	cur, err := d.load(ctx, h.DB.R, svc.ref)
	if err != nil {
		return 0, err
	}
	f, err := loadFrozen(ctx, h.DB.R, cur.id)
	if err != nil {
		return 0, err
	}
	if err := f.refuseLost(); err != nil {
		return 0, err
	}
	target, err := imageWithTag(cur.imageRef, p.CandidateRef)
	if err != nil {
		return 0, err
	}
	snap := d.snapshotOf(cur, target, f)
	if err := h.settingsMatchLive(ctx, snap, svc); err != nil {
		return 0, err
	}
	snap.PinDigest, snap.FromRef = p.CandidateDigest, cur.imageRef
	if err := snap.Validate(); err != nil {
		return 0, fmt.Errorf("the update's settings are not valid: %w", err)
	}
	raw, err := snap.Marshal()
	if err != nil {
		return 0, err
	}
	now := h.now()
	out, err := h.Queue.EnqueueAutoUpdateDeploy(ctx, jobs.NewAutoUpdateDeploy{
		ServiceID: cur.id, Snapshot: raw, Settings: snap.Settings(),
		InTx: func(ctx context.Context, tx *sql.Tx) error {
			// Plan 0052: an update never starts a stopped service; the policy is left as it is.
			if stopped, err := loadStop(ctx, tx, cur.id); err != nil {
				return err
			} else if stopped.stopped {
				return fmt.Errorf("%w: %s", errAutoUpdateSkip, stoppedUnattended)
			}
			if err := mayRunUnattended(ctx, tx, h.Hooks, cur.id, 0); err != nil {
				return err
			}
			if err := queueCheck(ctx, tx, h.Hooks, cur.id, snap, actions.Actor{}); err != nil {
				return err
			}
			if _, err := checkFrozen(ctx, tx, cur.id, f, true); err != nil {
				return err
			}
			var image string
			var active sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT image_ref, active_deploy_id FROM services WHERE id = ?`, cur.id).Scan(&image, &active); err != nil {
				return err
			}
			if image != cur.imageRef || active.Int64 != p.CandidateBaseDeploy {
				return fmt.Errorf("%w: %s", errAutoUpdateSkip, detailBaseMoved)
			}
			// The policy as it is at this instant: on, not paused, not running, the same
			// candidate and the same approved repository.
			// The refusals of D2 again, in this transaction; facts that cannot be read refuse.
			facts, err := loadAutoFacts(ctx, tx)
			if err != nil {
				return fmt.Errorf("%w: the service could not be checked", errAutoUpdateSkip)
			}
			facts.target = true // a gone backup target is the backup step's skip
			if w, _, _ := facts.why(cur.id, cur.imageRef); w != "" {
				return fmt.Errorf("%w: the service changed: %s", errAutoUpdateSkip, w)
			}
			now2, err := autoupdate.Load(ctx, tx, cur.id)
			if err != nil || now2 == nil || !now2.Enabled || now2.Paused() || now2.Running() || now2.CandidateDigest != p.CandidateDigest ||
				now2.CandidateRef != p.CandidateRef || !autoupdate.SameRepo(now2.ApprovedRepo, cur.imageRef) {
				return fmt.Errorf("%w: the policy changed while the update was being queued", errAutoUpdateSkip)
			}
			return nil
		},
		After: func(ctx context.Context, tx *sql.Tx, e jobs.Enqueued) error {
			_, err := tx.ExecContext(ctx, `UPDATE auto_update_policies SET last_outcome = 'running', last_at = ?, last_from = ?, last_to = ?, last_detail = ?, last_deploy_id = ?
				WHERE service_id = ?`, now.Unix(), tagOfRef(cur.imageRef), tagOfRef(p.CandidateRef), "the update was queued", e.DeployID, cur.id)
			return err
		},
	})
	var locked *jobs.LockedError
	switch {
	case errors.As(err, &locked): // locked since the look above
		return 0, fmt.Errorf("%w: %s", errAutoUpdateSkip, jobs.LockedMessage)
	case errors.Is(err, jobs.ErrServiceBusy):
		return 0, fmt.Errorf("%w: %s", errAutoUpdateSkip, detailManual)
	case errors.Is(err, jobs.ErrServiceDeleting):
		return 0, fmt.Errorf("%w: the service is being deleted", errAutoUpdateSkip)
	case errors.Is(err, jobs.ErrHeld):
		return 0, fmt.Errorf("%w: the app belongs to an adoption", errAutoUpdateSkip)
	case err != nil:
		return 0, err
	}
	return out.Number, nil
}

// imageWithTag is the service's image reference with the candidate's tag in place of
// its own (same registry and repository, so the approved repository never changes).
func imageWithTag(current, candidate string) (string, error) {
	cur, err := policy.ParseRef(current)
	if err != nil {
		return "", err
	}
	can, err := policy.ParseRef(candidate)
	if err != nil || can.Tag == "" || !policy.SameRepository(current, candidate) {
		return "", errors.New("the candidate is not a tag of the service's repository")
	}
	_ = cur
	return candidate, nil
}

// detailSettings is why an update waits while saved settings have not been deployed.
const detailSettings = "settings changed since the last deploy; deploy them first"

// settingsMatchLive refuses (skips) the update while the service's saved settings (port,
// health, strategy, variables, mounts, limits, command) differ from what the live deploy
// runs: an unattended update must not also roll out a change a person saved and has not
// deployed yet. Only the image fields may differ.
func (h *Housekeeping) settingsMatchLive(ctx context.Context, next Snapshot, svc auService) error {
	var raw sql.NullString
	if err := h.DB.R.QueryRowContext(ctx, `SELECT d.snapshot_json FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, svc.id).Scan(&raw); err != nil || !raw.Valid {
		return fmt.Errorf("%w: the live deploy's settings could not be read", errAutoUpdateSkip)
	}
	live, err := ParseSnapshot(raw.String)
	if err != nil {
		return fmt.Errorf("%w: the live deploy's settings could not be read", errAutoUpdateSkip)
	}
	if !sameSettings(live, next) {
		return fmt.Errorf("%w: %s", errAutoUpdateSkip, detailSettings)
	}
	return nil
}

// sameSettings says whether two snapshots differ in nothing but the image and in what a move
// sets on a deploy by itself (its own id, and no commands).
func sameSettings(a, b Snapshot) bool {
	for _, s := range []*Snapshot{&a, &b} {
		s.V, s.ImageRef, s.ImageID, s.RepoDigest, s.Commit, s.PinDigest, s.FromRef = 0, "", "", "", "", "", ""
		s.MajorOK = false         // a template's update must not stop automatic updates for good
		s.Move, s.Switch = 0, nil // Switch: the volume was switched by that deploy
		s.withoutCommands()
	}
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

// notDeployed says whether the service has saved settings that its live version does not run
// with. An app without a live version has none.
func notDeployed(ctx context.Context, d *svcDeps, q moveQuerier, r svcRow) (bool, error) {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT d.snapshot_json FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, r.id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	live, err := ParseSnapshot(raw)
	if err != nil {
		return false, err
	}
	f, err := loadFrozen(ctx, q, r.id)
	if err != nil {
		return false, err
	}
	want := d.snapshotOf(r, r.imageRef, f)
	if live.ConfigFileID != 0 {
		// The version's serverdock.toml is laid over the settings, as a redeploy does it.
		want.ImageID, want.ConfigFileID = live.ImageID, live.ConfigFileID
		if err := d.again(ctx, r, &want, f, false); err != nil {
			return false, err
		}
	}
	return !sameSettings(live, want), nil
}
