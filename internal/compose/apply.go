package compose

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// Where an applied file came from, as compose_stacks records it (plan 0044).
const (
	SourceFile     = "file"
	SourceTemplate = "template"
	SourceAdopted  = "adopted"
)

// Origin says where a stack's file came from. Template and Version are set for SourceTemplate
// only.
type Origin struct {
	Source, Template, Version string
	// Ready runs when every service is saved and before any deploy is queued: what a first
	// deploy has to find in place (a database's record, a login).
	Ready func(context.Context) error
}

func (o Origin) valid() error {
	switch {
	case o.Source == SourceTemplate && o.Template != "" && o.Version != "",
		(o.Source == SourceFile || o.Source == SourceAdopted) && o.Template == "" && o.Version == "":
		return nil
	}
	return actions.InvalidInput("the file's origin is not known")
}

// Apply applies a file to a project from inside ServerDock (templates and adoption), as the
// caller: the same comparison and the same service actions as compose.deploy. in.Digest and
// in.Choices are those of Check; a new project needs neither.
func Apply(ctx context.Context, d Deps, c actions.Call, in StackIn, from Origin) (DeployOut, error) {
	if err := from.valid(); err != nil {
		return DeployOut{}, err
	}
	if err := in.Validate(); err != nil {
		return DeployOut{}, actions.InvalidInput("%v", err)
	}
	// The project as a whole, as compose.deploy is judged: a step refused half way would leave
	// part of the file saved.
	if err := d.Registry.Guarded(ctx, "compose.deploy", in); err != nil {
		return DeployOut{}, err
	}
	return apply(ctx, d, c, in, from)
}

// appRow is a service of a project, with what it is built from.
type appRow struct {
	id                          int64
	git                         bool
	method, dockerfile, context string
}

// source is what a built app is built from, in words.
func (r appRow) source() string {
	switch {
	case !r.git:
		return "built from an upload"
	case r.method == "railpack":
		return "built from the repository with Railpack (context " + buildPath(r.context) + ")"
	}
	return buildText(r.context, r.dockerfile)
}

func buildPath(p string) string { return path.Clean("./" + p) }

func buildText(context, dockerfile string) string {
	return "built from the repository (context " + buildPath(context) + ", Dockerfile " + buildPath(dockerfile) + ")"
}

// projectStack is what is there of a project: its services and what was applied to it. A
// plan of a file and the view of what a file changes read it the same way.
type projectStack struct {
	exists  bool // the project
	apps    map[string]appRow
	doc     appliedDoc
	account string
	found   bool // a row of compose_stacks
}

func readStack(ctx context.Context, d Deps, project string) (projectStack, error) {
	out := projectStack{apps: map[string]appRow{}, doc: appliedDoc{V: appliedVersion, Services: map[string]*applied{}}}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT s.name, s.id, g.service_id IS NOT NULL, ifnull(g.method, ''), ifnull(g.dockerfile, ''), ifnull(g.context_dir, '')
		FROM services s JOIN projects p ON p.id = s.project_id LEFT JOIN git_sources g ON g.service_id = s.id WHERE p.name = ?`, project)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var r appRow
		if err := rows.Scan(&name, &r.id, &r.git, &r.method, &r.dockerfile, &r.context); err != nil {
			return out, err
		}
		out.apps[name] = r
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	var pid int64
	switch err := d.DB.R.QueryRowContext(ctx, `SELECT id FROM projects WHERE name = ?`, project).Scan(&pid); {
	case errors.Is(err, sql.ErrNoRows):
		return out, nil
	case err != nil:
		return out, err
	}
	out.exists = true
	out.doc, out.account, out.found, err = loadApplied(ctx, d.DB.R, d.Box, pid)
	return out, err
}

// readApp is one service as it is: what services.get says, and every variable's value.
func readApp(ctx context.Context, d Deps, s *stepper, ref string, id int64) (deploy.ServiceOut, map[string]string, error) {
	got, err := s.run("services.get", map[string]any{"service": ref})
	if err != nil {
		return deploy.ServiceOut{}, nil, err
	}
	so, ok := got.(deploy.ServiceOut)
	if !ok {
		return so, nil, errors.New("compose: unexpected services.get output")
	}
	values, _, err := deploy.Current(ctx, d.DB, d.Box, id)
	if err != nil {
		return so, nil, actions.Unavailable("the variables of %s cannot be read right now", ref)
	}
	return so, values, nil
}

// forwards are the further public ports of an app.
func forwards(ctx context.Context, d Deps, id int64) ([]string, error) {
	rows, err := d.DB.R.QueryContext(ctx, `SELECT proto, public_port, container_port FROM port_forwards WHERE service_id = ? AND mode = 'plain'`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var proto string
		var public, target int
		if err := rows.Scan(&proto, &public, &target); err != nil {
			return nil, err
		}
		out = append(out, portText("", public, target, proto))
	}
	slices.Sort(out)
	return out, rows.Err()
}

// appliedDoc is compose_stacks.applied, sealed: L of every service of the file.
type appliedDoc struct {
	V        int                 `json:"v"`
	Services map[string]*applied `json:"services"`
}

const appliedVersion = 1

func appliedAAD(project int64) string {
	return "compose_stacks/" + strconv.FormatInt(project, 10) + "/applied"
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// loadApplied reads L of a project. A missing row, an emptied one (admin reset) and one that
// cannot be opened all mean: unknown, so every difference is asked about.
func loadApplied(ctx context.Context, q rowQuerier, box *secretbox.Box, project int64) (doc appliedDoc, account string, found bool, err error) {
	doc = appliedDoc{V: appliedVersion, Services: map[string]*applied{}}
	var ct []byte
	var acc sql.NullString
	err = q.QueryRowContext(ctx, `SELECT applied, account FROM compose_stacks WHERE project_id = ?`, project).Scan(&ct, &acc)
	if errors.Is(err, sql.ErrNoRows) {
		return doc, "", false, nil
	}
	if err != nil {
		return doc, "", false, err
	}
	if ct != nil {
		var read appliedDoc
		if pt, err := box.Open(appliedAAD(project), ct); err == nil && json.Unmarshal(pt, &read) == nil && read.V == appliedVersion && read.Services != nil {
			doc = read
		}
	}
	return doc, acc.String, true, nil
}

func saveApplied(ctx context.Context, tx *sql.Tx, box *secretbox.Box, project int64, doc appliedDoc, from Origin) error {
	pt, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	ct, err := box.Seal(appliedAAD(project), pt)
	if err != nil {
		return errors.New("compose: the applied file could not be sealed")
	}
	null := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO compose_stacks(project_id, applied, source, template, template_version, applied_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(project_id) DO UPDATE SET applied = excluded.applied, source = excluded.source, template = excluded.template,
		template_version = excluded.template_version, applied_at = excluded.applied_at,
		account = CASE WHEN excluded.source = 'template' THEN account END`,
		project, ct, from.Source, null(from.Template), null(from.Version), time.Now().UTC().Format(time.RFC3339))
	return err
}

// Record stores what services says as the last applied file of a project, without applying
// anything: adoption, which writes its services' rows itself (plan 0044, D). For an adopted
// stack services are what the old containers had, with the image's tag.
func Record(ctx context.Context, tx *sql.Tx, box *secretbox.Box, project int64, services []Service, from Origin) error {
	if err := from.valid(); err != nil {
		return err
	}
	if box == nil {
		return errUnavailable()
	}
	doc := appliedDoc{V: appliedVersion, Services: map[string]*applied{}}
	for _, s := range services {
		doc.Services[s.Name] = &applied{Complete: true, Vals: fileState(s)}
	}
	return saveApplied(ctx, tx, box, project, doc, from)
}

func errUnavailable() error {
	return actions.Unavailable("stacks cannot be compared or applied right now: the master key or the database is not available")
}

// servicePlan is one service of the file beside the app.
type servicePlan struct {
	// source and appPorts are of a service that exists, for the view.
	source   string
	appPorts []string
	svc      Service
	exists   bool
	built    bool // built from Git or an upload: the file cannot replace it
	f, p     state
	last     *applied
	changes  []Change
	envBase  int
	// Of a service that mounts folders of the project: the targets where the app keeps what
	// it has, and the names of the volumes it keeps unmounted.
	stays, detached map[string]bool
}

type stackPlan struct {
	stack    *Stack
	services []*servicePlan
	kept     []string // services the file does not list
	doc      appliedDoc
	account  string
	existing bool // the project has services or an applied file already
	digest   string
}

// asks reports whether applying would change anything, or has a question.
func (sp *stackPlan) asks() bool {
	for _, s := range sp.services {
		if !s.exists && (s.last == nil || !s.leftOut()) {
			return true
		}
		if slices.ContainsFunc(s.changes, func(c Change) bool { return c.Kind != KindKeep }) {
			return true
		}
	}
	return false
}

// leftOut: the person chose not to create this service again, and the file still says the same.
func (s *servicePlan) leftOut() bool {
	return !s.exists && s.last != nil && s.last.LeftOut && maps.Equal(s.f, s.last.Vals)
}

// digestKey makes the digest of one check worthless for guessing the secrets it covers. It
// lives as long as the process: after a restart the person checks again.
var digestKey = sync.OnceValue(func() []byte {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		panic(err)
	}
	return k
})

func (sp *stackPlan) sum(project string) (string, error) {
	type one struct {
		Name    string
		Exists  bool
		Built   bool
		F, P    state
		Last    *applied
		EnvBase int
		Unset   map[string][]string
		Mounts  []Volume
		Kept    map[string]bool
	}
	list := make([]one, len(sp.services))
	for i, s := range sp.services {
		list[i] = one{s.svc.Name, s.exists, s.built, s.f, s.p, s.last, s.envBase, s.svc.Unset, s.svc.Volumes, s.detached}
	}
	b, err := json.Marshal(struct {
		Project string
		List    []one
	}{project, list})
	if err != nil {
		return "", err
	}
	m := hmac.New(sha256.New, digestKey())
	m.Write(b)
	return hex.EncodeToString(m.Sum(nil)), nil
}

// comparePlan reads the app beside the stack. Nothing is changed.
func comparePlan(ctx context.Context, d Deps, c actions.Call, project string, st *Stack, web []WebPort) (*stackPlan, error) {
	if d.Box == nil || d.DB == nil {
		return nil, errUnavailable()
	}
	sp := &stackPlan{stack: st, doc: appliedDoc{V: appliedVersion, Services: map[string]*applied{}}}
	stack, err := readStack(ctx, d, project)
	if err != nil {
		return nil, err
	}
	have := stack.apps
	if stack.found {
		// A row with nothing applied yet (an install writes it first) is not a stack.
		sp.doc, sp.account, sp.existing = stack.doc, stack.account, len(stack.doc.Services) > 0
	}
	sp.existing = sp.existing || len(have) > 0

	s := &stepper{ctx: ctx, reg: d.Registry, call: c}
	listed := map[string]bool{}
	for _, w := range web {
		if !slices.ContainsFunc(st.Services, func(s Service) bool { return s.Name == w.Service }) {
			return nil, actions.InvalidInput("web_ports: the file has no service %s", clip(w.Service, 40))
		}
	}
	for i, svc := range st.Services {
		listed[svc.Name] = true
		r, exists := have[svc.Name]
		last := sp.doc.Services[svc.Name]
		if err := pickWeb(&svc, last, web); err != nil {
			return nil, err
		}
		st.Services[i] = svc
		one := &servicePlan{svc: svc, exists: exists, f: fileState(svc), p: state{}, last: last}
		sp.services = append(sp.services, one)
		if !exists {
			if one.last != nil {
				c := Change{Setting: sService, Kind: KindConflict, Options: []string{UseKeep, UseFile},
					Note: "this service was deleted: create it again, empty, or leave it out"}
				if len(svc.Needed) > 0 {
					c.Options, c.Note = []string{UseKeep}, "this service was deleted: paste "+strings.Join(svc.Needed, ", ")+" to create it again, or leave it out"
				}
				if one.leftOut() {
					c.Kind, c.Options, c.Note = KindKeep, nil, "left out, as you chose"
				}
				one.changes = []Change{c}
			}
			keepSecret(one, st) // a service made again keeps what was secret
			continue
		}
		ref := project + "/" + svc.Name
		so, values, err := readApp(ctx, d, s, ref, r.id)
		if err != nil {
			return nil, err
		}
		eg, err := s.run("services.env_get", map[string]any{"service": ref})
		if err != nil {
			return nil, err
		}
		env, ok := eg.(deploy.EnvGetOut)
		if !ok {
			return nil, errors.New("compose: unexpected services.env_get output")
		}
		one.source = r.source()
		if one.appPorts, err = forwards(ctx, d, r.id); err != nil {
			return nil, err
		}
		one.envBase = env.Version
		one.p = appState(so, env.Vars, values)
		one.built = r.git || so.ImageRef == ""
		keepSecret(one, st)
		if !one.built && folderSources(svc) != nil {
			configs, err := configPaths(s, ref)
			if err != nil {
				return nil, err
			}
			one.detached = map[string]bool{}
			for _, v := range so.DetachedVolumes {
				one.detached[v.Name] = true
			}
			keepMounted(one, st, configs)
		}
		one.changes = compare(one.f, one.p, one.last)
		keepUnset(one.changes, one.p, svc.Unset)
		keepNotPasted(one)
		if one.built && len(one.changes) > 0 {
			c := Change{Setting: "source", Kind: KindConflict, Options: []string{UseKeep},
				Note: "this service is built from Git or an upload: a file cannot replace it, so nothing of it is changed"}
			if one.last != nil && one.last.Complete && maps.Equal(one.f, one.last.Vals) {
				c.Kind, c.Options = KindKeep, nil
			}
			one.changes = []Change{c}
		}
	}
	for name := range have {
		if !listed[name] {
			sp.kept = append(sp.kept, project+"/"+name)
		}
	}
	slices.Sort(sp.kept)
	owners, err := takenPorts(ctx, d)
	if err != nil {
		return nil, err
	}
	taken := map[string]bool{}
	for port, owner := range owners {
		if of, name, _ := strings.Cut(owner, "/"); of != project || !listed[name] {
			taken[port] = true
		}
	}
	st.Suggestions = suggest(st.Services, taken)
	if problems := append(sp.askFolders(), sp.problems(project, owners)...); len(problems) > 0 {
		return nil, &Error{Problems: problems}
	}
	sp.digest, err = sp.sum(project)
	return sp, err
}

// stepper runs service actions as the caller, and notes which settings each one saved.
type stepper struct {
	ctx   context.Context
	reg   *actions.Registry
	call  actions.Call
	done  []string // of the service being applied: the actions that ran
	saved []string // and the settings they saved
}

func (s *stepper) run(name string, in any) (any, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	res, err := s.reg.Invoke(s.ctx, s.call.Actor, name, raw, actions.Options{RequestID: s.call.RequestID})
	if err != nil {
		return nil, err
	}
	return res.Out, nil
}

func (s *stepper) change(action string, in any, settings ...string) error {
	if _, err := s.run(action, in); err != nil {
		return err
	}
	s.done, s.saved = append(s.done, action), append(s.saved, settings...)
	return nil
}

// questions checks that the choices answer the conflicts, all of them and nothing else.
func (sp *stackPlan) questions(choices []Choice) (map[string]string, error) {
	answer := map[string]string{}
	for _, c := range choices {
		answer[c.Service+"\x00"+c.Setting] = c.Use
	}
	var open []string
	asked := 0
	for _, s := range sp.services {
		for _, c := range s.changes {
			if len(c.Options) == 0 {
				continue
			}
			use, ok := answer[s.svc.Name+"\x00"+c.Setting]
			switch {
			case !ok && c.Kind != KindConflict: // the app's stays without a word
			case !ok && slices.Equal(c.Options, []string{UseEmpty}) && answer[s.svc.Name+"\x00"+sService] == UseKeep: // left out
			case !ok:
				open = append(open, s.svc.Name+" "+c.Setting)
			case !slices.Contains(c.Options, use):
				return nil, actions.InvalidInput("choices: %s is not an answer for %s %s", clip(use, 10), s.svc.Name, c.Setting)
			default:
				asked++
			}
		}
	}
	if len(open) > 0 {
		if len(open) > 8 {
			open = append(open[:8], fmt.Sprintf("and %d more", len(open)-8))
		}
		return nil, actions.Conflict("the app and the file differ, and only you can say which to keep: %s. Choose \"keep\" or \"file\" for each, and \"empty\" for a folder of the project that holds only data", strings.Join(open, ", "))
	}
	if asked != len(answer) {
		return nil, actions.Conflict("the choices answer questions that are no longer asked: check again")
	}
	return answer, nil
}

// applyBound ends an apply that no request ends any more.
const applyBound = 5 * time.Minute

type applyKey struct {
	reg     *actions.Registry
	project string
}

// applying holds the projects a file is being applied to.
var applying sync.Map

func apply(ctx context.Context, d Deps, c actions.Call, in StackIn, from Origin) (DeployOut, error) {
	st, err := Load(Inline(in.File), in.Project, in.vars(), in.envFiles()...)
	if err != nil {
		return DeployOut{}, actions.InvalidInput("%v", err)
	}
	if slices.ContainsFunc(in.Choices, func(c Choice) bool { return c.Use == UseEmpty }) {
		switch {
		case from.Source == SourceTemplate:
			return DeployOut{}, actions.InvalidInput("choices: a template cannot say that a folder holds only data")
		case in.Digest == "":
			return DeployOut{}, actions.Conflict("check the file first: this answer is about what the check showed")
		}
	}
	// One apply of a project at a time: two would mix their settings and write each other's
	// record. It is tried, not waited for.
	key := applyKey{d.Registry, in.Project}
	if _, busy := applying.LoadOrStore(key, true); busy {
		return DeployOut{}, actions.Conflict("another file is being applied to this project: try again when it is done")
	}
	defer applying.Delete(key)
	sp, err := comparePlan(ctx, d, c, in.Project, st, in.WebPorts)
	var refused *Error
	if errors.As(err, &refused) {
		return DeployOut{}, actions.InvalidInput("%v", refused)
	}
	if err != nil {
		return DeployOut{}, err
	}
	switch {
	case in.Digest != "" && !hmac.Equal([]byte(in.Digest), []byte(sp.digest)):
		return DeployOut{}, actions.Conflict("the app or the file changed since the check: check again")
	case in.Digest == "" && sp.existing && sp.asks():
		return DeployOut{}, actions.Conflict("this stack already exists: check the file first, so that every change is shown before it is made")
	}
	answer, err := sp.questions(in.Choices)
	if err != nil {
		return DeployOut{}, err
	}
	if err := sp.onePlace(func(service, setting string) string { return answer[service+"\x00"+setting] }); err != nil {
		return DeployOut{}, err
	}
	// From here on the apply finishes even when the browser leaves: half a stack and no record
	// of it would be left otherwise.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), applyBound)
	defer cancel()

	listed := map[string]bool{}
	for _, s := range sp.services {
		listed[s.svc.Name] = true
	}
	maps.DeleteFunc(sp.doc.Services, func(name string, _ *applied) bool { return !listed[name] })
	save := func(name string, a applied) error {
		if i := slices.IndexFunc(sp.services, func(p *servicePlan) bool { return p.svc.Name == name }); i >= 0 {
			a.Folders = folderSources(sp.services[i].svc)
			a.Secret = secretNames(sp.services[i])
			// A part-way apply records nothing new of this: what was recorded stays.
			if a.Complete {
				a.File = fileRecord(sp.services[i].svc)
			} else if last := sp.services[i].last; last != nil {
				a.File = last.File
			}
		}
		sp.doc.Services[name] = &a
		return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			var pid int64
			if err := tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE name = ?`, in.Project).Scan(&pid); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return nil
				}
				return err
			}
			return saveApplied(ctx, tx, d.Box, pid, sp.doc, from)
		})
	}

	s := &stepper{ctx: ctx, reg: d.Registry, call: c}
	out := DeployOut{Services: []DeployedService{}, Kept: sp.kept}
	var deploys []int // of out.Services
	for _, one := range sp.services {
		name, ref := one.svc.Name, in.Project+"/"+one.svc.Name
		s.done, s.saved = []string{}, nil
		ds := DeployedService{Service: ref}
		use := func(setting string) string { return answer[name+"\x00"+setting] }
		switch {
		case one.leftOut() || !one.exists && use(sService) == UseKeep:
			ds.Note = "left out: it was deleted"
			err = save(name, applied{Complete: true, Vals: one.f, LeftOut: true})
		case one.built:
			ds.Note = "built from Git or an upload: not changed and not deployed"
			err = save(name, applied{Complete: true, Vals: one.f})
		default:
			err = applyService(s, in.Project, one, use, &ds)
			kept := toRecord(one.f, one.p, one.last, one.svc.Unset, use)
			if err == nil {
				err = save(name, kept)
				deploys = append(deploys, len(out.Services))
			} else if len(s.saved) > 0 {
				part := record(one.last, kept.Vals, s.saved)
				for _, k := range kept.Unknown {
					if !slices.Contains(part.Unknown, k) {
						delete(part.Vals, k)
						part.Unknown = append(part.Unknown, k)
					}
				}
				if serr := save(name, part); serr != nil {
					err = errors.Join(err, serr)
				}
			}
		}
		ds.Changes = s.done
		if err != nil {
			return DeployOut{}, partial(err, out, ref, ds)
		}
		out.Services = append(out.Services, ds)
	}
	if from.Ready != nil {
		if err := from.Ready(ctx); err != nil {
			return DeployOut{}, err
		}
	}
	if in.Deploy {
		if err := queueDeploys(d, s, &out, sp, deploys); err != nil {
			return DeployOut{}, err
		}
		switch {
		case slices.ContainsFunc(out.Services, func(d DeployedService) bool { return d.Note != "" && d.Note != noteUpToDate }):
			out.Notice = "Saved. Not every service is deployed: see each one."
		case !slices.ContainsFunc(out.Services, func(d DeployedService) bool { return d.Job != 0 }):
			out.Notice = "Saved. Nothing to deploy: every service is already up to date."
		default:
			out.Notice = "Saved, and the deploys are queued. A service that depends on another starts once that one is healthy."
		}
	} else {
		out.Notice = "Saved. Deploy the services to apply."
	}
	return out, nil
}

const (
	noteUpToDate = "already up to date"
	noteStopped  = "stopped, so it was not deployed: the settings are saved"
	noteLocked   = "locked, so it was not deployed: the settings are saved"
)

// queueDeploys queues the deploy of every applied service that has something to deploy, in the
// file's order. A service starts only after the deploys of the ones it names in depends_on have
// succeeded (plan 0044, "Waiting for the database"). A refused deploy leaves out that service
// and those that depend on it, and nothing else.
func queueDeploys(d Deps, s *stepper, out *DeployOut, sp *stackPlan, deploys []int) error {
	// waits are the queued jobs a follower of a service waits for: its own, or, when it needed
	// none, those it would have waited for itself.
	waits := map[string][]int64{}
	notStarted := map[string]bool{}
	base := s.ctx
	defer func() { s.ctx = base }()
	for _, i := range deploys {
		ds := &out.Services[i]
		var after []int64
		var failed string
		svc := sp.services[slices.IndexFunc(sp.services, func(p *servicePlan) bool { return sp.stack.Name+"/"+p.svc.Name == ds.Service })].svc
		for _, dep := range svc.DependsOn {
			if notStarted[dep] {
				failed = dep
			}
			after = append(after, waits[dep]...)
		}
		s.ctx = base
		// Plans 0052 and 0074: the settings are saved, and a stopped or locked service stays as
		// it is.
		kept, err := deploy.KeptBack(s.ctx, d.DB.R, ds.Service)
		if err != nil {
			return partial(err, *out, ds.Service, DeployedService{})
		}
		if kept != "" {
			ds.Note, waits[svc.Name] = noteStopped, after
			if kept == deploy.KeptLocked {
				ds.Note = noteLocked
			}
			continue
		}
		done, err := upToDate(d, s, ds)
		if err != nil {
			return partial(err, *out, ds.Service, DeployedService{})
		}
		if done {
			ds.Note, waits[svc.Name] = noteUpToDate, after
			continue
		}
		var res any
		if failed != "" {
			err = actions.Conflict("not started: %s/%s did not succeed", sp.stack.Name, failed)
		} else {
			if len(after) > 0 {
				s.ctx = deploy.WithAfter(base, after...)
			}
			res, err = s.run("services.deploy", map[string]any{"service": ds.Service})
		}
		var ue *actions.UserError
		switch {
		case errors.As(err, &ue) && errors.Is(err, actions.ErrConflict):
			ds.Note, notStarted[svc.Name] = ue.Msg, true
			if !strings.HasPrefix(ds.Note, "not started: ") {
				ds.Note = "not deployed: " + ds.Note
			}
		case err != nil:
			return partial(err, *out, ds.Service, DeployedService{})
		default:
			if r, ok := res.(deploy.DeployOut); ok {
				ds.Job, waits[svc.Name] = r.Job, []int64{r.Job}
			}
		}
	}
	return nil
}

// upToDate reports whether the service needs no deploy: its live version has the saved
// settings and it has not stopped. A person who wants the same tag pulled again deploys it.
func upToDate(d Deps, s *stepper, ds *DeployedService) (bool, error) {
	if ds.Created {
		return false, nil
	}
	same, err := deploy.UpToDate(s.ctx, d.DB, ds.Service)
	if err != nil || !same {
		return false, err
	}
	got, err := s.run("services.get", map[string]any{"service": ds.Service})
	if err != nil {
		return false, err
	}
	so, ok := got.(deploy.ServiceOut)
	return ok && so.State != deploy.ServiceExited && so.State != deploy.ServiceMissing && so.State != deploy.ServiceRestarting, nil
}

// partial turns a failure part-way through into a refusal that says what was done
// before it, keeping the kind of the failing action's error.
func partial(err error, out DeployOut, at string, cur DeployedService) error {
	var done []string
	for _, d := range out.Services {
		if len(d.Changes) > 0 {
			done = append(done, d.Service+" ("+strings.Join(d.Changes, ", ")+")")
		}
	}
	if len(cur.Changes) > 0 {
		done = append(done, at+" ("+strings.Join(cur.Changes, ", ")+")")
	}
	var queued []string
	for _, d := range out.Services {
		if d.Job != 0 {
			queued = append(queued, d.Service)
		}
	}
	msg := fmt.Sprintf("%s: %v", at, userText(err))
	if len(done) > 0 {
		msg += ". Already saved: " + strings.Join(done, "; ")
	}
	if len(queued) > 0 {
		msg += ". Already queued to deploy: " + strings.Join(queued, ", ")
	}
	nothing := len(done) == 0 && len(queued) == 0
	if nothing {
		msg += ". Nothing was changed"
	}
	kind := actions.ErrConflict
	for _, k := range []error{actions.ErrInvalidInput, actions.ErrNotFound, actions.ErrConflict, actions.ErrUnavailable, actions.ErrDenied} {
		if errors.Is(err, k) {
			kind = k
			break
		}
	}
	if kind == actions.ErrDenied {
		var de *actions.DeniedError
		if errors.As(err, &de) && nothing {
			return err // nothing done: the refusal as it is (mfa_required and the like)
		}
		kind = actions.ErrConflict
	}
	return &actions.UserError{Kind: kind, Msg: msg}
}

func userText(err error) string {
	var ue *actions.UserError
	if errors.As(err, &ue) {
		return ue.Msg
	}
	var de *actions.DeniedError
	if errors.As(err, &de) {
		return "refused: " + de.Reason
	}
	if errors.Is(err, actions.ErrInvalidInput) {
		return strings.TrimPrefix(err.Error(), "actions: invalid input: ")
	}
	return "the change could not be saved"
}

// applyService brings one service to its target: P with the file's value wherever it is
// taken. Only an action whose settings differ is run.
func applyService(s *stepper, project string, one *servicePlan, use func(string) string, ds *DeployedService) error {
	svc, ref := one.svc, project+"/"+one.svc.Name
	p, t := one.p, target(one.f, one.p, one.changes, use)
	envList := func(t, p state) []map[string]any {
		out := []map[string]any{}
		for _, k := range slices.Sorted(maps.Keys(t)) {
			name, ok := strings.CutPrefix(k, sEnv)
			if !ok {
				continue
			}
			value, secret := splitEnv(t[k])
			v := map[string]any{"name": name, "value": value, "secret": secret}
			if secret && t[k] == p[k] {
				v = map[string]any{"name": name, "secret": true, "keep": true}
			}
			out = append(out, v)
		}
		return out
	}
	num := func(v string) int { n, _ := strconv.Atoi(v); return n }
	created := !one.exists
	if created {
		// A new service takes everything from the file.
		t = maps.Clone(one.f)
		in := map[string]any{"project": project, "name": svc.Name, "image_ref": svc.Image, "stop_grace_s": num(t[sGrace])}
		if t[sPort] != "" {
			in["container_port"] = num(t[sPort])
		}
		if t[sPublic] != "" {
			in["public_port"] = num(t[sPublic])
		}
		if env := envList(t, state{}); len(env) > 0 {
			in["env"] = env
		}
		if err := s.change("services.create", in, sImage, sPort, sPublic, sGrace, sEnv); err != nil {
			return err
		}
		ds.Created = true
		p = state{sImage: t[sImage], sPort: t[sPort], sPublic: t[sPublic], sGrace: t[sGrace]}
		for k, v := range t {
			if strings.HasPrefix(k, sEnv) {
				p[k] = v
			}
		}
	}
	setVolumes := func() error {
		if !differ(t, p, sVolume) {
			return nil
		}
		vols := []map[string]any{}
		for _, k := range slices.Sorted(maps.Keys(t)) {
			target, ok := strings.CutPrefix(k, sVolume)
			if !ok {
				continue
			}
			source, bind, ro := splitMount(t[k])
			v := map[string]any{"kind": "volume", "name": source, "target": target, "read_only": ro}
			if bind {
				v = map[string]any{"kind": "bind", "path": source, "target": target, "read_only": ro}
			}
			vols = append(vols, v)
		}
		return s.change("services.set_volumes", map[string]any{"service": ref, "volumes": vols}, sVolume)
	}
	// A new service gets its volumes at once: a deploy of a half-made one, after a crash, does
	// not leave its data outside them.
	if created {
		if err := setVolumes(); err != nil {
			return err
		}
	}
	// Copies go down before a volume becomes writable, and go up after volumes are set.
	setCopies := func() error {
		if !differ(t, p, sReplicas) {
			return nil
		}
		return s.change("services.set_processes", map[string]any{"service": ref, "replicas": atLeastOne(t[sReplicas])}, sReplicas)
	}
	if !created {
		if err := setCopies(); err != nil {
			return err
		}
	}
	// Before the health kind: the save of the kind judges the check that is stored.
	if differ(t, p, runSettings...) {
		run := map[string]any{"init": t[sInit] == "true", "user": t[sUser], "working_dir": t[sWorkdir], "shm_mb": num(t[sShm])}
		if t[sEntrypoint] != "" {
			run["entrypoint"] = valueArgv(t[sEntrypoint])
		}
		if check := valueCheck(t[sCheck]); check != nil {
			run["healthcheck"] = check
		}
		if err := s.change("services.set_run_options", map[string]any{"service": ref, "run": run}, runSettings...); err != nil {
			return err
		}
	}
	upd := map[string]any{"service": ref}
	var updated []string
	if differ(t, p, sImage) {
		if policy.SameRepository(p[sImage], t[sImage]) {
			upd["image_ref"], updated = t[sImage], append(updated, sImage)
		} else if err := s.change("services.set_source", map[string]any{"service": ref, "image_ref": t[sImage]}, sImage); err != nil {
			return err
		}
	}
	if differ(t, p, sPort) && t[sPort] != "" {
		upd["container_port"], updated = num(t[sPort]), append(updated, sPort)
	}
	if differ(t, p, sGrace) {
		upd["stop_grace_s"], updated = num(t[sGrace]), append(updated, sGrace)
	}
	// Only the kind is written: how long a deploy waits follows from the check (deploy's
	// gate), and a wait chosen on the service page stays.
	if differ(t, p, sHealth) {
		kind := t[sHealth]
		if kind == "" {
			kind = defaultHealth(t[sPort] != "")
		}
		upd["health"], updated = map[string]any{"kind": kind}, append(updated, sHealth)
	}
	if len(updated) > 0 {
		if err := s.change("services.update", upd, updated...); err != nil {
			return err
		}
	}
	if differ(t, p, sPublic) {
		in := map[string]any{"service": ref, "clear": true}
		if t[sPublic] != "" {
			in = map[string]any{"service": ref, "public_port": num(t[sPublic])}
		}
		if err := s.change("services.set_public_port", in, sPublic); err != nil {
			return err
		}
	}
	if differ(t, p, sEnv) {
		if err := s.change("services.env_set", map[string]any{"service": ref, "base_version": one.envBase, "vars": envList(t, p)}, sEnv); err != nil {
			return err
		}
	}
	if differ(t, p, sCommand) {
		if err := s.change("services.set_command", map[string]any{"service": ref, "command": valueArgv(t[sCommand])}, sCommand); err != nil {
			return err
		}
	}
	if !created {
		if err := setVolumes(); err != nil {
			return err
		}
	}
	if differ(t, p, sMemory, sCPUs, sNNP) {
		in := map[string]any{"service": ref, "no_new_privileges": t[sNNP] == "true"}
		if t[sMemory] != "" {
			in["memory_mb"] = num(t[sMemory])
		}
		if t[sCPUs] != "" {
			in["cpus_milli"] = num(t[sCPUs])
		}
		if err := s.change("services.set_resources", in, sMemory, sCPUs, sNNP); err != nil {
			return err
		}
	}
	if created {
		return setCopies()
	}
	return nil
}

// pickWeb sets the service's web port: the one the person chose, else the one chosen last
// time, else the file's first.
func pickWeb(svc *Service, last *applied, web []WebPort) error {
	want, chosen := 0, false
	if v, ok := last.lookup(sPort); ok {
		want, _ = strconv.Atoi(v)
	}
	for _, w := range web {
		if w.Service == svc.Name {
			want, chosen = w.ContainerPort, true
		}
	}
	p := webPort(svc.Ports, want)
	if chosen && (p == nil || p.Target != want) {
		return actions.InvalidInput("web_ports: %s publishes no TCP port %d", svc.Name, want)
	}
	if p != nil {
		svc.ContainerPort, svc.PublicPort = p.Target, 0
		if p.Published >= 1024 {
			svc.PublicPort = p.Published
		}
	}
	return nil
}

// takenPorts are the server's ports that are in use, as "tcp/80", each with the service
// that has it, or "" for ServerDock's own and forwarded ones. What other programs on the
// server use is not known.
func takenPorts(ctx context.Context, d Deps) (map[string]string, error) {
	rows, err := d.DB.R.QueryContext(ctx, `SELECT 'tcp', s.public_port, p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id
		WHERE s.public_port IS NOT NULL
		UNION ALL SELECT f.proto, f.public_port, '' FROM port_forwards f`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for _, port := range d.ReservedPorts {
		out[fmt.Sprintf("tcp/%d", port)], out[fmt.Sprintf("udp/%d", port)] = "", ""
	}
	for rows.Next() {
		var proto, owner string
		var port int
		if err := rows.Scan(&proto, &port, &owner); err != nil {
			return nil, err
		}
		out[fmt.Sprintf("%s/%d", proto, port)] = owner
	}
	return out, rows.Err()
}

// secretName is what the web's environment import takes for a secret by its name.
var secretName = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)PASS|PWD|SECRET|TOKEN|KEY|CREDENTIAL|PRIVATE|DSN|DATABASE_URL|REDIS_URL`)
})

// problems are what would stop an apply or leave an app without a secret it needs: said
// by the check, before anything is saved. A web port that is taken is one; where the person
// chooses between the app and the file, the file is then not offered.
func (sp *stackPlan) problems(project string, owners map[string]string) []Problem {
	var out []Problem
	claimed := map[string]string{}
	for _, s := range sp.services {
		name := s.svc.Name
		if s.leftOut() || s.built {
			continue
		}
		if !s.exists && s.last == nil {
			for _, f := range s.svc.Needed {
				out = append(out, Problem{Path: "env_file." + clip(f, 80), Reason: fmt.Sprintf("paste its lines: %s reads its variables from it", name)})
			}
		}
		for _, k := range slices.Sorted(maps.Keys(s.svc.Unset)) {
			env, ok := strings.CutPrefix(k, sEnv)
			if !ok || s.p[k] != "" {
				continue
			}
			for _, v := range slices.Compact(slices.Sorted(slices.Values(s.svc.Unset[k]))) {
				if secretName().MatchString(v) || secretName().MatchString(env) {
					out = append(out, Problem{Path: "variables." + clip(v, 60), Reason: fmt.Sprintf("no value was given, and %s of %s looks like a secret: give it a value, or add it empty, without Secret, to leave it empty", clip(env, 60), name)})
				}
			}
		}
		for _, k := range slices.Sorted(maps.Keys(s.f)) {
			env, ok := strings.CutPrefix(k, sEnv)
			if !ok || s.f[k] == s.p[k] {
				continue
			}
			// A new app's values are stored as they are (plan 0051 D6): saying so beats
			// running the reference's text.
			if value, _ := splitEnv(s.f[k]); !s.exists && policy.HasEnvRefSyntax(value) {
				out = append(out, Problem{Path: "services." + name + ".environment." + clip(env, 60),
					Reason: "a new app cannot refer to a shared variable yet: leave the line out, then add the reference on the app's variables"})
			}
			if value, secret := splitEnv(s.f[k]); secret && len(value) < policy.MinSecretLen {
				out = append(out, Problem{Path: "services." + name + ".environment." + clip(env, 60),
					Reason: fmt.Sprintf("it is secret and stays secret: a secret value has at least %d characters, or none", policy.MinSecretLen)})
			}
		}
		port := s.f[sPublic]
		if port == "" {
			continue
		}
		ref := project + "/" + name
		owner, used := owners["tcp/"+port]
		if other, ok := claimed[port]; ok {
			owner, used = other, true
		}
		claimed[port] = ref
		if !used || owner == ref {
			continue
		}
		why := fmt.Sprintf("port %s is in use on this server", port)
		i := slices.IndexFunc(s.changes, func(c Change) bool { return c.Setting == sPublic })
		switch {
		case !s.exists || i >= 0 && s.changes[i].Kind == KindChange:
			out = append(out, Problem{Path: "services." + name + ".ports", Reason: why + ": choose another"})
		case i >= 0 && s.changes[i].Kind == KindConflict:
			s.changes[i].Options, s.changes[i].Note = []string{UseKeep}, why
		}
	}
	return out
}
