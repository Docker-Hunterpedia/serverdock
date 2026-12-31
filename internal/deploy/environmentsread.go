package deploy

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// environments.get, .diff and .delete (plan 0039, B).

// EnvironmentRefIn names a project of a set of environments.
type EnvironmentRefIn struct {
	Project string `json:"project" doc:"the production project, or any of its environments"`
}

// Validate implements actions.Validator.
func (in EnvironmentRefIn) Validate() error { return policy.ValidateName(in.Project) }

// EnvironmentService is one service of one environment.
type EnvironmentService struct {
	Name   string `json:"name"`
	Image  string `json:"image" doc:"the image of the live version; without one, the image the next deploy uses"`
	Commit string `json:"commit,omitempty" doc:"the commit of the live version, when it was built from git"`
	Deploy *int   `json:"deploy" doc:"the number of the live deploy, if any"`
	State  string `json:"state"`
}

// EnvironmentInfo is one environment.
type EnvironmentInfo struct {
	Project     string               `json:"project"`
	Environment string               `json:"environment"`
	Server      string               `json:"server" doc:"local, or the name of an enrolled server"`
	Services    []EnvironmentService `json:"services"`
}

// EnvironmentsGetOut is the output of environments.get.
type EnvironmentsGetOut struct {
	Project           string            `json:"project" doc:"the production project's name"`
	ProductionMissing bool              `json:"production_missing" doc:"the production project was deleted; its environments are left"`
	Environments      []EnvironmentInfo `json:"environments" doc:"production first, then by name"`
}

func (d *svcDeps) environmentsGet(ctx context.Context, in EnvironmentRefIn) (EnvironmentsGetOut, error) {
	out := EnvironmentsGetOut{Project: in.Project, Environments: []EnvironmentInfo{}}
	var of sql.NullString
	err := d.DB.R.QueryRowContext(ctx, `SELECT environment_of FROM projects WHERE name = ?`, in.Project).Scan(&of)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		left, err := environmentsOf(ctx, d.DB.R, in.Project)
		if err != nil {
			return out, err
		}
		if len(left) == 0 {
			return out, actions.NotFound("no project %s", in.Project)
		}
	case err != nil:
		return out, err
	case of.Valid:
		out.Project = of.String
	}
	rows, err := d.listRows(ctx)
	if err != nil {
		return out, err
	}
	mounts, err := loadAllMounts(ctx, d.DB.R)
	if err != nil {
		return out, err
	}
	out.ProductionMissing = true
	for _, r := range rows { // by project, then service
		production := strings.EqualFold(r.project, out.Project)
		if !production && !strings.EqualFold(r.environmentOf, out.Project) {
			continue
		}
		out.ProductionMissing = out.ProductionMissing && !production
		s := d.outWith(ctx, r, mounts[r.id])
		e := EnvironmentService{Name: r.name, Image: r.imageRef, Deploy: s.ActiveDeploy, State: s.State}
		if live, err := ParseSnapshot(r.activeSnap.String); r.activeSnap.Valid && err == nil {
			e.Image, e.Commit = live.ImageRef, live.Commit
		}
		if n := len(out.Environments); n == 0 || out.Environments[n-1].Project != r.project {
			out.Environments = append(out.Environments, EnvironmentInfo{Project: r.project, Environment: r.environment, Server: s.Server, Services: []EnvironmentService{}})
		}
		last := &out.Environments[len(out.Environments)-1]
		last.Services = append(last.Services, e)
	}
	empty, err := emptyEnvironments(ctx, d.DB.R, out.Project)
	if err != nil {
		return out, err
	}
	for _, e := range empty {
		out.ProductionMissing = out.ProductionMissing && !strings.EqualFold(e.Project, out.Project)
		out.Environments = append(out.Environments, e)
	}
	rank := func(e EnvironmentInfo) string {
		if e.Environment == policy.EnvProduction {
			return ""
		}
		return e.Environment
	}
	slices.SortFunc(out.Environments, func(a, b EnvironmentInfo) int { return cmp.Compare(rank(a), rank(b)) })
	return out, nil
}

// EnvironmentsDiffIn is the input of environments.diff.
type EnvironmentsDiffIn struct {
	From string `json:"from" doc:"a project"`
	To   string `json:"to" doc:"the project it is compared with"`
}

// Validate implements actions.Validator.
func (in EnvironmentsDiffIn) Validate() error {
	if err := policy.ValidateName(in.From); err != nil {
		return fmt.Errorf("from: %w", err)
	}
	if err := policy.ValidateName(in.To); err != nil {
		return fmt.Errorf("to: %w", err)
	}
	return nil
}

// ServiceDifference is what one service that both sides have does not share.
type ServiceDifference struct {
	Name                string   `json:"name"`
	VariablesOnlyInFrom []string `json:"variables_only_in_from"`
	VariablesOnlyInTo   []string `json:"variables_only_in_to"`
	FilesOnlyInFrom     []string `json:"files_only_in_from" doc:"paths of config files"`
	FilesOnlyInTo       []string `json:"files_only_in_to"`
}

// EnvironmentsDiffOut is the output of environments.diff. It holds names only, never a value.
type EnvironmentsDiffOut struct {
	From               string              `json:"from"`
	To                 string              `json:"to"`
	ServicesOnlyInFrom []string            `json:"services_only_in_from"`
	ServicesOnlyInTo   []string            `json:"services_only_in_to"`
	Services           []ServiceDifference `json:"services" doc:"every service that both have"`
}

// serviceNames are the names of one service's variables and files.
type serviceNames struct{ vars, files []string }

// namesOf reads the names of the services of a project from the lists stored beside the sealed
// documents: nothing is decrypted.
func (d *svcDeps) namesOf(ctx context.Context, project string) (map[string]serviceNames, error) {
	var id int64
	if err := d.DB.R.QueryRowContext(ctx, `SELECT id FROM projects WHERE name = ?`, project).Scan(&id); errors.Is(err, sql.ErrNoRows) {
		return nil, actions.NotFound("no project %s", project)
	} else if err != nil {
		return nil, err
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT s.name, ifnull(e.names_json, '[]'), ifnull(f.paths_json, '[]') FROM services s
		LEFT JOIN service_env_versions e ON e.id = s.env_version_id AND e.service_id = s.id
		LEFT JOIN service_file_versions f ON f.id = s.file_version_id AND f.service_id = s.id
		WHERE s.project_id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]serviceNames{}
	for rows.Next() {
		var name, vars, files string
		if err := rows.Scan(&name, &vars, &files); err != nil {
			return nil, err
		}
		var vs []nameFlag
		var fs []struct {
			Path string `json:"path"`
		}
		if json.Unmarshal([]byte(vars), &vs) != nil || json.Unmarshal([]byte(files), &fs) != nil {
			return nil, errors.New("the stored names cannot be read")
		}
		var n serviceNames
		for _, v := range vs {
			n.vars = append(n.vars, v.Name)
		}
		for _, f := range fs {
			n.files = append(n.files, f.Path)
		}
		out[name] = n
	}
	return out, rows.Err()
}

// onlyIn are the names of a that b does not have, sorted.
func onlyIn(a, b []string) []string {
	out := []string{}
	for _, n := range a {
		if !slices.Contains(b, n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

func (d *svcDeps) environmentsDiff(ctx context.Context, in EnvironmentsDiffIn) (EnvironmentsDiffOut, error) {
	out := EnvironmentsDiffOut{From: in.From, To: in.To, ServicesOnlyInFrom: []string{}, ServicesOnlyInTo: []string{}, Services: []ServiceDifference{}}
	from, err := d.namesOf(ctx, in.From)
	if err != nil {
		return out, err
	}
	to, err := d.namesOf(ctx, in.To)
	if err != nil {
		return out, err
	}
	for name, a := range from {
		b, ok := to[name]
		if !ok {
			out.ServicesOnlyInFrom = append(out.ServicesOnlyInFrom, name)
			continue
		}
		out.Services = append(out.Services, ServiceDifference{Name: name,
			VariablesOnlyInFrom: onlyIn(a.vars, b.vars), VariablesOnlyInTo: onlyIn(b.vars, a.vars),
			FilesOnlyInFrom: onlyIn(a.files, b.files), FilesOnlyInTo: onlyIn(b.files, a.files)})
	}
	for name := range to {
		if _, ok := from[name]; !ok {
			out.ServicesOnlyInTo = append(out.ServicesOnlyInTo, name)
		}
	}
	slices.Sort(out.ServicesOnlyInFrom)
	slices.Sort(out.ServicesOnlyInTo)
	slices.SortFunc(out.Services, func(a, b ServiceDifference) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

// EnvironmentDeleteIn is the input of environments.delete.
type EnvironmentDeleteIn struct {
	Project       string   `json:"project" doc:"the environment's project; not a production project"`
	Services      []string `json:"services" doc:"the names of its services that you saw; with one more in the project nothing is deleted"`
	DeleteVolumes bool     `json:"delete_volumes,omitempty" doc:"also delete the services' named volumes and their data (default false: they are kept)"`
	KeepDNS       bool     `json:"keep_dns,omitempty" doc:"keep ServerDock's DNS records of the services' domains at Cloudflare; they stop being ServerDock's (default false: they are deleted)"`
	// Volumes is what the caller was shown, as ServiceDeleteIn.Volumes, each with its service.
	Volumes []string `json:"volumes,omitempty" doc:"needed with delete_volumes: every named volume you saw as <service name>/<volume name> (services.get: volumes and detached_volumes); an empty list when there is none. When it is left out, or a service has others now, nothing is deleted (409 volumes_changed)"`
}

// Validate implements actions.Validator.
func (in EnvironmentDeleteIn) Validate() error {
	if err := policy.ValidateName(in.Project); err != nil {
		return fmt.Errorf("project: %w", err)
	}
	if len(in.Volumes) > maxSeenNames {
		return fmt.Errorf("volumes: at most %d names", maxSeenNames)
	}
	// An empty list says that none was seen; a missing one says nothing.
	if in.Services == nil || len(in.Services) > policy.MaxServices {
		return fmt.Errorf("services: give the project's services, at most %d names", policy.MaxServices)
	}
	for _, s := range in.Services {
		if err := policy.ValidateName(s); err != nil {
			return fmt.Errorf("services: %w", err)
		}
	}
	return nil
}

// EnvironmentDeleteOut is the output of environments.delete: the deletes were queued, not done.
type EnvironmentDeleteOut struct {
	Project string      `json:"project"`
	Queued  []DeleteOut `json:"queued" doc:"the deletes this call queued; a service that is already gone or being deleted is not in it"`
}

func (d *svcDeps) environmentDelete(ctx context.Context, c actions.Call, in EnvironmentDeleteIn) (EnvironmentDeleteOut, error) {
	out := EnvironmentDeleteOut{Project: in.Project, Queued: []DeleteOut{}}
	var environment string
	err := d.DB.R.QueryRowContext(ctx, `SELECT environment FROM projects WHERE name = ?`, in.Project).Scan(&environment)
	if errors.Is(err, sql.ErrNoRows) {
		return out, actions.NotFound("no project %s", in.Project)
	}
	if err != nil {
		return out, err
	}
	if environment == policy.EnvProduction {
		return out, actions.Conflict("%s is production, not an environment of another project: delete its services one by one", in.Project)
	}
	// The databases last.
	rows, err := d.DB.R.QueryContext(ctx, `SELECT s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ?
		ORDER BY EXISTS(SELECT 1 FROM databases x WHERE x.service_id = s.id), s.name`, in.Project)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var names, unseen []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return out, err
		}
		names = append(names, name)
		if !slices.Contains(in.Services, name) {
			unseen = append(unseen, name)
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	if len(unseen) > 0 {
		return out, actions.Conflict("%s also has %s, which you did not see: nothing was deleted. Look again, then delete", in.Project, strings.Join(unseen, ", "))
	}
	// Nothing to queue: the row goes, when it is still an environment with no service.
	if len(names) == 0 {
		return out, d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			var id int64
			err := tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE name = ? AND environment <> ?
				AND NOT EXISTS (SELECT 1 FROM services WHERE project_id = projects.id)`, in.Project, policy.EnvProduction).Scan(&id)
			if errors.Is(err, sql.ErrNoRows) {
				return actions.Conflict("%s changed meanwhile: nothing was deleted. Look again, then delete", in.Project)
			}
			if err != nil {
				return err
			}
			_, err = dropEmpty(ctx, tx, id)
			return err
		})
	}
	// Before the first delete is queued: a mismatch at the second service would leave half an
	// environment deleted. Each enqueue compares again in its own transaction.
	if in.DeleteVolumes {
		if err := d.environmentVolumesAsSeen(ctx, in, names); err != nil {
			return out, err
		}
	}
	isProduction := false
	stillEnvironment := func(ctx context.Context, tx *sql.Tx, service int64) error {
		var production bool
		err := tx.QueryRowContext(ctx, `SELECT p.environment_of IS NULL FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, service).Scan(&production)
		if errors.Is(err, sql.ErrNoRows) {
			return actions.NotFound("the service no longer exists")
		}
		if err == nil && production {
			isProduction = true
			return actions.Conflict("%s is production now, so nothing more of it is deleted", in.Project)
		}
		return err
	}
	out.Queued, err = d.queueDeletes(ctx, c, in, names, stillEnvironment, func() bool { return !isProduction })
	return out, err
}

// queueDeletes queues the delete of each service of in.Project, in the order of names; one that
// is gone or being deleted counts as done. A refusal says what was queued before it, and
// whether asking again would go on.
func (d *svcDeps) queueDeletes(ctx context.Context, c actions.Call, in EnvironmentDeleteIn, names []string, inTx func(context.Context, *sql.Tx, int64) error, again func() bool) ([]DeleteOut, error) {
	queued := []DeleteOut{}
	for _, name := range names {
		ref := in.Project + "/" + name
		one := ServiceDeleteIn{Service: ref, DeleteVolumes: in.DeleteVolumes, KeepDNS: in.KeepDNS}
		if in.DeleteVolumes {
			one.Volumes = in.volumesOf(name)
		}
		q, err := d.queueDelete(ctx, c, one, inTx)
		switch {
		case err == nil:
			queued = append(queued, q)
		case errors.Is(err, jobs.ErrServiceDeleting), errors.Is(err, actions.ErrNotFound):
		case errors.Is(err, ErrServerRevoked) || isRevokedConflict(err):
			return queued, stoppedAfter(actions.Conflict("%s is on a revoked server: remove each of its services with forget (services.delete with forget)", in.Project), queued, false)
		default:
			return queued, stoppedAfter(err, queued, again())
		}
	}
	return queued, nil
}

// volumesOf are the volumes the caller saw of one service: never nil, so that "none" is compared.
func (in EnvironmentDeleteIn) volumesOf(service string) []string {
	names := []string{}
	for _, v := range in.Volumes {
		if name, ok := strings.CutPrefix(v, service+"/"); ok {
			names = append(names, name)
		}
	}
	return names
}

// environmentVolumesAsSeen refuses when a service of the environment has other named volumes
// than the caller was shown.
func (d *svcDeps) environmentVolumesAsSeen(ctx context.Context, in EnvironmentDeleteIn, names []string) error {
	if in.Volumes == nil {
		return actions.ConflictCode(CodeVolumesChanged, "say which volumes you were shown (volumes), or reload the page: nothing was deleted")
	}
	tx, err := d.DB.R.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, name := range names {
		var service int64
		err := tx.QueryRowContext(ctx, `SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, in.Project, name).Scan(&service)
		if errors.Is(err, sql.ErrNoRows) {
			continue // already gone
		}
		if err != nil {
			return err
		}
		if err := volumesAsSeen(ctx, tx, service, in.volumesOf(name)); err != nil {
			return err
		}
	}
	return nil
}

// stoppedAfter adds to an error which deletes were queued before it, so the answer says what
// happens anyway.
func stoppedAfter(err error, queued []DeleteOut, again bool) error {
	if len(queued) == 0 {
		return err
	}
	refs := make([]string, len(queued))
	for i, q := range queued {
		refs[i] = q.Service
	}
	said := "queued for delete: " + strings.Join(refs, ", ") + ". "
	if again {
		said += "Delete again for the rest; "
	}
	said += "it stopped because: "
	var ue *actions.UserError
	var de *actions.DeniedError
	switch {
	case errors.As(err, &ue):
		cp := *ue
		cp.Msg = said + cp.Msg
		return &cp
	case errors.As(err, &de):
		cp := *de
		cp.Reason = said + cp.Reason
		return &cp
	}
	return fmt.Errorf("%s%w", said, err)
}

// emptyEnvironments are the rows of a project that have no service yet: a list built from the
// services would leave them out.
func emptyEnvironments(ctx context.Context, q queryer, project string) ([]EnvironmentInfo, error) {
	var out []EnvironmentInfo
	err := queryEach(ctx, q, `SELECT name, environment, COALESCE(server_name, '') FROM projects p
		WHERE (environment_of = ?1 OR name = ?1) AND NOT EXISTS (SELECT 1 FROM services WHERE project_id = p.id) ORDER BY name`,
		[]any{project}, func(rows *sql.Rows) error {
			e := EnvironmentInfo{Services: []EnvironmentService{}}
			if err := rows.Scan(&e.Project, &e.Environment, &e.Server); err != nil {
				return err
			}
			out = append(out, e)
			return nil
		})
	return out, err
}
