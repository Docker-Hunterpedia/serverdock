package autoupdate

import (
	"context"
	"database/sql"
	"errors"
	"time"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Settle is how long a candidate must have been seen before it may be deployed (plan
// 0021 D4). It is a variable only so tests can shorten it; it is not a setting.
var Settle = 24 * time.Hour

// Outcomes of an update (plan 0021 D11).
const (
	OutcomeRunning    = "running"
	OutcomeSucceeded  = "succeeded"
	OutcomeRolledBack = "rolled_back"
	OutcomeFailed     = "failed"
	OutcomeHeld       = "held"
	OutcomeSkipped    = "skipped"
	OutcomeSuperseded = "superseded"
	OutcomeCancelled  = "cancelled"
)

// Policy is one service's auto-update policy row.
type Policy struct {
	ServiceID    int64
	Enabled      bool
	Level        Level
	Window       *Window
	Loud         bool
	ApprovedRepo string
	SetByKind    string
	SetByID      string
	SetAt        int64
	OffReason    string

	PausedAt     int64 // 0: not paused
	PausedReason string
	SkipDigest   string

	CandidateRef        string
	CandidateDigest     string
	CandidateBaseDeploy int64
	CandidateBaseDigest string
	CandidateSeenAt     int64
	CandidateCheckedAt  int64
	CandidateDetail     string

	LastAt      int64
	LastFrom    string
	LastTo      string
	LastOutcome string
	LastDetail  string
	LastDeploy  int64
}

// Querier is the read side of *sql.DB and *sql.Tx.
type Querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Execer is the write side of *sql.Tx.
type Execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// Cols is the policy row's column list, in the order scanPolicy reads it.
const Cols = `service_id, enabled, level, window_start, window_end, window_tz, notify, approved_repo, set_by_kind, set_by_id, set_at,
	off_reason, paused_at, paused_reason, skip_digest, candidate_ref, candidate_digest, candidate_base_deploy_id, candidate_base_digest,
	candidate_seen_at, candidate_checked_at, candidate_detail, last_at, last_from, last_to, last_outcome, last_detail, last_deploy_id`

type rowScanner interface{ Scan(dest ...any) error }

// Scan reads one row selected with Cols.
func Scan(s rowScanner) (Policy, error) {
	var p Policy
	var en int
	var level, tz, notify string
	var ws, we, paused, baseDeploy, seen, checked, lastAt, lastDeploy sql.NullInt64
	var offReason, pausedReason, skip, cref, cdig, cbase, cdetail, lfrom, lto, lout, ldetail sql.NullString
	if err := s.Scan(&p.ServiceID, &en, &level, &ws, &we, &tz, &notify, &p.ApprovedRepo, &p.SetByKind, &p.SetByID, &p.SetAt,
		&offReason, &paused, &pausedReason, &skip, &cref, &cdig, &baseDeploy, &cbase, &seen, &checked, &cdetail,
		&lastAt, &lfrom, &lto, &lout, &ldetail, &lastDeploy); err != nil {
		return Policy{}, err
	}
	p.Enabled, p.Level, p.Loud = en == 1, Level(level), notify == "loud"
	if ws.Valid && we.Valid {
		p.Window = &Window{Start: int(ws.Int64), End: int(we.Int64), TZ: tz}
	}
	p.OffReason, p.PausedAt, p.PausedReason, p.SkipDigest = offReason.String, paused.Int64, pausedReason.String, skip.String
	p.CandidateRef, p.CandidateDigest, p.CandidateBaseDeploy, p.CandidateBaseDigest = cref.String, cdig.String, baseDeploy.Int64, cbase.String
	p.CandidateSeenAt, p.CandidateCheckedAt, p.CandidateDetail = seen.Int64, checked.Int64, cdetail.String
	p.LastAt, p.LastFrom, p.LastTo, p.LastOutcome, p.LastDetail, p.LastDeploy = lastAt.Int64, lfrom.String, lto.String, lout.String, ldetail.String, lastDeploy.Int64
	return p, nil
}

// Load reads a service's policy; nil with no error when it has none.
func Load(ctx context.Context, q Querier, service int64) (*Policy, error) {
	p, err := Scan(q.QueryRowContext(ctx, `SELECT `+Cols+` FROM auto_update_policies WHERE service_id = ?`, service))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// State is the policy as Classify judges it; nil when the policy is off.
func (p *Policy) State() *State {
	if p == nil || !p.Enabled {
		return nil
	}
	return &State{Level: p.Level, Window: p.Window, Loud: p.Loud, ApprovedRepo: p.ApprovedRepo}
}

// Paused reports whether the policy waits for a human.
func (p *Policy) Paused() bool { return p.PausedAt != 0 }

// Running reports whether an auto-update deploy is in flight.
func (p *Policy) Running() bool { return p.LastOutcome == OutcomeRunning }

// HasCandidate reports whether the last check found something to deploy.
func (p *Policy) HasCandidate() bool { return p.CandidateRef != "" && p.CandidateDigest != "" }

// Eligible: the policy is on and not paused, no update of it is in flight, a candidate
// exists that is not on the skip list, and it was found by a check newer than the last
// attempt (a skipped or held service is not considered again until the next daily
// check; plan 0021 D4).
func (p *Policy) Eligible() bool {
	if p == nil || !p.Enabled || p.Paused() || p.Running() || !p.HasCandidate() {
		return false
	}
	if p.SkipDigest != "" && p.SkipDigest == p.CandidateDigest {
		return false
	}
	return p.CandidateCheckedAt > p.LastAt
}

// Due is when an eligible candidate may start: the later of its first sighting plus the
// settle period and the next window opening (now, without a window).
func (p *Policy) Due(now time.Time) (time.Time, bool) {
	if !p.Eligible() {
		return time.Time{}, false
	}
	due := time.Unix(p.CandidateSeenAt, 0).Add(Settle)
	if due.Before(now) {
		due = now
	}
	if p.Window != nil {
		open, ok := p.Window.NextOpen(due)
		if !ok {
			return time.Time{}, false
		}
		due = open
	}
	return due, true
}

// NormaliseRepo is the repository an image reference names, as the policy stores it:
// host and path, the default registry and library/ filled in, no tag or digest.
func NormaliseRepo(ref string) (string, error) {
	r, err := policy.ParseRef(ref)
	if err != nil {
		return "", errors.New("the image reference is not valid")
	}
	return r.Repository(), nil
}

// SameRepo reports whether ref names the policy's approved repository.
func SameRepo(approved, ref string) bool {
	n, err := NormaliseRepo(ref)
	return err == nil && n == approved
}

// ---- writes (inside the caller's write transaction) ----

func nullInt(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Save inserts or replaces the policy's settings (turning it on or changing it), clearing
// a pause and the off reason and keeping the candidate and the last result.
func Save(ctx context.Context, tx Execer, p Policy) error {
	var ws, we any
	tz := "UTC"
	if p.Window != nil {
		ws, we, tz = p.Window.Start, p.Window.End, p.Window.TZ
	}
	notify := "quiet"
	if p.Loud {
		notify = "loud"
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO auto_update_policies(service_id, enabled, level, window_start, window_end, window_tz, notify, approved_repo, set_by_kind, set_by_id, set_at)
		VALUES (?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(service_id) DO UPDATE SET enabled = 1, level = excluded.level, window_start = excluded.window_start, window_end = excluded.window_end,
			window_tz = excluded.window_tz, notify = excluded.notify, approved_repo = excluded.approved_repo, set_by_kind = excluded.set_by_kind,
			set_by_id = excluded.set_by_id, set_at = excluded.set_at, off_reason = NULL, paused_at = NULL, paused_reason = NULL`,
		p.ServiceID, string(p.Level), ws, we, tz, notify, p.ApprovedRepo, p.SetByKind, p.SetByID, p.SetAt)
	return err
}

// TurnOff sets enabled = 0 with a reason; the row stays so the last result is visible.
func TurnOff(ctx context.Context, tx Execer, service int64, reason string) error {
	_, err := tx.ExecContext(ctx, `UPDATE auto_update_policies SET enabled = 0, off_reason = ?, paused_at = NULL, paused_reason = NULL WHERE service_id = ?`,
		nullStr(clip(reason, 512)), service)
	return err
}

// Pause stops applying updates until a human resumes (candidates are still found).
func Pause(ctx context.Context, tx Execer, service int64, reason string, now time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE auto_update_policies SET paused_at = ?, paused_reason = ? WHERE service_id = ?`,
		now.Unix(), clip(reason, 512), service)
	return err
}

// Resume clears a pause; skipDigest, when set, goes on the skip list.
func Resume(ctx context.Context, tx Execer, service int64, skipDigest string) error {
	_, err := tx.ExecContext(ctx, `UPDATE auto_update_policies SET paused_at = NULL, paused_reason = NULL, skip_digest = COALESCE(?, skip_digest) WHERE service_id = ?`,
		nullStr(skipDigest), service)
	return err
}

// clip cuts s to n bytes on a rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// Clip is clip for other packages' fixed texts.
func Clip(s string, n int) string { return clip(s, n) }
