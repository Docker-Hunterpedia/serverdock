package deploy

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"errors"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0046, "After a restore of an older state". The restored database may be from before a
// move: the app it calls live may run on another server by now, with newer data.

// HoldRestored runs at a start, before the boot pass and the first resync. After a state restore
// it holds every app that has a live version and ends the open moves, in one transaction with
// the mark, so that a stop in between loses nothing. Without the mark it does nothing. A move
// that was going back ends as switched, as after a crash (K11): the old app stays kept. Any other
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
		res, err := tx.ExecContext(ctx, `UPDATE services SET restore_hold = 1 WHERE active_deploy_id IS NOT NULL`)
		if err != nil {
			return err
		}
		held, _ = res.RowsAffected()
		if _, err := tx.ExecContext(ctx, `UPDATE app_moves SET state = 'switched', step = '', reason_code = 'restored',
			reason = 'ServerDock was restored while this app was going back. The newer data may be where it was going: check that before you start the app it came from' WHERE state = 'returning'`); err != nil {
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
