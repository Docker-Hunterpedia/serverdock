package deploy

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// A move that was queued behind other work, or a way back, may start just after ServerDock
// did and before the agents are back. It waits for the servers it needs, as long as a deploy
// waits for a server's first sync, and says so. A server that does not come is then refused
// by the run itself, with its own words.

// awaitMoveServers waits before the first step of the move or way back that job runs.
func (r *Runner) awaitMoveServers(ctx context.Context, job int64) {
	var move int64
	var from, to string
	var leaveTo bool
	err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT id, COALESCE(from_server, ''), COALESCE(to_server, ''),
			state = 'returning' AND EXISTS (SELECT 1 FROM json_each(choices_json, '$.back') WHERE value = 'server_away')
		FROM app_moves WHERE job_id = ? AND state IN ('preparing', 'returning')`, job).Scan(&move, &from, &to, &leaveTo)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			r.cfg.Log.Warn("could not look for the servers of a move", "job", job, "err", err.Error())
		}
		return
	}
	if leaveTo {
		to = "" // asked for a short while only, when it is stopped
	}
	bounded, cancel := context.WithTimeout(ctx, r.serverWait())
	defer cancel()
	for _, server := range []string{from, to} {
		r.awaitServer(bounded, move, server)
	}
}

func (r *Runner) serverWait() time.Duration {
	if r.cfg.ServerWait > 0 {
		return r.cfg.ServerWait
	}
	return DefaultSyncWait
}

// awaitServer waits, until ctx ends, while server ("": this one) is not connected or still
// being checked. The move's row says which one it waits for.
func (r *Runner) awaitServer(ctx context.Context, move int64, server string) {
	if server == "" || r.cfg.Servers == nil {
		return
	}
	step := func(s string) {
		if err := r.cfg.DB.WriteTx(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE app_moves SET step = ? WHERE id = ?`, s, move)
			return err
		}); err != nil {
			r.cfg.Log.Warn("the step of a move was not recorded", "move", move, "err", err.Error())
		}
	}
	waited := false
	defer func() {
		if waited {
			step("")
		}
	}()
	for {
		b, err := r.cfg.Servers.ForJob(ctx, server)
		if err == nil {
			b.Lease.Release()
			return
		}
		// Anything else does not get better by waiting.
		if !errors.Is(err, ErrServerOffline) && !errors.Is(err, ErrServerDisconnected) && !errors.Is(err, ErrServerSyncing) && !errors.Is(err, ErrServerUpgrading) {
			return
		}
		if !waited {
			waited = true
			step("Waiting for " + server)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(min(time.Second, r.serverWait()/20)):
		}
	}
}
