package movein

import (
	"errors"
	"maps"
	"net"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The rules of the old proxy (D5): its labels, the *.yml files of its dynamic folder and its
// static file. For each host name only the paths and the kinds of the locks come out: no
// value, user name, hash or middleware name. What cannot be read or understood makes the
// result incomplete, never open.

// Bounds on the old proxy's files.
const (
	MaxProxyFiles = 200
	MaxProxyBytes = 2 << 20
)

const (
	maxRoutes  = 2000
	maxPathLen = 200
	chainDepth = 8
)

// LabelSet is the labels of one app, or of one container that is no app.
type LabelSet struct {
	App    string
	Labels map[string]string
}

// Proxy is the old proxy's own settings as they were read. Static is nil and Unread is set
// when something could not be read.
type Proxy struct {
	Static []byte            // the static settings (traefik.yml)
	Files  map[string][]byte // the dynamic folder's *.yml, by name
	Labels []LabelSet
	Unread bool // a file could not be read, or a bound was reached
}

// Rules is what the settings say. A host of the files carries in App the host name of the
// service it leads to; the caller puts the app's id there.
type Rules struct {
	Hosts []Host
	// Complete says that every file and rule was read and understood.
	Complete bool
	// APIOpen says that the static settings leave the API open without a login: yes, no or
	// not known.
	APIOpen Fact
}

type middleware struct {
	kind  string
	chain []string
}

type router struct {
	rule        string
	entryPoints []string
	middlewares []string
	tlsOptions  string
	app         string
	source      string
}

type entryPoint struct {
	public      bool
	middlewares []string
	tlsOptions  string
}

type proxyRead struct {
	routers     []router
	middlewares map[string]middleware
	clientAuth  map[string]bool // TLS options that ask for a client certificate
	entryPoints map[string]entryPoint
	complete    bool
	api         Fact
}

// ReadRules reads the settings.
func ReadRules(p Proxy) Rules {
	r := &proxyRead{middlewares: map[string]middleware{}, clientAuth: map[string]bool{}, entryPoints: map[string]entryPoint{}, complete: !p.Unread}
	if err := r.static(p.Static); err != nil {
		r.complete = false
	}
	total := len(p.Static)
	names := slices.Sorted(maps.Keys(p.Files))
	for i, name := range names {
		total += len(p.Files[name])
		if i >= MaxProxyFiles || total > MaxProxyBytes {
			r.complete = false
			break
		}
		if err := r.file(p.Files[name]); err != nil {
			r.complete = false
		}
	}
	for _, set := range p.Labels {
		r.labels(set)
	}
	out := Rules{APIOpen: r.api}
	for _, rt := range r.routers {
		out.Hosts = append(out.Hosts, r.hosts(rt)...)
		if len(out.Hosts) > maxRoutes {
			out.Hosts, r.complete = out.Hosts[:maxRoutes], false
			break
		}
	}
	out.Complete = r.complete
	return out
}

func (r *proxyRead) static(b []byte) error {
	if b == nil {
		return errors.New("movein: no static settings")
	}
	if len(b) > MaxProxyBytes {
		return errors.New("movein: too large")
	}
	var s struct {
		API *struct {
			Insecure bool `yaml:"insecure"`
		} `yaml:"api"`
		EntryPoints map[string]struct {
			Address string `yaml:"address"`
			HTTP    struct {
				Middlewares []string `yaml:"middlewares"`
				TLS         struct {
					Options string `yaml:"options"`
				} `yaml:"tls"`
			} `yaml:"http"`
		} `yaml:"entryPoints"`
	}
	if err := yaml.Unmarshal(b, &s); err != nil {
		return err
	}
	r.api = No
	if s.API != nil && s.API.Insecure {
		r.api = Yes
	}
	for name, e := range s.EntryPoints {
		r.entryPoints[strings.ToLower(name)] = entryPoint{public: publicAddress(e.Address), middlewares: e.HTTP.Middlewares, tlsOptions: e.HTTP.TLS.Options}
	}
	if len(r.entryPoints) == 0 {
		return errors.New("movein: no entry point")
	}
	return nil
}

// publicAddress says that an entry point listens on 80 or 443 of every address.
func publicAddress(a string) bool {
	a, _, _ = strings.Cut(a, "/")
	host, port, err := net.SplitHostPort(a)
	if err != nil || port != "80" && port != "443" {
		return false
	}
	ip := net.ParseIP(host)
	return host == "" || ip != nil && ip.IsUnspecified()
}

type yamlRouter struct {
	Rule        string   `yaml:"rule"`
	EntryPoints []string `yaml:"entryPoints"`
	Middlewares []string `yaml:"middlewares"`
	Service     string   `yaml:"service"`
	TLS         *struct {
		Options string `yaml:"options"`
	} `yaml:"tls"`
}

func (r *proxyRead) file(b []byte) error {
	var f struct {
		HTTP struct {
			Routers     map[string]yamlRouter           `yaml:"routers"`
			Middlewares map[string]map[string]yaml.Node `yaml:"middlewares"`
			Services    map[string]struct {
				LoadBalancer struct {
					Servers []struct {
						URL string `yaml:"url"`
					} `yaml:"servers"`
				} `yaml:"loadBalancer"`
			} `yaml:"services"`
		} `yaml:"http"`
		TLS struct {
			Options map[string]struct {
				ClientAuth *yaml.Node `yaml:"clientAuth"`
			} `yaml:"options"`
		} `yaml:"tls"`
	}
	if err := yaml.Unmarshal(b, &f); err != nil {
		return err
	}
	for name, m := range f.HTTP.Middlewares {
		kinds := slices.Collect(maps.Keys(m))
		mw := middleware{kind: LockOther}
		if len(kinds) == 1 {
			mw.kind = lockKind(kinds[0])
			if strings.EqualFold(kinds[0], "chain") {
				var c struct {
					Middlewares []string `yaml:"middlewares"`
				}
				n := m[kinds[0]]
				if err := n.Decode(&c); err != nil {
					return err
				}
				mw = middleware{chain: c.Middlewares}
			}
		}
		r.define(name, mw)
	}
	for name, o := range f.TLS.Options {
		if o.ClientAuth != nil {
			r.clientAuth[plainName(name)] = true
		}
	}
	for _, rt := range f.HTTP.Routers {
		x := router{rule: rt.Rule, entryPoints: rt.EntryPoints, middlewares: rt.Middlewares, source: SourceFiles}
		if rt.TLS != nil {
			x.tlsOptions = rt.TLS.Options
		}
		if s, ok := f.HTTP.Services[plainName(rt.Service)]; ok && len(s.LoadBalancer.Servers) > 0 {
			x.app = urlHost(s.LoadBalancer.Servers[0].URL)
		}
		r.routers = append(r.routers, x)
	}
	return nil
}

// define keeps a middleware. A name defined twice with another meaning is "other".
func (r *proxyRead) define(name string, m middleware) {
	name = plainName(name)
	if old, ok := r.middlewares[name]; ok && (old.kind != m.kind || !slices.Equal(old.chain, m.chain)) {
		// Both count: a chain of both, so neither lock is lost.
		m = middleware{kind: LockOther}
	}
	r.middlewares[name] = m
}

func lockKind(t string) string {
	switch strings.ToLower(t) {
	case "basicauth", "digestauth":
		return LockBasicAuth
	case "forwardauth":
		return LockForwardAuth
	case "ipallowlist", "ipwhitelist":
		return LockIPAllowList
	case "redirectscheme":
		return LockRedirect
	case "stripprefix", "stripprefixregex":
		return LockStripPrefix
	}
	return LockOther
}

func (r *proxyRead) labels(set LabelSet) {
	routers := map[string]*router{}
	chains := map[string]bool{}
	mws := map[string]middleware{}
	// Traefik reads the keys without regard to case.
	for _, k := range slices.Sorted(maps.Keys(set.Labels)) {
		v := set.Labels[k]
		p := strings.Split(strings.ToLower(k), ".")
		if len(p) < 4 || p[0] != "traefik" {
			continue
		}
		switch {
		case p[1] == "http" && p[2] == "routers" && len(p) >= 5:
			rt := routers[p[3]]
			if rt == nil {
				rt = &router{app: set.App, source: SourceLabels}
				routers[p[3]] = rt
			}
			switch strings.Join(p[4:], ".") {
			case "rule":
				rt.rule = v
			case "entrypoints":
				rt.entryPoints = list(v)
			case "middlewares":
				rt.middlewares = list(v)
			case "tls.options":
				rt.tlsOptions = v
			}
		case p[1] == "http" && p[2] == "middlewares" && len(p) >= 5:
			if p[4] == "chain" {
				chains[p[3]] = true
				mws[p[3]] = middleware{chain: list(v)}
			} else if !chains[p[3]] {
				kind := lockKind(p[4])
				if old, ok := mws[p[3]]; ok && old.kind != kind {
					kind = LockOther
				}
				mws[p[3]] = middleware{kind: kind}
			}
		case p[1] == "tls" && p[2] == "options" && len(p) >= 5 && p[4] == "clientauth":
			r.clientAuth[p[3]] = true
		case p[1] == "tcp" || p[1] == "udp":
			r.complete = false // routes that are not looked at
		}
	}
	for name, m := range mws {
		r.define(name, m)
	}
	for _, name := range slices.Sorted(maps.Keys(routers)) {
		if rt := routers[name]; rt.rule != "" {
			r.routers = append(r.routers, *rt)
		} else {
			r.complete = false // a router by Traefik's default rule: its host is not known
		}
	}
}

func list(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// plainName takes the provider off a reference ("name@file").
func plainName(s string) string {
	s, _, _ = strings.Cut(s, "@")
	return strings.ToLower(s)
}

func urlHost(u string) string {
	_, rest, ok := strings.Cut(u, "://")
	if !ok {
		return ""
	}
	rest, _, _ = strings.Cut(rest, "/")
	if h, _, err := net.SplitHostPort(rest); err == nil {
		rest = h
	}
	if !hostLike(rest) {
		return ""
	}
	return rest
}

// hostLike is a plain name; a Swarm service's name may hold an underscore.
func hostLike(s string) bool { return PlainHost(strings.ReplaceAll(s, "_", "-")) }

// hosts are the host rules of one router.
func (r *proxyRead) hosts(rt router) []Host {
	names, paths, other, ok := parseRule(rt.rule)
	if !ok || len(names) == 0 {
		// A rule that names no host, or one that cannot be parsed: a lock may stand on a
		// name that cannot be told.
		r.complete = false
	}
	if !ok {
		other = true
	}
	locks := map[string]bool{}
	var walk func(refs []string, depth int)
	walk = func(refs []string, depth int) {
		for _, ref := range refs {
			m, known := r.middlewares[plainName(ref)]
			switch {
			case !known || depth > chainDepth:
				locks[LockOther] = true
			case m.kind == "":
				walk(m.chain, depth+1)
			default:
				locks[m.kind] = true
			}
		}
	}
	walk(rt.middlewares, 0)

	options := []string{"default"}
	if rt.tlsOptions != "" {
		options = append(options, rt.tlsOptions)
	}
	// A router without entry points stands on all of them.
	eps := rt.entryPoints
	if len(eps) == 0 {
		eps = slices.Collect(maps.Keys(r.entryPoints))
	}
	public := false
	for _, name := range eps {
		e, known := r.entryPoints[strings.ToLower(name)]
		if !known {
			continue
		}
		if e.public {
			public = true
			walk(e.middlewares, 0)
			if e.tlsOptions != "" {
				options = append(options, e.tlsOptions)
			}
		}
	}
	other = other || !public
	for _, o := range options {
		other = other || r.clientAuth[plainName(o)]
	}

	var out []Host
	if len(paths) == 0 {
		paths = []string{""}
	}
	for _, n := range names {
		for _, p := range paths {
			out = append(out, Host{Name: n, Path: p, App: rt.app, Source: rt.source, Locks: slices.Sorted(maps.Keys(locks)), OtherLock: other})
		}
	}
	return out
}

// parseRule reads a router's rule: the host names and paths it names, and whether it holds
// any other matcher or a negation. ok is false when it is not understood.
func parseRule(s string) (hosts, paths []string, other, ok bool) {
	i := 0
	space := func() {
		for i < len(s) && strings.IndexByte(" \t\r\n", s[i]) >= 0 {
			i++
		}
	}
	var expr func(depth int) bool
	term := func(depth int) bool {
		space()
		for i < len(s) && s[i] == '!' {
			other = true
			i++
			space()
		}
		if i < len(s) && s[i] == '(' {
			i++
			if !expr(depth + 1) {
				return false
			}
			space()
			if i >= len(s) || s[i] != ')' {
				return false
			}
			i++
			return true
		}
		start := i
		for i < len(s) && (s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z') {
			i++
		}
		matcher := s[start:i]
		space()
		if matcher == "" || i >= len(s) || s[i] != '(' {
			return false
		}
		i++
		var args []string
		for {
			space()
			if i >= len(s) || s[i] != '`' && s[i] != '"' {
				return false
			}
			end := strings.IndexByte(s[i+1:], s[i])
			if end < 0 {
				return false
			}
			args = append(args, s[i+1:i+1+end])
			i += end + 2
			space()
			if i < len(s) && s[i] == ',' {
				i++
				continue
			}
			break
		}
		if i >= len(s) || s[i] != ')' {
			return false
		}
		i++
		switch matcher {
		case "Host":
			for _, a := range args {
				a = strings.ToLower(a)
				if !PlainHost(a) {
					return false
				}
				if !slices.Contains(hosts, a) {
					hosts = append(hosts, a)
				}
			}
		case "Path", "PathPrefix":
			for _, a := range args {
				if len(a) > maxPathLen || strings.ContainsFunc(a, func(c rune) bool { return c < 0x21 || c > 0x7e }) {
					return false
				}
				if !slices.Contains(paths, a) {
					paths = append(paths, a)
				}
			}
		default:
			other = true
		}
		return true
	}
	expr = func(depth int) bool {
		if depth > chainDepth {
			return false
		}
		for {
			if !term(depth) {
				return false
			}
			space()
			if !strings.HasPrefix(s[i:], "&&") && !strings.HasPrefix(s[i:], "||") {
				return true
			}
			i += 2
		}
	}
	if len(s) > 4096 || !expr(0) {
		return hosts, paths, other, false
	}
	space()
	return hosts, paths, other, i == len(s)
}
