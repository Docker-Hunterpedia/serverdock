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
	if err := deploy.RestoreRefusal(ctx, d.DB.R, info.ServiceID, c.Actor); err != nil {
		return QueuedOut{}, err
	}
	id, err := d.Jobs.Enqueue(ctx, jobs.NewJob{Kind: jobs.KindRestore, LockKey: jobs.LockKey(info.ServiceID), Actor: jobs.ActorOf(c.Actor),
		Confirm: in.Service, Payload: payload, TimeoutS: jobs.RestoreJobTimeoutS})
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
	// 1. What the restore needs, without a container yet.
	pp, live, err := r.prepareTarget(ctx, p.Service, 0)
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
	args := agentops.BackupArgs{Service: p.Service, Target: from.Args, Key: b.key,
		DataKey: base64.StdEncoding.EncodeToString(dataKey), Dump: agentops.DumpSpec{Engine: spec.Engine}, DumpBytes: b.dump, DumpSHA256: b.sha, RawBytes: b.raw}
	// A database that does not run is refused before the download, not after it. A Redis that
	// a cut restore left stopped is the exception.
	cut := false
	if pp.info.Engine == databases.Redis {
		_, left := r.leftByACutRestore(ctx, p.Service, live.Deploy)
		cut = left != 0
	}
	if !cut {
		if _, err := r.liveContainer(ctx, p.Service, live.Deploy); err != nil {
			msg := "nothing was restored: " + err.Error()
			finish("failed", msg)
			return runOut{Restore: rid, State: "failed"}, errors.New(msg)
		}
	}
	// 2. The whole copy is read, decrypted and compared before the database is touched: the restore
	// below loads it as it arrives, so damage near its end would be met with the old data gone.
	if _, err := d.Ops.BackupVerify(ctx, args); err != nil {
		msg := "nothing was restored: " + r.clean(pp, err)
		finish("failed", msg)
		return runOut{Restore: rid, State: "failed"}, errors.New(msg)
	}
	// 3. The pre-restore backup, after the check so that it holds what was written meanwhile.
	// Without it, nothing is restored.
	before := "taken just before"
	var pre int64
	if pp.info.Engine == databases.Redis {
		pp.container, pre = r.leftByACutRestore(ctx, p.Service, live.Deploy)
	}
	if pre != 0 {
		before = "taken before the restore that was cut"
	} else {
		if pre, err = r.backup(ctx, p.Service, "pre_restore", job); err != nil {
			msg := "nothing was restored: the pre-restore backup failed: " + err.Error()
			finish("failed", msg)
			return runOut{Restore: rid, State: "failed"}, errors.New(msg)
		}
		if pp.container, err = r.liveContainer(ctx, p.Service, live.Deploy); err != nil {
			msg := "nothing was restored: " + err.Error()
			finish("failed", msg)
			return runOut{Restore: rid, State: "failed"}, errors.New(msg)
		}
	}
	// Set only now: a restore without it never began to load (the boot pass relies on this).
	if _, err := d.DB.W.ExecContext(ctx, `UPDATE restores SET pre_backup_id = ? WHERE id = ?`, pre, rid); err != nil {
		msg := "nothing was restored: the restore could not be recorded"
		finish("failed", msg)
		return runOut{Restore: rid, State: "failed"}, errors.New(msg)
	}
	args.Container = pp.container
	args.Dump = spec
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
	// Cancelled between the passes: nothing was touched yet.
	if ctx.Err() != nil {
		msg := "nothing was restored: it was stopped before the load"
		finish("failed", msg)
		return runOut{Restore: rid, State: "failed"}, errors.New(msg)
	}
	// When a Redis started, to tell afterwards whether the load got as far as stopping it.
	var started string
	if pp.info.Engine == databases.Redis {
		if st, err := d.Ops.ContainerInspect(ctx, pp.container); err == nil {
			started = st.StartedAt
		}
	}
	_, err = d.Ops.BackupRestore(ctx, args)
	if err != nil {
		if r.neverStopped(ctx, pp.container, started, err) {
			msg := "nothing was restored: " + r.clean(pp, err)
			finish("failed", msg)
			return runOut{Restore: rid, State: "failed"}, errors.New(msg)
		}
		msg := fmt.Sprintf("the restore failed and the database may be partly restored; backup %d (%s) can bring it back: %s", pre, before, r.clean(pp, err))
		finish("failed", msg)
		_, _ = d.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE services SET needs_attention = ? WHERE id = ? AND (needs_attention IS NULL OR needs_attention = ?)`,
			deploy.AttentionRestoreInterrupted, p.Service, deploy.AttentionDeleteConfirmAgain)
		return runOut{Restore: rid, State: "failed"}, errors.New(msg)
	}
	finish("succeeded", "")
	_, _ = d.DB.W.ExecContext(ctx, `UPDATE services SET needs_attention = NULL WHERE id = ? AND needs_attention = ?`, p.Service, deploy.AttentionRestoreInterrupted)
	return runOut{Restore: rid, State: "succeeded"}, nil
}

// neverStopped says that a failed load of a Redis touched nothing: the agent answered with
// an error and the container still runs since the same start. The agent stops a Redis before
// it writes, so one that was not stopped holds what it held. In doubt it says false, and the
// service is flagged: a flag on a Redis that was never touched would later let a restore skip
// its backup.
func (r *Runner) neverStopped(ctx context.Context, container, started string, failed error) bool {
	var oe *agent.OpError
	if started == "" || !errors.As(failed, &oe) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	st, err := r.d.Ops.ContainerInspect(ctx, container)
	return err == nil && st.Running && !st.Restarting && st.StartedAt == started
}

// leftByACutRestore is the way back for a Redis whose restore was cut while the file was
// written: it is stopped, or it restarts over and over, and there is only half a file to back
// up. It gives the container and the backup taken before that restore. Both are empty when the
// service is not flagged, has no such backup, or runs: a Redis that runs may hold good data
// and is backed up first. So is one that a person stopped (plan 0052): the restore must not
// start it.
func (r *Runner) leftByACutRestore(ctx context.Context, service, deployID int64) (string, int64) {
	if jobs.RefuseStopped(ctx, r.d.DB.R, service) != nil {
		return "", 0
	}
	var pre int64
	// The newest restore that got as far as its backup, and only one that failed: after one
	// that succeeded the file is whole, whatever the flag says.
	if err := r.d.DB.R.QueryRowContext(ctx, `SELECT x.pre_backup_id FROM (SELECT service_id, state, pre_backup_id FROM restores WHERE service_id = ? AND pre_backup_id IS NOT NULL ORDER BY id DESC LIMIT 1) x
		JOIN backups b ON b.id = x.pre_backup_id JOIN services s ON s.id = x.service_id
		WHERE x.state = 'failed' AND s.needs_attention = ? AND b.state = 'verified'`, service, deploy.AttentionRestoreInterrupted).Scan(&pre); err != nil {
		return "", 0
	}
	id, err := r.stoppedContainer(ctx, service, deployID)
	if err != nil {
		return "", 0
	}
	if st, err := r.d.Ops.ContainerInspect(ctx, id); err != nil || st.Running && !st.Restarting {
		return "", 0
	}
	return id, pre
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

// ErrNoBackup: a database has no backup that was read back, so there is nothing to copy.
var ErrNoBackup = errors.New("there is no backup of it that was read back")

// copyRoom is how many times a backup's size must be free before it is copied into another
// database (plan 0045, "Database copy").
const copyRoom = 3

// NewestReadBack is the backup of a database that a copy of it loads.
func (r *Runner) NewestReadBack(ctx context.Context, source int64) (id int64, err error) {
	err = r.d.DB.R.QueryRowContext(ctx, `SELECT id FROM backups WHERE service_id = ? AND `+copyable+` ORDER BY started_at DESC, id DESC LIMIT 1`, source).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNoBackup
	}
	if err != nil {
		return 0, errors.New("its backups could not be read")
	}
	return id, nil
}

const copyable = `state = 'verified' AND missing_at IS NULL AND dump_sha256 IS NOT NULL AND dump_bytes > 0 AND raw_bytes > 0`

// ErrBackupGone: the backup a copy began with cannot be loaded any more. Another one is
// never loaded over what the first left.
var ErrBackupGone = errors.New("the backup the copy began with is no longer there: remove the preview and rebuild it")

// CopyInto loads the read-back backup id of database source into the running database
// target, which is another one: a preview's (plan 0045, B7). The source and its backup are
// only read. What it writes replaces what was there, so a copy that was cut is run again.
// begin is called once everything else has passed, right before the first byte is loaded;
// its error ends the copy. The errors are fixed sentences: what the database said can quote
// rows.
func (r *Runner) CopyInto(ctx context.Context, source, target, backup int64, begin func() error) error {
	d := r.d
	if source == target {
		return errors.New("a database is not copied into itself")
	}
	if d.Ops == nil {
		return errors.New("the local agent is not available")
	}
	unlock, err := r.lock(ctx, target)
	if err != nil {
		return err
	}
	defer unlock()
	var b struct {
		id, dump, raw int64
		key, sha      string
	}
	err = d.DB.R.QueryRowContext(ctx, `SELECT id, object_key, dump_sha256, dump_bytes, raw_bytes FROM backups
		WHERE id = ? AND service_id = ? AND `+copyable, backup, source).Scan(&b.id, &b.key, &b.sha, &b.dump, &b.raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrBackupGone
	}
	if err != nil {
		return errors.New("its backups could not be read")
	}
	if _, err := d.checkRestoreVersion(ctx, source, b.id); err != nil {
		return errors.New("the newest backup is of a newer version than the database: take a new backup")
	}
	info, err := databases.Lookup(ctx, d.DB.R, target)
	if err != nil {
		return errors.New("the preview's database no longer exists")
	}
	if from, err := databases.Lookup(ctx, d.DB.R, source); err != nil || from.Engine != info.Engine {
		return errors.New("the preview's database is of another kind than the backup")
	}
	live, err := deploy.Live(ctx, d.DB, d.Box, target)
	if err != nil {
		return errors.New("the preview's database is not running")
	}
	p := prepared{info: info, env: live.Env}
	if p.container, err = r.liveContainer(ctx, target, live.Deploy); err != nil && info.Engine == databases.Redis {
		// A load that failed leaves Redis stopped so the half file is not read. The load
		// stops it anyway and starts it after the whole file.
		p.container, err = r.stoppedContainer(ctx, target, live.Deploy)
	}
	if err != nil {
		return err
	}
	spec, err := dumpSpec(p, true)
	if err != nil {
		return errors.New("the preview's database has no password to restore with")
	}
	if info.Engine == databases.Postgres {
		// The preview's server has only its own user: a GRANT to another role would fail.
		spec.Cmd = agentops.PostgresEmptyLoadCmd(info.User, info.DBName)
	}
	// The preview's database keeps the version it was made with, whatever the original runs now.
	var version string
	if err := d.DB.R.QueryRowContext(ctx, `SELECT ifnull(engine_version, '') FROM backups WHERE id = ?`, b.id).Scan(&version); err != nil {
		return errors.New("its backups could not be read")
	}
	if current, err := d.engineVersion(ctx, target); err != nil {
		return errors.New("the preview's database version could not be read")
	} else if version != "" && current != "" && major(version) > major(current) {
		return errors.New("the newest backup is of a newer version than the preview's database: remove the preview and open it again")
	}
	size := uint64(max(b.raw, b.dump))
	if d.FreeDisk != nil {
		if free, err := d.FreeDisk(); err == nil && free/copyRoom < size {
			return fmt.Errorf("not enough free disk space: the copy needs %d MB free", (copyRoom*size+1<<20-1)>>20)
		}
	}
	at, err := d.targetOf(ctx, b.id)
	if err != nil {
		return errors.New("the backup's target could not be read")
	}
	open := r.openKey
	if r.openKeyFn != nil {
		open = r.openKeyFn
	}
	dataKey, err := open(ctx, at, b.key)
	if err != nil {
		d.logCopy(source, target, "the backup could not be opened: "+agent.CleanText(err.Error(), 200))
		return errors.New("the backup could not be opened")
	}
	if err := begin(); err != nil {
		return err
	}
	_, err = d.Ops.BackupRestore(ctx, agentops.BackupArgs{Container: p.container, Service: target, Target: at.Args, Key: b.key,
		DataKey: base64.StdEncoding.EncodeToString(dataKey), Dump: spec, DumpBytes: b.dump, DumpSHA256: b.sha, RawBytes: b.raw})
	switch {
	case agentops.IsCode(err, agent.CodeDiskFull):
		return errors.New("not enough free disk space for the copy")
	case storageFailed(err):
		d.logCopy(source, target, "the backup could not be downloaded: "+agent.CleanText(err.Error(), 200))
		return errors.New("the backup could not be read from its storage: try again")
	case err != nil:
		d.logCopy(source, target, "the restore failed") // the agent's words can quote rows
		// A database that ran out of memory looks like this too: previews cap each container.
		return errors.New("the backup could not be loaded into the preview's database (it may need more than the memory limit of previews)")
	}
	return nil
}

// storageFailed: the load ended on the way from the backup's storage, not in the database.
func storageFailed(err error) bool {
	var oe *agent.OpError
	if !errors.As(err, &oe) {
		return false
	}
	switch oe.Code {
	case agent.CodeUnavailable, agent.CodeNotFound, agent.CodeStalled:
		return true
	}
	return oe.Code == agent.CodeDocker && strings.HasPrefix(oe.Msg, "the backup could not be read")
}

// stoppedContainer is the live deploy's container whether it runs or not.
func (r *Runner) stoppedContainer(ctx context.Context, service, deployID int64) (string, error) {
	list, err := r.d.Ops.ContainerList(ctx)
	if err != nil {
		return "", errors.New("Docker could not list the containers")
	}
	svc, dep := strconv.FormatInt(service, 10), strconv.FormatInt(deployID, 10)
	for _, c := range list.Containers {
		if c.Unowned || c.Labels.Service != svc || c.Labels.Deploy != dep {
			continue
		}
		if st, err := r.d.Ops.ContainerInspect(ctx, c.ID); err == nil && st.Owned && st.ID == c.ID {
			return c.ID, nil
		}
	}
	return "", errors.New("the database's live container is not there")
}

func (d *Deps) logCopy(source, target int64, what string) {
	if d.Log != nil {
		d.Log.Warn("a preview's copy of a database failed", "source", source, "target", target, "what", what)
	}
}
