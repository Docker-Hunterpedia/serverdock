// Package volumes is the control-plane side of volume backups (plan 0042 B): schedules, copy
// jobs, the read-back that verifies a copy, and retention. The agent reads the volume and sends
// its tar (volume_out); compression, encryption, the upload and the read-back happen here, so
// no target credential and no data key ever reaches an agent. Nothing here runs on a timer of
// its own: scheduled copies are jobs on the job scheduler's one timer.
package volumes

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/cron"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const timeLayout = "2006-01-02T15:04:05.000Z"

// The two choices of a copy.
const (
	ModeStop = "stop"
	ModeLive = "live"
)

// Ops is what a copy asks the local agent: *agentops.Client.
type Ops interface {
	VolumeOut(ctx context.Context, a agentops.VolumeOutArgs, consume func(io.Reader) error) (agentops.VolumeStreamResult, error)
	VolumeIn(ctx context.Context, a agentops.VolumeInArgs, produce func(io.Writer) error) (agentops.VolumeStreamResult, error)
	VolumeCreateNew(ctx context.Context, name string, service int64) error
	VolumeRemove(ctx context.Context, name string, service int64) error
}

// Queue is *jobs.Scheduler.
type Queue interface {
	Enqueue(ctx context.Context, n jobs.NewJob) (int64, error)
	EnqueueScheduledVolumeBackup(ctx context.Context, service int64, volume string, at time.Time) (int64, bool, error)
	DropScheduledVolumeBackup(ctx context.Context, service int64, volume string) error
	Store() *jobs.Store
	EnqueueDataDeploy(ctx context.Context, n jobs.NewDataDeploy) (jobs.Enqueued, error)
	EnqueueSystem(ctx context.Context, kind string, runAfter time.Time) (int64, bool, error)
}

// Place is the open target of a copy.
type Place struct {
	stream.Target
	ID     int64
	Prefix string
	Scrub  func(error) string // an error's text without the target's keys
}

// Deps is what the package needs.
type Deps struct {
	DB *store.Store
	// Loads are the files of "Load data" (plan 0057); nil: there is none.
	Loads *loads.Store
	// DockerFree is the free space of this server's Docker data folder; nil: not looked at.
	DockerFree func(ctx context.Context) (uint64, error)
	Box        *secretbox.Box
	// OpenWrapped opens a copy's wrapped data key; nil: Box.Open.
	OpenWrapped func(aad string, wrapped []byte) ([]byte, error)
	Ops         Ops
	Jobs        Queue
	// Open opens a backup target (id 0: the default one). estimate is the size the next
	// upload is expected to have, 0 when nothing is written. sent hears of bytes the
	// connection accepted: that is the copy's progress.
	Open func(ctx context.Context, id, estimate int64, sent func(int)) (Place, error)
	// Hold readies the app for a copy with Stop (deploy.Runner.HoldApp) and Running names a
	// command that runs (deploy.Runner.RunningCommand).
	Hold    func(ctx context.Context, service int64) (*deploy.AppHold, error)
	Running func(ctx context.Context, service int64) (string, error)
	// Version is the version of the data in a database's volume, "" when it cannot be told
	// (backup.Deps.VolumeVersion).
	Version func(ctx context.Context, service int64, volume, containerImage string) (string, error)
	// Answers reports whether the app runs and passes its health check now
	// (deploy.Runner.AppAnswers).
	Answers func(ctx context.Context, service int64) bool
	// Server reaches the enrolled server a service runs on (deploy.Runner.VolumeServer); several
	// says that its agent knows apps of several containers. Nil: volumes of this server only.
	Server func(ctx context.Context, service int64) (ops Ops, several bool, release func(), err error)
	// minRate and rateOver are the least a transfer with an enrolled server may average (test
	// hooks; defaults 64 KiB/s over 10 minutes).
	minRate  int64
	rateOver time.Duration
	// quiet is how long an enrolled server may take to start a transfer (beside the app's stop
	// grace), and answer the least it may take to say what it restored (test hooks; defaults 10
	// and 30 minutes).
	quiet, answer time.Duration
	// TryLock takes the service's lock if it is free, for an action that must not wait.
	TryLock func(service int64) (func(), bool)
	// queueMu makes the looks before a copy is queued and the queuing one step.
	queueMu sync.Mutex
	Lock    func(ctx context.Context, service int64) (unlock func(), err error)
	Refresh deploy.ActorRefresher
	// Alert hears how a volume's copy went: problem is "" when it went well, else ServerDock's
	// own words. It must not block.
	Alert    func(service int64, volume, problem string)
	Instance string
	Log      *slog.Logger
	Now      func() time.Time

	inv *actions.SystemInvoker
	// Test hooks: how long a copy may make no progress, and how long a scheduled one waits for
	// a command to end.
	stall, commandWait, commandPoll time.Duration
}

func (d *Deps) defaults() {
	if d.Open == nil { // no target can be opened, so none is saved as far as this package knows
		d.Open = func(context.Context, int64, int64, func(int)) (Place, error) {
			return Place{}, actions.Conflict("no backup target is saved: set one in Settings › Backups first")
		}
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	if d.minRate == 0 {
		d.minRate, d.rateOver = 64<<10, 10*time.Minute
	}
	if d.quiet == 0 {
		d.quiet, d.answer = 10*time.Minute, 30*time.Minute
	}
	if d.stall == 0 {
		d.stall = 60 * time.Second
	}
	if d.commandWait == 0 {
		d.commandWait, d.commandPoll = 10*time.Minute, 10*time.Second
	}
}

// SetInvoker gives the job runner the system invoker.
func (d *Deps) SetInvoker(inv *actions.SystemInvoker) { d.inv = inv }

// ---- the volume ----

// volume is a named volume of a service of this server.
type volume struct {
	service      int64
	ref          string
	name, target string
	part, docker string
	// instance is the install id of the agent that has the volume.
	instance string
	// engine and version are set for the data volume of a database.
	engine, version string
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (d *Deps) serviceID(ctx context.Context, ref string) (int64, error) {
	project, name, ok := strings.Cut(ref, "/")
	if !ok {
		return 0, actions.InvalidInput("service must look like <project>/<service>")
	}
	var id int64
	var server sql.NullString
	err := d.DB.R.QueryRowContext(ctx, `SELECT s.id, p.server_name FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name).Scan(&id, &server)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, actions.NotFound("no such service")
	}
	if err == nil && server.Valid && d.Server == nil {
		return 0, actions.Conflict("volume backups work for apps on this server only so far")
	}
	return id, err
}

// load reads the volume a service mounts now under name.
func (d *Deps) load(ctx context.Context, q queryer, service int64, name string) (volume, error) {
	v := volume{service: service, name: name}
	var project, svc string
	var server, instance sql.NullString
	err := q.QueryRowContext(ctx, `SELECT p.name, s.name, v.target, v.part, p.server_name, sv.instance_id FROM service_volumes v JOIN services s ON s.id = v.service_id JOIN projects p ON p.id = s.project_id
		LEFT JOIN servers sv ON sv.name = p.server_name
		WHERE v.service_id = ? AND v.kind = 'volume' AND v.name = ? AND v.detached_at IS NULL`, service, name).Scan(&project, &svc, &v.target, &v.part, &server, &instance)
	if errors.Is(err, sql.ErrNoRows) {
		return v, actions.NotFound("the service has no volume of that name")
	}
	if err != nil {
		return v, err
	}
	v.ref = project + "/" + svc
	v.instance = d.Instance
	if server.Valid {
		v.instance = instance.String
	}
	if v.docker, err = deploy.DockerVolumeName(v.instance, service, name, v.part); err != nil {
		return v, err
	}
	var engine, version sql.NullString
	err = q.QueryRowContext(ctx, `SELECT engine, engine_version FROM databases WHERE service_id = ?`, service).Scan(&engine, &version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return v, err
	}
	if engine.Valid && agentops.IsDataDir(engine.String, v.target) {
		v.engine, v.version = engine.String, version.String
	}
	return v, nil
}

func checkMode(v volume, mode string) error {
	switch {
	case mode != ModeStop && mode != ModeLive:
		return actions.InvalidInput(`mode must be "stop" or "live": there is no default`)
	case mode == ModeLive && v.engine != "":
		return actions.Conflict("a database's data cannot be copied while it runs: the copy could not be started again. Stop the app, or use the database's own backups")
	}
	return nil
}

func (d *Deps) needTarget(ctx context.Context, target int64) error {
	p, err := d.Open(ctx, target, 0, func(int) {})
	if err == nil {
		p.Close()
	}
	return err
}

// ---- actions ----

// ServiceIn names a service.
type ServiceIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
}

// Validate implements actions.Validator.
func (in ServiceIn) Validate() error {
	if !strings.Contains(in.Service, "/") {
		return errors.New("service must look like <project>/<service>")
	}
	return nil
}

// VolumeIn names a volume of a service.
type VolumeIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Volume  string `json:"volume" doc:"the volume's name, as the service's mounts show it"`
}

// Validate implements actions.Validator.
func (in VolumeIn) Validate() error {
	if in.Volume == "" || len(in.Volume) > 64 {
		return errors.New("volume is required")
	}
	return ServiceIn{in.Service}.Validate()
}

// BackupIn is the input of volumes.backup.
type BackupIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Volume  string `json:"volume"`
	Mode    string `json:"mode" doc:"stop (the app is down until the copy is uploaded) or live (files that change may be missing or damaged)"`
}

// Validate implements actions.Validator.
func (in BackupIn) Validate() error {
	if in.Mode != ModeStop && in.Mode != ModeLive {
		return errors.New(`mode must be "stop" or "live"`)
	}
	return VolumeIn{in.Service, in.Volume}.Validate()
}

// ScheduleIn is the input of volumes.schedule_set.
type ScheduleIn struct {
	Service    string `json:"service" doc:"<project>/<service>"`
	Volume     string `json:"volume"`
	Schedule   string `json:"schedule" doc:"5-field cron or @daily, @weekly...; empty: copies by hand only"`
	Timezone   string `json:"timezone,omitempty" doc:"IANA timezone (default UTC)"`
	Keep       int    `json:"keep,omitempty" doc:"how many copies to keep, 1 to 90 (default 7)"`
	Mode       string `json:"mode" doc:"stop or live; there is no default"`
	MaxMinutes int    `json:"max_minutes,omitempty" doc:"the longest the app may be down for a copy with stop, 1 to 360 (default 30)"`
	Target     int64  `json:"target,omitempty" doc:"the backup target of this volume's copies, from backups.targets; 0: follow the default"`
}

// Validate implements actions.Validator.
func (in ScheduleIn) Validate() error {
	switch {
	case in.Mode != ModeStop && in.Mode != ModeLive:
		return errors.New(`mode must be "stop" or "live"`)
	case in.Keep < 0 || in.Keep > 90:
		return errors.New("keep must be 1 to 90")
	case in.Target < 0:
		return errors.New("target must be a backup target's id, or 0")
	case in.MaxMinutes < 0 || in.MaxMinutes > 360:
		return errors.New("max_minutes must be 1 to 360")
	}
	if in.Schedule != "" {
		if _, err := cron.Parse(in.Schedule, in.Timezone); err != nil {
			return err
		}
	}
	return VolumeIn{in.Service, in.Volume}.Validate()
}

// AcceptIn is the input of volumes.accept_copy.
type AcceptIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Backup  int64  `json:"backup" doc:"the copy whose new size is accepted"`
}

// Validate implements actions.Validator.
func (in AcceptIn) Validate() error {
	if in.Backup < 1 {
		return errors.New("backup must be a copy's id")
	}
	return ServiceIn{in.Service}.Validate()
}

// QueuedOut says a job was queued.
type QueuedOut struct {
	Service string `json:"service"`
	Job     int64  `json:"job"`
	Status  string `json:"status" doc:"queued: poll volumes.backups"`
}

type jobIn struct {
	Job int64 `json:"job"`
}

func (in jobIn) Validate() error {
	if in.Job < 1 {
		return errors.New("job must be a job id")
	}
	return nil
}

type runOut struct {
	Backup int64  `json:"backup,omitempty"`
	State  string `json:"state"`
}

// jobPayload is the payload of a volume job (no secrets). A scheduled one is jobs.VolumePayload.
type jobPayload struct {
	Service int64  `json:"service"`
	Volume  string `json:"volume"`
	Mode    string `json:"mode,omitempty"`
	Backup  int64  `json:"backup,omitempty"` // a restore's copy
	Token   bool   `json:"token,omitempty"`  // queued by an API token
}

// Register registers the volume actions.
func Register(r *actions.Registry, d *Deps) {
	d.defaults()
	actions.Register(r, actions.Def[ServiceIn, ListOut]{
		Name: "volumes.list", Summary: "A service's volumes: their copy schedules, the newest copy and the volumes kept beside them.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, c actions.Call, in ServiceIn) (ListOut, error) {
			out, err := d.list(ctx, in)
			for i := range out.Volumes {
				hideNames(c.Actor, out.Volumes[i].LastBackup)
			}
			return out, err
		},
	})
	actions.Register(r, actions.Def[VolumeIn, BackupsOut]{
		Name: "volumes.backups", Summary: "The copies of one volume, newest first.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, c actions.Call, in VolumeIn) (BackupsOut, error) {
			out, err := d.backups(ctx, in)
			for i := range out.Backups {
				hideNames(c.Actor, &out.Backups[i])
			}
			return out, err
		},
	})
	actions.Register(r, actions.Def[ScheduleIn, VolumeOut]{
		Name: "volumes.schedule_set", Summary: "Save how a volume is copied: the schedule (or by hand only), stop or keep running, how many copies to keep and the longest the app may be down. Saving ends a pause. Needs a signed-in session; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in ScheduleIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in ScheduleIn) (VolumeOut, error) {
			return d.scheduleSet(ctx, in)
		},
	})
	actions.Register(r, actions.Def[BackupIn, QueuedOut]{
		Name: "volumes.backup", Summary: "Queue a copy of a volume now. An API token may only copy a volume that has a schedule, in the schedule's mode, at most once in 10 minutes, and with stop at most once in 6 hours.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in BackupIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in BackupIn) (QueuedOut, error) {
			return d.queueBackup(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[AcceptIn, BackupOut]{
		Name: "volumes.accept_copy", Summary: "Accept that a volume is now much smaller than before: old copies are deleted again by the retention rule.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, Target: func(in AcceptIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in AcceptIn) (BackupOut, error) {
			return d.acceptCopy(ctx, in)
		},
	})
	actions.Register(r, actions.Def[RestoreIn, QueuedOut]{
		Name: "volumes.restore", Summary: "Fill a new volume from a verified copy, beside the one in use. The app keeps running; volumes.switch puts the new volume in use.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in RestoreIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in RestoreIn) (QueuedOut, error) {
			return d.queueRestore(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[LoadIn, QueuedOut]{
		Name: "volumes.load", Summary: "Fill a new volume from an uploaded archive of files, beside the one in use. The app keeps running; volumes.switch puts the new volume in use.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, Target: func(in LoadIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in LoadIn) (QueuedOut, error) {
			return d.queueLoad(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[jobIn, runOut]{
		Name: "jobs.run_volume_load", Summary: "Run a queued load into a volume (only the job runner can invoke this, as the actor that queued it).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, JobOnly: true, Target: func(in jobIn) string { return fmt.Sprintf("job:%d", in.Job) },
		Execute: func(ctx context.Context, _ actions.Call, in jobIn) (runOut, error) { return d.runLoad(ctx, in.Job) },
	})
	actions.Register(r, actions.Def[SwitchIn, SwitchOut]{
		Name: "volumes.switch", Summary: "Put another volume of the app in use: a restored, kept or found one. The app is stopped and started again; the volume used until now is kept, and what was written to it since stays there. Needs a signed-in session and the exact <project>/<service> as Confirm; API tokens are always denied.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, Target: func(in SwitchIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in SwitchIn) (SwitchOut, error) {
			return d.queueSwitch(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[SpareIn, OKOut]{
		Name: "volumes.remove_kept", Summary: "Delete a restored or kept volume and what it holds. Needs a signed-in session and the exact <project>/<service> as Confirm; API tokens are always denied.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, Target: func(in SpareIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in SpareIn) (OKOut, error) { return d.removeKept(ctx, in) },
		DryRun: func(ctx context.Context, _ actions.Call, in SpareIn) (actions.Plan, error) {
			return d.removePlan(ctx, in)
		},
	})
	actions.Register(r, actions.Def[VolumeIn, VolumeOut]{
		Name: "volumes.keep_current", Summary: "Where ServerDock found volumes its records did not know: keep using the present one. The found ones become kept volumes.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, Target: func(in VolumeIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in VolumeIn) (VolumeOut, error) {
			return d.keepCurrent(ctx, in)
		},
	})
	actions.Register(r, actions.Def[jobIn, runOut]{
		Name: "jobs.run_volume_restore", Summary: "Run a queued volume restore (only the job runner can invoke this, as the actor that queued it).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, JobOnly: true, Target: func(in jobIn) string { return fmt.Sprintf("job:%d", in.Job) },
		Execute: func(ctx context.Context, _ actions.Call, in jobIn) (runOut, error) { return d.runRestore(ctx, in.Job) },
	})
	actions.Register(r, actions.Def[jobIn, runOut]{
		Name: "jobs.run_volume_backup", Summary: "Run a queued volume copy (only the job runner can invoke this, as the actor that queued it).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, JobOnly: true, Target: func(in jobIn) string { return fmt.Sprintf("job:%d", in.Job) },
		Execute: func(ctx context.Context, _ actions.Call, in jobIn) (runOut, error) {
			return d.runJob(ctx, in.Job, "manual")
		},
	})
	actions.Register(r, actions.Def[jobIn, runOut]{
		Name: "volumes.run_scheduled", Summary: "Run a scheduled volume copy (only the job scheduler runs this, as the system).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System: "a volume's copy schedule runs it unattended; it reads the volume, stops and starts the app when the schedule says so, and writes to the backup target",
		Target: func(in jobIn) string { return fmt.Sprintf("job:%d", in.Job) },
		Execute: func(ctx context.Context, _ actions.Call, in jobIn) (runOut, error) {
			return d.runJob(ctx, in.Job, "scheduled")
		},
	})
}

// Run is the jobs.RunFunc of the volume jobs.
func (d *Deps) Run(ctx context.Context, j jobs.Job) error {
	if d.inv == nil {
		return errors.New("volumes: the runner has no invoker")
	}
	reqID := jobs.RequestID(j.ID, j.Attempt)
	raw, _ := json.Marshal(jobIn{Job: j.ID})
	switch j.Kind {
	case jobs.KindVolumeBackupScheduled:
		var p jobs.VolumePayload
		_ = json.Unmarshal(j.Payload, &p)
		defer d.requeue(context.WithoutCancel(ctx), p.Service, p.Volume)
		_, err := d.inv.Invoke(ctx, "volumes.run_scheduled", raw, actions.Options{RequestID: reqID})
		return err
	case jobs.KindVolumeBackup, jobs.KindVolumeRestore, jobs.KindVolumeLoad:
		name := "jobs.run_volume_backup"
		switch j.Kind {
		case jobs.KindVolumeRestore:
			name = "jobs.run_volume_restore"
		case jobs.KindVolumeLoad:
			name = "jobs.run_volume_load"
		}
		rebuilt, err := j.RebuildActor(d.inv)
		if err != nil {
			_ = d.inv.RecordDenied(ctx, actions.Actor{}, name, raw, "the job's stored actor is not valid", reqID)
			return fmt.Errorf("%w: the job's stored actor is not valid", actions.ErrDenied)
		}
		if d.Refresh == nil {
			return errors.New("volumes: the runner cannot re-check the actor")
		}
		actor, err := d.Refresh.RefreshJobActor(ctx, rebuilt, j.EnqueuedAt)
		if err != nil {
			if errors.Is(err, actions.ErrDenied) {
				_ = d.inv.RecordDenied(ctx, rebuilt, name, raw, "the actor may no longer do this", reqID)
			}
			return err
		}
		_, err = d.inv.InvokeAs(ctx, actor, name, raw, actions.Options{RequestID: reqID})
		return err
	}
	return fmt.Errorf("volumes: jobs of kind %q are not supported", j.Kind)
}
