package backup

import (
	"context"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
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
			d.OnFinished(c.service, true, true)
		}
	}
	if d.S3Dial == nil {
		return
	}
	t, ok, err := d.loadTarget(ctx)
	if err != nil || !ok {
		return
	}
	s, err := stream.NewS3(stream.S3Config{Endpoint: t.Endpoint, Region: t.Region, Bucket: t.Bucket, AccessKey: t.AccessKey, SecretKey: t.SecretKey, PathStyle: t.PathStyle, AllowHTTP: t.AllowHTTP}, d.S3Dial(t.AllowPrivate))
	if err != nil {
		return
	}
	defer s.Close()
	for _, c := range list {
		actx, cancel := context.WithTimeout(ctx, 30*time.Second)
		n, err := s.AbortIncomplete(actx, c.key)
		cancel()
		if err != nil {
			d.Log.Warn("the incomplete upload of an interrupted backup could not be aborted; a bucket lifecycle rule removes it", "backup", c.id, "err", d.clean(err, t.SecretKey))
		} else if n > 0 {
			d.Log.Info("the incomplete upload of an interrupted backup was aborted", "backup", c.id, "uploads", n)
		}
	}
}

func (d *Deps) needTarget(ctx context.Context) error {
	var n int
	if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM backup_target`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return actions.Conflict("no S3 target is saved: set one in Settings › Backups first")
	}
	return nil
}

func (r *Runner) deleteObject(ctx context.Context, t target, key string) {
	if r.d.S3Dial == nil {
		return
	}
	s, err := stream.NewS3(stream.S3Config{Endpoint: t.Endpoint, Region: t.Region, Bucket: t.Bucket, AccessKey: t.AccessKey, SecretKey: t.SecretKey, PathStyle: t.PathStyle, AllowHTTP: t.AllowHTTP}, r.d.S3Dial(t.AllowPrivate))
	if err != nil {
		return
	}
	defer s.Close()
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := s.DeleteObject(dctx, key); err != nil {
		r.d.Log.Warn("a backup object could not be deleted", "err", r.d.clean(err, t.SecretKey))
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
const MissingNotice = "This backup is no longer in the S3 target (removed outside ServerDock, or the target changed)."

// s3For opens a client for the target (nil when S3 is not wired).
func (r *Runner) s3For(t target) (*stream.S3, error) {
	return stream.NewS3(stream.S3Config{Endpoint: t.Endpoint, Region: t.Region, Bucket: t.Bucket, AccessKey: t.AccessKey, SecretKey: t.SecretKey, PathStyle: t.PathStyle, AllowHTTP: t.AllowHTTP}, r.d.S3Dial(t.AllowPrivate))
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
	if d.S3Dial == nil {
		return
	}
	ctx, cancelAll := context.WithTimeout(ctx, headPassLimit)
	defer cancelAll()
	var since string
	if err := d.DB.R.QueryRowContext(ctx, `SELECT updated_at FROM backup_target WHERE id = 1`).Scan(&since); err != nil {
		return
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT id, object_key FROM backups WHERE service_id = ? AND state = 'verified' AND started_at >= ?
		AND id NOT IN (SELECT backup_id FROM restores WHERE state = 'running') ORDER BY id DESC LIMIT ?`, service, since, maxHeads)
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
	t, ok, err := d.loadTarget(ctx)
	if err != nil || !ok {
		return
	}
	s, err := r.s3For(t)
	if err != nil {
		return
	}
	defer s.Close()
	for i, c := range list {
		hctx, cancel := context.WithTimeout(ctx, headTimeout)
		found, err := s.HeadObject(hctx, c.key)
		cancel()
		if err != nil {
			d.Log.Warn("a backup copy could not be checked in the bucket; the check stops here", "backup", c.id, "err", d.clean(err, t.SecretKey))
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

// sinceTarget reports whether a backup was taken since the target was last saved.
func (r *Runner) sinceTarget(ctx context.Context, id int64) bool {
	var ok bool
	err := r.d.DB.R.QueryRowContext(ctx, `SELECT b.started_at >= t.updated_at FROM backups b, backup_target t WHERE b.id = ? AND t.id = 1`, id).Scan(&ok)
	return err == nil && ok
}

// copyGone asks whether one verified copy is gone from the bucket (a 404). Any other
// outcome, including no S3 or an error, is "not known to be gone".
func (r *Runner) copyGone(ctx context.Context, key string) bool {
	d := r.d
	if d.S3Dial == nil {
		return false
	}
	t, ok, err := d.loadTarget(ctx)
	if err != nil || !ok {
		return false
	}
	s, err := r.s3For(t)
	if err != nil {
		return false
	}
	defer s.Close()
	hctx, cancel := context.WithTimeout(ctx, headTimeout)
	defer cancel()
	found, err := s.HeadObject(hctx, key)
	return err == nil && !found
}
