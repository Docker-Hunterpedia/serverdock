package movein

import (
	"strings"

	"go.yaml.in/yaml/v3"
)

// StaticFromArgs writes the arguments of a proxy's container ("--a.b=c") as its static
// settings file (Coolify keeps them there, research 11 D17). An argument of another form is
// left out; a key given twice keeps the last value, as Traefik does with lists it is not.
func StaticFromArgs(args []string) []byte {
	root := map[string]any{}
	for _, a := range args {
		a, ok := strings.CutPrefix(a, "--")
		if !ok || a == "" {
			continue
		}
		key, value, given := strings.Cut(a, "=")
		if !given {
			value = "true"
		}
		parts := strings.Split(strings.ToLower(key), ".")
		m := root
		for _, p := range parts[:len(parts)-1] {
			next, ok := m[p].(map[string]any)
			if !ok {
				next = map[string]any{}
				m[p] = next
			}
			m = next
		}
		last := parts[len(parts)-1]
		if _, isMap := m[last].(map[string]any); isMap {
			continue // "--providers.docker=true" beside "--providers.docker.x=y"
		}
		switch {
		case last == "middlewares":
			m[last] = list(value)
		case value == "true" || value == "false":
			m[last] = value == "true"
		default:
			m[last] = value
		}
	}
	b, err := yaml.Marshal(root)
	if err != nil {
		return nil
	}
	return b
}

// FileFolder is the folder the static settings name for rules in files; "" when they name
// none. Keys count without regard to case.
func FileFolder(static []byte) string {
	var s struct {
		Providers struct {
			File struct {
				Directory string `yaml:"directory"`
			} `yaml:"file"`
		} `yaml:"providers"`
	}
	if err := decode(static, &s); err != nil {
		return ""
	}
	return strings.TrimRight(s.Providers.File.Directory, "/")
}
