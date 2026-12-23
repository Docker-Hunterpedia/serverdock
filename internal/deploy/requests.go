package deploy

import (
	"context"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
)

// The request log on the hub (plan 0040, track 40-B). Until then it does nothing.

// RegisterRequestActions registers the requests.* actions.
func RegisterRequestActions(*actions.Registry, *GuardDeps) {}

// RequestLogsTask is the daily requests_prune of every server.
func (h *Housekeeping) RequestLogsTask(context.Context) (string, error) {
	return "", housekeeping.ErrSkipped
}
