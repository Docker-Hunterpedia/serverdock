// Package backup is the control-plane side of database backups (plan 0008, ADR
// 0015): the S3 target, schedules, backup and restore jobs, retention and the
// actions. The bytes never pass through here: each run asks the local agent for one
// backup_run, backup_verify or backup_restore op (internal/agentops), which streams
// the dump. Nothing here runs at package load, and nothing runs on a timer of its
// own: scheduled backups are jobs on the job scheduler's one timer.
package backup

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/cron"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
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
	DB  *store.Store
	Box *secretbox.Box
	// OpenWrapped opens a backup's wrapped data key; nil: Box.Open. The server sets it so that a backup
	// made before a master key re-key opens with the retired key (plan 0033 D7).
	OpenWrapped func(aad string, wrapped []byte) ([]byte, error)
	Ops         Ops
	Jobs        Queue
	Locks       *deploy.ServiceLocks // the deploy runner's per-service lock
	// S3Dial is the netpolicy-checked dialer (the same one the agent's ops use),
	// for backups.target_test and deleting pruned objects. Nil: S3 is unavailable.
	S3Dial  func(allowPrivate bool) stream.DialFunc
	Refresh deploy.ActorRefresher
	Log     *slog.Logger
	Now     func() time.Time
	// OnFinished, if set, hears how each backup job ended (manual or scheduled; not a
	// restore): the M8 alert engine (Phase 1 integration). It must not block.
	OnFinished func(service int64, scheduled, failed bool)
	// OnTested, if set, hears how each restore test ended: passed, failed or not_run; reason is
	// ServerDock's own words. It must not block.
	OnTested func(service int64, state, reason string)
	// MemAvailable is the memory the server can use without swapping; false when it cannot be
	// read, and then no restore test starts.
	MemAvailable func() (uint64, bool)
	// MemTotal is the server's memory: a test that can never fit is refused when it is turned on.
	MemTotal func() (uint64, bool)

	inv *actions.SystemInvoker
}

// Retention.
const (
	DefaultKeep    = 7
	PreRestoreKeep = 7 * 24 * time.Hour
)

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
	actions.Register(r, actions.Def[actions.None, TargetOut]{
		Name: "backups.target_get", Summary: "The S3 target backups go to: endpoint, region, bucket, folder, access key and whether a secret key is stored (never the key).",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (TargetOut, error) { return d.targetGet(ctx) },
	})
	actions.Register(r, actions.Def[TargetSetIn, TargetOut]{
		Name: "backups.target_set", Summary: "Save the S3 target for backups. The secret key is sealed with the master key and never returned. The endpoint must use https and a public address unless allow_http or allow_private says otherwise (audited); allow_private allows LAN and Docker bridge addresses, never loopback (127.0.0.1, localhost) or link-local, which are refused here. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(TargetSetIn) string { return "backup_target" },
		AuditExtra: func(in TargetSetIn) map[string]any {
			return map[string]any{"allow_private": in.AllowPrivate, "allow_http": in.AllowHTTP}
		},
		Execute: func(ctx context.Context, _ actions.Call, in TargetSetIn) (TargetOut, error) {
			return d.targetSet(ctx, in)
		},
	})
	actions.Register(r, actions.Def[actions.None, TestOut]{
		Name: "backups.target_test", Summary: "Test the saved S3 target: write a small object, read it back and delete it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(actions.None) string { return "backup_target" },
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (TestOut, error) { return d.targetTest(ctx) },
	})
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
		Name: "backups.restore", Summary: "Restore a database from one of its verified backups. A verified pre-restore backup is taken first; if that fails nothing is restored. Destructive: needs fresh two-factor confirmation and the exact <project>/<service> as Confirm; API tokens and MCP are always denied.",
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
		Name: "jobs.run_restore", Summary: "Run a queued restore (only the job runner can invoke this, as the actor that queued it; fresh two-factor confirmation is checked again).",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, JobOnly: true, Target: func(in restoreJobIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in restoreJobIn) (runOut, error) {
			return run.runRestore(ctx, in.Job)
		},
	})
	actions.Register(r, actions.Def[jobIn, runOut]{
		Name: "backups.run_scheduled", Summary: "Run a scheduled backup (only the job scheduler runs this, as the system).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System: "a database's backup schedule runs it unattended; it only reads the database and writes to the S3 target",
		Target: func(in jobIn) string { return fmt.Sprintf("job:%d", in.Job) },
		Execute: func(ctx context.Context, _ actions.Call, in jobIn) (runOut, error) {
			return run.runBackup(ctx, in.Job, "scheduled")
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
	Kind        string `json:"kind" doc:"scheduled, manual, pre_restore or pre_update (taken before an automatic app update)"`
	State       string `json:"state" doc:"running, verified, failed, deleted (by retention) or missing (no longer in the S3 target: removed outside ServerDock, or the target changed)"`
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
	Service  string       `json:"service"`
	Engine   string       `json:"engine"`
	Schedule string       `json:"schedule,omitempty"`
	Timezone string       `json:"timezone"`
	Keep     int          `json:"keep"`
	NextRun  string       `json:"next_run,omitempty"`
	Target   bool         `json:"target" doc:"whether an S3 target is saved"`
	Backups  []BackupOut  `json:"backups"`
	Restores []RestoreOut `json:"restores"`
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

type runOut struct {
	Backup  int64  `json:"backup,omitempty"`
	Restore int64  `json:"restore,omitempty"`
	State   string `json:"state"`
}

// jobPayload is the payload of backup and restore jobs (no secrets).
type jobPayload struct {
	Service int64 `json:"service"`
	Backup  int64 `json:"backup,omitempty"`
}

// ---- actions ----

func (d *Deps) db(ctx context.Context, ref string) (databases.Info, error) {
	return databases.LookupRef(ctx, d.DB.R, ref)
}

func (d *Deps) scheduleSet(ctx context.Context, in ScheduleIn) (ScheduleOut, error) {
	info, err := d.db(ctx, in.Service)
	if err != nil {
		return ScheduleOut{}, err
	}
	tz := in.Timezone
	if tz == "" {
		tz = "UTC"
	}
	keep := in.Keep
	if keep == 0 {
		keep = info.Keep
	}
	var expr sql.NullString
	var sched *cron.Schedule
	if in.Schedule != "" {
		if sched, err = cron.Parse(in.Schedule, tz); err != nil {
			return ScheduleOut{}, actions.InvalidInput("%v", err)
		}
		expr = sql.NullString{String: sched.String(), Valid: true}
	}
	days := info.RestoreTestDays
	if in.RestoreTestDays != nil {
		days = *in.RestoreTestDays
	}
	if days > 0 && days != info.RestoreTestDays && d.MemTotal != nil {
		// The kernel keeps some memory for itself, so a "1 GB" server has less than 1024 MB.
		if total, ok := d.MemTotal(); ok && total>>20 < uint64(testMemoryMB(info.Engine, 0)+restoreTestMemReserveMB) {
			return ScheduleOut{}, actions.Conflict("this server has %d MB of memory and a restore test of %s needs %d MB free, so it could never run here: set restore_test_days to 0", total>>20, info.Engine, testMemoryMB(info.Engine, 0)+restoreTestMemReserveMB)
		}
	}
	if _, err := d.DB.W.ExecContext(ctx, `UPDATE databases SET schedule_cron = ?, schedule_tz = ?, keep = ?, restore_test_days = ? WHERE service_id = ?`, expr, tz, keep, days, info.ServiceID); err != nil {
		return ScheduleOut{}, err
	}
	out := ScheduleOut{Service: in.Service, Schedule: expr.String, Timezone: tz, Keep: keep, RestoreTestDays: days}
	if sched == nil {
		return out, d.Jobs.DropScheduledBackup(ctx, info.ServiceID)
	}
	next, _ := sched.Next(d.Now())
	if _, _, err := d.Jobs.EnqueueScheduledBackup(ctx, info.ServiceID, next); err != nil {
		return out, err
	}
	out.NextRun = next.UTC().Format(timeLayout)
	return out, nil
}

// EnsureSchedules queues the next run of every schedule that has none (at start:
// a run interrupted by a restart, or a queue pruned by hand). One pass, no timer.
func (d *Deps) EnsureSchedules(ctx context.Context) error {
	rows, err := d.DB.R.QueryContext(ctx, `SELECT service_id, schedule_cron, schedule_tz FROM databases WHERE schedule_cron IS NOT NULL`)
	if err != nil {
		return err
	}
	type sch struct {
		id       int64
		cron, tz string
	}
	var list []sch
	for rows.Next() {
		var s sch
		if err := rows.Scan(&s.id, &s.cron, &s.tz); err != nil {
			rows.Close()
			return err
		}
		list = append(list, s)
	}
	rows.Close()
	js, _ := d.Jobs.(interface {
		Store() *jobs.Store
	})
	for _, s := range list {
		if js != nil {
			if _, ok, err := js.Store().QueuedScheduledBackup(ctx, s.id); err == nil && ok {
				continue
			}
		}
		sched, err := cron.Parse(s.cron, s.tz)
		if err != nil {
			d.Log.Warn("a backup schedule cannot be read; it does not run", "service", s.id, "err", err.Error())
			continue
		}
		if next, ok := sched.Next(d.Now()); ok {
			if _, _, err := d.Jobs.EnqueueScheduledBackup(ctx, s.id, next); err != nil {
				return err
			}
		}
	}
	return nil
}

// SettleInterrupted is the start-up follow-up of the backups the boot pass ended
// "interrupted by restart" (deploy.ResolveInterrupted, at or after since): an
// interrupted scheduled backup raises its backup_failed alert, and the incomplete
// multipart upload each one left in the bucket is aborted (its parts would otherwise
// stay stored). It runs once, after an update trial has passed; S3 errors are logged.
func (d *Deps) SettleInterrupted(ctx context.Context, since time.Time) {
	d.settleTests(ctx, since)
	rows, err := d.DB.R.QueryContext(ctx, `SELECT id, COALESCE(service_id, 0), kind, object_key FROM backups
		WHERE state = 'failed' AND error = 'interrupted by restart' AND finished_at >= ?`, since.UTC().Format(timeLayout))
	if err != nil {
		return
	}
	type cut struct {
		id, service int64
		kind, key   string
	}
	var list []cut
	for rows.Next() {
		var c cut
		if rows.Scan(&c.id, &c.service, &c.kind, &c.key) == nil {
			list = append(list, c)
		}
	}
	rows.Close()
	if len(list) == 0 {
		return
	}
	for _, c := range list {
		if c.kind == "scheduled" && d.OnFinished != nil && c.service > 0 {
			d.OnFinished(c.service, true, true)
		}
	}
	if d.S3Dial == nil {
		return
	}
	t, ok, err := d.loadTarget(ctx)
	if err != nil || !ok {
		return
	}
	s, err := stream.NewS3(stream.S3Config{Endpoint: t.Endpoint, Region: t.Region, Bucket: t.Bucket, AccessKey: t.AccessKey, SecretKey: t.SecretKey, PathStyle: t.PathStyle, AllowHTTP: t.AllowHTTP}, d.S3Dial(t.AllowPrivate))
	if err != nil {
		return
	}
	defer s.Close()
	for _, c := range list {
		actx, cancel := context.WithTimeout(ctx, 30*time.Second)
		n, err := s.AbortIncomplete(actx, c.key)
		cancel()
		if err != nil {
			d.Log.Warn("the incomplete upload of an interrupted backup could not be aborted; a bucket lifecycle rule removes it", "backup", c.id, "err", d.clean(err, t.SecretKey))
		} else if n > 0 {
			d.Log.Info("the incomplete upload of an interrupted backup was aborted", "backup", c.id, "uploads", n)
		}
	}
}

func (d *Deps) list(ctx context.Context, in ListIn) (ListOut, error) {
	info, err := d.db(ctx, in.Service)
	if err != nil {
		return ListOut{}, err
	}
	out := ListOut{Service: in.Service, Engine: info.Engine, Schedule: info.Cron, Timezone: info.TZ, Keep: info.Keep, RestoreTestDays: info.RestoreTestDays, Backups: []BackupOut{}, Restores: []RestoreOut{}}
	var n int
	_ = d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM backup_target`).Scan(&n)
	out.Target = n == 1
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

func (d *Deps) needTarget(ctx context.Context) error {
	var n int
	if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM backup_target`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return actions.Conflict("no S3 target is saved: set one in Settings › Backups first")
	}
	return nil
}

func (d *Deps) queueBackup(ctx context.Context, c actions.Call, in RunIn) (QueuedOut, error) {
	info, err := d.db(ctx, in.Service)
	if err != nil {
		return QueuedOut{}, err
	}
	if err := d.needTarget(ctx); err != nil {
		return QueuedOut{}, err
	}
	payload, _ := json.Marshal(jobPayload{Service: info.ServiceID})
	id, err := d.Jobs.Enqueue(ctx, jobs.NewJob{Kind: jobs.KindBackup, LockKey: jobs.LockKey(info.ServiceID), Actor: jobs.ActorOf(c.Actor),
		Payload: payload, TimeoutS: jobs.BackupJobTimeoutS})
	if err != nil {
		return QueuedOut{}, err
	}
	return QueuedOut{Service: in.Service, Job: id, Status: "queued"}, nil
}

func (d *Deps) queueRestore(ctx context.Context, c actions.Call, in RestoreIn) (QueuedOut, error) {
	info, err := d.db(ctx, in.Service)
	if err != nil {
		return QueuedOut{}, err
	}
	if err := d.needTarget(ctx); err != nil {
		return QueuedOut{}, err
	}
	var state string
	var svc sql.NullInt64
	err = d.DB.R.QueryRowContext(ctx, `SELECT CASE WHEN missing_at IS NOT NULL THEN 'missing' ELSE state END, service_id FROM backups WHERE id = ?`, in.Backup).Scan(&state, &svc)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && svc.Int64 != info.ServiceID) {
		return QueuedOut{}, actions.NotFound("backup %d is not a backup of %s", in.Backup, in.Service)
	}
	if err != nil {
		return QueuedOut{}, err
	}
	if state == "missing" {
		return QueuedOut{}, actions.Conflict("backup %d is gone from the S3 target (removed outside ServerDock, or the target changed): it cannot be restored", in.Backup)
	}
	if state != "verified" {
		return QueuedOut{}, actions.Conflict("backup %d is %s: only a verified backup can be restored", in.Backup, state)
	}
	payload, _ := json.Marshal(jobPayload{Service: info.ServiceID, Backup: in.Backup})
	id, err := d.Jobs.Enqueue(ctx, jobs.NewJob{Kind: jobs.KindRestore, LockKey: jobs.LockKey(info.ServiceID), Actor: jobs.ActorOf(c.Actor),
		Confirm: in.Service, Payload: payload, TimeoutS: jobs.BackupJobTimeoutS})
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
		r.finished(p.Service, true, err)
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
			r.finished(p.Service, false, err)
		}
	}
	return err
}

// finished reports a backup job's end to OnFinished (a cancelled job is not a failure).
func (r *Runner) finished(service int64, scheduled bool, err error) {
	if r.d.OnFinished == nil || service < 1 || errors.Is(err, context.Canceled) {
		return
	}
	r.d.OnFinished(service, scheduled, err != nil)
}

func (r *Runner) requeue(ctx context.Context, service int64) {
	info, err := databases.Lookup(ctx, r.d.DB.R, service)
	if err != nil || info.Cron == "" {
		return
	}
	s, err := cron.Parse(info.Cron, info.TZ)
	if err != nil {
		return
	}
	if next, ok := s.Next(r.d.Now()); ok {
		if _, _, err := r.d.Jobs.EnqueueScheduledBackup(ctx, service, next); err != nil {
			r.d.Log.Warn("the next scheduled backup could not be queued", "service", service, "err", err.Error())
		}
	}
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

func (r *Runner) runBackup(ctx context.Context, job int64, kind string) (runOut, error) {
	p, err := r.payload(ctx, job)
	if err != nil {
		return runOut{}, err
	}
	unlock, err := r.lock(ctx, p.Service)
	if err != nil {
		return runOut{}, err
	}
	defer unlock()
	id, err := r.backup(ctx, p.Service, kind, job)
	if err != nil {
		return runOut{Backup: id, State: "failed"}, err
	}
	r.checkMissing(ctx, p.Service, id) // before retention, so it keeps N copies that really exist
	r.prune(ctx, p.Service)
	if kind == "scheduled" {
		r.queueDueTest(ctx, p.Service, id)
	}
	return runOut{Backup: id, State: "verified"}, nil
}

// PreUpdate takes and verifies a backup of one database before an automatic app update
// (plan 0021 D6). It is the same backup as a manual one, with kind pre_update, under the
// service's lock, and WITHOUT the retention pass that runBackup makes (so an update never
// deletes an older backup). It reports no backup_failed alert: the caller says what
// happened. The returned id is the backup's row, also on failure.
func (r *Runner) PreUpdate(ctx context.Context, service int64) (int64, error) {
	unlock, err := r.lock(ctx, service)
	if err != nil {
		return 0, err
	}
	defer unlock()
	return r.backup(ctx, service, "pre_update", 0)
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

// prepared is what a run needs about the database right now.
type prepared struct {
	info      databases.Info
	target    target
	container string
	env       map[string]string
	rd        *redact.Redactor
}

func (r *Runner) prepare(ctx context.Context, service int64) (prepared, error) {
	d := r.d
	var p prepared
	info, err := databases.Lookup(ctx, d.DB.R, service)
	if err != nil {
		return p, errors.New("the database no longer exists")
	}
	p.info = info
	t, ok, err := d.loadTarget(ctx)
	if err != nil {
		return p, err
	}
	if !ok {
		return p, errors.New("no S3 target is saved")
	}
	p.target = t
	live, err := deploy.Live(ctx, d.DB, d.Box, service)
	if errors.Is(err, deploy.ErrNotLive) {
		return p, errors.New("the database has no live version: deploy it first")
	}
	if err != nil {
		return p, errors.New("the database's variables cannot be read")
	}
	p.env = live.Env
	secrets := []string{t.SecretKey}
	for _, v := range live.Env {
		if len(v) >= 8 {
			secrets = append(secrets, v)
		}
	}
	p.rd = redact.New(secrets...)
	if d.Ops == nil {
		return p, errors.New("the local agent is not available")
	}
	list, err := d.Ops.ContainerList(ctx)
	if err != nil {
		return p, errors.New("Docker could not list the containers")
	}
	svc, dep := strconv.FormatInt(service, 10), strconv.FormatInt(live.Deploy, 10)
	for _, c := range list.Containers {
		if c.Unowned || c.Labels.Service != svc || c.Labels.Deploy != dep {
			continue
		}
		st, err := d.Ops.ContainerInspect(ctx, c.ID)
		if err == nil && st.Owned && st.Running && st.ID == c.ID {
			p.container = c.ID
			break
		}
	}
	if p.container == "" {
		return p, errors.New("the database's live container is not running")
	}
	return p, nil
}

// dumpSpec is the argv and environment of a dump (restore false) or a restore.
func dumpSpec(p prepared, restore bool) (agentops.DumpSpec, error) {
	t, _ := databases.TemplateFor(p.info.Engine)
	s := agentops.DumpSpec{Engine: p.info.Engine}
	switch p.info.Engine {
	case databases.Postgres:
		if pw := p.env[t.PassVar]; pw != "" {
			s.Env = []string{"PGPASSWORD=" + pw}
		}
		if restore {
			// The dump arrives on stdin; one transaction, stopped at the first error, so
			// a failed or cut-short restore commits nothing.
			s.Cmd = []string{"pg_restore", "--clean", "--if-exists", "--no-owner", "--single-transaction", "--exit-on-error", "-U", p.info.User, "-d", p.info.DBName}
		} else {
			s.Cmd = []string{"pg_dump", "-Fc", "-U", p.info.User, "-d", p.info.DBName}
		}
	case databases.MySQL:
		root := p.env[t.RootVar]
		if root == "" {
			return s, errors.New("the database's root password variable is missing")
		}
		s.Env = []string{"MYSQL_PWD=" + root}
		if restore {
			// The dump arrives on stdin (mysqldump output is not one transaction: a
			// failure leaves it part-restored, and the service is flagged).
			s.Cmd = []string{"mysql", "-uroot", p.info.DBName}
		} else {
			s.Cmd = []string{"mysqldump", "--single-transaction", "--routines", "--triggers", "--no-tablespaces", "-uroot", "--databases", p.info.DBName}
		}
	case databases.Redis:
		if pw := p.env[t.PassVar]; pw != "" {
			s.Env = []string{"REDISCLI_AUTH=" + pw}
		}
		if !restore {
			s.Cmd = []string{"redis-cli", "--no-auth-warning", "--rdb", "-"}
		}
	default:
		return s, errors.New("unknown engine")
	}
	return s, nil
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

func objectKey(p prepared, kind string, now time.Time) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	ref := strings.ReplaceAll(p.info.Ref, "/", "-")
	return fmt.Sprintf("%sserverdock/%s/%s-%s-%s.sdbk", p.target.Prefix, ref, now.UTC().Format("20060102T150405Z"), kind, hex.EncodeToString(b[:]))
}

// backup takes one verified backup and records it. A failure leaves the row failed
// with a cleaned, redacted reason, and deletes a partial object.
func (r *Runner) backup(ctx context.Context, service int64, kind string, job int64) (int64, error) {
	d := r.d
	p, perr := r.prepare(ctx, service)
	now := d.Now()
	ref, engine := p.info.Ref, p.info.Engine
	if ref == "" {
		ref, engine = "unknown/unknown", "postgres"
		if i, err := databases.Lookup(ctx, d.DB.R, service); err == nil {
			ref, engine = i.Ref, i.Engine
		}
	}
	key := objectKey(p, kind, now)
	// Rows of failed and retention-deleted backups have no object; they are kept 90 days
	// as history (a schedule that keeps failing must not grow the table without end).
	// A row a restore points at is kept.
	// A copy marked missing is dated by when it was found missing, so it stays visible 90 days.
	_, _ = d.DB.W.ExecContext(ctx, `DELETE FROM backups WHERE service_id = ? AND state IN ('failed', 'deleted') AND COALESCE(missing_at, started_at) < ?
		AND id NOT IN (SELECT backup_id FROM restores) AND id NOT IN (SELECT pre_backup_id FROM restores WHERE pre_backup_id IS NOT NULL)`,
		service, now.Add(-90*24*time.Hour).UTC().Format(timeLayout))
	var jobID any // a backup taken inside another system job (PreUpdate) has no job row of its own
	if job > 0 {
		jobID = job
	}
	res, err := d.DB.W.ExecContext(ctx, `INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, job_id, started_at) VALUES (?, ?, ?, ?, 'running', ?, ?, ?)`,
		service, ref, engine, kind, key, jobID, now.UTC().Format(timeLayout))
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	fail := func(msg string) (int64, error) {
		_, _ = d.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE backups SET state = 'failed', error = ?, finished_at = ? WHERE id = ?`, agent.CleanText(msg, 500), d.Now().UTC().Format(timeLayout), id)
		return id, errors.New(msg)
	}
	if perr != nil {
		return fail(perr.Error())
	}
	spec, err := dumpSpec(p, false)
	if err != nil {
		return fail(err.Error())
	}
	var dataKey [32]byte
	if _, err := rand.Read(dataKey[:]); err != nil {
		return fail("no randomness for the data key")
	}
	if d.Box == nil {
		return fail("the master key is not loaded")
	}
	wrapped, err := d.Box.Seal("backups/"+key, dataKey[:])
	if err != nil {
		return fail("the data key could not be sealed")
	}
	args := agentops.BackupArgs{Container: p.container, Service: service, Target: p.target.S3Target, Key: key,
		DataKey: base64.StdEncoding.EncodeToString(dataKey[:]), Wrapped: base64.StdEncoding.EncodeToString(wrapped), Dump: spec}
	out, err := d.Ops.BackupRun(ctx, args)
	if err != nil {
		return fail("the backup failed: " + r.clean(p, err))
	}
	args.DumpBytes, args.DumpSHA256, args.RawBytes = out.DumpBytes, out.DumpSHA256, out.RawBytes
	args.Wrapped, args.Dump.Cmd, args.Dump.Env = "", nil, nil
	if _, err := d.Ops.BackupVerify(ctx, args); err != nil {
		r.deleteObject(context.WithoutCancel(ctx), p.target, key)
		return fail("the backup was uploaded but did not verify, so it was deleted: " + r.clean(p, err))
	}
	if _, err := d.DB.W.ExecContext(ctx, `UPDATE backups SET state = 'verified', dump_bytes = ?, dump_sha256 = ?, raw_bytes = ?, stored_bytes = ?, finished_at = ? WHERE id = ?`,
		out.DumpBytes, out.DumpSHA256, out.RawBytes, out.StoredBytes, d.Now().UTC().Format(timeLayout), id); err != nil {
		return id, err
	}
	return id, nil
}

func (r *Runner) deleteObject(ctx context.Context, t target, key string) {
	if r.d.S3Dial == nil {
		return
	}
	s, err := stream.NewS3(stream.S3Config{Endpoint: t.Endpoint, Region: t.Region, Bucket: t.Bucket, AccessKey: t.AccessKey, SecretKey: t.SecretKey, PathStyle: t.PathStyle, AllowHTTP: t.AllowHTTP}, r.d.S3Dial(t.AllowPrivate))
	if err != nil {
		return
	}
	defer s.Close()
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := s.DeleteObject(dctx, key); err != nil {
		r.d.Log.Warn("a backup object could not be deleted", "err", r.d.clean(err, t.SecretKey))
	}
}

// Bounds of the HEAD pass (plan 0026 C).
const (
	maxHeads    = 50
	headTimeout = 10 * time.Second
)

// headPassLimit is the total time of one pass (a variable so a test can shorten it).
var headPassLimit = 60 * time.Second

// MissingNotice is what a restore says about a copy that is no longer in the bucket.
const MissingNotice = "This backup is no longer in the S3 target (removed outside ServerDock, or the target changed)."

// s3For opens a client for the target (nil when S3 is not wired).
func (r *Runner) s3For(t target) (*stream.S3, error) {
	return stream.NewS3(stream.S3Config{Endpoint: t.Endpoint, Region: t.Region, Bucket: t.Bucket, AccessKey: t.AccessKey, SecretKey: t.SecretKey, PathStyle: t.PathStyle, AllowHTTP: t.AllowHTTP}, r.d.S3Dial(t.AllowPrivate))
}

// markMissing sets state = 'deleted' and missing_at in one write, only for a verified row.
func (r *Runner) markMissing(ctx context.Context, id int64) {
	if _, err := r.d.DB.W.ExecContext(ctx, `UPDATE backups SET state = 'deleted', missing_at = ? WHERE id = ? AND state = 'verified'`, r.d.Now().UTC().Format(timeLayout), id); err != nil {
		r.d.Log.Warn("a missing backup copy could not be marked", "backup", id, "err", err.Error())
	}
}

// checkMissing HEADs the verified copies of a database (newest first, at most 50, 10 s
// each, 60 s in all) and marks one that answers 404 as gone: state = 'deleted' and
// missing_at in one write, so retention never counts it as a verified copy again.
//
// Safeguards: the backup that was just made (newID) must be the first row and must answer
// 200, or nothing is marked (a bucket or proxy that answers 404 to everything proves
// nothing); only copies taken since the target was last saved are asked (a deliberate
// change of bucket does not mark the old copies); it stops at the first answer that is not
// a 404 (a network problem or a 403 never marks anything); a copy a running restore uses
// is skipped. It runs after a successful backup and before prune.
func (r *Runner) checkMissing(ctx context.Context, service, newID int64) {
	d := r.d
	if d.S3Dial == nil {
		return
	}
	ctx, cancelAll := context.WithTimeout(ctx, headPassLimit)
	defer cancelAll()
	var since string
	if err := d.DB.R.QueryRowContext(ctx, `SELECT updated_at FROM backup_target WHERE id = 1`).Scan(&since); err != nil {
		return
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT id, object_key FROM backups WHERE service_id = ? AND state = 'verified' AND started_at >= ?
		AND id NOT IN (SELECT backup_id FROM restores WHERE state = 'running') ORDER BY id DESC LIMIT ?`, service, since, maxHeads)
	if err != nil {
		return
	}
	type copyRow struct {
		id  int64
		key string
	}
	var list []copyRow
	for rows.Next() {
		var c copyRow
		if rows.Scan(&c.id, &c.key) == nil {
			list = append(list, c)
		}
	}
	rows.Close()
	if len(list) == 0 || list[0].id != newID {
		return
	}
	t, ok, err := d.loadTarget(ctx)
	if err != nil || !ok {
		return
	}
	s, err := r.s3For(t)
	if err != nil {
		return
	}
	defer s.Close()
	for i, c := range list {
		hctx, cancel := context.WithTimeout(ctx, headTimeout)
		found, err := s.HeadObject(hctx, c.key)
		cancel()
		if err != nil {
			d.Log.Warn("a backup copy could not be checked in the bucket; the check stops here", "backup", c.id, "err", d.clean(err, t.SecretKey))
			return
		}
		if i == 0 && !found {
			d.Log.Warn("the backup just made was not found in the bucket; no copy is marked missing", "backup", c.id)
			return
		}
		if !found {
			r.markMissing(ctx, c.id)
		}
	}
}

// sinceTarget reports whether a backup was taken since the target was last saved.
func (r *Runner) sinceTarget(ctx context.Context, id int64) bool {
	var ok bool
	err := r.d.DB.R.QueryRowContext(ctx, `SELECT b.started_at >= t.updated_at FROM backups b, backup_target t WHERE b.id = ? AND t.id = 1`, id).Scan(&ok)
	return err == nil && ok
}

// copyGone asks whether one verified copy is gone from the bucket (a 404). Any other
// outcome, including no S3 or an error, is "not known to be gone".
func (r *Runner) copyGone(ctx context.Context, key string) bool {
	d := r.d
	if d.S3Dial == nil {
		return false
	}
	t, ok, err := d.loadTarget(ctx)
	if err != nil || !ok {
		return false
	}
	s, err := r.s3For(t)
	if err != nil {
		return false
	}
	defer s.Close()
	hctx, cancel := context.WithTimeout(ctx, headTimeout)
	defer cancel()
	found, err := s.HeadObject(hctx, key)
	return err == nil && !found
}

// prune applies retention after a successful backup (plan 0008 D18): the newest
// `keep` verified scheduled or manual backups stay; pre-restore and pre-update backups
// stay 7 days, except the newest pre-update backup of the database, which always stays
// (plan 0021 D6).
// An object that cannot be deleted keeps its row as it is, to be tried next time.
func (r *Runner) prune(ctx context.Context, service int64) {
	d := r.d
	info, err := databases.Lookup(ctx, d.DB.R, service)
	if err != nil {
		return
	}
	cutoff := d.Now().Add(-PreRestoreKeep).UTC().Format(timeLayout)
	rows, err := d.DB.R.QueryContext(ctx, `SELECT id, object_key FROM backups WHERE service_id = ? AND state = 'verified' AND (
		(kind IN ('scheduled', 'manual') AND id NOT IN (SELECT id FROM backups WHERE service_id = ? AND state = 'verified' AND kind IN ('scheduled', 'manual') ORDER BY id DESC LIMIT ?))
		OR (kind = 'pre_restore' AND started_at < ?)
		OR (kind = 'pre_update' AND started_at < ? AND id NOT IN (SELECT max(id) FROM backups WHERE service_id = ? AND state = 'verified' AND kind = 'pre_update')))
		AND id NOT IN (SELECT backup_id FROM restores WHERE state = 'running')
		AND id NOT IN (SELECT backup_id FROM restore_tests WHERE state = 'running' AND backup_id IS NOT NULL)`, service, service, info.Keep, cutoff, cutoff, service)
	if err != nil {
		return
	}
	type old struct {
		id  int64
		key string
	}
	var list []old
	for rows.Next() {
		var o old
		if rows.Scan(&o.id, &o.key) == nil {
			list = append(list, o)
		}
	}
	rows.Close()
	if len(list) == 0 || d.S3Dial == nil {
		return
	}
	t, ok, err := d.loadTarget(ctx)
	if err != nil || !ok {
		return
	}
	s, err := stream.NewS3(stream.S3Config{Endpoint: t.Endpoint, Region: t.Region, Bucket: t.Bucket, AccessKey: t.AccessKey, SecretKey: t.SecretKey, PathStyle: t.PathStyle, AllowHTTP: t.AllowHTTP}, d.S3Dial(t.AllowPrivate))
	if err != nil {
		return
	}
	defer s.Close()
	for _, o := range list {
		dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := s.DeleteObject(dctx, o.key)
		cancel()
		if err != nil {
			d.Log.Warn("an old backup could not be deleted; retention tries again after the next backup", "backup", o.id, "err", d.clean(err, t.SecretKey))
			continue
		}
		_, _ = d.DB.W.ExecContext(ctx, `UPDATE backups SET state = 'deleted' WHERE id = ?`, o.id)
	}
}

func (r *Runner) runRestore(ctx context.Context, job int64) (runOut, error) {
	d := r.d
	p, err := r.payload(ctx, job)
	if err != nil {
		return runOut{}, err
	}
	unlock, err := r.lock(ctx, p.Service)
	if err != nil {
		return runOut{}, err
	}
	defer unlock()
	var b struct {
		key, sha, state string
		dump, raw       int64
	}
	if err := d.DB.R.QueryRowContext(ctx, `SELECT object_key, COALESCE(dump_sha256, ''), state, COALESCE(dump_bytes, 0), COALESCE(raw_bytes, 0) FROM backups WHERE id = ? AND service_id = ?`,
		p.Backup, p.Service).Scan(&b.key, &b.sha, &b.state, &b.dump, &b.raw); err != nil {
		return runOut{}, errors.New("the backup no longer exists")
	}
	if b.state != "verified" {
		return runOut{}, fmt.Errorf("backup %d is %s: only a verified backup can be restored", p.Backup, b.state)
	}
	now := d.Now().UTC().Format(timeLayout)
	res, err := d.DB.W.ExecContext(ctx, `INSERT INTO restores(service_id, backup_id, state, job_id, started_at) VALUES (?, ?, 'running', ?, ?)`, p.Service, p.Backup, job, now)
	if err != nil {
		return runOut{}, err
	}
	rid, _ := res.LastInsertId()
	finish := func(state, msg string) {
		var e any
		if msg != "" {
			e = agent.CleanText(msg, 500)
		}
		_, _ = d.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE restores SET state = ?, error = ?, finished_at = ? WHERE id = ?`, state, e, d.Now().UTC().Format(timeLayout), rid)
	}
	// 0. The copy must still be in the bucket: a missing one fails fast, before a pre-restore
	// backup is taken for nothing.
	if r.copyGone(ctx, b.key) {
		// A copy taken before the target was last saved may simply be at the old bucket:
		// the restore fails the same way, but the row is left alone.
		if r.sinceTarget(ctx, p.Backup) {
			r.markMissing(context.WithoutCancel(ctx), p.Backup)
		}
		finish("failed", "nothing was restored: "+MissingNotice)
		return runOut{Restore: rid, State: "failed"}, errors.New(MissingNotice)
	}
	// 1. The pre-restore backup. Without it, nothing is restored.
	pre, err := r.backup(ctx, p.Service, "pre_restore", job)
	_, _ = d.DB.W.ExecContext(ctx, `UPDATE restores SET pre_backup_id = ? WHERE id = ?`, pre, rid)
	if err != nil {
		msg := "nothing was restored: the pre-restore backup failed: " + err.Error()
		finish("failed", msg)
		return runOut{Restore: rid, State: "failed"}, errors.New(msg)
	}
	// 2. The restore.
	pp, err := r.prepare(ctx, p.Service)
	if err != nil {
		msg := "nothing was restored: " + err.Error()
		finish("failed", msg)
		return runOut{Restore: rid, State: "failed"}, errors.New(msg)
	}
	spec, err := dumpSpec(pp, true)
	if err != nil {
		finish("failed", "nothing was restored: "+err.Error())
		return runOut{Restore: rid, State: "failed"}, err
	}
	// The data key is in the object's header, sealed by the master key, which only the
	// control plane holds: it reads the header here and unseals the key for the op.
	open := r.openKey
	if r.openKeyFn != nil {
		open = r.openKeyFn
	}
	dataKey, err := open(ctx, pp.target, b.key)
	var se *stream.StatusError
	if errors.As(err, &se) && se.Status == http.StatusNotFound {
		r.markMissing(context.WithoutCancel(ctx), p.Backup)
		finish("failed", "nothing was restored: "+MissingNotice)
		return runOut{Restore: rid, State: "failed"}, errors.New(MissingNotice)
	}
	if err != nil {
		finish("failed", "nothing was restored: "+r.clean(pp, err))
		return runOut{Restore: rid, State: "failed"}, err
	}
	_, err = d.Ops.BackupRestore(ctx, agentops.BackupArgs{Container: pp.container, Service: p.Service, Target: pp.target.S3Target, Key: b.key,
		DataKey: base64.StdEncoding.EncodeToString(dataKey), Dump: spec, DumpBytes: b.dump, DumpSHA256: b.sha, RawBytes: b.raw})
	if err != nil {
		msg := fmt.Sprintf("the restore failed and the database may be partly restored; backup %d (taken just before) can bring it back: %s", pre, r.clean(pp, err))
		finish("failed", msg)
		_, _ = d.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE services SET needs_attention = ? WHERE id = ? AND (needs_attention IS NULL OR needs_attention = ?)`,
			deploy.AttentionRestoreInterrupted, p.Service, deploy.AttentionDeleteConfirmAgain)
		return runOut{Restore: rid, State: "failed"}, errors.New(msg)
	}
	finish("succeeded", "")
	_, _ = d.DB.W.ExecContext(ctx, `UPDATE services SET needs_attention = NULL WHERE id = ? AND needs_attention = ?`, p.Service, deploy.AttentionRestoreInterrupted)
	return runOut{Restore: rid, State: "succeeded"}, nil
}

// errWrongKey: the backup was made with another master key.
var errWrongKey = errors.New("the backup's data key cannot be opened with this master key")

// openKey reads the header of a backup object and unseals its data key with the
// master key. Only the first few hundred bytes are read.
func (r *Runner) openKey(ctx context.Context, t target, key string) ([]byte, error) {
	if r.d.S3Dial == nil || r.d.Box == nil {
		return nil, errors.New("S3 or the master key is not available")
	}
	s, err := stream.NewS3(stream.S3Config{Endpoint: t.Endpoint, Region: t.Region, Bucket: t.Bucket, AccessKey: t.AccessKey, SecretKey: t.SecretKey, PathStyle: t.PathStyle, AllowHTTP: t.AllowHTTP}, r.d.S3Dial(t.AllowPrivate))
	if err != nil {
		return nil, err
	}
	defer s.Close()
	gctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	body, _, err := s.GetObject(gctx, key)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	wrapped, _, _, err := stream.ReadHeader(body)
	if err != nil {
		return nil, err
	}
	var dk []byte
	if r.d.OpenWrapped != nil {
		dk, err = r.d.OpenWrapped("backups/"+key, wrapped)
	} else {
		dk, err = r.d.Box.Open("backups/"+key, wrapped)
	}
	if err != nil || len(dk) != 32 {
		return nil, errWrongKey
	}
	return dk, nil
}
