package deploy

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Deleting a project (plan 0051 D13): projects.delete queues the delete of every service, as
// environments.delete does; the project goes with the last one. What a restart cuts off is
// queued again by asking again.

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
	Project       string   `json:"project" doc:"the project's name"`
	Services      []string `json:"services,omitempty" doc:"the names of its services that you saw, needed while it has any; with one more in the project nothing is deleted"`
	DeleteVolumes bool     `json:"delete_volumes,omitempty" doc:"also delete the services' named volumes and their data (default false: they are kept)"`
	KeepDNS       bool     `json:"keep_dns,omitempty" doc:"keep ServerDock's DNS records of the services' domains at Cloudflare (default false: they are deleted)"`
	Volumes       []string `json:"volumes,omitempty" doc:"needed with delete_volumes: every named volume you saw as <service name>/<volume name>"`
}

// Validate implements actions.Validator.
func (in ProjectDeleteIn) Validate() error {
	if in.Services == nil {
		return policy.ValidateName(in.Project)
	}
	return in.asEnvironment().Validate()
}

// asEnvironment is the same request in the shape of environments.delete.
func (in ProjectDeleteIn) asEnvironment() EnvironmentDeleteIn {
	return EnvironmentDeleteIn{Project: in.Project, Services: in.Services, DeleteVolumes: in.DeleteVolumes, KeepDNS: in.KeepDNS, Volumes: in.Volumes}
}

// ProjectDeleteOut is the output of projects.delete.
type ProjectDeleteOut struct {
	Project string      `json:"project"`
	Notice  string      `json:"notice,omitempty"`
	Queued  []DeleteOut `json:"queued,omitempty" doc:"the service deletes this call queued; the project goes with the last one. Empty: the project is deleted"`
}

// stillRunsWith refuses while an app of another project (a detached environment) runs, or is
// about to run, with the shared variables of this one: with them gone, their values could no
// longer be hidden in its logs.
func stillRunsWith(ctx context.Context, q queryer, id int64, project string) error {
	var runs []string
	if err := queryEach(ctx, q, `SELECT DISTINCT p.name || '/' || s.name FROM deploys d
		JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id
		JOIN shared_env_versions v ON v.id IN (json_extract(d.snapshot_json, '$.shared_project_id'), json_extract(d.snapshot_json, '$.shared_environment_id'))
		WHERE json_valid(d.snapshot_json) AND v.project_id = ?1 AND s.project_id <> ?1 AND (d.id = s.active_deploy_id OR d.status IN ('queued', 'running'))
		ORDER BY 1`, []any{id}, func(rows *sql.Rows) error {
		var name string
		err := rows.Scan(&name)
		runs = append(runs, name)
		return err
	}); err != nil {
		return err
	}
	if len(runs) > 0 {
		return actions.Conflict("%s still runs with the shared variables of %s: deploy it again without them first", strings.Join(runs, ", "), project)
	}
	return nil
}

// projectCheck is everything that refuses the delete of a project, asked before anything is
// queued and again in the transaction of each delete and of the row's.
func projectCheck(ctx context.Context, q queryer, project string) (id int64, err error) {
	err = q.QueryRowContext(ctx, `SELECT id FROM projects WHERE name = ?`, project).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, actions.NotFound("no project %s", project)
	}
	if err != nil {
		return 0, err
	}
	if err := projectDeletable(ctx, q, project); err != nil {
		return 0, err
	}
	return id, stillRunsWith(ctx, q, id, project)
}

// namedElsewhere says an app of another project was once deployed with these variables: its
// earlier versions cannot be filled in once they are gone.
func namedElsewhere(ctx context.Context, q queryer, id int64) (named bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deploys d JOIN services s ON s.id = d.service_id
		JOIN shared_env_versions v ON v.id IN (json_extract(d.snapshot_json, '$.shared_project_id'), json_extract(d.snapshot_json, '$.shared_environment_id'))
		WHERE json_valid(d.snapshot_json) AND v.project_id = ?1 AND s.project_id <> ?1)`, id).Scan(&named)
	return named, err
}

func (d *svcDeps) projectDelete(ctx context.Context, c actions.Call, in ProjectDeleteIn) (ProjectDeleteOut, error) {
	out := ProjectDeleteOut{Project: in.Project}
	// The databases last.
	var names, unseen []string
	id, err := projectCheck(ctx, d.DB.R, in.Project)
	if err != nil {
		return out, err
	}
	if err := queryEach(ctx, d.DB.R, `SELECT name FROM services s WHERE project_id = ?
		ORDER BY EXISTS(SELECT 1 FROM databases x WHERE x.service_id = s.id), name`, []any{id}, func(rows *sql.Rows) error {
		var name string
		err := rows.Scan(&name)
		names = append(names, name)
		if !slices.Contains(in.Services, name) {
			unseen = append(unseen, name)
		}
		return err
	}); err != nil {
		return out, err
	}
	if len(names) == 0 {
		err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			id, err := projectCheck(ctx, tx, in.Project)
			if err != nil {
				return err
			}
			var services int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM services WHERE project_id = ?`, id).Scan(&services); err != nil {
				return err
			}
			if services > 0 {
				return actions.Conflict("%s changed meanwhile: nothing was deleted. Look again, then delete", in.Project)
			}
			named, err := namedElsewhere(ctx, tx, id)
			if err != nil {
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
	if in.Services == nil {
		return out, actions.Conflict("%s still has %d service(s): say which you saw (services), or delete them first", in.Project, len(names))
	}
	if len(unseen) > 0 {
		return out, actions.Conflict("%s also has %s, which you did not see: nothing was deleted. Look again, then delete", in.Project, strings.Join(unseen, ", "))
	}
	// Before the first delete is queued, as environments.delete.
	env := in.asEnvironment()
	if in.DeleteVolumes {
		if err := d.environmentVolumesAsSeen(ctx, env, names); err != nil {
			return out, err
		}
	}
	// The row is kept for a project that was deployed with its variables, so that the notice
	// is read when it is deleted empty.
	if named, err := namedElsewhere(ctx, d.DB.R, id); err != nil {
		return out, err
	} else if named {
		out.Notice = "Another project was deployed with these variables, so the project stays, empty, until you delete it again."
	}
	still := func(ctx context.Context, tx *sql.Tx, _ int64) error {
		_, err := projectCheck(ctx, tx, in.Project)
		return err
	}
	out.Queued, err = d.queueDeletes(ctx, c, env, names, still, func() bool { return true })
	return out, err
}

func registerProjectDelete(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[ProjectDeleteIn, ProjectDeleteOut]{
		Name: "projects.delete", Summary: "Delete a project: every one of its services as services.delete does it, the databases last, and then the project with its shared variables. Refused while it has environments, previews are on or open, or an app of another project still runs with its variables. Needs a signed-in session and the project's name as Confirm.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in ProjectDeleteIn) string { return in.Project },
		Execute: func(ctx context.Context, c actions.Call, in ProjectDeleteIn) (ProjectDeleteOut, error) {
			return d.projectDelete(ctx, c, in)
		},
	})
}
