package main

import (
	"context"
	"database/sql"
	"time"
)

// What plan 0047 keeps for how long.
const (
	terminalKeep  = 90 * 24 * time.Hour
	terminalRows  = 1000
	deviceErrored = 60 * 24 * time.Hour
)

// pruneAccess is part of the daily run: old terminal rows, and the subscriptions that have
// had nothing but errors for 60 days.
func (m *maintenance) pruneAccess(ctx context.Context) {
	now := m.now()
	err := m.st.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, q := range []struct {
			query string
			arg   int64
		}{
			{`DELETE FROM terminal_sessions WHERE state = 'ended' AND ended_at < ?`, now.Add(-terminalKeep).Unix()},
			{`DELETE FROM terminal_sessions WHERE state = 'ended' AND id NOT IN (SELECT id FROM terminal_sessions ORDER BY id DESC LIMIT ?)`, terminalRows},
			{`DELETE FROM push_subscriptions WHERE last_error IS NOT NULL AND coalesce(last_ok_at, created_at) < ?`, now.Add(-deviceErrored).Unix()},
		} {
			if _, err := tx.ExecContext(ctx, q.query, q.arg); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		m.log.Warn("old terminal records and dead subscriptions could not be pruned", "err", err.Error())
	}
}
