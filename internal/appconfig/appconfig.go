// Package appconfig reads serverdock.toml, the settings an app keeps in its repository
// (plan 0044, section A). The file is written by whoever can push, so everything in it is
// checked here, and no error ever holds a value from it.
//
// It only reads. Laying a file over a service's settings is a later step.
//
// Stored files are parsed again at every start, redeploy and rollback: a later ServerDock must
// never read version 1 more strictly, or versions that run today could no longer be started.
package appconfig

import (
	"errors"
	"fmt"
	"math"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// FileName is the file's name where no other path is set.
const FileName = "serverdock.toml"

// Limits of a file.
const (
	MaxBytes       = 64 << 10
	MaxBuildArgs   = 16
	MaxSecrets     = 6
	maxArgBytes    = 4000
	maxReplicas    = 10 // plan 0043, per process
	maxProcesses   = 5  // plan 0043, extra processes
	minTaskSeconds = 10
	maxTaskSeconds = 3600
	maxMemoryMB    = 1 << 20
	// The parser keeps the whole path of every key, so memory grows with the square of the
	// nesting. These bound it: far above any real file.
	maxOpens = 256
	maxDots  = 1024
	// Every key is held with the names above it, so memory is names times keys: these
	// bound the product, the number of keys and the length of a table's header.
	maxKeys    = 1024
	maxProduct = 1 << 18
	maxHeader  = 256
	maxName    = 256
)

// The strategies of [app].
const (
	BlueGreen = "blue_green"
	StopFirst = "stop_first"
)

// File is a checked serverdock.toml. A nil pointer, slice or map: the file does not name the
// setting, and the panel's counts.
type File struct {
	App       App
	Health    Health
	Processes map[string]Process // by name
	Before    *Command           // [deploy] before
	After     *Command           // [deploy] after
	Env       map[string]string
	Build     Build
	Require   []string // names of variables without which a deploy is refused
	Static    *Static
}

// App is [app].
type App struct {
	Port       *int
	Command    []string
	Replicas   *int
	Strategy   *string
	StopGraceS *int
	DrainS     *int
	MemoryMB   *int
	CPUsMilli  *int
}

// Health is [health], for the main process.
type Health struct {
	Path     *string
	TimeoutS *int
	Passes   *int
}

// Process is one [processes.<name>].
type Process struct {
	Command  []string
	Replicas *int
}

// Command is a command around a deploy. TimeoutS 0: the usual limit.
type Command struct {
	Command  []string
	TimeoutS int
}

// Build is [build].
type Build struct {
	Dockerfile *string
	Args       map[string]string
	Secrets    []string // names of secret variables, never values
}

// Static is [static]. Which folder Dir names, the image's or the repository's, depends on the
// service, so it is checked against that where the file is laid over it.
type Static struct {
	Dir string
	SPA *bool
}

// Options is what the reader has to know about the service.
type Options struct {
	// SecretNames are the names of the service's secret variables in the panel.
	SecretNames []string
	// Stored: the file was accepted when its build read it. What looks like a secret is
	// judged only for a new file, so that a version that runs can always be started again.
	Stored bool
	// CheckSecrets refuses a name in build.secrets that is not in SecretNames: at a build.
	CheckSecrets bool
	// MinHealthTimeoutS is the shortest health timeout that can pass when the service waits
	// for Docker's own check (health kind container): its first result comes after an
	// interval. 0: the service does not. A file with [health] path asks over HTTP instead.
	MinHealthTimeoutS int
}

// Error says what is wrong and where. It never holds a value of the file.
type Error struct {
	Line int    // 0: the file as a whole
	Key  string // "" when no key is to blame
	Msg  string
}

func (e *Error) Error() string {
	s := FileName
	if e.Line > 0 {
		s += " line " + strconv.Itoa(e.Line)
	}
	if e.Key != "" {
		s += ": " + agent.CleanText(e.Key, 100)
	}
	return s + ": " + e.Msg
}

type rawCommand struct {
	Command []string `toml:"command"`
	Timeout *string  `toml:"timeout"`
}

type raw struct {
	Version *int `toml:"version"`
	App     *struct {
		Port      *int     `toml:"port"`
		Command   []string `toml:"command"`
		Replicas  *int     `toml:"replicas"`
		Strategy  *string  `toml:"strategy"`
		StopGrace *string  `toml:"stop_grace"`
		Drain     *string  `toml:"drain"`
		Memory    *string  `toml:"memory"`
		CPUs      any      `toml:"cpus"` // 1 or 0.5
	} `toml:"app"`
	Health *struct {
		Path    *string `toml:"path"`
		Timeout *string `toml:"timeout"`
		Passes  *int    `toml:"passes"`
	} `toml:"health"`
	Processes map[string]struct {
		Command  []string `toml:"command"`
		Replicas *int     `toml:"replicas"`
	} `toml:"processes"`
	Deploy *struct {
		Before *rawCommand `toml:"before"`
		After  *rawCommand `toml:"after"`
	} `toml:"deploy"`
	Env   map[string]string `toml:"env"`
	Build *struct {
		Dockerfile *string           `toml:"dockerfile"`
		Args       map[string]string `toml:"args"`
		Secrets    []string          `toml:"secrets"`
	} `toml:"build"`
	Require *struct {
		Env []string `toml:"env"`
	} `toml:"require"`
	Static *struct {
		Dir *string `toml:"dir"`
		SPA *bool   `toml:"spa"`
	} `toml:"static"`
}

var processName = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z][a-z0-9-]{0,19}$`) })

// Peek is what "serverdock up" reads of a file before it packs a folder: [build]
// dockerfile ("" when it names none) and [app] port (0). The build reads and checks the
// whole file again.
func Peek(data []byte) (dockerfile string, port int, err error) {
	var r struct {
		App *struct {
			Port *int `toml:"port"`
		} `toml:"app"`
		Build *struct {
			Dockerfile *string `toml:"dockerfile"`
		} `toml:"build"`
	}
	if len(data) > MaxBytes {
		return "", 0, &Error{Msg: fmt.Sprintf("the file is over %d KiB", MaxBytes>>10)}
	}
	if _, err := toml.Decode(string(data), &r); err != nil {
		return "", 0, &Error{Msg: "it is not valid TOML"}
	}
	if r.App != nil && r.App.Port != nil {
		port = *r.App.Port
	}
	if r.Build == nil || r.Build.Dockerfile == nil {
		return "", port, nil
	}
	if err := build.ValidPath(*r.Build.Dockerfile, false); err != nil {
		return "", 0, &Error{Msg: "[build] dockerfile: " + err.Error()}
	}
	return *r.Build.Dockerfile, port, nil
}

// Read parses and checks a file. The error is an *Error: the first thing wrong.
func Read(data []byte, opts Options) (File, error) {
	var none File
	switch {
	case len(data) > MaxBytes:
		return none, &Error{Msg: fmt.Sprintf("the file is over %d KiB", MaxBytes>>10)}
	case !utf8.Valid(data):
		return none, &Error{Msg: "the file is not valid UTF-8"}
	}
	text := string(data)
	// The checks and the parser must see the same bytes, and the parser skips a byte order
	// mark itself: all of them go first.
	for strings.HasPrefix(text, "\ufeff") {
		text = text[len("\ufeff"):]
	}
	if err := tooCostly(text); err != nil {
		return none, err
	}
	var r raw
	md, err := toml.Decode(text, &r)
	if err != nil {
		return none, parseError(err)
	}
	c := &checker{text: text, keys: md.Keys(), secrets: opts.SecretNames, checkSecrets: opts.CheckSecrets, stored: opts.Stored, minHealth: opts.MinHealthTimeoutS}
	// The decoder matches keys without their case; we do not.
	for _, key := range md.Keys() {
		if !knownKey(key) {
			return none, c.fail(key, "this key is not known")
		}
	}
	if un := md.Undecoded(); len(un) > 0 {
		return none, c.fail(un[0], "this key is not known")
	}
	f := c.file(&r)
	if c.err != nil {
		return none, c.err
	}
	return f, nil
}

// knownKey says whether key is spelled as the file's keys are. Names under processes, env and
// build.args are the user's.
func knownKey(k toml.Key) bool {
	for i, part := range k {
		if i == 1 && (k[0] == "env" || k[0] == "processes") || i == 2 && k[0] == "build" && k[1] == "args" {
			continue
		}
		// The decoder folds case as Unicode does ("ſ" is an "s"), so a key of ours is
		// ASCII: two spellings must never fill one setting.
		if part != strings.ToLower(part) || strings.ContainsFunc(part, func(r rune) bool { return r > unicode.MaxASCII }) {
			return false
		}
	}
	return true
}

// tooCostly refuses, before the parser sees it, a file that would make the parser hold far
// more than the file. It reads just enough of TOML to tell strings and comments, which cost
// little, from the rest, where it counts what does cost: brackets, dots, keys, and the
// length of a key and of a table's header. Where it and the parser could differ, the file is
// not TOML and the parser stops there.
func tooCostly(text string) error {
	var (
		line              = 1
		size              = 0    // of the key being read
		depth             = 0    // of arrays and inline tables
		header            = -1   // where the table's header being read starts
		first             = true // nothing but spaces on this line so far
		opens, dots, keys int
	)
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch c {
		case '\n':
			line, size, header, first = line+1, 0, -1, true
			continue
		case ' ', '\t', '\r':
			continue
		case '#':
			for i+1 < len(text) && text[i+1] != '\n' {
				i++
			}
			continue
		case '"', '\'':
			end := stringEnd(text, i)
			size += end - i
			line += strings.Count(text[i:end], "\n")
			i, first = end-1, false
			continue
		case '[', '{':
			if c == '[' && first && depth == 0 {
				header = i
			}
			opens, depth, size = opens+1, depth+1, 0
		case ']', '}':
			depth, size = depth-1, 0
			if header >= 0 && depth == 0 {
				if i-header > maxHeader {
					return &Error{Line: line, Msg: "a table's name is too long"}
				}
				header = -1
			}
		case ',':
			size = 0
		case '=':
			if size > maxName {
				return &Error{Line: line, Msg: "a key is too long"}
			}
			keys, size = keys+1, 0
		case '.':
			dots, size = dots+1, size+1
		default:
			size++
		}
		first = false
	}
	if opens > maxOpens || dots > maxDots || keys > maxKeys || (opens+dots)*keys > maxProduct {
		return &Error{Msg: "the file has too many keys, brackets or dots"}
	}
	return nil
}

// stringEnd returns where the string that starts at i ends: after its closing quotes, or at
// the end of the text.
func stringEnd(text string, i int) int {
	c := text[i]
	q := text[i : i+1]
	if triple := strings.Repeat(q, 3); strings.HasPrefix(text[i:], triple) {
		q = triple
	}
	j := i + len(q)
	for j < len(text) && !strings.HasPrefix(text[j:], q) {
		if c == '"' && text[j] == '\\' {
			j++
		}
		j++
	}
	// A string of several lines may end in one or two quotes of its own.
	for len(q) == 3 && j+len(q) < len(text) && text[j+len(q)] == c {
		j++
	}
	return min(j+len(q), len(text))
}

// parseError keeps the line of the parser's error and drops its words, which can quote the
// file.
func parseError(err error) error {
	var pe toml.ParseError
	if errors.As(err, &pe) {
		return &Error{Line: pe.Position.Line, Key: pe.LastKey, Msg: "this is not valid TOML, or the value has the wrong type"}
	}
	// A wrong type is a plain error: its start names the line and the key.
	if m := typeError().FindStringSubmatch(err.Error()); m != nil {
		line, _ := strconv.Atoi(m[1])
		return &Error{Line: line, Key: m[2], Msg: "the value has the wrong type"}
	}
	return &Error{Msg: "a value has the wrong type"}
}

var typeError = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^toml: line ([0-9]+) \(last key "([^"]*)"\): `)
})

type checker struct {
	text    string
	keys    []toml.Key // in the order of the file
	secrets []string
	err     error

	minHealth    int
	checkSecrets bool
	stored       bool
}

// lineAt makes the decoder say on which line a key stands: its errors carry the position, and
// it has no other way to ask.
type lineAt struct{}

func (lineAt) UnmarshalTOML(any) error { return errors.New("here") }

// line is the line of the key, or of the closest table above it that has one.
func (c *checker) line(key []string) int {
	var top map[string]toml.Primitive
	md, err := toml.Decode(c.text, &top)
	if err != nil {
		return 0
	}
	line := 0
	for i, part := range key {
		p, ok := top[part]
		if !ok {
			break
		}
		var pe toml.ParseError
		if errors.As(md.PrimitiveDecode(p, &lineAt{}), &pe) && pe.Position.Line > 0 {
			line = pe.Position.Line
		}
		if i == len(key)-1 {
			break
		}
		top = nil
		if md.PrimitiveDecode(p, &top) != nil {
			break
		}
	}
	return line
}

func (c *checker) fail(key []string, msg string) error {
	if c.err == nil {
		c.err = &Error{Line: c.line(key), Key: strings.Join(key, "."), Msg: msg}
	}
	return c.err
}

// check records err, if it is one, against the key. The validators' texts name no value.
func (c *checker) check(err error, key ...string) {
	if err != nil {
		c.fail(key, err.Error())
	}
}

// seconds reads a duration like "30s" or "5m".
func (c *checker) seconds(s *string, valid func(int) error, key ...string) *int {
	if s == nil {
		return nil
	}
	d, err := time.ParseDuration(*s)
	if err != nil || d%time.Second != 0 || d < 0 || d > 24*time.Hour {
		c.fail(key, `write a time in whole seconds, such as "30s" or "5m"`)
		return nil
	}
	n := int(d / time.Second)
	c.check(valid(n), key...)
	return &n
}

func (c *checker) replicas(n *int, key ...string) {
	if n != nil && (*n < 1 || *n > maxReplicas) {
		c.fail(key, fmt.Sprintf("replicas must be 1 to %d", maxReplicas))
	}
}

func (c *checker) command(cmd []string, valid func([]string) error, key ...string) {
	if cmd == nil {
		return
	}
	if len(cmd) == 0 {
		c.fail(key, "the command is empty; leave the key out for the image's own")
		return
	}
	if err := valid(cmd); err != nil {
		// The reference check quotes what stands between the brackets: the file's text is
		// not repeated. A command around a deploy has no references and passes it.
		for i, a := range cmd {
			if _, bad := policy.CommandRefs([]string{a}); bad != nil {
				err = fmt.Errorf("argument %d has a $( ) reference that is not closed or does not name a variable", i+1)
				break
			}
		}
		c.check(err, key...)
	}
	if !c.stored && slices.ContainsFunc(cmd, secretValue) {
		c.fail(key, "the command holds what looks like a secret; pass it as a secret variable and write $(NAME)")
	}
}

var memoryRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^([0-9]{1,7}) ?(MB|GB)$`) })

func (c *checker) file(r *raw) File {
	var f File
	if r.Version == nil {
		c.fail(nil, `"version = 1" is missing`)
		return f
	}
	if *r.Version != 1 {
		c.fail([]string{"version"}, "only version 1 is known; a newer file needs a newer ServerDock")
		return f
	}
	if r.Static != nil {
		for name, set := range map[string]bool{"app": r.App != nil, "health": r.Health != nil, "processes": r.Processes != nil} {
			if set {
				c.fail([]string{name}, "a static site has [static] instead of [app], [health] and [processes]")
			}
		}
		if r.Static.Dir == nil {
			c.fail([]string{"static"}, "[static] needs dir")
		} else {
			dir, err := staticDir(*r.Static.Dir)
			c.check(err, "static", "dir")
			f.Static = &Static{Dir: dir, SPA: r.Static.SPA}
		}
	}
	if a := r.App; a != nil {
		if a.Port != nil {
			c.check(policy.ValidateContainerPort(*a.Port), "app", "port")
		}
		c.command(a.Command, policy.ValidateCommand, "app", "command")
		c.replicas(a.Replicas, "app", "replicas")
		if a.Strategy != nil && *a.Strategy != BlueGreen && *a.Strategy != StopFirst {
			c.fail([]string{"app", "strategy"}, `strategy is "blue_green" or "stop_first"`)
		}
		f.App = App{Port: a.Port, Command: a.Command, Replicas: a.Replicas, Strategy: a.Strategy,
			StopGraceS: c.seconds(a.StopGrace, policy.ValidateStopGraceS, "app", "stop_grace"),
			DrainS:     c.seconds(a.Drain, policy.ValidateDrainS, "app", "drain")}
		if a.Memory != nil {
			f.App.MemoryMB = c.memory(*a.Memory)
		}
		if a.CPUs != nil {
			f.App.CPUsMilli = c.cpus(a.CPUs)
		}
	}
	if h := r.Health; h != nil {
		if h.Path != nil {
			c.check(policy.ValidateHealthPath(*h.Path), "health", "path")
		}
		if h.Passes != nil {
			c.check(policy.ValidateHealthPasses(*h.Passes), "health", "passes")
		}
		f.Health = Health{Path: h.Path, Passes: h.Passes,
			TimeoutS: c.seconds(h.Timeout, policy.ValidateHealthTimeoutS, "health", "timeout")}
		if t := f.Health.TimeoutS; t != nil && h.Path == nil && *t < c.minHealth {
			c.fail([]string{"health", "timeout"}, fmt.Sprintf("this app waits for Docker's own health check, which cannot pass in less than %d seconds (its interval and timeout)", c.minHealth))
		}
	}
	if len(r.Processes) > maxProcesses {
		c.fail([]string{"processes"}, fmt.Sprintf("at most %d processes beside the main one", maxProcesses))
	} else {
		for _, name := range sorted(r.Processes) {
			p := r.Processes[name]
			if !processName().MatchString(name) || name == "web" {
				c.fail([]string{"processes", name}, `a process name is 1 to 20 of a-z, 0-9 and "-", starts with a letter and is not "web"`)
				continue
			}
			c.command(p.Command, policy.ValidateCommand, "processes", name, "command")
			c.replicas(p.Replicas, "processes", name, "replicas")
			if f.Processes == nil {
				f.Processes = map[string]Process{}
			}
			f.Processes[name] = Process{Command: p.Command, Replicas: p.Replicas}
		}
	}
	if d := r.Deploy; d != nil {
		f.Before = c.task(d.Before, "before")
		f.After = c.task(d.After, "after")
	}
	c.variables(r.Env, "env")
	f.Env = r.Env
	if len(r.Env) > policy.MaxEnvVars {
		c.fail([]string{"env"}, fmt.Sprintf("at most %d variables", policy.MaxEnvVars))
	}
	if b := r.Build; b != nil {
		if b.Dockerfile != nil {
			c.check(build.ValidPath(*b.Dockerfile, false), "build", "dockerfile")
		}
		c.buildArgs(b.Args)
		c.names(b.Secrets, MaxSecrets, "build", "secrets")
		for i, n := range b.Secrets {
			if c.checkSecrets && !slices.Contains(c.secrets, n) {
				c.fail([]string{"build", "secrets"}, fmt.Sprintf("entry %d is not a secret variable of this app; set it as one in the panel first", i+1))
			}
			// BuildKit would use it to fetch the repository.
			if strings.HasPrefix(strings.ToUpper(n), "GIT_AUTH_") {
				c.fail([]string{"build", "secrets"}, "names starting with GIT_AUTH_ are how the repository is fetched")
			}
		}
		f.Build = Build{Dockerfile: b.Dockerfile, Args: b.Args, Secrets: b.Secrets}
	}
	if q := r.Require; q != nil {
		c.names(q.Env, policy.MaxEnvVars, "require", "env")
		f.Require = q.Env
	}
	return f
}

func sorted[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func (c *checker) task(t *rawCommand, which string) *Command {
	if t == nil {
		return nil
	}
	if t.Command == nil {
		c.fail([]string{"deploy", which}, "it needs a command")
		return nil
	}
	c.command(t.Command, policy.ValidateTaskCommand, "deploy", which, "command")
	out := &Command{Command: t.Command}
	if n := c.seconds(t.Timeout, func(n int) error {
		if n < minTaskSeconds || n > maxTaskSeconds {
			return fmt.Errorf("the timeout must be %d to %d seconds", minTaskSeconds, maxTaskSeconds)
		}
		return nil
	}, "deploy", which, "timeout"); n != nil {
		out.TimeoutS = *n
	}
	return out
}

func (c *checker) memory(s string) *int {
	m := memoryRe().FindStringSubmatch(s)
	if m == nil {
		c.fail([]string{"app", "memory"}, `write memory as "512MB" or "1GB"`)
		return nil
	}
	n, _ := strconv.Atoi(m[1])
	if m[2] == "GB" {
		n *= 1024
	}
	if n > maxMemoryMB {
		c.fail([]string{"app", "memory"}, "that is more memory than any server has")
		return nil
	}
	c.check(policy.ValidateMemoryMB(n), "app", "memory")
	return &n
}

func (c *checker) cpus(v any) *int {
	var cpus float64
	switch n := v.(type) {
	case int64:
		cpus = float64(n)
	case float64:
		cpus = n
	default:
		c.fail([]string{"app", "cpus"}, "cpus is a number, such as 0.5")
		return nil
	}
	milli := math.Round(cpus * 1000)
	if !(milli >= 0 && milli <= 1e6) || math.Abs(milli-cpus*1000) > 1e-6 { // NaN fails the first
		c.fail([]string{"app", "cpus"}, "the CPU limit must be at least 0.05 and in steps of 0.05")
		return nil
	}
	n := int(milli)
	c.check(policy.ValidateCPUsMilli(n), "app", "cpus")
	return &n
}

// staticDir checks a folder and writes it in its shortest form.
func staticDir(dir string) (string, error) {
	clean := path.Clean(dir)
	if dir == "" || len(dir) > 512 || clean == "/" || clean == "." || strings.ContainsFunc(dir, func(r rune) bool { return r < 0x20 || r == 0x7f }) ||
		slices.Contains(strings.Split(dir, "/"), "..") {
		return "", errors.New(`dir is a folder, not "/" and without ".."`)
	}
	return clean, nil
}

// names checks a list of variable names.
func (c *checker) names(list []string, max int, key ...string) {
	if len(list) > max {
		c.fail(key, fmt.Sprintf("at most %d names", max))
		return
	}
	for i, n := range list {
		if policy.ValidateEnvName(n) != nil {
			c.fail(key, fmt.Sprintf("entry %d is not a variable name", i+1))
		} else if slices.Contains(list[:i], n) {
			c.fail(key, fmt.Sprintf("entry %d is named twice", i+1))
		}
	}
}

func (c *checker) buildArgs(args map[string]string) {
	if len(args) > MaxBuildArgs {
		// The one that stands after the sixteenth in the file.
		seen := 0
		for _, k := range c.keys {
			if len(k) == 3 && k[0] == "build" && k[1] == "args" {
				if seen++; seen > MaxBuildArgs {
					c.fail(k, fmt.Sprintf("at most %d build arguments", MaxBuildArgs))
					return
				}
			}
		}
	}
	names := sorted(args)
	for _, n := range names {
		// BuildKit reads some arguments itself: BUILDKIT_SYNTAX would run another frontend.
		if strings.HasPrefix(strings.ToUpper(n), "BUILDKIT_") {
			c.fail([]string{"build", "args", n}, "names starting with BUILDKIT_ change how the build itself works")
		}
		if len(n)+len(args[n]) > maxArgBytes {
			c.fail([]string{"build", "args", n}, fmt.Sprintf("a build argument's name and value are at most %d bytes", maxArgBytes))
		}
	}
	c.variables(args, "build", "args")
}

// variables checks [env] and [build.args]: names, values, and that neither is a secret.
func (c *checker) variables(vars map[string]string, table ...string) {
	for _, name := range sorted(vars) {
		key := append(slices.Clone(table), name)
		value := vars[name]
		c.check(policy.ValidateEnvName(name), key...)
		c.check(policy.ValidateEnvValue(value), key...)
		switch {
		case slices.Contains(c.secrets, name):
			c.fail(key, "this is a secret variable of the app; its value stays in the panel")
		case c.stored:
		case secretName(name):
			c.fail(key, "the name says this is a secret; set it as a secret variable in the panel, not in the repository")
		case secretValue(value):
			c.fail(key, "the value looks like a secret; set it as a secret variable in the panel, not in the repository")
		}
	}
}

// secretName says whether a name has a part that names a secret. It cannot find them all.
func secretName(name string) bool {
	n := "_" + strings.ToUpper(name) + "_"
	for _, part := range []string{"PASSWORD_", "PASSWORDS_", "PASSWD_", "_PASS_", "SECRET_", "SECRETS_", "_TOKEN_", "_TOKENS_",
		"PRIVATE_KEY_", "PRIVATE_KEYS_", "PRIVATEKEY_", "API_KEY_", "API_KEYS_", "APIKEY_", "APIKEYS_"} {
		if strings.Contains(n, part) {
			return true
		}
	}
	return false
}

var secretShapes = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_.-]{20,}|(?:AKIA|ASIA)[A-Z0-9]{16}|` +
		`-----BEGIN [A-Z0-9 ]*(?:PRIVATE KEY|CERTIFICATE)|xox[abprs]-[A-Za-z0-9-]{10,}|(?:sk|rk)_live_[A-Za-z0-9]{10,}|sd[a-z]?_[A-Za-z0-9_-]{40,}|` +
		// A URL with a password.
		`[A-Za-z][A-Za-z0-9+.-]*://[^/\s:@]*:[^/\s@]+@)`)
})

func secretValue(v string) bool { return secretShapes().MatchString(v) }

// SecretShape reports whether a text holds what looks like a token, a key or a URL with a
// password.
func SecretShape(v string) bool { return secretValue(v) }
