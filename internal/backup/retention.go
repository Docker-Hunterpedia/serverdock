package backup

import (
	"context"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
)

// Retention: which old copies are deleted after a successful backup.

// Retention.
const (
	DefaultKeep    = 7
	PreRestoreKeep = 7 * 24 * time.Hour
)

// prune applies retention after a successful backup (plan 0008 D18): the newest
// `keep` verified scheduled or manual backups stay; pre-restore and pre-update backups
// stay 7 days, except the newest pre-update backup of the database, which always stays
// (plan 0021 D6).
// A pre-upgrade backup does not count in keep; the newest one of the database stays while the
// volume of the upgrade (or of its undo) is still kept (plan 0042).
// An object that cannot be deleted keeps its row as it is, to be tried next time.
func (r *Runner) prune(ctx context.Context, service int64) {
	d := r.d
	info, err := databases.Lookup(ctx, d.DB.R, service)
	if err != nil {
		return
	}
	cutoff := d.Now().Add(-PreRestoreKeep).UTC().Format(timeLayout)
	rows, err := d.DB.R.QueryContext(ctx, `SELECT id, object_key FROM backups WHERE service_id = ? AND state = 'verified' AND (
		(kind IN ('scheduled', 'manual') AND id NOT IN (SELECT id FROM backups WHERE service_id = ? AND state = 'verified' AND kind IN ('scheduled', 'manual') ORDER BY id DESC LIMIT ?))
		OR (kind = 'pre_restore' AND started_at < ?)
		OR (kind = 'pre_update' AND started_at < ? AND id NOT IN (SELECT max(id) FROM backups WHERE service_id = ? AND state = 'verified' AND kind = 'pre_update'))
		OR (kind = 'pre_upgrade' AND started_at < ? AND NOT (id IN (SELECT max(id) FROM backups WHERE service_id = ? AND state = 'verified' AND kind = 'pre_upgrade')
			AND EXISTS (SELECT 1 FROM spare_volumes WHERE service_id = ? AND reason IN ('upgrade', 'undo')))))
		AND id NOT IN (SELECT backup_id FROM restores WHERE state = 'running')
		AND id NOT IN (SELECT backup_id FROM restore_tests WHERE state = 'running' AND backup_id IS NOT NULL)`, service, service, info.Keep, cutoff, cutoff, service, cutoff, service, service)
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
	if len(list) == 0 || d.S3Dial == nil {
		return
	}
	t, ok, err := d.loadTarget(ctx)
	if err != nil || !ok {
		return
	}
	s, err := d.openTarget(t)
	if err != nil {
		return
	}
	defer s.Close()
	for _, o := range list {
		dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := s.DeleteObject(dctx, o.key)
		cancel()
		if err != nil {
			d.Log.Warn("an old backup could not be deleted; retention tries again after the next backup", "backup", o.id, "err", d.clean(err, t.SecretKey))
			continue
		}
		_, _ = d.DB.W.ExecContext(ctx, `UPDATE backups SET state = 'deleted' WHERE id = ?`, o.id)
	}
}
