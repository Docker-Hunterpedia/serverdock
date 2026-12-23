package appconfig

import (
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const full = `version = 1

[app]
port       = 3000
command    = ["node", "server.js"]
replicas   = 2
strategy   = "blue_green"      # or "stop_first"
stop_grace = "30s"
drain      = "10s"
memory     = "512MB"
cpus       = 0.5

[health]                       # the main process only
path    = "/healthz"
timeout = "60s"
passes  = 3

[processes.worker]             # must exist on the Processes card
command  = ["node", "worker.js"]
replicas = 1

[deploy]
before = { command = ["node", "migrate.js"], timeout = "5m" }
after  = { command = ["node", "warm.js"] }

[env]
LOG_LEVEL = "info"

[build]
dockerfile = "docker/Dockerfile"
args       = { NODE_ENV = "production" }
secrets    = ["NPM_TOKEN"]     # names of the app's secret variables, never values

[require]
env = ["DATABASE_URL"]         # the deploy is refused while one of these is missing
`

func p[T any](v T) *T { return &v }

func TestReadEveryKey(t *testing.T) {
	got, err := Read([]byte(full), Options{SecretNames: []string{"NPM_TOKEN", "DATABASE_URL"}})
	if err != nil {
		t.Fatal(err)
	}
	want := File{
		App: App{Port: p(3000), Command: []string{"node", "server.js"}, Replicas: p(2), Strategy: p(BlueGreen),
			StopGraceS: p(30), DrainS: p(10), MemoryMB: p(512), CPUsMilli: p(500)},
		Health:    Health{Path: p("/healthz"), TimeoutS: p(60), Passes: p(3)},
		Processes: map[string]Process{"worker": {Command: []string{"node", "worker.js"}, Replicas: p(1)}},
		Before:    &Command{Command: []string{"node", "migrate.js"}, TimeoutS: 300},
		After:     &Command{Command: []string{"node", "warm.js"}},
		Env:       map[string]string{"LOG_LEVEL": "info"},
		Build:     Build{Dockerfile: p("docker/Dockerfile"), Args: map[string]string{"NODE_ENV": "production"}, Secrets: []string{"NPM_TOKEN"}},
		Require:   []string{"DATABASE_URL"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
	static, err := Read([]byte("version=1\n[static]\ndir = \"/usr/share/nginx/html\"\nspa = true\n[app]\n"), Options{})
	if err == nil {
		t.Errorf("[static] beside [app]: %+v", static)
	}
	static, err = Read([]byte("version=1\n[static]\ndir = \"public\"\n"), Options{})
	if err != nil || static.Static == nil || static.Static.Dir != "public" || static.Static.SPA != nil {
		t.Errorf("%+v %v", static, err)
	}
	if only, err := Read([]byte("version = 1\n"), Options{}); err != nil || !reflect.DeepEqual(only, File{}) {
		t.Errorf("%+v %v", only, err)
	}
	if f, err := Read([]byte("version=1\n[app]\ncpus=2\nmemory=\"1GB\""), Options{}); err != nil || *f.App.CPUsMilli != 2000 || *f.App.MemoryMB != 1024 {
		t.Errorf("%+v %v", f, err)
	}
}

// Every refusal: the line, the key, and never the value.
func TestReadRefuses(t *testing.T) {
	const canary = "CANARYvalue123"
	ghp := "ghp_" + strings.Repeat("a1B2", 9)
	many := func(n int, f func(int) string) string {
		var b strings.Builder
		for i := range n {
			b.WriteString(f(i))
		}
		return b.String()
	}
	args := "version=1\n[build.args]\n" + many(17, func(i int) string { return "Z" + strconv.Itoa(30-i) + " = \"x\"\n" })
	for _, c := range []struct {
		name, in string
		line     int
		key      string
	}{
		{"no version", "[app]\nport=1\n", 0, ""},
		{"empty", "", 0, ""},
		{"version 2", "version = 2", 1, "version"},
		{"version text", `version = "` + canary + `"`, 1, "version"},
		{"unknown key", "version=1\n[app]\nport=1\nprivileged=true\n", 4, "app.privileged"},
		{"unknown table", "version=1\n\n[volumes]\ndata=\"/x\"\n", 3, "volumes"},
		{"unknown top key", "version=1\ndomain=\"" + canary + "\"", 2, "domain"},
		{"unknown in health", "version=1\n[health]\nkind=\"tcp\"", 3, "health.kind"},
		{"unknown in a process", "version=1\n[processes.worker]\nmemory=\"1GB\"", 3, "processes.worker.memory"},
		{"unknown in a task", "version=1\n[deploy]\nbefore={command=[\"x\"],user=\"root\"}", 3, "deploy.before.user"},
		{"other case", "version=1\n[app]\nPort=1", 3, "app.Port"},
		{"other case table", "version=1\n[App]\nport=1", 2, "App"},
		{"syntax", "version=1\n[app\n", 3, ""},
		{"wrong type", "version=1\n[app]\nport=\"" + canary + "\"", 3, "app.port"},
		{"env number", "version=1\n[env]\nA=1", 3, "env.A"},
		{"twice", "version=1\nversion=1", 2, ""},
		{"port", "version=1\n[app]\nport=70000", 3, "app.port"},
		{"empty command", "version=1\n[app]\ncommand=[]", 3, "app.command"},
		{"command", "version=1\n[app]\ncommand=[\"a\\u0000\"]", 3, "app.command"},
		{"replicas 0", "version=1\n[app]\nreplicas=0", 3, "app.replicas"},
		{"replicas 11", "version=1\n[app]\nreplicas=11", 3, "app.replicas"},
		{"strategy", "version=1\n[app]\nstrategy=\"" + canary + "\"", 3, "app.strategy"},
		{"stop_grace", "version=1\n[app]\nstop_grace=\"301s\"", 3, "app.stop_grace"},
		{"drain", "version=1\n[app]\ndrain=\"1s\"", 3, "app.drain"},
		{"duration", "version=1\n[app]\ndrain=\"" + canary + "\"", 3, "app.drain"},
		{"part seconds", "version=1\n[app]\ndrain=\"10500ms\"", 3, "app.drain"},
		{"memory unit", "version=1\n[app]\nmemory=\"512\"", 3, "app.memory"},
		{"memory small", "version=1\n[app]\nmemory=\"8MB\"", 3, "app.memory"},
		{"memory huge", "version=1\n[app]\nmemory=\"9999999GB\"", 3, "app.memory"},
		{"cpus step", "version=1\n[app]\ncpus=0.07", 3, "app.cpus"},
		{"cpus nan", "version=1\n[app]\ncpus=nan", 3, "app.cpus"},
		{"cpus text", "version=1\n[app]\ncpus=\"1\"", 3, "app.cpus"},
		{"health path", "version=1\n[health]\npath=\"x\"", 3, "health.path"},
		{"health timeout", "version=1\n[health]\ntimeout=\"1s\"", 3, "health.timeout"},
		{"health passes", "version=1\n[health]\npasses=11", 3, "health.passes"},
		{"process name", "version=1\n[processes.Worker]\n", 2, "processes.Worker"},
		{"process web", "version=1\n[processes.web]\n", 2, "processes.web"},
		{"process replicas", "version=1\n[processes.w]\nreplicas=99", 3, "processes.w.replicas"},
		{"six processes", "version=1\n[processes]\n" + many(6, func(i int) string { return "p" + strconv.Itoa(i) + "={}\n" }), 2, "processes"},
		{"task without command", "version=1\n[deploy]\nbefore={timeout=\"1m\"}", 3, "deploy.before"},
		{"task timeout", "version=1\n[deploy]\nafter={command=[\"x\"],timeout=\"2h\"}", 3, "deploy.after.timeout"},
		{"static and health", "version=1\n[static]\ndir=\"a\"\n[health]\n", 4, "health"},
		{"static without dir", "version=1\n[static]\nspa=true", 2, "static"},
		{"static root", "version=1\n[static]\ndir=\"/\"", 3, "static.dir"},
		{"static up", "version=1\n[static]\ndir=\"a/../..\"", 3, "static.dir"},
		{"env name", "version=1\n[env]\n\"A-B\"=\"x\"", 3, "env.A-B"},
		{"env reserved", "version=1\n[env]\nSD_ENV=\"x\"", 3, "env.SD_ENV"},
		{"secret variable", "version=1\n[env]\nDATABASE_URL=\"" + canary + "\"", 3, "env.DATABASE_URL"},
		{"secret variable as arg", "version=1\n[build.args]\nDATABASE_URL=\"x\"", 3, "build.args.DATABASE_URL"},
		{"password name", "version=1\n[env]\nDB_PASSWORD=\"" + canary + "\"", 3, "env.DB_PASSWORD"},
		{"pgpassword", "version=1\n[env]\nPGPASSWORD=\"" + canary + "\"", 3, "env.PGPASSWORD"},
		{"secret name", "version=1\n[env]\nSECRET_KEY_BASE=\"x\"", 3, "env.SECRET_KEY_BASE"},
		{"token name", "version=1\n[build.args]\ngithub_token=\"x\"", 3, "build.args.github_token"},
		{"private key name", "version=1\n[env]\nJWT_PRIVATE_KEY=\"x\"", 3, "env.JWT_PRIVATE_KEY"},
		{"api key name", "version=1\n[env]\nSTRIPE_API_KEY=\"x\"", 3, "env.STRIPE_API_KEY"},
		{"URL with password", "version=1\n[env]\nDB=\"postgres://u:" + canary + "@db/x\"", 3, "env.DB"},
		{"GitHub token", "version=1\n[env]\nGH=\"" + ghp + "\"", 3, "env.GH"},
		{"AWS key", "version=1\n[env]\nK=\"AKIAABCDEFGHIJKLMNOP\"", 3, "env.K"},
		{"PEM", "version=1\n[build.args]\nC=\"\"\"\n-----BEGIN RSA PRIVATE KEY-----\n" + canary + "\"\"\"", 0, "build.args.C"},
		{"17 args", args, 19, "build.args.Z14"},
		{"syntax arg", "version=1\n[build.args]\nBUILDKIT_SYNTAX=\"evil/frontend\"", 3, "build.args.BUILDKIT_SYNTAX"},
		{"long arg", "version=1\n[build.args]\nA=\"" + strings.Repeat("a", 4001) + "\"", 3, "build.args.A"},
		{"dockerfile", "version=1\n[build]\ndockerfile=\"../x\"", 3, "build.dockerfile"},
		{"7 secrets", "version=1\n[build]\nsecrets=[\"a\",\"b\",\"c\",\"d\",\"e\",\"f\",\"g\"]", 3, "build.secrets"},
		{"secret not a name", "version=1\n[build]\nsecrets=[\"" + ghp + "=x\"]", 3, "build.secrets"},
		{"required twice", "version=1\n[require]\nenv=[\"A\",\"A\"]", 3, "require.env"},
		{"too large", "version=1\n#" + strings.Repeat("x", MaxBytes), 0, ""},
		{"not UTF-8", "version=1\n#\xff", 0, ""},
		{"deep", "version=1\na=" + strings.Repeat("[", 600), 0, ""},
		{"long dotted", "version=1\n" + strings.Repeat("a.", 3000) + "a=1", 0, ""},
	} {
		_, err := Read([]byte(c.in), Options{SecretNames: []string{"DATABASE_URL"}})
		var e *Error
		if !errors.As(err, &e) {
			t.Errorf("%s: accepted (%v)", c.name, err)
			continue
		}
		if c.line != 0 && e.Line != c.line || c.key != "" && e.Key != c.key {
			t.Errorf("%s: %q (line %d, key %q), want line %d, key %q", c.name, err, e.Line, e.Key, c.line, c.key)
		}
		if msg := err.Error(); strings.Contains(msg, canary) || strings.Contains(msg, ghp) || strings.Contains(msg, "AKIAABC") {
			t.Errorf("%s: the error holds a value: %s", c.name, msg)
		}
	}
}

func TestOrdinaryNamesAreNotSecrets(t *testing.T) {
	in := "version=1\n[env]\n" + `TOKENIZER="bert"
SECRETARY="Ann"
PASSWORD_LENGTH_HINT="x"
PUBLIC_URL="https://user@example.com:8443/a?b=c"
DATABASE_HOST="db:5432"
API_URL="http://api:8080/@x"`
	_, err := Read([]byte(in), Options{})
	// PASSWORD_LENGTH_HINT has the part PASSWORD: refused, as the plan says.
	var e *Error
	if !errors.As(err, &e) || e.Key != "env.PASSWORD_LENGTH_HINT" {
		t.Fatal(err)
	}
	if _, err := Read([]byte(strings.Replace(in, "PASSWORD_LENGTH_HINT", "HINT", 1)), Options{}); err != nil {
		t.Error(err)
	}
}

// The worst files within the bounds are read in moments.
func TestReadStaysSmall(t *testing.T) {
	for name, in := range map[string]string{
		"nested":  "version=1\na=" + strings.Repeat("{a=", maxOpens-1) + "1" + strings.Repeat("}", maxOpens-1),
		"dotted":  "version=1\n" + strings.Repeat("a.", maxDots) + "a=1",
		"many":    "version=1\n[env]\n" + strings.Repeat("A", 1) + manyKeys(5000),
		"args":    "version=1\n[build.args]\n" + strings.Repeat("A", 1) + manyKeys(5000),
		"strings": "version=1\n[env]\nA=\"" + strings.Repeat("x", MaxBytes-40) + "\"",
	} {
		start := time.Now()
		_, _ = Read([]byte(in), Options{})
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("%s: %v", name, d)
		}
	}
}

func manyKeys(n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString("=\"\"\nK" + strconv.Itoa(i))
	}
	return b.String() + "=\"\""
}

func FuzzRead(f *testing.F) {
	f.Add(full)
	f.Add("version=1\n[static]\ndir=\"a\"")
	f.Add("version=1\n[[processes]]\n")
	f.Add("version=1\n\"a.b\".c=1\n[env]\nA={b=1}")
	f.Fuzz(func(t *testing.T, in string) {
		file, err := Read([]byte(in), Options{SecretNames: []string{"S"}})
		if err != nil {
			var e *Error
			if !errors.As(err, &e) || !utf8.ValidString(err.Error()) || len(err.Error()) > 500 {
				t.Fatalf("%q", err)
			}
			return
		}
		if _, ok := file.Env["S"]; ok || len(file.Build.Args) > MaxBuildArgs || len(file.Build.Secrets) > MaxSecrets || len(file.Processes) > maxProcesses {
			t.Fatalf("%+v", file)
		}
	})
}
