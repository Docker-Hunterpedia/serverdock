package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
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
	// The backup target's dialer and keys, and who re-checks a job's actor.
	S3Dial      func(allowPrivate bool) stream.DialFunc
	Dirs        targets.Dirs // the folders a local target may be
	OpenWrapped func(aad string, wrapped []byte) ([]byte, error)
	Refresh     deploy.ActorRefresher
	// Runner and Locks are made after the wiring, so they are asked for when a job runs.
	Runner func() *deploy.Runner
	Locks  func() *deploy.ServiceLocks
	// VolumeAlert raises or clears a volume copy's alert.
	VolumeAlert func(service int64, volume, problem string)
}

// tracks are what server.go calls of the tracks: the data hooks of the deploy side and the
// runner of the volume jobs.
type tracks struct {
	Hooks *deploy.DataHooks
	// VolumeJobs runs volume_backup, volume_backup_scheduled and volume_restore (track B).
	VolumeJobs func(ctx context.Context, j jobs.Job) error
	// SetInvoker, VolumeStart (queue the schedules) and VolumeSettle (follow up the copies a
	// restart cut off) are set with VolumeJobs.
	SetInvoker   func(*actions.SystemInvoker)
	VolumeStart  func(ctx context.Context) error
	VolumeSettle func(ctx context.Context, since time.Time)
}

func newTracks() *tracks {
	return &tracks{
		Hooks:        &deploy.DataHooks{},
		SetInvoker:   func(*actions.SystemInvoker) {},
		VolumeStart:  func(context.Context) error { return nil },
		VolumeSettle: func(context.Context, time.Time) {},
		VolumeJobs: func(context.Context, jobs.Job) error {
			return errors.New("volume jobs are not available in this version of ServerDock")
		},
	}
}

func (t *tracks) wire(d trackDeps) {
	deploy.WireMoves(t.Hooks) // plan 0046 A
	t.Hooks.CheckClone = databases.CloneCheck(d.DB, nil)
	wireVolumes(t, d)
	wireUpgrade(t, d)
	wirePooler(t, d)
}
