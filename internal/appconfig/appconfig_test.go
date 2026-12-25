package appconfig

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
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
		{"long s", "version=1\n[app]\nreplicas=1\n\"replica\u017f\"=9", 4, "app.replica\u017f"},
		{"long s table", "version=1\n[\"proce\u017f\u017fes\".w]", 0, ""},
		{"static dot", "version=1\n[static]\ndir=\"/./\"", 3, "static.dir"},
		{"static dot relative", "version=1\n[static]\ndir=\"./\"", 3, "static.dir"},
		{"secret in command", "version=1\n[app]\ncommand=[\"x\", \"--t=" + ghp + "\"]", 3, "app.command"},
		{"secret in a task", "version=1\n[deploy]\nbefore={command=[\"psql\",\"postgres://u:" + canary + "@db/x\"]}", 3, "deploy.before.command"},
		{"secret in a process", "version=1\n[processes.w]\ncommand=[\"" + ghp + "\"]", 3, "processes.w.command"},
		{"DB_PASS", "version=1\n[env]\nDB_PASS=\"x\"", 3, "env.DB_PASS"},
		{"plural", "version=1\n[env]\nAPI_KEYS=\"x\"", 3, "env.API_KEYS"},
		{"plural tokens", "version=1\n[env]\nACCESS_TOKENS=\"x\"", 3, "env.ACCESS_TOKENS"},
		{"long key", "version=1\n[env]\n" + strings.Repeat("K", 300) + "=\"x\"", 3, ""},
		{"long quoted key", "version=1\n[env]\n\"a,{" + strings.Repeat("K", 300) + "\"=\"x\"", 3, ""},
		{"long key after quotes", "version=1\n[env]\nA=\"\"\"x\"\"\"\"\n" + strings.Repeat("K", 300) + "=\"x\"", 4, ""},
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

func TestLongValuesAreNotKeys(t *testing.T) {
	v := strings.Repeat("QUJD,;", 200) + "=="
	for _, in := range []string{"A=\"" + v + "\"", "A='" + v + "'", "A=\"\"\"\n" + v + "\"\"\"", "A=\"a\\\"" + v + "\"", "A=\"x\" # " + v + "="} {
		if _, err := Read([]byte("version=1\n[env]\n"+in), Options{}); err != nil {
			t.Error(err)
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

// hostile are shapes that make a parser hold far more than the file: each as large as the
// bounds let it be, and beyond them.
func hostile() map[string]string {
	keys := func(n int, f string) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, f, i)
		}
		return b.String()
	}
	out := map[string]string{
		"header and keys, as reviewed": "version=1\n[" + strings.Repeat("a.", 1000) + "a]\n" + keys(5000, "k%d=1\n"),
		"nested inline":                "version=1\na=" + strings.Repeat("{a=", maxOpens-1) + "1" + strings.Repeat("}", maxOpens-1),
		"long values":                  "version=1\n[env]\nA=\"" + strings.Repeat("x", MaxBytes-40) + "\"",
		"build args":                   "version=1\n[build.args]\n" + keys(maxKeys-1, "A%d=\"\"\n"),
		"long quoted key":              "version=1\n[env]\n\"" + strings.Repeat("q", 50000) + "\"=\"\"\n" + keys(900, "A%d=\"\"\n"),
		"long quoted table":            "version=1\n[\"" + strings.Repeat("q", 50000) + "\"]\n" + keys(900, "A%d=1\n"),
		// The first line, so that what is put before it stands right before the header.
		"long quoted first table":  "[\"" + strings.Repeat("q", 55000) + "\"]\n" + keys(maxKeys-1, "A%d=1\n"),
		"long quoted inline table": "version=1\n\"" + strings.Repeat("q", 50000) + "\"={" + strings.TrimSuffix(keys(900, "A%d=1,"), ",") + "}",
	}
	// Depth times keys at the product's bound, in every form.
	for _, depth := range []int{2, 8, 16, 32, 64, 120, 128, 250, 256} {
		n := min(maxProduct/(depth+2), maxKeys) - 2
		name := strings.Repeat("a.", depth-1) + "a"
		if len(name) < maxHeader-4 {
			out[fmt.Sprintf("header %d", depth)] = "version=1\n[" + name + "]\n" + keys(n, "k%d=1\n")
			out[fmt.Sprintf("array of tables %d", depth)] = "version=1\n" + keys(min(n, 200), "[["+name+"]]\nk%d=1\n")
		}
		out[fmt.Sprintf("dotted keys %d", depth)] = "version=1\n" + keys(min(n, maxDots/depth), "p%d."+name+"=1\n")
		out[fmt.Sprintf("inline %d", depth)] = "version=1\n" + name + "={" + strings.TrimSuffix(keys(n, "k%d=1,"), ",") + "}"
		// Names as long as a key and the file allow: nested inline tables, each one its own.
		long := strings.Repeat("n", max(1, min(maxName-2, (MaxBytes-n*10)/depth-4)))
		levels := min(depth, maxOpens-1)
		out[fmt.Sprintf("long names %d", depth)] = "version=1\n" + long + "=" + strings.Repeat("{"+long+"=", levels-1) + "{" + strings.TrimSuffix(keys(n, "k%d=1,"), ",") + "}" + strings.Repeat("}", levels-1)
	}
	return out
}

// The worst files within the bounds are read in moments and with little memory.
func TestReadStaysSmall(t *testing.T) {
	var worstHeap uint64
	var worstTime time.Duration
	var heapAt, timeAt string
	for name, in := range hostile() {
		if len(in) > MaxBytes {
			in = in[:MaxBytes]
		}
		heap, d := measure(func() { _, _ = Read([]byte(in), Options{}) })
		if heap > worstHeap {
			worstHeap, heapAt = heap, name
		}
		if d > worstTime {
			worstTime, timeAt = d, name
		}
	}
	t.Logf("worst peak heap %d MB (%s), worst time %v (%s)", worstHeap>>20, heapAt, worstTime, timeAt)
	if worstHeap > 64<<20 || worstTime > 3*time.Second {
		t.Errorf("too much: %d MB, %v", worstHeap>>20, worstTime)
	}
}

// measure returns how far the heap rose while f ran, looked at all the time.
func measure(f func()) (uint64, time.Duration) {
	defer debug.SetGCPercent(debug.SetGCPercent(20))
	runtime.GC()
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(sample)
	base := sample[0].Value.Uint64()
	stop, peak := make(chan struct{}), make(chan uint64)
	go func() {
		s := []metrics.Sample{{Name: sample[0].Name}}
		var top uint64
		for {
			metrics.Read(s)
			top = max(top, s[0].Value.Uint64())
			select {
			case <-stop:
				peak <- top
				return
			case <-time.After(50 * time.Microsecond):
			}
		}
	}()
	start := time.Now()
	f()
	d := time.Since(start)
	close(stop)
	top := <-peak
	return top - min(top, base), d
}

func FuzzRead(f *testing.F) {
	f.Add(full)
	for _, in := range hostile() {
		f.Add(in)
	}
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

// What a string or a comment holds neither hides what follows nor counts, and no way of
// writing a line hides a table's header.
func TestWhatTheCheckSees(t *testing.T) {
	long := strings.Repeat("K", maxName+1)
	header := "[" + strings.Repeat("a.", maxHeader/2) + "a]"
	for _, in := range []string{
		"a=\"\"\"x\"\"\"\"\n" + long + "=1", "a='''x'''''\n" + long + "=1", "a=\"\\\"\"\n" + long + "=1", "#\"\"\"\n" + long + "=1",
		"a=1\n" + header, "a=1\r\n" + header, "a=1\n \t " + header, "a=\"\"\"\n[\"\"\"\n" + header, "a=[\n'''\n]''']\n" + header, "a=1 # [\n" + header,
	} {
		if err := tooCostly(in); err == nil {
			t.Errorf("%.30q was let through", in)
		}
	}
	for _, mark := range []string{"\ufeff", "\ufeff\ufeff"} {
		var e *Error
		if _, err := Read([]byte(mark+header+"\nx=1"), Options{}); !errors.As(err, &e) || e.Msg != "a table's name is too long" {
			t.Errorf("%q: %v", mark, err)
		}
	}
	json := strings.Repeat(`[{"a.b":{"c":[1]}},"x=y"]`+"\n", 150)
	for _, in := range []string{
		"A=\"\"\"\n" + json + "\"\"\"", "A='''\n" + json + "'''", "A='[" + strings.Repeat("{}", 400) + "]'", "A=\"x\" # " + strings.Repeat("[{.=", 500),
	} {
		if _, err := Read([]byte("version=1\n[env]\n"+in), Options{}); err != nil {
			t.Errorf("%.30q: %v", in, err)
		}
	}
}

// No file within the size limit, however written, makes the reader hold much or take long.
func FuzzReadIsBounded(f *testing.F) {
	fuzzing := flag.Lookup("test.fuzz").Value.String() != ""
	for name, in := range hostile() {
		// What comes first can only hide what the check before the parser refuses. An ordinary
		// run tries that; TestReadStaysSmall has every shape. Fuzzing starts from all of them.
		if !fuzzing && !strings.HasPrefix(name, "long quoted") && !strings.HasPrefix(name, "header and keys") {
			continue
		}
		for _, before := range []string{"", "\ufeff", "\r\n \t", "a=\"\"\"\n\"\"\"\"\n", "#'''\n"} {
			f.Add(before + in)
		}
	}
	f.Fuzz(func(t *testing.T, in string) {
		in = in[:min(len(in), MaxBytes)]
		heap, d := measure(func() { _, _ = Read([]byte(in), Options{}) })
		if heap > 64<<20 || d > 5*time.Second {
			t.Errorf("%d MB, %v for %d bytes: %.200q", heap>>20, d, len(in), in)
		}
	})
}

func TestPeek(t *testing.T) {
	for in, want := range map[string]struct {
		dockerfile string
		port       int
	}{"": {}, "[app]\nport = 3000": {"", 3000}, "[build]\ndockerfile = \"docker/Dockerfile\"": {"docker/Dockerfile", 0}} {
		if got, port, err := Peek([]byte(in)); err != nil || got != want.dockerfile || port != want.port {
			t.Errorf("%q: %q %d %v", in, got, port, err)
		}
	}
	for _, in := range []string{"[build", "[build]\ndockerfile = \"../up\"", "[build]\ndockerfile = \"/etc/passwd\"", strings.Repeat("#", MaxBytes+1)} {
		if got, _, err := Peek([]byte(in)); err == nil {
			t.Errorf("%.20q: %q was taken", in, got)
		}
	}
}

// The reference check of a command quotes what is between the brackets; the file's is not repeated.
func TestABadReferenceDoesNotQuoteTheFile(t *testing.T) {
	for _, text := range []string{
		"[app]\ncommand = [\"a\", \"$(hunter2-value)\"]\n",
		"[processes.worker]\ncommand = [\"a\", \"$(hunter2-value\"]\n",
	} {
		_, err := Read([]byte("version = 1\n"+text), Options{})
		if err == nil || !strings.Contains(err.Error(), "argument 2") || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%v", err)
		}
	}
	// A command around a deploy is not expanded: a shell's own $( ) stays allowed.
	if _, err := Read([]byte("version = 1\n[deploy]\nbefore = { command = [\"sh\", \"-c\", \"echo $(date -u)\"] }\n"), Options{}); err != nil {
		t.Error(err)
	}
}

// testdata/stored-v1*.toml use every key of version 1, at the edges of what is allowed. A
// stored file is read again at each redeploy and scheduled job, so it has to stay readable.
// Never edit those files: change the rule so that it holds for new files only.
func TestAStoredFileOfVersion1StaysReadable(t *testing.T) {
	read := func(name string) File {
		t.Helper()
		data, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := Read(data, Options{Stored: true})
		if err != nil {
			t.Fatal(name, err)
		}
		return f
	}
	f, site := read("stored-v1.toml"), read("stored-v1-static.toml")
	if site.Static == nil || site.Static.SPA == nil {
		t.Fatalf("%+v", site)
	}
	f.Static = site.Static
	// A key that File gains has to be added to the files.
	var unset func(path string, v reflect.Value)
	unset = func(path string, v reflect.Value) {
		if v.Kind() == reflect.Struct {
			for i := range v.NumField() {
				unset(path+"."+v.Type().Field(i).Name, v.Field(i))
			}
			return
		}
		if v.IsZero() {
			t.Errorf("%s is not set by the files", path)
		}
		if v.Kind() == reflect.Pointer && v.Elem().Kind() == reflect.Struct {
			unset(path, v.Elem())
		}
	}
	unset("File", reflect.ValueOf(f))
}
