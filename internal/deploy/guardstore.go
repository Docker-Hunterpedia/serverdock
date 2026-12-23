package deploy

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The hub's side of app protection (plan 0040). Each track has its own file: guardstore.go
// (40-A), requests.go (40-B), netdata.go (40-E), guard.go (40-G).

// GuardDeps is what the actions of app protection need.
type GuardDeps struct {
	DB      *store.Store
	Box     *secretbox.Box
	Data    string
	Log     *slog.Logger
	Routes  *Routes          // this server
	Servers *ServerSync      // the enrolled ones
	Ops     *agentops.Client // this server's agent
	Live    *LiveLogs        // container output, with the secret redactor
	Jobs    *jobs.Scheduler
	Alerts  *alerts.Engine
	// Outbound is the rule every download is checked against.
	Outbound func(context.Context) netpolicy.Policy
}

// newAppGuard gives a new service the settings a new app starts with, in the transaction
// that inserts it. It writes nothing until step 40-A.
func newAppGuard(context.Context, *sql.Tx, int64 /*service*/, time.Time) error { return nil }

// guardSet is which apps of one server are protected (plan 0040): the services whose routes
// and domains name a policy, and whether each is closed without it.
type guardSet struct{ closed map[int64]bool }

// of is the guard and closed of a route or domain of the service.
func (g guardSet) of(service int64) (guard int64, closed bool) {
	c, ok := g.closed[service]
	if !ok {
		return 0, false
	}
	return service, c
}
