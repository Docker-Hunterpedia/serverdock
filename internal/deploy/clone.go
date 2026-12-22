package deploy

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// projects.clone (plan 0038, track F). One transaction: the new project exists completely or not at all.
// What would act on the original or on the outside is not copied: domains, public ports, bind mounts,
// webhooks, logins, schedules, automatic updates. Jobs come switched off. No volume data is copied.

const (
	// CloneCopySecrets seals the secret variables and files again for the new services.
	CloneCopySecrets = "copy"
	// CloneSecretNames leaves them out and lists their names.
	CloneSecretNames = "names"
)

// CloneIn is the input of projects.clone.
type CloneIn struct {
	From    string `json:"from" doc:"the project to copy"`
	To      string `json:"to" doc:"the name of the new project"`
	Secrets string `json:"secrets" doc:"copy: the secret variables and files too; names: leave them out and list them"`
}

// Validate implements actions.Validator.
func (in CloneIn) Validate() error {
	if err := policy.ValidateName(in.From); err != nil {
		return fmt.Errorf("from: %w", err)
	}
	if err := policy.ValidateName(in.To); err != nil {
		return fmt.Errorf("to: %w", err)
	}
	if in.Secrets != CloneCopySecrets && in.Secrets != CloneSecretNames {
		return errors.New("secrets must be copy or names")
	}
	return nil
}

// CloneNote is one thing about a new service that differs from the original.
type CloneNote struct {
	Service string `json:"service" doc:"<project>/<service> of the new project"`
	Text    string `json:"text" doc:"what was not copied, or was changed"`
}

// CloneOut is the output of projects.clone.
type CloneOut struct {
	Project  string      `json:"project"`
	Services []string    `json:"services" doc:"the new services, as <project>/<service>; none is deployed"`
	Notes    []CloneNote `json:"notes" doc:"what was not copied or was changed, by service; names only, never a value"`
}

// DatabasePasswords names the variables that hold a database's own passwords, by engine. A clone gets new ones.
// (The templates live in package databases, which imports this one; a test there compares them.)
func DatabasePasswords(engine string) []string {
	switch engine {
	case "postgres":
		return []string{"POSTGRES_PASSWORD"}
	case "mysql":
		return []string{"MYSQL_PASSWORD", "MYSQL_ROOT_PASSWORD"}
	case "redis":
		return []string{"REDIS_PASSWORD"}
	}
	return nil
}

// minSwapPassword is the shortest password that is replaced inside other values. A shorter one
// (somebody typed it) can be part of an unrelated word, so a value that holds it is left out instead.
const minSwapPassword = 12

// swap is one database password of the original and the one the clone has instead.
type swap struct {
	old, new string
	of       string // the database service's name
}

// swapPasswords replaces the old database passwords in value. held names the databases whose password was
// in it; ok is false when it cannot be replaced safely, and then value must not be copied.
func swapPasswords(value string, swaps []swap) (out string, held []string, ok bool) {
	out, ok = value, true
	for _, s := range swaps { // longest first: one password may be part of another
		hit := false
		for _, form := range []string{s.old, url.QueryEscape(s.old), url.PathEscape(s.old)} {
			if !strings.Contains(out, form) {
				continue
			}
			hit = true
			if len(s.old) < minSwapPassword {
				ok = false
				break
			}
			out = strings.ReplaceAll(out, form, s.new) // the new one needs no escaping
		}
		if hit && !slices.Contains(held, s.of) {
			held = append(held, s.of)
		}
	}
	return out, held, ok
}

// newPassword is 24 random bytes, base64url, as package databases makes them.
func newPassword() (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// cloneSource is one service of the original.
type cloneSource struct {
	id              int64
	name, engine    string
	envID, fileID   sql.NullInt64
	publicPort      sql.NullInt64
	git             bool
	vars            []envDocVar
	files           []fileDocItem
	envLost, fsLost bool
}

func (d *svcDeps) clone(ctx context.Context, c actions.Call, in CloneIn) (CloneOut, error) {
	if d.Box == nil {
		return CloneOut{}, errEnvUnreadable()
	}
	out := CloneOut{Project: in.To, Services: []string{}, Notes: []CloneNote{}}
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var pid int64
		var project string
		var server sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT id, name, server_name FROM projects WHERE name = ?`, in.From).Scan(&pid, &project, &server)
		if errors.Is(err, sql.ErrNoRows) {
			return actions.NotFound("no project %s", in.From)
		}
		if err != nil {
			return err
		}
		var taken bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM projects WHERE name = ?)`, in.To).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return actions.Conflict("a project named %s already exists", in.To)
		}
		sources, swaps, err := d.cloneSources(ctx, tx, pid, project)
		if err != nil {
			return err
		}
		if len(sources) == 0 {
			return actions.Conflict("project %s has no services", project)
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM services`).Scan(&n); err != nil {
			return err
		}
		if err := policy.CheckServiceCount(n + len(sources) - 1); err != nil { // it asks whether one more fits
			return actions.Conflict("%v", err)
		}
		now := d.stamp()
		res, err := tx.ExecContext(ctx, `INSERT INTO projects(name, created_at, server_name) VALUES (?, ?, ?)`, in.To, now, server)
		if err != nil {
			return err
		}
		npid, err := res.LastInsertId()
		if err != nil {
			return err
		}
		for _, s := range sources {
			ref := in.To + "/" + s.name
			note := func(format string, args ...any) {
				out.Notes = append(out.Notes, CloneNote{Service: ref, Text: fmt.Sprintf(format, args...)})
			}
			if err := d.cloneService(ctx, tx, c, in, npid, s, swaps, now, note); err != nil {
				return err
			}
			out.Services = append(out.Services, ref)
		}
		return nil
	})
	if err != nil {
		return CloneOut{}, err
	}
	return out, nil
}

// cloneSources reads and decrypts the services of the project, and makes a new password for every
// password of its databases.
func (d *svcDeps) cloneSources(ctx context.Context, tx *sql.Tx, project int64, name string) ([]cloneSource, []swap, error) {
	rows, err := tx.QueryContext(ctx, `SELECT s.id, s.name, ifnull(x.engine, ''), s.env_version_id, s.file_version_id, s.public_port, s.env_lost, s.files_lost,
		EXISTS(SELECT 1 FROM git_sources g WHERE g.service_id = s.id)
		FROM services s LEFT JOIN databases x ON x.service_id = s.id WHERE s.project_id = ? ORDER BY s.name`, project)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []cloneSource
	for rows.Next() {
		var s cloneSource
		if err := rows.Scan(&s.id, &s.name, &s.engine, &s.envID, &s.fileID, &s.publicPort, &s.envLost, &s.fsLost, &s.git); err != nil {
			return nil, nil, err
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()
	var swaps []swap
	for i := range out {
		s := &out[i]
		if s.envLost || s.fsLost {
			return nil, nil, actions.Conflict("the variables or files of %s/%s were lost with the master key; save them again first", name, s.name)
		}
		if s.envID.Valid {
			_, doc, err := openEnvVersion(ctx, tx, d.Box, s.id, s.envID.Int64)
			if err != nil {
				return nil, nil, cmp.Or(asUserError(err), errEnvUnreadable())
			}
			s.vars = doc.Vars
		}
		if s.fileID.Valid {
			if _, s.files, err = openFileVersion(ctx, tx, d.Box, s.id, s.fileID.Int64); err != nil {
				return nil, nil, cmp.Or(asUserError(err), errFilesUnreadable())
			}
		}
		for _, v := range s.vars {
			if v.Value == "" || !slices.Contains(DatabasePasswords(s.engine), v.Name) {
				continue
			}
			pw, err := newPassword()
			if err != nil {
				return nil, nil, err
			}
			swaps = append(swaps, swap{old: v.Value, new: pw, of: s.name})
		}
	}
	slices.SortStableFunc(swaps, func(a, b swap) int { return len(b.old) - len(a.old) })
	return out, swaps, nil
}

// asUserError keeps an error that says what is wrong without a detail; nil for any other.
func asUserError(err error) error {
	var ue *actions.UserError
	if errors.As(err, &ue) {
		return ue
	}
	return nil
}

func (d *svcDeps) cloneService(ctx context.Context, tx *sql.Tx, c actions.Call, in CloneIn, project int64, s cloneSource, swaps []swap, now string, note func(string, ...any)) error {
	// A service that builds from git starts without an image, like a new one: the images of the
	// original belong to the original.
	res, err := tx.ExecContext(ctx, `INSERT INTO services(project_id, name, image_ref, container_port, health_kind, health_path, health_timeout_s, health_passes,
			strategy, drain_s, stop_grace_s, memory_mb, cpus_milli, no_new_privileges, command_json, keep_versions, before_deploy_json, after_deploy_json, created_at, updated_at)
		SELECT ?1, name, CASE WHEN ?2 THEN ?3 ELSE image_ref END, container_port, health_kind, health_path, health_timeout_s, health_passes,
			strategy, drain_s, stop_grace_s, memory_mb, cpus_milli, no_new_privileges, command_json, keep_versions, before_deploy_json, after_deploy_json, ?4, ?4
		FROM services WHERE id = ?5`, project, s.git, placeholderImage, now, s.id)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	unix := d.Now().Unix()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		// Automatic deploys off, no token for commit statuses; the webhook is another table.
		{`INSERT INTO git_sources(service_id, kind, repo_url, branch, dockerfile, context_dir, credential_id, github_installation, github_repo, auto_deploy, created_at, updated_at)
			SELECT ?, kind, repo_url, branch, dockerfile, context_dir, credential_id, github_installation, github_repo, 0, ?, ? FROM git_sources WHERE service_id = ?`, []any{id, now, now, s.id}},
		{`INSERT INTO service_volumes(service_id, kind, name, target, read_only, created_at)
			SELECT ?, kind, name, target, read_only, ? FROM service_volumes WHERE service_id = ? AND kind = 'volume' AND detached_at IS NULL ORDER BY id`, []any{id, now, s.id}},
		{`INSERT INTO cron_jobs(service_id, name, schedule, timezone, command_json, timeout_s, enabled, next_at, created_at, updated_at)
			SELECT ?, name, schedule, timezone, command_json, timeout_s, 0, NULL, ?, ? FROM cron_jobs WHERE service_id = ? ORDER BY id`, []any{id, unix, unix, s.id}},
		{`INSERT INTO path_redirects(service_id, path, target, permanent, created_at)
			SELECT ?, path, target, permanent, ? FROM path_redirects WHERE service_id = ? ORDER BY id`, []any{id, unix, s.id}},
		{`INSERT INTO databases(service_id, engine, db_name, db_user, keep, created_at)
			SELECT ?, engine, db_name, db_user, keep, ? FROM databases WHERE service_id = ?`, []any{id, now, s.id}},
	} {
		if _, err := tx.ExecContext(ctx, q.sql, q.args...); err != nil {
			return err
		}
	}
	if err := d.cloneNotes(ctx, tx, s, note); err != nil {
		return err
	}
	vars, err := cloneVars(in, s, swaps, note)
	if err != nil {
		return err
	}
	if len(vars) > 0 {
		vid, err := insertEnvVersion(ctx, tx, d.Box, id, 1, vars, c.Actor, now)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE services SET env_version_id = ? WHERE id = ?`, vid, id); err != nil {
			return err
		}
	}
	files, err := cloneFiles(in, s, swaps, note)
	if err != nil {
		return err
	}
	if len(files) > 0 {
		fid, err := insertFileVersion(ctx, tx, d.Box, id, 1, files, c.Actor, now)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE services SET file_version_id = ? WHERE id = ?`, fid, id); err != nil {
			return err
		}
	}
	return nil
}

// cloneNotes says what of the original's settings the new service does not have.
func (d *svcDeps) cloneNotes(ctx context.Context, tx *sql.Tx, s cloneSource, note func(string, ...any)) error {
	if s.publicPort.Valid {
		note("public port %d is not copied", s.publicPort.Int64)
	}
	for _, q := range []struct{ sql, text string }{
		{`SELECT host_path || ' at ' || target FROM service_volumes WHERE service_id = ? AND kind = 'bind' AND detached_at IS NULL ORDER BY id`, "host folder %s is not mounted: it would write to the original's files"},
		{`SELECT name FROM domains WHERE service_id = ? ORDER BY name`, "domain %s is not copied"},
		{`SELECT name FROM service_volumes WHERE service_id = ? AND kind = 'volume' AND detached_at IS NULL ORDER BY id`, "volume %s starts empty"},
		{`SELECT name FROM cron_jobs WHERE service_id = ? ORDER BY name`, "job %s is switched off"},
		{`SELECT COUNT(*) FROM site_logins WHERE service_id = ? HAVING COUNT(*) > 0`, "logins (%s) are not copied: the app is open to everyone once it has a domain"},
		{`SELECT branch FROM git_sources WHERE service_id = ? AND auto_deploy = 1`, "automatic deploys of branch %s are off"},
		{`SELECT level FROM auto_update_policies WHERE service_id = ? AND enabled = 1`, "automatic updates (%s) are off"},
		{`SELECT schedule_cron FROM databases WHERE service_id = ? AND schedule_cron IS NOT NULL`, "the backup schedule (%s) is not copied"},
	} {
		rows, err := tx.QueryContext(ctx, q.sql, s.id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				rows.Close()
				return err
			}
			note(q.text, v)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
	}
	return nil
}

func cloneVars(in CloneIn, s cloneSource, swaps []swap, note func(string, ...any)) ([]envDocVar, error) {
	var out []envDocVar
	set := []policy.EnvVar{}
	own := DatabasePasswords(s.engine)
	for _, v := range s.vars {
		value, held, ok := swapPasswords(v.Value, swaps)
		switch {
		case slices.Contains(own, v.Name) && v.Value != "":
			for _, w := range swaps {
				if w.of == s.name && w.old == v.Value {
					value = w.new
				}
			}
			note("%s has a new password", v.Name)
		case len(held) > 0 && (!ok || in.Secrets == CloneSecretNames):
			note("variable %s is left out: it holds the password of %s; set it again with the new one", v.Name, strings.Join(held, " and "))
			continue
		case v.Secret && in.Secrets == CloneSecretNames:
			note("secret variable %s is left out", v.Name)
			continue
		case len(held) > 0:
			note("variable %s has the new password of %s", v.Name, strings.Join(held, " and "))
		}
		out = append(out, envDocVar{Name: v.Name, Value: value, Secret: v.Secret})
		set = append(set, policy.EnvVar{Name: v.Name, Value: value})
	}
	if err := policy.ValidateEnvSet(set); err != nil {
		return nil, actions.Conflict("%s: %v", s.name, err)
	}
	return out, nil
}

func cloneFiles(in CloneIn, s cloneSource, swaps []swap, note func(string, ...any)) ([]fileDocItem, error) {
	var out []fileDocItem
	for _, f := range s.files {
		content, held, ok := swapPasswords(f.Content, swaps)
		switch {
		case len(held) > 0 && (!ok || in.Secrets == CloneSecretNames):
			note("file %s is left out: it holds the password of %s; add it again with the new one", f.Path, strings.Join(held, " and "))
			continue
		case f.Secret && in.Secrets == CloneSecretNames:
			note("secret file %s is left out", f.Path)
			continue
		case len(held) > 0:
			note("file %s has the new password of %s", f.Path, strings.Join(held, " and "))
		}
		f.Content = content
		out = append(out, f)
	}
	if err := policy.ValidateFileSet(configFiles(out)); err != nil {
		return nil, actions.Conflict("%s: %v", s.name, err)
	}
	return out, nil
}
