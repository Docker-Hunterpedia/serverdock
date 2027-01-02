package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// A data deploy (plan 0042) switches the data a service runs on: a switch, an upgrade or an
// undo. It neither replaces a waiting deploy nor is replaced by one: each refuses the other.

// DataDeployTimeoutS is its limit, like a restore's: the convert stage dumps and loads a
// whole database.
const DataDeployTimeoutS = 13 * 3600

// ErrDataSwitching is returned when work is queued for a service whose data deploy is queued
// or running: a snapshot frozen now would name the data from before the switch.
var ErrDataSwitching = errors.New("jobs: the service's data is being switched; try again when that deploy has ended")

func dataDeployPending(ctx context.Context, tx *sql.Tx, lock string) (bool, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE lock_key = ? AND kind = 'data_deploy' AND state IN ('queued', 'running')`, lock).Scan(&n)
	return n > 0, err
}

// refusePending refuses new work of kind for a service that is being deleted or, for the work
// that would run on or change the data, being switched.
func refusePending(ctx context.Context, tx *sql.Tx, kind, lock string) error {
	if kind == KindServiceDelete {
		return nil
	}
	if pending, err := deletePending(ctx, tx, lock); err != nil {
		return err
	} else if pending {
		return ErrServiceDeleting
	}
	switch kind {
	case KindDeploy, KindRestart, KindBuild, KindRestore, KindVolumeRestore, KindServiceStart, KindDatabaseLoad, KindVolumeLoad:
		// A backup may wait for the lock: it reads the live state when it runs.
		if pending, err := dataDeployPending(ctx, tx, lock); err != nil {
			return err
		} else if pending {
			return ErrDataSwitching
		}
	}
	return nil
}

// RefuseSwitching is ErrDataSwitching while the service's data is being switched: for a change
// of the volumes a switch is about to record.
func RefuseSwitching(ctx context.Context, tx *sql.Tx, service int64) error {
	if pending, err := dataDeployPending(ctx, tx, LockKey(service)); err != nil || !pending {
		return err
	}
	return ErrDataSwitching
}

// NewDataDeploy is a data deploy to queue. Snapshot carries the switch and runs stop-first.
type NewDataDeploy struct {
	ServiceID int64
	Snapshot  json.RawMessage
	Actor     Actor
	Confirm   string
	// InTx, if set, runs inside the enqueue's write transaction before anything is inserted.
	InTx func(ctx context.Context, tx *sql.Tx) error
	// Bind, if set, runs in the same transaction after the job exists: a move records which
	// job is its own (plan 0046), so that no moment has the job without the record.
	Bind func(ctx context.Context, tx *sql.Tx, q Enqueued) error
	// AfterBuild is the running build job of the same service that queues this deploy as it
	// ends (plan 0046): it does not make the service busy, so the lock has no gap.
	AfterBuild int64
}

// EnqueueDataDeployTx is EnqueueDataDeploy in the caller's write transaction: what follows a
// move's build is queued with the build's end (plan 0046).
func (s *Store) EnqueueDataDeployTx(ctx context.Context, tx *sql.Tx, n NewDataDeploy) (Enqueued, error) {
	var out Enqueued
	if err := n.check(); err != nil {
		return out, err
	}
	lock, now := LockKey(n.ServiceID), s.now()
	err := func() error {
		if pending, err := deletePending(ctx, tx, lock); err != nil {
			return err
		} else if pending {
			return ErrServiceDeleting
		}
		// Plan 0052: a switch, an upgrade and a move need the service running.
		if err := RefuseStopped(ctx, tx, n.ServiceID); err != nil {
			return err
		}
		var busy int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE lock_key = ? AND state IN ('queued', 'running')
			AND kind IN ('deploy', 'restart', 'build', 'restore', 'volume_restore', 'data_deploy', 'database_load', 'volume_load')
			AND NOT (id = ? AND kind = 'build' AND state = 'running')`, lock, n.AfterBuild).Scan(&busy); err != nil {
			return err
		}
		if busy > 0 {
			return ErrServiceBusy
		}
		// A switch of data can bring back old users with old passwords (plan 0043): not
		// while the database can be reached from outside.
		var outside bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM port_forwards WHERE service_id = ? AND mode <> 'plain')`, n.ServiceID).Scan(&outside); err != nil {
			return err
		}
		if outside {
			return actions.Conflict("database access from outside is open for this database: close the access first; the other data may let old users with old passwords in")
		}
		if n.InTx != nil {
			if err := n.InTx(ctx, tx); err != nil {
				return err
			}
		}
		if err := RefuseLocked(ctx, tx, n.ServiceID, KindDataDeploy, false); err != nil {
			return err
		}
		if err := pruneFinished(ctx, tx, now); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO deploys(service_id, number, kind, source_deploy_id, snapshot_json, status, actor_kind, actor_id, created_at, server_name)
			VALUES (?, (SELECT COALESCE(MAX(number), 0) + 1 FROM deploys WHERE service_id = ?), 'redeploy', (SELECT active_deploy_id FROM services WHERE id = ?), ?, 'queued', ?, ?, ?,
			(SELECT p.server_name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?))`,
			n.ServiceID, n.ServiceID, n.ServiceID, string(n.Snapshot), n.Actor.Kind, n.Actor.ID, FormatTime(now), n.ServiceID)
		if err != nil {
			return err
		}
		if out.DeployID, err = res.LastInsertId(); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT number FROM deploys WHERE id = ?`, out.DeployID).Scan(&out.Number); err != nil {
			return err
		}
		payload, _ := json.Marshal(struct {
			Deploy int64 `json:"deploy"`
		}{out.DeployID})
		// One attempt: a switch that failed is started again by a person.
		out.JobID, err = insertJob(ctx, tx, NewJob{Kind: KindDataDeploy, LockKey: lock, Actor: n.Actor, Confirm: n.Confirm, Payload: payload,
			MaxAttempts: 1, TimeoutS: DataDeployTimeoutS}, now)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE deploys SET job_id = ? WHERE id = ?`, out.JobID, out.DeployID)
		if err != nil || n.Bind == nil {
			return err
		}
		return n.Bind(ctx, tx, out)
	}()
	return out, err
}

func (n NewDataDeploy) check() error {
	if n.ServiceID <= 0 {
		return invalid("service id")
	}
	var snap struct {
		Strategy string          `json:"strategy"`
		Switch   json.RawMessage `json:"switch"`
		Move     int64           `json:"move"`
	}
	if len(n.Snapshot) == 0 || len(n.Snapshot) > MaxPayload || json.Unmarshal(n.Snapshot, &snap) != nil {
		return invalid("snapshot must be JSON of at most %d bytes", MaxPayload)
	}
	// A move (plan 0046) switches no data of this app: the old app is another one.
	if snap.Move == 0 && (len(snap.Switch) == 0 || snap.Strategy != StrategyStopFirst) {
		return invalid("a data deploy switches data and stops the old version first")
	}
	if err := n.Actor.validate(); err != nil {
		return err
	}
	return nil
}

// EnqueueDataDeploy queues the deploy row and its data_deploy job in one transaction. It is
// refused with ErrServiceBusy while a deploy, restart, build, restore or another data deploy of
// the service is queued or running.
func (s *Store) EnqueueDataDeploy(ctx context.Context, n NewDataDeploy) (Enqueued, error) {
	var out Enqueued
	err := s.st.WriteTx(ctx, func(tx *sql.Tx) (err error) {
		out, err = s.EnqueueDataDeployTx(ctx, tx, n)
		return err
	})
	if err != nil {
		return Enqueued{}, err
	}
	return out, nil
}

// EnqueueDataDeployTx is the store's, in the caller's transaction; the caller calls Notify
// after its commit.
func (s *Scheduler) EnqueueDataDeployTx(ctx context.Context, tx *sql.Tx, n NewDataDeploy) (Enqueued, error) {
	return s.cfg.Store.EnqueueDataDeployTx(ctx, tx, n)
}

// EnqueueDataDeploy queues a data deploy and wakes the scheduler.
func (s *Scheduler) EnqueueDataDeploy(ctx context.Context, n NewDataDeploy) (Enqueued, error) {
	out, err := s.cfg.Store.EnqueueDataDeploy(ctx, n)
	if err == nil {
		s.Notify()
	}
	return out, err
}
