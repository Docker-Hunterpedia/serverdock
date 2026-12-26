//go:build integration

package build

// What one app's build can leave for another's in the builder all apps share (plan 0044,
// the one-app upload token), against the real, pinned BuildKit. No image is fetched: the
// images are built from scratch with a small program of their own. CI runs them by name and
// checks that they passed (.github/scripts/pass-check.sh).
//
//	go test -tags integration -run Real ./internal/build

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// shareTool is "put TEXT": write TEXT into the cache; "use": copy what the cache holds into
// the image, or "nothing"; "score": the step's OOM score into the image; "secret": what is
// mounted at /t, or "nothing"; "sleep": stay.
const shareTool = `package main

import (
	"os"
	"time"
)

func main() {
	switch os.Args[1] {
	case "put":
		os.WriteFile("/c/mark", []byte(os.Args[2]), 0o644)
		return
	case "sleep":
		time.Sleep(10 * time.Minute)
		return
	}
	from := "/c/mark"
	switch os.Args[1] {
	case "score":
		from = "/proc/self/oom_score_adj"
	case "secret":
		from = "/t"
	}
	b, err := os.ReadFile(from)
	if err != nil {
		b = []byte("nothing")
	}
	os.WriteFile("/out", b, 0o644)
}
`

// shareRig is one builder on the real Docker, with the small program compiled.
type shareRig struct {
	t      *testing.T
	ctx    context.Context
	b      *Builder
	name   string // of the BuildKit container
	tool   []byte
	tags   []string
	number int
}

func newShareRig(t *testing.T, tag string) *shareRig {
	t.Helper()
	if out, err := exec.Command("docker", "info").CombinedOutput(); err != nil {
		t.Skipf("docker is not available: %v: %s", err, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	t.Cleanup(cancel)
	src := t.TempDir()
	for name, text := range map[string]string{"main.go": shareTool, "go.mod": "module sharetool\n\ngo 1.24\n"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	compile := exec.Command("go", "build", "-o", "tool", ".")
	compile.Dir, compile.Env = src, append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=")
	if out, err := compile.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	tool, err := os.ReadFile(filepath.Join(src, "tool"))
	if err != nil {
		t.Fatal(err)
	}
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	docker := dockerapi.New(sock)
	t.Cleanup(docker.Close)
	inst := tag + strings.Repeat("0", 32-len(tag))
	r := &shareRig{t: t, ctx: ctx, tool: tool, name: "serverdock-buildkit-" + inst[:12]}
	r.b = New(Config{Docker: docker, Instance: inst, Free: oneGBKept, Unpack: UnpackLayer,
		Settings: func(context.Context) (Settings, error) {
			s := Defaults()
			s.CacheMB, s.MemoryMB = 1024, 512
			return s, nil
		},
		Policy: func(context.Context) (netpolicy.Policy, bool, error) { return netpolicy.Policy{}, true, nil }})
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", "-v", r.name).Run()
		_ = exec.Command("docker", "network", "rm", "serverdock-build-"+inst[:12]).Run()
		_ = exec.Command("docker", "volume", "rm", CacheVolumeName(inst)).Run()
		for _, tag := range r.tags {
			_ = exec.Command("docker", "rmi", "-f", tag).Run()
		}
	})
	return r
}

// shareTime is the time of every file: equal between the uploads, as npm's packages have it.
var shareTime = time.Date(1985, 10, 26, 8, 15, 0, 0, time.UTC)

func (r *shareRig) upload(files map[string][]byte) Source {
	r.t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o755, Size: int64(len(body)), ModTime: shareTime}); err != nil {
			r.t.Fatal(err)
		}
		_, _ = tw.Write(body)
	}
	_ = tw.Close()
	file := filepath.Join(r.t.TempDir(), "up.tar")
	if err := os.WriteFile(file, buf.Bytes(), 0o600); err != nil {
		r.t.Fatal(err)
	}
	return TarFile(file)
}

// run builds an upload of dockerfile, the tool and the data for the service.
func (r *shareRig) run(ctx context.Context, service int64, dockerfile, data string, log *LogBuffer) (string, error) {
	r.number++
	tag := ImageTag(service, r.number)
	r.tags = append(r.tags, tag)
	files := map[string][]byte{"Dockerfile": []byte(dockerfile), "tool": r.tool, "data": []byte(data)}
	_, err := r.b.Run(ctx, Request{Source: r.upload(files), Dockerfile: "Dockerfile", Tag: tag}, log, nil)
	return tag, err
}

// build is run, and returns the /out of the image ("" when it has none).
func (r *shareRig) build(service int64, dockerfile, data string) string {
	r.t.Helper()
	log := NewLogBuffer(nil)
	tag, err := r.run(r.ctx, service, dockerfile, data, log)
	if err != nil {
		text, _ := log.Text()
		r.t.Fatalf("%v\n%s", err, text)
	}
	cid, err := exec.Command("docker", "create", tag, "x").Output()
	if err != nil {
		r.t.Fatal(err)
	}
	c := strings.TrimSpace(string(cid))
	defer func() { _ = exec.Command("docker", "rm", "-f", "-v", c).Run() }()
	out, err := exec.Command("docker", "cp", c+":/out", "-").Output()
	if err != nil {
		return ""
	}
	tr := tar.NewReader(bytes.NewReader(out))
	if _, err := tr.Next(); err != nil {
		r.t.Fatal(err)
	}
	got, _ := io.ReadAll(tr)
	return string(got)
}

// gitLike runs the buildctl command of a Git build of the service, with the one change that
// its context is a folder in the builder and not a repository, and returns its /out.
func (r *shareRig) gitLike(service int64, dockerfile string) string {
	r.t.Helper()
	repo, err := ParseRepoURL("https://github.com/acme/app.git")
	if err != nil {
		r.t.Fatal(err)
	}
	argv, err := Request{Repo: repo, Ref: "main", Dockerfile: "Dockerfile", Tag: ImageTag(service, 1)}.Argv()
	if err != nil {
		r.t.Fatal(err)
	}
	for i := range argv {
		switch {
		case argv[i] == "--opt" && strings.HasPrefix(argv[i+1], "context="):
			argv = slices.Replace(argv, i, i+2, "--local", "context="+uploadDir, "--local", "dockerfile="+uploadDir)
		}
	}
	out := slices.Index(argv, "--output")
	argv[out+1] = "type=local,dest=/tmp/sd-gitlike"
	set, _ := r.b.cfg.Settings(r.ctx)
	log := NewLogBuffer(nil)
	id, release, err := r.b.acquire(r.ctx, set, log, false)
	if err != nil {
		r.t.Fatal(err)
	}
	defer release(false)
	exec := func(argv ...string) string {
		var stdout bytes.Buffer
		code, err := r.b.exec(r.ctx, id, argv, nil, &stdout, log)
		if err != nil || code != 0 {
			text, _ := log.Text()
			r.t.Fatalf("%v: %d %v\n%s", argv, code, err, text)
		}
		return stdout.String()
	}
	if err := r.b.forgetSources(r.ctx, id); err != nil {
		r.t.Fatal(err)
	}
	if err := r.b.unpack(r.ctx, id, r.upload(map[string][]byte{"Dockerfile": []byte(dockerfile), "tool": r.tool}), log); err != nil {
		r.t.Fatal(err)
	}
	exec("rm", "-rf", "/tmp/sd-gitlike")
	exec(argv...)
	return exec("cat", "/tmp/sd-gitlike/out")
}

const shareHead = "FROM scratch\nCOPY tool /tool\n"

func TestRealBuildsOfTwoAppsShareNothing(t *testing.T) {
	r := newShareRig(t, "itestshare")
	for _, mount := range []string{"type=cache,id=npm,target=/c", "type=cache,target=/c"} {
		put := shareHead + `RUN --mount=` + mount + ` ["/tool","put","from the first app"]` + "\n"
		use := shareHead + `RUN --mount=` + mount + ` ["/tool","use"]` + "\n"
		r.build(999991, put, "")
		// The first app builds the very step the second one will, so that only the cache
		// keys keep its layer from the second.
		if got := r.build(999991, use, ""); got != "from the first app" {
			t.Fatalf("%s: an app's own cache is gone: %q", mount, got)
		}
		if got := r.build(999992, use, ""); got != "nothing" {
			t.Errorf("%s: the second app got %q", mount, got)
		}
	}

	// A "# syntax=" line of an upload is not followed: a frontend of its own could name
	// any cache mount. Followed, this one could not be fetched and the build would fail.
	r.build(999991, "# syntax=frontend.invalid/own:1\n"+shareHead, "")

	// The builder's clean-up finds the mounts of every namespace.
	du := func() string {
		out, _ := exec.Command("docker", "exec", r.name, "buildctl", "--addr", buildkitSocket, "du", "-v").CombinedOutput()
		return string(out)
	}
	if !strings.Contains(du(), "exec.cachemount") {
		t.Fatalf("no cache mount to clear: %s", du())
	}
	if _, err := r.b.ClearCache(r.ctx); err != nil {
		t.Fatal(err)
	}
	if left := du(); strings.Contains(left, "exec.cachemount") {
		t.Errorf("cache mounts were left: %s", left)
	}
}

// Two apps upload a file of the same path, size, mode and time: each image holds its own.
func TestRealUploadsNeverShareTheirFiles(t *testing.T) {
	r := newShareRig(t, "itestfiles")
	const copied = shareHead + "COPY data /out\n"
	for _, c := range []struct {
		service int64
		data    string
	}{{999993, "the first app's"}, {999994, "another app one"}, {999993, "the first app's"}} {
		if got := r.build(c.service, copied, c.data); got != c.data {
			t.Errorf("app %d got %q, its own file says %q", c.service, got, c.data)
		}
	}

	// A build that is cancelled ends what it started before it returns.
	running := func() bool {
		out, _ := exec.Command("docker", "top", r.name, "-eo", "pid,args").Output()
		return strings.Contains(string(out), "/tool sleep")
	}
	ctx, cancel := context.WithCancel(r.ctx)
	ended := make(chan error, 1)
	go func() {
		_, err := r.run(ctx, 999993, shareHead+`RUN ["/tool","sleep"]`+"\n", "x", NewLogBuffer(nil))
		ended <- err
	}()
	for !running() {
		if r.ctx.Err() != nil || len(ended) != 0 {
			t.Fatal("the step did not start")
		}
		time.Sleep(200 * time.Millisecond)
	}
	cancel()
	if err := <-ended; err == nil {
		t.Fatal("a cancelled build ended well")
	}
	if running() {
		t.Error("the step still runs after the cancelled build returned")
	}
	if got := r.build(999994, copied, "another app one"); got != "another app one" {
		t.Errorf("after a cancelled build: %q", got)
	}
	// A Git repository cannot be added: a commit kept in the cache needs no access to it.
	log := NewLogBuffer(nil)
	_, err := r.run(r.ctx, 999994, "FROM scratch\nADD https://example.invalid/p.git#"+strings.Repeat("a", 40)+" /p\n", "x", log)
	if err == nil || !strings.Contains(err.Error(), "may not do") {
		text, _ := log.Text()
		t.Errorf("ADD of a Git repository: %v\n%s", err, text)
	}
}

// What an upload writes into a cache mount reaches no Git build, its own app's or another's.
func TestRealUploadsShareNoCacheWithGitBuilds(t *testing.T) {
	r := newShareRig(t, "itestmounts")
	const mount = `RUN --mount=type=cache,id=npm,target=/c `
	r.build(999995, shareHead+mount+`["/tool","put","from an upload"]`+"\n", "")
	use := shareHead + mount + `["/tool","use"]` + "\n"
	for _, service := range []int64{999995, 999996} {
		if got := r.gitLike(service, use); got != "nothing" {
			t.Errorf("the Git build of app %d got %q", service, got)
		}
	}
}
