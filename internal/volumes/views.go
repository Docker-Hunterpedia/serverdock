package volumes

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/cron"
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
	ID          int64  `json:"id"`
	TargetID    int64  `json:"target_id,omitempty" doc:"where the copy lies"`
	Kind        string `json:"kind" doc:"scheduled or manual"`
	Mode        string `json:"mode" doc:"stop or live"`
	State       string `json:"state" doc:"running, verified, failed or deleted"`
	Label       string `json:"label,omitempty" doc:"what a verified copy may claim"`
	Warning     string `json:"warning,omitempty" doc:"much smaller than the copy before: no old copy is deleted until volumes.accept_copy"`
	Changed     string `json:"changed,omitempty" doc:"the files that changed while a live copy read them"`
	Error       string `json:"error,omitempty"`
	RawBytes    int64  `json:"raw_bytes,omitempty"`
	StoredBytes int64  `json:"stored_bytes,omitempty"`
	Entries     int64  `json:"entries,omitempty"`
	Skipped     int64  `json:"skipped,omitempty" doc:"devices left out"`
	HoldMS      int64  `json:"hold_ms,omitempty" doc:"how long the app was down"`
	CopyMS      int64  `json:"copy_ms,omitempty"`
	StartedAt   string `json:"started_at"`
	FinishedAt  string `json:"finished_at,omitempty"`
}

// SpareOut is a volume kept beside the one in use.
type SpareOut struct {
	ID     int64  `json:"id" doc:"what volumes.switch and volumes.remove_kept take"`
	State  string `json:"state" doc:"filling, ready, kept, failed or found"`
	Reason string `json:"reason" doc:"restore, upgrade, undo or found"`
	Backup int64  `json:"backup,omitempty" doc:"the copy it was restored from"`
	Since  string `json:"since"`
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
	SizeWarning string     `json:"size_warning,omitempty"`
	LastBackup  *BackupOut `json:"last_backup,omitempty"`
	Spares      []SpareOut `json:"spares,omitempty"`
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
	err := row.Scan(&b.TargetID, &b.ID, &b.Kind, &b.Mode, &b.State, &b.Warning, &b.Changed, &b.Error, &b.RawBytes, &b.StoredBytes, &b.Entries, &b.Skipped, &b.HoldMS, &b.CopyMS, &b.StartedAt, &b.FinishedAt)
	if b.State == "verified" {
		b.Label = labelStop
		if b.Mode == ModeLive {
			b.Label = labelLive
		}
	}
	return b, err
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
	if out.SizeWarning, err = d.sizeWarning(ctx, service, name, s.target); err != nil {
		return out, err
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT id, state, reason, COALESCE(volume_backup_id, 0), since FROM spare_volumes WHERE service_id = ? AND volume = ? ORDER BY id DESC LIMIT 50`, service, name)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var sp SpareOut
		if err := rows.Scan(&sp.ID, &sp.State, &sp.Reason, &sp.Backup, &sp.Since); err != nil {
			return out, err
		}
		out.Spares = append(out.Spares, sp)
	}
	return out, rows.Err()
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
	return out, rows.Err()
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
	if c.Actor.Kind() == actions.KindToken {
		s, err := d.settings(ctx, d.DB.R, id, in.Volume)
		if err != nil {
			return QueuedOut{}, err
		}
		if s.cron == "" || s.mode != in.Mode {
			return QueuedOut{}, actions.Conflict("an API token may only copy a volume that has a schedule, in the schedule's mode")
		}
		if in.Mode == ModeStop {
			var recent int
			since := d.Now().Add(-tokenStopEvery).UTC().Format(timeLayout)
			if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM volume_backups WHERE service_id = ? AND volume = ? AND mode = 'stop' AND started_at > ?`, id, in.Volume, since).Scan(&recent); err != nil {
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
	var waiting int
	if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE kind = ? AND lock_key = ? AND state IN ('queued', 'running') AND json_extract(payload_json, '$.volume') = ?`,
		jobs.KindVolumeBackup, jobs.LockKey(id), in.Volume).Scan(&waiting); err != nil {
		return QueuedOut{}, err
	}
	if waiting > 0 {
		return QueuedOut{}, actions.Conflict("a copy of this volume is queued or running already")
	}
	payload, _ := json.Marshal(jobPayload{Service: id, Volume: in.Volume, Mode: in.Mode})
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
