package adopt

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/compose"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// An adoption passes the checks a Compose file passes: what the containers are is written as
// a stack and read by the one reader (compose.Load). Nothing here judges a setting itself.

// member is one container on its way into the stack.
type member struct {
	c     agentops.AdoptContainer
	name  string // the service's name; a stand-in while named is false
	named bool
	image string // repo@sha256:..., "" when the image was refused
}

// literal writes text so that Compose's interpolation gives it back.
func literal(s string) string { return strings.ReplaceAll(s, "$", "$$") }

// argv writes a command: the file's $(NAME) is ServerDock's variable, the container's is not.
func argv(in []string) []string {
	out := make([]string, len(in))
	for i, a := range in {
		out[i] = literal(strings.ReplaceAll(a, "$(", "$$("))
	}
	return out
}

func duration(ns int64) string { return time.Duration(ns).String() }

// volumeKey is the name a named volume keeps, "" when ServerDock has to give it one.
func volumeKey(name, project string) string {
	short := name
	if project != "" {
		short = strings.TrimPrefix(name, project+"_") // Compose puts the project in front
	}
	if policy.ValidateVolumeName(strings.ReplaceAll(strings.ToLower(short), "_", "-")) != nil {
		return ""
	}
	return short
}

func stackDocument(members []member) ([]byte, error) {
	services, volumes, networks := map[string]any{}, map[string]any{}, map[string]any{}
	names := map[[2]string]string{} // Compose project and service -> ServerDock's name
	for _, m := range members {
		if m.c.ComposeService != "" {
			names[[2]string{m.c.ComposeProject, m.c.ComposeService}] = m.name
		}
	}
	taken := map[string]string{} // the volume's name in ServerDock -> Docker's
	for _, m := range members {
		c, s := m.c, map[string]any{}
		image := m.image
		if image == "" {
			image = "refused.invalid/image:1" // refused above; the rest is still checked
		}
		s["image"] = literal(image)
		if len(c.Entrypoint) > 0 {
			s["entrypoint"] = argv(c.Entrypoint)
		}
		if len(c.Command) > 0 {
			s["command"] = argv(c.Command)
		}
		if h := c.Health; h != nil {
			check := map[string]any{}
			switch {
			case h.Disabled:
				check["disable"] = true
			case len(h.Command) > 0:
				check["test"] = append([]string{"CMD"}, argv(h.Command)...)
			default:
				check["test"] = []string{"CMD-SHELL", literal(h.Shell)}
			}
			for key, ns := range map[string]int64{"interval": h.IntervalNS, "timeout": h.TimeoutNS, "start_period": h.StartPeriodNS, "start_interval": h.StartIntervalNS} {
				if ns != 0 && !h.Disabled {
					check[key] = duration(ns)
				}
			}
			if h.Retries != 0 && !h.Disabled {
				check["retries"] = h.Retries
			}
			s["healthcheck"] = check
		}
		env := map[string]string{}
		for _, e := range c.Env {
			if !e.FromImage && e.Problem == "" {
				env[e.Name] = "value-not-read"
			}
		}
		if len(env) > 0 {
			s["environment"] = env
		}
		for key, v := range map[string]string{"user": c.User, "working_dir": c.WorkingDir} {
			if v != "" {
				s[key] = literal(v)
			}
		}
		for key, v := range map[string]bool{"init": c.Init, "tty": c.TTY, "stdin_open": c.StdinOpen} {
			if v {
				s[key] = true
			}
		}
		if c.NoNewPrivs {
			s["security_opt"] = []string{"no-new-privileges:true"}
		}
		if c.StopGraceS >= 0 {
			s["stop_grace_period"] = strconv.Itoa(c.StopGraceS) + "s"
		}
		if c.MemoryB > 0 {
			s["mem_limit"] = strconv.FormatInt(c.MemoryB, 10) + "b"
		}
		if c.NanoCPUs > 0 {
			s["cpus"] = strconv.FormatFloat(float64(c.NanoCPUs)/1e9, 'f', -1, 64)
		}
		if c.ShmB > 0 {
			s["shm_size"] = strconv.FormatInt(c.ShmB, 10) + "b"
		}
		if c.Restart != "" {
			s["restart"] = literal(c.Restart)
		}
		// Published ports are not published: they only tell which port the app listens on.
		var expose []string
		for _, p := range c.Ports {
			if v := strconv.Itoa(p.Container); p.Protocol == "tcp" && !slices.Contains(expose, v) {
				expose = append(expose, v)
			}
		}
		if len(expose) > 0 {
			s["expose"] = expose
		}
		var mounts []any
		for _, mt := range c.Mounts {
			if mt.Refused != "" || mt.Kind == agentops.AdoptFile {
				continue
			}
			v := map[string]any{"type": "volume", "target": literal(mt.Target)}
			if mt.ReadOnly {
				v["read_only"] = true
			}
			if mt.Kind == agentops.AdoptVolume && !mt.Anonymous {
				if key := volumeKey(mt.Source, c.ComposeProject); key != "" {
					short := strings.ReplaceAll(strings.ToLower(key), "_", "-")
					if from, ok := taken[short]; !ok || from == mt.Source {
						taken[short] = mt.Source
						volumes[key], v["source"] = nil, key
					}
				}
			}
			mounts = append(mounts, v)
		}
		if len(mounts) > 0 {
			s["volumes"] = mounts
		}
		// A network keeps its whole name: two of them must stay two.
		var on []string
		for _, n := range c.Networks {
			on = append(on, n.Name)
			if n.Internal {
				networks[n.Name] = map[string]any{"internal": true}
			} else if _, ok := networks[n.Name]; !ok {
				networks[n.Name] = nil
			}
		}
		if len(on) > 0 {
			s["networks"] = on
		}
		var deps []string
		for _, d := range c.DependsOn {
			if to, ok := names[[2]string{c.ComposeProject, d}]; ok && to != m.name {
				deps = append(deps, to)
			}
		}
		if len(deps) > 0 {
			s["depends_on"] = deps
		}
		services[m.name] = s
	}
	doc := map[string]any{"services": services}
	if len(volumes) > 0 {
		doc["volumes"] = volumes
	}
	if len(networks) > 0 {
		doc["networks"] = networks
	}
	return yaml.Marshal(doc)
}

// keptNotes are the reader's notes that say something about a running container.
var keptNotes = []string{".restart", ".tty", ".stdin_open", ".healthcheck"}

// loadStack reads the members as a stack. problems are by service name, "" for the project.
func loadStack(project string, members []member) (st *compose.Stack, problems, notes map[string][]Finding, err error) {
	problems, notes = map[string][]Finding{}, map[string][]Finding{}
	doc, err := stackDocument(members)
	if err != nil {
		return nil, nil, nil, err
	}
	add := func(to map[string][]Finding, path, text string) {
		service, field := "", path
		if rest, ok := strings.CutPrefix(path, "services."); ok {
			service, field, _ = strings.Cut(rest, ".")
		}
		to[service] = append(to[service], Finding{Field: field, Reason: text})
	}
	if len(doc) > compose.MaxFile {
		problems[""] = []Finding{{Field: "project", Reason: fmt.Sprintf("too many settings together (one stack is at most %d KiB): leave some containers alone", compose.MaxFile>>10)}}
		return nil, problems, notes, nil
	}
	st, err = compose.Load(compose.Inline(doc), project, nil)
	var bad *compose.Error
	switch {
	case errors.As(err, &bad):
		for _, p := range bad.Problems {
			switch p.Path {
			case "networks":
				add(problems, p.Path, "these containers are on networks that keep some of them apart: in ServerDock every app of a project reaches every other")
			case "name":
				// The project's name is judged by the plan itself.
			default:
				add(problems, p.Path, p.Reason)
			}
		}
		return nil, problems, notes, nil
	case err != nil:
		problems[""] = []Finding{{Field: "project", Reason: fmt.Sprintf("these containers cannot be adopted together: %v", err)}}
		return nil, problems, notes, nil
	}
	for _, n := range st.Notes {
		if slices.ContainsFunc(keptNotes, func(k string) bool { return strings.Contains(n.Path, k) }) {
			add(notes, n.Path, n.Text)
		}
	}
	return st, problems, notes, nil
}
