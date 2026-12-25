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
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0044, D3: the job adopt, as far as the data copied: state "starting", where the
// deploys begin. Every state write names the job and the state it expects (M1), what a
// container had is in its row before the container is touched (D3-4), and nothing of the old
// app is ever removed or renamed. Whatever fails, the job just ends: jobs.ReturnTx, called
// by the job's end, is the one way back.

// ActorRefresher judges a queued job's actor again (auth.Store).
type ActorRefresher interface {
	RefreshJobActor(ctx context.Context, a actions.Actor, enqueuedAt time.Time) (actions.Actor, error)
}

// Runner runs the job adopt.
type Runner struct {
	d   Deps
	inv *actions.SystemInvoker
}

type runIn struct {
	Job     int64  `json:"job"`
	Project string `json:"project"`
}

// Validate implements actions.Validator.
func (in runIn) Validate() error {
	if in.Job <= 0 || policy.ValidateName(in.Project) != nil {
		return errors.New("job, project: a job and its project's name")
	}
	return nil
}

type runOut struct{}

// errStepsNotBuilt ends the job after the copy. The deploys are step D4.
var errStepsNotBuilt = fmt.Errorf("%w: the data is copied, but the new app cannot be deployed yet", ErrNotBuilt)

// RegisterStart adds adopt.start and the job-only action that runs what it queues.
//
// The server does not call it yet: an adoption stops the old app, and until the return job
// exists (plan 0044, D4) nothing would start it again. So there is no API, CLI or panel for
// it, and only tests run it. D4 wires it, with SetInvoker and Run.
func RegisterStart(r *actions.Registry, d Deps) *Runner {
	x := &Runner{d: d}
	actions.Register(r, actions.Def[StartIn, StartOut]{
		Name: "adopt.start", Summary: "Adopt containers that already run on this server: stop them, copy their data into new volumes and make a ServerDock project of them. The old containers and their data are kept. Needs a signed-in admin, fresh two-factor confirmation and the new project's name typed.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in StartIn) string { return in.Project },
		Execute: func(ctx context.Context, c actions.Call, in StartIn) (StartOut, error) {
			return queue(ctx, x.d, c.Actor, in)
		},
	})
	actions.Register(r, actions.Def[runIn, runOut]{
		Name: "jobs.run_adopt", Summary: "Run a queued adoption (only the job runner can invoke this, as the actor that queued it; fresh two-factor confirmation is checked again).",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, JobOnly: true,
		Target: func(in runIn) string { return in.Project },
		Execute: func(ctx context.Context, c actions.Call, in runIn) (runOut, error) {
			return runOut{}, x.adopt(ctx, c.Actor, in.Job)
		},
	})
	return x
}

// SetInvoker gives the runner the system invoker.
func (x *Runner) SetInvoker(inv *actions.SystemInvoker) { x.inv = inv }

// Run is the jobs.RunFunc of a job adopt.
func (x *Runner) Run(ctx context.Context, j jobs.Job) error {
	if x.inv == nil || x.d.Refresh == nil || j.Kind != jobs.KindAdopt {
		return ErrNotBuilt
	}
	const name = "jobs.run_adopt"
	reqID := jobs.RequestID(j.ID, j.Attempt)
	raw, _ := json.Marshal(runIn{Job: j.ID, Project: j.Confirm})
	rebuilt, err := j.RebuildActor(x.inv)
	if err != nil {
		_ = x.inv.RecordDenied(ctx, actions.Actor{}, name, raw, "the job's stored actor is not valid", reqID)
		return fmt.Errorf("%w: the job's stored actor is not valid", actions.ErrDenied)
	}
	actor, err := x.d.Refresh.RefreshJobActor(ctx, rebuilt, j.EnqueuedAt)
	if err != nil {
		if errors.Is(err, actions.ErrDenied) {
			_ = x.inv.RecordDenied(ctx, rebuilt, name, raw, "the actor may no longer do this", reqID)
		}
		return err
	}
	_, err = x.inv.InvokeAs(ctx, actor, name, raw, actions.Options{Confirm: j.Confirm, RequestID: reqID})
	return err
}

// adoption is one run of the job.
type adoption struct {
	Deps
	id, job int64
	actor   actions.Actor
	state   string
	project string
	source  string
	digest  string
	limit   int
	chosen  choices
	old     []old // by position
}

type old struct {
	oldContainer
	ref     agentops.AdoptRef
	service int64
	running bool
	restart string
	grace   int
	mounts  []oldMount
}

type oldMount struct{ target, kind, source, newName string }

// errNotOurs: the adoption is no longer this job's, or not in the state it left it.
var errNotOurs = errors.New("the adoption was taken over: nothing more is touched")

func (x *Runner) adopt(ctx context.Context, actor actions.Actor, job int64) error {
	a := &adoption{Deps: x.d, job: job, actor: actor}
	if err := a.load(ctx); err != nil {
		return err
	}
	err := a.run(ctx)
	if err != nil && !errors.Is(err, errNotOurs) {
		a.say(context.WithoutCancel(ctx), err)
	}
	return err
}

// say writes why the adoption did not go on. No error of this job holds a value: values are
// read only by adopt.start, and the agent's texts name places.
func (a *adoption) say(ctx context.Context, cause error) {
	text := agent.CleanText(cause.Error(), 500)
	if errors.Is(cause, context.DeadlineExceeded) {
		text = fmt.Sprintf("the outage limit of %d minutes was reached", a.limit)
	}
	if _, err := a.DB.W.ExecContext(ctx, `UPDATE adoptions SET reason = ? WHERE id = ? AND job_id = ?`, text, a.id, a.job); err != nil {
		return // the job's error says it too
	}
}

func (a *adoption) load(ctx context.Context) error {
	var chosen string
	err := a.DB.R.QueryRowContext(ctx, `SELECT id, state, project_name, source_name, digest, limit_min, choices_json FROM adoptions WHERE job_id = ?`, a.job).
		Scan(&a.id, &a.state, &a.project, &a.source, &a.digest, &a.limit, &chosen)
	if errors.Is(err, sql.ErrNoRows) {
		return errNotOurs
	}
	if err != nil {
		return err
	}
	if a.state != jobs.AdoptionQueued {
		return errNotOurs
	}
	if err := json.Unmarshal([]byte(chosen), &a.chosen); err != nil {
		return errors.New("what was chosen cannot be read")
	}
	rows, err := a.DB.R.QueryContext(ctx, `SELECT container_id, container_name, created, started_at, service_id, was_running, restart_name
		FROM adoption_containers WHERE adoption_id = ? ORDER BY position`, a.id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var o old
		var created string
		if err := rows.Scan(&o.ID, &o.Name, &created, &o.StartedAt, &o.service, &o.running, &o.restart); err != nil {
			return err
		}
		t, err := time.Parse(time.RFC3339Nano, created)
		if err != nil {
			return errors.New("a stored creation time cannot be read")
		}
		o.ref = agentops.AdoptRef{ID: o.ID, Created: t.Unix()}
		a.old = append(a.old, o)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for i := range a.old {
		mounts, err := a.DB.R.QueryContext(ctx, `SELECT target, kind, source, coalesce(new_name, '') FROM adoption_mounts
			WHERE adoption_id = ? AND container_id = ? ORDER BY target`, a.id, a.old[i].ID)
		if err != nil {
			return err
		}
		defer mounts.Close()
		for mounts.Next() {
			var m oldMount
			if err := mounts.Scan(&m.target, &m.kind, &m.source, &m.newName); err != nil {
				return err
			}
			a.old[i].mounts = append(a.old[i].mounts, m)
		}
		if err := mounts.Err(); err != nil {
			return err
		}
		mounts.Close()
	}
	return nil
}

// write runs a statement that changes a row of this adoption only while it is this job's and
// in the state the job left it (M1).
func (a *adoption) write(ctx context.Context, query string, args ...any) error {
	res, err := a.DB.W.ExecContext(ctx, query+` AND EXISTS (SELECT 1 FROM adoptions WHERE id = ? AND job_id = ? AND state = ?)`,
		append(args, a.id, a.job, a.state)...)
	return changed(res, err)
}

func changed(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(errNotOurs, err)
	}
	return nil
}

// to is the adoption's next state.
func (a *adoption) to(ctx context.Context, state string) error {
	res, err := a.DB.W.ExecContext(ctx, `UPDATE adoptions SET state = ? WHERE id = ? AND job_id = ? AND state = ?`, state, a.id, a.job, a.state)
	if err := changed(res, err); err != nil {
		return err
	}
	a.state = state
	return nil
}

// ours asks before a Docker call that no row write stands before.
func (a *adoption) ours(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var yes bool
	if err := a.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM adoptions WHERE id = ? AND job_id = ? AND state = ?)`,
		a.id, a.job, a.state).Scan(&yes); err != nil {
		return err
	}
	if !yes {
		return errNotOurs
	}
	return nil
}

// again reads the containers once more and compares the digest, before the first stop.
func (a *adoption) again(ctx context.Context) ([]agentops.AdoptContainer, error) {
	differs := errors.New("the containers changed since the plan was confirmed: nothing was stopped")
	inv, err := a.Ops.Inventory(ctx)
	if err != nil {
		return nil, errors.New("Docker cannot be read")
	}
	sel, err := choose(inv, a.chosen.In)
	if err != nil {
		return nil, differs
	}
	read, err := a.Ops.AdoptRead(ctx, sel.refs)
	if err != nil {
		return nil, errors.New("Docker cannot be read")
	}
	ms := members(read.Containers, a.chosen.In)
	for i := range ms {
		if ms[i].c.ImageID != "" {
			ms[i].image, _, _ = judgeImage(ctx, a.Deps, ms[i].c)
		}
	}
	if digest(a.project, a.limit, sel.leftID, ms) != a.digest {
		return nil, differs
	}
	return read.Containers, nil
}

func (a *adoption) run(ctx context.Context) error {
	read, err := a.again(ctx)
	if err != nil {
		return err
	}
	if err := a.to(ctx, jobs.AdoptionCreating); err != nil {
		return err
	}
	for _, o := range a.old {
		for _, m := range o.mounts {
			if m.kind == agentops.AdoptFile {
				continue
			}
			if err := a.ours(ctx); err != nil {
				return err
			}
			if err := a.Ops.VolumeCreateNew(ctx, policy.VolumeDockerName(a.Instance, o.service, m.newName), o.service); err != nil {
				return fmt.Errorf("the new volume for %s of %s cannot be made: %w", m.target, o.Name, err)
			}
		}
	}
	// SHOULD 5: the way back by hand is on disk before anything of the old app is touched.
	var commands []string
	for _, o := range a.old {
		if i := slices.IndexFunc(read, func(c agentops.AdoptContainer) bool { return c.ID == o.ID }); i >= 0 {
			commands = append(commands, byHand(read[i])...)
		}
	}
	if err := writeByHand(a.Data, a.id, a.source, a.project, commands); err != nil {
		return fmt.Errorf("the commands that bring the old app back cannot be written: %w", err)
	}
	for i := range a.old {
		a.old[i].grace = 10
		for _, c := range read {
			if c.ID == a.old[i].ID && c.StopGraceS >= 0 {
				a.old[i].grace = c.StopGraceS
			}
		}
	}

	if err := a.to(ctx, jobs.AdoptionStopping); err != nil {
		return err
	}
	outage, done, err := a.stop(ctx)
	defer done()
	if err != nil {
		return err
	}
	if err := a.check(outage); err != nil {
		return err
	}
	if err := a.to(outage, jobs.AdoptionCopying); err != nil {
		return err
	}
	if err := a.copy(outage); err != nil {
		return err
	}
	if err := a.check(outage); err != nil {
		return err
	}
	if err := a.to(outage, jobs.AdoptionStarting); err != nil {
		return err
	}
	return errStepsNotBuilt
}

// stop stops the old containers, the last started first. The context it returns ends when the
// outage limit does, counted from the first stop.
func (a *adoption) stop(ctx context.Context) (context.Context, context.CancelFunc, error) {
	outage, done := ctx, context.CancelFunc(func() {})
	stopped := false
	const row = `UPDATE adoption_containers SET %s WHERE adoption_id = ? AND container_id = ?`
	for i := len(a.old) - 1; i >= 0; i-- {
		o := &a.old[i]
		if err := outage.Err(); err != nil {
			return outage, done, err
		}
		// The row already holds the old policy, whether it ran and since when. It is marked
		// before the container is changed.
		if o.restart != "" && o.restart != "no" {
			if err := a.write(outage, fmt.Sprintf(row, "policy_touched = 1"), a.id, o.ID); err != nil {
				return outage, done, err
			}
			if err := a.Ops.AdoptPolicy(outage, agentops.AdoptPolicyArgs{Ref: o.ref, Name: "no"}); err != nil {
				return outage, done, fmt.Errorf("the restart policy of %s cannot be changed: %w", o.Name, err)
			}
		}
		if !o.running {
			continue
		}
		if err := a.write(outage, fmt.Sprintf(row, "stop_touched = 1"), a.id, o.ID); err != nil {
			return outage, done, err
		}
		if !stopped {
			now := time.Now()
			res, err := a.DB.W.ExecContext(outage, `UPDATE adoptions SET stopped_at = ? WHERE id = ? AND job_id = ? AND state = ?`,
				jobs.FormatTime(now), a.id, a.job, a.state)
			if err := changed(res, err); err != nil {
				return outage, done, err
			}
			outage, done = context.WithDeadline(ctx, now.Add(time.Duration(a.limit)*time.Minute))
			stopped = true
		}
		if err := outage.Err(); err != nil {
			return outage, done, err
		}
		// M2: a stop that was sent goes on in Docker, so it is waited for past a cancel.
		wait, cancel := context.WithTimeout(context.WithoutCancel(outage), time.Duration(o.grace)*time.Second+40*time.Second)
		state, err := a.Ops.AdoptStop(wait, agentops.AdoptStopArgs{Ref: o.ref, GraceS: o.grace})
		cancel()
		if err != nil {
			return outage, done, fmt.Errorf("%s cannot be stopped: %w", o.Name, err)
		}
		if state.Running {
			return outage, done, fmt.Errorf("%s did not stop", o.Name)
		}
		o.StartedAt = state.StartedAt // M5: it may have been restarted since it was read
		if err := a.write(context.WithoutCancel(outage), fmt.Sprintf(row, "started_at = ?"), state.StartedAt, a.id, o.ID); err != nil {
			return outage, done, err
		}
	}
	return outage, done, outage.Err()
}

// check is M5 and D3-6, over a fresh read.
func (a *adoption) check(ctx context.Context) error {
	refs := make([]agentops.AdoptRef, len(a.old))
	list := make([]oldContainer, len(a.old))
	allowed := map[string]bool{}
	for _, id := range a.chosen.Allowed {
		allowed[id] = true
	}
	for i, o := range a.old {
		refs[i], list[i] = o.ref, o.oldContainer
	}
	read, err := a.Ops.AdoptRead(ctx, refs)
	if err != nil {
		return errors.Join(errors.New("the old containers cannot be read"), ctx.Err())
	}
	return stillStopped(read, list, allowed)
}

// copy copies every mount into its new volume, and keeps single files as secret config files.
func (a *adoption) copy(ctx context.Context) error {
	const row = `UPDATE adoption_mounts SET %s WHERE adoption_id = ? AND container_id = ? AND target = ?`
	for _, o := range a.old {
		var files []policy.ConfigFile
		var targets []string
		for _, m := range o.mounts {
			if err := a.write(ctx, fmt.Sprintf(row, "state = 'copying'"), a.id, o.ID, m.target); err != nil {
				return err
			}
			if m.kind == agentops.AdoptFile {
				data, err := a.Ops.AdoptFile(ctx, agentops.AdoptFileArgs{Ref: o.ref, Target: m.target, Source: m.source})
				if err != nil {
					return errors.Join(fmt.Errorf("the file at %s of %s cannot be read: %w", m.target, o.Name, err), ctx.Err())
				}
				if !utf8.Valid(data) || strings.IndexByte(string(data), 0) >= 0 {
					return fmt.Errorf("the file at %s of %s is not text, so ServerDock cannot keep it", m.target, o.Name)
				}
				files = append(files, policy.ConfigFile{Path: m.target, Mode: policy.DefaultFileMode, Content: string(data)})
				targets = append(targets, m.target)
				continue
			}
			res, err := a.Ops.AdoptCopy(ctx, agentops.AdoptCopyArgs{Ref: o.ref, Target: m.target, Kind: m.kind, Source: m.source,
				Volume: policy.VolumeDockerName(a.Instance, o.service, m.newName), Service: o.service})
			if err != nil {
				return errors.Join(fmt.Errorf("the data at %s of %s was not copied: %w", m.target, o.Name, err), ctx.Err())
			}
			if err := a.write(ctx, fmt.Sprintf(row, "state = 'checked', entries = ?, bytes = ?"), res.Entries, res.Bytes, a.id, o.ID, m.target); err != nil {
				return err
			}
		}
		if len(files) == 0 {
			continue
		}
		if err := a.keep(ctx, o, files, targets); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// keep seals the files of one service and marks their mounts, in one transaction.
func (a *adoption) keep(ctx context.Context, o old, files []policy.ConfigFile, targets []string) error {
	return a.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := deploy.InsertAdoptedFilesTx(ctx, tx, a.Box, o.service, files, a.actor, time.Now()); err != nil {
			return fmt.Errorf("the files of %s cannot be kept: %w", o.Name, err)
		}
		for i, target := range targets {
			res, err := tx.ExecContext(ctx, `UPDATE adoption_mounts SET state = 'checked', entries = 1, bytes = ? WHERE adoption_id = ? AND container_id = ? AND target = ?
				AND EXISTS (SELECT 1 FROM adoptions WHERE id = ? AND job_id = ? AND state = ?)`, len(files[i].Content), a.id, o.ID, target, a.id, a.job, a.state)
			if err := changed(res, err); err != nil {
				return err
			}
		}
		return nil
	})
}
