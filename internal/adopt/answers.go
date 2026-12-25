package adopt

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/compose"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0044, D3-8 and D3-9: the answers of adopt.start, applied to what the containers have.
// An answer names a place, never a value: the server takes the value from the container.
// Errors name containers, fields, places and variables only.

// Tick confirms one PlanDrop.
type Tick struct {
	Container string `json:"container"`
	Key       string `json:"key"`
	Target    string `json:"target,omitempty"`
}

// NoSecret says that a command holds no secret.
type NoSecret struct {
	Container string `json:"container"`
	Field     string `json:"field" enum:"entrypoint,command,healthcheck"`
}

// Move answers one hidden part, or moves a whole argument to a variable.
type Move struct {
	Container string `json:"container"`
	Field     string `json:"field" enum:"entrypoint,command,healthcheck"`
	Arg       int    `json:"arg"`
	// Part is the hidden part; absent: the whole argument.
	Part     *int   `json:"part,omitempty"`
	Variable string `json:"variable" doc:"the new variable that gets the text"`
	// Plain: the text is too short to be a secret and becomes a plain variable.
	Plain bool `json:"plain,omitempty" doc:"for a text under 8 characters only: store it as a plain variable, which everybody who can read the app sees"`
}

// VarChoice is what becomes of a variable that is too short to be a secret.
type VarChoice struct {
	Container string `json:"container"`
	Name      string `json:"name"`
	Choice    string `json:"choice" enum:"plain,leave"`
}

// WebPort is the port of a service that may get a web address later. Nothing is published.
type WebPort struct {
	Container string `json:"container"`
	Port      int    `json:"port"`
}

const (
	choicePlain = "plain"
	choiceLeave = "leave"
)

// A value may stand in a shell line as "$NAME" only where that means the same: these
// characters are one word without quotes, and the line itself has no quoting.
var shellPlain = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`) })

type place struct {
	container, field string
	arg, part        int // part -1: the whole argument
}

// answers is what the person sent, looked up as it is used. What nothing uses is refused.
type answers struct {
	ticks    map[Tick]bool
	noSecret map[NoSecret]bool
	moves    map[place]Move
	vars     map[[2]string]string
	web      map[string]int
}

func newAnswers(in StartIn) (answers, error) {
	a := answers{ticks: map[Tick]bool{}, noSecret: map[NoSecret]bool{}, moves: map[place]Move{}, vars: map[[2]string]string{}, web: map[string]int{}}
	twice := func(format string, args ...any) error {
		return actions.InvalidInput("an answer is given twice: %s", agent.CleanText(fmt.Sprintf(format, args...), 200))
	}
	for _, t := range in.Confirm {
		if a.ticks[t] {
			return a, twice("the confirmation of %s %s", t.Key, t.Target)
		}
		a.ticks[t] = true
	}
	for _, n := range in.NoSecret {
		if a.noSecret[n] {
			return a, twice("\"no secret\" for the %s", n.Field)
		}
		a.noSecret[n] = true
	}
	for _, m := range in.Move {
		p := place{m.Container, m.Field, m.Arg, -1}
		if m.Part != nil {
			p.part = *m.Part
		}
		if _, ok := a.moves[p]; ok {
			return a, twice("the move of argument %d of the %s", m.Arg+1, m.Field)
		}
		a.moves[p] = m
	}
	for _, v := range in.Variables {
		k := [2]string{v.Container, v.Name}
		if _, ok := a.vars[k]; ok {
			return a, twice("the choice for the variable %s", v.Name)
		}
		a.vars[k] = v.Choice
	}
	for _, w := range in.Web {
		if _, ok := a.web[w.Container]; ok {
			return a, twice("the web port %d", w.Port)
		}
		a.web[w.Container] = w.Port
	}
	return a, nil
}

// unused says whether an answer was to a question that nobody asked, and names one.
func (a answers) unused() error {
	var left []string
	for t := range a.ticks {
		left = append(left, fmt.Sprintf("the confirmation of %s %s", t.Key, t.Target))
	}
	for n := range a.noSecret {
		left = append(left, fmt.Sprintf("\"no secret\" for the %s", n.Field))
	}
	for p := range a.moves {
		left = append(left, fmt.Sprintf("the move of argument %d of the %s", p.arg+1, p.field))
	}
	for k := range a.vars {
		left = append(left, "the choice for the variable "+k[1])
	}
	for _, port := range a.web {
		left = append(left, fmt.Sprintf("the web port %d", port))
	}
	if len(left) == 0 {
		return nil
	}
	slices.Sort(left)
	return actions.InvalidInput("there is an answer to a question the plan does not ask: %s", agent.CleanText(left[0], 200))
}

// shellReplaceable: text, which stands at at in the shell line, means the same as "$NAME"
// there.
func shellReplaceable(line, text string, at int) bool {
	return !strings.ContainsAny(line, "'\"\\`") && !strings.Contains(line, "((") && shellPlain().MatchString(text) && (at == 0 || line[at-1] != '$')
}

// escapeRefs writes an argument so that it expands back to itself.
func escapeRefs(in []string) []string {
	out := make([]string, len(in))
	for i, a := range in {
		out[i] = strings.ReplaceAll(a, "$(", "$$(")
	}
	return out
}

// asItIs holds one container's service, with the values and files it has, to what a deploy
// would hold it to, before anybody answered anything: every part of a command that will have
// to become a reference must be able to, and the whole must pass deploy.CheckAdopted.
func asItIs(m member, svc compose.Service, project, instance string, host *dockerapi.HostFacts) []Finding {
	c, raw := m.c, m.c.Raw
	if raw == nil {
		return []Finding{{"container", "its values cannot be read"}}
	}
	var out []Finding
	refuse := func(field, reason string) { out = append(out, Finding{field, reason}) }
	values := map[string]string{}
	for _, v := range raw.Env {
		values[v.Name] = v.Value
	}
	svc.Env = nil
	for _, e := range c.Env {
		if !e.FromImage {
			svc.Env = append(svc.Env, compose.EnvVar{Name: e.Name, Value: values[e.Name], Secret: !e.Short})
		}
	}
	// Every hidden part will have to become a variable, so each counts as one here (S1).
	hidden := map[string]bool{}
	// A reference cannot follow a "$": "$$(" means a "$(" as it is.
	check := func(field string, argv []string) []string {
		for i, spans := range agentops.AdoptSpans(raw.Env, argv) {
			for _, s := range spans {
				if s.Variable == "" {
					hidden[argv[i][s.From:s.To]] = true
				}
				if s.From > 0 && argv[i][s.From-1] == '$' {
					refuse(field, fmt.Sprintf("argument %d has a $ right before a value or a secret, which cannot be stored: change it in the old container, then check again", i+1))
				}
			}
		}
		return escapeRefs(argv)
	}
	if len(c.Entrypoint) > 0 {
		svc.Entrypoint = check("entrypoint", raw.Entrypoint)
	}
	if len(c.Command) > 0 {
		svc.Command = check("command", raw.Command)
	}
	if h := c.Health; h != nil && !h.Disabled && svc.Healthcheck != nil && len(raw.Health) >= 2 {
		hc := *svc.Healthcheck
		if raw.Health[0] == "CMD-SHELL" {
			for _, s := range agentops.AdoptSpans(raw.Env, raw.Health[1:])[0] {
				if s.Variable == "" {
					hidden[raw.Health[1][s.From:s.To]] = true
				}
			}
			line := raw.Health[1]
			hc.Shell, hc.Command = line, nil
			for _, s := range agentops.AdoptSpans(raw.Env, raw.Health[1:])[0] {
				if !shellReplaceable(line, line[s.From:s.To], s.From) {
					refuse("healthcheck", "its shell line holds a value or a secret that cannot be taken out without changing what the line means: change the health check of the old container (the list form keeps it), then check again")
					break
				}
			}
		} else {
			hc.Command, hc.Shell = check("healthcheck", raw.Health[1:]), ""
		}
		svc.Healthcheck = &hc
	}
	n := 0
	for _, text := range slices.Sorted(maps.Keys(hidden)) {
		name := ""
		for taken := true; taken; {
			n++
			name = fmt.Sprintf("MOVED_PART_%d", n)
			_, taken = values[name]
		}
		svc.Env = append(svc.Env, compose.EnvVar{Name: name, Value: text, Secret: len(text) >= policy.MinSecretLen})
	}
	for _, f := range raw.Files {
		if f.Refused != "" {
			refuse("volumes "+f.Target, f.Refused)
		}
	}
	for _, m := range c.Mounts {
		if m.Kind == agentops.AdoptFile && m.FileMode&0o111 != 0 && runs(raw, svc.Healthcheck != nil, m.Target) {
			refuse("volumes "+m.Target, fmt.Sprintf("the app runs %s, and a file that ServerDock mounts cannot be run: put the script into the image, or start it through its interpreter, like [\"sh\", \"%s\"], then check again", m.Target, m.Target))
		}
	}
	files, unread := rawFiles(c)
	for _, target := range unread {
		refuse("volumes "+target, "the file cannot be read")
	}
	if len(out) == 0 {
		if err := deploy.CheckAdopted(project, instance, host, serviceOf(svc, m.image), files); err != nil {
			refuse("deploy", agent.CleanText(err.Error(), 300))
		}
	}
	return out
}

// pathDirs are where a program that is named without a slash is looked for.
var pathDirs = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}

// runs says whether the file at target is what the container runs: its entrypoint, its
// command's first word or its health check's program (M2).
func runs(raw *agentops.AdoptRaw, health bool, target string) bool {
	var programs []string
	for _, argv := range [][]string{raw.Entrypoint, raw.Command} {
		if len(argv) > 0 {
			programs = append(programs, argv[0])
		}
	}
	if health && len(raw.Health) >= 2 {
		if first := strings.Fields(raw.Health[1]); raw.Health[0] == "CMD-SHELL" && len(first) > 0 {
			programs = append(programs, first[0])
		} else {
			programs = append(programs, raw.Health[1])
		}
	}
	return slices.ContainsFunc(programs, func(p string) bool {
		if strings.Contains(p, "/") {
			return path.Clean(p) == target
		}
		return p == path.Base(target) && slices.Contains(pathDirs, path.Dir(target))
	})
}

// rawFiles are the config files the single mounted files would become. One that was not read
// for its size stands in with that many bytes, so that the same rule refuses it.
func rawFiles(c agentops.AdoptContainer) (files []policy.ConfigFile, unread []string) {
	for _, m := range c.Mounts {
		if m.Kind != agentops.AdoptFile || m.Refused != "" {
			continue
		}
		i := -1
		if c.Raw != nil {
			i = slices.IndexFunc(c.Raw.Files, func(f agentops.AdoptRawFile) bool { return f.Target == m.Target })
		}
		if i >= 0 && c.Raw.Files[i].Refused != "" {
			continue // said with its own reason
		}
		if i < 0 || c.Raw.Files[i].Unreadable {
			unread = append(unread, m.Target)
			continue
		}
		content := string(c.Raw.Files[i].Data)
		if c.Raw.Files[i].Data == nil && m.FileBytes > 0 {
			content = strings.Repeat("x", int(min(m.FileBytes, policy.MaxFileBytes+1)))
		}
		files = append(files, policy.ConfigFile{Path: m.Target, Mode: policy.KeptFileMode(m.FileMode), Content: content})
	}
	return files, unread
}

// apply puts the answers for one container into svc, which the stack reader made of the
// masked container: its variables and commands become the real ones.
func (a answers) apply(ps PlanService, c agentops.AdoptContainer, svc *compose.Service) error {
	raw := c.Raw
	if raw == nil {
		return fmt.Errorf("%s: its values were not read", ps.Name)
	}
	for _, d := range ps.Confirm {
		t := Tick{c.ID, d.Key, d.Target}
		if !a.ticks[t] {
			return actions.InvalidInput("%s: this is not confirmed yet: %s", ps.Name, strings.TrimSpace(d.Text+" "+d.Target))
		}
		delete(a.ticks, t)
	}
	if port, ok := a.web[c.ID]; ok {
		if !slices.ContainsFunc(ps.Ports, func(p PlanPort) bool { return p.WebAddress && p.ContainerPort == port }) {
			return actions.InvalidInput("%s: port %d cannot become its web address", ps.Name, port)
		}
		svc.ContainerPort = port
		delete(a.web, c.ID)
	}
	svc.PublicPort = 0

	// The variables.
	values := map[string]string{}
	for _, v := range raw.Env {
		values[v.Name] = v.Value
	}
	svc.Env = []compose.EnvVar{}
	taken, kept := map[string]bool{}, map[string]string{}
	for _, e := range c.Env {
		taken[e.Name] = true
		if e.FromImage {
			continue
		}
		value, ok := values[e.Name]
		if !ok {
			return fmt.Errorf("%s: the variable %s was not read", ps.Name, e.Name)
		}
		secret := true
		if e.Short {
			k := [2]string{c.ID, e.Name}
			choice := a.vars[k]
			delete(a.vars, k)
			switch choice {
			case choiceLeave:
				continue
			case choicePlain:
				secret = false
			default:
				return actions.InvalidInput("%s: %s is too short to be a secret: store it in plain text or leave it out", ps.Name, e.Name)
			}
		}
		kept[e.Name] = value
		svc.Env = append(svc.Env, compose.EnvVar{Name: e.Name, Value: value, Secret: secret})
	}

	// The commands.
	moved := map[string]string{} // new variable -> its text
	newVar := func(name, text string, plain bool) error {
		if policy.ValidateEnvName(name) != nil {
			return actions.InvalidInput("%s: a new variable needs a valid name", ps.Name)
		}
		if old, ok := moved[name]; ok {
			if old != text {
				return actions.InvalidInput("%s: the new variable %s would get two different texts", ps.Name, name)
			}
			return nil
		}
		if taken[name] {
			return actions.InvalidInput("%s: there is a variable %s already", ps.Name, name)
		}
		if short := len(text) < policy.MinSecretLen; short != plain {
			if short {
				return actions.InvalidInput("%s: what %s would get is under %d characters, too short to be a secret: store it as a plain variable", ps.Name, name, policy.MinSecretLen)
			}
			return actions.InvalidInput("%s: what %s would get is long enough to be a secret", ps.Name, name)
		}
		moved[name], kept[name] = text, text
		svc.Env = append(svc.Env, compose.EnvVar{Name: name, Value: text, Secret: !plain})
		return nil
	}
	rewrite := func(field string, argv []string, shell bool) ([]string, error) {
		q := NoSecret{c.ID, field}
		said := a.noSecret[q]
		delete(a.noSecret, q)
		spans := agentops.AdoptSpans(raw.Env, argv)
		out := make([]string, len(argv))
		for i, arg := range argv {
			where := fmt.Sprintf("%s: argument %d of the %s", ps.Name, i+1, field)
			var b, lit strings.Builder
			flush := func() {
				if shell {
					b.WriteString(lit.String())
				} else {
					b.WriteString(strings.ReplaceAll(lit.String(), "$(", "$$("))
				}
				lit.Reset()
			}
			ref := func(name, text string, at int) error {
				flush()
				if !shell {
					b.WriteString("$(" + name + ")")
					return nil
				}
				if !shellReplaceable(arg, text, at) {
					return actions.InvalidInput("%s: the value of %s cannot be replaced in this shell line without changing what it means: change the health check in the old app first", where, name)
				}
				b.WriteString(`"$` + name + `"`)
				return nil
			}
			whole := place{c.ID, field, i, -1}
			if m, ok := a.moves[whole]; ok {
				delete(a.moves, whole)
				if len(spans[i]) > 0 {
					return nil, actions.InvalidInput("%s has parts that are answered one by one", where)
				}
				if err := newVar(m.Variable, arg, m.Plain); err != nil {
					return nil, err
				}
				if err := ref(m.Variable, arg, 0); err != nil {
					return nil, err
				}
				out[i] = b.String()
				continue
			}
			done, part := 0, 0
			for _, s := range spans[i] {
				lit.WriteString(arg[done:s.From])
				done = s.To
				text := arg[s.From:s.To]
				name := s.Variable
				if name == "" {
					p := place{c.ID, field, i, part}
					part++
					m, ok := a.moves[p]
					if !ok {
						return nil, actions.InvalidInput("%s: part %d is hidden: move it to a variable", where, part)
					}
					delete(a.moves, p)
					name = m.Variable
					if err := newVar(name, text, m.Plain); err != nil {
						return nil, err
					}
				} else if kept[name] != text {
					return nil, actions.InvalidInput("%s: it uses the variable %s, which cannot be left out", where, name)
				}
				if err := ref(name, text, s.From); err != nil {
					return nil, err
				}
			}
			lit.WriteString(arg[done:])
			flush()
			out[i] = b.String()
		}
		if !said {
			return nil, actions.InvalidInput("%s: say that what the %s still shows is no secret: it is stored readable. Move an argument that is one to a variable", ps.Name, field)
		}
		if shell {
			return out, nil
		}
		// What is stored must give the container's own argument back, and nothing else.
		if err := policy.ValidateCommand(out); err != nil {
			return nil, actions.InvalidInput("%s: the %s cannot be kept: %v", ps.Name, field, err)
		}
		vars := make([]policy.EnvVar, 0, len(kept))
		for k, v := range kept {
			vars = append(vars, policy.EnvVar{Name: k, Value: v})
		}
		if back, err := policy.ExpandCommand(out, vars); err != nil || !slices.Equal(back, argv) {
			return nil, actions.InvalidInput("%s: the %s cannot be stored so that it stays the same (a $ stands right before a value)", ps.Name, field)
		}
		return out, nil
	}
	var err error
	if len(c.Entrypoint) > 0 {
		if svc.Entrypoint, err = rewrite("entrypoint", raw.Entrypoint, false); err != nil {
			return err
		}
	}
	if len(c.Command) > 0 {
		if svc.Command, err = rewrite("command", raw.Command, false); err != nil {
			return err
		}
	}
	// One the reader left out (M3) is not set, and nothing is asked about it.
	if h := c.Health; h != nil && !h.Disabled && svc.Healthcheck != nil {
		if len(raw.Health) < 2 {
			return fmt.Errorf("%s: its health check was not read", ps.Name)
		}
		check := *svc.Healthcheck
		shell := raw.Health[0] == "CMD-SHELL"
		out, err := rewrite("healthcheck", raw.Health[1:], shell)
		if err != nil {
			return err
		}
		if shell {
			check.Shell, check.Command = out[0], nil
		} else {
			check.Command, check.Shell = out, ""
		}
		svc.Healthcheck = &check
	}
	return nil
}
