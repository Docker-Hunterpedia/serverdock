// Package housekeeping is the daily housekeeping job (plan 0002 M7b; plan 0010 D1,
// D2): one recurring system job on the scheduler's one timer, with a list of tasks.
// Each task can be turned off on its own; a failing task is recorded and does not
// stop the others. M7b adds the update check and the state backup; M6 and M8 add
// more tasks to the same list.
//
// Nothing here runs at package load or starts a goroutine or a timer.
package housekeeping

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Task names.
const (
	TaskUpdateCheck = "update_check"
	TaskStateBackup = "state_backup"
	// M8 (plan 0011): their switches are housekeeping.set (deploy.Housekeeping), so
	// housekeeping.set_task does not take them.
	TaskCertificates = "certificates"
	TaskDiskCleanup  = "disk_cleanup"
	TaskImageUpdates = "image_updates"
	// TaskAutoUpdate (plan 0021) runs right after the image update check: it queues the
	// autoupdate job at the earliest time an update may start. It has no switch of its
	// own: a service's policy is the switch, and turning the update check off leaves the
	// policies waiting.
	TaskAutoUpdate = "auto_update"
	// Plan 0041, without a switch of their own: retrying record deletions, the certificate
	// state of each connected server, and ensure for the tunnels. Each is skipped while
	// nothing uses it.
	TaskDNSRecords = "dns_records"
	TaskSiteCerts  = "site_certificates"
	TaskTunnels    = "tunnels"
	// TaskRequestLogs (plan 0040) tells each server which request logs to keep.
	TaskRequestLogs = "request_logs"
	// TaskShieldDigest (plan 0018 N-2): sweeps an expired allowlist trial and quiet
	// ShieldDock episodes, then sends the one daily digest of handled alerts. Its
	// switch is housekeeping.set_task; turning it off weakens alert delivery.
	TaskShieldDigest = "shield_digest"
	// TaskStateBackupUpload is not a task of its own: it is the switch of the state
	// backup task's copy to the S3 target (plan 0020 D9, on by default; an absent row
	// means on). housekeeping.set_task writes it like the others.
	TaskStateBackupUpload = "state_backup_upload"
)

// Interval is the time between two runs; FirstDelay is the delay of the first run
// queued at a start when none is queued.
const (
	Interval   = 24 * time.Hour
	FirstDelay = 15 * time.Minute
)

// Outcomes of a task run.
const (
	OK      = "ok"
	Failed  = "failed"
	Skipped = "skipped"
)

// Task is one piece of daily work. Run returns a short message for the panel (no
// secret, no path) and an error when the task failed; ErrSkipped (wrapped) means it
// had nothing to do (for example, no passphrase is set).
type Task struct {
	Name string
	Run  func(ctx context.Context) (string, error)
}

// ErrSkipped marks a task that had nothing to do.
var ErrSkipped = errors.New("skipped")

// Result is a task's last run, kept in meta.
type Result struct {
	At      time.Time `json:"at"`
	Outcome string    `json:"outcome"`
	Message string    `json:"message"`
}

// DB is the part of the store housekeeping uses.
type DB struct {
	R, W *sql.DB
}

func offKey(task string) string  { return "housekeeping_off_" + task }
func lastKey(task string) string { return "housekeeping_last_" + task }

// Enabled reports whether a task is on (the default).
func Enabled(ctx context.Context, db *sql.DB, task string) (bool, error) {
	var v string
	err := db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, offKey(task)).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return v != "1", nil
}

// SetEnabled turns a task on or off.
func SetEnabled(ctx context.Context, w *sql.DB, task string, on bool) error {
	if on {
		_, err := w.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, offKey(task))
		return err
	}
	_, err := w.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, '1') ON CONFLICT(key) DO UPDATE SET value = '1'`, offKey(task))
	return err
}

// Announcer sends a loud alert to every enabled notification channel and waits for the
// result (alerts.Engine.Announce). Nil means nothing is announced.
type Announcer func(ctx context.Context, title, detail string) bool

// beforeSetTask is a test hook that runs between the announcement and the write.
var beforeSetTask func()

// SetTask is housekeeping.set_task. For the digest task it is also a change to how
// alerts reach the admin (plan 0018 E18): turning the digest off weakens, so the stored
// switch is classified, a loud alert goes to every enabled channel BEFORE the change
// applies, and the write then checks the switch is as it was and classifies again. A
// failed announcement does not block the change. Other tasks are written as before.
func SetTask(ctx context.Context, st *store.Store, task string, on bool, announce Announcer) error {
	if task != TaskShieldDigest {
		return SetEnabled(ctx, st.W, task, on)
	}
	was, err := Enabled(ctx, st.R, task)
	if err != nil {
		return err
	}
	digest := func(on bool) shield.Settings { return shield.Settings{Delivery: shield.DeliveryState{DigestOn: on}} }
	announced := false
	if v := shield.Classify(digest(was), digest(on)); v.Weakens {
		announced = true
		if announce != nil {
			announce(ctx, "The daily digest is being turned off",
				"A signed-in admin is turning off the daily ShieldDock digest, which carries the alerts that were handled on their own. If this was not you, sign in, review Settings > Housekeeping and the audit log, and change your password.")
		}
	}
	if beforeSetTask != nil {
		beforeSetTask()
	}
	return st.WriteTx(ctx, func(tx *sql.Tx) error {
		cur := true
		var v string
		switch err := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, offKey(task)).Scan(&v); {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		default:
			cur = v != "1"
		}
		if cur != was {
			return actions.Conflict("the task was changed meanwhile: reload the page and try again")
		}
		if shield.Classify(digest(cur), digest(on)).Weakens && !announced {
			return actions.Conflict("the task was changed meanwhile: reload the page and try again")
		}
		if on {
			_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, offKey(task))
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, '1') ON CONFLICT(key) DO UPDATE SET value = '1'`, offKey(task))
		return err
	})
}

// Last returns a task's last result, if any.
func Last(ctx context.Context, db *sql.DB, task string) (Result, bool, error) {
	var v string
	err := db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, lastKey(task)).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, false, nil
	}
	if err != nil {
		return Result{}, false, err
	}
	var r Result
	if err := json.Unmarshal([]byte(v), &r); err != nil {
		return Result{}, false, nil
	}
	return r, true, nil
}

func record(ctx context.Context, w *sql.DB, task string, r Result) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = w.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, lastKey(task), string(b))
	return err
}

// Run runs every enabled task in order. Each result is recorded; a panic or error in
// one task does not stop the next. It returns an error naming the failed tasks, so
// the job ends "failed" with that message, after all of them ran.
func Run(ctx context.Context, db DB, tasks []Task, now func() time.Time, log *slog.Logger) error {
	if now == nil {
		now = time.Now
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	var failed []string
	for _, t := range tasks {
		on, err := Enabled(ctx, db.R, t.Name)
		if err != nil {
			failed = append(failed, t.Name)
			continue
		}
		if !on {
			continue
		}
		msg, err := runOne(ctx, t)
		r := Result{At: now().UTC(), Outcome: OK, Message: msg}
		switch {
		case errors.Is(err, ErrSkipped):
			r.Outcome = Skipped
		case err != nil:
			r.Outcome = Failed
			if r.Message == "" {
				r.Message = err.Error()
			}
			failed = append(failed, t.Name)
			log.Warn("a housekeeping task failed", "task", t.Name, "err", err.Error())
		}
		if err := record(ctx, db.W, t.Name, r); err != nil {
			log.Warn("a housekeeping result could not be recorded", "task", t.Name, "err", err.Error())
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("housekeeping: %s failed (the other tasks ran)", strings.Join(failed, ", "))
	}
	return nil
}

// TaskTimeout bounds one task: a task that hangs (a stalled download, a Docker call
// that never answers) is cut off and recorded failed, and the next task runs.
var TaskTimeout = 10 * time.Minute

func runOne(ctx context.Context, t Task) (msg string, err error) {
	ctx, cancel := context.WithTimeout(ctx, TaskTimeout)
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("the task panicked")
		}
	}()
	return t.Run(ctx)
}
