package volumes

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Putting another volume in use, and the volumes kept beside (plan 0042). The switch itself is
// a deploy: a failed health check leaves everything as it was.

// SwitchIn is the input of volumes.switch.
type SwitchIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Volume  string `json:"volume"`
	To      int64  `json:"to" doc:"the id of a ready, kept or found volume, from volumes.list"`
}

// Validate implements actions.Validator.
func (in SwitchIn) Validate() error {
	if in.To < 1 {
		return errors.New("to must be a volume's id")
	}
	return VolumeIn{in.Service, in.Volume}.Validate()
}

// SpareIn is the input of volumes.remove_kept.
type SpareIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Spare   int64  `json:"spare" doc:"the id of a ready or kept volume, from volumes.list"`
}

// Validate implements actions.Validator.
func (in SpareIn) Validate() error {
	if in.Spare < 1 {
		return errors.New("spare must be a volume's id")
	}
	return ServiceIn{in.Service}.Validate()
}

// SwitchOut says the switch was queued.
type SwitchOut struct {
	Service string `json:"service"`
	Deploy  int    `json:"deploy" doc:"the deploy's number: follow it like any deploy"`
	Job     int64  `json:"job"`
	Status  string `json:"status" doc:"queued"`
	Note    string `json:"note,omitempty" doc:"for a database: the lines of switch_notes, as one text"`
}

// OKOut is the output of volumes.remove_kept.
type OKOut struct {
	Removed bool `json:"removed"`
}

func (d *Deps) queueSwitch(ctx context.Context, c actions.Call, in SwitchIn) (SwitchOut, error) {
	id, err := d.serviceID(ctx, in.Service)
	if err != nil {
		return SwitchOut{}, err
	}
	v, err := d.load(ctx, d.DB.R, id, in.Volume)
	if err != nil {
		return SwitchOut{}, err
	}
	var part, state, reason string
	var version, mark sql.NullString
	err = d.DB.R.QueryRowContext(ctx, `SELECT part, state, reason, engine_version, error FROM spare_volumes WHERE id = ? AND service_id = ? AND volume = ? AND state IN ('ready', 'kept', 'found')`, in.To, id, in.Volume).
		Scan(&part, &state, &reason, &version, &mark)
	if errors.Is(err, sql.ErrNoRows) {
		return SwitchOut{}, actions.NotFound("the volume has no ready, kept or found copy with that id")
	}
	if err != nil {
		return SwitchOut{}, err
	}
	if name, err := d.Running(ctx, id); err != nil {
		return SwitchOut{}, err
	} else if name != "" {
		return SwitchOut{}, actions.Conflict("%s is running: wait for its end, or stop it", name)
	}
	if mark.String == store.VolumeWasFilling {
		return SwitchOut{}, actions.Conflict("that volume was still being filled when the state of ServerDock was saved, so it may hold only part of the data: it is not put in use")
	}
	other, err := d.otherVersion(ctx, id, v, in.To, part, state, reason, version.String)
	if err != nil {
		return SwitchOut{}, err
	}
	why := deploy.SwitchUndo
	if state == "ready" && (reason == deploy.SwitchRestore || reason == spareLoad) {
		why = deploy.SwitchRestore
	}
	raw, live, err := deploy.SwitchSnapshot(ctx, d.DB, d.Box, id, deploy.DataSwitch{Reason: why, Volume: in.Volume, FromPart: v.part, ToPart: part})
	if err != nil {
		return SwitchOut{}, err
	}
	if other.Version != "" { // its own version's image runs it
		sw := deploy.DataSwitch{Reason: deploy.SwitchUndo, Volume: in.Volume, FromPart: v.part, ToPart: part, FromVersion: v.version, ToVersion: other.Version}
		if raw, live, err = deploy.SwitchSnapshot(ctx, d.DB, d.Box, id, sw); err != nil {
			return SwitchOut{}, err
		}
		if raw, err = deploy.Retarget(raw, other.Image, "", "", other.DataDir); err != nil {
			return SwitchOut{}, err
		}
	}
	q, err := d.Jobs.EnqueueDataDeploy(ctx, jobs.NewDataDeploy{ServiceID: id, Snapshot: raw, Actor: jobs.ActorOf(c.Actor), Confirm: in.Service,
		InTx: func(ctx context.Context, tx *sql.Tx) error {
			if err := deploy.RestoreRefusal(ctx, tx, id, c.Actor); err != nil {
				return err
			}
			var still int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM services s, spare_volumes x WHERE s.id = ? AND s.active_deploy_id = ? AND x.id = ? AND x.state = ? AND x.error IS NOT ?`, id, live, in.To, state, beingRemoved).Scan(&still); err != nil {
				return err
			}
			if still != 1 {
				return actions.Conflict("the app or the volume changed while this was being queued; try again")
			}
			return nil
		}})
	for _, busy := range []error{jobs.ErrServiceBusy, jobs.ErrServiceDeleting, jobs.ErrDataSwitching} {
		if errors.Is(err, busy) {
			return SwitchOut{}, actions.Conflict("%s", strings.TrimPrefix(err.Error(), "jobs: "))
		}
	}
	if err != nil {
		return SwitchOut{}, err
	}
	out := SwitchOut{Service: in.Service, Deploy: q.Number, Job: q.JobID, Status: "queued"}
	if v.engine != "" {
		pooler, _ := deploy.PoolerNotes(ctx, d.DB.R, id) // queued by now: never an error for a note
		out.Note = strings.Join(append(deploy.SwitchNotes(v.engine, "", "", ""), pooler...), " ")
	}
	return out, nil
}

// otherVersion is the version to run a database's volume with when it is not the present one,
// and the zero value when it is. A volume of a version that cannot be told is refused: the
// wrong version converts the files for good, or does not start.
func (d *Deps) otherVersion(ctx context.Context, service int64, v volume, spare int64, part, state, reason, recorded string) (databases.EngineVersion, error) {
	var none databases.EngineVersion
	if v.engine == "" || v.version == "" {
		return none, nil
	}
	name, err := deploy.DockerVolumeName(d.Instance, service, v.name, part)
	if err != nil {
		return none, err
	}
	if recorded == "" {
		if d.Version == nil {
			return none, actions.Unavailable("the local agent is not available")
		}
		if recorded, err = d.Version(ctx, service, name, ""); err != nil {
			return none, actions.Unavailable("Docker could not read which version that volume holds: try again")
		}
		if recorded == "" {
			return none, actions.Conflict("ServerDock cannot tell which version of %s that volume holds, so it does not start it. Keep the volume in use (volumes.keep_current) and copy what you need out of the Docker volume %s by hand", v.engine, name)
		}
		if _, err := d.DB.W.ExecContext(ctx, `UPDATE spare_volumes SET engine_version = ? WHERE id = ?`, recorded, spare); err != nil {
			return none, err
		}
	}
	if recorded == v.version {
		return none, nil
	}
	// A kept volume of an upgrade is reached by databases.upgrade_undo. A found one has no
	// record of an upgrade, and neither has one an upgrade did not commit.
	if state != "found" && !(state == "ready" && reason == deploy.SwitchUpgrade) {
		return none, actions.Conflict("that volume holds version %s and the database runs version %s: use databases.upgrade_undo", recorded, v.version)
	}
	for _, o := range databases.Versions(v.engine) {
		if o.Version == recorded {
			return o, nil
		}
	}
	return none, actions.Conflict("that volume holds version %s, which ServerDock does not run", recorded)
}

// CommitSwitch records a switch in the deploy's commit transaction: the service mounts the new
// part, and the old volume is kept.
func (d *Deps) CommitSwitch(ctx context.Context, tx *sql.Tx, dd deploy.DataDeploy) error {
	sw := dd.Snapshot.Switch
	if sw == nil {
		return errors.New("volumes: not a data deploy")
	}
	var target string
	if err := tx.QueryRowContext(ctx, `SELECT target FROM service_volumes WHERE service_id = ? AND kind = 'volume' AND name = ? AND part = ?`, dd.Service, sw.Volume, sw.FromPart).Scan(&target); err != nil {
		return fmt.Errorf("volumes: the volume that was switched from: %w", err)
	}
	now := d.Now().UTC().Format(timeLayout)
	for _, q := range []struct {
		query string
		args  []any
	}{
		{`UPDATE service_volumes SET part = ? WHERE service_id = ? AND kind = 'volume' AND name = ?`, []any{sw.ToPart, dd.Service, sw.Volume}},
		{`DELETE FROM spare_volumes WHERE service_id = ? AND volume = ? AND part = ?`, []any{dd.Service, sw.Volume, sw.ToPart}},
		{`INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, engine_version, created_at, since)
			VALUES (?, ?, ?, 'kept', ?, ?, (SELECT engine_version FROM databases WHERE service_id = ?), ?, ?)
			ON CONFLICT(service_id, volume, part) DO UPDATE SET state = 'kept', reason = excluded.reason, engine_version = excluded.engine_version, error = NULL, job_id = NULL, since = excluded.since`,
			[]any{dd.Service, sw.Volume, sw.FromPart, sw.Reason, target, dd.Service, now, now}},
		{`INSERT INTO volume_switches(service_id, volume, reason, from_part, to_part, from_target, to_target, from_image, to_image, deploy_id, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			[]any{dd.Service, sw.Volume, sw.Reason, sw.FromPart, sw.ToPart, target, target, dd.Snapshot.ImageRef, dd.Snapshot.ImageRef, dd.Deploy, now}},
	} {
		if _, err := tx.ExecContext(ctx, q.query, q.args...); err != nil {
			return err
		}
	}
	return nil
}

// Committed queues a housekeeping pass, whose state archive then knows the new volume.
func (d *Deps) Committed(ctx context.Context, _ deploy.DataDeploy) error {
	_, _, err := d.Jobs.EnqueueSystem(ctx, jobs.KindHousekeeping, d.Now())
	return err
}

// beingRemoved marks a spare row whose volume is being removed: no switch goes to it. It stays
// after a crash, and removing it again is still allowed.
const beingRemoved = store.VolumeBeingRemoved

func (d *Deps) removeKept(ctx context.Context, in SpareIn) (OKOut, error) {
	id, err := d.serviceID(ctx, in.Service)
	if err != nil {
		return OKOut{}, err
	}
	// The server first (lock order); this may wait a minute for its sync.
	ctx, done, err := d.on(ctx, id)
	if err != nil {
		return OKOut{}, err
	}
	defer done()
	// Not waited for: a copy holds it for hours, and the deletion that was confirmed must not
	// happen then, unasked.
	unlock, ok := d.TryLock(id)
	if !ok {
		return OKOut{}, actions.Conflict("a copy, restore or deploy of this app is running; try again when it has ended")
	}
	defer unlock()
	var volume, part string
	err = d.DB.R.QueryRowContext(ctx, `SELECT volume, part FROM spare_volumes x WHERE id = ? AND service_id = ? AND state IN ('ready', 'kept')
		AND NOT EXISTS (SELECT 1 FROM service_volumes v WHERE v.service_id = x.service_id AND v.kind = 'volume' AND v.name = x.volume AND v.part = x.part)`, in.Spare, id).Scan(&volume, &part)
	if errors.Is(err, sql.ErrNoRows) {
		return OKOut{}, actions.NotFound("the service has no ready or kept volume with that id")
	}
	if err != nil {
		return OKOut{}, err
	}
	// A queued switch may be going to this volume: looked for and the row claimed in one
	// transaction, so that none can be queued while Docker removes it.
	claim := func(tx *sql.Tx) error {
		if err := jobs.RefuseSwitching(ctx, tx, id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE spare_volumes SET error = ? WHERE id = ?`, beingRemoved, in.Spare)
		return err
	}
	if err := d.DB.WriteTx(ctx, claim); errors.Is(err, jobs.ErrDataSwitching) {
		return OKOut{}, actions.Conflict("the data of this app is being switched; try again when that deploy has ended")
	} else if err != nil {
		return OKOut{}, err
	}
	instance, err := d.instanceOf(ctx, id)
	if err != nil {
		return OKOut{}, err
	}
	name, err := deploy.DockerVolumeName(instance, id, volume, part)
	if err != nil {
		return OKOut{}, err
	}
	if err := d.ops(ctx).VolumeRemove(ctx, name, id); err != nil && !agentops.IsCode(err, agent.CodeNotFound) {
		if _, uerr := d.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE spare_volumes SET error = NULL WHERE id = ? AND error = ?`, in.Spare, beingRemoved); uerr != nil {
			d.Log.Error("a volume that could not be removed stays marked", "service", id, "err", uerr.Error())
		}
		return OKOut{}, actions.Conflict("the volume could not be removed: %s", opMessage(err))
	}
	if _, err := d.DB.W.ExecContext(ctx, `DELETE FROM spare_volumes WHERE id = ? AND state IN ('ready', 'kept')`, in.Spare); err != nil {
		return OKOut{}, err
	}
	return OKOut{Removed: true}, nil
}

// removePlan is what remove_kept would delete, with the warning its confirmation shows.
func (d *Deps) removePlan(ctx context.Context, in SpareIn) (actions.Plan, error) {
	id, err := d.serviceID(ctx, in.Service)
	if err != nil {
		return actions.Plan{}, err
	}
	var volume, version string
	var early bool
	err = d.DB.R.QueryRowContext(ctx, `SELECT x.volume, COALESCE(x.engine_version, ''), `+deploy.EarlyWrites+` FROM spare_volumes x WHERE x.id = ? AND x.service_id = ? AND x.state IN ('ready', 'kept')`, in.Spare, id).Scan(&volume, &version, &early)
	if errors.Is(err, sql.ErrNoRows) {
		return actions.Plan{}, actions.NotFound("the service has no ready or kept volume with that id")
	}
	if err != nil {
		return actions.Plan{}, err
	}
	p := actions.Plan{Summary: "Delete a volume of " + volume + " and what it holds. This cannot be undone."}
	if early {
		p.Steps = []string{deploy.EarlyWritesNote(version)}
	}
	return p, nil
}

// keepCurrent answers "which data is right" for found volumes with the one in use: they become
// ordinary kept volumes.
func (d *Deps) keepCurrent(ctx context.Context, in VolumeIn) (VolumeOut, error) {
	id, err := d.serviceID(ctx, in.Service)
	if err != nil {
		return VolumeOut{}, err
	}
	res, err := d.DB.W.ExecContext(ctx, `UPDATE spare_volumes SET state = 'kept', since = ? WHERE service_id = ? AND volume = ? AND state = 'found'`, d.Now().UTC().Format(timeLayout), id, in.Volume)
	if err != nil {
		return VolumeOut{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return VolumeOut{}, actions.NotFound("no found volume waits for a choice")
	}
	return d.volumeOut(ctx, id, in.Volume)
}
