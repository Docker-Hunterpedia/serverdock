package alerts

import (
	"context"
	"fmt"
)

// HostUpdateText is the alert of a server update that failed (plan 0030 D8). It is fixed
// words: never package-manager output, a package name or an error text.
const HostUpdateText = "Server update failed. See Settings › Updates."

// HostUpdateFailed raises the loud alert of an upgrade that failed or was interrupted, or of a
// reboot that was settled as not having happened. key makes it one alert per job; a success
// raises nothing.
func (e *Engine) HostUpdateFailed(job int64) {
	if e == nil || job < 1 {
		return
	}
	key := fmt.Sprintf("%s:%d", KindHostUpdate, job)
	e.enqueue(func(ctx context.Context) {
		var n int
		if err := e.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM alerts WHERE key = ?`, key).Scan(&n); err == nil && n > 0 {
			return
		}
		e.raise(ctx, Alert{Key: key, Kind: KindHostUpdate, Title: HostUpdateText})
	})
}
