package deploy

import (
	"context"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// The protection actions and alerts (plan 0040, track 40-G). Until then they do nothing.

// RegisterGuardActions registers the guard.* actions.
func RegisterGuardActions(*actions.Registry, *GuardDeps) {}

// ReadGuards asks each connected server with a guarded app for its state, on the metrics
// collector's 10-minute hook.
func (g *GuardDeps) ReadGuards(context.Context) {}
