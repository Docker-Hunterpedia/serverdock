package compose

// "What does this file change?" (plan 0045, "What changed"): the applied state of a project
// beside a Compose file, for previews.compose_diff and for the view before compose.deploy.
// Applied is what the file said when it was last applied, and where that is not known, what
// the app has. Nothing is changed and nothing is applied.
//
// The file is a stranger's text and the app holds secrets. Of a variable only its name is ever
// answered. Command, entrypoint, health check and working directory are the settings a
// password can stand in: such a text is not answered when it looks as if it held one, and an
// old one, which whoever asks did not write, also when it holds a stored value. A new text is
// never held against a stored value: "not shown" would confirm a guess written into a file.
// Every text is cleaned and cut, and says so.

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
	"github.com/Docker-Hunterpedia/serverdock/internal/appconfig"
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
	Name   string `json:"name,omitempty" doc:"of env the variable's name as the file or the app writes it, of volume the path in the container"`
	Change string `json:"change" doc:"added, removed, changed or not_compared"`
	Old    string `json:"old,omitempty"`
	New    string `json:"new,omitempty"`
	Hidden bool   `json:"hidden,omitempty" doc:"of env: values are never shown"`
	// Old and New apart: each is withheld, or cut, by itself.
	OldHidden bool `json:"old_hidden,omitempty" doc:"the old text may hold a password or a stored value and is not shown"`
	NewHidden bool `json:"new_hidden,omitempty" doc:"the new text looks as if it held a password and is not shown"`
	OldCut    bool `json:"old_cut,omitempty" doc:"old is only the start and the end of the text"`
	NewCut    bool `json:"new_cut,omitempty" doc:"new is only the start and the end of the text"`
	Unshown   bool `json:"unshown,omitempty" doc:"old and new are shown alike: they differ in characters or in a part that is not shown"`
	Host      bool `json:"host,omitempty" doc:"a port of the server, or a mount, that production gets"`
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

// stored are the values an old text must not hold: every variable of the apps and of the
// applied record, each once. Those of the file are not among them, or whoever writes it
// could hide any change. A secret is at least 8 bytes (services.env_set); under 3, a value
// stands in every text.
type stored struct {
	values map[string]bool
	seen   map[string]bool // by text
}

func newStored() *stored { return &stored{values: map[string]bool{}, seen: map[string]bool{}} }

func (t *stored) add(st state) {
	for k, v := range st {
		if !strings.HasPrefix(k, sEnv) {
			continue
		}
		if value, _ := splitEnv(v); len(value) >= 3 {
			t.values[value] = true
		}
	}
}

func (t *stored) in(text string) bool {
	found, ok := t.seen[text]
	if !ok {
		for v := range t.values {
			if found = strings.Contains(text, v); found {
				break
			}
		}
		t.seen[text] = found
	}
	return found
}

// passwords are, besides appconfig's shapes of tokens and keys, the ways a password stands in
// a command. A shape is never complete.
var passwords = sync.OnceValue(func() *regexp.Regexp {
	const word = `(?:pass|passwd|password|pwd|secret|token|auth|authorization|bearer|api[-_]?key|access[-_]?key|[-_]key)`
	return regexp.MustCompile(`(?i)` +
		// A user before the host of a URL, with or without a password that may hold "/".
		`://[^/\s"'@]+@|://[^/\s"':]*:[^\s"']*@|(?:^|\s)[^/\s:@]+:[^/\s@]*@` +
		// Flags: --pass, --pwd=, --secret-key-base, --key=, -u user:pass, -pPASSWORD.
		`|(?:^|\s)--?[a-z0-9_-]*(?:pass|pwd|secret|token|auth|key)[a-z0-9_-]*(?:\s+|=)\S|(?:^|\s)(?:-u|--user)(?:\s+|=)?[^\s:]+:\S|(?:^|\s)-p[^\s=-]\S` +
		// Assignments and headers.
		`|` + word + `[a-z0-9_-]*["']?\s*[=:]\s*\S|(?:authorization|bearer)\s+\S`)
})

func looksSecret(text string) bool {
	return appconfig.SecretShape(text) || passwords().MatchString(text)
}

// shaped are the settings a password can stand in. Nothing else is ever withheld: an image, a
// port, a limit, the copies, the user and a mount are what a reviewer has to see.
func shaped(key string) bool {
	return key == sCommand || key == sEntrypoint || key == sCheck || key == sWorkdir
}

// plain is a value of the comparison as the one text to look through: an argument list and a
// check's command without JSON's escapes.
func plain(key, v string) string {
	switch key {
	case sCommand, sEntrypoint:
		return strings.Join(valueArgv(v), " ")
	case sCheck:
		if h := valueCheck(v); h != nil {
			return h.Shell + strings.Join(h.Command, " ")
		}
	}
	return v
}

// shownText is a text of the answer: cleaned, and of a long one the start and the end.
func shownText(key, v string) (string, bool) {
	s := words(key, v)
	whole := agent.CleanText(s, len(s)*4+8)
	r := []rune(whole)
	if len(r) <= maxShown {
		return whole, false
	}
	return string(r[:maxShown*2/3]) + " … " + string(r[len(r)-maxShown/3:]), true
}

func clean(s string) string { return agent.CleanText(s, maxShown) }

// fields lists where the file's state differs from the base.
func (s diffSide) fields(base state, hide *stored) []DiffField {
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
			d.Field, d.Name = "volume", clean(target)
		}
		switch {
		case k == sHealth: // said by healthcheck
			continue
		case k == sImage && s.built:
			continue
		case k == sPort && is == "" && !unknown: // a file cannot take a port away
			continue
		case unknown:
			d.Change = DiffUnknown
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
		if !env && d.Change != DiffUnknown {
			if old != "" {
				// The app's current value is what services.get shows, and whoever may set it could
				// write guesses there: only an older one is held against stored values.
				if t := plain(k, old); shaped(k) && (looksSecret(t) || old != s.p[k] && hide.in(t)) {
					d.OldHidden = true
				} else {
					d.Old, d.OldCut = shownText(k, old)
				}
			}
			if is != "" {
				// By its shape only: never held against a stored value.
				if shaped(k) && looksSecret(plain(k, is)) {
					d.NewHidden = true
				} else {
					d.New, d.NewCut = shownText(k, is)
				}
			}
			d.Unshown = d.Old != "" && d.Old == d.New
		}
		out = append(out, d)
	}
	return out
}

// oneView is held while a view is made: a file can ask for seconds of processor time, and one
// at a time leaves the rest to the server.
var oneView = sync.OnceValue(func() chan struct{} { return make(chan struct{}, 1) })

func holdView(ctx context.Context) (release func(), err error) {
	select {
	case oneView() <- struct{}{}:
		return func() { <-oneView() }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// diffView is the one comparison. removed are the services the file no longer lists, others
// the states whose values no old text may hold.
func diffView(ctx context.Context, sides []diffSide, removed []string, others ...state) (*DiffView, error) {
	hide := newStored()
	for _, s := range sides {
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
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if total >= maxDiffFields {
			out.Truncated = true
			break
		}
		base, from := s.base()
		if !s.exists {
			base, from = state{}, ""
		}
		fields := s.fields(base, hide)
		if room := maxDiffFields - total; len(fields) > room {
			fields, out.Truncated = fields[:room], true
		}
		total += len(fields)
		status := DiffChanged
		if !s.exists {
			status = DiffAdded
		} else if len(fields) == 0 {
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
	return out, nil
}

// projectValues are the variables of every service of a project, listed by a file or not:
// no old text of a view may hold one. One that cannot be read fails the view. A secret is at
// least 8 bytes (services.env_set), so the flag is not needed to find it.
func projectValues(ctx context.Context, d Deps, project string) ([]state, error) {
	rows, err := d.DB.R.QueryContext(ctx, `SELECT s.id, s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ?`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := map[string]int64{}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		ids[name] = id
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	out := make([]state, 0, len(ids))
	for name, id := range ids {
		values, _, err := deploy.Current(ctx, d.DB, d.Box, id)
		if err != nil {
			return nil, actions.Unavailable("the variables of %s/%s cannot be read right now", project, name)
		}
		st := state{}
		for n, v := range values {
			st[sEnv+n] = envValue(v, false)
		}
		out = append(out, st)
	}
	return out, nil
}

// view is the comparison of a plan of compose.check, whose file has its variables. values
// are projectValues'.
func (sp *stackPlan) view(ctx context.Context, values []state) (*DiffView, error) {
	release, err := holdView(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	sides := make([]diffSide, len(sp.services))
	for i, s := range sp.services {
		sides[i] = diffSide{name: s.svc.Name, exists: s.exists, built: s.built, f: s.f, p: s.p, last: s.last, unset: s.svc.Unset}
	}
	removed := make([]string, 0, len(sp.kept))
	for _, ref := range sp.kept {
		_, name, _ := strings.Cut(ref, "/")
		removed = append(removed, name)
	}
	others := slices.Clone(values)
	for _, l := range sp.doc.Services {
		if l != nil {
			others = append(others, l.Vals)
		}
	}
	return diffView(ctx, sides, removed, others...)
}

// Review is what a Compose file of a repository would change in a project. A file that is
// refused is no error: refused then names the places, and nothing else of it, as a reason
// can quote the file.
func Review(ctx context.Context, d Deps, c actions.Call, project string, file []byte) (view *DiffView, refused []string, err error) {
	if d.DB == nil || d.Box == nil || d.Registry == nil {
		return nil, nil, errUnavailable()
	}
	release, err := holdView(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer release()
	st, err := loadStack(Inline(file), project, nil, nil, true)
	if err != nil {
		var ce *Error
		if !errors.As(err, &ce) {
			return nil, []string{"(file)"}, nil
		}
		for _, p := range ce.Problems {
			refused = append(refused, place(p.Path))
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
			return nil, []string{place("services." + svc.Name + ".ports")}, nil
		}
		p, exists := apps[svc.Name]
		// A service with "build" has no image to compare either.
		sides = append(sides, diffSide{name: svc.Name, exists: exists, built: builtApps[svc.Name] || svc.Image == "",
			f: fileState(svc), p: p, last: last, unset: svc.Unset})
	}
	removed := []string{}
	others, err := projectValues(ctx, d, project)
	if err != nil {
		return nil, nil, err
	}
	for name := range apps {
		if !listed[name] {
			removed = append(removed, name)
		}
	}
	for _, l := range doc.Services {
		if l != nil {
			others = append(others, l.Vals)
		}
	}
	view, err = diffView(ctx, sides, removed, others...)
	return view, nil, err
}

var segment = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}(\[[0-9]{1,6}\])*$`) })

// place is a problem's path as far as it is made of names: a key is what the author wrote,
// and "NAME=value" as a key is a common slip.
func place(path string) string {
	if path == "(file)" {
		return path
	}
	parts := strings.Split(path, ".")
	for i, p := range parts {
		if !segment().MatchString(p) {
			parts = parts[:i]
			break
		}
	}
	if len(parts) == 0 {
		return "(file)"
	}
	return strings.Join(parts, ".")
}
