package agentops

import (
	"context"
	"encoding/base64"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// Dumps is what backup_run, backup_verify and backup_restore do, for package localops: the
// helpers of an upgrade are no service's containers, so it checks their ownership itself.
type Dumps struct{ h *handlers }

// NewDumps takes the same Deps as Handlers; only the Docker client, the targets and the log
// are used.
func NewDumps(d Deps) Dumps {
	if d.freeBytes == nil {
		d.freeBytes = freeBytes
	}
	if d.freeInodes == nil {
		d.freeInodes = freeInodes
	}
	if d.diskEvery <= 0 {
		d.diskEvery = restoreTestDiskEvery
	}
	return Dumps{&handlers{Deps: d}}
}

// Run dumps a.Container into the target and reads the copy back. a.Wrapped, a.Dump.Cmd and
// a.Key are needed.
func (d Dumps) Run(ctx context.Context, a BackupArgs) (BackupResult, error) {
	key, err := a.check(true)
	if err != nil {
		return BackupResult{}, err
	}
	wrapped, err := base64.StdEncoding.DecodeString(a.Wrapped)
	if err != nil || len(wrapped) == 0 || len(a.Dump.Cmd) == 0 {
		return BackupResult{}, opErr(agent.CodeInvalid, "bad wrapped key or dump command")
	}
	out, err := d.h.dumpInto(ctx, a, key, wrapped)
	if err != nil {
		return BackupResult{}, err
	}
	res := out.(BackupResult)
	v := a
	v.DumpBytes, v.DumpSHA256, v.RawBytes, v.Wrapped, v.Dump.Env = res.DumpBytes, res.DumpSHA256, res.RawBytes, "", nil
	if _, err := d.h.verifyCopy(ctx, v, key); err != nil {
		return BackupResult{}, err
	}
	return res, nil
}

// Load restores the copy into a.Container, a new and empty database, while it watches the free
// disk space. A failed command's error quotes nothing: it can hold rows.
func (d Dumps) Load(ctx context.Context, a BackupArgs) error {
	key, err := a.checkRestore()
	if err != nil {
		return err
	}
	factor := int64(RestoreTestDiskFactor)
	if a.Dump.Engine == "postgres" {
		factor = RestoreTestDiskFactorPostgres
	}
	if err := d.h.checkRestoreDisk(ctx, a.RawBytes*factor, 0); err != nil {
		return err
	}
	// When the disk gets low the load is cancelled; the caller removes the container, inside
	// which the restore command would go on.
	full, err := d.h.watchDisk(ctx, func(ctx context.Context) error {
		_, err := d.h.restoreInto(ctx, a, key, false)
		return err
	})
	if full {
		return opErr(agent.CodeDiskFull, "the free disk space fell too low while the data was loaded")
	}
	return err
}
