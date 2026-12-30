package movein

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"net"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The rules of the old proxy (D5): its labels, the *.yml files of its dynamic folder and its
// static file. For each host name only the paths and the kinds of the locks come out: no
// value, user name, hash or middleware name. What cannot be read or understood makes the
// result incomplete, never open: the keys that are understood are listed, and every other
// one counts as unknown. Traefik is taken to read keys without regard to case.

// Bounds on the old proxy's files.
const (
	MaxProxyFiles = 200
	MaxProxyBytes = 2 << 20
)

const (
	maxRoutes  = 2000
	maxPathLen = 200
	chainDepth = 8
	maxRefs    = 64 // middleware references followed for one router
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
	api         bool // it leads to the proxy's own API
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
	options     map[string]bool // TLS options that are defined
	entryPoints map[string]entryPoint
	complete    bool
	api         Fact
}

// ReadRules reads the settings.
func ReadRules(p Proxy) Rules {
	r := &proxyRead{middlewares: map[string]middleware{}, clientAuth: map[string]bool{}, options: map[string]bool{"default": true}, entryPoints: map[string]entryPoint{}, complete: !p.Unread}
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
	var out Rules
	for _, rt := range r.routers {
		hosts := r.hosts(rt, maxRoutes+1-len(out.Hosts))
		// A route to the API without a lock opens it too.
		if rt.api && slices.ContainsFunc(hosts, func(h Host) bool { return len(h.Locks) == 0 && !h.OtherLock }) {
			r.api = Yes
		}
		out.Hosts = append(out.Hosts, hosts...)
		if len(out.Hosts) > maxRoutes {
			out.Hosts, r.complete = out.Hosts[:maxRoutes], false
			break
		}
	}
	out.Complete, out.APIOpen = r.complete, r.api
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
					Options      string         `yaml:"options"`
					CertResolver any            `yaml:"certresolver"`
					Domains      any            `yaml:"domains"`
					Rest         map[string]any `yaml:",inline"`
				} `yaml:"tls"`
				Redirections         any            `yaml:"redirections"`
				EncodeQuerySemicolon any            `yaml:"encodequerysemicolons"`
				SanitizePath         any            `yaml:"sanitizepath"`
				Rest                 map[string]any `yaml:",inline"`
			} `yaml:"http"`
		} `yaml:"entrypoints"`
		Providers map[string]yaml.Node `yaml:"providers"`
	}
	if err := decode(b, &s); err != nil {
		return err
	}
	r.api = No
	if s.API != nil && s.API.Insecure {
		r.api = Yes
	}
	for name, e := range s.EntryPoints {
		h := e.HTTP
		if len(h.Rest) > 0 || len(h.TLS.Rest) > 0 {
			r.complete = false
		}
		r.entryPoints[strings.ToLower(name)] = entryPoint{public: publicAddress(e.Address), middlewares: h.Middlewares, tlsOptions: h.TLS.Options}
	}
	// Rules may come from a place that is not read.
	for name, n := range s.Providers {
		var file map[string]any
		switch name {
		case "docker", "swarm", "providersthrottleduration":
		case "file":
			if err := n.Decode(&file); err != nil {
				return err
			}
			for k := range file {
				r.complete = r.complete && (k == "directory" || k == "watch")
			}
		default:
			r.complete = false
		}
	}
	if len(r.entryPoints) == 0 {
		return errors.New("movein: no entry point")
	}
	return nil
}

// decode reads one YAML document with its keys in lower case, so that out's tags match
// them in any spelling. Two keys that differ only in case, and a second document, are
// errors: what Traefik would take is not known.
func decode(b []byte, out any) error {
	d := yaml.NewDecoder(bytes.NewReader(b))
	var doc, more yaml.Node
	if err := d.Decode(&doc); err != nil {
		if err == io.EOF {
			return nil
		}
		return err
	}
	if err := d.Decode(&more); err != io.EOF {
		return errors.New("movein: more than one document")
	}
	if err := foldKeys(&doc); err != nil {
		return err
	}
	return doc.Decode(out)
}

// foldKeys lowers every key. An alias is not followed: what it names is visited where it
// stands.
func foldKeys(n *yaml.Node) error {
	seen := map[string]bool{}
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 {
			if c.Kind != yaml.ScalarNode {
				return errors.New("movein: a key that is no text")
			}
			c.Value = strings.ToLower(c.Value)
			if seen[c.Value] {
				return errors.New("movein: one key twice")
			}
			seen[c.Value] = true
		}
		if err := foldKeys(c); err != nil {
			return err
		}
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
	EntryPoints []string `yaml:"entrypoints"`
	Middlewares []string `yaml:"middlewares"`
	Service     string   `yaml:"service"`
	Priority    any      `yaml:"priority"`
	TLS         *struct {
		Options      string         `yaml:"options"`
		CertResolver any            `yaml:"certresolver"`
		Domains      any            `yaml:"domains"`
		Rest         map[string]any `yaml:",inline"`
	} `yaml:"tls"`
	// Anything else, such as parentRefs, may carry a lock.
	Rest map[string]any `yaml:",inline"`
}

// The settings of a TLS option that are known to ask for nothing from a visitor.
var tlsOptionKeys = map[string]bool{"clientauth": true, "minversion": true, "maxversion": true, "ciphersuites": true,
	"curvepreferences": true, "snistrict": true, "alpnprotocols": true, "preferserverciphersuites": true,
	"disablesessiontickets": true}

func (r *proxyRead) file(b []byte) error {
	// Traefik runs a file through Go templates first: what comes out cannot be told.
	if bytes.Contains(b, []byte("{{")) {
		return errors.New("movein: a template")
	}
	var f struct {
		HTTP struct {
			Routers     map[string]yamlRouter           `yaml:"routers"`
			Middlewares map[string]map[string]yaml.Node `yaml:"middlewares"`
			Services    map[string]struct {
				LoadBalancer struct {
					Servers []struct {
						URL string `yaml:"url"`
					} `yaml:"servers"`
				} `yaml:"loadbalancer"`
			} `yaml:"services"`
			ServersTransports any            `yaml:"serverstransports"`
			Rest              map[string]any `yaml:",inline"`
		} `yaml:"http"`
		TLS struct {
			Options      map[string]map[string]any `yaml:"options"`
			Certificates any                       `yaml:"certificates"`
			Stores       any                       `yaml:"stores"`
			Rest         map[string]any            `yaml:",inline"`
		} `yaml:"tls"`
		// tcp and udp routes are not looked at.
		Rest map[string]any `yaml:",inline"`
	}
	if err := decode(b, &f); err != nil {
		return err
	}
	if len(f.Rest) > 0 || len(f.HTTP.Rest) > 0 || len(f.TLS.Rest) > 0 {
		r.complete = false
	}
	for name, m := range f.HTTP.Middlewares {
		kinds := slices.Collect(maps.Keys(m))
		mw := middleware{kind: LockOther}
		if len(kinds) == 1 {
			mw.kind = lockKind(kinds[0])
			if kinds[0] == "chain" {
				var c struct {
					Middlewares []string       `yaml:"middlewares"`
					Rest        map[string]any `yaml:",inline"`
				}
				n := m[kinds[0]]
				if err := n.Decode(&c); err != nil {
					return err
				}
				if len(c.Rest) == 0 {
					mw = middleware{chain: c.Middlewares}
				}
			}
		}
		r.define(name, mw)
	}
	for name, o := range f.TLS.Options {
		r.option(name)
		for k := range o {
			if k == "clientauth" {
				r.clientAuth[plainName(name)] = true
			}
			r.complete = r.complete && tlsOptionKeys[k]
		}
	}
	for _, rt := range f.HTTP.Routers {
		x := router{rule: rt.Rule, entryPoints: rt.EntryPoints, middlewares: rt.Middlewares, source: SourceFiles}
		if len(rt.Rest) > 0 {
			r.complete = false
		}
		if rt.TLS != nil {
			x.tlsOptions = rt.TLS.Options
			r.complete = r.complete && len(rt.TLS.Rest) == 0
		}
		x.api = strings.EqualFold(rt.Service, "api@internal")
		if s, ok := f.HTTP.Services[strings.ToLower(plainRef(rt.Service))]; ok && len(s.LoadBalancer.Servers) > 0 {
			x.app = urlHost(s.LoadBalancer.Servers[0].URL)
		}
		r.routers = append(r.routers, x)
	}
	return nil
}

// option notes a TLS option that is defined.
func (r *proxyRead) option(name string) { r.options[plainName(name)] = true }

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
	chains := map[string][]string{}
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
			switch key := strings.Join(p[4:], "."); {
			case key == "rule":
				rt.rule = v
			case key == "entrypoints":
				rt.entryPoints = list(v)
			case key == "middlewares":
				rt.middlewares = list(v)
			case key == "tls.options":
				rt.tlsOptions = v
			case key == "service":
				rt.api = strings.EqualFold(v, "api@internal")
			case key == "tls", key == "tls.certresolver", strings.HasPrefix(key, "tls.domains["), key == "priority":
			default:
				r.complete = false
			}
		case p[1] == "http" && p[2] == "middlewares" && len(p) >= 5:
			// Two kinds on one name, a chain among them, are "other".
			m := middleware{kind: lockKind(p[4])}
			if p[4] == "chain" {
				m = middleware{}
				chains[p[3]] = list(v)
				if len(p) != 6 || p[5] != "middlewares" {
					m.kind = LockOther
				}
			}
			if old, ok := mws[p[3]]; ok && old.kind != m.kind {
				m.kind = LockOther
			}
			mws[p[3]] = m
		case p[1] == "http" && (p[2] == "services" || p[2] == "serverstransports"):
		case p[1] == "tls" && p[2] == "options" && len(p) >= 5:
			r.option(p[3])
			if p[4] == "clientauth" {
				r.clientAuth[p[3]] = true
			}
			r.complete = r.complete && tlsOptionKeys[p[4]]
		case p[1] == "tls" && p[2] == "stores":
		default:
			r.complete = false // tcp, udp and whatever else is not looked at
		}
	}
	for name, m := range mws {
		if m.kind == "" {
			m.chain = chains[name]
		}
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

// plainRef takes the provider off a reference ("name@file").
func plainRef(s string) string {
	s, _, _ = strings.Cut(s, "@")
	return s
}

// plainName is a reference as it is compared.
func plainName(s string) string { return strings.ToLower(plainRef(s)) }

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

// hosts are the host rules of one router, at most limit of them.
func (r *proxyRead) hosts(rt router, limit int) []Host {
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
	// Each middleware is followed once. One that leads back to itself is "other", as is
	// what lies beyond the bounds.
	const onPath, done = 1, 2
	visited, refsLeft := map[string]int{}, maxRefs
	var walk func(refs []string, depth int)
	walk = func(refs []string, depth int) {
		for _, ref := range refs {
			if refsLeft == 0 {
				locks[LockOther] = true
				return
			}
			refsLeft--
			name := plainName(ref)
			m, known := r.middlewares[name]
			switch {
			case !known || depth > chainDepth || visited[name] == onPath:
				locks[LockOther] = true
			case visited[name] == done:
			case m.kind == "":
				visited[name] = onPath
				walk(m.chain, depth+1)
				visited[name] = done
			default:
				locks[m.kind] = true
				visited[name] = done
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
		o = plainName(o)
		other = other || r.clientAuth[o] || !r.options[o]
	}

	var out []Host
	if len(paths) == 0 {
		paths = []string{""}
	}
	for _, n := range names {
		for _, p := range paths {
			if len(out) >= limit {
				return out
			}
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
