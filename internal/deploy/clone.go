package deploy

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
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
	// server, set by previews only, is where the copy is made ("" this server) instead of
	// where its source is. A project never changes its server after that.
	server *string
	// environment, set by createEnvironment, says the copy stays an environment of the source's
	// production: it shares the project variables, and acceptShared names those that may hold a
	// source database's password.
	environment  bool
	acceptShared []string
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
	case "mongodb":
		return []string{"MONGO_INITDB_ROOT_PASSWORD"}
	case "clickhouse":
		return []string{"CLICKHOUSE_PASSWORD"}
	}
	return nil
}

// minSwapPassword is the shortest password that is replaced inside other values. A shorter one
// (somebody typed it) can be part of an unrelated word, so a value that holds it is left out instead.
const minSwapPassword = 12

// swap is one database password of the original and the one the clone has instead.
type swap struct {
	old, new string
	of       []string // the services whose password it is: two databases may share one
}

func addNames(held []string, names []string) []string {
	for _, n := range names {
		if !slices.Contains(held, n) {
			held = append(held, n)
		}
	}
	return held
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
		if hit {
			held = addNames(held, s.of)
		}
	}
	// Written another way (base64, escaped for JSON, another percent-encoding) it is found, not replaced.
	if left := holders(out, swaps); len(left) > 0 {
		return out, addNames(held, left), false
	}
	return out, held, ok
}

// minBase64Password is the shortest password that is looked for inside base64 text: a shorter one leaves
// so few whole characters that any long text has them.
const minBase64Password = 6

// holders names the databases whose old password is in value, plain or in a usual encoding.
func holders(value string, swaps []swap) []string {
	var out []string
	plain := unpercent(value)
	views := []string{value, plain, strings.ReplaceAll(plain, "+", " "), unpercent(strings.ReplaceAll(value, "+", " ")), unbackslash(value)}
	for _, s := range swaps {
		needles := []string{s.old}
		if len(s.old) >= minBase64Password {
			needles = append(needles, base64Cores(s.old)...)
		}
		if slices.ContainsFunc(needles, func(n string) bool {
			return slices.ContainsFunc(views, func(v string) bool { return strings.Contains(v, n) })
		}) {
			out = addNames(out, s.of)
		}
	}
	return out
}

// jsonHolders is holders for every text in a JSON value (a stored command); text that is not JSON is read as it is.
func jsonHolders(raw string, swaps []swap) []string {
	var v any
	if json.Unmarshal([]byte(raw), &v) != nil {
		return holders(raw, swaps)
	}
	var out []string
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			out = addNames(out, holders(x, swaps))
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(v)
	return out
}

// base64Cores are the characters that s always gives inside a longer base64 text, at each of the three
// places it can start, in both alphabets.
func base64Cores(s string) []string {
	var out []string
	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		for k := range 3 {
			e := enc.EncodeToString(append(make([]byte, k), s...))
			out = append(out, e[(8*k+5)/6:8*(k+len(s))/6])
		}
	}
	return out
}

// unpercent decodes every valid %XX and leaves the rest, unlike url.PathUnescape, which refuses the whole text.
func unpercent(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(n))
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// unbackslash undoes the escapes of JSON, YAML and a shell: \uXXXX, and a backslash before any character.
func unbackslash(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		if s[i] == 'u' && i+4 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+5], 16, 16); err == nil {
				b.WriteRune(rune(n))
				i += 4
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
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
	reset           map[string]string // variables a template's copy starts over with
	pooler          bool              // a database's connection pooler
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
	var out CloneOut
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var err error
		if out, err = d.cloneProject(ctx, tx, c, in); err != nil {
			return err
		}
		return noteNoAlerts(ctx, tx, &out)
	})
	if err != nil {
		return CloneOut{}, err
	}
	return out, nil
}

// cloneProject makes project in.To as a copy of in.From, in the caller's transaction.
func (d *svcDeps) cloneProject(ctx context.Context, tx *sql.Tx, c actions.Call, in CloneIn) (CloneOut, error) {
	out := CloneOut{Project: in.To, Services: []string{}, Notes: []CloneNote{}}
	var pid int64
	var project string
	var server sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT id, name, server_name FROM projects WHERE name = ?`, in.From).Scan(&pid, &project, &server)
	if errors.Is(err, sql.ErrNoRows) {
		return out, actions.NotFound("no project %s", in.From)
	}
	if err != nil {
		return out, err
	}
	var taken bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM projects WHERE name = ?)`, in.To).Scan(&taken); err != nil {
		return out, err
	}
	if taken {
		return out, actions.Conflict("a project named %s already exists", in.To)
	}
	sources, swaps, err := d.cloneSources(ctx, tx, pid, project)
	if err != nil {
		return out, err
	}
	if len(sources) == 0 {
		return out, actions.Conflict("project %s has no services", project)
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM services`).Scan(&n); err != nil {
		return out, err
	}
	if err := policy.CheckServiceCount(n + len(sources) - 1); err != nil { // it asks whether one more fits
		return out, actions.Conflict("%v", err)
	}
	if !server.Valid && d.Hooks != nil && d.Hooks.CheckClone != nil { // plan 0042
		if err := d.Hooks.CheckClone(ctx, pid); err != nil {
			return out, err
		}
	}
	now := d.stamp()
	if in.server != nil {
		server = sql.NullString{String: *in.server, Valid: *in.server != ""}
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO projects(name, created_at, server_name) VALUES (?, ?, ?)`, in.To, now, server)
	if err != nil {
		return out, err
	}
	npid, err := res.LastInsertId()
	if err != nil {
		return out, err
	}
	// The copy's first account is nobody's yet, so what a claim closed is open again in it.
	var resets map[string]map[string]string
	if d.TemplateResets != nil {
		var template string
		err := tx.QueryRowContext(ctx, `SELECT ifnull(template, '') FROM compose_stacks WHERE project_id = ? AND account IS NOT NULL`, pid).Scan(&template)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return out, err
		}
		if template != "" {
			resets = d.TemplateResets(template)
		}
	}
	scopes := sharedScopes
	if in.environment {
		scopes = []string{policy.ScopeEnvironment}
		if err := d.sharedPasswords(ctx, tx, pid, sources, swaps, in.acceptShared); err != nil {
			return out, err
		}
	}
	err = d.copyShared(ctx, tx, c.Actor, pid, npid, scopes, in.Secrets, swaps, func(format string, args ...any) {
		out.Notes = append(out.Notes, CloneNote{Service: in.To, Text: fmt.Sprintf(format, args...)})
	})
	if err != nil {
		return out, err
	}
	for _, s := range sources {
		s.reset = resets[s.name]
		ref := in.To + "/" + s.name
		note := func(format string, args ...any) {
			out.Notes = append(out.Notes, CloneNote{Service: ref, Text: fmt.Sprintf(format, args...)})
		}
		if err := d.cloneService(ctx, tx, c, in, npid, s, swaps, now, note); err != nil {
			return out, err
		}
		out.Services = append(out.Services, ref)
	}
	return out, d.cloneStack(ctx, tx, pid, npid, in.Secrets == CloneCopySecrets)
}

// stackAAD is what compose_stacks.applied of a project is sealed under.
func stackAAD(project int64) string {
	return "compose_stacks/" + strconv.FormatInt(project, 10) + "/applied"
}

// cloneStack copies what the project's Compose file last said (plan 0044), sealed for the
// copy. The copy's first account is nobody's yet. It holds the values of secret variables, so
// a copy that leaves those out gets none of it: its first apply asks about every difference.
func (d *svcDeps) cloneStack(ctx context.Context, tx *sql.Tx, from, to int64, secrets bool) error {
	var applied []byte
	err := tx.QueryRowContext(ctx, `SELECT applied FROM compose_stacks WHERE project_id = ?`, from).Scan(&applied)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !secrets {
		applied = nil
	}
	if applied != nil {
		plain, err := d.Box.Open(stackAAD(from), applied)
		if err != nil {
			return errEnvUnreadable()
		}
		if applied, err = d.Box.Seal(stackAAD(to), plain); err != nil {
			return errEnvUnreadable()
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO compose_stacks(project_id, applied, source, template, template_version, account, applied_at)
		SELECT ?, ?, source, template, template_version, CASE WHEN account IS NOT NULL THEN 'unclaimed' END, applied_at FROM compose_stacks WHERE project_id = ?`, to, applied, from)
	return err
}

// noteNoAlerts says so when every alert channel is for chosen projects or apps, so none hears
// of this one.
func noteNoAlerts(ctx context.Context, tx *sql.Tx, out *CloneOut) error {
	var narrowed bool
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) > 0 AND ifnull(SUM(projects_json IS NULL AND services_json IS NULL), 0) = 0 FROM notify_channels WHERE enabled = 1`).Scan(&narrowed); err != nil {
		return err
	}
	if narrowed {
		out.Notes = append(out.Notes, CloneNote{Service: out.Project, Text: "no alert channel covers this project: add it to one in Settings › Notifications"})
	}
	return nil
}

// cloneSources reads and decrypts the services of the project, and makes a new password for every
// password of its databases.
func (d *svcDeps) cloneSources(ctx context.Context, tx *sql.Tx, project int64, name string) ([]cloneSource, []swap, error) {
	rows, err := tx.QueryContext(ctx, `SELECT s.id, s.name, ifnull(x.engine, ''), s.env_version_id, s.file_version_id, s.public_port, s.env_lost, s.files_lost,
		EXISTS(SELECT 1 FROM git_sources g WHERE g.service_id = s.id), EXISTS(SELECT 1 FROM db_poolers dp WHERE dp.service_id = s.id)
		FROM services s LEFT JOIN databases x ON x.service_id = s.id WHERE s.project_id = ? ORDER BY s.name`, project)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []cloneSource
	for rows.Next() {
		var s cloneSource
		if err := rows.Scan(&s.id, &s.name, &s.engine, &s.envID, &s.fileID, &s.publicPort, &s.envLost, &s.fsLost, &s.git, &s.pooler); err != nil {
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
		if s.engine != "" && !s.envLost { // plan 0042
			if err := CheckDatabaseEnv(s.engine, docEnv(s.vars)); err != nil {
				return nil, nil, actions.Conflict("%s/%s: %v", name, s.name, err)
			}
		}
		if s.pooler {
			// The pooler's copy of the SCRAM secret stands for the original's password (plan 0042).
			s.files = slices.DeleteFunc(s.files, func(f fileDocItem) bool { return f.Path == PoolerAuthFile })
		}
		for _, v := range s.vars {
			if v.Value == "" || !slices.Contains(DatabasePasswords(s.engine), v.Name) {
				continue
			}
			if k := slices.IndexFunc(swaps, func(w swap) bool { return w.old == v.Value }); k >= 0 {
				swaps[k].of = addNames(swaps[k].of, []string{s.name}) // one password stays one: other values cannot tell them apart
				continue
			}
			pw, err := newPassword()
			if err != nil {
				return nil, nil, err
			}
			swaps = append(swaps, swap{old: v.Value, new: pw, of: []string{s.name}})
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
			strategy, drain_s, stop_grace_s, memory_mb, cpus_milli, no_new_privileges, command_json, run_json, keep_versions, before_deploy_json, after_deploy_json, replicas, processes_json, static_json, config_file_off, no_internet, created_at, updated_at)
		SELECT ?1, name, CASE WHEN ?2 THEN ?3 ELSE image_ref END, container_port, health_kind, health_path, health_timeout_s, health_passes,
			strategy, drain_s, stop_grace_s, memory_mb, cpus_milli, no_new_privileges, command_json, run_json, keep_versions, before_deploy_json, after_deploy_json, replicas, processes_json, static_json, config_file_off, no_internet, ?4, ?4
		FROM services WHERE id = ?5`, project, s.git, placeholderImage, now, s.id)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if err := newAppGuard(ctx, tx, id, d.Now()); err != nil {
		return err
	}
	unix := d.Now().Unix()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		// Automatic deploys off, no token for commit statuses; the webhook is another table.
		{`INSERT INTO git_sources(service_id, kind, repo_url, branch, dockerfile, context_dir, credential_id, github_installation, github_repo, auto_deploy, static_folder, config_path, method, created_at, updated_at)
			SELECT ?, kind, repo_url, branch, dockerfile, context_dir, credential_id, github_installation, github_repo, 0, static_folder, config_path, method, ?, ? FROM git_sources WHERE service_id = ?`, []any{id, now, now, s.id}},
		{`INSERT INTO service_volumes(service_id, kind, name, target, read_only, created_at)
			SELECT ?, kind, name, target, read_only, ? FROM service_volumes WHERE service_id = ? AND kind = 'volume' AND detached_at IS NULL ORDER BY id`, []any{id, now, s.id}},
		{`INSERT INTO cron_jobs(service_id, name, schedule, timezone, command_json, timeout_s, enabled, next_at, created_at, updated_at)
			SELECT ?, name, schedule, timezone, command_json, timeout_s, 0, NULL, ?, ? FROM cron_jobs WHERE service_id = ? ORDER BY id`, []any{id, unix, unix, s.id}},
		{`INSERT INTO path_redirects(service_id, path, target, permanent, created_at)
			SELECT ?, path, target, permanent, ? FROM path_redirects WHERE service_id = ? ORDER BY id`, []any{id, unix, s.id}},
		// The copy's new server reads the original's variables, one that lets anyone in among them:
		// its first deploy tries a wrong password (only where checkOpen asks, or the mark would stay).
		{`INSERT INTO databases(service_id, engine, db_name, db_user, keep, engine_version, created_at, open_unchecked)
			SELECT ?, engine, db_name, db_user, keep, engine_version, ?, engine IN ('postgres', 'mysql', 'redis') AND (SELECT server_name IS NULL FROM projects WHERE id = ?)
				FROM databases WHERE service_id = ?`, []any{id, now, project, s.id}},
	} {
		if _, err := tx.ExecContext(ctx, q.sql, q.args...); err != nil {
			return err
		}
	}
	if err := dropPasswords(ctx, tx, id, swaps, note, true); err != nil {
		return err
	}
	if err := d.cloneNotes(ctx, tx, s, id, note); err != nil {
		return err
	}
	if d.Hooks != nil && d.Hooks.Cloned != nil {
		if err := d.Hooks.Cloned(ctx, tx, s.id, id, note); err != nil {
			return err
		}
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
	return copyNetworks(ctx, tx, s.id, id, project, now, note)
}

// copyNetworks puts the new service in networks of its project that have the names of the
// original's own ones, making those that are not there (plan 0053 D7). A shared network is
// not copied: a copy does not reach another project's data by itself.
func copyNetworks(ctx context.Context, tx *sql.Tx, source, clone, project int64, now string, note func(string, ...any)) error {
	rows, err := tx.QueryContext(ctx, `SELECT n.name, n.project_id IS NULL FROM network_members m JOIN networks n ON n.id = m.network_id WHERE m.service_id = ? ORDER BY n.name`, source)
	if err != nil {
		return err
	}
	var own []string
	for rows.Next() {
		var name string
		var shared bool
		if err := rows.Scan(&name, &shared); err != nil {
			rows.Close()
			return err
		}
		if shared {
			note("the shared network %s is not copied: the copy reaches nothing through it", name)
			continue
		}
		own = append(own, name)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, name := range own {
		var id int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM networks WHERE project_id = ? AND name = ?`, project, name).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			res, ierr := tx.ExecContext(ctx, `INSERT INTO networks(server_name, project_id, name, created_at) SELECT server_name, id, ?, ? FROM projects WHERE id = ?`, name, now, project)
			if ierr != nil {
				return ierr
			}
			id, err = res.LastInsertId()
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO network_members(network_id, service_id) VALUES (?, ?)`, id, clone); err != nil {
			return err
		}
	}
	return nil
}

// dropPasswords leaves out a copied setting that holds a database password of the original: commands, redirects
// and the health path are settings that every reader sees, so the new password is not written into them either.
// Without apply it only says what it would leave out, and changes nothing.
func dropPasswords(ctx context.Context, tx *sql.Tx, id int64, swaps []swap, note func(string, ...any), apply bool) error {
	const (
		why      = "%s is left out: it holds the password of %s. "
		expanded = "Use a variable instead, as $(NAME)"
		inShell  = "Nothing is filled in here: let the program read a variable, or use /bin/sh -c with $NAME"
		plainly  = "Set it again without the password"
	)
	for _, q := range []struct{ sel, what, drop, hint string }{
		{`SELECT id, '', ifnull(command_json, '') FROM services WHERE id = ?`, "the command", `UPDATE services SET command_json = NULL WHERE id = ?`, expanded},
		{`SELECT id, '', ifnull(run_json, '') FROM services WHERE id = ?`, "the run options", `UPDATE services SET run_json = NULL WHERE id = ?`, expanded},
		{`SELECT id, '', ifnull(before_deploy_json, '') FROM services WHERE id = ?`, "the command before a deploy", `UPDATE services SET before_deploy_json = NULL WHERE id = ?`, inShell},
		{`SELECT id, '', ifnull(after_deploy_json, '') FROM services WHERE id = ?`, "the command after a deploy", `UPDATE services SET after_deploy_json = NULL WHERE id = ?`, inShell},
		{`SELECT id, '', ifnull(health_path, '') FROM services WHERE id = ?`, "the health check path (now /)", `UPDATE services SET health_path = '/' WHERE id = ?`, plainly},
		{`SELECT id, name, command_json FROM cron_jobs WHERE service_id = ? ORDER BY id`, "job ", `DELETE FROM cron_jobs WHERE id = ?`, inShell},
		{`SELECT id, path, target FROM path_redirects WHERE service_id = ? ORDER BY id`, "the redirect of ", `DELETE FROM path_redirects WHERE id = ?`, plainly},
	} {
		rows, err := tx.QueryContext(ctx, q.sel, id)
		if err != nil {
			return err
		}
		var drop []int64
		for rows.Next() {
			var row int64
			var name, text string
			if err := rows.Scan(&row, &name, &text); err != nil {
				rows.Close()
				return err
			}
			if held := jsonHolders(text, swaps); len(held) > 0 {
				drop = append(drop, row)
				note(why+q.hint, q.what+name, strings.Join(held, " and "))
			}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, row := range drop {
			if !apply {
				break
			}
			if _, err := tx.ExecContext(ctx, q.drop, row); err != nil {
				return err
			}
		}
	}
	return nil
}

// cloneNotes says what of the original's settings the new service does not have.
func (d *svcDeps) cloneNotes(ctx context.Context, tx *sql.Tx, s cloneSource, clone int64, note func(string, ...any)) error {
	if s.publicPort.Valid {
		note("public port %d is not copied", s.publicPort.Int64)
	}
	for _, q := range []struct{ sql, text string }{
		{`SELECT host_path || ' at ' || target FROM service_volumes WHERE service_id = ?1 AND kind = 'bind' AND detached_at IS NULL ORDER BY id`, "host folder %s is not mounted: it would write to the original's files"},
		{`SELECT name FROM domains WHERE service_id = ?1 ORDER BY name`, "domain %s is not copied"},
		{`SELECT s.name FROM image_hooks h JOIN services s ON s.id = h.service_id WHERE h.service_id = ?1`, "the CI deploy hook of %s is not copied: make one for the copy"},
		{`SELECT name FROM service_volumes WHERE service_id = ?1 AND kind = 'volume' AND detached_at IS NULL ORDER BY id`, "volume %s starts empty"},
		{`SELECT volume FROM volume_schedules WHERE service_id = ?1 AND schedule_cron IS NOT NULL ORDER BY volume`, "the copy schedule of volume %s is not copied"},
		{`SELECT volume FROM spare_volumes WHERE service_id = ?1 AND state IN ('ready', 'kept', 'found') ORDER BY id`, "the kept data of volume %s is not copied"},
		{`SELECT name FROM cron_jobs WHERE service_id = ?2 ORDER BY name`, "job %s is switched off"},
		{`SELECT 'before a deploy' FROM services WHERE id = ?2 AND before_deploy_json IS NOT NULL`, "the command %s is copied and runs at the copy's first deploy: check first that DATABASE_URL and the like do not point at a database outside the copy"},
		{`SELECT COUNT(*) FROM site_logins WHERE service_id = ?1 HAVING COUNT(*) > 0`, "logins (%s) are not copied: the app is open to everyone once it has a domain"},
		{`SELECT 'protection' FROM app_guard WHERE service_id = ?1 UNION SELECT 'protection' FROM guard_rules WHERE service_id = ?1`, "%s (limits, blocks, rules, bans, browser check) is not copied: set it up again"},
		{`SELECT branch FROM git_sources WHERE service_id = ?1 AND auto_deploy = 1`, "automatic deploys of branch %s are off"},
		{`SELECT level FROM auto_update_policies WHERE service_id = ?1 AND enabled = 1`, "automatic updates (%s) are off"},
		{`SELECT schedule_cron FROM databases WHERE service_id = ?1 AND schedule_cron IS NOT NULL`, "the backup schedule (%s) is not copied"},
		{`SELECT restore_test_days FROM databases WHERE service_id = ?1 AND restore_test_days > 0`, "the restore test (every %s days) is not copied"},
		{`SELECT c.name FROM git_sources g JOIN git_credentials c ON c.id = g.status_credential_id WHERE g.service_id = ?1`, "commit statuses are not sent: choose the token %s again"},
		{`SELECT upper(proto) || ' ' || public_port FROM port_forwards WHERE service_id = ?1 ORDER BY public_port`, "port %s is not copied: the copy has no public ports"},
	} {
		rows, err := tx.QueryContext(ctx, q.sql, s.id, clone)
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
				if w.old == v.Value {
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
		if first, ok := s.reset[v.Name]; ok && value != first {
			value = first
			note("variable %s is %q again: nobody has an account in the copy yet, so claim it", v.Name, first)
		}
		out = append(out, envDocVar{Name: v.Name, Value: value, Secret: v.Secret, Ref: v.Ref})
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
