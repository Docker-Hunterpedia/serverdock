package deploy

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// This file is what plan 0042 adds to the deploy side: the hooks the tracks fill, the volume
// part, the two guards of a data switch, the convert stage and the volumes found without a
// record.

// DataDeploy is a data deploy as a hook sees it.
type DataDeploy struct {
	Deploy, Job, Service int64
	Snapshot             Snapshot // Snapshot.Switch is set
	ImageID              string   // the image of the new side, once pulled
	// Input is what the new container is made from (its environment holds secrets). It is set
	// for Convert and later.
	Input CreateInput
	// on is the runner of the deploy's own server, for a move's transfer.
	on *Runner
}

// DataHooks are the calls the deploy side makes for plan 0042's tracks. One value is shared by
// the service actions, the runner and the reconciler. A nil function does nothing, except that
// a data deploy is refused without CommitSwitch, and an upgrade without Convert,
// CommitUpgrade and HelpersGone: skipping one would start the app on the wrong data.
type DataHooks struct {
	// CheckQueue refuses a deploy that is being queued (in its transaction), CheckRun the same
	// deploy when it runs, under the service's lock. An error's text is shown to the user.
	CheckQueue func(ctx context.Context, tx *sql.Tx, service int64, snap Snapshot) error
	CheckRun   func(ctx context.Context, service int64, snap Snapshot, img RunImage) error
	// Convert is the convert stage of an upgrade: the old version is stopped, the new one not
	// yet started. Its context has the job's limit, not the 10 minutes before a switch.
	Convert func(ctx context.Context, d DataDeploy) error
	// CommitSwitch records the switch (service_volumes, spare_volumes, volume_switches) in the
	// deploy's commit transaction.
	CommitSwitch func(ctx context.Context, tx *sql.Tx, d DataDeploy) error
	// CommitUpgrade records, in the same transaction, what an upgrade changes of the database
	// (image, command, mount path, engine_version). An upgrade is refused without it.
	CommitUpgrade func(ctx context.Context, tx *sql.Tx, d DataDeploy) error
	// BeforeStart prepares the data of a switch that is no upgrade, after the old version
	// stopped and before the volume is started (a database's passwords).
	BeforeStart func(ctx context.Context, d DataDeploy) error
	// Committed runs after that commit (queue a state backup). It must not block. Until it has
	// returned nil, every resync of this server calls it again: a kill just after the commit
	// loses no state backup.
	Committed func(ctx context.Context, d DataDeploy) error
	// HelpersGone removes the database helpers of a service and returns nil only when none is
	// left. Nothing is started while it fails.
	HelpersGone func(ctx context.Context, service int64) error
	// DeleteFirst names the services that go before this one, in the same delete job (the
	// pooler of a database). A job that waited for another job could wait for ever.
	DeleteFirst func(ctx context.Context, service int64) ([]int64, error)
	// Cloned runs in the clone's transaction for every cloned service.
	Cloned func(ctx context.Context, tx *sql.Tx, source, clone int64, note func(string, ...any)) error
	// CheckClone refuses a clone of a project whose databases this server cannot take again.
	CheckClone func(ctx context.Context, project int64) error
	// Resynced runs after a resync of this server.
	Resynced func(ctx context.Context)
	// MoveSettle runs after a job that worked for a move, once both apps were resynced: the
	// DNS records of the moved names (plan 0046).
	MoveSettle func(ctx context.Context)
	// VolumeVersion is the version of the data in a database's volume, "" when it cannot be
	// told (backup.Deps.VolumeVersion). containerImage is that of the container using it.
	VolumeVersion func(ctx context.Context, service int64, volume, containerImage string) (string, error)
	// MayRun is plan 0046's rule of which app of a move may run (mayrun.go). job is the job
	// that asks, 0 for none. It reads through q, which can be a transaction.
	MayRun func(ctx context.Context, q jobs.RowQuerier, service, job int64) error
	// MoveTransfer is the transfer stage of a deploy with Snapshot.Move (plan 0046): the image
	// is there and the new version not yet started. Its context has the job's limit. release,
	// when not nil, is called when the step that goes live returns, on every way out: after a
	// failure that is before the candidate is removed (mayrun.go still holds the old app back). A deploy of a move is
	// refused without MoveTransfer and MoveCommit.
	MoveTransfer func(ctx context.Context, d DataDeploy) (release func(), err error)
	// MoveRoom asks the two servers of a move for the size of the app's volumes and the free
	// space on the target. moves.plan says it cannot be read without it.
	MoveRoom func(ctx context.Context, service int64, from, to string) MoveRoom
	// MoveEngines names the database engines that the image of a deploy says it carries,
	// asked of the server from ("": this one), as adoption asks it (plan 0046 A8).
	MoveEngines func(ctx context.Context, deploy int64, from string) []string
	// Copies says that MoveTransfer and MoveCommit also run a copy (app_moves.mode), which
	// stops and switches nothing. Without it moves.copy is refused.
	Copies bool
	// MoveCheck is the first thing such a deploy does, before anything is sent to a server:
	// each server it will be given to is still the machine that was confirmed. back says
	// the deploy is the way back.
	MoveCheck func(ctx context.Context, d DataDeploy) (back bool, err error)
	// MoveCommit records the switch of a move, or the way back, in the deploy's commit transaction.
	MoveCommit func(ctx context.Context, tx *sql.Tx, d DataDeploy) error
}

func (h *DataHooks) helpersGone(ctx context.Context, service int64) error {
	if h == nil || h.HelpersGone == nil {
		return nil
	}
	return h.HelpersGone(ctx, service)
}

// dataSwitchingMessage is the refusal of work for a service whose data is being switched.
const dataSwitchingMessage = "the service's data is being switched; try again when that deploy has ended"

// foundVolumeMessage is the refusal of a deploy while a found volume waits for a choice.
const foundVolumeMessage = "ServerDock found newer data of this app that its records do not know. Choose which to use"

// staleDataMessage is why a deploy that was queued before a switch does not run.
const staleDataMessage = "this deploy was made before the data was switched. Deploy again"

// rowReader is the single-row read of *sql.DB and *sql.Tx.
type rowReader interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// volumeName is the Docker name of a service's volume with its hidden part.
func volumeName(instance string, service int64, short, part string) string {
	n := policy.VolumeDockerName(instance, service, short)
	if part != "" {
		n += "." + part
	}
	return n
}

// DockerVolumeName is the Docker name of a volume with its hidden part, checked.
func DockerVolumeName(instance string, service int64, short, part string) (string, error) {
	if len(instance) < 8 {
		return "", errors.New("the install id is not known")
	}
	n := volumeName(instance, service, short, part)
	return n, policy.CheckDataVolumeName(instance, service, n)
}

// foundVolume reports whether the service has a volume that waits for a choice.
func foundVolume(ctx context.Context, q rowReader, service int64) (bool, error) {
	var found bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM spare_volumes WHERE service_id = ? AND state = 'found')`, service).Scan(&found)
	return found, err
}

func (d *svcDeps) queueCheck(ctx context.Context, tx *sql.Tx, service int64, snap Snapshot, by actions.Actor) error {
	if err := checkDatabaseDeploy(ctx, tx, d.Box, service, snap); err != nil {
		return err
	}
	return queueCheck(ctx, tx, d.Hooks, service, snap, by)
}

// queueCheck is what every enqueue of a deploy checks in its transaction.
func queueCheck(ctx context.Context, tx *sql.Tx, h *DataHooks, service int64, snap Snapshot, by actions.Actor) error {
	if err := keptCheck(ctx, tx, service, snap.Strategy); err != nil {
		return err
	}
	if err := portNeeded(ctx, tx, service, snap); err != nil {
		return err
	}
	found, err := foundVolume(ctx, tx, service)
	if err != nil {
		return err
	}
	if found {
		return actions.Conflict("%s", foundVolumeMessage)
	}
	if err := swapRefusal(ctx, tx, service); err != nil {
		return err
	}
	if err := movingRefusal(ctx, tx, service); err != nil {
		return err
	}
	if err := mayRun(ctx, tx, h, service, 0, &by); err != nil {
		return err
	}
	// Plan 0052: a switch of the data and a move need the service running; any other deploy
	// of a stopped service is a way of starting it.
	if snap.Switch != nil || snap.Move != 0 {
		if err := refuseStopped(ctx, tx, service); err != nil {
			return err
		}
	} else if err := mayStart(ctx, tx, service, by, saidStart(ctx)); err != nil {
		return err
	}
	if h != nil && h.CheckQueue != nil {
		return h.CheckQueue(ctx, tx, service, snap)
	}
	return nil
}

// partsMatch reports whether the snapshot still names the volumes the service has: a deploy
// queued before a switch would bring the old data back. The switched volume of a data deploy
// goes from the service's part to another.
func partsMatch(ctx context.Context, q rowReader, service int64, snap Snapshot) (bool, error) {
	for _, m := range snap.Mounts {
		if m.Kind != policy.MountVolume {
			continue
		}
		var part string
		err := q.QueryRowContext(ctx, `SELECT part FROM service_volumes WHERE service_id = ? AND kind = 'volume' AND name = ?`, service, m.Source).Scan(&part)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		want := part
		if sw := snap.Switch; sw != nil && sw.Volume == m.Source {
			if part != sw.FromPart {
				return false, nil
			}
			want = sw.ToPart
		}
		if m.Part != want {
			return false, nil
		}
	}
	return true, nil
}

// RunImage is the image a deploy is about to start, as inspected after the pull.
type RunImage struct {
	ID      string
	Engines map[string]string // agentops.ImageInfo.Engines
}

// checkData is the run-time guard of the data, in the check stage under the service's lock.
func (rn *run) checkData(ctx context.Context, img RunImage) *failure {
	if f := rn.checkDatabaseRun(ctx); f != nil {
		return f
	}
	// A domain or a public port may have been added since the deploy was queued.
	if err := portNeeded(ctx, rn.r.cfg.DB.R, rn.svc.id, rn.snap); err != nil {
		var ue *actions.UserError
		if errors.As(err, &ue) {
			return &failure{code: CodePolicy, msg: ue.Msg}
		}
		return rn.dbFailure(ctx, err)
	}
	h := rn.r.cfg.Hooks
	if err := mayRun(ctx, rn.r.cfg.DB.R, h, rn.svc.id, rn.job.ID, nil); err != nil {
		return &failure{code: CodePolicy, msg: refusal(err)}
	}
	if rn.snap.Move != 0 {
		if h == nil || h.MoveTransfer == nil || h.MoveCommit == nil {
			return &failure{code: CodePolicy, msg: "this ServerDock cannot move an app"}
		}
	}
	if sw := rn.snap.Switch; sw != nil {
		if h == nil || h.CommitSwitch == nil || (sw.Reason == SwitchUpgrade && (h.Convert == nil || h.HelpersGone == nil)) || (sw.ToVersion != "" && h.CommitUpgrade == nil) {
			return &failure{code: CodePolicy, msg: "this ServerDock cannot switch the data of a service"}
		}
	} else {
		found, err := foundVolume(ctx, rn.r.cfg.DB.R, rn.svc.id)
		if err != nil {
			return rn.dbFailure(ctx, err)
		}
		if found {
			return &failure{code: CodePolicy, msg: foundVolumeMessage}
		}
	}
	ok, err := partsMatch(ctx, rn.r.cfg.DB.R, rn.svc.id, rn.snap)
	if err != nil {
		return rn.dbFailure(ctx, err)
	}
	if !ok {
		return &failure{code: CodePolicy, msg: staleDataMessage}
	}
	if h != nil && h.CheckRun != nil {
		if err := h.CheckRun(ctx, rn.svc.id, rn.snap, img); err != nil {
			// A refusal says why: the person cannot act on "refused".
			var ue *actions.UserError
			if errors.As(err, &ue) {
				return &failure{code: CodePolicy, msg: ue.Msg}
			}
			return &failure{code: CodePolicy, msg: rn.opText(err, "refused")}
		}
	}
	return nil
}

func (rn *run) dataDeploy() DataDeploy {
	return DataDeploy{Deploy: rn.deploy, Job: rn.job.ID, Service: rn.svc.id, Snapshot: rn.snap, ImageID: rn.imageID, Input: rn.input, on: rn.r}
}

// helpersFailure stops the deploy while a database helper may still have the data open, and
// flags the service versions_kept so that nothing starts beside it.
func (rn *run) helpersFailure(ctx context.Context) *failure {
	err := rn.r.cfg.Hooks.helpersGone(ctx, rn.svc.id)
	if err == nil {
		return nil
	}
	rn.setAttention(AttentionVersionsKept)
	return &failure{code: CodeDocker, msg: "could not stop the upgrade's helper: " + rn.opText(err, "no answer")}
}

// metaSwitchUnreported is the deploy of a committed switch that Committed has not taken yet. It
// is written in the commit's transaction.
const metaSwitchUnreported = "switch_unreported"

// reportSwitch calls Committed and, once it took it, forgets the deploy.
func reportSwitch(ctx context.Context, db *store.Store, h *DataHooks, d DataDeploy, log *slog.Logger) {
	if h == nil || h.Committed == nil {
		return
	}
	if err := h.Committed(ctx, d); err != nil {
		log.Warn("a data switch is not followed up yet; the next resync tries again", "deploy", d.Deploy, "err", agent.CleanText(err.Error(), 160))
		return
	}
	if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ? AND value = ?`, metaSwitchUnreported, strconv.FormatInt(d.Deploy, 10))
		return err
	}); err != nil {
		log.Warn("a followed-up data switch could not be forgotten", "deploy", d.Deploy, "err", err.Error())
	}
}

// reportMissedSwitch catches up a commit whose Committed was lost (a kill just after it).
func (rc *Reconciler) reportMissedSwitch(ctx context.Context) {
	var d DataDeploy
	var raw string
	var job sql.NullInt64
	var image sql.NullString
	err := rc.cfg.DB.R.QueryRowContext(ctx, `SELECT d.id, d.job_id, d.service_id, d.snapshot_json, d.image_id FROM meta m
		JOIN deploys d ON d.id = CAST(m.value AS INTEGER) WHERE m.key = ?`, metaSwitchUnreported).Scan(&d.Deploy, &job, &d.Service, &raw, &image)
	if errors.Is(err, sql.ErrNoRows) {
		return
	}
	if err == nil {
		d.Snapshot, err = ParseSnapshot(raw)
	}
	if err != nil {
		rc.cfg.Log.Warn("a data switch that was not followed up could not be read", "err", err.Error())
		return
	}
	d.Job, d.ImageID = job.Int64, image.String
	reportSwitch(ctx, rc.cfg.DB, rc.cfg.Hooks, d, rc.cfg.Log)
}

// holdCommands stops the scheduled jobs and one-off commands of the service while its data is
// switched: they have containers of their own on the same volume, and what they write after
// the copy or the stop would be lost. None starts until release is called.
func (rn *run) holdCommands(ctx context.Context) (release func(), f *failure) {
	release = func() {}
	if rn.r.cfg.HoldTasks != nil {
		release = rn.r.cfg.HoldTasks(ctx, rn.svc.id)
	}
	if err := rn.r.endServiceTasks(ctx, rn.svc.id); err != nil {
		release()
		return func() {}, &failure{code: CodeDocker, msg: "a command of the service could not be stopped: " + rn.opText(err, "no answer")}
	}
	return release, nil
}

// convert is the convert stage of an upgrade.
func (rn *run) convert(ctx context.Context) *failure {
	if f := rn.enter(ctx, StageConvert); f != nil {
		return f
	}
	if err := rn.r.cfg.Hooks.Convert(ctx, rn.dataDeploy()); err != nil {
		if ctx.Err() != nil {
			return rn.ctxFailure(ctx)
		}
		return &failure{code: CodeDocker, msg: "the database could not be converted: " + rn.opText(err, "no answer")}
	}
	return rn.leave(ctx, StageConvert, "the data is in the new version's volume")
}

// recordFound writes a found row for every volume with our labels that a container of this
// server uses and no record explains: after a restore of ServerDock's state from an older
// archive, the live data can be in such a volume. It runs before any container is removed. A
// service whose row could not be written is left alone for this pass (nothing of it is removed
// or started); the others go on.
func (p *pass) recordFound(items []*rcItem) {
	instance := p.rc.cfg.Instance
	if len(instance) < 8 {
		return
	}
	for _, it := range items {
		if p.svcs[it.svc] == nil {
			continue
		}
		for _, v := range it.volumes {
			if policy.CheckDataVolumeName(instance, it.svc, v.Name) != nil {
				continue
			}
			short, part, _ := strings.Cut(strings.TrimPrefix(v.Name, policy.VolumePrefix(instance, it.svc)), ".")
			if p.unrecorded[it.svc] {
				break // left alone already: no more is asked or written for it in this pass
			}
			if err := p.rc.insertFound(p.ctx, it, short, part, v.Target); err != nil {
				p.rc.cfg.Log.Warn("a volume the records may not know could not be recorded; nothing of its service is changed until it is", "service", it.svc, "volume", short, "err", err.Error())
				if p.unrecorded == nil {
					p.unrecorded = map[int64]bool{}
				}
				p.unrecorded[it.svc] = true
			}
		}
	}
}

// maxFoundRemote is how many found volumes of one service an enrolled server can make.
const maxFoundRemote = 32

var errTooManyFound = errors.New("the server names more found volumes than are recorded for one service")

// insertFound makes the volume found unless the records explain why this container mounts it:
// it is the service's current volume, or the container's deploy is a recorded one that mounts
// exactly it. A container of a deploy the records do not know (a database put back from an older
// time) may hold the newest data, whatever a spare row of the volume says.
func (rc *Reconciler) insertFound(ctx context.Context, it *rcItem, short, part, target string) error {
	// unexplained is whether the records do not explain the mount and no found row is there.
	unexplained := func(q rowReader) (bool, error) {
		var current, recorded, found bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM service_volumes WHERE service_id = ?1 AND kind = 'volume' AND name = ?2 AND part = ?3),
			EXISTS (SELECT 1 FROM deploys d, json_each(CASE WHEN json_valid(d.snapshot_json) THEN d.snapshot_json ELSE '{}' END, '$.mounts') m
				WHERE d.id = ?4 AND d.service_id = ?1 AND json_extract(m.value, '$.source') = ?2 AND COALESCE(json_extract(m.value, '$.part'), '') = ?3),
			EXISTS (SELECT 1 FROM spare_volumes WHERE service_id = ?1 AND volume = ?2 AND part = ?3 AND state = 'found')`,
			it.svc, short, part, it.deploy).Scan(&current, &recorded, &found); err != nil || current || found {
			return false, err
		}
		if recorded {
			// An older version's container: nothing to say when the volume has its row, or the
			// service no longer has a volume of that name to differ from.
			var known bool
			if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM spare_volumes WHERE service_id = ?1 AND volume = ?2 AND part = ?3)
				OR NOT EXISTS (SELECT 1 FROM service_volumes WHERE service_id = ?1 AND kind = 'volume' AND name = ?2)`,
				it.svc, short, part).Scan(&known); err != nil || known {
				return false, err
			}
		}
		return true, nil
	}
	if need, err := unexplained(rc.cfg.DB.R); err != nil || !need {
		return err
	}
	// An enrolled server is not trusted to name volumes without end. At the cap the volume
	// cannot be recorded, so its service is left alone.
	if rc.cfg.Server != "" {
		var rows int
		if err := rc.cfg.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM spare_volumes WHERE service_id = ? AND state = 'found'`, it.svc).Scan(&rows); err != nil {
			return err
		}
		if rows >= maxFoundRemote {
			return errTooManyFound
		}
	}
	// Asked outside the transaction: it is Docker's work. An unknown version is read again
	// before a switch.
	var version any
	// The version is read by this server's own agent; an enrolled server has no database (B7).
	if rc.cfg.Server == "" && rc.cfg.Hooks != nil && rc.cfg.Hooks.VolumeVersion != nil {
		name, err := DockerVolumeName(rc.cfg.Instance, it.svc, short, part)
		if err != nil {
			return err
		}
		v, err := rc.cfg.Hooks.VolumeVersion(ctx, it.svc, name, it.listed.ImageID)
		if err != nil {
			rc.cfg.Log.Warn("the version of a found volume could not be read", "service", it.svc, "volume", short, "err", agent.CleanText(err.Error(), 160))
		} else if v != "" {
			version = v
		}
	}
	return rc.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if need, err := unexplained(tx); err != nil || !need {
			return err
		}
		now := jobs.FormatTime(time.Now())
		res, err := tx.ExecContext(ctx, `INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, engine_version, created_at, since)
			VALUES (?, ?, ?, 'found', 'found', ?, ?, ?, ?)
			ON CONFLICT(service_id, volume, part) DO UPDATE SET state = 'found', reason = 'found', error = NULL, job_id = NULL,
				engine_version = COALESCE(excluded.engine_version, engine_version), since = excluded.since
			WHERE state <> 'found'`, it.svc, short, part, agent.CleanText(target, 256), version, now, now)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			rc.cfg.Log.Warn("a volume with newer data that the records do not know was found; deploys of its service wait for a choice", "service", it.svc, "volume", short)
		}
		return nil
	})
}

// CleanSpares removes the volume of every failed spare row of the given services of this
// server, and then the row (plan 0042): a restore or an upgrade that failed, or that a crash
// cut off, made it. It keeps too long rather than delete too early: nothing from before a state
// archive was put back is removed, nor a volume named in mounted (those a container listed in
// this pass mounts or mounted). A volume Docker does not let go of keeps its row for the next time.
func CleanSpares(ctx context.Context, db *store.Store, ops interface {
	VolumeRemove(ctx context.Context, name string, service int64) error
}, instance string, services []int64, mounted map[string]bool, log *slog.Logger) error {
	if len(instance) < 8 {
		return nil
	}
	// "" when no archive was ever put back: every row is newer.
	var restored string
	if err := db.R.QueryRowContext(ctx, `SELECT COALESCE((SELECT value FROM meta WHERE key = ?), '')`, statebackup.VolumesRestoredKey).Scan(&restored); err != nil {
		return err
	}
	for _, service := range services {
		// A filling row whose job has ended is a restore or an upgrade that did not finish.
		if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE spare_volumes SET state = 'failed', error = 'it did not finish', since = ? WHERE service_id = ? AND state = 'filling'
				AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.id = spare_volumes.job_id AND j.state IN ('queued', 'running'))`, time.Now().UTC().Format(timeLayout), service)
			return err
		}); err != nil {
			return err
		}
		type spare struct {
			id          int64
			short, part string
		}
		var failed []spare
		rows, err := db.R.QueryContext(ctx, `SELECT x.id, x.volume, x.part FROM spare_volumes x WHERE x.service_id = ? AND x.state = 'failed' AND x.created_at > ? AND x.reason <> 'move' -- those go only with the app (plan 0046)
			AND NOT EXISTS (SELECT 1 FROM service_volumes v WHERE v.service_id = x.service_id AND v.kind = 'volume' AND v.name = x.volume AND v.part = x.part)`, service, restored)
		if err != nil {
			return err
		}
		for rows.Next() {
			var s spare
			if err := rows.Scan(&s.id, &s.short, &s.part); err != nil {
				rows.Close()
				return err
			}
			failed = append(failed, s)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, s := range failed {
			if mounted[volumeName(instance, service, s.short, s.part)] {
				continue
			}
			vctx, cancel := context.WithTimeout(ctx, VolumeRemoveBound)
			err := ops.VolumeRemove(vctx, volumeName(instance, service, s.short, s.part), service)
			cancel()
			if err != nil && !agentops.IsCode(err, agent.CodeNotFound) {
				log.Warn("the volume of a failed restore or upgrade could not be removed yet", "service", service, "volume", s.short, "err", agent.CleanText(err.Error(), 160))
				continue
			}
			if err := db.WriteTx(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `DELETE FROM spare_volumes WHERE id = ? AND state = 'failed'`, s.id)
				return err
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// keepNewData makes the volume of an upgrade one that nothing removes by itself, before the new
// version starts on it: an app may write to it before the deploy commits (plan 0042, D).
func (rn *run) keepNewData(ctx context.Context) *failure {
	sw := rn.snap.Switch
	if sw == nil || sw.Reason != SwitchUpgrade {
		return nil
	}
	err := rn.r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE spare_volumes SET state = 'ready' WHERE service_id = ? AND volume = ? AND part = ? AND state = 'filling'`, rn.svc.id, sw.Volume, sw.ToPart)
		return err
	})
	return rn.dbFailure(ctx, err)
}

// PausePoint marks a step inside a data hook for the kill tests, as pausePoint does a stage
// of a deploy: nothing in a shipped build.
func PausePoint(name string) { pausePoint(name) }
