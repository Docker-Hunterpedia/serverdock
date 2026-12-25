package adopt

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
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0044, D4: the one way back, the job adopt_return. It can run twice and can be killed
// anywhere: every step looks at what is there and does what is missing. The new app is gone
// before the old one starts, and nothing of the old app is removed or renamed.

// giveBack runs one try of the return.
func (x *Runner) giveBack(ctx context.Context, j jobs.Job) error {
	a := &adoption{Deps: x.d, x: x, job: j.ID}
	var chosen string
	err := a.DB.R.QueryRowContext(ctx, `SELECT id, state, project_name, source_name, choices_json FROM adoptions WHERE job_id = ?`, j.ID).
		Scan(&a.id, &a.state, &a.project, &a.source, &chosen)
	if errors.Is(err, sql.ErrNoRows) || err == nil && a.state != jobs.AdoptionReturning {
		return nil // taken over, or already done
	}
	if err != nil {
		return jobs.Retryable(err) // one read that failed must not leave the old app down
	}
	// A stored actor that cannot be rebuilt: the rows name the system, as at every retry.
	if a.actor, err = a.returnActor(j); err != nil {
		a.actor = actions.Actor{}
		if a.Log != nil {
			a.Log.Warn("adoption: the actor of a way back cannot be rebuilt; it goes on as the system", "adoption", a.id, "err", agent.CleanText(err.Error(), 200))
		}
	}
	x.writeLate(ctx)
	defer x.writeLate(context.WithoutCancel(ctx))
	err = a.giveBack(ctx, chosen)
	if err != nil && !errors.Is(err, errNotOurs) {
		a.sayWayBack(context.WithoutCancel(ctx), err.Error())
		return jobs.Retryable(err) // ten tries, each of which does what is missing
	}
	return err
}

// wayBack starts what is added to the reason when the way back fails: why the adoption did
// not go on stays in front of it, and a later try replaces what the earlier one said.
const wayBack = " | the way back: "

// firstReason is the reason without what a try of the way back added.
const firstReason = `CASE WHEN instr(reason, '` + wayBack + `') > 0 THEN substr(reason, 1, instr(reason, '` + wayBack + `') - 1) ELSE reason END`

func (a *adoption) sayWayBack(ctx context.Context, text string) {
	if _, err := a.DB.W.ExecContext(ctx, `UPDATE adoptions SET reason = substr(concat_ws('`+wayBack+`', coalesce(substr(`+firstReason+`, 1, 200), ''), ?), 1, 512) WHERE id = ? AND job_id = ?`,
		agent.CleanText(text, 500), a.id, a.job); err != nil {
		return // the job's error says it too
	}
}

// resolve ends the alert of an adoption that no longer needs anybody.
func (d Deps) resolve(adoption int64) {
	if d.Resolve != nil {
		d.Resolve(jobs.AdoptionAlertKey(adoption))
	}
}

// resolveGone ends the "not fully back" alerts of the old app of adoption: the app is adopted
// now, or all of it is back.
func (a *adoption) resolveGone(ctx context.Context) {
	if a.Resolve == nil {
		return
	}
	rows, err := a.DB.R.QueryContext(ctx, `SELECT old.id FROM adoptions old, adoptions now
		WHERE now.id = ? AND old.source_name = now.source_name AND old.id <= now.id AND old.state = 'returned'`, a.id)
	if err != nil {
		return // the person can still close the case
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			a.Resolve(jobs.AdoptionGoneKey(id))
		}
	}
}

// returnActor is who the audit rows name: the person who asked, else the system.
func (a *adoption) returnActor(j jobs.Job) (actions.Actor, error) {
	if j.Actor.Kind == "system" || a.x.inv == nil {
		return actions.Actor{}, nil
	}
	return j.RebuildActor(a.x.inv)
}

func (a *adoption) giveBack(ctx context.Context, chosen string) error {
	if err := a.rows(ctx, chosen); err != nil {
		return err
	}
	if err := a.awaitDocker(ctx); err != nil {
		return err
	}
	var services []int64
	for _, o := range a.old {
		if o.service != 0 {
			services = append(services, o.service)
		}
	}
	// M3: every new container is stopped before an old one starts.
	left, err := a.x.apps.Clear(ctx, services, func(action, container string, err error) {
		a.record(ctx, action, container, nil, err)
	}, func() error {
		// Durable and kept: a go back that is tried again finds the containers gone.
		return a.DB.WriteTxDurable(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO meta(key, value) VALUES ('adopt_ran:' || ?, '1')`, a.id)
			return err
		})
	})
	if err != nil {
		return fmt.Errorf("the new app could not be stopped, so the old one was not started: %w", err)
	}
	if err := a.ours(ctx); err != nil {
		return err
	}
	failed, gone, there, err := a.startOld(ctx)
	if err != nil {
		return err
	}
	var says []string
	if len(gone) > 0 {
		says = append(says, "these old containers are gone (removed or made again) and were not started: "+strings.Join(gone, ", "))
	}
	if len(failed) > 0 { // the volumes stay: the old app does not run
		return errors.New(strings.Join(append(append(says, failed...), left...), "; "))
	}
	kept, err := a.dropVolumes(ctx, services, there)
	if err != nil {
		return err
	}
	names, err := a.domains(ctx)
	if err != nil {
		return err
	}
	if len(names) > 0 {
		says = append(says, "these domains still point at the new app, which does not run: "+strings.Join(names, ", "))
	}
	if len(kept) > 0 {
		says = append(says, "the new volumes are kept, so delete them only when you no longer need their data: "+strings.Join(kept, ", "))
	}
	// The next try starts nothing new and writes the rows, also after a restart.
	if a.x.writeLate(ctx); a.x.lateRows() > 0 {
		return errors.New("the old app was started, and the audit log cannot be written yet")
	}
	reason := strings.Join(append(says, left...), "; ")
	err = a.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE adoptions SET state = 'returned', step_job_id = NULL, finished_at = ?,
			reason = nullif(substr(concat_ws('; ', nullif(substr(`+firstReason+`, 1, 150), ''), nullif(?, '')), 1, 512), '') WHERE id = ? AND job_id = ? AND state = ?`,
			jobs.FormatTime(time.Now()), agent.CleanText(reason, 500), a.id, a.job, a.state)
		if err := changed(res, err); err != nil || len(gone) == 0 {
			return err
		}
		return jobs.RecordGoneTx(ctx, tx, a.id, time.Now())
	})
	if err != nil {
		return err
	}
	_ = RemoveByHand(a.Data, a.id) // left behind, it only says what is already done
	a.resolve(a.id)
	if len(gone) == 0 {
		a.resolveGone(ctx)
	}
	return nil
}

// domains are the names that still lead to the new app.
func (a *adoption) domains(ctx context.Context) (out []string, err error) {
	rows, err := a.DB.R.QueryContext(ctx, `SELECT d.name FROM domains d JOIN adoption_containers c ON c.service_id = d.service_id WHERE c.adoption_id = ? ORDER BY d.name`, a.id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// awaitDocker waits until Docker answers (M4), so that a restarting daemon does not use up
// the tries.
func (a *adoption) awaitDocker(ctx context.Context) error {
	end := time.Now().Add(a.x.dockerWait)
	for wait := a.x.poll; ; wait = min(2*wait, 30*time.Second) {
		inv, err := a.Ops.Inventory(ctx)
		if err == nil && !inv.Containers.Failed {
			return nil
		}
		if time.Now().After(end) {
			return errors.New("Docker did not answer")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// look reads the old containers that are there; one that is gone, or was made again, is not.
func (a *adoption) look(ctx context.Context) (map[string]agentops.AdoptContainer, error) {
	refs := make([]agentops.AdoptRef, len(a.old))
	for i, o := range a.old {
		refs[i] = o.ref
	}
	read, err := a.Ops.AdoptRead(ctx, refs)
	if err != nil {
		return nil, errors.New("the old containers cannot be read")
	}
	out := map[string]agentops.AdoptContainer{}
	for _, c := range read.Containers {
		if !c.Gone {
			out[c.ID] = c
		}
	}
	return out, nil
}

// startOld gives the old containers their restart policy back and starts, in order, those
// that ran (D4-9). Every one is tried; failed names those that do not run, gone those that
// are not there any more, and there is how the others are afterwards.
func (a *adoption) startOld(ctx context.Context) (failed, gone []string, there map[string]agentops.AdoptContainer, err error) {
	there, err = a.look(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	// M2: a stop that was sent goes on in Docker. One that was touched and still runs as it
	// did is looked at again after its own stop time.
	wait := time.Duration(0)
	for _, o := range a.old {
		if c, ok := there[o.ID]; ok && o.stopTouched && c.Running && c.StartedAt == o.StartedAt {
			grace := 10
			if c.StopGraceS >= 0 {
				grace = c.StopGraceS
			}
			wait = max(wait, time.Duration(grace)*time.Second+a.x.settle)
		}
	}
	if wait > 0 {
		if err := sleep(ctx, wait); err != nil {
			return nil, nil, nil, err
		}
	}
	var started []old
	var goneErr error // said after the others were started
	for _, o := range a.old {
		if _, ok := there[o.ID]; !ok {
			if _, err := a.DB.W.ExecContext(ctx, `UPDATE adoption_containers SET gone = 1 WHERE adoption_id = ? AND container_id = ?`, a.id, o.ID); err != nil {
				goneErr = err
			}
			gone = append(gone, o.Name)
			continue
		}
		if o.policyTouched {
			err := a.audited(ctx, "adopt.restart_policy", o.Name, map[string]any{"policy": o.restart}, func() error {
				return a.Ops.AdoptPolicy(ctx, agentops.AdoptPolicyArgs{Ref: o.ref, Name: o.restart, Max: o.restartMax})
			})
			if err != nil {
				failed = append(failed, "the restart policy of "+o.Name+" could not be set back")
			}
		}
		// Only one that the adoption stopped is started (rows 0 and 1 touched nothing).
		if !o.running || !o.stopTouched {
			continue
		}
		// A container that runs is left alone by the agent.
		if err := a.startAudited(ctx, o.Name, func() error { return a.Ops.AdoptStart(ctx, o.ref) }); err != nil {
			failed = append(failed, o.Name+" could not be started")
			continue
		}
		started = append(started, o)
	}
	if goneErr != nil {
		return nil, nil, nil, goneErr
	}
	if len(started) == 0 {
		return failed, gone, there, nil
	}
	if err := sleep(ctx, a.x.settle); err != nil {
		return nil, nil, nil, err
	}
	there, err = a.look(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, o := range started {
		if !there[o.ID].Running {
			failed = append(failed, o.Name+" was started and does not run")
		}
	}
	return failed, gone, there, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// dropVolumes removes the volumes this adoption made, if it is certain that nothing is only
// in them: every old container is there, every one that ran runs again, the record was not
// brought back by a state restore (which does not know what happened since), and no container
// of the new app ever started (D4-8), by the deploys' stages or by a container that was found. In any doubt they stay, and kept names them: ServerDock
// may keep a volume too long, and never removes one too early.
func (a *adoption) dropVolumes(ctx context.Context, services []int64, there map[string]agentops.AdoptContainer) (kept []string, err error) {
	var doubt bool
	// The stage start is written before Docker is asked to start anything.
	err = a.DB.R.QueryRowContext(ctx, `SELECT coalesce(reason_code, '') = 'restored'
		OR EXISTS (SELECT 1 FROM adoption_containers WHERE adoption_id = adoptions.id AND gone = 1)
		OR EXISTS (SELECT 1 FROM meta WHERE key = 'adopt_ran:' || adoptions.id)
		OR EXISTS (SELECT 1 FROM deploy_stages s JOIN deploys d ON d.id = s.deploy_id JOIN adoption_containers c ON c.service_id = d.service_id
			WHERE c.adoption_id = adoptions.id AND s.stage = 'start' AND s.state IN ('running', 'ok', 'failed'))
		FROM adoptions WHERE id = ?`, a.id).Scan(&doubt)
	if err != nil {
		return nil, err
	}
	for _, o := range a.old {
		if c, ok := there[o.ID]; !ok || o.running && !c.Running {
			doubt = true
		}
	}
	for _, service := range services {
		for _, o := range a.old {
			if o.service != service {
				continue
			}
			for _, m := range o.mounts {
				if m.newName == "" {
					continue
				}
				name := policy.VolumeDockerName(a.Instance, service, m.newName)
				if doubt {
					kept = append(kept, name)
					continue
				}
				err := a.audited(ctx, "adopt.volume_remove", name, nil, func() error { return a.Ops.VolumeRemove(ctx, name, service) })
				if err != nil && !agentops.IsCode(err, agent.CodeNotFound) {
					kept = append(kept, name)
				}
			}
		}
	}
	return kept, nil
}

// audited makes one change of a container and records it: the intent first, then what became
// of it. A change whose intent cannot be written is not made.
func (a *adoption) audited(ctx context.Context, action, target string, args map[string]any, change func() error) error {
	id, e, err := a.intent(ctx, action, target, args)
	if err != nil {
		return errors.New("the audit log cannot be written, so nothing was changed")
	}
	err = change()
	a.outcome(ctx, id, e, err)
	return err
}

// startAudited is audited for one change alone, the start of an old container on the way back:
// with an audit log that cannot be written (a full disk) the old app is started all the same,
// and its row is written later. The old app staying down is worse than a late row.
func (a *adoption) startAudited(ctx context.Context, target string, start func() error) error {
	id, e, err := a.intent(ctx, "adopt.start_old", target, nil)
	if err == nil {
		err = start()
		a.outcome(ctx, id, e, err)
		return err
	}
	res := start()
	a.later(e, res, err)
	return res
}

// later keeps the row of a change that was made while the audit log could not be written.
func (a *adoption) later(e audit.Entry, result, why error) {
	if a.Log != nil {
		a.Log.Error("adoption: the audit log cannot be written; the row of a change comes later", "adoption", a.id, "action", e.Action, "target", e.Target, "err", agent.CleanText(why.Error(), 200))
	}
	a.x.mu.Lock()
	defer a.x.mu.Unlock()
	// One row waits for each change: a try of the way back repeats what the last one did.
	row := lateRow{e, result, time.Now()}
	if i := slices.IndexFunc(a.x.late, func(l lateRow) bool {
		return l.entry.Action == e.Action && l.entry.Target == e.Target && l.entry.ArgsJSON == e.ArgsJSON
	}); i >= 0 {
		a.x.late[i] = row
	} else if len(a.x.late) < 100 {
		a.x.late = append(a.x.late, row)
	}
}

// lateRow is a change whose audit row is still to be written.
type lateRow struct {
	entry  audit.Entry
	result error
	at     time.Time
}

// writeLate writes the audit rows that are waiting; what cannot be written waits on. It is
// asked at each try of a way back and when an adoption starts. A way back does not end while
// rows of it wait, so after a restart its next try makes them again.
func (x *Runner) writeLate(ctx context.Context) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for len(x.late) > 0 {
		row := x.late[0]
		e := row.entry
		e.ArgsJSON = strings.TrimSuffix(e.ArgsJSON, "}") + `,"done_at":"` + jobs.FormatTime(row.at) + `"}`
		id, err := x.d.Audit.Append(ctx, e)
		if err != nil {
			return
		}
		(&adoption{Deps: x.d, x: x}).outcome(ctx, id, e, row.result)
		x.late = x.late[1:]
	}
}

func (x *Runner) lateRows() int {
	x.mu.Lock()
	defer x.mu.Unlock()
	return len(x.late)
}

// record is the row of a change that has been made.
func (a *adoption) record(ctx context.Context, action, target string, args map[string]any, result error) {
	id, e, err := a.intent(ctx, action, target, args)
	if err != nil {
		a.later(e, result, err)
		return
	}
	a.outcome(ctx, id, e, result)
}

func (a *adoption) intent(ctx context.Context, action, target string, args map[string]any) (int64, audit.Entry, error) {
	if args == nil {
		args = map[string]any{}
	}
	args["adoption"] = a.id
	raw, err := json.Marshal(args)
	if err != nil {
		return 0, audit.Entry{}, err
	}
	kind, who := "system", "system"
	if a.actor.Kind() != "" {
		kind, who = string(a.actor.Kind()), a.actor.ID()
	}
	e := audit.Entry{ActorKind: kind, ActorID: who, Executor: "system", Action: action, Target: target, Risk: "destructive",
		Phase: audit.PhaseIntent, Result: audit.ResultPending, ArgsJSON: string(raw)}
	if a.Audit == nil {
		return 0, e, nil
	}
	id, err := a.Audit.Append(context.WithoutCancel(ctx), e)
	return id, e, err
}

func (a *adoption) outcome(ctx context.Context, intent int64, e audit.Entry, result error) {
	if a.Audit == nil {
		return
	}
	e.Phase, e.IntentID, e.Result = audit.PhaseOutcome, intent, audit.ResultOK
	if result != nil {
		e.Result, e.Error = audit.ResultError, agent.CleanText(fmt.Sprint(result), 300)
	}
	_, _ = a.Audit.Append(context.WithoutCancel(ctx), e)
}
