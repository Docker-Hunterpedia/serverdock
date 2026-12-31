package build

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func TestParseRepoURL(t *testing.T) {
	for _, s := range []string{"https://github.com/o/r.git", "https://github.com/o/r", "https://gitlab.example.com:8443/g/sub/r.git"} {
		if _, err := ParseRepoURL(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{
		"https://github.com/", "https://github.com/o", "https://github.com/o/../r", "https://github.com/o/-r",
		"https://github.com/o/r%20x", "https://x:y@github.com/o/r", "http://github.com/o/r", "https://github.com/o/r#main",
		"https://127.0.0.1/o/r", "https://169.254.169.254/o/r", "file:///etc/passwd", "--upload-pack=/bin/sh",
		"https://github.com/o/r?ref=x", "https://localhost/o/r",
	} {
		if _, err := ParseRepoURL(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}

// B3: a repository URL without .git is fetched as git (BuildKit needs the suffix),
// while Repo.URL keeps what the user typed.
func TestGitContextAddsDotGit(t *testing.T) {
	for in, want := range map[string]string{
		"https://github.com/crccheck/docker-hello-world":  "https://github.com/crccheck/docker-hello-world.git#main",
		"https://github.com/crccheck/docker-hello-world/": "https://github.com/crccheck/docker-hello-world.git#main",
		"https://github.com/acme/app.git":                 "https://github.com/acme/app.git#main",
		"https://gitlab.example.com:8443/g/sub/r":         "https://gitlab.example.com:8443/g/sub/r.git#main",
	} {
		repo, err := ParseRepoURL(in)
		if err != nil {
			t.Fatal(err)
		}
		if repo.URL != in {
			t.Errorf("%s: display URL changed to %s", in, repo.URL)
		}
		r := Request{Repo: repo, Ref: "main", Dockerfile: "Dockerfile", Tag: ImageTag(7, 3)}
		if got := r.gitContext(); got != want {
			t.Errorf("%s: context %s, want %s", in, got, want)
		}
		if _, err := r.Argv(); err != nil {
			t.Errorf("%s: %v", in, err)
		}
	}
}

func TestBranchAndPathRules(t *testing.T) {
	for _, b := range []string{"main", "release/1.2", "feat_x-y"} {
		if ValidBranch(b) != nil {
			t.Errorf("branch %q refused", b)
		}
	}
	for _, b := range []string{"", "-x", "--upload-pack=x", "a..b", "a//b", "/a", "a/", "a.lock", "a:b", "a#b", "HEAD", "refs/heads/x", ".x", "a/.b", "a b", "a@{1}", strings.Repeat("a", 256)} {
		if ValidBranch(b) == nil {
			t.Errorf("branch %q accepted", b)
		}
	}
	for _, p := range []string{"Dockerfile", "docker/Dockerfile.prod", "app/"} {
		if ValidPath(p, false) != nil {
			t.Errorf("path %q refused", p)
		}
	}
	for _, p := range []string{"", "/etc/passwd", "../x", "a/../b", "-f", "a/-b", "a//b", "a:b", "a#b", "a b", "./x"} {
		if ValidPath(p, false) == nil {
			t.Errorf("path %q accepted", p)
		}
	}
	if ValidPath("", true) != nil {
		t.Error("empty context dir refused")
	}
	if _, err := ValidGitHubRepo("Owner/Repo"); err != nil {
		t.Error(err)
	}
	for _, s := range []string{"o", "o/r/x", "-o/r", "o/r.git", "o/..", "o/r?x"} {
		if _, err := ValidGitHubRepo(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}

func req(t *testing.T) Request {
	t.Helper()
	r, err := ParseRepoURL("https://github.com/acme/app.git")
	if err != nil {
		t.Fatal(err)
	}
	return Request{Repo: r, Ref: "main", Dockerfile: "Dockerfile", Tag: ImageTag(7, 3)}
}

// BuildKit looks for the credential under the URL's host with its port, as spelled there. Under any other
// name it sends no credential, and a private repository on such a server never builds.
func TestCredentialIsNamedAfterTheHostWithItsPort(t *testing.T) {
	for raw, want := range map[string]string{
		"https://git.example.com:3000/acme/app": "git.example.com:3000",
		"https://git.example.com:443/acme/app":  "git.example.com:443",
		"https://Git.Example.com/acme/app.git":  "Git.Example.com",
		"https://github.com/acme/app.git":       "github.com",
	} {
		repo, err := ParseRepoURL(raw)
		if err != nil {
			t.Fatal(raw, err)
		}
		r := req(t)
		r.Repo, r.Username, r.Token = repo, "u", "tok-SECRETSECRET"
		argv, err := r.Argv()
		if err != nil {
			t.Fatal(raw, err)
		}
		fetched, err := url.Parse(repo.FetchURL())
		if err != nil {
			t.Fatal(raw, err)
		}
		if got := argv[len(argv)-1]; got != "id=GIT_AUTH_HEADER."+want+",env="+authEnv || fetched.Host != want {
			t.Errorf("%s: %q, and BuildKit asks for %q", raw, got, fetched.Host)
		}
	}
}

// No input ever becomes an option: every user value sits on the right of a fixed
// key= prefix after a fixed flag; the token is in the environment, never argv.
func TestArgvHasNoInjectionAndNoToken(t *testing.T) {
	r := req(t)
	r.Commit = strings.Repeat("a", 40)
	r.ContextDir = "svc/api"
	r.Dockerfile = "docker/Dockerfile"
	r.Username, r.Token = "x-access-token", "ghs_SECRETSECRETSECRET123"
	argv, err := r.Argv()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"buildctl", "--addr", buildkitSocket, "build", "--progress", "plain", "--frontend", "dockerfile.v0",
		"--opt", "context=https://github.com/acme/app.git#" + r.Commit + ":svc/api",
		"--opt", "build-arg:BUILDKIT_CACHE_MOUNT_NS=s7",
		"--opt", "filename=docker/Dockerfile",
		"--output", "type=docker,name=serverdock.invalid/s7:b3",
		"--secret", "id=GIT_AUTH_HEADER.github.com,env=" + authEnv}
	if strings.Join(argv, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv\n got %q\nwant %q", argv, want)
	}
	for i, a := range argv {
		if strings.Contains(a, r.Token) {
			t.Fatal("the token is in argv")
		}
		// Every argument that does not start with "--" follows a fixed flag or is a fixed word.
		if strings.HasPrefix(a, "-") && i > 0 && strings.HasPrefix(argv[i-1], "--") && argv[i-1] != "--progress" {
			t.Errorf("argument %d %q looks like an option after a flag", i, a)
		}
	}
	env := r.Env()
	if len(env) != 1 || !strings.HasPrefix(env[0], authEnv+"=basic ") {
		t.Fatalf("env %q", env)
	}
	dec, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(env[0], authEnv+"=basic "))
	if string(dec) != "x-access-token:ghs_SECRETSECRETSECRET123" {
		t.Fatalf("header %q", dec)
	}
	// Hostile values are refused before an argv exists.
	for name, mod := range map[string]func(*Request){
		"branch option":  func(r *Request) { r.Ref = "--upload-pack=touch" },
		"path escape":    func(r *Request) { r.Dockerfile = "../../etc/passwd" },
		"context option": func(r *Request) { r.ContextDir = "-x" },
		"fragment":       func(r *Request) { r.Ref = "main#x" },
		"user colon":     func(r *Request) { r.Username, r.Token = "a:b", "tokentokentoken" },
		"half cred":      func(r *Request) { r.Token = "only-a-token" },
		"tag":            func(r *Request) { r.Tag = "docker.io/library/nginx:1" },
	} {
		r := req(t)
		mod(&r)
		if _, err := r.Argv(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// ---- a fake Docker ----

type fakeDocker struct {
	prepareCode int
	planStatus  []string // prepare's exit code, per plan run
	planInfo    string
	planCode    int // buildctl's own, of the plan run
	planned     int
	mu          sync.Mutex
	exists      bool
	running     bool
	config      string
	imageID     string
	creates     int
	starts      int
	stops       int
	removes     int
	execs       [][]string
	envs        [][]string
	getent      string // getent output
	getentCode  int
	buildOut    string // stderr of the build
	buildCode   int
	tar         string
	loadErr     error
	loadEarly   bool  // loadErr comes before the image is read, as on a full disk
	streamErr   error // the build's stream to Docker breaks
	loadedID    string
	loadedBytes int
	hasReserved bool
	// imagesRemoved are the ids ImageRemove was asked for.
	untagged      []string
	untagErr      error
	tagThere      bool // the build's name is taken before the load
	imagesRemoved []string
	created       dockerapi.BuilderSpec
	createErr     error  // BuilderCreate fails with it
	notReady      bool   // buildctl debug never answers
	exitOnStart   bool   // the container stops right after it starts
	logs          string // the container's output
	logsSince     time.Time
	startedAt     time.Time // State.StartedAt
	configTar     []byte    // what the read of serverdock.toml answers
	configLog     string
	configCode    int
	stdin         []byte // what was fed to tar
	tarCode       int
	blockBuild    chan struct{}
	pruneCode     int  // of the prune of the kept build folders
	dieOnBuild    bool // the build stops the container (buildkitd killed)
	oomKilled     bool // State.OOMKilled
	exitCode      int  // State.ExitCode

	// Plan 0019 (ClearCache): the cache volume.
	volExists   bool
	volLabeled  bool  // carries the builder label
	volInUse    bool  // VolumeRemove answers conflict
	volRemoved  int   // VolumeRemove calls that removed it
	volDeadline bool  // the last VolumeRemove had a deadline
	volCalls    int   // VolumeRemove calls
	volErr      error // VolumeRemove fails with it
	stopErr     error // Stop fails with it
	removeErr   error // BuilderRemove fails with it
	// Plan 0045 C5: the cache volumes of previews, beside production's, and every one made.
	others     map[string]bool
	made       []string
	listErr    error
	madeAt     map[string]string     // CreatedAt of a cache volume
	inUse      map[string]bool       // VolumeRemove answers conflict for these
	onRemove   func(context.Context) // called first by VolumeRemove
	inspectErr int                   // so many ContainerInspect calls fail
	tarDies    string                // tar ends at once, saying this
	// What the fetch of a preview's source writes and answers.
	export     string
	exportCode int
}

const fakeBuilderID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const fakeExecID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func (f *fakeDocker) ContainerInspect(ctx context.Context, n string) (dockerapi.ContainerInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inspectErr > 0 {
		f.inspectErr--
		return dockerapi.ContainerInfo{}, errors.New("docker is away")
	}
	if !f.exists {
		return dockerapi.ContainerInfo{}, dockerapi.ErrNotFound
	}
	return dockerapi.ContainerInfo{ID: fakeBuilderID, ImageID: f.imageID, Labels: map[string]string{LabelBuilder: "inst", LabelBuilderConfig: f.config},
		State: dockerapi.ContainerState{Running: f.running, StartedAt: f.startedAt, OOMKilled: f.oomKilled, ExitCode: f.exitCode}}, nil
}
func (f *fakeDocker) BuilderCreate(ctx context.Context, s dockerapi.BuilderSpec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return "", f.createErr
	}
	f.creates++
	f.exists, f.config, f.imageID, f.created = true, s.Labels[LabelBuilderConfig], "sha256:bk", s
	return fakeBuilderID, nil
}
func (f *fakeDocker) LogsSince(ctx context.Context, id string, tail int, since time.Time, w io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logsSince = since
	_, err := io.WriteString(w, f.logs)
	return err
}
func (f *fakeDocker) BuilderRemove(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.removeErr != nil {
		return f.removeErr
	}
	f.removes++
	f.exists, f.running = false, false
	return nil
}
func (f *fakeDocker) ContainerStart(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	f.running = !f.exitOnStart
	return nil
}
func (f *fakeDocker) Stop(ctx context.Context, id string, g int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopErr != nil {
		return f.stopErr
	}
	f.stops++
	f.running = false
	return nil
}
func (f *fakeDocker) BuildNetworkEnsure(ctx context.Context, n string, l map[string]string) error {
	return nil
}
func (f *fakeDocker) VolumeCreate(ctx context.Context, n string, l map[string]string) (dockerapi.VolumeInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.made = append(f.made, n)
	if n != CacheVolumeName("inst") {
		if f.others == nil {
			f.others = map[string]bool{}
		}
		f.others[n] = true
		return dockerapi.VolumeInfo{}, nil
	}
	f.volExists, f.volLabeled = true, true
	return dockerapi.VolumeInfo{}, nil
}
func (f *fakeDocker) VolumeInspect(ctx context.Context, n string) (dockerapi.VolumeInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.others[n] {
		return dockerapi.VolumeInfo{Name: n, Labels: map[string]string{LabelBuilder: "inst"}}, nil
	}
	if !f.volExists || n != CacheVolumeName("inst") {
		return dockerapi.VolumeInfo{}, dockerapi.ErrNotFound
	}
	if f.volLabeled {
		return dockerapi.VolumeInfo{Name: n, Labels: map[string]string{LabelBuilder: "inst"}}, nil
	}
	return dockerapi.VolumeInfo{Name: n, Labels: map[string]string{}}, nil
}
func (f *fakeDocker) VolumeRemove(ctx context.Context, n string) error {
	if f.onRemove != nil {
		f.onRemove(ctx)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.volCalls++
	_, f.volDeadline = ctx.Deadline()
	if f.inUse[n] {
		return dockerapi.ErrConflict
	}
	if f.others[n] {
		delete(f.others, n)
		return nil
	}
	if n != CacheVolumeName("inst") {
		return dockerapi.ErrNotFound
	}
	switch {
	case f.volErr != nil:
		return f.volErr
	case f.volInUse:
		return dockerapi.ErrConflict
	case !f.volExists:
		return dockerapi.ErrNotFound
	}
	f.volExists = false
	f.volRemoved++
	return nil
}
func (f *fakeDocker) ImageInspect(ctx context.Context, ref string) (dockerapi.ImageInfo, error) {
	if ref == BuildKitImage {
		return dockerapi.ImageInfo{ID: "sha256:bk"}, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.loadedBytes == 0 && !f.loadEarly && !f.tagThere {
		return dockerapi.ImageInfo{}, dockerapi.ErrNotFound
	}
	return dockerapi.ImageInfo{ID: f.loadedID, OS: "linux", Architecture: runtime.GOARCH, HasReservedLabel: f.hasReserved}, nil
}
func (f *fakeDocker) ImageStore(context.Context) (dockerapi.ImageStore, error) {
	return dockerapi.ImageStore{Root: "/fake/docker"}, nil
}
func (f *fakeDocker) ImageUntag(_ context.Context, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.untagged = append(f.untagged, ref)
	return f.untagErr
}
func (f *fakeDocker) ImageRemove(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.imagesRemoved = append(f.imagesRemoved, id)
	return nil
}

// prunes counts the cache trims the builder ran.
func (f *fakeDocker) prunes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, a := range f.execs {
		if len(a) > 3 && a[3] == "prune" {
			n++
		}
	}
	return n
}
func (f *fakeDocker) ImagePullAuth(ctx context.Context, ref, auth string, p func(dockerapi.PullProgress)) error {
	return nil
}
func (f *fakeDocker) ExecCreate(ctx context.Context, c string, argv, env []string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, argv)
	f.envs = append(f.envs, env)
	return fakeExecID, nil
}
func (f *fakeDocker) ExecStart(ctx context.Context, id string, stdout, stderr io.Writer) (int, error) {
	f.mu.Lock()
	argv := f.execs[len(f.execs)-1]
	f.mu.Unlock()
	if i := slices.Index(argv, "--output"); argv[0] == "buildctl" && i > 0 && argv[i+1] == "type=tar" {
		_, _ = io.WriteString(stderr, f.configLog)
		_, _ = stdout.Write(f.configTar)
		return f.configCode, nil
	}
	switch argv[0] {
	case "rm":
		return 0, nil
	case "getent":
		_, _ = io.WriteString(stdout, f.getent)
		return f.getentCode, nil
	case "nslookup":
		return 1, nil
	case "sh": // an upload's folder is made, or the constant Dockerfile of a folder build
		if len(argv) == 5 && argv[2] == readPlanned {
			switch argv[4] {
			case exitFile:
				_, _ = io.WriteString(stdout, f.planStatus[min(f.planned, len(f.planStatus))-1])
			case infoFile:
				_, _ = io.WriteString(stdout, f.planInfo)
			}
			return 0, nil
		}
		return f.prepareCode, nil
	}
	if slices.Contains(argv, "type=local,dest="+planDir) { // Railpack's plan run
		f.planned++
		return f.planCode, nil
	}
	if slices.Contains(argv, "type=tar,dest=-") { // the fetch of a preview's source
		if _, err := stdout.Write([]byte(f.export)); err != nil {
			return -1, err
		}
		return f.exportCode, nil
	}
	if argv[0] == "killall" || argv[0] == "rm" {
		return 0, nil
	}
	switch argv[3] {
	case "debug":
		if f.notReady {
			return 1, nil
		}
		return 0, nil
	case "prune":
		if slices.Contains(argv, "--filter") {
			return f.pruneCode, nil
		}
		return 0, nil
	}
	if f.blockBuild != nil {
		select {
		case <-f.blockBuild:
		case <-ctx.Done():
			return -1, ctx.Err()
		}
	}
	_, _ = io.WriteString(stderr, f.buildOut)
	if f.streamErr != nil {
		return -1, f.streamErr
	}
	if f.dieOnBuild {
		f.mu.Lock()
		f.running = false
		f.mu.Unlock()
	}
	if f.buildCode == 0 {
		if _, err := io.WriteString(stdout, f.tar); err != nil {
			return -1, err
		}
	}
	return f.buildCode, nil
}
func (f *fakeDocker) ImageLoad(ctx context.Context, r io.Reader) (dockerapi.LoadedImage, error) {
	if f.loadEarly {
		return dockerapi.LoadedImage{}, f.loadErr
	}
	b, err := io.ReadAll(r)
	f.mu.Lock()
	f.loadedBytes, f.loadedID = len(b), manifestID(b)
	f.mu.Unlock()
	if f.loadErr != nil {
		return dockerapi.LoadedImage{}, f.loadErr
	}
	if err != nil {
		return dockerapi.LoadedImage{}, err
	}
	return dockerapi.LoadedImage{Names: []string{"serverdock.invalid/s7:b3"}}, nil
}

// manifestID is what the containerd store calls an image of this archive.
func manifestID(archive []byte) string {
	for tr := tar.NewReader(bytes.NewReader(archive)); ; {
		h, err := tr.Next()
		if err != nil {
			return ""
		}
		if h.Name != "index.json" {
			continue
		}
		var ix struct{ Manifests []descriptor }
		if json.NewDecoder(tr).Decode(&ix) != nil || len(ix.Manifests) != 1 {
			return ""
		}
		return ix.Manifests[0].Digest
	}
}

// roomy is a disk with all the room a test needs.
func roomy(string) (free, total uint64, err error) { return 100 << 30, 200 << 30, nil }

// imageTar is a docker-archive tar naming tag (extra: more RepoTags).
func imageTar(tag string, extra ...string) string {
	layer := strings.Repeat("L", 100000)
	a := newArchive(tag, layer, "sha256:"+sha(layer))
	tags, _ := json.Marshal(append([]string{tag}, extra...))
	a.list = strings.Replace(a.list, `"RepoTags":["`+tag+`"]`, `"RepoTags":`+string(tags), 1)
	return a.pack()
}

func newTestBuilder(f *fakeDocker, pol netpolicy.Policy) *Builder {
	return New(Config{Docker: f, Instance: "inst", Free: roomy, Unpack: UnpackLayer,
		Settings: func(context.Context) (Settings, error) { return Defaults(), nil },
		Policy:   func(context.Context) (netpolicy.Policy, bool, error) { return pol, true, nil },
		idleStop: 50 * time.Millisecond, readyWait: time.Second, userNSRestricted: func() bool { return false }})
}

func TestBuildRunsAndLoads(t *testing.T) {
	f := &fakeDocker{getent: "140.82.112.3    STREAM github.com\n140.82.112.3 DGRAM\n", tar: imageTar("serverdock.invalid/s7:b3"),
		buildOut: "#1 [internal] load git source https://x-access-token:ghs_SECRETSECRETSECRET123@github.com/acme/app.git\n#2 DONE\n"}
	b := newTestBuilder(f, netpolicy.Policy{})
	r := req(t)
	r.Username, r.Token = "x-access-token", "ghs_SECRETSECRETSECRET123"
	log := NewLogBuffer(r.Secrets())
	var stages []string
	res, err := b.Run(context.Background(), r, log, func(s string) { stages = append(stages, s) })
	if err != nil {
		t.Fatal(err)
	}
	if res.ImageID == "" || res.ImageID != f.loadedID || res.Tag != r.Tag || f.loadedBytes < 100000 {
		t.Fatalf("%+v loaded %d", res, f.loadedBytes)
	}
	if strings.Join(stages, ",") != "builder,precheck,build,load" {
		t.Fatalf("stages %v", stages)
	}
	text, _ := log.Text()
	if strings.Contains(text, "SECRET") {
		t.Fatalf("the token leaked into the log:\n%s", text)
	}
	if !strings.Contains(text, "#2 DONE") {
		t.Fatalf("log %q", text)
	}
	// The builder: created once with caps, the allowlisted security options, never privileged.
	c := f.created
	if c.Memory != 1024<<20 || c.NanoCPUs != 1_000_000_000 || c.PidsLimit != PidsLimit || c.Image != BuildKitImage {
		t.Fatalf("builder spec %+v", c)
	}
	if !c.UnmaskSystemPaths || strings.Join(c.SecurityOpt, ",") != "seccomp=unconfined,apparmor=unconfined" {
		t.Fatalf("builder isolation: unmask %v security %v", c.UnmaskSystemPaths, c.SecurityOpt)
	}
	for _, a := range c.Cmd {
		if strings.Contains(a, "insecure") || strings.Contains(a, "network.host") {
			t.Fatalf("entitlement in the builder: %v", c.Cmd)
		}
	}
	if !strings.Contains(strings.Join(c.Cmd, " "), "--oci-worker-gc-keepstorage=2560,0,5120") {
		t.Fatalf("cache cap missing: %v", c.Cmd)
	}
	// The token travelled only in the build exec's environment.
	for i, argv := range f.execs {
		if strings.Contains(strings.Join(argv, " "), "SECRET") {
			t.Fatal("token in an argv")
		}
		if argv[0] == "buildctl" && argv[3] == "build" && len(f.envs[i]) != 1 {
			t.Fatal("no env on the build exec")
		}
		if argv[0] != "buildctl" || argv[3] != "build" {
			if len(f.envs[i]) != 0 {
				t.Fatalf("env on a non-build exec %v", argv)
			}
		}
	}
	// The idle stop is armed after the build, stops the container and removes it
	// (B10: buildkitd exits 1 on SIGTERM, so a stopped one reads as "Exited (1)").
	if !b.IdleArmed() {
		t.Fatal("idle stop not armed")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		f.mu.Lock()
		stopped := f.stops == 1 && !f.running && f.removes == 1 && !f.exists
		f.mu.Unlock()
		if stopped && !b.IdleArmed() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the idle builder was not stopped")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// B10: at start a builder left by an earlier process is removed: stopped first when
// it runs, removed as is when an older version left it "Exited (1)".
func TestSweepRemovesTheLeftBuilder(t *testing.T) {
	f := &fakeDocker{exists: true, running: true, exitCode: 1}
	newTestBuilder(f, netpolicy.Policy{}).Sweep(context.Background())
	if f.stops != 1 || f.removes != 1 || f.exists {
		t.Fatalf("running: stops %d removes %d exists %v", f.stops, f.removes, f.exists)
	}
	f = &fakeDocker{exists: true, exitCode: 1}
	newTestBuilder(f, netpolicy.Policy{}).Sweep(context.Background())
	if f.stops != 0 || f.removes != 1 || f.exists {
		t.Fatalf("exited: stops %d removes %d exists %v", f.stops, f.removes, f.exists)
	}
	f = &fakeDocker{}
	newTestBuilder(f, netpolicy.Policy{}).Sweep(context.Background())
	if f.stops != 0 || f.removes != 0 {
		t.Fatal("acted with no builder")
	}
}

// The pre-check refuses a host that answers with a metadata, loopback or private
// address (rebinding answers included), and a host this server reaches directly.
func TestPrecheckRefusesBlockedAnswers(t *testing.T) {
	for name, out := range map[string]string{
		"metadata":       "169.254.169.254 STREAM github.com\n",
		"loopback mixed": "140.82.112.3 STREAM github.com\n127.0.0.1 STREAM\n",
		"private":        "10.0.0.8 STREAM github.com\n",
		"docker net":     "172.18.0.9 STREAM github.com\n",
		"no answer":      "",
	} {
		f := &fakeDocker{getent: out}
		b := newTestBuilder(f, netpolicy.Policy{Nets: []netip.Prefix{netip.MustParsePrefix("172.18.0.0/16")}})
		_, err := b.Run(context.Background(), req(t), NewLogBuffer(nil), nil)
		var bf *Failure
		if !errors.As(err, &bf) || bf.Code != CodePrecheck {
			t.Errorf("%s: %v", name, err)
		}
		for _, argv := range f.execs {
			if argv[0] == "buildctl" && argv[3] == "build" {
				t.Errorf("%s: the build ran after a refused check", name)
			}
		}
	}
	// An incomplete view of this host's networks fails closed.
	f := &fakeDocker{getent: "140.82.112.3 STREAM github.com\n"}
	b := New(Config{Docker: f, Instance: "inst", Unpack: UnpackLayer, Policy: func(context.Context) (netpolicy.Policy, bool, error) { return netpolicy.Policy{}, false, nil }, readyWait: time.Second})
	if _, err := b.Run(context.Background(), req(t), NewLogBuffer(nil), nil); err == nil {
		t.Fatal("an incomplete policy let the build run")
	}
}

// B8: the commit a branch build used is read from BuildKit's git source step only;
// the same shape printed by a later step (a RUN line) is never taken.
func TestBranchBuildLearnsItsCommit(t *testing.T) {
	sha, fake := strings.Repeat("a", 40), strings.Repeat("e", 40)
	out := "#1 [internal] load git source https://github.com/acme/app.git#main\n" +
		"#1 2.411 " + fake + "\trefs/heads/other\n" +
		"#1 2.411 " + sha + "\trefs/heads/main\n" +
		"#1 1.844 " + sha + "\n#1 DONE 5.2s\n" +
		"#4 [2/2] RUN echo\n#4 0.2 " + fake + "\trefs/heads/main\n"
	f := &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", tar: imageTar("serverdock.invalid/s7:b3"), buildOut: out}
	res, err := newTestBuilder(f, netpolicy.Policy{}).Run(context.Background(), req(t), NewLogBuffer(nil), nil)
	if err != nil || res.Commit != sha {
		t.Fatalf("%+v %v", res, err)
	}
	// BuildKit's clock can start a little below zero.
	early := NewLogBuffer(nil)
	early.WatchBranch("main")
	_, _ = early.Write([]byte("#1 [internal] load git source https://github.com/acme/app.git#main\n#1 -0.001 " + sha + "\trefs/heads/main\n"))
	if early.Commit() != sha {
		t.Fatalf("a line with a time below zero: %q", early.Commit())
	}
	// A RUN step that prints the shape before any git source step is ignored.
	log := NewLogBuffer(nil)
	log.WatchBranch("main")
	_, _ = log.Write([]byte("#4 0.2 " + fake + "\trefs/heads/main\n"))
	if log.Commit() != "" {
		t.Fatal("a line outside the git source step was taken")
	}
	// A known commit is reported as is, and the log is not consulted.
	r := req(t)
	r.Commit = strings.Repeat("b", 40)
	f = &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", tar: imageTar("serverdock.invalid/s7:b3"), buildOut: out}
	res, err = newTestBuilder(f, netpolicy.Policy{}).Run(context.Background(), r, NewLogBuffer(nil), nil)
	if err != nil || res.Commit != r.Commit {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestOverCapBuildIsReportedAsOutOfMemory(t *testing.T) {
	f := &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", buildCode: 1,
		buildOut: "#5 [2/2] RUN python -c 'x=bytearray(4<<30)'\n#5 ERROR: process \"/bin/sh -c ...\" did not complete successfully: exit code: 137\n"}
	b := newTestBuilder(f, netpolicy.Policy{})
	_, err := b.Run(context.Background(), req(t), NewLogBuffer(nil), nil)
	var bf *Failure
	if !errors.As(err, &bf) || bf.Code != CodeOOM || !strings.Contains(bf.Msg, "1024 MB") {
		t.Fatalf("%v", err)
	}
	f2 := &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", buildCode: 1, buildOut: "#3 ERROR: failed to read dockerfile: open Dockerfile: no such file\n"}
	_, err = newTestBuilder(f2, netpolicy.Policy{}).Run(context.Background(), req(t), NewLogBuffer(nil), nil)
	if !errors.As(err, &bf) || bf.Code != CodeBuild || !strings.Contains(bf.Msg, "no such file") {
		t.Fatalf("%v", err)
	}
}

// B2: the kernel OOM-killed buildkitd itself; buildctl only reports the dropped
// connection. The container's state turns that into the out-of-memory reason.
func TestBuilderKilledByOOMIsReportedAsOutOfMemory(t *testing.T) {
	rpc := "error: failed to receive status: rpc error: code = Unavailable desc = error reading from server: EOF\n"
	f := &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", buildCode: 1, buildOut: rpc, dieOnBuild: true, oomKilled: true, exitCode: 137}
	_, err := newTestBuilder(f, netpolicy.Policy{}).Run(context.Background(), req(t), NewLogBuffer(nil), nil)
	var bf *Failure
	if !errors.As(err, &bf) || bf.Code != CodeOOM || !strings.Contains(bf.Msg, "1024 MB") || !strings.Contains(bf.Msg, "Settings › Builds") {
		t.Fatalf("%v", err)
	}
	// Stopped without an OOM kill: an honest "stopped unexpectedly", not out of memory.
	f = &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", buildCode: 1, buildOut: rpc, dieOnBuild: true, exitCode: 255}
	_, err = newTestBuilder(f, netpolicy.Policy{}).Run(context.Background(), req(t), NewLogBuffer(nil), nil)
	if !errors.As(err, &bf) || bf.Code != CodeBuild || !strings.Contains(bf.Msg, "stopped unexpectedly") || !strings.Contains(bf.Msg, "255") {
		t.Fatalf("%v", err)
	}
	// Still running with OOMKilled left over: the log decides, as before.
	f = &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", buildCode: 1, buildOut: "#3 ERROR: failed to read dockerfile: open Dockerfile: no such file\n", oomKilled: true}
	_, err = newTestBuilder(f, netpolicy.Policy{}).Run(context.Background(), req(t), NewLogBuffer(nil), nil)
	if !errors.As(err, &bf) || bf.Code != CodeBuild || !strings.Contains(bf.Msg, "no such file") {
		t.Fatalf("%v", err)
	}
}

func TestReservedLabelAndLoadFailure(t *testing.T) {
	f := &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", tar: imageTar("serverdock.invalid/s7:b3"), hasReserved: true}
	_, err := newTestBuilder(f, netpolicy.Policy{}).Run(context.Background(), req(t), NewLogBuffer(nil), nil)
	if err == nil || !strings.Contains(err.Error(), "serverdock.*") {
		t.Fatalf("%v", err)
	}
	f = &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", tar: imageTar("serverdock.invalid/s7:b3"), loadErr: errors.New("no space left on device")}
	_, err = newTestBuilder(f, netpolicy.Policy{}).Run(context.Background(), req(t), NewLogBuffer(nil), nil)
	var bf *Failure
	if !errors.As(err, &bf) || bf.Code != CodeLoad {
		t.Fatalf("%v", err)
	}
}

// A cancel during the build ends it as cancelled, and the builder is released.
func TestCancelDuringBuild(t *testing.T) {
	f := &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", blockBuild: make(chan struct{})}
	b := newTestBuilder(f, netpolicy.Policy{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := b.Run(ctx, req(t), NewLogBuffer(nil), nil)
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	err := <-done
	var bf *Failure
	if !errors.As(err, &bf) || bf.Code != CodeCancelled {
		t.Fatalf("%v", err)
	}
	b.mu.Lock()
	active := b.active
	b.mu.Unlock()
	if active != 0 {
		t.Fatal("the builder was not released")
	}
}

// New settings recreate the container on the next build (the cache volume stays).
func TestSettingsChangeRecreatesTheBuilder(t *testing.T) {
	f := &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", tar: imageTar("serverdock.invalid/s7:b3")}
	set := Defaults()
	b := New(Config{Docker: f, Instance: "inst", Free: roomy, Unpack: UnpackLayer, Settings: func(context.Context) (Settings, error) { return set, nil },
		Policy: func(context.Context) (netpolicy.Policy, bool, error) { return netpolicy.Policy{}, true, nil }, readyWait: time.Second, idleStop: time.Hour})
	if _, err := b.Run(context.Background(), req(t), NewLogBuffer(nil), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Run(context.Background(), req(t), NewLogBuffer(nil), nil); err != nil {
		t.Fatal(err)
	}
	if f.creates != 1 {
		t.Fatalf("recreated without a change: %d", f.creates)
	}
	set.MemoryMB = 2048
	if _, err := b.Run(context.Background(), req(t), NewLogBuffer(nil), nil); err != nil {
		t.Fatal(err)
	}
	if f.creates != 2 || f.removes != 1 || f.created.Memory != 2048<<20 {
		t.Fatalf("creates %d removes %d mem %d", f.creates, f.removes, f.created.Memory)
	}
}

func TestLogBufferRedactsCapsAndPages(t *testing.T) {
	b := NewLogBuffer([]string{"supersecretvalue1"})
	_, _ = b.Write([]byte("line one supersecretvalue1\nAuthorization: Bearer abcdefghijklmnop\npass"))
	_, _ = b.Write([]byte("word=hunter22 x\n\x1b[31mred\x1b[0m\n"))
	text, next, tr := b.Since(0)
	for _, bad := range []string{"supersecretvalue1", "abcdefghijklmnop", "hunter22", "\x1b"} {
		if strings.Contains(text, bad) {
			t.Errorf("%q kept in %q", bad, text)
		}
	}
	if tr || next != int64(len(text)) {
		t.Fatal(next, tr)
	}
	_, _ = b.Write([]byte("more\n"))
	more, _, _ := b.Since(next)
	if more != "more\n" {
		t.Fatalf("%q", more)
	}
	// The cap: the tail is kept, lines are cut to MaxLine.
	long := strings.Repeat("x", 5000) + "\n"
	for i := 0; i < 400; i++ {
		_, _ = b.Write([]byte(long))
	}
	all, _, tr := b.Since(0)
	if !tr || len(all) > MaxLog {
		t.Fatalf("len %d truncated %v", len(all), tr)
	}
	for _, l := range strings.Split(strings.TrimSuffix(all, "\n"), "\n") {
		if len(l) > MaxLine {
			t.Fatalf("line of %d bytes", len(l))
		}
	}
	// An old offset is clamped to what is kept.
	if s, _, _ := b.Since(1); len(s) != len(all) {
		t.Fatal("old offset not clamped")
	}
}

func TestParseResolverOutput(t *testing.T) {
	got := parseGetent("140.82.112.3    STREAM github.com\n140.82.112.3    DGRAM\n2606:50c0::1 STREAM\n")
	if len(got) != 3 || got[2] != netip.MustParseAddr("2606:50c0::1") {
		t.Fatal(got)
	}
	ns := parseNslookup("Server:\t\t127.0.0.11\nAddress:\t127.0.0.11:53\n\nNon-authoritative answer:\nName:\tgithub.com\nAddress: 140.82.112.3\n\nName:\tgithub.com\nAddress: 2606:50c0::1\n")
	if len(ns) != 2 || ns[0] != netip.MustParseAddr("140.82.112.3") {
		t.Fatal(ns)
	}
}

func TestSettingsValidate(t *testing.T) {
	if Defaults().Validate() != nil {
		t.Fatal("defaults invalid")
	}
	for _, s := range []Settings{{MemoryMB: 100, CPUsMilli: 1000, CacheMB: 5120, Concurrency: 1, TimeoutS: 1800},
		{MemoryMB: 1024, CPUsMilli: 1000, CacheMB: 5120, Concurrency: 3, TimeoutS: 1800},
		{MemoryMB: 1024, CPUsMilli: 1000, CacheMB: 5120, Concurrency: 2, TimeoutS: 1800},
		{MemoryMB: 1024, CPUsMilli: 1000, CacheMB: 100, Concurrency: 1, TimeoutS: 1800}} {
		if s.Validate() == nil {
			t.Errorf("%+v accepted", s)
		}
	}
}

// An older version's stored concurrency of 2 reads as 1; the other settings are kept.
func TestStoredConcurrencyTwoReadsAsOne(t *testing.T) {
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.W.Exec(`INSERT INTO meta(key, value) VALUES ('build.concurrency', '2'), ('build.memory_mb', '2048')`)
	s, err := LoadSettings(context.Background(), st.R)
	if err != nil || s.Concurrency != 1 || s.MemoryMB != 2048 {
		t.Fatalf("%+v %v", s, err)
	}
}

// An archive that names another image (a hijacked buildkitd tagging, say, the proxy's
// image) is refused before it ends, and the load fails.
func TestForeignImageNameIsRefused(t *testing.T) {
	for name, tarball := range map[string]string{
		"extra repo tag": imageTar("serverdock.invalid/s7:b3", "docker.io/library/nginx:1.27"),
		"other tag":      imageTar("docker.io/library/postgres:16"),
		"not a tar":      "TTTT",
	} {
		f := &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", tar: tarball}
		_, err := newTestBuilder(f, netpolicy.Policy{}).Run(context.Background(), req(t), NewLogBuffer(nil), nil)
		var bf *Failure
		if !errors.As(err, &bf) || bf.Code != CodeLoad {
			t.Errorf("%s: %v", name, err)
		}
	}
	const ours = "serverdock.invalid/s7:b3"
	if !loadedOK([]string{ours}, ours) {
		t.Fatal("loadedOK refuses the build's own tag")
	}
	for _, names := range [][]string{nil, {"nginx:latest"}, {ours, "sha256:abc"}, {ours, ours}, {"sha256:abc"}, {"docker.io/" + ours}, {"b3"}} {
		if loadedOK(names, ours) {
			t.Errorf("loadedOK takes %q", names)
		}
	}
}

// Docker resolves the whole path of an archive's entry and follows its links, so an entry
// that only becomes manifest.json there is refused, and so is a second or unnamed image.
func TestRelayImageTakesOnlyTheLayoutBuildKitWrites(t *testing.T) {
	const tag = "serverdock.invalid/s7:b3"
	type entry struct {
		name, body, link string
		typ              byte
	}
	real := newArchive(tag, "layer", "sha256:"+sha("layer"))
	at := func(body string) entry { return entry{name: "blobs/sha256/" + sha(body), body: body} }
	blob := at("layer")
	man := entry{name: "manifest.json", body: real.list}
	idx := entry{name: "index.json", body: real.index}
	// What BuildKit v0.34.2 writes with --output type=docker, in its order.
	good := []entry{{name: "blobs/", typ: tar.TypeDir}, {name: "blobs/sha256/", typ: tar.TypeDir}, blob, at(real.config), at(real.manifest), idx, man, {name: "oci-layout", body: "{}"}}
	evil := `[{"Config":"c","RepoTags":["postgres:16"],"Layers":null}]`
	pack := func(es []entry) *bytes.Buffer {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		for _, e := range es {
			if e.typ == 0 {
				e.typ = tar.TypeReg
			}
			h := &tar.Header{Name: e.name, Linkname: e.link, Mode: 0o644, Size: int64(len(e.body)), Typeflag: e.typ}
			if err := tw.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		return &b
	}
	var out bytes.Buffer
	if err := relayImage(context.Background(), &out, pack(good), tag); err != nil {
		t.Fatal(err)
	}
	// The blobs go on as they came; the metadata after them is ServerDock's own.
	tr := tar.NewReader(&out)
	for _, e := range good[:len(good)-3] {
		h, err := tr.Next()
		if err != nil {
			t.Fatal(err)
		}
		if body, _ := io.ReadAll(tr); h.Name != e.name || string(body) != e.body {
			t.Fatalf("%s: relayed as %s %q", e.name, h.Name, body)
		}
	}
	for _, name := range []string{"oci-layout", "index.json", "manifest.json"} {
		if h, err := tr.Next(); err != nil || h.Name != name {
			t.Fatalf("after the blobs: %v, want %s (%v)", h, name, err)
		}
	}
	with := func(es ...entry) []entry { return append(append([]entry{}, good...), es...) }
	for name, es := range map[string][]entry{
		"dot dot":            with(entry{name: "x/../manifest.json", body: evil}),
		"absolute":           with(entry{name: "/manifest.json", body: evil}),
		"dot slash slash":    with(entry{name: ".//manifest.json", body: evil}),
		"dot slash":          with(entry{name: "./manifest.json", body: evil}),
		"second manifest":    with(man),
		"folder link":        with(entry{name: "d", link: ".", typ: tar.TypeSymlink}, entry{name: "d/manifest.json", body: evil}),
		"blob link":          with(entry{name: "blobs/sha256/" + strings.Repeat("b", 64), link: "manifest.json", typ: tar.TypeLink}),
		"repositories":       with(entry{name: "repositories", body: `{"postgres":{"16":"x"}}`}),
		"no index":           {blob, man},
		"no manifest":        {blob, idx},
		"an untagged image":  {blob, idx, {name: "manifest.json", body: `[{"Config":"c","RepoTags":["` + tag + `"]},{"Config":"d"}]`}},
		"only untagged":      {blob, idx, {name: "manifest.json", body: `[{"Config":"c"}]`}},
		"two in the index":   {blob, man, {name: "index.json", body: `{"manifests":[{"annotations":{"io.containerd.image.name":"` + tag + `"}},{}]}`}},
		"short name as name": {blob, man, {name: "index.json", body: `{"manifests":[{"annotations":{"io.containerd.image.name":"b3"}}]}`}},
	} {
		if err := relayImage(context.Background(), io.Discard, pack(es), tag); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// GNU tar's pax form of a 50 MB file of zeros, in 10 KiB of archive: Go's reader unpacks it
// in full, and the target's disk would take it.
func TestRelayImageRefusesASparseFile(t *testing.T) {
	raw, err := base64.StdEncoding.DecodeString(
		"H4sIAAAAAAACA+3UzWqEMBQF4KzzFD6B3vyY6MJt21UplD5AbAO16FgSC9KnbzoMRWcxs5gyMHg+hEhuIOGaY9uPbSziu5OlKZ7c/ODdmw+xaC" +
			"/EFigxWu/H5HgkTZaJUglpDRmZ1kmjjWTZzK7gK04upKOwbZIyu398yeOnC9Hng/sYQyP40Wy3S7PEa7uc3bnBN+3y+lx6Z7habRu862P37ZtS" +
			"allVJLiibJi6tK2wdUXK1lTlolZGKaGr36o7WX09rkoShyrbqtUHTM1/3vf+rut9rsgY8x8/gjP5F+lZ5z+9Cssyumb+wzhOp9adq99q/vkhXc" +
			"QF/wsabTcQGzOjBQAAAAAAAAAAAAAAAAAAADfvB02qb00AKAAA")
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := relayImage(context.Background(), io.Discard, zr, "serverdock.invalid/s7:b3"); !errors.Is(err, errArchive) {
		t.Fatalf("%v", err)
	}
}

// A secret that arrives across the 16 KiB cut of a long unterminated line is still
// removed whole.
func TestLogBufferSecretAcrossALongLineCut(t *testing.T) {
	const secret = "ghs_STRADDLINGSECRET0123456789"
	for _, at := range []int{maxPending - 10, maxPending - 1, maxPending + 3} {
		b := NewLogBuffer([]string{secret})
		line := strings.Repeat("x", at) + secret + strings.Repeat("y", 100)
		for i := 0; i < len(line); i += 4096 { // arrives in pieces
			_, _ = b.Write([]byte(line[i:min(i+4096, len(line))]))
		}
		b.Flush()
		text, _ := b.Text()
		if strings.Contains(text, "STRADDLING") || strings.Contains(text, "0123456789y") {
			t.Fatalf("at %d: a piece of the secret survived", at)
		}
	}
}

// A BuildKit container that never answers: the failure and the build log carry its
// last output lines (cleaned), whether it exited or the wait ran out.
func TestBuilderNotReadyShowsTheContainersLastOutput(t *testing.T) {
	for _, exit := range []bool{true, false} {
		f := &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", notReady: true, exitOnStart: exit}
		f.logs = "starting\n\x1b[31m[rootlesskit:parent] error: failed to setup UID/GID map: newuidmap: write to uid_map failed: Operation not permitted\x1b[0m\n"
		b := newTestBuilder(f, netpolicy.Policy{})
		b.cfg.readyWait = 600 * time.Millisecond
		log := NewLogBuffer(nil)
		_, err := b.Run(context.Background(), req(t), log, nil)
		var fl *Failure
		if !errors.As(err, &fl) || fl.Code != CodeBuilder {
			t.Fatalf("exit=%v: %v", exit, err)
		}
		want := "the BuildKit container exited before it became ready"
		if !exit {
			want = "BuildKit did not become ready in time"
		}
		if !strings.HasPrefix(fl.Msg, want) || !strings.Contains(fl.Msg, "uid_map failed: Operation not permitted") || strings.Contains(fl.Msg, "\x1b") {
			t.Errorf("exit=%v: message %q", exit, fl.Msg)
		}
		if !log.Contains("buildkitd: starting") {
			t.Errorf("exit=%v: build log lacks the container output", exit)
		}
	}
}

// Where the kernel restricts unprivileged user namespaces (Ubuntu 23.10 and later),
// the builder runs under the serverdock-buildkit profile, not apparmor=unconfined
// (rootlesskit cannot start otherwise); a change of that choice recreates it; and a
// profile Docker cannot use is reported with the way to load it.
func TestBuilderUsesTheUserNSProfileWhereTheKernelRestrictsIt(t *testing.T) {
	f := &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", tar: imageTar("serverdock.invalid/s7:b3")}
	b := newTestBuilder(f, netpolicy.Policy{})
	restricted := true
	b.cfg.userNSRestricted = func() bool { return restricted }
	if _, err := b.Run(context.Background(), req(t), NewLogBuffer(nil), nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.created.SecurityOpt, ","); got != "seccomp=unconfined,apparmor=serverdock-buildkit" || !f.created.UnmaskSystemPaths {
		t.Fatalf("security options %q unmask %v", got, f.created.UnmaskSystemPaths)
	}
	restricted = false
	if _, err := b.Run(context.Background(), req(t), NewLogBuffer(nil), nil); err != nil {
		t.Fatal(err)
	}
	if f.creates != 2 || strings.Join(f.created.SecurityOpt, ",") != "seccomp=unconfined,apparmor=unconfined" {
		t.Fatalf("creates %d, security options %v", f.creates, f.created.SecurityOpt)
	}
	f2 := &fakeDocker{createErr: errors.New(`dockerapi: builder create: status 500: AppArmor enabled on system but the serverdock-buildkit profile could not be loaded`)}
	b2 := newTestBuilder(f2, netpolicy.Policy{})
	b2.cfg.userNSRestricted = func() bool { return true }
	_, err := b2.Run(context.Background(), req(t), NewLogBuffer(nil), nil)
	var fl *Failure
	if !errors.As(err, &fl) || !strings.Contains(fl.Msg, "sudo apparmor_parser -r /etc/apparmor.d/serverdock-buildkit") {
		t.Fatalf("%v", err)
	}
}

// The embedded profile is unconfined plus userns, and nothing else.
func TestAppArmorProfileText(t *testing.T) {
	for _, want := range []string{"abi <abi/4.0>,", "profile serverdock-buildkit flags=(unconfined) {", "  userns,\n}"} {
		if !strings.Contains(AppArmorProfileText, want) {
			t.Errorf("profile lacks %q", want)
		}
	}
}

// The readiness failure's message is redacted like the build log (a secret the
// container printed never reaches the job's reason), and the output is read only
// since the container's last start (an earlier run may have been another app's).
func TestBuilderNotReadyRedactsAndReadsOnlySinceTheLastStart(t *testing.T) {
	const secret = "ghs_supersecrettoken123"
	start := time.Date(2026, 12, 10, 20, 30, 0, 0, time.UTC)
	f := &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", notReady: true, exitOnStart: true, startedAt: start,
		logs: "error: fetching with " + secret + " failed\n"}
	b := newTestBuilder(f, netpolicy.Policy{})
	b.cfg.readyWait = 600 * time.Millisecond
	_, err := b.Run(context.Background(), req(t), NewLogBuffer([]string{secret}), nil)
	var fl *Failure
	if !errors.As(err, &fl) || strings.Contains(fl.Msg, secret) || !strings.Contains(fl.Msg, "error: fetching with") {
		t.Fatalf("%v", err)
	}
	if !f.logsSince.Equal(start) {
		t.Fatalf("logs read since %v, want the last start %v", f.logsSince, start)
	}
}

// Plan 0026 D: a build refused for a reserved label after its load removes its image, by
// name and unforced (never by id: the same image may have another name, plan 0045).
func TestReservedLabelImageIsRemoved(t *testing.T) {
	f := &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", tar: imageTar("serverdock.invalid/s7:b3"), hasReserved: true}
	_, err := newTestBuilder(f, netpolicy.Policy{}).Run(context.Background(), req(t), NewLogBuffer(nil), nil)
	if err == nil || !slices.Equal(f.untagged, []string{"serverdock.invalid/s7:b3"}) || len(f.imagesRemoved) != 0 {
		t.Fatalf("%v untagged %v removed %v", err, f.untagged, f.imagesRemoved)
	}
	f = &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", tar: imageTar("serverdock.invalid/s7:b3")}
	if _, err := newTestBuilder(f, netpolicy.Policy{}).Run(context.Background(), req(t), NewLogBuffer(nil), nil); err != nil || len(f.imagesRemoved) != 0 {
		t.Fatalf("a good build removed %v (%v)", f.imagesRemoved, err)
	}
}

// Plan 0026 D: a failed build trims the cache when the builder still runs, but not after
// an out-of-memory stop, an OOM in the log, or a cancel.
func TestFailedBuildTrimsTheCache(t *testing.T) {
	run := func(f *fakeDocker, ctx context.Context) *Failure {
		_, err := newTestBuilder(f, netpolicy.Policy{}).Run(ctx, req(t), NewLogBuffer(nil), nil)
		var bf *Failure
		if !errors.As(err, &bf) {
			t.Fatalf("%v", err)
		}
		return bf
	}
	f := &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", buildCode: 1, buildOut: "#3 ERROR: failed to read dockerfile\n"}
	if bf := run(f, context.Background()); bf.Code != CodeBuild || f.prunes() != 1 {
		t.Fatalf("%v prunes %d", bf, f.prunes())
	}
	f = &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", buildCode: 1, buildOut: "#7 write /app/x: no space left on device\n"}
	if bf := run(f, context.Background()); bf.Code != CodeDiskFull || f.prunes() != 1 || !strings.Contains(bf.Msg, "most likely") || !strings.Contains(bf.Msg, "/app/x") {
		t.Fatalf("%v prunes %d", bf, f.prunes())
	}
	f = &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", buildCode: 1, buildOut: "exit code: 137\n"}
	if bf := run(f, context.Background()); bf.Code != CodeOOM || f.prunes() != 0 {
		t.Fatalf("%v prunes %d", bf, f.prunes())
	}
	f = &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", buildCode: 1, buildOut: "rpc error: code = Unavailable EOF\n", dieOnBuild: true, oomKilled: true, exitCode: 137}
	if bf := run(f, context.Background()); bf.Code != CodeOOM || f.prunes() != 0 {
		t.Fatalf("%v prunes %d", bf, f.prunes())
	}
	f = &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", blockBuild: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	if bf := run(f, ctx); bf.Code != CodeCancelled || f.prunes() != 0 {
		t.Fatalf("%v prunes %d", bf, f.prunes())
	}
}

func (f *fakeDocker) ExecCreateStdin(ctx context.Context, c string, argv, env []string) (string, error) {
	return f.ExecCreate(ctx, c, argv, env)
}

func (f *fakeDocker) ExecStdin(ctx context.Context, id string, stdin io.Reader, stdout, stderr io.Writer) error {
	if f.tarDies != "" {
		_, _ = io.WriteString(stderr, f.tarDies)
		return errors.New("the exec ended")
	}
	b, err := io.ReadAll(stdin)
	f.mu.Lock()
	f.stdin = b
	f.mu.Unlock()
	return err
}

func (f *fakeDocker) ExecExitCode(context.Context, string) (int, error) { return f.tarCode, nil }

func (f *fakeDocker) VolumeListAll(context.Context) (out dockerapi.InvList[dockerapi.InvVolume], err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return out, f.listErr
	}
	add := func(n string, ours bool) {
		v := dockerapi.InvVolume{Name: n}
		if ours {
			v.SD.Labels = map[string]string{LabelBuilder: "inst"}
		}
		out.Items = append(out.Items, v)
	}
	if f.volExists {
		add(CacheVolumeName("inst"), f.volLabeled)
	}
	for n := range f.others {
		add(n, true)
		out.Items[len(out.Items)-1].CreatedAt = f.madeAt[n]
	}
	// Somebody else's volume with a name like ours, and another install's.
	add(CacheVolumeName("inst")+"-stranger", false)
	add(CacheVolumeName("other")+"-p1", true)
	return out, nil
}
