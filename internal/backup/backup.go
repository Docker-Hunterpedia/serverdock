// Package backup is the control-plane side of database backups (plan 0008, ADR
// 0015): the S3 target, schedules, backup and restore jobs, retention and the
// actions. The bytes never pass through here: each run asks the local agent for one
// backup_run, backup_verify or backup_restore op (internal/agentops), which streams
// the dump. Nothing here runs at package load, and nothing runs on a timer of its
// own: scheduled backups are jobs on the job scheduler's one timer.
package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
	"github.com/Docker-Hunterpedia/serverdock/internal/cron"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const timeLayout = "2006-01-02T15:04:05.000Z"

// Ops is what a run asks the local agent: *agentops.Client.
type Ops interface {
	BackupRun(ctx context.Context, a agentops.BackupArgs) (agentops.BackupResult, error)
	BackupVerify(ctx context.Context, a agentops.BackupArgs) (agentops.BackupResult, error)
	BackupRestore(ctx context.Context, a agentops.BackupArgs) (agentops.BackupResult, error)
	RestoreTestStart(ctx context.Context, a agentops.RestoreTestStartArgs) (string, error)
	RestoreTestLoad(ctx context.Context, a agentops.RestoreTestLoadArgs) error
	RestoreTestCheck(ctx context.Context, a agentops.RestoreTestCheckArgs) (int64, error)
	RestoreTestEnd(ctx context.Context, test int64) (int, error)
	ContainerList(ctx context.Context) (agentops.ListResult, error)
	ContainerInspect(ctx context.Context, id string) (agentops.ContainerState, error)
}

// Queue is what the actions queue jobs on: *jobs.Scheduler.
type Queue interface {
	Enqueue(ctx context.Context, n jobs.NewJob) (int64, error)
	EnqueueScheduledBackup(ctx context.Context, service int64, at time.Time) (int64, bool, error)
	DropScheduledBackup(ctx context.Context, service int64) error
	EnqueueScheduledRestoreTest(ctx context.Context, p jobs.RestoreTestPayload) (int64, bool, error)
}

// Deps is what the package needs.
type Deps struct {
	// queueMu makes the look for a waiting backup and its queuing one step.
	queueMu sync.Mutex

	DB  *store.Store
	Box *secretbox.Box
	// HoldDatabase closes a database's outside access while a restore replaces its data
	// (plan 0043, D); nil: there is none.
	HoldDatabase func(ctx context.Context, service int64) (release func(), err error)
	// Replacing is told right before a restore replaces a database's data, and Restored when
	// the restore job ends, however it ended (plan 0044, E); nil: nothing is told.
	Replacing func(ctx context.Context, service int64) error
	Restored  func(service int64)
	// OpenWrapped opens a backup's wrapped data key; nil: Box.Open. The server sets it so that a backup
	// made before a master key re-key opens with the retired key (plan 0033 D7).
	OpenWrapped func(aad string, wrapped []byte) ([]byte, error)
	// Loads are the files of "Load data" (plan 0057); nil: there is none.
	Loads *loads.Store
	// Stopping is done when ServerDock stops; only that ends the wait for the end of a load.
	Stopping context.Context
	// CheckSignIn asks a running database of this server whether it refuses a wrong password
	// and takes the saved one (databases.ErrNotRefused when it does not).
	CheckSignIn func(ctx context.Context, service int64) error
	// LoadRetry and LoadSettleFor replace the first wait and the whole time of trying to
	// clean up after a load, in tests.
	LoadRetry, LoadSettleFor time.Duration
	// FreeDisk is the free space where a preview's copy of a database is written; nil or an
	// error: not known, and not checked.
	FreeDisk func() (uint64, error)
	// DockerFree is the free space of Docker's data folder, where a load writes the unpacked
	// data. The uploaded file is on the disk already, so nothing is added for it.
	DockerFree func(ctx context.Context) (uint64, error)
	Ops        Ops
	Jobs       Queue
	Locks      *deploy.ServiceLocks // the deploy runner's per-service lock
	// S3Dial is the netpolicy-checked dialer (the same one the agent's ops use),
	// for backups.target_test and deleting pruned objects. Nil: S3 is unavailable.
	S3Dial func(allowPrivate bool) stream.DialFunc // also SFTP's
	// Dirs says which folders a local target may be.
	Dirs    targets.Dirs
	Refresh deploy.ActorRefresher
	Log     *slog.Logger
	Now     func() time.Time
	// OnFinished, if set, hears how each backup job ended (manual or scheduled; not a
	// restore): the M8 alert engine (Phase 1 integration). It must not block.
	OnFinished func(service int64, scheduled, failed bool, backup int64)
	// OnTested, if set, hears how each restore test ended: passed, failed or not_run; reason is
	// ServerDock's own words. It must not block.
	OnTested func(service int64, state, reason string)
	// MemAvailable is the memory the server can use without swapping; false when it cannot be
	// read, and then no restore test starts.
	MemAvailable func() (uint64, bool)
	// MemTotal is the server's memory: a test that can never fit is refused when it is turned on.
	MemTotal func() (uint64, bool)

	inv    *actions.SystemInvoker
	probes probeGate
}

// Register registers the backup actions and returns the job runner. The runner
// needs the system invoker, which the caller sets with SetInvoker once the registry
// is complete.
func Register(r *actions.Registry, d *Deps) *Runner {
	if d.DB == nil || d.Jobs == nil {
		panic("backup: Register needs the database and the job queue")
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	registerTargets(r, d)
	registerUpgradeChecks(r, d)
	actions.Register(r, actions.Def[ScheduleIn, ScheduleOut]{
		Name: "backups.schedule_set", Summary: "Set or clear a database's backup schedule (5-field cron in an explicit timezone) and how many backups to keep, and how often a scheduled backup is restored as a test. The next run is queued on the job scheduler; no timer of its own.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in ScheduleIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in ScheduleIn) (ScheduleOut, error) {
			return d.scheduleSet(ctx, in)
		},
	})
	actions.Register(r, actions.Def[ListIn, ListOut]{
		Name: "backups.list", Summary: "A database's backups and restores, newest first, and when the next scheduled backup is due. Sizes and digests only: never a key.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in ListIn) (ListOut, error) { return d.list(ctx, in) },
	})
	actions.Register(r, actions.Def[RunIn, QueuedOut]{
		Name: "backups.run", Summary: "Queue a backup of a database now. It runs when the database has no other job; poll backups.list.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in RunIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in RunIn) (QueuedOut, error) {
			return d.queueBackup(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[RestoreIn, QueuedOut]{
		Name: "backups.restore", Summary: "Restore a database from one of its verified backups. The whole copy is checked first, then a verified pre-restore backup is taken; if either fails nothing is restored. One exception: a Redis that a cut restore left stopped or crashing gets no new backup, and the one taken before the cut restore stays the way back. A Postgres backup is loaded as the database's superuser: code in it, written by any of its roles, runs with all rights. Destructive: needs a signed-in session and the exact <project>/<service> as Confirm; API tokens and MCP are always denied.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, Target: func(in RestoreIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in RestoreIn) (QueuedOut, error) {
			return d.queueRestore(ctx, c, in)
		},
	})
	run := &Runner{d: d}
	actions.Register(r, actions.Def[jobIn, runOut]{
		Name: "jobs.run_backup", Summary: "Run a queued backup (only the job runner can invoke this, as the actor that queued it).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, JobOnly: true, Target: func(in jobIn) string { return fmt.Sprintf("job:%d", in.Job) },
		Execute: func(ctx context.Context, _ actions.Call, in jobIn) (runOut, error) {
			return run.runBackup(ctx, in.Job, "manual")
		},
	})
	actions.Register(r, actions.Def[restoreJobIn, runOut]{
		Name: "jobs.run_restore", Summary: "Run a queued restore (only the job runner can invoke this, as the actor that queued it; its rights are checked again).",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, JobOnly: true, Target: func(in restoreJobIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in restoreJobIn) (runOut, error) {
			out, err := run.runRestore(ctx, in.Job)
			if err == nil {
				if p, perr := run.payload(ctx, in.Job); perr == nil {
					run.startStopped(ctx, p.Service, in.Job, c.Actor)
				}
			}
			return out, err
		},
	})
	actions.Register(r, actions.Def[jobIn, runOut]{
		Name: "backups.run_scheduled", Summary: "Run a scheduled backup (only the job scheduler runs this, as the system).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System: "a database's backup schedule runs it unattended; it only reads the database and writes to a saved backup target",
		Target: func(in jobIn) string { return fmt.Sprintf("job:%d", in.Job) },
		Execute: func(ctx context.Context, _ actions.Call, in jobIn) (runOut, error) {
			return run.runBackup(ctx, in.Job, "scheduled")
		},
	})
	actions.Register(r, actions.Def[LoadIn, QueuedOut]{
		Name: "databases.load", Summary: "Load an uploaded dump into a managed database, replacing what is in it. A backup is taken first unless the database is empty, and access from outside is turned off and stays off. A dump can run commands inside the database's container. Destructive: needs a signed-in administrator, the exact <project>/<service> as Confirm and, unless the database is empty, a fresh two-factor code; API tokens and MCP are always denied.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, SessionOnly: true, Target: func(in LoadIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in LoadIn) (QueuedOut, error) {
			return run.queueLoad(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[restoreJobIn, runOut]{
		Name: "jobs.run_database_load", Summary: "Run a queued load of a dump (only the job runner can invoke this, as the actor that queued it; its rights are checked again).",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, JobOnly: true, Target: func(in restoreJobIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in restoreJobIn) (runOut, error) {
			return run.runLoad(ctx, in.Job, c.Actor)
		},
	})
	registerRestoreTests(r, d, run)
	return run
}

// SetInvoker gives the runner the system invoker (built once the registry is full).
func (r *Runner) SetInvoker(inv *actions.SystemInvoker) { r.d.inv = inv }

// ---- inputs and outputs ----

// ScheduleIn is the input of backups.schedule_set.
type ScheduleIn struct {
	Service  string `json:"service" doc:"<project>/<service> of a database"`
	Schedule string `json:"schedule" doc:"5-field cron (minute hour day-of-month month day-of-week) or @daily, @weekly...; empty clears the schedule"`
	Timezone string `json:"timezone,omitempty" doc:"IANA timezone the schedule is read in (default UTC)"`
	Keep     int    `json:"keep,omitempty" doc:"how many scheduled and manual backups to keep, 1 to 90 (default 7)"`
	// RestoreTestDays is a pointer: 0 turns the tests off, left out changes nothing.
	RestoreTestDays *int `json:"restore_test_days,omitempty" doc:"test-restore a scheduled backup when the last test is this many days old, 1 to 90; 0 turns the tests off (left out: unchanged)"`
}

// Validate implements actions.Validator.
func (in ScheduleIn) Validate() error {
	if !strings.Contains(in.Service, "/") {
		return errors.New("service must look like <project>/<service>")
	}
	if in.Keep != 0 && (in.Keep < 1 || in.Keep > 90) {
		return errors.New("keep must be 1 to 90")
	}
	if n := in.RestoreTestDays; n != nil && (*n < 0 || *n > MaxRestoreTestDays) {
		return errors.New("restore_test_days must be 1 to 90, or 0 for no tests")
	}
	if in.Schedule != "" {
		if _, err := cron.Parse(in.Schedule, in.Timezone); err != nil {
			return err
		}
	}
	return nil
}

// ScheduleOut is the output of backups.schedule_set.
type ScheduleOut struct {
	Service  string `json:"service"`
	Schedule string `json:"schedule"`
	Timezone string `json:"timezone"`
	Keep     int    `json:"keep"`
	NextRun  string `json:"next_run,omitempty" doc:"UTC; empty when there is no schedule"`
	// RestoreTestDays is the stored interval.
	RestoreTestDays int `json:"restore_test_days" doc:"days between restore tests; 0: off"`
}

// ListIn is the input of backups.list.
type ListIn struct {
	Service string `json:"service" doc:"<project>/<service> of a database"`
}

// Validate implements actions.Validator.
func (in ListIn) Validate() error {
	if !strings.Contains(in.Service, "/") {
		return errors.New("service must look like <project>/<service>")
	}
	return nil
}

// BackupOut is one backup.
type BackupOut struct {
	ID          int64  `json:"id"`
	Kind        string `json:"kind" doc:"scheduled, manual (by a signed-in person), token (by an API token; retention counts these on their own), pre_restore, pre_update (taken before an automatic app update) or pre_upgrade"`
	State       string `json:"state" doc:"running, verified, failed, deleted (by retention) or missing (no longer in the backup target: removed outside ServerDock, or the target changed)"`
	DumpBytes   int64  `json:"dump_bytes,omitempty"`
	StoredBytes int64  `json:"stored_bytes,omitempty"`
	SHA256      string `json:"sha256,omitempty" doc:"of the compressed dump inside the encrypted object"`
	Error       string `json:"error,omitempty"`
	StartedAt   string `json:"started_at"`
	FinishedAt  string `json:"finished_at,omitempty"`
}

// RestoreOut is one restore.
type RestoreOut struct {
	ID         int64  `json:"id"`
	Backup     int64  `json:"backup"`
	PreBackup  int64  `json:"pre_backup,omitempty" doc:"the backup taken just before it"`
	State      string `json:"state" doc:"running, succeeded or failed"`
	Error      string `json:"error,omitempty"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at,omitempty"`
}

// ListOut is the output of backups.list.
type ListOut struct {
	Service       string       `json:"service"`
	Engine        string       `json:"engine"`
	Schedule      string       `json:"schedule,omitempty"`
	Timezone      string       `json:"timezone"`
	Keep          int          `json:"keep"`
	NextRun       string       `json:"next_run,omitempty"`
	Target        bool         `json:"target" doc:"whether this database's backups have a target"`
	TargetID      int64        `json:"target_id,omitempty" doc:"where its new backups go"`
	TargetName    string       `json:"target_name,omitempty"`
	TargetChosen  bool         `json:"target_chosen,omitempty" doc:"the database names it; false: it follows the default"`
	TargetWarning string       `json:"target_warning,omitempty" doc:"why a copy there does not protect against losing this server"`
	Backups       []BackupOut  `json:"backups"`
	Restores      []RestoreOut `json:"restores"`
	// RestoreTestDays and RestoreTest are plan 0038 G.
	RestoreTestDays int             `json:"restore_test_days" doc:"days between restore tests of the scheduled backups; 0: off"`
	RestoreTest     *RestoreTestOut `json:"restore_test,omitempty" doc:"the newest restore test; absent: never tested"`
	// Attention is the service's needs_attention code when it is restore_interrupted.
	Attention string `json:"attention,omitempty"`
}

// RunIn is the input of backups.run.
type RunIn struct {
	Service string `json:"service" doc:"<project>/<service> of a database"`
}

// Validate implements actions.Validator.
func (in RunIn) Validate() error {
	if !strings.Contains(in.Service, "/") {
		return errors.New("service must look like <project>/<service>")
	}
	return nil
}

// RestoreIn is the input of backups.restore.
type RestoreIn struct {
	Service string `json:"service" doc:"<project>/<service> of the database (also what Confirm must say)"`
	Backup  int64  `json:"backup" doc:"the id of a verified backup of this database"`
}

// Validate implements actions.Validator.
func (in RestoreIn) Validate() error {
	if !strings.Contains(in.Service, "/") {
		return errors.New("service must look like <project>/<service>")
	}
	if in.Backup < 1 {
		return errors.New("backup must be a backup id")
	}
	return nil
}

// QueuedOut says a job was queued.
type QueuedOut struct {
	Service string `json:"service"`
	Job     int64  `json:"job"`
	Status  string `json:"status" doc:"queued: poll backups.list"`
	Note    string `json:"note,omitempty" doc:"restore: what to know before it runs, such as a backup of unknown version"`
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

type restoreJobIn struct {
	Job     int64  `json:"job"`
	Service string `json:"service"`
}

func (in restoreJobIn) Validate() error {
	if in.Job < 1 || in.Service == "" {
		return errors.New("job and service are required")
	}
	return nil
}

// tokenGap is the least time between two backups of a database that tokens ask for.
const tokenGap = 10 * time.Minute

type runOut struct {
	Backup  int64  `json:"backup,omitempty"`
	Restore int64  `json:"restore,omitempty"`
	State   string `json:"state"`
}

// jobPayload is the payload of backup and restore jobs (no secrets).
type jobPayload struct {
	Service int64 `json:"service"`
	Backup  int64 `json:"backup,omitempty"`
	Token   bool  `json:"token,omitempty"` // queued by an API token
}

// ---- actions ----

func (d *Deps) db(ctx context.Context, ref string) (databases.Info, error) {
	return databases.LookupRef(ctx, d.DB.R, ref)
}

func (d *Deps) list(ctx context.Context, in ListIn) (ListOut, error) {
	info, err := d.db(ctx, in.Service)
	if err != nil {
		return ListOut{}, err
	}
	out := ListOut{Service: in.Service, Engine: info.Engine, Schedule: info.Cron, Timezone: info.TZ, Keep: info.Keep, RestoreTestDays: info.RestoreTestDays, Backups: []BackupOut{}, Restores: []RestoreOut{}}
	if t, ok, err := d.row(ctx, `removed_at IS NULL AND id = COALESCE((SELECT target_id FROM databases WHERE service_id = ?), (SELECT id FROM backup_targets WHERE is_default = 1))`, info.ServiceID); err == nil && ok {
		out.Target, out.TargetID, out.TargetName, out.TargetWarning = true, t.ID, t.Name, d.view(ctx, t).Warning
		_ = d.DB.R.QueryRowContext(ctx, `SELECT target_id IS NOT NULL FROM databases WHERE service_id = ?`, info.ServiceID).Scan(&out.TargetChosen)
	}
	var att sql.NullString
	_ = d.DB.R.QueryRowContext(ctx, `SELECT needs_attention FROM services WHERE id = ?`, info.ServiceID).Scan(&att)
	if att.String == deploy.AttentionRestoreInterrupted {
		out.Attention = att.String
	}
	if out.RestoreTest, err = d.lastTest(ctx, info.ServiceID); err != nil {
		return out, err
	}
	if js, ok := d.Jobs.(interface{ Store() *jobs.Store }); ok {
		if t, ok, err := js.Store().QueuedScheduledBackup(ctx, info.ServiceID); err == nil && ok {
			out.NextRun = t.UTC().Format(timeLayout)
		}
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT id, kind, CASE WHEN missing_at IS NOT NULL THEN 'missing' ELSE state END, COALESCE(dump_bytes, 0), COALESCE(stored_bytes, 0), COALESCE(dump_sha256, ''), COALESCE(error, ''), started_at, COALESCE(finished_at, '')
		FROM backups WHERE service_id = ? ORDER BY id DESC LIMIT 100`, info.ServiceID)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var b BackupOut
		if err := rows.Scan(&b.ID, &b.Kind, &b.State, &b.DumpBytes, &b.StoredBytes, &b.SHA256, &b.Error, &b.StartedAt, &b.FinishedAt); err != nil {
			rows.Close()
			return out, err
		}
		out.Backups = append(out.Backups, b)
	}
	rows.Close()
	rows, err = d.DB.R.QueryContext(ctx, `SELECT id, backup_id, COALESCE(pre_backup_id, 0), state, COALESCE(error, ''), started_at, COALESCE(finished_at, '')
		FROM restores WHERE service_id = ? ORDER BY id DESC LIMIT 20`, info.ServiceID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var r RestoreOut
		if err := rows.Scan(&r.ID, &r.Backup, &r.PreBackup, &r.State, &r.Error, &r.StartedAt, &r.FinishedAt); err != nil {
			return out, err
		}
		out.Restores = append(out.Restores, r)
	}
	return out, rows.Err()
}

func (d *Deps) queueBackup(ctx context.Context, c actions.Call, in RunIn) (QueuedOut, error) {
	info, err := d.db(ctx, in.Service)
	if err != nil {
		return QueuedOut{}, err
	}
	if err := d.needTarget(ctx, info.ServiceID); err != nil {
		return QueuedOut{}, err
	}
	token := c.Actor.Kind() == actions.KindToken
	// The look for a waiting backup and the queuing are one step: calls sent at once would all
	// pass the look.
	d.queueMu.Lock()
	defer d.queueMu.Unlock()
	if token {
		var waiting int
		if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE kind = ? AND lock_key = ? AND state IN ('queued', 'running') AND json_extract(payload_json, '$.token')`,
			jobs.KindBackup, jobs.LockKey(info.ServiceID)).Scan(&waiting); err != nil {
			return QueuedOut{}, err
		}
		if waiting > 0 {
			return QueuedOut{}, actions.Conflict("a backup of this database that an API token asked for is waiting or running already")
		}
		// Counted by the jobs, so that a failed one counts, whenever it failed.
		var recent int
		if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE kind = ? AND lock_key = ? AND json_extract(payload_json, '$.token') AND enqueued_at > ?`,
			jobs.KindBackup, jobs.LockKey(info.ServiceID), jobs.FormatTime(d.Now().Add(-tokenGap))).Scan(&recent); err != nil {
			return QueuedOut{}, err
		}
		if recent > 0 {
			return QueuedOut{}, actions.Conflict("an API token may back up a database once in 10 minutes")
		}
	}
	payload, _ := json.Marshal(jobPayload{Service: info.ServiceID, Token: token})
	id, err := d.Jobs.Enqueue(ctx, jobs.NewJob{Kind: jobs.KindBackup, LockKey: jobs.LockKey(info.ServiceID), Actor: jobs.ActorOf(c.Actor),
		Payload: payload, TimeoutS: jobs.BackupJobTimeoutS})
	if err != nil {
		return QueuedOut{}, err
	}
	return QueuedOut{Service: in.Service, Job: id, Status: "queued"}, nil
}

// ---- the runs ----

// Runner runs backup, restore, scheduled backup and restore test jobs.
type Runner struct {
	d *Deps
	// openKeyFn replaces openKey in tests (which have no S3 to read a header from).
	openKeyFn func(ctx context.Context, t target, key string) ([]byte, error)
	// testMu is held by a running restore test, so the sweep at a start cannot remove its container.
	testMu sync.Mutex
}

// Run is the jobs.RunFunc for the backup and restore test kinds. User jobs run as the actor that
// queued it, re-checked now (like a deploy); a scheduled backup runs as the system and
// queues the next run when it ends, whatever its outcome.
func (r *Runner) Run(ctx context.Context, j jobs.Job) error {
	d := r.d
	if d.inv == nil {
		return errors.New("backup: the runner has no invoker")
	}
	reqID := jobs.RequestID(j.ID, j.Attempt)
	if j.Kind == jobs.KindBackupScheduled {
		var p jobs.ScheduledPayload
		_ = json.Unmarshal(j.Payload, &p)
		defer r.requeue(context.WithoutCancel(ctx), p.Service)
		raw, _ := json.Marshal(jobIn{Job: j.ID})
		_, err := d.inv.Invoke(ctx, "backups.run_scheduled", raw, actions.Options{RequestID: reqID})
		r.finished(context.WithoutCancel(ctx), p.Service, j.ID, true, err)
		return err
	}
	if j.Kind == jobs.KindRestoreTestScheduled {
		raw, _ := json.Marshal(jobIn{Job: j.ID})
		_, err := d.inv.Invoke(ctx, "backups.run_scheduled_test", raw, actions.Options{RequestID: reqID})
		return err
	}
	name := "jobs.run_backup"
	raw, _ := json.Marshal(jobIn{Job: j.ID})
	if j.Kind == jobs.KindRestore {
		name = "jobs.run_restore"
		raw, _ = json.Marshal(restoreJobIn{Job: j.ID, Service: j.Confirm})
	} else if j.Kind == jobs.KindDatabaseLoad {
		name = "jobs.run_database_load"
		raw, _ = json.Marshal(restoreJobIn{Job: j.ID, Service: j.Confirm})
	} else if j.Kind == jobs.KindRestoreTest {
		name = "jobs.run_restore_test"
	} else if j.Kind != jobs.KindBackup {
		return fmt.Errorf("backup: jobs of kind %q are not supported", j.Kind)
	}
	rebuilt, err := j.RebuildActor(d.inv)
	if err != nil {
		_ = d.inv.RecordDenied(ctx, actions.Actor{}, name, raw, "the job's stored actor is not valid", reqID)
		return fmt.Errorf("%w: the job's stored actor is not valid", actions.ErrDenied)
	}
	if d.Refresh == nil {
		return errors.New("backup: the runner cannot re-check the actor")
	}
	actor, err := d.Refresh.RefreshJobActor(ctx, rebuilt, j.EnqueuedAt)
	if err != nil {
		if errors.Is(err, actions.ErrDenied) {
			_ = d.inv.RecordDenied(ctx, rebuilt, name, raw, agent.CleanText(err.Error(), 240), reqID)
		}
		return err
	}
	_, err = d.inv.InvokeAs(ctx, actor, name, raw, actions.Options{Confirm: j.Confirm, RequestID: reqID})
	if j.Kind == jobs.KindBackup {
		if p, perr := r.payload(context.WithoutCancel(ctx), j.ID); perr == nil {
			r.finished(context.WithoutCancel(ctx), p.Service, j.ID, false, err)
		}
	}
	return err
}

// finished reports a backup job's end to OnFinished (a cancelled job is not a failure).
func (r *Runner) finished(ctx context.Context, service, job int64, scheduled bool, err error) {
	if r.d.OnFinished == nil || service < 1 || errors.Is(err, context.Canceled) {
		return
	}
	// A skipped dump of a stopped database is not a failure to tell anyone about.
	if errors.Is(err, errSkippedStopped) {
		return
	}
	// The row of this very job, never "the newest failed one": 0 when it wrote none. A backup
	// job has one attempt, so there is no row of an earlier try.
	var row int64
	_ = r.d.DB.R.QueryRowContext(ctx, `SELECT id FROM backups WHERE job_id = ? AND service_id = ? ORDER BY id DESC LIMIT 1`, job, service).Scan(&row)
	r.d.OnFinished(service, scheduled, err != nil, row)
}

func (r *Runner) payload(ctx context.Context, job int64) (jobPayload, error) {
	var raw string
	if err := r.d.DB.R.QueryRowContext(ctx, `SELECT payload_json FROM jobs WHERE id = ?`, job).Scan(&raw); err != nil {
		return jobPayload{}, errors.New("the job cannot be read")
	}
	var p jobPayload
	if err := json.Unmarshal([]byte(raw), &p); err != nil || p.Service < 1 {
		return jobPayload{}, errors.New("the job has no database")
	}
	return p, nil
}

func (r *Runner) lock(ctx context.Context, service int64) (func(), error) {
	if r.d.Locks == nil {
		return func() {}, nil
	}
	unlock, err := r.d.Locks.Lock(ctx, service)
	if err != nil {
		return nil, context.Cause(ctx)
	}
	return unlock, nil
}

func (r *Runner) clean(p prepared, err error) string {
	var oe *agent.OpError
	msg := "the agent did not answer"
	if errors.As(err, &oe) {
		msg = oe.Msg
	} else if err != nil {
		msg = err.Error()
	}
	if p.rd != nil {
		msg = p.rd.String(msg)
	}
	return agent.CleanText(msg, 480)
}

func (d *Deps) clean(err error, secret string) string {
	return agent.CleanText(redact.New(secret).String(err.Error()), 300)
}
