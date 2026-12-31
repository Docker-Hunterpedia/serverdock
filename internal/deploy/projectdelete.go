package deploy

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Deleting a project (plan 0051 D13): its services go one by one through services.delete,
// each as anywhere else; projects.delete takes the row that is left with nothing in it.

// projectDeletable refuses while something else is built on the project: its environments,
// and previews that are on or still open.
func projectDeletable(ctx context.Context, q queryer, project string) error {
	below, err := environmentsOf(ctx, q, project)
	if err != nil {
		return err
	}
	if len(below) > 0 {
		return actions.Conflict("%s has environments (%s): delete them first", project, strings.Join(below, ", "))
	}
	var on, open bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM preview_settings s JOIN projects p ON p.id = s.project_id WHERE p.name = ?1 AND s.enabled = 1),
		EXISTS (SELECT 1 FROM previews WHERE base_project = ?1 AND state <> 'closed')`, project).Scan(&on, &open); err != nil {
		return err
	}
	if on {
		return actions.Conflict("previews are on for %s: turn them off first", project)
	}
	if open {
		return actions.Conflict("%s has open previews: remove them first", project)
	}
	return nil
}

// ProjectDeleteIn is the input of projects.delete.
type ProjectDeleteIn struct {
	Project string `json:"project" doc:"the project's name"`
}

// Validate implements actions.Validator.
func (in ProjectDeleteIn) Validate() error { return policy.ValidateName(in.Project) }

// ProjectDeleteOut is the output of projects.delete.
type ProjectDeleteOut struct {
	Project string `json:"project"`
	Notice  string `json:"notice,omitempty"`
}

func (d *svcDeps) projectDelete(ctx context.Context, in ProjectDeleteIn) (ProjectDeleteOut, error) {
	out := ProjectDeleteOut{Project: in.Project}
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var id int64
		var services int
		err := tx.QueryRowContext(ctx, `SELECT id, (SELECT count(*) FROM services WHERE project_id = projects.id) FROM projects WHERE name = ?`, in.Project).Scan(&id, &services)
		if errors.Is(err, sql.ErrNoRows) {
			return actions.NotFound("no project %s", in.Project)
		}
		if err != nil {
			return err
		}
		if services > 0 {
			return actions.Conflict("%s still has %d service(s): delete them first", in.Project, services)
		}
		if err := projectDeletable(ctx, tx, in.Project); err != nil {
			return err
		}
		// An app of another project (a detached environment) may run, or be about to run, with
		// these variables. With them gone, their values could no longer be hidden in its logs.
		var runs []string
		if err := queryEach(ctx, tx, `SELECT DISTINCT p.name || '/' || s.name FROM deploys d
			JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id
			JOIN shared_env_versions v ON v.id IN (json_extract(d.snapshot_json, '$.shared_project_id'), json_extract(d.snapshot_json, '$.shared_environment_id'))
			WHERE json_valid(d.snapshot_json) AND v.project_id = ? AND (d.id = s.active_deploy_id OR d.status IN ('queued', 'running'))
			ORDER BY 1`, []any{id}, func(rows *sql.Rows) error {
			var name string
			err := rows.Scan(&name)
			runs = append(runs, name)
			return err
		}); err != nil {
			return err
		}
		if len(runs) > 0 {
			return actions.Conflict("%s still runs with the shared variables of %s: deploy it again without them first", strings.Join(runs, ", "), in.Project)
		}
		// Earlier deploys that name them cannot be rolled back to once they are gone.
		var named bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deploys d JOIN shared_env_versions v
			ON v.id IN (json_extract(d.snapshot_json, '$.shared_project_id'), json_extract(d.snapshot_json, '$.shared_environment_id')) WHERE json_valid(d.snapshot_json) AND v.project_id = ?)`, id).Scan(&named); err != nil {
			return err
		}
		if named {
			out.Notice = "Another project was deployed with these variables: rolling it back to such a version will not work any more."
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM projects WHERE id = ?`, id)
		return err
	})
	if err != nil {
		return ProjectDeleteOut{}, err
	}
	return out, nil
}

func registerProjectDelete(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[ProjectDeleteIn, ProjectDeleteOut]{
		Name: "projects.delete", Summary: "Delete a project that has no services left, with its shared variables. Refused while it has environments, or previews are on or open. Needs a signed-in session and the project's name as Confirm.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in ProjectDeleteIn) string { return in.Project },
		Execute: func(ctx context.Context, _ actions.Call, in ProjectDeleteIn) (ProjectDeleteOut, error) {
			return d.projectDelete(ctx, in)
		},
	})
}
