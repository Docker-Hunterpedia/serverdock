package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// Plan 0044, D: an adoption writes its services' rows itself, in the one transaction that
// queues it, so that every service is held from its first moment. No deploy is queued here and
// nothing gets an address: no public port, no domain.

// AdoptedService is one service of an adoption.
type AdoptedService struct {
	Name string
	// Image is repo@sha256:..., so that a later deploy never pulls a moved tag onto the data.
	Image           string
	ContainerPort   *int
	StopGraceS      *int
	MemoryMB        int
	CPUsMilli       int
	NoNewPrivileges bool
	Command         []string
	Run             RunOptions
	Env             []policy.EnvVar
	// Volumes are new, empty named volumes, by short name.
	Volumes []AdoptedVolume
}

// AdoptedVolume is one named volume of an adopted service.
type AdoptedVolume struct {
	Name, Target string
	ReadOnly     bool
}

func (s AdoptedService) check() error {
	if err := policy.ValidateName(s.Name); err != nil {
		return err
	}
	if _, err := policy.ParseRef(s.Image); err != nil {
		return err
	}
	if len(s.Command) > 0 {
		if err := policy.ValidateCommand(s.Command); err != nil {
			return err
		}
	}
	if err := s.Run.Validate(); err != nil {
		return err
	}
	for _, v := range s.Volumes {
		if err := policy.ValidateVolumeName(v.Name); err != nil {
			return err
		}
		if err := policy.ValidateMountTarget(v.Target); err != nil {
			return err
		}
	}
	return policy.ValidateEnvSet(s.Env)
}

// InsertAdoptedTx writes one service of an adoption into project, with its variables sealed.
// Errors never hold a value or an argument.
func InsertAdoptedTx(ctx context.Context, tx *sql.Tx, box *secretbox.Box, project int64, s AdoptedService, actor actions.Actor, now time.Time) (int64, error) {
	if box == nil {
		return 0, errEnvUnreadable()
	}
	if err := s.check(); err != nil {
		return 0, actions.InvalidInput("service %s: %v", shownName(s.Name), err)
	}
	set, err := ServiceCreateIn{ContainerPort: s.ContainerPort, StopGraceS: s.StopGraceS}.settings()
	if err != nil {
		return 0, actions.InvalidInput("service %s: %v", shownName(s.Name), err)
	}
	if h := s.Run.Healthcheck; h != nil {
		set.health.Kind = HealthContainer
	}
	var command, run any
	if len(s.Command) > 0 {
		b, err := json.Marshal(s.Command)
		if err != nil {
			return 0, err
		}
		command = string(b)
	}
	if !s.Run.empty() {
		b, err := json.Marshal(s.Run)
		if err != nil {
			return 0, err
		}
		run = string(b)
	}
	stamp := now.UTC().Format(timeLayout)
	res, err := tx.ExecContext(ctx, `INSERT INTO services(project_id, name, image_ref, container_port, health_kind, health_timeout_s, health_passes,
		strategy, drain_s, stop_grace_s, keep_versions, memory_mb, cpus_milli, no_new_privileges, command_json, run_json, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		project, s.Name, s.Image, set.containerPort, set.health.Kind, set.health.TimeoutS, set.health.Passes, set.strategy, set.drainS,
		set.stopGraceS, set.keepVersions, sql.NullInt64{Int64: int64(s.MemoryMB), Valid: s.MemoryMB > 0}, sql.NullInt64{Int64: int64(s.CPUsMilli), Valid: s.CPUsMilli > 0}, s.NoNewPrivileges, command, run, stamp, stamp)
	if err != nil {
		return 0, fmt.Errorf("adopted service %s: %w", shownName(s.Name), err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := newAppGuard(ctx, tx, id, now); err != nil {
		return 0, err
	}
	for _, v := range s.Volumes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO service_volumes(service_id, kind, name, target, read_only, created_at) VALUES (?, 'volume', ?, ?, ?, ?)`,
			id, v.Name, v.Target, v.ReadOnly, stamp); err != nil {
			return 0, err
		}
	}
	if len(s.Env) == 0 {
		return id, nil
	}
	vars := make([]envDocVar, len(s.Env))
	for i, v := range s.Env {
		vars[i] = envDocVar{Name: v.Name, Value: v.Value, Secret: v.Secret}
	}
	vid, err := insertEnvVersion(ctx, tx, box, id, 1, vars, actor, stamp)
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE services SET env_version_id = ? WHERE id = ?`, vid, id)
	return id, err
}

// InsertAdoptedFilesTx stores the single files of an adopted service, sealed and secret. The
// service has no files yet.
func InsertAdoptedFilesTx(ctx context.Context, tx *sql.Tx, box *secretbox.Box, service int64, files []policy.ConfigFile, actor actions.Actor, now time.Time) error {
	if box == nil {
		return errEnvUnreadable()
	}
	if err := policy.ValidateFileSet(files); err != nil {
		return err // names paths and limits, never a content
	}
	items := make([]fileDocItem, len(files))
	for i, f := range files {
		items[i] = fileDocItem{Path: f.Path, Mode: f.Mode, Content: f.Content, Secret: true}
	}
	vid, err := insertFileVersion(ctx, tx, box, service, 1, items, actor, now.UTC().Format(timeLayout))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE services SET file_version_id = ? WHERE id = ?`, vid, service)
	return err
}
