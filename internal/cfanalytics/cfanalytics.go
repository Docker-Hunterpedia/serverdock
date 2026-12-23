// Package cfanalytics looks up what Cloudflare did with a request (plan 0040, section F;
// track 40-F). It only reads, and only when a person asks.
package cfanalytics

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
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

// hidden stands for a path when there is nothing to hide its secrets with.
const hidden = "[hidden]"

// Options is what a Service needs besides Deps.
type Options struct {
	// HidePath takes a path as it came (escaped, without the query) and gives what may be
	// shown: the hiding of section B (internal/reqlog, track 40-B). nil shows no path.
	HidePath func(escaped string) string
	// API replaces the client side of Cloudflare, and Now the clock. Only tests set them.
	API *cloudflare.API
	Now func() time.Time
}

// Service holds the zones and makes the lookups. It starts nothing: no goroutine, no timer,
// no cache but the zone's limits in its row. One per process, for the rate limit.
type Service struct {
	db   *store.Store
	box  *secretbox.Box
	log  *slog.Logger
	hide func(string) string
	// api is apart from the one of the DNS calls: its own slots, budget and pause, so
	// lookups never stop a certificate.
	api *cloudflare.API
	now func() time.Time

	mu         sync.Mutex
	recent     []time.Time
	quietUntil time.Time
}

// New makes the Service.
func New(d Deps, o Options) *Service {
	s := &Service{db: d.DB, box: d.Box, log: d.Log, hide: o.HidePath, api: o.API, now: o.Now}
	if s.api == nil {
		s.api = &cloudflare.API{}
	}
	return s
}

func (s *Service) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// Register registers the cf_analytics actions. There are none yet.
func Register(*actions.Registry, Deps) {}
