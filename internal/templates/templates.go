// Package templates installs and updates apps from the catalog that comes with ServerDock
// (plan 0044, E). A template is a Compose file and what a file cannot say; it is applied
// by the Compose package, so it can do nothing a pasted file cannot.
package templates

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/compose"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Ref names one version of a template, as compose_stacks records it.
type Ref struct{ Name, Version string }

// Deps is what the template actions need.
type Deps struct {
	compose.Deps
	// Files is the catalog. It is read when it is asked for.
	Files fs.FS
}

// ListOut is the output of templates.list.
type ListOut struct {
	Templates []*Template `json:"templates"`
	// Installed are the projects that came from a template.
	Installed []Installed `json:"installed"`
}

// Installed is one project that came from a template.
type Installed struct {
	Project  string `json:"project"`
	Template string `json:"template"`
	Version  string `json:"version" doc:"of the template, as applied last"`
	Account  string `json:"account" doc:"unclaimed, claimed, or empty for a generated password"`
}

// GetIn is the input of templates.get.
type GetIn struct {
	Template string `json:"template" doc:"the template's id, as templates.list gives it"`
}

// Validate implements actions.Validator.
func (in GetIn) Validate() error {
	if !idPattern.MatchString(in.Template) {
		return errors.New("template: not a template's id")
	}
	return nil
}

// InstallIn is the input of templates.install.
type InstallIn struct {
	Template string `json:"template"`
	Project  string `json:"project" doc:"the name of a new project: the template's services are made in it"`
	Domain   string `json:"domain,omitempty" doc:"the app's address; needed when the app needs HTTPS"`
	// The site login is made before the domain, for an app whose first account is nobody's
	// yet or has a known password.
	LoginUser     string `json:"login_user,omitempty" doc:"with a domain, for a template whose first account is setup or default: the name of the login in front of the app"`
	LoginPassword string `json:"login_password,omitempty" sd:"secret" doc:"its password, 8 to 256 characters"`
	Deploy        bool   `json:"deploy,omitempty" doc:"queue the deploys, with the images that were tested for this template"`
}

// Validate implements actions.Validator. It never echoes a value.
func (in InstallIn) Validate() error {
	if err := (GetIn{Template: in.Template}).Validate(); err != nil {
		return err
	}
	if err := policy.ValidateName(in.Project); err != nil {
		return fmt.Errorf("project: %w", err)
	}
	// Before anything is made: a name that domains.add refuses would leave half an install.
	if in.Domain != "" {
		if _, err := domains.ParseDomainName(in.Domain); err != nil {
			return errors.New("domain: the domain name isn't valid")
		}
	}
	if (in.LoginUser == "") != (in.LoginPassword == "") {
		return errors.New("login_user and login_password: give both or neither")
	}
	if in.LoginUser != "" {
		if err := proxyspec.ValidateLoginUser(in.LoginUser); err != nil {
			return err
		}
		if err := proxyspec.ValidatePassword(in.LoginPassword); err != nil {
			return err
		}
	}
	return nil
}

// InstallOut is the output of templates.install.
type InstallOut struct {
	Project  string                    `json:"project"`
	Services []compose.DeployedService `json:"services" doc:"with the job of each queued deploy, or why there is none"`
	Account  string                    `json:"account" doc:"generated, or unclaimed: confirm with templates.claimed once the first account is yours"`
	Notice   string                    `json:"notice"`
}

// ProjectIn is the input of templates.claimed.
type ProjectIn struct {
	Project string `json:"project"`
}

// Validate implements actions.Validator.
func (in ProjectIn) Validate() error {
	if err := policy.ValidateName(in.Project); err != nil {
		return fmt.Errorf("project: %w", err)
	}
	return nil
}

// ClaimedOut is the output of templates.claimed.
type ClaimedOut struct {
	Project string `json:"project"`
	// Changed are the services whose settings changed and whose deploy was queued.
	Changed []string `json:"changed"`
	Notice  string   `json:"notice"`
}

// Register adds the template actions and the guard of unclaimed projects.
func Register(r *actions.Registry, d Deps) {
	if d.Registry == nil || d.Files == nil {
		panic("templates: Register needs the registry and the catalog")
	}
	r.SetGuard(d.guard)
	actions.Register(r, actions.Def[actions.None, ListOut]{
		Name: "templates.list", Summary: "List the apps ServerDock can install from its own catalog, with their licences, images and who can sign in first.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (ListOut, error) {
			all, err := Catalog(d.Files)
			if err != nil {
				return ListOut{}, err
			}
			out := ListOut{Templates: all, Installed: []Installed{}}
			if d.DB == nil {
				return out, nil
			}
			rows, err := d.DB.R.QueryContext(ctx, `SELECT p.name, c.template, ifnull(c.template_version, ''), ifnull(c.account, '')
				FROM compose_stacks c JOIN projects p ON p.id = c.project_id WHERE c.source = 'template' ORDER BY p.name`)
			if err != nil {
				return out, err
			}
			defer rows.Close()
			for rows.Next() {
				var one Installed
				if err := rows.Scan(&one.Project, &one.Template, &one.Version, &one.Account); err != nil {
					return out, err
				}
				one.Account = d.accountOf(one.Template, one.Account)
				out.Installed = append(out.Installed, one)
			}
			return out, rows.Err()
		},
	})
	actions.Register(r, actions.Def[GetIn, Template]{
		Name: "templates.get", Summary: "One template of the catalog.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead, Target: func(in GetIn) string { return in.Template },
		Execute: func(_ context.Context, _ actions.Call, in GetIn) (Template, error) {
			t, err := d.find(in.Template)
			if err != nil {
				return Template{}, err
			}
			return *t, nil
		},
	})
	actions.Register(r, actions.Def[InstallIn, InstallOut]{
		Name: "templates.install", Summary: "Make a new project from a template: its services, generated passwords and, with a domain, the address (behind a site login while the app's first account is nobody's). Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in InstallIn) string { return in.Project },
		Execute: d.install,
	})
	actions.Register(r, actions.Def[ProjectIn, ClaimedOut]{
		Name: "templates.claimed", Summary: "Confirm that the first account of an installed template is yours. Until then the project gets no open port, and no domain without a site login. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in ProjectIn) string { return in.Project },
		Execute: d.claimed,
	})
	d.registerUpdate(r)
}

func (d Deps) find(id string) (*Template, error) {
	all, err := Catalog(d.Files)
	if err != nil {
		return nil, err
	}
	for _, t := range all {
		if t.ID == id {
			return t, nil
		}
	}
	return nil, actions.NotFound("there is no template %s", id)
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// call runs an action as the same actor, with its own checks and audit row.
func (d Deps) call(ctx context.Context, c actions.Call, name string, in any) (any, error) {
	raw, err := marshal(in)
	if err != nil {
		return nil, err
	}
	res, err := d.Registry.Invoke(ctx, c.Actor, name, raw, actions.Options{RequestID: c.RequestID})
	if err != nil {
		return nil, err
	}
	return res.Out, nil
}

func (d Deps) install(ctx context.Context, c actions.Call, in InstallIn) (InstallOut, error) {
	var out InstallOut
	// An install finishes even when the browser leaves: a half of one could be open.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), installBound)
	defer cancel()
	if d.DB == nil || d.Box == nil {
		return out, actions.Unavailable("templates cannot be installed right now: the master key or the database is not available")
	}
	t, err := d.find(in.Template)
	if err != nil {
		return out, err
	}
	closed := t.FirstAccount.Kind != AccountGenerated
	switch {
	case t.Needs.HTTPS && in.Domain == "":
		return out, actions.InvalidInput("domain: %s needs HTTPS, so give its address", t.Name)
	case in.Domain != "" && closed && in.LoginUser == "":
		return out, actions.InvalidInput("login_user: %s starts without an account of yours, so the address opens only behind a site login", t.Name)
	}
	// An install that failed before its first service leaves an empty project of nobody.
	if err := d.dropEmpty(ctx, in.Project); err != nil {
		return out, err
	}
	var exists bool
	if err := d.DB.R.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM projects WHERE name = ?)`, in.Project).Scan(&exists); err != nil {
		return out, err
	}
	if exists {
		return out, actions.Conflict("the project %s exists already: a template is installed into a new one", in.Project)
	}
	vars, err := t.values(in.Domain, randomHex)
	if err != nil {
		return out, err
	}
	// The project is marked before its first service: whatever stops the install from here,
	// the guard holds it. The domain, the only way in, still comes last.
	from := compose.Origin{Source: compose.SourceTemplate, Template: t.ID, Version: t.Version}
	account := "generated"
	if closed {
		from.Account, account = "unclaimed", "unclaimed"
	}
	res, err := compose.Apply(deploy.WithPins(ctx, t.pins(in.Project)...), d.Deps, c,
		compose.StackIn{Project: in.Project, File: t.file, Variables: vars, Deploy: in.Deploy},
		from)
	if err != nil {
		return out, errors.Join(err, d.dropEmpty(ctx, in.Project))
	}
	out = InstallOut{Project: in.Project, Account: account, Services: res.Services}
	for _, db := range t.Databases {
		if _, err := d.call(ctx, c, "databases.register", map[string]any{"service": in.Project + "/" + db.Service}); err != nil {
			return InstallOut{}, actions.Conflict("the services of %s are saved, but %s could not be recorded as a database: %s", in.Project, db.Service, userText(err))
		}
	}
	if in.Domain != "" {
		web := in.Project + "/" + t.Web.Service
		partly := func(what string, err error) (InstallOut, error) {
			return InstallOut{}, actions.Conflict("the services of %s are saved, but %s failed: %s", in.Project, what, userText(err))
		}
		if closed {
			if _, err := d.call(ctx, c, "services.set_login", map[string]any{"service": web, "username": in.LoginUser, "password": in.LoginPassword}); err != nil {
				return partly("the site login", err)
			}
		}
		if _, err := d.call(ctx, c, "domains.add", map[string]any{"service": web, "name": in.Domain}); err != nil {
			return partly("the domain", err)
		}
	}
	out.Notice = res.Notice
	return out, nil
}

// pins are the tested digests of the template's images, for the deploys of one call.
func (t *Template) pins(project string) []deploy.Pin {
	out := make([]deploy.Pin, len(t.Images))
	for i, img := range t.Images {
		database := slices.ContainsFunc(t.Databases, func(d Database) bool { return d.Service == img.Service })
		// The app's own image may move to a new major version; a database's never.
		out[i] = deploy.Pin{Service: project + "/" + img.Service, Image: img.Image, Digest: img.Digest, Database: database, MajorOK: !database}
	}
	return out
}

// installBound is the longest an install runs once its caller has left.
const installBound = 10 * time.Minute

// dropEmpty removes a marked project that never got a service.
func (d Deps) dropEmpty(ctx context.Context, project string) error {
	return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM projects WHERE name = ? AND NOT EXISTS (SELECT 1 FROM services s WHERE s.project_id = projects.id)
			AND EXISTS (SELECT 1 FROM compose_stacks c WHERE c.project_id = projects.id AND c.source = 'template')`, project)
		return err
	})
}

// accountOf is the state of a project's first account as it is judged: a project of an app
// that has one to claim, and no mark, is unclaimed.
func (d Deps) accountOf(template, mark string) string {
	if mark != "" {
		return mark
	}
	if t, err := d.find(template); err == nil && t.FirstAccount.Kind != AccountGenerated {
		return "unclaimed"
	}
	return ""
}

func (d Deps) setAccount(ctx context.Context, project, from, to string) error {
	return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE compose_stacks SET account = ? WHERE source = 'template' AND ifnull(account, 'unclaimed') = ?
			AND project_id = (SELECT id FROM projects WHERE name = ?)`, to, from, project)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.Join(err, errors.New("no such mark to change"))
		}
		return nil
	})
}

func (d Deps) claimed(ctx context.Context, c actions.Call, in ProjectIn) (ClaimedOut, error) {
	out := ClaimedOut{Project: in.Project, Changed: []string{}}
	id, account, err := d.installed(ctx, in.Project)
	if err != nil {
		return out, err
	}
	if account != "unclaimed" {
		return out, actions.Conflict("%s has no first account to claim", in.Project)
	}
	t, err := d.find(id)
	if err != nil {
		return out, err
	}
	// A deploy that is under way froze the old settings: it would go live with them after
	// the account is marked as claimed.
	for _, s := range t.FirstAccount.Then {
		var busy bool
		if err := d.DB.R.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM deploys d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id
			WHERE p.name = ? AND s.name = ? AND d.status IN ('queued', 'running'))`, in.Project, s.Service).Scan(&busy); err != nil {
			return out, err
		}
		if busy {
			return out, actions.Conflict("%s/%s is being deployed: try again when that has finished", in.Project, s.Service)
		}
	}
	// The settings first: the mark stays when they cannot be saved, and pressing again
	// finishes.
	for _, s := range t.FirstAccount.Then {
		ref := in.Project + "/" + s.Service
		res, err := d.call(ctx, c, "services.env_get", map[string]any{"service": ref})
		if err != nil {
			return out, err
		}
		env, ok := res.(deploy.EnvGetOut)
		if !ok {
			return out, errors.New("templates: unexpected answer of services.env_get")
		}
		vars := []deploy.EnvVarIn{}
		for _, v := range env.Vars {
			one := deploy.EnvVarIn{Name: v.Name, Secret: v.Secret, Keep: v.Secret}
			if v.Value != nil {
				one.Value = *v.Value
			}
			if v.Name == s.Variable {
				one = deploy.EnvVarIn{Name: v.Name, Value: effectValues[s.Effect].after}
			}
			vars = append(vars, one)
		}
		if _, err := d.call(ctx, c, "services.env_set", deploy.EnvSetIn{Service: ref, BaseVersion: env.Version, Vars: vars}); err != nil {
			return out, err
		}
		var live bool
		if err := d.DB.R.QueryRowContext(ctx, `SELECT s.active_deploy_id IS NOT NULL FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, in.Project, s.Service).Scan(&live); err != nil {
			return out, err
		}
		if live {
			if _, err := d.call(ctx, c, "services.redeploy", map[string]any{"service": ref}); err != nil {
				return out, err
			}
			out.Changed = append(out.Changed, ref)
		}
	}
	if err := d.setAccount(ctx, in.Project, "unclaimed", "claimed"); err != nil {
		return out, err
	}
	out.Notice = "The project is an ordinary one now. The site login stays until you remove it."
	if len(out.Changed) > 0 {
		out.Notice += " The changed settings apply once the queued deploys have succeeded: wait for that before you remove it."
	}
	return out, nil
}

// installed says which template a project came from and whether its account is claimed.
func (d Deps) installed(ctx context.Context, project string) (template, account string, err error) {
	var acc sql.NullString
	err = d.DB.R.QueryRowContext(ctx, `SELECT c.template, c.account FROM compose_stacks c JOIN projects p ON p.id = c.project_id WHERE p.name = ? AND c.source = 'template'`, project).Scan(&template, &acc)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", actions.NotFound("%s was not installed from a template", project)
	}
	return template, d.accountOf(template, acc.String), err
}
