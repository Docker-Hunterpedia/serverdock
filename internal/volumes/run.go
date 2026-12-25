package volumes

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/cron"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// One copy job.

const (
	// liveMaxS is the longest a copy beside the running app takes.
	liveMaxS = 6 * 3600
	// shrunkBy: a copy with less than half the entries or bytes of the last good one is warned.
	shrunkBy = 2
)

// said is an error whose text is ServerDock's own and may be shown.
type said struct {
	msg string
	// limit: the failure was a limit (time, progress, size), which pauses a schedule.
	limit bool
	// down: the app did not answer after the copy either; kept apart from the copy's own error.
	down string
}

func (s *said) Error() string { return s.msg }

func failf(format string, a ...any) error { return &said{msg: fmt.Sprintf(format, a...)} }

func (d *Deps) jobPayload(ctx context.Context, job int64) (jobPayload, error) {
	var raw string
	if err := d.DB.R.QueryRowContext(ctx, `SELECT payload_json FROM jobs WHERE id = ?`, job).Scan(&raw); err != nil {
		return jobPayload{}, errors.New("the job cannot be read")
	}
	var p jobPayload
	if err := json.Unmarshal([]byte(raw), &p); err != nil || p.Service < 1 || p.Volume == "" {
		return jobPayload{}, errors.New("the job names no volume")
	}
	return p, nil
}

// runJob runs one queued copy. A row exists from the moment there is something to say.
func (d *Deps) runJob(ctx context.Context, job int64, kind string) (runOut, error) {
	p, err := d.jobPayload(ctx, job)
	if err != nil {
		return runOut{}, err
	}
	set, err := d.settings(ctx, d.DB.R, p.Service, p.Volume)
	if err != nil {
		return runOut{}, err
	}
	if kind == "scheduled" {
		if set.cron == "" || set.paused != "" { // switched off or paused since it was queued
			return runOut{State: "skipped"}, nil
		}
		p.Mode = set.mode
	} else if p.Token {
		kind = "token"
	}
	// The server before the lock: a wait for it never sits behind one.
	ctx, done, err := d.on(ctx, p.Service)
	if err != nil {
		d.alert(p, err.Error())
		return runOut{State: "failed"}, err
	}
	defer done()
	unlock, err := d.Lock(ctx, p.Service)
	if err != nil {
		return runOut{}, context.Cause(ctx)
	}
	defer unlock()
	id, notice, err := d.backup(ctx, job, kind, p, set)
	if err == nil {
		d.alert(p, notice)
		// What is saved now, not what was when the copy began: it takes hours, and a keep that
		// was raised meanwhile must hold.
		if now, err := d.settings(context.WithoutCancel(ctx), d.DB.R, p.Service, p.Volume); err != nil {
			d.Log.Warn("retention of a volume was skipped", "service", p.Service, "err", err.Error())
		} else {
			d.prune(context.WithoutCancel(ctx), p.Service, p.Volume, now.keep)
		}
		return runOut{Backup: id, State: "verified"}, nil
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return runOut{Backup: id}, err // cancelled: not a failure to tell of
	}
	msg, limit := "the copy failed; see ServerDock's log", false
	var s *said
	var down string
	if errors.As(err, &s) {
		msg, limit, down = s.msg, s.limit, s.down
	}
	// A token's copy must not end the schedule of the others.
	if limit && set.cron != "" && !p.Token {
		// One outage, not one every night.
		if _, uerr := d.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE volume_schedules SET paused_reason = ? WHERE service_id = ? AND volume = ?`,
			"Paused: "+msg+". Choose a longer time, another target or Keep it running, and save.", p.Service, p.Volume); uerr != nil {
			d.Log.Error("a volume's schedule could not be paused", "service", p.Service, "err", uerr.Error())
		}
		_ = d.Jobs.DropScheduledVolumeBackup(context.WithoutCancel(ctx), p.Service, p.Volume)
		msg += ". The schedule is paused"
	}
	problem := msg
	if down != "" { // two things to tell: two sentences; the copy's row has them apart
		problem += ". " + sentence(down)
	}
	d.alert(p, problem)
	return runOut{Backup: id, State: "failed"}, actions.Conflict("%s", msg)
}

func (d *Deps) alert(p jobPayload, problem string) {
	if d.Alert != nil {
		d.Alert(p.Service, p.Volume, problem)
	}
}

// insert writes the running row of a copy.
func (d *Deps) insert(ctx context.Context, job int64, kind, mode, key string, target int64, v volume) (int64, error) {
	null := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	var tid any
	if target > 0 {
		tid = target
	}
	res, err := d.DB.W.ExecContext(ctx, `INSERT INTO volume_backups(service_id, service_ref, volume, part, engine, engine_version, kind, mode, state, object_key, target_id, job_id, started_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'running', ?, ?, ?, ?)`, v.service, v.ref, v.name, v.part, null(v.engine), null(v.version), kind, mode, key, tid, job, d.Now().UTC().Format(timeLayout))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (d *Deps) fail(ctx context.Context, id int64, msg, down string) {
	if _, err := d.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE volume_backups SET state = 'failed', error = ?, finished_at = ? WHERE id = ? AND state = 'running'`,
		errorColumn(msg, down), d.Now().UTC().Format(timeLayout), id); err != nil {
		d.Log.Error("a failed volume copy could not be recorded", "backup", id, "err", err.Error())
	}
}

// sentence starts a message of ServerDock's with a capital letter.
func sentence(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// errorColumn is a copy's error and, apart from it, that the app did not come back.
func errorColumn(msg, down string) string {
	msg = agent.CleanText(msg, 400)
	if down != "" {
		msg += appDownMark + agent.CleanText(down, 200)
	}
	return msg
}

// waitForCommands lets a scheduled copy with Stop wait for a running command of the app.
func (d *Deps) waitForCommands(ctx context.Context, service int64) error {
	deadline := time.After(d.commandWait)
	for {
		name, err := d.Running(ctx, service)
		if err != nil || name == "" {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline:
			return failf("%s was still running after %d minutes", name, int(d.commandWait.Minutes()))
		case <-time.After(d.commandPoll):
		}
	}
}

// backup makes one copy of p's volume and verifies it. The caller holds the service's lock.
// notice is what a person has to hear about a copy that was made.
func (d *Deps) backup(ctx context.Context, job int64, kind string, p jobPayload, set settings) (id int64, notice string, err error) {
	v, verr := d.load(ctx, d.DB.R, p.Service, p.Volume)
	var ref string
	if verr != nil {
		// Still recorded, under the service's name: a schedule whose volume is gone says so.
		if err := d.DB.R.QueryRowContext(ctx, `SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, p.Service).Scan(&ref); err != nil {
			return 0, "", verr
		}
		v = volume{service: p.Service, ref: ref, name: p.Volume}
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, "", err
	}
	// What the last copy took is what this one is expected to take.
	var estimate int64
	if err := d.DB.R.QueryRowContext(ctx, `SELECT COALESCE((SELECT raw_bytes FROM volume_backups WHERE service_id = ? AND volume = ? AND state IN ('verified', 'deleted') ORDER BY id DESC LIMIT 1), 0)`, p.Service, p.Volume).Scan(&estimate); err != nil {
		return 0, "", err
	}
	place, operr := d.Open(ctx, set.target, estimate, func(int) {})
	if operr == nil {
		place.Close()
	}
	key := place.Prefix + "serverdock/volumes/" + v.ref + "/" + v.name + "/" + d.Now().UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b[:]) + ".tar.gz.enc"
	if id, err = d.insert(ctx, job, kind, p.Mode, key, place.ID, v); err != nil {
		return 0, "", err
	}
	defer func() {
		if err != nil {
			msg, down := "the copy failed; see ServerDock's log", ""
			var s *said
			switch {
			case errors.As(err, &s):
				msg, down = s.msg, s.down
			case ctx.Err() != nil:
				msg = "cancelled"
			default:
				d.Log.Warn("a volume copy failed", "backup", id, "err", agent.CleanText(err.Error(), 300))
			}
			d.fail(ctx, id, msg, down)
		}
	}()
	switch {
	case verr != nil:
		return id, "", failf("the service no longer has a volume of this name")
	case operr != nil:
		var ue *actions.UserError
		if errors.As(operr, &ue) {
			return id, "", failf("%s", ue.Msg)
		}
		d.Log.Warn("the backup target of a volume copy could not be opened", "backup", id, "err", agent.CleanText(operr.Error(), 300))
		return id, "", failf("the backup target could not be opened")
	}
	if err := checkMode(v, p.Mode); err != nil {
		return id, "", failf("%s", err.Error())
	}
	maxS := liveMaxS
	var hold *deploy.AppHold
	if p.Mode == ModeStop {
		maxS = set.maxHoldMin * 60
		// Refused before the app is touched: the last copy says it cannot fit.
		var last sql.NullInt64
		if err := d.DB.R.QueryRowContext(ctx, `SELECT copy_ms FROM volume_backups WHERE service_id = ? AND volume = ? AND kind <> 'token' AND state IN ('verified', 'deleted') ORDER BY id DESC LIMIT 1`, p.Service, p.Volume).Scan(&last); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return id, "", err
		}
		if last.Int64 > int64(maxS)*1000 {
			return id, "", &said{msg: fmt.Sprintf("the last copy took %d minutes, more than the %d the app may be down", last.Int64/60000, set.maxHoldMin), limit: true}
		}
		if kind == "scheduled" {
			if err := d.waitForCommands(ctx, p.Service); err != nil {
				return id, "", err
			}
		}
		if hold, err = d.Hold(ctx, p.Service); err != nil {
			var running *deploy.CommandRunningError
			if errors.As(err, &running) {
				return id, "", failf("%s", running.Error())
			}
			var ue *actions.UserError
			if errors.As(err, &ue) {
				return id, "", failf("%s", ue.Msg)
			}
			return id, "", err
		}
	}
	if hold != nil && len(hold.Containers) > 1 && !severalKnown(ctx) {
		return id, "", d.andDown(ctx, p, failf("update the agent of this server first: it cannot stop an app of several containers for a copy"), hold.Release(context.WithoutCancel(ctx)))
	}
	args := agentops.VolumeOutArgs{Service: p.Service, Volume: v.docker, MaxS: maxS, Live: p.Mode == ModeLive}
	if hold != nil && len(hold.Containers) > 0 {
		args.Hold, args.Also, args.Grace = hold.Containers[0], hold.Containers[1:], hold.Grace
	}
	start := d.Now()
	got, cerr := d.copyOut(ctx, key, place.ID, estimate, args)
	copyMS := d.Now().Sub(start).Milliseconds()
	var down error
	if hold != nil {
		down = hold.Release(context.WithoutCancel(ctx))
	}
	if cerr != nil {
		return id, "", d.andDown(ctx, p, cerr, down)
	}
	if err := d.verify(ctx, key, place.ID, got); err != nil {
		d.deleteObject(ctx, key, place.ID)
		return id, "", d.andDown(ctx, p, err, down)
	}
	warning, err := d.shrunk(ctx, p.Service, p.Volume, got)
	if err != nil {
		return id, "", err
	}
	var changed, appDown any
	if got.res.Changed > 0 {
		raw, err := json.Marshal(changedFiles{got.res.Changed, got.res.ChangedNames})
		if err != nil {
			return id, "", err
		}
		changed = string(raw)
	}
	if down != nil {
		appDown = errorColumn("", down.Error())
	}
	if _, err := d.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE volume_backups SET state = 'verified', error = ?, warning = ?, changed = ?, dump_bytes = ?, dump_sha256 = ?, raw_bytes = ?, stored_bytes = ?,
		entries = ?, skipped = ?, tree_sha256 = ?, hold_ms = ?, copy_ms = ?, finished_at = ? WHERE id = ? AND state = 'running'`,
		appDown, sql.NullString{String: warning, Valid: warning != ""}, changed, got.dumpBytes, got.dumpSHA, got.tree.Bytes, got.storedBytes, got.tree.Entries, got.res.Skipped, got.tree.SHA256,
		got.res.HoldMS, copyMS, d.Now().UTC().Format(timeLayout), id); err != nil {
		return id, "", err
	}
	notice = warning
	if down != nil {
		notice = "the copy was made, but " + down.Error()
		d.Log.Error("the app did not answer after a volume copy", "service", p.Service)
	}
	return id, notice, nil
}

// andDown adds to the failure of a copy that the app did not come back after it: one must not
// hide the other.
func (d *Deps) andDown(ctx context.Context, p jobPayload, err, down error) error {
	if down == nil {
		return err
	}
	d.Log.Error("the app did not answer after a volume copy that failed", "service", p.Service)
	if errors.Is(ctx.Err(), context.Canceled) {
		d.alert(p, down.Error()) // a cancelled copy raises no alert of its own
		return &said{msg: "cancelled", down: down.Error()}
	}
	msg, limit := "the copy failed", false
	var s *said
	if errors.As(err, &s) {
		msg, limit = s.msg, s.limit
	}
	return &said{msg: msg, limit: limit, down: down.Error()}
}

// shrunk compares a copy with the newest one without a warning that no token asked for: copies
// that shrink step by step must not move what the next one is compared with.
func (d *Deps) shrunk(ctx context.Context, service int64, volume string, got copied) (string, error) {
	var entries, bytes int64
	err := d.DB.R.QueryRowContext(ctx, `SELECT entries, raw_bytes FROM volume_backups WHERE service_id = ? AND volume = ? AND state = 'verified' AND warning IS NULL AND kind <> 'token' ORDER BY id DESC LIMIT 1`, service, volume).Scan(&entries, &bytes)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if got.tree.Entries*shrunkBy >= entries && got.tree.Bytes*shrunkBy >= bytes {
		return "", nil
	}
	return fmt.Sprintf("much smaller than the copy before: %d entries and %d bytes, down from %d and %d. No old copy is deleted until you accept the new size", got.tree.Entries, got.tree.Bytes, entries, bytes), nil
}

// requeue queues the next run of a volume's schedule, whatever the last one did.
func (d *Deps) requeue(ctx context.Context, service int64, volume string) {
	s, err := d.settings(ctx, d.DB.R, service, volume)
	if err != nil || s.cron == "" || s.paused != "" {
		return
	}
	sched, err := cron.Parse(s.cron, s.tz)
	if err != nil {
		return
	}
	if next, ok := sched.Next(d.Now()); ok {
		if _, _, err := d.Jobs.EnqueueScheduledVolumeBackup(ctx, service, volume, next); err != nil {
			d.Log.Warn("the next volume copy could not be queued", "service", service, "err", err.Error())
		}
	}
}

// EnsureSchedules queues the next run of every schedule that has none (at start). A copy with
// Stop that fell due while ServerDock was off waits for its next time, so that starting it does
// not stop apps in the middle of the day; a copy beside the running app is made up for at once.
func (d *Deps) EnsureSchedules(ctx context.Context) error {
	rows, err := d.DB.R.QueryContext(ctx, `SELECT service_id, volume, mode FROM volume_schedules WHERE schedule_cron IS NOT NULL AND paused_reason IS NULL`)
	if err != nil {
		return err
	}
	type key struct {
		service int64
		volume  string
		mode    string
	}
	var list []key
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.service, &k.volume, &k.mode); err != nil {
			rows.Close()
			return err
		}
		list = append(list, k)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, k := range list {
		if at, ok, err := d.Jobs.Store().QueuedScheduledVolumeBackup(ctx, k.service, k.volume); err == nil && ok && (k.mode != ModeStop || at.After(d.Now())) {
			continue
		}
		d.requeue(ctx, k.service, k.volume)
	}
	return nil
}

// SettleInterrupted follows up the copies the boot pass ended "interrupted by restart": their
// unfinished uploads are aborted, an object that was complete and only being read back is
// deleted (no row will ever count it), and a scheduled one raises its alert. It runs once.
func (d *Deps) SettleInterrupted(ctx context.Context, since time.Time) {
	rows, err := d.DB.R.QueryContext(ctx, `SELECT COALESCE(service_id, 0), volume, kind, object_key, COALESCE(target_id, 0) FROM volume_backups WHERE state = 'failed' AND error = 'interrupted by restart' AND finished_at >= ?`, since.UTC().Format(timeLayout))
	if err != nil {
		return
	}
	type cut struct {
		p         jobPayload
		kind, key string
		target    int64
	}
	var list []cut
	for rows.Next() {
		var c cut
		if rows.Scan(&c.p.Service, &c.p.Volume, &c.kind, &c.key, &c.target) == nil {
			list = append(list, c)
		}
	}
	rows.Close()
	for _, c := range list {
		if c.kind == "scheduled" && c.p.Service > 0 {
			d.alert(c.p, "ServerDock restarted during the copy")
		}
		if c.target == 0 { // refused before it had a place
			continue
		}
		place, err := d.Open(ctx, c.target, 0, func(int) {})
		if err != nil {
			continue
		}
		actx, cancel := context.WithTimeout(ctx, 30*time.Second)
		if _, err := place.AbortIncomplete(actx, c.key); err != nil {
			d.Log.Warn("the incomplete upload of an interrupted volume copy could not be aborted", "err", place.Scrub(err))
		}
		if err := place.DeleteObject(actx, c.key); err != nil {
			d.Log.Warn("the object of an interrupted volume copy could not be deleted", "err", place.Scrub(err))
		}
		cancel()
		place.Close()
	}
}
