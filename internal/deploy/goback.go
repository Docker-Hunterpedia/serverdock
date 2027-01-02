package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Plan 0046, "The way back": an ordinary deploy of the old app's last version on its own kept
// volumes, whose commit mirrors the switch. There is no copy: what was written on the new
// server since the switch stays there.

// tickServerAway is the one tick: the new server is not asked for anything.
const tickServerAway = "server_away"

// CodeServerAway is the refusal that asks for that tick.
const CodeServerAway = "server_away"

// GoBackIn names one of the two apps of a switched move.
type GoBackIn struct {
	Service     string   `json:"service" doc:"<project>/<service>: the moved app, or the one it was moved from"`
	Plan        string   `json:"plan,omitempty" doc:"the plan value of the moves.back_plan answer that was read"`
	Accept      []string `json:"accept,omitempty" doc:"the keys of the ticks that moves.back_plan asks for: server_away, go back although the new server cannot be asked to stop the app; changed, leave behind what was changed since the move; names_stay, the projects keep the names they have now"`
	AcceptNames []string `json:"accept_names,omitempty" doc:"the names on other servers that a DNS check on the old server covers again, as moves.back_plan listed them in covered_names"`
}

// Validate implements actions.Validator.
func (in GoBackIn) Validate() error {
	if len(in.Plan) > 64 {
		return errors.New("plan is the value that moves.back_plan answered")
	}
	if len(in.AcceptNames) > domains.MaxTotal {
		return errors.New("accept_names holds more names than there can be")
	}
	if len(in.Accept) > 3 {
		return errors.New("too many ticks")
	}
	for _, k := range in.Accept {
		if k != tickServerAway && k != tickChanged && k != tickNamesStay {
			return errors.New("accept takes server_away, changed and names_stay only")
		}
	}
	_, _, err := splitRef(in.Service)
	return err
}

// GoBackOut says the way back was queued.
type GoBackOut struct {
	Move    int64  `json:"move"`
	Service string `json:"service" doc:"the app that gets the traffic back: follow its deploy"`
	Deploy  int    `json:"deploy"`
	Job     int64  `json:"job"`
	Notice  string `json:"notice"`
}

var errNotThisMove = errors.New("not this move's deploy")

// moveOfReturn is the returning move that the deploy d is the way back of.
func (r *Runner) moveOfReturn(ctx context.Context, q jobs.RowQuerier, d DataDeploy) (openMove, error) {
	var m openMove
	err := q.QueryRowContext(ctx, `SELECT id, from_service_id, COALESCE(to_service_id, 0), COALESCE(from_server, ''), COALESCE(to_server, ''),
			COALESCE(from_instance, ''), COALESCE(from_cert_serial, ''), COALESCE(to_instance, ''), COALESCE(to_cert_serial, ''), from_ref, max_hold_min, from_deploy_id,
			EXISTS (SELECT 1 FROM json_each(choices_json, '$.back') WHERE value = 'server_away')
		FROM app_moves WHERE id = ? AND from_service_id = ? AND job_id = ? AND state = 'returning'`, d.Snapshot.Move, d.Service, d.Job).
		Scan(&m.id, &m.from, &m.to, &m.fromServer, &m.toServer, &m.fromPin.instance, &m.fromPin.serial, &m.toPin.instance, &m.toPin.serial, &m.fromRef, &m.maxMin, &m.fromDeploy, &m.away)
	if errors.Is(err, sql.ErrNoRows) {
		return m, errNotThisMove
	}
	return m, err
}

// returnTransfer is the transfer stage of a way back: the old version is there and not started,
// and the new app is stopped. Nothing is copied. A failure leaves the new app the live one: the
// resync starts it again.
func (r *Runner) returnTransfer(ctx context.Context, m openMove) (release func(), err error) {
	var undo []func()
	release = func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	}
	if err := samePin(ctx, r.cfg.DB.R, m.fromServer, m.fromPin); err != nil {
		return release, err
	}
	// The old server answers the names before the moved app stops and before any record.
	old, oldDone := r.pick(ctx, OfProject(m.fromServer, m.fromServer != ""))
	if old.pickErr == nil {
		old.serveArriving(ctx, m.fromServer)
	}
	oldDone()
	if err := certsHeld(ctx, r.cfg.DB.R, m.to, m.fromServer); err != nil {
		return release, err
	}
	if m.to == 0 {
		return release, nil
	}
	if m.away {
		// The person said to go on without that server. That was when the job was queued: if
		// the confirmed machine answers now, the app is stopped all the same, so that two
		// copies do not run.
		if m.toServer == "" {
			return release, nil
		}
		var grace int
		if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT stop_grace_s FROM services WHERE id = ?`, m.to).Scan(&grace); err != nil {
			return release, err
		}
		bounded, cancel := context.WithTimeout(ctx, awayStopWait+time.Duration(grace)*time.Second)
		undo = append(undo, cancel)
		if samePin(ctx, r.cfg.DB.R, m.toServer, m.toPin) == nil {
			r.awaitServer(bounded, m.id, m.toServer)
		}
		if err := r.stopMoved(bounded, m, true, &undo); err != nil {
			r.cfg.Log.Warn("going back without stopping the moved app", "service", m.to, "err", err.Error())
		}
		return release, ctx.Err()
	}
	err = r.stopMoved(ctx, m, false, &undo)
	if err != nil && m.toServer != "" && !errors.As(err, &commandRuns{}) {
		// The list then says that this server can be left alone on the next try.
		wctx := context.WithoutCancel(ctx)
		if werr := r.cfg.DB.WriteTx(wctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(wctx, `UPDATE app_moves SET reason_code = ? WHERE id = ? AND state = 'returning'`, CodeServerAway, m.id)
			return err
		}); werr != nil {
			err = errors.Join(err, werr)
		}
		r.cfg.Log.Warn("the moved app could not be stopped for a way back", "service", m.to, "err", err.Error())
		err = actions.Conflict("the moved app could not be stopped on %s: go back again and accept %s to leave that server alone", serverShown(m.toServer), tickServerAway)
	}
	return release, err
}

// awayStopWait bounds the try to stop the moved app on a server the person gave up on.
const awayStopWait = time.Minute

// stopMoved stops the moved app where it is; endRunning ends its commands and does not wait. What it takes is given back by undo.
func (r *Runner) stopMoved(ctx context.Context, m openMove, endRunning bool, undo *[]func()) error {
	if err := samePin(ctx, r.cfg.DB.R, m.toServer, m.toPin); err != nil {
		return err
	}
	dst, done := r.pick(ctx, OfProject(m.toServer, m.toServer != ""))
	*undo = append(*undo, done)
	if dst.pickErr != nil {
		return dst.pickErr
	}
	unlock, err := r.cfg.Locks.LockAfter(ctx, m.from, m.to) // the job holds the old app's
	if err != nil {
		return err
	}
	*undo = append(*undo, unlock)
	if err := samePin(ctx, r.cfg.DB.R, m.toServer, m.toPin); err != nil {
		return err
	}
	if err := dst.holdForMove(ctx, m.to, endRunning, undo); err != nil {
		return err
	}
	var live sql.NullInt64
	var grace int
	if err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT active_deploy_id, stop_grace_s FROM services WHERE id = ?`, m.to).Scan(&live, &grace); err != nil {
		return err
	}
	if !live.Valid {
		return nil
	}
	running, err := dst.liveVersion(dst.leaseCtx(ctx), m.to, live.Int64)
	if err != nil {
		return err
	}
	for _, c := range running {
		if !c.Running {
			continue
		}
		if err := dst.cfg.Ops.ContainerStop(ctx, c.ID, grace); err != nil {
			return fmt.Errorf("the moved app could not be stopped: %w", err)
		}
	}
	return nil
}

// backMove is the switched move that gets app back, as judged for a way back.
type backMove struct {
	id, from, to   int64
	fromRef, toRef string
	fromServer     string
	toServer       string
	fromPin, toPin machine
	fromDeploy     int64
	upAt           string
	namesStay      string // why the projects' names cannot be swapped back, "" if they can or need not
	swapped        bool   // the move gave the new app the old project's name
}

// judgeBack finds the move and every reason against going back that the database knows. It
// is the newest one that touches the app: of an app moved twice, the middle one goes back the
// second move first.
func judgeBack(ctx context.Context, q jobs.RowQuerier, service int64) (backMove, error) {
	var m backMove
	var to, dep sql.NullInt64
	var from sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT id, from_service_id, to_service_id, from_ref, to_ref, COALESCE(from_server, ''), COALESCE(to_server, ''),
			COALESCE(from_instance, ''), COALESCE(from_cert_serial, ''), COALESCE(to_instance, ''), COALESCE(to_cert_serial, ''), from_deploy_id, COALESCE(up_at, '')
		FROM app_moves WHERE mode = 'move' AND state = 'switched' AND (to_service_id = ?1 OR from_service_id = ?1) ORDER BY id DESC LIMIT 1`, service).
		Scan(&m.id, &from, &to, &m.fromRef, &m.toRef, &m.fromServer, &m.toServer, &m.fromPin.instance, &m.fromPin.serial, &m.toPin.instance, &m.toPin.serial, &dep, &m.upAt)
	if errors.Is(err, sql.ErrNoRows) {
		return m, actions.Conflict("this app has not been moved, so there is nothing to go back to")
	}
	if err != nil {
		return m, err
	}
	m.from, m.to, m.fromDeploy = from.Int64, to.Int64, dep.Int64
	// The names as they are now: a swap, or a rename since, changes what the row says.
	for _, a := range []struct {
		id  int64
		ref *string
	}{{m.from, &m.fromRef}, {m.to, &m.toRef}} {
		if err := q.QueryRowContext(ctx, `SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, a.id).
			Scan(a.ref); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return m, err
		}
	}
	if !from.Valid || !dep.Valid {
		return m, actions.Conflict("the old app or its version is gone, so there is no way back")
	}
	var onward string
	err = q.QueryRowContext(ctx, `SELECT COALESCE(p.name || '/' || s.name, a.to_ref) FROM app_moves a LEFT JOIN services s ON s.id = a.to_service_id
		LEFT JOIN projects p ON p.id = s.project_id WHERE a.from_service_id = ? AND a.mode = 'move' AND a.state IN ('preparing', 'running', 'switched', 'returning') LIMIT 1`, m.to).Scan(&onward)
	if err == nil {
		return m, actions.Conflict("it is at %s now: go back there first", onward)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return m, err
	}
	for _, c := range []struct {
		query string
		args  []any
		why   string
	}{
		// One app has one such address (UNIQUE): the commit would fail after the outage.
		{`SELECT EXISTS (SELECT 1 FROM webhooks a, webhooks b WHERE a.service_id = ? AND b.service_id = ?)`, []any{m.from, m.to},
			m.fromRef + " and " + m.toRef + " each have a webhook: remove the one of " + m.fromRef + " first"},
		{`SELECT EXISTS (SELECT 1 FROM image_hooks a, image_hooks b WHERE a.service_id = ? AND b.service_id = ?)`, []any{m.from, m.to},
			m.fromRef + " and " + m.toRef + " each have an address for CI: remove the one of " + m.fromRef + " first"},
		// The job would fail on each of these.
		{`SELECT EXISTS (SELECT 1 FROM spare_volumes WHERE service_id = ? AND state = 'found')`, []any{m.from},
			"ServerDock found newer data of " + m.fromRef + " that its records do not know: keep its current data first (volumes.keep_current); the newer data can be switched to after going back"},
		{`SELECT env_lost FROM services WHERE id = ?`, []any{m.from}, "the variables of " + m.fromRef + " were lost with the master key: save them again first"},
		{`SELECT files_lost FROM services WHERE id = ?`, []any{m.from}, "the config files of " + m.fromRef + " were lost with the master key: save them again first"},
		{`SELECT EXISTS (SELECT 1 FROM jobs WHERE lock_key IN ('service:' || ?, 'service:' || ?) AND state IN ('queued', 'running'))`, []any{m.from, m.to}, "a job of one of the two apps is queued or running"},
		// Handed over, it would serve nothing on an enrolled server and stay taken.
		{`SELECT ?2 <> '' AND ?3 = '' AND EXISTS (SELECT 1 FROM services WHERE id = ?1 AND public_port IS NOT NULL)`, []any{m.to, m.fromServer, m.toServer},
			"remove the public port of the moved app first: an app on another server has none"},
	} {
		var yes bool
		if err := q.QueryRowContext(ctx, c.query, c.args...).Scan(&yes); err != nil {
			return m, err
		}
		if yes {
			return m, actions.Conflict("%s", c.why)
		}
	}
	// The names go back too, if they still can. That they cannot is never a reason to stay:
	// the person is asked to go back without them.
	var swapped bool
	var project string
	if err := q.QueryRowContext(ctx, `SELECT m.swapped, p.name FROM app_moves m JOIN services f ON f.id = m.from_service_id
		JOIN projects p ON p.id = f.project_id WHERE m.id = ?`, m.id).Scan(&swapped, &project); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return m, err
	}
	m.swapped = swapped
	if swapped {
		why, err := keepNameRefusal(ctx, q, m.id)
		if err != nil {
			return m, err
		}
		if why != "" {
			m.namesStay = project + " keeps its name, because " + why
		}
	}
	return m, samePin(ctx, q, m.fromServer, m.fromPin)
}

func (d *svcDeps) goBack(ctx context.Context, c actions.Call, in GoBackIn) (GoBackOut, error) {
	var out GoBackOut
	queue, ok := d.Jobs.(moveQueue)
	if !ok || d.Box == nil || d.Hooks == nil || d.Hooks.MoveTransfer == nil {
		return out, actions.Unavailable("moving apps is not available on this server")
	}
	app, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return out, err
	}
	m, err := judgeBack(ctx, d.DB.R, app.id)
	if err != nil {
		return out, err
	}
	// Going back starts the old app: what was stopped stays so until a person starts it.
	if err := refuseStopped(ctx, d.DB.R, m.to); err != nil {
		return out, err
	}
	old, err := d.loadID(ctx, m.from)
	if err != nil {
		return out, err
	}
	if err := d.serverGate(ctx, m.from); err != nil {
		return out, err
	}
	// Sent by the person, the tick is honoured also for a server that is connected: one that
	// is taken over answers and does not stop the app.
	ticked := slices.Contains(in.Accept, tickServerAway)
	unreachable := d.serverAway(ctx, m)
	away := unreachable || ticked && m.toServer != ""
	var src sourceDeploy
	if err := d.DB.R.QueryRowContext(ctx, `SELECT id, number, snapshot_json, image_id, repo_digest FROM deploys WHERE id = ?`, m.fromDeploy).
		Scan(&src.id, &src.number, &src.snapshot, &src.imageID, &src.repoDigest); err != nil {
		return out, err
	}
	snap, err := pinned(src.snapshot, src.imageID, src.repoDigest)
	if err != nil {
		return out, err
	}
	snap.Move = m.id
	snap.withoutCommands()
	if err := savedAgain(ctx, d.DB.R, m.from, &snap); err != nil {
		return out, err
	}
	if err := snap.Validate(); err != nil {
		return out, actions.InvalidInput("%v", err)
	}
	raw, err := snap.Marshal()
	if err != nil {
		return out, err
	}
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := stillAdmin(ctx, tx, c.Actor); err != nil {
			return err
		}
		again, err := judgeBack(ctx, tx, app.id)
		if err != nil {
			return err
		}
		if again.id != m.id {
			return actions.Conflict("the move changed while this was being queued; try again")
		}
		// Going back deploys, and the row it makes is the old app's, so the new app is asked
		// here (plan 0074).
		if err := jobs.RefuseLocked(ctx, tx, again.to, "deploy", false); err != nil {
			return err
		}
		planned, err := d.backPlan(ctx, tx, again, unreachable, nil)
		if err != nil {
			return err
		}
		// A name that cannot go back is said before anything about the plan's value.
		if len(planned.Blocks) > 0 {
			return actions.Conflict("%s", planned.Blocks[0])
		}
		if why := d.siteGate(ctx, again.fromServer, planned.Domains); why != "" {
			return actions.Conflict("%s", why)
		}
		if in.Plan != planned.Plan {
			return errPlanChanged()
		}
		for _, t := range planned.Ticks {
			if slices.Contains(in.Accept, t.Key) {
				continue
			}
			if t.Key == tickServerAway {
				return actions.ConflictCode(CodeServerAway, "%s cannot be asked to stop the app. It may still run there until that server is back: accept that to go back", agent.CleanText(m.toServer, 64))
			}
			return actions.ConflictCode(t.Key, "tick %q first: %s", t.Key, t.Text)
		}
		if err := d.moveTrust(ctx, tx, m.to, m.fromServer, in.AcceptNames); err != nil {
			return err
		}
		// What the job acts on: what was asked for, not what would be needed by now.
		back := []string{}
		if away {
			back = append(back, tickServerAway)
		}
		if again.namesStay != "" {
			back = append(back, tickNamesStay)
		}
		stored, err := json.Marshal(back)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE app_moves SET state = 'returning', step = '', reason_code = NULL, reason = NULL, choices_json = json_set(choices_json, '$.back', json(?))
			WHERE id = ? AND state = 'switched'`, string(stored), m.id); err != nil {
			return err
		}
		q, err := queue.EnqueueDataDeployTx(ctx, tx, jobs.NewDataDeploy{ServiceID: m.from, Snapshot: raw, Actor: jobs.ActorOf(c.Actor), Confirm: in.Service,
			Bind: func(ctx context.Context, tx *sql.Tx, q jobs.Enqueued) error {
				_, err := tx.ExecContext(ctx, `UPDATE app_moves SET job_id = ?, deploy_id = ? WHERE id = ?`, q.JobID, q.DeployID, m.id)
				return err
			}})
		if err != nil {
			return err
		}
		out = GoBackOut{Move: m.id, Service: old.project + "/" + old.name, Deploy: q.Number, Job: q.JobID}
		return nil
	})
	if err != nil {
		if errors.Is(err, jobs.ErrInvalid) {
			return GoBackOut{}, actions.InvalidInput("%v", strings.TrimPrefix(err.Error(), "jobs: invalid request: "))
		}
		return GoBackOut{}, err
	}
	queue.Notify()
	d.recordMove(ctx, out.Job)
	out.Notice = fmt.Sprintf("What was changed on %s since %s stays there and is not in the old app.", serverShown(m.toServer), m.upAt)
	return out, nil
}

// savedAgain points the old version at the app's present variables and config files where the
// ones it ran with are gone: they were lost with the master key and have been saved again.
func savedAgain(ctx context.Context, q jobs.RowQuerier, service int64, snap *Snapshot) error {
	for _, v := range []struct {
		table, column string
		number        *int
		id            *int64
	}{
		{"service_env_versions", "env_version_id", &snap.EnvVersion, &snap.EnvVersionID},
		{"service_file_versions", "file_version_id", &snap.FileVersion, &snap.FileVersionID},
	} {
		if *v.id == 0 {
			continue
		}
		var there bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM `+v.table+` WHERE id = ? AND service_id = ?)`, *v.id, service).Scan(&there); err != nil {
			return err
		}
		if there {
			continue
		}
		var number, id sql.NullInt64
		err := q.QueryRowContext(ctx, `SELECT v.version, v.id FROM services s JOIN `+v.table+` v ON v.id = s.`+v.column+` WHERE s.id = ?`, service).Scan(&number, &id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		*v.number, *v.id = int(number.Int64), id.Int64
	}
	if snap.SharedProjectID == 0 && snap.SharedEnvironmentID == 0 {
		return nil
	}
	now, _, err := currentSharedIDs(ctx, q, service)
	if err != nil {
		return err
	}
	for _, v := range []struct {
		id  *int64
		now int64
	}{{&snap.SharedProjectID, now.project}, {&snap.SharedEnvironmentID, now.environment}} {
		if *v.id == 0 {
			continue
		}
		var there bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM shared_env_versions WHERE id = ?)`, *v.id).Scan(&there); err != nil {
			return err
		}
		if !there {
			*v.id = v.now
		}
	}
	return nil
}
