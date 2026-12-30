package main

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/metrics"
	"github.com/Docker-Hunterpedia/serverdock/internal/probe"
	"github.com/Docker-Hunterpedia/serverdock/internal/statuspage"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/uptime"
)

// uptimeProbe asks uptime checks (plan 0063): from this server over its own agent, from
// an enrolled server over its session. The second value says why nothing was asked.
func uptimeProbe(local *agentops.Client, resolver *deploy.Resolver) uptime.ProbeFunc {
	return func(ctx context.Context, server string, reqs []probe.Request) ([]probe.Result, string) {
		ops := local
		if server != "" {
			lease, err := resolver.ForRead(ctx, deploy.RemoteServer(server), agent.CapProbe)
			switch {
			case errors.Is(err, deploy.ErrAgentTooOld):
				return nil, uptime.ReasonAgentOld
			case err != nil:
				return nil, uptime.ReasonServerOffline
			}
			defer lease.Release()
			ops = lease.Ops
		}
		res, err := ops.ProbeRun(ctx, reqs)
		if err != nil {
			return nil, uptime.ReasonNoAnswer
		}
		return res, ""
	}
}

// newStatusPages wires the status pages (plan 0063, D7). Without the embedded proxy they can
// be made and previewed, and not published.
func newStatusPages(cfg serverConfig, st *store.Store, checker *uptime.Checker, routes *deploy.Routes, domains *domainstore.Store, al *alerts.Engine, log *slog.Logger) *statuspage.Service {
	c := statuspage.Config{DB: st, Dir: filepath.Join(cfg.Data, "status"), Checks: checker.Public,
		PanelHosts: func() []string { return cfg.PanelHosts }, Raise: al.Raise, Resolve: al.Resolve, Log: log}
	if routes.Domains() {
		c.Domains, c.Apply = domains, routes.ApplyRoutes
	}
	return statuspage.New(c)
}

// withUptimeRollup adds the checks' 10-minute write to the hook. It is one short write,
// like the metrics' own.
func withUptimeRollup(next func(context.Context, []metrics.Average), k *uptime.Checker) func(context.Context, []metrics.Average) {
	return func(ctx context.Context, avg []metrics.Average) {
		next(ctx, avg)
		k.Rollup(ctx)
	}
}

// dailyWithUptime adds the removal of old results to the daily run.
func dailyWithUptime(next func(context.Context), k *uptime.Checker) func(context.Context) {
	return func(ctx context.Context) {
		next(ctx)
		k.Prune(ctx)
	}
}
