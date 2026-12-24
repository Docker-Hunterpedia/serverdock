package volumes

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Retention counts per service and volume, across switches.

func (d *Deps) deleteObject(ctx context.Context, key string, target int64) bool {
	place, err := d.Open(ctx, target, 0, func(int) {})
	if err != nil {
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
// Stop, both for each target by itself and for the copies of API tokens by themselves, so that a
// token's copies never push out the others; copies at a removed target count for nothing, so that
// copies that cannot be reached never push out copies that can. While the newest copy that no token asked for carries a warning, only
// surplus token copies are deleted: compared with the one before only, the second small copy would
// look normal and remove the last full one. A token's copies are not asked: each would carry the
// warning again, and they would pile up.
func (d *Deps) prune(ctx context.Context, service int64, volume string, keep int) {
	var warning sql.NullString
	err := d.DB.R.QueryRowContext(ctx, `SELECT warning FROM volume_backups WHERE service_id = ? AND volume = ? AND state = 'verified' AND kind <> 'token' ORDER BY id DESC LIMIT 1`, service, volume).Scan(&warning)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		d.Log.Warn("retention of a volume could not be read", "err", err.Error())
		return
	}
	const reachable = `service_id = ?1 AND volume = ?2 AND state = 'verified' AND (target_id IS NULL OR target_id NOT IN (SELECT id FROM backup_targets WHERE removed_at IS NOT NULL))`
	rows, err := d.DB.R.QueryContext(ctx, `SELECT id, object_key, COALESCE(target_id, 0) FROM volume_backups WHERE `+reachable+`
		AND (?5 = 0 OR kind = 'token')
		AND id NOT IN (SELECT id FROM (SELECT id, row_number() OVER (PARTITION BY target_id, kind = 'token' ORDER BY id DESC) AS n FROM volume_backups WHERE `+reachable+`) WHERE n <= ?3)
		AND id NOT IN (SELECT max(id) FROM volume_backups WHERE `+reachable+` AND mode = 'stop' GROUP BY target_id, kind = 'token')
		AND id NOT IN (SELECT volume_backup_id FROM spare_volumes WHERE state = 'filling' AND volume_backup_id IS NOT NULL)
		AND id NOT IN (SELECT json_extract(payload_json, '$.backup') FROM jobs WHERE kind = ?4 AND state IN ('queued', 'running') AND json_extract(payload_json, '$.backup') IS NOT NULL)`,
		service, volume, keep, jobs.KindVolumeRestore, warning.Valid)
	if err != nil {
		return
	}
	type old struct {
		id     int64
		key    string
		target int64
	}
	var list []old
	for rows.Next() {
		var o old
		if rows.Scan(&o.id, &o.key, &o.target) == nil {
			list = append(list, o)
		}
	}
	rows.Close()
	for _, o := range list {
		if d.deleteObject(ctx, o.key, o.target) {
			_, _ = d.DB.W.ExecContext(ctx, `UPDATE volume_backups SET state = 'deleted' WHERE id = ?`, o.id)
		}
	}
}
