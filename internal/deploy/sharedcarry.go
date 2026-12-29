package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// What shared variables do when project rows go, change their names or are copied (plan 0051
// D10, D11).

// dropEmptyProject deletes a project row that has no service left. A production row that owns
// shared versions stays while it has environments or a deploy names one of them; an
// environment's row always goes.
const dropEmptyProject = `DELETE FROM projects WHERE id = ?1 AND NOT EXISTS (SELECT 1 FROM services WHERE project_id = ?1)
	AND (environment_of IS NOT NULL
		OR NOT EXISTS (SELECT 1 FROM shared_env_versions WHERE project_id = ?1)
		OR NOT EXISTS (SELECT 1 FROM projects c WHERE c.environment_of = projects.name)
			AND NOT EXISTS (SELECT 1 FROM deploys d JOIN shared_env_versions v ON v.project_id = ?1
				WHERE json_valid(d.snapshot_json) AND v.id IN (json_extract(d.snapshot_json, '$.shared_project_id'), json_extract(d.snapshot_json, '$.shared_environment_id'))))`

// dropEmpty runs dropEmptyProject for a row and, when an environment's row went, for its
// production's too: that one may have been kept for the environment alone.
func dropEmpty(ctx context.Context, tx *sql.Tx, project int64) (bool, error) {
	var production int64
	err := tx.QueryRowContext(ctx, `SELECT b.id FROM projects p JOIN projects b ON b.name = p.environment_of WHERE p.id = ?`, project).Scan(&production)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	res, err := tx.ExecContext(ctx, dropEmptyProject, project)
	if err != nil {
		return false, err
	}
	gone, err := res.RowsAffected()
	if err != nil || gone != 1 {
		return false, err
	}
	if production != 0 {
		if _, err := tx.ExecContext(ctx, dropEmptyProject, production); err != nil {
			return false, err
		}
	}
	return true, nil
}

var sharedScopes = []string{policy.ScopeProject, policy.ScopeEnvironment}

// moveShared gives the row that takes over a project's public name every shared version of
// the row that gives it up, with the title and the description. The set that was current on
// the giving row stays current.
func moveShared(ctx context.Context, tx *sql.Tx, box *secretbox.Box, from, to int64, stamp string) error {
	for _, scope := range sharedScopes {
		var cur int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM shared_env_versions WHERE project_id = ? AND scope = ?`, from, scope).Scan(&cur); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE shared_env_versions SET project_id = ? WHERE project_id = ? AND scope = ?`, to, from, scope); err != nil {
			return err
		}
		var top int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM shared_env_versions WHERE project_id = ? AND scope = ?`, to, scope).Scan(&top); err != nil {
			return err
		}
		if cur == 0 || top == cur {
			continue
		}
		// The receiving row holds a newer one: seal the one in use again, under a new id.
		var kind, id string
		var ct []byte
		if err := tx.QueryRowContext(ctx, `SELECT actor_kind, actor_id, ciphertext FROM shared_env_versions WHERE id = ?`, cur).Scan(&kind, &id, &ct); err != nil {
			return err
		}
		doc, err := openShared(box, cur, scope, ct)
		if err != nil {
			return err
		}
		if _, err := insertSharedAs(ctx, tx, box, to, scope, doc.Vars, kind, id, stamp); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE projects SET (title, description) = (SELECT title, description FROM projects WHERE id = ?1) WHERE id = ?2`, from, to)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE projects SET title = '', description = '' WHERE id = ?`, from)
	return err
}

// copyShared copies the current sets of project row from to the new row to. The project set
// of an environment is its production's; a copy that is an environment keeps sharing it. With
// names only nothing is copied, and note says what is missing.
func (d *svcDeps) copyShared(ctx context.Context, tx *sql.Tx, actor actions.Actor, from, to int64, scopes []string, secrets string, swaps []swap, note func(string, ...any)) error {
	rows, err := loadSharedRows(ctx, tx, "id", from)
	if err != nil {
		return err
	}
	for _, scope := range scopes {
		cur, err := currentShared(ctx, tx, d.Box, rows.owner(scope), scope)
		if err != nil {
			return err
		}
		var vars []envDocVar
		var left []string
		for _, v := range cur.Doc.Vars {
			value, held, ok := swapPasswords(v.Value, swaps)
			if secrets == CloneSecretNames || len(held) > 0 && !ok {
				left = append(left, v.Name)
				continue
			}
			v.Value = value
			vars = append(vars, v)
		}
		if len(left) > 0 {
			note("shared variables of the %s are not copied, set them again: %s", scope, strings.Join(left, ", "))
		}
		if len(vars) == 0 {
			continue
		}
		if _, err := insertShared(ctx, tx, d.Box, to, scope, vars, actor, d.stamp()); err != nil {
			return err
		}
	}
	return nil
}

// sharedPasswords refuses an environment copy whose apps would reach a source database
// through a project variable, which the copy shares with production, until those names are
// accepted.
func (d *svcDeps) sharedPasswords(ctx context.Context, tx *sql.Tx, from int64, sources []cloneSource, swaps []swap, accept []string) error {
	rows, err := loadSharedRows(ctx, tx, "id", from)
	if err != nil {
		return err
	}
	cur, err := currentShared(ctx, tx, d.Box, rows.production, policy.ScopeProject)
	if err != nil {
		return err
	}
	holds := map[string]bool{}
	for _, v := range cur.Doc.Vars {
		if _, held, _ := swapPasswords(v.Value, swaps); len(held) > 0 {
			holds[v.Name] = true
		}
	}
	var found []string
	for _, s := range sources {
		for _, v := range s.vars {
			if !v.Ref {
				continue
			}
			for _, p := range policy.ParseEnvRefs(v.Value) {
				if p.Scope == policy.ScopeProject && holds[p.Name] && !slices.Contains(accept, p.Name) && !slices.Contains(found, p.Name) {
					found = append(found, p.Name)
				}
			}
		}
	}
	if len(found) > 0 {
		return actions.Conflict("the new environment would use production's database through these project variables: %s; name them in accept_shared to go on", strings.Join(found, ", "))
	}
	return nil
}

// sharedMissing names the references of an app's variables that an existing destination would
// fill in differently, or not at all.
func (d *svcDeps) sharedMissing(ctx context.Context, q rowQuerier, app, to int64, have sharedIDs) ([]string, error) {
	var version sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT env_version_id FROM services WHERE id = ?`, app).Scan(&version); err != nil || !version.Valid {
		return nil, err
	}
	_, doc, err := openEnvVersion(ctx, q, d.Box, app, version.Int64)
	if err != nil || !hasRefs(doc.Vars) {
		return nil, err
	}
	rows, err := loadSharedRows(ctx, q, "id", to)
	if err != nil {
		return nil, err
	}
	var there sharedIDs
	for _, s := range []struct {
		scope string
		id    *int64
	}{{policy.ScopeProject, &there.project}, {policy.ScopeEnvironment, &there.environment}} {
		if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM shared_env_versions WHERE project_id = ? AND scope = ?`, rows.owner(s.scope), s.scope).Scan(s.id); err != nil {
			return nil, err
		}
	}
	values := map[string]map[string]string{}
	for _, v := range []struct {
		key   string
		id    int64
		scope string
	}{
		{"here " + policy.ScopeProject, have.project, policy.ScopeProject}, {"here " + policy.ScopeEnvironment, have.environment, policy.ScopeEnvironment},
		{"there " + policy.ScopeProject, there.project, policy.ScopeProject}, {"there " + policy.ScopeEnvironment, there.environment, policy.ScopeEnvironment},
	} {
		set, err := sharedByID(ctx, q, d.Box, v.id, v.scope)
		if err != nil {
			return nil, err
		}
		values[v.key] = set
	}
	var out []string
	for _, v := range doc.Vars {
		if !v.Ref {
			continue
		}
		for _, p := range policy.ParseEnvRefs(v.Value) {
			if p.Name == "" {
				continue
			}
			was := values["here "+p.Scope][p.Name]
			is, ok := values["there "+p.Scope][p.Name]
			how := ""
			switch {
			case !ok:
				how = "is missing there"
			case is != was:
				how = "has another value there"
			}
			if text := fmt.Sprintf("${{%s.%s}} %s", p.Scope, p.Name, how); how != "" && !slices.Contains(out, text) {
				out = append(out, text)
			}
		}
	}
	return out, nil
}

// usesProjectVariables names the services of a project row that refer to a variable of the
// project scope, when the row is an environment.
func (d *svcDeps) usesProjectVariables(ctx context.Context, tx *sql.Tx, project int64) ([]string, error) {
	var environment bool
	if err := tx.QueryRowContext(ctx, `SELECT environment_of IS NOT NULL FROM projects WHERE id = ?`, project).Scan(&environment); err != nil || !environment {
		return nil, err
	}
	refs, _, err := d.projectReferences(ctx, tx, project)
	return refs, err
}

// projectReferences names the services of a project row whose current variables refer to the
// project scope. unread says one of them could not be read, so the list may be short.
func (d *svcDeps) projectReferences(ctx context.Context, tx *sql.Tx, project int64) (refs []string, unread bool, err error) {
	type row struct {
		ref     string
		id      int64
		version int
		ct      []byte
	}
	var list []row
	err = queryEach(ctx, tx, `SELECT p.name || '/' || s.name, s.id, v.version, v.ciphertext FROM services s
		JOIN projects p ON p.id = s.project_id JOIN service_env_versions v ON v.id = s.env_version_id
		WHERE p.id = ? ORDER BY 1`, []any{project}, func(found *sql.Rows) error {
		var r row
		if err := found.Scan(&r.ref, &r.id, &r.version, &r.ct); err != nil {
			return err
		}
		list = append(list, r)
		return nil
	})
	for _, r := range list {
		doc, err := decodeEnvVersion(d.Box, r.id, r.version, r.ct)
		if err != nil {
			unread = true
			continue
		}
		if slices.ContainsFunc(doc.Vars, func(v envDocVar) bool {
			return v.Ref && slices.ContainsFunc(policy.ParseEnvRefs(v.Value), func(p policy.EnvPart) bool { return p.Scope == policy.ScopeProject })
		}) {
			refs = append(refs, r.ref)
		}
	}
	return refs, unread, err
}

// sharedReplaced names the variables of project row to that moveShared would replace with
// those of from, or take away, with the ids of to's current sets.
func (d *svcDeps) sharedReplaced(ctx context.Context, q rowQuerier, from, to int64) ([]string, sharedIDs, error) {
	var names []string
	var ids sharedIDs
	for _, scope := range sharedScopes {
		x, err := currentShared(ctx, q, d.Box, from, scope)
		if err != nil {
			return nil, ids, err
		}
		y, err := currentShared(ctx, q, d.Box, to, scope)
		if err != nil {
			return nil, ids, err
		}
		if scope == policy.ScopeProject {
			ids.project = y.ID
		} else {
			ids.environment = y.ID
		}
		if x.ID == 0 {
			continue // nothing comes, so what is there stays
		}
		for _, v := range y.Doc.Vars {
			if !slices.ContainsFunc(x.Doc.Vars, func(n envDocVar) bool { return n.Name == v.Name && n.Value == v.Value }) {
				names = append(names, scope+"."+v.Name)
			}
		}
	}
	return names, ids, nil
}
