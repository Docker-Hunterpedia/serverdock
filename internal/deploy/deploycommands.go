package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The commands around a deploy (plan 0037): one before the new version takes traffic (a
// failure stops the deploy; the old version keeps running) and one after it is live (a
// failure keeps the new version and alerts). Each runs in a container of its own made from
// the new version. They are saved on the service, frozen into a deploy's snapshot when it is
// queued, and left out of a rollback: going back must never wait for, or fail on, a command.

// The time a command around a deploy may take, in seconds.
const (
	DefaultCommandTimeoutS = 600
	minCommandTimeoutS     = 10
)

// DeployCommand is one command and its time limit.
type DeployCommand struct {
	Command  []string `json:"command" doc:"the program and its arguments, one string each. There is no shell: for one, use /bin/sh, -c and your line"`
	TimeoutS int      `json:"timeout_s,omitempty" doc:"how long it may run, 10 to 3600 seconds (default 600); it is stopped then, and that is a failure"`
}

// Validate checks the argv and the limit.
func (c *DeployCommand) Validate() error {
	if c == nil {
		return nil
	}
	if err := policy.ValidateTaskCommand(c.Command); err != nil {
		return err
	}
	if c.TimeoutS < minCommandTimeoutS || c.TimeoutS > jobs.MaxCommandS {
		return fmt.Errorf("timeout_s must be %d to %d", minCommandTimeoutS, jobs.MaxCommandS)
	}
	return nil
}

func (c *DeployCommand) seconds() int {
	if c == nil {
		return 0
	}
	return c.TimeoutS
}

func (c *DeployCommand) equal(o *DeployCommand) bool {
	if c == nil || o == nil {
		return c == o
	}
	return c.TimeoutS == o.TimeoutS && slices.Equal(c.Command, o.Command)
}

// parseDeployCommand reads services.before_deploy_json or after_deploy_json.
func parseDeployCommand(s sql.NullString) (*DeployCommand, error) {
	if !s.Valid {
		return nil, nil
	}
	var c DeployCommand
	if err := agent.DecodeArgs(json.RawMessage(s.String), &c); err != nil {
		return nil, errors.New("a stored deploy command could not be read")
	}
	return &c, c.Validate()
}

// storedDeployCommand is parseDeployCommand for a page: what cannot be read is not shown (the
// deploy itself refuses it).
func storedDeployCommand(s sql.NullString) *DeployCommand {
	c, err := parseDeployCommand(s)
	if err != nil {
		return nil
	}
	return c
}

// SetDeployCommandsIn is the input of services.set_deploy_commands.
type SetDeployCommandsIn struct {
	Service string         `json:"service" doc:"<project>/<service>"`
	Before  *DeployCommand `json:"before,omitempty" doc:"runs in the new version before it takes traffic, such as a database migration. When it fails the deploy stops and the old version keeps running. It must be safe to run twice. Left out: none"`
	After   *DeployCommand `json:"after,omitempty" doc:"runs once the new version is live, such as warming a cache. When it fails the new version stays and you get an alert. Left out: none"`
}

func (in SetDeployCommandsIn) withDefaults() SetDeployCommandsIn {
	fill := func(c *DeployCommand) *DeployCommand {
		if c == nil || c.TimeoutS != 0 {
			return c
		}
		return &DeployCommand{Command: c.Command, TimeoutS: DefaultCommandTimeoutS}
	}
	in.Before, in.After = fill(in.Before), fill(in.After)
	return in
}

// Validate implements actions.Validator.
func (in SetDeployCommandsIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	in = in.withDefaults()
	if err := in.Before.Validate(); err != nil {
		return fmt.Errorf("before: %w", err)
	}
	if err := in.After.Validate(); err != nil {
		return fmt.Errorf("after: %w", err)
	}
	return nil
}

// tasksGate refuses a command on a server whose agent cannot run one.
func (d *svcDeps) tasksGate(ctx context.Context, service int64) error {
	server, err := d.serverOfServiceID(ctx, service)
	if err != nil || server == "" {
		return err
	}
	if d.Gate == nil {
		return actions.Conflict("commands on %s are not available here", agent.CleanText(server, 64))
	}
	var environment string
	if err := d.DB.R.QueryRowContext(ctx, `SELECT p.environment FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, service).Scan(&environment); err != nil {
		return err
	}
	caps := []string{agent.CapDeploy, agent.CapTasks}
	if environment != policy.EnvProduction {
		caps = append(caps, agent.CapEnvironments)
	}
	if err := d.Gate.Check(ctx, RemoteServer(server), caps...); err != nil {
		if errors.Is(err, ErrAgentTooOld) {
			return errServerAgentOld(server)
		}
		return gateConflict(err)
	}
	return nil
}

func (d *svcDeps) setDeployCommands(ctx context.Context, c actions.Call, in SetDeployCommandsIn) (ServiceChangeOut, error) {
	in = in.withDefaults()
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	if in.Before != nil || in.After != nil {
		if err := d.tasksGate(ctx, r.id); err != nil {
			return ServiceChangeOut{}, err
		}
	}
	val := func(c *DeployCommand) any {
		if c == nil {
			return nil
		}
		b, _ := json.Marshal(c) // strings and a number: never fails
		return string(b)
	}
	var before savedSettings
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		cur, err := d.load(ctx, tx, in.Service)
		if err != nil {
			return err
		}
		r = cur
		if err := d.bindGate(ctx, tx, c, cur.id); err != nil { // a command reads the bind mounts too
			return err
		}
		if err := accessGate(ctx, tx, c, cur.id, d.Now()); err != nil {
			return err
		}
		before, _ = d.savedSettings(ctx, cur.id) // what is committed: this write is not yet
		_, err = tx.ExecContext(ctx, `UPDATE services SET before_deploy_json = ?, after_deploy_json = ?, updated_at = ? WHERE id = ?`, val(in.Before), val(in.After), d.stamp(), cur.id)
		return err
	})
	if err != nil {
		return ServiceChangeOut{}, err
	}
	row, err := d.loadID(ctx, r.id)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	so, err := d.out(ctx, row)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	return ServiceChangeOut{Service: so, Applied: true, Notice: d.savedNotice(ctx, r.id, before, "Saved. Used from the next deploy.")}, nil
}

func registerDeployCommandActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[SetDeployCommandsIn, ServiceChangeOut]{
		Name: "services.set_deploy_commands", Summary: "Set the commands that run around each deploy (the complete set: one that is left out is removed). Each runs in a short-lived container of the new version, with the app's variables, volumes and limits. Used from the next deploy; a rollback runs neither.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in SetDeployCommandsIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in SetDeployCommandsIn) (ServiceChangeOut, error) {
			return d.setDeployCommands(ctx, c, in)
		},
	})
}

// ---- in a deploy ----

// Codes of a deploy whose command failed.
const (
	CodeCommandFailed  = "command_failed"
	CodeCommandTimeout = "command_timeout"
)

var (
	errCommandStopped = errors.New("ServerDock was stopping")
	errCommandDeleted = errors.New("the service is being deleted, or its data switched")
)

// needTasks refuses, before anything is pulled, a deploy whose commands the server's agent
// cannot run.
func (rn *run) needTasks() *failure {
	if (rn.snap.Before == nil && rn.snap.After == nil) || rn.r.canRunTasks() {
		return nil
	}
	return &failure{code: CodeAgentTooOld, msg: "this app has a command around its deploys, and the agent on " + rn.r.server.String() + " is too old to run one: upgrade it on the Servers page"}
}

// canRunTasks: this server always can; an enrolled one when its agent lists the capability.
func (r *Runner) canRunTasks() bool {
	return !r.bundled || r.server.Local || r.lease == nil || r.lease.HasCap(agent.CapTasks)
}

// commandCtx is what a command runs under. It is cut off from the job's own end: a newer
// deploy in the queue must not cut a migration in half, so a supersede waits for the command
// (its own time limit still ends it). The command after a deploy is different: the new
// version is live, the newer deploy runs its own, and a rollback must not wait for it, so a
// supersede ends it. A person's cancel, a shutdown and a delete of the service end both.
func (rn *run) commandCtx(parent context.Context, kind string) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(parent))
	done := make(chan struct{})
	go func() {
		jobDone := rn.jobCtx.Done()
		stop, del := rn.stopChan(), rn.deleteChan()
		for {
			select {
			case <-done:
				return
			case <-stop:
				cancel(errCommandStopped)
				return
			case <-del:
				cancel(errCommandDeleted)
				return
			case <-jobDone:
				cause := context.Cause(rn.jobCtx)
				var cc jobs.CancelCause
				switch {
				case errors.As(cause, &cc) && cc.Reason == jobs.ReasonSuperseded && kind == TaskAfter:
					cancel(errors.New("a newer deploy replaced this one"))
				case errors.As(cause, &cc) && cc.Reason == jobs.ReasonSuperseded:
					jobDone = nil // keep going; the deploy ends superseded once the command has ended
					continue
				case errors.As(cause, &cc) && cc.Reason == jobs.ReasonDeleted:
					cancel(errCommandDeleted)
				case errors.Is(cause, jobs.ErrShutdown):
					cancel(errCommandStopped)
				default:
					cancel(errors.New("the deploy was cancelled"))
				}
				return
			}
		}
	}()
	return ctx, func() { close(done); cancel(nil) }
}

// command runs one command of the deploy and returns how it ended.
func (rn *run) command(parent context.Context, kind string, c *DeployCommand) taskEnd {
	ctx, stop := rn.commandCtx(parent, kind)
	defer stop()
	if err := rn.r.endLeftovers(ctx, rn.svc.id); err != nil {
		return taskEnd{State: TaskFailed, Reason: err.Error(), NotRun: true}
	}
	rd, ok := rn.redactor()
	return rn.r.runTask(ctx, taskSpec{
		Service: rn.svc.id, Kind: kind, Deploy: rn.deploy, Version: rn.svc.deployNumber,
		Command: c.Command, Timeout: time.Duration(c.TimeoutS) * time.Second, In: rn.input, Redact: rd, Withhold: !ok,
	})
}

// before is the stage of the command before the new version takes traffic. Nothing was
// started, stopped or routed yet, so whatever happens the previous version keeps running.
func (rn *run) before(ctx context.Context) *failure {
	if f := rn.enter(ctx, StageBefore); f != nil {
		return f
	}
	if rn.releaseStarted() {
		return &failure{code: CodeCommandFailed, msg: releaseNote("the command before this deploy was started already and is not run again; deploy again to run it")}
	}
	end := rn.command(ctx, TaskBefore, rn.snap.Before)
	note := func(f *failure) *failure {
		if rn.releaseStarted() {
			text := releaseNoteText
			if end.Stopped {
				text = releaseStoppedText
			}
			f.msg = addNote(f.msg, text)
		}
		return f
	}
	if ctx.Err() != nil {
		return note(rn.ctxFailure(ctx)) // superseded, cancelled, deleted or shutting down
	}
	switch {
	case end.State == TaskSucceeded:
		return rn.leave(ctx, StageBefore, end.took()+releaseNoteText)
	case end.NotRun:
		return &failure{code: CodeCommandFailed, msg: "the command before the deploy was not run: " + end.Reason, retry: rn.canRetry()}
	case end.State == TaskTimedOut:
		return note(&failure{code: CodeCommandTimeout, msg: "the command before the deploy was stopped: " + end.Reason})
	}
	return note(&failure{code: CodeCommandFailed, msg: "the command before the deploy failed: " + end.Reason})
}

// after is the stage of the command that runs once the new version is live. Nothing here
// fails the deploy: a failure is a warning on it, and an alert.
func (rn *run) after(ctx context.Context) {
	if rn.snap.After == nil {
		return
	}
	pausePoint("after_deploy:before")
	rn.soft("the after_deploy stage", func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE deploys SET stage = ? WHERE id = ?`, StageAfter, rn.deploy); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE deploy_stages SET state = 'running', started_at = ? WHERE deploy_id = ? AND stage = ?`, rn.now(), rn.deploy, StageAfter)
		return err
	})
	end := rn.command(ctx, TaskAfter, rn.snap.After)
	state, detail := StageOK, end.took()
	if end.State != TaskSucceeded {
		state, detail = StageFailed, end.Reason
		how := "failed"
		if end.State == TaskCancelled {
			how = "was stopped"
		}
		rn.warn("the command after the deploy " + how + ": " + end.Reason + "; the new version is live")
	}
	rn.softStage(StageAfter, state, detail)
	if rn.r.cfg.OnTask != nil && end.State != TaskCancelled {
		rn.r.cfg.OnTask(TaskEvent{Service: rn.svc.id, Kind: TaskAfter, Failed: end.State != TaskSucceeded, Reason: end.Reason})
	}
	pausePoint("after_deploy:after")
}
