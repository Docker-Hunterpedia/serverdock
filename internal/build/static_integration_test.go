//go:build integration

package build

// The proof of plan 0043, step C1 (also used by plan 0044 A1): a folder and a file of a
// private Git source as a named context on the pinned BuildKit, where the Git token ends
// up, and a never-started FROM scratch container read through the archive endpoint.
//
//	go test -tags integration -run StaticSource ./internal/build
//
// No internet: the Git server is this process (git http-backend behind basic auth) on the
// gateway of the builder's network. Only the BuildKit and docker:25-dind images are pulled
// when missing. It needs git on the host.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	c1Token = "sd-c1-token-Zq8vN3xT7mK2pLw9"
	c1User  = "x-access-token"
	// The constant Dockerfiles. No user text goes into them: a file's path is a build argument.
	// It is given as a pattern (c1Glob): a missing file then ends well with nothing, where a
	// link that leads out of the repository still fails.
	c1Folder = staticDockerfile // what ServerDock builds a folder with (static.go)
	c1File   = "FROM scratch\nARG CONFIG_GLOB\nCOPY --from=src [\"${CONFIG_GLOB}\", \"/out/\"]\n"
	c1Dir    = "/tmp/sd-src" // in the BuildKit container
	c1Dind   = "docker:25-dind"
)

// c1Glob matches the path and nothing else: the last character, a letter or digit, in
// brackets. ValidPath has already refused every character a pattern would read.
func c1Glob(path string) string {
	return path[:len(path)-1] + "[" + path[len(path)-1:] + "]"
}

type c1Rig struct {
	t         *testing.T
	b         *Builder
	id        string // the BuildKit container
	req       Request
	authority string
	url       string // http://<gateway>:<port>/repo.git#<commit>
	commit    string

	mu       sync.Mutex
	authed   int
	onUpload func()
}

func docker(t *testing.T, stdin io.Reader, args ...string) []byte {
	t.Helper()
	var out, errb bytes.Buffer
	cmd := exec.Command("docker", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, &out, &errb
	if err := cmd.Run(); err != nil {
		t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, errb.String())
	}
	return out.Bytes()
}

// c1Repo makes the bare repository <root>/repo.git and returns its commit.
func c1Repo(t *testing.T, root string) string {
	t.Helper()
	work := filepath.Join(root, "work")
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", work, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for name, body := range map[string]string{
		"site/index.html": "INDEX", "site/sub/a.txt": "A", "outside.txt": "OUTSIDE",
		"serverdock.toml": "FILE", "with space/s.txt": "S", "-dash/d.txt": "D", "a#b/h.txt": "H", "a:b/c.txt": "C",
	} {
		p := filepath.Join(work, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, to := range map[string]string{
		"site/inside": "sub/a.txt", "site/abs": "/etc/passwd", "site/rel": "../../../../../etc/passwd",
		"etc-link": "/etc", "up-link": "../../..", "passwd.toml": "/etc/passwd", "rel.toml": "../../../../../etc/passwd",
	} {
		if err := os.Symlink(to, filepath.Join(work, name)); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	git("add", "-A")
	git("commit", "-q", "-m", "c1")
	commit := git("rev-parse", "HEAD")
	// The branch moves on: a pinned commit must not see it (plan 0044, step A1).
	for name, body := range map[string]string{"serverdock.toml": "NEWER", "later.toml": "LATER"} {
		if err := os.WriteFile(filepath.Join(work, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "-A")
	git("commit", "-q", "-m", "c2")
	git("clone", "-q", "--bare", ".", filepath.Join(root, "repo.git"))
	return commit
}

// serve is smart HTTP behind basic auth (the dumb protocol cannot do BuildKit's shallow fetch).
func (r *c1Rig) serve(root, gateway string) {
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		r.t.Fatal(err)
	}
	backend := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=*"},
	}
	l, err := net.Listen("tcp", net.JoinHostPort(gateway, "0"))
	if err != nil {
		r.t.Skipf("cannot listen on the builder network's gateway (Docker is not on this host?): %v", err)
	}
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if u, p, ok := q.BasicAuth(); !ok || u != c1User || p != c1Token {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		r.mu.Lock()
		r.authed++
		hook := r.onUpload
		r.mu.Unlock()
		if hook != nil && strings.HasSuffix(q.URL.Path, "/git-upload-pack") {
			hook()
		}
		backend.ServeHTTP(w, q)
	})}
	go func() { _ = srv.Serve(l) }()
	r.t.Cleanup(func() { _ = srv.Close() })
	r.authority = l.Addr().String()
}

func (r *c1Rig) exec(argv []string, env []string) (stdout, stderr []byte, code int) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var out, errb bytes.Buffer
	code, err := r.b.exec(ctx, r.id, argv, env, &out, &errb)
	if err != nil {
		r.t.Fatal(err)
	}
	return out.Bytes(), errb.Bytes(), code
}

// dockerfile writes the constant text into the builder with a fixed command.
func (r *c1Rig) dockerfile(text string) {
	r.t.Helper()
	cmd := "mkdir -p " + c1Dir + " && printf '%s' '" + text + "' > " + c1Dir + "/Dockerfile"
	if _, e, code := r.exec([]string{"sh", "-c", cmd}, nil); code != 0 {
		r.t.Fatalf("%s", e)
	}
}

// argv is the call that 0043-C and 0044 copy. dir "" is the repository's root.
func (r *c1Rig) argv(dir, output string, extra ...string) []string {
	src := r.url
	if dir != "" {
		src += ":" + dir
	}
	return append([]string{
		"buildctl", "--addr", buildkitSocket, "build", "--progress", "plain",
		"--frontend", "dockerfile.v0",
		"--local", "dockerfile=" + c1Dir,
		"--local", "context=" + c1Dir, // only for .dockerignore; without it the log shows an error
		"--opt", "context:src=" + src,
		"--output", output,
		"--secret", "id=GIT_AUTH_HEADER." + r.authority + ",env=" + authEnv,
	}, extra...)
}

// cmdlines is every argument list in the builder now.
func (r *c1Rig) cmdlines() []byte {
	out, _ := exec.Command("docker", "exec", r.b.name(), "sh", "-c", "cat /proc/[0-9]*/cmdline | tr '\\0' ' '").Output()
	return out
}

// clean fails when the token, in any of its forms, is in b.
func (r *c1Rig) clean(where string, b []byte) {
	r.t.Helper()
	forms := append(r.req.Secrets(), base64.RawURLEncoding.EncodeToString([]byte(c1User+":"+c1Token)))
	for _, s := range forms {
		if bytes.Contains(b, []byte(s)) {
			r.t.Errorf("the token is in %s", where)
			return
		}
	}
}

// build runs one tar build and returns the files (a link as "-> target"), the log and the code.
func (r *c1Rig) build(dir string, extra ...string) (map[string]string, string, int) {
	r.t.Helper()
	out, log, code := r.exec(r.argv(dir, "type=tar", extra...), r.req.Env())
	r.clean("a build log", log)
	r.clean("a build's output", out)
	files := map[string]string{}
	if code != 0 {
		return files, string(log), code
	}
	tr := tar.NewReader(bytes.NewReader(out))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return files, string(log), code
		}
		if err != nil {
			r.t.Fatal(err)
		}
		switch h.Typeflag {
		case tar.TypeSymlink:
			files[h.Name] = "-> " + h.Linkname
		case tar.TypeReg:
			b, err := io.ReadAll(tr)
			if err != nil {
				r.t.Fatal(err)
			}
			if bytes.Contains(b, []byte("root:x:0")) {
				r.t.Errorf("%q: %s holds the builder's /etc/passwd", dir, h.Name)
			}
			files[h.Name] = string(b)
		}
	}
}

func newC1Rig(t *testing.T) *c1Rig {
	set := Defaults()
	set.CacheMB, set.MemoryMB = 1024, 512
	b, _ := realBuilder(t, set)
	b.cfg.Instance = "c1proof" + strings.Repeat("0", 25) // its own container, network and volume
	t.Cleanup(func() {                                   // runs before realBuilder's
		_ = exec.Command("docker", "rm", "-f", b.name()).Run()
		_ = exec.Command("docker", "network", "rm", b.network()).Run()
		_ = exec.Command("docker", "volume", "rm", b.volume()).Run()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	log := NewLogBuffer(nil)
	// Never released: no idle stop is armed, which could reach into a repeated run.
	id, _, err := b.acquire(ctx, set, log, false)
	if err != nil {
		text, _ := log.Text()
		t.Fatalf("%v\n%s", err, text)
	}
	r := &c1Rig{t: t, b: b, id: id, req: Request{Username: c1User, Token: c1Token}}
	root := t.TempDir()
	r.commit = c1Repo(t, root)
	gw := strings.TrimSpace(string(docker(t, nil, "network", "inspect", b.network(), "-f", "{{(index .IPAM.Config 0).Gateway}}")))
	r.serve(root, gw)
	r.url = "http://" + r.authority + "/repo.git#" + r.commit
	return r
}

func TestRealStaticSourceProof(t *testing.T) {
	r := newC1Rig(t)

	// The token is needed (asked before anything is cached).
	if _, e, code := r.exec(staticPrepareArgv(), nil); code != 0 {
		t.Fatalf("%s", e)
	}
	wrong := r.req
	wrong.Token = "not-the-token"
	if _, e, code := r.exec(r.argv("site", "type=tar"), wrong.Env()); code == 0 {
		t.Fatalf("a wrong token fetched the repository: %s", e)
	}

	// a. A folder, as the named context "src".
	// BuildKit's git processes are looked at while the fetch waits for the server.
	var cmdlines []byte
	r.onUpload = func() {
		if cmdlines != nil {
			return
		}
		cmdlines = r.cmdlines()
	}
	files, log, code := r.build("site")
	r.onUpload = nil
	want := map[string]string{"site/index.html": "INDEX", "site/sub/a.txt": "A",
		"site/inside": "-> sub/a.txt", "site/abs": "-> /etc/passwd", "site/rel": "-> ../../../../../etc/passwd"}
	if code != 0 || len(files) != len(want) || r.authed == 0 {
		t.Fatalf("folder: code %d, %v\n%s", code, files, log)
	}
	for k, v := range want {
		if files[k] != v {
			t.Errorf("folder: %s is %q, want %q", k, files[k], v)
		}
	}
	// b. NOT PROVEN: argument lists. BuildKit v0.34.2 hands the header to git as
	// "-c http.<url>.extraheader=Authorization: basic <base64>". This expects what is
	// so today, so that a BuildKit that no longer does it is noticed here (then change
	// plan 0043, "C1: proven / not proven").
	header := []byte(r.req.Secrets()[2])
	if !bytes.Contains(cmdlines, header) {
		t.Errorf("no argument list held the token: has BuildKit changed? %q", cmdlines)
	}
	// The alternative: a fetch of our own takes the same header from the environment,
	// and no argument list has it.
	cmdlines = nil
	r.onUpload = func() {
		if cmdlines == nil {
			cmdlines = r.cmdlines()
		}
	}
	fetch := "git init -q /tmp/sd-fetch && git -C /tmp/sd-fetch fetch -q --depth=1 \"$1\" \"$2\" && git -C /tmp/sd-fetch checkout -q FETCH_HEAD"
	_, e, code := r.exec([]string{"sh", "-c", fetch, "sh", "http://" + r.authority + "/repo.git", r.commit},
		[]string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.http://" + r.authority + "/.extraheader", "GIT_CONFIG_VALUE_0=Authorization: " + r.req.Secrets()[2]})
	r.onUpload = nil
	if code != 0 || !bytes.Contains(cmdlines, []byte("git")) {
		t.Fatalf("own fetch: code %d, %q\n%s", code, cmdlines, e)
	}
	r.clean("an argument list of our own fetch", cmdlines)
	r.clean("the files of our own fetch", func() []byte {
		out, _, _ := r.exec([]string{"tar", "-cf", "-", "-C", "/tmp/sd-fetch", "."}, nil)
		return tarAll(t, out)
	}())
	r.exec([]string{"rm", "-rf", "/tmp/sd-fetch"}, nil)

	// What BuildKit keeps serves a pinned commit again without asking the server: a wrong
	// token is noticed for a branch, which it must look up, not for a cached commit.
	_, e, code = r.exec(r.argv("site", "type=tar"), wrong.Env())
	if code != 0 {
		t.Errorf("a cached commit now asks for the token (change plan 0043, C1): %s", e)
	}
	branch := r.url
	r.url = "http://" + r.authority + "/repo.git#main"
	if _, e, code = r.exec(r.argv("site", "type=tar"), wrong.Env()); code == 0 {
		t.Errorf("a branch was read with a wrong token: %s", e)
	}
	r.url = branch

	// b. Folder names, as BuildKit takes them without ValidPath in front.
	for _, c := range []struct {
		dir   string
		valid bool   // ValidPath
		want  string // the one file that proves what was taken; "" the build fails
	}{
		{"-dash", false, "site/d.txt"},
		{"with space", false, "site/s.txt"},
		{"a#b", false, "site/h.txt"},
		{"a:b", false, "site/c.txt"},
		{"..", false, "site/outside.txt"}, // the repository's root, not above it
		{"../..", false, "site/outside.txt"},
		{"site/../..", false, "site/outside.txt"},
		{"etc-link", true, ""},
		{"up-link", true, ""}, // a link is not a folder: refused
		{"missing", true, ""},
		{"outside.txt", true, ""},
	} {
		if got := ValidPath(c.dir, false) == nil; got != c.valid {
			t.Errorf("ValidPath(%q) = %v", c.dir, got)
		}
		files, log, code := r.build(c.dir)
		t.Logf("folder %q: code %d, %d files", c.dir, code, len(files))
		for name := range files {
			if strings.Contains(name, ".git") {
				t.Errorf("folder %q: the output holds %s", c.dir, name)
			}
		}
		if c.want == "" && code == 0 || c.want != "" && (code != 0 || files[c.want] == "") {
			t.Errorf("folder %q: code %d, %v\n%s", c.dir, code, files, log)
		}
	}

	// a. One file (plan 0044), the path a build argument; a pinned commit.
	r.dockerfile(c1File)
	const fails, empty, folder = "fails", "empty", "folder"
	for _, c := range []struct {
		path, want string // fails, empty, or the content of the one entry out/<name>
	}{
		{"serverdock.toml", "FILE"},
		{"site/sub/a.txt", "A"},
		{"missing.toml", empty},
		{"nowhere/missing.toml", empty},
		{"passwd.toml", fails},
		{"rel.toml", fails},
		{"site/inside", "A"}, // a link that stays inside is followed
		{"etc-link/passwd", fails},
		{"../../etc/passwd", fails},
		{"site", folder}, // its content, not one entry out/site
	} {
		files, log, code := r.build("", "--opt", "build-arg:CONFIG_GLOB="+c1Glob(c.path))
		t.Logf("file %q: code %d, %v", c.path, code, files)
		ok := false
		switch c.want {
		case fails:
			ok = code != 0
		case empty:
			ok = code == 0 && len(files) == 0
		case folder:
			ok = code == 0 && len(files) > 1 && files["out/site"] == ""
		default:
			ok = code == 0 && len(files) == 1 && files["out/"+filepath.Base(c.path)] == c.want
		}
		if !ok {
			t.Errorf("file %q: code %d, %v, want %s\n%s", c.path, code, files, c.want, log)
		}
	}

	// Plan 0044 A1: the pinned commit above had the older file and no "later.toml"; the
	// branch has both as they are now.
	pinned := r.url
	r.url = "http://" + r.authority + "/repo.git#main"
	for path, want := range map[string]string{"serverdock.toml": "NEWER", "later.toml": "LATER"} {
		if files, log, code := r.build("", "--opt", "build-arg:CONFIG_GLOB="+c1Glob(path)); code != 0 || files["out/"+path] != want {
			t.Errorf("branch, %s: code %d, %v\n%s", path, code, files, log)
		}
	}
	r.url = pinned
	if files, log, code := r.build("", "--opt", "build-arg:CONFIG_GLOB="+c1Glob("later.toml")); code != 0 || len(files) != 0 {
		t.Errorf("a file of a later commit: code %d, %v\n%s", code, files, log)
	}

	// The image 0043-C publishes: provenance asked for in full, to be sure it has no token.
	if _, e, code := r.exec(staticPrepareArgv(), nil); code != 0 {
		t.Fatalf("%s", e)
	}
	tag := ImageTag(999998, 1)
	t.Cleanup(func() { _ = exec.Command("docker", "rmi", "-f", tag).Run() })
	image, ilog, code := r.exec(r.argv("site", "type=docker,name="+tag), r.req.Env())
	if code != 0 {
		t.Fatalf("image: %s", ilog)
	}
	r.clean("a build log", ilog)
	r.clean("the image archive", image)
	oci, olog, code := r.exec(r.argv("site", "type=oci", "--opt", "attest:provenance=mode=max"), r.req.Env())
	if code != 0 || !bytes.Contains(tarAll(t, oci), []byte("slsa.dev/provenance")) {
		t.Fatalf("provenance: code %d\n%s", code, olog)
	}
	r.clean("provenance", tarAll(t, oci))

	docker(t, bytes.NewReader(image), "load")
	r.clean("the image's config", docker(t, nil, "image", "inspect", tag))
	r.clean("the image's history", docker(t, nil, "history", "--no-trunc", tag))
	saved := docker(t, nil, "save", tag)
	r.clean("the image's layers", tarAll(t, saved))

	// b. What BuildKit keeps: its history records, its log and its whole state (the cache volume).
	history, e, code := r.exec([]string{"buildctl", "--addr", buildkitSocket, "debug", "histories", "--format", "{{json .}}"}, nil)
	if code != 0 || !bytes.Contains(history, []byte("repo.git")) {
		t.Errorf("histories: %d %s", code, e)
	}
	r.clean("BuildKit's history", history)
	logs, _ := exec.Command("docker", "logs", r.b.name()).CombinedOutput()
	r.clean("the builder's log", logs)
	state, e, code := r.exec([]string{"tar", "-cf", "-", "-C", cacheTarget, "."}, nil)
	if len(state) < 1024 {
		t.Fatalf("the state could not be read: %d %s", code, e)
	}
	r.clean("BuildKit's state", tarAll(t, state))

	// c. A never-started container, here and on Docker 25.
	t.Run("local", func(t *testing.T) { c1Archive(t, tag, nil) })
	t.Run("docker25", func(t *testing.T) {
		name := "sd-c1-dind-" + r.commit[:8]
		t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })
		docker(t, nil, "run", "-d", "--privileged", "--network", "none", "--name", name, "-e", "DOCKER_TLS_CERTDIR=", c1Dind)
		inner := []string{"exec", "-i", name, "docker"}
		for deadline := time.Now().Add(2 * time.Minute); exec.Command("docker", append(inner, "info")...).Run() != nil; time.Sleep(time.Second) {
			if time.Now().After(deadline) {
				out, _ := exec.Command("docker", "logs", name).CombinedOutput()
				t.Fatalf("dockerd in %s did not start:\n%s", c1Dind, out)
			}
		}
		if v := string(docker(t, nil, append(inner, "version", "--format", "{{.Server.Version}}")...)); !strings.HasPrefix(v, "25.") {
			t.Fatalf("version %s", v)
		}
		docker(t, bytes.NewReader(saved), append(inner, "load")...)
		c1Archive(t, tag, inner)
	})
}

// c1Archive creates a container that is never started and reads /site with the archive
// endpoint (GET /containers/{id}/archive, which "docker cp id:/site -" calls).
func c1Archive(t *testing.T, tag string, prefix []string) {
	d := func(args ...string) []byte { return docker(t, nil, append(slices.Clone(prefix), args...)...) }
	// A FROM scratch image has no command, and create refuses a container without one:
	// give a path that does not exist.
	if out, err := exec.Command("docker", append(slices.Clone(prefix), "create", "--network", "none", tag)...).CombinedOutput(); err == nil || !strings.Contains(string(out), "no command specified") {
		t.Errorf("create without a command: %v %s", err, out)
	}
	id := strings.TrimSpace(string(d("create", "--network", "none", "--label", "serverdock.c1=1", tag, "/serverdock-never-started")))
	defer d("rm", "-v", id)
	got := map[string]string{}
	tr := tar.NewReader(bytes.NewReader(d("cp", id+":/site", "-")))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		got[h.Name] = string(b)
		if h.Typeflag == tar.TypeSymlink {
			got[h.Name] = "-> " + h.Linkname
		}
	}
	if got["site/index.html"] != "INDEX" || got["site/sub/a.txt"] != "A" || got["site/abs"] != "-> /etc/passwd" {
		t.Errorf("%v", got)
	}
	if s := strings.TrimSpace(string(d("inspect", "-f", "{{.State.Status}} {{.State.StartedAt}}", id))); s != "created 0001-01-01T00:00:00Z" {
		t.Errorf("state: %s", s)
	}
}

// tarAll is everything in a tar, unpacked: nested tars and gzip layers too.
func tarAll(t *testing.T, b []byte) []byte {
	t.Helper()
	if len(b) > 2 && b[0] == 0x1f && b[1] == 0x8b {
		z, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return b
		}
		u, err := io.ReadAll(z)
		if err != nil {
			return b
		}
		return tarAll(t, u)
	}
	out := slices.Clone(b)
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := tr.Next()
		if err != nil {
			return out
		}
		data, _ := io.ReadAll(tr)
		out = append(out, h.Name...)
		out = append(out, h.Linkname...)
		out = append(out, tarAll(t, data)...)
	}
}
