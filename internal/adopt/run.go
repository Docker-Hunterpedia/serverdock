package adopt

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0044, D: the job adopt. It stops the old app, copies its data and deploys the new one,
// service by service. Every state write names the job and the state it expects (M1), what a
// container had is in its row before the container is touched (D3-4), and nothing of the old
// app is ever removed or renamed. Whatever fails, the job just ends: jobs.ReturnTx, called
// by the job's end, is the one way back.

// ActorRefresher judges a queued job's actor again (auth.Store).
type ActorRefresher interface {
	RefreshJobActor(ctx context.Context, a actions.Actor, enqueuedAt time.Time) (actions.Actor, error)
}

// Runner runs the job adopt.
type Runner struct {
	d    Deps
	inv  *actions.SystemInvoker
	apps Apps
	// poll is how often a waited-for deploy is looked at; settle how long a started old
	// container has to stay up (10 s), and dockerWait how long a return waits for Docker.
	poll, settle, dockerWait time.Duration
	minute                   time.Duration // a minute of the outage limit
	// commit writes what a power loss must not take back (store.WriteTxDurable).
	commit func(context.Context, func(*sql.Tx) error) error
	mu     sync.Mutex
	late   []lateRow // audit rows that could not be written when their change was made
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

// RegisterStart adds adopt.start, adopt.go_back, adopt.close and the job-only action that
// runs what adopt.start queues.
//
// Plan 0045 (previews) lands beside this: at the merge, every adopt.* action is refused on a
// preview. A preview is a throwaway copy of an app; it can adopt nothing.
func RegisterStart(r *actions.Registry, d Deps) *Runner {
	x := &Runner{d: d, poll: 500 * time.Millisecond, settle: 10 * time.Second, dockerWait: time.Hour, minute: time.Minute}
	x.commit = func(ctx context.Context, fn func(*sql.Tx) error) error { return d.DB.WriteTxDurable(ctx, fn) }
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
	registerAfter(r, x)
	return x
}

// SetApps gives the runner the deploys (the server's deploy runner is made after the actions).
func (x *Runner) SetApps(apps Apps) { x.apps = apps }

// SetInvoker gives the runner the system invoker.
func (x *Runner) SetInvoker(inv *actions.SystemInvoker) { x.inv = inv }

// Run is the jobs.RunFunc of the jobs adopt and adopt_return. The return is the server's own
// work and goes through no action (D4-10).
func (x *Runner) Run(ctx context.Context, j jobs.Job) error {
	if x.apps != nil && j.Kind == jobs.KindAdoptReturn {
		return x.giveBack(ctx, j)
	}
	if x.inv == nil || x.apps == nil || x.d.Refresh == nil || j.Kind != jobs.KindAdopt {
		return ErrNotBuilt
	}
	x.writeLate(ctx) // rows an earlier way back could not write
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
	x       *Runner
	id, job int64
	actor   actions.Actor
	state   string
	project string
	source  string
	digest  string
	limit   int
	chosen  choices
	old     []old           // by position
	outage  context.Context // ends with the outage limit, from the first stop on
}

type old struct {
	oldContainer
	ref             agentops.AdoptRef
	imageID, digest string
	restartMax      int
	policyTouched   bool
	stopTouched     bool
	gone            bool
	service         int64
	running         bool
	restart         string
	grace           int
	mounts          []oldMount
}

type oldMount struct {
	target, kind, source, newName string
	mode                          int // a single file's, as the plan was confirmed with it
}

// errNotOurs: the adoption is no longer this job's, or not in the state it left it.
var errNotOurs = errors.New("the adoption was taken over: nothing more is touched")

func (x *Runner) adopt(ctx context.Context, actor actions.Actor, job int64) error {
	a := &adoption{Deps: x.d, x: x, job: job, actor: actor}
	if err := a.load(ctx); err != nil {
		return err
	}
	err := a.run(ctx)
	if err != nil && !errors.Is(err, errNotOurs) {
		if errors.Is(context.Cause(ctx), jobs.ErrShutdown) && a.Log != nil {
			a.Log.Warn("ServerDock stops during an adoption: if it does not start again, the commands in this file bring the old app back", "file", byHandPath(a.Data, a.id))
		}
		a.say(context.WithoutCancel(ctx), a.why(ctx, err))
	}
	return err
}

// why is the reason a person reads. It looks at what ended the job's context, which the
// error alone does not say: a cancel, a stop of ServerDock, the outage limit.
func (a *adoption) why(ctx context.Context, err error) string {
	var cancel jobs.CancelCause
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, jobs.ErrShutdown):
		return "ServerDock was stopped while the adoption ran"
	case errors.As(cause, &cancel):
		return cancel.Reason
	case a.outage != nil && errors.Is(context.Cause(a.outage), context.DeadlineExceeded):
		return fmt.Sprintf("the outage limit of %d minutes was reached", a.limit)
	}
	return err.Error()
}

// say writes why the adoption did not go on. No error of this job holds a value: values are
// read only by adopt.start, and the agent's texts name places.
func (a *adoption) say(ctx context.Context, text string) {
	if _, err := a.DB.W.ExecContext(ctx, `UPDATE adoptions SET reason = ? WHERE id = ? AND job_id = ?`, agent.CleanText(text, 500), a.id, a.job); err != nil {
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
	return a.rows(ctx, chosen)
}

// rows reads what was chosen and the old containers' rows.
func (a *adoption) rows(ctx context.Context, chosen string) error {
	if err := json.Unmarshal([]byte(chosen), &a.chosen); err != nil {
		return errors.New("what was chosen cannot be read")
	}
	rows, err := a.DB.R.QueryContext(ctx, `SELECT container_id, container_name, created, started_at, coalesce(service_id, 0), was_running, restart_name, restart_max, image_id, image_digest, policy_touched, stop_touched, gone
		FROM adoption_containers WHERE adoption_id = ? ORDER BY position`, a.id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var o old
		var created string
		if err := rows.Scan(&o.ID, &o.Name, &created, &o.StartedAt, &o.service, &o.running, &o.restart,
			&o.restartMax, &o.imageID, &o.digest, &o.policyTouched, &o.stopTouched, &o.gone); err != nil {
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
	mine, own := a.mine()
	res, err := a.DB.W.ExecContext(ctx, query+mine, append(args, own...)...)
	return changed(res, err)
}

// durably is write for what the way back depends on: the marks of a container, before it is
// touched, and "adopted". The database runs at synchronous=NORMAL, where a power loss can take
// back the last commits: the old app would then stay down with nothing that knows to start it.
// A durable commit syncs the whole log, so the rows written before it are safe with it: the
// adoption's own first rows need no sync of their own, nothing of the old app being touched
// before the first mark.
func (a *adoption) durably(ctx context.Context, query string, args ...any) error {
	return a.x.commit(ctx, func(tx *sql.Tx) error {
		return changed(tx.ExecContext(ctx, query, args...))
	})
}

// mine is the condition of write and durably, to be added to a statement.
func (a *adoption) mine() (string, []any) {
	return ` AND EXISTS (SELECT 1 FROM adoptions WHERE id = ? AND job_id = ? AND state = ?)`, []any{a.id, a.job, a.state}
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
	// The disk may have filled since the plan; asked again while the old app runs.
	if free, err := a.Free(ctx); err != nil {
		return nil, errors.New("the free space on Docker's disk cannot be read: nothing was stopped")
	} else if free < policy.MinFreeBytes {
		return nil, fmt.Errorf("only %s are free on Docker's disk and %s must stay free: nothing was stopped", mib(free), mib(policy.MinFreeBytes))
	}
	ms := members(read.Containers, a.chosen.In)
	for i := range ms {
		if ms[i].c.ImageID != "" {
			var why string
			if ms[i].image, _, why = judgeImage(ctx, a.Deps, ms[i].c); why != "" {
				return nil, fmt.Errorf("%s: %s: nothing was stopped", ms[i].c.Name, why)
			}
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
	// The modes of the single files, as the confirmed read has them.
	for i := range a.old {
		for _, c := range read {
			if c.ID != a.old[i].ID {
				continue
			}
			for k := range a.old[i].mounts {
				for _, m := range c.Mounts {
					if m.Target == a.old[i].mounts[k].target {
						a.old[i].mounts[k].mode = m.FileMode
					}
				}
			}
		}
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
	a.outage = outage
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
	return a.deploy(outage)
}

// deploy deploys the new services one at a time, in start order, and marks the adoption
// adopted when all of them run. Before each and before the end, the old containers are
// still stopped and nobody else has their data (M5).
func (a *adoption) deploy(ctx context.Context) error {
	refs, err := a.services(ctx)
	if err != nil {
		return err
	}
	for _, o := range a.old {
		if err := a.check(ctx); err != nil {
			return err
		}
		if err := a.ours(ctx); err != nil {
			return err
		}
		job, err := a.x.apps.QueueStep(ctx, a.actor, a.id, refs[o.service], o.imageID, o.digest)
		if err != nil {
			return fmt.Errorf("the deploy of %s cannot be queued: %w", refs[o.service], err)
		}
		if err := a.wait(ctx, job); err != nil {
			return fmt.Errorf("the new app of %s did not start: %w", refs[o.service], err)
		}
	}
	if err := a.check(ctx); err != nil {
		return err
	}
	for _, o := range a.old {
		runs, err := a.x.apps.Runs(ctx, o.service)
		if err != nil {
			return errors.New("Docker cannot be read")
		}
		if !runs {
			return fmt.Errorf("the new app of %s does not run any more", refs[o.service])
		}
	}
	// Lost, the next start would send a working new app back.
	if err := a.durably(ctx, `UPDATE adoptions SET state = 'adopted', step_job_id = NULL, finished_at = ? WHERE id = ? AND job_id = ? AND state = ?`,
		jobs.FormatTime(time.Now()), a.id, a.job, a.state); err != nil {
		return err
	}
	a.state = jobs.AdoptionAdopted
	a.resolveGone(ctx)
	for _, o := range a.old {
		a.x.apps.Resync(o.service)
	}
	return nil
}

// services are the <project>/<service> references of the adoption's services.
func (a *adoption) services(ctx context.Context) (map[int64]string, error) {
	out := map[int64]string{}
	for _, o := range a.old {
		var name string
		if err := a.DB.R.QueryRowContext(ctx, `SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, o.service).Scan(&name); err != nil {
			return nil, errors.New("a service of the adoption cannot be read")
		}
		out[o.service] = name
	}
	return out, nil
}

// wait is until the step deploy's job has ended. Whatever ends this job (the outage limit,
// a cancel) also sends the adoption back, and that cancels the deploy.
func (a *adoption) wait(ctx context.Context, job int64) error {
	t := time.NewTicker(a.x.poll)
	defer t.Stop()
	for {
		var state, why string
		err := a.DB.R.QueryRowContext(ctx, `SELECT state, coalesce(error, '') FROM jobs WHERE id = ?`, job).Scan(&state, &why)
		switch {
		case err != nil:
			return errors.Join(errors.New("its job cannot be read"), ctx.Err())
		case state == jobs.StateSucceeded:
			return nil
		case state != jobs.StateQueued && state != jobs.StateRunning:
			return errors.New(agent.CleanText(cmp.Or(why, "the deploy "+state), 300))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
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
			if err := a.mark(outage, fmt.Sprintf(row, "policy_touched = 1"), o.ID); err != nil {
				return outage, done, err
			}
			err := a.audited(outage, "adopt.restart_policy", o.Name, map[string]any{"policy": "no"}, func() error {
				return a.Ops.AdoptPolicy(outage, agentops.AdoptPolicyArgs{Ref: o.ref, Name: "no"})
			})
			if err != nil {
				return outage, done, fmt.Errorf("the restart policy of %s cannot be changed: %w", o.Name, err)
			}
		}
		if !o.running {
			continue
		}
		if err := a.mark(outage, fmt.Sprintf(row, "stop_touched = 1"), o.ID); err != nil {
			return outage, done, err
		}
		if !stopped {
			now := time.Now()
			res, err := a.DB.W.ExecContext(outage, `UPDATE adoptions SET stopped_at = ? WHERE id = ? AND job_id = ? AND state = ?`,
				jobs.FormatTime(now), a.id, a.job, a.state)
			if err := changed(res, err); err != nil {
				return outage, done, err
			}
			outage, done = context.WithDeadline(ctx, now.Add(time.Duration(a.limit)*a.x.minute))
			stopped = true
		}
		if err := outage.Err(); err != nil {
			return outage, done, err
		}
		// M2: a stop that was sent goes on in Docker, so it is waited for past a cancel.
		wait, cancel := context.WithTimeout(context.WithoutCancel(outage), time.Duration(o.grace)*time.Second+40*time.Second)
		var state agentops.AdoptState
		err := a.audited(wait, "adopt.stop", o.Name, nil, func() (err error) {
			state, err = a.Ops.AdoptStop(wait, agentops.AdoptStopArgs{Ref: o.ref, GraceS: o.grace})
			return err
		})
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

// mark durably marks what is about to be done to an old container.
func (a *adoption) mark(ctx context.Context, row, container string) error {
	mine, own := a.mine()
	return a.durably(ctx, row+mine, append([]any{a.id, container}, own...)...)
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
				files = append(files, policy.ConfigFile{Path: m.target, Mode: policy.KeptFileMode(m.mode), Content: string(data)})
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
