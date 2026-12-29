package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/notify"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Environments (plan 0039, B). An environment is a project row: environment holds its name and
// environment_of the NAME of its production project, which is why production can be deleted and
// made again. There is one level only; that is checked in the write transaction (checkParent).

// EnvironmentCreateIn is the input of environments.create.
type EnvironmentCreateIn struct {
	Project      string   `json:"project" doc:"the production project"`
	Name         string   `json:"name" doc:"the new environment's name, such as staging: 1 to 20 characters"`
	ProjectName  string   `json:"project_name,omitempty" doc:"the name of the new project (default <project>-<name>)"`
	Secrets      string   `json:"secrets,omitempty" doc:"copy: the secret variables and files too; names: leave them out and list them"`
	From         string   `json:"from,omitempty" doc:"the name of the environment to copy (default production)"`
	AcceptShared []string `json:"accept_shared,omitempty" doc:"project variables that hold a database password of the copied project and may be used by the new environment all the same"`
	Empty        bool     `json:"empty,omitempty" doc:"an environment with no services, on production's server: then secrets, from and accept_shared are not given"`
}

func (in EnvironmentCreateIn) opts() EnvironmentOpts {
	o := EnvironmentOpts{Of: in.Project, Name: in.Name, Project: in.ProjectName, Secrets: in.Secrets, From: in.From, AcceptShared: in.AcceptShared}
	if o.Project == "" {
		o.Project = in.Project + "-" + in.Name
	}
	return o
}

// Validate implements actions.Validator.
func (in EnvironmentCreateIn) Validate() error {
	if err := policy.ValidateName(in.Project); err != nil {
		return fmt.Errorf("project: %w", err)
	}
	if err := newEnvironmentName(in.Name); err != nil {
		return fmt.Errorf("name: %w", err)
	}
	o := in.opts()
	if err := policy.ValidateName(o.Project); err != nil {
		if in.ProjectName == "" {
			return fmt.Errorf("%s is not a valid project name (%w): give project_name", o.Project, err)
		}
		return fmt.Errorf("project_name: %w", err)
	}
	if in.From != "" {
		if err := policy.ValidateEnvironmentName(in.From); err != nil {
			return fmt.Errorf("from: %w", err)
		}
	}
	if in.Empty {
		if in.Secrets != "" || in.From != "" || len(in.AcceptShared) > 0 {
			return errors.New("an empty environment copies nothing: leave out secrets, from and accept_shared")
		}
		return nil
	}
	if in.Secrets != CloneCopySecrets && in.Secrets != CloneSecretNames {
		return errors.New("secrets must be copy or names")
	}
	return nil
}

// newEnvironmentName refuses the names that mean something else: production is the project
// itself, preview and pr-<number> are kept for previews.
func newEnvironmentName(s string) error {
	n, pr := strings.CutPrefix(s, "pr-")
	if s == policy.EnvProduction || s == "preview" || pr && n != "" && strings.Trim(n, "0123456789") == "" {
		return fmt.Errorf("%s is a reserved name", s)
	}
	return policy.ValidateEnvironmentName(s)
}

// EnvironmentCreateOut is the output of environments.create.
type EnvironmentCreateOut struct {
	Project       string      `json:"project" doc:"the new project"`
	Environment   string      `json:"environment"`
	EnvironmentOf string      `json:"environment_of"`
	Services      []string    `json:"services" doc:"the new services, as <project>/<service>; none is deployed"`
	Notes         []CloneNote `json:"notes" doc:"what was not copied or was changed, and which alert channels cover the new project"`
}

// EnvironmentOpts says which environment createEnvironment makes.
type EnvironmentOpts struct {
	Of      string // the production project
	Name    string // the environment's name
	Project string // the new project
	Secrets string // CloneCopySecrets or CloneSecretNames
	From    string // the environment to copy; empty: production
	// AcceptShared names project variables that may hold a source database's password.
	AcceptShared []string
}

// createEnvironment copies an environment of o.Of to the new project o.Project and makes it
// environment o.Name, in the caller's transaction. The caller has checked o.Name and the
// server's agent.
func (d *svcDeps) createEnvironment(ctx context.Context, tx *sql.Tx, c actions.Call, o EnvironmentOpts) (CloneOut, error) {
	if err := checkParent(ctx, tx, o.Of, o.Name, o.Project); err != nil {
		return CloneOut{}, err
	}
	from, err := environmentProject(ctx, tx, o.Of, o.From)
	if err != nil {
		return CloneOut{}, err
	}
	out, err := d.cloneProject(ctx, tx, c, CloneIn{From: from, To: o.Project, Secrets: o.Secrets, environment: true, acceptShared: o.AcceptShared})
	if err != nil {
		return out, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE projects SET environment = ?, environment_of = (SELECT name FROM projects WHERE name = ?) WHERE name = ?`, o.Name, o.Of, o.Project); err != nil {
		return out, err
	}
	return out, coverEnvironment(ctx, tx, o, &out)
}

// environmentCreateEmpty writes the environment's row with production's server, which a
// project keeps for good, and gives it production's alert channels.
func (d *svcDeps) environmentCreateEmpty(ctx context.Context, o EnvironmentOpts) (EnvironmentCreateOut, error) {
	server, err := serverOfProject(ctx, d.DB.R, o.Of)
	if err != nil {
		return EnvironmentCreateOut{}, err
	}
	if err := d.environmentGate(ctx, server); err != nil {
		return EnvironmentCreateOut{}, err
	}
	var out CloneOut
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		out = CloneOut{Services: []string{}, Notes: []CloneNote{}}
		if err := checkParent(ctx, tx, o.Of, o.Name, o.Project); err != nil {
			return err
		}
		var taken bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE name = ?)`, o.Project).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return actions.Conflict("there is already a project %s", o.Project)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO projects(name, created_at, server_name, environment, environment_of)
			SELECT ?, ?, server_name, ?, name FROM projects WHERE name = ?`, o.Project, d.stamp(), o.Name, o.Of); err != nil {
			return err
		}
		return coverEnvironment(ctx, tx, o, &out)
	})
	if err != nil {
		return EnvironmentCreateOut{}, err
	}
	return EnvironmentCreateOut{Project: o.Project, Environment: o.Name, EnvironmentOf: o.Of, Services: out.Services, Notes: out.Notes}, nil
}

// coverEnvironment gives a new environment the alert channels of its production.
func coverEnvironment(ctx context.Context, tx *sql.Tx, o EnvironmentOpts, out *CloneOut) error {
	var production, added int64
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT id FROM projects WHERE name = ?), (SELECT id FROM projects WHERE name = ?)`, o.Of, o.Project).Scan(&production, &added); err != nil {
		return err
	}
	covered, off, full, err := notify.AlsoCover(ctx, tx, production, added)
	if err != nil {
		return err
	}
	for _, name := range covered {
		out.Notes = append(out.Notes, CloneNote{Service: o.Project, Text: "alert channel " + name + " also gets this environment's alerts"})
	}
	for _, name := range off {
		out.Notes = append(out.Notes, CloneNote{Service: o.Project, Text: "alert channel " + name + " is switched off: it lists this environment, but sends nothing"})
	}
	for _, name := range full {
		out.Notes = append(out.Notes, CloneNote{Service: o.Project, Text: "alert channel " + name + " is full and does not get this environment's alerts"})
	}
	if len(covered) == 0 {
		return noteNoAlerts(ctx, tx, out)
	}
	return nil
}

// CreateEnvironment is what previews use of createEnvironment (plan 0045): the same copy, in
// the caller's write transaction.
type CreateEnvironment func(ctx context.Context, tx *sql.Tx, c actions.Call, o EnvironmentOpts) (CloneOut, error)

// environmentProject is the project that is environment name of production project of.
func environmentProject(ctx context.Context, q rowQuerier, of, name string) (string, error) {
	if name == "" || name == policy.EnvProduction {
		return of, nil
	}
	var project string
	err := q.QueryRowContext(ctx, `SELECT name FROM projects WHERE environment_of = ? AND environment = ?`, of, name).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		return "", actions.NotFound("%s has no %s environment", of, name)
	}
	return project, err
}

// environmentsOf are the projects that name of as their production, whether it exists or not.
func environmentsOf(ctx context.Context, q queryer, of string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM projects WHERE environment_of = ? ORDER BY environment`, of)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// checkParent refuses, inside the write transaction, to make project the environment name of of
// when that would be anything but one level below an existing production project.
func checkParent(ctx context.Context, tx *sql.Tx, of, name, project string) error {
	if strings.EqualFold(of, project) {
		return actions.Conflict("%s cannot be an environment of itself", project)
	}
	var parent string
	err := tx.QueryRowContext(ctx, `SELECT ifnull(environment_of, '') FROM projects WHERE name = ?`, of).Scan(&parent)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		left, err := environmentsOf(ctx, tx, of)
		if err != nil {
			return err
		}
		if len(left) == 0 {
			return actions.NotFound("no project %s", of)
		}
		return actions.Conflict("no project %s: its production was deleted and %s is left. To go on, create the project again, or copy %s to the name %s (projects.clone); either way it is production again",
			of, strings.Join(left, ", "), left[0], of)
	case err != nil:
		return err
	case parent != "":
		return actions.Conflict("%s is itself an environment (of %s): name %s instead", of, parent, parent)
	}
	var other string
	err = tx.QueryRowContext(ctx, `SELECT name FROM projects WHERE environment_of = ? AND environment = ? AND name <> ?`, of, name, project).Scan(&other)
	if err == nil {
		return actions.Conflict("%s already has a %s environment: %s", of, name, other)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	below, err := environmentsOf(ctx, tx, project)
	if err != nil {
		return err
	}
	if len(below) > 0 {
		return actions.Conflict("%s has environments (%s), so it cannot be an environment itself", project, strings.Join(below, ", "))
	}
	return nil
}

// environmentGate refuses an environment other than production on a server whose agent would
// refuse its containers. server "" is this server.
func (d *svcDeps) environmentGate(ctx context.Context, server string) error {
	if server == "" {
		return nil
	}
	if d.Gate == nil {
		return actions.Conflict("environments on %s are not available here", agent.CleanText(server, 64))
	}
	if err := d.Gate.Check(ctx, RemoteServer(server), agent.CapDeploy, agent.CapEnvironments); err != nil {
		if errors.Is(err, ErrAgentTooOld) {
			return errServerAgentOld(server)
		}
		return gateConflict(err)
	}
	return nil
}

func errServerAgentOld(server string) error {
	return actions.ConflictCode("server_agent_old", "the agent on %s is older than this feature: upgrade it on the Servers page, then try again", agent.CleanText(server, 64))
}

// serverOfProject is the server of a project ("" for this one, or when there is no such project:
// the transaction says so).
func serverOfProject(ctx context.Context, q rowQuerier, name string) (string, error) {
	var server sql.NullString
	err := q.QueryRowContext(ctx, `SELECT server_name FROM projects WHERE name = ?`, name).Scan(&server)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return server.String, err
}

func (d *svcDeps) environmentCreate(ctx context.Context, c actions.Call, in EnvironmentCreateIn) (EnvironmentCreateOut, error) {
	o := in.opts()
	if in.Empty {
		return d.environmentCreateEmpty(ctx, o)
	}
	if d.Box == nil {
		return EnvironmentCreateOut{}, errEnvUnreadable()
	}
	// The server of the copy is the server of what is copied. A missing one is for the
	// transaction to say.
	source, err := environmentProject(ctx, d.DB.R, o.Of, o.From)
	if errors.Is(err, actions.ErrNotFound) {
		err = nil
	}
	if err != nil {
		return EnvironmentCreateOut{}, err
	}
	server, err := serverOfProject(ctx, d.DB.R, source)
	if err != nil {
		return EnvironmentCreateOut{}, err
	}
	if err := d.environmentGate(ctx, server); err != nil {
		return EnvironmentCreateOut{}, err
	}
	var out CloneOut
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		out, err = d.createEnvironment(ctx, tx, c, o)
		return err
	})
	if err != nil {
		return EnvironmentCreateOut{}, err
	}
	return EnvironmentCreateOut{Project: o.Project, Environment: o.Name, EnvironmentOf: o.Of, Services: out.Services, Notes: out.Notes}, nil
}

// EnvironmentSetIn is the input of environments.set.
type EnvironmentSetIn struct {
	Project string `json:"project" doc:"the project to change"`
	Of      string `json:"of" doc:"the production project it becomes an environment of; empty: it stands alone again"`
	Name    string `json:"name" doc:"the environment's name; empty when of is empty"`
}

// Validate implements actions.Validator.
func (in EnvironmentSetIn) Validate() error {
	if err := policy.ValidateName(in.Project); err != nil {
		return fmt.Errorf("project: %w", err)
	}
	if in.Of == "" {
		if in.Name != "" {
			return errors.New("name is only given together with of")
		}
		return nil
	}
	if err := policy.ValidateName(in.Of); err != nil {
		return fmt.Errorf("of: %w", err)
	}
	if err := newEnvironmentName(in.Name); err != nil {
		return fmt.Errorf("name: %w", err)
	}
	return nil
}

// EnvironmentSetOut is the output of environments.set.
type EnvironmentSetOut struct {
	Project       string   `json:"project"`
	Environment   string   `json:"environment"`
	EnvironmentOf string   `json:"environment_of"`
	Services      []string `json:"services" doc:"the services of the project, as <project>/<service>: redeploy them to apply the new SD_ENV"`
	Notice        string   `json:"notice"`
}

func (d *svcDeps) environmentSet(ctx context.Context, c actions.Call, in EnvironmentSetIn) (EnvironmentSetOut, error) {
	out := EnvironmentSetOut{Project: in.Project, Environment: policy.EnvProduction, EnvironmentOf: in.Of, Services: []string{}}
	var server string
	if in.Of != "" {
		out.Environment = in.Name
		var err error
		if server, err = serverOfProject(ctx, d.DB.R, in.Project); err != nil {
			return EnvironmentSetOut{}, err
		}
		// Detaching needs no agent: every one accepts production.
		if err := d.environmentGate(ctx, server); err != nil {
			return EnvironmentSetOut{}, err
		}
	}
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var id int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE name = ?`, in.Project).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return actions.NotFound("no project %s", in.Project)
		}
		if err != nil {
			return err
		}
		if in.Of != "" {
			if err := checkParent(ctx, tx, in.Of, in.Name, in.Project); err != nil {
				return err
			}
			var own bool
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT names_json <> '[]' FROM shared_env_versions WHERE project_id = ? AND scope = 'project' ORDER BY id DESC LIMIT 1), 0)`, id).Scan(&own); err != nil {
				return err
			}
			if own {
				return actions.Conflict("%s has project variables of its own: remove them before it becomes an environment", in.Project)
			}
		}
		// Attaching gives the references of this project another production's values (plan
		// 0051): that is adding a reference, which only a signed-in administrator does.
		var parent string
		if err := tx.QueryRowContext(ctx, `SELECT ifnull(environment_of, '') FROM projects WHERE id = ?`, id).Scan(&parent); err != nil {
			return err
		}
		if in.Of != "" && in.Of != parent && !signedInAdmin(c.Actor) {
			refs, unread, err := d.projectReferences(ctx, tx, id)
			if err != nil {
				return err
			}
			if len(refs) > 0 || unread {
				return &actions.DeniedError{Reason: "its apps refer to project variables, which would then come from " + in.Of + ": this needs a signed-in administrator"}
			}
		}
		var lost []string
		if in.Of == "" {
			// Detached, it has no production to take project variables from.
			if lost, err = d.usesProjectVariables(ctx, tx, id); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE projects SET environment = ?, environment_of = (SELECT name FROM projects WHERE name = ?) WHERE id = ?`, out.Environment, in.Of, id); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE p.id = ? ORDER BY s.name`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		out.Services = []string{}
		for rows.Next() {
			var ref string
			if err := rows.Scan(&ref); err != nil {
				return err
			}
			out.Services = append(out.Services, ref)
		}
		// Also when nothing changed: a client that lost the first answer asks again, and the apps
		// may still run with the old value.
		if len(out.Services) > 0 {
			out.Notice = "SD_ENV is now " + out.Environment + ". A scheduled job or one-off command sees it at its next run, an app at its next deploy: redeploy the apps so both agree."
		}
		if len(lost) > 0 {
			out.Notice = strings.TrimSpace(out.Notice + " These services refer to project variables that will be missing now, so their next deploy fails until you change them: " + strings.Join(lost, ", ") + ".")
		}
		return rows.Err()
	})
	if err != nil {
		return EnvironmentSetOut{}, err
	}
	slices.Sort(out.Services)
	return out, nil
}

func registerEnvironmentActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[EnvironmentRefIn, EnvironmentsGetOut]{
		Name: "environments.get", Summary: "The services of a project's environments side by side: image, commit, live deploy, state and server.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in EnvironmentRefIn) (EnvironmentsGetOut, error) {
			return d.environmentsGet(ctx, in)
		},
	})
	actions.Register(r, actions.Def[EnvironmentsDiffIn, EnvironmentsDiffOut]{
		Name: "environments.diff", Summary: "The names of variables, the paths of config files and the services that only one of two projects has. No value is compared or returned.",
		Risk: actions.RiskRead, Scope: actions.ScopeWrite,
		Execute: func(ctx context.Context, _ actions.Call, in EnvironmentsDiffIn) (EnvironmentsDiffOut, error) {
			return d.environmentsDiff(ctx, in)
		},
	})
	actions.Register(r, actions.Def[EnvironmentDeleteIn, EnvironmentDeleteOut]{
		Name: "environments.delete", Summary: "Delete an environment: every one of its services as services.delete does it, the databases last. Production is refused. Needs a signed-in session and the project's name as Confirm; API tokens are always denied.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, Target: func(in EnvironmentDeleteIn) string { return in.Project },
		Execute: func(ctx context.Context, c actions.Call, in EnvironmentDeleteIn) (EnvironmentDeleteOut, error) {
			return d.environmentDelete(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[EnvironmentCreateIn, EnvironmentCreateOut]{
		Name: "environments.create", Summary: "Add an environment, such as staging, to a project: a new project with the same services, variables, files and empty volumes and databases. Nothing is deployed; domains, public ports, bind mounts, data and histories are not copied, databases get new passwords. Needs a signed-in session; API tokens cannot run it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in EnvironmentCreateIn) string { return in.opts().Project },
		Execute: func(ctx context.Context, c actions.Call, in EnvironmentCreateIn) (EnvironmentCreateOut, error) {
			return d.environmentCreate(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[EnvironmentSetIn, EnvironmentSetOut]{
		Name: "environments.set", Summary: "Make an existing project an environment of another one, or (with an empty of) let it stand alone again. Its apps see the new SD_ENV at their next deploy.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in EnvironmentSetIn) string { return in.Project },
		Execute: func(ctx context.Context, c actions.Call, in EnvironmentSetIn) (EnvironmentSetOut, error) {
			return d.environmentSet(ctx, c, in)
		},
	})
}
