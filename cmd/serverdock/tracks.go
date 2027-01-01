package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/loadfile"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
	"github.com/Docker-Hunterpedia/serverdock/internal/mcp"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/terminal"
)

// Plan 0042's tracks are wired here, each from its own file (wire_volumes.go is B,
// wire_upgrade.go is D, wire_pooler.go is E), so that server.go stays closed to them.

// trackDeps is what the tracks are wired with.
type trackDeps struct {
	// Stopping ends when the server stops.
	Stopping context.Context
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
	// Loads are the files of "Load data" (plan 0057).
	Loads *loads.Store
	// Plan 0047's tracks (wire_terminal.go, wire_explorer.go, wire_ailogs.go, wire_push.go).
	// Terminals is told of revoked sessions and deleted apps; Hub has the duplex call.
	Auth      *auth.Store
	Hub       *hub.Hub
	Terminals *terminal.Registry
	Alerts    *alerts.Engine
	// Outbound is what a message to the outside may reach: the alert channels' policy.
	Outbound func(context.Context) netpolicy.Policy
	// PanelHosts are the --panel-host names (plan 0047: which addresses still get pushes).
	PanelHosts []string
	// DockerRoot is where Docker keeps the volumes (plan 0064: the room left there).
	DockerRoot func(context.Context) (string, error)
	// LiveLogs knows the containers of the apps; it is made after the wiring.
	LiveLogs func() *deploy.LiveLogs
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
	// LoadTarget says whether files can be loaded into a volume, and AnalyzeFiles reads an
	// uploaded archive for one (plan 0057).
	LoadTarget func(ctx context.Context, service int64, volume string) error
	// DockerFree is set before wire: the free space of Docker's data folder.
	DockerFree   func(ctx context.Context) (uint64, error)
	AnalyzeFiles func(ctx context.Context, l loads.Load, path string) (string, loadfile.Findings, error)
	// Plan 0047: the terminal's WebSocket (nil: no such route), what runs once at start after
	// the local agent answers, and what the MCP server is given besides.
	TerminalAttach http.HandlerFunc
	Start          func(ctx context.Context)
	MCP            func(*mcp.Config)
}

func newTracks() *tracks {
	return &tracks{
		Hooks:        &deploy.DataHooks{},
		SetInvoker:   func(*actions.SystemInvoker) {},
		VolumeStart:  func(context.Context) error { return nil },
		VolumeSettle: func(context.Context, time.Time) {},
		LoadTarget: func(context.Context, int64, string) error {
			return actions.Unavailable("loading files is not available in this version of ServerDock")
		},
		AnalyzeFiles: func(context.Context, loads.Load, string) (string, loadfile.Findings, error) {
			return "", loadfile.Findings{}, loads.Refuse("loading files is not available in this version of ServerDock")
		},
		Start: func(context.Context) {},
		MCP:   func(*mcp.Config) {},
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
	wireTerminal(t, d)
	wireExplorer(t, d)
	wireDBHealth(t, d)
	wireAILogs(t, d)
	wirePush(t, d)
}
