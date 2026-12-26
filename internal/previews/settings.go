package previews

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Settings of a project's previews (plan 0045, "Turning previews on"). No answer of this
// file holds the value of a variable, the login's password or its hash; a webhook secret is
// answered once, when it is made.

// Deps is what the actions of this package need.
type Deps struct {
	DB  *store.Store
	Box *secretbox.Box
	// Settle is Previews.Settle, run after an event wrote a row. Nil: not at all.
	Settle func(context.Context, int64) error
	// Installation finds the GitHub App's installation on owner/name.
	Installation func(ctx context.Context, repo string) (int64, error)
	// PanelDockerID is Docker's own id of the panel's machine.
	PanelDockerID func(ctx context.Context) (string, error)
	// HostMemory is the memory of the panel's machine in bytes, 0 when unknown.
	HostMemory func() int64
	Now        func() time.Time
	Log        *slog.Logger
}

func (d Deps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// timeLayout is the fixed width of times in the store (0004).
const timeLayout = webhook.PullTimeLayout

func (d Deps) stamp() string { return d.now().UTC().Format(timeLayout) }

// Limits of the settings, as the table's CHECKs have them, and their defaults.
const (
	defaultMaxOpen = 3
	defaultMaxAge  = 7
	defaultMemory  = 512
	defaultCPUs    = 500
	maxVariables   = 500
	// maxWaiting is how many previews of one project may wait for an approval or a place.
	maxWaiting = 20
)

// VarIn is one preview variable. Every value is tagged secret, plain ones too: that keeps
// them out of audit rows.
type VarIn struct {
	Service string `json:"service" doc:"the service of this project that gets it in a preview"`
	Name    string `json:"name"`
	Value   string `json:"value,omitempty" sd:"secret" doc:"may hold {{db.NAME}} for a variable of the preview's own database service db; empty: not set"`
	Secret  bool   `json:"secret" doc:"a secret is never returned and never given to a fork; at least 8 bytes"`
	Build   bool   `json:"build,omitempty" doc:"a secret reaches a build only when this is true"`
	Keep    bool   `json:"keep,omitempty" doc:"keep the stored value of this service and name (with no value)"`
}

// SettingsIn is the input of previews.settings_set: the whole settings. With enabled false
// and no provider, previews are only switched off and the rest stays.
type SettingsIn struct {
	Project          string   `json:"project"`
	Enabled          bool     `json:"enabled"`
	Provider         string   `json:"provider,omitempty" doc:"github, gitlab or gitea (also Forgejo)"`
	Repository       string   `json:"repository,omitempty" doc:"https://host/owner/repo; with github also owner/name"`
	Credential       string   `json:"credential,omitempty" doc:"gitlab, gitea: the stored git token that fetches; never used for a fork"`
	StatusCredential string   `json:"status_credential,omitempty" doc:"gitlab, gitea: another stored git token, which sends commit statuses"`
	ComposePath      string   `json:"compose_path,omitempty"`
	Server           string   `json:"server,omitempty" doc:"the enrolled server previews run on; empty: the panel's server"`
	BaseDomain       string   `json:"base_domain,omitempty" doc:"preview.example.com"`
	UseWildcard      bool     `json:"use_wildcard,omitempty" doc:"serve the names with the stored wildcard certificate *.<base_domain>"`
	SharedSiteOK     bool     `json:"shared_site_ok,omitempty" doc:"accept that code of a preview can read and set cookies of the panel or an app under the same domain; not with forks"`
	Forks            bool     `json:"forks,omitempty" doc:"previews of pull requests from forks and bots, each approved by an admin"`
	MaxOpen          int      `json:"max_open,omitempty" doc:"1 to 20 (default 3)"`
	MaxAgeDays       int      `json:"max_age_days,omitempty" doc:"1 to 90 days after the last push (default 7)"`
	MemoryMB         int      `json:"memory_mb,omitempty" doc:"the most a container may use, 64 to 65536 (default 512); a database gets at least what its engine needs (MySQL and MongoDB 1024)"`
	CPUsMilli        int      `json:"cpus_milli,omitempty" doc:"the most a container may use, 50 to 64000 (default 500)"`
	Variables        []VarIn  `json:"variables,omitempty" doc:"the complete list: what is not listed is not set"`
	Seed             []string `json:"seed,omitempty" doc:"database services that start with the newest backup that was read back. Everyone who can push a branch can read this data, and the app may act on it"`
	LoginUser        string   `json:"login_user,omitempty" doc:"the site login of previews whose service has none"`
	LoginPassword    string   `json:"login_password,omitempty" sd:"secret" doc:"empty keeps the stored password of the same user"`
}

var errProject = errors.New("project: a name of lowercase letters, digits and -, at most 30")

func validProject(name string) error {
	if policy.ValidateName(name) != nil {
		return errProject
	}
	return nil
}

// Validate implements actions.Validator. It never echoes a value.
func (in SettingsIn) Validate() error {
	if err := validProject(in.Project); err != nil {
		return err
	}
	// Checked before the request can be recorded, also when the call only switches off.
	if in.Repository != "" && (len(in.Repository) > 512 || !addressOK("github", in.Repository)) {
		return errors.New("repository: https://host/owner/repo, with no user name or token in it (with github also owner/name)")
	}
	if in.Provider == "" {
		if in.Enabled {
			return errors.New("provider: choose github, gitlab or gitea")
		}
		return nil
	}
	between := func(name string, v, low, high int) error {
		if v != 0 && (v < low || v > high) {
			return fmt.Errorf("%s: %d to %d", name, low, high)
		}
		return nil
	}
	switch {
	case in.Provider != "github" && in.Provider != webhook.ProviderGitLab && in.Provider != webhook.ProviderGitea:
		return errors.New("provider: choose github, gitlab or gitea")
	case in.Repository == "" || len(in.Repository) > 512:
		return errors.New("repository: give the repository's address")
	case in.Provider == "github" && (in.Credential != "" || in.StatusCredential != ""):
		return errors.New("with github the GitHub App fetches and sends statuses: leave the tokens empty")
	case !addressOK(in.Provider, in.Repository):
		return errors.New("repository: https://host/owner/repo, with no user name or token in it (with github also owner/name)")
	case len(in.Credential) > 64 || len(in.StatusCredential) > 64:
		return errors.New("a git token's name has at most 64 characters")
	case in.ComposePath != "" && (len(in.ComposePath) > 255 || build.ValidPath(in.ComposePath, false) != nil):
		return errors.New("compose_path: a file's path inside the repository")
	case len(in.Server) > 64:
		return errors.New("server: at most 64 characters")
	case in.Forks && in.Server == "":
		return errors.New("forks need a server of their own: choose one")
	case in.Forks && in.SharedSiteOK:
		return errors.New("with forks, shared cookies cannot be accepted: give previews a domain of their own")
	case len(in.Variables) > maxVariables:
		return fmt.Errorf("at most %d variables", maxVariables)
	case len(in.Seed) > 20:
		return errors.New("at most 20 databases")
	case len(in.Seed) > 0 && in.Server != "":
		return errors.New("a copy of a database is only possible on the panel's server")
	}
	if n, err := domains.ParseDomainName(in.BaseDomain); err != nil || strings.HasPrefix(n.ASCII, "*.") || domains.Private(n.ASCII) {
		return errors.New("base_domain: a domain name such as preview.example.com")
	}
	for _, err := range []error{
		between("max_open", in.MaxOpen, 1, 20), between("max_age_days", in.MaxAgeDays, 1, 90),
		between("memory_mb", in.MemoryMB, 64, 65536), between("cpus_milli", in.CPUsMilli, 50, 64000),
	} {
		if err != nil {
			return err
		}
	}
	// The step a deploy asks for: a limit it refuses is not saved.
	if in.CPUsMilli != 0 && policy.ValidateCPUsMilli(in.CPUsMilli) != nil {
		return errors.New("cpus_milli: 50 to 64000, in steps of 50")
	}
	seen := map[[2]string]bool{}
	for _, v := range in.Variables {
		if policy.ValidateName(v.Service) != nil || policy.ValidateEnvName(v.Name) != nil {
			return errors.New("variables: each needs a service and a valid variable name")
		}
		key := [2]string{v.Service, v.Name}
		if seen[key] {
			return fmt.Errorf("variable %s of %s is set twice", shownName(v.Name), v.Service)
		}
		seen[key] = true
		if v.Keep && v.Value != "" {
			return fmt.Errorf("variable %s of %s: keep takes no value", shownName(v.Name), v.Service)
		}
	}
	for _, s := range in.Seed {
		if policy.ValidateName(s) != nil {
			return errors.New("seed: names of database services")
		}
	}
	if in.LoginUser == "" {
		if in.LoginPassword != "" {
			return errors.New("login_password: give a login_user too")
		}
		return nil
	}
	if err := proxyspec.ValidateLoginUser(in.LoginUser); err != nil {
		return err
	}
	if p := in.LoginPassword; p != "" && (len(p) < proxyspec.MinPassword || len(p) > proxyspec.MaxPassword || !utf8.ValidString(p)) {
		return fmt.Errorf("a password has %d to %d characters", proxyspec.MinPassword, proxyspec.MaxPassword)
	}
	return nil
}

// addressOK refuses a repository address before the request is recorded: one with a token
// in it must not reach the audit log.
func addressOK(provider, raw string) bool {
	if provider == "github" && !strings.Contains(raw, "://") {
		_, err := build.ValidGitHubRepo(raw)
		return err == nil
	}
	_, err := build.ParseRepoURL(raw)
	return err == nil
}

func shownName(s string) string {
	if len(s) > 48 {
		s = s[:48]
	}
	return strings.ToValidUTF8(s, "?")
}

// envVar is one variable in preview_settings.env: {service: [envVar]}, sealed.
type envVar struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Secret bool   `json:"secret"`
	Build  bool   `json:"build"`
}

// EnvAAD is the AAD of a project's sealed preview variables.
func EnvAAD(project int64) string {
	return "preview_settings/" + strconv.FormatInt(project, 10) + "/env"
}

var (
	braces      = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\{\{[^{}]*\}\}`) })
	placeholder = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^\{\{([a-z][a-z0-9-]*)\.([A-Za-z_][A-Za-z0-9_]*)\}\}$`)
	})
)

// baseService is one service of the project that is copied.
type baseService struct {
	name, image, repo, engine string
	address, login            bool
	vars, files               []string
}

func (s baseService) built() bool { return strings.HasPrefix(s.image, build.ImageHost+"/") }

func servicesOf(ctx context.Context, q querier, project int64) ([]baseService, error) {
	rows, err := q.QueryContext(ctx, `SELECT s.name, s.image_ref, ifnull(g.repo_url, ''), ifnull(db.engine, ''),
		EXISTS (SELECT 1 FROM domains d WHERE d.service_id = s.id),
		EXISTS (SELECT 1 FROM site_logins l WHERE l.service_id = s.id),
		ifnull(e.names_json, '[]'), ifnull(f.paths_json, '[]')
		FROM services s
		LEFT JOIN git_sources g ON g.service_id = s.id
		LEFT JOIN databases db ON db.service_id = s.id
		LEFT JOIN service_env_versions e ON e.id = s.env_version_id AND e.service_id = s.id
		LEFT JOIN service_file_versions f ON f.id = s.file_version_id AND f.service_id = s.id
		WHERE s.project_id = ? ORDER BY s.name`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []baseService
	for rows.Next() {
		var s baseService
		var vars, files string
		if err := rows.Scan(&s.name, &s.image, &s.repo, &s.engine, &s.address, &s.login, &vars, &files); err != nil {
			return nil, err
		}
		var vs []struct {
			Name string `json:"name"`
		}
		var fs []struct {
			Path string `json:"path"`
		}
		if json.Unmarshal([]byte(vars), &vs) != nil || json.Unmarshal([]byte(files), &fs) != nil {
			return nil, errors.New("previews: the stored names cannot be read")
		}
		for _, v := range vs {
			s.vars = append(s.vars, v.Name)
		}
		for _, f := range fs {
			s.files = append(s.files, f.Path)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// storedRepo is what a repository is stored and compared as.
type storedRepo struct {
	url, host, path string
	installation    int64 // github only
}

func (r storedRepo) key() string { return webhook.RepoKey(r.url) }

// repository reads the address of the input. The GitHub installation is looked up here,
// outside any transaction: it is a network call.
func (d Deps) repository(ctx context.Context, in SettingsIn) (storedRepo, error) {
	raw := in.Repository
	if in.Provider == "github" && !strings.Contains(raw, "://") {
		raw = "https://github.com/" + raw
	}
	parsed, err := build.ParseRepoURL(raw)
	if err != nil {
		return storedRepo{}, actions.InvalidInput("repository: %v", err)
	}
	r := storedRepo{url: raw, host: parsed.HostKey(), path: strings.TrimSuffix(strings.Trim(parsed.Path, "/"), ".git")}
	if in.Provider != "github" {
		return r, nil
	}
	name, err := build.ValidGitHubRepo(r.path)
	if err != nil || r.host != "github.com" {
		return storedRepo{}, actions.InvalidInput("repository: a repository on github.com, as owner/name")
	}
	r.path = strings.ToLower(name)
	r.url = "https://github.com/" + r.path
	if d.Installation == nil {
		return storedRepo{}, actions.Conflict("no GitHub App is connected: connect one in Settings › Builds first")
	}
	if r.installation, err = d.Installation(ctx, r.path); err != nil {
		return storedRepo{}, actions.Conflict("the GitHub App cannot reach %s: connect the app in Settings › Builds and install it on the repository", r.path)
	}
	return r, nil
}

// token is a stored git token by name, for the repository's host.
func token(ctx context.Context, tx *sql.Tx, field, name, host string) (any, error) {
	if name == "" {
		return nil, nil
	}
	var id int64
	var at string
	err := tx.QueryRowContext(ctx, `SELECT id, host FROM git_credentials WHERE name = ?`, name).Scan(&id, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, actions.NotFound("%s: no git token of that name", field)
	}
	if err != nil {
		return nil, err
	}
	if at != host {
		return nil, actions.InvalidInput("%s: the token is for %s, and the repository is on %s", field, at, host)
	}
	return id, nil
}

// tokensApart keeps the tokens that fetch and the tokens that send statuses apart, over
// the sources of services and of previews: a build file can read what it was fetched with.
func tokensApart(ctx context.Context, tx *sql.Tx, project int64, fetch, status any) error {
	var shared bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM git_sources WHERE status_credential_id = ?1 OR credential_id = ?2)
		OR EXISTS (SELECT 1 FROM preview_settings WHERE project_id <> ?3 AND (status_credential_id = ?1 OR credential_id = ?2))`,
		fetch, status, project).Scan(&shared); err != nil {
		return err
	}
	if shared || fetch != nil && fetch == status {
		return actions.InvalidInput("a build can read the token it fetches with; store the status token separately")
	}
	return nil
}

// variables builds the list to store from the input and the stored one, and checks every
// value and placeholder against the project's services.
func (d Deps) variables(ctx context.Context, tx *sql.Tx, project int64, in []VarIn, services []baseService) (map[string][]envVar, error) {
	byName := map[string]baseService{}
	for _, s := range services {
		byName[s.name] = s
	}
	var kept map[string][]envVar
	out := map[string][]envVar{}
	for _, v := range in {
		if _, ok := byName[v.Service]; !ok {
			return nil, actions.InvalidInput("variables: this project has no service %s", v.Service)
		}
		next := envVar{Name: v.Name, Value: v.Value, Secret: v.Secret, Build: v.Build}
		if v.Keep {
			if kept == nil {
				var err error
				if kept, err = d.openEnv(ctx, tx, project); err != nil {
					return nil, err
				}
			}
			i := slices.IndexFunc(kept[v.Service], func(k envVar) bool { return k.Name == v.Name })
			if i < 0 {
				return nil, actions.Conflict("variable %s of %s has no stored value to keep: give it again", v.Name, v.Service)
			}
			if kept[v.Service][i].Secret && !v.Secret {
				return nil, actions.InvalidInput("variable %s of %s: a secret cannot be kept as a plain variable", v.Name, v.Service)
			}
			next.Value = kept[v.Service][i].Value
		}
		if next.Value == "" {
			continue // not set
		}
		for _, found := range braces().FindAllString(next.Value, -1) {
			m := placeholder().FindStringSubmatch(found)
			var db baseService
			if m != nil {
				db = byName[m[1]]
			}
			if m == nil || db.engine == "" || !slices.Contains(db.vars, m[2]) {
				return nil, actions.InvalidInput("variable %s of %s: {{service.NAME}} names a variable of a database service of this project, and nothing else stands in braces", v.Name, v.Service)
			}
		}
		out[v.Service] = append(out[v.Service], next)
	}
	for service, list := range out {
		check := make([]policy.EnvVar, len(list))
		for i, v := range list {
			check[i] = policy.EnvVar{Name: v.Name, Value: v.Value, Secret: v.Secret}
		}
		if err := policy.ValidateEnvSet(check); err != nil {
			return nil, actions.InvalidInput("variables of %s: %v", service, err)
		}
	}
	return out, nil
}

// openEnv is the stored variables; none when there are none.
func (d Deps) openEnv(ctx context.Context, q querier, project int64) (map[string][]envVar, error) {
	var ct []byte
	err := q.QueryRowContext(ctx, `SELECT env FROM preview_settings WHERE project_id = ?`, project).Scan(&ct)
	if errors.Is(err, sql.ErrNoRows) || err == nil && ct == nil {
		return map[string][]envVar{}, nil
	}
	if err != nil {
		return nil, err
	}
	pt, err := d.Box.Open(EnvAAD(project), ct)
	if err != nil {
		return nil, actions.Conflict("the stored preview variables cannot be read with this master key: give them again")
	}
	out := map[string][]envVar{}
	if err := json.Unmarshal(pt, &out); err != nil {
		return nil, errors.New("previews: the stored variables are not readable")
	}
	return out, nil
}

// onEnrolled refuses what cannot be on an enrolled server: a database, and an image that
// only the panel's server has. With forks also an image that needs a stored password, which
// never goes to that server.
func onEnrolled(ctx context.Context, q querier, server, repoKey string, forks bool, services []baseService) error {
	for _, s := range services {
		switch {
		case s.engine != "":
			return actions.Conflict("previews cannot run on %s: the database %s cannot be on an enrolled server", server, s.name)
		case s.repo != "" && webhook.RepoKey(s.repo) != repoKey:
			return actions.Conflict("previews cannot run on %s: service %s is built from another repository, so its image is only on the panel's server", server, s.name)
		case s.repo == "" && s.built():
			return actions.Conflict("previews cannot run on %s: service %s runs an uploaded build, which is only on the panel's server", server, s.name)
		}
		if !forks || s.repo != "" {
			continue
		}
		ref, err := policy.ParseRef(s.image)
		if err != nil {
			return actions.Conflict("previews of forks cannot run on %s: the image of service %s cannot be read", server, s.name)
		}
		var needs bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM registries WHERE host = ? AND secret IS NOT NULL)`, policy.RegistryKeyOfRef(ref)).Scan(&needs); err != nil {
			return err
		}
		if needs {
			return actions.Conflict("previews of forks cannot run on %s: the image of service %s needs a stored password, which never goes to that server", server, s.name)
		}
	}
	return nil
}

// settingsSet saves the settings. Every check is in the transaction that writes them.
func (d Deps) settingsSet(ctx context.Context, actor actions.Actor, in SettingsIn) (SettingsSetOut, error) {
	user, err := strconv.ParseInt(actor.ID(), 10, 64)
	if err != nil {
		return SettingsSetOut{}, actions.Unavailable("who is signed in could not be read")
	}
	if in.Provider == "" {
		return d.switchOff(ctx, in.Project)
	}
	if d.Box == nil {
		return SettingsSetOut{}, actions.Unavailable("the master key is not loaded, so nothing can be sealed")
	}
	repo, err := d.repository(ctx, in)
	if err != nil {
		return SettingsSetOut{}, err
	}
	base, err := domains.ParseName(in.BaseDomain) // previews get public certificates
	if err != nil {
		return SettingsSetOut{}, actions.InvalidInput("base_domain: %v", err)
	}
	var panelID string
	if in.Forks && d.PanelDockerID != nil {
		panelID, _ = d.PanelDockerID(ctx) // empty refuses the server
	}
	var hash string
	if in.LoginPassword != "" {
		if hash, err = proxyspec.HashPassword(in.LoginPassword); err != nil {
			return SettingsSetOut{}, err
		}
	}
	var hookSecret string
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		hookSecret = ""
		var project int64
		var name string
		var environmentOf sql.NullString
		var preview bool
		err := tx.QueryRowContext(ctx, `SELECT id, name, environment_of, EXISTS (SELECT 1 FROM previews WHERE project_id = projects.id) FROM projects WHERE name = ?`, in.Project).
			Scan(&project, &name, &environmentOf, &preview)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return actions.NotFound("no project %s", in.Project)
		case err != nil:
			return err
		case preview:
			return actions.Conflict("%s is a preview: previews are set up on the project it copies", name)
		case environmentOf.Valid:
			return actions.Conflict("%s is an environment of %s: previews copy a project that is not an environment", name, environmentOf.String)
		}
		if yes, err := FromTemplate(ctx, tx, name); err != nil {
			return err
		} else if yes {
			return actions.Conflict("%s was made from a template, so it has no previews: a preview starts with an empty database, and its first visitor could claim the first account", name)
		}

		// Another repository: pull request numbers would collide.
		var openElsewhere bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM previews WHERE base_project = ? AND state <> 'closed'
			AND (provider <> ? OR lower(status_host || '/' || status_repo) <> ?))`, name, in.Provider, repo.key()).Scan(&openElsewhere); err != nil {
			return err
		}
		if openElsewhere {
			return actions.Conflict("previews of another repository are still open for %s: remove them first, because pull request numbers would collide", name)
		}

		var oldLoginUser, oldHash, public sql.NullString
		var oldSecret []byte
		var oldRepo, oldProvider, oldCompose string
		err = tx.QueryRowContext(ctx, `SELECT repo_url, provider, login_user, login_hash, hook_public_id, hook_secret, ifnull(compose_path, '') FROM preview_settings WHERE project_id = ?`, project).
			Scan(&oldRepo, &oldProvider, &oldLoginUser, &oldHash, &public, &oldSecret, &oldCompose)
		fresh := errors.Is(err, sql.ErrNoRows)
		if err != nil && !fresh {
			return err
		}

		services, err := servicesOf(ctx, tx, project)
		if err != nil {
			return err
		}
		var server, wildcard, installation, githubRepo, compose, loginUser, loginHash any
		if in.Server != "" {
			stored, err := checkServer(ctx, tx, in.Server, panelID, in.Forks)
			if err != nil {
				return err
			}
			if err := onEnrolled(ctx, tx, stored, repo.key(), in.Forks, services); err != nil {
				return err
			}
			server = stored
		}

		shared, err := SharedSite(ctx, tx, base.ASCII)
		if err != nil {
			return err
		}
		switch {
		case shared == "":
		case in.Forks:
			return actions.Conflict("with forks, previews need a domain of their own: %s shares it with %s, and code in a preview could read and set its cookies", base.ASCII, shared)
		case !in.SharedSiteOK:
			return actions.Conflict("code in a preview under %s can read and set cookies of %s: use a domain of its own, or accept it (shared_site_ok)", base.ASCII, shared)
		}
		if in.UseWildcard {
			var id int64
			var on sql.NullString
			err := tx.QueryRowContext(ctx, `SELECT d.id, j.server_name FROM domains d JOIN services s ON s.id = d.service_id JOIN projects j ON j.id = s.project_id WHERE d.name = ?`, "*."+base.ASCII).Scan(&id, &on)
			if errors.Is(err, sql.ErrNoRows) {
				return actions.Conflict("there is no stored certificate for *.%s: add that wildcard domain first, or leave use_wildcard off", base.ASCII)
			}
			if err != nil {
				return err
			}
			want, _ := server.(string)
			if !strings.EqualFold(on.String, want) {
				return actions.Conflict("the wildcard *.%s is on another server than the previews", base.ASCII)
			}
			wildcard = id
		}

		vars, err := d.variables(ctx, tx, project, in.Variables, services)
		if err != nil {
			return err
		}
		var sealed []byte
		names := map[string][]string{}
		if len(vars) > 0 {
			pt, err := json.Marshal(vars)
			if err != nil {
				return err
			}
			if sealed, err = d.Box.Seal(EnvAAD(project), pt); err != nil {
				return err
			}
			for service, list := range vars {
				for _, v := range list {
					names[service] = append(names[service], v.Name)
				}
			}
		}
		namesJSON, _ := json.Marshal(names)

		if in.LoginUser != "" {
			switch {
			case hash != "":
				loginUser, loginHash = in.LoginUser, hash
			case oldHash.Valid && oldLoginUser.String == in.LoginUser:
				loginUser, loginHash = in.LoginUser, oldHash.String
			default:
				return actions.InvalidInput("login_password: a new login needs one")
			}
		}
		for _, want := range in.Seed {
			i := slices.IndexFunc(services, func(s baseService) bool { return s.name == want })
			if i < 0 || !slices.Contains([]string{"postgres", "mysql", "redis", "mongodb"}, services[i].engine) {
				return actions.InvalidInput("seed: %s is not a PostgreSQL, MySQL, Redis or MongoDB service of this project", want)
			}
		}
		if len(in.Seed) > 0 && loginUser == nil {
			for _, s := range services {
				if s.address && !s.login {
					return actions.Conflict("previews with a copy of a database need a password: service %s has an address and no site login, so set a preview login", s.name)
				}
			}
		}

		if len(in.Seed) > 0 {
			limit := in.MemoryMB
			if limit == 0 {
				limit = defaultMemory
			}
			total, _, err := previewMemoryMB(ctx, tx, project, limit, in.ComposePath != "")
			if err != nil {
				return err
			}
			serverName, _ := server.(string)
			have, err := serverMemoryBytes(ctx, tx, serverName, d.HostMemory)
			if err != nil {
				return err
			}
			if reason := tooSmall(total, have); reason != "" {
				return actions.Conflict("%s", reason)
			}
		}

		moved := (oldProvider != in.Provider || webhook.RepoKey(oldRepo) != repo.key())
		var fetch, status any
		if in.Provider == "github" {
			installation, githubRepo = repo.installation, repo.path
		} else {
			if fetch, err = token(ctx, tx, "credential", in.Credential, repo.host); err != nil {
				return err
			}
			if status, err = token(ctx, tx, "status_credential", in.StatusCredential, repo.host); err != nil {
				return err
			}
			if err := tokensApart(ctx, tx, project, fetch, status); err != nil {
				return err
			}
		}
		// The webhook: made when there is none, or its secret was lost.
		var hookID, hookSealed any
		if in.Provider != "github" {
			hookID, hookSealed = public.String, oldSecret
			// Whoever runs the old host knows the old secret.
			if !public.Valid || oldSecret == nil || moved {
				id, secret, ct, err := d.newHook(public.String)
				if err != nil {
					return err
				}
				hookID, hookSealed, hookSecret = id, ct, secret
			}
		}
		if in.ComposePath != "" {
			compose = in.ComposePath
		}
		seed, _ := json.Marshal(append([]string{}, in.Seed...))
		or := func(v, def int) int {
			if v == 0 {
				return def
			}
			return v
		}
		// Closed previews of another repository, or of an earlier project of this name, would
		// take the numbers of the new one's pull requests.
		if moved {
			if _, err := tx.ExecContext(ctx, `DELETE FROM previews WHERE base_project = ? AND state = 'closed' AND project_id IS NULL`, name); err != nil {
				return err
			}
		}
		now := d.stamp()
		// A file read from another path or repository is not this one's.
		if !fresh && (oldRepo != repo.url || oldCompose != in.ComposePath) {
			if _, err := tx.ExecContext(ctx, `UPDATE previews SET read_sha = NULL, compose_file = NULL, updated_at = ? WHERE base_project = ? AND state NOT IN ('closed', 'removing')`, now, name); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO preview_settings(project_id, enabled, enabled_by, provider, repo_url, github_installation, github_repo, credential_id, status_credential_id,
				compose_path, server_name, base_domain, wildcard_id, shared_site_ok, forks, max_open, max_age_days, memory_mb, cpus_milli, env, env_names_json, seed_json,
				login_user, login_hash, hook_public_id, hook_secret, created_at, updated_at)
			VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?14, ?15, ?16, ?17, ?18, ?19, ?20, ?21, ?22, ?23, ?24, ?25, ?26, ?27, ?27)
			ON CONFLICT(project_id) DO UPDATE SET enabled = ?2, enabled_by = ?3, provider = ?4, repo_url = ?5, github_installation = ?6, github_repo = ?7, credential_id = ?8,
				status_credential_id = ?9, compose_path = ?10, server_name = ?11, base_domain = ?12, wildcard_id = ?13, shared_site_ok = ?14, forks = ?15, max_open = ?16,
				max_age_days = ?17, memory_mb = ?18, cpus_milli = ?19, env = ?20, env_names_json = ?21, seed_json = ?22, login_user = ?23, login_hash = ?24,
				hook_public_id = ?25, hook_secret = ?26, updated_at = ?27,
				hook_last_used_at = CASE WHEN ?28 THEN NULL ELSE hook_last_used_at END`,
			project, in.Enabled, user, in.Provider, repo.url, installation, githubRepo, fetch, status,
			compose, server, base.ASCII, wildcard, in.SharedSiteOK && shared != "", in.Forks, or(in.MaxOpen, defaultMaxOpen), or(in.MaxAgeDays, defaultMaxAge),
			or(in.MemoryMB, defaultMemory), or(in.CPUsMilli, defaultCPUs), sealed, string(namesJSON), string(seed), loginUser, loginHash, hookID, hookSealed, now, moved)
		return err
	})
	if err != nil {
		return SettingsSetOut{}, err
	}
	// max_open may have been raised: previews that wait for a place are looked at again.
	d.settleWaiting(context.WithoutCancel(ctx), in.Project)
	out, err := d.settingsGet(ctx, ProjectIn{Project: in.Project})
	if err != nil {
		return SettingsSetOut{}, err
	}
	return SettingsSetOut{SettingsOut: out, HookSecret: hookSecret}, nil
}

func (d Deps) settleWaiting(ctx context.Context, project string) {
	if d.Settle == nil {
		return
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT id FROM previews WHERE base_project = ? AND state = 'limit' ORDER BY created_at, id`, project)
	if err != nil {
		d.log().Warn("previews that wait for a place could not be listed", "err", agent.CleanText(err.Error(), 200))
		return
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			break
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		d.log().Warn("previews that wait for a place could not be listed", "err", agent.CleanText(err.Error(), 200))
		return
	}
	for _, id := range ids {
		if err := d.Settle(ctx, id); err != nil {
			d.log().Warn("a preview could not be moved on", "preview", id, "err", agent.CleanText(err.Error(), 200))
		}
	}
}

// switchOff makes no new previews. Open ones run until they are closed or too old.
func (d Deps) switchOff(ctx context.Context, project string) (SettingsSetOut, error) {
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE preview_settings SET enabled = 0, updated_at = ? WHERE project_id = (SELECT id FROM projects WHERE name = ?)`, d.stamp(), project)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return cmpErr(err, actions.NotFound("previews are not set up for %s", project))
		}
		return nil
	})
	if err != nil {
		return SettingsSetOut{}, err
	}
	out, err := d.settingsGet(ctx, ProjectIn{Project: project})
	return SettingsSetOut{SettingsOut: out}, err
}

func cmpErr(err, otherwise error) error {
	if err != nil {
		return err
	}
	return otherwise
}

// ProjectIn names a project.
type ProjectIn struct {
	Project string `json:"project"`
}

// Validate implements actions.Validator.
func (in ProjectIn) Validate() error { return validProject(in.Project) }

// VarOut is a stored variable, without its value.
type VarOut struct {
	Service string `json:"service"`
	Name    string `json:"name"`
	Secret  bool   `json:"secret"`
	Build   bool   `json:"build"`
	// Lost: the value is gone (the master key was reset); give it again.
	Lost bool `json:"lost,omitempty"`
}

// ServiceOut is one service of the project, for the form: the names it uses today and what
// a preview does not copy.
type ServiceOut struct {
	Name       string   `json:"name"`
	Database   string   `json:"database,omitempty" doc:"the engine of a database service"`
	Variables  []string `json:"variables"`
	Files      []string `json:"files" doc:"config files, which are not copied"`
	HasAddress bool     `json:"has_address"`
	HasLogin   bool     `json:"has_login"`
}

// HookOut is the preview webhook of a GitLab, Gitea or Forgejo project.
type HookOut struct {
	Path       string `json:"path"`
	HasSecret  bool   `json:"has_secret"`
	LastUsedAt string `json:"last_used_at,omitempty"`
}

// SettingsOut is what previews.settings_get answers.
type SettingsOut struct {
	Project          string       `json:"project"`
	Configured       bool         `json:"configured"`
	Enabled          bool         `json:"enabled"`
	Provider         string       `json:"provider,omitempty"`
	Repository       string       `json:"repository,omitempty"`
	Credential       string       `json:"credential,omitempty"`
	StatusCredential string       `json:"status_credential,omitempty"`
	ComposePath      string       `json:"compose_path,omitempty"`
	Server           string       `json:"server,omitempty"`
	BaseDomain       string       `json:"base_domain,omitempty"`
	UseWildcard      bool         `json:"use_wildcard"`
	SharedSiteOK     bool         `json:"shared_site_ok"`
	Forks            bool         `json:"forks"`
	MaxOpen          int          `json:"max_open"`
	MaxAgeDays       int          `json:"max_age_days"`
	MemoryMB         int          `json:"memory_mb"`
	CPUsMilli        int          `json:"cpus_milli"`
	Variables        []VarOut     `json:"variables"`
	Seed             []string     `json:"seed"`
	LoginUser        string       `json:"login_user,omitempty"`
	Hook             *HookOut     `json:"hook,omitempty"`
	Services         []ServiceOut `json:"services"`
	PreviewMemoryMB  int          `json:"preview_memory_mb,omitempty" doc:"what one preview may use in all: every container's limit added up, with the floor of each database"`
	ServerMemory     int64        `json:"server_memory_bytes,omitempty" doc:"the memory of the server previews run on, when known"`
	OpenPreviews     int          `json:"open_previews"`
	// WaitingFull: 20 previews wait, so newer pull requests were or will be left out.
	WaitingFull bool `json:"waiting_full"`
	// Notice is what the page has to say about the GitHub App.
	Notice string `json:"notice,omitempty"`
}

// SettingsSetOut is what previews.settings_set answers.
type SettingsSetOut struct {
	SettingsOut
	// HookSecret is answered once, when a webhook's secret is made.
	HookSecret string `json:"hook_secret,omitempty" sd:"secret"`
}

// noPullEvent is said until a pull request event from GitHub has made or changed a row.
const noPullEvent = "No pull request event has made or changed a preview yet. If pull requests should have, check this: a GitHub App that was connected before previews existed has to be changed on GitHub: " +
	"in the app's settings, under Permissions & events, set the repository permission Pull requests to Read-only, subscribe to the event Pull request and save. " +
	"Then every installation has to accept the new permission (GitHub asks its owner). A new app has both already."

func (d Deps) settingsGet(ctx context.Context, in ProjectIn) (SettingsOut, error) {
	q := d.DB.R
	out := SettingsOut{Variables: []VarOut{}, Seed: []string{}, Services: []ServiceOut{},
		MaxOpen: defaultMaxOpen, MaxAgeDays: defaultMaxAge, MemoryMB: defaultMemory, CPUsMilli: defaultCPUs}
	var project int64
	var runs sql.NullString
	err := q.QueryRowContext(ctx, `SELECT id, name, server_name FROM projects WHERE name = ?`, in.Project).Scan(&project, &out.Project, &runs)
	if errors.Is(err, sql.ErrNoRows) {
		return out, actions.NotFound("no project %s", in.Project)
	}
	if err != nil {
		return out, err
	}
	services, err := servicesOf(ctx, q, project)
	if err != nil {
		return out, err
	}
	for _, s := range services {
		out.Services = append(out.Services, ServiceOut{Name: s.name, Database: s.engine, HasAddress: s.address, HasLogin: s.login,
			Variables: append([]string{}, s.vars...), Files: append([]string{}, s.files...)})
	}

	var envNames, seed string
	var credential, statusCredential, compose, server, loginUser, public, lastUsed sql.NullString
	var wildcard sql.NullInt64
	var hasSecret bool
	err = q.QueryRowContext(ctx, `SELECT x.enabled, x.provider, x.repo_url, c.name, sc.name, x.compose_path, x.server_name, x.base_domain, x.wildcard_id, x.shared_site_ok,
		x.forks, x.max_open, x.max_age_days, x.memory_mb, x.cpus_milli, x.env_names_json, x.seed_json, x.login_user, x.hook_public_id, x.hook_secret IS NOT NULL, x.hook_last_used_at
		FROM preview_settings x LEFT JOIN git_credentials c ON c.id = x.credential_id LEFT JOIN git_credentials sc ON sc.id = x.status_credential_id
		WHERE x.project_id = ?`, project).
		Scan(&out.Enabled, &out.Provider, &out.Repository, &credential, &statusCredential, &compose, &server, &out.BaseDomain, &wildcard, &out.SharedSiteOK,
			&out.Forks, &out.MaxOpen, &out.MaxAgeDays, &out.MemoryMB, &out.CPUsMilli, &envNames, &seed, &loginUser, &public, &hasSecret, &lastUsed)
	if errors.Is(err, sql.ErrNoRows) {
		return out, d.serverMemory(ctx, "", &out)
	}
	if err != nil {
		return out, err
	}
	out.Configured = true
	out.Credential, out.StatusCredential, out.ComposePath, out.Server, out.LoginUser = credential.String, statusCredential.String, compose.String, server.String, loginUser.String
	out.UseWildcard = wildcard.Valid
	if json.Unmarshal([]byte(seed), &out.Seed) != nil {
		return out, errors.New("previews: the stored databases cannot be read")
	}
	if public.Valid {
		out.Hook = &HookOut{Path: hookPathPrefix + public.String, HasSecret: hasSecret, LastUsedAt: lastUsed.String}
	}
	// The flags are in the sealed document; only names leave it.
	var names map[string][]string
	if json.Unmarshal([]byte(envNames), &names) != nil {
		return out, errors.New("previews: the stored names cannot be read")
	}
	stored := map[string][]envVar{}
	if d.Box != nil {
		if opened, err := d.openEnv(ctx, q, project); err == nil {
			stored = opened
		}
	}
	for _, s := range services {
		for _, name := range names[s.name] {
			v := VarOut{Service: s.name, Name: name, Lost: true, Secret: true}
			if i := slices.IndexFunc(stored[s.name], func(k envVar) bool { return k.Name == name }); i >= 0 {
				k := stored[s.name][i]
				v.Secret, v.Build, v.Lost = k.Secret, k.Build, false
			}
			out.Variables = append(out.Variables, v)
		}
	}
	var waiting int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE state <> 'closed'), count(*) FILTER (WHERE state IN ('waiting', 'limit')) FROM previews WHERE base_project = ?`, out.Project).
		Scan(&out.OpenPreviews, &waiting); err != nil {
		return out, err
	}
	out.WaitingFull = waiting >= maxWaiting
	if out.Provider == "github" && !lastUsed.Valid {
		out.Notice = noPullEvent
	}
	if out.PreviewMemoryMB, _, err = previewMemoryMB(ctx, q, project, out.MemoryMB, out.ComposePath != ""); err != nil {
		return out, err
	}
	return out, d.serverMemory(ctx, out.Server, &out)
}

func (d Deps) serverMemory(ctx context.Context, server string, out *SettingsOut) (err error) {
	out.ServerMemory, err = serverMemoryBytes(ctx, d.DB.R, server, d.HostMemory)
	return err
}

// Register adds the previews.* actions that a person or a webhook runs. It panics on a missing database.
func Register(r *actions.Registry, d Deps) {
	if d.DB == nil {
		panic("previews: Register needs a database")
	}
	actions.Register(r, actions.Def[ProjectIn, SettingsOut]{
		Name: "previews.settings_get", Summary: "The preview settings of a project: names of variables, never their values.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Execute: func(ctx context.Context, _ actions.Call, in ProjectIn) (SettingsOut, error) {
			return d.settingsGet(ctx, in)
		},
	})
	actions.Register(r, actions.Def[SettingsIn, SettingsSetOut]{
		Name: "previews.settings_set", Summary: "Set up previews of a project's pull requests, or switch them off. A preview runs the code of a branch: needs fresh two-factor confirmation.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in SettingsIn) string { return in.Project },
		Execute: func(ctx context.Context, c actions.Call, in SettingsIn) (SettingsSetOut, error) {
			return d.settingsSet(ctx, c.Actor, in)
		},
	})
	actions.Register(r, actions.Def[HookResetIn, HookResetOut]{
		Name: "previews.hook_reset", Summary: "Replace the secret of a project's preview webhook. The old one stops working at once.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in HookResetIn) string { return in.Project },
		Execute: func(ctx context.Context, _ actions.Call, in HookResetIn) (HookResetOut, error) {
			return d.hookReset(ctx, in)
		},
	})
	actions.Register(r, actions.Def[webhook.PullInput, EventOut]{
		Name: webhook.PullAction, Summary: "A verified pull request event of a project with previews.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, WebhookAllowed: true, WebhookOnly: true,
		Target: func(in webhook.PullInput) string { return in.Project },
		Execute: func(ctx context.Context, _ actions.Call, in webhook.PullInput) (EventOut, error) {
			return d.event(ctx, in)
		},
	})
	actions.Register(r, actions.Def[ListIn, ListOut]{
		Name: "previews.list", Summary: "The previews of pull requests: number, state, fork, commit and address.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in ListIn) (ListOut, error) { return d.list(ctx, in) },
	})
	actions.Register(r, actions.Def[NumberIn, ComposeDiffOut]{
		Name: "previews.compose_diff", Summary: "What the Compose file at a preview's commit changes: services, images, commands, ports, volumes and limits; of variables only the names. The texts are written by whoever opened the pull request.",
		// "The value differs" answers a guess, so reading leaves a trace.
		Risk: actions.RiskRead, Scope: actions.ScopeWrite, AuditRead: true,
		Target: func(in NumberIn) string { return in.name() },
		// Which file was read, so that a row of guesses can be seen.
		AuditExtra: d.readCommit,
		Execute: func(ctx context.Context, c actions.Call, in NumberIn) (ComposeDiffOut, error) {
			return d.composeDiff(ctx, r, c, in)
		},
	})
	actions.Register(r, actions.Def[ApproveIn, PreviewOut]{
		Name: "previews.approve", Summary: "Allow one commit of a fork's or bot's pull request to be built and run. Needs fresh two-factor confirmation.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in ApproveIn) string { return NumberIn{in.Project, in.Number}.name() },
		Execute: func(ctx context.Context, c actions.Call, in ApproveIn) (PreviewOut, error) {
			return d.approve(ctx, c.Actor, in)
		},
	})
	actions.Register(r, actions.Def[NumberIn, PreviewOut]{
		Name: "previews.rebuild", Summary: "Build and deploy a preview's commit again.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite,
		Target:  func(in NumberIn) string { return in.name() },
		Execute: func(ctx context.Context, _ actions.Call, in NumberIn) (PreviewOut, error) { return d.rebuild(ctx, in) },
	})
	actions.Register(r, actions.Def[NumberIn, PreviewOut]{
		Name: "previews.remove", Summary: "Remove a preview with its services and volumes.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin,
		Target:  func(in NumberIn) string { return in.name() },
		Execute: func(ctx context.Context, _ actions.Call, in NumberIn) (PreviewOut, error) { return d.remove(ctx, in) },
	})
}
