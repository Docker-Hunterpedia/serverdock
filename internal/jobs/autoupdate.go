package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// The system actor's one deploy path (plan 0021 D10, ADR 0024). Every other enqueue
// refuses the system actor (ErrSystemActor); this one is the only code that stores
// actor_kind 'system' on a deploy job, and it can store nothing else: the deploy kind
// is fixed, the actor is fixed, and it never supersedes (an update that would replace
// a person's queued or running work is refused instead).

// KindAutoUpdateDeploy is the deploys.kind of an automatic update.
const KindAutoUpdateDeploy = "auto_update"

// SystemActorBlob is what a system deploy job stores in actor_blob. It is not a job
// blob the invoker can rebuild (ActorFromJob refuses the system kind); the runner
// recognises the row by its columns and by the deploy's kind, and checks both.
const SystemActorBlob = "system"

// ErrServiceBusy is returned by the automatic update's enqueue when the service has any
// queued or running job: automatic updates wait for people's work and never replace it.
var ErrServiceBusy = errors.New("jobs: the service has work queued or running")

// NewAutoUpdateDeploy is an automatic update's deploy to queue.
type NewAutoUpdateDeploy struct {
	ServiceID int64
	Snapshot  json.RawMessage
	Settings  Settings
	// InTx runs in the enqueue's transaction before anything is inserted (the policy
	// guards that must hold at the instant of the insert); an error rolls back.
	InTx func(ctx context.Context, tx *sql.Tx) error
	// After runs in the same transaction once the deploy and its job exist (the policy's
	// marker takes the deploy id here, so a marker never says running without one).
	After func(ctx context.Context, tx *sql.Tx, e Enqueued) error
}

// EnqueueAutoUpdateDeployTx queues the deploy inside the caller's write transaction.
func EnqueueAutoUpdateDeployTx(ctx context.Context, s *Store, tx *sql.Tx, n NewAutoUpdateDeploy) (Enqueued, error) {
	var out Enqueued
	if n.ServiceID <= 0 {
		return out, invalid("service id")
	}
	if len(n.Snapshot) == 0 || len(n.Snapshot) > MaxPayload || !json.Valid(n.Snapshot) {
		return out, invalid("snapshot must be JSON of at most %d bytes", MaxPayload)
	}
	timeoutS, err := TimeoutSeconds(n.Settings)
	if err != nil {
		return out, err
	}
	lock := LockKey(n.ServiceID)
	now := s.now()
	if pending, err := deletePending(ctx, tx, lock); err != nil {
		return out, err
	} else if pending {
		return out, ErrServiceDeleting
	}
	var busy int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE lock_key = ? AND state IN ('queued', 'running')`, lock).Scan(&busy); err != nil {
		return out, err
	}
	if busy > 0 {
		return out, ErrServiceBusy
	}
	if n.InTx != nil {
		if err := n.InTx(ctx, tx); err != nil {
			return out, err
		}
	}
	if err := RefuseLocked(ctx, tx, n.ServiceID, KindAutoUpdateDeploy, false); err != nil {
		return out, err
	}
	if err := pruneFinished(ctx, tx, now); err != nil {
		return out, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, server_name)
		VALUES (?, (SELECT COALESCE(MAX(number), 0) + 1 FROM deploys WHERE service_id = ?), ?, ?, 'queued', 'system', 'system', ?,
		(SELECT p.server_name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?))`,
		n.ServiceID, n.ServiceID, KindAutoUpdateDeploy, string(n.Snapshot), FormatTime(now), n.ServiceID)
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
	}{out.DeployID})
	// insertJob is given the system actor directly: it does not validate it (the public
	// enqueues do, and refuse it).
	out.JobID, err = insertJob(ctx, tx, NewJob{Kind: KindDeploy, LockKey: lock, Payload: payload, MaxAttempts: DeployAttempts, TimeoutS: timeoutS,
		Actor: Actor{Kind: "system", ID: "system", Blob: SystemActorBlob}}, now)
	if err != nil {
		return out, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE deploys SET job_id = ? WHERE id = ?`, out.JobID, out.DeployID); err != nil {
		return out, err
	}
	if n.After != nil {
		err = n.After(ctx, tx, out)
	}
	return out, err
}

// EnqueueAutoUpdateDeploy runs EnqueueAutoUpdateDeployTx in its own write transaction.
func (s *Store) EnqueueAutoUpdateDeploy(ctx context.Context, n NewAutoUpdateDeploy) (Enqueued, error) {
	var out Enqueued
	err := s.st.WriteTx(ctx, func(tx *sql.Tx) error {
		var e error
		out, e = EnqueueAutoUpdateDeployTx(ctx, s, tx, n)
		return e
	})
	if err != nil {
		return Enqueued{}, err
	}
	return out, nil
}

// EnqueueAutoUpdateDeploy queues the deploy and wakes the scheduler.
func (s *Scheduler) EnqueueAutoUpdateDeploy(ctx context.Context, n NewAutoUpdateDeploy) (Enqueued, error) {
	out, err := s.cfg.Store.EnqueueAutoUpdateDeploy(ctx, n)
	if err != nil {
		return out, err
	}
	s.ended(ctx, out.Superseded...)
	s.Notify()
	return out, nil
}
