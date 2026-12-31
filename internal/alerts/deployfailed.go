package alerts

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Plan 0067 D13 and D17b: what is particular to the alert of a failed deploy.

// AppFailureCap is how many failed deploys of one app are sent in an hour, which begins
// with the first of them. The rest are in the panel only, so a loop of failing deploys
// cannot use up everybody's places.
const AppFailureCap = 5

// codeShutdown is deploy.CodeShutdown: ServerDock was stopped during the deploy.
const codeShutdown = "shutdown"

type failCount struct {
	since time.Time
	n     int
}

// countFailure counts one message about a failed deploy of service. ok: it is sent; later: it
// is not the first of the app's hour, so it uses no place kept for loud alerts; note: what the
// last one adds to its text.
func (e *Engine) countFailure(service int64, now time.Time) (ok, later bool, note string) {
	for id, f := range e.failures {
		if !f.since.Add(time.Hour).After(now) {
			delete(e.failures, id)
		}
	}
	f, have := e.failures[service]
	if !have {
		f.since = now
	}
	if f.n >= AppFailureCap {
		return false, true, ""
	}
	f.n++
	if e.failures == nil {
		e.failures = map[int64]failCount{}
	}
	e.failures[service] = f
	if f.n == AppFailureCap {
		note = " Until " + f.since.Add(time.Hour).UTC().Format("15:04 UTC") + ", further failures of this app are shown only in the panel."
	}
	return true, f.n > 1, note
}

// deployFailed begins the alert's detail; it names the deploy.
func deployFailed(number int, ref string) string {
	return fmt.Sprintf("Deploy #%d of %s failed", number, ref)
}

// toldAlready reports whether the app's alert is about the same deploy and got somewhere.
func (e *Engine) toldAlready(ctx context.Context, key, begins string) bool {
	var detail string
	var state sql.NullString
	err := e.DB.R.QueryRowContext(ctx, `SELECT detail, send_state FROM alerts WHERE key = ?`, key).Scan(&detail, &state)
	return err == nil && aboutDeploy(detail, begins) && state.Valid && state.String != SendFailed
}

// aboutDeploy reports whether an alert's detail is the one that begins with these words
// (deployFailed: the number, the app, "failed"). What follows is a space or the full stop,
// so deploy #1 is never taken for #12.
func aboutDeploy(detail, begins string) bool {
	rest, same := strings.CutPrefix(detail, begins)
	return same && (strings.HasPrefix(rest, " ") || strings.HasPrefix(rest, "."))
}
