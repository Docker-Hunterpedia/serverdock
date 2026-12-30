package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/cron"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The scheduled jobs of the apps (plan 0037). One goroutine sleeps until the next due time;
// with no enabled job it has no timer at all. A run is a goroutine that waits in the agent
// (no polling), at most cronParallel at once. Runs outlive ServerDock: the container keeps
// going through a restart or an update of ServerDock, and the next start waits for it again.
//
// A job never overlaps itself: a time that comes while the last run still goes is recorded as
// skipped. A time that passed while ServerDock was down runs late if it is not older than
// cronLate, else it is recorded as missed.

const (
	cronParallel = 4
	cronLate     = 10 * time.Minute
	// cronNap bounds one sleep, so a clock that was changed is noticed.
	cronNap = 10 * time.Minute
	// maxCronJobs is per service.
	maxCronJobs = 20
)

// CronConfig is what the scheduled jobs need.
type CronConfig struct {
	// Runner has the version's image, variables and mounts at hand, and the ops of every server.
	// It may be set later, with SetRunner, but before Run.
	Runner *Runner
	// Resolver gives the ops to wait on another server without holding up its agent's upgrade.
	// Nil: jobs run on this server only.
	Resolver *Resolver
	// OnTask is told how each run ended (the alert hook). It must not block.
	OnTask func(TaskEvent)
	Log    *slog.Logger
}

// Cron runs the scheduled jobs.
type Cron struct {
	cfg  CronConfig
	wake chan struct{}
	sem  chan struct{}
	wg   sync.WaitGroup

	mu     sync.Mutex
	life   context.Context // nil before Run and after it ended
	active map[int64]*cronRun
	held   map[int64]int // services being deleted
}

// cronRun is a run that is waiting for its turn or going.
type cronRun struct {
	service int64
	cancel  context.CancelCauseFunc
	done    chan struct{}
}

// errLeave ends the wait for a run without ending the run: ServerDock is stopping.
var errLeave = errors.New("ServerDock is stopping")

// NewCron returns a Cron; Run starts it.
func NewCron(cfg CronConfig) *Cron {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &Cron{cfg: cfg, wake: make(chan struct{}, 1), sem: make(chan struct{}, cronParallel), active: map[int64]*cronRun{}, held: map[int64]int{}}
}

// SetRunner gives the Runner to a Cron that was made before it (the actions need the Cron
// first). Call it before Run.
func (c *Cron) SetRunner(r *Runner) { c.cfg.Runner = r }

func (c *Cron) now() time.Time { return c.cfg.Runner.cfg.Now() }

// Wake makes the engine look at the schedules again (one was saved or removed).
func (c *Cron) Wake() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Run runs the schedules until ctx ends. It then returns without ending the runs: their
// containers go on, and the next start picks them up.
func (c *Cron) Run(ctx context.Context) {
	life, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	// Read before the engine takes commands: a command queued from here on has a row of this
	// process, which must not be taken for one that an earlier process left.
	left := c.leftRuns(ctx)
	c.mu.Lock()
	c.life = life
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.life = nil
		c.mu.Unlock()
		cancel(errLeave)
		c.wg.Wait()
	}()
	c.adopt(ctx, left)
	c.wg.Go(func() { c.sweepLocal(life) })
	for {
		next, ok, err := c.tick(ctx)
		if ctx.Err() != nil {
			return
		}
		var due <-chan time.Time
		var t *time.Timer
		switch {
		case err != nil:
			c.cfg.Log.Error("the scheduled jobs could not be read", "err", err.Error())
			t = time.NewTimer(time.Minute)
		case ok:
			t = time.NewTimer(min(max(next.Sub(c.now()), 0), cronNap))
		}
		if t != nil {
			due = t.C
		}
		select {
		case <-ctx.Done():
		case <-due:
		case <-c.wake:
		}
		if t != nil {
			t.Stop()
		}
		if ctx.Err() != nil {
			return
		}
	}
}

type cronJob struct {
	id, service    int64
	name, schedule string
	timezone       string
	command        []string
	timeout        time.Duration
	next           time.Time
	byHand         bool // a person asked for this run: a restore's hold does not stop it (plan 0046)
}

// oneOff reports whether j is a one-off command: those are active under minus their task's id
// (oneoff.go), which no scheduled job has.
func (j cronJob) oneOff() bool { return j.id < 0 }

const cronJobCols = `c.id, c.service_id, c.name, c.schedule, c.timezone, c.command_json, c.timeout_s, ifnull(c.next_at, 0)`

func scanCronJob(s rowScanner) (cronJob, error) {
	var j cronJob
	var raw string
	var timeout, next int64
	if err := s.Scan(&j.id, &j.service, &j.name, &j.schedule, &j.timezone, &raw, &timeout, &next); err != nil {
		return j, err
	}
	j.timeout, j.next = time.Duration(timeout)*time.Second, time.Unix(next, 0)
	if err := json.Unmarshal([]byte(raw), &j.command); err != nil {
		return j, errors.New("a stored command could not be read")
	}
	return j, nil
}

// tick starts what is due and returns the next due time (false: nothing is scheduled).
func (c *Cron) tick(ctx context.Context) (time.Time, bool, error) {
	db := c.cfg.Runner.cfg.DB
	now := c.now()
	rows, err := db.R.QueryContext(ctx, `SELECT `+cronJobCols+` FROM cron_jobs c WHERE c.next_at <= ? ORDER BY c.next_at, c.id`, now.Unix())
	if err != nil {
		return time.Time{}, false, err
	}
	var due []cronJob
	for rows.Next() {
		j, err := scanCronJob(rows)
		if err != nil {
			rows.Close()
			return time.Time{}, false, err
		}
		due = append(due, j)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return time.Time{}, false, err
	}
	for _, j := range due {
		if err := c.fire(ctx, j, now); err != nil {
			return time.Time{}, false, err
		}
	}
	var next sql.NullInt64
	if err := db.R.QueryRowContext(ctx, `SELECT MIN(next_at) FROM cron_jobs WHERE next_at IS NOT NULL`).Scan(&next); err != nil {
		return time.Time{}, false, err
	}
	return time.Unix(next.Int64, 0), next.Valid, nil
}

// fire moves a due job to its next time and starts the run, or records why there is none.
func (c *Cron) fire(ctx context.Context, j cronJob, now time.Time) error {
	db := c.cfg.Runner.cfg.DB
	state, reason := "", ""
	if now.Sub(j.next) > cronLate {
		state, reason = TaskMissed, "ServerDock was not running at that time"
	} else if c.busy(j.id) {
		state, reason = TaskSkipped, "the run before it had not ended"
	} else if c.isHeld(j.service) {
		state, reason = TaskSkipped, heldReason
	}
	mine := false
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		mine = false
		var next any
		s, err := cron.Parse(j.schedule, j.timezone)
		if err == nil {
			if t, ok := s.Next(now); ok {
				next = t.Unix()
			}
		}
		// A schedule this server cannot read any more (its timezone data changed) is switched off.
		res, err := tx.ExecContext(ctx, `UPDATE cron_jobs SET next_at = ?, enabled = ? WHERE id = ? AND next_at = ?`, next, next != nil, j.id, j.next.Unix())
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil // changed or removed meanwhile
		}
		mine = true
		if state != "" {
			return noteTask(ctx, tx, j.service, j.id, state, reason, j.next, now)
		}
		return nil
	})
	if err != nil || !mine || state != "" {
		return err
	}
	if !c.start(j, false) {
		switch { // someone was faster in the same moment
		case c.busy(j.id):
			c.note(j, TaskSkipped, "the run before it had not ended", j.next)
		case c.isHeld(j.service):
			c.note(j, TaskSkipped, heldReason, j.next)
		}
	}
	return nil
}

// heldReason is why a job did not run while Hold kept its service still.
const heldReason = "the service's data was being switched, or the service deleted"

func (c *Cron) isHeld(service int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held[service] > 0
}

func (c *Cron) busy(job int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.active[job]
	return ok
}

// start runs j in a goroutine; false when it may not start now.
func (c *Cron) start(j cronJob, manual bool) bool {
	return c.launch(j, func(ctx context.Context) { c.run(ctx, j, manual) })
}

func (c *Cron) launch(j cronJob, fn func(context.Context)) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, on := c.active[j.id]; on || c.life == nil || c.held[j.service] > 0 {
		return false
	}
	ctx, cancel := context.WithCancelCause(c.life)
	r := &cronRun{service: j.service, cancel: cancel, done: make(chan struct{})}
	c.active[j.id] = r
	c.wg.Go(func() {
		defer func() {
			if p := recover(); p != nil {
				c.cfg.Log.Error("a scheduled job panicked", "job", j.id, "panic", p)
			}
			cancel(nil)
			c.mu.Lock()
			delete(c.active, j.id)
			c.mu.Unlock()
			close(r.done)
		}()
		fn(ctx)
	})
	return true
}

// Stop asks a job's run to end; false when none is going.
func (c *Cron) Stop(job int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.active[job]
	if ok {
		r.cancel(errors.New("it was stopped by hand"))
	}
	return ok
}

// HoldNew lets no run of a service start until release is called, and leaves the ones that
// run to end.
func (c *Cron) HoldNew(service int64) (release func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.held[service]++
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.held[service]--; c.held[service] <= 0 {
			delete(c.held, service)
		}
	}
}

// Hold stops the runs of a service and lets none start until release is called.
func (c *Cron) Hold(ctx context.Context, service int64) (release func()) {
	c.mu.Lock()
	c.held[service]++
	var wait []chan struct{}
	for _, r := range c.active {
		if r.service == service {
			r.cancel(errCommandDeleted)
			wait = append(wait, r.done)
		}
	}
	c.mu.Unlock()
	t := time.NewTimer(taskEndBound)
	defer t.Stop()
	for _, d := range wait {
		select {
		case <-d:
		case <-t.C: // the delete looks for what is left itself
		case <-ctx.Done():
		}
	}
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.held[service]--; c.held[service] <= 0 {
			delete(c.held, service)
		}
	}
}

// Running reports whether a job has a run now.
func (c *Cron) Running(job int64) bool { return c.busy(job) }

// ---- one run ----

// run takes a slot, starts the container and waits for its end.
func (c *Cron) run(ctx context.Context, j cronJob, manual bool) {
	scheduled := j.next
	if manual {
		scheduled = time.Time{}
	}
	wait := time.NewTimer(cronLate)
	defer wait.Stop()
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-wait.C:
		c.note(j, TaskSkipped, "other scheduled jobs were running for too long", scheduled)
		return
	case <-ctx.Done():
		if !errors.Is(context.Cause(ctx), errLeave) {
			c.note(j, TaskSkipped, stopReason(ctx), scheduled)
		}
		return
	}
	r := c.cfg.Runner
	j.byHand = manual
	spec, srv, skip, err := c.spec(ctx, j)
	if skip != "" {
		c.note(j, TaskSkipped, skip, scheduled)
		return
	}
	spec.Manual, spec.Scheduled = manual, scheduled
	start := r.cfg.Now()
	id, ierr := insertTask(ctx, r.cfg.DB, spec, start)
	if errors.Is(ierr, actions.ErrConflict) {
		c.note(j, TaskSkipped, refusal(ierr), scheduled)
		return
	}
	if ierr != nil {
		c.cfg.Log.Error("a scheduled job could not be recorded, so it did not run", "job", j.id, "err", ierr.Error())
		return
	}
	if err != nil {
		c.finish(id, j, taskEnd{State: TaskFailed, Reason: "it was not started: " + agent.CleanText(err.Error(), 240)})
		return
	}
	cid, end := c.startOn(ctx, srv, id, &spec)
	if end != nil {
		c.finish(id, j, *end)
		return
	}
	c.watch(ctx, srv, id, cid, start.Add(spec.Timeout), j, spec)
}

// watch waits for a started run and records its end. When ServerDock itself stops, the run is
// left as it is.
func (c *Cron) watch(ctx context.Context, srv Server, id int64, cid string, deadline time.Time, j cronJob, s taskSpec) {
	end := c.cfg.Runner.waitTask(ctx, leaveOps{TaskOps: c.opsOf(srv), ctx: ctx}, cid, deadline, s)
	if errors.Is(context.Cause(ctx), errLeave) && end.State == TaskCancelled {
		return // the row stays "running": the next start waits for it
	}
	c.finish(id, j, end)
}

func (c *Cron) finish(id int64, j cronJob, e taskEnd) {
	r := c.cfg.Runner
	if err := finishTask(context.Background(), r.cfg.DB, id, e, r.cfg.Now()); err != nil {
		c.cfg.Log.Error("the end of a command could not be recorded", "job", j.id, "task", id, "err", err.Error())
	}
	if c.cfg.OnTask != nil && e.State != TaskCancelled && !j.oneOff() { // nobody is alerted about a command a person started
		c.cfg.OnTask(TaskEvent{Service: j.service, Kind: TaskCron, Cron: j.id, Name: j.name, Failed: e.State != TaskSucceeded, Reason: e.Reason})
	}
}

func (c *Cron) note(j cronJob, state, reason string, scheduled time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), recordBound)
	defer cancel()
	if scheduled.IsZero() {
		scheduled = c.now()
	}
	if err := c.cfg.Runner.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		return noteTask(ctx, tx, j.service, j.id, state, reason, scheduled, c.now())
	}); err != nil {
		c.cfg.Log.Error("a skipped scheduled job could not be recorded", "job", j.id, "err", err.Error())
	}
}

// spec reads the live version of the job's service, now: its image, variables, mounts and
// limits. skip says why there is nothing to run it in; err why it cannot run.
func (c *Cron) spec(ctx context.Context, j cronJob) (s taskSpec, srv Server, skip string, err error) {
	r := c.cfg.Runner
	s = taskSpec{Service: j.service, Kind: TaskCron, Cron: j.id, Command: j.command, Timeout: j.timeout}
	srv = LocalServer()
	rn := &run{r: r, jobCtx: ctx}
	// Nothing runs beside what an adoption moves (plan 0044).
	if err := jobs.Held(ctx, r.cfg.DB.R, j.service, 0); errors.Is(err, jobs.ErrHeld) {
		return s, srv, err.Error(), nil
	} else if err != nil {
		return s, srv, "", errors.New("the app could not be read")
	}
	// Who asked was judged when a run by hand was asked for.
	if j.byHand {
		err = mayRun(ctx, r.cfg.DB.R, r.cfg.Hooks, j.service, 0, nil)
	} else {
		err = mayRunUnattended(ctx, r.cfg.DB.R, r.cfg.Hooks, j.service, 0)
	}
	if err == nil {
		err = refuseStopped(ctx, r.cfg.DB.R, j.service)
	}
	if err != nil {
		return s, srv, refusal(err), nil
	}
	var raw, image, server, attention sql.NullString
	var environment string
	err = r.cfg.DB.R.QueryRowContext(ctx, `SELECT s.project_id, p.name, s.name, p.server_name, p.environment, s.needs_attention, ifnull(d.id, 0), ifnull(d.number, 0), d.snapshot_json, d.image_id
		FROM services s JOIN projects p ON p.id = s.project_id LEFT JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, j.service).
		Scan(&rn.svc.projectID, &rn.svc.project, &rn.svc.name, &server, &environment, &attention, &rn.svc.activeDeploy, &s.Version, &raw, &image)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return s, srv, "the app was deleted", nil
	case err != nil:
		return s, srv, "", errors.New("the app could not be read")
	case !raw.Valid:
		return s, srv, "the app has no live version", nil
	}
	srv = OfProject(server.String, server.Valid)
	rn.svc.id, rn.deploy = j.service, rn.svc.activeDeploy
	if rn.snap, err = ParseSnapshot(raw.String); err != nil {
		return s, srv, "", err
	}
	if !imageIDShape(image.String) {
		return s, srv, "", errors.New("the live version's image is not known")
	}
	env, f := rn.loadEnv(ctx)
	if f != nil {
		return s, srv, "", f
	}
	files, f := rn.loadFiles(ctx)
	if f != nil {
		return s, srv, "", f
	}
	rd, ok := rn.redactor()
	s.Redact, s.Withhold = rd, !ok
	s.In = CreateInput{
		ProjectName: rn.svc.project, ServiceName: rn.svc.name, ProjectID: rn.svc.projectID, ServiceID: j.service, DeployID: rn.deploy,
		ImageID: image.String, Env: env, FQDN: rn.fqdn(ctx), Commit: rn.snap.Commit, Run: rn.snap.Run,
		MemoryMB: rn.snap.MemoryMB, CPUsMilli: rn.snap.CPUsMilli, NoNewPrivileges: rn.snap.NoNewPrivileges, Files: files, Environment: environment,
	}
	for _, m := range rn.snap.Mounts {
		me := policy.MountExpect{Type: m.Kind, Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly}
		if m.Part != "" {
			me.Source += "." + m.Part // the Docker name's hidden part (plan 0042)
		}
		if m.Kind == policy.MountBind {
			// The live version has this very bind: only that it is still allowed is checked again.
			b := r.cfg.Binds
			if b == nil || !b.On() {
				return s, srv, "", errors.New(BindsOffMessage)
			}
			real, err := b.ResolveMany([]string{m.Source})
			if err != nil || len(real) != 1 || real[0] != m.Source {
				return s, srv, "", errors.New("a bind mount of the app is not allowed any more")
			}
		}
		s.In.Mounts = append(s.In.Mounts, me)
	}
	return s, srv, "", nil
}

// startOn starts the run on the app's server. The lease that keeps its agent from being
// upgraded is held for the start only.
func (c *Cron) startOn(ctx context.Context, srv Server, id int64, s *taskSpec) (string, *taskEnd) {
	rr, release := c.cfg.Runner.pick(ctx, srv)
	defer release()
	failed := func(reason string) (string, *taskEnd) {
		if ctx.Err() != nil {
			return "", &taskEnd{State: TaskCancelled, Reason: stopReason(ctx)}
		}
		return "", &taskEnd{State: TaskFailed, Reason: "it was not started: " + agent.CleanText(reason, 240)}
	}
	switch {
	case rr.pickErr != nil:
		return failed(rr.pickErr.Error())
	case !rr.canRunTasks():
		return failed("the agent on " + srv.String() + " is too old to run one: upgrade it on the Servers page")
	case !rr.canRunEnvironment(s.In.Environment):
		return failed("the app is in the " + s.In.Environment + " environment, and the agent on " + srv.String() + " is too old to run one: upgrade it on the Servers page")
	case len(s.In.Files) > 0 && !rr.canWriteFiles():
		return failed("the app has config files, and the agent on " + srv.String() + " is too old to write them: upgrade it on the Servers page")
	}
	subnet, err := rr.cfg.AppNet.Subnet(ctx)
	if err != nil {
		return failed("Docker did not answer")
	}
	s.In.Subnet, s.In.Instance = subnet.String(), rr.cfg.Instance
	s.In.NoRaw = rr.dropsNetRaw()
	s.In.Network, s.In.ProjectNetwork = policy.AppNetworkName(rr.cfg.Instance), rr.cfg.Projects != nil
	for i, m := range s.In.Mounts {
		if m.Type == policy.MountVolume {
			s.In.Mounts[i].Source = policy.VolumeDockerName(rr.cfg.Instance, s.Service, m.Source)
		}
	}
	return rr.startTask(ctx, id, *s)
}

// opsOf is how a run is waited for: on this server directly, on another over whatever session
// it has at the moment of each call.
func (c *Cron) opsOf(srv Server) TaskOps {
	if srv.Local || c.cfg.Resolver == nil {
		return c.cfg.Runner.cfg.Ops
	}
	return farOps{r: c.cfg.Resolver, srv: srv, pause: c.cfg.Runner.cfg.TaskRetry}
}

// farOps waits on an enrolled server without the gate that holds off an agent upgrade. A
// session that is not there is waited for: the command runs on without it.
type farOps struct {
	r     *Resolver
	srv   Server
	pause time.Duration
}

func (f farOps) TaskWait(ctx context.Context, id string, wait time.Duration) (res agentops.TaskWaitResult, err error) {
	until := time.Now().Add(wait)
	for try := 0; ; try++ {
		var l *Lease
		if l, err = f.r.ForStream(ctx, f.srv); err == nil {
			res, err = l.Ops.TaskWait(ctx, id, max(time.Until(until), time.Second))
			l.Release()
		}
		if err == nil || definite(err) || errors.Is(err, ErrServerRevoked) || ctx.Err() != nil {
			return res, err
		}
		if time.Until(until) <= 0 {
			return agentops.TaskWaitResult{}, nil // no news: the caller looks at the deadline
		}
		if !sleepCtx(ctx, min(f.pause<<min(try, 5), max(time.Until(until), time.Millisecond))) {
			return res, err
		}
	}
}

func (f farOps) TaskEnd(ctx context.Context, id string, grace int) (agentops.TaskWaitResult, error) {
	l, err := f.r.ForStream(ctx, f.srv)
	if err != nil {
		return agentops.TaskWaitResult{}, err
	}
	defer l.Release()
	return l.Ops.TaskEnd(ctx, id, grace)
}

func (f farOps) TaskList(ctx context.Context) ([]agentops.ListedTask, error) {
	l, err := f.r.ForStream(ctx, f.srv)
	if err != nil {
		return nil, err
	}
	defer l.Release()
	return l.Ops.TaskList(ctx)
}

func (f farOps) TaskStart(context.Context, agentops.TaskStartArgs) (string, error) {
	return "", ErrNoLease // a start needs the gate (startOn)
}

// leaveOps keeps a run alive when ServerDock stops: the wait ends, the container does not.
type leaveOps struct {
	TaskOps
	ctx context.Context
}

func (l leaveOps) leaving() bool { return errors.Is(context.Cause(l.ctx), errLeave) }

func (l leaveOps) TaskWait(ctx context.Context, id string, wait time.Duration) (agentops.TaskWaitResult, error) {
	if l.leaving() {
		return agentops.TaskWaitResult{}, errLeave
	}
	return l.TaskOps.TaskWait(ctx, id, wait)
}

func (l leaveOps) TaskEnd(ctx context.Context, id string, grace int) (agentops.TaskWaitResult, error) {
	if l.leaving() {
		return agentops.TaskWaitResult{}, nil
	}
	return l.TaskOps.TaskEnd(ctx, id, grace)
}

// ---- after a start of ServerDock, or a sync of a server ----

// leftRuns are the scheduled runs and one-off commands an earlier process left running.
func (c *Cron) leftRuns(ctx context.Context) []leftRun {
	r := c.cfg.Runner
	rows, err := r.cfg.DB.R.QueryContext(ctx, `SELECT `+cronJobCols+`, t.id, ifnull(t.container_id, ''), ifnull(t.deadline_at, 0), p.server_name, ifnull(t.version, 0)
		FROM task_runs t JOIN cron_jobs c ON c.id = t.cron_id JOIN services s ON s.id = t.service_id JOIN projects p ON p.id = s.project_id WHERE t.state = 'running'`)
	if err != nil {
		c.cfg.Log.Error("the running scheduled jobs could not be read", "err", err.Error())
		return c.leftOneOffs(ctx)
	}
	var all []leftRun
	for rows.Next() {
		var l leftRun
		var deadline int64
		j, err := scanCronJob(extraScan{rows, []any{&l.id, &l.cid, &deadline, &l.server, &l.version}})
		if err != nil {
			c.cfg.Log.Error("a running scheduled job could not be read", "err", err.Error())
			continue
		}
		l.job, l.deadline = j, time.Unix(deadline, 0)
		all = append(all, l)
	}
	rows.Close()
	return append(all, c.leftOneOffs(ctx)...)
}

// adopt takes over what an earlier process left running: scheduled runs and one-off commands are waited for again;
// the command of a deploy that ended with that process is ended.
func (c *Cron) adopt(ctx context.Context, left []leftRun) {
	r := c.cfg.Runner
	for _, l := range left {
		if l.cid == "" {
			c.finish(l.id, l.job, taskEnd{State: TaskFailed, Reason: "ServerDock stopped before it had started"})
			continue
		}
		s := taskSpec{Service: l.job.service, Kind: TaskCron, Cron: l.job.id, Command: l.job.command, Timeout: l.job.timeout, Version: l.version}
		if l.job.oneOff() {
			s.Kind, s.Cron = TaskRun, 0
		}
		srv := OfProject(l.server.String, l.server.Valid)
		c.launch(l.job, func(ctx context.Context) {
			// The secrets of the version it runs in: by its number, which may not be the live one now.
			var deploy int64
			_ = r.cfg.DB.R.QueryRowContext(ctx, `SELECT id FROM deploys WHERE service_id = ? AND number = ?`, s.Service, s.Version).Scan(&deploy)
			s.Withhold = true
			if r.cfg.Secrets == nil {
				s.Withhold = false
			} else if deploy > 0 {
				if rd, err := r.cfg.Secrets(ctx, deploy); err == nil {
					s.Redact, s.Withhold = rd, false
				}
			}
			c.watch(ctx, srv, l.id, l.cid, l.deadline, l.job, s)
		})
	}
	// The containers of these are ended by the sweep.
	if err := r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE task_runs SET state = 'cancelled', finished_at = ?, reason = ? WHERE state = 'running' AND kind IN ('before_deploy', 'after_deploy')
			AND deploy_id IN (SELECT id FROM deploys WHERE status NOT IN ('queued', 'running'))`, c.now().Unix(), interruptedReason)
		return err
	}); err != nil {
		c.cfg.Log.Error("the interrupted deploy commands could not be settled", "err", err.Error())
	}
	// A deploy that stopped with ServerDock says when its command had started (plan 0043, B).
	if err := r.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		// A command without an exit code did not end by itself.
		_, err := tx.ExecContext(ctx, `UPDATE deploys SET reason = reason || CASE WHEN EXISTS (SELECT 1 FROM task_runs t WHERE t.deploy_id = deploys.id AND t.kind = 'before_deploy' AND t.exit_code IS NULL)
			THEN ? ELSE ? END WHERE release_ran = 1 AND reason_code = 'interrupted' AND reason = 'interrupted by restart'`, releaseStoppedText, releaseNoteText)
		return err
	}); err != nil {
		c.cfg.Log.Error("the interrupted deploys could not be marked", "err", err.Error())
	}
}

// leftRun is a run that an earlier process left going.
type leftRun struct {
	job      cronJob
	id       int64
	cid      string
	deadline time.Time
	server   sql.NullString
	version  int
}

// extraScan adds columns to a scan.
type extraScan struct {
	s     rowScanner
	extra []any
}

func (e extraScan) Scan(dst ...any) error { return e.s.Scan(append(dst, e.extra...)...) }

func (c *Cron) sweepLocal(ctx context.Context) {
	for try := 0; try < 8; try++ { // Docker may start after ServerDock
		if c.sweep(ctx, c.cfg.Runner.cfg.Ops) == nil || !sleepCtx(ctx, 5*time.Second<<try) {
			return
		}
	}
}

// SweepServer ends the containers of runs that are over on an enrolled server; it runs after
// each sync.
func (c *Cron) SweepServer(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	life := c.life
	if life == nil || c.cfg.Resolver == nil {
		return
	}
	c.wg.Go(func() {
		srv := RemoteServer(name)
		l, err := c.cfg.Resolver.ForStream(life, srv)
		if err != nil {
			return
		}
		can := l.HasCap(agent.CapTasks)
		l.Release()
		if can {
			_ = c.sweep(life, farOps{r: c.cfg.Resolver, srv: srv})
		}
	})
}

// sweep ends every task container whose run is not going any more. A run's row is written
// before its container is made and closed after it is gone, so a container with no open row
// belongs to nobody.
func (c *Cron) sweep(ctx context.Context, ops TaskOps) error {
	lctx, cancel := context.WithTimeout(ctx, RemoveBound)
	defer cancel()
	list, err := ops.TaskList(lctx)
	if err != nil {
		return err
	}
	for _, t := range list {
		id, err := strconv.ParseInt(t.Task, 10, 64)
		if err != nil {
			continue
		}
		var open bool
		if err := c.cfg.Runner.cfg.DB.R.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_runs WHERE id = ? AND state = 'running')`, id).Scan(&open); err != nil {
			return err
		}
		if !open {
			c.cfg.Runner.endTask(ctx, ops, t.ID, taskStopGrace)
		}
	}
	return nil
}
