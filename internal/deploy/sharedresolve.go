package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/appconfig"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Resolving references to shared variables (plan 0051 D6, D7). A value is stored and shown
// with its reference; only what is given to a container, a build or a comparison is
// expanded, in one pass.

// sharedIDs are the two versions a deploy snapshot names; 0: none.
type sharedIDs struct{ project, environment int64 }

func (s Snapshot) sharedIDs() sharedIDs {
	return sharedIDs{project: s.SharedProjectID, environment: s.SharedEnvironmentID}
}

// errPreviewShared: a preview's branch can write variables, so it never reads a shared one.
var errPreviewShared = errors.New("Previews cannot read shared variables; set the value in the preview variables")

func hasRefs(vars []envDocVar) bool {
	return slices.ContainsFunc(vars, func(v envDocVar) bool { return v.Ref })
}

// currentSharedIDs are the versions a deploy made now would use.
func currentSharedIDs(ctx context.Context, q rowQuerier, service int64) (sharedIDs, bool, error) {
	var project int64
	if err := q.QueryRowContext(ctx, `SELECT project_id FROM services WHERE id = ?`, service).Scan(&project); err != nil {
		return sharedIDs{}, false, err
	}
	rows, err := loadSharedRows(ctx, q, "id", project)
	if err != nil || rows.preview {
		return sharedIDs{}, rows.preview, err
	}
	var ids sharedIDs
	for _, s := range []struct {
		row   int64
		scope string
		to    *int64
	}{{rows.production, policy.ScopeProject, &ids.project}, {rows.id, policy.ScopeEnvironment, &ids.environment}} {
		err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM shared_env_versions WHERE project_id = ? AND scope = ?`, s.row, s.scope).Scan(s.to)
		if err != nil {
			return sharedIDs{}, false, err
		}
	}
	return ids, false, nil
}

// errSharedGone is a version that was removed, apart from one that is there and does not open.
type sharedGone struct{ error }

func (g sharedGone) Unwrap() error { return g.error }

// sharedByID opens one version by its id, wherever its row is now.
func sharedByID(ctx context.Context, q rowQuerier, box *secretbox.Box, id int64, scope string) (map[string]string, error) {
	out := map[string]string{}
	if id == 0 {
		return out, nil
	}
	var ct []byte
	err := q.QueryRowContext(ctx, `SELECT ciphertext FROM shared_env_versions WHERE id = ? AND scope = ?`, id, scope).Scan(&ct)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, sharedGone{actions.Conflict("the shared variables this deploy names no longer exist; deploy again")}
	}
	if err != nil {
		return nil, err
	}
	doc, err := openShared(box, id, scope, ct)
	if err != nil {
		return nil, err
	}
	for _, v := range doc.Vars {
		out[v.Name] = v.Value
	}
	return out, nil
}

// resolveShared is vars with every marked value expanded from the versions ids name. It
// fails on a missing name, naming it, and stops as soon as the result is too large. No
// error holds a value.
func resolveShared(ctx context.Context, q rowQuerier, box *secretbox.Box, vars []envDocVar, preview bool, ids sharedIDs) ([]envDocVar, error) {
	if !hasRefs(vars) {
		return vars, nil
	}
	if preview {
		return nil, actions.Conflict("%v", errPreviewShared)
	}
	sets := map[string]map[string]string{}
	for scope, id := range map[string]int64{policy.ScopeProject: ids.project, policy.ScopeEnvironment: ids.environment} {
		set, err := sharedByID(ctx, q, box, id, scope)
		if err != nil {
			return nil, err
		}
		sets[scope] = set
	}
	out := slices.Clone(vars)
	size := 0
	tooLarge := actions.Conflict("with the shared variables filled in, the variables are larger than %d KiB", policy.MaxEnvBytes>>10)
	for i, v := range out {
		if !v.Ref {
			size += len(v.Value)
			continue
		}
		var b strings.Builder
		for _, part := range policy.ParseEnvRefs(v.Value) {
			text := part.Text
			if part.Name != "" {
				value, ok := sets[part.Scope][part.Name]
				if !ok {
					return nil, actions.Conflict("%s", fmt.Sprintf("variable %s refers to ${{%s.%s}}, which does not exist", v.Name, part.Scope, part.Name))
				}
				text = value
				out[i].Secret = true
			}
			if size+b.Len()+len(text) > policy.MaxEnvBytes {
				return nil, tooLarge
			}
			b.WriteString(text)
		}
		out[i].Value = b.String()
		size += b.Len()
	}
	pv := make([]policy.EnvVar, len(out))
	for i, v := range out {
		pv[i] = policy.EnvVar{Name: v.Name, Value: v.Value}
	}
	if err := policy.ValidateEnvSet(pv); err != nil {
		return nil, actions.Conflict("with the shared variables filled in: %v", err)
	}
	return out, nil
}

// signedInAdmin is who may add or change a value that refers to a shared variable.
func signedInAdmin(a actions.Actor) bool {
	return a.Kind() == actions.KindUser && a.SessionID() != "" && a.Admin()
}

// markRefs marks the new and changed values of next that hold the syntax, and keeps the mark
// of an unchanged one, so that old literal text never becomes a reference. It reports
// whether a marked value was added or changed.
func markRefs(cur, next []envDocVar) (added bool) {
	old := map[string]envDocVar{}
	for _, v := range cur {
		old[v.Name] = v
	}
	for i, v := range next {
		if o, ok := old[v.Name]; ok && o.Value == v.Value {
			next[i].Ref = o.Ref
			continue
		}
		next[i].Ref = policy.HasEnvRefSyntax(v.Value)
		added = added || next[i].Ref
	}
	return added
}

// resolvedNow is vars filled in with the current shared variables, for what searches values
// (who uses whom, a move's siblings, a pooler's users). What cannot be filled in is searched
// as saved: such a deploy does not run.
func resolvedNow(ctx context.Context, q rowQuerier, box *secretbox.Box, service int64, vars []envDocVar) []envDocVar {
	if !hasRefs(vars) {
		return vars
	}
	ids, preview, err := currentSharedIDs(ctx, q, service)
	if err != nil {
		return vars
	}
	out, err := resolveShared(ctx, q, box, vars, preview, ids)
	if err != nil {
		return vars
	}
	return out
}

// CurrentResolved is Current with the references to shared variables filled in.
func CurrentResolved(ctx context.Context, db *store.Store, box *secretbox.Box, service int64) (map[string]string, error) {
	var id sql.NullInt64
	if err := db.R.QueryRowContext(ctx, `SELECT env_version_id FROM services WHERE id = ?`, service).Scan(&id); err != nil {
		return nil, err
	}
	env := map[string]string{}
	if !id.Valid {
		return env, nil
	}
	_, doc, err := openEnvVersion(ctx, db.R, box, service, id.Int64)
	if err != nil {
		return nil, err
	}
	for _, v := range resolvedNow(ctx, db.R, box, service, doc.Vars) {
		env[v.Name] = v.Value
	}
	return env, nil
}

// sharedRefsDiffer says a value of vars that refers to a shared variable would be filled in
// differently from a than from b. A side that cannot be filled in differs.
func sharedRefsDiffer(ctx context.Context, q rowQuerier, box *secretbox.Box, vars []envDocVar, a, b sharedIDs) bool {
	if a == b || !hasRefs(vars) {
		return false
	}
	x, errX := resolveShared(ctx, q, box, vars, false, a)
	y, errY := resolveShared(ctx, q, box, vars, false, b)
	return errX != nil || errY != nil || !sameVars(x, y)
}

// sharedPending says the live version runs a value filled in from a shared variable that has
// changed since, and whether one of those went into its image as a build secret: then a deploy
// of the same image keeps the old one, and it has to be built again. A version that cannot be
// read says nothing here, and nor does an image whose build recorded no versions.
func sharedPending(ctx context.Context, q rowQuerier, box *secretbox.Box, service int64, active sql.NullString) (pending, buildAgain bool) {
	if !active.Valid || box == nil {
		return false, false
	}
	snap, err := ParseSnapshot(active.String)
	// A deploy that filled nothing in holds no shared value; its variables are not opened.
	if err != nil || snap.EnvVersionID == 0 || snap.sharedIDs() == (sharedIDs{}) {
		return false, false
	}
	ids, preview, err := currentSharedIDs(ctx, q, service)
	if err != nil || preview {
		return false, false
	}
	// The build's own versions: a plain redeploy takes new ones and runs the same image.
	var built sharedIDs
	old := false
	if snap.ConfigFileID != 0 && builtHere(snap.ImageRef) {
		err := q.QueryRowContext(ctx, `SELECT shared_project_id, shared_environment_id FROM builds WHERE service_id = ? AND image_tag = ?
			AND shared_project_id IS NOT NULL AND shared_environment_id IS NOT NULL`, service, snap.ImageRef).Scan(&built.project, &built.environment)
		old = err == nil && built != ids
	}
	deployed := ids != snap.sharedIDs()
	if !deployed && !old {
		return false, false
	}
	_, doc, err := openEnvVersion(ctx, q, box, service, snap.EnvVersionID)
	if err != nil {
		return false, false
	}
	pending = deployed && sharedRefsDiffer(ctx, q, box, doc.Vars, snap.sharedIDs(), ids)
	if old {
		buildAgain = sharedRefsDiffer(ctx, q, box, buildSecrets(ctx, q, box, service, snap.ConfigFileID, doc.Vars), built, ids)
	}
	return pending || buildAgain, buildAgain
}

// buildSecrets are the variables the build of a config file was given. A file that cannot be
// read counts as giving all of them.
func buildSecrets(ctx context.Context, q rowQuerier, box *secretbox.Box, service, config int64, vars []envDocVar) []envDocVar {
	data, err := openConfig(ctx, q, box, service, config)
	if err != nil {
		return vars
	}
	file, err := appconfig.Read(data, appconfig.Options{})
	if err != nil {
		return vars
	}
	return slices.DeleteFunc(slices.Clone(vars), func(v envDocVar) bool { return !slices.Contains(file.Build.Secrets, v.Name) })
}

// rollbackSharedGate is what env_set asks of whoever is not a signed-in administrator, at a
// rollback (plan 0051 D9): an earlier version that refers to a shared variable may not come
// back when its variables are not the current ones, or would be filled in differently. What
// cannot be read counts as different. An admin's token is refused too.
func (d *svcDeps) rollbackSharedGate(ctx context.Context, q queryer, service int64, snap Snapshot, now frozen) error {
	if snap.EnvVersionID == 0 {
		return nil
	}
	refused := &actions.DeniedError{Reason: "that version would fill in shared variables differently than now, or brings back a reference to one: rolling back to it needs a signed-in administrator"}
	_, doc, err := openEnvVersion(ctx, q, d.Box, service, snap.EnvVersionID)
	if errors.Is(err, errEnvGone) {
		return nil // the rollback is refused as removed
	}
	if err != nil {
		return refused
	}
	if hasRefs(doc.Vars) && (snap.EnvVersionID != now.envID || sharedRefsDiffer(ctx, q, d.Box, doc.Vars, snap.sharedIDs(), now.shared)) {
		return refused
	}
	return nil
}
