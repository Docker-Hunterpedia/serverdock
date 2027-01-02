package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// System jobs (plan 0006 D10a): install-wide work nobody queued, run as the system
// actor through the existing scheduler and its one timer. There are two kinds, at most
// one queued row of each. They hold the lock key SystemLockKey, so they never run
// together, and a deploy never waits for them.
const (
	KindDomainsPause  = "domains_pause"
	KindDomainsResume = "domains_resume"
	SystemLockKey     = "install:domains"

	// M7b (plan 0010 D1, D4): the daily housekeeping job and the self-update. Each has
	// its own lock key, so neither waits for the domain jobs; the update's quiesce
	// check waits for every other running job by itself.
	KindHousekeeping    = "housekeeping"
	KindUpdate          = "update"
	HousekeepingLockKey = "install:housekeeping"
	UpdateLockKey       = "install:update"

	// Plan 0021: the unattended app update. One system job picks one service, backs it
	// up and queues its deploy (autoupdate.run); at most one row is queued. It is a long
	// kind and has its own lock key.
	KindAutoUpdate    = "autoupdate"
	AutoUpdateLockKey = "install:autoupdate"
	// Plan 0023 D8: the check that every service came back after Docker or the server
	// restarted. One queued row at most, pushed later by a further restart.
	KindRestartCheck    = "restart_check"
	RestartCheckLockKey = "install:restart_check"
	// RestartCheckDelay is how long after the latest restart the check runs.
	RestartCheckDelay = 2 * time.Minute

	// Plan 0030: a server (Linux) update run from the panel (check, upgrade or reboot). One
	// row at most is queued or running; the job follows what root does and waits for it.
	KindHostUpdate    = "host_update"
	HostUpdateLockKey = "install:host_update"
	// HostUpdateTimeoutS is the recorded budget of the longest kind (an upgrade, 130 minutes).
	HostUpdateTimeoutS = 130 * 60

	// Plan 0049: one job of the root helper. One row of this kind, of host_update and of
	// update together is queued or running at a time.
	KindHostJob    = "host_job"
	HostJobLockKey = "install:host_job"
	// HostJobTimeoutS is the helper's own limit (2 hours) and a margin.
	HostJobTimeoutS = 130 * 60

	// Plan 0031 D6: the check, five minutes after an enrolled server's session ended, that
	// it is still disconnected. At most one row is queued per server.
	KindServerOffline    = "server_offline_check"
	ServerOfflineLockKey = "install:server_offline"
	// ServerOfflineDelay is how long after a disconnect the check runs.
	ServerOfflineDelay = 5 * time.Minute

	// Plan 0040: network data is downloaded, or sent to a server that lacks the file. At
	// most one row is queued; it is a long kind.
	KindNetdataRefresh = "netdata_refresh"
	NetdataLockKey     = "install:netdata"

	// Plan 0066: one round of questions to the Git hosts after a start. One row at most
	// is queued, moved by each start; it is a long kind.
	KindMissedPushes    = "missed_pushes"
	MissedPushesLockKey = "install:missed_pushes"

	// systemActor is what the actor columns say: no user, token or session.
	systemActor = "system"
)

// AutoUpdateTimeoutS is the bound of the autoupdate job: up to five backups, each bounded
// by its own op limit, plus an hour for the rest. It is a bound, not an expectation: a
// normal run takes minutes.
const AutoUpdateTimeoutS = 5*BackupJobTimeoutS + 3600

// IsSystemKind reports whether kind is a system job kind.
func IsSystemKind(kind string) bool {
	switch kind {
	case KindDomainsPause, KindDomainsResume, KindHousekeeping, KindUpdate, KindAutoUpdate, KindRestartCheck, KindHostUpdate, KindHostJob, KindServerOffline, KindNetdataRefresh, KindStateRestore, KindMissedPushes, KindSecurityCheck, KindDepsCheck:
		return true
	}
	return false
}

// systemLockKey is the lock key of a system kind.
func systemLockKey(kind string) string {
	switch kind {
	case KindHousekeeping:
		return HousekeepingLockKey
	case KindUpdate:
		return UpdateLockKey
	case KindStateRestore:
		return StateRestoreLockKey
	case KindAutoUpdate:
		return AutoUpdateLockKey
	case KindRestartCheck:
		return RestartCheckLockKey
	case KindHostUpdate:
		return HostUpdateLockKey
	case KindHostJob:
		return HostJobLockKey
	case KindServerOffline:
		return ServerOfflineLockKey
	case KindNetdataRefresh:
		return NetdataLockKey
	case KindMissedPushes:
		return MissedPushesLockKey
	}
	return SystemLockKey
}

// systemTimeout is the timeout_s of a system kind (informational; system jobs bound
// their own work).
func systemTimeout(kind string) int {
	switch kind {
	case KindHousekeeping:
		return 3600
	case KindUpdate:
		return 1800
	case KindStateRestore:
		return 3600
	case KindAutoUpdate:
		return AutoUpdateTimeoutS
	case KindRestartCheck:
		return 150
	case KindHostUpdate:
		return HostUpdateTimeoutS
	case KindHostJob:
		return HostJobTimeoutS
	case KindServerOffline:
		return 60
	case KindNetdataRefresh:
		return 3600
	}
	return 300
}

// deferred marks the run of a job that ends in the terminal state "deferred".
type deferred struct{ msg string }

func (d deferred) Error() string { return d.msg }

// Deferred is returned by a job's run to end it "deferred" with msg as its error
// text (an update blocked by another job past its wait bound).
func Deferred(msg string) error { return deferred{msg: msg} }

// IsDeferred reports whether err was made by Deferred.
func IsDeferred(err error) bool {
	var d deferred
	return errors.As(err, &d)
}

// QueueAt sets the one queued row of a system kind to runAfter, or queues it. Unlike
// EnsureRecurring an existing row moves: an overdue one would run at once.
func (s *Store) QueueAt(ctx context.Context, kind string, runAfter time.Time) error {
	if !IsSystemKind(kind) {
		return invalid("not a system job kind %q", kind)
	}
	return s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE jobs SET run_after = ? WHERE kind = ? AND state = 'queued'`, FormatTime(runAfter), kind)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n > 0 {
			return err
		}
		_, _, err = EnqueueSystemTx(ctx, tx, kind, runAfter, s.now())
		return err
	})
}

// QueueApart is QueueAt, but at the earliest gap after the newest finished job of the
// kind: a crash loop moves the run, it never skips it. A finish time in the future (the
// clock went back) moves it by twice gap at most.
func (s *Store) QueueApart(ctx context.Context, kind string, runAfter time.Time, gap time.Duration) error {
	var last sql.NullString
	if err := s.st.R.QueryRowContext(ctx, `SELECT MAX(finished_at) FROM jobs WHERE kind = ?`, kind).Scan(&last); err != nil {
		return err
	}
	if t, err := ParseTime(last.String); last.Valid && err == nil && t.Add(gap).After(runAfter) {
		runAfter = t.Add(gap)
		if latest := s.now().Add(2 * gap); runAfter.After(latest) {
			runAfter = latest
		}
	}
	return s.QueueAt(ctx, kind, runAfter)
}

// EnsureRecurring queues one job of a system kind at runAfter only when no row of
// that kind is queued; an existing row keeps its time (a restart never moves the
// daily job). It returns whether it inserted.
func (s *Store) EnsureRecurring(ctx context.Context, kind string, runAfter time.Time) (bool, error) {
	if !IsSystemKind(kind) {
		return false, invalid("not a system job kind %q", kind)
	}
	var inserted bool
	err := s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE kind = ? AND state = 'queued'`, kind).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			inserted = false
			return nil
		}
		_, ins, err := EnqueueSystemTx(ctx, tx, kind, runAfter, s.now())
		inserted = ins
		return err
	})
	return inserted, err
}

// RunningJob is a job in state running, as the update's quiesce check sees it.
type RunningJob struct {
	ID      int64
	Kind    string
	LockKey string
}

// OtherRunning lists the jobs running under bootID other than except (the update's
// own id). Jobs left running by an older boot are not counted: the boot pass settles
// them. It is a generic check on job state, not a list of kinds (plan 0002 M7b step 1).
func (s *Store) OtherRunning(ctx context.Context, bootID string, except int64) ([]RunningJob, error) {
	rows, err := s.st.R.QueryContext(ctx, `SELECT id, kind, lock_key FROM jobs WHERE state = 'running' AND boot_id = ? AND id <> ? ORDER BY id`, bootID, except)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunningJob
	for rows.Next() {
		var j RunningJob
		if err := rows.Scan(&j.ID, &j.Kind, &j.LockKey); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// SettleRunning ends a job that is still "running" (left by an older process) with a
// terminal state; a job already ended is not touched. The update job's outcome is
// settled this way from update.json (plan 0002 M7b, "settle before archiving").
func (s *Store) SettleRunning(ctx context.Context, id int64, state, errText string) (bool, error) {
	switch state {
	case StateSucceeded, StateFailed, StateDeferred:
	default:
		return false, invalid("settle state %q", state)
	}
	var e any
	if errText != "" {
		e = clip(errText, MaxErrorText)
	}
	var n int64
	err := s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE jobs SET state = ?, finished_at = ?, error = ? WHERE id = ? AND state = 'running'`, state, FormatTime(s.now()), e, id)
		if err != nil {
			return err
		}
		n, _ = res.RowsAffected()
		return nil
	})
	return n == 1, err
}

// LatestOfKind returns the newest job of kind, if any.
func (s *Store) LatestOfKind(ctx context.Context, kind string) (Job, bool, error) {
	j, err := scanJob(s.st.R.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE kind = ? ORDER BY id DESC LIMIT 1`, kind))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	return j, err == nil, err
}

// EnqueueSystem queues a system job of kind to run at runAfter. At most one row of a
// kind is queued: when one already is, the earlier of the two times wins (a debounce
// for the pause, "the earliest paused_until" for the resume), and the returned bool is
// false. Finished rows are pruned like every job's.
func (s *Store) EnqueueSystem(ctx context.Context, kind string, runAfter time.Time) (id int64, inserted bool, err error) {
	if !IsSystemKind(kind) {
		return 0, false, invalid("not a system job kind %q", kind)
	}
	now := s.now()
	err = s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		var e error
		id, inserted, e = EnqueueSystemTx(ctx, tx, kind, runAfter, now)
		return e
	})
	return id, inserted, err
}

// EnqueueSystemTx is EnqueueSystem inside the caller's write transaction: the pause
// and the resume are queued in the same transaction that makes them necessary (a
// pause that is committed always has its resume row; plan 0006 Revision 8, review
// fix 4). now is the store's clock reading.
func EnqueueSystemTx(ctx context.Context, tx *sql.Tx, kind string, runAfter, now time.Time) (id int64, inserted bool, err error) {
	return enqueueSystemTx(ctx, tx, kind, runAfter, now, "{}")
}

// EnqueueUpdate queues the self-update job with its payload (the target version). At
// most one update is queued; a second request while one is queued returns the
// queued id and false. While a server job or a server update is queued or running it
// returns a *HostBusyError.
func (s *Scheduler) EnqueueUpdate(ctx context.Context, payload json.RawMessage) (int64, bool, error) {
	if len(payload) > 1024 || !json.Valid(payload) {
		return 0, false, invalid("the update payload is not valid")
	}
	now := s.cfg.Store.now()
	var id int64
	var ins bool
	err := s.cfg.Store.st.WriteTx(ctx, func(tx *sql.Tx) error {
		if e := hostOpTx(ctx, tx, KindHostJob, KindHostUpdate, KindStateRestore); e != nil {
			return e
		}
		var e error
		id, ins, e = enqueueSystemTx(ctx, tx, KindUpdate, now, now, string(payload))
		return e
	})
	if err == nil {
		s.Notify()
	}
	return id, ins, err
}

func enqueueSystemTx(ctx context.Context, tx *sql.Tx, kind string, runAfter, now time.Time, payload string) (id int64, inserted bool, err error) {
	if !IsSystemKind(kind) {
		return 0, false, invalid("not a system job kind %q", kind)
	}
	if runAfter.IsZero() || runAfter.Before(now) {
		runAfter = now
	}
	var cur string
	qerr := tx.QueryRowContext(ctx, `SELECT id, run_after FROM jobs WHERE kind = ? AND state = 'queued' ORDER BY id LIMIT 1`, kind).Scan(&id, &cur)
	switch {
	case qerr == nil:
		if have, perr := ParseTime(cur); perr == nil && !runAfter.Before(have) {
			return id, false, nil
		}
		_, e := tx.ExecContext(ctx, `UPDATE jobs SET run_after = ? WHERE id = ?`, FormatTime(runAfter), id)
		return id, false, e
	case !errors.Is(qerr, sql.ErrNoRows):
		return 0, false, qerr
	}
	if err := pruneFinished(ctx, tx, now); err != nil {
		return 0, false, err
	}
	res, e := tx.ExecContext(ctx, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts,
		run_after, timeout_s, created_at) VALUES (?, ?, 'queued', ?, ?, ?, ?, ?, 1, 1, ?, ?, ?)`,
		kind, systemLockKey(kind), systemActor, systemActor, systemActor, FormatTime(now), payload, FormatTime(runAfter), systemTimeout(kind), FormatTime(now))
	if e != nil {
		return 0, false, e
	}
	id, e = res.LastInsertId()
	return id, e == nil, e
}

// Now is the store's clock (the same one the scheduler and EnqueueSystemTx use).
func (s *Store) Now() time.Time { return s.now() }

// QueuedSystem returns the run_after of the queued job of kind, if there is one.
func (s *Store) QueuedSystem(ctx context.Context, kind string) (time.Time, bool, error) {
	var v string
	err := s.st.R.QueryRowContext(ctx, `SELECT run_after FROM jobs WHERE kind = ? AND state = 'queued' ORDER BY id LIMIT 1`, kind).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	t, err := ParseTime(v)
	return t, err == nil, err
}

// EnqueueSystem on the scheduler wakes it, so the timer is re-armed for the new time.
func (s *Scheduler) EnqueueSystem(ctx context.Context, kind string, runAfter time.Time) (int64, bool, error) {
	id, ins, err := s.cfg.Store.EnqueueSystem(ctx, kind, runAfter)
	if err == nil {
		s.Notify()
	}
	return id, ins, err
}

// KindStateRestore is the restore of ServerDock's own state from the dashboard (plan 0054).
const (
	KindStateRestore    = "state_restore"
	StateRestoreLockKey = "install:state_restore"
)

// EnqueueStateRestore queues it. It returns a *HostBusyError while another restore, an update,
// a server update or a server job is queued or running.
func (s *Scheduler) EnqueueStateRestore(ctx context.Context, payload json.RawMessage) (int64, error) {
	if len(payload) > 1024 || !json.Valid(payload) {
		return 0, invalid("the restore payload is not valid")
	}
	now := s.cfg.Store.now()
	var id int64
	err := s.cfg.Store.st.WriteTx(ctx, func(tx *sql.Tx) error {
		if e := hostOpTx(ctx, tx, KindStateRestore, KindUpdate, KindHostUpdate, KindHostJob); e != nil {
			return e
		}
		var e error
		id, _, e = enqueueSystemTx(ctx, tx, KindStateRestore, now, now, string(payload))
		return e
	})
	if err == nil {
		s.Notify()
	}
	return id, err
}
