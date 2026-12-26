package deploy

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"errors"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0046, "After a restore of an older state". The restored database may be from before a
// move: the app it calls live may run on another server by now, with newer data.

// HoldRestored runs at a start, before the boot pass and the first resync. After a state restore
// it holds every app that has a live version (a static site has no container to be seen, and cannot move)
// and ends the open moves, in one transaction with
// the mark, so that a stop in between loses nothing. Without the mark it does nothing. A move
// that was going back ends as switched, as after a crash (K11): the old app stays kept, and the row
// says where the newer data may be. Any other
// open one ends as failed with the reason code "restored", and its new app is NOT deleted: it
// may hold the only current data. held is how many apps were held.
func HoldRestored(ctx context.Context, db *store.Store, now time.Time) (held int64, err error) {
	err = db.WriteTx(ctx, func(tx *sql.Tx) error {
		var at string
		err := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, statebackup.RestoredAtKey).Scan(&at)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		// Volumes are named after service ids, and apps made after the archive may have left
		// theirs on a server: the restored counter starts far above any of them. The step is
		// random, so that restoring the same archive twice does not give the same ids out
		// twice, also one made after an earlier restore. At most 2^32 a restore: far from the
		// limit of an id and of what JavaScript holds.
		var random [4]byte
		_, _ = rand.Read(random[:]) // never fails
		step := 1_000_000 + int64(binary.BigEndian.Uint32(random[:]))
		if _, err := tx.ExecContext(ctx, `UPDATE sqlite_sequence SET seq = max(seq + ?, ?) WHERE name = 'services'`, step, now.Unix()); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE services SET restore_hold = 1 WHERE active_deploy_id IS NOT NULL AND static_json IS NULL`)
		if err != nil {
			return err
		}
		held, _ = res.RowsAffected()
		// The restored state may call an authority active that was replaced since (plan 0046 G).
		if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) SELECT ?, id FROM internal_ca WHERE state = 'active'
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, domainstore.CAUnconfirmedKey); err != nil {
			return err
		}
		// And a server it knows as enrolled may have been removed or replaced since: each one
		// that ever got a certificate waits for its own confirmation too. An empty time of the
		// last signing counts as before any enrollment (HeldServers).
		if _, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key GLOB 'internal_ca_confirmed:*'`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE meta SET value = '' WHERE key GLOB 'internal_ca_signed:*'`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE app_moves SET state = 'switched', step = '', reason_code = 'restored',
			reason = 'ServerDock was restored while this app was going back to ' || coalesce(from_server, 'this server') ||
				'. The newer data may be there: check it before you start this one.' WHERE state = 'returning'`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE app_moves SET state = 'failed', reason_code = 'restored',
			reason = 'ServerDock was restored while this move was under way', finished_at = ? WHERE state IN ('preparing', 'running')`, jobs.FormatTime(now)); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, statebackup.RestoredAtKey)
		return err
	})
	return held, err
}

// endRestoreHold ends the hold of an app whose live version was seen running, or that a person
// confirmed.
func endRestoreHold(ctx context.Context, q interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, service int64) error {
	_, err := q.ExecContext(ctx, `UPDATE services SET restore_hold = 0 WHERE id = ? AND restore_hold = 1`, service)
	return err
}
