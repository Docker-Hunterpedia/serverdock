package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0042's tracks are wired here, each from its own file (wire_volumes.go is B,
// wire_upgrade.go is D, wire_pooler.go is E), so that server.go stays closed to them.

// trackDeps is what the tracks are wired with.
type trackDeps struct {
	DB       *store.Store
	Box      *secretbox.Box
	Ops      *agentops.Client
	Jobs     *jobs.Scheduler
	Reg      *actions.Registry
	Instance string
	Log      *slog.Logger
}

// tracks are what server.go calls of the tracks: the data hooks of the deploy side and the
// runner of the volume jobs.
type tracks struct {
	Hooks *deploy.DataHooks
	// VolumeJobs runs volume_backup, volume_backup_scheduled and volume_restore (track B).
	VolumeJobs func(ctx context.Context, j jobs.Job) error
}

func newTracks() *tracks {
	return &tracks{
		Hooks: &deploy.DataHooks{EngineVersion: databases.ImageVersion},
		VolumeJobs: func(context.Context, jobs.Job) error {
			return errors.New("volume jobs are not available in this version of ServerDock")
		},
	}
}

func (t *tracks) wire(d trackDeps) {
	t.Hooks.CheckClone = databases.CloneCheck(d.DB, nil)
	wireVolumes(t, d)
	wireUpgrade(t, d)
	wirePooler(t, d)
}
