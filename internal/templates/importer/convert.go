package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"
	"go.yaml.in/yaml/v3"

	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/templates"
)

// document is template.toml in our format.
type document struct {
	Name         string               `toml:"name"`
	Version      string               `toml:"version"`
	Summary      string               `toml:"summary"`
	Description  string               `toml:"description,omitempty"`
	Category     string               `toml:"category"`
	Homepage     string               `toml:"homepage,omitempty"`
	Source       string               `toml:"source,omitempty"`
	Docs         []string             `toml:"docs,omitempty"`
	Web          templates.Web        `toml:"web"`
	Needs        needs                `toml:"needs"`
	FirstAccount account              `toml:"first_account"`
	Database     []templates.Database `toml:"database,omitempty"`
	Variable     []variable           `toml:"variable,omitempty"`
}

type needs struct {
	HTTPS bool `toml:"https"`
}

type account struct {
	Kind string `toml:"kind"`
	Note string `toml:"note"`
}

type variable struct {
	Name     string `toml:"name"`
	Generate int    `toml:"generate,omitempty"`
	Shape    string `toml:"shape,omitempty"`
	From     string `toml:"from,omitempty"`
}

type converted struct {
	id            string
	doc           document
	compose, toml []byte
	rewritten     int // fixed passwords of the file that are generated here
}

func (c *converted) encode() ([]byte, error) {
	var b bytes.Buffer
	err := toml.NewEncoder(&b).Encode(c.doc)
	return b.Bytes(), err
}

// hostVar holds the name of the app's domain.
const hostVar = "APP_DOMAIN"

// source is the collection's template.toml.
type source struct {
	Variables map[string]any `toml:"variables"`
	Config    struct {
		Domains []struct {
			Service string `toml:"serviceName"`
			Port    any    `toml:"port"`
			Host    string `toml:"host"`
			Path    string `toml:"path"`
		} `toml:"domains"`
		Env    any `toml:"env"`
		Mounts []struct {
			Path    string `toml:"filePath"`
			Content string `toml:"content"`
		} `toml:"mounts"`
	} `toml:"config"`
}

// values resolves the placeholders of one template. What it returns is written as a Compose
// file writes it: ${NAME} for a variable of ours, $$ for a dollar.
type values struct {
	variables map[string]any
	env       map[string]string // KEY to the text as upstream wrote it
	done      map[string]string
	busy      map[string]bool
	made      []variable
}

var envKey = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`) })

// environment reads config.env: a list of "KEY=value", a table, or a list of tables.
func environment(in any) (map[string]string, error) {
	out := map[string]string{}
	var add func(any) error
	add = func(in any) error {
		switch v := in.(type) {
		case nil:
		case map[string]any:
			for k, x := range v {
				switch x.(type) {
				case string, bool, int64, float64:
					out[k] = fmt.Sprint(x)
				default:
					return skip("an env value that is not text", "%s", k)
				}
			}
		case []map[string]any:
			for _, x := range v {
				if err := add(x); err != nil {
					return err
				}
			}
		case []any:
			for _, x := range v {
				if err := add(x); err != nil {
					return err
				}
			}
		case string:
			line := strings.TrimSpace(v)
			if line == "" || strings.HasPrefix(line, "#") {
				return nil
			}
			k, val, ok := strings.Cut(line, "=")
			if !ok || !envKey().MatchString(strings.TrimSpace(k)) {
				return skip("an env line that is not KEY=value", "%.40s", line)
			}
			val = strings.TrimSpace(val)
			if len(val) >= 2 && (val[0] == '"' && val[len(val)-1] == '"' || val[0] == '\'' && val[len(val)-1] == '\'') {
				val = val[1 : len(val)-1]
			}
			out[strings.TrimSpace(k)] = val
		default:
			return skip("an env value that is not text", "%T", in)
		}
		return nil
	}
	return out, add(in)
}

// closing is the index of the brace that ends the one opened before s.
func closing(s string) int {
	for i, depth := 0, 1; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return -1
}

var interpolation = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)(:?[-?+])?`) })

// expand replaces every placeholder of text. name is what a value made here is called;
// inFile is true for the text of the Compose file, where only the env values are known.
func (v *values) expand(text, name string, inFile bool) (string, error) {
	var out strings.Builder
	for {
		i := strings.IndexByte(text, '$')
		if i < 0 {
			out.WriteString(text)
			return out.String(), nil
		}
		out.WriteString(text[:i])
		text = text[i+1:]
		var expr string
		switch {
		case strings.HasPrefix(text, "$"):
			out.WriteString("$$")
			text = text[1:]
			continue
		case strings.HasPrefix(text, "{"):
			end := closing(text[1:])
			if end < 0 {
				return "", skip("a placeholder that is not closed", "%s", name)
			}
			expr, text = text[1:1+end], text[end+2:]
		default:
			m := envKey().FindString(leading(text))
			if m == "" {
				out.WriteString("$$")
				continue
			}
			if !inFile {
				return "", skip("a $NAME in an env value", "%s", m)
			}
			expr, text = m, text[len(m):]
		}
		var got string
		var err error
		if inFile {
			got, err = v.inFile(expr)
		} else {
			got, err = v.inValue(expr, name)
		}
		if err != nil {
			return "", err
		}
		out.WriteString(got)
	}
}

func leading(s string) string {
	i := 0
	for i < len(s) && (s[i] == '_' || s[i] >= '0' && s[i] <= '9' || s[i]|32 >= 'a' && s[i]|32 <= 'z') {
		i++
	}
	return s[:i]
}

// inFile is ${…} of the Compose file: the .env file is config.env, as upstream deploys it.
func (v *values) inFile(expr string) (string, error) {
	m := interpolation().FindStringSubmatch(expr)
	if m == nil {
		return "", skip("an interpolation that is not understood", "${%s}", expr)
	}
	key, op, word := m[1], m[2], expr[len(m[0]):]
	if op == "" && word != "" {
		return "", skip("an interpolation that is not understood", "${%s}", expr)
	}
	val, set := "", false
	if _, ok := v.env[key]; ok {
		var err error
		if val, err = v.envValue(key); err != nil {
			return "", err
		}
		set = true
	}
	has := set && (val != "" || !strings.HasPrefix(op, ":"))
	switch strings.TrimPrefix(op, ":") {
	case "-":
		if !has {
			return v.expand(word, key, true)
		}
	case "?":
		if !has {
			return "", skip("the file needs a value that nothing sets", "%s", key)
		}
	case "+":
		if has {
			return v.expand(word, key, true)
		}
		return "", nil
	}
	return val, nil
}

func (v *values) envValue(key string) (string, error) {
	return v.once("env:"+key, func() (string, error) { return v.expand(v.env[key], key, false) })
}

func (v *values) once(key string, f func() (string, error)) (string, error) {
	if got, ok := v.done[key]; ok {
		return got, nil
	}
	if v.busy[key] {
		return "", skip("values that refer to each other", "%s", key)
	}
	v.busy[key] = true
	got, err := f()
	v.busy[key] = false
	if err == nil {
		v.done[key] = got
	}
	return got, err
}

// secret makes a variable of ours, named after what holds it.
func (v *values) secret(name, shape string, n int) (string, error) {
	if n < 1 || n > 256 {
		return "", skip("a generated value of an unusual length", "%s", name)
	}
	base := strings.Trim(regexp.MustCompile(`[^A-Z0-9]+`).ReplaceAllString(strings.ToUpper(name), "_"), "_")
	if base == "" || base[0] <= '9' || base == hostVar {
		base = "SECRET_" + base
	}
	unique := base
	for i := 2; slices.ContainsFunc(v.made, func(x variable) bool { return x.Name == unique }); i++ {
		unique = base + "_" + strconv.Itoa(i)
	}
	v.made = append(v.made, variable{Name: unique, Generate: n, Shape: shape})
	return "${" + unique + "}", nil
}

// inValue is ${…} of template.toml, read as Dokploy's processValue reads it
// (packages/server/src/templates/processors.ts).
func (v *values) inValue(expr, name string) (string, error) {
	kind, arg, has := strings.Cut(expr, ":")
	length := func(def int) int {
		if !has {
			return def
		}
		n, err := strconv.Atoi(arg)
		if err != nil {
			return -1
		}
		return n
	}
	switch kind {
	case "domain":
		if !has {
			return "${" + hostVar + "}", nil
		}
	case "base64":
		if n := length(32); n > 0 {
			return v.secret(name, "base64", n)
		}
	case "password":
		if n := length(16); n > 0 {
			return v.secret(name, "password", n)
		}
	case "hash":
		if n := length(8); n > 0 {
			return v.secret(name, "hex", n)
		}
	case "uuid":
		if !has {
			return v.secret(name, "uuid", 16)
		}
	case "jwt":
		if !has {
			return v.secret(name, "jwt", 32)
		}
		// jwt:N is N random bytes as hex; a jwt over a secret and a payload of the
		// template is not something our format says.
		if n := length(0); n > 0 && n <= 64 {
			return v.secret(name, "", n)
		}
	case "username":
		if !has {
			return "admin", nil
		}
	case "email":
		if !has {
			return "admin@example.com", nil
		}
	}
	// A name of the template, then of its env; or ${NAME:-word} of the .env file.
	key := expr
	if m := interpolation().FindStringSubmatch(expr); m != nil && m[2] != "" {
		key = m[1]
	}
	if raw, ok := v.variables[key]; ok {
		return v.once("var:"+key, func() (string, error) {
			switch x := raw.(type) {
			case string:
				return v.expand(x, key, false)
			case bool, int64, float64:
				return fmt.Sprint(x), nil
			}
			return "", skip("a variable that is not text", "%s", key)
		})
	}
	if _, ok := v.env[key]; ok && key != name {
		return v.envValue(key)
	}
	if m := interpolation().FindStringSubmatch(expr); m != nil && strings.HasSuffix(m[2], "-") {
		return v.expand(expr[len(m[0]):], name, false)
	}
	return "", skip("a helper or name that cannot be translated", "${%s}", kind)
}

func convert(dir, id string, m meta) (*converted, error) {
	if strings.Contains(id, "dokploy") || strings.Contains(strings.ToLower(m.Name), "dokploy") {
		return nil, skip("it is about Dokploy itself", "%s", id)
	}
	rawToml, err := os.ReadFile(filepath.Join(dir, "template.toml"))
	if err != nil {
		return nil, skip("no template.toml", "%s", err)
	}
	var src source
	if _, err := toml.Decode(string(rawToml), &src); err != nil {
		return nil, skip("template.toml cannot be read", "%s", err)
	}
	for _, x := range src.Config.Mounts {
		if x.Path != "" || x.Content != "" {
			return nil, skip("it needs configuration files", "%s", x.Path)
		}
	}
	file, err := os.ReadFile(filepath.Join(dir, "docker-compose.yml"))
	if err != nil {
		return nil, skip("no docker-compose.yml", "%s", err)
	}
	var tree yaml.Node
	if err := yaml.Unmarshal(file, &tree); err != nil || len(tree.Content) != 1 || tree.Content[0].Kind != yaml.MappingNode {
		return nil, skip("docker-compose.yml cannot be read", "%s", id)
	}
	root := tree.Content[0]

	env, err := environment(src.Config.Env)
	if err != nil {
		return nil, err
	}
	v := &values{variables: src.Variables, env: env, done: map[string]string{}, busy: map[string]bool{}}

	// One service and one port are behind the app's one domain.
	if len(src.Config.Domains) == 0 {
		return nil, skip("no web address", "%s", id)
	}
	first := src.Config.Domains[0]
	port, _ := strconv.Atoi(fmt.Sprint(first.Port))
	hostOf := func(host string) (string, error) {
		if host == "" {
			return "${" + hostVar + "}", nil
		}
		return v.expand(host, "domain", false)
	}
	host, err := hostOf(first.Host)
	if err != nil {
		return nil, err
	}
	for _, d := range src.Config.Domains {
		p, _ := strconv.Atoi(fmt.Sprint(d.Port))
		h, err := hostOf(d.Host)
		if err != nil {
			return nil, err
		}
		if d.Service != first.Service || p != port || h != host || d.Path != "" && d.Path != "/" {
			return nil, skip("it needs more than one address or a path of one", "%s", id)
		}
	}
	if host != "${"+hostVar+"}" || port < 1 || port > 65535 {
		return nil, skip("its address is not simply a domain and a port", "%s", host)
	}
	// Upstream gives every ${domain} of a variable its own random name; only one of them
	// has an address. A second one that the app is told about cannot be routed.
	var domainVars []string
	for name, raw := range src.Variables {
		if s, ok := raw.(string); ok && s == "${domain}" && first.Host != "${"+name+"}" {
			domainVars = append(domainVars, name)
		}
	}
	all := string(rawToml) + string(file)
	used := 0
	for _, name := range domainVars {
		if strings.Contains(all, "${"+name+"}") {
			used++
		}
	}
	if used > 1 || used == 1 && first.Host != "${domain}" && first.Host != "" {
		return nil, skip("it needs more than one address or a path of one", "a second domain")
	}

	services := mapGet(root, "services")
	if services == nil || services.Kind != yaml.MappingNode || mapGet(services, first.Service) == nil {
		return nil, skip("the web service is not in the file", "%s", first.Service)
	}
	renameServices(root, services, v, &first.Service)
	var unpublished []string
	var lost []string
	for i := 0; i+1 < len(services.Content); i += 2 {
		name, s := services.Content[i].Value, resolve(services.Content[i+1])
		if s.Kind != yaml.MappingNode {
			continue
		}
		if err := envFiles(s, v); err != nil {
			return nil, err
		}
		passthrough(s, v)
		if ports := mapGet(s, "ports"); ports != nil {
			for _, p := range resolve(ports).Content {
				if t := target(resolve(p)); t != "" && (name != first.Service || t != strconv.Itoa(port)) && !slices.Contains(unpublished, t) {
					unpublished = append(unpublished, t)
				}
			}
			mapDelete(s, "ports")
		}
		dropDokployNetwork(s)
		dropClockMounts(s)
		if dropHostGateway(s) && len(lost) == 0 {
			lost = append(lost, "It cannot reach programs that run on the server itself.")
		}
		// The reader takes at most 20 tries of a health check.
		if retries := mapGet(mapGet(s, "healthcheck"), "retries"); retries != nil {
			if n, err := strconv.Atoi(retries.Value); err == nil && n > 20 {
				retries.Value = "20"
			}
		}
		if name == first.Service {
			mapDelete(s, "expose") // it says nothing, and would be read as the web port
		}
	}
	dropDokployNetwork(root)

	// Every ${…} of the file, from the env the collection would have written.
	if err := v.walk(&tree, map[*yaml.Node]bool{}); err != nil {
		return nil, err
	}
	local := port
	if local < 1024 {
		local += 8000
	}
	if err := namedVolumes(root, services); err != nil {
		return nil, err
	}
	web := resolve(mapGet(services, first.Service))
	mapSet(web, "ports", &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{quoted(fmt.Sprintf("127.0.0.1:%d:%d", local, port))}})

	c := &converted{id: id}
	if c.rewritten, err = v.fixedSecrets(services); err != nil {
		return nil, err
	}
	v.healthSecrets(services)
	waitForDatabases(services)
	databasesOf := findDatabases(services)
	if err := v.readable(&tree, services, databasesOf); err != nil {
		return nil, err
	}

	var out bytes.Buffer
	out.WriteString("# From github.com/Dokploy/templates (MIT, see NOTICE), changed by ServerDock's importer.\n# Not tested by ServerDock. Works with `docker compose up` too, with its variables set.\n")
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&tree); err != nil {
		return nil, err
	}
	c.compose = out.Bytes()

	name := oneLine(m.Name)
	summary, description := words(name, m.Description, m.Tags)
	note := "ServerDock has not checked this app: who can sign in first, and whether it starts with a default password, is not known. " +
		"A site login stays in front of it until you say the account is yours. Open the app, make your account or change any default password, " +
		"then press \"The account is claimed\"; only then remove the site login. An app that signs in with the same request header as the site login cannot be used behind it."
	if len(unpublished) > 0 {
		slices.Sort(unpublished)
		note += "\nOnly the web page gets an address. Not published: port " + strings.Join(unpublished, ", ") + "."
	}
	for _, l := range lost {
		note += "\n" + l
	}
	c.doc = document{
		Name: name, Summary: summary, Description: description, Category: category(m.Tags),
		Homepage: link(m.Links.Website), Source: link(m.Links.GitHub),
		Web:          templates.Web{Service: first.Service, Port: port},
		FirstAccount: account{Kind: templates.AccountSetup, Note: note},
		Database:     databasesOf,
	}
	if d := link(m.Links.Docs); d != "" {
		c.doc.Docs = []string{d}
	}
	if c.doc.Name == "" || c.doc.Summary == "" {
		return nil, skip("it has no name or description", "%s", id)
	}
	for _, x := range v.made {
		if bytes.Contains(c.compose, []byte("${"+x.Name+"}")) {
			c.doc.Variable = append(c.doc.Variable, x)
		}
	}
	if bytes.Contains(c.compose, []byte("${"+hostVar+"}")) {
		c.doc.Needs.HTTPS = true
		c.doc.Variable = append(c.doc.Variable, variable{Name: hostVar, From: "host"})
	}
	return c, nil
}

// walk expands the placeholders of every text of the file, and says https where the file
// says http to the app's own domain: a domain of ServerDock has a certificate.
func (v *values) walk(n *yaml.Node, seen map[*yaml.Node]bool) error {
	if n.Kind == yaml.AliasNode || seen[n] {
		return nil // the anchor itself is visited
	}
	seen[n] = true
	if n.Kind == yaml.ScalarNode {
		if !strings.Contains(n.Value, "$") {
			return nil
		}
		got, err := v.expand(n.Value, "compose", true)
		if err != nil {
			return err
		}
		at := "${" + hostVar + "}"
		got = strings.NewReplacer("http://"+at, "https://"+at, "ws://"+at, "wss://"+at).Replace(got)
		n.Value, n.Tag = got, "!!str"
		if n.Style != yaml.LiteralStyle && n.Style != yaml.FoldedStyle {
			n.Style = yaml.DoubleQuotedStyle
		}
		return nil
	}
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 {
			continue // Compose does not interpolate keys
		}
		if err := v.walk(c, seen); err != nil {
			return err
		}
	}
	return nil
}

func resolve(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

func mapGet(n *yaml.Node, key string) *yaml.Node {
	n = resolve(n)
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return resolve(n.Content[i+1])
		}
	}
	return nil
}

func mapDelete(n *yaml.Node, key string) {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			n.Content = slices.Delete(n.Content, i, i+2)
			return
		}
	}
}

func mapSet(n *yaml.Node, key string, value *yaml.Node) {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			n.Content[i+1] = value
			return
		}
	}
	n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, value)
}

func quoted(s string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s, Style: yaml.DoubleQuotedStyle}
}

// target is the container port of one entry of ports, or "".
func target(n *yaml.Node) string {
	if n.Kind == yaml.MappingNode {
		if t := mapGet(n, "target"); t != nil {
			return t.Value
		}
		return ""
	}
	s, _, _ := strings.Cut(n.Value, "/")
	s = s[strings.LastIndexByte(s, ':')+1:]
	if _, err := strconv.Atoi(s); err != nil {
		return ""
	}
	return s
}

// envPairs is a service's environment as a mapping, made one if it is a list.
func envPairs(service *yaml.Node, make_ bool) *yaml.Node {
	env := mapGet(service, "environment")
	if env != nil && env.Kind == yaml.MappingNode {
		return env
	}
	if env == nil && !make_ {
		return nil
	}
	out := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if env != nil && env.Kind == yaml.SequenceNode {
		for _, item := range env.Content {
			item = resolve(item)
			k, val, ok := strings.Cut(item.Value, "=")
			node := quoted(val)
			if !ok {
				node = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}
			}
			mapSet(out, k, node)
		}
	}
	mapSet(service, "environment", out)
	return out
}

// envFiles puts the values of `env_file: .env` into the environment: that file is
// config.env, and there is no file of the sort here.
func envFiles(service *yaml.Node, v *values) error {
	files := mapGet(service, "env_file")
	if files == nil {
		return nil
	}
	list := []*yaml.Node{files}
	if files.Kind == yaml.SequenceNode {
		list = files.Content
	}
	for _, f := range list {
		f = resolve(f)
		name := f.Value
		if f.Kind == yaml.MappingNode {
			if p := mapGet(f, "path"); p != nil {
				name = p.Value
			}
		}
		if strings.TrimPrefix(name, "./") != ".env" {
			return skip("it needs a file of its own", "%s", name)
		}
	}
	env := envPairs(service, true)
	keys := make([]string, 0, len(v.env))
	for k := range v.env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if mapGet(env, k) == nil {
			mapSet(env, k, quoted("${"+k+"}"))
		}
	}
	mapDelete(service, "env_file")
	return nil
}

// passthrough gives a variable named without a value the one of the env, or leaves it out.
func passthrough(service *yaml.Node, v *values) {
	env := mapGet(service, "environment")
	if env == nil || env.Kind != yaml.SequenceNode && env.Kind != yaml.MappingNode {
		return
	}
	env = envPairs(service, false)
	for i := len(env.Content) - 2; i >= 0; i -= 2 {
		if env.Content[i+1].Tag != "!!null" {
			continue
		}
		key := env.Content[i].Value
		if _, ok := v.env[key]; ok {
			env.Content[i+1] = quoted("${" + key + "}")
		} else {
			env.Content = slices.Delete(env.Content, i, i+2)
		}
	}
}

// dropDokployNetwork removes the shared network of Dokploy from a service or from the file:
// the services of a stack share a network of their own here.
func dropDokployNetwork(n *yaml.Node) {
	nets := mapGet(n, "networks")
	if nets == nil {
		return
	}
	switch nets.Kind {
	case yaml.MappingNode:
		mapDelete(nets, "dokploy-network")
	case yaml.SequenceNode:
		nets.Content = slices.DeleteFunc(nets.Content, func(c *yaml.Node) bool { return resolve(c).Value == "dokploy-network" })
	}
	if len(nets.Content) == 0 {
		mapDelete(n, "networks")
	}
}

var (
	secretKey = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)(PASSWORD|PASSWD|PASSPHRASE|(^|_)PASS($|_)|_PWD$|SECRET|TOKEN|API_?KEY|ACCESS_KEY|PRIVATE_KEY|ENCRYPTION_KEY|APP_KEY|MASTER_KEY|(^|_)SALT($|_)|REQUIREPASS)`)
	})
	passwordKey = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)(PASSWORD|PASSWD|(^|_)PASS($|_)|_PWD$|REQUIREPASS)`)
	})
	// Names that say something about a secret and do not hold one.
	notSecret = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)(_FILE|_PATH|_DIR|_URL|_URI|_ENDPOINT|_ENABLED?|_DISABLED?|_EXPIR[A-Z_]*|_TTL|_LENGTH|_NAME|_ID|_HOURS|_DAYS|_MINUTES|_SECONDS|_TYPE|_ALGORITHM|_LIFETIME|_REQUIRED|_POLICY|_MODE|_ISSUER|_AGE|_SIZE|_PREFIX|_HEADER)$|^(ALLOW|ENABLE|DISABLE|REQUIRE|USE)_`)
	})
	harmless = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)^(|true|false|yes|no|on|off|none|null|[0-9]{1,6}|/.*)$`)
	})
)

// fixedSecrets turns the passwords the file has written down into generated ones, each
// value one variable, wherever a password variable or an address holds it. A file that
// writes down another kind of secret is left out.
func (v *values) fixedSecrets(services *yaml.Node) (int, error) {
	type entry struct {
		key   string
		value *yaml.Node
	}
	var env []entry
	var texts []*yaml.Node // command, entrypoint and health check
	done := map[*yaml.Node]bool{}
	for i := 1; i < len(services.Content); i += 2 {
		s := resolve(services.Content[i])
		if e := envPairs(s, false); e != nil {
			for j := 0; j+1 < len(e.Content); j += 2 {
				k, val := e.Content[j], resolve(e.Content[j+1])
				if k.Value == "<<" {
					return 0, skip("its environment is merged from elsewhere", "<<")
				}
				if !done[val] {
					done[val] = true
					env = append(env, entry{k.Value, val})
				}
			}
		}
		for _, key := range []string{"command", "entrypoint", "healthcheck"} {
			var walk func(*yaml.Node)
			walk = func(n *yaml.Node) {
				n = resolve(n)
				if n == nil {
					return
				}
				if n.Kind == yaml.ScalarNode {
					texts = append(texts, n)
				}
				for _, c := range n.Content {
					walk(c)
				}
			}
			walk(mapGet(s, key))
		}
	}
	made := map[string]string{} // the written password to ${NAME}
	count := 0
	for _, e := range env {
		val := e.value.Value
		if !secretKey().MatchString(e.key) || notSecret().MatchString(e.key) || strings.Contains(val, "${") || e.value.Tag != "!!null" && harmless().MatchString(val) {
			continue
		}
		if e.value.Tag == "!!null" || val == "" {
			continue
		}
		if !passwordKey().MatchString(e.key) {
			return 0, skip("a secret that is written down", "%s", e.key)
		}
		if made[val] == "" {
			ref, err := v.secret(e.key, "password", 32)
			if err != nil {
				return 0, err
			}
			made[val] = ref
		}
	}
	for written, ref := range made {
		for _, e := range env {
			switch {
			case e.value.Value == written && passwordKey().MatchString(e.key):
				e.value.Value, e.value.Tag, e.value.Style = ref, "!!str", yaml.DoubleQuotedStyle
				count++
			case strings.Contains(e.value.Value, ":"+written+"@"):
				e.value.Value = strings.ReplaceAll(e.value.Value, ":"+written+"@", ":"+ref+"@")
				e.value.Style = yaml.DoubleQuotedStyle
				count++
			}
		}
		word := regexp.MustCompile(`(^|[^A-Za-z0-9_])` + regexp.QuoteMeta(written) + `($|[^A-Za-z0-9_])`)
		for _, t := range texts {
			// A name of the same letters is no password; only an option or an address is.
			if word.MatchString(t.Value) && (strings.Contains(t.Value, "-p"+written) || strings.Contains(t.Value, "pass") || strings.Contains(t.Value, ":"+written+"@")) {
				return 0, skip("a password that is written down in a command", "%s", "command")
			}
		}
	}
	// An address with a password in it that no variable above holds.
	address := regexp.MustCompile(`://[^/\s:@$]+:([^/\s@$]+)@`)
	for _, e := range env {
		if address.MatchString(e.value.Value) {
			return 0, skip("a secret that is written down", "%s", e.key)
		}
	}
	for i := 1; i < len(services.Content); i += 2 {
		if cmd := mapGet(services.Content[i], "command"); cmd != nil {
			line := cmd.Value
			for _, c := range cmd.Content {
				line += " " + resolve(c).Value
			}
			if m := regexp.MustCompile(`(?:requirepass|--password)[= ]+([^\s$"']+)`).FindStringSubmatch(line); m != nil {
				return 0, skip("a password that is written down in a command", "%s", "command")
			}
		}
	}
	return count, nil
}

// renameServices writes the hyphen a service name needs here in place of an underscore,
// where the name stands as a host: in depends_on, in the services, after "@" or "//", or
// as the whole value of a variable.
func renameServices(root, services *yaml.Node, v *values, web *string) {
	for i := 0; i+1 < len(services.Content); i += 2 {
		old := services.Content[i].Value
		name := strings.ReplaceAll(old, "_", "-")
		if name == old || mapGet(services, name) != nil {
			continue
		}
		services.Content[i].Value = name
		if *web == old {
			*web = name
		}
		q := regexp.QuoteMeta(old)
		host := regexp.MustCompile(`(^|@|//)` + q + `($|[:/?])`)
		for k, text := range v.env {
			v.env[k] = host.ReplaceAllString(text, "${1}"+name+"${2}")
		}
		var walk func(*yaml.Node)
		walk = func(n *yaml.Node) {
			if n.Kind == yaml.ScalarNode {
				if k, val, ok := strings.Cut(n.Value, "="); ok && host.MatchString(val) {
					n.Value = k + "=" + host.ReplaceAllString(val, "${1}"+name+"${2}")
				} else {
					n.Value = host.ReplaceAllString(n.Value, "${1}"+name+"${2}")
				}
			}
			if n.Kind == yaml.MappingNode {
				for i := 0; i+1 < len(n.Content); i += 2 {
					if n.Content[i].Value == old {
						n.Content[i].Value = name // depends_on in its long form
					}
				}
			}
			for _, c := range n.Content {
				walk(c)
			}
		}
		for j := 1; j < len(services.Content); j += 2 {
			walk(services.Content[j])
		}
	}
}

// dropClockMounts removes the mounts of the host's clock and random device, which a
// container does without; every other host path keeps the template out.
func dropClockMounts(service *yaml.Node) {
	volumes := mapGet(service, "volumes")
	if volumes == nil || volumes.Kind != yaml.SequenceNode {
		return
	}
	volumes.Content = slices.DeleteFunc(volumes.Content, func(n *yaml.Node) bool {
		source, _, _ := strings.Cut(resolve(n).Value, ":")
		return source == "/etc/localtime" || source == "/etc/timezone" || source == "/dev/urandom"
	})
	if len(volumes.Content) == 0 {
		mapDelete(service, "volumes")
	}
}

// dropHostGateway removes the name a container would reach the server by.
func dropHostGateway(service *yaml.Node) bool {
	hosts := mapGet(service, "extra_hosts")
	if hosts == nil {
		return false
	}
	for _, n := range hosts.Content {
		if !strings.Contains(resolve(n).Value, "host-gateway") {
			return false
		}
	}
	mapDelete(service, "extra_hosts")
	return true
}

// namedVolumes turns a mount of a folder beside the file (./data, ../files/data) into a
// named volume: upstream starts it empty, and here there is no folder to start it from. A
// mount that looks like one file is left out: an empty volume is no file.
func namedVolumes(root, services *yaml.Node) error {
	made := map[string]string{}
	for i := 1; i < len(services.Content); i += 2 {
		volumes := mapGet(services.Content[i], "volumes")
		if volumes == nil || volumes.Kind != yaml.SequenceNode {
			continue
		}
		for _, n := range volumes.Content {
			n = resolve(n)
			parts := strings.Split(n.Value, ":")
			if n.Kind != yaml.ScalarNode || len(parts) < 2 || !strings.HasPrefix(parts[0], ".") {
				continue
			}
			if base := parts[1][strings.LastIndexByte(strings.TrimRight(parts[1], "/"), '/')+1:]; strings.Contains(strings.TrimPrefix(base, "."), ".") && !strings.HasSuffix(base, ".d") {
				return skip("it needs configuration files", "%s", parts[0])
			}
			source := strings.TrimRight(parts[0], "/")
			name := made[source]
			if name == "" {
				name = strings.Trim(regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(strings.TrimPrefix(source, "../files")), "-"), "-")
				if name == "" || name[0] <= '9' {
					name = "data" + name
				}
				top := mapGet(root, "volumes")
				if top == nil || top.Kind != yaml.MappingNode {
					top = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
					mapSet(root, "volumes", top)
				}
				for unique, j := name, 2; ; j++ {
					if mapGet(top, unique) == nil && !hasKey(top, unique) {
						name = unique
						break
					}
					unique = name + "-" + strconv.Itoa(j)
				}
				mapSet(top, name, &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"})
				made[source] = name
			}
			parts[0] = name
			n.Value, n.Style = strings.Join(parts, ":"), yaml.DoubleQuotedStyle
		}
	}
	return nil
}

func hasKey(n *yaml.Node, key string) bool {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return true
		}
	}
	return false
}

// healthSecrets has a health check in a shell read a secret from the service's environment:
// the reader takes none written into the check itself.
func (v *values) healthSecrets(services *yaml.Node) {
	for i := 1; i < len(services.Content); i += 2 {
		s := resolve(services.Content[i])
		test := mapGet(mapGet(s, "healthcheck"), "test")
		if test == nil {
			continue
		}
		var script *yaml.Node
		switch {
		case test.Kind == yaml.ScalarNode:
			script = test
		case test.Kind == yaml.SequenceNode && len(test.Content) == 2 && test.Content[0].Value == "CMD-SHELL":
			script = test.Content[1]
		default:
			continue
		}
		env := envPairs(s, false)
		for _, x := range v.made {
			ref := "${" + x.Name + "}"
			if !strings.Contains(script.Value, ref) {
				continue
			}
			holds := ""
			if env != nil {
				for j := 0; j+1 < len(env.Content); j += 2 {
					if resolve(env.Content[j+1]).Value == ref {
						holds = env.Content[j].Value
						break
					}
				}
			}
			if holds == "" {
				holds, env = "SERVERDOCK_VALUE_"+x.Name, envPairs(s, true)
				mapSet(env, holds, quoted(ref))
			}
			// Inside single quotes the shell would not read it: the reader then refuses
			// nothing, but the check would fail, so such a check is left as it is.
			if !strings.Contains(script.Value, "'") {
				script.Value = strings.ReplaceAll(script.Value, ref, "$$"+holds)
			}
		}
	}
}

// readable gives every variable a place where it is the whole value of a variable of a
// service: an update of the project reads it back from there.
func (v *values) readable(tree, services *yaml.Node, databasesOf []templates.Database) error {
	var text bytes.Buffer
	if err := yaml.NewEncoder(&text).Encode(tree); err != nil {
		return err
	}
	names := []string{hostVar}
	for _, x := range v.made {
		names = append(names, x.Name)
	}
	isDatabase := func(name string) bool {
		return slices.ContainsFunc(databasesOf, func(d templates.Database) bool { return d.Service == name })
	}
	for _, name := range names {
		ref := "${" + name + "}"
		if !bytes.Contains(text.Bytes(), []byte(ref)) {
			continue
		}
		var users []string
		whole := false
		for i := 0; i+1 < len(services.Content); i += 2 {
			s := resolve(services.Content[i+1])
			var b bytes.Buffer
			if err := yaml.NewEncoder(&b).Encode(s); err != nil {
				return err
			}
			if strings.Contains(b.String(), ref) {
				users = append(users, services.Content[i].Value)
			}
			if e := envPairs(s, false); e != nil {
				for j := 1; j < len(e.Content); j += 2 {
					whole = whole || resolve(e.Content[j]).Value == ref
				}
			}
		}
		if whole {
			continue
		}
		if len(users) == 0 {
			// Only outside the services: it goes to the first service that is no database.
			for i := 0; i+1 < len(services.Content); i += 2 {
				users = append(users, services.Content[i].Value)
			}
		}
		at := users[0]
		for _, u := range users {
			if !isDatabase(u) {
				at = u
				break
			}
		}
		mapSet(envPairs(resolve(mapGet(services, at)), true), "SERVERDOCK_VALUE_"+name, quoted(ref))
	}
	return nil
}

// offered is whether ServerDock keeps a database of this major version.
func offered(engine, major string) bool {
	return slices.ContainsFunc(databases.Versions(engine), func(v databases.EngineVersion) bool { return v.Version == major })
}

// findDatabases names the services databases.register would take: an official image of a
// version ServerDock offers, one volume at its data folder, and plain names.
func findDatabases(services *yaml.Node) []templates.Database {
	var out []templates.Database
	plainName := regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	for i := 0; i+1 < len(services.Content); i += 2 {
		name, s := services.Content[i].Value, resolve(services.Content[i+1])
		image := mapGet(s, "image")
		if image == nil || mapGet(s, "command") != nil || mapGet(s, "entrypoint") != nil || mapGet(s, "user") != nil || mapGet(s, "working_dir") != nil {
			continue
		}
		var engine, dir, prefix string
		var allowed []string
		switch {
		case strings.HasPrefix(image.Value, "postgres:"):
			engine, dir, prefix = "postgres", "/var/lib/postgresql/data", "POSTGRES_"
			allowed = []string{"POSTGRES_DB", "POSTGRES_USER", "POSTGRES_PASSWORD"}
		case strings.HasPrefix(image.Value, "mysql:"):
			engine, dir, prefix = "mysql", "/var/lib/mysql", "MYSQL_"
			allowed = []string{"MYSQL_DATABASE", "MYSQL_USER", "MYSQL_PASSWORD", "MYSQL_ROOT_PASSWORD"}
		default:
			continue
		}
		major, ok := databases.ImageVersion(engine, image.Value)
		if !ok || !offered(engine, major) {
			continue
		}
		// From 18 on the official image keeps its data one folder up.
		if engine == "postgres" && major == "18" {
			dir = "/var/lib/postgresql"
		}
		volumes := mapGet(s, "volumes")
		if volumes == nil || len(volumes.Content) != 1 {
			continue
		}
		if parts := strings.Split(resolve(volumes.Content[0]).Value, ":"); len(parts) != 2 || parts[1] != dir {
			continue
		}
		env := envPairs(s, false)
		if env == nil {
			continue
		}
		have := map[string]string{}
		good := true
		for j := 0; j+1 < len(env.Content); j += 2 {
			k, val := env.Content[j].Value, resolve(env.Content[j+1]).Value
			have[k] = val
			if k == "PGDATA" || strings.HasPrefix(k, prefix) && !slices.Contains(allowed, k) {
				good = false
			}
		}
		for _, k := range []string{"POSTGRES_USER", "POSTGRES_DB", "MYSQL_USER", "MYSQL_DATABASE"} {
			if val, ok := have[k]; ok && !plainName.MatchString(val) {
				good = false
			}
		}
		switch engine {
		case "postgres":
			good = good && have["POSTGRES_PASSWORD"] != ""
		case "mysql":
			good = good && have["MYSQL_ROOT_PASSWORD"] != "" && have["MYSQL_DATABASE"] != "" && (have["MYSQL_USER"] == "" || have["MYSQL_PASSWORD"] != "")
		}
		if good {
			out = append(out, templates.Database{Service: name, Engine: engine})
		}
	}
	return out
}
