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

const neverCompared = "Never compared: labels, restart, tty, container_name, ports that are not published, an empty command, " +
	"a disabled health check, and other keys that ServerDock accepts and does nothing with."

// Bounds of one answer.
const (
	maxDiffServices = 200
	maxDiffFields   = 400
	maxDiffName     = 200
)

// DiffView is what a file changes.
type DiffView struct {
	Services   []DiffService `json:"services" doc:"those that differ or could not be compared: the file's in its order, then the removed ones"`
	Unchanged  []string      `json:"unchanged" doc:"services without a difference"`
	Truncated  bool          `json:"truncated,omitempty" doc:"there is more than is listed: variables (see env_cut) or removed services"`
	NotChecked []string      `json:"not_checked,omitempty" doc:"places of the file that were not checked, as a variable is not there: a deploy may still refuse them"`
	// NeverCompared is to be shown with the view: "unchanged" says nothing of these.
	NeverCompared string `json:"never_compared" doc:"what of a file is never compared, a sentence to show with the view"`
}

// DiffService is one service that differs, or of which something could not be compared.
type DiffService struct {
	Service string `json:"service" doc:"the service's name"`
	Status  string `json:"status" doc:"added, removed (the file no longer lists it), changed, or not_compared: nothing of it is known to differ, and not everything could be compared"`
	// Base says what "old" is.
	Base   string      `json:"base,omitempty" doc:"applied: what the last applied file said; settings: what the app has, as no file was applied"`
	Fields []DiffField `json:"fields"`
	EnvCut bool        `json:"env_cut,omitempty" doc:"not every variable that differs is listed"`
}

// DiffField is one setting that differs. Every text in it was written by whoever wrote the
// file or set up the app.
type DiffField struct {
	Field  string `json:"field" doc:"source (an image or a build from the repository), image, command, entrypoint, ports (published ports besides the web one), public_port, container_port, volume, memory_mb, cpus_milli, user, working_dir, stop_grace_s, no_new_privileges, init, shm_mb, healthcheck, replicas, depends_on, env_file or env"`
	Name   string `json:"name,omitempty" doc:"of env the variable's name as the file or the app writes it, of volume the path in the container"`
	Change string `json:"change" doc:"added, removed, changed or not_compared"`
	Old    string `json:"old,omitempty"`
	New    string `json:"new,omitempty"`
	// Variable: new is the text as written in the file, with its ${...} standing.
	Variable bool `json:"depends_on_variable,omitempty" doc:"it depends on a variable that is not there: new is the text as written in the file"`
	Hidden   bool `json:"hidden,omitempty" doc:"of env: values are never shown"`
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
	svc    Service // the file's
	exists bool
	built  bool // built from Git or an upload
	f, p   state
	last   *applied
	// source is what a built app is built from, appPorts its further public ports.
	source   string
	appPorts []string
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

// The text is looked at as it is and with what stands between the words of a list or a
// mapping as written taken away.
func looksSecret(text string) bool {
	words := between.Replace(text)
	return appconfig.SecretShape(text) || passwords().MatchString(text) || appconfig.SecretShape(words) || passwords().MatchString(words)
}

var between = strings.NewReplacer("[", " ", "]", " ", "{", " ", "}", " ", ",", " ", `"`, " ", "'", " ")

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
func shownText(s string) (string, bool) {
	whole := agent.CleanText(s, len(s)*4+8)
	r := []rune(whole)
	if len(r) <= maxShown {
		return whole, false
	}
	return string(r[:maxShown*2/3]) + " … " + string(r[len(r)-maxShown/3:]), true
}

func clean(s string) string { return agent.CleanText(s, maxShown) }

// old puts the old text into d. heldAgainstValues: it is not what the app has now.
func (d *DiffField) old(key, text string, heldAgainstValues bool, hide *stored) {
	if text == "" {
		return
	}
	if t := plain(key, text); shaped(key) && (looksSecret(t) || heldAgainstValues && hide.in(t)) {
		d.OldHidden = true
		return
	}
	d.Old, d.OldCut = shownText(words(key, text))
}

// new puts a new text into d, said as words. By its shape only: never held against a stored
// value.
func (d *DiffField) new(key, plainText, said string) {
	if said == "" {
		return
	}
	if shaped(key) && looksSecret(plainText) {
		d.NewHidden = true
		return
	}
	d.New, d.NewCut = shownText(said)
}

// written puts into d the new text as the file writes it. It is withheld by its shape for
// every setting but the image, whose name a reviewer has to see: a mapping can hold more
// than the setting it is read for.
func (d *DiffField) written(key, text string) {
	if key != sImage && text != "" && looksSecret(text) {
		d.NewHidden = true
		return
	}
	if text != "" {
		d.New, d.NewCut = shownText(text)
	}
}

// sameText reports whether the setting stands in the file as it did when it was applied. It
// counts only where a variable is not there: with its value, the values are compared.
func (s diffSide) sameText(key string) bool {
	if s.last == nil || s.last.File == nil {
		return false
	}
	// A text that could not be read to its end has no hash, and is never the same.
	hash, ok := s.svc.WrittenHash[key]
	return ok && s.last.File.Written[key] == hash
}

func (s diffSide) lacking(key string) bool {
	_, ok := s.svc.Unset[key]
	return ok
}

// dependent is a setting a variable without a value went into: the text as written, unless
// it is the text that was applied.
func (s diffSide) dependent(field, key, old string, held bool, hide *stored) []DiffField {
	if s.sameText(key) {
		return nil
	}
	d := DiffField{Field: field, Change: DiffUnknown}
	d.Variable = len(s.svc.Unset[key]) > 0
	d.old(key, old, held, hide)
	text := s.svc.AsWritten[key]
	if key == sSource && s.svc.Build != nil {
		text = s.svc.Build.Written
	}
	d.written(key, text)
	// What it would be is not known, so it may be a port or a mount of the server.
	d.Host = field == "volume" || field == sPorts
	return []DiffField{d}
}

func changeOf(exists bool, old, is string) string {
	switch {
	case !exists || old == "":
		return DiffAdded
	case is == "":
		return DiffRemoved
	}
	return DiffChanged
}

// sourceField compares where the image comes from, when one side builds it: nil when there
// is nothing to say. handled: the image is said here and not as a setting of its own.
func (s diffSide) sourceField(base state, hide *stored) (out []DiffField, handled bool) {
	b := s.svc.Build
	if b == nil && !(s.exists && s.built) {
		return nil, false
	}
	old := ""
	switch {
	case s.exists && s.built:
		old = s.source
	case s.exists && base[sImage] != "":
		old = "image " + base[sImage]
	}
	if b == nil {
		// The image the file named when it was applied, unchanged, changes nothing: a file
		// cannot replace a build.
		if v, ok := s.last.lookup(sImage); ok && v == s.f[sImage] && !s.lacking(sImage) {
			return nil, true
		}
		if s.lacking(sImage) {
			return s.dependent("source", sImage, old, false, hide), true
		}
		d := DiffField{Field: "source", Change: changeOf(true, old, s.f[sImage])}
		d.Old, d.OldCut = shownText(old)
		d.New, d.NewCut = shownText("image " + s.f[sImage])
		return []DiffField{d}, true
	}
	// The image beside a build is only the name the built one gets: named, not compared.
	var beside []DiffField
	if image := s.svc.Image; image != "" {
		if s.lacking(sImage) {
			image = s.svc.AsWritten[sImage]
		}
		d := DiffField{Field: sImage, Change: DiffUnknown}
		d.written(sImage, image)
		beside = []DiffField{d}
	}
	if s.lacking(sSource) {
		return append(s.dependent("source", sSource, old, false, hide), beside...), true
	}
	is := buildText(b.Context, b.Dockerfile)
	if old == is && len(b.Other) == 0 {
		return beside, true
	}
	d := DiffField{Field: "source", Change: changeOf(s.exists, old, is)}
	if len(b.Other) > 0 {
		if old == is {
			d.Change = DiffUnknown
		}
		is += ", also sets (not compared): " + named(b.Other)
	}
	d.Old, d.OldCut = shownText(old)
	// Looked at as written: cleaned, the "//" of an address with a password is gone.
	if looksSecret(b.Context) || looksSecret(b.Dockerfile) {
		d.NewHidden = true
	} else {
		d.New, d.NewCut = shownText(is)
	}
	return append([]DiffField{d}, beside...), true
}

// portsField compares the published ports besides the web one.
func (s diffSide) portsField(hide *stored) []DiffField {
	if s.lacking(sPorts) {
		return s.dependent(sPorts, sPorts, "", false, hide)
	}
	is, applied := otherPorts(s.svc), s.last != nil && s.last.File != nil
	var old []string
	switch {
	case applied:
		old = s.last.File.Ports
	case s.exists:
		old = s.appPorts
	}
	more := slices.ContainsFunc(is, func(p string) bool { return !slices.Contains(old, p) })
	// Without an applied file, a port somebody opened by hand is not the file's to close.
	if slices.Equal(old, is) || !applied && !more {
		return nil
	}
	d := DiffField{Field: sPorts, Change: changeOf(s.exists, strings.Join(old, ", "), strings.Join(is, ", ")), Host: more}
	d.Old, d.OldCut = shownText(strings.Join(old, ", "))
	d.New, d.NewCut = shownText(strings.Join(is, ", "))
	return []DiffField{d}
}

// envFileField compares the names of the env_files. What they hold is never here.
func (s diffSide) envFileField(hide *stored) []DiffField {
	if s.lacking(sEnvFile) {
		return s.dependent(sEnvFile, sEnvFile, "", false, hide)
	}
	is := strings.Join(s.svc.EnvFiles, ", ")
	d := DiffField{Field: sEnvFile}
	switch {
	case s.last != nil && s.last.File != nil:
		old := strings.Join(s.last.File.EnvFiles, ", ")
		if old == is {
			return nil
		}
		d.Change = changeOf(s.exists, old, is)
		d.Old, d.OldCut = shownText(old)
	case is == "":
		return nil
	case s.exists:
		d.Change = DiffUnknown // nothing says which files the app's variables came from
	default:
		d.Change = DiffAdded
	}
	d.New, d.NewCut = shownText(is)
	return []DiffField{d}
}

// dependsField compares the order of the deploys.
func (s diffSide) dependsField(hide *stored) []DiffField {
	if s.lacking(sDepends) {
		return s.dependent(sDepends, sDepends, "", false, hide)
	}
	is := strings.Join(slices.Sorted(slices.Values(s.svc.DependsOn)), ", ")
	d := DiffField{Field: sDepends}
	switch {
	case s.last != nil && s.last.File != nil:
		old := strings.Join(s.last.File.DependsOn, ", ")
		if old == is {
			return nil
		}
		d.Change = changeOf(s.exists, old, is)
		d.Old, d.OldCut = shownText(old)
	case is == "":
		return nil
	case s.exists:
		d.Change = DiffUnknown // the app does not say what it was deployed after
	default:
		d.Change = DiffAdded
	}
	d.New, d.NewCut = shownText(is)
	return []DiffField{d}
}

// fieldRank orders a service's differences: what runs and what it can reach first, the
// variables last.
func fieldRank(field string) int {
	order := []string{"source", sImage, sCommand, sEntrypoint, sDepends, sPorts, sPublic, sPort, "volume", sMemory, sCPUs}
	if i := slices.Index(order, field); i >= 0 {
		return i
	}
	if field == "env" {
		return len(order) + 1
	}
	return len(order)
}

// fields lists where the file's state differs from the base.
func (s diffSide) fields(base state, hide *stored) []DiffField {
	keys := map[string]bool{}
	for k := range base {
		keys[k] = true
	}
	for k := range s.f {
		keys[k] = true
	}
	for k := range s.svc.Unset {
		keys[k] = true
	}
	// An env_file that was not pasted may hold any variable not written under environment.
	unpasted := map[string]bool{}
	if len(s.svc.NotPasted) > 0 || s.svc.OpenNames {
		for k := range keys {
			if name, ok := strings.CutPrefix(k, sEnv); ok && !slices.Contains(s.svc.Written, name) {
				unpasted[k] = true
			}
		}
	}
	out, sourceSaid := s.sourceField(base, hide)
	allMounts, allPorts := s.lacking(sVolume), s.lacking(sPorts)
	if allMounts {
		out = append(out, s.dependent("volume", sVolume, "", false, hide)...)
	}
	out = append(out, s.portsField(hide)...)
	out = append(out, s.envFileField(hide)...)
	out = append(out, s.dependsField(hide)...)
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		old, is := base[k], s.f[k]
		unknown := s.lacking(k) || unpasted[k]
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
			if allMounts {
				continue
			}
			d.Field, d.Name = "volume", clean(target)
		}
		switch {
		case k == sHealth, k == sSource, k == sPorts, k == sEnvFile, k == sDepends: // said elsewhere
			continue
		case k == sImage && sourceSaid:
			continue
		case (k == sPort || k == sPublic) && allPorts && unknown: // said by ports
			continue
		case k == sPort && is == "" && !unknown: // a file cannot take a port away
			continue
		case unknown:
			// The text that was applied stands there still: nothing to say of it.
			if s.sameText(k) {
				continue
			}
			d.Change, d.Variable = DiffUnknown, s.lacking(k)
		case old == is:
			continue
		default:
			d.Change = changeOf(s.exists, old, is)
		}
		d.Host = d.Change != DiffRemoved && (k == sPublic || d.Field == "volume")
		if !env {
			// The app's current value is what services.get shows, and whoever may set it could
			// write guesses there: only an older one is held against stored values.
			d.old(k, old, old != s.p[k], hide)
			if d.Change == DiffUnknown {
				d.written(k, s.svc.AsWritten[k])
			} else if is != "" {
				d.new(k, plain(k, is), words(k, is))
				d.Unshown = d.Old != "" && d.Old == d.New
			}
		}
		out = append(out, d)
	}
	slices.SortStableFunc(out, func(a, b DiffField) int { return fieldRank(a.Field) - fieldRank(b.Field) })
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
	out := &DiffView{Services: []DiffService{}, Unchanged: []string{}, NeverCompared: neverCompared}
	variables := 0
	for _, s := range sides {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		base, from := s.base()
		if !s.exists {
			base, from = state{}, ""
		}
		// Every service is compared: the limit is on the variables only.
		fields := s.fields(base, hide)
		one := DiffService{Service: clean(s.svc.Name), Status: DiffChanged, Base: from, Fields: fields}
		first := slices.IndexFunc(fields, func(f DiffField) bool { return f.Field == "env" })
		if first >= 0 {
			if room := maxDiffFields - variables; len(fields)-first > room {
				one.Fields, one.EnvCut, out.Truncated = fields[:first+room], true, true
			}
			variables += len(one.Fields) - first
		}
		switch {
		case !s.exists:
			one.Status = DiffAdded
		case len(fields) == 0:
			out.Unchanged = append(out.Unchanged, one.Service)
			continue
		case !slices.ContainsFunc(fields, func(f DiffField) bool { return f.Change != DiffUnknown }):
			one.Status = DiffUnknown
		}
		out.Services = append(out.Services, one)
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
		sides[i] = diffSide{svc: s.svc, exists: s.exists, built: s.built, f: s.f, p: s.p, last: s.last, source: s.source, appPorts: s.appPorts}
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

	stack, err := readStack(ctx, d, project)
	if err != nil {
		return nil, nil, err
	}
	if !stack.exists {
		return nil, nil, actions.NotFound("there is no project %s", project)
	}
	s := &stepper{ctx: ctx, reg: d.Registry, call: c}
	apps := map[string]diffSide{}
	for name, r := range stack.apps {
		so, values, err := readApp(ctx, d, s, project+"/"+name, r.id)
		if err != nil {
			return nil, nil, err
		}
		vars := make([]deploy.EnvVarOut, 0, len(values))
		for n := range values {
			vars = append(vars, deploy.EnvVarOut{Name: n})
		}
		ports, err := forwards(ctx, d, r.id)
		if err != nil {
			return nil, nil, err
		}
		apps[name] = diffSide{exists: true, built: r.git || so.ImageRef == "", p: appState(so, vars, values), source: r.source(), appPorts: ports}
	}

	listed := map[string]bool{}
	sides := []diffSide{}
	for _, svc := range st.Services {
		listed[svc.Name] = true
		last := stack.doc.Services[svc.Name]
		if err := pickWeb(&svc, last, nil); err != nil {
			return nil, []string{place("services." + svc.Name + ".ports")}, nil
		}
		side := apps[svc.Name]
		side.svc, side.f, side.last = svc, fileState(svc), last
		sides = append(sides, side)
	}
	removed, others := []string{}, []state{}
	for name, app := range apps {
		others = append(others, app.p)
		if !listed[name] {
			removed = append(removed, name)
		}
	}
	for _, l := range stack.doc.Services {
		if l != nil {
			others = append(others, l.Vals)
		}
	}
	if view, err = diffView(ctx, sides, removed, others...); err == nil {
		view.NotChecked = st.NotChecked
	}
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
