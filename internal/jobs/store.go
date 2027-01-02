package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Store reads and writes the jobs table (and, for EnqueueDeploy, the deploys it
// supersedes). All writes go through the single writer in BEGIN IMMEDIATE
// transactions.
//
// The clock: now stamps every time the store writes and reads (run_after, due
// checks, NextDue). The Scheduler also has a clock (Config.Now) and computes the
// timer's delay as "a store time minus the scheduler's now" (Scheduler.arm). The
// two MUST be the same clock: in production both are time.Now (NewStore(st, nil)
// and Config.Now unset), and a test that injects a clock into one injects the same
// one into the other. If they differed, a retry would fire early or late by the
// difference.
type Store struct {
	st  *store.Store
	now func() time.Time
}

// NewStore returns a Store over st. now (optional) replaces the clock in tests.
func NewStore(st *store.Store, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{st: st, now: now}
}

// NewJob is a job to enqueue.
type NewJob struct {
	Kind        string
	LockKey     string
	Actor       Actor
	Confirm     string // the Confirm value of a destructive request
	Payload     json.RawMessage
	MaxAttempts int       // 0 means 1
	TimeoutS    int       // > 0
	RunAfter    time.Time // zero means now
	// adoption is the adoption this job is a step of: it may be queued for a held service.
	adoption int64
	// low puts a preview's job after everything else (Pick).
	low bool
}

func (n NewJob) validate() error {
	switch n.Kind {
	case KindRestoreTest:
		if n.LockKey != RestoreTestLockKey {
			return invalid("the lock key of a restore test must be " + RestoreTestLockKey)
		}
	case KindAdopt:
		if n.LockKey != AdoptLockKey {
			return invalid("the lock key of an adoption must be " + AdoptLockKey)
		}
	case KindDeploy, KindRestart, KindServiceDelete, KindServiceStop, KindServiceStart, KindBuild, KindBackup, KindRestore, KindVolumeBackup, KindVolumeRestore, KindDatabaseLoad, KindVolumeLoad:
		if !lockKeyRe().MatchString(n.LockKey) {
			return invalid("lock key must be service:<id>")
		}
	default:
		return invalid("unknown job kind %q", n.Kind)
	}
	if err := n.Actor.validate(); err != nil {
		return err
	}
	if len(n.Payload) > MaxPayload {
		return invalid("payload is over %d bytes", MaxPayload)
	}
	if !json.Valid(n.Payload) {
		return invalid("payload is not JSON")
	}
	if len(n.Confirm) > 256 {
		return invalid("confirm is too long")
	}
	if n.MaxAttempts < 0 || n.MaxAttempts > 10 {
		return invalid("max_attempts must be 1..10")
	}
	if n.TimeoutS <= 0 || n.TimeoutS > 24*3600 {
		return invalid("timeout_s must be 1..86400")
	}
	return nil
}

const jobCols = `id, kind, lock_key, state, actor_kind, actor_id, COALESCE(actor_session, ''), actor_blob, COALESCE(confirm, ''),
	enqueued_at, payload_json, attempt, max_attempts, run_after, timeout_s, cancel_requested, COALESCE(cancel_reason, ''),
	COALESCE(boot_id, ''), COALESCE(request_id, '')`

type rowScanner interface{ Scan(dest ...any) error }

func scanJob(r rowScanner) (Job, error) {
	var j Job
	var enq, run, payload string
	var cancel int
	err := r.Scan(&j.ID, &j.Kind, &j.LockKey, &j.State, &j.Actor.Kind, &j.Actor.ID, &j.Actor.Session, &j.Actor.Blob, &j.Confirm,
		&enq, &payload, &j.Attempt, &j.MaxAttempts, &run, &j.TimeoutS, &cancel, &j.CancelReason, &j.BootID, &j.RequestID)
	if err != nil {
		return Job{}, err
	}
	j.CancelRequested = cancel != 0
	j.Payload = []byte(payload)
	if j.EnqueuedAt, err = ParseTime(enq); err != nil {
		return Job{}, fmt.Errorf("jobs: row %d enqueued_at: %w", j.ID, err)
	}
	if j.RunAfter, err = ParseTime(run); err != nil {
		return Job{}, fmt.Errorf("jobs: row %d run_after: %w", j.ID, err)
	}
	return j, nil
}

// Get returns one job.
func (s *Store) Get(ctx context.Context, id int64) (Job, error) {
	return scanJob(s.st.R.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE id = ?`, id))
}

// pruneFinished deletes finished jobs older than 30 days, at most PruneBatch per
// call (the G7 pattern: bounded work on insert, no timer). A deploy that
// references a pruned job keeps its row with job_id NULL (ON DELETE SET NULL).
func pruneFinished(ctx context.Context, tx *sql.Tx, now time.Time) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM jobs WHERE id IN (
		SELECT id FROM jobs WHERE state IN ('succeeded', 'failed', 'cancelled', 'deferred') AND finished_at IS NOT NULL AND finished_at < ?
		ORDER BY finished_at, id LIMIT ?)`, FormatTime(now.Add(-FinishedJobKeep)), PruneBatch)
	return err
}

// AttentionDeleteConfirmAgain is the services.needs_attention hint a delete job leaves
// when it was refused at run time for want of fresh confirmation (internal/deploy
// owns the meaning). It exists only while no work is queued or running for the
// service, so every enqueue clears it in the transaction that inserts the job.
const AttentionDeleteConfirmAgain = "delete_confirm_again"

func insertJob(ctx context.Context, tx *sql.Tx, n NewJob, now time.Time) (int64, error) {
	if id, ok := strings.CutPrefix(n.LockKey, "service:"); ok {
		if err := refuseHeld(ctx, tx, id, n); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE services SET needs_attention = NULL WHERE id = ? AND needs_attention = ?`, id, AttentionDeleteConfirmAgain); err != nil {
			return 0, err
		}
	}
	attempts := n.MaxAttempts
	if attempts == 0 {
		attempts = 1
	}
	runAfter := n.RunAfter
	if runAfter.IsZero() {
		runAfter = now
	}
	var session, confirm any
	if n.Actor.Session != "" {
		// Closes the revoke/enqueue race: a session revoked between the caller's
		// authorisation and this write has no row, and its job is refused here, in
		// the same transaction that would store it. (auth.sessions_revoke deletes
		// the row and cancels the session's jobs in one transaction.)
		var live bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sessions WHERE public_id = ?)`, n.Actor.Session).Scan(&live); err != nil {
			return 0, err
		}
		if !live {
			return 0, ErrActorSessionGone
		}
		session = n.Actor.Session
	}
	if n.Confirm != "" {
		confirm = n.Confirm
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_session, actor_blob, confirm,
		enqueued_at, payload_json, attempt, max_attempts, run_after, timeout_s, created_at, low_priority)
		VALUES (?, ?, 'queued', ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?)`,
		n.Kind, n.LockKey, n.Actor.Kind, n.Actor.ID, session, n.Actor.Blob, confirm,
		FormatTime(now), string(n.Payload), attempts, FormatTime(runAfter), n.TimeoutS, FormatTime(now), n.low)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err == nil && n.adoption != 0 {
		_, err = tx.ExecContext(ctx, `UPDATE adoptions SET step_job_id = ? WHERE id = ?`, id, n.adoption)
	}
	return id, err
}

// refuseHeld is Held at the queue's door. The adoption's own step passes while it is still
// on its way there, and a returned app can be deleted.
func refuseHeld(ctx context.Context, tx *sql.Tx, service string, n NewJob) error {
	id, err := strconv.ParseInt(service, 10, 64)
	if err != nil {
		return invalid("lock key must be service:<id>")
	}
	err = Held(ctx, tx, id, 0)
	var h *HeldError
	if errors.As(err, &h) {
		if h.Adoption == n.adoption && workingAdoption(h.State) && h.State != AdoptionReturning ||
			h.State == AdoptionReturned && n.Kind == KindServiceDelete {
			return nil
		}
	}
	return err
}

// ReasonDeleted is the cancel reason of the jobs a queued service delete cancels or
// flags (the deploy that reads it ends its drain at once).
const ReasonDeleted = "the service is being deleted"

// ErrServiceDeleting is returned when work is queued for a service that has a
// delete queued or running.
var ErrServiceDeleting = errors.New("jobs: the service is being deleted")

func deletePending(ctx context.Context, tx *sql.Tx, lock string) (bool, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE lock_key = ? AND kind = 'service_delete' AND state IN ('queued', 'running')`, lock).Scan(&n)
	return n > 0, err
}

// Enqueue adds a job (restart, delete). It also prunes old finished jobs. Work for
// a service whose delete is pending is refused (ErrServiceDeleting).
func (s *Store) Enqueue(ctx context.Context, n NewJob) (int64, error) {
	if err := n.validate(); err != nil {
		return 0, err
	}
	var id int64
	now := s.now()
	err := s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := refusePending(ctx, tx, n.Kind, n.LockKey); err != nil {
			return err
		}
		// Plan 0052: a restore needs the service running.
		if n.Kind == KindRestore || n.Kind == KindVolumeRestore || n.Kind == KindDatabaseLoad || n.Kind == KindVolumeLoad {
			if err := refuseStoppedLock(ctx, tx, n.LockKey); err != nil {
				return err
			}
		}
		if err := pruneFinished(ctx, tx, now); err != nil {
			return err
		}
		var err error
		id, err = insertJob(ctx, tx, n, now)
		return err
	})
	return id, err
}

// NewDeploy is a deploy to queue: its row (no address yet) and its job.
type NewDeploy struct {
	ServiceID      int64
	Kind           string // deploy | redeploy | rollback
	SourceDeployID int64  // redeploy and rollback: the deploy whose snapshot was copied; 0 otherwise
	Snapshot       json.RawMessage
	Settings       Settings // timeout_s is derived from these
	Actor          Actor
	Confirm        string
	// ByAdmin is Actor.Admin() of who asks. It only lets a rollback past a deploy lock; left
	// out, a locked service refuses (plan 0074).
	ByAdmin bool
	// InTx, if set, runs inside the enqueue's write transaction before anything
	// is inserted; an error from it rolls everything back. services.deploy uses it
	// to record the new image reference in the same transaction as the deploy.
	InTx func(ctx context.Context, tx *sql.Tx) error
	// Adoption is set by an adoption's own job for the deploy it waits for next.
	Adoption int64
	// After are the jobs this one starts after (depends_on of a Compose file). It is passed
	// in process only and is in the input of no action.
	After []int64
	// preview marks a deploy of the preview path (preview.go).
	// Low puts the job after what a person or a push asked for (a caught-up build's deploy,
	// plan 0066).
	Low     bool
	preview *PreviewStep
}

// Enqueued is the result of EnqueueDeploy.
type Enqueued struct {
	DeployID int64
	Number   int
	JobID    int64
	// Superseded are the queued deploy jobs this one cancelled (their deploys are
	// now 'superseded').
	Superseded []int64
	// CancelRunning are running deploy jobs of the same service flagged
	// cancel_requested; the caller closes their in-memory cancel (Scheduler.Cancel).
	CancelRunning []int64
}

// check refuses a request that cannot be queued, before any transaction.
func (n NewDeploy) check() error {
	switch n.Kind {
	case "deploy", "redeploy", "rollback":
	default:
		return invalid("unknown deploy kind %q", n.Kind)
	}
	if n.ServiceID <= 0 {
		return invalid("service id")
	}
	if len(n.Snapshot) == 0 || len(n.Snapshot) > MaxPayload || !json.Valid(n.Snapshot) {
		return invalid("snapshot must be JSON of at most %d bytes", MaxPayload)
	}
	if n.SourceDeployID < 0 || (n.Kind == "deploy") != (n.SourceDeployID == 0) {
		return invalid("a source deploy is for redeploy and rollback only")
	}
	if _, err := TimeoutSeconds(n.Settings); err != nil {
		return err
	}
	if n.preview == nil {
		if err := n.Actor.validate(); err != nil {
			return err
		}
	}
	return nil
}

// EnqueueDeploy queues a deploy in one transaction: the deploy row, the job, and
// the supersede of the service's other deploys. Every queued deploy job of the
// service becomes cancelled and its deploy superseded (superseded_by set); a
// running one gets cancel_requested = 1 with reason "superseded".
func (s *Store) EnqueueDeploy(ctx context.Context, n NewDeploy) (Enqueued, error) {
	if err := n.check(); err != nil {
		return Enqueued{}, err
	}
	var out Enqueued
	err := s.st.WriteTx(ctx, func(tx *sql.Tx) (err error) {
		out, err = s.enqueueDeployTx(ctx, tx, n)
		return err
	})
	if err != nil {
		return Enqueued{}, err
	}
	return out, nil
}

// enqueueDeployTx is EnqueueDeploy inside the caller's write transaction. The caller has checked n.
func (s *Store) enqueueDeployTx(ctx context.Context, tx *sql.Tx, n NewDeploy) (Enqueued, error) {
	lock, now := LockKey(n.ServiceID), s.now()
	var out Enqueued
	timeoutS, err := TimeoutSeconds(n.Settings)
	if err != nil {
		return out, err
	}
	if err := refusePending(ctx, tx, KindDeploy, lock); err != nil {
		return out, err
	}
	if n.preview != nil {
		if err := CheckPreviewStep(ctx, tx, KindDeploy, n.ServiceID, *n.preview); err != nil {
			return out, err
		}
	}
	if n.InTx != nil {
		if err := n.InTx(ctx, tx); err != nil {
			return out, err
		}
	}
	// After InTx, so that a service that is stopped and locked says first that it is stopped.
	if err := RefuseLocked(ctx, tx, n.ServiceID, n.Kind, n.ByAdmin); err != nil {
		return out, err
	}
	if err := pruneFinished(ctx, tx, now); err != nil {
		return out, err
	}
	var source any
	if n.SourceDeployID != 0 {
		source = n.SourceDeployID
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO deploys(service_id, number, kind, source_deploy_id, snapshot_json, status, actor_kind, actor_id, created_at, server_name)
		VALUES (?, (SELECT COALESCE(MAX(number), 0) + 1 FROM deploys WHERE service_id = ?), ?, ?, ?, 'queued', ?, ?, ?,
		(SELECT p.server_name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?))`,
		n.ServiceID, n.ServiceID, n.Kind, source, string(n.Snapshot), n.Actor.Kind, n.Actor.ID, FormatTime(now), n.ServiceID)
	if err != nil {
		return out, err
	}
	if out.DeployID, err = res.LastInsertId(); err != nil {
		return out, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT number FROM deploys WHERE id = ?`, out.DeployID).Scan(&out.Number); err != nil {
		return out, err
	}
	payload, _ := json.Marshal(struct {
		Deploy int64 `json:"deploy"`
		*PreviewStep
	}{out.DeployID, n.preview})
	attempts := DeployAttempts
	if n.Adoption != 0 {
		attempts = 1 // the adoption waits for its end, and the old app is down meanwhile
	}
	out.JobID, err = insertJob(ctx, tx, NewJob{
		Kind: KindDeploy, LockKey: lock, Actor: n.Actor, Confirm: n.Confirm, Payload: payload, adoption: n.Adoption,
		MaxAttempts: attempts, TimeoutS: timeoutS, low: n.preview != nil || n.Low,
	}, now)
	if err != nil {
		return out, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE deploys SET job_id = ? WHERE id = ?`, out.JobID, out.DeployID); err != nil {
		return out, err
	}
	// Before the supersede: a job behind a deploy of its own service would be moved with it.
	if err := addWaits(ctx, tx, out.JobID, n.After); err != nil {
		return out, err
	}
	err = supersede(ctx, tx, lock, out.DeployID, out.JobID, now, &out)
	return out, err
}

// NewDelete is a service delete to queue.
type NewDelete struct {
	ServiceID  int64
	Target     string // "<project>/<service>": the Confirm value and the audit target
	Actor      Actor
	StopGraceS int // derives timeout_s
	// DeleteVolumes asks the delete to remove the service's named volumes too. It
	// travels in the payload of this one job and nowhere else: a "delete again" is a
	// new request that asks again.
	DeleteVolumes bool
	// InTx, if set, runs inside the enqueue's write transaction before anything is
	// changed, as in NewDeploy; an error from it rolls everything back.
	InTx func(ctx context.Context, tx *sql.Tx) error
	// preview marks a delete of the preview path (preview.go).
	preview *PreviewStep
	// cleanup is the failed move whose new app is deleted (movecleanup.go).
	cleanup int64
}

// Deleted is the result of EnqueueDelete.
type Deleted struct {
	JobID int64
	// Cancelled are the queued deploy and restart jobs of the service that were ended
	// (their deploys are cancelled); CancelRunning are the running ones, flagged with
	// ReasonDeleted (the caller closes their in-memory cancel).
	Cancelled     []int64
	CancelRunning []int64
}

// check refuses a request that cannot be queued, before any transaction.
func (n NewDelete) check() error {
	if n.ServiceID <= 0 || n.Target == "" || len(n.Target) > 256 {
		return invalid("a delete needs a service and its target")
	}
	if n.StopGraceS < 0 || n.StopGraceS > 300 {
		return invalid("stop_grace_s must be 0..300")
	}
	if n.preview == nil && n.cleanup == 0 {
		if err := n.Actor.validate(); err != nil {
			return err
		}
	}
	return nil
}

// EnqueueDelete queues a service delete in one transaction: every queued deploy or
// restart job of the service is cancelled, a running one is flagged
// (cancel_requested, reason ReasonDeleted), and the delete job is inserted. The
// delete job's Confirm is the target: the policy checked it before this ran.
func (s *Store) EnqueueDelete(ctx context.Context, n NewDelete) (Deleted, error) {
	if err := n.check(); err != nil {
		return Deleted{}, err
	}
	var out Deleted
	err := s.st.WriteTx(ctx, func(tx *sql.Tx) (err error) {
		out, err = s.enqueueDeleteTx(ctx, tx, n)
		return err
	})
	if err != nil {
		return Deleted{}, err
	}
	return out, nil
}

// enqueueDeleteTx is EnqueueDelete inside the caller's write transaction. The caller has checked n.
func (s *Store) enqueueDeleteTx(ctx context.Context, tx *sql.Tx, n NewDelete) (Deleted, error) {
	lock, now := LockKey(n.ServiceID), s.now()
	var out Deleted
	if pending, err := deletePending(ctx, tx, lock); err != nil {
		return out, err
	} else if pending {
		return out, ErrServiceDeleting
	}
	if n.preview != nil {
		if err := CheckPreviewStep(ctx, tx, KindServiceDelete, n.ServiceID, *n.preview); err != nil {
			return out, err
		}
	}
	if n.cleanup != 0 {
		if err := CheckMoveCleanup(ctx, tx, n.ServiceID, n.cleanup); err != nil {
			return out, err
		}
	}
	if n.InTx != nil {
		if err := n.InTx(ctx, tx); err != nil {
			return out, err
		}
	}
	if err := pruneFinished(ctx, tx, now); err != nil {
		return out, err
	}
	var err error
	if out.Cancelled, out.CancelRunning, err = s.cancelServiceWork(ctx, tx, lock); err != nil {
		return out, err
	}
	var containers int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM deploy_instances i JOIN services s ON s.active_deploy_id = i.deploy_id WHERE s.id = ?`, n.ServiceID).Scan(&containers); err != nil {
		return out, err
	}
	payload, _ := json.Marshal(struct {
		Service       int64  `json:"service"`
		Target        string `json:"target"`
		DeleteVolumes bool   `json:"delete_volumes,omitempty"`
		Move          int64  `json:"move,omitempty"`
		*PreviewStep
	}{n.ServiceID, n.Target, n.DeleteVolumes, n.cleanup, n.preview})
	out.JobID, err = insertJob(ctx, tx, NewJob{Kind: KindServiceDelete, LockKey: lock, Actor: n.Actor, Confirm: n.Target, Payload: payload,
		MaxAttempts: 1, TimeoutS: DeleteTimeoutSeconds(n.StopGraceS, containers), low: n.preview != nil}, now)
	return out, err
}

// cancelServiceWork ends the queued jobs of a service that is going away and flags the running
// ones. Its own delete job, if one waits, is left to run: a delete of nothing succeeds.
func (s *Store) cancelServiceWork(ctx context.Context, tx *sql.Tx, lock string) (cancelled, running []int64, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, state FROM jobs WHERE lock_key = ? AND state IN ('queued', 'running') AND kind <> ? ORDER BY id`, lock, KindServiceDelete)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	type jr struct {
		id    int64
		state string
	}
	var list []jr
	for rows.Next() {
		var j jr
		if err := rows.Scan(&j.id, &j.state); err != nil {
			return nil, nil, err
		}
		list = append(list, j)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()
	for _, j := range list {
		if j.state == StateQueued {
			if _, err := s.cancelTx(ctx, tx, j.id, ReasonDeleted); err != nil {
				return nil, nil, err
			}
			cancelled = append(cancelled, j.id)
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET cancel_requested = 1, cancel_reason = ? WHERE id = ? AND state = 'running'`, ReasonDeleted, j.id); err != nil {
			return nil, nil, err
		}
		running = append(running, j.id)
	}
	return cancelled, running, nil
}

// CancelServiceWork is what a delete job does to the work of a service it deletes along with
// its own (a database's pooler, plan 0042). It returns the running jobs it flagged; a
// scheduler must also close their contexts (Scheduler.CancelServiceWork).
func (s *Store) CancelServiceWork(ctx context.Context, service int64) (running []int64, err error) {
	err = s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		_, running, err = s.cancelServiceWork(ctx, tx, LockKey(service))
		return err
	})
	return running, err
}

func supersede(ctx context.Context, tx *sql.Tx, lock string, newDeploy, newJob int64, now time.Time, out *Enqueued) error {
	type pair struct{ job, deploy int64 }
	collect := func(state string) ([]pair, error) {
		rows, err := tx.QueryContext(ctx, `SELECT j.id, d.id FROM jobs j JOIN deploys d ON d.job_id = j.id
			WHERE j.lock_key = ? AND j.kind = 'deploy' AND j.state = ? AND j.id <> ? ORDER BY j.id`, lock, state, newJob)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var ps []pair
		for rows.Next() {
			var p pair
			if err := rows.Scan(&p.job, &p.deploy); err != nil {
				return nil, err
			}
			ps = append(ps, p)
		}
		return ps, rows.Err()
	}
	ts := FormatTime(now)
	queued, err := collect(StateQueued)
	if err != nil {
		return err
	}
	// A queued job is either waiting to start or waiting to retry (its deploy is
	// then 'running'); both end here, so no deploy row is left non-final.
	for _, p := range queued {
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET state = 'cancelled', cancel_requested = 1, cancel_reason = 'superseded', finished_at = ?, error = 'superseded by a newer deploy'
			WHERE id = ? AND state = 'queued'`, ts, p.job); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE deploys SET status = 'superseded', superseded_by = ?, finished_at = ?, reason_code = 'superseded',
			reason = 'superseded by a newer deploy' WHERE id = ? AND status IN ('queued', 'running')`, newDeploy, ts, p.deploy); err != nil {
			return err
		}
		if err := moveFollowers(ctx, tx, p.job, newJob); err != nil {
			return err
		}
		out.Superseded = append(out.Superseded, p.job)
	}
	// A running job is only flagged. Its deploy may still finish (even succeed),
	// so superseded_by is not set here: the runner records the outcome.
	running, err := collect(StateRunning)
	if err != nil {
		return err
	}
	for _, p := range running {
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET cancel_requested = 1, cancel_reason = 'superseded' WHERE id = ? AND state = 'running'`, p.job); err != nil {
			return err
		}
		if err := moveFollowers(ctx, tx, p.job, newJob); err != nil {
			return err
		}
		out.CancelRunning = append(out.CancelRunning, p.job)
	}
	return nil
}

// longKindsSQL is LongKinds as SQL: at most one of them runs at a time, so of the two
// workers one is always free for a deploy, a restart or a delete.
func longKindsSQL() string { return "('" + strings.Join(LongKinds, "', '") + "')" }

// restoreTestKindsSQL are the long kinds nobody waits for: they start only when no other due
// job is waiting, and one that runs gives way to a restore or a build (yieldTests).
const restoreTestKindsSQL = "('restore_test', 'restore_test_scheduled')"

// Pick moves the next due job to running, or returns (zero, false). A job is due
// when its run_after has passed, no job with the same lock key is running and, for a
// long kind, no other long job is running (a long job that waits stays queued and
// holds no worker); the
// partial unique index jobs_one_running_per_lock makes a second running job per
// key impossible even if two pickers race.
func (s *Store) Pick(ctx context.Context, bootID string) (Job, bool, error) {
	now := s.now()
	var j Job
	var found bool
	err := s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		found = false
		row := tx.QueryRowContext(ctx, `UPDATE jobs SET state = 'running', boot_id = ?, started_at = ?, request_id = 'job-' || id || '-a' || attempt
			WHERE id = (SELECT id FROM jobs WHERE state = 'queued' AND run_after <= ?
				AND lock_key NOT IN (SELECT lock_key FROM jobs WHERE state = 'running')
				AND (kind NOT IN `+longKindsSQL()+` OR NOT EXISTS (SELECT 1 FROM jobs WHERE state = 'running' AND kind IN `+longKindsSQL()+`))
`+notBlockedSQL+notHeldSQL+`
				ORDER BY `+returnFirstSQL+`low_priority, kind IN `+restoreTestKindsSQL+`, run_after, id LIMIT 1)
			RETURNING `+jobCols, bootID, FormatTime(now), FormatTime(now))
		var err error
		j, err = scanJob(row)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		found = err == nil
		return err
	})
	return j, found, err
}

// NextDue is the earliest run_after of a queued job later than since, which is
// when the scheduler's one timer must fire. since is the clock reading the
// scheduler took before its last Pick: a job that became due after that reading
// is returned (its time is already past, so the timer fires at once) instead of
// being lost between the pick and this query. ok is false when there is none:
// the timer is then stopped. A job that is due but blocked (its lock key is
// running) needs no timer: the running job's end wakes the scheduler.
func (s *Store) NextDue(ctx context.Context, since time.Time) (time.Time, bool, error) {
	var v sql.NullString
	if err := s.st.R.QueryRowContext(ctx, `SELECT MIN(run_after) FROM jobs WHERE state = 'queued' AND run_after > ?`, FormatTime(since)).Scan(&v); err != nil {
		return time.Time{}, false, err
	}
	if !v.Valid {
		return time.Time{}, false, nil
	}
	t, err := ParseTime(v.String)
	return t, err == nil, err
}

// MaxResultBytes bounds jobs.result.
const MaxResultBytes = 4096

// SetResult records the result text of a RUNNING job (a service delete's per-volume
// outcomes): short text with no secret, at most MaxResultBytes. It is read after the job
// has ended; Finish does not touch it.
func (s *Store) SetResult(ctx context.Context, id int64, result string) error {
	if len(result) > MaxResultBytes {
		return invalid("a job's result is at most %d bytes", MaxResultBytes)
	}
	return s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET result = ? WHERE id = ? AND state = 'running'`, result, id)
		return err
	})
}

// Finish records the end of a running job. The error text is cut to
// MaxErrorText bytes at a rune boundary.
func (s *Store) Finish(ctx context.Context, id int64, state, errText string) error {
	return s.finish(ctx, id, state, errText, false)
}

// finish is Finish; denied says the run was refused by policy (the error wrapped
// actions.ErrDenied: the scheduler decides that with errors.Is, never by reading
// the text), so a deploy the runner left live ends with code "denied".
func (s *Store) finish(ctx context.Context, id int64, state, errText string, denied bool) error {
	switch state {
	case StateSucceeded, StateFailed, StateCancelled, StateDeferred:
	default:
		return invalid("finish state %q", state)
	}
	var e any
	if errText != "" {
		e = clip(errText, MaxErrorText)
	}
	now := s.now()
	return s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE jobs SET state = ?, finished_at = ?, error = ? WHERE id = ? AND state = 'running'`, state, FormatTime(now), e, id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		switch {
		case n != 1:
			return nil
		}
		if _, err := endAdoptionJobTx(ctx, tx, id, now); err != nil {
			return err
		}
		switch {
		case state == StateFailed || state == StateCancelled || state == StateDeferred:
			if err := EndFollowersTx(ctx, tx, id, now); err != nil {
				return err
			}
			if err := endBuildTx(ctx, tx, id, state, errText, denied, now); err != nil {
				return err
			}
			return endDeployTx(ctx, tx, id, state, errText, denied, now)
		case state == StateSucceeded:
			return settleCommittedDeployTx(ctx, tx, id, now)
		}
		return nil
	})
}

// DeniedReason is the fixed reason of a deploy whose queuing actor could no longer
// run it (the job failed "denied").
const DeniedReason = "the user or token that queued this deploy can no longer run it"

// CodeJobFailed is the reason_code of a deploy or build that ended only because its job did.
const CodeJobFailed = "job_failed"

// endDeployTx is the backstop of the queue: when a deploy job reaches a failed or
// cancelled end, the same transaction ends its deploy row if the runner has not.
// A deploy left queued or running after its job is over would hold its static
// address (index deploys_ip_live) and show "running" forever; this makes that
// impossible whatever went wrong in the runner (a refusal before it started, a
// panic, a failed write of its own, a retry that lost the race against a cancel).
// The runner normally ends the row itself first, with a precise reason; this only
// touches rows still queued or running (the cancelTx pattern).
func endDeployTx(ctx context.Context, tx *sql.Tx, job int64, state, errText string, denied bool, now time.Time) error {
	// A deploy that has committed is the service's live version: whatever ended its
	// job (a cancel or supersede that reached the drain, a shutdown), it is never
	// recorded failed, cancelled or superseded.
	if err := settleCommittedDeployTx(ctx, tx, job, now); err != nil {
		return err
	}
	ts := FormatTime(now)
	status, code, reason := "failed", CodeJobFailed, clip(errText, 512)
	switch {
	case state == StateCancelled && errText == "superseded":
		status, code, reason = "superseded", "superseded", "superseded by a newer deploy"
	case state == StateCancelled:
		status, code = "cancelled", "cancelled"
		if reason == "" {
			reason = "cancelled"
		}
	case denied:
		code, reason = "denied", DeniedReason
	case reason == "":
		reason = "the deploy's job failed"
	}
	res, err := tx.ExecContext(ctx, `UPDATE deploys SET status = ?, reason_code = ?, reason = ?, finished_at = ?,
		app_safe = COALESCE(app_safe, 'unknown'), -- the queue cannot see the old version; step 10's resync raises it
		superseded_by = CASE WHEN ? = 'superseded' THEN (SELECT MAX(d2.id) FROM deploys d2 WHERE d2.service_id = deploys.service_id AND d2.id > deploys.id) ELSE superseded_by END
		WHERE job_id = ? AND status IN ('queued', 'running')`, status, code, reason, ts, status, job)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	if status == "failed" {
		// An automatic update the runner could not record: its policy's marker never stays
		// running, and the policy pauses until a human looks (plan 0021 D11). A superseded or
		// cancelled one is settled by the trigger of migration 0015.
		if _, err := tx.ExecContext(ctx, `UPDATE auto_update_policies SET last_outcome = 'failed', last_at = MAX(?, COALESCE(candidate_checked_at, 0)),
			last_detail = ?, paused_at = COALESCE(paused_at, ?), paused_reason = COALESCE(paused_reason, 'the last automatic update failed; look at the deploy, then resume')
			WHERE last_outcome = 'running' AND last_deploy_id IN (SELECT id FROM deploys WHERE job_id = ? AND kind = 'auto_update')`,
			now.Unix(), clip(reason, 512), now.Unix(), job); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE deploy_stages SET state = 'failed', finished_at = ?, detail = 'ended with its job'
		WHERE state = 'running' AND deploy_id IN (SELECT id FROM deploys WHERE job_id = ?)`, ts, job); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE deploy_stages SET state = 'skipped' WHERE state = 'pending' AND deploy_id IN (SELECT id FROM deploys WHERE job_id = ?)`, job)
	return err
}

// endBuildTx is the build's backstop (plan 0007): when a build job reaches a failed
// or cancelled end, the same transaction ends its build row if the runner has not,
// so a build never shows "running" after its job is over.
func endBuildTx(ctx context.Context, tx *sql.Tx, job int64, state, errText string, denied bool, now time.Time) error {
	status, code, reason := "failed", CodeJobFailed, clip(errText, 512)
	switch {
	case state == StateCancelled && errText == "superseded":
		status, code, reason = "superseded", "superseded", "superseded by a newer build"
	case state == StateCancelled:
		status, code = "cancelled", "cancelled"
		if reason == "" {
			reason = "cancelled"
		}
	case denied:
		code, reason = "denied", "the caller that queued this build can no longer run it"
	case reason == "":
		reason = "the build's job failed"
	}
	_, err := tx.ExecContext(ctx, `UPDATE builds SET status = ?, reason_code = ?, reason = ?, finished_at = ?
		WHERE job_id = ? AND status IN ('queued', 'running')`, status, code, reason, FormatTime(now), job)
	return err
}

// RecordIncompleteReason is the reason of a deploy that committed but whose end
// the runner could not write: the queue settles it as succeeded when its job ends
// succeeded (plan 0004, failure rules: after the commit the deploy stays
// succeeded, honestly marked "record incomplete").
const RecordIncompleteReason = "record incomplete: the new version is live, but the end of this deploy could not be written"

// settleCommittedDeployTx is the succeeded-side backstop: a deploy job that ends
// succeeded while its deploy row is still running and has a commit (committed_at)
// ends the row as succeeded, in the same transaction, so the row never stays
// "running" (holding its address in deploys_ip_live) after a post-commit write
// failure in the runner. A row with no commit is left alone: it is not ours to
// call succeeded.
func settleCommittedDeployTx(ctx context.Context, tx *sql.Tx, job int64, now time.Time) error {
	ts := FormatTime(now)
	res, err := tx.ExecContext(ctx, `UPDATE deploys SET status = 'succeeded', stage = 'done', reason_code = 'warning', reason = ?, finished_at = ?
		WHERE job_id = ? AND status = 'running' AND committed_at IS NOT NULL`, RecordIncompleteReason, ts, job)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE deploy_stages SET state = 'ok', finished_at = ?, detail = 'record incomplete'
		WHERE state = 'running' AND deploy_id IN (SELECT id FROM deploys WHERE job_id = ?)`, ts, job); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE deploy_stages SET state = 'skipped' WHERE state = 'pending' AND deploy_id IN (SELECT id FROM deploys WHERE job_id = ?)`, job)
	return err
}

// Requeue puts a running job back to queued for another attempt after delay. It
// refuses (false) a job whose cancel was requested: the caller then finishes it
// as cancelled, so a cancel or supersede that arrived during the attempt is never
// undone by a retry.
func (s *Store) Requeue(ctx context.Context, id int64, delay time.Duration, errText string) (bool, error) {
	var ok bool
	err := s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE jobs SET state = 'queued', attempt = attempt + 1, run_after = ?, boot_id = NULL, started_at = NULL,
			request_id = NULL, error = ? WHERE id = ? AND state = 'running' AND attempt < max_attempts AND cancel_requested = 0`,
			FormatTime(s.now().Add(delay)), clip(errText, MaxErrorText), id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		ok = n == 1
		if err != nil || !ok {
			return err
		}
		// A return that has run finishes: from here on it is the system's, so that no
		// signed-out session or removed person stops it half way.
		_, err = tx.ExecContext(ctx, `UPDATE jobs SET actor_kind = 'system', actor_id = 'system', actor_blob = ?, actor_session = NULL
			WHERE id = ? AND kind = 'adopt_return'`, SystemActorBlob, id)
		return err
	})
	return ok, err
}

// cancel flags a job. A queued job becomes cancelled at once (returns
// StateCancelled); a running one gets cancel_requested = 1 (returns
// StateRunning) and the caller closes its in-memory cancel.
func (s *Store) cancel(ctx context.Context, id int64, reason string) (string, error) {
	reason = clip(reason, 128)
	var state string
	err := s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		var err error
		state, err = s.cancelTx(ctx, tx, id, reason)
		return err
	})
	return state, err
}

func (s *Store) cancelTx(ctx context.Context, tx *sql.Tx, id int64, reason string) (string, error) {
	var state, kind string
	var attempt int
	if err := tx.QueryRowContext(ctx, `SELECT state, kind, attempt FROM jobs WHERE id = ?`, id).Scan(&state, &kind, &attempt); err != nil {
		return "", err
	}
	if kind == KindAdoptReturn && (state == StateRunning || attempt > 1) {
		return "", ErrNotCancellable // once it runs, it finishes
	}
	switch state {
	case StateQueued:
		return StateCancelled, cancelQueuedTx(ctx, tx, id, reason, s.now())
	case StateRunning:
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET cancel_requested = 1, cancel_reason = COALESCE(cancel_reason, ?) WHERE id = ?`, reason, id)
		return StateRunning, err
	}
	return "", ErrNotCancellable
}

// cancelQueuedTx ends a queued job: with it its deploy or build row, and its followers.
func cancelQueuedTx(ctx context.Context, tx *sql.Tx, id int64, reason string, now time.Time) error {
	ts := FormatTime(now)
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET state = 'cancelled', cancel_requested = 1, cancel_reason = ?, finished_at = ?, error = ? WHERE id = ?`,
		reason, ts, reason, id); err != nil {
		return err
	}
	// The deploy of a queued job (never started, or waiting to retry) ends
	// with it, in the same transaction.
	if _, err := tx.ExecContext(ctx, `UPDATE deploys SET status = 'cancelled', reason_code = 'cancelled', reason = ?, finished_at = ?
			WHERE job_id = ? AND status IN ('queued', 'running')`, reason, ts, id); err != nil {
		return err
	}
	// A queued build (plan 0007) ends with its job too: superseded by a newer build,
	// or cancelled.
	bStatus, bReason := "cancelled", reason
	if reason == ReasonSuperseded {
		bStatus, bReason = "superseded", "superseded by a newer build"
	}
	_, err := tx.ExecContext(ctx, `UPDATE builds SET status = ?, reason_code = ?, reason = ?, finished_at = ?
			WHERE job_id = ? AND status IN ('queued', 'running')`, bStatus, bStatus, bReason, ts, id)
	if err != nil {
		return err
	}
	if _, err := endAdoptionJobTx(ctx, tx, id, now); err != nil {
		return err
	}
	return EndFollowersTx(ctx, tx, id, now)
}

// ErrStageNotCancellable is returned by CancelDeploy for a deploy whose runner is
// in a stage that a cancel cannot reach (switch, commit, drain, stop_old).
var ErrStageNotCancellable = errors.New("jobs: the deploy is in a stage that cannot be cancelled")

// cancelDeploy is cancel for a deploy job with a guard that is atomic with the
// flag: in the same write transaction it reads the deploy's stage, refuses when
// the stage is one of forbidden, and otherwise sets the cancel flag. The runner
// moves its deploy into a stage with a write of its own, and writes are
// serialised, so a cancel either lands before that write (the runner then sees the
// flag) or after it (the cancel sees the stage and is refused): it can never pass
// the check and then be applied inside the switch.
func (s *Store) cancelDeploy(ctx context.Context, id int64, reason string, forbidden []string) (string, error) {
	reason = clip(reason, 128)
	var state string
	err := s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		var stage sql.NullString
		var status string
		err := tx.QueryRowContext(ctx, `SELECT stage, status FROM deploys WHERE job_id = ?`, id).Scan(&stage, &status)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && status != "queued" && status != "running" {
			return ErrNotCancellable // the deploy has ended (its job is about to): never "cancelling"
		}
		if stage.Valid {
			for _, f := range forbidden {
				if stage.String == f {
					return ErrStageNotCancellable
				}
			}
		}
		state, err = s.cancelTx(ctx, tx, id, reason)
		return err
	})
	return state, err
}

// CancelSessionJobsTx cancels, inside the caller's write transaction, every
// queued or running job that the given sessions queued. auth.sessions_revoke
// calls it in the same transaction that deletes the sessions, so a session can
// never be gone with its jobs still live. It returns the ids of the running jobs,
// whose in-memory cancel must be closed after the transaction commits
// (Scheduler.CancelSessionJobsTx does both).
func (s *Store) CancelSessionJobsTx(ctx context.Context, tx *sql.Tx, sessions []string, reason string) (running, queued []int64, err error) {
	reason = clip(reason, 128)
	for _, sess := range sessions {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM jobs WHERE actor_session = ? AND state IN ('queued', 'running') ORDER BY id`, sess)
		if err != nil {
			return nil, nil, err
		}
		var ids []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, nil, err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, nil, err
		}
		rows.Close()
		for _, id := range ids {
			state, err := s.cancelTx(ctx, tx, id, reason)
			if errors.Is(err, ErrNotCancellable) {
				continue
			}
			if err != nil {
				return nil, nil, err
			}
			if state == StateRunning {
				running = append(running, id)
			} else {
				queued = append(queued, id)
			}
		}
	}
	return running, queued, nil
}

// CancelPersonJobsTx cancels, in the caller's transaction, the jobs one person queued: from their
// sessions (the actor is the user) and through their API tokens (plan 0039). running also flags
// the ones that are running.
func (s *Store) CancelPersonJobsTx(ctx context.Context, tx *sql.Tx, user int64, running bool, reason string) (flagged, queued []int64, err error) {
	reason = clip(reason, 128)
	also := StateQueued
	if running {
		also = StateRunning
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM jobs WHERE state IN ('queued', ?) AND (
		(actor_kind = 'user' AND actor_id = CAST(? AS TEXT)) OR
		(actor_kind = 'token' AND actor_id IN (SELECT CAST(id AS TEXT) FROM api_tokens WHERE user_id = ?))) ORDER BY id`, also, user, user)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()
	for _, id := range ids {
		state, err := s.cancelTx(ctx, tx, id, reason)
		if errors.Is(err, ErrNotCancellable) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if state == StateRunning {
			flagged = append(flagged, id)
		} else {
			queued = append(queued, id)
		}
	}
	return flagged, queued, nil
}

// clip cuts s to at most n bytes without splitting a rune.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
