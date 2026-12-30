package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// One-off commands (plan 0038): a command a person or a CLI starts once, in a container of its
// own from the app's live version, like a scheduled job's. The Cron engine runs them, so they
// outlive a restart of ServerDock. The row is written first and its id returned at once.
//
// They are counted apart from the scheduled jobs' places: a long one never makes a schedule skip.

const (
	oneOffPerService = 1
	oneOffAtOnce     = 2
	keepOneOffs      = 20          // listed
	oneOffStarting   = time.Minute // how long a row may be open before the engine must know it
)

// RunCommandIn is the input of services.run_command.
type RunCommandIn struct {
	Service  string   `json:"service" doc:"<project>/<service>"`
	Command  []string `json:"command" sd:"secret" doc:"the program and its arguments, one string each. There is no shell: for one, use /bin/sh, -c and your line. The audit log keeps only the program's name"`
	TimeoutS int      `json:"timeout_s,omitempty" doc:"how long it may take, 10 to 86400 seconds (default 3600); it is stopped then"`
}

// Validate implements actions.Validator.
func (in RunCommandIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.TimeoutS != 0 && (in.TimeoutS < minCronTimeoutS || in.TimeoutS > maxCronTimeoutS) {
		return fmt.Errorf("timeout_s must be %d to %d", minCronTimeoutS, maxCronTimeoutS)
	}
	return policy.ValidateTaskCommand(in.Command)
}

// OneOffOut is one run of a one-off command.
type OneOffOut struct {
	TaskOut
	Command []string `json:"command"`
}

// RunCommandOut is the output of services.run_command and services.command_stop.
type RunCommandOut struct {
	Run    OneOffOut `json:"run"`
	Notice string    `json:"notice,omitempty"`
}

// CommandStopIn is the input of services.command_stop.
type CommandStopIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Run     int64  `json:"run" doc:"the run's id"`
}

// Validate implements actions.Validator.
func (in CommandStopIn) Validate() error { return CommandOutputIn(in).Validate() }

// CommandRunsIn is the input of services.command_runs.
type CommandRunsIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Run     int64  `json:"run,omitempty" doc:"only this run"`
}

// Validate implements actions.Validator.
func (in CommandRunsIn) Validate() error {
	if in.Run < 0 {
		return errors.New("run must be a run's id")
	}
	_, _, err := splitRef(in.Service)
	return err
}

// CommandRunsOut is the output of services.command_runs.
type CommandRunsOut struct {
	Service string      `json:"service"`
	Runs    []OneOffOut `json:"runs"`
}

// ---- the engine's part ----

// oneOffJob is a one-off as the engine sees it. Its key is minus its task's id, so it never
// meets a scheduled job's.
func oneOffJob(id, service int64, command []string, timeout time.Duration) cronJob {
	return cronJob{id: -id, service: service, name: "one-off command", command: command, timeout: timeout, byHand: true}
}

// startOneOff runs the command of an open row; false when nothing may start now.
func (c *Cron) startOneOff(id, service int64, command []string, timeout time.Duration, deadline time.Time) bool {
	j := oneOffJob(id, service, command, timeout)
	return c.launch(j, func(ctx context.Context) {
		spec, srv, skip, err := c.spec(ctx, j)
		spec.Kind, spec.Cron = TaskRun, 0
		stopped := func() bool {
			if ctx.Err() == nil {
				return false
			}
			c.finish(id, j, taskEnd{State: TaskCancelled, Reason: stopReason(ctx)})
			return true
		}
		switch {
		case stopped():
			return
		case skip != "":
			c.finish(id, j, taskEnd{State: TaskFailed, Reason: "it was not started: " + skip})
			return
		case err != nil:
			c.finish(id, j, taskEnd{State: TaskFailed, Reason: "it was not started: " + agent.CleanText(err.Error(), 240)})
			return
		}
		// The version it really runs in: a deploy may have ended since the row was written.
		// A row that was ended meanwhile must not start.
		var open int64
		if err := c.cfg.Runner.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, `UPDATE task_runs SET version = ? WHERE id = ? AND state = 'running'`, spec.Version, id)
			if err == nil {
				open, err = res.RowsAffected()
			}
			return err
		}); err != nil {
			if !stopped() {
				c.finish(id, j, taskEnd{State: TaskFailed, Reason: "ServerDock could not record it, so it did not run"})
			}
			return
		}
		if open == 0 {
			return
		}
		cid, end := c.startOn(ctx, srv, id, &spec)
		if end != nil {
			c.finish(id, j, *end)
			return
		}
		c.watch(ctx, srv, id, cid, deadline, j, spec)
	})
}

// StopOneOff asks a one-off command to end; false when it is not running.
func (c *Cron) StopOneOff(id int64) bool { return c.Stop(-id) }

// endLost ends the container of an open row that the engine does not follow; false when that
// could not be confirmed.
func (c *Cron) endLost(ctx context.Context, run int64) (bool, error) {
	r := c.cfg.Runner
	var cid string
	var server sql.NullString
	err := r.cfg.DB.R.QueryRowContext(ctx, `SELECT ifnull(t.container_id, ''), p.server_name FROM task_runs t JOIN services s ON s.id = t.service_id JOIN projects p ON p.id = s.project_id WHERE t.id = ?`, run).Scan(&cid, &server)
	if err != nil || cid == "" {
		return err == nil, err
	}
	_, ok := r.endTask(ctx, c.opsOf(OfProject(server.String, server.Valid)), cid, taskStopGrace)
	return ok, nil
}

// ready reports whether the engine takes commands.
func (c *Cron) ready() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.life != nil
}

// leftOneOffs are the one-off commands an earlier process left running.
func (c *Cron) leftOneOffs(ctx context.Context) []leftRun {
	rows, err := c.cfg.Runner.cfg.DB.R.QueryContext(ctx, `SELECT t.id, t.service_id, t.command_json, ifnull(t.container_id, ''), t.started_at, ifnull(t.deadline_at, t.started_at), ifnull(t.version, 0), p.server_name
		FROM task_runs t JOIN services s ON s.id = t.service_id JOIN projects p ON p.id = s.project_id WHERE t.state = 'running' AND t.kind = 'run'`)
	if err != nil {
		c.cfg.Log.Error("the running one-off commands could not be read", "err", err.Error())
		return nil
	}
	defer rows.Close()
	var out []leftRun
	for rows.Next() {
		var l leftRun
		var service, started, deadline int64
		var raw string
		if err := rows.Scan(&l.id, &service, &raw, &l.cid, &started, &deadline, &l.version, &l.server); err != nil {
			c.cfg.Log.Error("a running one-off command could not be read", "err", err.Error())
			continue
		}
		var command []string
		_ = json.Unmarshal([]byte(raw), &command) // it runs already: only its name would be missing
		l.job = oneOffJob(l.id, service, command, time.Duration(deadline-started)*time.Second)
		l.deadline = time.Unix(deadline, 0)
		out = append(out, l)
	}
	return out
}

// ---- the actions ----

// auditProgram is a program's name for the audit log. Anything but a plain name, such as a
// shell's NAME=value typed first, can be a secret.
func auditProgram(arg string) string {
	p := path.Base(arg)
	plain := func(c rune) bool {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._+-", c)
	}
	if len(p) > 64 || strings.ContainsFunc(p, func(c rune) bool { return !plain(c) }) {
		return "(not recorded)"
	}
	return p
}

func (d *svcDeps) oneOffs(ctx context.Context, service, run int64) ([]OneOffOut, error) {
	rows, err := d.DB.R.QueryContext(ctx, `SELECT `+taskCols+`, t.command_json`+taskFrom+` WHERE t.service_id = ? AND t.kind = 'run' AND (? = 0 OR t.id = ?) ORDER BY t.id DESC LIMIT ?`, service, run, run, keepOneOffs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OneOffOut{}
	for rows.Next() {
		var o OneOffOut
		var raw string
		if o.TaskOut, err = scanTask(rows, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &o.Command); err != nil {
			return nil, errors.New("a stored command could not be read")
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (d *svcDeps) oneOff(ctx context.Context, service, run int64, notice string) (RunCommandOut, error) {
	rs, err := d.oneOffs(ctx, service, run)
	if err != nil {
		return RunCommandOut{}, err
	}
	if len(rs) != 1 {
		return RunCommandOut{}, actions.NotFound("no such run")
	}
	return RunCommandOut{Run: rs[0], Notice: notice}, nil
}

func (d *svcDeps) runCommand(ctx context.Context, c actions.Call, in RunCommandIn) (RunCommandOut, error) {
	if in.TimeoutS == 0 {
		in.TimeoutS = defaultCronTimeoutS
	}
	if d.Cron == nil {
		return RunCommandOut{}, actions.Unavailable("one-off commands are not available on this server")
	}
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return RunCommandOut{}, err
	}
	if err := d.tasksGate(ctx, r.id); err != nil {
		return RunCommandOut{}, err
	}
	if d.Cron == nil || !d.Cron.ready() { // before a row is written: a start of ServerDock settles the open rows it finds
		return RunCommandOut{}, noCommandsNow()
	}
	raw, err := json.Marshal(in.Command)
	if err != nil {
		return RunCommandOut{}, err
	}
	timeout := time.Duration(in.TimeoutS) * time.Second
	now := d.Now()
	var id int64
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if r, err = d.load(ctx, tx, in.Service); err != nil {
			return err
		}
		if err := d.commandGate(ctx, tx, c, r.id); err != nil { // the command reads the bind mounts too
			return err
		}
		if err := accessGate(ctx, tx, c, r.id, now); err != nil {
			return err
		}
		if err := refuseStatic(ctx, tx, r.id); err != nil {
			return err
		}
		if err := mayRun(ctx, tx, d.Hooks, r.id, 0, &c.Actor); err != nil {
			return err
		}
		if err := refuseStopped(ctx, tx, r.id); err != nil {
			return err
		}
		if err := jobs.RefuseSwitching(ctx, tx, r.id); errors.Is(err, jobs.ErrDataSwitching) {
			return actions.Conflict("%s", dataSwitchingMessage)
		} else if err != nil {
			return err
		}
		if !r.activeDeploy.Valid {
			return actions.Conflict("%s has no live version to run it in; deploy it first", in.Service)
		}
		// The open rows are the places: counted and taken in one transaction.
		var mine, all int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), ifnull(SUM(service_id = ?), 0) FROM task_runs WHERE state = 'running' AND kind = 'run'`, r.id).Scan(&all, &mine); err != nil {
			return err
		}
		switch {
		case mine >= oneOffPerService:
			return actions.Conflict("%s has a one-off command running already: wait for its end, or stop it", in.Service)
		case all >= oneOffAtOnce:
			return actions.Conflict("%d one-off commands are running already, which is the most this installation runs at once: wait for one to end", all)
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO task_runs(service_id, kind, version, manual, state, started_at, deadline_at, command_json)
			VALUES (?, 'run', (SELECT number FROM deploys WHERE id = ?), 1, 'running', ?, ?, ?)`, r.id, r.activeDeploy, now.Unix(), now.Add(timeout).Unix(), string(raw))
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return RunCommandOut{}, err
	}
	if !d.Cron.startOneOff(id, r.id, in.Command, timeout, now.Add(timeout)) {
		// Settled even when the caller has gone: an open row holds a place.
		if err := finishTask(context.WithoutCancel(ctx), d.DB, id, taskEnd{State: TaskFailed, Reason: "it was not started: ServerDock is starting or stopping, or the app is being deleted"}, d.Now()); err != nil {
			return RunCommandOut{}, err
		}
		return RunCommandOut{}, noCommandsNow()
	}
	return d.oneOff(ctx, r.id, id, "")
}

func noCommandsNow() error {
	return actions.Unavailable("commands can't start right now; try again in a moment")
}

func (d *svcDeps) commandStop(ctx context.Context, in CommandStopIn) (RunCommandOut, error) {
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return RunCommandOut{}, err
	}
	out, err := d.oneOff(ctx, r.id, in.Run, "Stopping: the command gets 10 seconds to end.")
	if err != nil {
		return RunCommandOut{}, err
	}
	if d.Cron == nil || !d.Cron.ready() {
		return RunCommandOut{}, actions.Unavailable("commands can't be stopped right now; try again in a moment")
	}
	if d.Cron.StopOneOff(in.Run) {
		return out, nil
	}
	// Read again: it may have ended since. If the row still says "running" while the engine knows
	// nothing of it, its end could not be written; settle it, because an open row holds a place.
	if out, err = d.oneOff(ctx, r.id, in.Run, "Its end could not be recorded when it came, so how it ended is not known."); err != nil {
		return RunCommandOut{}, err
	}
	if out.Run.State != TaskRunning {
		return RunCommandOut{}, actions.Conflict("this command is not running")
	}
	// The engine learns of a run a moment after its row is written.
	if at, err := time.Parse(time.RFC3339, out.Run.StartedAt); err != nil || d.Now().Sub(at) < oneOffStarting {
		return RunCommandOut{}, actions.Unavailable("this command is only just starting; try again in a minute")
	}
	if ok, err := d.Cron.endLost(ctx, in.Run); err != nil {
		return RunCommandOut{}, err
	} else if !ok {
		return RunCommandOut{}, actions.Unavailable("the command's container could not be stopped; try again in a moment")
	}
	if err := finishTask(ctx, d.DB, in.Run, taskEnd{State: TaskFailed, Reason: "its end is not known"}, d.Now()); err != nil {
		return RunCommandOut{}, err
	}
	return d.oneOff(ctx, r.id, in.Run, out.Notice)
}

func registerOneOffActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[RunCommandIn, RunCommandOut]{
		Name: "services.run_command", Summary: "Run a command once, in a short-lived container of the app's live version, with its variables, volumes, networks and limits. It has no terminal and no input. The answer comes at once with the run's id; follow it with services.command_runs and read what it printed with services.command_output.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in RunCommandIn) string { return in.Service },
		// The audit log is never pruned, so it does not get the arguments: they can hold anything.
		AuditExtra: func(in RunCommandIn) map[string]any {
			if len(in.Command) == 0 {
				return nil
			}
			return map[string]any{"program": auditProgram(in.Command[0]), "arguments": len(in.Command) - 1}
		},
		Execute: func(ctx context.Context, c actions.Call, in RunCommandIn) (RunCommandOut, error) {
			return d.runCommand(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[CommandStopIn, RunCommandOut]{
		Name: "services.command_stop", Summary: "Stop a one-off command that is running. It gets 10 seconds to end.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in CommandStopIn) string { return fmt.Sprintf("%s run %d", in.Service, in.Run) },
		Execute: func(ctx context.Context, _ actions.Call, in CommandStopIn) (RunCommandOut, error) {
			return d.commandStop(ctx, in)
		},
	})
	actions.Register(r, actions.Def[CommandRunsIn, CommandRunsOut]{
		Name: "services.command_runs", Summary: "The last 20 one-off commands of an app, newest first, or one of them. A command line can hold something private, so an API token needs write scope.",
		Risk: actions.RiskRead, Scope: actions.ScopeWrite,
		Execute: func(ctx context.Context, _ actions.Call, in CommandRunsIn) (CommandRunsOut, error) {
			r, err := d.load(ctx, d.DB.R, in.Service)
			if err != nil {
				return CommandRunsOut{}, err
			}
			runs, err := d.oneOffs(ctx, r.id, in.Run)
			if err == nil && in.Run > 0 && len(runs) == 0 {
				err = actions.NotFound("no such run of %s", in.Service)
			}
			return CommandRunsOut{Service: in.Service, Runs: runs}, err
		},
	})
}
