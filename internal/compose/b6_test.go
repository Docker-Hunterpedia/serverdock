package compose

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// wordCases are command strings as the integration test also gives them to Compose.
var wordCases = map[string][]string{
	`nginx -g "daemon off;"`:               {"nginx", "-g", "daemon off;"},
	`sh -c 'echo "a b" x\y' --p="q r"s ''`: {"sh", "-c", `echo "a b" x\y`, "--p=q rs", ""},
	`a "x\ny\\ \"q\" \z" b\ c 'd\e' f\ng`:  {"a", "x\ny\\ \"q\" z", "b c", `d\e`, "f\ng"},
	"a\t\tb\n c  ":                         {"a", "b", "c"},
	`run $(NAME) "$(B)" x$(C)y`:            {"run", "$(NAME)", "$(B)", "x$(C)y"},
	`a b#c 'd#' "#e" \#f`:                  {"a", "b#c", "d#", "#e", "#f"},
	`a "" '' b=""`:                         {"a", "", "", "b="},
	`a ';&|<>()' "\t"`:                     {"a", ";&|<>()", "\t"},
}

func TestSplitWords(t *testing.T) {
	for in, want := range wordCases {
		if got, err := splitWords(in); err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: %q %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"a ; b", "a && b", "a|b", "a > f", "a < f", "a `b`", "(a)", "a )", "a $(b c)", "a $(", "a #b", "a ''#b"} {
		if got, err := splitWords(in); err != errShell {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{`a "b`, "a 'b", `a b\`} {
		if got, err := splitWords(in); err != errQuote {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
}

// A secret is not written into a command, however the string quotes it.
func TestQuotedCommandTakesNoSecret(t *testing.T) {
	refused(t, "services:\n  a:\n    image: nginx:1\n    command: run \"--pw=${PW}\"\n", "services.a.command", "secret variable",
		Var{Name: "PW", Value: "secretsecret", Secret: true})
}

const envStack = `
services:
  web:
    image: nginx:1.27
    env_file: [./.env, more.env]
    environment: {WINS: environment, BARE: null}
  worker:
    image: nginx:1.27
    env_file: .env
  cache:
    image: redis:7
`

func envFiles() []EnvFile {
	return []EnvFile{
		{Path: ".env", Vars: []Var{{Name: "ONLY", Value: "a"}, {Name: "BOTH", Value: "a"}, {Name: "WINS", Value: "a"}, {Name: "BARE", Value: "a"},
			{Name: "TOKEN", Value: "hunter2hunter2", Secret: true}}},
		{Path: "more.env", Vars: []Var{{Name: "BOTH", Value: "b"}}},
	}
}

func envOf(s Service) map[string]EnvVar {
	out := map[string]EnvVar{}
	for _, e := range s.Env {
		out[e.Name] = e
	}
	return out
}

func TestPastedEnvFiles(t *testing.T) {
	st, err := Load(Inline(envStack), "shop", []Var{{Name: "BARE", Value: "request"}}, envFiles()...)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]Service{}
	for _, s := range st.Services {
		by[s.Name] = s
	}
	web, worker := envOf(by["web"]), envOf(by["worker"])
	for name, want := range map[string]string{"ONLY": "a", "BOTH": "b", "WINS": "environment", "BARE": "request", "TOKEN": "hunter2hunter2"} {
		if web[name].Value != want {
			t.Errorf("web %s: %q, want %q", name, web[name].Value, want)
		}
	}
	if !web["TOKEN"].Secret || web["ONLY"].Secret {
		t.Error("the secret flag is not kept")
	}
	if worker["BOTH"].Value != "a" || worker["WINS"].Value != "a" {
		t.Errorf("worker: %v", worker)
	}
	if len(by["cache"].Env) != 0 {
		t.Errorf("a service that names no file got variables: %v", by["cache"].Env)
	}
	// A name without a value under environment wins too: the file's is not used.
	st, err = Load(Inline(envStack), "shop", nil, envFiles()...)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range st.Services {
		if _, ok := envOf(s)["BARE"]; ok && s.Name == "web" {
			t.Error("web BARE comes from the file")
		}
	}
	// Pasted values fill nothing into ${...}, and a $ in them is said to stay.
	st, err = Load(Inline("services:\n  a:\n    image: \"nginx:${TAG-1.27}\"\n    env_file: .env\n"), "shop", nil,
		EnvFile{Path: ".env", Vars: []Var{{Name: "TAG", Value: "9"}, {Name: "P", Value: "x$TAG"}}})
	if err != nil {
		t.Fatal(err)
	}
	if st.Services[0].Image != "nginx:1.27" || envOf(st.Services[0])["P"].Value != "x$TAG" {
		t.Errorf("%+v", st.Services[0])
	}
	if !slices.ContainsFunc(st.Notes, func(n Note) bool { return n.Path == "env_file..env.P" }) {
		t.Errorf("%v", st.Notes)
	}
}

func TestPastedEnvFilesRefused(t *testing.T) {
	const file = "services:\n  a:\n    image: nginx:1\n    env_file: .env\n"
	for want, f := range map[string]EnvFile{
		"no service of the file names this": {Path: "other.env"},
		"at least":                          {Path: ".env", Vars: []Var{{Name: "S", Value: "short", Secret: true}}},
		"reserved":                          {Path: ".env", Vars: []Var{{Name: "SD_X", Value: "1"}}},
		"needs the name":                    {Path: ""},
	} {
		_, err := Load(Inline(file), "shop", nil, f)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "short") && want != "at least" {
			t.Errorf("%s: %v", want, err)
		}
	}
	long := strings.Repeat("x", 300)
	refused(t, "services:\n  a:\n    image: nginx:1\n    env_file: "+long+"\n", "services.a.env_file", "not a file name")
	refused(t, "services:\n  a:\n    image: nginx:1\n    env_file: [["+"x]]\n", "services.a.env_file[0]", "single value")
	refused(t, "services:\n  a:\n    image: nginx:1\n    env_file: [{required: false}]\n", "services.a.env_file[0]", "needs a path")
	for name, in := range map[string]StackIn{
		"a file twice":     {EnvFiles: []EnvFileIn{{Path: ".env"}, {Path: "./.env"}}},
		"a variable twice": {EnvFiles: []EnvFileIn{{Path: ".env", Variables: []VarIn{{Name: "A"}, {Name: "A"}}}}},
		"too much":         {EnvFiles: []EnvFileIn{{Path: ".env", Variables: []VarIn{{Name: "A", Value: strings.Repeat("x", maxPastedBytes)}}}}},
	} {
		in.Project, in.File = "shop", file
		if err := in.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func pasted(file string, files map[string][]map[string]any) map[string]any {
	in := stack(file)
	list := []map[string]any{}
	for path, vars := range files {
		list = append(list, map[string]any{"path": path, "variables": vars})
	}
	in["env_files"] = list
	return in
}

// A new service needs the required file; an app that exists keeps what it has without it.
func TestEnvFileOnApply(t *testing.T) {
	const file = "services:\n  web:\n    image: nginx:1.27\n    env_file: .env\n    environment: {PLAIN: x}\n"
	g := newRig(t)
	out := g.must("compose.check", stack(file)).(CheckOut)
	if out.OK || len(out.EnvFiles) != 1 || out.EnvFiles[0].Path != ".env" || !out.EnvFiles[0].Required || !slices.Equal(out.EnvFiles[0].Services, []string{"web"}) {
		t.Fatalf("%+v", out)
	}
	if len(out.Problems) != 1 || out.Problems[0].Path != "env_file..env" || !strings.Contains(out.Problems[0].Reason, "paste its lines") {
		t.Fatalf("%+v", out.Problems)
	}
	if _, err := g.call(admin(), "compose.deploy", stack(file)); err == nil {
		t.Fatal("created without the file")
	}
	files := map[string][]map[string]any{".env": {{"name": "TOKEN", "value": "hunter2hunter2", "secret": true}, {"name": "A", "value": "1"}}}
	chk := g.check(pasted(file, files))
	if _, err := g.apply(pasted(file, files), UseFile); err != nil {
		t.Fatal(err)
	}
	if g.env("shop/web", "TOKEN") != "hunter2hunter2" || g.env("shop/web", "A") != "1" {
		t.Fatal("the pasted variables are not on the app")
	}

	again := g.check(stack(file))
	equal(t, changes(again), "web env.A keep", "web env.TOKEN keep")
	for _, c := range again.Services[0].Changes {
		if c.Note != ".env was not pasted; the app keeps its own" || !slices.Equal(c.Options, []string{UseKeep, UseFile}) {
			t.Errorf("%+v", c)
		}
	}
	b, _ := json.Marshal([]any{chk, again})
	var audit string
	if err := g.st.R.QueryRow(`SELECT group_concat(args_json, '|') FROM audit_log`).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b)+audit, "hunter2") {
		t.Fatal("a pasted secret is shown or recorded")
	}
	if !strings.Contains(audit, "env_file_names") || !strings.Contains(audit, `"TOKEN"`) {
		t.Errorf("the names are not recorded: %s", audit)
	}
	if _, err := g.apply(stack(file), UseKeep); err != nil {
		t.Fatal(err)
	}
	if g.env("shop/web", "TOKEN") != "hunter2hunter2" || g.env("shop/web", "A") != "1" {
		t.Fatal("an apply without the file changed the app's variables")
	}
	// The record still knows what the file said: pasting it again asks nothing.
	equal(t, changes(g.check(pasted(file, files))))

	// Removing them is a choice.
	in := stack(file)
	chk = g.check(in)
	in["digest"], in["choices"] = chk.Digest, []Choice{{Service: "web", Setting: "env.A", Use: UseFile}}
	g.must("compose.deploy", in)
	if g.env("shop/web", "A") != "" || g.env("shop/web", "TOKEN") != "hunter2hunter2" {
		t.Fatal("the choice is not what happened")
	}
}

// What cannot be said of a stack without its file is not guessed: a deleted service is not
// created empty, and an optional file asks for nothing.
func TestEnvFileMissingElsewhere(t *testing.T) {
	const file = "services:\n  web:\n    image: nginx:1.27\n    env_file: .env\n  db:\n    image: redis:7\n    env_file: {path: opt.env, required: false}\n"
	g := newRig(t)
	files := map[string][]map[string]any{".env": {{"name": "A", "value": "1"}}}
	if _, err := g.apply(pasted(file, files), UseFile); err != nil {
		t.Fatal(err)
	}
	g.sql(`DELETE FROM services WHERE name = 'web'`)
	chk := g.check(stack(file))
	c := change1(t, chk, sService)
	if !slices.Equal(c.Options, []string{UseKeep}) || !strings.Contains(c.Note, "paste .env") {
		t.Fatalf("%+v", c)
	}
	if !slices.ContainsFunc(chk.Notes, func(n Note) bool { return strings.Contains(n.Text, "opt.env was not pasted") }) {
		t.Errorf("%v", chk.Notes)
	}
}

func TestSmallFormsOfB6(t *testing.T) {
	st := mustLoad(t, "services:\n  a:\n    image: nginx:1\n    volumes: [\"d:/data/:Z,rw\"]\nvolumes:\n  d:\n")
	if v := st.Services[0].Volumes[0]; v.Target != "/data" || v.ReadOnly {
		t.Errorf("%+v", v)
	}
	for _, target := range []string{"/x/../proc", "/sys/", "/a/..", "//dev//shm"} {
		refused(t, "services:\n  a:\n    image: nginx:1\n    volumes: [\"d:"+target+"\"]\nvolumes:\n  d:\n", "services.a.volumes[0]", "the target")
	}
	refused(t, "services:\n  a:\n    image: nginx:1\n    volumes: [\"d:/d:ro,rw\"]\nvolumes:\n  d:\n", "services.a.volumes[0]", "once")
	refused(t, "services:\n  a:\n    image: nginx:1\n    volumes: [\"d:/d:z,nocopy\"]\nvolumes:\n  d:\n", "services.a.volumes[0]", "nocopy")
	refused(t, "services:\n  my_db:\n    image: nginx:1\n", "services.my_db", "rename it and every place that names it")
}

// succeed makes every queued deploy of the rig the live, succeeded one.
func (g *rig) succeed(names ...string) {
	for _, name := range names {
		g.sql(`UPDATE deploys SET status = 'succeeded' WHERE service_id = (SELECT id FROM services WHERE name = ?)`, name)
		g.sql(`UPDATE services SET active_deploy_id = (SELECT max(id) FROM deploys WHERE service_id = services.id) WHERE name = ?`, name)
		g.sql(`UPDATE jobs SET state = 'succeeded' WHERE lock_key = 'service:' || (SELECT id FROM services WHERE name = ?)`, name)
	}
}

const waiting = `
services:
  db:
    image: redis:7
  web:
    image: nginx:1.27
    depends_on: [db]
  worker:
    image: nginx:1.27
    depends_on: [web]
  other:
    image: nginx:1.27
`

func deployed(t *testing.T, out DeployOut) []string {
	t.Helper()
	got := []string{}
	for _, s := range out.Services {
		what := s.Note
		if s.Job != 0 {
			what = "queued"
		}
		got = append(got, strings.TrimPrefix(s.Service, "shop/")+": "+what)
	}
	slices.Sort(got)
	return got
}

func deployNow(g *rig, file string) DeployOut {
	g.t.Helper()
	in := stack(file)
	in["deploy"] = true
	chk := g.check(in)
	in["digest"] = chk.Digest
	out := g.must("compose.deploy", in).(DeployOut)
	return out
}

// A service that runs what it should is not deployed again, and what waits for it starts.
func TestOnlyWhatChangedIsDeployed(t *testing.T) {
	g := newRig(t)
	equal(t, deployed(t, deployNow(g, waiting)), "db: queued", "other: queued", "web: queued", "worker: queued")
	g.succeed("db", "web", "worker", "other")
	out := deployNow(g, waiting)
	equal(t, deployed(t, out), "db: already up to date", "other: already up to date", "web: already up to date", "worker: already up to date")
	if out.Notice != "Saved. Nothing to deploy: every service is already up to date." {
		t.Error(out.Notice)
	}
	out = deployNow(g, strings.Replace(waiting, "nginx:1.27\n    depends_on: [web]", "nginx:1.28\n    depends_on: [web]", 1))
	equal(t, deployed(t, out), "db: already up to date", "other: already up to date", "web: already up to date", "worker: queued")
	// What was saved and never deployed is still deployed: the same file again.
	out = deployNow(g, strings.Replace(waiting, "nginx:1.27\n    depends_on: [web]", "nginx:1.28\n    depends_on: [web]", 1))
	equal(t, deployed(t, out), "db: already up to date", "other: already up to date", "web: already up to date", "worker: queued")
}

// A follower of an unchanged service still waits for what that one would have waited for.
func TestAnUnchangedServiceInTheMiddleDoesNotCutTheChain(t *testing.T) {
	g := newRig(t)
	deployNow(g, waiting)
	g.succeed("db", "web", "worker", "other")
	changed := strings.NewReplacer("redis:7", "redis:8", "nginx:1.27\n    depends_on: [web]", "nginx:1.28\n    depends_on: [web]").Replace(waiting)
	out := deployNow(g, changed)
	equal(t, deployed(t, out), "db: queued", "other: already up to date", "web: already up to date", "worker: queued")
	jobOf := map[string]int64{}
	for _, svc := range out.Services {
		jobOf[svc.Service] = svc.Job
	}
	var n int
	if err := g.st.R.QueryRow(`SELECT count(*) FROM job_waits WHERE job_id = ? AND after_job_id = ?`, jobOf["shop/worker"], jobOf["shop/db"]).Scan(&n); err != nil || n != 1 {
		t.Fatal("the worker does not wait for the database", n, err)
	}
}

// One refused deploy leaves out that service and those that depend on it, nothing else.
func TestARefusedDeployStopsOnlyItsFollowers(t *testing.T) {
	g := newRig(t)
	g.reg.SetGuard(func(_ context.Context, name string, in any) error {
		if name == "services.deploy" && in.(deploy.ServiceDeployIn).Service == "shop/db" {
			return actions.Conflict("the data is being switched")
		}
		return nil
	})
	out := deployNow(g, waiting)
	equal(t, deployed(t, out), "db: not deployed: the data is being switched", "other: queued",
		"web: not started: shop/db did not succeed", "worker: not started: shop/web did not succeed")
	if !strings.Contains(out.Notice, "Not every service") {
		t.Error(out.Notice)
	}
}

// An apply finishes when the browser leaves, and a second one does not mix into it.
func TestAnApplyFinishesAloneAndAlone(t *testing.T) {
	g := newRig(t)
	const file = "services:\n  a:\n    image: nginx:1.27\n  b:\n    image: nginx:1.27\n    command: [run]\n    depends_on: [a]\n"
	ctx, leave := context.WithCancel(context.Background())
	var second error
	g.reg.SetGuard(func(_ context.Context, name string, _ any) error {
		if name == "services.set_command" {
			leave()
			_, second = g.call(admin(), "compose.deploy", stack(file))
		}
		return nil
	})
	raw, err := json.Marshal(map[string]any{"project": "shop", "file": file, "deploy": true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.reg.Invoke(ctx, admin(), "compose.deploy", raw, actions.Options{}); err != nil {
		t.Fatal(err)
	}
	if second == nil || !strings.Contains(second.Error(), "another file is being applied to this project") {
		t.Fatal("the second apply was not refused: ", second)
	}
	if got := g.get("shop/b").Command; !slices.Equal(got, []string{"run"}) {
		t.Fatal(got)
	}
	var queued int
	if err := g.st.R.QueryRow(`SELECT count(*) FROM deploys`).Scan(&queued); err != nil || queued != 2 {
		t.Fatal(queued, err)
	}
	equal(t, changes(g.check(stack(file))))
	// The lock is given back.
	g.reg.SetGuard(func(context.Context, string, any) error { return nil })
}

// A crash right after a new service was made leaves it with its volumes.
func TestVolumesAreSetRightAfterCreate(t *testing.T) {
	g := newRig(t)
	var ran []string
	g.reg.SetGuard(func(_ context.Context, name string, _ any) error {
		if strings.HasPrefix(name, "services.") {
			ran = append(ran, name)
		}
		return nil
	})
	g.must("compose.deploy", stack("services:\n  a:\n    image: nginx:1.27\n    command: [run]\n    user: \"1000\"\n    volumes: [\"d:/data\"]\nvolumes:\n  d:\n"))
	if i := slices.Index(ran, "services.create"); i < 0 || ran[i+1] != "services.set_volumes" {
		t.Fatal(ran)
	}
}

// A file never takes secrecy away: not a second paste without the flag, not a typed variable.
func TestSecrecyIsNeverTakenAway(t *testing.T) {
	const file = "services:\n  web:\n    image: nginx:1.27\n    env_file: .env\n    environment: {TYPED: \"${TYPED}\"}\n"
	g := newRig(t)
	with := func(secret bool, url string) map[string]any {
		in := pasted(file, map[string][]map[string]any{".env": {{"name": "MAIL_URL", "value": url, "secret": secret}}})
		in["variables"] = []map[string]any{{"name": "TYPED", "value": "typedsecret1", "secret": secret}}
		return in
	}
	if _, err := g.apply(with(true, "smtp://u:hunter2@h"), UseFile); err != nil {
		t.Fatal(err)
	}
	again := g.check(with(false, "smtp://u:hunter2@h"))
	equal(t, changes(again))
	b, _ := json.Marshal(again)
	if strings.Contains(string(b), "hunter2") || strings.Contains(string(b), "typedsecret") || !strings.Contains(string(b), "stays secret") {
		t.Fatal(string(b))
	}
	// Another value is still secret, after the apply too.
	out := g.check(with(false, "smtp://u:hunter3@h"))
	if c := change1(t, out, "env.MAIL_URL"); !c.Secret || c.App+c.File != "" {
		t.Fatalf("%+v", c)
	}
	if _, err := g.apply(with(false, "smtp://u:hunter3@h"), UseFile); err != nil {
		t.Fatal(err)
	}
	for _, v := range g.must("services.env_get", map[string]any{"service": "shop/web"}).(deploy.EnvGetOut).Vars {
		if !v.Secret || v.Value != nil && *v.Value != "" {
			t.Errorf("%s is not secret: %+v", v.Name, v)
		}
	}
	// Too short to be kept secret is said, not saved as plain.
	short := g.must("compose.check", with(false, "short")).(CheckOut)
	if short.OK || !strings.Contains(short.Problems[0].Reason, "stays secret") {
		t.Fatalf("%+v", short)
	}
	// Empty holds nothing: it is said to be empty, and may be applied.
	empty := g.check(with(false, ""))
	if c := change1(t, empty, "env.MAIL_URL"); c.Note != "empty in the file" {
		t.Fatalf("%+v", c)
	}
}

func TestABadNameIsNeitherEchoedNorRecorded(t *testing.T) {
	g := newRig(t)
	const file = "services:\n  web:\n    image: nginx:1.27\n    env_file: .env\n"
	line := []map[string]any{{"name": "DB_PASSWORD=hunter2hunter2", "value": ""}}
	typed := stack(file)
	typed["variables"] = line
	for _, in := range []map[string]any{pasted(file, map[string][]map[string]any{".env": line}), typed} {
		for _, action := range []string{"compose.check", "compose.deploy"} {
			if _, err := g.call(admin(), action, in); err == nil || strings.Contains(err.Error(), "hunter2") {
				t.Fatal(action, err)
			}
		}
	}
	var audit string
	if err := g.st.R.QueryRow(`SELECT coalesce(group_concat(target || args_json, '|'), '') FROM audit_log`).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(audit, "hunter2") {
		t.Fatal("the audit log holds the value")
	}
}

func TestOneMountForEachTarget(t *testing.T) {
	refused(t, "services:\n  a:\n    image: nginx:1\n    volumes: [\"d:/data\", \"e:/data/./\"]\nvolumes:\n  d:\n  e:\n", "services.a.volumes[1]", "mounted twice")
}

// The same table as web/scripts/secretname.test.mjs.
func TestSecretNames(t *testing.T) {
	raw, err := os.ReadFile("testdata/secretnames.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Secret []string `json:"secret_names"`
		Plain  []string `json:"plain_names"`
	}
	if err := json.Unmarshal(raw, &table); err != nil || len(table.Secret) < 5 || len(table.Plain) < 3 {
		t.Fatal(err)
	}
	for _, n := range table.Secret {
		if !secretName().MatchString(n) {
			t.Error("not taken for a secret:", n)
		}
	}
	for _, n := range table.Plain {
		if secretName().MatchString(n) {
			t.Error("taken for a secret:", n)
		}
	}
}

// What a sealed record holds can be looked for elsewhere, as it was written there.
func TestRecordTextsOfASavedRecord(t *testing.T) {
	const file = `
services:
  web:
    image: nginx:1.27
    environment: {PASSWORD: "${PW}"}
    command: [run, --token, command-argument-1]
    entrypoint: [/bin/entry-argument-1]
    healthcheck: {test: [CMD, check, check-argument-1], interval: 1m}
`
	g := newRig(t)
	in := stack(file)
	in["variables"] = []map[string]any{{"name": "PW", "value": "kept-file-password-1", "secret": true}}
	if _, err := g.apply(in, UseFile); err != nil {
		t.Fatal(err)
	}
	var pid int64
	var ct []byte
	if err := g.st.R.QueryRow(`SELECT project_id, applied FROM compose_stacks`).Scan(&pid, &ct); err != nil {
		t.Fatal(err)
	}
	pt, err := g.box.Open(appliedAAD(pid), ct)
	if err != nil {
		t.Fatal(err)
	}
	texts, err := RecordTexts(pt)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"kept-file-password-1", "command-argument-1", "/bin/entry-argument-1", "check-argument-1"} {
		if !slices.Contains(texts, want) {
			t.Errorf("%s is not among %q", want, texts)
		}
	}
	if _, err := RecordTexts([]byte(`{"v":9}`)); err == nil {
		t.Error("another version was read")
	}
}

const mailFile = `
services:
  web:
    image: nginx:1.27
    environment: {MAIL_URL: "${MAIL_URL}"}
`

func mail(value string, secret bool) map[string]any {
	in := stack(mailFile)
	in["variables"] = []any{map[string]any{"name": "MAIL_URL", "value": value, "secret": secret}}
	return in
}

// mailVar is MAIL_URL as services.env_get shows it.
func (g *rig) mailVar() string {
	g.t.Helper()
	for _, v := range g.must("services.env_get", map[string]any{"service": "shop/web"}).(deploy.EnvGetOut).Vars {
		if v.Name == "MAIL_URL" {
			value := "hidden"
			if v.Value != nil {
				value = *v.Value
			}
			return fmt.Sprintf("secret=%v value=%s", v.Secret, value)
		}
	}
	return "absent"
}

// secretAgain applies a value without the flag and holds the check and env_get to hiding it.
func (g *rig) secretAgain() {
	g.t.Helper()
	const next = "next-password-0001"
	chk := g.check(mail(next, false))
	b, _ := json.Marshal(chk)
	if strings.Contains(string(b), next) || !strings.Contains(string(b), "stays secret") {
		g.t.Fatalf("%s", b)
	}
	if _, err := g.apply(mail(next, false), UseFile); err != nil {
		g.t.Fatal(err)
	}
	if got := g.mailVar(); got != "secret=true value=hidden" || g.env("shop/web", "MAIL_URL") != next {
		g.t.Fatal(got)
	}
}

func TestSecrecySurvivesAnEmptyValue(t *testing.T) {
	g := newRig(t)
	if _, err := g.apply(mail("first-password-0001", true), UseFile); err != nil {
		t.Fatal(err)
	}
	if _, err := g.apply(mail("", false), UseFile); err != nil {
		t.Fatal(err)
	}
	// The same empty value again is no change.
	equal(t, changes(g.check(mail("", false))))
	if _, err := g.apply(mail("", false), UseFile); err != nil {
		t.Fatal(err)
	}
	equal(t, changes(g.check(mail("", false))))
	g.secretAgain()
}

func TestSecrecySurvivesAVariableThatLeftTheFile(t *testing.T) {
	g := newRig(t)
	if _, err := g.apply(mail("first-password-0001", true), UseFile); err != nil {
		t.Fatal(err)
	}
	if _, err := g.apply(stack("services:\n  web:\n    image: nginx:1.27\n"), UseFile); err != nil {
		t.Fatal(err)
	}
	if got := g.mailVar(); got != "absent" {
		t.Fatal(got)
	}
	g.secretAgain()
}

// What a person made plain on the service page stays plain, and the empty value after it too.
func TestAValueMadePlainStaysPlain(t *testing.T) {
	g := newRig(t)
	if _, err := g.apply(mail("first-password-0001", true), UseFile); err != nil {
		t.Fatal(err)
	}
	env := g.must("services.env_get", map[string]any{"service": "shop/web"}).(deploy.EnvGetOut)
	g.must("services.env_set", map[string]any{"service": "shop/web", "base_version": env.Version, "vars": []any{map[string]any{"name": "MAIL_URL", "value": "no-secret-here", "secret": false}}})
	if _, err := g.apply(mail("first-password-0001", true), UseKeep); err != nil {
		t.Fatal(err)
	}
	if got := g.mailVar(); got != "secret=false value=no-secret-here" {
		t.Fatal(got)
	}
}

// A record written before the mark was kept: what it and the app still say is used.
func TestARecordWithoutTheMark(t *testing.T) {
	g := newRig(t)
	if _, err := g.apply(mail("first-password-0001", true), UseFile); err != nil {
		t.Fatal(err)
	}
	// Such a record has the value with its flag and no list of names.
	var pid int64
	var ct []byte
	if err := g.st.R.QueryRow(`SELECT project_id, applied FROM compose_stacks`).Scan(&pid, &ct); err != nil {
		t.Fatal(err)
	}
	pt, err := g.box.Open(appliedAAD(pid), ct)
	if err != nil {
		t.Fatal(err)
	}
	var doc appliedDoc
	if err := json.Unmarshal(pt, &doc); err != nil {
		t.Fatal(err)
	}
	doc.Services["web"].Secret = nil
	pt, _ = json.Marshal(doc)
	if ct, err = g.box.Seal(appliedAAD(pid), pt); err != nil {
		t.Fatal(err)
	}
	g.sql(`UPDATE compose_stacks SET applied = ?`, ct)
	if _, err := g.apply(mail("", false), UseFile); err != nil {
		t.Fatal(err)
	}
	g.secretAgain()
}

// check says what compose.check says about MAIL_URL without the flag.
func (g *rig) mailNotes(value string) string {
	g.t.Helper()
	return noteAt(g.check(mail(value, false)), "services.web.environment.MAIL_URL")
}

// Where the app holds a plain value, the app decides: nothing says otherwise.
func TestAPlainValueOnTheAppIsNotCalledSecret(t *testing.T) {
	g := newRig(t)
	if _, err := g.apply(mail("first-password-0001", true), UseFile); err != nil {
		t.Fatal(err)
	}
	env := g.must("services.env_get", map[string]any{"service": "shop/web"}).(deploy.EnvGetOut)
	g.must("services.env_set", map[string]any{"service": "shop/web", "base_version": env.Version, "vars": []any{map[string]any{"name": "MAIL_URL", "value": "no-secret-here", "secret": false}}})
	if note := g.mailNotes("first-password-0001"); note != "" {
		t.Fatal(note)
	}
	if _, err := g.apply(mail("first-password-0001", false), UseFile); err != nil {
		t.Fatal(err)
	}
	if got := g.mailVar(); got != "secret=false value=first-password-0001" {
		t.Fatal(got)
	}
}

// Without a value on the app only the record knows, and the note says that much.
func TestSecrecyKnownOnlyFromTheRecord(t *testing.T) {
	g := newRig(t)
	if _, err := g.apply(mail("first-password-0001", true), UseFile); err != nil {
		t.Fatal(err)
	}
	env := g.must("services.env_get", map[string]any{"service": "shop/web"}).(deploy.EnvGetOut)
	g.must("services.env_set", map[string]any{"service": "shop/web", "base_version": env.Version, "vars": []any{}})
	if note := g.mailNotes("next-password-0001"); note != "stays secret: it was secret before, and the app has no value now. To make it plain, give it a plain value on the service page" {
		t.Fatal(note)
	}
	g.secretAgain()
}

func TestSecrecyOfAServiceMadeAgain(t *testing.T) {
	g := newRig(t)
	if _, err := g.apply(mail("first-password-0001", true), UseFile); err != nil {
		t.Fatal(err)
	}
	g.sql(`DELETE FROM services WHERE name = 'web'`)
	if note := g.mailNotes("next-password-0001"); note != "stays secret: it was secret before, and there is no app now. To make it plain, give it a plain value on the service page once the service is made" {
		t.Fatal(note)
	}
	if _, err := g.apply(mail("next-password-0001", false), UseFile); err != nil {
		t.Fatal(err)
	}
	if got := g.mailVar(); got != "secret=true value=hidden" || g.env("shop/web", "MAIL_URL") != "next-password-0001" {
		t.Fatal(got)
	}
}
