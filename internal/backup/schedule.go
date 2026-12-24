package backup

import (
	"context"
	"database/sql"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/cron"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Backup schedules: saving one and queuing its next run.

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
