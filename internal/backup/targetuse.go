package backup

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// How the runs use the backup target: whether one is saved, what is left behind by an
// interrupted upload, and which copies are no longer there.

// SettleInterrupted is the start-up follow-up of the backups the boot pass ended
// "interrupted by restart" (deploy.ResolveInterrupted, at or after since): an
// interrupted scheduled backup raises its backup_failed alert, and the incomplete
// multipart upload each one left in the bucket is aborted (its parts would otherwise
// stay stored). It runs once, after an update trial has passed; S3 errors are logged.
func (d *Deps) SettleInterrupted(ctx context.Context, since time.Time) {
	d.settleTests(ctx, since)
	rows, err := d.DB.R.QueryContext(ctx, `SELECT id, COALESCE(service_id, 0), kind, object_key FROM backups
		WHERE state = 'failed' AND error = 'interrupted by restart' AND finished_at >= ?`, since.UTC().Format(timeLayout))
	if err != nil {
		return
	}
	type cut struct {
		id, service int64
		kind, key   string
	}
	var list []cut
	for rows.Next() {
		var c cut
		if rows.Scan(&c.id, &c.service, &c.kind, &c.key) == nil {
			list = append(list, c)
		}
	}
	rows.Close()
	if len(list) == 0 {
		return
	}
	for _, c := range list {
		if c.kind == "scheduled" && d.OnFinished != nil && c.service > 0 {
			d.OnFinished(c.service, true, true, c.id)
		}
	}
	for _, c := range list {
		d.dropUpload(ctx, c.id, c.key)
	}
}

// mayDeleteCut says whether the object of a backup that a restart cut off may go. It may be
// whole (the restart came during the read-back). It stays when the database has no verified
// copy it can reach, and when its row came with a state archive that was put back: the
// install it came from may have finished and verified that very object.
func (d *Deps) mayDeleteCut(ctx context.Context, backup int64) bool {
	var ok bool
	err := d.DB.R.QueryRowContext(ctx, `SELECT b.started_at > COALESCE((SELECT value FROM meta WHERE key = ?), '')
		AND EXISTS (SELECT 1 FROM backups v LEFT JOIN backup_targets t ON t.id = v.target_id
			WHERE v.service_id = b.service_id AND v.state = 'verified' AND t.removed_at IS NULL)
		FROM backups b WHERE b.id = ?`, statebackup.VolumesRestoredKey, backup).Scan(&ok)
	return err == nil && ok
}

// dropUpload removes what an interrupted upload of a backup left at its target.
func (d *Deps) dropUpload(ctx context.Context, backup int64, key string) {
	t, err := d.targetOf(ctx, backup)
	if err != nil {
		return
	}
	s, err := d.openTarget(t)
	if err != nil {
		return
	}
	defer s.Close()
	actx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if n, err := s.AbortIncomplete(actx, key); err != nil {
		d.Log.Warn("the incomplete upload of an interrupted backup could not be aborted", "backup", backup, "err", d.clean(err, t.secret()))
	} else if n > 0 {
		d.Log.Info("the incomplete upload of an interrupted backup was aborted", "backup", backup, "uploads", n)
	}
	if d.mayDeleteCut(ctx, backup) {
		if err := s.DeleteObject(actx, key); err != nil {
			d.Log.Warn("the object of an interrupted backup could not be deleted", "backup", backup, "err", d.clean(err, t.secret()))
		}
	}
}

// sweepPartials removes what the uploads of failed and interrupted backups left at folder
// and SFTP targets (S3 parts are aborted when the upload ends or at the next start). The
// keys are unique, so never another backup's, and the target's marker is checked. A target
// that does not answer is left for the next backup.
func (r *Runner) sweepPartials(ctx context.Context, service int64) {
	d := r.d
	rows, err := d.DB.R.QueryContext(ctx, `SELECT b.object_key, b.target_id FROM backups b JOIN backup_targets t ON t.id = b.target_id
		WHERE b.service_id = ? AND b.state = 'failed' AND t.removed_at IS NULL AND t.kind <> 's3' ORDER BY b.target_id, b.id DESC LIMIT 100`, service)
	if err != nil {
		return
	}
	type left struct {
		key    string
		target int64
	}
	var list []left
	for rows.Next() {
		var l left
		if rows.Scan(&l.key, &l.target) == nil {
			list = append(list, l)
		}
	}
	_ = rows.Close()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var s stream.Target
	var open, broken int64
	defer func() {
		if s != nil {
			s.Close()
		}
	}()
	for _, l := range list {
		if l.target == broken {
			continue
		}
		if l.target != open {
			if s != nil {
				s.Close()
				s = nil
			}
			open = l.target
			t, err := d.targetByID(ctx, l.target)
			if err == nil && (t.Args.SFTP == nil || t.Args.SFTP.Marker != "") {
				s, err = d.openTarget(t)
			}
			if err != nil || s == nil {
				broken, s = l.target, nil
				continue
			}
		}
		if _, err := s.AbortIncomplete(ctx, l.key); err != nil {
			broken = l.target
		}
	}
}

// needTarget refuses a backup of the database while it has nowhere to go.
func (d *Deps) needTarget(ctx context.Context, service int64) error {
	_, err := d.targetFor(ctx, service)
	return err
}

func (r *Runner) deleteObject(ctx context.Context, t target, key string) {
	s, err := r.d.openTarget(t)
	if err != nil {
		return
	}
	defer s.Close()
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := s.DeleteObject(dctx, key); err != nil {
		r.d.Log.Warn("a backup object could not be deleted", "err", r.d.clean(err, t.secret()))
	}
}

// Bounds of the HEAD pass (plan 0026 C).
const (
	maxHeads    = 50
	headTimeout = 10 * time.Second
)

// headPassLimit is the total time of one pass (a variable so a test can shorten it).
var headPassLimit = 60 * time.Second

// MissingNotice is what a restore says about a copy that is no longer in the bucket.
const MissingNotice = "This backup is no longer in the backup target (removed outside ServerDock, or the target changed)."

// ensurePlaced sets up the folder of an SFTP target at its first use. Once that is done the
// folder's marker is required and never written again.
func (d *Deps) ensurePlaced(ctx context.Context, t *target) error {
	return d.place(ctx, t, false)
}

func (d *Deps) place(ctx context.Context, t *target, again bool) error {
	if t.Args.SFTP == nil || t.Args.SFTP.Marker != "" {
		return nil
	}
	// A request that is given up does not stop the marker half way; the SFTP side has its own
	// bound.
	marker, err := targets.MarkSFTP(context.WithoutCancel(ctx), *t.Args.SFTP, d.S3Dial(t.Args.SFTP.AllowPrivate))
	if err != nil {
		return err
	}
	// Stored only for the settings that were read: the folder may have been changed while
	// it was marked, and the new one needs its own marker.
	res, err := d.DB.W.ExecContext(ctx, `UPDATE backup_targets SET marker = ?, settings_json = json_set(settings_json, '$.marked', json('true'))
		WHERE id = ? AND settings_json = ? AND host_key = ?`, marker, t.ID, t.setJSON, t.hostKey)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		t.Args.SFTP.Marker = marker
		return nil
	}
	if again {
		return errors.New("the target was changed while its folder was set up: try again")
	}
	fresh, err := d.targetByID(ctx, t.ID)
	if err != nil {
		return err
	}
	*t = fresh
	return d.place(ctx, t, true)
}

// openTarget opens a target as a place backups are kept.
func (d *Deps) openTarget(t target) (stream.Target, error) {
	return targets.Open(t.Args, targets.Env{Dial: d.S3Dial, CheckDir: d.Dirs.Check})
}

// lastSize is the stored size of a database's newest verified copy, the estimate for the
// next one; 0 without one.
func (d *Deps) lastSize(ctx context.Context, service int64) int64 {
	var n int64
	_ = d.DB.R.QueryRowContext(ctx, `SELECT stored_bytes FROM backups WHERE service_id = ? AND state = 'verified' ORDER BY id DESC LIMIT 1`, service).Scan(&n)
	return max(n, 0)
}

// checkRoom refuses a backup to a folder that has no room for one the size of the last.
func (d *Deps) checkRoom(ctx context.Context, t target, service int64) error {
	if t.Args.Local == nil {
		return nil
	}
	free, err := targets.FreeBytes(ctx, t.Args.Local.Dir)
	if err == nil && free < uint64(d.lastSize(ctx, service))+policy.MinFreeBytes {
		return fmt.Errorf("the disk of %q has too little free space for one more copy", t.Name)
	}
	return nil
}

// markMissing sets state = 'deleted' and missing_at in one write, only for a verified row.
func (r *Runner) markMissing(ctx context.Context, id int64) {
	if _, err := r.d.DB.W.ExecContext(ctx, `UPDATE backups SET state = 'deleted', missing_at = ? WHERE id = ? AND state = 'verified'`, r.d.Now().UTC().Format(timeLayout), id); err != nil {
		r.d.Log.Warn("a missing backup copy could not be marked", "backup", id, "err", err.Error())
	}
}

// checkMissing HEADs the verified copies of a database (newest first, at most 50, 10 s
// each, 60 s in all) and marks one that answers 404 as gone: state = 'deleted' and
// missing_at in one write, so retention never counts it as a verified copy again.
//
// Safeguards: the backup that was just made (newID) must be the first row and must answer
// 200, or nothing is marked (a bucket or proxy that answers 404 to everything proves
// nothing); only copies taken since the target was last saved are asked (a deliberate
// change of bucket does not mark the old copies); it stops at the first answer that is not
// a 404 (a network problem or a 403 never marks anything); a copy a running restore uses
// is skipped. It runs after a successful backup and before prune.
func (r *Runner) checkMissing(ctx context.Context, service, newID int64) {
	d := r.d
	ctx, cancelAll := context.WithTimeout(ctx, headPassLimit)
	defer cancelAll()
	t, err := d.targetOf(ctx, newID)
	if err != nil {
		return
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT id, object_key FROM backups WHERE service_id = ? AND state = 'verified' AND target_id = ? AND started_at >= ?
		AND id NOT IN (SELECT backup_id FROM restores WHERE state = 'running') ORDER BY id DESC LIMIT ?`, service, t.ID, t.PlaceSince, maxHeads)
	if err != nil {
		return
	}
	type copyRow struct {
		id  int64
		key string
	}
	var list []copyRow
	for rows.Next() {
		var c copyRow
		if rows.Scan(&c.id, &c.key) == nil {
			list = append(list, c)
		}
	}
	rows.Close()
	if len(list) == 0 || list[0].id != newID {
		return
	}
	s, err := d.openTarget(t)
	if err != nil {
		return
	}
	defer s.Close()
	for i, c := range list {
		hctx, cancel := context.WithTimeout(ctx, headTimeout)
		found, err := s.HeadObject(hctx, c.key)
		cancel()
		if err != nil {
			d.Log.Warn("a backup copy could not be checked in the bucket; the check stops here", "backup", c.id, "err", d.clean(err, t.secret()))
			return
		}
		if i == 0 && !found {
			d.Log.Warn("the backup just made was not found in the bucket; no copy is marked missing", "backup", c.id)
			return
		}
		if !found {
			r.markMissing(ctx, c.id)
		}
	}
}

// sinceTarget reports whether a backup was taken since its target's place was set.
func (r *Runner) sinceTarget(ctx context.Context, id int64) bool {
	var ok bool
	err := r.d.DB.R.QueryRowContext(ctx, `SELECT b.started_at >= t.place_since FROM backups b JOIN backup_targets t ON t.id = b.target_id WHERE b.id = ?`, id).Scan(&ok)
	return err == nil && ok
}

// copyGone asks whether one verified copy is gone from its target. Any other outcome, a
// target that cannot be opened included, is "not known to be gone".
func (r *Runner) copyGone(ctx context.Context, backup int64, key string) bool {
	d := r.d
	t, err := d.targetOf(ctx, backup)
	if err != nil {
		return false
	}
	s, err := d.openTarget(t)
	if err != nil {
		return false
	}
	defer s.Close()
	hctx, cancel := context.WithTimeout(ctx, headTimeout)
	defer cancel()
	found, err := s.HeadObject(hctx, key)
	return err == nil && !found
}
