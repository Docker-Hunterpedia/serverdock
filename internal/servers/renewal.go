package servers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

// Certificate renewal in the registry (plan 0033, ADR 0032). The registry stays the only writer
// of the servers table: the hub asks it to issue a next certificate, to promote it once a session
// that presented it has passed the re-check, and to record the takeover signals.

const (
	// NextLifetime is how long an unused next certificate is accepted (D5: review item 5).
	NextLifetime = 7 * 24 * time.Hour
	// RenewalGap is the least time between two issuances while one is unused (D1 condition 6).
	RenewalGap = 24 * time.Hour
	// ReplacedGrace is how long after a promotion the old serial may still be presented before it
	// counts as a takeover signal (D4): the real agent switches within seconds.
	ReplacedGrace = 15 * time.Minute
	// SignalDedupe is how often the same signal is written again.
	SignalDedupe = time.Hour
	// PauseFor is how long a confirmed takeover signal pauses renewal (D4).
	PauseFor = 24 * time.Hour
)

// ErrRenewalPending: a next certificate was issued less than RenewalGap ago and has not been used.
var ErrRenewalPending = errors.New("servers: a renewal was issued and is not finished yet")

// ErrRenewalPaused: a confirmed takeover signal paused renewal (D4), seen again inside the issue.
var ErrRenewalPaused = errors.New("servers: renewal is paused by a takeover signal")

// ErrNotEnrolled: the row is not an enrolled server (revoked, re-enrolled meanwhile, or gone).
var ErrNotEnrolled = errors.New("servers: the server is not enrolled")

// CertKind says which of a server's certificates a presented one is.
type CertKind int

const (
	CertNone    CertKind = iota // not registered
	CertCurrent                 // the certificate in cert_serial
	CertNext                    // an issued, unexpired next certificate
)

// CertAuth is what AuthenticateCert found.
type CertAuth struct {
	Name    string // the stored spelling
	Kind    CertKind
	Current string // the row's current serial (what a promotion compares against)
}

// AuthenticateCert is Authenticate that also says which certificate matched: the current one,
// before its cert_not_after, or an issued next one that is younger than NextLifetime (an expired
// next is refused). The hub asks before every op too, so a session ends with its certificate
// (ADR 0032 decision 6 allows no grace); a time that cannot be read refuses.
func (r *Registry) AuthenticateCert(ctx context.Context, name, serial, sha string) (CertAuth, error) {
	var stored, cur, curSHA string
	var notAfter, nextSerial, nextSHA, nextIssued, nextBase sql.NullString
	err := r.DB.R.QueryRowContext(ctx, `SELECT name, cert_serial, cert_sha256, cert_not_after, next_serial, next_sha256, next_issued_at, next_base_serial FROM servers WHERE name = ? AND state = 'enrolled'`,
		name).Scan(&stored, &cur, &curSHA, &notAfter, &nextSerial, &nextSHA, &nextIssued, &nextBase)
	if errors.Is(err, sql.ErrNoRows) {
		return CertAuth{}, nil
	}
	if err != nil {
		return CertAuth{}, err
	}
	if cur == serial && curSHA == sha {
		if t, perr := time.Parse(time.RFC3339, notAfter.String); perr != nil || !r.now().Before(t) {
			return CertAuth{}, nil
		}
		return CertAuth{Name: stored, Kind: CertCurrent, Current: cur}, nil
	}
	// A next is accepted only while the certificate it was issued over is still the current one.
	if nextSerial.Valid && nextSerial.String == serial && nextSHA.String == sha && nextBase.Valid && nextBase.String == cur {
		if t, perr := time.Parse(time.RFC3339, nextIssued.String); perr == nil && r.now().Before(t.Add(NextLifetime)) {
			return CertAuth{Name: stored, Kind: CertNext, Current: cur}, nil
		}
	}
	return CertAuth{}, nil
}

// OwnsSerial reports whether serial is the server's current serial or its issued next one: the
// session of either is the server's session (plan 0033 D3).
func (s Server) OwnsSerial(serial string) bool {
	return serial != "" && (serial == s.CertSerial || serial == s.NextSerial)
}

// NoteOldCert records that the replaced certificate of name was presented again, when that is a
// signal: the serial equals replaced_serial and the promotion was more than ReplacedGrace ago. It
// reports whether a signal was found (it writes at most once an hour). A plain read for every
// other serial.
func (r *Registry) NoteOldCert(ctx context.Context, name, serial string) (found bool, err error) {
	var stored string
	var rep, repAt, seen sql.NullString
	err = r.DB.R.QueryRowContext(ctx, `SELECT name, replaced_serial, replaced_at, old_cert_seen_at FROM servers WHERE name = ? AND state = 'enrolled'`, name).Scan(&stored, &rep, &repAt, &seen)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !rep.Valid || rep.String != serial || serial == "" {
		return false, nil
	}
	at, perr := time.Parse(time.RFC3339, repAt.String)
	now := r.now()
	if perr != nil || now.Sub(at) <= ReplacedGrace {
		return false, nil
	}
	if seen.Valid {
		if t, perr := time.Parse(time.RFC3339, seen.String); perr == nil && now.Sub(t) < SignalDedupe {
			return true, nil
		}
	}
	err = r.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE servers SET old_cert_seen_at = ? WHERE name = ? AND state = 'enrolled' AND replaced_serial = ?`, stamp(now), stored, serial)
		return err
	})
	return err == nil, err
}

// NoteAddr records the address a server connected from. It reports the previous one and whether
// it differs (information only: last_addr and addr_changed_at never pause anything).
func (r *Registry) NoteAddr(ctx context.Context, name, addr string) (prev string, changed bool, err error) {
	err = r.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var stored string
		var cur sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT name, last_addr FROM servers WHERE name = ? AND state = 'enrolled'`, name).Scan(&stored, &cur); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotEnrolled
			}
			return err
		}
		prev = cur.String
		if prev == addr {
			return nil
		}
		changed = prev != ""
		if changed {
			_, err := tx.ExecContext(ctx, `UPDATE servers SET last_addr = ?, addr_changed_at = ? WHERE name = ?`, addr, stamp(r.now()), stored)
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE servers SET last_addr = ? WHERE name = ?`, addr, stored)
		return err
	})
	return prev, changed, err
}

// NoteTakeover records a confirmed concurrent session (two live agents held the name at once).
func (r *Registry) NoteTakeover(ctx context.Context, name string) error {
	return r.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE servers SET takeover_at = ? WHERE name = ? AND state = 'enrolled'`, stamp(r.now()), name)
		return err
	})
}

// PromoteCAS makes the next certificate the current one, only while the row still holds exactly
// the serials the session saw (D3), and the next was issued over this very current one. The commit
// is durable before it returns: the agent starts using the certificate on the strength of it. It
// reports whether a row changed: false means revoked, re-enrolled or promoted meanwhile, and
// nothing was promoted.
func (r *Registry) PromoteCAS(ctx context.Context, name, curSerial, nextSerial string) (bool, error) {
	var n int64
	err := r.DB.WriteTxDurable(ctx, func(tx *sql.Tx) error {
		now := stamp(r.now())
		res, err := tx.ExecContext(ctx, `UPDATE servers SET replaced_serial = cert_serial, replaced_at = ?, cert_serial = next_serial, cert_sha256 = next_sha256,
			cert_not_after = next_not_after, next_serial = NULL, next_sha256 = NULL, next_not_after = NULL, next_base_serial = NULL, next_issued_at = NULL, renewed_at = ?, updated_at = ?
			WHERE name = ? AND state = 'enrolled' AND cert_serial = ? AND next_serial = ? AND next_base_serial = cert_serial`, now, now, now, name, curSerial, nextSerial)
		if err != nil {
			return err
		}
		if n, err = res.RowsAffected(); err != nil || n != 1 {
			return err
		}
		// Plan 0046: a move pins the machine by instance and serial; a renewal is still it.
		for _, q := range []string{
			`UPDATE app_moves SET from_cert_serial = ?1 WHERE from_server = ?2 AND from_cert_serial = ?3 AND state NOT IN ('done', 'failed')`,
			`UPDATE app_moves SET to_cert_serial = ?1 WHERE to_server = ?2 AND to_cert_serial = ?3 AND state NOT IN ('done', 'failed')`,
		} {
			if _, err := tx.ExecContext(ctx, q, nextSerial, name, curSerial); err != nil {
				return err
			}
		}
		return nil
	})
	return n == 1, err
}

// Issued is a certificate IssueNext stored as the next one, with the audit intent row that the
// caller resolves with FinishRenew once the agent has the certificate (or has not).
type Issued struct {
	Cert   pki.AgentCert
	Intent int64
}

// IssueNext signs a certificate for the CSR with the server's own name and stores it as the next
// one, replacing an unused next that is at least RenewalGap old. The intent audit row is written
// first (a failed write issues nothing); the outcome row is the caller's FinishRenew. actorKind
// and actorID say who asked: "system" or an admin. baseSerial is the current serial the renewing
// session holds: the row must still hold it (enrolled, not re-enrolled or replaced meanwhile) and
// not be paused, both checked again inside the transaction, which is durable before it returns
// because the agent is told to install the certificate on the strength of it.
func (r *Registry) IssueNext(ctx context.Context, name string, csrDER []byte, baseSerial, actorKind, actorID string) (Issued, error) {
	if r.Signer == nil {
		return Issued{}, ErrNoAuthority
	}
	// Read first: the row must be enrolled and not within the gap, before a certificate is signed.
	row, err := r.Get(ctx, name)
	if err != nil {
		return Issued{}, err
	}
	if row.State != StateEnrolled || baseSerial == "" || row.CertSerial != baseSerial {
		return Issued{}, ErrNotEnrolled
	}
	if _, paused := r.Paused(row); paused {
		return Issued{}, ErrRenewalPaused
	}
	stored := row.Name
	if err := r.checkGap(row); err != nil {
		return Issued{}, err
	}
	cert, err := r.Signer.SignAgent(csrDER, stored)
	if err != nil {
		return Issued{}, err
	}
	out := Issued{Cert: cert}
	if r.Audit != nil {
		args, _ := json.Marshal(map[string]string{"serial": cert.Serial, "sha256": cert.SHA256, "not_after": stamp(cert.NotAfter)})
		e := audit.Entry{ActorKind: actorKind, ActorID: actorID, Action: "servers.renew", Target: stored, Risk: "mutate",
			Phase: audit.PhaseIntent, Result: audit.ResultPending, ArgsJSON: string(args)}
		if out.Intent, err = r.Audit.Append(context.WithoutCancel(ctx), e); err != nil {
			return Issued{}, errors.New("servers: the audit log could not be written, so no certificate was issued")
		}
	}
	err = r.DB.WriteTxDurable(ctx, func(tx *sql.Tx) error {
		var state string
		var cur, issued, takeover, oldSeen sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT state, cert_serial, next_issued_at, takeover_at, old_cert_seen_at FROM servers WHERE name = ?`, stored).
			Scan(&state, &cur, &issued, &takeover, &oldSeen); err != nil {
			return err
		}
		if state != StateEnrolled || !cur.Valid || cur.String != baseSerial {
			return ErrNotEnrolled
		}
		if _, paused := r.Paused(Server{TakeoverAt: takeover.String, OldCertSeenAt: oldSeen.String}); paused {
			return ErrRenewalPaused
		}
		if err := r.checkGap(Server{NextIssuedAt: issued.String}); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE servers SET next_serial = ?, next_sha256 = ?, next_not_after = ?, next_base_serial = ?, next_issued_at = ?, updated_at = ?
			WHERE name = ? AND state = 'enrolled' AND cert_serial = ?`,
			cert.Serial, cert.SHA256, stamp(cert.NotAfter), baseSerial, stamp(r.now()), stamp(r.now()), stored, baseSerial)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrNotEnrolled
		}
		return nil
	})
	if err != nil {
		r.FinishRenew(ctx, stored, actorKind, actorID, out.Intent, err)
		return Issued{}, err
	}
	return out, nil
}

// FinishRenew writes the outcome row of a renewal's intent row: ok when err is nil. A failed
// write is logged, never returned (the certificate is out whatever the log says).
func (r *Registry) FinishRenew(ctx context.Context, name, actorKind, actorID string, intent int64, err error) {
	if r.Audit == nil || intent == 0 {
		return
	}
	e := audit.Entry{ActorKind: actorKind, ActorID: actorID, Action: "servers.renew", Target: name, Risk: "mutate",
		Phase: audit.PhaseOutcome, IntentID: intent, Result: audit.ResultOK}
	if err != nil {
		e.Result, e.Error = audit.ResultError, cleanReason(err)
	}
	if _, aerr := r.Audit.Append(context.WithoutCancel(ctx), e); aerr != nil {
		r.log().Error("a renewal's audit outcome could not be written", "server", name, "err", aerr)
	}
}

// cleanReason is an error text that is safe to store: one short line.
func cleanReason(err error) string {
	s := strings.Join(strings.Fields(err.Error()), " ")
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

func (r *Registry) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}

// checkGap refuses a new issuance while an unused next is younger than RenewalGap.
func (r *Registry) checkGap(s Server) error {
	if s.NextIssuedAt == "" {
		return nil
	}
	if t, err := time.Parse(time.RFC3339, s.NextIssuedAt); err == nil && r.now().Sub(t) < RenewalGap {
		return ErrRenewalPending
	}
	return nil
}

// ExpireNext clears every unused next certificate older than NextLifetime and returns the names
// (the daily run writes a system audit row for each).
func (r *Registry) ExpireNext(ctx context.Context) ([]string, error) {
	var names []string
	cutoff := stamp(r.now().Add(-NextLifetime))
	err := r.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT name FROM servers WHERE next_serial IS NOT NULL AND next_issued_at <= ?`, cutoff)
		if err != nil {
			return err
		}
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				return err
			}
			names = append(names, n)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		_, err = tx.ExecContext(ctx, `UPDATE servers SET next_serial = NULL, next_sha256 = NULL, next_not_after = NULL, next_base_serial = NULL, next_issued_at = NULL WHERE next_serial IS NOT NULL AND next_issued_at <= ?`, cutoff)
		return err
	})
	return names, err
}

// Pause is an active pause of renewal: which confirmed signal started it, when, and until when.
type Pause struct {
	Kind         string // PauseTakeover or PauseOldCert
	Since, Until time.Time
}

// The two confirmed signals.
const (
	PauseTakeover = "takeover"
	PauseOldCert  = "old_cert"
)

// Text says what happened, for a refusal or a warning: "a second connection for web1 was seen at
// <time>".
func (p Pause) Text(name string) string {
	at := p.Since.UTC().Format("2006-01-02 15:04 UTC")
	if p.Kind == PauseOldCert {
		return "a replaced certificate of " + name + " was seen trying to connect at " + at
	}
	return "a second connection for " + name + " was seen at " + at
}

// Paused reports whether renewal is paused by a confirmed takeover signal in the last PauseFor
// (D4). Only takeover_at and old_cert_seen_at pause; an address change never does.
func (r *Registry) Paused(s Server) (Pause, bool) {
	var best Pause
	ok := false
	for _, c := range []struct{ at, kind string }{{s.TakeoverAt, PauseTakeover}, {s.OldCertSeenAt, PauseOldCert}} {
		t, err := time.Parse(time.RFC3339, c.at)
		if err != nil {
			continue
		}
		if u := t.Add(PauseFor); r.now().Before(u) && (!ok || t.After(best.Since)) {
			best, ok = Pause{Kind: c.kind, Since: t, Until: u}, true
		}
	}
	return best, ok
}
