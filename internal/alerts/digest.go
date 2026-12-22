package alerts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/notify"
)

// The daily digest and the loud announcement (plan 0018 N-2, N-3). Both ride the alert
// worker that already exists: one work item, with the caller waiting for its result. No
// goroutine, timer or queue is added.

// MetaDigestLast is the meta key of the time (unix seconds) the last digest was sent.
const MetaDigestLast = "alerts_digest_last"

// DigestResult is what became of one digest send.
type DigestResult string

// The results of SendDigest.
const (
	// DigestSent: at least one channel accepted it.
	DigestSent DigestResult = "sent"
	// DigestNoChannels: no enabled channel is for every alert, so nothing was sent.
	DigestNoChannels DigestResult = "no_channels"
	// DigestCapped: the hourly cap (without the loud reserve) is used up.
	DigestCapped DigestResult = "capped"
	// DigestFailed: every channel refused it, or the worker is stopped.
	DigestFailed DigestResult = "failed"
)

const (
	maxDigestLines = 50
	maxDigestRows  = 500
	// announceWait bounds how long an announcement holds its caller: a send is at most
	// SendTimeout per channel, and there are at most notify.MaxChannels channels.
	announceWait = time.Minute
)

// submit queues fn on the alert worker and waits for it to finish, or for ctx. It
// returns false when the work was refused (the engine is closed or full) or ctx ended
// first (the work may still run).
func (e *Engine) submit(ctx context.Context, fn func(context.Context)) bool {
	done := make(chan struct{})
	if !e.enqueue(func(wctx context.Context) {
		defer close(done)
		fn(wctx)
	}) {
		return false
	}
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	case <-e.stopCh(): // the engine closed: the work may have been dropped from the queue
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
}

// SendDigest sends one quiet digest message to every enabled channel that is for every
// alert (the digest is about the whole server) and waits for the
// result. It queues one work item on the alert worker, which takes a non-reserved slot
// of the hourly cap with takeSlot. ctx bounds the wait (the housekeeping task's
// context); a send that is still running when ctx ends is a possible duplicate, never a
// skipped digest, because the caller marks nothing without a result.
func (e *Engine) SendDigest(ctx context.Context, m notify.Message) (DigestResult, error) {
	res := DigestFailed
	var rerr error
	if !e.submit(ctx, func(wctx context.Context) { res, rerr = e.sendDigest(wctx, m) }) {
		if err := ctx.Err(); err != nil {
			return DigestFailed, err
		}
		return DigestFailed, errors.New("the alert worker is not accepting work")
	}
	return res, rerr
}

func (e *Engine) sendDigest(ctx context.Context, m notify.Message) (DigestResult, error) {
	m.Kind, m.Quiet = "digest", true
	now := e.now()
	if m.At.IsZero() {
		m.At = now
	}
	enabled, err := e.Sender.Enabled(ctx)
	if err != nil {
		return DigestFailed, errors.New("the notification channels could not be read")
	}
	var chans []notify.Channel
	for _, c := range enabled {
		if len(c.Projects) == 0 {
			chans = append(chans, c)
		}
	}
	if len(chans) == 0 {
		return DigestNoChannels, nil
	}
	if !e.takeSlot(now, false) {
		return DigestCapped, nil
	}
	var accepted bool
	var failures []string
	for _, c := range chans {
		if err := e.Sender.SendTo(ctx, c, m); err != nil {
			failures = append(failures, c.Name+": "+err.Error()) // names and a fixed text
			continue
		}
		accepted = true
	}
	if accepted {
		return DigestSent, nil
	}
	e.log().Warn("alerts: the daily digest was not delivered", "failures", len(failures))
	return DigestFailed, errors.New(clipText(strings.Join(failures, "; "), 300))
}

type digestRow struct {
	key, title string
	count      int
	lastAt     int64 // handled rows: when the alert last happened
	resolvedAt int64 // resolved rows: when the condition cleared
}

// RunDigest is the daily `shield_digest` task. It first lets the alert worker finish
// what is queued (so an alert raised a moment ago, such as a reverted trial, is in the
// table), then selects the handled rows not yet reported and the ShieldDock alerts that
// closed since the last digest, sends one message, and marks exactly the rows it kept
// after at least one channel accepted it (plan 0018, the digest path).
//
// It returns a short result for the panel. A digest that could not be delivered returns
// an error and marks nothing: the rows go into the next run's digest.
func (e *Engine) RunDigest(ctx context.Context) (string, error) {
	if !e.submit(ctx, func(context.Context) {}) { // a barrier: earlier queued facts are recorded
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return "", errors.New("the alert worker is not accepting work")
	}
	now := e.now()
	cur := e.digestLast(ctx)
	handled, err := e.selectHandled(ctx)
	if err != nil {
		return "", errors.New("the handled alerts could not be read")
	}
	resolved, err := e.selectResolved(ctx, cur, now.Unix())
	if err != nil {
		return "", errors.New("the resolved alerts could not be read")
	}
	if len(handled) == 0 && len(resolved) == 0 {
		return "Nothing to report.", nil
	}
	msg := digestMessage(handled, resolved, now)
	res, serr := e.SendDigest(ctx, msg)
	switch res {
	case DigestSent:
	case DigestNoChannels:
		if err := e.markDigested(ctx, handled, now, resolved); err != nil {
			return "", errors.New("the digest was not recorded")
		}
		return "No notification channel for every alert: shown in the panel only.", nil
	case DigestCapped:
		return "Held: the hourly notification cap was reached. The alerts go into the next digest.", nil
	default:
		if serr == nil {
			serr = errors.New("the digest could not be delivered")
		}
		return "", fmt.Errorf("the digest was not delivered (%s); the alerts go into the next digest", serr.Error())
	}
	if e.afterSendForTest != nil {
		e.afterSendForTest()
	}
	if err := e.markDigested(ctx, handled, now, resolved); err != nil {
		return "", errors.New("the digest was sent but not recorded; the next digest may repeat it")
	}
	return fmt.Sprintf("Sent: %d handled, %d resolved.", len(handled), len(resolved)), nil
}

// digestCursor is where the last digest stopped in the resolved alerts: the resolved_at
// second and the key of the last row it listed. Rows are taken in (resolved_at, key)
// order after it, so a digest cut short by maxDigestRows continues exactly where it
// stopped, and no row is listed twice or skipped.
type digestCursor struct {
	at  int64
	key string
}

func (e *Engine) digestLast(ctx context.Context) digestCursor {
	var v string
	if err := e.DB.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, MetaDigestLast).Scan(&v); err != nil {
		return digestCursor{}
	}
	sec, key, _ := strings.Cut(v, "|") // an older value is the second alone
	n, _ := strconv.ParseInt(sec, 10, 64)
	return digestCursor{at: n, key: key}
}

func (e *Engine) selectHandled(ctx context.Context) ([]digestRow, error) {
	rows, err := e.DB.R.QueryContext(ctx, `SELECT key, title, count, last_at FROM alerts WHERE send_state = ? AND digested_at IS NULL ORDER BY first_at, key LIMIT ?`, SendDigest, maxDigestRows)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []digestRow
	for rows.Next() {
		var r digestRow
		if err := rows.Scan(&r.key, &r.title, &r.count, &r.lastAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// selectResolved lists the shield alerts that cleared after the cursor, up to
// maxDigestRows. A row that cleared in the current second is left for the next digest,
// so a second is only ever passed once all its rows are final.
func (e *Engine) selectResolved(ctx context.Context, cur digestCursor, nowSec int64) ([]digestRow, error) {
	rows, err := e.DB.R.QueryContext(ctx, `SELECT key, title, count, resolved_at FROM alerts WHERE kind = ? AND resolved_at < ? AND (resolved_at > ? OR (resolved_at = ? AND key > ?)) AND (send_state IS NULL OR send_state <> ?) ORDER BY resolved_at, key LIMIT ?`,
		KindShield, nowSec, cur.at, cur.at, cur.key, SendDigest, maxDigestRows)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []digestRow
	for rows.Next() {
		var r digestRow
		if err := rows.Scan(&r.key, &r.title, &r.count, &r.resolvedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// digestMessage builds the one message: counts and fixed words, never a client address
// (the titles are ServerDock's own cleaned text). At most maxDigestLines lines, then
// "and N more".
func digestMessage(handled, resolved []digestRow, now time.Time) notify.Message {
	var lines []string
	for _, r := range handled {
		l := "Handled: " + r.title
		if r.count > 1 {
			l += " (" + strconv.Itoa(r.count) + " times)"
		}
		lines = append(lines, l)
	}
	for _, r := range resolved {
		lines = append(lines, "Resolved: "+r.title)
	}
	more := 0
	if len(lines) > maxDigestLines {
		more = len(lines) - maxDigestLines
		lines = lines[:maxDigestLines]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d handled, %d resolved since the last digest.\n", len(handled), len(resolved))
	for _, l := range lines {
		b.WriteString("\n" + l)
	}
	if more > 0 {
		fmt.Fprintf(&b, "\nand %d more.", more)
	}
	b.WriteString("\n\nNothing here needs action. Open ShieldDock in the panel for the details.")
	return notify.Message{Kind: "digest", Title: "ServerDock daily digest", Text: b.String(), At: now, Quiet: true}
}

// markDigested sets digested_at on exactly the kept rows (and only if they did not
// repeat meanwhile: a repeat has a higher count and waits for the next digest), and
// writes alerts_digest_last, in one transaction.
func (e *Engine) markDigested(ctx context.Context, kept []digestRow, now time.Time, resolved []digestRow) error {
	return e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, r := range kept {
			// Key, count and last_at all match: a row that happened again since it was
			// listed has changed, and waits for the next digest.
			if _, err := tx.ExecContext(ctx, `UPDATE alerts SET digested_at = ? WHERE key = ? AND count = ? AND last_at = ? AND digested_at IS NULL`, now.Unix(), r.key, r.count, r.lastAt); err != nil {
				return err
			}
		}
		if len(resolved) == 0 {
			return nil // the cursor moves only past rows that were listed
		}
		l := resolved[len(resolved)-1]
		_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, MetaDigestLast, strconv.FormatInt(l.resolvedAt, 10)+"|"+l.key)
		return err
	})
}

var announceSeq atomic.Uint64

// Announce sends one loud alert to every enabled channel now, and waits for the result
// (at most notify.SendTimeout per channel; the wait is also bounded by ctx and by
// announceWait). It is what a weakening change to alert delivery sends before it applies
// (E18): the channel being removed or retargeted is still enabled in the stored state,
// so it receives the message at its old target. The send uses the reserved loud slots.
// The alert row records the outcome, so a failure shows in the panel; the caller does
// not stop for it (a broken channel must stay removable). It reports whether at least
// one channel accepted the message.
func (e *Engine) Announce(ctx context.Context, title, detail string) bool {
	if e == nil {
		return false
	}
	key := KindShield + ":delivery:" + strconv.FormatInt(e.now().UnixNano(), 10) + "-" + strconv.FormatUint(announceSeq.Add(1), 10)
	ctx, cancel := context.WithTimeout(ctx, announceWait)
	defer cancel()
	sent := false
	ok := e.submit(ctx, func(wctx context.Context) {
		e.raise(wctx, Alert{Key: key, Kind: KindShield, Title: title, Detail: detail})
		var state sql.NullString
		if err := e.DB.R.QueryRowContext(wctx, `SELECT send_state FROM alerts WHERE key = ?`, key).Scan(&state); err == nil {
			sent = state.String == SendSent
		}
	})
	if !ok && !e.rowExists(key) {
		// Refused (the queue is full or the engine is closed): the worker never ran, so
		// write the row here, so the panel shows that the announcement was not sent.
		e.recordRefused(key, title, detail)
	}
	return ok && sent
}

func (e *Engine) rowExists(key string) bool {
	var n int
	_ = e.DB.R.QueryRow(`SELECT count(*) FROM alerts WHERE key = ?`, key).Scan(&n)
	return n > 0
}

func (e *Engine) recordRefused(key, title, detail string) {
	now := e.now().Unix()
	err := e.DB.WriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT OR IGNORE INTO alerts(key, kind, title, detail, first_at, last_at, count, quiet, send_state, send_error) VALUES (?, ?, ?, ?, ?, ?, 1, 0, ?, ?)`,
			key, KindShield, title, detail, now, now, SendFailed, "the alert worker was not accepting work")
		return err
	})
	e.log().Warn("alerts: a delivery announcement could not be queued", "recorded", err == nil)
}
