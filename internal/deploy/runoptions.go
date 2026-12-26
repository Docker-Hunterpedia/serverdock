package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// What a service's containers are started with besides their command (plan 0044, "New
// keys"): services.run_json, frozen into the snapshot at enqueue like the command. The main
// process gets all of it; extra processes, cron jobs and one-off commands get the user and
// the working directory only.

// RunOptions are a service's run options; a zero value is the image's own behaviour.
type RunOptions struct {
	Entrypoint  []string            `json:"entrypoint,omitempty" doc:"the argv that replaces the image's entrypoint (and with it the image's command); $(NAME) is filled in as in the command"`
	User        string              `json:"user,omitempty" doc:"name or number, optionally :group"`
	WorkingDir  string              `json:"working_dir,omitempty" doc:"absolute path inside the container"`
	Init        bool                `json:"init,omitempty" doc:"run an init process as PID 1"`
	ShmMB       int                 `json:"shm_mb,omitempty" doc:"size of /dev/shm in MB"`
	Healthcheck *policy.HealthCheck `json:"healthcheck,omitempty" doc:"Docker's own health check; health.kind container waits for it, at least interval_s + timeout_s + 5 seconds (at most 600), so a stop-first deploy shows the maintenance page at least that long"`
}

func (o *RunOptions) empty() bool {
	return o == nil || len(o.Entrypoint) == 0 && o.User == "" && o.WorkingDir == "" && !o.Init && o.ShmMB == 0 && o.Healthcheck == nil
}

// Validate checks stored or requested run options.
func (o *RunOptions) Validate() error {
	if o == nil {
		return nil
	}
	if err := policy.ValidateCommand(o.Entrypoint); err != nil {
		return fmt.Errorf("entrypoint: %w", err)
	}
	if o.User != "" {
		if err := policy.ValidateUser(o.User); err != nil {
			return fmt.Errorf("user: %w", err)
		}
	}
	if o.WorkingDir != "" {
		if err := policy.ValidateWorkingDir(o.WorkingDir); err != nil {
			return fmt.Errorf("working_dir: %w", err)
		}
	}
	if o.ShmMB != 0 {
		if err := policy.ValidateShmMB(o.ShmMB); err != nil {
			return fmt.Errorf("shm_mb: %w", err)
		}
	}
	if o.Healthcheck != nil {
		if err := o.Healthcheck.Validate(); err != nil {
			return fmt.Errorf("healthcheck: %w", err)
		}
	}
	return nil
}

func (o *RunOptions) equal(p *RunOptions) bool {
	if o.empty() || p.empty() {
		return o.empty() == p.empty()
	}
	a, b := o.Healthcheck, p.Healthcheck
	if (a == nil) != (b == nil) || a != nil && (a.Shell != b.Shell || !slices.Equal(a.Command, b.Command) || a.IntervalS != b.IntervalS ||
		a.TimeoutS != b.TimeoutS || a.Retries != b.Retries || a.StartPeriodS != b.StartPeriodS) {
		return false
	}
	return slices.Equal(o.Entrypoint, p.Entrypoint) && o.User == p.User && o.WorkingDir == p.WorkingDir && o.Init == p.Init && o.ShmMB == p.ShmMB
}

// others is what a container other than the main process's gets.
func (o *RunOptions) others() *RunOptions {
	if o == nil || o.User == "" && o.WorkingDir == "" {
		return nil
	}
	return &RunOptions{User: o.User, WorkingDir: o.WorkingDir}
}

// apply sets the run options on a create request and on what its check must find. Errors
// never echo a variable's value.
func (o *RunOptions) apply(spec *dockerapi.CreateSpec, ex *policy.ExactCreate, env []policy.EnvVar) error {
	if o == nil {
		return nil
	}
	if err := o.Validate(); err != nil {
		return err
	}
	if len(o.Entrypoint) > 0 {
		argv, err := policy.ExpandCommand(o.Entrypoint, env)
		if err != nil {
			return fmt.Errorf("entrypoint: %w", err)
		}
		spec.Entrypoint, ex.Entrypoint = argv, argv
	}
	spec.User, ex.User = o.User, o.User
	spec.WorkingDir, ex.WorkingDir = o.WorkingDir, o.WorkingDir
	spec.HostConfig.Init, ex.Init = o.Init, o.Init
	spec.HostConfig.ShmSize, ex.ShmMB = int64(o.ShmMB)<<20, o.ShmMB
	if o.Healthcheck != nil {
		h := o.Healthcheck.Filled()
		if len(h.Command) > 0 {
			argv, err := policy.ExpandCommand(h.Command, env)
			if err != nil {
				return fmt.Errorf("healthcheck: %w", err)
			}
			h.Command = argv
		}
		const second = int64(1_000_000_000)
		spec.Healthcheck = &dockerapi.Healthcheck{Test: h.Test(), Interval: int64(h.IntervalS) * second, Timeout: int64(h.TimeoutS) * second,
			StartPeriod: int64(h.StartPeriodS) * second, Retries: h.Retries}
		ex.Health = &h
	}
	return nil
}

// parseRunOptions reads services.run_json; nil when there is none.
func parseRunOptions(s sql.NullString) (*RunOptions, error) {
	if !s.Valid {
		return nil, nil
	}
	var o RunOptions
	if err := agent.DecodeArgs(json.RawMessage(s.String), &o); err != nil || o.Validate() != nil {
		return nil, errors.New("the stored run options cannot be read")
	}
	if o.empty() {
		return nil, nil
	}
	return &o, nil
}

// SetRunOptionsIn is the input of services.set_run_options.
type SetRunOptionsIn struct {
	Service string     `json:"service" doc:"<project>/<service>"`
	Run     RunOptions `json:"run" doc:"all the run options, replacing what was there; an empty object goes back to the image's own"`
}

// Validate implements actions.Validator.
func (in SetRunOptionsIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	return in.Run.Validate()
}

func registerSetRunOptions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[SetRunOptionsIn, ServiceChangeOut]{
		Name: "services.set_run_options", Summary: "Set what a service's containers are started with besides the command: entrypoint, user, working directory, init, shared memory and Docker's health check. Takes effect at the next deploy.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
		Target: func(in SetRunOptionsIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in SetRunOptionsIn) (ServiceChangeOut, error) {
			return d.setRunOptions(ctx, c, in)
		},
	})
}

func (d *svcDeps) setRunOptions(ctx context.Context, c actions.Call, in SetRunOptionsIn) (ServiceChangeOut, error) {
	var val sql.NullString
	if !in.Run.empty() {
		b, err := json.Marshal(in.Run)
		if err != nil {
			return ServiceChangeOut{}, err
		}
		val = sql.NullString{String: string(b), Valid: true}
	}
	var id int64
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		cur, err := d.load(ctx, tx, in.Service)
		if err != nil {
			return err
		}
		id = cur.id
		if cur.run != val { // Compose sends them again, changed or not
			if engine, err := databaseEngine(ctx, tx, cur.id); err != nil {
				return err
			} else if engine != "" {
				return actions.Conflict("how a managed database is started cannot be changed")
			}
			if err := d.bindGate(ctx, tx, c, cur.id); err != nil { // it chooses what runs
				return err
			}
			if err := accessGate(ctx, tx, c, cur.id, d.Now()); err != nil {
				return err
			}
			if err := refuseStatic(ctx, tx, cur.id); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE services SET run_json = ?, updated_at = ? WHERE id = ?`, val, d.stamp(), cur.id)
		if err != nil {
			return err
		}
		err = checkSavedGate(ctx, tx, cur.id)
		return err
	})
	if err != nil {
		return ServiceChangeOut{}, err
	}
	row, err := d.loadID(ctx, id)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	so, err := d.out(ctx, row)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	return ServiceChangeOut{Service: so, Applied: true, Notice: savedText(ctx, d.DB.R, id, "Saved. Deploy to apply.")}, nil
}

// needsRunCap: a deploy of s asks for something only an agent with run/1 does.
func (s Snapshot) needsRunCap() bool {
	if s.Run != nil || s.Health.Kind == HealthContainer {
		return true
	}
	return slices.ContainsFunc(s.Processes, func(p Process) bool { return p.Health.Kind == HealthContainer })
}

// checkSavedGate refuses a saved health check that no gate could pass: what tx holds now
// waits for the service's own check, and that check needs longer than the longest gate.
func checkSavedGate(ctx context.Context, tx *sql.Tx, service int64) error {
	var kind string
	var run sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT health_kind, run_json FROM services WHERE id = ?`, service).Scan(&kind, &run); err != nil {
		return err
	}
	o, err := parseRunOptions(run)
	if err != nil || kind != HealthContainer || o == nil || o.Healthcheck == nil {
		return err
	}
	if g := o.Healthcheck.GateS(); g > policy.MaxHealthTimeoutS {
		return actions.InvalidInput("the health check needs a gate of %d seconds (interval_s + timeout_s + 5) and the longest is %d: shorten the interval or the timeout", g, policy.MaxHealthTimeoutS)
	}
	return nil
}
