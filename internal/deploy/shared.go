package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// Shared variables (plan 0051 D5): sealed, immutable versions per project row and scope. A
// version is known by its id only, never by its owner and a number: after a name swap numbers
// would collide. The current set of a (project, scope) is its highest id. 'project' scope is
// on the production project's row and is seen by it and its environments; 'environment' scope
// by one row. Every shared value is a secret.

// keepSharedVersions is how many versions of a scope are kept beside those a deploy names.
const keepSharedVersions = 20

func sharedAAD(id int64, scope string) string {
	return "shared_env_versions/" + strconv.FormatInt(id, 10) + "/" + scope
}

// sharedSet is one version; the zero value is "nothing".
type sharedSet struct {
	ID  int64
	Doc envDoc
}

func openShared(box *secretbox.Box, id int64, scope string, ct []byte) (envDoc, error) {
	if box == nil {
		return envDoc{}, errEnvUnreadable()
	}
	pt, err := box.Open(sharedAAD(id, scope), ct)
	if err != nil {
		return envDoc{}, errEnvUnreadable()
	}
	var doc envDoc
	if json.Unmarshal(pt, &doc) != nil || doc.V != 1 {
		return envDoc{}, errEnvUnreadable()
	}
	return doc, nil
}

// currentShared is the newest version of one scope of one project row.
func currentShared(ctx context.Context, q rowQuerier, box *secretbox.Box, project int64, scope string) (sharedSet, error) {
	var s sharedSet
	var ct []byte
	err := q.QueryRowContext(ctx, `SELECT id, ciphertext FROM shared_env_versions WHERE project_id = ? AND scope = ? ORDER BY id DESC LIMIT 1`, project, scope).Scan(&s.ID, &ct)
	if errors.Is(err, sql.ErrNoRows) {
		return sharedSet{}, nil
	}
	if err != nil {
		return sharedSet{}, err
	}
	s.Doc, err = openShared(box, s.ID, scope, ct)
	return s, err
}

// insertShared writes one version. The id is taken first, inside the write transaction,
// because the AAD holds it and the row is written once.
func insertShared(ctx context.Context, tx *sql.Tx, box *secretbox.Box, project int64, scope string, vars []envDocVar, actor actions.Actor, stamp string) (int64, error) {
	return insertSharedAs(ctx, tx, box, project, scope, vars, string(actor.Kind()), actor.ID(), stamp)
}

func insertSharedAs(ctx context.Context, tx *sql.Tx, box *secretbox.Box, project int64, scope string, vars []envDocVar, actorKind, actorID, stamp string) (int64, error) {
	var id int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name = 'shared_env_versions'), 0) + 1`).Scan(&id); err != nil {
		return 0, err
	}
	pt, err := json.Marshal(envDoc{V: 1, Vars: vars})
	if err != nil {
		return 0, err
	}
	ct, err := box.Seal(sharedAAD(id, scope), pt)
	if err != nil {
		return 0, errEnvUnreadable()
	}
	names := make([]string, len(vars))
	for i, v := range vars {
		names[i] = v.Name
	}
	namesJSON, err := json.Marshal(names)
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO shared_env_versions(id, project_id, scope, ciphertext, names_json, actor_kind, actor_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, project, scope, ct, string(namesJSON), actorKind, actorID, stamp)
	return id, err
}

// pruneShared keeps the newest versions of a scope and every version any deploy's snapshot
// names, of any project: a rollback and a redeploy open them by id.
func pruneShared(ctx context.Context, tx *sql.Tx, project int64, scope string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM shared_env_versions
		WHERE project_id = ?1 AND scope = ?2
		AND id NOT IN (SELECT id FROM shared_env_versions WHERE project_id = ?1 AND scope = ?2 ORDER BY id DESC LIMIT ?3)
		AND id NOT IN (
			SELECT CAST(json_extract(snapshot_json, '$.shared_project_id') AS INTEGER) FROM deploys WHERE json_valid(snapshot_json) AND json_extract(snapshot_json, '$.shared_project_id') IS NOT NULL
			UNION
			SELECT CAST(json_extract(snapshot_json, '$.shared_environment_id') AS INTEGER) FROM deploys WHERE json_valid(snapshot_json) AND json_extract(snapshot_json, '$.shared_environment_id') IS NOT NULL)`,
		project, scope, keepSharedVersions)
	return err
}

// sharedRows are the project rows a project's variables live on.
type sharedRows struct {
	id         int64 // this project (an environment is a project row)
	production int64 // the row that holds project scope
	preview    bool
}

func (r sharedRows) owner(scope string) int64 {
	if scope == policy.ScopeProject {
		return r.production
	}
	return r.id
}

func loadSharedRows(ctx context.Context, q rowQuerier, where string, arg any) (sharedRows, error) {
	var r sharedRows
	var production sql.NullInt64
	var of sql.NullString
	err := q.QueryRowContext(ctx, `SELECT p.id, p.environment_of, b.id, EXISTS (SELECT 1 FROM previews WHERE project_id = p.id)
		FROM projects p LEFT JOIN projects b ON b.name = p.environment_of WHERE p.`+where+` = ?`, arg).Scan(&r.id, &of, &production, &r.preview)
	if err != nil {
		return sharedRows{}, err
	}
	switch {
	case !of.Valid:
		r.production = r.id
	case production.Valid:
		r.production = production.Int64
	default:
		r.production = 0 // the production project was deleted: it has no project variables
	}
	return r, nil
}

// ---- actions ----

// VariablesIn names a project (or one of its environments).
type VariablesIn struct {
	Project string `json:"project" doc:"the project's name"`
}

// Validate implements actions.Validator.
func (in VariablesIn) Validate() error { return policy.ValidateName(in.Project) }

// SharedVariable is one shared variable without its value.
type SharedVariable struct {
	Name   string   `json:"name"`
	UsedBy []string `json:"used_by" doc:"the services whose variables refer to it, as <project>/<service>"`
}

// SharedScope is one of the two sets.
type SharedScope struct {
	Scope     string           `json:"scope" doc:"project or environment"`
	Version   int64            `json:"version" doc:"give it back as base_version; 0 when there is none"`
	Variables []SharedVariable `json:"variables"`
}

// StaleService is a service whose live version runs older shared values.
type StaleService struct {
	Service    string `json:"service" doc:"<project>/<service>"`
	BuildAgain bool   `json:"build_again,omitempty" doc:"one of the values went into the build as a secret: build it again, a deploy keeps the old one"`
}

// VariablesOut is the output of projects.variables. It holds no value.
type VariablesOut struct {
	Project string         `json:"project"`
	Scopes  []SharedScope  `json:"scopes"`
	Stale   []StaleService `json:"stale" doc:"the services that see these sets and need a deploy to get the current values"`
}

// SharedVarIn is one variable to add or change.
type SharedVarIn struct {
	Name  string `json:"name"`
	Value string `json:"value" sd:"secret"`
}

// VariablesSetIn is the input of projects.variables_set.
type VariablesSetIn struct {
	Project     string        `json:"project" doc:"the project's name"`
	Scope       string        `json:"scope" doc:"project: seen by the project and its environments; environment: by this one only"`
	BaseVersion int64         `json:"base_version" doc:"the version projects.variables returned; a different current one is refused with 409"`
	Set         []SharedVarIn `json:"set,omitempty" doc:"variables to add or change"`
	Remove      []string      `json:"remove,omitempty" doc:"names to delete"`
}

func validScope(scope string) error {
	if scope != policy.ScopeProject && scope != policy.ScopeEnvironment {
		return errors.New("scope is project or environment")
	}
	return nil
}

// Validate implements actions.Validator. It never echoes a value.
func (in VariablesSetIn) Validate() error {
	if err := policy.ValidateName(in.Project); err != nil {
		return err
	}
	if err := validScope(in.Scope); err != nil {
		return err
	}
	if in.BaseVersion < 0 {
		return errors.New("base_version must be 0 or more")
	}
	if len(in.Set) == 0 && len(in.Remove) == 0 {
		return errors.New("nothing to set or remove")
	}
	if len(in.Set) > policy.MaxEnvVars || len(in.Remove) > policy.MaxEnvVars {
		return fmt.Errorf("at most %d variables", policy.MaxEnvVars)
	}
	seen := map[string]bool{}
	for _, v := range in.Set {
		if err := policy.ValidateEnvName(v.Name); err != nil {
			return err
		}
		if seen[v.Name] {
			return fmt.Errorf("variable %q is given twice", shownName(v.Name))
		}
		seen[v.Name] = true
		// One pass of expansion: a shared value refers to nothing, so there are no cycles.
		if policy.HasEnvRefSyntax(v.Value) {
			return fmt.Errorf("variable %q: a shared value cannot refer to another shared variable", shownName(v.Name))
		}
	}
	for _, n := range in.Remove {
		if err := policy.ValidateEnvName(n); err != nil {
			return err
		}
		if seen[n] {
			return fmt.Errorf("variable %q is set and removed", shownName(n))
		}
	}
	return nil
}

// VariablesSetOut is the output of projects.variables_set.
type VariablesSetOut struct {
	Project string `json:"project"`
	Scope   string `json:"scope"`
	Version int64  `json:"version"`
	Notice  string `json:"notice"`
}

// VariablesRevealIn is the input of projects.variables_reveal.
type VariablesRevealIn struct {
	Project string `json:"project" doc:"the project's name"`
	Scope   string `json:"scope" doc:"project or environment"`
	Code    string `json:"code" sd:"secret" doc:"a one-time code from the authenticator, used up by this reveal"`
}

// Validate implements actions.Validator.
func (in VariablesRevealIn) Validate() error {
	if err := policy.ValidateName(in.Project); err != nil {
		return err
	}
	if err := validScope(in.Scope); err != nil {
		return err
	}
	if len(in.Code) != 6 || strings.Trim(in.Code, "0123456789") != "" {
		return errors.New("code is the 6 digits of the authenticator")
	}
	return nil
}

// VariablesRevealOut is the output of projects.variables_reveal: the values of one scope.
type VariablesRevealOut struct {
	Project string        `json:"project"`
	Scope   string        `json:"scope"`
	Version int64         `json:"version"`
	Vars    []SharedVarIn `json:"variables"`
}

func registerSharedActions(r *actions.Registry, e *envActions) {
	actions.Register(r, actions.Def[VariablesIn, VariablesOut]{
		Name: "projects.variables", Summary: "The shared variables of a project and of this environment: names and which services use them. No value is returned.",
		Risk: actions.RiskRead, Scope: actions.ScopeWrite,
		Execute: func(ctx context.Context, _ actions.Call, in VariablesIn) (VariablesOut, error) {
			return e.variables(ctx, in)
		},
	})
	actions.Register(r, actions.Def[VariablesSetIn, VariablesSetOut]{
		Name: "projects.variables_set", Summary: "Add, change or delete shared variables. Services use them at their next deploy. Needs a signed-in session; API tokens cannot run it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in VariablesSetIn) string { return in.Project },
		Execute: func(ctx context.Context, c actions.Call, in VariablesSetIn) (VariablesSetOut, error) {
			return e.variablesSet(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[VariablesRevealIn, VariablesRevealOut]{
		Name: "projects.variables_reveal", Summary: "Show the values of one set of shared variables. Needs a signed-in session and a one-time code; API tokens and MCP cannot run it.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, AuditRead: true, OwnCode: true,
		Target: func(in VariablesRevealIn) string { return in.Project + "#" + in.Scope },
		Execute: func(ctx context.Context, c actions.Call, in VariablesRevealIn) (VariablesRevealOut, error) {
			return e.variablesReveal(ctx, c, in)
		},
	})
}

// sharedProject is the rows of a project by name, refused for a preview.
func sharedProject(ctx context.Context, q rowQuerier, name string) (sharedRows, error) {
	rows, err := loadSharedRows(ctx, q, "name", name)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return rows, actions.NotFound("no project %s", name)
	case err != nil:
		return rows, err
	case rows.preview:
		return rows, actions.Conflict("a preview has no shared variables; set the value in the preview variables")
	}
	return rows, nil
}

func (e *envActions) variables(ctx context.Context, in VariablesIn) (VariablesOut, error) {
	out := VariablesOut{Project: in.Project, Scopes: []SharedScope{}, Stale: []StaleService{}}
	rows, err := sharedProject(ctx, e.DB.R, in.Project)
	if err != nil {
		return VariablesOut{}, e.fail(err, "variables")
	}
	for _, scope := range []string{policy.ScopeProject, policy.ScopeEnvironment} {
		set := SharedScope{Scope: scope, Variables: []SharedVariable{}}
		var names string
		err := e.DB.R.QueryRowContext(ctx, `SELECT id, names_json FROM shared_env_versions WHERE project_id = ? AND scope = ? ORDER BY id DESC LIMIT 1`, rows.owner(scope), scope).Scan(&set.Version, &names)
		if errors.Is(err, sql.ErrNoRows) {
			out.Scopes = append(out.Scopes, set)
			continue
		}
		if err != nil {
			return VariablesOut{}, e.fail(err, "variables")
		}
		var list []string
		if err := json.Unmarshal([]byte(names), &list); err != nil {
			return VariablesOut{}, e.fail(err, "variables")
		}
		used, err := e.usedBy(ctx, rows, scope)
		if err != nil {
			return VariablesOut{}, e.fail(err, "variables")
		}
		slices.Sort(list)
		for _, n := range list {
			set.Variables = append(set.Variables, SharedVariable{Name: n, UsedBy: append([]string{}, used[n]...)})
		}
		out.Scopes = append(out.Scopes, set)
	}
	if out.Stale, err = e.stale(ctx, rows); err != nil {
		return VariablesOut{}, e.fail(err, "variables")
	}
	return out, nil
}

// stale lists the services of this project and of the environments that share its project
// variables whose live version runs older values.
func (e *envActions) stale(ctx context.Context, rows sharedRows) ([]StaleService, error) {
	type live struct {
		ref    string
		id     int64
		active sql.NullString
	}
	var list []live
	err := queryEach(ctx, e.DB.R, `SELECT p.name || '/' || s.name, s.id, d.snapshot_json FROM services s
		JOIN projects p ON p.id = s.project_id JOIN deploys d ON d.id = s.active_deploy_id
		WHERE p.id IN (?1, ?2) OR p.environment_of = (SELECT name FROM projects WHERE id = ?2) ORDER BY 1`,
		[]any{rows.id, rows.production}, func(found *sql.Rows) error {
			var l live
			if err := found.Scan(&l.ref, &l.id, &l.active); err != nil {
				return err
			}
			list = append(list, l)
			return nil
		})
	out := []StaleService{}
	for _, l := range list {
		if pending, build := sharedPending(ctx, e.DB.R, e.Box, l.id, l.active); pending {
			out = append(out, StaleService{Service: l.ref, BuildAgain: build})
		}
	}
	return out, err
}

// usedBy scans the current variables of the services that see a scope for marked references.
// Only names leave.
func (e *envActions) usedBy(ctx context.Context, rows sharedRows, scope string) (map[string][]string, error) {
	where, arg := `p.id = ?`, rows.id
	if scope == policy.ScopeProject {
		where, arg = `(p.id = ?1 OR p.environment_of = (SELECT name FROM projects WHERE id = ?1))`, rows.production
	}
	found, err := e.DB.R.QueryContext(ctx, `SELECT p.name || '/' || s.name, s.id, v.version, v.ciphertext
		FROM services s JOIN projects p ON p.id = s.project_id JOIN service_env_versions v ON v.id = s.env_version_id
		WHERE `+where+` ORDER BY 1`, arg)
	if err != nil {
		return nil, err
	}
	defer found.Close()
	out := map[string][]string{}
	for found.Next() {
		var ref string
		var id int64
		var version int
		var ct []byte
		if err := found.Scan(&ref, &id, &version, &ct); err != nil {
			return nil, err
		}
		doc, err := decodeEnvVersion(e.Box, id, version, ct)
		if err != nil {
			continue // projects.links says which cannot be read
		}
		for _, v := range doc.Vars {
			if !v.Ref {
				continue
			}
			for _, part := range policy.ParseEnvRefs(v.Value) {
				if part.Scope == scope && !slices.Contains(out[part.Name], ref) {
					out[part.Name] = append(out[part.Name], ref)
				}
			}
		}
	}
	return out, found.Err()
}

func (e *envActions) variablesSet(ctx context.Context, c actions.Call, in VariablesSetIn) (VariablesSetOut, error) {
	if e.Box == nil {
		return VariablesSetOut{}, errEnvUnreadable()
	}
	out := VariablesSetOut{Project: in.Project, Scope: in.Scope}
	err := e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		rows, err := sharedProject(ctx, tx, in.Project)
		if err != nil {
			return err
		}
		owner := rows.owner(in.Scope)
		if owner == 0 {
			return actions.Conflict("the production project was deleted, so there are no project variables")
		}
		cur, err := currentShared(ctx, tx, e.Box, owner, in.Scope)
		if err != nil {
			return err
		}
		if cur.ID != in.BaseVersion {
			return actions.Conflict("the variables were changed since you opened them; reload")
		}
		next := slices.Clone(cur.Doc.Vars)
		for _, name := range in.Remove {
			next = slices.DeleteFunc(next, func(v envDocVar) bool { return v.Name == name })
		}
		for _, v := range in.Set {
			i := slices.IndexFunc(next, func(o envDocVar) bool { return o.Name == v.Name })
			if i < 0 {
				next = append(next, envDocVar{Name: v.Name, Value: v.Value, Secret: true})
				continue
			}
			next[i].Value = v.Value
		}
		pv := make([]policy.EnvVar, len(next))
		for i, v := range next {
			// Secret false: a short value is allowed here; it is not hidden in logs, and the page says so.
			pv[i] = policy.EnvVar{Name: v.Name, Value: v.Value}
		}
		if err := policy.ValidateEnvSet(pv); err != nil {
			return actions.InvalidInput("%v", err)
		}
		if sameVars(cur.Doc.Vars, next) {
			out.Version, out.Notice = cur.ID, "No changes."
			return nil
		}
		out.Version, err = insertShared(ctx, tx, e.Box, owner, in.Scope, next, c.Actor, e.Now().UTC().Format(timeLayout))
		if err != nil {
			return err
		}
		out.Notice = "Saved. Services use it at their next deploy."
		return pruneShared(ctx, tx, owner, in.Scope)
	})
	if err != nil {
		return VariablesSetOut{}, e.fail(err, "variables_set")
	}
	return out, nil
}

func (e *envActions) variablesReveal(ctx context.Context, c actions.Call, in VariablesRevealIn) (VariablesRevealOut, error) {
	out := VariablesRevealOut{Project: in.Project, Scope: in.Scope, Vars: []SharedVarIn{}}
	rows, err := sharedProject(ctx, e.DB.R, in.Project)
	if err != nil {
		return VariablesRevealOut{}, e.fail(err, "variables_reveal")
	}
	if e.Codes == nil {
		return VariablesRevealOut{}, actions.Unavailable("codes cannot be checked")
	}
	if err := e.Codes.UseCode(ctx, c.Actor.SessionID(), in.Code); err != nil {
		return VariablesRevealOut{}, err
	}
	set, err := currentShared(ctx, e.DB.R, e.Box, rows.owner(in.Scope), in.Scope)
	if err != nil {
		return VariablesRevealOut{}, e.fail(err, "variables_reveal")
	}
	out.Version = set.ID
	for _, v := range set.Doc.Vars {
		out.Vars = append(out.Vars, SharedVarIn{Name: v.Name, Value: v.Value})
	}
	return out, nil
}
