// Package compose reads a Compose file into the stack ServerDock deploys (plan 0008,
// ADR 0014). It is an allowlist reader on yaml v3 nodes, not compose-go: it reads only
// the keys ServerDock can honour, refuses every other key with a reason, interpolates
// only the variables sent with the request (never the process environment), and runs
// the policy on the resolved model. Nothing here runs at package load.
package compose

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Stack is a resolved, policy-checked stack.
type Stack struct {
	Name     string
	Services []Service // in deploy order: every service after the ones it depends on
	// Notes are the keys that are accepted and do nothing, or not quite what they say.
	Notes []Note
	// Suggestions are published ports that ServerDock does not open by itself.
	Suggestions []PortSuggestion
	// EnvFiles are the files the stack names, whose lines are pasted.
	EnvFiles []EnvFileRef
}

// Note is one thing the person should know about a key of the file. Nothing of a file is
// dropped without one.
type Note struct {
	Path string `json:"path"`
	Text string `json:"text"`
}

// Service is one Compose service as ServerDock will run it.
type Service struct {
	// Unset names, by setting of the comparison, the variables without a value that went
	// into it.
	Unset map[string][]string
	// AsWritten is, by setting, the text of the file as written where it names a variable:
	// of every key that decides the setting. WrittenHash is of the whole of it, and is
	// missing when it could not be read to its end.
	AsWritten, WrittenHash map[string]string
	// Build is "build" of the file, read only to show what a file changes (review).
	Build *Build
	// OpenNames: a name under environment depends on a variable that is not there.
	OpenNames bool
	// EnvFiles are the files env_file names, pasted or not.
	EnvFiles      []string
	Name          string
	Image         string
	Command       []string // nil: the image's own
	Env           []EnvVar
	ContainerPort int // 0: none
	PublicPort    int // 0: none
	Volumes       []Volume
	DependsOn     []string
	MemoryMB      int // 0: no limit
	CPUsMilli     int // 0: no limit
	StopGraceS    int // -1: the default
	// Ports are the file's ports; the web one of them is in ContainerPort and PublicPort.
	Ports []Port
	// Entrypoint, User, WorkingDir, Init, ShmMB and Healthcheck are the run options.
	Entrypoint       []string
	User, WorkingDir string
	Init             bool
	ShmMB            int
	Healthcheck      *policy.HealthCheck // the main process only
	Replicas         int                 // 0: not said
	// NoNewPrivileges is security_opt ["no-new-privileges:true"], the one option allowed.
	NoNewPrivileges bool
	// NotPasted are the env_files of the service whose lines were not pasted, and Needed
	// those of them it requires. Written are the names under environment, which win over
	// every file.
	NotPasted, Needed, Written []string
}

// EnvVar is one environment entry. Secret is true when its value used a secret
// variable of the request.
type EnvVar struct {
	Name, Value string
	Secret      bool
}

// Volume is a named volume of the stack mounted into one service.
type Volume struct {
	Name, Target string
	ReadOnly     bool
	// Folder is the cleaned source of a mounted folder of the project ("data" for
	// "./data"), and Path the place of its line. See folders.go. Nobody makes a volume from a
	// Volume with a Folder by themselves (a template, an adopted container): only a person's
	// answer "empty" to the question in apply does.
	Folder, Path string
}

// Problem is one refused key or value. Path is the place in the file
// ("services.web.privileged"); Reason says why, never echoing a secret.
type Problem struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Error is a refused file: every problem found, sorted by path.
type Error struct {
	Problems []Problem
	// Files are the env_files the stack names, also of a refused one: the person pastes them.
	Files []EnvFileRef
}

func (e *Error) Error() string {
	parts := make([]string, 0, len(e.Problems))
	for i, p := range e.Problems {
		if i == 8 {
			parts = append(parts, fmt.Sprintf("and %d more", len(e.Problems)-i))
			break
		}
		parts = append(parts, p.Path+": "+p.Reason)
	}
	return "the Compose file was refused: " + strings.Join(parts, "; ")
}

// Limits.
const (
	MaxServices = 20
	maxNodes    = 20000 // nodes visited, aliases included (an alias bomb stops here)
	maxProblems = 200
)

// Load reads, interpolates, resolves and checks a stack. project is the stack's
// name when the file has none (it must be a valid ServerDock name either way; a file
// name that differs from project is refused, so the file cannot redirect a deploy).
func Load(src Source, project string, vars []Var, files ...EnvFile) (*Stack, error) {
	return loadStack(src, project, vars, files, fileUses{})
}

// fileUses says what a file is read for, when not to be deployed as it is.
type fileUses struct{ review, preview bool }

// LoadPreview reads the file at a pull request's commit for its preview (plan 0045). The
// only values are vars. "build" is accepted with a context and a dockerfile. A preview
// publishes no port of the server and mounts no folder, and no env_file can be read.
func LoadPreview(data []byte, project string, vars []Var) (*Stack, error) {
	st, err := loadStack(Inline(data), project, vars, nil, fileUses{preview: true})
	if err != nil {
		return nil, err
	}
	var problems []Problem
	for i := range st.Services {
		s := &st.Services[i]
		at := "services." + s.Name
		s.PublicPort, st.Suggestions = 0, nil
		for n, p := range s.Ports {
			if p.Published != 0 {
				st.Notes = append(st.Notes, Note{Path: fmt.Sprintf("%s.ports[%d]", at, n), Text: "a preview publishes no port of the server"})
			}
		}
		for _, v := range s.Volumes {
			if v.Folder != "" {
				problems = append(problems, Problem{Path: v.Path, Reason: "a folder of the repository cannot be mounted in a preview"})
			}
		}
		if len(s.Needed) > 0 {
			problems = append(problems, Problem{Path: at + ".env_file", Reason: "a preview cannot read this file"})
		}
	}
	if len(problems) > 0 {
		return nil, &Error{Problems: problems}
	}
	return st, nil
}

// loadStack is Load. review reads a file of a repository to show what it changes, without any
// value: "build" is accepted and a required variable without a value is only missing.
// Nothing that is read this way is ever applied.
func loadStack(src Source, project string, vars []Var, files []EnvFile, use fileUses) (*Stack, error) {
	review := use.review
	data, err := src.File()
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("the Compose file is not valid YAML: %s", clip(yamlErr(err), 160))
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return nil, errors.New("the Compose file is empty")
	}
	if err := bounded(&doc); err != nil {
		return nil, &Error{Problems: []Problem{{Path: "(file)", Reason: err.Error()}}}
	}
	l := &loader{src: src, ip: newInterpolator(vars), review: review, preview: use.preview}
	l.ip.lenient = review
	l.takePasted(files)
	st := l.top(doc.Content[0], project)
	st.EnvFiles = l.files()
	var missing []string
	if len(l.ip.missing) > 0 {
		missing = slices.Compact(slices.Sorted(slices.Values(l.ip.missing)))
	}
	if len(l.problems) > 0 {
		if review { // a variable without a value is no refused place
			missing = nil
		}
		for _, name := range missing {
			l.bad("variables."+clip(name, 60), "no value was given")
		}
		sort.SliceStable(l.problems, func(i, j int) bool { return l.problems[i].Path < l.problems[j].Path })
		return nil, &Error{Problems: l.problems, Files: st.EnvFiles}
	}
	for _, name := range missing {
		l.note("variables."+clip(name, 60), "no value was given: it is empty where the file uses it")
	}
	sort.SliceStable(l.notes, func(i, j int) bool { return l.notes[i].Path < l.notes[j].Path })
	st.Notes = l.notes
	st.Suggestions = suggest(st.Services, nil)
	return st, nil
}

func yamlErr(err error) string {
	s := err.Error()
	return strings.TrimPrefix(s, "yaml: ")
}

type loader struct {
	review   bool
	preview  bool
	src      Source
	ip       *interpolator
	problems []Problem
	notes    []Note
	nodes    int
	volumes  map[string]string // top-level volumes: the name in the file -> ServerDock's
	volUser  map[string]string // volume -> the service that mounts it
	anon     map[string]bool   // names given to volumes the file does not name
	// networks are the file's own, true without a setting; joined those each service names.
	networks map[string]bool
	joined   map[string][]string
	// unset collects, for the service being read, the settings a missing variable went into.
	unset map[string][]string
	// parts collects, for the service being read, the text of each key that decides a
	// setting; spent is what was read of such texts in the whole file.
	parts map[string][]writtenPart
	spent int
	// openNames: a variable's name of the service being read is not known. openNetworks:
	// which networks some service joins is not known.
	openNames, openNetworks bool
	// pasted are the request's env_files, refFiles those the stack names.
	pasted   map[string][]Var
	refFiles map[string]*EnvFileRef
	// written are the names under the environment of the service being read.
	written map[string]bool
}

func (l *loader) bad(path, format string, a ...any) {
	if len(l.problems) < maxProblems {
		l.problems = append(l.problems, Problem{Path: path, Reason: fmt.Sprintf(format, a...)})
	}
}

func (l *loader) note(path, format string, a ...any) {
	if len(l.notes) < maxProblems {
		l.notes = append(l.notes, Note{Path: path, Text: fmt.Sprintf(format, a...)})
	}
}

// deref follows aliases and counts every node visited.
func (l *loader) deref(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		l.nodes++
		n = n.Alias
	}
	l.nodes++
	return n
}

// pairs returns the key/value pairs of a mapping, with "<<" merge keys applied (a
// merged key never overrides one written in the mapping itself). ok is false when n
// is not a mapping or the file is too large.
func (l *loader) pairs(path string, n *yaml.Node) ([][2]*yaml.Node, bool) {
	n = l.deref(n)
	if n == nil || n.Kind != yaml.MappingNode {
		l.bad(path, "must be a mapping")
		return nil, false
	}
	if l.nodes > maxNodes {
		l.bad(path, "the file is too large or nests aliases too deeply")
		return nil, false
	}
	var own, merged [][2]*yaml.Node
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := l.deref(n.Content[i]), n.Content[i+1]
		if k.Kind != yaml.ScalarNode {
			l.bad(path, "a key must be a plain string")
			continue
		}
		if k.Value == "<<" && k.Tag == "!!merge" {
			for _, m := range l.mergeSources(path, v) {
				sub, ok := l.pairs(path, m)
				if !ok {
					continue
				}
				merged = append(merged, sub...)
			}
			continue
		}
		if seen[k.Value] {
			l.bad(path+"."+k.Value, "the key is written twice")
			continue
		}
		seen[k.Value] = true
		own = append(own, [2]*yaml.Node{k, v})
	}
	for _, p := range merged {
		if !seen[p[0].Value] {
			seen[p[0].Value] = true
			own = append(own, p)
		}
	}
	return own, true
}

func (l *loader) mergeSources(path string, v *yaml.Node) []*yaml.Node {
	v = l.deref(v)
	if v.Kind == yaml.SequenceNode {
		return v.Content
	}
	if v.Kind == yaml.MappingNode {
		return []*yaml.Node{v}
	}
	l.bad(path, "<< must merge a mapping")
	return nil
}

// scalar returns a scalar's interpolated text. Null is "", ok true.
func (l *loader) scalar(path string, n *yaml.Node) (s string, secret bool, ok bool) {
	n = l.deref(n)
	if n.Kind != yaml.ScalarNode {
		l.bad(path, "must be a single value")
		return "", false, false
	}
	if n.Tag == "!!null" {
		return "", false, true
	}
	v, sec, err := l.ip.expand(n.Value)
	if err != nil {
		l.bad(path, "%v", err)
		return "", false, false
	}
	return v, sec, true
}

// plain is scalar for a value that may not depend on a secret variable (a secret must
// never end up in an image name, a port or a path, where it would be shown).
func (l *loader) plain(path string, n *yaml.Node) (string, bool) {
	s, sec, ok := l.scalar(path, n)
	if ok && sec {
		l.bad(path, "a secret variable can only be used in environment values and the command")
		return "", false
	}
	return s, ok
}

// strList reads a list of scalars, or one scalar when single is allowed.
func (l *loader) strList(path string, n *yaml.Node) ([]string, bool) {
	n = l.deref(n)
	if n.Kind == yaml.ScalarNode {
		s, ok := l.plain(path, n)
		return []string{s}, ok
	}
	if n.Kind != yaml.SequenceNode {
		l.bad(path, "must be a list")
		return nil, false
	}
	out := make([]string, 0, len(n.Content))
	for i, c := range n.Content {
		s, ok := l.plain(fmt.Sprintf("%s[%d]", path, i), c)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func (l *loader) top(root *yaml.Node, project string) *Stack {
	st := &Stack{Name: project}
	ps, ok := l.pairs("(top level)", root)
	if !ok {
		return st
	}
	var servicesNode *yaml.Node
	var volumesNode, networksNode *yaml.Node
	for _, p := range ps {
		key, path := p[0].Value, p[0].Value
		used, found := len(l.ip.missing), len(l.problems)
		switch {
		case key == "services":
			servicesNode = p[1]
		case key == "volumes":
			volumesNode = p[1]
		case key == "networks":
			networksNode = p[1]
		case key == "name":
			if s, ok := l.plain(path, p[1]); ok && s != project {
				l.bad(path, "the file names the stack %q, but it is being deployed as %q: remove name or deploy it under that name", clip(s, 40), project)
			} else if ok {
				l.note(path, "the stack is deployed under this name in any case")
			}
		case key == "version":
			l.note(path, "obsolete: Docker Compose ignores it too")
		case strings.HasPrefix(key, "x-"):
			l.note(clip(path, 60), "an extension field: it only holds values for anchors")
		case key == "include":
			l.fileRefs(path, p[1], "include")
		case key == "configs" || key == "secrets":
			l.bad(path, "%s are not supported: pass values as variables, and secret values as secret variables", key)
		default:
			l.bad(path, "not supported by ServerDock")
		}
		l.forgive(used, found)
	}
	if err := policy.ValidateName(project); err != nil {
		l.bad("name", "the stack name: %v", err)
	}
	l.topVolumes(volumesNode)
	l.topNetworks(networksNode)
	if servicesNode == nil {
		l.bad("services", "the file has no services")
		return st
	}
	sps, ok := l.pairs("services", servicesNode)
	if !ok {
		return st
	}
	if len(sps) == 0 {
		l.bad("services", "the file has no services")
	}
	if len(sps) > MaxServices {
		l.bad("services", "at most %d services in one stack", MaxServices)
		return st
	}
	l.volUser, l.anon = map[string]string{}, map[string]bool{}
	for _, p := range sps {
		if svc, ok := l.service(p[0].Value, p[1]); ok {
			st.Services = append(st.Services, svc)
		}
	}
	names := make([]string, len(sps))
	for i, p := range sps {
		names[i] = p[0].Value
	}
	l.judgeNetworks(names)
	if len(l.problems) == 0 {
		order, err := deployOrder(st.Services)
		if err != nil {
			l.bad("services", "%v", err)
		}
		st.Services = order
	}
	return st
}

// volumeName is ServerDock's form of a volume's name: Compose allows "_" and capitals.
func volumeName(name string) string {
	return strings.ReplaceAll(strings.ToLower(name), "_", "-")
}

func (l *loader) topVolumes(n *yaml.Node) {
	l.volumes = map[string]string{}
	if n == nil {
		return
	}
	ps, ok := l.pairs("volumes", n)
	if !ok {
		return
	}
	taken := map[string]string{}
	for _, p := range ps {
		name, path := p[0].Value, "volumes."+p[0].Value
		short := volumeName(name)
		if err := policy.ValidateVolumeName(short); err != nil {
			l.bad(path, "the volume name: %v", err)
			continue
		}
		if other, ok := taken[short]; ok {
			l.bad(path, "the volumes %s and %s would both be called %s: rename one", clip(other, 40), clip(name, 40), short)
			continue
		}
		taken[short] = name
		l.volumes[name] = short
		if short != name {
			l.note(path, "the volume is called %s here: names have lowercase letters, digits and -", short)
		}
		v := l.deref(p[1])
		if v.Kind == yaml.ScalarNode && v.Tag == "!!null" {
			continue
		}
		vps, ok := l.pairs(path, v)
		if !ok {
			continue
		}
		used, found := -1, -1
		for _, q := range vps {
			if used >= 0 {
				l.forgive(used, found)
			}
			used, found = len(l.ip.missing), len(l.problems)
			switch q[0].Value {
			case "external":
				if s, ok := l.plain(path+".external", q[1]); ok && s == "false" {
					l.note(path+".external", "not external is what a volume is without it")
					continue
				}
				l.bad(path+".external", "external volumes are not allowed: a stack may only use volumes ServerDock creates for it")
			case "driver":
				if s, ok := l.plain(path+".driver", q[1]); ok && s == "local" {
					l.note(path+".driver", "a volume is local without it")
					continue
				}
				l.bad(path+".driver", "volume drivers and their options are not allowed (they can mount host paths)")
			case "driver_opts":
				l.bad(path+".driver_opts", "volume drivers and their options are not allowed (they can mount host paths)")
			default:
				l.bad(path+"."+q[0].Value, "not supported by ServerDock")
			}
		}
		if used >= 0 {
			l.forgive(used, found)
		}
	}
}

// The stack has one private network, on which every service reaches every other. A file may
// name it: one network of its own, without settings, that every service joins and only it.
const (
	separating = "networks that keep services apart are not supported: every app of this project reaches every other. If every service may reach every other, remove `networks:` from the file"
	ownNetwork = "every service joins it, so it is the stack's own private network: every app of this project reaches every other"
)

func (l *loader) topNetworks(n *yaml.Node) {
	l.networks, l.joined = map[string]bool{}, map[string][]string{}
	if n == nil {
		return
	}
	ps, ok := l.pairs("networks", n)
	if !ok {
		return
	}
	for _, p := range ps {
		name, path := p[0].Value, "networks."+p[0].Value
		v := l.deref(p[1])
		ok := true
		if v.Kind == yaml.MappingNode && len(v.Content) > 0 {
			vps, _ := l.pairs(path, v)
			used, found := -1, -1
			for _, q := range vps {
				if used >= 0 {
					l.forgive(used, found)
				}
				used, found = len(l.ip.missing), len(l.problems)
				key := path + "." + q[0].Value
				switch q[0].Value {
				case "external":
					if s, plain := l.plain(key, q[1]); plain && s == "false" {
						l.note(key, "not external is what a network is without it")
						continue
					}
					l.bad(key, "external networks are not allowed: the stack's services share their own private network")
				case "internal":
					if s, plain := l.plain(key, q[1]); plain && s == "true" {
						l.bad(key, "a network without internet access is not supported")
						break
					}
					l.bad(key, "network settings are not supported: the stack's services share one private network")
				default:
					l.bad(key, "network settings are not supported: the stack's services share one private network")
				}
				ok = false
			}
			if used >= 0 {
				l.forgive(used, found)
			}
		}
		switch {
		case name != "default":
			l.networks[name] = ok
		case ok:
			l.note(path, "every stack has one private network of its own")
		}
	}
}

// judgeNetworks holds the services' networks against the file's, after every service was
// read.
func (l *loader) judgeNetworks(services []string) {
	own := slices.Sorted(maps.Keys(l.networks))
	declared := true
	if l.openNetworks {
		return
	}
	for _, s := range services {
		for _, name := range l.joined[s] {
			if _, ok := l.networks[name]; !ok && name != "default" {
				l.bad("services."+s+".networks", "the network %s is not declared under the top-level networks", clip(name, 40))
				declared = false
			}
		}
	}
	if !declared || len(own) == 0 {
		return
	}
	one := len(own) == 1
	for _, s := range services {
		one = one && len(l.joined[s]) == 1 && l.joined[s][0] == own[0]
	}
	switch {
	case !one:
		l.bad("networks", separating)
	case l.networks[own[0]]:
		l.note("networks."+clip(own[0], 40), ownNetwork)
	}
}

// fileRefs judges keys that name other Compose files (include, extends). A remote
// reference is always refused; a local one is not supported.
func (l *loader) fileRefs(path string, n *yaml.Node, what string) {
	refs := l.refsIn(path, n)
	for _, r := range refs {
		if len(l.problems) >= maxProblems {
			return
		}
		switch {
		case IsRemote(r):
			l.bad(path, "%s %s is a remote reference: ServerDock never fetches Compose files from the network", what, clip(r, 80))
		case !l.src.HasDir():
			l.bad(path, "%s: %v", what, ErrNoDirectory)
		default:
			if dir, ok := l.src.(DirSource); ok {
				if _, err := InsideDir(dir.Root, r); err != nil {
					l.bad(path, "%v", err)
					continue
				}
			}
			l.bad(path, "%s is not supported yet", what)
		}
	}
}

// refsIn collects the file names in an include/extends/env_file value (a string, a
// list, or mappings with path/file keys).
func (l *loader) refsIn(path string, n *yaml.Node) []string {
	n = l.deref(n)
	var out []string
	// A list or mapping that holds itself through an alias ("&a [*a]") has no end.
	if l.nodes > maxNodes {
		l.bad(path, "the file is too large or nests aliases too deeply")
		return nil
	}
	switch n.Kind {
	case yaml.ScalarNode:
		if s, ok := l.plain(path, n); ok {
			out = append(out, s)
		}
	case yaml.SequenceNode:
		for i, c := range n.Content {
			out = append(out, l.refsIn(fmt.Sprintf("%s[%d]", path, i), c)...)
		}
	case yaml.MappingNode:
		ps, _ := l.pairs(path, n)
		for _, p := range ps {
			switch p[0].Value {
			case "path", "file", "project_directory", "env_file":
				out = append(out, l.refsIn(path+"."+p[0].Value, p[1])...)
			}
		}
		if len(out) == 0 {
			out = append(out, "(a mapping)")
		}
	}
	return out
}

// deployOrder sorts services so each comes after its dependencies (stable by name).
func deployOrder(svcs []Service) ([]Service, error) {
	byName := map[string]Service{}
	for _, s := range svcs {
		byName[s.Name] = s
	}
	names := make([]string, 0, len(svcs))
	for _, s := range svcs {
		names = append(names, s.Name)
	}
	sort.Strings(names)
	state := map[string]int{} // 1 visiting, 2 done
	var out []Service
	var visit func(n string, chain []string) error
	visit = func(n string, chain []string) error {
		switch state[n] {
		case 1:
			return fmt.Errorf("depends_on has a cycle: %s", strings.Join(append(chain, n), " → "))
		case 2:
			return nil
		}
		state[n] = 1
		deps := append([]string(nil), byName[n].DependsOn...)
		sort.Strings(deps)
		for _, d := range deps {
			if _, ok := byName[d]; !ok {
				return fmt.Errorf("%s depends on %s, which is not a service of the stack", n, clip(d, 40))
			}
			if err := visit(d, append(chain, n)); err != nil {
				return err
			}
		}
		state[n] = 2
		out = append(out, byName[n])
		return nil
	}
	for _, n := range names {
		if err := visit(n, nil); err != nil {
			return nil, err
		}
	}
	return out, nil
}
