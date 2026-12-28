package alerts

import (
	"context"
	"fmt"
)

// ServerAccess raises the alert of a change that outlives a session: an SSH key was added,
// the terminal turned on or a backup folder allowed (plan 0049, T1). One alert per job,
// however often the job is looked at.
func (e *Engine) ServerAccess(job int64, title, detail string) {
	if e == nil || job < 1 {
		return
	}
	key := fmt.Sprintf("%s:%d", KindServerAccess, job)
	e.enqueue(func(ctx context.Context) {
		var n int
		if err := e.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM alerts WHERE key = ?`, key).Scan(&n); err == nil && n > 0 {
			return
		}
		e.raise(ctx, Alert{Key: key, Kind: KindServerAccess, Title: title, Detail: detail})
	})
}
