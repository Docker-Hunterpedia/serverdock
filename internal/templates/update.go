package templates

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/compose"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// templates.update applies the template of this ServerDock to a project that was installed
// from an older one (plan 0044, E): the same comparison as for any Compose file, so a setting
// that was changed stays. The values the app has are passed back to the file, so nothing is
// made again.

// StatusOut says where a project stands against the catalog.
type StatusOut struct {
	Project   string `json:"project"`
	Template  string `json:"template"`
	Name      string `json:"name,omitempty" doc:"left out when the template left the catalog: no more updates come"`
	Installed string `json:"installed" doc:"the version of the template that was applied last"`
	Available string `json:"available,omitempty" doc:"the version in this ServerDock"`
	Account   string `json:"account" doc:"unclaimed, closing (claimed, and the deploy that closes sign-up is not live yet), claimed, or empty for a generated password"`
	Note      string `json:"note,omitempty" doc:"about the first account"`
	Web       string `json:"web,omitempty" doc:"<project>/<service> of the service a domain serves"`
	// States are what the project has now, so that a page can say what runs and what is missing.
	States       []ServiceState `json:"states"`
	ClosesSignup bool           `json:"closes_signup,omitempty" doc:"the claim also closes sign-up, for everyone"`
	PasswordStep string         `json:"password_step,omitempty" doc:"for an app with a published password that ServerDock changes: waiting (not running yet), changing or todo"`
	PasswordNote string         `json:"password_note,omitempty" doc:"why the last try did not finish"`
	// Missing is what an install that did not finish left out.
	Missing []string `json:"missing"`
	// Databases are what can be backed up before an update.
	Databases []string `json:"databases"`
}

// ServiceState is how far one service of a project is.
type ServiceState struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Deploy  string `json:"deploy" doc:"the newest deploy: none, queued, running, failed or live"`
	Live    bool   `json:"live" doc:"a version of the service is live"`
	Domain  string `json:"domain,omitempty"`
	Login   string `json:"login,omitempty" doc:"the name of a site login in front of the service"`
}

// UpdateIn is the input of templates.update_check and templates.update.
type UpdateIn struct {
	Project string           `json:"project"`
	Digest  string           `json:"digest,omitempty" doc:"what templates.update_check returned; templates.update needs it"`
	Choices []compose.Choice `json:"choices,omitempty" doc:"one for each conflict the check listed"`
	Deploy  bool             `json:"deploy,omitempty" doc:"queue the deploys of what changed"`
}

// Validate implements actions.Validator.
func (in UpdateIn) Validate() error {
	if len(in.Digest) > 128 || len(in.Choices) > 512 {
		return errors.New("digest or choices: too long")
	}
	return (ProjectIn{Project: in.Project}).Validate()
}

// UpdateCheckOut is what an update would do.
type UpdateCheckOut struct {
	StatusOut
	compose.CheckOut
	// Refused is why the update cannot be made as things are.
	Refused string `json:"refused,omitempty"`
	// NewImages are live services whose tag has another tested build than any they ran.
	NewImages []string `json:"new_images"`
}

// UpdateOut is the output of templates.update.
type UpdateOut struct {
	Project  string                    `json:"project"`
	Services []compose.DeployedService `json:"services"`
	Notice   string                    `json:"notice"`
}

func (d Deps) registerUpdate(r *actions.Registry) {
	actions.Register(r, actions.Def[ProjectIn, StatusOut]{
		Name: "templates.status", Summary: "Which template a project was installed from, in which version, and which one this ServerDock has.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead, Target: func(in ProjectIn) string { return in.Project },
		Execute: func(ctx context.Context, _ actions.Call, in ProjectIn) (StatusOut, error) {
			s, _, err := d.status(ctx, in.Project)
			return s, err
		},
	})
	actions.Register(r, actions.Def[UpdateIn, UpdateCheckOut]{
		Name: "templates.update_check", Summary: "Compare a project that came from a template with the template of this ServerDock: what an update would change, keep and ask. Nothing is changed.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, AuditRead: true, Target: func(in UpdateIn) string { return in.Project },
		Execute: func(ctx context.Context, c actions.Call, in UpdateIn) (UpdateCheckOut, error) {
			p, err := d.plan(ctx, c, in)
			if err != nil {
				return UpdateCheckOut{}, err
			}
			return p.out, nil
		},
	})
	actions.Register(r, actions.Def[UpdateIn, UpdateOut]{
		Name: "templates.update", Summary: "Update a project to the template of this ServerDock, with the images that were tested for it. Settings changed by hand stay unless you choose the template's. A database never moves to a new major version this way: use databases.upgrade. Needs the digest of templates.update_check and a signed-in session; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in UpdateIn) string { return in.Project },
		Execute: d.update,
	})
}

// status is the project's row beside the catalog; the template is nil when it left the catalog.
func (d Deps) status(ctx context.Context, project string) (StatusOut, *Template, error) {
	out := StatusOut{Project: project, Databases: []string{}, States: []ServiceState{}, Missing: []string{}}
	if d.DB == nil {
		return out, nil, actions.Unavailable("templates cannot be read right now")
	}
	var account, version sql.NullString
	err := d.DB.R.QueryRowContext(ctx, `SELECT c.template, c.template_version, c.account FROM compose_stacks c JOIN projects p ON p.id = c.project_id
		WHERE p.name = ? AND c.source = 'template'`, project).Scan(&out.Template, &version, &account)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil, actions.NotFound("%s was not installed from a template", project)
	}
	if err != nil {
		return out, nil, err
	}
	out.Installed, out.Account = version.String, account.String
	rows, err := d.DB.R.QueryContext(ctx, `SELECT s.name FROM databases x JOIN services s ON s.id = x.service_id JOIN projects p ON p.id = s.project_id WHERE p.name = ? ORDER BY s.name`, project)
	if err != nil {
		return out, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return out, nil, err
		}
		out.Databases = append(out.Databases, project+"/"+name)
	}
	if err := rows.Err(); err != nil {
		return out, nil, err
	}
	if out.States, err = d.services(ctx, project); err != nil {
		return out, nil, err
	}
	t, err := lookup(d.Files, out.Template)
	if err != nil || t == nil {
		return out, nil, err
	}
	if out.Account, err = d.settle(ctx, project, out.Template, out.Account); err != nil {
		return out, nil, err
	}
	out.Name, out.Available, out.Note = t.Name, t.Version, t.FirstAccount.Note
	out.Web = project + "/" + t.Web.Service
	out.ClosesSignup = len(t.FirstAccount.Then) > 0
	out.Missing = missing(t, project, out)
	if t.FirstAccount.Recipe != "" && out.Account == "unclaimed" {
		out.PasswordStep, out.PasswordNote = d.passwordStep(project, out)
	}
	return out, t, nil
}

type updatePlan struct {
	t    *Template
	file compose.StackIn
	out  UpdateCheckOut
}

// missing compares the project with what the template installs. A service the person
// removed on purpose reads the same, so the words only say what is not there.
func missing(t *Template, project string, out StatusOut) []string {
	gaps := []string{}
	have := func(name string) bool {
		return slices.ContainsFunc(out.States, func(s ServiceState) bool { return s.Service == project+"/"+name })
	}
	for _, img := range t.Images {
		if !have(img.Service) {
			gaps = append(gaps, project+"/"+img.Service+" is not there.")
		}
	}
	for _, db := range t.Databases {
		if have(db.Service) && !slices.Contains(out.Databases, project+"/"+db.Service) {
			gaps = append(gaps, project+"/"+db.Service+" is not recorded as a database, so it has no database backups.")
		}
	}
	// The address and the login an install sets last. An install without a domain sets no
	// login either, so only what cannot have been meant is named.
	if i := slices.IndexFunc(out.States, func(s ServiceState) bool { return s.Service == out.Web }); i >= 0 {
		web := out.States[i]
		shut := out.Account == "unclaimed" && t.FirstAccount.Recipe == ""
		switch {
		case web.Domain == "" && (t.Needs.HTTPS || shut && web.Login != ""):
			gaps = append(gaps, out.Web+" has no domain: add it on its Domains page.")
		case web.Domain != "" && web.Login == "" && shut:
			gaps = append(gaps, out.Web+" has no site login in front of an app whose first account is not claimed: set one on its Domains page.")
		}
	}
	return gaps
}

func (d Deps) services(ctx context.Context, project string) ([]ServiceState, error) {
	rows, err := d.DB.R.QueryContext(ctx, `SELECT s.name, s.active_deploy_id IS NOT NULL,
		ifnull((SELECT status FROM deploys x WHERE x.service_id = s.id ORDER BY x.number DESC LIMIT 1), ''),
		ifnull((SELECT name FROM domains x WHERE x.service_id = s.id ORDER BY x.id LIMIT 1), ''),
		ifnull((SELECT username FROM site_logins x WHERE x.service_id = s.id ORDER BY x.username LIMIT 1), '')
		FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? ORDER BY s.name`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ServiceState{}
	for rows.Next() {
		var one ServiceState
		var name, last string
		if err := rows.Scan(&name, &one.Live, &last, &one.Domain, &one.Login); err != nil {
			return nil, err
		}
		one.Service = project + "/" + name
		switch {
		case last == "queued" || last == "running" || last == "failed":
			one.Deploy = last
		case one.Live:
			one.Deploy = "live"
		default:
			one.Deploy = "none"
		}
		out = append(out, one)
	}
	return out, rows.Err()
}

// older is true when version a is a lower number than b.
func older(a, b string) bool {
	x, errA := strconv.Atoi(a)
	y, errB := strconv.Atoi(b)
	return errA == nil && errB == nil && x < y
}

// plan is the check of an update: the file, the values it is given and what it would do.
func (d Deps) plan(ctx context.Context, c actions.Call, in UpdateIn) (updatePlan, error) {
	var p updatePlan
	if d.DB == nil || d.Box == nil {
		return p, actions.Unavailable("templates cannot be updated right now: the master key or the database is not available")
	}
	status, t, err := d.status(ctx, in.Project)
	if err != nil {
		return p, err
	}
	if t == nil {
		return p, actions.Conflict("the template %s left the catalog: no more updates come", status.Template)
	}
	if status.Account == "unclaimed" || status.Account == accountClosing {
		return p, actions.Conflict("%s: claim it before updating", unclaimedMessage)
	}
	// A database or the app made again starts empty: an app with a claimed first account would start
	// over, in public (security S2).
	if status.Account == "claimed" {
		holds := []string{t.Web.Service}
		for _, db := range t.Databases {
			holds = append(holds, db.Service)
		}
		for _, name := range holds {
			var there bool
			if err := d.DB.R.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?)`,
				in.Project, name).Scan(&there); err != nil {
				return p, err
			}
			if !there {
				return p, actions.Conflict("%s/%s is gone: updating would make it again on empty data, where the app starts over with its first account open. Delete the project's services and install again", in.Project, name)
			}
		}
	}
	vars, err := d.current(ctx, t, in.Project)
	if err != nil {
		return p, err
	}
	p.t = t
	p.file = compose.StackIn{Project: in.Project, File: t.file, Variables: vars, Choices: in.Choices}
	check, err := compose.Check(ctx, d.Deps, c, p.file)
	if err != nil {
		return p, err
	}
	p.out = UpdateCheckOut{StatusOut: status, CheckOut: check}
	if p.out.NewImages, err = d.newImages(ctx, t, in.Project); err != nil {
		return p, err
	}
	if check.OK {
		p.out.Refused, err = d.databaseRefusal(ctx, t, in, check)
	}
	if older(status.Available, status.Installed) {
		p.out.Refused = "this ServerDock has version " + status.Available + " of the template and the project is at " + status.Installed + ": an update never goes back"
	}
	return p, err
}

// newImages are the live services that run the template's tag and never the digest that
// was tested for it.
func (d Deps) newImages(ctx context.Context, t *Template, project string) ([]string, error) {
	out := []string{}
	for _, img := range t.Images {
		if img.Digest == "" {
			continue
		}
		var due bool
		err := d.DB.R.QueryRowContext(ctx, `SELECT s.image_ref = ?1 AND NOT EXISTS (SELECT 1 FROM deploys x WHERE x.service_id = s.id AND x.committed_at IS NOT NULL
				AND (ifnull(json_extract(x.snapshot_json, '$.pin_digest'), '') = ?2 OR ifnull(x.repo_digest, '') LIKE '%@' || ?2))
			FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ?3 AND s.name = ?4 AND s.active_deploy_id IS NOT NULL`,
			img.Image, img.Digest, project, img.Service).Scan(&due)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if due {
			out = append(out, project+"/"+img.Service)
		}
	}
	return out, nil
}

// databaseRefusal is why the update would move a database to another major version, else "".
func (d Deps) databaseRefusal(ctx context.Context, t *Template, in UpdateIn, check compose.CheckOut) (string, error) {
	for _, img := range t.Images {
		ref := in.Project + "/" + img.Service
		var image string
		var engine, version sql.NullString
		err := d.DB.R.QueryRowContext(ctx, `SELECT s.image_ref, x.engine, x.engine_version FROM services s JOIN projects p ON p.id = s.project_id
			LEFT JOIN databases x ON x.service_id = s.id WHERE p.name = ? AND s.name = ?`, in.Project, img.Service).Scan(&image, &engine, &version)
		if errors.Is(err, sql.ErrNoRows) {
			continue // a service the file adds has no data yet
		}
		if err != nil {
			return "", err
		}
		if compose.Newer(image, img.Image) && takesFileImage(check, in.Choices, ref, img.Service) {
			return ref + " runs a later version than this ServerDock's template has, and an update never goes back", nil
		}
		if !engine.Valid {
			i := slices.IndexFunc(t.Databases, func(x Database) bool { return x.Service == img.Service })
			if i < 0 {
				continue
			}
			engine.String = t.Databases[i].Engine
		}
		if !takesFileImage(check, in.Choices, ref, img.Service) {
			continue
		}
		have, ok := version.String, version.Valid
		if !ok {
			have, ok = databases.ImageVersion(engine.String, image)
		}
		want, known := databases.ImageVersion(engine.String, img.Image)
		if !ok || !known || have != want {
			return ref + " would get another major version of its database, which an update never does: use databases.upgrade first, then update", nil
		}
	}
	return "", nil
}

// takesFileImage is whether applying would give the service the file's image.
func takesFileImage(check compose.CheckOut, choices []compose.Choice, ref, name string) bool {
	for _, s := range check.Services {
		if s.Service != ref {
			continue
		}
		for _, ch := range s.Changes {
			if ch.Setting != "image" {
				continue
			}
			i := slices.IndexFunc(choices, func(c compose.Choice) bool { return c.Service == name && c.Setting == "image" })
			if i >= 0 {
				return choices[i].Use == compose.UseFile
			}
			return ch.Kind == compose.KindChange // a conflict without an answer is refused either way
		}
	}
	return false
}

// newSecretKey makes the value of a variable a new version of a template adds the same in the
// check and in the update that follows it, and nobody's to guess.
var newSecretKey = sync.OnceValue(func() []byte {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		panic(err)
	}
	return k
})

func derive(project, name string, n int) string {
	s, _ := Variable{Generate: n}.value(derived(project, name))
	return s
}

func derived(project, name string) source {
	return func(n int) ([]byte, error) {
		var out []byte
		for i := 0; len(out) < n; i++ {
			m := hmac.New(sha256.New, newSecretKey())
			fmt.Fprintf(m, "%s\x00%s\x00%d", project, name, i)
			out = m.Sum(out)
		}
		return out[:n], nil
	}
}

// current are the variables of an update: what the app holds where the file puts each one,
// else what a new install would get. Nothing of them is returned to a caller.
func (d Deps) current(ctx context.Context, t *Template, project string) ([]compose.VarIn, error) {
	uses, err := t.uses()
	if err != nil {
		return nil, err
	}
	envs := map[string]map[string]string{}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT s.name, s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ?`, project)
	if err != nil {
		return nil, err
	}
	ids := map[string]int64{}
	for rows.Next() {
		var name string
		var id int64
		if err := rows.Scan(&name, &id); err != nil {
			rows.Close()
			return nil, err
		}
		ids[name] = id
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	for name, id := range ids {
		env, _, err := deploy.Current(ctx, d.DB, d.Box, id)
		if err != nil {
			return nil, actions.Unavailable("the variables of %s/%s cannot be read right now", project, name)
		}
		envs[name] = env
	}
	var domain string
	err = d.DB.R.QueryRowContext(ctx, `SELECT x.name FROM domains x JOIN services s ON s.id = x.service_id JOIN projects p ON p.id = s.project_id
		WHERE p.name = ? AND s.name = ? ORDER BY x.id LIMIT 1`, project, t.Web.Service).Scan(&domain)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	vars, err := t.values(domain, func(Variable) (string, error) { return "", nil })
	if err != nil {
		return nil, err
	}
	var mark string
	if err := d.DB.R.QueryRowContext(ctx, `SELECT ifnull(c.account, '') FROM compose_stacks c JOIN projects p ON p.id = c.project_id WHERE p.name = ?`, project).Scan(&mark); err != nil {
		return nil, err
	}
	for i, v := range t.Variables {
		if after, ok := t.closes(uses[v.Name]); ok && mark == "claimed" {
			vars[i].Value = after
			continue
		}
		found := false
		for _, u := range uses[v.Name] {
			if value, ok := envs[u.service][u.env]; ok {
				vars[i].Value, found = value, true
				break
			}
		}
		if !found && v.Generate > 0 {
			if vars[i].Value, err = v.value(derived(project, v.Name)); err != nil {
				return nil, err
			}
		}
		if !found && v.From != "" && domain == "" {
			return nil, actions.Conflict("%s has no domain, and the template needs the app's address: add one first", project)
		}
	}
	return vars, nil
}

type use struct{ service, env string }

// closes is the value a claim writes, when one of these places is what it changes.
func (t *Template) closes(places []use) (string, bool) {
	for _, e := range t.FirstAccount.Then {
		if slices.Contains(places, use{e.Service, e.Variable}) {
			return effectValues[e.Effect].after, true
		}
	}
	return "", false
}

// uses is where the file puts each variable as a whole value.
func (t *Template) uses() (map[string][]use, error) {
	marked := make([]compose.VarIn, len(t.Variables))
	for i, v := range t.Variables {
		marked[i] = compose.VarIn{Name: v.Name, Value: "sd-marker-" + v.Name, Secret: v.Generate > 0}
	}
	st, err := t.load("template", marked)
	if err != nil {
		return nil, err
	}
	out := map[string][]use{}
	for _, s := range st.Services {
		for _, e := range s.Env {
			if name, ok := strings.CutPrefix(e.Value, "sd-marker-"); ok {
				out[name] = append(out[name], use{s.Name, e.Name})
			}
		}
	}
	return out, nil
}

func (d Deps) update(ctx context.Context, c actions.Call, in UpdateIn) (UpdateOut, error) {
	if in.Digest == "" {
		return UpdateOut{}, actions.Conflict("check the update first, so that every change is shown before it is made")
	}
	p, err := d.plan(ctx, c, in)
	if err != nil {
		return UpdateOut{}, err
	}
	switch {
	case !p.out.OK:
		return UpdateOut{}, actions.Conflict("the template cannot be applied: %s", p.out.Problems[0].Reason)
	case p.out.Refused != "":
		return UpdateOut{}, actions.Conflict("%s", p.out.Refused)
	}
	p.file.Digest, p.file.Deploy = in.Digest, in.Deploy
	// A database a new version adds is recorded before its first deploy.
	var missed string
	ready := func(ctx context.Context) error {
		for _, db := range p.t.Databases {
			ref := in.Project + "/" + db.Service
			if slices.Contains(p.out.Databases, ref) {
				continue
			}
			if _, err := d.call(ctx, c, "databases.register", map[string]any{"service": ref}); err != nil {
				missed += " " + ref + " is not recorded as a database: " + userText(err)
			}
		}
		return nil
	}
	// The row keeps the old version until every service is saved.
	res, err := compose.Apply(deploy.WithPins(ctx, p.t.pins(in.Project)...), d.Deps, c, p.file,
		compose.Origin{Source: compose.SourceTemplate, Template: p.t.ID, Version: p.out.Installed, Ready: ready})
	if err != nil {
		return UpdateOut{}, err
	}
	if _, err := d.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE compose_stacks SET template_version = ? WHERE project_id = (SELECT id FROM projects WHERE name = ?)`, p.t.Version, in.Project); err != nil {
		return UpdateOut{}, err
	}
	out := UpdateOut{Project: in.Project, Services: res.Services, Notice: res.Notice + missed}
	// Asked before the loop below, which writes into the same list.
	applied := slices.ContainsFunc(res.Services, func(x compose.DeployedService) bool { return x.Job != 0 })
	rebuilt := false
	// A tag that was built again changes no setting, so Apply queued nothing for it.
	for _, ref := range p.out.NewImages {
		name := strings.TrimPrefix(ref, in.Project+"/")
		i := slices.IndexFunc(out.Services, func(s compose.DeployedService) bool { return s.Service == ref || s.Service == name })
		if i >= 0 && out.Services[i].Job != 0 {
			continue
		}
		one := compose.DeployedService{Service: ref}
		if kept, serr := deploy.KeptBack(ctx, d.DB.R, ref); serr != nil {
			return UpdateOut{}, serr
		} else if kept != "" {
			one.Note = "has another tested build of its image; it is " + kept + ", so it was not deployed"
		} else if !in.Deploy {
			one.Note = "has another tested build of its image, which is deployed when you update with \"Deploy what changed\""
		} else if res, err := d.call(deploy.WithPins(ctx, p.t.pins(in.Project)...), c, "services.deploy", map[string]any{"service": ref}); err != nil {
			one.Note = "has another tested build of its image, and its deploy was not queued: " + userText(err)
		} else if q, ok := res.(deploy.DeployOut); ok {
			one.Job, rebuilt = q.Job, true
		}
		if i >= 0 {
			out.Services[i] = one
		} else {
			out.Services = append(out.Services, one)
		}
	}
	if rebuilt && !applied {
		out.Notice = "Another tested build of an image is being deployed." + missed
	}
	return out, nil
}
