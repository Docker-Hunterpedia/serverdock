package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/autoupdate"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// The runner's side of an automatic update (plan 0021 D10, D11, ADR 0024): the system
// branch of Run, the run-time guards, and the recorder of the outcome. A deploy of kind
// auto_update is the only deploy the system actor runs.

// AutoUpdateRunReason is the written reason jobs.run_auto_update may run unattended
// (docs/security-unattended.md, "Unattended destructive actions").
const AutoUpdateRunReason = "auto-update: run the deploy a human-approved policy queued, after checking the policy, its approver and its repository again"

// runSystemDeploy runs a deploy job the system queued. Nothing is rebuilt from the
// job's blob (ActorFromJob refuses the system kind): the job's columns, its fixed blob
// and the deploy's kind must all say "automatic update", or the job does not run.
func (r *Runner) runSystemDeploy(ctx context.Context, j jobs.Job) error {
	reqID := jobs.RequestID(j.ID, j.Attempt)
	in, _ := json.Marshal(RunDeployIn{Job: j.ID})
	var kind, actor string
	err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT kind, actor_kind FROM deploys WHERE job_id = ?`, j.ID).Scan(&kind, &actor)
	if j.Kind != jobs.KindDeploy || j.Actor.ID != "system" || j.Actor.Blob != jobs.SystemActorBlob || err != nil || kind != jobs.KindAutoUpdateDeploy || actor != "system" {
		r.cfg.Log.Warn("a system job that is not an automatic update does not run", "job", j.ID, "kind", j.Kind)
		if aerr := r.cfg.Inv.RecordDenied(ctx, actions.Actor{}, "jobs.run_auto_update", in, "the job is not an automatic update", reqID); aerr != nil {
			r.cfg.Log.Error("the refusal could not be audited", "job", j.ID, "err", aerr.Error())
		}
		return fmt.Errorf("%w: the system may run only automatic updates", actions.ErrDenied)
	}
	_, err = r.cfg.Inv.Invoke(ctx, "jobs.run_auto_update", in, actions.Options{RequestID: reqID})
	return err
}

type auDeploy struct {
	id, service int64
	snap        Snapshot
}

func (r *Runner) loadAutoDeploy(ctx context.Context, job int64) (auDeploy, error) {
	var d auDeploy
	var raw string
	err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT id, service_id, snapshot_json FROM deploys WHERE job_id = ? AND kind = 'auto_update'`, job).Scan(&d.id, &d.service, &raw)
	if err != nil {
		return d, errors.New("the deploy could not be read")
	}
	if err := json.Unmarshal([]byte(raw), &d.snap); err != nil {
		return d, errors.New("the deploy's settings could not be read")
	}
	return d, nil
}

// runAutoUpdate is jobs.run_auto_update: the guards that must hold at run time (plan 0021
// D10), then the ordinary deploy. A policy that was turned off ends the deploy cancelled;
// any other guard that fails pauses the policy with a loud alert, ends the marker and
// denies the job, so nothing is changed.
func (r *Runner) runAutoUpdate(ctx context.Context, c actions.Call, job int64) (RunDeployOut, error) {
	d, err := r.loadAutoDeploy(ctx, job)
	if err != nil {
		return RunDeployOut{}, err
	}
	p, err := autoupdate.Load(ctx, r.cfg.DB.R, d.service)
	var image string
	if err == nil {
		err = r.cfg.DB.R.QueryRowContext(ctx, `SELECT image_ref FROM services WHERE id = ?`, d.service).Scan(&image)
	}
	var why string
	pause := true
	switch {
	case err != nil || p == nil:
		why, pause = "the policy could not be read", false
	case !p.Enabled:
		return r.cancelAutoUpdate(ctx, d)
	case p.Paused():
		why, pause = "auto-update was paused", false
	case p.LastDeploy != d.id || p.LastOutcome != autoupdate.OutcomeRunning:
		why, pause = "this update is no longer the one the policy is running", false
	case !autoupdateApprover(ctx, r.cfg.DB.R, p):
		why = detailNoApprover
	case !autoupdate.SameRepo(p.ApprovedRepo, image) || image != d.snap.FromRef:
		why = "the service's image changed after the update was queued"
	case p.CandidateDigest != d.snap.PinDigest || (p.SkipDigest != "" && p.SkipDigest == d.snap.PinDigest):
		why = "the policy no longer allows this version"
	case p.Window != nil && !p.Window.Open(r.cfg.Now()):
		why = "the update window closed before the update started"
	default:
		// The facts are read again; one that cannot be read refuses the update. A gone backup
		// target is the backup step's skip, not a reason to pause here.
		f, ferr := loadAutoFacts(ctx, r.cfg.DB.R)
		if ferr != nil {
			why = "the service could not be checked"
		} else {
			f.target = true
			if w, _, _ := f.why(d.service, image); w != "" {
				why = "the service changed: " + w
			}
		}
	}
	if why != "" {
		if pause {
			_ = r.cfg.DB.WriteTx(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
				return autoupdate.Pause(ctx, tx, d.service, why, r.cfg.Now())
			})
			if r.cfg.AutoUpdate != nil {
				r.cfg.AutoUpdate.Alert(autoupdate.Notice{Kind: autoupdate.AlertKind, Key: fmt.Sprintf("%s:%d:guard:%d", autoupdate.AlertKind, d.service, d.id), Service: d.service,
					Title: "Auto-update paused", Detail: "An automatic update was not started and auto-update is paused: " + why + ".", Loud: true})
			}
		}
		r.settleMarker(ctx, d.id, autoupdate.OutcomeSkipped, why)
		r.cfg.Log.Warn("an automatic update was refused at run time", "service", d.service, "deploy", d.id)
		return RunDeployOut{}, fmt.Errorf("%w: %s", actions.ErrDenied, why)
	}
	return r.exec(ctx, c, job)
}

// cancelAutoUpdate ends a queued update whose policy was turned off: the deploy is
// cancelled (the migration's trigger settles the marker), and the job ends without error.
func (r *Runner) cancelAutoUpdate(ctx context.Context, d auDeploy) (RunDeployOut, error) {
	err := r.cfg.DB.WriteTx(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE deploys SET status = 'cancelled', reason_code = 'cancelled', reason = 'auto-update was turned off', finished_at = ?
			WHERE id = ? AND status IN ('queued', 'running')`, jobs.FormatTime(r.cfg.Now()), d.id)
		return err
	})
	if err != nil {
		return RunDeployOut{}, errors.New("the update could not be cancelled")
	}
	return RunDeployOut{Status: StatusCancelled}, nil
}

// autoupdateApprover is the admin rule of jobs.RefreshJobActor for the person who turned
// the policy on: the user still exists and is an administrator (a password and a confirmed
// authenticator), the id is not a newer user's, and neither the password nor the
// authenticator changed at or after the approval (fail closed on a tie).
func autoupdateApprover(ctx context.Context, q rowQuerier, p *autoupdate.Policy) bool {
	if p.SetByKind != string(actions.KindUser) {
		return false
	}
	var admin bool
	var created, passwordAt, totpAt int64
	err := q.QueryRowContext(ctx, `SELECT scope = 'admin' AND password_hash IS NOT NULL AND totp_confirmed_at IS NOT NULL,
		created_at, COALESCE(password_changed_at, 0), COALESCE(totp_confirmed_at, 0) FROM users WHERE id = CAST(? AS INTEGER)`, p.SetByID).Scan(&admin, &created, &passwordAt, &totpAt)
	return err == nil && admin && created <= p.SetAt && max(passwordAt, totpAt) < p.SetAt
}

// settleMarker is the recorder's compare-and-swap: only a marker still saying running
// for this deploy is changed, so the runner, the trigger on a superseded or cancelled
// deploy and the boot pass can all run and the first one wins.
func (r *Runner) settleMarker(ctx context.Context, deploy int64, outcome, detail string) bool {
	var changed bool
	err := r.cfg.DB.WriteTx(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE auto_update_policies SET last_outcome = ?, last_at = MAX(?, COALESCE(candidate_checked_at, 0)), last_detail = ? WHERE last_deploy_id = ? AND last_outcome = 'running'`,
			outcome, r.cfg.Now().Unix(), autoupdate.Clip(detail, 512), deploy)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		changed = n == 1
		return nil
	})
	if err != nil {
		r.cfg.Log.Warn("an auto-update result was not recorded", "deploy", deploy)
		return false
	}
	return changed
}

// recordAutoUpdate settles the policy's marker from the end of an automatic update's run
// (final: no retry follows) and reports it. It writes the policy's own row only.
func (r *Runner) recordAutoUpdate(ctx context.Context, rn *run, status, code, appSafe string, final bool) {
	if !final {
		return
	}
	ctx = context.WithoutCancel(ctx)
	var service = rn.svc.id
	ref := rn.svc.project + "/" + rn.svc.name
	to := tagOfRef(rn.snap.ImageRef)
	from := tagOfRef(rn.snap.FromRef)
	hub := r.cfg.AutoUpdate
	pause := func(reason string) {
		_ = r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error { return autoupdate.Pause(ctx, tx, service, reason, r.cfg.Now()) })
	}
	notice := func(loud bool, key, title, detail string) {
		hub.Alert(autoupdate.Notice{Kind: autoupdate.AlertKind, Key: key, Service: service, Title: title, Detail: detail, Loud: loud})
	}
	var outcome, detail string
	switch {
	case status == StatusSucceeded:
		outcome, detail = autoupdate.OutcomeSucceeded, "updated from "+from+" to "+to
		_ = r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE auto_update_policies SET candidate_ref = NULL, candidate_digest = NULL, candidate_base_deploy_id = NULL,
				candidate_base_digest = NULL, candidate_seen_at = NULL, skip_digest = NULL WHERE service_id = ? AND last_deploy_id = ?`, service, rn.deploy)
			return err
		})
		notice(false, fmt.Sprintf("%s:%d:ok:%d", autoupdate.AlertKind, service, rn.deploy), "Updated: "+ref, ref+" was updated from "+from+" to "+to+".")
	case status == StatusCancelled || status == StatusSuperseded:
		return // the trigger settles these in the transaction that ended the deploy
	case code == CodeMajorVersion:
		outcome, detail = autoupdate.OutcomeHeld, "the image says it is a new major version; automatic updates never install one"
		_ = r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE auto_update_policies SET skip_digest = candidate_digest WHERE service_id = ? AND last_deploy_id = ?`, service, rn.deploy)
			return err
		})
		notice(false, fmt.Sprintf("%s:%d:major:%d", autoupdate.AlertKind, service, rn.deploy), "Auto-update held: "+ref, "The image "+to+" of "+ref+" says it is a new major version, so it was not installed.")
	case code == CodeImageMismatch:
		outcome, detail = autoupdate.OutcomeHeld, "the registry served another image than the one that was checked; ServerDock waits for the next check"
		_ = r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE auto_update_policies SET candidate_ref = NULL, candidate_digest = NULL, candidate_base_deploy_id = NULL,
				candidate_base_digest = NULL, candidate_seen_at = NULL WHERE service_id = ? AND last_deploy_id = ?`, service, rn.deploy)
			return err
		})
		notice(false, fmt.Sprintf("%s:%d:mismatch:%d", autoupdate.AlertKind, service, rn.deploy), "Auto-update held: "+ref, "The registry served another image for "+to+" of "+ref+" than the one that was checked; nothing was changed.")
	default:
		outcome = autoupdate.OutcomeFailed
		switch code {
		case CodeHealthTimeout, CodeExited, CodeOOM, CodeStartFailed, CodeSwitchFailed, CodeCommitFailed:
			outcome = autoupdate.OutcomeRolledBack
		}
		detail = "the update to " + to + " did not go live (" + code + ")"
		reason := "the last automatic update failed (" + code + "); look at the deploy, then resume"
		pause(reason)
		text := "The automatic update of " + ref + " from " + from + " to " + to + " did not go live (" + code + ")."
		switch appSafe {
		case AppSafeNo, AppSafeUnknown:
			text += " Check the app now: ServerDock could not confirm that the previous version is still serving."
		default:
			text += " The previous version is still serving. Auto-update is paused until you resume it."
		}
		notice(true, fmt.Sprintf("%s:%d:fail:%d", autoupdate.AlertKind, service, rn.deploy), "Auto-update failed: "+ref, text)
	}
	r.settleMarker(ctx, rn.deploy, outcome, detail)
	hub.AuditSystem(ctx, "autoupdate.outcome", ref, "mutate", map[string]any{"from": from, "to": to, "outcome": outcome, "code": code, "app_safe": appSafe,
		"deploy": rn.svc.deployNumber})
	if r.cfg.AfterAutoUpdate != nil {
		r.cfg.AfterAutoUpdate(ctx)
	}
}

// SettleAutoUpdateMarkers is the boot pass (after ResolveInterrupted): a marker that says
// running while its deploy has ended, or has no deploy, would block the policy for good.
// It returns how many it settled.
func SettleAutoUpdateMarkers(ctx context.Context, st interface {
	WriteTx(context.Context, func(*sql.Tx) error) error
}, now time.Time) (int, error) {
	// A marker with no live deploy: its deploy's end (or "failed" when there is none).
	const stale = `last_outcome = 'running' AND NOT EXISTS (SELECT 1 FROM deploys d WHERE d.id = auto_update_policies.last_deploy_id AND d.status IN ('queued', 'running'))`
	const ended = `COALESCE((SELECT d.status FROM deploys d WHERE d.id = auto_update_policies.last_deploy_id AND d.status NOT IN ('queued', 'running')), 'failed')`
	var n int64
	err := st.WriteTx(ctx, func(tx *sql.Tx) error {
		// An update that did not succeed pauses the policy in the same transaction that
		// settles it (a half-done update is never followed by another one unattended).
		if _, err := tx.ExecContext(ctx, `UPDATE auto_update_policies SET paused_at = COALESCE(paused_at, ?),
			paused_reason = COALESCE(paused_reason, 'the last automatic update did not finish; look at the deploy, then resume')
			WHERE `+stale+` AND `+ended+` NOT IN ('succeeded', 'superseded', 'cancelled')`, now.Unix()); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE auto_update_policies SET
			last_outcome = CASE `+ended+` WHEN 'succeeded' THEN 'succeeded' WHEN 'superseded' THEN 'superseded' WHEN 'cancelled' THEN 'cancelled' ELSE 'failed' END,
			last_at = MAX(?, COALESCE(candidate_checked_at, 0)), last_detail = 'ServerDock restarted before the result was recorded; look at the deploy'
			WHERE `+stale, now.Unix())
		if err != nil {
			return err
		}
		n, _ = res.RowsAffected()
		return nil
	})
	return int(n), err
}
