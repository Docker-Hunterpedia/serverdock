package compose

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// env_file (plan 0044, B6): nothing is read from a disk. The check names each file, the
// person pastes its lines, and they become variables of the services that name it.

// EnvFile is the pasted lines of one file a stack names. Its values are never used for
// ${...}.
type EnvFile struct {
	Path string
	Vars []Var
}

// EnvFileRef is one file the stack names.
type EnvFileRef struct {
	Path     string   `json:"path" doc:"as the file names it"`
	Services []string `json:"services"`
	Required bool     `json:"required" doc:"a new service needs it; an app that exists keeps its own variables without it"`
}

type fileUse struct {
	path     string
	required bool
}

const (
	maxEnvFiles = 20
	maxEnvPath  = 255
)

// envPath is the one spelling of a file's name ("./.env" and ".env" are the same file).
func envPath(s string) (string, bool) {
	if s == "" || len(s) > maxEnvPath || strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return "", false
	}
	p := path.Clean(s)
	return p, p != "." && p != ".."
}

// takePasted checks the pasted files once, before any service takes from them.
func (l *loader) takePasted(files []EnvFile) {
	l.pasted, l.refFiles = map[string][]Var{}, map[string]*EnvFileRef{}
	for _, f := range files {
		p, ok := envPath(f.Path)
		if !ok {
			l.bad("env_file", "a pasted file needs the name the Compose file gives it")
			continue
		}
		for _, v := range f.Vars {
			at := "env_file." + clip(p, 80) + "." + clip(v.Name, 60)
			if err := policy.ValidateEnvName(v.Name); err != nil {
				l.bad(at, "%v", err)
			} else if v.Secret && len(v.Value) < policy.MinSecretLen {
				l.bad(at, "a secret value must be at least %d characters", policy.MinSecretLen)
			} else if strings.Contains(v.Value, "$") {
				l.note(at, "the $ is kept as written: nothing is filled into a pasted value")
			}
		}
		l.pasted[p] = f.Vars
	}
}

// serviceFiles reads a service's env_file: a path, a list of paths or of {path, required}.
func (l *loader) serviceFiles(at, service string, n *yaml.Node) []fileUse {
	n = l.deref(n)
	items := []*yaml.Node{n}
	if n.Kind == yaml.SequenceNode {
		items = n.Content
	}
	if len(items) > maxEnvFiles {
		l.bad(at, "at most %d files", maxEnvFiles)
		return nil
	}
	var out []fileUse
	for i, c := range items {
		p := at
		if n.Kind == yaml.SequenceNode {
			p = fmt.Sprintf("%s[%d]", at, i)
		}
		c = l.deref(c)
		use := fileUse{required: true}
		name, ok := "", false
		if c.Kind == yaml.MappingNode {
			ps, isMap := l.pairs(p, c)
			if !isMap {
				continue
			}
			for _, kv := range ps {
				switch kv[0].Value {
				case "path":
					name, ok = l.plain(p+".path", kv[1])
				case "required":
					use.required = l.boolean(p+".required", kv[1])
				case "format":
					l.bad(p+".format", "not supported: only NAME=value lines are read")
				default:
					l.bad(p+"."+kv[0].Value, "not supported by ServerDock")
				}
			}
			if !ok {
				l.bad(p, "needs a path")
				continue
			}
		} else if name, ok = l.plain(p, c); !ok {
			continue
		}
		if IsRemote(name) {
			l.bad(p, "env_file %s is a remote reference: ServerDock never fetches Compose files from the network", clip(name, 80))
			continue
		}
		if dir, has := l.src.(DirSource); has {
			if _, err := InsideDir(dir.Root, name); err != nil {
				l.bad(p, "%v", err)
				continue
			}
		}
		if use.path, ok = envPath(name); !ok {
			l.bad(p, "not a file name")
			continue
		}
		ref := l.refFiles[use.path]
		if ref == nil {
			ref = &EnvFileRef{Path: use.path}
			l.refFiles[use.path] = ref
		}
		if !slices.Contains(ref.Services, service) {
			ref.Services = append(ref.Services, service)
		}
		ref.Required = ref.Required || use.required
		out = append(out, use)
	}
	return out
}

// withFiles puts the pasted variables under the service's environment, as Compose does: a
// later file wins over an earlier one, and a name written under environment wins over every
// file, also when it has no value there.
func (l *loader) withFiles(at string, svc *Service, uses []fileUse) {
	var names []string
	from := map[string]Var{}
	for _, u := range uses {
		svc.EnvFiles = append(svc.EnvFiles, u.path)
		vars, ok := l.pasted[u.path]
		if !ok {
			svc.NotPasted = append(svc.NotPasted, u.path)
			if u.required {
				svc.Needed = append(svc.Needed, u.path)
			} else {
				l.note(at+".env_file", "%s was not pasted: it is optional, so nothing comes from it", clip(u.path, 80))
			}
			continue
		}
		for _, v := range vars {
			if _, seen := from[v.Name]; !seen {
				names = append(names, v.Name)
			}
			from[v.Name] = v
		}
	}
	var out []EnvVar
	for _, name := range names {
		if !l.written[name] {
			out = append(out, EnvVar{Name: name, Value: from[name].Value, Secret: from[name].Secret})
		}
	}
	svc.Env = append(out, svc.Env...)
	svc.Written = slices.Sorted(maps.Keys(l.written))
}

// files is every file the stack names, by name. A pasted one that no service names is a
// problem: nothing sent is dropped without a word.
func (l *loader) files() []EnvFileRef {
	for _, p := range slices.Sorted(maps.Keys(l.pasted)) {
		if l.refFiles[p] == nil {
			l.bad("env_file."+clip(p, 80), "no service of the file names this: leave it out")
		}
	}
	out := []EnvFileRef{}
	for _, p := range slices.Sorted(maps.Keys(l.refFiles)) {
		ref := *l.refFiles[p]
		slices.Sort(ref.Services)
		out = append(out, ref)
	}
	return out
}
