package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0046 A: moves.move makes the new app and queues its first deploy; that deploy's
// transfer stage stops the old app and copies the data, and its commit is the switch. The old
// app's volumes are only ever read.

// commandWait is how long a running scheduled job or one-off command is waited for, with the
// app still up, before the move gives up.
const commandWait = 10 * time.Minute

// MoveOut says the move was queued.
type MoveOut struct {
	Move    int64  `json:"move"`
	Service string `json:"service" doc:"the new app: follow its deploy like any other"`
	Deploy  int    `json:"deploy,omitempty"`
	Build   int    `json:"build,omitempty" doc:"an app that is built again: the new app's build, whose end queues the deploy"`
	Job     int64  `json:"job"`
}

// nextMove is the BuildNext kind of a move's build.
const nextMove = "app_move"

// moveQueue is the scheduler's data deploy and build inside a transaction.
type moveQueue interface {
	EnqueueBuildTx(ctx context.Context, tx *sql.Tx, n jobs.NewBuild) (jobs.BuildEnqueued, error)
	EnqueueDataDeployTx(ctx context.Context, tx *sql.Tx, n jobs.NewDataDeploy) (jobs.Enqueued, error)
	Notify()
}

func (d *svcDeps) startMove(ctx context.Context, c actions.Call, in MoveIn) (MoveOut, error) {
	if in.mode() != modeMove {
		return MoveOut{}, actions.InvalidInput("moves.move moves: use moves.copy for a copy")
	}
	return d.queueRun(ctx, c, in)
}

func (d *svcDeps) startCopy(ctx context.Context, c actions.Call, in CopyIn) (MoveOut, error) {
	// A move's transfer would stop the original: a copy waits for its own.
	if d.Hooks == nil || !d.Hooks.Copies {
		return MoveOut{}, actions.Unavailable("copying an app is not built yet")
	}
	return d.queueRun(ctx, c, in.move())
}

// queueRun queues a move or a copy that the plan has nothing against.
func (d *svcDeps) queueRun(ctx context.Context, c actions.Call, in MoveIn) (MoveOut, error) {
	var out MoveOut
	queue, ok := d.Jobs.(moveQueue)
	if !ok || d.Box == nil || d.Hooks == nil || d.Hooks.MoveTransfer == nil {
		return out, actions.Unavailable("moving apps is not available on this server")
	}
	plan, err := d.planMove(ctx, c, in)
	if err != nil {
		return out, err
	}
	if !plan.Ready {
		return out, actions.Conflict("%s", plan.Blocks[0])
	}
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := stillAdmin(ctx, tx, c.Actor); err != nil {
			return err
		}
		// Judged again here: what was read before the transaction may have changed.
		again, s, err := d.judgeMove(ctx, tx, in, 0)
		if err != nil {
			return err
		}
		if len(again.Blocks) > 0 {
			return actions.Conflict("%s", again.Blocks[0])
		}
		// The servers had nothing against it, asked above: so this is the plan as it is now.
		again.Ready = true
		now := movePlanHash(again, s, in.KeepName)
		if s.mode == modeCopy {
			if err := d.copyContents(ctx, tx, &again, s); err != nil {
				return err
			}
			if len(again.Blocks) > 0 {
				return actions.Conflict("%s", again.Blocks[0])
			}
			now = copyPlanHash(again, s)
		}
		if in.Plan != now {
			return errPlanChanged()
		}
		for _, t := range again.Ticks {
			accepted := false
			for _, k := range in.Accept {
				accepted = accepted || k == t.Key
			}
			if !accepted {
				return actions.Conflict("tick %q first: %s", t.Key, t.Text)
			}
		}
		// A copy takes no name along.
		if s.mode == modeMove {
			if err := d.moveTrust(ctx, tx, s.app, s.to, in.AcceptNames); err != nil {
				return err
			}
		}
		return d.queueMove(ctx, tx, c, queue, in, s, &out)
	})
	if err != nil {
		if errors.Is(err, jobs.ErrInvalid) {
			return MoveOut{}, actions.InvalidInput("%v", err)
		}
		return MoveOut{}, err
	}
	queue.Notify()
	d.ensureRoutes(ctx)
	d.recordMove(ctx, out.Job)
	return out, nil
}

// recordMove is RecordMove for a move just queued: it is queued either way.
func (d *svcDeps) recordMove(ctx context.Context, job int64) {
	if err := RecordMove(context.WithoutCancel(ctx), d.DB, d.Audit, job, true); err != nil && d.Log != nil {
		d.Log.Warn("the audit log could not be written for a move", "job", job, "err", err.Error())
	}
}

// queueMove writes, in one transaction, the new app, the move's row and its job: no moment has
// one without the others.
func (d *svcDeps) queueMove(ctx context.Context, tx *sql.Tx, c actions.Call, queue moveQueue, in MoveIn, s moveSubject, out *MoveOut) error {
	now := d.stamp()
	project := s.newProject
	if project == 0 {
		res, err := tx.ExecContext(ctx, `INSERT INTO projects(name, created_at, server_name) VALUES (?, ?, ?)`, s.newName, now, nullStr(s.to))
		if err != nil {
			return err
		}
		if project, err = res.LastInsertId(); err != nil {
			return err
		}
		// The app deploys before any swap of names, so a new project gets both sets now.
		if err := d.copyShared(ctx, tx, c.Actor, s.projectID, project, sharedScopes, s.secrets, nil, func(string, ...any) {}); err != nil {
			return err
		}
	}
	// A move ends with one app less, so it may stand one over the limit while it runs; a
	// copy adds one for good.
	var apps int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM services`).Scan(&apps); err != nil {
		return err
	}
	if s.mode == modeMove {
		apps--
	}
	if err := policy.CheckServiceCount(apps); err != nil {
		return actions.Conflict("%v", err)
	}
	// A move deploys, and the row it makes is the new app's, so the old app is asked here
	// (plan 0074). A copy only reads it.
	if s.mode == modeMove {
		if err := jobs.RefuseLocked(ctx, tx, s.app, "deploy", false); err != nil {
			return err
		}
	}
	id, err := d.copyApp(ctx, tx, c, s, project, now)
	if err != nil {
		return err
	}
	// The card of a move that keeps the name stands where it stood.
	if in.KeepName {
		if _, err := tx.ExecContext(ctx, `INSERT INTO service_positions(service_id, x, y) SELECT ?, x, y FROM service_positions WHERE service_id = ?`, id, s.app); err != nil {
			return err
		}
	}
	ref := s.newName + "/" + s.name
	choices, err := json.Marshal(struct {
		Accept  []string `json:"accept,omitempty"`
		Secrets string   `json:"secrets,omitempty"`
		// FromProject outlives the old app: its siblings are moved to the same project.
		FromProject int64 `json:"from_project"`
	}{in.Accept, in.Secrets, s.projectID})
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO app_moves(mode, from_service_id, from_ref, from_server, from_instance, from_cert_serial, from_deploy_id,
			to_service_id, to_ref, to_server, to_instance, to_cert_serial, state, choices_json, max_hold_min, actor_kind, actor_id, created_at, swap_names)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'preparing', ?, ?, ?, ?, ?, ?)`,
		s.mode, s.app, s.project+"/"+s.name, nullStr(s.from), nullStr(s.fromPin.instance), nullStr(s.fromPin.serial), s.live,
		id, ref, nullStr(s.to), nullStr(s.toPin.instance), nullStr(s.toPin.serial), string(choices), in.holdMin(), jobs.ActorOf(c.Actor).Kind, jobs.ActorOf(c.Actor).ID, now, in.KeepName)
	if err != nil {
		return err
	}
	if out.Move, err = res.LastInsertId(); err != nil {
		return err
	}
	out.Service = ref
	if s.commit != "" {
		return d.queueMoveBuild(ctx, tx, c, queue, id, s.commit, out)
	}
	r, err := d.load(ctx, tx, ref)
	if err != nil {
		return err
	}
	f, err := loadFrozen(ctx, tx, id)
	if err != nil {
		return err
	}
	snap := d.snapshotOf(r, s.ref, f)
	// The version's serverdock.toml wins over the saved settings, as it does in a redeploy.
	// The new app gets a copy of the file, sealed for it. A built app takes its file from
	// its new build instead (moveBuilt).
	if s.snap.ConfigFileID != 0 && f.configOn(true) {
		snap.ImageID = s.snap.ImageID
		if err := (&PreviewKit{d: d}).fileOf(ctx, tx, s.app, id, s.snap, &snap); err != nil {
			return err
		}
	}
	// After serverdock.toml, which can put them back.
	snap.withoutCommands()
	snap.Move = out.Move
	if err := snap.Validate(); err != nil {
		return actions.InvalidInput("%v", err)
	}
	raw, err := snap.Marshal()
	if err != nil {
		return err
	}
	q, err := queue.EnqueueDataDeployTx(ctx, tx, jobs.NewDataDeploy{ServiceID: id, Snapshot: raw, Actor: jobs.ActorOf(c.Actor), Confirm: in.Service,
		Bind: d.bindMove(out.Move, id)})
	if err != nil {
		return err
	}
	out.Deploy, out.Job = q.Number, q.JobID
	return nil
}

// bindMove records, with the move's deploy, which job and version are its own, and the new
// volumes as being filled before anything makes them.
func (d *svcDeps) bindMove(move, service int64) func(context.Context, *sql.Tx, jobs.Enqueued) error {
	return func(ctx context.Context, tx *sql.Tx, q jobs.Enqueued) error {
		if _, err := tx.ExecContext(ctx, `UPDATE app_moves SET job_id = ?, deploy_id = ? WHERE id = ?`, q.JobID, q.DeployID, move); err != nil {
			return err
		}
		now := d.stamp()
		_, err := tx.ExecContext(ctx, `INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, job_id, created_at, since)
			SELECT service_id, name, '', 'filling', 'move', target, ?, ?, ? FROM service_volumes WHERE service_id = ? AND kind = 'volume' AND detached_at IS NULL`,
			q.JobID, now, now, service)
		return err
	}
}

// queueMoveBuild queues the new app's ordinary build of the old app's recorded commit (0045's
// rule picks the place). Its end queues the move's deploy (moveBuilt), so job_id names the
// build first and the deploy then.
func (d *svcDeps) queueMoveBuild(ctx context.Context, tx *sql.Tx, c actions.Call, queue moveQueue, app int64, commit string, out *MoveOut) error {
	n, err := recordedBuild(ctx, tx, c, app, commit, jobs.BuildNext{Kind: nextMove, ID: out.Move})
	if err != nil {
		return err
	}
	b, err := queue.EnqueueBuildTx(ctx, tx, n)
	if err != nil {
		return err
	}
	out.Build, out.Job = b.Number, b.JobID
	_, err = tx.ExecContext(ctx, `UPDATE app_moves SET job_id = ? WHERE id = ?`, b.JobID, out.Move)
	return err
}

// moveBuilt is the FollowUp of a move's build: in the transaction that ends the good build it
// queues the move's deploy. The build still holds the new app's lock, so no moment has
// neither job, and the image is named by a queued version before the build lets go of it.
func (d *svcDeps) moveBuilt(ctx context.Context, tx *sql.Tx, next jobs.BuildNext, built Built) error {
	queue, ok := d.Jobs.(moveQueue)
	if !ok {
		return errors.New("moving apps is not available on this server")
	}
	var ref, from string
	var job int64
	// A cancel that came first wins: the flag is read in the transaction that would queue.
	err := tx.QueryRowContext(ctx, `SELECT m.to_ref, m.from_ref, m.job_id FROM app_moves m JOIN jobs j ON j.id = m.job_id AND j.cancel_requested = 0
		WHERE m.id = ? AND m.to_service_id = ? AND m.state = 'preparing'`, next.ID, built.Service).Scan(&ref, &from, &job)
	if errors.Is(err, sql.ErrNoRows) {
		return actions.Conflict("the move this build belongs to is not open any more")
	}
	if err != nil {
		return err
	}
	// A machine can have been enrolled again while it was built.
	if err := movePins(ctx, tx, next.ID); err != nil {
		return err
	}
	by, err := d.movePerson(ctx, tx, job)
	if err != nil {
		return err
	}
	r, err := d.load(ctx, tx, ref)
	if err != nil {
		return err
	}
	f, err := loadFrozen(ctx, tx, built.Service)
	if err != nil {
		return err
	}
	if err := f.refuseLost(); err != nil {
		return err
	}
	snap := d.snapshotOf(r, built.Tag, f)
	snap.ImageID, snap.Commit, snap.Move = built.ImageID, built.Commit, next.ID
	// As an ordinary deploy of a build takes its serverdock.toml and folder (queueBuilt).
	if built.Config != 0 && f.configOn(false) {
		if err := d.builtFileHolds(ctx, tx, next.ID, built.Service, built.Config); err != nil {
			return err
		}
		if err := d.applyFile(ctx, built.Service, built.Config, &snap, f, false); err != nil {
			return err
		}
	}
	if built.Folder != "" && snap.Static != nil {
		snap.Static = &StaticSpec{Dir: built.Folder, SPA: snap.Static.SPA}
	}
	// After serverdock.toml, which can put them back.
	snap.withoutCommands()
	if err := snap.Validate(); err != nil {
		return actions.InvalidInput("%v", err)
	}
	raw, err := snap.Marshal()
	if err != nil {
		return err
	}
	if err := portNeeded(ctx, tx, built.Service, snap); err != nil {
		return err
	}
	if err := checkFileRow(ctx, tx, built.Service, snap); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE services SET image_ref = ?, updated_at = ? WHERE id = ?`, built.Tag, d.stamp(), built.Service); err != nil {
		return err
	}
	bind := d.bindMove(next.ID, built.Service)
	_, err = queue.EnqueueDataDeployTx(ctx, tx, jobs.NewDataDeploy{ServiceID: built.Service, Snapshot: raw, Actor: by, Confirm: from, AfterBuild: job,
		Bind: func(ctx context.Context, tx *sql.Tx, q jobs.Enqueued) error {
			if _, err := tx.ExecContext(ctx, `UPDATE builds SET deploy_id = ? WHERE job_id = ?`, q.DeployID, job); err != nil {
				return err
			}
			return bind(ctx, tx, q)
		}})
	return err
}

// movePerson is who the deploy of a built move is queued as: the person of its build job,
// checked again now against the time that job was queued, so a password changed during the
// build still stops the move. A session that has ended since (a sign-out) is left out: the
// queue refuses a job of one, and only an explicit revoke, which cancels the job, is meant to
// stop work.
func (d *svcDeps) movePerson(ctx context.Context, tx *sql.Tx, job int64) (jobs.Actor, error) {
	of, err := jobs.NewStore(d.DB, nil).Get(ctx, job)
	if err != nil {
		return jobs.Actor{}, err
	}
	a, err := of.RebuildActor(d.Builds.Inv)
	if err == nil {
		a, err = d.Builds.Refresh.RefreshJobActor(ctx, a, of.EnqueuedAt)
	}
	if err != nil {
		return jobs.Actor{}, err
	}
	if a.Role() != actions.RoleAdmin {
		return jobs.Actor{}, actions.Conflict("the person who started the move is not an administrator any more")
	}
	if a.SessionID() == "" {
		return jobs.ActorOf(a), nil
	}
	var live bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sessions WHERE public_id = ?)`, a.SessionID()).Scan(&live); err != nil {
		return jobs.Actor{}, err
	}
	if !live {
		a = actions.UserSessionActor(a.ID(), "", a.Role(), a.Scope(), a.TwoFactorUntil()).WithHostKind(a.HostKind())
	}
	return jobs.ActorOf(a), nil
}

// movePins compares both machines of an open move with what was confirmed, before the app's
// variables or an image of it go anywhere.
func movePins(ctx context.Context, q jobs.RowQuerier, move int64) error {
	var m openMove
	err := q.QueryRowContext(ctx, `SELECT COALESCE(from_server, ''), COALESCE(from_instance, ''), COALESCE(from_cert_serial, ''),
			COALESCE(to_server, ''), COALESCE(to_instance, ''), COALESCE(to_cert_serial, '') FROM app_moves WHERE id = ? AND state = 'preparing'`, move).
		Scan(&m.fromServer, &m.fromPin.instance, &m.fromPin.serial, &m.toServer, &m.toPin.instance, &m.toPin.serial)
	if errors.Is(err, sql.ErrNoRows) {
		return actions.Conflict("the move this build belongs to is not open any more")
	}
	if err != nil {
		return err
	}
	return samePins(ctx, q, m)
}

// settleCancelled ends the move of a queued job that was cancelled: it never runs, so the
// end of a job settles nothing.
func (d *svcDeps) settleCancelled(ctx context.Context, job int64) {
	del, ok := d.Jobs.(MoveDeleter)
	if !ok {
		return
	}
	if err := SettleMoves(context.WithoutCancel(ctx), d.DB, del, job, time.Now()); err != nil && d.Log != nil {
		d.Log.Warn("a cancelled move could not be settled", "job", job, "err", agent.CleanText(err.Error(), 200))
	}
}

// copyApp makes the new app: the settings, variables, files, volumes (empty), redirects,
// logins, protection and scheduled jobs (off until the switch) of the old one.
func (d *svcDeps) copyApp(ctx context.Context, tx *sql.Tx, c actions.Call, s moveSubject, project int64, now string) (int64, error) {
	sources, swaps, err := d.cloneSources(ctx, tx, s.projectID, s.project)
	if err != nil {
		return 0, err
	}
	for _, src := range sources {
		if src.id != s.app {
			continue
		}
		// No password is swapped: this is the same app, not a copy beside it. With names only,
		// the swaps say what holds a managed database's password, which is left out as well.
		if s.secrets != CloneSecretNames {
			swaps = nil
		}
		if err := d.cloneService(ctx, tx, c, CloneIn{Secrets: s.secrets}, project, src, swaps, now, func(string, ...any) {}); err != nil {
			return 0, err
		}
		var id int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM services WHERE project_id = ? AND name = ?`, project, s.name).Scan(&id); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM app_guard WHERE service_id = ?`, id); err != nil {
			return 0, err
		}
		for _, table := range []string{"app_guard", "guard_rules", "site_logins"} {
			if err := copyRows(ctx, tx, table, s.app, id); err != nil {
				return 0, err
			}
		}
		// An app that is closed for maintenance comes up closed.
		if _, err := tx.ExecContext(ctx, `UPDATE services SET (maintenance, maintenance_message) = (SELECT maintenance, maintenance_message FROM services WHERE id = ?1) WHERE id = ?2`, s.app, id); err != nil {
			return 0, err
		}
		return id, nil
	}
	return 0, actions.NotFound("no service %s/%s", s.project, s.name)
}

// copyRows copies the rows of table that belong to one service to another, every column but
// the row's own id.
func copyRows(ctx context.Context, tx *sql.Tx, table string, from, to int64) error {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_info(?) WHERE name NOT IN ('id', 'service_id')`, table)
	if err != nil {
		return err
	}
	var cols []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			rows.Close()
			return err
		}
		cols = append(cols, c)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	list := strings.Join(cols, ", ")
	_, err = tx.ExecContext(ctx, `INSERT INTO `+table+`(service_id, `+list+`) SELECT ?, `+list+` FROM `+table+` WHERE service_id = ?`, to, from)
	return err
}

// ---- the two stages of the new app's deploy ----

// moveOps is what a transfer needs of a server: *agentops.Client.
type moveOps interface {
	VolumeOut(ctx context.Context, a agentops.VolumeOutArgs, consume func(io.Reader) error) (agentops.VolumeStreamResult, error)
	VolumeIn(ctx context.Context, a agentops.VolumeInArgs, produce func(io.Writer) error) (agentops.VolumeStreamResult, error)
}

// WireMoveRunner sets the transfer and the commit of a move, once there is a runner.
func WireMoveRunner(h *DataHooks, r *Runner) {
	h.MoveCheck, h.MoveCommit, h.MoveRoom, h.MoveEngines = r.moveCheck, r.moveCommit, r.moveRoom, r.moveEngines
	h.Copies = true
	h.MoveTransfer = func(ctx context.Context, d DataDeploy) (func(), error) {
		// Looked at once more while the old app still runs.
		sizes, err := r.roomForMove(ctx, d)
		if err != nil {
			return func() {}, err
		}
		return r.moveTransfer(ctx, d, sizes)
	}
}

// openMove is the open move that a deploy runs.
type openMove struct {
	id, from, to   int64
	fromServer     string
	toServer       string
	fromPin, toPin machine
	fromRef        string
	maxMin         int
	fromDeploy     sql.NullInt64
	away           bool // a way back that leaves the new server alone
	mode           string
}

func (r *Runner) moveOfDeploy(ctx context.Context, q jobs.RowQuerier, d DataDeploy, state string) (openMove, error) {
	var m openMove
	// from is 0 for a copy whose original was deleted while it ran.
	err := q.QueryRowContext(ctx, `SELECT id, COALESCE(from_service_id, 0), to_service_id, COALESCE(from_server, ''), COALESCE(to_server, ''),
			COALESCE(from_instance, ''), COALESCE(from_cert_serial, ''), COALESCE(to_instance, ''), COALESCE(to_cert_serial, ''), from_ref, max_hold_min, from_deploy_id, mode
		FROM app_moves WHERE id = ? AND to_service_id = ? AND job_id = ? AND state = ?`, d.Snapshot.Move, d.Service, d.Job, state).
		Scan(&m.id, &m.from, &m.to, &m.fromServer, &m.toServer, &m.fromPin.instance, &m.fromPin.serial, &m.toPin.instance, &m.toPin.serial, &m.fromRef, &m.maxMin, &m.fromDeploy, &m.mode)
	if errors.Is(err, sql.ErrNoRows) {
		return m, actions.Conflict("the move this deploy belongs to is not open any more")
	}
	return m, err
}

// samePins refuses a server that is not the machine the person confirmed.
func samePins(ctx context.Context, q jobs.RowQuerier, m openMove) error {
	if err := samePin(ctx, q, m.fromServer, m.fromPin); err != nil {
		return err
	}
	return samePin(ctx, q, m.toServer, m.toPin)
}

func samePin(ctx context.Context, q jobs.RowQuerier, server string, pin machine) error {
	now, err := pinOf(ctx, q, server)
	if errors.Is(err, errNoMachine) || err == nil && now != pin {
		return actions.Conflict("%s is not the machine that was confirmed: it was enrolled again or removed, and this version cannot confirm it anew, also for the same machine", serverShown(server))
	}
	return err
}

// moveCheck is DataHooks.MoveCheck. A way back asks for the old server only: a new one that
// was taken over must not be able to block it, and it is compared before it is asked to stop.
func (r *Runner) moveCheck(ctx context.Context, d DataDeploy) (bool, error) {
	back, err := r.moveOfReturn(ctx, r.cfg.DB.R, d)
	if err == nil {
		return true, samePin(ctx, r.cfg.DB.R, back.fromServer, back.fromPin)
	}
	if !errors.Is(err, errNotThisMove) {
		return false, err
	}
	m, err := r.moveOfDeploy(ctx, r.cfg.DB.R, d, "preparing")
	if err != nil {
		return false, err
	}
	return false, samePins(ctx, r.cfg.DB.R, m)
}

// moveTransfer is DataHooks.MoveTransfer: the new image is there and the new app not started.
// It stops the old app, copies its volumes and compares them. Every way out runs release.
// measured is the size of each volume by its name, as read just before (nil: not compared).
func (r *Runner) moveTransfer(ctx context.Context, d DataDeploy, measured map[string]int64) (release func(), err error) {
	var undo []func()
	release = func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	}
	back, err := r.moveOfReturn(ctx, r.cfg.DB.R, d)
	if err == nil {
		return r.returnTransfer(ctx, back)
	}
	if !errors.Is(err, errNotThisMove) {
		return release, err
	}
	m, err := r.moveOfDeploy(ctx, r.cfg.DB.R, d, "preparing")
	if err != nil {
		return release, err
	}
	if m.mode == modeCopy {
		return r.copyTransfer(ctx, d, m, measured)
	}
	if err := samePins(ctx, r.cfg.DB.R, m); err != nil {
		return release, err
	}
	// The source's server is taken before the old app's lock (the lock order).
	src, done := r.pick(ctx, OfProject(m.fromServer, m.fromServer != ""))
	undo = append(undo, done)
	if src.pickErr != nil {
		return release, src.pickErr
	}
	if err := samePin(ctx, r.cfg.DB.R, m.fromServer, m.fromPin); err != nil {
		return release, err
	}
	unlock, err := r.cfg.Locks.LockAfter(ctx, m.to, m.from) // the job holds the new app's
	if err != nil {
		return release, err
	}
	undo = append(undo, unlock)
	if err := src.holdForMove(ctx, m.from, false, &undo); err != nil {
		return release, err
	}
	// Still the app that was judged: the same live version, and no domain or volume that is new.
	var live sql.NullInt64
	if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT active_deploy_id FROM services WHERE id = ?`, m.from).Scan(&live); err != nil {
		return release, err
	}
	if live != m.fromDeploy {
		return release, actions.Conflict("%s changed since the move was confirmed", m.fromRef)
	}
	if err := r.moveRuns(ctx, m); err != nil {
		return release, err
	}
	// The new server answers the names before anything stops, and can order what is proved
	// over DNS.
	d.on.serveArriving(ctx, m.toServer)
	if err := certsHeld(ctx, r.cfg.DB.R, m.from, m.toServer); err != nil {
		return release, err
	}
	vols, err := r.moveVolumes(ctx, m.from)
	if err != nil {
		return release, err
	}
	if len(vols) == 0 {
		return release, nil // nothing to copy: the old app serves until the switch
	}
	bounded, cancel := context.WithTimeoutCause(ctx, time.Duration(m.maxMin)*time.Minute, errors.New("the copy took longer than the app may be down"))
	defer cancel()
	source, ok1 := src.cfg.Ops.(moveOps)
	target, ok2 := d.on.cfg.Ops.(moveOps)
	if !ok1 || !ok2 {
		return release, errors.New("volumes cannot be copied here")
	}
	pausePoint("move_held:after")
	// From here the old app is down. The row says so before anything is stopped.
	running, err := src.liveVersion(src.leaseCtx(bounded), m.from, live.Int64)
	if err != nil {
		return release, err
	}
	if err := r.moveState(ctx, m.id, `stopped_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`); err != nil {
		return release, err
	}
	pausePoint("move_stopped:before")
	if err := src.cfg.Routes.SetOverride(src.leaseCtx(bounded), m.from, Override{Kind: OverrideMaintenance}); err != nil && !errors.Is(err, ErrRoutesNotReady) {
		r.cfg.Log.Warn("the maintenance page of a move could not be put up", "service", m.from, "err", err.Error())
	}
	undo = append(undo, func() {
		cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), recordBound)
		defer ccancel()
		if err := src.cfg.Routes.ClearOverride(src.leaseCtx(cctx), m.from); err != nil && !errors.Is(err, ErrRoutesNotReady) {
			r.cfg.Log.Warn("the maintenance page of a move could not be taken down", "service", m.from, "err", err.Error())
		}
	})
	var grace int
	if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT stop_grace_s FROM services WHERE id = ?`, m.from).Scan(&grace); err != nil {
		return release, err
	}
	// Plan 0054: a newer version that runs outside ServerDock since a restore would go on
	// writing beside the copy.
	cs, err := serviceContainers(bounded, src.cfg.Ops, r.cfg.DB.R, m.from)
	if err != nil {
		return release, err
	}
	if slices.ContainsFunc(cs, func(c serviceContainer) bool { return c.outside }) {
		return release, actions.Conflict("%s", outsideMessage)
	}
	for _, c := range running {
		if !c.Running {
			continue
		}
		if err := src.cfg.Ops.ContainerStop(bounded, c.ID, grace); err != nil {
			return release, fmt.Errorf("the old app could not be stopped: %w", err)
		}
	}
	pausePoint("move_stopped:after")
	var image sql.NullString
	if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT image_id FROM deploys WHERE id = ?`, live.Int64).Scan(&image); err != nil {
		return release, err
	}
	var bytes, skipped int64
	started := time.Now()
	for _, v := range vols {
		from := volumeName(src.cfg.Instance, m.from, v.name, v.part)
		to := volumeName(d.on.cfg.Instance, m.to, v.name, "")
		n, left, _, err := copyVolume(bounded, source, target,
			agentops.VolumeOutArgs{Service: m.from, Volume: from, Image: image.String, MaxS: m.maxMin * 60},
			agentops.VolumeInArgs{Service: m.to, Volume: to, Image: d.ImageID})
		if err != nil {
			if cause := context.Cause(bounded); bounded.Err() != nil && ctx.Err() == nil {
				err = cause
			}
			return release, fmt.Errorf("volume %s: %w", v.name, err)
		}
		if err := r.enoughArrived(ctx, m, v.name, n, measured[v.name]); err != nil {
			return release, err
		}
		bytes, skipped = bytes+n, skipped+left
	}
	if err := r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE app_moves SET raw_bytes = ?, copy_ms = ? WHERE id = ?`, bytes, time.Since(started).Milliseconds(), m.id); err != nil {
			return err
		}
		if skipped == 0 {
			return nil
		}
		return addReason(ctx, tx, m.id, fmt.Sprintf("Device files and sockets in the volumes were not copied: %d", skipped))
	}); err != nil {
		return release, err
	}
	return release, nil
}

// lessFloor is the measured size under which a part is not looked for: a few pid and lock
// files that went away must not stop a move.
const lessFloor = 10 << 20

// enoughArrived refuses a volume of which less than half arrived. Docker logs a file it
// cannot read and goes on, so what arrived as it was read can still be a part. Of a small
// volume that is only noted on the move.
func (r *Runner) enoughArrived(ctx context.Context, m openMove, volume string, n, measured int64) error {
	if n >= measured/2 {
		return nil
	}
	if measured < lessFloor {
		return r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			return addReason(ctx, tx, m.id, fmt.Sprintf("volume %s: %d bytes arrived of the %d it was measured at", volume, n, measured))
		})
	}
	accepted, err := r.moveAccepted(ctx, m.id, tickLess)
	if err != nil || accepted {
		return err
	}
	if err := r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE app_moves SET reason_code = ? WHERE id = ?`, tickLess, m.id)
		return err
	}); err != nil {
		return err
	}
	return actions.Conflict("volume %s: only %d bytes arrived of the %d it was measured at on %s, so the new app was not started. If that is right, %s again: the plan then asks whether to take what arrives",
		volume, n, measured, serverShown(m.fromServer), m.mode)
}

// stillThere refuses a copy whose original was deleted, or runs another version by now.
func (r *Runner) stillThere(ctx context.Context, m openMove) error {
	var live sql.NullInt64
	err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT active_deploy_id FROM services WHERE id = ?`, m.from).Scan(&live)
	if errors.Is(err, sql.ErrNoRows) {
		return actions.Conflict("%s was deleted, so the copy was given up", m.fromRef)
	}
	if err == nil && live != m.fromDeploy {
		return actions.Conflict("%s changed since the copy was confirmed", m.fromRef)
	}
	return err
}

// sameVolumes refuses when the original's volumes are not the ones the new app was made
// with: saving them needs no deploy, so the original may have other ones by now.
func (r *Runner) sameVolumes(ctx context.Context, m openMove) error {
	var names [2][]string
	for i, service := range []int64{m.from, m.to} {
		vols, err := r.moveVolumes(ctx, service)
		if err != nil {
			return err
		}
		for _, v := range vols {
			names[i] = append(names[i], v.name)
		}
	}
	if !slices.Equal(names[0], names[1]) {
		return actions.Conflict("the volumes of %s changed since the %s was confirmed", m.fromRef, m.mode)
	}
	return nil
}

// copyTransfer fills the volumes of a copy. Nothing of the original is stopped, locked,
// routed or changed: its volumes are read while it runs, and it may be deployed or deleted
// meanwhile, which ends the copy. The machines are compared again before each volume leaves,
// and before the variables go out with the new container.
func (r *Runner) copyTransfer(ctx context.Context, d DataDeploy, m openMove, measured map[string]int64) (release func(), err error) {
	release = func() {}
	if err := r.stillThere(ctx, m); err != nil {
		return release, err
	}
	if err := samePins(ctx, r.cfg.DB.R, m); err != nil {
		return release, err
	}
	src, done := r.pick(ctx, OfProject(m.fromServer, m.fromServer != ""))
	release = done
	if src.pickErr != nil {
		return release, src.pickErr
	}
	if err := r.moveRuns(ctx, m); err != nil {
		return release, err
	}
	if err := r.sameVolumes(ctx, m); err != nil {
		return release, err
	}
	vols, err := r.moveVolumes(ctx, m.from)
	if err != nil {
		return release, err
	}
	var image sql.NullString
	if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT image_id FROM deploys WHERE id = ?`, m.fromDeploy).Scan(&image); err != nil {
		return release, err
	}
	bounded, cancel := context.WithTimeoutCause(ctx, time.Duration(m.maxMin)*time.Minute, errors.New("the copy took longer than the time it was given"))
	defer cancel()
	var bytes, skipped, changed int64
	started := time.Now()
	for _, v := range vols {
		source, ok1 := src.cfg.Ops.(moveOps)
		target, ok2 := d.on.cfg.Ops.(moveOps)
		if !ok1 || !ok2 {
			return release, errors.New("volumes cannot be copied here")
		}
		if err := r.stillThere(ctx, m); err != nil {
			return release, err
		}
		if err := samePins(ctx, r.cfg.DB.R, m); err != nil {
			return release, err
		}
		n, left, c, err := copyVolume(bounded, source, target,
			agentops.VolumeOutArgs{Service: m.from, Volume: volumeName(src.cfg.Instance, m.from, v.name, v.part), Image: image.String, Live: true, MaxS: m.maxMin * 60},
			agentops.VolumeInArgs{Service: m.to, Volume: volumeName(d.on.cfg.Instance, m.to, v.name, ""), Image: d.ImageID})
		if err != nil {
			if cause := context.Cause(bounded); bounded.Err() != nil && ctx.Err() == nil {
				err = cause
			}
			return release, fmt.Errorf("volume %s: %w", v.name, err)
		}
		if err := r.enoughArrived(ctx, m, v.name, n, measured[v.name]); err != nil {
			return release, err
		}
		bytes, skipped, changed = bytes+n, skipped+left, changed+c
	}
	if err := r.stillThere(ctx, m); err != nil {
		return release, err
	}
	if err := samePins(ctx, r.cfg.DB.R, m); err != nil {
		return release, err
	}
	// No file names: the reason is readable with a read token.
	return release, r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE app_moves SET raw_bytes = ?, copy_ms = ? WHERE id = ?`, bytes, time.Since(started).Milliseconds(), m.id); err != nil {
			return err
		}
		if changed > 0 {
			if err := addReason(ctx, tx, m.id, fmt.Sprintf("%d files changed while they were read: in the copy they are cut, padded or left out", changed)); err != nil {
				return err
			}
		}
		if skipped == 0 {
			return nil
		}
		return addReason(ctx, tx, m.id, fmt.Sprintf("Device files and sockets in the volumes were not copied: %d", skipped))
	})
}

// moveAccepted says whether the person who confirmed the move accepted key.
func (r *Runner) moveAccepted(ctx context.Context, move int64, key string) (bool, error) {
	var raw string
	if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT choices_json FROM app_moves WHERE id = ?`, move).Scan(&raw); err != nil {
		return false, err
	}
	var choices struct {
		Accept []string `json:"accept"`
	}
	if err := json.Unmarshal([]byte(raw), &choices); err != nil {
		return false, errors.New("the choices of the move could not be read")
	}
	return slices.Contains(choices.Accept, key), nil
}

// copyVolume sends one volume from one server into the empty volume on the other, through a
// parse and a new write here. Nothing is stored. It answers the bytes of the files, once what
// arrived sums to what left, how many devices and sockets the source left out, and how many
// files changed while a live volume was read.
func copyVolume(ctx context.Context, source, target moveOps, out agentops.VolumeOutArgs, in agentops.VolumeInArgs) (n, skipped, changed int64, err error) {
	var sent agentops.TreeSum
	res, err := target.VolumeIn(ctx, in, func(w io.Writer) error {
		from, err := source.VolumeOut(ctx, out, func(r io.Reader) error {
			sum, err := agentops.RewriteTar(&midway{r: r}, w)
			if err != nil {
				return err
			}
			sent = sum
			// What follows the end mark is read, and bounded by the reader's own limit.
			_, err = io.Copy(io.Discard, io.LimitReader(r, 1<<20))
			return err
		})
		skipped = from.Skipped
		changed = from.Changed
		return err
	})
	if err != nil {
		return 0, 0, 0, err
	}
	if res.TreeSHA256 != sent.SHA256 || res.Entries != sent.Entries || res.Bytes != sent.Bytes {
		return 0, 0, 0, errors.New("what arrived is not what was read")
	}
	return sent.Bytes, skipped, changed, nil
}

// midway marks the pause point "move_copy:during" after the first MiB of a volume's stream:
// part of it has gone on to the target and the rest is still to come.
type midway struct {
	r      io.Reader
	n      int
	marked bool
}

func (m *midway) Read(p []byte) (int, error) {
	if !m.marked && m.n >= 1<<20 {
		m.marked = true
		pausePoint("move_copy:during")
	}
	n, err := m.r.Read(p)
	m.n += n
	return n, err
}

// moveRuns asks every refusal of the plan again, before anything stops, and marks the move
// running. A name that cannot go along is left behind with a reason and the move goes on.
func (r *Runner) moveRuns(ctx context.Context, m openMove) error {
	var app, server, mode string
	var keep bool
	if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT p.name || '/' || s.name, COALESCE(a.to_server, ''), a.mode, a.swap_names FROM app_moves a
		JOIN services s ON s.id = a.from_service_id JOIN projects p ON p.id = s.project_id WHERE a.id = ?`, m.id).Scan(&app, &server, &mode, &keep); err != nil {
		return err
	}
	judge := &svcDeps{ServiceDeps: ServiceDeps{DB: r.cfg.DB, Box: r.cfg.Box}}
	out, _, err := judge.judgeMove(ctx, r.cfg.DB.R, MoveIn{Service: app, Server: serverShown(server), Mode: mode}, m.id)
	if err != nil {
		return err
	}
	if len(out.Blocks) > 0 {
		return actions.Conflict("%s changed since the %s was confirmed: %s", app, mode, out.Blocks[0])
	}
	why := ""
	if keep {
		if why, err = keepNameRefusal(ctx, r.cfg.DB.R, m.id); err != nil {
			return err
		}
	}
	if why == "" {
		return r.moveState(ctx, m.id, `state = 'running'`)
	}
	return r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE app_moves SET state = 'running', swap_names = 0, reason = ? WHERE id = ? AND state = 'preparing'`, notSwapped+why, m.id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errors.New("the move is not open any more")
		}
		return nil
	})
}

// moveState sets columns of the move's row while it is open.
func (r *Runner) moveState(ctx context.Context, move int64, set string) error {
	return r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE app_moves SET `+set+` WHERE id = ? AND state IN ('preparing', 'running')`, move)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errors.New("the move is not open any more")
		}
		return nil
	})
}

// addReason puts another thing that is to be said on the move's row.
func addReason(ctx context.Context, tx *sql.Tx, move int64, say string) error {
	_, err := tx.ExecContext(ctx, `UPDATE app_moves SET reason = substr(COALESCE(reason || '. ', '') || ?, 1, 500) WHERE id = ?`, say, move)
	return err
}

// holdForMove keeps new runs of the app from starting, waits for the ones that run (or, with
// endRunning, ends them) and ends what a run left, so that nothing else writes into the
// volumes. What it holds goes to undo.
func (r *Runner) holdForMove(ctx context.Context, service int64, endRunning bool, undo *[]func()) error {
	if !endRunning {
		if r.cfg.HoldNewTasks != nil {
			*undo = append(*undo, r.cfg.HoldNewTasks(service))
		}
		if err := r.waitCommands(ctx, service); err != nil {
			return err
		}
	}
	if r.cfg.HoldTasks != nil {
		*undo = append(*undo, r.cfg.HoldTasks(ctx, service))
	}
	return r.endServiceTasks(ctx, service)
}

// commandRuns is waitCommands giving up: the reason is the command, not the server.
type commandRuns struct{ error }

func (c commandRuns) Unwrap() error { return c.error }

// waitCommands waits, with the app still up, for a scheduled job or command of the service.
func (r *Runner) waitCommands(ctx context.Context, service int64) error {
	bounded, cancel := context.WithTimeout(ctx, commandWait)
	defer cancel()
	for {
		name, err := r.RunningCommand(bounded, service)
		if err != nil {
			return err
		}
		if name == "" {
			return nil
		}
		select {
		case <-bounded.Done():
			return commandRuns{actions.Conflict("%s still runs: try again when it has ended", agent.CleanText(name, 64))}
		case <-time.After(5 * time.Second):
		}
	}
}

type movedVolume struct{ name, part string }

func (r *Runner) moveVolumes(ctx context.Context, service int64) ([]movedVolume, error) {
	rows, err := r.cfg.DB.R.QueryContext(ctx, `SELECT name, part FROM service_volumes WHERE service_id = ? AND kind = 'volume' AND detached_at IS NULL ORDER BY name`, service)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []movedVolume
	for rows.Next() {
		var v movedVolume
		if err := rows.Scan(&v.name, &v.part); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// moveCommit is DataHooks.MoveCommit: the switch, or on the way back its mirror, in the
// deploy's commit transaction. What starts by itself changes hands with it; the app that loses
// keeps its volumes, variables and files. Its container is removed by the resync, because it
// has no live version any more.
func (r *Runner) moveCommit(ctx context.Context, tx *sql.Tx, d DataDeploy) error {
	back, err := r.moveOfReturn(ctx, tx, d)
	if err == nil {
		// Only the old server has to be the confirmed machine: a new one that was taken over
		// must not be able to block the way back.
		if err := samePin(ctx, tx, back.fromServer, back.fromPin); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE app_moves SET state = 'returned', step = '', reason_code = NULL, reason = NULL, finished_at = ? WHERE id = ?`,
			jobs.FormatTime(time.Now()), back.id); err != nil {
			return err
		}
		if err := handOver(ctx, tx, back.to, back.from); err != nil {
			return err
		}
		if err := handDomains(ctx, tx, back.id, back.to, back.from); err != nil {
			return err
		}
		var swapped bool
		var stay string
		if err := tx.QueryRowContext(ctx, `SELECT a.swapped, CASE WHEN EXISTS (SELECT 1 FROM json_each(a.choices_json, '$.back') WHERE value = 'names_stay') THEN p.name ELSE '' END
			FROM app_moves a JOIN services s ON s.id = a.from_service_id JOIN projects p ON p.id = s.project_id WHERE a.id = ?`, back.id).Scan(&swapped, &stay); err != nil || !swapped {
			return err
		}
		if stay != "" {
			_, err := tx.ExecContext(ctx, `UPDATE app_moves SET reason = ? WHERE id = ?`, stay+" kept its name, as was chosen", back.id)
			return err
		}
		skipped, err := swapNames(ctx, tx, r.cfg.Box, back.id, d.Job, false)
		if err != nil || skipped == "" {
			return err
		}
		return addReason(ctx, tx, back.id, skipped)
	}
	if !errors.Is(err, errNotThisMove) {
		return err
	}
	m, err := r.moveOfDeploy(ctx, tx, d, "running")
	if err != nil {
		return err
	}
	// A copy takes over nothing: no name, address, job or way back. Only the machine it now
	// runs on has to be the confirmed one; the original may be gone.
	if m.mode == modeCopy {
		if err := samePin(ctx, tx, m.toServer, m.toPin); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE app_moves SET state = 'done', step = '', up_at = ?1, finished_at = ?1 WHERE id = ?2`, jobs.FormatTime(time.Now()), m.id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM spare_volumes WHERE service_id = ? AND reason = 'move'`, m.to)
		return err
	}
	if err := samePins(ctx, tx, m); err != nil {
		return err
	}
	// The old version stays in the row for the way back.
	if _, err := tx.ExecContext(ctx, `UPDATE app_moves SET state = 'switched', step = '', up_at = ?1, finished_at = ?1 WHERE id = ?2`, jobs.FormatTime(time.Now()), m.id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM spare_volumes WHERE service_id = ? AND reason = 'move'`, m.to); err != nil {
		return err
	}
	if err := handOver(ctx, tx, m.from, m.to); err != nil {
		return err
	}
	if err := handDomains(ctx, tx, m.id, m.from, m.to); err != nil {
		return err
	}
	var keep bool
	if err := tx.QueryRowContext(ctx, `SELECT swap_names FROM app_moves WHERE id = ?`, m.id).Scan(&keep); err != nil || !keep {
		return err
	}
	skipped, err := swapNames(ctx, tx, r.cfg.Box, m.id, d.Job, true)
	if err != nil || skipped == "" {
		return err
	}
	return addReason(ctx, tx, m.id, skipped)
}

// handOver gives what one app of a move did by itself to the other one.
func handOver(ctx context.Context, tx *sql.Tx, from, to int64) error {
	var public sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT public_port FROM services WHERE id = ?`, from).Scan(&public); err != nil {
		return err
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE services SET active_deploy_id = NULL, public_port = NULL, updated_at = ? WHERE id = ?`, []any{jobs.FormatTime(time.Now()), from}},
		{`UPDATE services SET public_port = ? WHERE id = ?`, []any{public, to}},
		// The token of commit statuses goes with the app (the clone had none).
		{`UPDATE git_sources SET (status_provider, status_credential_id) = (SELECT o.status_provider, o.status_credential_id FROM git_sources o WHERE o.service_id = ?1)
			WHERE service_id = ?2 AND EXISTS (SELECT 1 FROM git_sources o WHERE o.service_id = ?1)`, []any{from, to}},
		{`UPDATE git_sources SET status_provider = NULL, status_credential_id = NULL WHERE service_id = ?`, []any{from}},
		// Scheduled jobs: on there as they were here, and off here.
		{`UPDATE cron_jobs SET (enabled, next_at) = (SELECT o.enabled, o.next_at FROM cron_jobs o WHERE o.service_id = ?1 AND o.name = cron_jobs.name) WHERE service_id = ?2
			AND EXISTS (SELECT 1 FROM cron_jobs o WHERE o.service_id = ?1 AND o.name = cron_jobs.name)`, []any{from, to}},
		{`UPDATE cron_jobs SET enabled = 0, next_at = NULL WHERE service_id = ?`, []any{from}},
		{`UPDATE git_sources SET auto_deploy = (SELECT o.auto_deploy FROM git_sources o WHERE o.service_id = ?1) WHERE service_id = ?2 AND EXISTS (SELECT 1 FROM git_sources o WHERE o.service_id = ?1)`, []any{from, to}},
		{`UPDATE git_sources SET auto_deploy = 0 WHERE service_id = ?`, []any{from}},
		// The moved app is the same app: what is known about its repository goes with it (plan 0066).
		{`UPDATE git_sources SET (repo_id, repo_warning, repo_warning_at) = (SELECT o.repo_id, o.repo_warning, o.repo_warning_at FROM git_sources o WHERE o.service_id = ?1)
			WHERE service_id = ?2 AND EXISTS (SELECT 1 FROM git_sources o WHERE o.service_id = ?1 AND o.repo_url = git_sources.repo_url)`, []any{from, to}},
		// The addresses GitHub, GitLab and CI know: nothing has to change there.
		{`UPDATE webhooks SET service_id = ? WHERE service_id = ?`, []any{to, from}},
		{`UPDATE image_hooks SET service_id = ? WHERE service_id = ?`, []any{to, from}},
		// The note of a push that was refused meanwhile: it is missed by the app that runs now.
		{`UPDATE services SET (refused_push_at, refused_push_commit, refused_push_reason, refused_push_stopped, refused_push_locked) =
			(SELECT o.refused_push_at, o.refused_push_commit, o.refused_push_reason, o.refused_push_stopped, o.refused_push_locked FROM services o WHERE o.id = ?1)
			WHERE id = ?2 AND EXISTS (SELECT 1 FROM services o WHERE o.id = ?1 AND o.refused_push_at IS NOT NULL)`, []any{from, to}},
		{`UPDATE services SET refused_push_at = NULL, refused_push_commit = NULL, refused_push_reason = NULL, refused_push_stopped = 0, refused_push_locked = 0 WHERE id = ?`, []any{from}},
		{`UPDATE OR IGNORE volume_schedules SET service_id = ? WHERE service_id = ? AND schedule_cron IS NOT NULL`, []any{to, from}},
	} {
		if _, err := tx.ExecContext(ctx, q.sql, q.args...); err != nil {
			return err
		}
	}
	return nil
}

// ---- the list ----

// AppMove is one move.
type AppMove struct {
	ID            int64  `json:"id"`
	Mode          string `json:"mode" enum:"move,copy"`
	From          string `json:"from" doc:"<project>/<service> of the app it was moved from, as it is called now; empty when it is deleted"`
	To            string `json:"to" doc:"the same for the app it was moved to"`
	FromID        int64  `json:"from_service_id,omitempty"`
	ToID          int64  `json:"to_service_id,omitempty"`
	Live          string `json:"live,omitempty" enum:"from,to,both" doc:"which of the two apps has a live version now"`
	FromWas       string `json:"from_was" doc:"history: the name when the move started. Never name an app by it"`
	ToWas         string `json:"to_was"`
	FromServer    string `json:"from_server"`
	ToServer      string `json:"to_server"`
	State         string `json:"state" enum:"preparing,running,switched,returning,returned,done,failed"`
	Step          string `json:"step,omitempty" doc:"what a move or way back that runs is waiting for, such as a server"`
	ReasonCode    string `json:"reason_code,omitempty" doc:"restored: a restore of ServerDock ended the move. server_away: the way back failed on the new server, which can be left alone"`
	Reason        string `json:"reason,omitempty"`
	CreatedAt     string `json:"created_at"`
	StoppedAt     string `json:"stopped_at,omitempty" doc:"when the old app was stopped for the copy"`
	UpAt          string `json:"up_at,omitempty" doc:"when the new app was switched to"`
	Bytes         int64  `json:"bytes,omitempty"`
	WaitingReason string `json:"waiting_reason,omitempty" doc:"why a waiting name could not be finished at the last look: name: reason"`
	// Waiting are the moved names that nothing has seen at the new server yet.
	Waiting []string `json:"waiting_names,omitempty" doc:"domains not yet seen at the server the app went to; the server it left still answers them with the maintenance page"`
	waiting string   // Waiting as read
}

// AppMovesOut is the output of moves.list.
type AppMovesOut struct {
	Moves []AppMove `json:"moves"`
}

// waitingColumns are waiting_names and, raw, its reason, of app_moves m: the moved names that
// the server it left still answers. Their one parameter, ?1, is leavingSince(). A name that
// was removed, or moved on, is none: it must not be pointed at that server any more.
const waitingColumns = `(SELECT json_group_array(value) FROM json_each(m.choices_json, '$.domains') WHERE m.state IN ('switched', 'returned')
		AND value NOT IN (SELECT value FROM json_each(m.choices_json, '$.left'))
		AND (m.finished_at > ?1 OR value IN (SELECT value FROM json_each(m.choices_json, '$.unpointed')))
		AND EXISTS (SELECT 1 FROM domains dm WHERE dm.name = value AND dm.service_id = ` + wentApp + `)),
	COALESCE(json_extract(m.choices_json, '$.why'), '')`

func (d *svcDeps) listMoves(ctx context.Context, _ actions.Call, _ actions.None) (AppMovesOut, error) {
	out := AppMovesOut{Moves: []AppMove{}}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT `+appMoveColumns+` ORDER BY m.id DESC LIMIT 50`, leavingSince())
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var m AppMove
		if err := rows.Scan(m.fields()...); err != nil {
			return out, err
		}
		if err := m.readWaiting(); err != nil {
			return out, err
		}
		if len(m.Waiting) == 0 {
			m.WaitingReason = ""
		}
		out.Moves = append(out.Moves, m)
	}
	return out, rows.Err()
}
