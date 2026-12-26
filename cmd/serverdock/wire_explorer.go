package main

import (
	"context"

	"github.com/Docker-Hunterpedia/serverdock/internal/explorer"
)

// wireExplorer is plan 0047's track C: it registers the data explorer's actions. Nothing of
// it runs while nobody asks.
func wireExplorer(_ *tracks, d trackDeps) {
	explorer.RegisterActions(d.Reg, explorer.New(explorer.Config{
		DB: d.DB, Box: d.Box, Agent: d.Ops, Log: d.Log,
		Target: func(ctx context.Context, ref string) (int64, string, error) {
			return d.LiveLogs().TerminalTarget(ctx, ref, "")
		},
		Lock: func(ctx context.Context, service int64) (func(), error) { return d.Locks().Lock(ctx, service) },
	}))
}
