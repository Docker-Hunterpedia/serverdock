package build

// Plan 0045, 45-D, with a fake buildctl: the two runs, the retry, and that no value of a
// secret reaches the plan run or an argument.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

const testSecretValue = "s3cret-value-of-the-build"

func railpackReq(t *testing.T) Request {
	r := req(t)
	r.Method = MethodRailpack
	r.BuildSecrets = []BuildSecret{{Name: "NPM_TOKEN", Value: testSecretValue}}
	r.SecretsMAC = func([]byte) string { return strings.Repeat("a", 64) }
	return r
}

func railpackRig(t *testing.T, status ...string) (*Builder, *fakeDocker) {
	b, f := previewRig(t)
	f.planStatus = status
	return b, f
}

// runsOf are the buildctl builds by what they do.
func runsOf(f *fakeDocker) (kinds []string, at map[string]int) {
	at = map[string]int{}
	for i, a := range f.execs {
		if len(a) < 4 || a[0] != "buildctl" || a[3] != "build" {
			continue
		}
		k := "build"
		if slices.Contains(a, "type=tar,dest=-") {
			k = "fetch"
		} else if slices.Contains(a, "type=local,dest="+planDir) {
			k = "plan"
		}
		kinds, at[k] = append(kinds, k), i
	}
	return kinds, at
}

func TestRailpackFetchesPlansAndBuilds(t *testing.T) {
	b, f := railpackRig(t, "0\n")
	r := railpackReq(t)
	r.Username, r.Token, r.ContextDir = "x-access-token", testToken, "web"
	if err := runReq(t, b, r); err != nil {
		t.Fatal(err)
	}
	kinds, at := runsOf(f)
	if strings.Join(kinds, " ") != "fetch plan build" {
		t.Fatalf("runs %v", kinds)
	}
	// The last thing written to the builder is the plan run's Dockerfile.
	dockerfile := string(f.stdin)
	if !strings.HasPrefix(dockerfile, "FROM "+RailpackImage+" AS plan\n") || !strings.Contains(dockerfile, `"--env","NPM_TOKEN=x"`) || strings.Contains(dockerfile, testSecretValue) {
		t.Fatalf("plan Dockerfile:\n%s", dockerfile)
	}
	if len(f.envs[at["plan"]]) != 0 {
		t.Fatalf("the plan run got variables: %v", f.envs[at["plan"]])
	}
	for _, a := range f.execs {
		if s := strings.Join(a, " "); strings.Contains(s, testSecretValue) || strings.Contains(s, testToken) {
			t.Fatalf("a secret is in a command: %v", a)
		}
	}
	got := strings.Join(f.execs[at["build"]], " ")
	for _, want := range []string{"--frontend gateway.v0", "--opt source=" + RailpackImage, "--local context=" + exportDir, "--local dockerfile=" + planDir,
		"--opt build-arg:cache-key=s7", "--source-policy-file " + policyFile, "--opt build-arg:secrets-hash=" + strings.Repeat("a", 64), "--output type=docker,name=" + r.Tag, "--secret id=NPM_TOKEN,env=SD_BUILD_SECRET_1"} {
		if !strings.Contains(got, want) {
			t.Errorf("the build run lacks %q: %s", want, got)
		}
	}
	if strings.Contains(got, "github") || strings.Join(f.envs[at["build"]], " ") != "SD_BUILD_SECRET_1="+testSecretValue {
		t.Fatalf("the build run: %s %v", got, f.envs[at["build"]])
	}
}

func TestRailpackRetriesAPassingFaultOnceAndSaysWhy(t *testing.T) {
	info := `{"success":false,"logs":[{"Level":"info","Msg":"noise"},{"Level":"error","Msg":"no start command was found"}]}`
	for name, c := range map[string]struct {
		status []string
		plans  int
		ok     bool
	}{
		"passes on the second try": {[]string{"75", "0"}, 2, true},
		"twice":                    {[]string{"75", "75"}, 2, false},
		"cannot be planned":        {[]string{"1"}, 1, false},
		"no exit code":             {[]string{""}, 1, false},
	} {
		b, f := railpackRig(t, c.status...)
		f.planInfo = info
		err := runReq(t, b, railpackReq(t))
		kinds, _ := runsOf(f)
		if f.planned != c.plans || (err == nil) != c.ok || slices.Contains(kinds, "build") != c.ok {
			t.Errorf("%s: %d plans, %v, %v", name, f.planned, kinds, err)
			continue
		}
		if !c.ok {
			got := failureOf(t, err)
			if got.Code != CodeBuild || got.Msg != "Railpack's plan run: no start command was found" {
				t.Errorf("%s: %q", name, got.Msg)
			}
		}
	}
}

func TestRailpackFailureNamesTheRun(t *testing.T) {
	b, f := railpackRig(t, "0")
	f.planCode = 1
	if got := failureOf(t, runReq(t, b, railpackReq(t))); !strings.HasPrefix(got.Msg, "Railpack's plan run: ") {
		t.Error(got.Msg)
	}
	b, f = railpackRig(t, "0")
	f.buildCode = 1
	if got := failureOf(t, runReq(t, b, railpackReq(t))); !strings.HasPrefix(got.Msg, "Railpack's build run: ") {
		t.Error(got.Msg)
	}
}

func TestRailpackRefusesWhatOnlyADockerfileTakes(t *testing.T) {
	for name, change := range map[string]func(*Request){
		"an upload":               func(r *Request) { r.Repo, r.Ref, r.Source = Repo{}, "", TarFile("x.tar") },
		"a folder":                func(r *Request) { r.Folder = "public" },
		"build arguments":         func(r *Request) { r.BuildArgs = map[string]string{"A": "1"} },
		"its own setting":         func(r *Request) { r.BuildSecrets[0].Name = "RAILPACK_NODE_VERSION" },
		"an unknown method":       func(r *Request) { r.Method = "pack" },
		"a hash of another shape": func(r *Request) { r.SecretsHash = "x y" },
		"a fork with a secret":    func(r *Request) { asPreview(r, 7, true) },
	} {
		r := railpackReq(t)
		change(&r)
		if _, err := r.Argv(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A preview reads its source once, and a fork's build has no secret at all.
func TestRailpackOfAForkHasNoSecret(t *testing.T) {
	b, f := railpackRig(t, "0")
	r := railpackReq(t)
	r.BuildSecrets = nil
	asPreview(&r, 7, true)
	if err := runReq(t, b, r); err != nil {
		t.Fatal(err)
	}
	kinds, at := runsOf(f)
	got := strings.Join(f.execs[at["build"]], " ")
	if strings.Join(kinds, " ") != "fetch plan build" || strings.Contains(got, "secret") || len(f.envs[at["build"]]) != 0 || strings.Contains(string(f.stdin), "--env") {
		t.Fatalf("%v %s", kinds, got)
	}
}

// A builder server is sent the method and the hash, never what makes the hash.
func TestRailpackForABuilder(t *testing.T) {
	a, err := Remote(railpackReq(t))
	if err != nil {
		t.Fatal(err)
	}
	wire, _ := json.Marshal(a)
	var back RemoteArgs
	if err := json.Unmarshal(wire, &back); err != nil {
		t.Fatal(err)
	}
	r, err := back.Request()
	if err != nil {
		t.Fatal(err)
	}
	argv, err := r.Argv()
	if err != nil || r.Method != MethodRailpack || !slices.Contains(argv, "build-arg:secrets-hash="+strings.Repeat("a", 64)) {
		t.Fatalf("%v %v", argv, err)
	}
	plain, _ := Remote(req(t))
	if wire, _ := json.Marshal(plain); strings.Contains(string(wire), "method") || strings.Contains(string(wire), "secrets_hash") {
		t.Errorf("a Dockerfile build sends new fields: %s", wire)
	}
}

func TestMissingDockerfileSuggestsRailpack(t *testing.T) {
	b := newTestBuilder(&fakeDocker{}, netpolicy.Policy{})
	log := NewLogBuffer(nil)
	log.Line("error: failed to solve: failed to read dockerfile: open Dockerfile: no such file or directory")
	if got := b.classify(log, 1, Settings{}); got.Code != CodeBuild || !strings.Contains(got.Msg, "Railpack") {
		t.Error(got.Msg)
	}
}

// The three images Railpack names by tag are turned into digests, and the policy is in the
// builder before the build run.
func TestRailpackPinsWhatTheFrontendNamesByTag(t *testing.T) {
	var pol struct {
		Rules []struct {
			Action            string
			Selector, Updates struct{ Identifier string }
		}
	}
	if err := json.Unmarshal([]byte(railpackPolicy), &pol); err != nil || len(pol.Rules) != 3 {
		t.Fatal(err, len(pol.Rules))
	}
	for _, r := range pol.Rules {
		tag, digest, ok := strings.Cut(r.Updates.Identifier, "@sha256:")
		if r.Action != "CONVERT" || !ok || len(digest) != 64 || tag != r.Selector.Identifier {
			t.Errorf("%+v", r)
		}
	}
	b, f := railpackRig(t, "0")
	if err := runReq(t, b, railpackReq(t)); err != nil {
		t.Fatal(err)
	}
	_, at := runsOf(f)
	written := slices.IndexFunc(f.execs, func(a []string) bool { return a[len(a)-1] == railpackPolicy && strings.Contains(a[2], "> "+policyFile) })
	if written < 0 || written > at["build"] {
		t.Errorf("the policy was written at %d, the build runs at %d", written, at["build"])
	}
}

// A Railpack build's disk is watched too; a Dockerfile build is as before.
func TestRailpackIsNotStartedOnAFullDisk(t *testing.T) {
	for _, m := range []Method{MethodRailpack, MethodDockerfile} {
		b, _ := railpackRig(t, "0")
		b.cfg.freeDisk = func(string) (uint64, uint64, error) { return 1 << 20, 100 << 30, nil }
		r := railpackReq(t)
		if m == MethodDockerfile {
			r = req(t)
		}
		err := runReq(t, b, r)
		if m == MethodDockerfile {
			if err != nil {
				t.Errorf("a Dockerfile build: %v", err)
			}
			continue
		}
		if got := failureOf(t, err); !strings.HasPrefix(got.Msg, "the build was stopped: ") || strings.Contains(got.Msg, "preview") ||
			!strings.HasSuffix(got.Msg, "Clear build cache frees what earlier builds kept") {
			t.Error(got.Msg)
		}
	}
}

// BuildKit's kept copy of one app's folder is dropped before another is read.
func TestRailpackForgetsEarlierSources(t *testing.T) {
	b, f := railpackRig(t, "0")
	if err := runReq(t, b, railpackReq(t)); err != nil {
		t.Fatal(err)
	}
	_, at := runsOf(f)
	forgot := slices.IndexFunc(f.execs, func(a []string) bool { return slices.Equal(a, pruneSourcesArgv()) })
	if forgot < 0 || forgot > at["plan"] {
		t.Errorf("forgotten at %d, the plan run is at %d", forgot, at["plan"])
	}
}

func TestRailpackReasonIsRedacted(t *testing.T) {
	b, f := railpackRig(t, "1")
	f.planInfo = `{"logs":[{"Level":"error","Msg":"bad value ` + testSecretValue + `"}]}`
	if got := failureOf(t, runReq(t, b, railpackReq(t))); strings.Contains(got.Msg, testSecretValue) || !strings.Contains(got.Msg, "bad value") {
		t.Error(got.Msg)
	}
}

// The script that reads the plan run's two files, in a real shell: a link is not followed.
func TestRailpackNeverReadsThroughALink(t *testing.T) {
	dir := t.TempDir()
	file, link := filepath.Join(dir, "status"), filepath.Join(dir, "linked")
	if err := os.WriteFile(file, []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	read := func(name string) (string, error) {
		out, err := exec.Command("sh", "-c", readPlanned, "sh", name).Output()
		return string(out), err
	}
	if got, err := read(file); err != nil || got != "0" {
		t.Errorf("a plain file: %q %v", got, err)
	}
	if got, err := read(link); err == nil || got != "" {
		t.Errorf("a link: %q %v", got, err)
	}
}

// A second try after a passing fault runs prepare again, not BuildKit's kept step.
func TestRailpackPlanIsNeverFromTheCache(t *testing.T) {
	if !slices.Contains(planArgv(), "--no-cache") {
		t.Error(planArgv())
	}
}

func TestRailpackKilledWhilePlanningIsOutOfMemory(t *testing.T) {
	b, _ := railpackRig(t, "137")
	if got := failureOf(t, runReq(t, b, railpackReq(t))); got.Code != CodeOOM {
		t.Error(got.Code, got.Msg)
	}
}

func TestAnUploadIsNotToldOfRailpack(t *testing.T) {
	f := &fakeDocker{buildCode: 1, buildOut: "#3 ERROR: failed to read dockerfile: open Dockerfile: no such file or directory\n"}
	b := newTestBuilder(f, netpolicy.Policy{})
	err := runReq(t, b, uploadRequest(bytesSource{b: tarOf(entry{name: "app/x", body: "x"})}))
	if got := failureOf(t, err); !strings.Contains(got.Msg, "there is no Dockerfile") || strings.Contains(got.Msg, "Railpack") {
		t.Error(got.Msg)
	}
}
