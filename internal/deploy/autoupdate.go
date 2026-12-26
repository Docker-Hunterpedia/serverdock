package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/autoupdate"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Auto-update policies (plan 0021, ADR 0024): the policy actions and the facts that say
// whether a service can have one. The unattended path (autoupdate.run,
// jobs.run_auto_update) is in autoupdate_run.go.

// The refusal texts of D2. They are the words the panel shows.
const (
	whyGit       = "Auto-update is for registry images. A git service updates when you push or press Build now."
	whyTag       = "Auto-update needs a version tag such as 1.2.3."
	whyBind      = "Auto-update is not available for a service with a bind mount: an image change there needs your fresh confirmation each time."
	whyNoTarget  = "Set up a backup target in Settings › Backups first: a database is backed up before every automatic update."
	whyBadImage  = "The service's image reference is not valid."
	waitCheckOff = "Waiting: the daily update check is off (Settings › Housekeeping)."
)

// autoFacts are the per-service facts D2 needs, read in a few queries for all services.
type autoFacts struct {
	git, bind, database map[int64]bool
	target              bool // a backup target is set
}

func loadAutoFacts(ctx context.Context, q queryer) (autoFacts, error) {
	f := autoFacts{git: map[int64]bool{}, bind: map[int64]bool{}, database: map[int64]bool{}}
	for _, c := range []struct {
		q string
		m map[int64]bool
	}{
		{`SELECT service_id FROM git_sources`, f.git},
		{`SELECT DISTINCT service_id FROM service_volumes WHERE kind = 'bind' AND detached_at IS NULL`, f.bind},
		{`SELECT service_id FROM databases`, f.database},
	} {
		rows, err := q.QueryContext(ctx, c.q)
		if err != nil {
			return f, err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return f, err
			}
			c.m[id] = true
		}
		if err := rows.Close(); err != nil {
			return f, err
		}
	}
	var n int
	if err := q.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM backup_target) + (SELECT count(*) FROM backup_targets WHERE removed_at IS NULL)`).Scan(&n); err != nil {
		return f, err
	}
	f.target = n > 0
	return f, nil
}

// why is the D2 refusal for a service whose image reference is imageRef, or "". On
// success it returns the tag and the normalised repository.
func (f autoFacts) why(service int64, imageRef string) (why string, tag autoupdate.VersionTag, repo string) {
	switch {
	case f.git[service]:
		return whyGit, tag, ""
	case f.bind[service]:
		return whyBind, tag, ""
	}
	r, err := policy.ParseRef(imageRef)
	if err != nil {
		return whyBadImage, tag, ""
	}
	repo = r.Repository()
	if r.Digest != "" || r.Tag == "" {
		return whyTag, tag, repo
	}
	v, ok := autoupdate.ParseVersionTag(r.Tag)
	if !ok {
		return whyTag, tag, repo
	}
	if f.database[service] && !f.target {
		return whyNoTarget, v, repo
	}
	return "", v, repo
}

// ---- output ----

// AutoUpdateWindowOut is a policy's window.
type AutoUpdateWindowOut struct {
	Start int    `json:"start" doc:"minutes after midnight (0 to 1439) in tz"`
	End   int    `json:"end" doc:"minutes after midnight; before start means the window crosses midnight"`
	TZ    string `json:"tz" doc:"an IANA time zone name"`
}

// AutoUpdateCandidateOut is the update the last daily check found.
type AutoUpdateCandidateOut struct {
	Ref    string `json:"ref" doc:"the tag that would be deployed"`
	Digest string `json:"digest" doc:"its image digest"`
	SeenAt string `json:"seen_at" doc:"when it was first seen (the 24-hour settle period starts here)"`
	DueAt  string `json:"due_at,omitempty" doc:"the earliest time it may start; absent while it cannot (paused, off, or waiting for a check)"`
	Detail string `json:"detail,omitempty"`
}

// AutoUpdateLastOut is the result of the last update.
type AutoUpdateLastOut struct {
	At      string `json:"at"`
	From    string `json:"from,omitempty"`
	To      string `json:"to,omitempty"`
	Outcome string `json:"outcome" doc:"running, succeeded, rolled_back, failed, held, skipped, superseded or cancelled"`
	Detail  string `json:"detail,omitempty"`
	Deploy  int    `json:"deploy,omitempty" doc:"the deploy's number"`
}

// AutoUpdateOut is a service's auto-update state (services.get and services.list).
type AutoUpdateOut struct {
	Enabled      bool                    `json:"enabled"`
	Available    bool                    `json:"available" doc:"false when the service cannot have a policy; why_not says why"`
	WhyNot       string                  `json:"why_not,omitempty"`
	Level        string                  `json:"level,omitempty" doc:"patch or minor"`
	Levels       []string                `json:"levels,omitempty" doc:"the levels that fit the service's tag"`
	LevelHint    string                  `json:"level_hint,omitempty"`
	Window       *AutoUpdateWindowOut    `json:"window,omitempty"`
	Notify       string                  `json:"notify,omitempty" doc:"quiet or loud: whether a success is sent as a loud alert (failures always are)"`
	ApprovedRepo string                  `json:"approved_repo,omitempty" doc:"the image repository the policy was turned on for"`
	Paused       bool                    `json:"paused"`
	PausedReason string                  `json:"paused_reason,omitempty"`
	OffReason    string                  `json:"off_reason,omitempty" doc:"why ServerDock turned the policy off, when it did"`
	Waiting      string                  `json:"waiting,omitempty" doc:"why nothing happens now (the daily update check is off)"`
	SetBy        string                  `json:"set_by,omitempty" doc:"the admin who approved the policy"`
	Candidate    *AutoUpdateCandidateOut `json:"candidate,omitempty"`
	Last         *AutoUpdateLastOut      `json:"last,omitempty"`
}

func unixRFC(n int64) string { return time.Unix(n, 0).UTC().Format(time.RFC3339) }

// autoUpdateOut shapes one service's policy (p may be nil) with the facts.
func (d *svcDeps) autoUpdateOut(p *autoupdate.Policy, why string, tag autoupdate.VersionTag, updateCheckOn bool, deployNumber int) AutoUpdateOut {
	o := AutoUpdateOut{Available: why == "", WhyNot: why}
	if why == "" {
		ls, hint := autoupdate.LevelsFor(tag)
		for _, l := range ls {
			o.Levels = append(o.Levels, string(l))
		}
		o.LevelHint = hint
	}
	if p == nil {
		return o
	}
	o.Enabled = p.Enabled
	o.Level, o.ApprovedRepo, o.OffReason = string(p.Level), p.ApprovedRepo, p.OffReason
	o.Notify = "quiet"
	if p.Loud {
		o.Notify = "loud"
	}
	if p.Window != nil {
		o.Window = &AutoUpdateWindowOut{Start: p.Window.Start, End: p.Window.End, TZ: p.Window.TZ}
	}
	if p.SetByKind != "" {
		o.SetBy = p.SetByKind + ":" + p.SetByID
	}
	o.Paused, o.PausedReason = p.Paused(), p.PausedReason
	if p.Enabled && !updateCheckOn {
		o.Waiting = waitCheckOff
	}
	if p.HasCandidate() {
		c := &AutoUpdateCandidateOut{Ref: p.CandidateRef, Digest: p.CandidateDigest, Detail: p.CandidateDetail}
		if p.CandidateSeenAt > 0 {
			c.SeenAt = unixRFC(p.CandidateSeenAt)
		}
		if p.Enabled {
			if due, ok := p.Due(d.Now()); ok {
				c.DueAt = due.UTC().Format(time.RFC3339)
			}
		}
		o.Candidate = c
	}
	if p.LastOutcome != "" {
		o.Last = &AutoUpdateLastOut{At: unixRFC(p.LastAt), From: p.LastFrom, To: p.LastTo, Outcome: p.LastOutcome, Detail: p.LastDetail, Deploy: deployNumber}
	}
	return o
}

// fillAutoUpdate sets AutoUpdate on the outputs (services.get and services.list). rows
// is parallel to outs.
func (d *svcDeps) fillAutoUpdate(ctx context.Context, rows []svcRow, outs []*ServiceOut) error {
	if len(outs) == 0 {
		return nil
	}
	f, err := loadAutoFacts(ctx, d.DB.R)
	if err != nil {
		return err
	}
	pols := map[int64]*autoupdate.Policy{}
	nums := map[int64]int{}
	prs, err := d.DB.R.QueryContext(ctx, `SELECT `+autoupdate.Cols+` FROM auto_update_policies`)
	if err != nil {
		return err
	}
	for prs.Next() {
		p, err := autoupdate.Scan(prs)
		if err != nil {
			prs.Close()
			return err
		}
		pp := p
		pols[p.ServiceID] = &pp
	}
	if err := prs.Close(); err != nil {
		return err
	}
	if len(pols) > 0 {
		nr, err := d.DB.R.QueryContext(ctx, `SELECT p.service_id, d.number FROM auto_update_policies p JOIN deploys d ON d.id = p.last_deploy_id`)
		if err != nil {
			return err
		}
		for nr.Next() {
			var id int64
			var n int
			if err := nr.Scan(&id, &n); err != nil {
				nr.Close()
				return err
			}
			nums[id] = n
		}
		if err := nr.Close(); err != nil {
			return err
		}
	}
	on := true
	if v, ok := metaValue(ctx, d.DB.R, metaUpdateCheck); ok && v == "0" {
		on = false
	}
	for i, r := range rows {
		why, tag, _ := f.why(r.id, r.imageRef)
		o := d.autoUpdateOut(pols[r.id], why, tag, on, nums[r.id])
		outs[i].AutoUpdate = &o
	}
	return nil
}

func metaValue(ctx context.Context, q rowQuerier, key string) (string, bool) {
	var v string
	if err := q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v); err != nil {
		return "", false
	}
	return v, true
}

// ---- inputs ----

// AutoUpdateIn is the input of services.auto_update_set.
type AutoUpdateIn struct {
	Service string               `json:"service" doc:"<project>/<service>"`
	Level   string               `json:"level" doc:"patch (default for a 2 or 3 part tag) or minor; never a major version"`
	Window  *AutoUpdateWindowOut `json:"window,omitempty" doc:"when an update may start; absent: any time"`
	Notify  string               `json:"notify,omitempty" doc:"quiet (default) or loud: whether a success is sent as a loud alert; failures always are"`
}

// Validate implements actions.Validator.
func (in AutoUpdateIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if !autoupdate.Level(in.Level).Valid() {
		return errors.New("level must be patch or minor")
	}
	switch in.Notify {
	case "", "quiet", "loud":
	default:
		return errors.New("notify must be quiet or loud")
	}
	if in.Window != nil {
		if err := (autoupdate.Window{Start: in.Window.Start, End: in.Window.End, TZ: in.Window.TZ}).Validate(); err != nil {
			return err
		}
	}
	return nil
}

// AutoUpdateResumeIn is the input of services.auto_update_resume.
type AutoUpdateResumeIn struct {
	Service    string `json:"service" doc:"<project>/<service>"`
	SkipFailed *bool  `json:"skip_failed,omitempty" doc:"true (default): do not try the failed version again, only newer ones"`
}

// Validate implements actions.Validator.
func (in AutoUpdateResumeIn) Validate() error { _, _, err := splitRef(in.Service); return err }

// AutoUpdateChangeOut is the output of the three policy actions.
type AutoUpdateChangeOut struct {
	Service    string        `json:"service"`
	AutoUpdate AutoUpdateOut `json:"auto_update"`
	Notice     string        `json:"notice,omitempty"`
}

// ---- actions ----

func (d *svcDeps) registerAutoUpdate(r *actions.Registry) {
	refTarget := func(in ServiceRefIn) string { return in.Service }
	actions.Register(r, actions.Def[AutoUpdateIn, AutoUpdateChangeOut]{
		Name: "services.auto_update_set", Summary: "Turn on or change a service's auto-update policy: patch (default) or minor updates of the same major version, an optional time window, backup first, pull by digest, the health gate with automatic rollback, and a pause after any failure. For a registry image on a version tag (not git, no bind mount). Needs fresh two-factor confirmation; API tokens, MCP clients and webhooks are always denied: it lets code nobody reviewed run unattended.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in AutoUpdateIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in AutoUpdateIn) (AutoUpdateChangeOut, error) {
			return d.autoUpdateSet(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[ServiceRefIn, AutoUpdateChangeOut]{
		Name: "services.auto_update_off", Summary: "Turn off a service's auto-update policy. An update already running finishes; one that is queued is cancelled. Turning it off only removes unattended change, so it needs write scope and no fresh two-factor code.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: refTarget,
		Execute: func(ctx context.Context, c actions.Call, in ServiceRefIn) (AutoUpdateChangeOut, error) {
			return d.autoUpdateOff(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[AutoUpdateResumeIn, AutoUpdateChangeOut]{
		Name: "services.auto_update_resume", Summary: "Acknowledge a paused policy so updates are applied again. By default the failed version is put on the skip list (only newer versions are tried). Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in AutoUpdateResumeIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in AutoUpdateResumeIn) (AutoUpdateChangeOut, error) {
			return d.autoUpdateResume(ctx, c, in)
		},
	})
}

// actorName is who the actor is, by name, or its kind and id.
func (d *svcDeps) actorName(ctx context.Context, a actions.Actor) string {
	if name := auth.ActorNames(ctx, d.DB.R)(string(a.Kind()), a.ID()); name != "" {
		return name
	}
	return string(a.Kind()) + " " + a.ID()
}

func (d *svcDeps) autoUpdateChange(ctx context.Context, ref string, serviceID int64) (AutoUpdateChangeOut, error) {
	row, err := d.loadID(ctx, serviceID)
	if err != nil {
		return AutoUpdateChangeOut{}, err
	}
	outs := []*ServiceOut{{}}
	if err := d.fillAutoUpdate(ctx, []svcRow{row}, outs); err != nil {
		return AutoUpdateChangeOut{}, err
	}
	return AutoUpdateChangeOut{Service: ref, AutoUpdate: *outs[0].AutoUpdate}, nil
}

func verdictArgs(v autoupdate.Verdict) map[string]any {
	reasons := v.Reasons
	if reasons == nil {
		reasons = []string{}
	}
	return map[string]any{"widens": v.Widens, "narrows": v.Narrows, "reasons": reasons}
}

// policyChanged records the verdict (an audit row) and sends the one quiet alert that
// names the actor (plan 0021 D12).
func (d *svcDeps) policyChanged(ctx context.Context, c actions.Call, ref string, service int64, op string, v autoupdate.Verdict) {
	ctx = context.WithoutCancel(ctx)
	who := d.actorName(ctx, c.Actor)
	args := verdictArgs(v)
	args["op"] = op
	d.AutoUpdate.AuditSystem(ctx, "autoupdate.classified", ref, "mutate", args)
	words := map[string]string{
		"set": "turned on or changed auto-update for", "off": "turned off auto-update for", "resume": "resumed auto-update for",
	}
	d.AutoUpdate.Alert(autoupdate.Notice{Kind: autoupdate.AlertKindPolicy,
		Key:     fmt.Sprintf("%s:%d:%d", autoupdate.AlertKindPolicy, service, d.AutoUpdate.Time().UnixNano()),
		Service: service, Title: "Auto-update changed: " + ref,
		Detail: who + " " + words[op] + " " + ref + ".", Loud: false})
}

func (d *svcDeps) autoUpdateSet(ctx context.Context, c actions.Call, in AutoUpdateIn) (AutoUpdateChangeOut, error) {
	row, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return AutoUpdateChangeOut{}, err
	}
	var w *autoupdate.Window
	if in.Window != nil {
		w = &autoupdate.Window{Start: in.Window.Start, End: in.Window.End, TZ: in.Window.TZ}
	}
	var verdict autoupdate.Verdict
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		// The facts and the stored policy are read inside the write transaction: the
		// verdict is about the state this write replaces.
		var imageRef string
		if err := tx.QueryRowContext(ctx, `SELECT image_ref FROM services WHERE id = ?`, row.id).Scan(&imageRef); err != nil {
			return err
		}
		f, err := loadAutoFacts(ctx, tx)
		if err != nil {
			return err
		}
		why, tag, repo := f.why(row.id, imageRef)
		if why != "" {
			return actions.InvalidInput("%s", why)
		}
		if err := autoupdate.CheckLevel(tag, autoupdate.Level(in.Level)); err != nil {
			return actions.InvalidInput("%s", err.Error())
		}
		stored, err := autoupdate.Load(ctx, tx, row.id)
		if err != nil {
			return err
		}
		next := autoupdate.Policy{ServiceID: row.id, Enabled: true, Level: autoupdate.Level(in.Level), Window: w, Loud: in.Notify == "loud", ApprovedRepo: repo,
			SetByKind: string(c.Actor.Kind()), SetByID: c.Actor.ID(), SetAt: d.Now().Unix()}
		verdict = autoupdate.Classify(stored.State(), next.State(), false)
		return autoupdate.Save(ctx, tx, next)
	})
	if err != nil {
		return AutoUpdateChangeOut{}, err
	}
	d.policyChanged(ctx, c, in.Service, row.id, "set", verdict)
	out, err := d.autoUpdateChange(ctx, in.Service, row.id)
	out.Notice = "Auto-update is on. ServerDock checks once a day; a new version waits 24 hours before it is applied."
	return out, err
}

func (d *svcDeps) autoUpdateOff(ctx context.Context, c actions.Call, in ServiceRefIn) (AutoUpdateChangeOut, error) {
	row, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return AutoUpdateChangeOut{}, err
	}
	var verdict autoupdate.Verdict
	var was bool
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		stored, err := autoupdate.Load(ctx, tx, row.id)
		if err != nil {
			return err
		}
		was = stored != nil && stored.Enabled
		if !was {
			return nil
		}
		verdict = autoupdate.Classify(stored.State(), nil, false)
		return autoupdate.TurnOff(ctx, tx, row.id, "")
	})
	if err != nil {
		return AutoUpdateChangeOut{}, err
	}
	notice := "Auto-update was already off."
	if was {
		d.policyChanged(ctx, c, in.Service, row.id, "off", verdict)
		notice = "Auto-update is off. An update already running finishes."
		d.cancelQueuedAutoUpdate(ctx, row.id)
	}
	out, err := d.autoUpdateChange(ctx, in.Service, row.id)
	out.Notice = notice
	return out, err
}

func (d *svcDeps) autoUpdateResume(ctx context.Context, c actions.Call, in AutoUpdateResumeIn) (AutoUpdateChangeOut, error) {
	row, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return AutoUpdateChangeOut{}, err
	}
	skip := in.SkipFailed == nil || *in.SkipFailed
	var verdict autoupdate.Verdict
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		stored, err := autoupdate.Load(ctx, tx, row.id)
		if err != nil {
			return err
		}
		if stored == nil || !stored.Enabled {
			return actions.InvalidInput("auto-update is not turned on for %s", in.Service)
		}
		if !stored.Paused() {
			return actions.InvalidInput("auto-update for %s is not paused", in.Service)
		}
		// The failed update's own pin (the digest it pulled) goes on the skip list, so the
		// same image is not tried again whatever tag it is found under; only an update
		// that did not succeed is skipped.
		digest := ""
		if skip && stored.LastDeploy > 0 && (stored.LastOutcome == autoupdate.OutcomeFailed || stored.LastOutcome == autoupdate.OutcomeRolledBack) {
			var pin sql.NullString
			if err := tx.QueryRowContext(ctx, `SELECT json_extract(snapshot_json, '$.pin_digest') FROM deploys WHERE id = ? AND service_id = ?`, stored.LastDeploy, row.id).Scan(&pin); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			digest = pin.String
		}
		verdict = autoupdate.Classify(stored.State(), stored.State(), true)
		return autoupdate.Resume(ctx, tx, row.id, digest)
	})
	if err != nil {
		return AutoUpdateChangeOut{}, err
	}
	d.policyChanged(ctx, c, in.Service, row.id, "resume", verdict)
	out, err := d.autoUpdateChange(ctx, in.Service, row.id)
	out.Notice = "Auto-update is resumed."
	return out, err
}

// cancelQueuedAutoUpdate cancels a queued (not yet started) auto-update deploy of the
// service: the queue ends the deploy cancelled and the migration's trigger settles the
// policy's marker in the same transaction. One that already runs finishes (the notice
// says so); a failure to cancel is harmless, because the run-time guards refuse a policy
// that is off and end the deploy cancelled.
func (d *svcDeps) cancelQueuedAutoUpdate(ctx context.Context, service int64) {
	if d.Jobs == nil {
		return
	}
	var job sql.NullInt64
	err := d.DB.R.QueryRowContext(ctx, `SELECT d.job_id FROM deploys d JOIN jobs j ON j.id = d.job_id
		WHERE d.service_id = ? AND d.kind = 'auto_update' AND d.status = 'queued' AND j.state = 'queued' ORDER BY d.id DESC LIMIT 1`, service).Scan(&job)
	if err != nil || !job.Valid {
		return
	}
	if _, err := d.Jobs.CancelDeploy(ctx, job.Int64, "auto-update was turned off", nil); err != nil && !errors.Is(err, jobs.ErrNotCancellable) {
		d.Log.Warn("a queued automatic update could not be cancelled", "service", service)
	}
}
