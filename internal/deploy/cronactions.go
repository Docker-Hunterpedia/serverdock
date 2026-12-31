package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/cron"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The actions of the scheduled jobs (plan 0037), and the read of what a command printed.

const (
	defaultCronTimeoutS = 3600
	minCronTimeoutS     = 10
	maxCronTimeoutS     = 86400
	maxCronName         = 64
)

// CronJobSpec is a scheduled job as it is saved.
type CronJobSpec struct {
	Schedule string   `json:"schedule" doc:"five fields: minute hour day-of-month month day-of-week, such as 0 3 * * * (or @hourly, @daily, @weekly, @monthly)"`
	Timezone string   `json:"timezone,omitempty" doc:"the IANA timezone the schedule is read in, such as Europe/Berlin (default UTC)"`
	Command  []string `json:"command" doc:"the program and its arguments, one string each. There is no shell: for one, use /bin/sh, -c and your line"`
	TimeoutS int      `json:"timeout_s,omitempty" doc:"how long one run may take, 10 to 86400 seconds (default 3600); it is stopped then, and that is a failure"`
	Off      bool     `json:"off,omitempty" doc:"true keeps the job without running it on its schedule"`
}

func (s CronJobSpec) withDefaults() CronJobSpec {
	if s.TimeoutS == 0 {
		s.TimeoutS = defaultCronTimeoutS
	}
	if s.Timezone == "" {
		s.Timezone = "UTC"
	}
	return s
}

func (s CronJobSpec) validate() error {
	s = s.withDefaults()
	if _, err := cron.Parse(s.Schedule, s.Timezone); err != nil {
		return fmt.Errorf("schedule: %w", err)
	}
	if err := policy.ValidateTaskCommand(s.Command); err != nil {
		return err
	}
	if s.TimeoutS < minCronTimeoutS || s.TimeoutS > maxCronTimeoutS {
		return fmt.Errorf("timeout_s must be %d to %d", minCronTimeoutS, maxCronTimeoutS)
	}
	return nil
}

func validCronName(n string) error {
	if n == "" || !utf8.ValidString(n) || utf8.RuneCountInString(n) > maxCronName || strings.TrimSpace(n) != n {
		return fmt.Errorf("a job's name has 1 to %d characters and no space at its ends", maxCronName)
	}
	for _, r := range n {
		if !unicode.IsPrint(r) {
			return errors.New("a job's name can't hold a control character")
		}
	}
	return nil
}

// CronRefIn names one scheduled job.
type CronRefIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Name    string `json:"name" doc:"the job's name"`
}

// Validate implements actions.Validator.
func (in CronRefIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	return validCronName(in.Name)
}

func (in CronRefIn) target() string { return in.Service + " " + in.Name }

// CronCreateIn is the input of cron.create.
type CronCreateIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Name    string `json:"name" doc:"a name for the job, at most 64 characters"`
	CronJobSpec
}

// Validate implements actions.Validator.
func (in CronCreateIn) Validate() error {
	if err := (CronRefIn{in.Service, in.Name}).Validate(); err != nil {
		return err
	}
	return in.validate()
}

// CronUpdateIn is the input of cron.update.
type CronUpdateIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Name    string `json:"name" doc:"the job's name now"`
	NewName string `json:"new_name,omitempty" doc:"give it another name"`
	CronJobSpec
}

// Validate implements actions.Validator.
func (in CronUpdateIn) Validate() error {
	if err := (CronRefIn{in.Service, in.Name}).Validate(); err != nil {
		return err
	}
	if in.NewName != "" {
		if err := validCronName(in.NewName); err != nil {
			return err
		}
	}
	return in.validate()
}

// CronJobOut is one scheduled job.
type CronJobOut struct {
	Name     string   `json:"name"`
	Schedule string   `json:"schedule"`
	Timezone string   `json:"timezone"`
	Command  []string `json:"command"`
	TimeoutS int      `json:"timeout_s"`
	Off      bool     `json:"off,omitempty"`
	NextAt   string   `json:"next_at,omitempty" doc:"when it runs next (UTC); absent while it is off"`
	Running  bool     `json:"running,omitempty" doc:"a run is going, or waiting for its turn (at most four run at once)"`
	Last     *TaskOut `json:"last,omitempty" doc:"its newest run"`
}

// TaskOut is one run of a command: of a scheduled job, before or after a deploy, or a one-off.
type TaskOut struct {
	ID          int64  `json:"id"`
	Kind        string `json:"kind" doc:"cron, before_deploy, after_deploy or run (a one-off command)"`
	Job         string `json:"job,omitempty" doc:"the scheduled job's name"`
	Version     int    `json:"version,omitempty" doc:"the number of the version it ran in"`
	Manual      bool   `json:"manual,omitempty" doc:"started by hand, not by the schedule"`
	State       string `json:"state" doc:"running, succeeded, failed, timed_out, cancelled, skipped (the run before it had not ended, or there was no live version) or missed (ServerDock was not running at that time)"`
	ScheduledAt string `json:"scheduled_at,omitempty"`
	StartedAt   string `json:"started_at"`
	FinishedAt  string `json:"finished_at,omitempty"`
	ExitCode    *int   `json:"exit_code,omitempty"`
	Reason      string `json:"reason,omitempty" doc:"why it did not end well, in ServerDock's words"`
	HasOutput   bool   `json:"has_output" doc:"its output is kept: read it with services.command_output"`
}

// CronListOut is the output of cron.list.
type CronListOut struct {
	Service string       `json:"service"`
	Jobs    []CronJobOut `json:"jobs"`
}

// CronRunsIn is the input of cron.runs.
type CronRunsIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Name    string `json:"name,omitempty" doc:"only this job's runs"`
	Limit   int    `json:"limit,omitempty" doc:"how many, newest first (1 to 100; default 20)"`
}

// Validate implements actions.Validator.
func (in CronRunsIn) Validate() error {
	if in.Limit < 0 || in.Limit > keepRuns {
		return fmt.Errorf("limit must be 1 to %d", keepRuns)
	}
	if in.Name != "" {
		return CronRefIn{in.Service, in.Name}.Validate()
	}
	_, _, err := splitRef(in.Service)
	return err
}

// CronRunsOut is the output of cron.runs.
type CronRunsOut struct {
	Service string    `json:"service"`
	Runs    []TaskOut `json:"runs"`
}

// CronOut is the output of the actions that change or start a job.
type CronOut struct {
	Job    CronJobOut `json:"job"`
	Notice string     `json:"notice,omitempty"`
}

// CronRemoveOut is the output of cron.remove.
type CronRemoveOut struct {
	Removed bool `json:"removed"`
}

// CommandOutputIn is the input of services.command_output.
type CommandOutputIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Run     int64  `json:"run" doc:"the run's id"`
}

// Validate implements actions.Validator.
func (in CommandOutputIn) Validate() error {
	if in.Run < 1 {
		return errors.New("run must be a run's id")
	}
	_, _, err := splitRef(in.Service)
	return err
}

// CommandOutputOut is the output of services.command_output.
type CommandOutputOut struct {
	Run  TaskOut `json:"run"`
	Text string  `json:"text" doc:"the end of what the command printed (at most 32 KiB), its secret values removed; show it as plain text"`
	Cut  bool    `json:"cut,omitempty" doc:"the start is not kept"`
}

const taskCols = `t.id, t.kind, ifnull(c.name, ''), ifnull(t.version, 0), t.manual, t.state, ifnull(t.scheduled_at, 0), t.started_at, ifnull(t.finished_at, 0), t.exit_code, t.reason, t.output <> ''`

const taskFrom = ` FROM task_runs t LEFT JOIN cron_jobs c ON c.id = t.cron_id`

func scanTask(s rowScanner, extra ...any) (TaskOut, error) {
	var t TaskOut
	var scheduled, started, finished int64
	var code sql.NullInt64
	if err := s.Scan(append([]any{&t.ID, &t.Kind, &t.Job, &t.Version, &t.Manual, &t.State, &scheduled, &started, &finished, &code, &t.Reason, &t.HasOutput}, extra...)...); err != nil {
		return t, err
	}
	if scheduled > 0 {
		t.ScheduledAt = unixText(scheduled)
	}
	t.StartedAt = unixText(started)
	if finished > 0 {
		t.FinishedAt = unixText(finished)
	}
	t.ExitCode = intPtr(code)
	return t, nil
}

// tasksWhere reads runs, newest first.
func tasksWhere(ctx context.Context, q queryer, where string, args ...any) ([]TaskOut, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+taskCols+taskFrom+` WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskOut{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (d *svcDeps) cronJobs(ctx context.Context, service int64, name string) ([]CronJobOut, error) {
	rows, err := d.DB.R.QueryContext(ctx, `SELECT `+cronJobCols+` FROM cron_jobs c WHERE c.service_id = ? AND (? = '' OR c.name = ?) ORDER BY c.name`, service, name, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CronJobOut{}
	at := map[int64]int{}
	for rows.Next() {
		j, err := scanCronJob(rows)
		if err != nil {
			return nil, err
		}
		o := CronJobOut{Name: j.name, Schedule: j.schedule, Timezone: j.timezone, Command: j.command, TimeoutS: int(j.timeout.Seconds()), Off: j.next.Unix() == 0}
		if !o.Off {
			o.NextAt = unixText(j.next.Unix())
		}
		o.Running = d.Cron != nil && d.Cron.Running(j.id)
		at[j.id] = len(out)
		out = append(out, o)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	last, err := d.DB.R.QueryContext(ctx, `SELECT `+taskCols+`, t.cron_id`+taskFrom+` WHERE t.id IN (SELECT MAX(id) FROM task_runs WHERE service_id = ? AND cron_id IS NOT NULL GROUP BY cron_id)`, service)
	if err != nil {
		return nil, err
	}
	defer last.Close()
	for last.Next() {
		var id int64
		t, err := scanTask(last, &id)
		if err != nil {
			return nil, err
		}
		if i, ok := at[id]; ok {
			out[i].Last = &t
			out[i].Running = out[i].Running || t.State == TaskRunning
		}
	}
	return out, last.Err()
}

func (d *svcDeps) cronOne(ctx context.Context, service int64, name, notice string) (CronOut, error) {
	js, err := d.cronJobs(ctx, service, name)
	if err != nil {
		return CronOut{}, err
	}
	if len(js) != 1 {
		return CronOut{}, actions.NotFound("the job no longer exists")
	}
	return CronOut{Job: js[0], Notice: notice}, nil
}

// cronValues are a spec's columns, with the next time (nil: off).
func (d *svcDeps) cronValues(s CronJobSpec) (schedule, tz, command string, timeout int, enabled bool, next any, err error) {
	s = s.withDefaults()
	p, err := cron.Parse(s.Schedule, s.Timezone)
	if err != nil {
		return "", "", "", 0, false, nil, actions.InvalidInput("schedule: %v", err)
	}
	b, err := json.Marshal(s.Command)
	if err != nil {
		return "", "", "", 0, false, nil, err
	}
	if !s.Off {
		t, ok := p.Next(d.Now())
		if !ok {
			return "", "", "", 0, false, nil, actions.InvalidInput("schedule: it never comes")
		}
		next = t.Unix()
	}
	return p.String(), s.Timezone, string(b), s.TimeoutS, !s.Off, next, nil
}

func (d *svcDeps) wakeCron() {
	if d.Cron != nil {
		d.Cron.Wake()
	}
}

func (d *svcDeps) cronCreate(ctx context.Context, c actions.Call, in CronCreateIn) (CronOut, error) {
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return CronOut{}, err
	}
	if err := d.tasksGate(ctx, r.id); err != nil {
		return CronOut{}, err
	}
	schedule, tz, command, timeout, enabled, next, err := d.cronValues(in.CronJobSpec)
	if err != nil {
		return CronOut{}, err
	}
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if r, err = d.load(ctx, tx, in.Service); err != nil {
			return err
		}
		if err := d.commandGate(ctx, tx, c, r.id); err != nil { // the command reads the bind mounts too
			return err
		}
		if err := accessGate(ctx, tx, c, r.id, d.Now()); err != nil {
			return err
		}
		if err := refuseStatic(ctx, tx, r.id); err != nil {
			return err
		}
		var n int
		var taken bool
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), ifnull(MAX(name = ?), 0) FROM cron_jobs WHERE service_id = ?`, in.Name, r.id).Scan(&n, &taken); err != nil {
			return err
		}
		switch {
		case taken:
			return actions.Conflict("%s already has a job named %q", in.Service, in.Name)
		case n >= maxCronJobs:
			return actions.Conflict("an app has at most %d scheduled jobs", maxCronJobs)
		}
		now := d.Now().Unix()
		_, err := tx.ExecContext(ctx, `INSERT INTO cron_jobs(service_id, name, schedule, timezone, command_json, timeout_s, enabled, next_at, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.id, in.Name, schedule, tz, command, timeout, enabled, next, now, now)
		return err
	})
	if err != nil {
		return CronOut{}, err
	}
	d.wakeCron()
	notice := ""
	if !r.activeDeploy.Valid {
		notice = "The app has no live version yet: the job starts running once it is deployed."
	}
	return d.cronOne(ctx, r.id, in.Name, notice)
}

// cronID finds a job in tx.
func cronID(ctx context.Context, q queryer, service int64, name string) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT id FROM cron_jobs WHERE service_id = ? AND name = ?`, service, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, actions.NotFound("no scheduled job named %q", name)
	}
	return id, err
}

func (d *svcDeps) cronUpdate(ctx context.Context, c actions.Call, in CronUpdateIn) (CronOut, error) {
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return CronOut{}, err
	}
	schedule, tz, command, timeout, enabled, next, err := d.cronValues(in.CronJobSpec)
	if err != nil {
		return CronOut{}, err
	}
	name := in.Name
	if in.NewName != "" {
		name = in.NewName
	}
	var id int64
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if r, err = d.load(ctx, tx, in.Service); err != nil {
			return err
		}
		if id, err = cronID(ctx, tx, r.id, in.Name); err != nil {
			return err
		}
		if err := d.commandGate(ctx, tx, c, r.id); err != nil {
			return err
		}
		if err := accessGate(ctx, tx, c, r.id, d.Now()); err != nil {
			return err
		}
		if name != in.Name {
			if _, err := cronID(ctx, tx, r.id, name); err == nil {
				return actions.Conflict("%s already has a job named %q", in.Service, name)
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE cron_jobs SET name = ?, schedule = ?, timezone = ?, command_json = ?, timeout_s = ?, enabled = ?, next_at = ?, updated_at = ? WHERE id = ?`,
			name, schedule, tz, command, timeout, enabled, next, d.Now().Unix(), id)
		return err
	})
	if err != nil {
		return CronOut{}, err
	}
	d.wakeCron()
	if !enabled {
		d.resolveTaskAlert(id)
	}
	notice := ""
	if d.Cron != nil && d.Cron.Running(id) {
		notice = "Saved. The run that is going now keeps its old command."
	}
	return d.cronOne(ctx, r.id, name, notice)
}

func (d *svcDeps) resolveTaskAlert(cronID int64) {
	if d.ResolveAlert != nil {
		d.ResolveAlert(TaskAlertKey(TaskCron, cronID))
	}
}

func (d *svcDeps) cronRemove(ctx context.Context, in CronRefIn) (CronRemoveOut, error) {
	var id int64
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		r, err := d.load(ctx, tx, in.Service)
		if err != nil {
			return err
		}
		if id, err = cronID(ctx, tx, r.id, in.Name); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM cron_jobs WHERE id = ?`, id)
		return err
	})
	if err != nil {
		return CronRemoveOut{}, err
	}
	if d.Cron != nil {
		d.Cron.Stop(id)
		d.Cron.Wake()
	}
	d.resolveTaskAlert(id)
	return CronRemoveOut{Removed: true}, nil
}

func (d *svcDeps) cronRun(ctx context.Context, c actions.Call, in CronRefIn) (CronOut, error) {
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return CronOut{}, err
	}
	if _, err := cronID(ctx, d.DB.R, r.id, in.Name); err != nil {
		return CronOut{}, err
	}
	if d.Cron == nil {
		return CronOut{}, actions.Unavailable("scheduled jobs are not available on this server")
	}
	if err := mayRun(ctx, d.DB.R, d.Hooks, r.id, 0, &c.Actor); err != nil {
		return CronOut{}, err
	}
	if err := refuseStopped(ctx, d.DB.R, r.id); err != nil {
		return CronOut{}, err
	}
	if !r.activeDeploy.Valid {
		return CronOut{}, actions.Conflict("%s has no live version to run it in; deploy it first", in.Service)
	}
	if err := d.tasksGate(ctx, r.id); err != nil {
		return CronOut{}, err
	}
	if err := accessGate(ctx, d.DB.R, c, r.id, d.Now()); err != nil {
		return CronOut{}, err
	}
	j, err := scanCronJob(d.DB.R.QueryRowContext(ctx, `SELECT `+cronJobCols+` FROM cron_jobs c WHERE c.service_id = ? AND c.name = ?`, r.id, in.Name))
	if err != nil {
		return CronOut{}, err
	}
	if !d.Cron.start(j, true) {
		if d.Cron.Running(j.id) {
			return CronOut{}, actions.Conflict("this job is running already; it never runs twice at once")
		}
		return CronOut{}, actions.Unavailable("scheduled jobs can't start right now; try again in a moment")
	}
	return d.cronOne(ctx, r.id, in.Name, "")
}

func (d *svcDeps) cronStop(ctx context.Context, in CronRefIn) (CronOut, error) {
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return CronOut{}, err
	}
	id, err := cronID(ctx, d.DB.R, r.id, in.Name)
	if err != nil {
		return CronOut{}, err
	}
	if d.Cron == nil || !d.Cron.Stop(id) {
		return CronOut{}, actions.Conflict("this job is not running")
	}
	return d.cronOne(ctx, r.id, in.Name, "Stopping: the command gets 10 seconds to end.")
}

func (d *svcDeps) commandOutput(ctx context.Context, c actions.Call, in CommandOutputIn) (CommandOutputOut, error) {
	r, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return CommandOutputOut{}, err
	}
	var out CommandOutputOut
	// A one-off command is an administrator's own line: to a member its run does not exist.
	member := c.Actor.Role() == actions.RoleMember
	out.Run, err = scanTask(d.DB.R.QueryRowContext(ctx, `SELECT `+taskCols+`, t.output, t.output_cut`+taskFrom+` WHERE t.id = ? AND t.service_id = ? AND NOT (? AND t.kind = 'run')`, in.Run, r.id, member), &out.Text, &out.Cut)
	if errors.Is(err, sql.ErrNoRows) {
		return CommandOutputOut{}, actions.NotFound("no such run of %s", in.Service)
	}
	return out, err
}

func registerCronActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[ServiceRefIn, CronListOut]{
		Name: "cron.list", Summary: "An app's scheduled jobs: when each runs next and how its last run ended.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in ServiceRefIn) (CronListOut, error) {
			row, err := d.load(ctx, d.DB.R, in.Service)
			if err != nil {
				return CronListOut{}, err
			}
			js, err := d.cronJobs(ctx, row.id, "")
			return CronListOut{Service: in.Service, Jobs: js}, err
		},
	})
	actions.Register(r, actions.Def[CronRunsIn, CronRunsOut]{
		Name: "cron.runs", Summary: "The recent runs of an app's scheduled jobs, newest first (the last 100 of each job are kept, and the output of the last 20).",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in CronRunsIn) (CronRunsOut, error) {
			row, err := d.load(ctx, d.DB.R, in.Service)
			if err != nil {
				return CronRunsOut{}, err
			}
			if in.Limit == 0 {
				in.Limit = 20
			}
			runs, err := tasksWhere(ctx, d.DB.R, `t.service_id = ? AND t.kind = 'cron' AND (? = '' OR c.name = ?) ORDER BY t.id DESC LIMIT ?`, row.id, in.Name, in.Name, in.Limit)
			return CronRunsOut{Service: in.Service, Runs: runs}, err
		},
	})
	actions.Register(r, actions.Def[CronCreateIn, CronOut]{
		Name: "cron.create", Summary: "Add a scheduled job: a command that runs on a schedule in a short-lived container of the app's live version, with its variables, volumes and limits. It never overlaps itself, and a failure sends an alert.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in CronCreateIn) string { return CronRefIn{in.Service, in.Name}.target() },
		Execute: func(ctx context.Context, c actions.Call, in CronCreateIn) (CronOut, error) {
			return d.cronCreate(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[CronUpdateIn, CronOut]{
		Name: "cron.update", Summary: "Change a scheduled job (the complete settings), or switch it off or on. A run that is going keeps its old command.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in CronUpdateIn) string { return CronRefIn{in.Service, in.Name}.target() },
		Execute: func(ctx context.Context, c actions.Call, in CronUpdateIn) (CronOut, error) {
			return d.cronUpdate(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[CronRefIn, CronRemoveOut]{
		Name: "cron.remove", Summary: "Remove a scheduled job with its history. A run that is going is stopped.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: CronRefIn.target,
		Execute: func(ctx context.Context, _ actions.Call, in CronRefIn) (CronRemoveOut, error) {
			return d.cronRemove(ctx, in)
		},
	})
	actions.Register(r, actions.Def[CronRefIn, CronOut]{
		Name: "cron.run", Summary: "Run a scheduled job now, beside its schedule. Refused while it is running.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: CronRefIn.target,
		Execute: func(ctx context.Context, c actions.Call, in CronRefIn) (CronOut, error) { return d.cronRun(ctx, c, in) },
	})
	actions.Register(r, actions.Def[CronRefIn, CronOut]{
		Name: "cron.stop", Summary: "Stop the run of a scheduled job that is going now. Its schedule stays.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: CronRefIn.target,
		Execute: func(ctx context.Context, _ actions.Call, in CronRefIn) (CronOut, error) { return d.cronStop(ctx, in) },
	})
	actions.Register(r, actions.Def[CommandOutputIn, CommandOutputOut]{
		Name: "services.command_output", Summary: "What one run of a scheduled job, of a command around a deploy or of a one-off command printed (its end, at most 32 KiB). The app's secret values were removed before it was stored. Output can still hold private data, so an API token needs write scope, and the read is audited.",
		Risk: actions.RiskRead, Scope: actions.ScopeWrite, AuditRead: true,
		Target: func(in CommandOutputIn) string { return fmt.Sprintf("%s run %d", in.Service, in.Run) },
		Execute: func(ctx context.Context, c actions.Call, in CommandOutputIn) (CommandOutputOut, error) {
			return d.commandOutput(ctx, c, in)
		},
	})
}
