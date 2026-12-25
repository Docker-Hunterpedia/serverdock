package compose

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"net/netip"
	pathpkg "path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// denied are service keys refused for a security reason (plan 0002's deny list, M3a's
// container policy and M3b's mount and network rules). Keys not here and not read by
// service() are refused as "not supported".
var denied = map[string]string{
	"privileged":          "privileged containers can take over the host",
	"network_mode":        "a service cannot use the host's network or join another container's: the stack's services share their own private network",
	"pid":                 "a service cannot share the host's or another container's process namespace",
	"ipc":                 "a service cannot share the host's or another container's IPC namespace",
	"uts":                 "a service cannot share the host's UTS namespace",
	"userns_mode":         "a service cannot leave the user namespace setting of the daemon",
	"cgroup_parent":       "a service cannot choose its cgroup parent",
	"cgroup":              "a service cannot choose its cgroup namespace",
	"security_opt":        "security options (seccomp, AppArmor, SELinux, unconfined) cannot be changed; only no-new-privileges:true is allowed",
	"sysctls":             "kernel parameters cannot be set from a stack",
	"device_cgroup_rules": "device access rules cannot be set from a stack",
	"devices":             "host devices cannot be passed into a container",
	"gpus":                "host devices cannot be passed into a container",
	"cap_add":             "extra Linux capabilities are not allowed",
	"volumes_from":        "a service cannot mount another container's volumes",
	"links":               "links are not supported: services reach each other by name on the stack's network",
	"external_links":      "a service cannot link to containers outside the stack",
	"runtime":             "the container runtime cannot be chosen from a stack",
	"isolation":           "the isolation technology cannot be chosen from a stack",
	"oom_kill_disable":    "the out-of-memory killer cannot be turned off",
	"privileged_mode":     "privileged containers can take over the host",
	"build":               "building an image is not part of a stack: deploy it from Git as its own service, and name an image here",
	"env_file":            "", // judged by serviceFiles
	"extends":             "", // judged by fileRefs
	"configs":             "configs are not supported: pass values as variables",
	"secrets":             "secrets are not supported: pass secret values as secret variables",
	"labels":              "", // judged by labels()
}

// noted are service keys that are accepted and have no effect.
var noted = map[string]string{
	"container_name": "no effect: ServerDock names containers itself, and services reach each other by the service's name",
	"pull_policy":    "no effect: every deploy pulls the image it names",
}

func (l *loader) service(name string, n *yaml.Node) (Service, bool) {
	base := "services." + name
	svc := Service{Name: name, StopGraceS: -1}
	if err := policy.ValidateName(name); err != nil {
		hint := ""
		if strings.ContainsFunc(name, func(r rune) bool { return r == '_' || r >= 'A' && r <= 'Z' }) {
			hint = ". Other services reach it by this name, so it is not renamed for you: rename it and every place that names it"
		}
		l.bad(base, "the service name: %v%s", err, hint)
	}
	ps, ok := l.pairs(base, n)
	if !ok {
		return svc, false
	}
	before := len(l.problems)
	l.unset, l.written = map[string][]string{}, map[string]bool{}
	l.parts, l.openNames = map[string][]writtenPart{}, false
	var uses []fileUse
	var expose []int
	var health *yaml.Node
	for _, p := range ps {
		key, path := p[0].Value, base+"."+p[0].Value
		v := p[1]
		used, found := len(l.ip.missing), len(l.problems)
		switch key {
		case "image":
			if s, ok := l.plain(path, v); ok {
				if _, err := policy.ParseRef(s); err != nil {
					l.bad(path, "%v", err)
				}
				svc.Image = s
			}
		case "command":
			svc.Command = l.command(path, v, "command")
		case "entrypoint":
			svc.Entrypoint = l.command(path, v, "entrypoint")
			if len(svc.Entrypoint) == 0 && len(l.problems) == before {
				l.bad(path, "an empty entrypoint is not supported: leave the key out to keep the image's own")
			}
		case "user":
			if s, ok := l.plain(path, v); ok {
				if err := policy.ValidateUser(s); err != nil {
					l.bad(path, "%v", err)
				}
				svc.User = s
			}
		case "working_dir":
			if s, ok := l.plain(path, v); ok {
				if err := policy.ValidateWorkingDir(s); err != nil {
					l.bad(path, "%v", err)
				}
				svc.WorkingDir = s
			}
		case "init":
			svc.Init = l.boolean(path, v)
		case "shm_size":
			if s, ok := l.plain(path, v); ok {
				svc.ShmMB = l.shm(path, s)
			}
		case "healthcheck":
			health = v
		case "environment":
			svc.Env = l.environment(path, v)
		case "ports":
			svc.Ports = l.ports(path, v)
		case "expose":
			if list, ok := l.strList(path, v); ok {
				for _, s := range list {
					p, err := strconv.Atoi(strings.TrimSuffix(s, "/tcp"))
					if err != nil || policy.ValidateContainerPort(p) != nil {
						l.bad(path, "%s is not a TCP port", clip(s, 20))
						continue
					}
					expose = append(expose, p)
				}
			}
		case "volumes":
			svc.Volumes = l.mounts(path, name, v)
		case "depends_on":
			svc.DependsOn = l.dependsOn(path, v)
		case "restart":
			if s, ok := l.plain(path, v); ok {
				l.restart(path, s)
			}
		case "hostname":
			if s, ok := l.plain(path, v); ok {
				if s != name {
					l.bad(path, "a hostname other than the service's name is not supported: other services reach it by the service's name")
				}
				l.note(path, "not set inside the container: other services of the stack reach it by this name already")
			}
		case "stdin_open":
			if l.boolean(path, v) {
				l.note(path, "no effect: nothing is connected to the program's input, so a program that waits for input may end")
			} else {
				l.note(path, "no effect: this is what a service is without it")
			}
		case "tty":
			if l.boolean(path, v) {
				l.note(path, "no effect: the program gets no terminal")
			} else {
				l.note(path, "no effect: this is what a service is without it")
			}
		case "networks":
			l.serviceNetworks(path, name, v)
		case "mem_limit":
			if s, ok := l.plain(path, v); ok {
				svc.MemoryMB = l.memory(path, s)
			}
		case "cpus":
			if s, ok := l.plain(path, v); ok {
				svc.CPUsMilli = l.cpus(path, s)
			}
		case "deploy":
			l.deploy(path, v, &svc)
		case "stop_grace_period":
			if s, ok := l.plain(path, v); ok {
				svc.StopGraceS = l.grace(path, s)
			}
		case "security_opt":
			if list, ok := l.strList(path, v); ok {
				for _, o := range list {
					if o != "no-new-privileges" && o != "no-new-privileges:true" && o != "no-new-privileges=true" {
						l.bad(path, "%s", denied["security_opt"])
						break
					}
					svc.NoNewPrivileges = true
				}
			}
		case "labels":
			l.labels(path, v)
		case "logging":
			l.logging(path, v)
		case "env_file":
			uses = l.serviceFiles(path, name, v)
		case "extends":
			l.fileRefs(path, v, key)
		default:
			if key == "build" && l.review {
				svc.Build = l.build(path, v)
				break
			}
			if text, ok := noted[key]; ok {
				l.note(path, "%s", text)
			} else if reason, ok := denied[key]; ok && reason != "" {
				l.bad(path, "%s", reason)
			} else {
				l.bad(path, "not supported by ServerDock")
			}
		}
		if key != "environment" { // it says which variable went into which entry itself
			l.lacks(l.ip.missing[used:], keySettings[key]...)
			if key == "build" && svc.Build != nil {
				svc.Build.Written = l.buildWritten(v)
			}
			l.keepWritten(key, v, keySettings[key]...)
		}
		if key != "environment" { // it forgives entry by entry
			// A key that nothing is compared of: what was not held against it is said.
			if len(keySettings[key]) == 0 && key != "healthcheck" {
				l.unchecked(path, used)
			}
			l.forgive(used, found)
		}
		if l.review && len(l.ip.missing) > used {
			switch key {
			case "depends_on": // which services they are is not known
				svc.DependsOn = nil
			case "networks":
				if l.openNetworks == nil {
					l.openNetworks = map[string]bool{}
				}
				l.openNetworks[name] = true
			}
		}
	}
	l.withFiles(base, &svc, uses)
	if svc.Image == "" {
		if !slices.ContainsFunc(ps, func(p [2]*yaml.Node) bool { return p[0].Value == "build" }) {
			l.bad(base+".image", "every service needs an image")
		}
	}
	web := webPort(svc.Ports, 0)
	switch {
	case web != nil:
		svc.ContainerPort = web.Target
		if web.Published >= 1024 {
			svc.PublicPort = web.Published
		}
	case len(expose) > 0:
		svc.ContainerPort = expose[0]
	default:
		for _, p := range svc.Ports {
			if p.Protocol == "tcp" {
				svc.ContainerPort = p.Target
				break
			}
		}
	}
	for i, p := range svc.Ports {
		if p.Published == 0 && p.Protocol == "tcp" && p.Target != svc.ContainerPort {
			l.note(fmt.Sprintf("%s.ports[%d]", base, i), "not published: other services of the stack reach it at port %d", p.Target)
		}
	}
	for _, p := range expose {
		if p != svc.ContainerPort {
			l.note(base+".expose", "no effect for port %d: services of the stack reach every port of each other", p)
		}
	}
	if health != nil {
		used, found := len(l.ip.missing), len(l.problems)
		svc.Healthcheck = l.healthcheck(base+".healthcheck", health)
		l.lacks(l.ip.missing[used:], sCheck)
		l.keepWritten("healthcheck", health, sCheck)
		l.forgive(used, found)
	}
	// Every mount of the service: which of them a volumes entry names is not kept apart.
	if names, ok := l.unset[sVolume]; ok {
		delete(l.unset, sVolume)
		for _, v := range svc.Volumes {
			l.unset[sVolume+v.Target] = names
		}
		if l.review { // a mount that could not be read is not one that is gone
			l.unset[sVolume] = names
		}
	}
	if len(l.unset) > 0 {
		svc.Unset = l.unset
	}
	svc.AsWritten, svc.WrittenHash = l.joinWritten()
	if len(svc.Env) > policy.MaxEnvVars {
		l.bad(base+".environment", "at most %d variables", policy.MaxEnvVars)
	}
	svc.OpenNames = l.openNames
	// $(NAME) is not held against the variables where a name or the command itself depends
	// on a variable that is not there.
	open := func(setting string) bool { _, ok := l.unset[setting]; return l.review && (ok || l.openNames) }
	if !open(sCommand) {
		l.refs(base+".command", "the command", svc.Command, svc.Env, svc.Needed)
	}
	if !open(sEntrypoint) {
		l.refs(base+".entrypoint", "the entrypoint", svc.Entrypoint, svc.Env, svc.Needed)
	}
	if h := svc.Healthcheck; h != nil && !open(sCheck) {
		l.refs(base+".healthcheck.test", "the health check", h.Command, svc.Env, svc.Needed)
	}
	if svc.Replicas > 1 && slices.ContainsFunc(svc.Volumes, func(v Volume) bool { return !v.ReadOnly }) {
		l.bad(base+".deploy.replicas", "a service with a writable volume runs one copy: two containers must not write to it")
	}
	return svc, len(l.problems) == before
}

// oneTime is added to the note of a restart rule that lets a program stay ended.
const oneTime = "a one-time task (its command ends) belongs into the command before a deploy or a scheduled job"

// restart notes what really happens: every service is started again unless it is stopped.
func (l *loader) restart(path, s string) {
	rule, limit, limited := strings.Cut(s, ":")
	_, err := strconv.ParseUint(limit, 10, 31)
	switch {
	case s == "always" || s == "unless-stopped":
		l.note(path, "ServerDock restarts every service unless it is stopped")
	case s == "no":
		l.note(path, "ServerDock starts it again when it ends: %s", oneTime)
	case rule == "on-failure" && (!limited || err == nil):
		l.note(path, "ServerDock starts it again when it ends, also after a success and with no limit: %s", oneTime)
	default:
		l.bad(path, "not a restart rule: use no, always, on-failure or unless-stopped")
	}
}

// keySettings are the settings of the comparison a service key decides.
var keySettings = map[string][]string{
	"image": {sImage}, "command": {sCommand}, "entrypoint": {sEntrypoint}, "user": {sUser}, "working_dir": {sWorkdir},
	"init": {sInit}, "shm_size": {sShm}, "ports": {sPort, sPublic, sPorts}, "expose": {sPort}, "volumes": {sVolume},
	"mem_limit": {sMemory}, "cpus": {sCPUs}, "deploy": {sMemory, sCPUs, sReplicas}, "stop_grace_period": {sGrace},
	"security_opt": {sNNP}, "depends_on": {sDepends}, "build": {sSource}, "env_file": {sEnvFile},
}

// lacks notes that the variables names, which have no value, went into these settings.
func (l *loader) lacks(names []string, settings ...string) {
	if len(names) == 0 {
		return
	}
	for _, s := range settings {
		l.unset[s] = append(l.unset[s], names...)
	}
}

// forgive drops, of a file read to show what it changes, the problems of a value that a
// variable without a value went into: what would stand there is not known. The setting is
// answered as not compared, with the text as written.
func (l *loader) forgive(used, found int) {
	if l.review && len(l.ip.missing) > used && len(l.problems) > found {
		l.problems = l.problems[:found]
	}
}

// writtenPart is one key's text for a setting.
type writtenPart struct {
	key      string
	shown    string
	sum      [32]byte // of the nodes: kind, tag, length and value, nothing cut
	ref      bool     // it names a variable
	complete bool     // it was read to its end
}

// Bounds of the texts as written: what is shown of one key, and what is read of all of them.
const (
	maxWritten     = 16 << 10
	maxWrittenRead = 4 << 20
)

// keepWritten notes the text of a key for the settings it decides, whether it names a
// variable or not: what one key says of a setting another may take back.
func (l *loader) keepWritten(key string, n *yaml.Node, settings ...string) {
	if len(settings) == 0 {
		return
	}
	part := l.asText(n)
	part.key = key
	for _, s := range settings {
		l.keepText(s, part)
	}
}

// keepText puts a part under its setting; a later text of the same key replaces it.
func (l *loader) keepText(setting string, part writtenPart) {
	list := slices.DeleteFunc(l.parts[setting], func(p writtenPart) bool { return p.key == part.key })
	l.parts[setting] = append(list, part)
}

// joinWritten makes, of every setting a variable is named for, one text of all its keys and
// its hash.
func (l *loader) joinWritten() (shown, hashes map[string]string) {
	for setting, parts := range l.parts {
		if !slices.ContainsFunc(parts, func(p writtenPart) bool { return p.ref }) {
			continue
		}
		slices.SortFunc(parts, func(a, b writtenPart) int { return strings.Compare(a.key, b.key) })
		var text []string
		h, complete := sha256.New(), true
		for _, p := range parts {
			if len(parts) > 1 {
				text = append(text, p.key+": "+p.shown)
			} else {
				text = append(text, p.shown)
			}
			h.Write([]byte(strconv.Quote(p.key)))
			h.Write(p.sum[:])
			complete = complete && p.complete
		}
		if shown == nil {
			shown, hashes = map[string]string{}, map[string]string{}
		}
		shown[setting] = strings.Join(text, ", ")
		if complete {
			hashes[setting] = hex.EncodeToString(h.Sum(nil))
		}
	}
	return shown, hashes
}

// asText is a node as text and its hash. What an alias stands for is written out. The text
// is for reading (words in lists and mappings are quoted) and keeps the start and the end;
// the hash is of the nodes themselves.
func (l *loader) asText(n *yaml.Node) writtenPart {
	var shown strings.Builder
	h := sha256.New()
	part := writtenPart{complete: true}
	visited := 0
	node := func(n *yaml.Node, items int, value string) {
		fmt.Fprintf(h, "%d %q %d %d:", n.Kind, n.Tag, items, len(value))
		h.Write([]byte(value))
	}
	var walk func(n *yaml.Node, depth int)
	walk = func(n *yaml.Node, depth int) {
		for n != nil && n.Kind == yaml.AliasNode && visited < maxNodes {
			n, visited = n.Alias, visited+1
		}
		if visited++; n == nil || visited > maxNodes || depth > 16 || l.spent > maxWrittenRead {
			part.complete = false
			return
		}
		switch n.Kind {
		case yaml.ScalarNode:
			if l.spent += len(n.Value) + 1; l.spent > maxWrittenRead {
				part.complete = false
				return
			}
			part.ref = part.ref || strings.Contains(strings.ReplaceAll(n.Value, "$$", ""), "$")
			node(n, 0, n.Value)
			if depth == 0 {
				shown.WriteString(n.Value)
			} else {
				shown.WriteString(strconv.Quote(n.Value))
			}
		case yaml.SequenceNode:
			node(n, len(n.Content), "")
			shown.WriteByte('[')
			for i, c := range n.Content {
				if i > 0 {
					shown.WriteString(", ")
				}
				walk(c, depth+1)
			}
			shown.WriteByte(']')
		case yaml.MappingNode:
			node(n, len(n.Content), "")
			shown.WriteByte('{')
			for i := 0; i+1 < len(n.Content); i += 2 {
				if i > 0 {
					shown.WriteString(", ")
				}
				walk(n.Content[i], depth+1)
				shown.WriteString(": ")
				walk(n.Content[i+1], depth+1)
			}
			shown.WriteByte('}')
		}
	}
	walk(n, 0)
	part.shown, part.sum = startAndEnd(shown.String()), [32]byte(h.Sum(nil))
	return part
}

func startAndEnd(s string) string {
	if len(s) <= maxWritten {
		return s
	}
	return strings.ToValidUTF8(s[:maxWritten/2], "") + " … " + strings.ToValidUTF8(s[len(s)-maxWritten/2:], "")
}

// named is a list of at most 12 names, and how many more there are.
func named(names []string) string {
	if len(names) <= maxNamed {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:maxNamed], ", ") + " and " + strconv.Itoa(len(names)-maxNamed) + " more"
}

const maxNamed = 12

// buildWritten is what of "build" is shown as written: the context, the Dockerfile and the
// names of the other keys. Their values, build arguments say, can be passwords.
func (l *loader) buildWritten(n *yaml.Node) string {
	n = l.deref(n)
	if n.Kind != yaml.MappingNode {
		return l.asText(n).shown
	}
	var said, other []string
	for i := 0; i+1 < len(n.Content); i += 2 {
		switch k := n.Content[i].Value; k {
		case "context", "dockerfile":
			said = append(said, k+": "+strconv.Quote(l.asText(n.Content[i+1]).shown))
		default:
			other = append(other, clip(k, 40))
		}
	}
	if len(other) > 0 {
		said = append(said, "also sets (not compared): "+named(other))
	}
	return strings.Join(said, ", ")
}

// Build is where a file builds a service from.
type Build struct {
	Context, Dockerfile string
	// Other are the further keys of build, by name: nothing is compared of them.
	Other []string
	// Written is what is shown of it where it names a variable.
	Written string
}

// build reads "build" for the view of what a file changes. Nothing is refused: the ordinary
// reader refuses the whole key.
func (l *loader) build(path string, n *yaml.Node) *Build {
	b := &Build{Context: ".", Dockerfile: "Dockerfile"}
	n = l.deref(n)
	if n.Kind == yaml.ScalarNode {
		if s, ok := l.plain(path, n); ok && s != "" {
			b.Context = s
		}
		return b
	}
	ps, ok := l.pairs(path, n)
	if !ok {
		return b
	}
	for _, kv := range ps {
		switch kv[0].Value {
		case "context":
			if s, ok := l.plain(path+".context", kv[1]); ok && s != "" {
				b.Context = s
			}
		case "dockerfile":
			if s, ok := l.plain(path+".dockerfile", kv[1]); ok && s != "" {
				b.Dockerfile = s
			}
		default:
			b.Other = append(b.Other, clip(kv[0].Value, 40))
		}
	}
	return b
}

// refs checks an argv and that every $(NAME) in it is one of the service's variables.
// A variable may come from a required env_file that is not pasted yet (needed).
func (l *loader) refs(path, what string, argv []string, env []EnvVar, needed []string) {
	if len(argv) == 0 {
		return
	}
	if err := policy.ValidateCommand(argv); err != nil {
		l.bad(path, "%v", err)
		return
	}
	refs, _ := policy.CommandRefs(argv)
	for _, r := range refs {
		if len(needed) == 0 && !slices.ContainsFunc(env, func(e EnvVar) bool { return e.Name == r }) {
			l.bad(path, "%s uses $(%s), which is not in the service's environment", what, clip(r, 60))
		}
	}
}

// command reads a list (argv), or a string that is split as Compose splits it (splitWords).
func (l *loader) command(path string, n *yaml.Node, what string) []string {
	n = l.deref(n)
	var out []string
	secret := false
	switch n.Kind {
	case yaml.ScalarNode:
		s, sec, ok := l.scalar(path, n)
		secret = sec
		if !ok {
			return nil
		}
		var err error
		if out, err = splitWords(s); err != nil {
			l.bad(path, "%v", err)
			return nil
		}
	case yaml.SequenceNode:
		for i, c := range n.Content {
			s, sec, ok := l.scalar(fmt.Sprintf("%s[%d]", path, i), c)
			secret = secret || sec
			if !ok {
				return nil
			}
			out = append(out, s)
		}
	default:
		l.bad(path, "must be a list of arguments")
		return nil
	}
	// The command is stored on the service in the clear: a value from a secret variable
	// must not land there. Secret values reach the command through $(NAME) (written
	// $$(NAME) in the file, since Compose reads $ itself), which the container create
	// fills in from the service's own sealed variables.
	if secret {
		l.bad(path, "a secret variable cannot be written into the %s: put it in environment and write $$(NAME) in the %s", what, what)
		return nil
	}
	return out
}

func (l *loader) environment(path string, n *yaml.Node) []EnvVar {
	n = l.deref(n)
	if n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
		l.note(path, "empty: no variables")
		return nil
	}
	var out []EnvVar
	// The two forms are not one text: {A: "A=x"} sets another value than ["A=x"].
	form, open := "environment{}", 0
	if n.Kind == yaml.SequenceNode {
		form = "environment[]"
	}
	add := func(p, name, value string, secret, has bool) {
		l.written[name] = true
		if err := policy.ValidateEnvName(name); err != nil {
			l.bad(p, "%v", err)
			return
		}
		if !has {
			// "NAME" alone takes the value from the variables of the request (Compose takes
			// it from the shell; ServerDock never reads its own environment).
			l.keepText(sEnv+name, writtenPart{key: form, shown: name, sum: sha256.Sum256([]byte(name)), ref: true, complete: true})
			v, ok := l.ip.vars[name]
			if !ok {
				l.ip.missing = append(l.ip.missing, name)
				l.lacks([]string{name}, sEnv+name)
				return
			}
			value, secret = v.Value, v.Secret
		}
		if secret && len(value) < policy.MinSecretLen {
			l.bad(p, "a secret value must be at least %d characters", policy.MinSecretLen)
			return
		}
		out = append(out, EnvVar{Name: name, Value: value, Secret: secret})
	}
	switch n.Kind {
	case yaml.MappingNode:
		ps, ok := l.pairs(path, n)
		if !ok {
			return nil
		}
		for _, p := range ps {
			used, found := len(l.ip.missing), len(l.problems)
			v, sec, ok := l.scalar(path+"."+p[0].Value, p[1])
			l.lacks(l.ip.missing[used:], sEnv+p[0].Value)
			l.keepWritten(form, p[1], sEnv+p[0].Value)
			if !ok {
				continue
			}
			isNull := l.deref(p[1]).Tag == "!!null"
			add(path+"."+p[0].Value, p[0].Value, v, sec, !isNull)
			l.forgive(used, found)
		}
	case yaml.SequenceNode:
		for i, c := range n.Content {
			p := fmt.Sprintf("%s[%d]", path, i)
			used, found := len(l.ip.missing), len(l.problems)
			s, sec, ok := l.scalar(p, c)
			lacking := l.ip.missing[used:]
			if !ok {
				continue
			}
			// A variable's name is shown to everyone who can read the service.
			asWritten, named := writtenName(l.deref(c).Value), len(l.ip.missing)
			if _, fromSecret, _ := l.ip.expand(asWritten); fromSecret {
				l.bad(p, "a secret variable cannot be part of a variable's name")
				continue
			}
			name, value, has := strings.Cut(s, "=")
			// A name that depends on a variable is answered as written: which variable it is
			// is not known, nor then which of the app's are left out.
			if l.review && len(l.ip.missing) > named {
				// What is not plainly a name may hold anything, a password too.
				if !plainName.MatchString(asWritten) {
					open++
					asWritten = openName
					if open > 1 {
						asWritten += " (" + strconv.Itoa(open) + ")"
					}
				}
				l.openNames, l.written[asWritten] = true, true
				l.lacks(l.ip.missing[named:], sEnv+asWritten)
				l.keepWritten(form, l.deref(c), sEnv+asWritten)
				out = append(out, EnvVar{Name: asWritten})
				l.forgive(used, found)
				continue
			}
			l.lacks(lacking, sEnv+name)
			if has {
				l.keepWritten(form, l.deref(c), sEnv+name)
			}
			add(p, name, value, sec, has)
			l.forgive(used, found)
		}
	default:
		l.bad(path, "must be a mapping or a list of NAME=value")
	}
	seen := map[string]bool{}
	for _, v := range out {
		if seen[v.Name] {
			l.bad(path, "the variable %s is set twice", v.Name)
		}
		seen[v.Name] = true
	}
	return out
}

// plainName is a name that depends on a variable and can be shown as written; openName stands
// for every other.
var plainName = regexp.MustCompile(`^(?:[A-Za-z0-9_]|\$\{[A-Za-z_][A-Za-z0-9_]*\})+$`)

const openName = "a name that depends on a variable"

// writtenName is the part of a NAME=value entry, as written, that its name comes from: up to
// the first "=" outside a ${}, or all of it.
func writtenName(s string) string {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '$' && i+1 < len(s) && (s[i+1] == '{' || s[i+1] == '$'):
			if s[i+1] == '{' {
				depth++
			}
			i++
		case s[i] == '}' && depth > 0:
			depth--
		case s[i] == '=' && depth == 0:
			return s[:i]
		}
	}
	return s
}

// Port is one entry of a service's ports.
type Port struct {
	Target    int
	Published int // 0: none
	Protocol  string
	HostIP    string // "": every address
}

// webPort is the entry the web address serves: the published TCP port with container port
// want, else the first published TCP port. One bound to a single host address is never it:
// the proxy is reachable from everywhere.
func webPort(ports []Port, want int) *Port {
	var first *Port
	for i, p := range ports {
		if p.Published == 0 || p.Protocol != "tcp" || p.HostIP != "" {
			continue
		}
		if p.Target == want {
			return &ports[i]
		}
		if first == nil {
			first = &ports[i]
		}
	}
	return first
}

// ports reads the ports list. One published TCP port becomes the web port; every other one
// is a suggestion that a person opens on the Ports card.
func (l *loader) ports(path string, n *yaml.Node) []Port {
	n = l.deref(n)
	if n.Kind != yaml.SequenceNode {
		l.bad(path, "must be a list")
		return nil
	}
	if len(n.Content) > maxPorts {
		l.bad(path, "at most %d ports", maxPorts)
		return nil
	}
	var out []Port
	for i, c := range n.Content {
		p := fmt.Sprintf("%s[%d]", path, i)
		c = l.deref(c)
		port := Port{Protocol: "tcp"}
		if c.Kind == yaml.MappingNode {
			ps, ok := l.pairs(p, c)
			if !ok {
				continue
			}
			for _, kv := range ps {
				kp := p + "." + kv[0].Value
				s, ok := l.plain(kp, kv[1])
				if !ok {
					continue
				}
				switch kv[0].Value {
				case "target":
					port.Target, _ = strconv.Atoi(s)
				case "published":
					port.Published = l.published(kp, s)
				case "host_ip":
					port.HostIP = l.hostIP(kp, s)
				case "protocol":
					if s != "tcp" && s != "udp" {
						l.bad(kp, "only TCP and UDP ports are supported")
					}
					port.Protocol = s
					if s == "tcp" {
						l.note(kp, "TCP is what a port is without it")
					}
				case "mode":
					if s != "ingress" && s != "host" {
						l.bad(kp, "not supported")
					}
					l.note(kp, "no effect: this server has no cluster")
				case "name", "app_protocol":
					l.note(kp, "no effect: a label for people")
				default:
					l.bad(kp, "not supported by ServerDock")
				}
			}
		} else {
			s, ok := l.plain(p, c)
			if !ok {
				continue
			}
			var err error
			if port, err = shortPort(s); err != nil {
				l.bad(p, "%v", err)
				continue
			}
		}
		if policy.ValidateContainerPort(port.Target) != nil {
			l.bad(p, "the container port must be a number from 1 to 65535")
			continue
		}
		out = append(out, port)
	}
	return out
}

const maxPorts = 32

func (l *loader) published(path, s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		l.bad(path, "a published port must be one number from 1 to 65535")
		return 0
	}
	return n
}

// hostIP reads a host address; every address is "".
func (l *loader) hostIP(path, s string) string {
	a, err := netip.ParseAddr(strings.Trim(s, "[]"))
	if err != nil || a.Zone() != "" {
		l.bad(path, "not an IP address")
		return ""
	}
	if a.IsUnspecified() {
		return ""
	}
	return a.String()
}

// shortPort parses "C", "H:C", "IP:H:C", "IP::C" and their "/tcp" and "/udp" forms. A range
// or another protocol is refused.
func shortPort(s string) (Port, error) {
	p := Port{Protocol: "tcp"}
	s, proto, has := strings.Cut(s, "/")
	if has {
		if proto != "tcp" && proto != "udp" {
			return p, fmt.Errorf("only TCP and UDP ports are supported")
		}
		p.Protocol = proto
	}
	i := strings.LastIndexByte(s, ':')
	target, rest := s[i+1:], s[:max(i, 0)]
	published, ip := rest, ""
	if j := strings.LastIndexByte(rest, ':'); j >= 0 {
		ip, published = rest[:j], rest[j+1:]
	}
	if strings.Contains(target, "-") || strings.Contains(published, "-") {
		return p, fmt.Errorf("port ranges are not supported")
	}
	var err error
	if p.Target, err = strconv.Atoi(target); err != nil {
		return p, fmt.Errorf("not a port number")
	}
	if published != "" {
		if p.Published, err = strconv.Atoi(published); err != nil || p.Published < 1 || p.Published > 65535 {
			return p, fmt.Errorf("not a port number")
		}
	}
	if ip != "" {
		a, err := netip.ParseAddr(strings.Trim(ip, "[]"))
		if err != nil || a.Zone() != "" {
			return p, fmt.Errorf("not an IP address before the port")
		}
		if !a.IsUnspecified() {
			p.HostIP = a.String()
		}
	}
	return p, nil
}

// mounts reads a service's volumes: volumes of the stack, each used by one service; one
// without a name gets one. A bind mount, the Docker socket and tmpfs are refused.
func (l *loader) mounts(path, svc string, n *yaml.Node) []Volume {
	n = l.deref(n)
	if n.Kind != yaml.SequenceNode {
		l.bad(path, "must be a list")
		return nil
	}
	var out []Volume
	targets := map[string]bool{}
	for i, c := range n.Content {
		p := fmt.Sprintf("%s[%d]", path, i)
		c = l.deref(c)
		var typ, source, target string
		ro := false
		if c.Kind == yaml.MappingNode {
			typ = "volume"
			ps, ok := l.pairs(p, c)
			if !ok {
				continue
			}
			for _, kv := range ps {
				switch kv[0].Value {
				case "type":
					if typ, _ = l.plain(p+".type", kv[1]); typ == "volume" {
						l.note(p+".type", "a named volume is what a mount is without it")
					}
				case "source":
					source, _ = l.plain(p+".source", kv[1])
				case "target":
					target, _ = l.plain(p+".target", kv[1])
				case "read_only":
					ro = l.boolean(p+".read_only", kv[1])
				case "bind":
					l.bad(p+".bind", "bind mounts are not allowed in a stack: a host path or the Docker socket can take over the host")
				default:
					l.bad(p+"."+kv[0].Value, "not supported by ServerDock")
				}
			}
		} else {
			s, ok := l.plain(p, c)
			if !ok {
				continue
			}
			parts := strings.Split(s, ":")
			switch len(parts) {
			case 1:
				target = parts[0]
			case 2, 3:
				source, target = parts[0], parts[1]
				if len(parts) == 3 {
					ro = l.mountOptions(p, parts[2])
				}
			default:
				l.bad(p, "not a volume mount")
				continue
			}
			typ = "volume"
			if strings.HasPrefix(source, "/") || strings.HasPrefix(source, ".") || strings.HasPrefix(source, "~") {
				typ = "bind"
			}
		}
		switch {
		case typ == "bind" && strings.Contains(source, "docker.sock"):
			l.bad(p, "the Docker socket cannot be mounted: it gives full control of the host")
			continue
		case typ == "bind" && (source == "" || strings.HasPrefix(source, "/") || strings.HasPrefix(source, "~")):
			l.bad(p, "bind mounts are not allowed in a stack: a host path can take over the host (use a named volume)")
			continue
		case typ == "bind": // a folder of the project: see below
		case typ != "volume":
			l.bad(p, "%s mounts are not supported: use a named volume", clip(typ, 20))
			continue
		case typ == "volume" && source != "" && l.volumes[source] == "":
			l.bad(p, "the volume %s is not declared under the top-level volumes", clip(source, 40))
			continue
		}
		// Cleaned first, then judged: "/data/" is "/data", and "/x/../proc" is still /proc.
		if clean := pathpkg.Clean(target); strings.HasPrefix(target, "/") && clean != target {
			l.note(p, "read as %s", clip(clean, 80))
			target = clean
		}
		if err := policy.ValidateMountTarget(target); err != nil {
			l.bad(p, "the target: %v", err)
			continue
		}
		if targets[target] { // one of the two would be dropped without a word
			l.bad(p, "%s is mounted twice", clip(target, 80))
			continue
		}
		targets[target] = true
		if typ == "bind" {
			if v, ok := l.anonymous(p, svc, target); ok {
				folder := pathpkg.Clean(source)
				l.note(p, "a folder of the project (%s): nothing is read from it. An app with nothing at %s yet gets a new, empty volume, after you say that the folder holds only data", clip(folder, 80), clip(target, 80))
				out = append(out, Volume{Name: v, Target: target, ReadOnly: ro, Folder: folder, Path: p})
			}
			continue
		}
		if source == "" {
			if v, ok := l.anonymous(p, svc, target); ok {
				l.note(p, "a volume without a name: it is called %s here, and is kept between applies", v)
				out = append(out, Volume{Name: v, Target: target, ReadOnly: ro})
			}
			continue
		}
		if other, ok := l.volUser[source]; ok && other != svc {
			l.bad(p, "the volume %s is already used by %s: a volume belongs to one service in ServerDock", source, other)
			continue
		}
		if slices.ContainsFunc(out, func(v Volume) bool { return v.Name == l.volumes[source] }) {
			l.bad(p, "the volume %s is mounted at two places: in ServerDock a volume is at one place of an app", source)
			continue
		}
		l.volUser[source] = svc
		out = append(out, Volume{Name: l.volumes[source], Target: target, ReadOnly: ro})
	}
	return out
}

// mountOptions reads the third part of a short mount, "ro,z".
func (l *loader) mountOptions(path, s string) (ro bool) {
	access := 0
	for _, o := range strings.Split(s, ",") {
		switch o {
		case "ro", "rw":
			ro = o == "ro"
			access++
		case "z", "Z":
			l.note(path, "%s is not applied: ServerDock mounts without an SELinux relabel", o)
		default:
			l.bad(path, "the mount option %s is not supported", clip(o, 20))
		}
	}
	if access > 1 {
		l.bad(path, "a mount is ro or rw, once")
	}
	return ro
}

// anonymousName is the name of a volume the file does not name: the service and the path,
// so it is the same at every apply. A long one ends in a hash of both instead.
func anonymousName(svc, target string) string {
	s := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, strings.ToLower(svc+target))
	if len(s) <= maxVolumeName {
		return s
	}
	sum := sha256.Sum256([]byte(svc + "\x00" + target))
	return s[:maxVolumeName-9] + "-" + hex.EncodeToString(sum[:4])
}

const maxVolumeName = 30 // policy.ValidateVolumeName

func (l *loader) anonymous(path, svc, target string) (string, bool) {
	name := anonymousName(svc, target)
	if err := policy.ValidateVolumeName(name); err != nil {
		l.bad(path, "the volume has no name, and none can be made from the service's: %v", err)
		return "", false
	}
	for _, taken := range l.volumes {
		if taken == name {
			l.bad(path, "the volume has no name, and %s, its name here, is a volume of the file: name it", name)
			return "", false
		}
	}
	if l.anon[name] {
		l.bad(path, "two volumes without a name would both be called %s: name them", name)
		return "", false
	}
	l.anon[name] = true
	return name, true
}

func (l *loader) dependsOn(path string, n *yaml.Node) []string {
	n = l.deref(n)
	if n.Kind == yaml.MappingNode {
		ps, ok := l.pairs(path, n)
		if !ok {
			return nil
		}
		var out []string
		for _, p := range ps {
			out = append(out, p[0].Value)
			vps, ok := l.pairs(path+"."+p[0].Value, p[1])
			if !ok {
				continue
			}
			for _, q := range vps {
				qp := path + "." + p[0].Value + "." + q[0].Value
				s, _ := l.plain(qp, q[1])
				switch {
				case q[0].Value == "condition" && (s == "service_started" || s == "service_healthy"):
					l.note(qp, "a service is deployed after %s's deploy passed its health check", clip(p[0].Value, 40))
				case q[0].Value == "condition" && s == "service_completed_successfully":
					l.bad(qp, "a service that runs once and ends is not supported: use the command before a deploy")
				case q[0].Value == "condition":
					l.bad(qp, "only service_started and service_healthy are supported")
				case q[0].Value == "required" || q[0].Value == "restart":
					l.note(qp, "no effect: only the order of the deploys is followed")
				default:
					l.bad(qp, "not supported by ServerDock")
				}
			}
		}
		return out
	}
	list, _ := l.strList(path, n)
	return list
}

func (l *loader) serviceNetworks(path, svc string, n *yaml.Node) {
	n = l.deref(n)
	var names []string
	if n.Kind == yaml.MappingNode {
		ps, _ := l.pairs(path, n)
		for _, p := range ps {
			names = append(names, p[0].Value)
			if v := l.deref(p[1]); !(v.Kind == yaml.ScalarNode && v.Tag == "!!null" || v.Kind == yaml.MappingNode && len(v.Content) == 0) {
				l.bad(path+"."+p[0].Value, "network settings (aliases, addresses) are not supported")
			}
		}
	} else {
		names, _ = l.strList(path, n)
	}
	l.joined[svc] = names
	if slices.Contains(names, "default") {
		l.note(path, "every stack has one private network of its own")
	}
}

func (l *loader) labels(path string, n *yaml.Node) {
	n = l.deref(n)
	var keys []string
	if n.Kind == yaml.MappingNode {
		ps, _ := l.pairs(path, n)
		for _, p := range ps {
			keys = append(keys, p[0].Value)
		}
	} else if list, ok := l.strList(path, n); ok {
		for _, s := range list {
			k, _, _ := strings.Cut(s, "=")
			keys = append(keys, k)
		}
	}
	for _, k := range keys {
		if strings.HasPrefix(strings.ToLower(k), "serverdock.") {
			l.bad(path, "serverdock.* labels are reserved: ServerDock sets them itself")
			return
		}
	}
	if len(keys) > 0 {
		l.note(path, "no effect: ServerDock puts only its own labels on containers")
	}
}

func (l *loader) deploy(path string, n *yaml.Node, svc *Service) {
	ps, ok := l.pairs(path, n)
	if !ok {
		return
	}
	for _, p := range ps {
		pp := path + "." + p[0].Value
		switch p[0].Value {
		case "replicas":
			if s, ok := l.plain(pp, p[1]); ok {
				n, err := strconv.Atoi(s)
				if err != nil || n < 1 || n > deploy.MaxReplicas {
					l.bad(pp, "copies must be 1 to %d", deploy.MaxReplicas)
					continue
				}
				if n == 1 {
					l.note(pp, "one copy is what a service has without it")
				} else {
					svc.Replicas = n
				}
			}
		case "resources":
			rps, ok := l.pairs(pp, p[1])
			if !ok {
				continue
			}
			for _, r := range rps {
				rp := pp + "." + r[0].Value
				if r[0].Value != "limits" {
					l.bad(rp, "only limits are supported")
					continue
				}
				lps, ok := l.pairs(rp, r[1])
				if !ok {
					continue
				}
				for _, lim := range lps {
					s, ok := l.plain(rp+"."+lim[0].Value, lim[1])
					if !ok {
						continue
					}
					switch lim[0].Value {
					case "memory":
						svc.MemoryMB = l.memory(rp+".memory", s)
					case "cpus":
						svc.CPUsMilli = l.cpus(rp+".cpus", s)
					default:
						l.bad(rp+"."+lim[0].Value, "not supported by ServerDock")
					}
				}
			}
		default:
			l.bad(pp, "not supported by ServerDock")
		}
	}
}

// byteSize parses a Compose byte value ("512m", "1g", "268435456").
func byteSize(s string) (float64, bool) {
	t := strings.ToLower(strings.TrimSpace(s))
	mult := float64(1)
	for _, u := range []struct {
		suf string
		m   float64
	}{{"kb", 1 << 10}, {"mb", 1 << 20}, {"gb", 1 << 30}, {"k", 1 << 10}, {"m", 1 << 20}, {"g", 1 << 30}, {"b", 1}} {
		if strings.HasSuffix(t, u.suf) {
			t, mult = strings.TrimSuffix(t, u.suf), u.m
			break
		}
	}
	f, err := strconv.ParseFloat(t, 64)
	return f * mult, err == nil && f > 0 && !math.IsInf(f, 0)
}

// memory parses a byte value into whole MiB.
func (l *loader) memory(path, s string) int {
	b, ok := byteSize(s)
	if !ok {
		l.bad(path, "not a memory size")
		return 0
	}
	if math.Mod(b, 1<<20) != 0 {
		l.bad(path, "the memory limit must be a whole number of MiB")
		return 0
	}
	mb := int(b / (1 << 20))
	if err := policy.ValidateMemoryMB(mb); err != nil {
		l.bad(path, "%v", err)
		return 0
	}
	return mb
}

func (l *loader) cpus(path, s string) int {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || f <= 0 || f > 1024 {
		l.bad(path, "not a number of CPUs")
		return 0
	}
	milli := int(math.Round(f * 1000))
	if err := policy.ValidateCPUsMilli(milli); err != nil {
		l.bad(path, "%v", err)
		return 0
	}
	return milli
}

// grace parses a Compose duration ("10s", "1m30s") into whole seconds.
func (l *loader) grace(path, s string) int {
	d, err := parseDuration(s)
	if err != nil || d < 0 {
		l.bad(path, "not a duration")
		return -1
	}
	if err := policy.ValidateStopGraceS(d); err != nil {
		l.bad(path, "%v", err)
		return -1
	}
	return d
}

func parseDuration(s string) (int, error) {
	total, num := 0, ""
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			num += string(r)
		case r == 'h' || r == 'm' || r == 's':
			n, err := strconv.Atoi(num)
			if err != nil {
				return 0, err
			}
			mult := map[rune]int{'h': 3600, 'm': 60, 's': 1}[r]
			total += n * mult
			num = ""
		default:
			return 0, fmt.Errorf("bad unit")
		}
	}
	if num != "" {
		return 0, fmt.Errorf("no unit")
	}
	return total, nil
}

func (l *loader) boolean(path string, n *yaml.Node) bool {
	s, ok := l.plain(path, n)
	if ok && s != "true" && s != "false" {
		l.bad(path, "must be true or false")
	}
	return s == "true"
}

func (l *loader) shm(path, s string) int {
	b, ok := byteSize(s)
	if !ok || math.Mod(b, 1<<20) != 0 {
		l.bad(path, "not a size in whole MiB")
		return 0
	}
	mb := int(min(b/(1<<20), 1<<30))
	if err := policy.ValidateShmMB(mb); err != nil {
		l.bad(path, "%v", err)
		return 0
	}
	return mb
}

func (l *loader) logging(path string, n *yaml.Node) {
	if _, ok := l.pairs(path, n); ok {
		l.note(path, "no effect: ServerDock reads and limits the logs itself")
	}
}

// healthcheck reads Docker's own health check, which the deploy then waits for. nil: the
// file turns a check off or gives none, and ServerDock waits for none of the image's.
func (l *loader) healthcheck(path string, n *yaml.Node) *policy.HealthCheck {
	ps, ok := l.pairs(path, n)
	if !ok {
		return nil
	}
	const unused = "no effect: a deploy waits for a health check only when the file gives one"
	var h policy.HealthCheck
	off, hasTest, disabled := false, false, ""
	for _, p := range ps {
		kp, v := path+"."+p[0].Value, p[1]
		switch p[0].Value {
		case "disable":
			if l.boolean(kp, v) {
				off, disabled = true, kp
			} else {
				l.note(kp, "false is what a check is without it")
			}
		case "test":
			hasTest = true
			if d := l.deref(v); d.Kind == yaml.SequenceNode {
				argv := l.command(kp, v, "health check")
				switch {
				case len(argv) == 1 && argv[0] == "NONE":
					off = true
					l.note(kp, unused)
				case len(argv) >= 2 && argv[0] == "CMD":
					h.Command = argv[1:]
				case len(argv) == 2 && argv[0] == "CMD-SHELL":
					h.Shell = argv[1]
				case argv != nil:
					l.bad(kp, "a list starts with CMD, CMD-SHELL or NONE")
				}
			} else if s, sec, ok := l.scalar(kp, v); ok {
				if sec {
					l.bad(kp, "a secret variable cannot be written into the health check: put it in environment and use the list form with $$(NAME)")
				}
				h.Shell = s
			}
		case "interval":
			if s, ok := l.seconds(kp, v); ok {
				if s < policy.MinHealthIntervalS {
					l.note(kp, "raised to %ds: a check runs no more often", policy.MinHealthIntervalS)
					s = policy.MinHealthIntervalS
				}
				h.IntervalS = s
			}
		case "timeout":
			if s, ok := l.seconds(kp, v); ok {
				h.TimeoutS = max(s, 1)
			}
		case "start_period":
			if s, ok := l.seconds(kp, v); ok {
				h.StartPeriodS = s
			}
		case "retries":
			if s, ok := l.plain(kp, v); ok {
				n, err := strconv.Atoi(s)
				if err != nil || n < 0 {
					l.bad(kp, "not a number")
				}
				h.Retries = n
			}
		case "start_interval":
			l.note(kp, "no effect: the check runs at its interval from the start")
		default:
			l.bad(kp, "not supported by ServerDock")
		}
	}
	switch {
	case disabled != "" && hasTest:
		l.note(disabled, "the check is turned off: a deploy does not wait for it")
	case disabled != "":
		l.note(disabled, unused)
	}
	if off {
		return nil
	}
	if !hasTest {
		if disabled == "" {
			l.note(path, "not used: without a test the image's own check stays as it is, and a deploy does not wait for it")
		}
		return nil
	}
	if h.Shell == "" && len(h.Command) == 0 {
		return nil // a problem is already listed
	}
	if err := h.Validate(); err != nil {
		l.bad(path, "%v", err)
		return nil
	}
	// A deploy waits at least for one whole check (the first one runs after an interval) and
	// no longer than 600 s. A check that does not fit is left out, said here and not by a
	// deploy that can never pass.
	if need := h.GateS(); need > policy.MaxHealthTimeoutS {
		l.note(path, "not set, and the deploy does not wait for it: its interval and timeout need %ds, and a deploy waits at most %ds", need, policy.MaxHealthTimeoutS)
		return nil
	}
	if strings.Contains(h.Shell, "$(") {
		l.note(path+".test", "a shell would run $(NAME) as a command: to use a variable, write the list form [CMD, ...]")
	}
	return &h
}

// seconds reads a Compose duration, rounded up to whole seconds.
func (l *loader) seconds(path string, n *yaml.Node) (int, bool) {
	s, ok := l.plain(path, n)
	if !ok {
		return 0, false
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 || d > 24*time.Hour {
		l.bad(path, "not a duration")
		return 0, false
	}
	return int((d + time.Second - 1) / time.Second), true
}
