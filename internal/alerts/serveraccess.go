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

// Firewall raises the one alert of a firewall that should be on and is not (plan 0050), and
// resolves it when title is "".
func (e *Engine) Firewall(title, detail string) { e.serverAccess(":firewall", title, detail) }

// FirewallPorts is the alert of a firewall that no longer follows the open ports, its own
// so that a firewall that reads as on does not resolve it.
func (e *Engine) FirewallPorts(title, detail string) {
	e.serverAccess(":firewall-ports", title, detail)
}

func (e *Engine) serverAccess(name, title, detail string) {
	if e == nil {
		return
	}
	key := KindServerAccess + name
	if title == "" {
		e.Resolve(key)
		return
	}
	e.enqueue(func(ctx context.Context) {
		e.raise(ctx, Alert{Key: key, Kind: KindServerAccess, Title: title, Detail: detail})
	})
}
