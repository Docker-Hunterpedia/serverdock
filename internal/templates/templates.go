// Package templates installs and updates apps from the catalog that comes with ServerDock
// (plan 0044, E). A template is a Compose file and what a file cannot say; it is applied
// by the Compose package, so it can do nothing a pasted file cannot.
package templates

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/compose"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Ref names one version of a template, as compose_stacks records it.
type Ref struct{ Name, Version string }

// Deps is what the template actions need.
type Deps struct {
	compose.Deps
	// Files is the catalog. It is read when it is asked for.
	Files fs.FS
	// Password is the agent's app_password; nil: an app with a published password stays shut.
	Password func(context.Context, agentops.AppPasswordArgs) (agentops.AppPasswordResult, error)
	// Background owns what runs after a deploy; nil: it is not joined (tests).
	Background *Background
}

// ListOut is the output of templates.list.
type ListOut struct {
	Templates []Entry `json:"templates" doc:"tested and community templates, by id; templates.get has the rest of one"`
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
	if !communityID().MatchString(in.Template) {
		return errors.New("template: not a template's id")
	}
	return nil
}

// InstallIn is the input of templates.install.
type InstallIn struct {
	Template  string `json:"template"`
	Project   string `json:"project" doc:"the name of a new project: the template's services are made in it"`
	Domain    string `json:"domain,omitempty" doc:"the app's address; needed when the app needs HTTPS"`
	CreateDNS bool   `json:"create_dns,omitempty" doc:"with a domain in a stored Cloudflare zone: make its DNS record, with the address entered for this server"`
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
		n, err := domains.ParseDomainName(in.Domain)
		if err != nil {
			return errors.New("domain: the domain name isn't valid")
		}
		if in.CreateDNS && domains.Private(n.ASCII) {
			return errors.New("create_dns: a private name gets no public DNS record")
		}
	} else if in.CreateDNS {
		return errors.New("create_dns: give the domain the record is for")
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
	// RecordResult is domains.add's: the record exists only when it says done.
	RecordResult *deploy.DNSResultOut `json:"record_result,omitempty" doc:"with create_dns: what happened to the DNS record"`
}

// ProjectIn is the input of templates.claimed.
type ProjectIn struct {
	Project string `json:"project"`
}

// ClaimIn is the input of templates.claimed.
type ClaimIn struct {
	Project string `json:"project"`
	Address string `json:"address,omitempty" doc:"the app's address you were shown when you confirmed (templates.status); when it has another now, nothing is changed (409 address_changed)"`
}

// Validate implements actions.Validator.
func (in ClaimIn) Validate() error {
	if len(in.Address) > 253 {
		return errors.New("address is too long")
	}
	return ProjectIn{in.Project}.Validate()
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
	Account string `json:"account" doc:"claimed, or closing: sign-up closes when the queued deploy has succeeded, and the project stays unclaimed until then"`
	// Changed are the services whose settings changed or whose deploy was queued.
	Changed []string `json:"changed"`
	Notice  string   `json:"notice"`
}

// Register adds the template actions and the guard of unclaimed projects. It returns what
// is to be told how each deploy ended.
func Register(r *actions.Registry, d Deps) func(service int64, status string) {
	if d.Registry == nil || d.Files == nil {
		panic("templates: Register needs the registry and the catalog")
	}
	r.SetGuard(d.guard)
	actions.Register(r, actions.Def[actions.None, ListOut]{
		Name: "templates.list", Summary: "List the apps ServerDock can install from its own catalog, with their licences, images and who can sign in first.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (ListOut, error) {
			all, err := listed(d.Files)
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
				out.Installed = append(out.Installed, one)
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				return out, err
			}
			for i, one := range out.Installed {
				if out.Installed[i].Account, err = d.settle(ctx, one.Project, one.Template, one.Account); err != nil {
					return out, err
				}
			}
			return out, nil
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
		Name: "templates.install", Summary: "Make a new project from a template: its services, generated passwords and, with a domain, the address (behind a site login while the app's first account is nobody's). Needs a signed-in session; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in InstallIn) string { return in.Project },
		Execute: d.install,
	})
	actions.Register(r, actions.Def[ClaimIn, ClaimedOut]{
		Name: "templates.claimed", Summary: "Confirm that the first account of an installed template is yours. Until then the project gets no open port, and no domain without a site login. Needs a signed-in session; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in ClaimIn) string { return in.Project },
		Execute: d.claimed,
	})
	d.registerUpdate(r)
	return d.deployed
}

func (d Deps) find(id string) (*Template, error) {
	t, err := lookup(d.Files, id)
	if err == nil && t == nil {
		err = actions.NotFound("there is no template %s", id)
	}
	return t, err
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
	if t.FirstAccount.Recipe != "" && (in.Domain != "" || in.LoginUser != "") {
		return out, actions.InvalidInput("%s starts with a published password: ServerDock changes it after the first deploy, and only then can you add a domain", t.Name)
	}
	switch {
	case t.Needs.HTTPS && in.Domain == "":
		return out, actions.InvalidInput("domain: %s needs HTTPS, so give its address", t.Name)
	case in.Domain != "" && closed && in.LoginUser == "":
		return out, actions.InvalidInput("login_user: %s starts without an account of yours, so the address opens only behind a site login", t.Name)
	}
	if in.CreateDNS {
		if err := d.checkDNS(ctx, in.Domain); err != nil {
			return out, err
		}
	}
	vars, err := t.values(in.Domain, generate)
	if err != nil {
		return out, err
	}
	// One install of a name at a time: the row below says whose the project is.
	key := installKey{d.DB, in.Project}
	if _, busy := installing.LoadOrStore(key, true); busy {
		return out, actions.Conflict("%s is being installed: open it when that is done", in.Project)
	}
	defer installing.Delete(key)
	// The project and its mark are written before anything of it exists: whatever stops the
	// install from here, the guard holds it. The domain, the only way in, comes last.
	account, mark := "generated", ""
	if closed {
		account, mark = "unclaimed", "unclaimed"
	}
	if err := d.reserve(ctx, t, in.Project, mark); err != nil {
		return out, err
	}
	web := in.Project + "/" + t.Web.Service
	unfinished := func(err error) error {
		return actions.ConflictCode("install_unfinished", "the services of %s are saved, but the install did not finish: %s. Open the project to see what is missing. Pressing Install again will not finish it: delete the project's services and install again", in.Project, userText(err))
	}
	ready := func(ctx context.Context) error {
		for _, db := range t.Databases {
			if _, err := d.call(ctx, c, "databases.register", map[string]any{"service": in.Project + "/" + db.Service}); err != nil {
				return actions.Conflict("%s could not be recorded as a database: %s. Delete the project's services and install again", db.Service, userText(err))
			}
		}
		if closed && in.Domain != "" {
			if _, err := d.call(ctx, c, "services.set_login", map[string]any{"service": web, "username": in.LoginUser, "password": in.LoginPassword}); err != nil {
				return actions.Conflict("the site login failed: %s", userText(err))
			}
		}
		return nil
	}
	res, err := compose.Apply(deploy.WithPins(ctx, t.pins(in.Project)...), d.Deps, c,
		compose.StackIn{Project: in.Project, File: t.file, Variables: vars, Deploy: in.Deploy},
		compose.Origin{Source: compose.SourceTemplate, Template: t.ID, Version: t.Version, Ready: ready})
	if err != nil {
		var services int
		if qerr := d.DB.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ?`, in.Project).Scan(&services); qerr != nil || services == 0 {
			return out, errors.Join(err, qerr, d.dropEmpty(ctx, in.Project))
		}
		return out, unfinished(err)
	}
	if err := d.tested(ctx, t.pins(in.Project), res.Services); err != nil {
		return out, unfinished(err)
	}
	out = InstallOut{Project: in.Project, Account: account, Services: res.Services, Notice: res.Notice}
	if in.Domain != "" {
		add := map[string]any{"service": web, "name": in.Domain}
		if in.CreateDNS {
			add["dns"] = deploy.DNSAddIn{Create: true}
		}
		added, err := d.call(ctx, c, "domains.add", add)
		if err != nil {
			return InstallOut{}, unfinished(fmt.Errorf("the domain: %s", userText(err)))
		}
		if in.CreateDNS {
			// The install succeeded whatever Cloudflare did: what it did is said, not claimed.
			if change, ok := added.(deploy.DomainChangeOut); ok {
				out.RecordResult = change.RecordResult
			}
			if out.RecordResult == nil {
				out.RecordResult = &deploy.DNSResultOut{Message: "The DNS record was not confirmed: look at the domain's page."}
			}
		}
	}
	return out, nil
}

// checkDNS refuses what domains.add would refuse about the DNS record, before anything of the
// project is made: a late refusal leaves half an install. A template's services are on this
// server.
func (d Deps) checkDNS(ctx context.Context, domain string) error {
	n, err := domains.ParseDomainName(domain)
	if err != nil {
		return actions.InvalidInput("domain: the domain name isn't valid")
	}
	z, ok, err := domainstore.ZoneHolding(ctx, d.DB.R, n.ASCII)
	if err != nil {
		return err
	}
	if !ok {
		return actions.Conflict("no stored Cloudflare zone holds %s: add the zone in Settings > DNS first, or create the record at your DNS provider", n.ASCII)
	}
	// The hold and the zone's token, in domains.add's words. Neither calls Cloudflare.
	side := &deploy.DNS{DB: d.DB, Box: d.Box}
	if err := side.RefuseUnderHold(ctx); err != nil {
		return err
	}
	if _, err := side.Client(z); err != nil {
		return err
	}
	v4, v6, err := domainstore.ServerAddress(ctx, d.DB.R, "")
	if err != nil {
		return err
	}
	if v4 == "" && v6 == "" {
		return actions.Conflict("enter the public address of this server in Settings > DNS first")
	}
	return nil
}

type installKey struct {
	db      *store.Store
	project string
}

var installing sync.Map

// reserve writes the project of an install and its stack row. A project that has no service
// and only such a row is what an install that stopped left: it counts as free.
func (d Deps) reserve(ctx context.Context, t *Template, project, mark string) error {
	var account any
	if mark != "" {
		account = mark
	}
	return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC().Format(time.RFC3339)
		var id int64
		var free bool
		err := tx.QueryRowContext(ctx, `SELECT p.id, NOT EXISTS (SELECT 1 FROM services s WHERE s.project_id = p.id)
			AND EXISTS (SELECT 1 FROM compose_stacks c WHERE c.project_id = p.id AND c.source = 'template') FROM projects p WHERE p.name = ?`, project).Scan(&id, &free)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			res, err := tx.ExecContext(ctx, `INSERT INTO projects(name, created_at) VALUES (?, ?)`, project, now)
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
		case err != nil:
			return err
		case !free:
			return actions.Conflict("the project %s exists already: a template is installed into a new one", project)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO compose_stacks(project_id, source, template, template_version, account, applied_at) VALUES (?, 'template', ?, ?, ?, ?)
			ON CONFLICT(project_id) DO UPDATE SET applied = NULL, template = excluded.template, template_version = excluded.template_version,
			account = excluded.account, applied_at = excluded.applied_at`, id, t.ID, t.Version, account, now)
		return err
	})
}

// tested refuses a queued deploy that does not take the digest that was tested. A
// community template has no tested digest, and its deploys take the tag.
func (d Deps) tested(ctx context.Context, pins []deploy.Pin, services []compose.DeployedService) error {
	for _, s := range services {
		if s.Job == 0 || !slices.ContainsFunc(pins, func(p deploy.Pin) bool { return p.Service == s.Service }) {
			continue
		}
		var digest string
		if err := d.DB.R.QueryRowContext(ctx, `SELECT ifnull(json_extract(snapshot_json, '$.pin_digest'), '') FROM deploys WHERE job_id = ?`, s.Job).Scan(&digest); err != nil {
			return err
		}
		if !slices.ContainsFunc(pins, func(p deploy.Pin) bool { return p.Service == s.Service && p.Digest == digest }) {
			return actions.Conflict("the queued deploy of %s does not take the tested image", s.Service)
		}
	}
	return nil
}

// pins are the tested digests of the template's images, for the deploys of one call.
func (t *Template) pins(project string) []deploy.Pin {
	out := make([]deploy.Pin, 0, len(t.Images))
	for _, img := range t.Images {
		if img.Digest == "" {
			continue // a community template: the tag as it is
		}
		database := slices.ContainsFunc(t.Databases, func(d Database) bool { return d.Service == img.Service })
		// The app's own image may move to a new major version; a database's never.
		out = append(out, deploy.Pin{Service: project + "/" + img.Service, Image: img.Image, Digest: img.Digest, Database: database, MajorOK: !database})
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

// installed says which template a project came from and whether its account is claimed:
// "unclaimed" holds until the claim is live.
func (d Deps) installed(ctx context.Context, project string) (template, account string, err error) {
	var acc sql.NullString
	err = d.DB.R.QueryRowContext(ctx, `SELECT c.template, c.account FROM compose_stacks c JOIN projects p ON p.id = c.project_id WHERE p.name = ? AND c.source = 'template'`, project).Scan(&template, &acc)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", actions.NotFound("%s was not installed from a template", project)
	}
	if err != nil {
		return "", "", err
	}
	state, err := d.settle(ctx, project, template, acc.String)
	if state == accountClosing {
		state = "unclaimed"
	}
	return template, state, err
}
