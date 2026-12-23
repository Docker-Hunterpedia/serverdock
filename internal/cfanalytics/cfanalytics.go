// Package cfanalytics looks up what Cloudflare did with a request (plan 0040, section F;
// track 40-F). It only reads, and only when a person asks.
package cfanalytics

import (
	"context"
	"log/slog"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Deps is what the cf_analytics actions need.
type Deps struct {
	DB      *store.Store
	Box     *secretbox.Box
	Log     *slog.Logger
	Version string // for the User-Agent
	// Outbound is the rule every outgoing call is checked against.
	Outbound func(context.Context) netpolicy.Policy
}

// Register registers the cf_analytics actions. There are none yet.
func Register(*actions.Registry, Deps) {}
