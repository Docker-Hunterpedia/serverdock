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
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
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
	note, err := d.checkRestoreVersion(ctx, info.ServiceID, in.Backup)
	if err != nil {
		return QueuedOut{}, err
	}
	payload, _ := json.Marshal(jobPayload{Service: info.ServiceID, Backup: in.Backup})
	id, err := d.Jobs.Enqueue(ctx, jobs.NewJob{Kind: jobs.KindRestore, LockKey: jobs.LockKey(info.ServiceID), Actor: jobs.ActorOf(c.Actor),
		Confirm: in.Service, Payload: payload, TimeoutS: jobs.BackupJobTimeoutS})
	if err != nil {
		return QueuedOut{}, err
	}
	return QueuedOut{Service: in.Service, Job: id, Status: "queued", Note: note}, nil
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
	// The database may have changed since the job was queued.
	if _, err := d.checkRestoreVersion(ctx, p.Service, p.Backup); err != nil {
		return runOut{}, err
	}
	now := d.Now().UTC().Format(timeLayout)
	res, err := d.DB.W.ExecContext(ctx, `INSERT INTO restores(service_id, backup_id, state, job_id, started_at) VALUES (?, ?, 'running', ?, ?)`, p.Service, p.Backup, job, now)
	if err != nil {
		return runOut{}, err
	}
	rid, _ := res.LastInsertId()
	if d.Restored != nil {
		defer d.Restored(p.Service) // runs after finish, however the job ends
	}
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
	// The restored data may hold other users: closed until the database was checked again.
	if d.HoldDatabase != nil {
		release, herr := d.HoldDatabase(ctx, p.Service)
		if herr != nil {
			msg := "nothing was restored: " + herr.Error()
			finish("failed", msg)
			return runOut{Restore: rid, State: "failed"}, errors.New(msg)
		}
		defer release()
	}
	if d.Replacing != nil {
		if err := d.Replacing(ctx, p.Service); err != nil {
			msg := "nothing was restored: " + err.Error()
			finish("failed", msg)
			return runOut{Restore: rid, State: "failed"}, errors.New(msg)
		}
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

// Versions of a backup (plan 0042): a restore from a newer major version is refused, by the
// action and again by the job.

// unknownVersionNote is said when a restore goes ahead without knowing what the backup is of.
const unknownVersionNote = "The version of this backup is not known."

// engineVersion is the version of the database now: databases.engine_version, or, for one made
// before that column, what the live deploy's image says. "" is unknown.
func (d *Deps) engineVersion(ctx context.Context, service int64) (string, error) {
	var engine string
	var recorded, image sql.NullString
	err := d.DB.R.QueryRowContext(ctx, `SELECT x.engine, x.engine_version, (SELECT json_extract(d.snapshot_json, '$.image_ref')
		FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = x.service_id) FROM databases x WHERE x.service_id = ?`, service).
		Scan(&engine, &recorded, &image)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil || recorded.String != "" {
		return recorded.String, err
	}
	v, _ := databases.ImageVersion(engine, image.String)
	return v, nil
}

// checkRestoreVersion refuses a backup of a newer major version than the database's. A backup
// without a version has the one before the first upgrade, if it is older than that; with no
// upgrade it is restored with a note; made after one it is refused, because an upgrade leaves a
// known version.
func (d *Deps) checkRestoreVersion(ctx context.Context, service, backup int64) (note string, err error) {
	var version, started string
	if err := d.DB.R.QueryRowContext(ctx, `SELECT COALESCE(engine_version, ''), started_at FROM backups WHERE id = ? AND service_id = ?`, backup, service).
		Scan(&version, &started); err != nil {
		return "", err
	}
	if version == "" {
		var from sql.NullString
		var at string
		err := d.DB.R.QueryRowContext(ctx, `SELECT from_version, created_at FROM volume_switches WHERE service_id = ? AND reason = 'upgrade' ORDER BY id LIMIT 1`, service).Scan(&from, &at)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return unknownVersionNote, nil
		case err != nil:
			return "", err
		case started >= at || from.String == "":
			return "", actions.Conflict("backup %d was made after an upgrade and its version is not known: it cannot be restored", backup)
		}
		version = from.String
	}
	current, err := d.engineVersion(ctx, service)
	if err != nil || current == "" {
		return "", err
	}
	if major(version) > major(current) {
		return "", actions.Conflict("backup %d is of version %s and the database runs %s: a backup of a newer version cannot be restored into an older one", backup, version, current)
	}
	return "", nil
}

// major is the first number of a version ("8" of "8.4").
func major(v string) int {
	v, _, _ = strings.Cut(v, ".")
	n, _ := strconv.Atoi(v)
	return n
}
