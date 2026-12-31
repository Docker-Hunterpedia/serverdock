package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// The convert stage of a major-version upgrade (plan 0042, D): with the live database stopped,
// the old version dumps into a verified copy and the new version loads it into a new volume.
// The old volume is only read and dumped from.

// ConvertOps is what the stage asks the local agent besides Ops: *agentops.Client has it.
type ConvertOps interface {
	VolumeCreateNew(ctx context.Context, name string, service int64) error
	ConvertStart(ctx context.Context, a agentops.ConvertStartArgs) (agentops.ConvertStartResult, error)
	ConvertDump(ctx context.Context, a agentops.ConvertDumpArgs) (agentops.ConvertDumpResult, error)
	ConvertLoad(ctx context.Context, a agentops.ConvertLoadArgs) (agentops.ConvertLoadResult, error)
	ConvertEnd(ctx context.Context, a agentops.ConvertEndArgs) (agentops.ConvertEndResult, error)
	DBSetPassword(ctx context.Context, a agentops.DBSetPasswordArgs) (agentops.DBSetPasswordResult, error)
}

func (d *Deps) convertOps() (ConvertOps, error) {
	ops, ok := d.Ops.(ConvertOps)
	if !ok || d.Ops == nil {
		return nil, errors.New("the local agent is not available")
	}
	return ops, nil
}

// UpgradeHooks sets the deploy hooks of an upgrade's convert stage. d needs DB, Box, Ops and
// S3Dial.
func UpgradeHooks(d *Deps, h *deploy.DataHooks) {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	h.Convert, h.HelpersGone = (&Runner{d: d}).Convert, d.HelpersGone
	h.BeforeStart, h.CommitUpgrade = d.BeforeStart, d.CommitUpgrade
	h.CheckQueue = func(ctx context.Context, tx *sql.Tx, service int64, snap deploy.Snapshot) error {
		return databases.CheckVersion(ctx, tx, service, snap)
	}
	h.CheckRun = func(ctx context.Context, service int64, snap deploy.Snapshot, img deploy.RunImage) error {
		return databases.CheckStartImage(ctx, d.DB.R, service, snap, img)
	}
}

// BeforeStart sets the passwords inside an old volume of a database to today's variables before
// a switch starts it (deploy.DataHooks). Redis and ClickHouse take theirs at every start.
func (d *Deps) BeforeStart(ctx context.Context, dd deploy.DataDeploy) (err error) {
	defer func() { err = opError(err) }()
	sw := dd.Snapshot.Switch
	if sw == nil {
		return errors.New("this is not a switch")
	}
	info, err := databases.Lookup(ctx, d.DB.R, dd.Service)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // an app's volume
	}
	if err != nil {
		return errors.New("the database's record cannot be read")
	}
	switch info.Engine {
	case databases.Postgres, databases.MySQL, databases.MongoDB:
	default:
		return nil
	}
	ops, err := d.convertOps()
	if err != nil {
		return err
	}
	// The version of the data in the volume that is started.
	version := sw.ToVersion
	if version == "" {
		if version, err = d.engineVersion(ctx, dd.Service); err != nil {
			return err
		}
	}
	name, err := deploy.DockerVolumeName(dd.Input.Instance, dd.Service, sw.Volume, sw.ToPart)
	if err != nil {
		return err
	}
	env := map[string]string{}
	for _, v := range dd.Input.Env {
		env[v.Name] = v.Value
	}
	if err := d.HelpersGone(ctx, dd.Service); err != nil {
		return err
	}
	deploy.PausePoint("password:before")
	defer deploy.PausePoint("password:after")
	res, err := ops.DBSetPassword(ctx, agentops.DBSetPasswordArgs{Deploy: dd.Deploy, Service: dd.Service, Volume: name, Image: dd.ImageID,
		Version: version, Engine: info.Engine, MemoryMB: dd.Input.MemoryMB, Env: agentops.Hide(checkEnv(info, env))})
	if err != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
		defer cancel()
		if herr := d.HelpersGone(cctx, dd.Service); herr != nil {
			d.Log.Warn("a password helper is not confirmed gone", "service", dd.Service, "err", agent.CleanText(herr.Error(), 160))
		}
	}
	if err != nil {
		return err
	}
	if res.ReaderKept {
		d.Log.Warn("the data explorer's account serverdock_reader was not removed, because it owns something or has rights in a database that takes no connections; it can no longer sign in", "service", dd.Service)
	}
	// Plan 0047: the helper removed the explorer's account from this volume, or shut it. An
	// account that was only shut is remembered, for the page to say. The record of the
	// account stays: if the switch fails, the volume of before starts again with its account,
	// and after a good one the page says that the account is missing.
	return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE databases SET reader_kept = ? WHERE service_id = ?`, res.ReaderKept, dd.Service)
		return err
	})
}

// opError gives a hook's error the shape whose text the deploy side shows.
func opError(err error) error {
	var oe *agent.OpError
	if err == nil || errors.As(err, &oe) {
		return err
	}
	return &agent.OpError{Code: agent.CodeDocker, Msg: agent.CleanText(err.Error(), 240)}
}

// CommitUpgrade records, in the deploy's commit transaction and after the volumes' switch,
// what an upgrade or its undo changes of the database: version, image, mount path.
func (d *Deps) CommitUpgrade(ctx context.Context, tx *sql.Tx, dd deploy.DataDeploy) error {
	sw := dd.Snapshot.Switch
	if sw == nil || sw.ToVersion == "" {
		return errors.New("backup: not an upgrade's switch")
	}
	target := ""
	for _, m := range dd.Snapshot.Mounts {
		if m.Source == sw.Volume {
			target = m.Target
		}
	}
	// The image the version before this one ran, not the one last saved on the service, which
	// may never have been deployed.
	var oldImage string
	if err := tx.QueryRowContext(ctx, `SELECT json_extract(snapshot_json, '$.image_ref') FROM deploys WHERE service_id = ? AND id <> ? AND committed_at IS NOT NULL
		ORDER BY committed_at DESC, id DESC LIMIT 1`, dd.Service, dd.Deploy).Scan(&oldImage); err != nil {
		return err
	}
	// An upgrade's new volume has no old account of the explorer; an undo keeps what
	// BeforeStart found in the volume it goes back to.
	if sw.Reason == deploy.SwitchUpgrade {
		if _, err := tx.ExecContext(ctx, `UPDATE databases SET reader_kept = 0 WHERE service_id = ?`, dd.Service); err != nil {
			return err
		}
	}
	for _, q := range []struct {
		query string
		args  []any
	}{
		{`UPDATE databases SET engine_version = ? WHERE service_id = ?`, []any{sw.ToVersion, dd.Service}},
		{`UPDATE services SET image_ref = ? WHERE id = ?`, []any{dd.Snapshot.ImageRef, dd.Service}},
		{`UPDATE service_volumes SET target = ? WHERE service_id = ? AND kind = 'volume' AND name = ?`, []any{target, dd.Service, sw.Volume}},
		{`UPDATE spare_volumes SET engine_version = ? WHERE service_id = ? AND volume = ? AND part = ?`, []any{sw.FromVersion, dd.Service, sw.Volume, sw.FromPart}},
		{`UPDATE volume_switches SET from_image = ?, to_target = ?, from_version = ?, to_version = ?,
			backup_id = (SELECT id FROM backups WHERE job_id = ? AND kind = 'pre_upgrade' AND state = 'verified') WHERE deploy_id = ?`,
			[]any{oldImage, target, sw.FromVersion, sw.ToVersion, dd.Job, dd.Deploy}},
	} {
		if _, err := tx.ExecContext(ctx, q.query, q.args...); err != nil {
			return err
		}
	}
	return nil
}

// HelpersGone removes every database helper of the service and returns nil only when none is
// left (deploy.DataHooks).
func (d *Deps) HelpersGone(ctx context.Context, service int64) error {
	ops, err := d.convertOps()
	if err != nil {
		return err
	}
	_, err = ops.ConvertEnd(ctx, agentops.ConvertEndArgs{Service: service})
	return err
}

// Convert is the convert stage (deploy.DataHooks). On any error the new volume's row is failed,
// so that it is cleaned up, and no helper is left or, when that cannot be confirmed, nothing
// of the service is started until it is.
func (r *Runner) Convert(ctx context.Context, dd deploy.DataDeploy) (err error) {
	defer func() { err = opError(err) }()
	d := r.d
	sw := dd.Snapshot.Switch
	if sw == nil || sw.Reason != deploy.SwitchUpgrade {
		return errors.New("this is not an upgrade")
	}
	ops, err := d.convertOps()
	if err != nil {
		return err
	}
	info, err := databases.Lookup(ctx, d.DB.R, dd.Service)
	if err != nil {
		return errors.New("the database no longer exists")
	}
	newEnv := map[string]string{}
	for _, v := range dd.Input.Env {
		newEnv[v.Name] = v.Value
	}
	if err := deploy.CheckPGData(info.Engine, newEnv); err != nil {
		return err
	}
	version, err := d.engineVersion(ctx, dd.Service)
	if err != nil {
		return err
	}
	from, to, err := databases.UpgradeOf(info.Engine, version)
	if err != nil {
		return err
	}
	if from.Version != sw.FromVersion || to.Version != sw.ToVersion || dd.Snapshot.ImageRef != to.Image {
		return errors.New("the database or ServerDock changed since the upgrade was queued: start it again")
	}
	var oldImage sql.NullString
	if err := d.DB.R.QueryRowContext(ctx, `SELECT d.image_id FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, dd.Service).Scan(&oldImage); err != nil || oldImage.String == "" {
		return errors.New("the image the database runs is not known: deploy it once, then upgrade")
	}
	oldName, err := deploy.DockerVolumeName(dd.Input.Instance, dd.Service, sw.Volume, sw.FromPart)
	if err != nil {
		return err
	}
	newName, err := deploy.DockerVolumeName(dd.Input.Instance, dd.Service, sw.Volume, sw.ToPart)
	if err != nil {
		return err
	}

	// The target and today's variables. The new side gets what the new container gets.
	p, _, err := r.prepareTarget(ctx, dd.Service, 0)
	if err != nil {
		return err
	}
	oldSpec, err := dumpSpec(p, false)
	if err != nil {
		return err
	}
	oldSpec.SizeCmd, oldSpec.LockCmd = nil, nil
	newP := p
	newP.env = newEnv
	newSpec, err := dumpSpec(newP, true)
	if err != nil {
		return err
	}
	if info.Engine == databases.Postgres {
		newSpec.Cmd = agentops.PostgresEmptyLoadCmd(info.User, info.DBName)
	}
	if info.Engine == databases.MySQL {
		// The load is not replicated and is not written a second time, into the binary log.
		newSpec.Cmd = []string{"mysql", "--init-command=SET SESSION sql_log_bin=0", "-uroot", info.DBName}
	}
	// With no earlier copy to tell the size, the parts are the largest there are.
	estimate := d.lastSize(ctx, dd.Service)
	if estimate == 0 {
		estimate = stream.MaxCopy
	}

	// Nothing else may have either volume open.
	if err := d.HelpersGone(ctx, dd.Service); err != nil {
		return err
	}
	// What an earlier try left.
	if err := deploy.CleanSpares(ctx, d.DB, d.cleanOps(), dd.Input.Instance, []int64{dd.Service}, nil, d.Log); err != nil {
		return err
	}
	settle := func(query string, args ...any) error {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_, err := d.DB.W.ExecContext(cctx, query, args...)
		return err
	}
	// The row comes before the volume: a volume nobody records is never removed.
	now := d.Now().UTC().Format(timeLayout)
	res, err := d.DB.W.ExecContext(ctx, `INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, engine_version, job_id, created_at, since)
		VALUES (?, ?, ?, 'filling', 'upgrade', ?, ?, ?, ?, ?)`, dd.Service, sw.Volume, sw.ToPart, to.DataDir, to.Version, dd.Job, now, now)
	if err != nil {
		return fmt.Errorf("the new volume could not be recorded: %w", err)
	}
	spare, _ := res.LastInsertId()
	if err := ops.VolumeCreateNew(ctx, newName, dd.Service); err != nil {
		if agentops.IsCode(err, agent.CodeConflict) || agentops.IsCode(err, agent.CodePolicy) || agentops.IsCode(err, agent.CodeRefusedUnowned) {
			// Not ours: the row must not get it removed.
			_ = settle(`DELETE FROM spare_volumes WHERE id = ? AND state = 'filling'`, spare)
		} else {
			_ = settle(`UPDATE spare_volumes SET state = 'failed', error = 'the upgrade failed', since = ? WHERE id = ? AND state = 'filling'`, now, spare)
		}
		return err
	}
	defer func() {
		if err != nil {
			if serr := settle(`UPDATE spare_volumes SET state = 'failed', error = 'the upgrade failed', since = ? WHERE id = ? AND state = 'filling'`, d.Now().UTC().Format(timeLayout), spare); serr != nil {
				d.Log.Warn("the new volume of a failed upgrade could not be marked for removal", "service", dd.Service, "err", serr.Error())
			}
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
			defer cancel()
			if herr := d.HelpersGone(cctx, dd.Service); herr != nil {
				d.Log.Warn("a helper of a failed upgrade is not confirmed gone", "service", dd.Service, "err", agent.CleanText(herr.Error(), 160))
			}
		}
	}()

	backup, key, err := r.newUpgradeCopy(ctx, dd, info, p, version)
	if err != nil {
		return err
	}
	fail := d.failBackup(ctx, backup)
	dataKey, wrapped, err := d.newDataKey(key)
	if err != nil {
		_, err = fail(err.Error())
		return err
	}
	start := func(volume, image, ver string, env map[string]string, fresh bool) error {
		a := agentops.ConvertStartArgs{Deploy: dd.Deploy, Service: dd.Service, Volume: volume, Image: image, Version: ver, Engine: info.Engine,
			MemoryMB: dd.Input.MemoryMB, Env: agentops.Hide(checkEnv(info, env)), New: fresh}
		switch info.Engine {
		case databases.MySQL: // an event would change rows while they are counted
			// What a person persisted is not loaded: a persisted event_scheduler=ON or
			// max_execution_time would change or end the count.
			a.Command = agentops.Hide([]string{"mysqld", "--persisted-globals-load=OFF", "--event-scheduler=OFF", "--general-log=OFF", "--slow-query-log=OFF"})
		case databases.Redis: // --save "": nothing rewrites the file that is compared
			a.Command = agentops.Hide([]string{"redis-server", "--requirepass", env["REDIS_PASSWORD"], "--appendonly", "no", "--save", ""})
		}
		if info.Engine == databases.Redis {
			// The helper's readiness check reads the password from its environment.
			a.Env = agentops.Hide([]string{"REDIS_PASSWORD=" + env["REDIS_PASSWORD"]})
		}
		_, err := ops.ConvertStart(ctx, a)
		return err
	}
	end := func() error {
		_, err := ops.ConvertEnd(ctx, agentops.ConvertEndArgs{Service: dd.Service, Deploy: dd.Deploy})
		return err
	}

	if err := start(oldName, oldImage.String, from.Version, p.env, false); err != nil {
		_, err = fail("the old version did not start: " + r.clean(p, err))
		return err
	}
	deploy.PausePoint("convert_dump:before")
	old, err := ops.ConvertDump(ctx, agentops.ConvertDumpArgs{Deploy: dd.Deploy, Service: dd.Service, Target: p.target.Args, Key: key,
		DataKey: agentops.Hide(dataKey), Wrapped: wrapped, Dump: agentops.Hide(oldSpec), Estimate: estimate})
	if err != nil {
		// The object may be at the target without having passed its check.
		r.deleteObject(context.WithoutCancel(ctx), p.target, key)
		_, err = fail("the copy before the upgrade failed: " + r.clean(p, err))
		return err
	}
	deploy.PausePoint("convert_dump:after")
	if err := d.verifiedBackup(ctx, backup, old.Backup); err != nil {
		return err
	}
	deploy.PausePoint("convert_backup:after")
	if err := end(); err != nil {
		return err
	}
	if err := start(newName, dd.ImageID, to.Version, newEnv, true); err != nil {
		return fmt.Errorf("the new version did not start: %s", r.clean(newP, err))
	}
	deploy.PausePoint("convert_load:before")
	loaded, err := ops.ConvertLoad(ctx, agentops.ConvertLoadArgs{Deploy: dd.Deploy, Service: dd.Service, Target: p.target.Args, Key: key,
		DataKey: agentops.Hide(dataKey), DumpBytes: old.Backup.DumpBytes, DumpSHA256: old.Backup.DumpSHA256, RawBytes: old.Backup.RawBytes, Dump: agentops.Hide(newSpec)})
	if err != nil {
		return fmt.Errorf("the data did not load into version %s: %s", to.Version, r.clean(newP, err))
	}
	deploy.PausePoint("convert_load:after")
	if loaded.Compare != old.Compare {
		if info.Engine == databases.Redis {
			return errors.New("the file in the new volume is not the one the old version wrote")
		}
		return fmt.Errorf("version %s does not hold what version %s holds: %d tables with %d rows before, %d with %d after",
			to.Version, from.Version, old.Compare.Items, old.Compare.Rows, loaded.Compare.Items, loaded.Compare.Rows)
	}
	deploy.PausePoint("convert_compare:after")
	return end()
}

// newUpgradeCopy records the pre_upgrade backup that the old helper makes and returns its
// object key.
func (r *Runner) newUpgradeCopy(ctx context.Context, dd deploy.DataDeploy, info databases.Info, p prepared, version string) (int64, string, error) {
	d := r.d
	now := d.Now()
	key := p.target.Prefix + objectKey(prepared{info: databases.Info{Ref: info.Ref}}, "pre_upgrade", now)
	id, err := d.insertBackup(ctx, dd.Service, info.Ref, info.Engine, "pre_upgrade", key, version, dd.Job, now)
	if err != nil {
		return 0, "", err
	}
	// The target that was prepared, whatever the service's choice says by now.
	if _, err := d.DB.W.ExecContext(ctx, `UPDATE backups SET target_id = ? WHERE id = ?`, p.target.ID, id); err != nil {
		return 0, "", err
	}
	return id, key, nil
}

// cleanOps lets CleanSpares remove volumes through Ops.
func (d *Deps) cleanOps() interface {
	VolumeRemove(ctx context.Context, name string, service int64) error
} {
	ops, ok := d.Ops.(interface {
		VolumeRemove(ctx context.Context, name string, service int64) error
	})
	if !ok {
		return noRemove{}
	}
	return ops
}

type noRemove struct{}

func (noRemove) VolumeRemove(context.Context, string, int64) error {
	return errors.New("volumes cannot be removed")
}
