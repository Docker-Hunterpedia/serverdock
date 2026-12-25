package compose

// "What does this file change?" (plan 0045, "What changed"): the applied state of a project
// beside a Compose file, for previews.compose_diff and for the view before compose.deploy.
// Applied is what the file said when it was last applied, and where that is not known, what
// the app has. Nothing is changed and nothing is applied.
//
// The file is a stranger's text and the app holds secrets, so: of a variable only its name is
// ever answered; a text that holds the value of a variable, or looks as if it held a
// password, is not answered at all; and every text is cleaned and cut.

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// What a service or a field of DiffView is.
const (
	DiffAdded   = "added"
	DiffRemoved = "removed"
	DiffChanged = "changed"
	// DiffUnknown: the file takes it from a variable that is not there to read.
	DiffUnknown = "not_compared"
)

// Bounds of one answer.
const (
	maxDiffServices = 200
	maxDiffFields   = 400
	maxDiffName     = 200
)

// DiffView is what a file changes.
type DiffView struct {
	Services  []DiffService `json:"services" doc:"only those that differ: the file's in its order, then the removed ones"`
	Unchanged []string      `json:"unchanged" doc:"services without a difference"`
	Truncated bool          `json:"truncated,omitempty" doc:"there is more than is listed"`
}

// DiffService is one service that differs.
type DiffService struct {
	Service string `json:"service" doc:"the service's name"`
	Status  string `json:"status" doc:"added, removed (the file no longer lists it) or changed"`
	// Base says what "old" is.
	Base   string      `json:"base,omitempty" doc:"applied: what the last applied file said; settings: what the app has, as no file was applied"`
	Fields []DiffField `json:"fields"`
}

// DiffField is one setting that differs. Every text in it was written by whoever wrote the
// file or set up the app.
type DiffField struct {
	Field  string `json:"field" doc:"image, command, entrypoint, user, working_dir, container_port, public_port, stop_grace_s, memory_mb, cpus_milli, no_new_privileges, init, shm_mb, healthcheck, replicas, env or volume"`
	Name   string `json:"name,omitempty" doc:"of env the variable's name, of volume the path in the container"`
	Change string `json:"change" doc:"added, removed, changed or not_compared"`
	Old    string `json:"old,omitempty"`
	New    string `json:"new,omitempty"`
	Hidden bool   `json:"hidden,omitempty" doc:"the values differ and are not shown: always for env"`
	Host   bool   `json:"host,omitempty" doc:"a port of the server, or a mount, that production gets"`
}

// diffSide is one service of the file beside what was there before it.
type diffSide struct {
	name      string
	exists    bool
	built     bool // built from Git or an upload: there is no image to compare
	f, p      state
	last      *applied
	unset     map[string][]string
	newVolume []string
}

// base is the applied state: the record, and the app where the record does not say.
func (s diffSide) base() (state, string) {
	if s.last == nil || !s.last.Complete {
		return s.p, "settings"
	}
	out := maps.Clone(s.last.Vals)
	if out == nil {
		out = state{}
	}
	for _, k := range s.last.Unknown {
		if v := s.p[k]; v != "" {
			out[k] = v
		} else {
			delete(out, k)
		}
	}
	return out, "applied"
}

// secretTexts are the values no answer may hold: every variable of every side.
type secretTexts struct {
	part  []string        // found anywhere in a text
	words map[string]bool // short ones, found as a word of their own
}

func (t *secretTexts) add(st state) {
	for k, v := range st {
		if !strings.HasPrefix(k, sEnv) {
			continue
		}
		value, secret := splitEnv(v)
		switch {
		case value == "":
		case len(value) >= 3:
			t.part = append(t.part, value)
		case secret:
			t.words[value] = true
		}
	}
}

// credentials is a text that looks as if it held a password of its own.
var credentials = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)://[^/\s"']*:[^/\s"']*@|^[^/\s]*:[^/\s]*@|(passw(or)?d|passwd|secret|token|api[-_]?key|access[-_]?key|authorization|bearer)["']?([=:]|",")\s*\S|--?(passw(or)?d|passwd|secret|token|api[-_]?key|requirepass)\s+\S`)
})

// holds reports whether any of the texts may not be shown.
func (t *secretTexts) holds(texts ...string) bool {
	for _, text := range texts {
		if credentials().MatchString(text) {
			return true
		}
		for _, v := range t.part {
			if strings.Contains(text, v) {
				return true
			}
		}
		if len(t.words) > 0 && slices.ContainsFunc(strings.FieldsFunc(text, func(r rune) bool {
			return strings.ContainsRune(" \t\n=:,;\"'[]", r)
		}), func(w string) bool { return t.words[w] }) {
			return true
		}
	}
	return false
}

// parts are a value of the comparison as the texts to look through: an argument list's
// arguments and a check's command as they are, without JSON's escapes.
func parts(key, v string) []string {
	out := []string{v, words(key, v)}
	switch key {
	case sCommand, sEntrypoint:
		argv := valueArgv(v)
		out = append(append(out, argv...), strings.Join(argv, " "))
	case sCheck:
		if h := valueCheck(v); h != nil {
			out = append(append(out, h.Shell, strings.Join(h.Command, " ")), h.Command...)
		}
	}
	return out
}

func clean(s string) string { return agent.CleanText(s, maxShown) }

// fields lists where the file's state differs from the base.
func (s diffSide) fields(base state, hide *secretTexts) []DiffField {
	keys := map[string]bool{}
	for k := range base {
		keys[k] = true
	}
	for k := range s.f {
		keys[k] = true
	}
	for k := range s.unset {
		keys[k] = true
	}
	out := []DiffField{}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		old, is := base[k], s.f[k]
		_, unknown := s.unset[k]
		d := DiffField{Field: k}
		env := strings.HasPrefix(k, sEnv)
		if env {
			d.Field, d.Name, d.Hidden = "env", clean(strings.TrimPrefix(k, sEnv)), true
			// Only the value is compared: whether it is secret is not the file's to change.
			if old != "" && is != "" {
				a, _ := splitEnv(old)
				b, _ := splitEnv(is)
				if a == b {
					is = old
				}
			}
		} else if target, ok := strings.CutPrefix(k, sVolume); ok {
			d.Field, d.Name = "volume", target
		}
		switch {
		case k == sHealth: // said by healthcheck
			continue
		case k == sImage && s.built:
			continue
		case k == sPort && is == "" && !unknown: // a file cannot take a port away
			continue
		case unknown:
			d.Change, d.Hidden = DiffUnknown, env
		case old == is:
			continue
		case !s.exists || old == "":
			d.Change = DiffAdded
		case is == "":
			d.Change = DiffRemoved
		default:
			d.Change = DiffChanged
		}
		d.Host = d.Change != DiffRemoved && (k == sPublic || d.Field == "volume")
		if !env {
			texts := []string{d.Name}
			if old != "" {
				texts = append(texts, parts(k, old)...)
			}
			if is != "" {
				texts = append(texts, parts(k, is)...)
			}
			switch {
			case hide.holds(texts...):
				d.Hidden = true
			case d.Change == DiffUnknown:
			case old != "" && is != "":
				a, b := apart(k, old, is)
				d.Old, d.New = clean(a), clean(b)
			default:
				d.Old, d.New = clean(words(k, old)), clean(words(k, is))
			}
			if hide.holds(d.Name) {
				d.Name = ""
			}
			d.Name = clean(d.Name)
		}
		out = append(out, d)
	}
	return out
}

// diffView is the one comparison. removed are the services the file no longer lists.
func diffView(sides []diffSide, removed []string, others ...state) *DiffView {
	hide := &secretTexts{words: map[string]bool{}}
	for _, s := range sides {
		hide.add(s.f)
		hide.add(s.p)
		if s.last != nil {
			hide.add(s.last.Vals)
		}
	}
	for _, st := range others {
		hide.add(st)
	}
	out := &DiffView{Services: []DiffService{}, Unchanged: []string{}}
	total := 0
	for _, s := range sides {
		base, from := s.base()
		if !s.exists {
			base, from = state{}, ""
		}
		fields := s.fields(base, hide)
		if total += len(fields); total > maxDiffFields {
			fields, out.Truncated = fields[:max(0, len(fields)-(total-maxDiffFields))], true
		}
		status := DiffChanged
		if !s.exists {
			status = DiffAdded
		} else if len(fields) == 0 && total <= maxDiffFields {
			out.Unchanged = append(out.Unchanged, clean(s.name))
			continue
		}
		out.Services = append(out.Services, DiffService{Service: clean(s.name), Status: status, Base: from, Fields: fields})
	}
	slices.Sort(removed)
	for _, name := range slices.Compact(removed) {
		if len(out.Services) >= maxDiffServices {
			out.Truncated = true
			break
		}
		out.Services = append(out.Services, DiffService{Service: agent.CleanText(name, maxDiffName), Status: DiffRemoved, Fields: []DiffField{}})
	}
	return out
}

// view is the comparison of a plan of compose.check, whose file has its variables.
func (sp *stackPlan) view() *DiffView {
	sides := make([]diffSide, len(sp.services))
	for i, s := range sp.services {
		sides[i] = diffSide{name: s.svc.Name, exists: s.exists, built: s.built, f: s.f, p: s.p, last: s.last, unset: s.svc.Unset}
	}
	removed := make([]string, 0, len(sp.kept))
	for _, ref := range sp.kept {
		_, name, _ := strings.Cut(ref, "/")
		removed = append(removed, name)
	}
	others := []state{}
	for _, l := range sp.doc.Services {
		if l != nil {
			others = append(others, l.Vals)
		}
	}
	return diffView(sides, removed, others...)
}

// Review is what a Compose file of a repository would change in a project. A file that is
// refused is no error: refused then names the places, and nothing else of it, as a reason
// can quote the file.
func Review(ctx context.Context, d Deps, c actions.Call, project string, file []byte) (view *DiffView, refused []string, err error) {
	if d.DB == nil || d.Box == nil || d.Registry == nil {
		return nil, nil, errUnavailable()
	}
	st, err := loadStack(Inline(file), project, nil, nil, true)
	if err != nil {
		var ce *Error
		if !errors.As(err, &ce) {
			return nil, []string{"(file)"}, nil
		}
		for _, p := range ce.Problems {
			refused = append(refused, clean(p.Path))
		}
		return nil, slices.Compact(refused), nil
	}

	have := map[string]int64{}
	git := map[string]bool{}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT s.name, s.id, EXISTS(SELECT 1 FROM git_sources g WHERE g.service_id = s.id)
		FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ?`, project)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var id int64
		var built bool
		if err := rows.Scan(&name, &id, &built); err != nil {
			return nil, nil, err
		}
		have[name], git[name] = id, built
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()
	doc := appliedDoc{Services: map[string]*applied{}}
	var pid int64
	switch err := d.DB.R.QueryRowContext(ctx, `SELECT id FROM projects WHERE name = ?`, project).Scan(&pid); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil, actions.NotFound("there is no project %s", project)
	case err != nil:
		return nil, nil, err
	default:
		if doc, _, _, err = loadApplied(ctx, d.DB.R, d.Box, pid); err != nil {
			return nil, nil, err
		}
	}

	s := &stepper{ctx: ctx, reg: d.Registry, call: c}
	apps := map[string]state{}
	builtApps := map[string]bool{}
	for name, id := range have {
		ref := project + "/" + name
		got, err := s.run("services.get", map[string]any{"service": ref})
		if err != nil {
			return nil, nil, err
		}
		so, ok := got.(deploy.ServiceOut)
		if !ok {
			return nil, nil, errors.New("compose: unexpected services.get output")
		}
		values, _, err := deploy.Current(ctx, d.DB, d.Box, id)
		if err != nil {
			return nil, nil, actions.Unavailable("the variables of %s cannot be read right now", ref)
		}
		vars := make([]deploy.EnvVarOut, 0, len(values))
		for n := range values {
			vars = append(vars, deploy.EnvVarOut{Name: n})
		}
		apps[name] = appState(so, vars, values)
		builtApps[name] = git[name] || so.ImageRef == ""
	}

	listed := map[string]bool{}
	sides := []diffSide{}
	for _, svc := range st.Services {
		listed[svc.Name] = true
		last := doc.Services[svc.Name]
		if err := pickWeb(&svc, last, nil); err != nil {
			return nil, []string{clean("services." + svc.Name + ".ports")}, nil
		}
		p, exists := apps[svc.Name]
		// A service with "build" has no image to compare either.
		sides = append(sides, diffSide{name: svc.Name, exists: exists, built: builtApps[svc.Name] || svc.Image == "",
			f: fileState(svc), p: p, last: last, unset: svc.Unset})
	}
	removed := []string{}
	others := []state{}
	for name, p := range apps {
		others = append(others, p)
		if !listed[name] {
			removed = append(removed, name)
		}
	}
	for _, l := range doc.Services {
		if l != nil {
			others = append(others, l.Vals)
		}
	}
	return diffView(sides, removed, others...), nil, nil
}
