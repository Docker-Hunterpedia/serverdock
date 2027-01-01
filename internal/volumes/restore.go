package volumes

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// A restore fills a new volume beside the app's own, which keeps running. The row in
// spare_volumes is written before the volume is made, so that a restart forgets none.

// RestoreIn is the input of volumes.restore.
type RestoreIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Backup  int64  `json:"backup" doc:"the verified copy to fill a new volume from"`
}

// Validate implements actions.Validator.
func (in RestoreIn) Validate() error {
	if in.Backup < 1 {
		return errors.New("backup must be a copy's id")
	}
	return ServiceIn{in.Service}.Validate()
}

// storedCopy is a verified copy as a restore needs it.
type storedCopy struct {
	id, service, target          int64
	volume, key, dumpSHA, tree   string
	dumpBytes, rawBytes, entries int64
	engineVersion                sql.NullString
}

// copyToRestore reads a copy and checks that it is one of this service and can be read.
func (d *Deps) copyToRestore(ctx context.Context, service, backup int64) (storedCopy, error) {
	c := storedCopy{id: backup, service: service}
	var state string
	var missing sql.NullString
	err := d.DB.R.QueryRowContext(ctx, `SELECT volume, state, object_key, COALESCE(dump_sha256, ''), COALESCE(tree_sha256, ''), COALESCE(dump_bytes, 0), COALESCE(raw_bytes, 0), COALESCE(entries, 0), engine_version, missing_at, COALESCE(target_id, 0)
		FROM volume_backups WHERE id = ? AND service_id = ?`, backup, service).Scan(&c.volume, &state, &c.key, &c.dumpSHA, &c.tree, &c.dumpBytes, &c.rawBytes, &c.entries, &c.engineVersion, &missing, &c.target)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return c, actions.NotFound("the service has no copy with that id")
	case err != nil:
		return c, err
	case state != "verified":
		return c, actions.Conflict("only a verified copy can be restored")
	case missing.Valid:
		return c, actions.Conflict("that copy is no longer in the backup target")
	}
	return c, nil
}

// settleDeadRestores ends the rows of restores whose job is over and whose outcome could not be
// written (a full disk): left filling, they would refuse every later restore.
func (d *Deps) settleDeadRestores(ctx context.Context, service int64) error {
	_, err := d.DB.W.ExecContext(ctx, `UPDATE spare_volumes SET state = 'failed', error = 'the restore did not finish', since = ? WHERE service_id = ? AND state = 'filling' AND reason IN ('restore', 'load')
		AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.id = spare_volumes.job_id AND j.state IN ('queued', 'running'))`, d.Now().UTC().Format(timeLayout), service)
	return err
}

// restorable is what has to hold when a restore is asked for and again when it runs.
func (d *Deps) restorable(ctx context.Context, service, backup int64) (storedCopy, volume, error) {
	c, err := d.copyToRestore(ctx, service, backup)
	if err != nil {
		return c, volume{}, err
	}
	v, err := d.load(ctx, d.DB.R, service, c.volume)
	if err != nil {
		return c, v, err
	}
	if err := d.settleDeadRestores(ctx, service); err != nil {
		return c, v, err
	}
	var waiting int
	if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM spare_volumes WHERE service_id = ? AND volume = ? AND reason IN ('restore', 'load') AND state IN ('filling', 'ready')`, service, c.volume).Scan(&waiting); err != nil {
		return c, v, err
	}
	if waiting > 0 {
		return c, v, actions.Conflict("a restored copy of this volume waits already: switch to it or remove it first")
	}
	return c, v, nil
}

func (d *Deps) queueRestore(ctx context.Context, a actions.Call, in RestoreIn) (QueuedOut, error) {
	id, err := d.serviceID(ctx, in.Service)
	if err != nil {
		return QueuedOut{}, err
	}
	c, _, err := d.restorable(ctx, id, in.Backup)
	if err != nil {
		return QueuedOut{}, err
	}
	if err := d.needTarget(ctx, c.target); err != nil {
		return QueuedOut{}, err
	}
	var waiting int
	if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE kind = ? AND lock_key = ? AND state IN ('queued', 'running') AND json_extract(payload_json, '$.volume') = ?`,
		jobs.KindVolumeRestore, jobs.LockKey(id), c.volume).Scan(&waiting); err != nil {
		return QueuedOut{}, err
	}
	if waiting > 0 {
		return QueuedOut{}, actions.Conflict("a restore of this volume is queued or running already")
	}
	payload, _ := json.Marshal(jobPayload{Service: id, Volume: c.volume, Backup: c.id})
	job, err := d.Jobs.Enqueue(ctx, jobs.NewJob{Kind: jobs.KindVolumeRestore, LockKey: jobs.LockKey(id), Actor: jobs.ActorOf(a.Actor), Payload: payload, TimeoutS: jobs.BackupJobTimeoutS})
	if errors.Is(err, jobs.ErrDataSwitching) {
		return QueuedOut{}, actions.Conflict("%s", err.Error())
	}
	if err != nil {
		return QueuedOut{}, err
	}
	return QueuedOut{Service: in.Service, Job: job, Status: "queued: the job checks the free disk space of the server first and refuses, writing nothing, if it is not enough"}, nil
}

// runRestore runs one queued restore.
func (d *Deps) runRestore(ctx context.Context, job int64) (runOut, error) {
	p, err := d.jobPayload(ctx, job)
	if err != nil {
		return runOut{}, err
	}
	ctx, done, err := d.on(ctx, p.Service)
	if err != nil {
		return runOut{Backup: p.Backup, State: "failed"}, err
	}
	defer done()
	unlock, err := d.Lock(ctx, p.Service)
	if err != nil {
		return runOut{}, context.Cause(ctx)
	}
	defer unlock()
	if err := d.restore(ctx, job, p); err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return runOut{Backup: p.Backup}, err
		}
		msg := "the restore failed; see ServerDock's log"
		var s *said
		var ue *actions.UserError
		switch {
		case errors.As(err, &s):
			msg = s.msg
		case errors.As(err, &ue):
			msg = ue.Error()
		}
		return runOut{Backup: p.Backup, State: "failed"}, actions.Conflict("%s", msg)
	}
	return runOut{Backup: p.Backup, State: "ready"}, nil
}

func (d *Deps) restore(ctx context.Context, job int64, p jobPayload) (err error) {
	c, v, err := d.restorable(ctx, p.Service, p.Backup)
	if err != nil {
		return err
	}
	// The volumes of earlier failures go first: they take the room this one needs.
	if cerr := deploy.CleanSpares(ctx, d.DB, d.ops(ctx), v.instance, []int64{p.Service}, nil, d.Log); cerr != nil {
		d.Log.Warn("the volumes of failed restores could not be cleaned up", "service", p.Service, "err", cerr.Error())
	}
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return err
	}
	part := hex.EncodeToString(b[:])
	name, err := deploy.DockerVolumeName(v.instance, p.Service, c.volume, part)
	if err != nil {
		return err
	}
	now := d.Now().UTC().Format(timeLayout)
	res, err := d.DB.W.ExecContext(ctx, `INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, volume_backup_id, engine_version, raw_bytes, job_id, created_at, since)
		VALUES (?, ?, ?, 'filling', 'restore', ?, ?, ?, ?, ?, ?, ?)`, p.Service, c.volume, part, v.target, c.id, c.engineVersion, c.rawBytes, job, now, now)
	if err != nil {
		return err
	}
	spare, err := res.LastInsertId()
	if err != nil {
		return err
	}
	settle := func(q string, args ...any) error {
		_, err := d.DB.W.ExecContext(context.WithoutCancel(ctx), q, args...)
		return err
	}
	made := false // this job made the volume, so nothing but this restore is in it
	defer func() {
		if err == nil {
			return
		}
		// The half-filled volume goes first: it may be what fills the disk that the row is
		// written to.
		if made {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deploy.VolumeRemoveBound)
			if rerr := d.ops(ctx).VolumeRemove(rctx, name, p.Service); rerr != nil && !agentops.IsCode(rerr, agent.CodeNotFound) {
				d.Log.Warn("the volume of a failed restore could not be removed yet", "service", p.Service, "err", agent.CleanText(rerr.Error(), 160))
			}
			cancel()
		}
		msg := "cancelled"
		if ctx.Err() == nil {
			msg = "the restore failed; see ServerDock's log"
			var s *said
			if errors.As(err, &s) {
				msg = s.msg
			}
		}
		if serr := settle(`UPDATE spare_volumes SET state = 'failed', error = ?, since = ? WHERE id = ? AND state = 'filling'`, agent.CleanText(msg, 400), d.Now().UTC().Format(timeLayout), spare); serr != nil {
			d.Log.Error("a failed restore could not be recorded", "service", p.Service, "err", serr.Error())
		}
	}()
	if err := d.ops(ctx).VolumeCreateNew(ctx, name, p.Service); err != nil {
		if agentops.IsCode(err, agent.CodeConflict) {
			// Not made by this job: a failed row would have the volume removed.
			if serr := settle(`DELETE FROM spare_volumes WHERE id = ? AND state = 'filling'`, spare); serr != nil {
				return serr
			}
			return failf("the new volume's name is taken; start the restore again")
		}
		d.Log.Warn("the new volume of a restore could not be made", "service", p.Service, "err", opMessage(err))
		return failf("the new volume could not be made; see ServerDock's log")
	}
	made = true
	if err := d.fill(ctx, c, name); err != nil {
		return err
	}
	return settle(`UPDATE spare_volumes SET state = 'ready', error = NULL, since = ? WHERE id = ? AND state = 'filling'`, d.Now().UTC().Format(timeLayout), spare)
}

func opMessage(err error) string {
	var oe *agent.OpError
	if errors.As(err, &oe) {
		return agent.CleanText(oe.Msg, 300)
	}
	return "the agent did not answer"
}

// fill streams the stored copy into the new volume and compares what was written with it.
func (d *Deps) fill(parent context.Context, c storedCopy, name string) error {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	var progress atomic.Int64
	var armed atomic.Bool
	armed.Store(true) // the read from the target can stand still from its first byte
	go watch(ctx, cancel, d.stall, &progress, &armed)

	place, err := d.Open(ctx, c.target, 0, func(int) {})
	if err != nil {
		return failf("the backup target could not be opened")
	}
	defer place.Close()
	bad := func(err error) error {
		if errors.Is(context.Cause(ctx), errStalled) {
			return failf("the restore made no progress for %s", d.stall)
		}
		d.Log.Warn("a volume copy could not be read from the backup target", "backup", c.id, "err", place.Scrub(err))
		return failf("the copy could not be read from the backup target")
	}
	body, _, err := place.GetObject(ctx, c.key)
	if err != nil {
		return bad(err)
	}
	defer body.Close()
	wrapped, rest, digest, err := stream.ReadHeader(progressReader{body, &progress})
	if err != nil {
		return bad(err)
	}
	open := d.OpenWrapped
	if open == nil {
		open = d.Box.Open
	}
	dataKey, err := open(keyAAD+c.key, wrapped)
	if err != nil {
		return bad(err)
	}
	rd, err := stream.NewReader(rest, dataKey, digest)
	if err != nil {
		return bad(err)
	}
	dump := &counter{h: sha256.New()}
	plain := io.TeeReader(rd, dump)
	gz, err := gzip.NewReader(bufio.NewReader(plain))
	if err != nil {
		return bad(err)
	}
	var source error
	armed.Store(false) // until the agent takes the data: it prepares the volume first
	// An enrolled server has a time to take the data and, later, to say what it wrote.
	taken := d.silence(ctx, cancel, d.quiet, errNotTaken)
	defer taken()
	answered := func() {}
	// begin: the agent takes the data. The stall watch runs from here.
	begin := func() { taken(); armed.Store(true) }
	_, far := ctx.Value(serverKey{}).(onServer)
	res, err := d.ops(ctx).VolumeIn(ctx, agentops.VolumeInArgs{Service: c.service, Volume: name, Bytes: c.rawBytes, Entries: c.entries}, func(w io.Writer) error {
		// An enrolled agent's client calls this as soon as the request is out, so only data that
		// moved says that the agent takes it.
		if !far {
			begin()
		}
		source = func() error {
			src, slow := d.floor(ctx, cancel, gz)
			defer slow()
			// The connection holds the first bytes whether or not the agent reads them.
			if _, err := io.CopyN(progressWriter{w, &progress}, src, heldByConnection); err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			begin()
			if _, err := io.Copy(progressWriter{w, &progress}, src); err != nil {
				return err
			}
			if _, err := io.Copy(io.Discard, plain); err != nil {
				return err
			}
			// The last check before the agent is told that the data is complete.
			if dump.n != c.dumpBytes || hex.EncodeToString(dump.h.Sum(nil)) != c.dumpSHA {
				return errors.New("the stored copy is not the one that was verified")
			}
			// All is sent. The agent reads the volume back and bounds that reading itself.
			armed.Store(false)
			answered = d.silence(ctx, cancel, d.answer+time.Duration(c.rawBytes/resultRate+c.entries/resultEntryRate)*time.Second, errNoResult)
			return nil
		}()
		return source
	})
	answered()
	switch {
	case errors.Is(context.Cause(ctx), errNotTaken):
		return failf("%s", errNotTaken)
	case errors.Is(context.Cause(ctx), errNoResult):
		return failf("%s", errNoResult)
	case errors.Is(context.Cause(ctx), errStalled):
		return failf("the restore made no progress for %s", d.stall)
	case errors.Is(context.Cause(ctx), errTrickle):
		return failf("the restore %s", errTrickle)
	case parent.Err() != nil:
		return parent.Err()
	case errors.Is(err, deploy.ErrServerDisconnected):
		return failf("%s", serverGone)
	}
	if err != nil {
		var oe *agent.OpError
		if errors.As(err, &oe) {
			// Docker's own words may name a file of the copy, and the reason is shown to anyone
			// who may read: they stay in the log.
			if oe.Code == agent.CodeDocker {
				d.Log.Warn("Docker failed during a restore", "err", agent.CleanText(oe.Msg, 300))
				return failf("Docker failed while the restored data was written; see ServerDock's log")
			}
			return failf("%s", agent.CleanText(oe.Msg, 300))
		}
		if source != nil {
			return bad(source)
		}
		return err
	}
	if res.Entries != c.entries || res.Bytes != c.rawBytes || res.TreeSHA256 != c.tree {
		return failf("the volume that was written is not what the copy holds")
	}
	return nil
}
