package deploy

// A preview made from a Compose file (plan 0045, B8): the services of the file are written
// straight into the preview's project. The file has been read by the one reader
// (compose.LoadPreview); what depends on this install is checked here.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// PreviewService is one app of a preview as the file has it.
type PreviewService struct {
	Name string
	// Image is what runs; "" for one that is built from the pull request.
	Image               string
	ContextDir          string // built: in the repository, "" its root
	Dockerfile          string // built: in ContextDir
	Command             []string
	Run                 RunOptions
	Port                int // 0: what the copied service has
	StopGraceS          int // -1: the default
	MemoryMB, CPUsMilli int // 0: what the copied service has
	NoNewPrivileges     bool
	Volumes             []VolumeIn // named volumes only
}

// Define makes service in.Name of project what in says, making it when it is not there.
// base is the service of the base project of that name, 0 for one the file adds. The caller
// confines it afterwards.
func (k *PreviewKit) Define(ctx context.Context, tx *sql.Tx, project, base int64, in PreviewService) (int64, error) {
	if !k.Ready() {
		return 0, errNoKit()
	}
	refuse := func(err error) error { return actions.Conflict("%s: %v", in.Name, err) }
	if err := policy.ValidateName(in.Name); err != nil {
		return 0, actions.Conflict("%v", err)
	}
	image := placeholderImage
	if in.Image != "" {
		var err error
		if image, err = k.d.checkImage(in.Image); err != nil {
			return 0, refuse(err)
		}
	} else if base == 0 {
		return 0, refuse(errors.New("build is accepted only for a service the project builds from this repository"))
	}
	if err := errors.Join(policy.ValidateCommand(in.Command), in.Run.Validate()); err != nil {
		return 0, refuse(err)
	}
	var port, grace any
	if in.Port != 0 {
		if err := policy.ValidateContainerPort(in.Port); err != nil {
			return 0, refuse(err)
		}
		port = in.Port
	}
	create := ServiceCreateIn{}
	if in.Port != 0 {
		create.ContainerPort = &in.Port
	}
	set, err := create.settings()
	if err != nil {
		return 0, refuse(err)
	}
	grace = set.stopGraceS
	if in.StopGraceS >= 0 {
		grace = in.StopGraceS
	}
	now := k.d.stamp()

	var id int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM services WHERE project_id = ? AND name = ?`, project, in.Name).Scan(&id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM services`).Scan(&n); err != nil {
			return 0, err
		}
		if err := policy.CheckServiceCount(n); err != nil {
			return 0, actions.Conflict("%v", err)
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO services(project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, keep_versions, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, project, in.Name, image, set.health.Kind, set.health.TimeoutS, set.health.Passes, set.strategy, set.drainS, set.stopGraceS, 1, now, now)
		if err != nil {
			return 0, err
		}
		if id, err = res.LastInsertId(); err != nil {
			return 0, err
		}
		if err := newAppGuard(ctx, tx, id, k.d.Now()); err != nil {
			return 0, err
		}
	case err != nil:
		return 0, err
	}
	if engine, err := databaseEngine(ctx, tx, id); err != nil || engine != "" {
		if err == nil {
			err = refuse(errors.New("a database of the project cannot be changed by the file"))
		}
		return 0, err
	}

	// Where the file says nothing, what the base service has counts, not what an earlier
	// commit of the file said.
	var basePort, memory, cpus sql.NullInt64
	health := sql.NullString{String: set.health.Kind, Valid: true}
	var healthPath sql.NullString
	// The protection is on when the project has it or the file asks for it: a file from a
	// pull request does not switch it off.
	noNewPrivileges := in.NoNewPrivileges
	if base != 0 {
		var has bool
		if err := tx.QueryRowContext(ctx, `SELECT no_new_privileges FROM services WHERE id = ?`, base).Scan(&has); err != nil {
			return 0, err
		}
		noNewPrivileges = noNewPrivileges || has
		if err := tx.QueryRowContext(ctx, `SELECT container_port, memory_mb, cpus_milli, health_kind, health_path FROM services WHERE id = ?`, base).
			Scan(&basePort, &memory, &cpus, &health, &healthPath); err != nil {
			return 0, err
		}
		if port == nil && basePort.Valid {
			port = basePort.Int64
		}
	}
	switch {
	case in.Run.Healthcheck != nil:
		health.String, healthPath = HealthContainer, sql.NullString{}
	case health.String == HealthContainer:
		health.String = "running"
		if port != nil {
			health.String = "tcp"
		}
	}
	if in.MemoryMB > 0 {
		memory = sql.NullInt64{Int64: int64(in.MemoryMB), Valid: true}
	}
	if in.CPUsMilli > 0 {
		cpus = sql.NullInt64{Int64: int64(in.CPUsMilli), Valid: true}
	}
	var command, run any
	if len(in.Command) > 0 {
		b, err := json.Marshal(in.Command)
		if err != nil {
			return 0, err
		}
		command = string(b)
	}
	if !in.Run.empty() {
		b, err := json.Marshal(in.Run)
		if err != nil {
			return 0, err
		}
		run = string(b)
	}
	// A built service keeps the image its last build gave it.
	if _, err := tx.ExecContext(ctx, `UPDATE services SET image_ref = CASE WHEN ?2 = ?3 AND substr(image_ref, 1, length(?4)) = ?4 THEN image_ref ELSE ?2 END,
		container_port = ?5, health_kind = ?6, health_path = ?7, memory_mb = ?8, cpus_milli = ?9, command_json = ?10, run_json = ?11, stop_grace_s = ?12,
		no_new_privileges = ?13, static_json = NULL, processes_json = NULL, updated_at = ?14 WHERE id = ?1`,
		id, image, placeholderImage, build.ImageHost+"/", port, health.String, healthPath, memory, cpus, command, run, grace, noNewPrivileges, now); err != nil {
		return 0, err
	}
	if err := defineSource(ctx, tx, id, base, in); err != nil {
		return 0, err
	}
	if err := defineVolumes(ctx, tx, id, in.Volumes, now); err != nil {
		return 0, err
	}
	for _, check := range []func(context.Context, *sql.Tx, int64) error{checkSavedShape, checkSavedGate} {
		if err := check(ctx, tx, id); err != nil {
			return 0, err
		}
	}
	return id, nil
}

// defineSource gives a built service the base service's source with the file's context and
// Dockerfile, and takes the source from one that runs an image. The caller points it at the
// pull request's commit.
func defineSource(ctx context.Context, tx *sql.Tx, id, base int64, in PreviewService) error {
	if in.Image != "" {
		_, err := tx.ExecContext(ctx, `DELETE FROM git_sources WHERE service_id = ?`, id)
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO git_sources(service_id, kind, repo_url, branch, credential_id, github_installation, github_repo, auto_deploy, created_at, updated_at)
		SELECT ?, kind, repo_url, branch, credential_id, github_installation, github_repo, 0, created_at, updated_at FROM git_sources WHERE service_id = ?`, id, base); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE git_sources SET dockerfile = ?, context_dir = ?, method = 'dockerfile' WHERE service_id = ?`, in.Dockerfile, in.ContextDir, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return actions.Conflict("%s: build is accepted only for a service the project builds from this repository", in.Name)
	}
	return nil
}

// defineVolumes makes list the service's volumes: the preview's own, empty when new.
func defineVolumes(ctx context.Context, tx *sql.Tx, id int64, list []VolumeIn, now string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE service_volumes SET detached_at = ? WHERE service_id = ? AND detached_at IS NULL`, now, id); err != nil {
		return err
	}
	for _, v := range list {
		if v.Kind != policy.MountVolume {
			return actions.Conflict("a preview mounts no folder of the server")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO service_volumes(service_id, kind, name, target, read_only, created_at) VALUES (?, 'volume', ?, ?, ?, ?)
			ON CONFLICT(service_id, name) WHERE name IS NOT NULL DO UPDATE SET target = excluded.target, read_only = excluded.read_only, detached_at = NULL`,
			id, v.Name, v.Target, v.ReadOnly, now); err != nil {
			return err
		}
	}
	return nil
}

// Restore gives a preview's service the definition of the project's service base again: what
// a Compose file of an earlier commit set stands no longer, once the file does not define
// the service. The caller confines it and points its source at the pull request afterwards.
func (k *PreviewKit) Restore(ctx context.Context, tx *sql.Tx, service, base int64) error {
	if !k.Ready() {
		return errNoKit()
	}
	now := k.d.stamp()
	// A service built from Git keeps the image its last build gave it, as in Copy.
	if _, err := tx.ExecContext(ctx, `UPDATE services SET image_ref = CASE WHEN NOT EXISTS (SELECT 1 FROM git_sources WHERE service_id = b.id) THEN b.image_ref
			WHEN substr(services.image_ref, 1, length(?3)) = ?3 THEN services.image_ref ELSE ?4 END,
		container_port = b.container_port, health_kind = b.health_kind, health_path = b.health_path, health_timeout_s = b.health_timeout_s, health_passes = b.health_passes,
		strategy = b.strategy, drain_s = b.drain_s, stop_grace_s = b.stop_grace_s, memory_mb = b.memory_mb, cpus_milli = b.cpus_milli, no_new_privileges = b.no_new_privileges,
		command_json = b.command_json, run_json = b.run_json, processes_json = b.processes_json, static_json = b.static_json
		FROM (SELECT * FROM services WHERE id = ?2) AS b WHERE services.id = ?1`, service, base, build.ImageHost+"/", placeholderImage); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM git_sources WHERE service_id = ?`, service); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO git_sources(service_id, kind, repo_url, branch, dockerfile, context_dir, credential_id, github_installation, github_repo, auto_deploy, static_folder, config_path, method, created_at, updated_at)
		SELECT ?, kind, repo_url, branch, dockerfile, context_dir, credential_id, github_installation, github_repo, 0, static_folder, config_path, method, ?, ? FROM git_sources WHERE service_id = ?`,
		service, now, now, base); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT name, target, read_only FROM service_volumes WHERE service_id = ? AND kind = 'volume' AND detached_at IS NULL ORDER BY id`, base)
	if err != nil {
		return err
	}
	var volumes []VolumeIn
	for rows.Next() {
		v := VolumeIn{Kind: policy.MountVolume}
		if err := rows.Scan(&v.Name, &v.Target, &v.ReadOnly); err != nil {
			rows.Close()
			return err
		}
		volumes = append(volumes, v)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	return defineVolumes(ctx, tx, service, volumes, now)
}
