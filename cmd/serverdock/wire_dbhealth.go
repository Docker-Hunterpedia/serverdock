package main

import (
	"context"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/dbhealth"
)

// wireDBHealth is plan 0064's part A: it registers database health. Nothing of it runs while
// nobody asks.
func wireDBHealth(_ *tracks, d trackDeps) {
	h := dbhealth.New(dbhealth.Config{
		DB: d.DB, Box: d.Box, Agent: d.Ops, Log: d.Log, Registry: d.Reg, DiskFree: d.DiskFree,
		Target: func(ctx context.Context, ref string) (int64, string, error) {
			return d.LiveLogs().TerminalTarget(ctx, ref, "")
		},
	})
	dbhealth.RegisterActions(d.Reg, h)
	// A change of slow queries that a stop cut off: the deploys that ran then are ended by now.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	h.Settle(ctx)
}
