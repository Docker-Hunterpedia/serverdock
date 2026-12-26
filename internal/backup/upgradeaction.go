package backup

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The upgrade of a database to its next major version and the way back (plan 0042, D). Both are
// deploys that switch the data: a failure leaves the old version running on its volume.

// UpgradeIn is the input of databases.upgrade.
type UpgradeIn struct {
	Service string   `json:"service" doc:"<project>/<service> of a database"`
	SkipTry bool     `json:"skip_try,omitempty" doc:"upgrade without a try of this version having passed in the last 7 days"`
	Accept  []string `json:"accept,omitempty" doc:"every line of upgrade_check's losses, which will not come along"`
}

// Validate implements actions.Validator.
func (in UpgradeIn) Validate() error {
	if len(in.Accept) > 1000 {
		return errors.New("accept has too many lines")
	}
	return UpgradeCheckIn{in.Service}.Validate()
}

// UpgradeUndoIn is the input of databases.upgrade_undo.
type UpgradeUndoIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	To      string `json:"to,omitempty" doc:"the version you were told it goes to (databases.get: undo_to); when the way back leads to another, nothing is changed (409 version_changed). Without it, whatever it leads to when the call arrives"`
}

// Validate implements actions.Validator.
func (in UpgradeUndoIn) Validate() error {
	if len(in.To) > 32 {
		return errors.New("to is a version")
	}
	return UpgradeCheckIn{in.Service}.Validate()
}

// UpgradeOut says the deploy was queued.
type UpgradeOut struct {
	Service string `json:"service"`
	From    string `json:"from"`
	To      string `json:"to"`
	Deploy  int    `json:"deploy" doc:"the deploy's number: follow it like any deploy"`
	Job     int64  `json:"job"`
	Status  string `json:"status" doc:"queued"`
	Note    string `json:"note"`
}

type dataQueue interface {
	EnqueueDataDeploy(ctx context.Context, n jobs.NewDataDeploy) (jobs.Enqueued, error)
}

func registerUpgrade(r *actions.Registry, d *Deps) {
	actions.Register(r, actions.Def[UpgradeIn, UpgradeOut]{
		Name: "databases.upgrade", Summary: "Move a database to its next major version. It is down from the start to the end: its data is copied into a new volume of the new version, and the old volume is kept. A failure leaves the old version running. Needs fresh two-factor confirmation and the exact <project>/<service> as Confirm; API tokens are always denied.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, Target: func(in UpgradeIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in UpgradeIn) (UpgradeOut, error) {
			return d.queueUpgrade(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[UpgradeUndoIn, UpgradeOut]{
		Name: "databases.upgrade_undo", Summary: "Go back to the version before the last upgrade, on the volume kept from then; the same again goes forward. No backup is made first. What was written since stays in the other volume. Needs fresh two-factor confirmation and the exact <project>/<service> as Confirm; API tokens are always denied.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, Target: func(in UpgradeUndoIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in UpgradeUndoIn) (UpgradeOut, error) {
			return d.queueUndo(ctx, c, in)
		},
	})
}

// lockService holds the service, so that its kept volumes are not removed meanwhile.
func (d *Deps) lockService(ctx context.Context, service int64) (func(), error) {
	if d.Locks == nil {
		return func() {}, nil
	}
	return d.Locks.Lock(ctx, service)
}

// databaseVolume is the one volume of a database: its name and the present part.
func (d *Deps) databaseVolume(ctx context.Context, service int64) (name, part string, err error) {
	err = d.DB.R.QueryRowContext(ctx, `SELECT name, part FROM service_volumes WHERE service_id = ? AND kind = 'volume' ORDER BY id LIMIT 1`, service).Scan(&name, &part)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", actions.Conflict("the database has no volume")
	}
	return name, part, err
}

func (d *Deps) idle(ctx context.Context, service int64) error {
	name, err := deploy.RunningCommand(ctx, d.DB, service)
	if err != nil {
		return err
	}
	if name != "" {
		return actions.Conflict("%s is running: wait for its end, or stop it", name)
	}
	return nil
}

// queueSwitched queues the data deploy. In its transaction the live version, the data's version
// and the absence of a found volume are looked at again.
func (d *Deps) queueSwitched(ctx context.Context, c actions.Call, ref string, service, live int64, raw []byte, sw deploy.DataSwitch, more func(ctx context.Context, tx *sql.Tx) error) (UpgradeOut, error) {
	queue, ok := d.Jobs.(dataQueue)
	if !ok {
		return UpgradeOut{}, actions.Unavailable("the job queue is not available")
	}
	q, err := queue.EnqueueDataDeploy(ctx, jobs.NewDataDeploy{ServiceID: service, Snapshot: raw, Actor: jobs.ActorOf(c.Actor), Confirm: ref,
		InTx: func(ctx context.Context, tx *sql.Tx) error {
			if err := deploy.RestoreRefusal(ctx, tx, service, c.Actor); err != nil {
				return err
			}
			var still int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM services s JOIN databases x ON x.service_id = s.id WHERE s.id = ? AND s.active_deploy_id = ? AND x.engine_version = ?
				AND NOT EXISTS (SELECT 1 FROM spare_volumes v WHERE v.service_id = s.id AND v.state = 'found')`, service, live, sw.FromVersion).Scan(&still); err != nil {
				return err
			}
			if still != 1 {
				return actions.Conflict("the database changed while this was being queued, or a found volume waits for a choice")
			}
			if more != nil {
				return more(ctx, tx)
			}
			return nil
		}})
	for _, busy := range []error{jobs.ErrServiceBusy, jobs.ErrServiceDeleting, jobs.ErrDataSwitching} {
		if errors.Is(err, busy) {
			return UpgradeOut{}, actions.Conflict("%s", strings.TrimPrefix(err.Error(), "jobs: "))
		}
	}
	if err != nil {
		return UpgradeOut{}, err
	}
	return UpgradeOut{Service: ref, From: sw.FromVersion, To: sw.ToVersion, Deploy: q.Number, Job: q.JobID, Status: "queued"}, nil
}

func (d *Deps) queueUpgrade(ctx context.Context, c actions.Call, in UpgradeIn) (UpgradeOut, error) {
	info, from, to, err := d.upgradable(ctx, in.Service)
	if err != nil {
		return UpgradeOut{}, err
	}
	unlock, err := d.lockService(ctx, info.ServiceID)
	if err != nil {
		return UpgradeOut{}, err
	}
	defer unlock()
	check, err := d.upgradeCheck(ctx, UpgradeCheckIn{in.Service})
	if err != nil {
		return UpgradeOut{}, err
	}
	if len(check.Problems) > 0 {
		return UpgradeOut{}, actions.Conflict("%s", strings.Join(check.Problems, "; "))
	}
	for _, l := range check.Losses {
		if !slices.Contains(in.Accept, l) {
			return UpgradeOut{}, actions.Conflict("this would not come along and is not in accept: %s", l)
		}
	}
	if check.TriedAt == "" && !in.SkipTry {
		return UpgradeOut{}, actions.Conflict("no try of version %s passed in the last 7 days: run databases.upgrade_try, or set skip_try", to.Version)
	}
	if err := d.idle(ctx, info.ServiceID); err != nil {
		return UpgradeOut{}, err
	}
	volume, part, err := d.databaseVolume(ctx, info.ServiceID)
	if err != nil {
		return UpgradeOut{}, err
	}
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return UpgradeOut{}, err
	}
	sw := deploy.DataSwitch{Reason: deploy.SwitchUpgrade, Volume: volume, FromPart: part, ToPart: hex.EncodeToString(b[:]), FromVersion: from.Version, ToVersion: to.Version}
	raw, live, err := deploy.SwitchSnapshot(ctx, d.DB, d.Box, info.ServiceID, sw)
	if err != nil {
		return UpgradeOut{}, err
	}
	// No recorded image: the new one is pulled.
	if raw, err = deploy.Retarget(raw, to.Image, "", "", to.DataDir); err != nil {
		return UpgradeOut{}, err
	}
	out, err := d.queueSwitched(ctx, c, in.Service, info.ServiceID, live, raw, sw, nil)
	pooler, _ := deploy.PoolerNotes(ctx, d.DB.R, info.ServiceID)
	out.Note = strings.Join(append(deploy.UpgradeFacts(info.Engine, from.Version), pooler...), " ")
	return out, err
}

func (d *Deps) queueUndo(ctx context.Context, c actions.Call, in UpgradeUndoIn) (UpgradeOut, error) {
	info, err := d.db(ctx, in.Service)
	if err != nil {
		return UpgradeOut{}, err
	}
	unlock, err := d.lockService(ctx, info.ServiceID)
	if err != nil {
		return UpgradeOut{}, err
	}
	defer unlock()
	if err := d.idle(ctx, info.ServiceID); err != nil {
		return UpgradeOut{}, err
	}
	// The password step and the way back look where the image puts the data.
	if live, err := deploy.Live(ctx, d.DB, d.Box, info.ServiceID); err == nil {
		if err := deploy.CheckPGData(info.Engine, live.Env); err != nil {
			return UpgradeOut{}, actions.Conflict("%s", err)
		}
	}
	var version sql.NullString
	if err := d.DB.R.QueryRowContext(ctx, `SELECT engine_version FROM databases WHERE service_id = ?`, info.ServiceID).Scan(&version); err != nil {
		return UpgradeOut{}, err
	}
	// The other side of the last change of version.
	var volume, otherPart, otherTarget, otherImage, otherVersion, toVersion, at string
	err = d.DB.R.QueryRowContext(ctx, `SELECT volume, from_part, from_target, from_image, from_version, to_version, created_at FROM volume_switches
		WHERE service_id = ? AND reason IN ('upgrade', 'undo') AND from_version IS NOT NULL AND to_version IS NOT NULL ORDER BY id DESC LIMIT 1`, info.ServiceID).
		Scan(&volume, &otherPart, &otherTarget, &otherImage, &otherVersion, &toVersion, &at)
	if errors.Is(err, sql.ErrNoRows) || err == nil && toVersion != version.String {
		return UpgradeOut{}, actions.Conflict("there is no upgrade to undo")
	}
	if err != nil {
		return UpgradeOut{}, err
	}
	if in.To != "" && in.To != otherVersion {
		return UpgradeOut{}, actions.ConflictCode("version_changed", "The way back now leads to version %s, not %s: nothing was changed. Look at it again", otherVersion, in.To)
	}
	name, part, err := d.databaseVolume(ctx, info.ServiceID)
	if err != nil {
		return UpgradeOut{}, err
	}
	kept := func(ctx context.Context, q interface {
		QueryRowContext(context.Context, string, ...any) *sql.Row
	}) error {
		var n int
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM spare_volumes WHERE service_id = ? AND volume = ? AND part = ? AND state IN ('ready', 'kept') AND error IS NOT ? AND error IS NOT ?`,
			info.ServiceID, volume, otherPart, store.VolumeBeingRemoved, store.VolumeWasFilling).Scan(&n); err != nil {
			return err
		}
		if n != 1 || name != volume {
			return actions.Conflict("the volume of version %s was removed: there is no way back", otherVersion)
		}
		return nil
	}
	if err := kept(ctx, d.DB.R); err != nil {
		return UpgradeOut{}, err
	}
	var imageID, digest sql.NullString
	err = d.DB.R.QueryRowContext(ctx, `SELECT image_id, repo_digest FROM deploys WHERE service_id = ? AND committed_at IS NOT NULL AND image_id IS NOT NULL
		AND json_extract(snapshot_json, '$.image_ref') = ? ORDER BY id DESC LIMIT 1`, info.ServiceID, otherImage).Scan(&imageID, &digest)
	// With no such row left (old deploys are pruned) the exact tag is pulled, as an upgrade does.
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return UpgradeOut{}, err
	}
	sw := deploy.DataSwitch{Reason: deploy.SwitchUndo, Volume: volume, FromPart: part, ToPart: otherPart, FromVersion: version.String, ToVersion: otherVersion}
	raw, live, err := deploy.SwitchSnapshot(ctx, d.DB, d.Box, info.ServiceID, sw)
	if err != nil {
		return UpgradeOut{}, err
	}
	if raw, err = deploy.Retarget(raw, otherImage, imageID.String, digest.String, otherTarget); err != nil {
		return UpgradeOut{}, err
	}
	out, err := d.queueSwitched(ctx, c, in.Service, info.ServiceID, live, raw, sw, func(ctx context.Context, tx *sql.Tx) error { return kept(ctx, tx) })
	if err != nil {
		return out, err
	}
	// It is queued by now: a note that cannot be read must not turn that into an error.
	pooler, _ := deploy.PoolerNotes(ctx, d.DB.R, info.ServiceID)
	out.Note = strings.Join(append(deploy.SwitchNotes(info.Engine, at, version.String, otherVersion), pooler...), " ")
	return out, err
}
