package domainstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// The restart budget, the pause and resume jobs, the event trigger and the retry rule
// (plan 0006 D10a, step 7). Everything here is database work; the control plane's
// route code decides when it runs (under the route lock, before a load).

// D10a constants.
const (
	// RestartLimit is how many restarts a name may have inside RestartWindow before a
	// third load pauses it. RestartWindow is Let's Encrypt's hour plus a 10-minute margin.
	RestartLimit  = 2
	RestartWindow = 70 * time.Minute
	// FailureLimit is P: failures in FailureWindow that make the event trigger ask for a pause.
	FailureLimit  = 2
	FailureWindow = time.Hour
	// RetryAfterCap caps a rate limit's retry-after in paused_until.
	RetryAfterCap = 7 * 24 * time.Hour
	// PauseBoundary is what paused_until is rounded up to.
	PauseBoundary = 15 * time.Minute
	// MaxFailTimes is how many failure times a row keeps.
	MaxFailTimes = 5
)

// Backoff is the time a pause lasts at least, by the streak before it: 1 h, 4 h, then 24 h.
func Backoff(streak int) time.Duration {
	switch {
	case streak <= 0:
		return time.Hour
	case streak == 1:
		return 4 * time.Hour
	}
	return 24 * time.Hour
}

func parseT(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(TimeLayout, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

// parseStrictT is parseT that says when a non-empty value is malformed, for the places
// where a zero time would be read as a real date (an expired certificate).
func parseStrictT(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, errors.New("domainstore: empty date")
	}
	t, err := time.Parse(TimeLayout, s)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

func fmtT(t time.Time) string { return t.UTC().Format(TimeLayout) }

func roundUp(t time.Time) time.Time {
	t = t.UTC()
	r := t.Truncate(PauseBoundary)
	if r.Before(t) {
		r = r.Add(PauseBoundary)
	}
	return r
}

// PausedUntil is D10a's paused_until: the latest of the restart window's end, the
// failure window's end, the CA's retry-after (capped at 7 days) and now plus the
// back-off for the streak, rounded up to the next 15-minute boundary.
func PausedUntil(now time.Time, restarts, fails []time.Time, retryAfter time.Time, streak int) time.Time {
	until := now.Add(Backoff(streak))
	if len(restarts) >= RestartLimit {
		if e := restarts[len(restarts)-RestartLimit].Add(RestartWindow); e.After(until) {
			until = e
		}
	}
	if len(fails) >= FailureLimit {
		if e := fails[len(fails)-FailureLimit].Add(FailureWindow); e.After(until) {
			until = e
		}
	}
	if !retryAfter.IsZero() {
		ra := retryAfter
		if c := now.Add(RetryAfterCap); ra.After(c) {
			ra = c
		}
		if ra.After(until) {
			until = ra
		}
	}
	return roundUp(until)
}

func failTimes(js string) []time.Time {
	var raw []string
	if json.Unmarshal([]byte(js), &raw) != nil {
		return nil
	}
	var out []time.Time
	for _, r := range raw {
		if t := parseT(r); !t.IsZero() {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

func recent(ts []time.Time, now time.Time, w time.Duration) []time.Time {
	var out []time.Time
	for _, t := range ts {
		if !t.Before(now.Add(-w)) {
			out = append(out, t)
		}
	}
	return out
}

func restartsTx(ctx context.Context, tx *sql.Tx, name string, now time.Time) ([]time.Time, error) {
	rows, err := tx.QueryContext(ctx, `SELECT at FROM acme_restart_log WHERE name = ? AND at >= ? ORDER BY at`, name, fmtT(now.Add(-RestartWindow)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []time.Time
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		out = append(out, parseT(a))
	}
	return out, rows.Err()
}

// Restarts returns the restart times recorded for name inside the window.
func (s *Store) Restarts(ctx context.Context, name string) ([]time.Time, error) {
	key, err := dbName(name)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.R.QueryContext(ctx, `SELECT at FROM acme_restart_log WHERE name = ? AND at >= ? ORDER BY at`, key, fmtT(s.Now().Add(-RestartWindow)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []time.Time
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		out = append(out, parseT(a))
	}
	return out, rows.Err()
}

// pauseTx pauses one automatic name: acme_paused = 1, paused_until, streak + 1. A name
// that is not an automatic, unpaused domain row is left alone. It reports whether it
// paused anything.
func (s *Store) pauseTx(ctx context.Context, tx *sql.Tx, name string, now time.Time) (bool, error) {
	var streak int
	var ft string
	var retry sql.NullString
	var le int
	err := tx.QueryRowContext(ctx, `SELECT acme_pause_streak, cert_fail_times, cert_retry_after, acme_le_paused FROM domains
		WHERE name = ? AND cert_source = 'acme' AND acme_paused = 0`, name).Scan(&streak, &ft, &retry, &le)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var until any
	var resumeAt time.Time
	if le == 0 { // Let's Encrypt's own pause is never resumed on a timer
		rs, err := restartsTx(ctx, tx, name, now)
		if err != nil {
			return false, err
		}
		resumeAt = PausedUntil(now, rs, recent(failTimes(ft), now, FailureWindow), parseT(retry.String), streak)
		until = fmtT(resumeAt)
	}
	if _, err = tx.ExecContext(ctx, `UPDATE domains SET acme_paused = 1, acme_pause_streak = acme_pause_streak + 1, paused_until = ? WHERE name = ?`, until, name); err != nil {
		return false, err
	}
	// The resume row is committed with the pause: a paused name always has one coming.
	if !resumeAt.IsZero() {
		if err := s.enqueue(ctx, tx, JobResume, resumeAt); err != nil {
			return false, err
		}
	}
	return true, nil
}

// BudgetResult is what RunBudget did.
type BudgetResult struct {
	Paused   []string // names the budget paused (they must be left out of the load)
	Recorded []string // names whose restart was recorded
}

// RunBudget is D10a's restart budget for one load, for the automatic names that have
// no present certificate (the caller decides which). In one write transaction,
// committed before the load: rows older than the window are deleted; a name with
// RestartLimit restarts inside it is paused, any other gets a row for this load.
func (s *Store) RunBudget(ctx context.Context, names []string) (BudgetResult, error) {
	var res BudgetResult
	if len(names) == 0 {
		return res, nil
	}
	uniq := map[string]bool{}
	for _, n := range names {
		uniq[n] = true
	}
	sorted := make([]string, 0, len(uniq))
	for n := range uniq {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	now := s.Now().UTC()
	err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		res = BudgetResult{}
		if _, err := tx.ExecContext(ctx, `DELETE FROM acme_restart_log WHERE at < ?`, fmtT(now.Add(-RestartWindow))); err != nil {
			return err
		}
		for _, n := range sorted {
			rs, err := restartsTx(ctx, tx, n, now)
			if err != nil {
				return err
			}
			if len(rs) >= RestartLimit {
				ok, err := s.pauseTx(ctx, tx, n, now)
				if err != nil {
					return err
				}
				if ok {
					res.Paused = append(res.Paused, n)
				}
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO acme_restart_log(name, at) VALUES (?, ?)`, n, fmtT(now)); err != nil {
				return err
			}
			res.Recorded = append(res.Recorded, n)
		}
		return nil
	})
	if err == nil && len(res.Paused) > 0 {
		s.wake()
	}
	return res, err
}

// RecordRestarts adds n more restart rows for each name: the extra loads one
// proxy_apply made (bind-isolation retries, the fallback, the restore load). It never
// pauses; the next load's budget does.
func (s *Store) RecordRestarts(ctx context.Context, names []string, n int) error {
	if n <= 0 || len(names) == 0 {
		return nil
	}
	if n > 1000 {
		n = 1000
	}
	now := fmtT(s.Now())
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, name := range names {
			for i := 0; i < n; i++ {
				if _, err := tx.ExecContext(ctx, `INSERT INTO acme_restart_log(name, at) VALUES (?, ?)`, name, now); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// PauseEligible is the body of domains.pause_acme: it pauses, in one transaction,
// every eligible name. Eligible: an automatic domain, not paused, with no present
// certificate (present says which have one), no certificate obtained after its last
// failure, and either the failure count of P in the rolling hour, a rate limit with a
// retry-after in the future, RestartLimit restarts inside the window, or Let's
// Encrypt's own pause. It returns the names it paused.
func (s *Store) PauseEligible(ctx context.Context, present map[string]bool) ([]string, error) {
	var out []string
	now := s.Now().UTC()
	err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		out = nil
		rows, err := tx.QueryContext(ctx, `SELECT name, cert_fail_times, cert_error_code, cert_retry_after, cert_obtained_at, acme_le_paused
			FROM domains WHERE cert_source = 'acme' AND acme_paused = 0 AND kind <> 'panel' AND via <> 'tunnel' AND served_by_id IS NULL
			AND ifnull(service_id, 0) NOT IN (SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.server_name IS NOT NULL)`)
		if err != nil {
			return err
		}
		type cand struct {
			name, ft, code string
			retry, obt     sql.NullString
			le             int
		}
		var cs []cand
		for rows.Next() {
			var c cand
			var code sql.NullString
			if err := rows.Scan(&c.name, &c.ft, &code, &c.retry, &c.obt, &c.le); err != nil {
				rows.Close()
				return err
			}
			c.code = code.String
			cs = append(cs, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, c := range cs {
			if present[c.name] {
				continue
			}
			fails := failTimes(c.ft)
			if obt := parseT(c.obt.String); !obt.IsZero() && len(fails) > 0 && obt.After(fails[len(fails)-1]) {
				continue // a certificate came after the failure that queued this
			}
			rs, err := restartsTx(ctx, tx, c.name, now)
			if err != nil {
				return err
			}
			rl := c.code == domains.CodeRateLimited && parseT(c.retry.String).After(now)
			if !(c.le == 1 || rl || len(recent(fails, now, FailureWindow)) >= FailureLimit || len(rs) >= RestartLimit) {
				continue
			}
			ok, err := s.pauseTx(ctx, tx, c.name, now)
			if err != nil {
				return err
			}
			if ok {
				out = append(out, c.name)
			}
		}
		return nil
	})
	if err == nil && len(out) > 0 {
		s.wake()
	}
	return out, err
}

// ResumeDue is the body of domains.resume_acme: every name whose paused_until has
// passed (and that Let's Encrypt did not pause) is resumed in one transaction, its
// "Setting up" clock restarted. next is the earliest paused_until still to come.
func (s *Store) ResumeDue(ctx context.Context) (resumed []string, next time.Time, ok bool, err error) {
	now := s.Now().UTC()
	err = s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		resumed, ok, next = nil, false, time.Time{}
		rows, err := tx.QueryContext(ctx, `UPDATE domains SET acme_paused = 0, acme_started_at = ?
			WHERE acme_paused = 1 AND acme_le_paused = 0 AND cert_source = 'acme' AND paused_until IS NOT NULL AND paused_until <= ? RETURNING name`, fmtT(now), fmtT(now))
		if err != nil {
			return err
		}
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				return err
			}
			resumed = append(resumed, n)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		var v sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT MIN(paused_until) FROM domains WHERE acme_paused = 1 AND acme_le_paused = 0 AND cert_source = 'acme' AND paused_until IS NOT NULL`).Scan(&v); err != nil {
			return err
		}
		if v.Valid {
			next, ok = parseT(v.String), true
			if err := s.enqueue(ctx, tx, JobResume, next); err != nil { // the next one, in the same commit
				return err
			}
		}
		return nil
	})
	if err == nil && ok {
		s.wake()
	}
	sort.Strings(resumed)
	return
}

// NextResume is the earliest paused_until of a name a timer may resume.
func (s *Store) NextResume(ctx context.Context) (time.Time, bool, error) {
	var v sql.NullString
	if err := s.DB.R.QueryRowContext(ctx, `SELECT MIN(paused_until) FROM domains WHERE acme_paused = 1 AND acme_le_paused = 0 AND cert_source = 'acme' AND paused_until IS NOT NULL`).Scan(&v); err != nil {
		return time.Time{}, false, err
	}
	if !v.Valid {
		return time.Time{}, false, nil
	}
	return parseT(v.String), true, nil
}

// RetryRefused says when "Try again now" becomes available.
type RetryRefused struct {
	Until  time.Time
	Reason string // "rate_limit" or "restart_window"
}

func (e *RetryRefused) Error() string {
	return fmt.Sprintf("try again is not available until %s UTC", e.Until.UTC().Format("2006-01-02 15:04"))
}

// ErrNotPaused is "Try again now" on a name no pause has taken out of the config.
var ErrNotPaused = errors.New("domainstore: this domain is not paused")

// Retry is the database half of domains.retry: it makes a paused name due now (and
// clears Let's Encrypt's pause flag and the streak), after checking that a resume would
// not be paused again at once: the rate-limit window must be over and the name must
// have fewer than RestartLimit restarts in the window. The caller enqueues the resume.
func (s *Store) Retry(ctx context.Context, name string) error {
	key, err := dbName(name)
	if err != nil {
		return err
	}
	now := s.Now().UTC()
	err = s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var paused, le int
		var code, retry sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT acme_paused, acme_le_paused, cert_error_code, cert_retry_after FROM domains WHERE name = ? AND kind <> 'panel' AND cert_source = 'acme'`, key).Scan(&paused, &le, &code, &retry)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if paused == 0 && le == 0 {
			return ErrNotPaused
		}
		if ra := parseT(retry.String); code.String == domains.CodeRateLimited && ra.After(now) {
			return &RetryRefused{Until: ra, Reason: "rate_limit"}
		}
		rs, err := restartsTx(ctx, tx, key, now)
		if err != nil {
			return err
		}
		if len(rs) >= RestartLimit {
			return &RetryRefused{Until: rs[len(rs)-RestartLimit].Add(RestartWindow), Reason: "restart_window"}
		}
		if _, err = tx.ExecContext(ctx, `UPDATE domains SET paused_until = ?, acme_pause_streak = 0, acme_le_paused = 0, acme_paused = 1 WHERE name = ?`, fmtT(now), key); err != nil {
			return err
		}
		return s.enqueue(ctx, tx, JobResume, now) // due now, committed with the change
	})
	if err == nil {
		s.wake()
	}
	return err
}

// CertEvent is what the agent's callback hands over (internal/agent/proxy.CertEvent,
// copied so this package does not import the agent).
type CertEvent struct {
	Obtained    bool
	Identifier  string
	Renewal     bool
	At          time.Time
	Issuer      string
	ProblemType string
	Detail      string
}

// EventOutcome is what RecordCertEvent learned.
type EventOutcome struct {
	Known     bool // the identifier is a domain row
	WantPause bool // the event trigger asks for the install-wide pause job
}

// RecordCertEvent writes one certificate event on the domain's row (D7, D10a). It
// never stores more than the classified code, the cleaned detail and times, and it
// never reads a path or a key. An event for an upload domain or an unknown name is
// ignored (an upload is never sent to a CA).
func (s *Store) RecordCertEvent(ctx context.Context, ev CertEvent) (EventOutcome, error) {
	key, err := dbName(ev.Identifier)
	if err != nil {
		return EventOutcome{}, nil
	}
	at := ev.At.UTC()
	if at.IsZero() {
		at = s.Now().UTC()
	}
	now := s.Now().UTC()
	var out EventOutcome
	err = s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		out = EventOutcome{}
		var ft string
		var paused, le int
		var src, kind, challenge string
		err := tx.QueryRowContext(ctx, `SELECT cert_source, cert_fail_times, acme_paused, acme_le_paused, kind, coalesce(challenge, '') FROM domains WHERE name = ?`, key).Scan(&src, &ft, &paused, &le, &kind, &challenge)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out.Known = true
		if src != SourceACME {
			return nil
		}
		if ev.Obtained {
			// A certificate resets the streak, the failures and the errors (D10a).
			_, err := tx.ExecContext(ctx, `UPDATE domains SET cert_obtained_at = ?, cert_error_code = NULL, cert_error_detail = NULL, cert_error_at = NULL,
				cert_retry_after = NULL, cert_fail_times = '[]', acme_pause_streak = 0, acme_le_paused = 0 WHERE name = ?`, fmtT(at), key)
			if err == nil && kind == KindPanel {
				_, err = tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, MetaPanelRedirectFailedAt)
			}
			return err
		}
		p := domains.ClassifyProblem(ev.ProblemType, ev.Detail)
		code := p.Code
		if !domains.IsDNSCheckCode(code) && challenge == "dns" && ev.ProblemType == "" {
			code = domains.CodeDNSFailed // no more is known
		}
		if domains.IsDNSCheckCode(code) {
			// A DNS check that failed before Let's Encrypt said anything: it is shown, and
			// neither counts towards a pause nor asks for one (plan 0041). The gaps between
			// tries still grow (certmagic's back-off), and the restart budget still holds.
			_, err := tx.ExecContext(ctx, `UPDATE domains SET cert_error_code = ?, cert_error_detail = NULL, cert_error_at = ?, cert_retry_after = NULL WHERE name = ?`,
				code, fmtT(at), key)
			return err
		}
		fails := append(failTimes(ft), at)
		sort.Slice(fails, func(i, j int) bool { return fails[i].Before(fails[j]) })
		if len(fails) > MaxFailTimes {
			fails = fails[len(fails)-MaxFailTimes:]
		}
		strs := make([]string, len(fails))
		for i, f := range fails {
			strs[i] = fmtT(f)
		}
		js, _ := json.Marshal(strs)
		var retry any
		if !p.RetryAfter.IsZero() {
			retry = fmtT(p.RetryAfter)
		}
		leFlag := le
		if p.LEPaused {
			leFlag = 1
		}
		detail := p.Detail
		if p.LEPaused {
			detail = "Let's Encrypt paused this name for this server's account. Portal: " + p.Portal
		}
		detail = domains.CutText(detail, domains.MaxEventDetail)
		if _, err := tx.ExecContext(ctx, `UPDATE domains SET cert_error_code = ?, cert_error_detail = ?, cert_error_at = ?, cert_retry_after = ?, cert_fail_times = ?, acme_le_paused = ? WHERE name = ?`,
			p.Code, detail, fmtT(at), retry, string(js), leFlag, key); err != nil {
			return err
		}
		// The panel domain is budgeted like an app name (the restart budget pauses it,
		// Revision 10 review fixes), but this event trigger never queues a pause job for it:
		// only its error is recorded here.
		// The panel domain's redirect rule (D14) needs the last failure of kind unauthorized,
		// dns or connection to survive a later error of another kind (a rate limit): it is
		// kept apart from the row's last error, until a certificate is obtained or the
		// panel domain changes.
		if kind == KindPanel && (p.Code == domains.CodeUnauthorized || p.Code == domains.CodeDNS || p.Code == domains.CodeConnection) {
			if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value
				WHERE excluded.value > meta.value`, MetaPanelRedirectFailedAt, fmtT(at)); err != nil {
				return err
			}
		}
		if paused == 0 && kind != KindPanel {
			rl := p.Code == domains.CodeRateLimited && p.RetryAfter.After(now)
			out.WantPause = p.LEPaused || rl || len(recent(fails, now, FailureWindow)) >= FailureLimit
		}
		if out.WantPause {
			// Debounced two minutes, at most one queued, committed with the event.
			return s.enqueue(ctx, tx, JobPause, now.Add(2*time.Minute))
		}
		return nil
	})
	if err == nil && out.WantPause {
		s.wake()
	}
	return out, err
}

// ResetStreakFor clears the pause streak of the named domains that have one: a present
// certificate (or any admin action) ends the back-off (D10a). It reads first, so a load
// with nothing to reset writes nothing.
func (s *Store) ResetStreakFor(ctx context.Context, names []string) error {
	var todo []string
	for _, n := range names {
		var streak int
		err := s.DB.R.QueryRowContext(ctx, `SELECT acme_pause_streak FROM domains WHERE name = ?`, n).Scan(&streak)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if streak > 0 {
			todo = append(todo, n)
		}
	}
	if len(todo) == 0 {
		return nil
	}
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, n := range todo {
			if _, err := tx.ExecContext(ctx, `UPDATE domains SET acme_pause_streak = 0 WHERE name = ?`, n); err != nil {
				return err
			}
		}
		return nil
	})
}

// FormatForTest renders a time the way the table stores it (tests of other packages
// write paused_until by hand).
func FormatForTest(t time.Time) string { return fmtT(t) }

// LastRestart is the newest restart row of name (any age), or the zero time.
func (s *Store) LastRestart(ctx context.Context, name string) (time.Time, error) {
	var v sql.NullString
	if err := s.DB.R.QueryRowContext(ctx, `SELECT MAX(at) FROM acme_restart_log WHERE name = ?`, name).Scan(&v); err != nil {
		return time.Time{}, err
	}
	return parseT(v.String), nil
}

// ClearObtained forgets that any certificate was obtained, for every automatic domain:
// the ACME directory changed (step 8), so what the database remembers is not what the
// new CA would give. Boot then counts every name again.
func (s *Store) ClearObtained(ctx context.Context) error {
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE domains SET cert_obtained_at = NULL WHERE cert_source = 'acme'`)
		return err
	})
}

// SyncCA records which certificate authority the stored certificates come from (cur is
// the directory and issuer flags, "dir|issuer"; no record counts as Let's Encrypt
// production, "|"). When it differs from the last start's, every obtained mark is
// forgotten and the new value is recorded in the same write transaction, so a crash
// between the two cannot leave the marks cleared and the record stale, or the other way
// round. A record that cannot be read counts as a change: spending restart budget again
// is the safe direction. It reports whether the marks were cleared.
func (s *Store) SyncCA(ctx context.Context, cur string) (bool, error) {
	const key = "acme_ca_seen"
	changed := false
	err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var seen sql.NullString
		prev := "|"
		if err := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&seen); err == nil {
			prev = seen.String
		} else if !errors.Is(err, sql.ErrNoRows) {
			prev = "?" // unreadable: treat as changed
		}
		if prev == cur {
			if !seen.Valid { // first record under the default CA
				_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO meta(key, value) VALUES (?, ?)`, key, cur)
				return err
			}
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE domains SET cert_obtained_at = NULL WHERE cert_source = 'acme'`); err != nil {
			return err
		}
		changed = true
		_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, cur)
		return err
	})
	return changed && err == nil, err
}
