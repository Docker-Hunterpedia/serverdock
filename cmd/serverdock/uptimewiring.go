package main

import (
	"context"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/metrics"
	"github.com/Docker-Hunterpedia/serverdock/internal/probe"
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
