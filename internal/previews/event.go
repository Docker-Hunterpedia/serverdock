package previews

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
)

// previews.event turns one pull request event into the row of its preview (plan 0045,
// "Events"). The delivery and the row are written in one transaction, and only when the row
// changes: nothing else is kept of an event.

// maxAhead is how far a provider's clock may be before ours. A time further ahead would
// make every later event look older.
const maxAhead = time.Hour

// The reason codes of a row that is being removed or is closed.
const (
	reasonClosed   = "closed" // at the provider
	reasonAge      = "age"
	reasonRemoved  = "removed"
	reasonRestored = "restored" // a restored ServerDock backup: previews are made again
	reasonBaseGone = "base_gone"
	reasonReopened = "reopened" // removing only: starts again after the last delete
)

// Why an event changed nothing.
const (
	ignoredRepeat   = "already received"
	ignoredNotSetUp = "previews are not set up for this repository"
	ignoredOff      = "previews are switched off"
	ignoredFork     = "previews of forks are off"
	ignoredOlder    = "an event that is newer was already counted"
	ignoredEnded    = "this preview starts again only when the pull request is reopened"
	ignoredFull     = "too many previews of this project wait"
	ignoredNothing  = "nothing changes"
)

// EventOut says what previews.event did.
type EventOut struct {
	Recorded bool   `json:"recorded"`
	Ignored  string `json:"ignored,omitempty"`
}

// previewRow is what previews.event reads and writes of a row.
type previewRow struct {
	id                              int64
	state, reason, headRef, head    string
	eventAt, approved, expires      string
	fork, hasProject, hasRead       bool
	wasClosed, clearApproval, isNew bool
}

type eventSettings struct {
	project              int64
	name, provider, repo string
	enabled, forks       bool
	maxAgeDays           int
	installation         sql.NullInt64
	githubRepo           sql.NullString
}

// sameRepository: the settings still name the repository whose proof the delivery passed.
func sameRepository(s eventSettings, in webhook.PullInput) bool {
	if s.provider == "github" {
		return strings.EqualFold(s.githubRepo.String, in.Repo) && s.installation.Int64 == in.Installation
	}
	return webhook.RepoKey(s.repo) == in.Repo
}

// statusTarget is where the statuses of a preview go, taken from the settings and never
// from a payload.
func statusTarget(provider, repoURL, githubRepo string) (host, repo string) {
	if provider == "github" {
		return "github.com", githubRepo
	}
	host, repo, _ = strings.Cut(webhook.RepoKey(repoURL), "/")
	return host, repo
}

func (d Deps) event(ctx context.Context, in webhook.PullInput) (EventOut, error) {
	var out EventOut
	var id int64
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		out, id = EventOut{}, 0
		var s eventSettings
		err := tx.QueryRowContext(ctx, `SELECT x.project_id, j.name, x.provider, x.repo_url, x.enabled, x.forks, x.max_age_days, x.github_installation, x.github_repo
			FROM preview_settings x JOIN projects j ON j.id = x.project_id WHERE j.name = ?`, in.Project).
			Scan(&s.project, &s.name, &s.provider, &s.repo, &s.enabled, &s.forks, &s.maxAgeDays, &s.installation, &s.githubRepo)
		if errors.Is(err, sql.ErrNoRows) || err == nil && s.provider != in.Provider {
			out.Ignored = ignoredNotSetUp
			return nil
		}
		if err != nil {
			return err
		}
		if !sameRepository(s, in) {
			out.Ignored = ignoredNotSetUp
			return nil
		}
		now := d.now().UTC()
		ts := now.Format(webhook.PullTimeLayout)
		if in.UpdatedAt > now.Add(maxAhead).Format(webhook.PullTimeLayout) {
			return actions.InvalidInput("the pull request's time is in the future")
		}
		source := webhook.PullSource(s.project, in.Fork)
		for _, delivery := range in.Deliveries {
			var seen bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM webhook_deliveries WHERE source = ? AND delivery = ? AND expires_at > ?)`, source, delivery, ts).Scan(&seen); err != nil {
				return err
			}
			if seen {
				out.Ignored = ignoredRepeat
				return nil
			}
		}
		row, err := readRow(ctx, tx, s.name, in.Number)
		if err != nil {
			return err
		}
		next, ignored := decide(row, s, in, now)
		if ignored == "" && next.state == "waiting" && (next.isNew || next.wasClosed) {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM previews WHERE base_project = ? AND state IN ('waiting', 'limit')`, s.name).Scan(&n); err != nil {
				return err
			}
			if n >= maxWaiting {
				ignored = ignoredFull
			}
		}
		out.Ignored = ignored
		// An event that changes nothing but was looked at is remembered too, so that it
		// takes its place in the quota.
		if ignored != "" && ignored != ignoredFull && ignored != ignoredOlder && ignored != ignoredEnded && ignored != ignoredNothing {
			return nil
		}
		// The delivery: expired ones go first, lazily, as for every other source.
		if _, err := tx.ExecContext(ctx, `DELETE FROM webhook_deliveries WHERE rowid IN (SELECT rowid FROM webhook_deliveries WHERE source = ? AND expires_at <= ? LIMIT 500)`, source, ts); err != nil {
			return err
		}
		var held int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM webhook_deliveries WHERE source = ? AND expires_at > ?`, source, ts).Scan(&held); err != nil {
			return err
		}
		if held+len(in.Deliveries) > webhook.PullQuota {
			return actions.RateLimited("too many pull request events; try again later")
		}
		for _, delivery := range in.Deliveries {
			if _, err := tx.ExecContext(ctx, `INSERT INTO webhook_deliveries(source, delivery, expires_at) VALUES (?, ?, ?)
				ON CONFLICT(source, delivery) DO UPDATE SET expires_at = excluded.expires_at`, source, delivery, now.Add(webhook.PullTTL).Format(webhook.PullTimeLayout)); err != nil {
				return err
			}
		}
		if ignored != "" {
			return nil
		}
		if id, err = writeRow(ctx, tx, next, s, in, ts); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE preview_settings SET hook_last_used_at = ? WHERE project_id = ?`, ts, s.project); err != nil {
			return err
		}
		out.Recorded = true
		return nil
	})
	if err != nil {
		return EventOut{}, err
	}
	// After the commit. A failure leaves the row; Settle runs again at a start and daily.
	if id != 0 && d.Settle != nil {
		// Also when the sender has gone: the delivery counts as received by now.
		if err := d.Settle(context.WithoutCancel(ctx), id); err != nil {
			d.log().Warn("a preview could not be moved on", "preview", id, "err", agent.CleanText(err.Error(), 200))
		}
	}
	return out, nil
}

func (d Deps) log() *slog.Logger {
	if d.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return d.Log
}

// readRow is the preview's row, nil when there is none.
func readRow(ctx context.Context, tx *sql.Tx, base string, number int) (*previewRow, error) {
	var r previewRow
	var reason, approved sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT id, state, reason_code, fork, head_ref, head_sha, event_at, approved_sha, expires_at, project_id IS NOT NULL, read_sha IS NOT NULL
		FROM previews WHERE base_project = ? AND number = ?`, base, number).
		Scan(&r.id, &r.state, &reason, &r.fork, &r.headRef, &r.head, &r.eventAt, &approved, &r.expires, &r.hasProject, &r.hasRead)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.reason, r.approved = reason.String, approved.String
	return &r, nil
}

// decide is the table of "Events": what the event makes of the row (nil: none yet). A
// non-empty text says why nothing is written.
func decide(row *previewRow, s eventSettings, in webhook.PullInput, now time.Time) (previewRow, string) {
	closing := in.Action == webhook.PullClosed
	expires := now.AddDate(0, 0, s.maxAgeDays).Format(webhook.PullTimeLayout)
	// What a new or restarted preview waits for.
	start := func(fork bool, approved string) string {
		if fork && approved != in.HeadSHA {
			return "waiting"
		}
		return "creating"
	}
	if row == nil {
		switch {
		case !s.enabled:
			return previewRow{}, ignoredOff
		case in.Fork && !s.forks:
			return previewRow{}, ignoredFork
		}
		r := previewRow{isNew: true, fork: in.Fork, headRef: in.HeadRef, head: in.HeadSHA, eventAt: in.UpdatedAt, expires: expires, state: start(in.Fork, "")}
		if closing {
			// Kept, so that an event from before the close that arrives after it starts nothing.
			r.state, r.reason = "closed", reasonClosed
		}
		return r, ""
	}
	r := *row
	ended := r.state == "closed" || r.state == "removing"
	switch {
	case in.UpdatedAt < r.eventAt:
		return r, ignoredOlder
	case in.UpdatedAt == r.eventAt && !closing && ended && r.reason == reasonClosed:
		return r, ignoredOlder // at the same time a close wins
	}
	r.eventAt = in.UpdatedAt
	if closing {
		if r.fork || !in.Fork { // an own branch never takes a name that was not checked
			r.headRef = in.HeadRef
		}
		r.head = in.HeadSHA // the newest commit we were told of
		switch {
		case ended:
			r.reason = reasonClosed // from now on only a reopen brings it back
		case (r.state == "waiting" || r.state == "limit") && !r.hasProject && r.approved == "" && !r.hasRead:
			r.state, r.reason = "closed", reasonClosed // nothing to delete
		default:
			r.state, r.reason = "removing", reasonClosed
		}
		if r == *row {
			return r, ignoredNothing
		}
		return r, ""
	}
	// Forks can be switched off after a row was made, and a row of an own branch never
	// becomes a fork's: its branch name goes into a git ref.
	switch {
	case !s.enabled:
		return r, ignoredOff
	case r.fork && !s.forks, in.Fork && !r.fork:
		return r, ignoredFork
	}
	pushed := in.HeadSHA != r.head
	if ended {
		reopened := in.Action == webhook.PullReopened
		switch r.reason {
		case reasonAge, reasonRestored:
			if !reopened && !(in.Action == webhook.PullUpdated && pushed) {
				return r, ignoredEnded
			}
		case reasonBaseGone, reasonReopened:
		default: // closed, removed
			if !reopened {
				return r, ignoredEnded
			}
		}
		r.headRef, r.head, r.expires = in.HeadRef, in.HeadSHA, expires
		if r.state == "removing" {
			r.reason = reasonReopened // after the last delete
			if r == *row {
				return r, ignoredNothing
			}
			return r, ""
		}
		// An approval ends with its preview: a fork that is reopened is approved anew.
		if r.fork && !r.hasProject {
			r.approved, r.clearApproval = "", true
		}
		r.state, r.reason, r.wasClosed = start(r.fork, r.approved), "", true
		return r, ""
	}
	if pushed {
		r.headRef, r.head, r.expires, r.state = in.HeadRef, in.HeadSHA, expires, start(r.fork, r.approved)
	}
	if r == *row {
		return r, ignoredNothing
	}
	return r, ""
}

func writeRow(ctx context.Context, tx *sql.Tx, r previewRow, s eventSettings, in webhook.PullInput, ts string) (int64, error) {
	var closedAt, reason any
	if r.state == "closed" {
		closedAt = ts
	}
	if r.reason != "" {
		reason = r.reason
	}
	if r.isNew {
		host, repo := statusTarget(s.provider, s.repo, s.githubRepo.String)
		res, err := tx.ExecContext(ctx, `INSERT INTO previews(base_project, number, state, reason_code, fork, head_ref, head_sha, event_at, provider, status_host, status_repo, status_installation, expires_at, created_at, updated_at, closed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			s.name, in.Number, r.state, reason, r.fork, r.headRef, r.head, r.eventAt, s.provider, host, repo, s.installation, r.expires, ts, ts, closedAt)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	// reason is the sentence that goes with a state; a new state has none yet. A new commit
	// starts the count of retries again, except for a fork, whose approval does that.
	_, err := tx.ExecContext(ctx, `UPDATE previews SET state = ?1, reason_code = ?2,
		reason = CASE WHEN state = ?1 AND head_sha = ?3 THEN reason END,
		retries = CASE WHEN head_sha = ?3 OR fork = 1 THEN retries ELSE 0 END,
		head_sha = ?3, head_ref = ?4, event_at = ?5, expires_at = ?6, updated_at = ?7,
		closed_at = CASE WHEN ?1 = 'closed' THEN ifnull(closed_at, ?7) END
		WHERE id = ?8`, r.state, reason, r.head, r.headRef, r.eventAt, r.expires, ts, r.id)
	if err != nil {
		return 0, err
	}
	if r.clearApproval {
		if _, err := tx.ExecContext(ctx, `UPDATE previews SET approved_sha = NULL, approved_by = NULL, approved_at = NULL WHERE id = ?`, r.id); err != nil {
			return 0, err
		}
	}
	return r.id, nil
}
