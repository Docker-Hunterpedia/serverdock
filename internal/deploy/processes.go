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
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// This file is plan 0043 track A: services.set_processes. The copies and the extra processes
// are saved on the service and frozen into the snapshot at enqueue (snapfreeze.go), so they
// apply at the next deploy.

// SetProcessesIn is the input of services.set_processes. A field that is left out keeps its
// saved value, so that scaling the web process never removes a worker.
type SetProcessesIn struct {
	Service   string     `json:"service" doc:"<project>/<service>"`
	Replicas  *int       `json:"replicas,omitempty" doc:"copies of the web process, 1 to 10; omit to keep"`
	Processes *[]Process `json:"processes,omitempty" doc:"the extra processes, the complete list ([] removes them all); omit to keep"`
}

// Validate implements actions.Validator. What the saved values add up to, the database, the
// host and the server's agent are checked where they are known.
func (in SetProcessesIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.Replicas == nil && in.Processes == nil {
		return errors.New("send replicas, processes or both")
	}
	replicas := 1
	if in.Replicas != nil {
		if replicas = *in.Replicas; replicas < 1 {
			return fmt.Errorf("copies must be 1 to %d", MaxReplicas)
		}
	}
	var processes []Process
	if in.Processes != nil {
		processes = *in.Processes
	}
	return ValidateProcesses(replicas, processes)
}

// apply is f with what in changes.
func (in SetProcessesIn) apply(f frozen) frozen {
	if in.Replicas != nil {
		f.replicas = *in.Replicas
	}
	if in.Processes != nil {
		f.processes = *in.Processes
	}
	return f
}

// checkProcesses is every check of a save that needs the database. It returns what would be saved.
func checkProcesses(ctx context.Context, q queryer, service int64, in SetProcessesIn) (frozen, error) {
	if err := refuseStatic(ctx, q, service); err != nil {
		return frozen{}, err
	}
	f, err := loadFrozen(ctx, q, service)
	if err != nil {
		return frozen{}, err
	}
	f = in.apply(f)
	if err := checkShape(f.replicas, f.processes, f.static, f.mounts, f.command); err != nil {
		return frozen{}, actions.Conflict("%v", err)
	}
	return f, containerLimits(ctx, q, service, len(slotsOf(f.replicas, f.processes)))
}

// processHostCheck refuses a limit above the host's totals, as set_resources does, and returns
// the warning when the containers' limits add up to more than the host has. A service of another
// server is checked by its deploy, against that server.
func (d *svcDeps) processHostCheck(ctx context.Context, f frozen, setting, server string) (warning string, err error) {
	limited := f.memoryMB != 0
	for _, p := range f.processes {
		limited = limited || p.MemoryMB != 0 || p.CPUsMilli != 0
	}
	if !limited || server != "" {
		return "", nil
	}
	if d.Host == nil {
		return "", actions.Unavailable("limits cannot be saved: this server cannot read the host's memory and CPUs")
	}
	hctx, cancel := context.WithTimeout(ctx, ensureBound)
	defer cancel()
	host, err := d.Host.Facts(hctx)
	if err != nil {
		return "", actions.Unavailable("Docker did not answer, so ServerDock cannot check the limits against the host's memory and CPUs; try again")
	}
	for _, p := range f.processes {
		if p.MemoryMB != 0 {
			if err := policy.ValidateMemoryAgainstHost(p.MemoryMB, host.MemTotal); err != nil {
				return "", actions.InvalidInput("process %s: %v", p.Name, err)
			}
		}
		if p.CPUsMilli != 0 {
			if err := policy.ValidateCPUsAgainstHost(p.CPUsMilli, host.NCPU); err != nil {
				return "", actions.InvalidInput("process %s: %v", p.Name, err)
			}
		}
	}
	strategy, _ := effectiveStrategy(setting, f.mounts)
	return memoryWarning(f.replicas, f.memoryMB, f.processes, strategy, host.MemTotal), nil
}

// memoryWarning says, for a service of several containers, that their memory limits add up to
// more than the host has: once while the version runs, twice while a blue-green deploy runs the
// old and the new one side by side. It is a warning and never a refusal (a limit is not memory
// in use). "" when it fits, and always for one container.
func memoryWarning(replicas, memoryMB int, processes []Process, strategy string, hostBytes int64) string {
	containers, sum := max(replicas, 1), int64(max(replicas, 1))*int64(memoryMB)
	for _, p := range processes {
		containers += p.Replicas
		sum += int64(p.Replicas) * int64(p.MemoryMB)
	}
	if containers == 1 || hostBytes <= 0 {
		return ""
	}
	host := hostBytes >> 20
	// Limits are ceilings, not memory in use: both numbers are said, nothing is refused.
	if strategy == jobs.StrategyStopFirst {
		if sum > host {
			return fmt.Sprintf("the memory limits of the %d containers add up to %d MB and the server has %d MB", containers, sum, host)
		}
		return ""
	}
	if 2*sum > host {
		return fmt.Sprintf("the memory limits of the %d containers add up to %d MB, %d MB while a blue-green deploy runs two versions, and the server has %d MB; a stop-first deploy needs them once",
			containers, sum, 2*sum, host)
	}
	return ""
}

// newCommand reports whether now runs something that saved did not: a process under a new name
// (a renamed one too), or with another command or kind of health check. Copies, limits and a
// removal run nothing new.
func newCommand(saved, now []Process) bool {
	return slices.ContainsFunc(now, func(p Process) bool {
		return !slices.ContainsFunc(saved, func(q Process) bool {
			return p.Name == q.Name && slices.Equal(p.Command, q.Command) && p.Health.Kind == q.Health.Kind
		})
	})
}

func (d *svcDeps) setProcesses(ctx context.Context, c actions.Call, in SetProcessesIn) (ServiceChangeOut, error) {
	// The host and the agent are asked outside the write transaction, about what would be saved.
	cur, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	f, err := checkProcesses(ctx, d.DB.R, cur.id, in)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	if len(slotsOf(f.replicas, f.processes)) > 1 && cur.server.Valid {
		if err := d.instancesGate(ctx, cur.server.String); err != nil {
			return ServiceChangeOut{}, err
		}
	}
	warning, err := d.processHostCheck(ctx, f, cur.strategy, cur.server.String)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	var id int64
	var before savedSettings
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		cur, err := d.load(ctx, tx, in.Service)
		if err != nil {
			return err
		}
		id = cur.id
		saved, err := loadFrozen(ctx, tx, cur.id)
		if err != nil {
			return err
		}
		f, err := checkProcesses(ctx, tx, cur.id, in)
		if err != nil {
			return err
		}
		if newCommand(saved.processes, f.processes) {
			if err := d.bindGate(ctx, tx, c, cur.id); err != nil { // a command can read the host's files too
				return err
			}
		}
		var raw sql.NullString
		if len(f.processes) > 0 {
			b, err := json.Marshal(f.processes)
			if err != nil {
				return err
			}
			raw = sql.NullString{String: string(b), Valid: true}
		}
		before, _ = d.savedSettings(ctx, cur.id) // what is committed: this write is not yet
		_, err = tx.ExecContext(ctx, `UPDATE services SET replicas = ?, processes_json = ?, updated_at = ? WHERE id = ?`,
			max(f.replicas, 1), raw, d.stamp(), cur.id)
		return err
	})
	if err != nil {
		return ServiceChangeOut{}, err
	}
	row, err := d.loadID(ctx, id)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	so, oerr := d.out(ctx, row)
	if oerr != nil {
		return ServiceChangeOut{}, oerr
	}
	notice := d.savedNotice(ctx, id, before, "Saved. Redeploy to use it.")
	if warning != "" {
		notice += " Warning: " + warning + "."
	}
	return ServiceChangeOut{Service: so, Applied: true, Notice: notice}, nil
}

// instancesGate refuses several containers on a server whose agent cannot make them.
func (d *svcDeps) instancesGate(ctx context.Context, server string) error {
	if d.Gate == nil {
		return actions.Conflict("several containers on %s are not available here", agent.CleanText(server, 64))
	}
	if err := d.Gate.Check(ctx, RemoteServer(server), agent.CapDeploy, agent.CapInstances); err != nil {
		if errors.Is(err, ErrAgentTooOld) {
			return errServerAgentOld(server)
		}
		return gateConflict(err)
	}
	return nil
}

func registerProcessActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[SetProcessesIn, ServiceChangeOut]{
		Name: "services.set_processes", Summary: "Set how many copies of a service's web process run, and its extra processes (workers): the same image, variables, files and mounts with their own command, copies and limits. A field left out is kept. Takes effect at the next deploy.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
		Target: func(in SetProcessesIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in SetProcessesIn) (ServiceChangeOut, error) {
			return d.setProcesses(ctx, c, in)
		},
	})
}
