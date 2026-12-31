package deploy

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// This file is plan 0005 step 10: services.set_resources. The limits are saved on
// the service and frozen into the snapshot at enqueue (snapfreeze.go), so a deploy
// that is already queued keeps the limits it was queued with and a new value applies
// at the next deploy. Docker is asked for the host's totals only when a limit is set.

// Upper bounds, so a number can never overflow when it is turned into bytes or nano
// CPUs: 2^30 MB is the 2^50 bytes the create policy allows, and 1024 CPUs likewise.
const (
	maxMemoryMB  = 1 << 30
	maxCPUsMilli = 1024 * 1000
)

// SetResourcesIn is the complete resource settings of a service.
type SetResourcesIn struct {
	Service   string `json:"service" doc:"<project>/<service>"`
	MemoryMB  *int   `json:"memory_mb,omitempty" doc:"memory limit in MB, at least 32 and at most the host's memory (the container gets no swap beyond it); omit for no limit"`
	CPUsMilli *int   `json:"cpus_milli,omitempty" doc:"CPU limit in thousandths of a CPU: at least 50, in steps of 50, at most the host's CPUs x 1000 (500 is half a CPU); omit for no limit"`
	// A pointer, so that an absent field is refused: the request is the complete set, and a
	// request that leaves it out must not turn a security option off without saying so.
	NoNewPrivileges *bool `json:"no_new_privileges" doc:"REQUIRED, true or false: set no-new-privileges, so a process in the container cannot gain more rights than it started with (setuid programs stop working). A request without it is refused, so the option is never turned off by leaving it out"`
}

// Validate implements actions.Validator: the shape, with no host totals (those are
// checked where Docker's answer is known).
func (in SetResourcesIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.NoNewPrivileges == nil {
		return errors.New("no_new_privileges is required: send true or false (the request is the complete set, and leaving it out must not turn it off)")
	}
	if in.MemoryMB != nil {
		if *in.MemoryMB > maxMemoryMB {
			return errors.New("memory_mb is too large")
		}
		if err := policy.ValidateMemoryMB(*in.MemoryMB); err != nil {
			return err
		}
	}
	if in.CPUsMilli != nil {
		if *in.CPUsMilli > maxCPUsMilli {
			return errors.New("cpus_milli is too large")
		}
		if err := policy.ValidateCPUsMilli(*in.CPUsMilli); err != nil {
			return err
		}
	}
	return nil
}

func (d *svcDeps) setResources(ctx context.Context, in SetResourcesIn) (ServiceChangeOut, error) {
	// A limit or the switch is a setting of a container: a static site has none, so nothing
	// that would do nothing is saved. Asked first: it does not depend on the host.
	if in.MemoryMB != nil || in.CPUsMilli != nil || *in.NoNewPrivileges {
		cur, err := d.load(ctx, d.DB.R, in.Service)
		if err != nil {
			return ServiceChangeOut{}, err
		}
		if err := refuseStatic(ctx, d.DB.R, cur.id); err != nil {
			return ServiceChangeOut{}, err
		}
	}
	// The host's totals, checked with the same helpers the check stage calls. Without a
	// limit there is nothing to compare, so Docker is not asked.
	if in.MemoryMB != nil || in.CPUsMilli != nil {
		if d.Host == nil {
			return ServiceChangeOut{}, actions.Unavailable("limits cannot be saved: this server cannot read the host's memory and CPUs")
		}
		hctx, cancel := context.WithTimeout(ctx, ensureBound)
		f, err := d.Host.Facts(hctx)
		cancel()
		if err != nil {
			return ServiceChangeOut{}, actions.Unavailable("Docker did not answer, so ServerDock cannot check the limits against the host's memory and CPUs; try again")
		}
		if in.MemoryMB != nil {
			if err := policy.ValidateMemoryAgainstHost(*in.MemoryMB, f.MemTotal); err != nil {
				return ServiceChangeOut{}, actions.InvalidInput("%v", err)
			}
		}
		if in.CPUsMilli != nil {
			if err := policy.ValidateCPUsAgainstHost(*in.CPUsMilli, f.NCPU); err != nil {
				return ServiceChangeOut{}, actions.InvalidInput("%v", err)
			}
		}
	}
	var mem, cpu sql.NullInt64
	if in.MemoryMB != nil {
		mem = sql.NullInt64{Int64: int64(*in.MemoryMB), Valid: true}
	}
	if in.CPUsMilli != nil {
		cpu = sql.NullInt64{Int64: int64(*in.CPUsMilli), Valid: true}
	}
	nnp := 0
	if *in.NoNewPrivileges {
		nnp = 1
	}
	var id int64
	var before savedSettings
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		cur, err := d.load(ctx, tx, in.Service)
		if err != nil {
			return err
		}
		id = cur.id
		before, _ = d.savedSettings(ctx, cur.id) // what is committed: this write is not yet
		_, err = tx.ExecContext(ctx, `UPDATE services SET memory_mb = ?, cpus_milli = ?, no_new_privileges = ?, updated_at = ? WHERE id = ?`,
			mem, cpu, nnp, d.stamp(), cur.id)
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
	d.fillMemoryUse(ctx, &so, id) // said with "Saved"; nothing is asked again (plan 0067 D9)
	return ServiceChangeOut{Service: so, Applied: true, Notice: d.savedNotice(ctx, id, before, "Saved. Deploy to apply.")}, nil
}
