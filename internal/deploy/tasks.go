package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// One run of a command in a container of its own (plan 0037): a scheduled job, a command
// around a deploy, or a one-off command. The task_runs row is written before the container is made (its id is the
// container's label) and says "running" until the outcome is known. Output is the app's own
// text: its secrets are removed before it is stored.

// Kinds of a task (task_runs.kind).
const (
	TaskCron   = "cron"
	TaskBefore = "before_deploy"
	TaskAfter  = "after_deploy"
	TaskRun    = "run" // a one-off command (oneoff.go)
)

// States of a task (task_runs.state).
const (
	TaskRunning   = "running"
	TaskSucceeded = "succeeded"
	TaskFailed    = "failed"
	TaskTimedOut  = "timed_out"
	TaskCancelled = "cancelled"
	TaskSkipped   = "skipped" // a scheduled time that did not run
	TaskMissed    = "missed"  // a scheduled time ServerDock was not running at
)

const (
	taskStopGrace  = 10               // seconds a command gets to end when it is stopped
	taskEndBound   = 60 * time.Second // stopping and removing its container
	taskStartBound = 3 * time.Minute
	taskStartGrace = 20 * time.Second // what a start under way still gets once its run was stopped
	// How many runs are kept: of a schedule, and of each kind of deploy command. The output
	// is kept for fewer.
	keepRuns    = 100
	keepOutputs = 20
)

// outputWithheld replaces output whose secrets cannot be removed now.
const outputWithheld = "(output withheld: its secrets could not be checked)"

// TaskEvent is what the alert hook is told about a task's end: fixed words, never output.
type TaskEvent struct {
	Service int64
	Kind    string
	Cron    int64  // the schedule (TaskCron)
	Name    string // its name
	Failed  bool
	Reason  string
}

// TaskAlertKey is the key of the alert about a failing task: id is the schedule (TaskCron) or
// the service (TaskAfter).
func TaskAlertKey(kind string, id int64) string {
	return "task_failed:" + kind + ":" + strconv.FormatInt(id, 10)
}

// taskSpec is a task to run.
type taskSpec struct {
	Service   int64
	Kind      string
	Cron      int64
	Deploy    int64 // the deploy a command belongs to (not for a schedule)
	Version   int
	Manual    bool
	Scheduled time.Time
	Command   []string
	Timeout   time.Duration
	In        CreateInput // the version it runs in
	Redact    *redact.Redactor
	Withhold  bool // the secrets are not known: keep no output
}

// taskEnd is how a task ended.
type taskEnd struct {
	State    string
	ExitCode *int
	Reason   string
	Output   string
	Cut      bool
	Took     time.Duration
	NotRun   bool // the command of a deploy was certainly not started
	Stopped  bool // it did not end by itself: stopped, or ServerDock lost sight of it
}

func (e taskEnd) took() string { return "ended well after " + e.Took.Round(time.Second).String() }

// TaskName is sd-<project>-<service>-t<task id>.
func TaskName(project, service string, task int64) string {
	return "sd-" + project + "-" + service + "-t" + strconv.FormatInt(task, 10)
}

// BuildTask builds the container of one task from a version's own input: the same image,
// variables, mounts, limits and networks, with the command as its entrypoint and no address,
// alias, port or restart. policy.CheckTaskControlPlane judges the exact bytes.
func BuildTask(in CreateInput, task int64, command []string) (agentops.TaskStartArgs, error) {
	if err := policy.ValidateTaskCommand(command); err != nil {
		return agentops.TaskStartArgs{}, err
	}
	if in.ProjectID < 1 || in.ServiceID < 1 || in.DeployID < 1 || task < 1 {
		return agentops.TaskStartArgs{}, errors.New("ids must be positive")
	}
	in.Command = nil // the app's own command is not the task's
	spec := dockerapi.CreateSpec{
		Image: in.ImageID,
		Labels: map[string]string{
			policy.LabelManaged: "1",
			policy.LabelProject: strconv.FormatInt(in.ProjectID, 10),
			policy.LabelService: strconv.FormatInt(in.ServiceID, 10),
			policy.LabelDeploy:  strconv.FormatInt(in.DeployID, 10),
			policy.LabelTask:    strconv.FormatInt(task, 10),
		},
		HostConfig: dockerapi.HostConfig{
			RestartPolicy: dockerapi.RestartPolicy{Name: "no"},
			LogConfig:     dockerapi.LogConfig{Type: "local", Config: map[string]string{"max-size": "10m", "max-file": "3"}},
			NetworkMode:   in.Network,
			PidsLimit:     policy.PidsLimit,
		},
		NetworkingConfig: dockerapi.NetworkingConfig{EndpointsConfig: map[string]dockerapi.EndpointConfig{in.Network: {}}},
	}
	ex, err := in.applyM3b(&spec)
	if err != nil {
		return agentops.TaskStartArgs{}, err
	}
	if ex.ProjectNetwork != "" {
		spec.NetworkingConfig.EndpointsConfig[ex.ProjectNetwork], ex.Alias = dockerapi.EndpointConfig{}, ""
	}
	// The run options' entrypoint is the app's; a task's command takes that place.
	if err := in.Run.others().apply(&spec, ex, in.Env); err != nil {
		return agentops.TaskStartArgs{}, err
	}
	spec.Entrypoint, ex.Entrypoint = command, command
	body, err := spec.Marshal()
	if err != nil {
		return agentops.TaskStartArgs{}, err
	}
	if err := policy.CheckTaskControlPlane(body, policy.CreateExpect{
		Network: in.Network, ImageID: in.ImageID, Subnet: in.Subnet,
		Project: strconv.FormatInt(in.ProjectID, 10), Service: strconv.FormatInt(in.ServiceID, 10),
		Deploy: strconv.FormatInt(in.DeployID, 10), Task: strconv.FormatInt(task, 10),
		Worker: true, Instance: in.Instance, Exact: ex,
	}); err != nil {
		return agentops.TaskStartArgs{}, fmt.Errorf("the task was refused by policy: %w", err)
	}
	return agentops.TaskStartArgs{Name: TaskName(in.ProjectName, in.ServiceName, task), Spec: spec, ImageID: in.ImageID, Files: in.Files}, nil
}

// ---- the rows ----

func nullUnix(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.Unix()
}

// insertTask records a task that is about to start.
func insertTask(ctx context.Context, db *store.Store, s taskSpec, now time.Time) (int64, error) {
	var id int64
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		// Plan 0052: asked with the write, so that a Stop pressed a moment ago is not overtaken
		// (a Stop is refused while a run is recorded as running).
		if s.Kind == TaskCron {
			if err := jobs.RefuseStopped(ctx, tx, s.Service); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO task_runs(service_id, kind, cron_id, deploy_id, version, manual, state, scheduled_at, started_at, deadline_at)
			VALUES (?, ?, ?, ?, ?, ?, 'running', ?, ?, ?)`, s.Service, s.Kind, nullID(s.Cron), nullID(s.Deploy), s.Version, s.Manual, nullUnix(s.Scheduled), now.Unix(), now.Add(s.Timeout).Unix())
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	return id, err
}

// noteTask records a scheduled time that did not run (skipped or missed).
func noteTask(ctx context.Context, tx *sql.Tx, service, cronID int64, state, reason string, scheduled, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_runs(service_id, kind, cron_id, state, scheduled_at, started_at, finished_at, reason) VALUES (?, 'cron', ?, ?, ?, ?, ?, ?)`,
		service, cronID, state, scheduled.Unix(), now.Unix(), now.Unix(), reason); err != nil {
		return err
	}
	return pruneTasks(ctx, tx, service, TaskCron, cronID)
}

// finishTask records how a task ended. A row that has ended already is not rewritten.
func finishTask(ctx context.Context, db *store.Store, id int64, e taskEnd, now time.Time) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordBound)
	defer cancel()
	var code any
	if e.ExitCode != nil {
		code = *e.ExitCode
	}
	return db.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE task_runs SET state = ?, finished_at = ?, exit_code = ?, reason = ?, output = ?, output_cut = ? WHERE id = ? AND state = 'running'`,
			e.State, now.Unix(), code, e.Reason, e.Output, e.Cut, id); err != nil {
			return err
		}
		var service int64
		var kind string
		var cronID sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT service_id, kind, cron_id FROM task_runs WHERE id = ?`, id).Scan(&service, &kind, &cronID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // the service or its schedule was deleted meanwhile
		}
		if err != nil {
			return err
		}
		return pruneTasks(ctx, tx, service, kind, cronID.Int64)
	})
}

// pruneTasks keeps the newest runs of a schedule (or of one kind of a service's deploy
// commands), and the output of fewer. Nothing runs on a timer.
func pruneTasks(ctx context.Context, tx *sql.Tx, service int64, kind string, cronID int64) error {
	const same = `service_id = ? AND kind = ? AND ifnull(cron_id, 0) = ? AND state <> 'running'`
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_runs WHERE `+same+` AND id <= (SELECT id FROM task_runs WHERE `+same+` ORDER BY id DESC LIMIT 1 OFFSET ?)`,
		service, kind, cronID, service, kind, cronID, keepRuns); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE task_runs SET output = '', output_cut = 1 WHERE `+same+` AND output <> '' AND id <= (SELECT id FROM task_runs WHERE `+same+` AND output <> '' ORDER BY id DESC LIMIT 1 OFFSET ?)`,
		service, kind, cronID, service, kind, cronID, keepOutputs)
	return err
}

// ---- running one ----

// TaskOps is what a task needs of an agent: *agentops.Client.
type TaskOps interface {
	TaskStart(ctx context.Context, a agentops.TaskStartArgs) (string, error)
	TaskWait(ctx context.Context, id string, wait time.Duration) (agentops.TaskWaitResult, error)
	TaskEnd(ctx context.Context, id string, grace int) (agentops.TaskWaitResult, error)
	TaskList(ctx context.Context) ([]agentops.ListedTask, error)
}

// runTask runs one task from its row to its end. ctx ending stops the command; its cause is
// the reason that is recorded.
func (r *Runner) runTask(ctx context.Context, s taskSpec) taskEnd {
	start := r.cfg.Now()
	id, err := insertTask(ctx, r.cfg.DB, s, start)
	if err != nil {
		r.cfg.Log.Error("a command could not be recorded, so it did not run", "service", s.Service, "err", err.Error())
		return taskEnd{State: TaskFailed, Reason: "ServerDock could not record it, so it did not run"}
	}
	end := func() taskEnd {
		cid, e := r.startTask(ctx, id, s)
		if e != nil {
			return *e
		}
		return r.waitTask(ctx, r.cfg.Ops, cid, start.Add(s.Timeout), s)
	}()
	end.Took = r.cfg.Now().Sub(start)
	if err := finishTask(ctx, r.cfg.DB, id, end, r.cfg.Now()); err != nil {
		r.cfg.Log.Error("the end of a command could not be recorded", "task", id, "err", err.Error())
	}
	return end
}

// startTask makes the container of task id and records it.
func (r *Runner) startTask(ctx context.Context, id int64, s taskSpec) (string, *taskEnd) {
	fail := func(reason string) (string, *taskEnd) {
		if ctx.Err() != nil {
			return "", &taskEnd{State: TaskCancelled, Reason: stopReason(ctx), Stopped: true}
		}
		return "", &taskEnd{State: TaskFailed, Reason: reason}
	}
	if ctx.Err() != nil {
		return fail("")
	}
	args, err := BuildTask(s.In, id, s.Command)
	if err != nil {
		return fail("it was not started: " + agent.CleanText(err.Error(), 200))
	}
	// Stored first: a crash from here on must know that the command may have run.
	if s.Kind == TaskBefore {
		if err := r.markReleaseStarted(ctx, s.Deploy); err != nil {
			r.cfg.Log.Error("a command could not be recorded, so it did not run", "service", s.Service, "err", err.Error())
			return "", &taskEnd{State: TaskFailed, Reason: "ServerDock could not record it, so it did not run", NotRun: true}
		}
	}
	sctx, cancel := startContext(ctx)
	defer cancel()
	cid, err := r.cfg.Ops.TaskStart(sctx, args)
	if err != nil {
		if !definite(err) || len(args.Files) > 0 {
			r.endUnknown(ctx, id) // the answer was lost, or a file was refused: the container may exist
		}
		cid, end := fail("it could not be started: " + taskErrText(err, s.Redact, s.Withhold))
		end.Stopped = end.Stopped || !definite(err) // it may have run until endUnknown stopped it
		return cid, end
	}
	rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), recordBound)
	defer rcancel()
	if err := r.cfg.DB.WriteTx(rctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(rctx, `UPDATE task_runs SET container_id = ? WHERE id = ?`, cid, id)
		return err
	}); err != nil {
		r.cfg.Log.Error("a command's container could not be recorded", "task", id, "err", err.Error())
	}
	return cid, nil
}

// startContext is the context of a start. A stop does not cut a start that is under way: Docker
// may finish a call that was cut, and the container would then appear (or even run) after the
// run was recorded as stopped. The start gets taskStartGrace to answer; waitTask then ends it.
// When ServerDock itself stops, the start is cut and the sweep at the next start cleans up.
func startContext(ctx context.Context) (context.Context, func()) {
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskStartBound)
	stop := context.AfterFunc(ctx, func() {
		if !errors.Is(context.Cause(ctx), errLeave) {
			sleepCtx(c, taskStartGrace)
		}
		cancel()
	})
	return c, func() { stop(); cancel() }
}

// definite: the agent answered, so nothing was left behind by a refused start.
func definite(err error) bool {
	var oe *agent.OpError
	return errors.As(err, &oe) && oe.Code != agent.CodeTimeout
}

// taskErrText is an agent's error for a reason: secrets removed, then cut.
func taskErrText(err error, rd *redact.Redactor, withhold bool) string {
	if isServerErr(err) {
		return agent.CleanText(err.Error(), 240)
	}
	var oe *agent.OpError
	switch {
	case !errors.As(err, &oe) || oe.Msg == "":
		return "Docker did not answer"
	case withhold:
		return "details withheld: secrets unavailable"
	}
	return cleanRedactCut(rd, oe.Msg, 240)
}

func stopReason(ctx context.Context) string {
	if c := context.Cause(ctx); c != nil && !errors.Is(c, context.Canceled) {
		return agent.CleanText(c.Error(), 200)
	}
	return "it was stopped"
}

// waitTask waits for a started task until its deadline, then removes its container.
func (r *Runner) waitTask(ctx context.Context, ops TaskOps, cid string, deadline time.Time, s taskSpec) taskEnd {
	fails := 0
	for {
		left := deadline.Sub(r.cfg.Now())
		if left <= 0 {
			return r.stopTask(ctx, ops, cid, taskEnd{State: TaskTimedOut, Reason: "it ran longer than " + s.Timeout.String()}, s)
		}
		res, err := ops.TaskWait(ctx, cid, min(left, agent.MaxTaskWait))
		switch {
		case ctx.Err() != nil:
			return r.stopTask(ctx, ops, cid, taskEnd{State: TaskCancelled, Reason: stopReason(ctx)}, s)
		case err == nil && res.Done:
			end := endOf(res, s)
			r.endTask(ctx, ops, cid, 0)
			return end
		case err == nil:
			fails = 0
			continue
		case agentops.IsCode(err, agent.CodeNotFound):
			return taskEnd{State: TaskFailed, Reason: "its container was removed before it ended", Stopped: true}
		}
		if fails++; fails > 5 {
			return r.stopTask(ctx, ops, cid, taskEnd{State: TaskFailed, Reason: "ServerDock lost sight of it: " + taskErrText(err, s.Redact, s.Withhold)}, s)
		}
		if !sleepCtx(ctx, min(r.cfg.TaskRetry<<(fails-1), left)) {
			continue // the next round sees why
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// stopTask stops a task that did not end by itself and keeps what it printed.
func (r *Runner) stopTask(ctx context.Context, ops TaskOps, cid string, e taskEnd, s taskSpec) taskEnd {
	res, ok := r.endTask(ctx, ops, cid, taskStopGrace)
	switch {
	case !ok:
		e.Reason += "; its container could not be stopped yet, ServerDock tries again"
	case res.Done:
		return endOf(res, s) // it ended in the same moment
	}
	e.Stopped = true
	e.Output, e.Cut = taskOutput(res, s)
	return e
}

// endTask stops and removes a task's container and returns what it printed; false when that could not be confirmed (the
// sweep at the next start or sync removes it).
func (r *Runner) endTask(ctx context.Context, ops TaskOps, cid string, grace int) (agentops.TaskWaitResult, bool) {
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskEndBound)
	defer cancel()
	res, err := ops.TaskEnd(c, cid, grace)
	if err == nil || agentops.IsCode(err, agent.CodeNotFound) {
		return res, true
	}
	r.cfg.Log.Warn("a command's container could not be removed", "container", cid[:min(12, len(cid))], "err", opLogErr(err))
	return agentops.TaskWaitResult{}, false
}

// opLogErr is an agent's error for the log: its code, never its text (it can quote the app).
func opLogErr(err error) string {
	var oe *agent.OpError
	if errors.As(err, &oe) {
		return oe.Code
	}
	return agent.CleanText(err.Error(), 160)
}

func endOf(res agentops.TaskWaitResult, s taskSpec) taskEnd {
	code := res.ExitCode
	e := taskEnd{State: TaskSucceeded, ExitCode: &code}
	switch {
	case res.OOMKilled:
		e.State, e.Reason = TaskFailed, "it ran out of memory (it has the same memory limit as the app)"
	case code == 126 || code == 127:
		e.State, e.Reason = TaskFailed, fmt.Sprintf("it ended with exit code %d: the program was not found in the image, or can't be run", code)
	case code != 0:
		e.State, e.Reason = TaskFailed, fmt.Sprintf("it ended with exit code %d", code)
	}
	e.Output, e.Cut = taskOutput(res, s)
	return e
}

// taskOutput is a task's output, safe to store: cleaned, then its secrets removed, then cut.
// The agent keeps only the end of a long output, so the text may begin inside a secret, which
// no search for the whole secret finds: as much as the longest secret is dropped from there.
func taskOutput(res agentops.TaskWaitResult, s taskSpec) (string, bool) {
	if res.Output == "" {
		return "", res.Truncated
	}
	if s.Withhold {
		return outputWithheld, false
	}
	text := cleanRaw(res.Output) // colour codes go first: one could stand between a key and its value
	cut := res.Truncated
	if s.Redact != nil {
		text = s.Redact.String(text)
		if cut {
			drop := min(s.Redact.MaxLen(), len(text))
			text = text[drop:]
			if i := strings.IndexByte(text, '\n'); drop > 0 && i >= 0 {
				text = text[i+1:]
			}
		}
	}
	if over := len(text) - agentops.MaxTaskOutput; over > 0 {
		text, cut = text[over:], true
	}
	return agent.CleanLogText(text, agentops.MaxTaskOutput), cut // whole characters again
}

// endUnknown ends the container of a task whose start had no answer.
func (r *Runner) endUnknown(ctx context.Context, id int64) {
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	list, err := r.cfg.Ops.TaskList(c)
	if err != nil {
		return // the sweep finds it
	}
	for _, t := range list {
		if t.Task == strconv.FormatInt(id, 10) {
			r.endTask(ctx, r.cfg.Ops, t.ID, 0)
		}
	}
}

const interruptedReason = "ServerDock stopped while it was running"

// endServiceTasks ends every task container of a service that is being deleted.
func (r *Runner) endServiceTasks(ctx context.Context, service int64) error {
	if !r.canRunTasks() {
		return nil // that agent never made one
	}
	c, cancel := context.WithTimeout(ctx, RemoveBound)
	list, err := r.cfg.Ops.TaskList(c)
	cancel()
	if err != nil {
		return err
	}
	for _, t := range list {
		if t.Service != strconv.FormatInt(service, 10) {
			continue
		}
		if _, ok := r.endTask(ctx, r.cfg.Ops, t.ID, taskStopGrace); !ok {
			return errors.New("the container of a command is still running")
		}
	}
	return nil
}
