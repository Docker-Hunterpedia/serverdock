package compose

import (
	"fmt"
	"math"
	"net/netip"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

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
	"build":               "building images needs a git source, which arrives with M5: use an image",
	"env_file":            "", // judged by fileRefs
	"extends":             "", // judged by fileRefs
	"configs":             "configs are not supported: pass values as variables",
	"secrets":             "secrets are not supported: pass secret values as secret variables",
	"labels":              "", // judged by labels()
}

func (l *loader) service(name string, n *yaml.Node) (Service, bool) {
	base := "services." + name
	svc := Service{Name: name, StopGraceS: -1}
	if err := policy.ValidateName(name); err != nil {
		l.bad(base, "the service name: %v", err)
	}
	ps, ok := l.pairs(base, n)
	if !ok {
		return svc, false
	}
	before := len(l.problems)
	var ports, expose []int
	for _, p := range ps {
		key, path := p[0].Value, base+"."+p[0].Value
		v := p[1]
		switch key {
		case "image":
			if s, ok := l.plain(path, v); ok {
				if _, err := policy.ParseRef(s); err != nil {
					l.bad(path, "%v", err)
				}
				svc.Image = s
			}
		case "command":
			svc.Command = l.command(path, v)
		case "environment":
			svc.Env = l.environment(path, v)
		case "ports":
			ports = l.ports(path, v, &svc.PublicPort)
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
			if s, ok := l.plain(path, v); ok && s != "unless-stopped" && s != "always" {
				l.bad(path, "ServerDock restarts every service unless it is stopped: use unless-stopped or always")
			}
		case "networks":
			l.serviceNetworks(path, v)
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
		case "env_file", "extends":
			l.fileRefs(path, v, key)
		default:
			if reason, ok := denied[key]; ok && reason != "" {
				l.bad(path, "%s", reason)
			} else {
				l.bad(path, "not supported by ServerDock")
			}
		}
	}
	if svc.Image == "" {
		l.bad(base+".image", "every service needs an image (building one needs a git source, which arrives with M5)")
	}
	switch {
	case len(ports) > 1 || len(expose) > 1 || (len(ports) == 1 && len(expose) == 1 && ports[0] != expose[0]):
		l.bad(base+".ports", "a service has at most one container port in ServerDock")
	case len(ports) == 1:
		svc.ContainerPort = ports[0]
	case len(expose) == 1:
		svc.ContainerPort = expose[0]
	}
	if len(svc.Env) > policy.MaxEnvVars {
		l.bad(base+".environment", "at most %d variables", policy.MaxEnvVars)
	}
	if len(svc.Command) > 0 {
		if err := policy.ValidateCommand(svc.Command); err != nil {
			l.bad(base+".command", "%v", err)
		} else if refs, _ := policy.CommandRefs(svc.Command); len(refs) > 0 {
			have := map[string]bool{}
			for _, e := range svc.Env {
				have[e.Name] = true
			}
			for _, r := range refs {
				if !have[r] {
					l.bad(base+".command", "the command uses $(%s), which is not in the service's environment", r)
				}
			}
		}
	}
	return svc, len(l.problems) == before
}

// command reads a list (argv) or a string, which is split on spaces with no shell
// quoting rules: a string with a quote is refused so nothing is split differently from
// what the author meant.
func (l *loader) command(path string, n *yaml.Node) []string {
	n = l.deref(n)
	var out []string
	switch n.Kind {
	case yaml.ScalarNode:
		s, _, ok := l.scalar(path, n)
		if !ok {
			return nil
		}
		if strings.ContainsAny(s, `"'\`) {
			l.bad(path, "a command written as one string cannot use quotes: write it as a list of arguments")
			return nil
		}
		out = strings.Fields(s)
	case yaml.SequenceNode:
		for i, c := range n.Content {
			s, _, ok := l.scalar(fmt.Sprintf("%s[%d]", path, i), c)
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
	if l.usesSecret(n) {
		l.bad(path, "a secret variable cannot be written into the command: put it in environment and write $$(NAME) in the command")
		return nil
	}
	return out
}

// usesSecret reports whether interpolating any scalar under n uses a secret variable.
func (l *loader) usesSecret(n *yaml.Node) bool {
	n = l.deref(n)
	if l.nodes > maxNodes { // a list that holds itself has no end
		return false
	}
	switch n.Kind {
	case yaml.ScalarNode:
		_, sec, err := l.ip.expand(n.Value)
		return err == nil && sec
	case yaml.SequenceNode:
		for _, c := range n.Content {
			if l.usesSecret(c) {
				return true
			}
		}
	}
	return false
}

func (l *loader) environment(path string, n *yaml.Node) []EnvVar {
	n = l.deref(n)
	var out []EnvVar
	add := func(p, name, value string, secret, has bool) {
		if err := policy.ValidateEnvName(name); err != nil {
			l.bad(p, "%v", err)
			return
		}
		if !has {
			// "NAME" alone takes the value from the variables of the request (Compose takes
			// it from the shell; ServerDock never reads its own environment).
			v, ok := l.ip.vars[name]
			if !ok {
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
			v, sec, ok := l.scalar(path+"."+p[0].Value, p[1])
			if !ok {
				continue
			}
			isNull := l.deref(p[1]).Tag == "!!null"
			add(path+"."+p[0].Value, p[0].Value, v, sec, !isNull)
		}
	case yaml.SequenceNode:
		for i, c := range n.Content {
			p := fmt.Sprintf("%s[%d]", path, i)
			s, sec, ok := l.scalar(p, c)
			if !ok {
				continue
			}
			name, value, has := strings.Cut(s, "=")
			add(p, name, value, sec, has)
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

// ports reads the ports list. Only TCP, one container port, an optional published
// port, and never a host IP (the proxy is the only entry point; plan 0002 deny list).
func (l *loader) ports(path string, n *yaml.Node, public *int) []int {
	n = l.deref(n)
	if n.Kind != yaml.SequenceNode {
		l.bad(path, "must be a list")
		return nil
	}
	var out []int
	for i, c := range n.Content {
		p := fmt.Sprintf("%s[%d]", path, i)
		c = l.deref(c)
		var target, published int
		if c.Kind == yaml.MappingNode {
			ps, ok := l.pairs(p, c)
			if !ok {
				continue
			}
			for _, kv := range ps {
				s, ok := l.plain(p+"."+kv[0].Value, kv[1])
				if !ok {
					continue
				}
				switch kv[0].Value {
				case "target":
					target, _ = strconv.Atoi(s)
				case "published":
					published, _ = strconv.Atoi(s)
					if published == 0 {
						l.bad(p+".published", "a published port must be one number")
					}
				case "host_ip":
					l.bad(p+".host_ip", "a port cannot be bound to a host address: ServerDock's proxy serves published ports")
				case "protocol":
					if s != "tcp" {
						l.bad(p+".protocol", "only TCP ports are supported")
					}
				case "mode", "name", "app_protocol":
					if kv[0].Value == "mode" && s != "ingress" && s != "host" {
						l.bad(p+".mode", "not supported")
					}
				default:
					l.bad(p+"."+kv[0].Value, "not supported by ServerDock")
				}
			}
		} else {
			s, ok := l.plain(p, c)
			if !ok {
				continue
			}
			var err error
			target, published, err = shortPort(s)
			if err != nil {
				l.bad(p, "%v", err)
				continue
			}
		}
		if policy.ValidateContainerPort(target) != nil {
			l.bad(p, "the container port must be a number from 1 to 65535")
			continue
		}
		out = append(out, target)
		if published != 0 {
			if *public != 0 {
				l.bad(p, "a service has at most one published port")
			}
			*public = published
		}
	}
	return out
}

// shortPort parses "C", "H:C" and their "/tcp" forms. A host IP, a range or another
// protocol is refused.
func shortPort(s string) (target, published int, err error) {
	s, proto, _ := strings.Cut(s, "/")
	if proto != "" && proto != "tcp" {
		return 0, 0, fmt.Errorf("only TCP ports are supported")
	}
	if strings.Contains(s, "-") {
		return 0, 0, fmt.Errorf("port ranges are not supported")
	}
	parts := strings.Split(s, ":")
	switch len(parts) {
	case 1:
		t, err := strconv.Atoi(parts[0])
		return t, 0, portErr(err)
	case 2:
		h, err := strconv.Atoi(parts[0])
		if err != nil {
			return 0, 0, fmt.Errorf("a port cannot be bound to a host address: ServerDock's proxy serves published ports")
		}
		t, err := strconv.Atoi(parts[1])
		return t, h, portErr(err)
	default:
		if _, aerr := netip.ParseAddr(strings.Trim(strings.Join(parts[:len(parts)-2], ":"), "[]")); aerr == nil || len(parts) > 2 {
			return 0, 0, fmt.Errorf("a port cannot be bound to a host address: ServerDock's proxy serves published ports")
		}
		return 0, 0, fmt.Errorf("not a port")
	}
}

func portErr(err error) error {
	if err != nil {
		return fmt.Errorf("not a port number")
	}
	return nil
}

// mounts reads a service's volumes: only named volumes of the stack, each used by one
// service. A bind mount, the Docker socket, tmpfs and anonymous volumes are refused.
func (l *loader) mounts(path, svc string, n *yaml.Node) []Volume {
	n = l.deref(n)
	if n.Kind != yaml.SequenceNode {
		l.bad(path, "must be a list")
		return nil
	}
	var out []Volume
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
					typ, _ = l.plain(p+".type", kv[1])
				case "source":
					source, _ = l.plain(p+".source", kv[1])
				case "target":
					target, _ = l.plain(p+".target", kv[1])
				case "read_only":
					s, _ := l.plain(p+".read_only", kv[1])
					ro = s == "true"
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
					switch parts[2] {
					case "ro":
						ro = true
					case "rw":
					default:
						l.bad(p, "the mount option %s is not supported", clip(parts[2], 20))
					}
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
		case typ == "bind":
			l.bad(p, "bind mounts are not allowed in a stack: a host path can take over the host (use a named volume)")
			continue
		case typ != "volume":
			l.bad(p, "%s mounts are not supported: use a named volume", clip(typ, 20))
			continue
		case source == "":
			l.bad(p, "anonymous volumes are not supported: name the volume and declare it under the top-level volumes")
			continue
		case !l.volumes[source]:
			l.bad(p, "the volume %s is not declared under the top-level volumes", clip(source, 40))
			continue
		}
		if err := policy.ValidateMountTarget(target); err != nil {
			l.bad(p, "the target: %v", err)
			continue
		}
		if other, ok := l.volUser[source]; ok && other != svc {
			l.bad(p, "the volume %s is already used by %s: a volume belongs to one service in ServerDock", source, other)
			continue
		}
		l.volUser[source] = svc
		out = append(out, Volume{Name: source, Target: target, ReadOnly: ro})
	}
	return out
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
			// condition, restart and required only change waiting rules; ServerDock deploys
			// in order and does not wait for health, so a condition other than
			// service_started would be a promise it does not keep.
			if vps, ok := l.pairs(path+"."+p[0].Value, p[1]); ok {
				for _, q := range vps {
					s, _ := l.plain(path+"."+p[0].Value+"."+q[0].Value, q[1])
					if q[0].Value == "condition" && s != "service_started" {
						l.bad(path+"."+p[0].Value+".condition", "only service_started is supported: services are deployed in order")
					} else if q[0].Value != "condition" && q[0].Value != "required" && q[0].Value != "restart" {
						l.bad(path+"."+p[0].Value+"."+q[0].Value, "not supported by ServerDock")
					}
				}
			}
		}
		return out
	}
	list, _ := l.strList(path, n)
	return list
}

func (l *loader) serviceNetworks(path string, n *yaml.Node) {
	n = l.deref(n)
	var names []string
	if n.Kind == yaml.MappingNode {
		ps, _ := l.pairs(path, n)
		for _, p := range ps {
			names = append(names, p[0].Value)
			if v := l.deref(p[1]); !(v.Kind == yaml.ScalarNode && v.Tag == "!!null") {
				l.bad(path+"."+p[0].Value, "network settings (aliases, addresses) are not supported")
			}
		}
	} else {
		names, _ = l.strList(path, n)
	}
	for _, name := range names {
		if name != "default" {
			l.bad(path, "only the default network is supported: the stack's services share one private network")
		}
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
	l.bad(path, "labels are not supported by ServerDock")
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
			if s, _ := l.plain(pp, p[1]); s != "1" {
				l.bad(pp, "one replica per service in Phase 1")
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

// memory parses a Compose byte value ("512m", "1g", "268435456") into whole MiB.
func (l *loader) memory(path, s string) int {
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
	if err != nil || f <= 0 || math.IsInf(f, 0) {
		l.bad(path, "not a memory size")
		return 0
	}
	b := f * mult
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
