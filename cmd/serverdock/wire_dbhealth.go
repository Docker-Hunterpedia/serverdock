package main

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/dbhealth"
)

// wireDBHealth is plan 0064's part A: it registers database health. Nothing of it runs while
// nobody asks.
func wireDBHealth(_ *tracks, d trackDeps) {
	h := dbhealth.New(dbhealth.Config{
		DB: d.DB, Box: d.Box, Agent: d.Ops, Log: d.Log, Registry: d.Reg,
		DiskFree: dockerDiskFree(d.DockerRoot, statfs),
		Target: func(ctx context.Context, ref string) (int64, string, error) {
			return d.LiveLogs().TerminalTarget(ctx, ref, "")
		},
	})
	dbhealth.RegisterActions(d.Reg, h)
}

// dockerDiskFree is the free room where Docker keeps the volumes, which need not be the disk
// of ServerDock's own data. An error, such as a folder that ServerDock in a container cannot
// see: not known, and the page then says nothing about the disk.
func dockerDiskFree(root func(context.Context) (string, error), statfs func(string) (int64, uint64, error)) func() (uint64, error) {
	return func() (uint64, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		dir, err := root(ctx)
		if err != nil {
			return 0, err
		}
		if !filepath.IsAbs(dir) {
			return 0, errors.New("docker's data folder is not known")
		}
		_, free, err := statfs(dir)
		return free, err
	}
}
