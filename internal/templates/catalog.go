package templates

import (
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/Docker-Hunterpedia/serverdock/internal/compose"
	"sync"
)

// The kinds of a first account (plan 0044, E).
const (
	AccountGenerated = "generated"        // ServerDock makes the password
	AccountSetup     = "setup"            // the first visitor makes the account
	AccountDefault   = "default_password" // the app starts with a known login
)

// Template is one entry of the catalog.
type Template struct {
	ID           string       `json:"id"`
	Name         string       `toml:"name" json:"name"`
	Version      string       `toml:"version" json:"version" doc:"of the template"`
	Summary      string       `toml:"summary" json:"summary"`
	Homepage     string       `toml:"homepage" json:"homepage"`
	Source       string       `toml:"source" json:"source"`
	Licence      string       `toml:"licence" json:"licence" doc:"of the program that is installed"`
	Docs         []string     `toml:"docs" json:"docs" doc:"the project's own pages the template was written from"`
	Web          Web          `toml:"web" json:"web"`
	Needs        Needs        `toml:"needs" json:"needs"`
	FirstAccount FirstAccount `toml:"first_account" json:"first_account"`
	Databases    []Database   `toml:"database" json:"databases,omitempty"`
	Variables    []Variable   `toml:"variable" json:"-"`
	Check        Check        `toml:"check" json:"-"`
	Test         Test         `toml:"test" json:"-"`
	Images       []Image      `json:"images"`
	// Volumes are the named volumes it keeps data in, and Generated the variables whose
	// values ServerDock makes: names only.
	Volumes   []string `json:"volumes"`
	Generated []string `json:"generated"`
	file      string
}

// Web is the service and port the domain serves.
type Web struct {
	Service string `toml:"service" json:"service"`
	Port    int    `toml:"port" json:"port"`
}

// Needs is what the app cannot work without.
type Needs struct {
	HTTPS bool `toml:"https" json:"https"`
	// MemoryMB is said where it is much for a small server: what the app used when tried.
	MemoryMB int `toml:"memory_mb" json:"memory_mb,omitempty"`
}

// FirstAccount is who can sign in to a fresh install.
type FirstAccount struct {
	Kind string `toml:"kind" json:"kind" doc:"generated, setup or default_password"`
	Note string `toml:"note" json:"note"`
	// Recipe names how ServerDock changes a published password (kind default_password).
	Recipe string `toml:"recipe" json:"recipe,omitempty"`
	// Then is what happens once the account is claimed: effects of a fixed list.
	Then []Effect `toml:"then" json:"-"`
}

// The effects a template can ask for when its account is claimed. A template names a
// variable for one; it never says the value.
const (
	// EffectCloseSignup writes "false" into a variable that was "true": nobody else can
	// make an account.
	EffectCloseSignup = "close_signup"
)

var effectValues = map[string]struct{ before, after string }{
	EffectCloseSignup: {"true", "false"},
}

// Effect is one effect on one variable of one service.
type Effect struct {
	Effect   string `toml:"effect"`
	Service  string `toml:"service"`
	Variable string `toml:"variable"`
}

// Database is a service that is a database.
type Database struct {
	Service string `toml:"service" json:"service"`
	Engine  string `toml:"engine" json:"engine"`
}

// Variable is a value the compose file asks for: exactly one of the three says where it
// comes from.
type Variable struct {
	Name     string  `toml:"name"`
	Generate int     `toml:"generate"` // random bytes, written as hex; a secret
	From     string  `toml:"from"`     // "domain": the app's own address
	Default  *string `toml:"default"`
}

// Check is what CI asks the installed app.
type Check struct {
	Path   string `toml:"path"`
	Status int    `toml:"status"`
}

// Test names an older version of images, to update from in CI.
type Test struct {
	From map[string]string `toml:"from"`
}

// Image is one service's image with the digest that is deployed.
type Image struct {
	Service string `json:"service"`
	Image   string `json:"image"`
	Digest  string `json:"digest"`
}

var (
	idPattern = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[a-z][a-z0-9-]{0,29}$`)
	})
	digestPattern = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	})
)

const lockFile = "images.lock"

// Catalog reads every template of fsys, and refuses the whole catalog when one is wrong:
// it comes with the binary, so a mistake is found by the tests.
func Catalog(fsys fs.FS) ([]*Template, error) {
	lock, err := readLock(fsys)
	if err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	var out []*Template
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		t, err := readTemplate(fsys, e.Name(), lock)
		if err != nil {
			return nil, fmt.Errorf("template %s: %w", e.Name(), err)
		}
		out = append(out, t)
	}
	return out, nil
}

func readLock(fsys fs.FS) (map[string]string, error) {
	var f struct {
		Images map[string]string `toml:"images"`
	}
	text, err := fs.ReadFile(fsys, lockFile)
	if err != nil {
		return nil, err
	}
	md, err := toml.Decode(string(text), &f)
	if err != nil || len(md.Undecoded()) != 0 {
		return nil, errors.New("images.lock: not an [images] table")
	}
	for image, digest := range f.Images {
		if !digestPattern().MatchString(digest) {
			return nil, fmt.Errorf("images.lock: %s: not a digest", image)
		}
	}
	return f.Images, nil
}

// values are the variables of the request for a file: every declared one has a value, so
// that a secret one is always passed.
func (t *Template) values(domain string, secret func(bytes int) (string, error)) ([]compose.VarIn, error) {
	out := make([]compose.VarIn, 0, len(t.Variables))
	for _, v := range t.Variables {
		in := compose.VarIn{Name: v.Name}
		switch {
		case v.Generate > 0:
			s, err := secret(v.Generate)
			if err != nil {
				return nil, err
			}
			in.Value, in.Secret = s, true
		case v.From == "domain":
			in.Value = "https://" + domain
		default:
			in.Value = *v.Default
		}
		out = append(out, in)
	}
	return out, nil
}

// load reads the template's compose file as the installer does.
func (t *Template) load(project string, vars []compose.VarIn) (*compose.Stack, error) {
	in := make([]compose.Var, len(vars))
	for i, v := range vars {
		in[i] = compose.Var(v)
	}
	return compose.Load(compose.Inline(t.file), project, in)
}

func readTemplate(fsys fs.FS, id string, lock map[string]string) (*Template, error) {
	if !idPattern().MatchString(id) {
		return nil, errors.New("the folder's name is not a template name")
	}
	meta, err := fs.ReadFile(fsys, id+"/template.toml")
	if err != nil {
		return nil, err
	}
	file, err := fs.ReadFile(fsys, id+"/compose.yaml")
	if err != nil {
		return nil, err
	}
	t := &Template{ID: id, file: string(file), Volumes: []string{}, Generated: []string{}}
	md, err := toml.Decode(string(meta), t)
	if err != nil {
		return nil, fmt.Errorf("template.toml: %w", err)
	}
	if k := md.Undecoded(); len(k) != 0 {
		return nil, fmt.Errorf("template.toml: unknown key %s", k[0])
	}
	if n, err := strconv.Atoi(t.Version); t.Version != "" && (err != nil || n < 0 || strconv.Itoa(n) != t.Version) {
		return nil, fmt.Errorf("template.toml: version %q is not a whole number", t.Version)
	}
	for what, v := range map[string]string{"name": t.Name, "version": t.Version, "summary": t.Summary, "homepage": t.Homepage, "source": t.Source, "licence": t.Licence, "check.path": t.Check.Path} {
		if v == "" {
			return nil, fmt.Errorf("template.toml: %s is required", what)
		}
	}
	switch t.FirstAccount.Kind {
	case AccountGenerated, AccountSetup, AccountDefault:
	default:
		return nil, errors.New("template.toml: [first_account] with kind generated, setup or default_password is required")
	}
	if (t.FirstAccount.Kind == AccountDefault) != (recipes[t.FirstAccount.Recipe] != "") {
		return nil, errors.New("template.toml: first_account: the kind default_password names a recipe, and only it does")
	}
	if t.FirstAccount.Note == "" || len(t.Docs) == 0 || t.Check.Status < 100 {
		return nil, errors.New("template.toml: first_account.note, docs and check.status are required")
	}
	for _, v := range t.Variables {
		n := 0
		for _, set := range []bool{v.Generate != 0, v.From != "", v.Default != nil} {
			if set {
				n++
			}
		}
		if n != 1 || v.Generate < 0 || v.Generate > 64 || v.From != "" && (v.From != "domain" || !t.Needs.HTTPS) {
			return nil, fmt.Errorf("template.toml: variable %s: give generate (1 to 64), from = \"domain\" (with needs.https) or default", v.Name)
		}
	}
	for _, v := range t.Variables {
		if v.Generate > 0 {
			t.Generated = append(t.Generated, v.Name)
		}
	}
	vars, err := t.values("app.example.com", func(n int) (string, error) { return strings.Repeat("a", 2*n), nil })
	if err != nil {
		return nil, err
	}
	st, err := t.load("template", vars)
	if err != nil {
		return nil, fmt.Errorf("compose.yaml: %w", err)
	}
	for _, v := range t.Variables {
		if !strings.Contains(t.file, "${"+v.Name+"}") {
			return nil, fmt.Errorf("compose.yaml does not use the variable %s", v.Name)
		}
	}
	// An update reads a value back from where the file puts it.
	uses, err := t.uses()
	if err != nil {
		return nil, fmt.Errorf("compose.yaml: %w", err)
	}
	for _, v := range t.Variables {
		if len(uses[v.Name]) == 0 {
			return nil, fmt.Errorf("compose.yaml: no variable of a service is just ${%s}", v.Name)
		}
	}
	services := map[string]compose.Service{}
	for _, s := range st.Services {
		if len(s.Unset) != 0 {
			return nil, fmt.Errorf("compose.yaml: %s uses a variable that template.toml does not declare", s.Name)
		}
		// An install opens no public port: the domain serves the app.
		if s.PublicPort != 0 {
			return nil, fmt.Errorf("compose.yaml: %s publishes a port to everyone: write it as 127.0.0.1:port:port", s.Name)
		}
		services[s.Name] = s
		for _, v := range s.Volumes {
			if v.Name != "" && !slices.Contains(t.Volumes, v.Name) {
				t.Volumes = append(t.Volumes, v.Name)
			}
		}
		digest := lock[s.Image]
		if digest == "" {
			return nil, fmt.Errorf("images.lock has no digest for %s", s.Image)
		}
		t.Images = append(t.Images, Image{Service: s.Name, Image: s.Image, Digest: digest})
	}
	if services[t.Web.Service].ContainerPort != t.Web.Port || t.Web.Port == 0 {
		return nil, errors.New("template.toml: web is not the port of a service")
	}
	for _, d := range t.Databases {
		if _, ok := services[d.Service]; !ok || !slices.Contains([]string{"postgres", "mysql", "redis"}, d.Engine) {
			return nil, fmt.Errorf("template.toml: database %s", d.Service)
		}
	}
	for _, e := range t.FirstAccount.Then {
		v, ok := effectValues[e.Effect]
		if !ok || t.FirstAccount.Kind == AccountGenerated {
			return nil, fmt.Errorf("template.toml: first_account.then: %q is not an effect of this kind of account", e.Effect)
		}
		if !slices.ContainsFunc(services[e.Service].Env, func(have compose.EnvVar) bool { return have.Name == e.Variable && have.Value == v.before }) {
			return nil, fmt.Errorf("template.toml: first_account.then: %s: %s needs the variable %s to be %q until then", e.Effect, e.Service, e.Variable, v.before)
		}
		// An update finds the variable by the file's own name for it, so that a claimed
		// project keeps what the claim wrote.
		uses, err := t.uses()
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(t.Variables, func(x Variable) bool {
			return x.Default != nil && *x.Default == v.before && slices.Contains(uses[x.Name], use{e.Service, e.Variable})
		}) {
			return nil, fmt.Errorf("template.toml: first_account.then: %s: %s must come from a [[variable]] with the default %q", e.Effect, e.Variable, v.before)
		}
	}
	if want := recipes[t.FirstAccount.Recipe]; want != "" {
		if len(t.FirstAccount.Then) != 0 {
			return nil, errors.New("template.toml: first_account: a recipe has no effects besides its own")
		}
		uses, err := t.uses()
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(t.Variables, func(x Variable) bool {
			return x.Generate >= 12 && slices.Contains(uses[x.Name], use{t.Web.Service, want})
		}) {
			return nil, fmt.Errorf("template.toml: the recipe needs %s of %s from a generated variable", want, t.Web.Service)
		}
	}
	// Without an older version to start from, CI would call an update tested that never ran.
	if len(t.Test.From) == 0 {
		return nil, errors.New("template.toml: [test] from is missing")
	}
	for name, tag := range t.Test.From {
		s, ok := services[name]
		repo, _, cut := cutTag(s.Image)
		if !ok || !cut || lock[repo+":"+tag] == "" {
			return nil, fmt.Errorf("template.toml: test.from %s: images.lock has no digest for that version", name)
		}
	}
	return t, nil
}

func cutTag(image string) (repo, tag string, ok bool) {
	i := strings.LastIndexByte(image, ':')
	if i < 0 || strings.Contains(image[i:], "/") {
		return image, "", false
	}
	return image[:i], image[i+1:], true
}
