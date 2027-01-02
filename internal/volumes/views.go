package volumes

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/cron"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// What the screens see. No address of a target and no raw text of an error.

// The label of a verified copy.
const (
	labelStop = "Verified"
	labelLive = "Stored correctly. Files that changed during the copy may be missing."
)

// BackupOut is one copy.
type BackupOut struct {
	ID           int64    `json:"id"`
	TargetID     int64    `json:"target_id,omitempty" doc:"where the copy lies"`
	Kind         string   `json:"kind" doc:"scheduled, manual (by a signed-in person) or token (by an API token; counted by the retention on its own)"`
	Mode         string   `json:"mode" doc:"stop or live"`
	State        string   `json:"state" doc:"running, verified, failed or deleted"`
	Label        string   `json:"label,omitempty" doc:"what a verified copy may claim"`
	Warning      string   `json:"warning,omitempty" doc:"much smaller than the copy before: no old copy is deleted until volumes.accept_copy"`
	ChangedFiles int64    `json:"changed_files,omitempty" doc:"how many files changed, or could not be read, while a live copy read them"`
	ChangedNames []string `json:"changed_names,omitempty" doc:"up to five of those files; only for a signed-in administrator"`
	Error        string   `json:"error,omitempty"`
	AppDown      string   `json:"app_down,omitempty" doc:"set when the app did not answer after this copy stopped it, until it is seen to answer again; the copy's own outcome is state and error"`
	RawBytes     int64    `json:"raw_bytes,omitempty"`
	StoredBytes  int64    `json:"stored_bytes,omitempty"`
	Entries      int64    `json:"entries,omitempty"`
	Skipped      int64    `json:"skipped,omitempty" doc:"devices left out"`
	HoldMS       int64    `json:"hold_ms,omitempty" doc:"how long the app was down"`
	CopyMS       int64    `json:"copy_ms,omitempty"`
	StartedAt    string   `json:"started_at"`
	FinishedAt   string   `json:"finished_at,omitempty"`
}

// SpareOut is a volume kept beside the one in use.
type SpareOut struct {
	ID     int64  `json:"id" doc:"what volumes.switch and volumes.remove_kept take"`
	State  string `json:"state" doc:"filling, ready, kept, failed or found"`
	Reason string `json:"reason" doc:"restore, load, upgrade, undo or found"`
	Backup int64  `json:"backup,omitempty" doc:"the copy it was restored from"`
	Since  string `json:"since"`
	// The size is what a copy measured, never a walk over the files.
	SizeBytes int64  `json:"size_bytes,omitempty" doc:"what its files took when last measured (what removing it frees, about); absent: unknown"`
	SizeAt    string `json:"size_at,omitempty" doc:"when it was measured"`
	// SwitchNotes is what to read before volumes.switch to this volume of a database.
	SwitchNotes []string `json:"switch_notes,omitempty" doc:"for a database's volume that can be switched to: what to read before volumes.switch"`
	// EarlyWrites is shown with the volume and again before volumes.remove_kept.
	EarlyWrites string `json:"early_writes,omitempty" doc:"set when something may have run on it without the switch being recorded: it may hold writes that are nowhere else"`
}

// RestoreOut is how the newest restore of a volume went, read from its job.
type RestoreOut struct {
	State      string `json:"state" doc:"waiting, running, done or failed"`
	Backup     int64  `json:"backup,omitempty" doc:"the copy it restores"`
	QueuedAt   string `json:"queued_at"`
	StartedAt  string `json:"started_at,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
	Reason     string `json:"reason,omitempty" doc:"why it failed; ServerDock's own words, with no name of a file"`
	Spare      int64  `json:"spare,omitempty" doc:"the volume it made and kept: what volumes.switch takes"`
}

// VolumeOut is one volume of a service.
type VolumeOut struct {
	Name       string `json:"name"`
	MountPath  string `json:"mount_path"`
	Database   string `json:"database,omitempty" doc:"set for the data volume of a database: it is copied with stop only"`
	Schedule   string `json:"schedule,omitempty"`
	Timezone   string `json:"timezone,omitempty"`
	Keep       int    `json:"keep,omitempty"`
	Mode       string `json:"mode,omitempty" doc:"empty: never set"`
	MaxMinutes int    `json:"max_minutes,omitempty"`
	NextRun    string `json:"next_run,omitempty"`
	Paused     string `json:"paused,omitempty" doc:"why the schedule is paused; saving it again ends the pause"`
	TargetID   int64  `json:"target_id,omitempty" doc:"the target this volume names; 0: it follows the default"`
	// SizeWarning is set when the next copy may be too large for its target.
	SizeWarning string      `json:"size_warning,omitempty"`
	LastBackup  *BackupOut  `json:"last_backup,omitempty"`
	Spares      []SpareOut  `json:"spares,omitempty"`
	AppDown     string      `json:"app_down,omitempty" doc:"set when a copy of this volume left the app down, until it is seen to answer again"`
	LastRestore *RestoreOut `json:"last_restore,omitempty"`
}

// ListOut is the output of volumes.list.
type ListOut struct {
	Service string      `json:"service"`
	Target  bool        `json:"target" doc:"whether a backup target is saved"`
	Volumes []VolumeOut `json:"volumes"`
}

// BackupsOut is the output of volumes.backups.
type BackupsOut struct {
	Service string      `json:"service"`
	Volume  string      `json:"volume"`
	Backups []BackupOut `json:"backups"`
}

const backupColumns = `COALESCE(target_id, 0), id, kind, mode, state, COALESCE(warning, ''), COALESCE(changed, ''), COALESCE(error, ''), COALESCE(raw_bytes, 0), COALESCE(stored_bytes, 0),
	COALESCE(entries, 0), COALESCE(skipped, 0), COALESCE(hold_ms, 0), COALESCE(copy_ms, 0), started_at, COALESCE(finished_at, '')`

func scanBackup(row interface{ Scan(...any) error }) (BackupOut, error) {
	var b BackupOut
	var changed string
	err := row.Scan(&b.TargetID, &b.ID, &b.Kind, &b.Mode, &b.State, &b.Warning, &changed, &b.Error, &b.RawBytes, &b.StoredBytes, &b.Entries, &b.Skipped, &b.HoldMS, &b.CopyMS, &b.StartedAt, &b.FinishedAt)
	b.Error, b.AppDown, _ = strings.Cut(b.Error, appDownMark)
	if changed != "" && err == nil {
		var c changedFiles
		if err := json.Unmarshal([]byte(changed), &c); err != nil {
			return b, err
		}
		b.ChangedFiles, b.ChangedNames = c.Count, c.Names
	}
	if b.State == "verified" {
		b.Label = labelStop
		if b.Mode == ModeLive {
			b.Label = labelLive
		}
	}
	return b, err
}

// changedFiles is the changed column of a copy.
type changedFiles struct {
	Count int64    `json:"count"`
	Names []string `json:"names"`
}

// appDownMark parts a copy's error column into the copy's error and that the app did not come
// back. No cleaned text holds it.
const appDownMark = "\x1f"

// hideNames leaves of a copy's changed files only their number for everyone but a signed-in
// administrator: a file's name is the app's data, which a read token or a member's session must
// not get.
func hideNames(a actions.Actor, b *BackupOut) {
	if b != nil && (a.Kind() != actions.KindUser || !a.Admin()) {
		b.ChangedNames = nil
	}
}

// settings is a volume_schedules row; the zero value with keep 7 when there is none.
type settings struct {
	found            bool
	cron, tz, mode   string
	keep, maxHoldMin int
	target           int64 // 0: the default
	paused           string
}

func (d *Deps) settings(ctx context.Context, q queryer, service int64, volume string) (settings, error) {
	s := settings{tz: "UTC", keep: 7, maxHoldMin: 30}
	err := q.QueryRowContext(ctx, `SELECT COALESCE(schedule_cron, ''), schedule_tz, keep, mode, max_hold_min, COALESCE(target_id, 0), COALESCE(paused_reason, '') FROM volume_schedules WHERE service_id = ? AND volume = ?`, service, volume).
		Scan(&s.cron, &s.tz, &s.keep, &s.mode, &s.maxHoldMin, &s.target, &s.paused)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	s.found = err == nil
	return s, err
}

func (d *Deps) volumeOut(ctx context.Context, service int64, name string) (VolumeOut, error) {
	v, err := d.load(ctx, d.DB.R, service, name)
	if err != nil {
		return VolumeOut{}, err
	}
	s, err := d.settings(ctx, d.DB.R, service, name)
	if err != nil {
		return VolumeOut{}, err
	}
	out := VolumeOut{Name: name, MountPath: v.target, Database: v.engine}
	if s.found {
		out.Schedule, out.Timezone, out.Keep, out.Mode, out.MaxMinutes, out.Paused, out.TargetID = s.cron, s.tz, s.keep, s.mode, s.maxHoldMin, s.paused, s.target
		if t, ok, err := d.Jobs.Store().QueuedScheduledVolumeBackup(ctx, service, name); err != nil {
			return out, err
		} else if ok {
			out.NextRun = t.UTC().Format(timeLayout)
		}
	}
	last, err := scanBackup(d.DB.R.QueryRowContext(ctx, `SELECT `+backupColumns+` FROM volume_backups WHERE service_id = ? AND volume = ? AND state <> 'deleted' ORDER BY id DESC LIMIT 1`, service, name))
	switch {
	case err == nil:
		out.LastBackup = &last
	case !errors.Is(err, sql.ErrNoRows):
		return out, err
	}
	// Not only the newest copy's: a later live one says nothing about the app.
	var down string
	err = d.DB.R.QueryRowContext(ctx, `SELECT error FROM volume_backups WHERE service_id = ? AND volume = ? AND instr(error, ?) > 0 ORDER BY id DESC LIMIT 1`, service, name, appDownMark).Scan(&down)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	_, out.AppDown, _ = strings.Cut(down, appDownMark)
	if out.LastRestore, err = d.lastRestore(ctx, service, name); err != nil {
		return out, err
	}
	if out.SizeWarning, err = d.sizeWarning(ctx, service, name, s.target); err != nil {
		return out, err
	}
	pooler, err := deploy.PoolerNotes(ctx, d.DB.R, service)
	if err != nil {
		return out, err
	}
	// The size: the newest copy read from that very Docker volume, or else, for a restored one
	// that was never copied, what was written into it.
	rows, err := d.DB.R.QueryContext(ctx, `SELECT x.id, x.state, x.reason, COALESCE(x.volume_backup_id, 0), x.since,
		COALESCE(b.raw_bytes, CASE WHEN x.state IN ('ready', 'kept') THEN x.raw_bytes END, 0),
		COALESCE(b.finished_at, CASE WHEN x.state IN ('ready', 'kept') AND x.raw_bytes IS NOT NULL THEN x.since END, ''),
		`+deploy.EarlyWrites+`, COALESCE(x.engine_version, '')
		FROM spare_volumes x LEFT JOIN volume_backups b ON b.id = (SELECT max(id) FROM volume_backups WHERE service_id = x.service_id AND volume = x.volume AND part = x.part AND state IN ('verified', 'deleted'))
		WHERE x.service_id = ? AND x.volume = ? ORDER BY x.id DESC LIMIT 50`, service, name)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var sp SpareOut
		var early bool
		var version string
		if err := rows.Scan(&sp.ID, &sp.State, &sp.Reason, &sp.Backup, &sp.Since, &sp.SizeBytes, &sp.SizeAt, &early, &version); err != nil {
			return out, err
		}
		if early {
			sp.EarlyWrites = deploy.EarlyWritesNote(version)
		}
		if v.engine != "" && (sp.State == "ready" || sp.State == "kept" || sp.State == "found") {
			sp.SwitchNotes = append(deploy.SwitchNotes(v.engine, "", "", ""), pooler...)
		}
		out.Spares = append(out.Spares, sp)
	}
	return out, rows.Err()
}

// lastRestore is the newest restore job of a volume; nil when there is none.
func (d *Deps) lastRestore(ctx context.Context, service int64, volume string) (*RestoreOut, error) {
	var out RestoreOut
	var state, reason string
	err := d.DB.R.QueryRowContext(ctx, `SELECT j.state, COALESCE(json_extract(j.payload_json, '$.backup'), 0), j.enqueued_at, COALESCE(j.started_at, ''), COALESCE(j.finished_at, ''), COALESCE(j.error, ''),
		COALESCE((SELECT id FROM spare_volumes WHERE job_id = j.id AND state IN ('ready', 'kept')), 0)
		FROM jobs j WHERE j.kind = ? AND j.lock_key = ? AND json_extract(j.payload_json, '$.volume') = ? ORDER BY j.id DESC LIMIT 1`, jobs.KindVolumeRestore, jobs.LockKey(service), volume).
		Scan(&state, &out.Backup, &out.QueuedAt, &out.StartedAt, &out.FinishedAt, &reason, &out.Spare)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	switch state {
	case jobs.StateRunning:
		out.State = "running"
	case jobs.StateSucceeded:
		out.State = "done"
	case jobs.StateFailed, jobs.StateCancelled:
		out.State, out.Reason = "failed", agent.CleanText(reason, 400)
		if out.Reason == "" {
			out.Reason = state
		}
	default:
		out.State = "waiting"
	}
	return &out, nil
}

// cameBack ends app_down once the app is seen to answer again: looked at when the copies are
// read, and only while one of them says that it is down.
// Its arguments are the app_down fields that are about to be answered.
func (d *Deps) cameBack(ctx context.Context, service int64, fields ...*string) {
	down := slices.ContainsFunc(fields, func(f *string) bool { return *f != "" })
	if !down || d.Answers == nil || !d.Answers(ctx, service) {
		return
	}
	if _, err := d.DB.W.ExecContext(ctx, `UPDATE volume_backups SET error = NULLIF(substr(error, 1, instr(error, ?1) - 1), '') WHERE service_id = ?2 AND instr(error, ?1) > 0`, appDownMark, service); err != nil {
		d.Log.Warn("that an app answers again could not be recorded", "service", service, "err", err.Error())
		return
	}
	for _, f := range fields {
		*f = ""
	}
}

// sizeWarning says before the start that a copy the size of the last one may not fit.
func (d *Deps) sizeWarning(ctx context.Context, service int64, volume string, target int64) (string, error) {
	var raw int64
	err := d.DB.R.QueryRowContext(ctx, `SELECT COALESCE((SELECT raw_bytes FROM volume_backups WHERE service_id = ? AND volume = ? AND state = 'verified' ORDER BY id DESC LIMIT 1), 0)
		FROM backup_targets WHERE kind = 's3' AND removed_at IS NULL AND (id = ? OR (? = 0 AND is_default = 1))`, service, volume, target, target).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return stream.SizeWarning(raw), err
}

func (d *Deps) list(ctx context.Context, in ServiceIn) (ListOut, error) {
	id, err := d.serviceID(ctx, in.Service)
	if err != nil {
		return ListOut{}, err
	}
	out := ListOut{Service: in.Service, Volumes: []VolumeOut{}, Target: d.needTarget(ctx, 0) == nil}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT name FROM service_volumes WHERE service_id = ? AND kind = 'volume' AND detached_at IS NULL ORDER BY name`, id)
	if err != nil {
		return out, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return out, err
		}
		names = append(names, n)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return out, err
	}
	for _, n := range names {
		v, err := d.volumeOut(ctx, id, n)
		if err != nil {
			return out, err
		}
		out.Volumes = append(out.Volumes, v)
	}
	var down []*string
	for i := range out.Volumes {
		v := &out.Volumes[i]
		down = append(down, &v.AppDown)
		if v.LastBackup != nil {
			down = append(down, &v.LastBackup.AppDown)
		}
	}
	d.cameBack(ctx, id, down...)
	return out, nil
}

func (d *Deps) backups(ctx context.Context, in VolumeIn) (BackupsOut, error) {
	id, err := d.serviceID(ctx, in.Service)
	if err != nil {
		return BackupsOut{}, err
	}
	out := BackupsOut{Service: in.Service, Volume: in.Volume, Backups: []BackupOut{}}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT `+backupColumns+` FROM volume_backups WHERE service_id = ? AND volume = ? ORDER BY id DESC LIMIT 100`, id, in.Volume)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		b, err := scanBackup(rows)
		if err != nil {
			return out, err
		}
		out.Backups = append(out.Backups, b)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return out, err
	}
	down := make([]*string, len(out.Backups))
	for i := range out.Backups {
		down[i] = &out.Backups[i].AppDown
	}
	d.cameBack(ctx, id, down...)
	return out, nil
}

func (d *Deps) scheduleSet(ctx context.Context, in ScheduleIn) (VolumeOut, error) {
	id, err := d.serviceID(ctx, in.Service)
	if err != nil {
		return VolumeOut{}, err
	}
	v, err := d.load(ctx, d.DB.R, id, in.Volume)
	if err != nil {
		return VolumeOut{}, err
	}
	if err := checkMode(v, in.Mode); err != nil {
		return VolumeOut{}, err
	}
	tz, keep, maxMin := in.Timezone, in.Keep, in.MaxMinutes
	if tz == "" {
		tz = "UTC"
	}
	if keep == 0 {
		keep = 7
	}
	if maxMin == 0 {
		maxMin = 30
	}
	var expr sql.NullString
	var sched *cron.Schedule
	if in.Schedule != "" {
		if err := d.needTarget(ctx, in.Target); err != nil {
			return VolumeOut{}, err
		}
		if sched, err = cron.Parse(in.Schedule, tz); err != nil {
			return VolumeOut{}, actions.InvalidInput("%v", err)
		}
		expr = sql.NullString{String: sched.String(), Valid: true}
	}
	var target any
	if in.Target > 0 {
		if err := d.needTarget(ctx, in.Target); err != nil {
			return VolumeOut{}, err
		}
		target = in.Target
	}
	if _, err := d.DB.W.ExecContext(ctx, `INSERT INTO volume_schedules(service_id, volume, schedule_cron, schedule_tz, keep, mode, max_hold_min, target_id, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(service_id, volume) DO UPDATE SET schedule_cron = excluded.schedule_cron, schedule_tz = excluded.schedule_tz, keep = excluded.keep,
			mode = excluded.mode, max_hold_min = excluded.max_hold_min, target_id = excluded.target_id, paused_reason = NULL`,
		id, in.Volume, expr, tz, keep, in.Mode, maxMin, target, d.Now().UTC().Format(timeLayout)); err != nil {
		return VolumeOut{}, err
	}
	if sched == nil {
		err = d.Jobs.DropScheduledVolumeBackup(ctx, id, in.Volume)
	} else if next, ok := sched.Next(d.Now()); ok {
		_, _, err = d.Jobs.EnqueueScheduledVolumeBackup(ctx, id, in.Volume, next)
	}
	if err != nil {
		return VolumeOut{}, err
	}
	return d.volumeOut(ctx, id, in.Volume)
}

// tokenGap is the least time between two copies of a volume that tokens ask for.
const tokenGap = 10 * time.Minute

// tokenStopEvery is how often an API token may stop an app for a copy.
const tokenStopEvery = 6 * time.Hour

func (d *Deps) queueBackup(ctx context.Context, c actions.Call, in BackupIn) (QueuedOut, error) {
	id, err := d.serviceID(ctx, in.Service)
	if err != nil {
		return QueuedOut{}, err
	}
	v, err := d.load(ctx, d.DB.R, id, in.Volume)
	if err != nil {
		return QueuedOut{}, err
	}
	if err := checkMode(v, in.Mode); err != nil {
		return QueuedOut{}, err
	}
	token := c.Actor.Kind() == actions.KindToken
	// The looks below and the queuing are one step: calls sent at once would all pass them.
	d.queueMu.Lock()
	defer d.queueMu.Unlock()
	if token {
		s, err := d.settings(ctx, d.DB.R, id, in.Volume)
		if err != nil {
			return QueuedOut{}, err
		}
		if s.cron == "" || s.mode != in.Mode {
			return QueuedOut{}, actions.Conflict("an API token may only copy a volume that has a schedule, in the schedule's mode")
		}
		if in.Mode == ModeStop {
			// Every attempt counts, a failed one too: each stops the app.
			var recent int
			since := d.Now().Add(-tokenStopEvery).UTC().Format(timeLayout)
			if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM volume_backups WHERE service_id = ? AND volume = ? AND kind = 'token' AND mode = 'stop' AND started_at > ?`, id, in.Volume, since).Scan(&recent); err != nil {
				return QueuedOut{}, err
			}
			if recent > 0 {
				return QueuedOut{}, actions.Conflict("an API token may stop the app for a copy once in 6 hours")
			}
		}
	}
	s, err := d.settings(ctx, d.DB.R, id, in.Volume)
	if err != nil {
		return QueuedOut{}, err
	}
	if err := d.needTarget(ctx, s.target); err != nil {
		return QueuedOut{}, err
	}
	if in.Mode == ModeStop {
		if name, err := d.Running(ctx, id); err != nil {
			return QueuedOut{}, err
		} else if name != "" {
			return QueuedOut{}, actions.Conflict("%s is running: wait for its end, or stop it", name)
		}
	}
	// A person is not refused because a token's copy waits: it would keep them out for good.
	var waiting, tokens int
	if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE json_extract(payload_json, '$.token')) FROM jobs
		WHERE kind = ?1 AND lock_key = ?2 AND json_extract(payload_json, '$.volume') = ?3
		AND (state = 'running' OR (state = 'queued' AND (?4 OR json_extract(payload_json, '$.token') IS NOT 1)))`,
		jobs.KindVolumeBackup, jobs.LockKey(id), in.Volume, token).Scan(&waiting, &tokens); err != nil {
		return QueuedOut{}, err
	}
	switch {
	case waiting > 0 && tokens == waiting && !token:
		return QueuedOut{}, actions.Conflict("a copy of this volume that an API token asked for is running; try again when it has ended")
	case waiting > 0:
		return QueuedOut{}, actions.Conflict("a copy of this volume is queued or running already")
	}
	if token && in.Mode != ModeStop {
		// Counted by the jobs, so that a failed one counts, whenever it failed.
		var recent int
		if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE kind = ? AND lock_key = ? AND json_extract(payload_json, '$.volume') = ? AND json_extract(payload_json, '$.token') AND enqueued_at > ?`,
			jobs.KindVolumeBackup, jobs.LockKey(id), in.Volume, jobs.FormatTime(d.Now().Add(-tokenGap))).Scan(&recent); err != nil {
			return QueuedOut{}, err
		}
		if recent > 0 {
			return QueuedOut{}, actions.Conflict("an API token may copy a volume once in 10 minutes")
		}
	}
	payload, _ := json.Marshal(jobPayload{Service: id, Volume: in.Volume, Mode: in.Mode, Token: token})
	job, err := d.Jobs.Enqueue(ctx, jobs.NewJob{Kind: jobs.KindVolumeBackup, LockKey: jobs.LockKey(id), Actor: jobs.ActorOf(c.Actor), Payload: payload, TimeoutS: jobs.BackupJobTimeoutS})
	if err != nil {
		return QueuedOut{}, err
	}
	return QueuedOut{Service: in.Service, Job: job, Status: "queued"}, nil
}

func (d *Deps) acceptCopy(ctx context.Context, in AcceptIn) (BackupOut, error) {
	id, err := d.serviceID(ctx, in.Service)
	if err != nil {
		return BackupOut{}, err
	}
	res, err := d.DB.W.ExecContext(ctx, `UPDATE volume_backups SET warning = NULL WHERE id = ? AND service_id = ? AND state = 'verified' AND warning IS NOT NULL`, in.Backup, id)
	if err != nil {
		return BackupOut{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return BackupOut{}, actions.NotFound("no copy of this service with a warning has that id")
	}
	return scanBackup(d.DB.R.QueryRowContext(ctx, `SELECT `+backupColumns+` FROM volume_backups WHERE id = ?`, in.Backup))
}
