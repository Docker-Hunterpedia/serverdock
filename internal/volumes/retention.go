package volumes

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Retention counts per service and volume, across switches.

func (d *Deps) deleteObject(ctx context.Context, key string) bool {
	place, ok, err := d.Open(ctx, func(int) {})
	if err != nil || !ok {
		return false
	}
	defer place.Close()
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := place.DeleteObject(dctx, key); err != nil {
		d.Log.Warn("a volume copy could not be deleted; retention tries again after the next one", "err", place.Scrub(err))
		return false
	}
	return true
}

// prune keeps the newest keep verified copies and, beside them, the newest verified copy with
// Stop. Nothing is deleted while the newest copy carries a warning: compared with the one
// before only, the second small copy would look normal and remove the last full one.
func (d *Deps) prune(ctx context.Context, service int64, volume string, keep int) {
	var warning sql.NullString
	err := d.DB.R.QueryRowContext(ctx, `SELECT warning FROM volume_backups WHERE service_id = ? AND volume = ? AND state = 'verified' ORDER BY id DESC LIMIT 1`, service, volume).Scan(&warning)
	if err != nil || warning.Valid {
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			d.Log.Warn("retention of a volume could not be read", "err", err.Error())
		}
		return
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT id, object_key FROM volume_backups WHERE service_id = ?1 AND volume = ?2 AND state = 'verified'
		AND id NOT IN (SELECT id FROM volume_backups WHERE service_id = ?1 AND volume = ?2 AND state = 'verified' ORDER BY id DESC LIMIT ?3)
		AND id NOT IN (SELECT id FROM volume_backups WHERE service_id = ?1 AND volume = ?2 AND state = 'verified' AND mode = 'stop' ORDER BY id DESC LIMIT 1)
		AND id NOT IN (SELECT volume_backup_id FROM spare_volumes WHERE state = 'filling' AND volume_backup_id IS NOT NULL)`, service, volume, keep)
	if err != nil {
		return
	}
	type old struct {
		id  int64
		key string
	}
	var list []old
	for rows.Next() {
		var o old
		if rows.Scan(&o.id, &o.key) == nil {
			list = append(list, o)
		}
	}
	rows.Close()
	for _, o := range list {
		if d.deleteObject(ctx, o.key) {
			_, _ = d.DB.W.ExecContext(ctx, `UPDATE volume_backups SET state = 'deleted' WHERE id = ?`, o.id)
		}
	}
}
