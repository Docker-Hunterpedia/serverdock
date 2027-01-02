package backup

import (
	"context"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// Retention: which old copies are deleted after a successful backup.

// Retention.
const (
	DefaultKeep    = 7
	PreRestoreKeep = 7 * 24 * time.Hour
)

// prune applies retention after a successful backup (plan 0008 D18): the newest
// `keep` verified scheduled or manual backups stay; pre-restore and pre-update backups
// stay 7 days (pre-restore ones also while the database is flagged restore_interrupted), except the newest pre-update backup of the database, which always stays
// (plan 0021 D6). Beside a database a load left incomplete, only copies taken after it are
// pruned.
// A pre-upgrade backup does not count in keep; the newest one of the database stays while the
// volume of the upgrade (or of its undo) is still kept (plan 0042).
// An object that cannot be deleted keeps its row as it is, to be tried next time.
func (r *Runner) prune(ctx context.Context, service int64) {
	d := r.d
	info, err := databases.Lookup(ctx, d.DB.R, service)
	if err != nil {
		return
	}
	// While a load left the database incomplete, the copies taken before it ended are the way
	// back and all stay: whatever was taken later holds the half database, so it pushes out
	// none of them and only the later ones are pruned. No job runs on the database during a
	// load but its own backup. (The pre_restore copies stay with the mark, below.)
	var before string
	if err := d.DB.R.QueryRowContext(ctx, `SELECT COALESCE(max(COALESCE(l.finished_at, '9')), '') FROM services s
		JOIN loads l ON l.service_id = s.id AND l.state = 'incomplete' WHERE s.id = ? AND s.needs_attention = ?`,
		service, deploy.AttentionRestoreInterrupted).Scan(&before); err != nil {
		return
	}
	cutoff := d.Now().Add(-PreRestoreKeep).UTC().Format(timeLayout)
	// `keep` counts for each target by itself, and copies at a removed target count for
	// nothing: copies that cannot be reached never push out copies that can. The backups of API
	// tokens are counted by themselves, so that they never push out the others.
	const reachable = `service_id = ? AND state = 'verified' AND (target_id IS NULL OR target_id NOT IN (SELECT id FROM backup_targets WHERE removed_at IS NOT NULL))`
	rows, err := d.DB.R.QueryContext(ctx, `SELECT id, object_key FROM backups WHERE `+reachable+` AND (
		(kind IN ('scheduled', 'manual', 'token') AND id NOT IN (SELECT id FROM (SELECT id, row_number() OVER (PARTITION BY target_id, kind = 'token' ORDER BY id DESC) AS n
			FROM backups WHERE `+reachable+` AND kind IN ('scheduled', 'manual', 'token')) WHERE n <= ?))
		OR (kind = 'pre_restore' AND started_at < ? AND NOT EXISTS (SELECT 1 FROM services WHERE id = ? AND needs_attention = ?))
		OR (kind = 'pre_update' AND started_at < ? AND id NOT IN (SELECT max(id) FROM backups WHERE `+reachable+` AND kind = 'pre_update' GROUP BY target_id))
		OR (kind = 'pre_upgrade' AND started_at < ? AND NOT (id IN (SELECT max(id) FROM backups WHERE `+reachable+` AND kind = 'pre_upgrade')
			AND EXISTS (SELECT 1 FROM spare_volumes WHERE service_id = ? AND reason IN ('upgrade', 'undo')))))
		AND started_at > ?
		AND id NOT IN (SELECT backup_id FROM restores WHERE state = 'running')
		AND id NOT IN (SELECT backup_id FROM restore_tests WHERE state = 'running' AND backup_id IS NOT NULL)`, service, service, info.Keep, cutoff, service, deploy.AttentionRestoreInterrupted, cutoff, service, cutoff, service, service, before)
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
	open := map[int64]stream.Target{}
	defer func() {
		for _, s := range open {
			s.Close()
		}
	}()
	for _, o := range list {
		// Each copy is deleted where it was put; a removed target's stay.
		t, err := d.targetOf(ctx, o.id)
		if err != nil {
			continue
		}
		s := open[t.ID]
		if s == nil {
			if s, err = d.openTarget(t); err != nil {
				continue
			}
			open[t.ID] = s
		}
		dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err = s.DeleteObject(dctx, o.key)
		cancel()
		if err != nil {
			d.Log.Warn("an old backup could not be deleted; retention tries again after the next backup", "backup", o.id, "err", d.clean(err, t.secret()))
			continue
		}
		_, _ = d.DB.W.ExecContext(ctx, `UPDATE backups SET state = 'deleted' WHERE id = ?`, o.id)
	}
}
