package main

import (
	"context"

	"github.com/Docker-Hunterpedia/serverdock/internal/dbhealth"
)

// wireDBHealth is plan 0064's part A: it registers database health. Nothing of it runs while
// nobody asks.
func wireDBHealth(_ *tracks, d trackDeps) {
	dbhealth.RegisterActions(d.Reg, dbhealth.New(dbhealth.Config{
		DB: d.DB, Box: d.Box, Agent: d.Ops, Log: d.Log, Registry: d.Reg, DiskFree: d.DiskFree,
		Target: func(ctx context.Context, ref string) (int64, string, error) {
			return d.LiveLogs().TerminalTarget(ctx, ref, "")
		},
	}))
}
