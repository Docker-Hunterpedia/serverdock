package backup

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Restoring a backup into the live database.

func (d *Deps) queueRestore(ctx context.Context, c actions.Call, in RestoreIn) (QueuedOut, error) {
	info, err := d.db(ctx, in.Service)
	if err != nil {
		return QueuedOut{}, err
	}
	if err := d.needTarget(ctx, info.ServiceID); err != nil {
		return QueuedOut{}, err
	}
	var state string
	var svc sql.NullInt64
	err = d.DB.R.QueryRowContext(ctx, `SELECT CASE WHEN missing_at IS NOT NULL THEN 'missing' ELSE state END, service_id FROM backups WHERE id = ?`, in.Backup).Scan(&state, &svc)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && svc.Int64 != info.ServiceID) {
		return QueuedOut{}, actions.NotFound("backup %d is not a backup of %s", in.Backup, in.Service)
	}
	if err != nil {
		return QueuedOut{}, err
	}
	if state == "missing" {
		return QueuedOut{}, actions.Conflict("backup %d is gone from its backup target (removed outside ServerDock, or the target changed): it cannot be restored", in.Backup)
	}
	if state != "verified" {
		return QueuedOut{}, actions.Conflict("backup %d is %s: only a verified backup can be restored", in.Backup, state)
	}
	payload, _ := json.Marshal(jobPayload{Service: info.ServiceID, Backup: in.Backup})
	id, err := d.Jobs.Enqueue(ctx, jobs.NewJob{Kind: jobs.KindRestore, LockKey: jobs.LockKey(info.ServiceID), Actor: jobs.ActorOf(c.Actor),
		Confirm: in.Service, Payload: payload, TimeoutS: jobs.BackupJobTimeoutS})
	if err != nil {
		return QueuedOut{}, err
	}
	return QueuedOut{Service: in.Service, Job: id, Status: "queued"}, nil
}

func (r *Runner) runRestore(ctx context.Context, job int64) (runOut, error) {
	d := r.d
	p, err := r.payload(ctx, job)
	if err != nil {
		return runOut{}, err
	}
	unlock, err := r.lock(ctx, p.Service)
	if err != nil {
		return runOut{}, err
	}
	defer unlock()
	var b struct {
		key, sha, state string
		dump, raw       int64
	}
	if err := d.DB.R.QueryRowContext(ctx, `SELECT object_key, COALESCE(dump_sha256, ''), state, COALESCE(dump_bytes, 0), COALESCE(raw_bytes, 0) FROM backups WHERE id = ? AND service_id = ?`,
		p.Backup, p.Service).Scan(&b.key, &b.sha, &b.state, &b.dump, &b.raw); err != nil {
		return runOut{}, errors.New("the backup no longer exists")
	}
	if b.state != "verified" {
		return runOut{}, fmt.Errorf("backup %d is %s: only a verified backup can be restored", p.Backup, b.state)
	}
	now := d.Now().UTC().Format(timeLayout)
	res, err := d.DB.W.ExecContext(ctx, `INSERT INTO restores(service_id, backup_id, state, job_id, started_at) VALUES (?, ?, 'running', ?, ?)`, p.Service, p.Backup, job, now)
	if err != nil {
		return runOut{}, err
	}
	rid, _ := res.LastInsertId()
	finish := func(state, msg string) {
		var e any
		if msg != "" {
			e = agent.CleanText(msg, 500)
		}
		_, _ = d.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE restores SET state = ?, error = ?, finished_at = ? WHERE id = ?`, state, e, d.Now().UTC().Format(timeLayout), rid)
	}
	// 0. The copy must still be in the bucket: a missing one fails fast, before a pre-restore
	// backup is taken for nothing.
	if r.copyGone(ctx, p.Backup, b.key) {
		// A copy taken before the target was last saved may simply be at the old bucket:
		// the restore fails the same way, but the row is left alone.
		if r.sinceTarget(ctx, p.Backup) {
			r.markMissing(context.WithoutCancel(ctx), p.Backup)
		}
		finish("failed", "nothing was restored: "+MissingNotice)
		return runOut{Restore: rid, State: "failed"}, errors.New(MissingNotice)
	}
	// 1. The pre-restore backup. Without it, nothing is restored.
	pre, err := r.backup(ctx, p.Service, "pre_restore", job)
	_, _ = d.DB.W.ExecContext(ctx, `UPDATE restores SET pre_backup_id = ? WHERE id = ?`, pre, rid)
	if err != nil {
		msg := "nothing was restored: the pre-restore backup failed: " + err.Error()
		finish("failed", msg)
		return runOut{Restore: rid, State: "failed"}, errors.New(msg)
	}
	// 2. The restore.
	pp, err := r.prepare(ctx, p.Service, 0)
	if err != nil {
		msg := "nothing was restored: " + err.Error()
		finish("failed", msg)
		return runOut{Restore: rid, State: "failed"}, errors.New(msg)
	}
	spec, err := dumpSpec(pp, true)
	if err != nil {
		finish("failed", "nothing was restored: "+err.Error())
		return runOut{Restore: rid, State: "failed"}, err
	}
	// The data key is in the object's header, sealed by the master key, which only the
	// control plane holds: it reads the header here and unseals the key for the op.
	from, err := d.targetOf(ctx, p.Backup) // the copy may be elsewhere than new ones go
	if err != nil {
		finish("failed", "nothing was restored: "+err.Error())
		return runOut{Restore: rid, State: "failed"}, err
	}
	open := r.openKey
	if r.openKeyFn != nil {
		open = r.openKeyFn
	}
	dataKey, err := open(ctx, from, b.key)
	var se *stream.StatusError
	if errors.Is(err, fs.ErrNotExist) || errors.As(err, &se) && se.Status == http.StatusNotFound {
		r.markMissing(context.WithoutCancel(ctx), p.Backup)
		finish("failed", "nothing was restored: "+MissingNotice)
		return runOut{Restore: rid, State: "failed"}, errors.New(MissingNotice)
	}
	if err != nil {
		finish("failed", "nothing was restored: "+r.clean(pp, err))
		return runOut{Restore: rid, State: "failed"}, err
	}
	_, err = d.Ops.BackupRestore(ctx, agentops.BackupArgs{Container: pp.container, Service: p.Service, Target: from.Args, Key: b.key,
		DataKey: base64.StdEncoding.EncodeToString(dataKey), Dump: spec, DumpBytes: b.dump, DumpSHA256: b.sha, RawBytes: b.raw})
	if err != nil {
		msg := fmt.Sprintf("the restore failed and the database may be partly restored; backup %d (taken just before) can bring it back: %s", pre, r.clean(pp, err))
		finish("failed", msg)
		_, _ = d.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE services SET needs_attention = ? WHERE id = ? AND (needs_attention IS NULL OR needs_attention = ?)`,
			deploy.AttentionRestoreInterrupted, p.Service, deploy.AttentionDeleteConfirmAgain)
		return runOut{Restore: rid, State: "failed"}, errors.New(msg)
	}
	finish("succeeded", "")
	_, _ = d.DB.W.ExecContext(ctx, `UPDATE services SET needs_attention = NULL WHERE id = ? AND needs_attention = ?`, p.Service, deploy.AttentionRestoreInterrupted)
	return runOut{Restore: rid, State: "succeeded"}, nil
}

// errWrongKey: the backup was made with another master key.
var errWrongKey = errors.New("the backup's data key cannot be opened with this master key")

// openKey reads the header of a backup object and unseals its data key with the
// master key. Only the first few hundred bytes are read.
func (r *Runner) openKey(ctx context.Context, t target, key string) ([]byte, error) {
	if r.d.Box == nil {
		return nil, errors.New("the master key is not loaded")
	}
	s, err := r.d.openTarget(t)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	gctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	body, _, err := s.GetObject(gctx, key)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	wrapped, _, _, err := stream.ReadHeader(body)
	if err != nil {
		return nil, err
	}
	var dk []byte
	if r.d.OpenWrapped != nil {
		dk, err = r.d.OpenWrapped("backups/"+key, wrapped)
	} else {
		dk, err = r.d.Box.Open("backups/"+key, wrapped)
	}
	if err != nil || len(dk) != 32 {
		return nil, errWrongKey
	}
	return dk, nil
}
