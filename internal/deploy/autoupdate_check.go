package deploy

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/autoupdate"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/registry"
)

// Finding the update a policy would apply (plan 0021 D4). It runs inside updates.check,
// the one place that asks registries; the daily housekeeping job is its only trigger.

// TagListingBudget is the most time one run of the check spends listing tags in total
// (plan 0021 D5). Services left over are recorded as not checked and come first next time.
const TagListingBudget = 10 * time.Minute

// tagListingBudget is TagListingBudget; tests shorten it.
var tagListingBudget = TagListingBudget

// notCheckedText is the detail of a service the run's tag-listing time did not reach.
const notCheckedText = "Not checked this time (the daily tag-listing time ran out)"

// TagLister lists a repository's tags: *registry.Client.
type TagLister interface {
	ListTags(ctx context.Context, ref string, o registry.ListOpts) (registry.Result, error)
}

type candidate struct {
	ref, digest string
}

func (c candidate) found() bool { return c.ref != "" && c.digest != "" }

// withTag is ref with its tag replaced.
func withTag(ref, tag string) (string, bool) {
	r, err := policy.ParseRef(ref)
	if err != nil {
		return "", false
	}
	r.Tag, r.Digest = tag, ""
	return r.String(), true
}

// liveDigest is the registry digest the service's live image was pulled as: the live
// deploy's recorded repo digest, or the image's first one.
func (h *Housekeeping) liveDigest(ctx context.Context, t updTarget) string {
	if i := strings.LastIndex(t.repoDigest, "@"); i >= 0 {
		return t.repoDigest[i+1:]
	}
	if t.imageID != "" && h.Ops != nil {
		if info, err := h.Ops.ImageInspect(ctx, t.imageID, true); err == nil {
			var ds []string
			for _, rd := range info.RepoDigests {
				if i := strings.LastIndex(rd, "@"); i >= 0 {
					ds = append(ds, rd[i+1:])
				}
			}
			sort.Strings(ds)
			if len(ds) > 0 {
				return ds[0]
			}
		}
	}
	return ""
}

// findCandidate decides what the policy would deploy next for target t, whose same-tag
// check said (state, remote). It returns the candidate (empty when there is none), a
// reason text for the panel, and keep: true when the answer is unknown and the stored
// candidate must stay as it was (a registry error, the listing budget).
func (h *Housekeeping) findCandidate(ctx context.Context, t updTarget, p *autoupdate.Policy, state, remote string, spent *time.Duration) (c candidate, detail string, keep bool) {
	pr, err := policy.ParseRef(t.ref)
	if err != nil || pr.Digest != "" {
		return candidate{}, "needs a version tag such as 1.2.3", false
	}
	cur, ok := autoupdate.ParseVersionTag(pr.Tag)
	if !ok {
		return candidate{}, "needs a version tag such as 1.2.3", false
	}
	if state == UpdateAvailable && remote != "" {
		c = candidate{ref: t.ref, digest: remote} // a same-tag rebuild, a candidate at every level
	}
	base := t.base
	level := autoupdate.EffectiveLevel(cur, p.Level)
	listing := h.Tags != nil && len(cur.Parts) >= 2 && !(len(cur.Parts) == 2 && level == autoupdate.LevelPatch)
	if listing {
		if *spent >= tagListingBudget {
			return c, notCheckedText, !c.found()
		}
		start := time.Now()
		res, err := h.Tags.ListTags(ctx, t.ref, registry.ListOpts{Last: autoupdate.MajorPrefix(cur),
			Past: func(tag string) bool { return autoupdate.PastPrefix(cur, tag) }})
		*spent += time.Since(start)
		switch {
		case err != nil:
			return c, "tags could not be listed: " + h.cleanErr(err), !c.found()
		case res.Capped != "":
			return c, "tags could not be listed completely: " + res.Capped, !c.found()
		}
		if tag, ok := autoupdate.Next(cur, p.Level, res.Tags); ok {
			ref, ok := withTag(t.ref, tag)
			if ok {
				auth := ""
				if h.Registries != nil {
					if a, _, err := h.Registries.ForPull(ctx, ref); err == nil {
						auth = a
					}
				}
				d, err := h.Ops.ImageDistribution(ctx, ref, auth)
				switch {
				case err != nil:
					return c, "the digest of " + tag + " could not be read: " + h.cleanErr(err), !c.found()
				case d != base || base == "":
					c = candidate{ref: ref, digest: d} // a newer tag wins over a rebuild
				}
			}
		}
	}
	if c.found() && p.SkipDigest != "" && c.digest == p.SkipDigest {
		return candidate{}, "this version was skipped when auto-update was resumed", false
	}
	return c, "", false
}

func (h *Housekeeping) cleanErr(err error) string {
	var oe *agent.OpError
	var re *registry.Error
	switch {
	case errors.As(err, &oe):
		return agent.CleanText(oe.Msg, 160)
	case errors.As(err, &re):
		return re.Msg
	}
	return "the registry did not answer"
}

// saveCandidate records the result of one check in the policy row (plan 0021 D4): the
// candidate and the base it was found against; candidate_seen_at is kept when the tag,
// the digest and the base are unchanged and reset when any of them changes;
// candidate_checked_at is this check. keep leaves the stored candidate alone.
func (h *Housekeeping) saveCandidate(ctx context.Context, t updTarget, c candidate, detail string, keep bool) error {
	now := h.now().Unix()
	return h.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		p, err := autoupdate.Load(ctx, tx, t.id)
		if err != nil || p == nil {
			return err
		}
		detail = autoupdate.Clip(detail, 256)
		if keep {
			_, err := tx.ExecContext(ctx, `UPDATE auto_update_policies SET candidate_detail = ? WHERE service_id = ?`, nullText(detail), t.id)
			return err
		}
		if !c.found() {
			_, err := tx.ExecContext(ctx, `UPDATE auto_update_policies SET candidate_ref = NULL, candidate_digest = NULL, candidate_base_deploy_id = NULL,
				candidate_base_digest = NULL, candidate_seen_at = NULL, candidate_checked_at = ?, candidate_detail = ? WHERE service_id = ?`, now, nullText(detail), t.id)
			return err
		}
		base := t.base
		seen := now
		if p.CandidateRef == c.ref && p.CandidateDigest == c.digest && p.CandidateBaseDeploy == t.deployID && p.CandidateBaseDigest == base && p.CandidateSeenAt > 0 {
			seen = p.CandidateSeenAt
		}
		_, err = tx.ExecContext(ctx, `UPDATE auto_update_policies SET candidate_ref = ?, candidate_digest = ?, candidate_base_deploy_id = ?,
			candidate_base_digest = ?, candidate_seen_at = ?, candidate_checked_at = ?, candidate_detail = ? WHERE service_id = ?`,
			c.ref, c.digest, nullID(t.deployID), nullText(base), seen, now, nullText(detail), t.id)
		return err
	})
}

func nullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullID(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}

// policyChecks maps each service whose policy is on to when its candidate was last
// checked (0: never).
func (h *Housekeeping) policyChecks(ctx context.Context) (map[int64]int64, error) {
	rows, err := h.DB.R.QueryContext(ctx, `SELECT service_id, COALESCE(candidate_checked_at, 0) FROM auto_update_policies WHERE enabled = 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var id, at int64
		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}
		out[id] = at
	}
	return out, rows.Err()
}

// orderForListing puts the services whose policy was checked longest ago first, so a run
// that runs out of listing time leaves the freshest ones for the next day.
func orderForListing(ts []updTarget, checked map[int64]int64) {
	sort.SliceStable(ts, func(i, j int) bool {
		a, aok := checked[ts[i].id]
		b, bok := checked[ts[j].id]
		if aok != bok {
			return aok // a policy service before the rest
		}
		return a < b
	})
}

// attachPolicies adds the policy and the candidate to the updates rows of services whose
// policy is on.
func (h *Housekeeping) attachPolicies(ctx context.Context, out *UpdatesOut) error {
	rows, err := h.DB.R.QueryContext(ctx, `SELECT p.name || '/' || s.name, `+autoupdate.Cols+` FROM auto_update_policies
		JOIN services s ON s.id = service_id JOIN projects p ON p.id = s.project_id WHERE enabled = 1`)
	if err != nil {
		return err
	}
	defer rows.Close()
	pols := map[string]autoupdate.Policy{}
	for rows.Next() {
		var ref string
		p, err := autoupdate.Scan(prefixed{rows, &ref})
		if err != nil {
			return err
		}
		pols[ref] = p
	}
	if err := rows.Err(); err != nil {
		return err
	}
	on := h.flag(ctx, metaUpdateCheck)
	now := h.now()
	for i := range out.Services {
		p, ok := pols[out.Services[i].Service]
		if !ok {
			continue
		}
		pp := p
		o := &out.Services[i]
		o.Policy = &UpdatePolicyOut{Level: string(p.Level), Paused: p.Paused()}
		if p.Window != nil {
			o.Policy.Window = &AutoUpdateWindowOut{Start: p.Window.Start, End: p.Window.End, TZ: p.Window.TZ}
		}
		c := &UpdateCandidateOut{}
		switch {
		case !on:
			c.Waiting = waitCheckOff
		case p.HasCandidate():
			c.Ref = p.CandidateRef
			switch due, ok := pp.Due(now); {
			case p.Paused():
				c.Waiting = "paused: resume auto-update first"
			case ok && due.After(now):
				c.DueAt = due.UTC().Format(time.RFC3339)
			case ok:
				c.DueAt = now.UTC().Format(time.RFC3339)
			default:
				c.Waiting = "waiting for the next daily check"
			}
		case p.CandidateDetail != "":
			c.Waiting = p.CandidateDetail
		}
		o.Candidate = c
	}
	return nil
}

// prefixed scans one extra leading string column into *ref, then the policy columns.
type prefixed struct {
	rows interface{ Scan(dest ...any) error }
	ref  *string
}

func (p prefixed) Scan(dest ...any) error {
	return p.rows.Scan(append([]any{p.ref}, dest...)...)
}

// autoUpdateSummary is the auto-update line of housekeeping.status.
func (h *Housekeeping) autoUpdateSummary(ctx context.Context) AutoUpdateSummaryOut {
	var out AutoUpdateSummaryOut
	rows, err := h.DB.R.QueryContext(ctx, `SELECT `+autoupdate.Cols+` FROM auto_update_policies WHERE enabled = 1`)
	if err != nil {
		return out
	}
	defer rows.Close()
	now := h.now()
	var next time.Time
	for rows.Next() {
		p, err := autoupdate.Scan(rows)
		if err != nil {
			return out
		}
		out.Policies++
		if p.Paused() {
			out.Paused++
			continue
		}
		if due, ok := p.Due(now); ok {
			out.Due++
			if next.IsZero() || due.Before(next) {
				next = due
			}
		}
	}
	if !next.IsZero() {
		out.NextRunAt = next.UTC().Format(time.RFC3339)
	}
	return out
}
