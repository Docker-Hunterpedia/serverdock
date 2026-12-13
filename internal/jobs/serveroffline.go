package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// ServerOfflinePayload is the payload of a server_offline_check job (plan 0031 D6).
type ServerOfflinePayload struct {
	Server string `json:"server"`
}

// EnqueueServerOfflineCheck queues the check for server to run delay after now. At most one
// row is queued per server: a flapping agent costs one row, and a row already queued keeps its
// (earlier) time. The scheduler is woken so its one timer is armed for it.
func (s *Scheduler) EnqueueServerOfflineCheck(ctx context.Context, server string, delay time.Duration) (id int64, inserted bool, err error) {
	if server == "" || len(server) > 64 || delay < 0 || delay > time.Hour {
		return 0, false, invalid("the server offline check needs a server and a delay up to an hour")
	}
	st := s.cfg.Store
	now := st.now()
	runAfter := now.Add(delay)
	err = st.st.WriteTx(ctx, func(tx *sql.Tx) error {
		qerr := tx.QueryRowContext(ctx, `SELECT id FROM jobs WHERE kind = ? AND state = 'queued' AND lower(json_extract(payload_json, '$.server')) = lower(?) ORDER BY id LIMIT 1`,
			KindServerOffline, server).Scan(&id)
		switch {
		case qerr == nil:
			return nil // one per server is queued already
		case !errors.Is(qerr, sql.ErrNoRows):
			return qerr
		}
		if err := pruneFinished(ctx, tx, now); err != nil {
			return err
		}
		raw, _ := json.Marshal(ServerOfflinePayload{Server: server})
		res, e := tx.ExecContext(ctx, `INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, attempt, max_attempts,
			run_after, timeout_s, created_at) VALUES (?, ?, 'queued', ?, ?, ?, ?, ?, 1, 1, ?, ?, ?)`,
			KindServerOffline, ServerOfflineLockKey, systemActor, systemActor, systemActor, FormatTime(now), string(raw), FormatTime(runAfter), systemTimeout(KindServerOffline), FormatTime(now))
		if e != nil {
			return e
		}
		id, e = res.LastInsertId()
		inserted = e == nil
		return e
	})
	if err == nil && inserted {
		s.Notify()
	}
	return id, inserted, err
}

// DecodeServerOffline reads a server_offline_check job's payload.
func DecodeServerOffline(j Job) (ServerOfflinePayload, error) {
	var p ServerOfflinePayload
	if err := json.Unmarshal(j.Payload, &p); err != nil || p.Server == "" {
		return ServerOfflinePayload{}, errors.New("jobs: bad server_offline_check payload")
	}
	return p, nil
}
