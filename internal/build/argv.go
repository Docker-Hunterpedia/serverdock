package build

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// buildSecretEnv starts the names of the exec variables that carry build secrets.
const buildSecretEnv = "SD_BUILD_SECRET_"

// The pinned BuildKit image (ADR 0021): rootless, by digest. Changing it is a
// reviewed change (security): the digest is the multi-arch index of the tag.
const (
	BuildKitImage = "moby/buildkit:v0.34.2-rootless@sha256:c8252268760e1baba80780d63d738ef9f260fb7c7c0973c78494cb9ddd99eda1"
	// buildkitSocket is rootless BuildKit's default address inside its container.
	buildkitSocket = "unix:///run/user/1000/buildkit/buildkitd.sock"
	// cacheTarget is where the rootless image keeps its state (the cache volume).
	cacheTarget = "/home/user/.local/share/buildkit"
	// authEnv carries the git credential header into buildctl's environment.
	authEnv = "SD_GIT_AUTH_HEADER"
	// ImageHost is the registry host of built images: a .invalid name (RFC 2606),
	// so no code path can ever pull a look-alike from a registry (plan 0007 D2).
	ImageHost = "serverdock.invalid"
)

// ImageTag is the tag of a service's build.
func ImageTag(service int64, number int) string {
	return ImageHost + "/s" + strconv.FormatInt(service, 10) + ":b" + strconv.Itoa(number)
}

var (
	imageTagRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^` + regexp.QuoteMeta(ImageHost) + `/s[1-9][0-9]*:b[1-9][0-9]*$`)
	})
	imageDigestRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^` + regexp.QuoteMeta(ImageHost) + `/s[1-9][0-9]*@sha256:[0-9a-f]{64}$`)
	})
)

// IsImageTag reports whether a name is exactly of the form ImageTag writes.
func IsImageTag(ref string) bool { return imageTagRe().MatchString(ref) }

// IsImageDigest reports whether a repository digest belongs to a build's repository (the
// containerd image store lists one for a locally built image).
func IsImageDigest(ref string) bool { return imageDigestRe().MatchString(ref) }

// Request is one build: everything is already validated by the caller (the action
// that saved the source, and Validate here again).
type Request struct {
	Repo       Repo
	Ref        string // branch
	Commit     string // "" builds the branch head
	Dockerfile string
	ContextDir string
	Tag        string
	// Folder, when set, is a folder of the repository that is built without a
	// Dockerfile (static.go); Dockerfile and ContextDir are then not used.
	Folder string
	// Username and Token are the git credential (both or neither). Token is a secret:
	// it reaches buildctl only through the exec environment, never argv.
	Username, Token string
	// Source, when set, is the build context instead of a repository (plan 0044, an upload):
	// Repo, Ref, Commit and the credential are then empty.
	Source Source
	// BuildArgs and BuildSecrets come from serverdock.toml (plan 0044). Arguments end up in
	// the image's history. A secret reaches a RUN step as a BuildKit secret mount with its
	// name, and travels in the exec environment like the git credential.
	BuildArgs    map[string]string
	BuildSecrets []BuildSecret
	// Hide are further values the log is scrubbed of: the parts of filled-in shared
	// variables. They stay with the panel.
	Hide []string
	// Config, when set, has the app's serverdock.toml read before the build (plan 0044, A).
	Config *ConfigStep
	// Preview, when set, makes this a preview's build (plan 0045, C5): a cache of its own,
	// and a source that is fetched in a run of its own.
	Preview *Preview
	// TimeoutS, when set, bounds the build's time instead of the builder's own setting: a
	// builder server takes the panel's.
	TimeoutS int
	// Sink, when set, takes the image archive instead of this server's Docker: it goes to
	// another server (plan 0045).
	Sink Sink
	// Method is how it is built; "" is the Dockerfile.
	Method Method
	// SecretsMAC is an HMAC under the install's key, for Railpack's secrets-hash. A builder
	// has no key: it gets SecretsHash, what the panel made of it.
	SecretsMAC  func(data []byte) string
	SecretsHash string
	// exported says that the source is in exportDir now.
	exported bool
}

// Sink takes the archive of one build as it is made, and returns the image's id where it
// went ("" when it does not know it). The archive is complete only when its read ends
// without an error. A *Failure it returns ends the build with that reason.
type Sink func(ctx context.Context, archive io.Reader) (imageID string, err error)

// BuildSecret is one secret of a build: the name the Dockerfile mounts it by, and its value.
type BuildSecret struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	// Unsearched: a short value from a shared variable, which the log is not scrubbed of
	// (ADR 0058). A secret variable of a service is never that short.
	Unsearched bool `json:"unsearched,omitempty"`
}

// The limits of build arguments and secrets. They keep the exec within Docker's limits here
// (dockerapi.MaxExecArgs arguments of 4,096 bytes, 8 variables).
const (
	MaxBuildArgs     = 16
	MaxBuildSecrets  = 6
	MaxBuildArgBytes = 4000 // of a name and its value; of a secret's value
)

func (r Request) validateExtras() error {
	if len(r.BuildArgs) > MaxBuildArgs || len(r.BuildSecrets) > MaxBuildSecrets {
		return errors.New("build: too many build arguments or secrets")
	}
	for n, v := range r.BuildArgs {
		// BUILDKIT_SYNTAX and its like change how the build itself works.
		if policy.ValidateEnvName(n) != nil || strings.HasPrefix(strings.ToUpper(n), "BUILDKIT_") || len(n)+len(v) > MaxBuildArgBytes || strings.ContainsRune(v, 0) {
			return errors.New("build: a build argument is not valid")
		}
	}
	for _, s := range r.BuildSecrets {
		// BuildKit would use a secret named GIT_AUTH_... to fetch the repository.
		if policy.ValidateEnvName(s.Name) != nil || strings.HasPrefix(strings.ToUpper(s.Name), "GIT_AUTH_") || len(s.Value) > MaxBuildArgBytes || strings.ContainsRune(s.Value, 0) {
			return errors.New("build: a build secret is not valid")
		}
	}
	return nil
}

// Validate checks the request again right before it becomes an argv.
func (r Request) Validate() error {
	if r.Source != nil {
		if err := r.checkUpload(); err != nil {
			return err
		}
	} else {
		if _, err := ParseRepoURL(r.Repo.URL); err != nil {
			return err
		}
		if err := ValidBranch(r.Ref); err != nil {
			return err
		}
		if r.Commit != "" {
			if err := ValidCommit(r.Commit); err != nil {
				return err
			}
		}
	}
	if r.Folder != "" {
		if err := ValidPath(r.Folder, false); err != nil {
			return err
		}
	} else {
		if err := ValidPath(r.Dockerfile, false); err != nil {
			return err
		}
		if err := ValidPath(r.ContextDir, true); err != nil {
			return err
		}
	}
	if err := r.checkMethod(); err != nil {
		return err
	}
	if p := r.Preview; p != nil {
		if r.Source != nil || p.Project <= 0 {
			return errors.New("build: a preview is built from the Git repository of a project")
		}
		if err := r.checkPreview(); err != nil {
			return err
		}
		if p.Fork && (r.Token != "" || len(r.BuildSecrets) > 0) {
			return errors.New("build: a fork's build gets no credential and no secret")
		}
	}
	if r.TimeoutS != 0 && (r.TimeoutS < 300 || r.TimeoutS > 7200) {
		return errors.New("build: the time limit must be 300 to 7200 seconds")
	}
	if err := r.validateExtras(); err != nil {
		return err
	}
	if !strings.HasPrefix(r.Tag, ImageHost+"/s") {
		return errors.New("build: bad image tag")
	}
	if (r.Username == "") != (r.Token == "") || strings.ContainsAny(r.Username, ":\r\n") {
		return errors.New("build: the credential needs a user name and a token")
	}
	return nil
}

// checkMethod keeps out of a Railpack build what only a Dockerfile takes.
func (r Request) checkMethod() error {
	if r.SecretsHash != "" && !secretsHashRe().MatchString(r.SecretsHash) {
		return errors.New("build: the secrets' hash is not valid")
	}
	switch r.Method {
	case "", MethodDockerfile:
		return nil
	case MethodRailpack:
	default:
		return errors.New("build: unknown build method")
	}
	switch {
	case r.Source != nil:
		return errors.New("build: Railpack builds from a Git repository")
	case r.Folder != "":
		return errors.New("build: a folder of ready files is not built with Railpack")
	case len(r.BuildArgs) > 0:
		return errors.New("build: build.args are for a Dockerfile; Railpack takes its settings from railpack.json")
	}
	for _, s := range r.BuildSecrets {
		// Its own settings: the plan run has a stand-in for the value.
		if strings.HasPrefix(strings.ToUpper(s.Name), "RAILPACK_") {
			return errors.New("build: a RAILPACK_ name is a setting of Railpack's and cannot be a build secret")
		}
	}
	return nil
}

var secretsHashRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{64}$`) })

// app is "s<service id>", taken from the tag that Validate has checked.
func (r Request) app() string {
	name, _, _ := strings.Cut(strings.TrimPrefix(r.Tag, ImageHost+"/"), ":")
	return name
}

// gitContext is BuildKit's git context: the repository's address for the folder that is built.
func (r Request) gitContext() string {
	dir := r.ContextDir
	if r.Folder != "" {
		dir = r.Folder
	}
	return r.gitAddress(strings.TrimSuffix(dir, "/"))
}

// gitAddress is what BuildKit is given to fetch dir ("": all) of the repository, the URL
// ending in .git. The build and the read of serverdock.toml share it.
//
// An app's is URL#ref[:dir], the ref being the commit when known, so the exact pushed commit
// is built. A preview's names the ref and the checksum of the commit, so BuildKit refuses a
// commit that is not the one that ref has: the commit alone would be fetched from anywhere in
// the repository, a stranger's pull request too. Never add fetch-by-commit, which skips the
// ref. A fork's submodules are not fetched: its .gitmodules may name any address.
func (r Request) gitAddress(dir string) string {
	base := r.Repo.FetchURL()
	if u := testGitURL(); u != "" {
		base = u
	}
	if p := r.Preview; p != nil {
		s := base + "?ref=" + url.QueryEscape(p.Ref) + "&checksum=" + r.Commit
		if dir != "" {
			s += "&subdir=" + url.QueryEscape(dir)
		}
		if p.Fork {
			s += "&submodules=false"
		}
		return s
	}
	ref := r.Ref
	if r.Commit != "" {
		ref = r.Commit
	}
	s := base + "#" + ref
	if dir != "" {
		s += ":" + dir
	}
	return s
}

// forkRef is the ref a provider keeps the head of a pull or merge request under. It is
// compiled when first used.
var forkRef = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^refs/(pull|merge-requests)/[1-9][0-9]*/head$`)
})

// checkPreview wants the one commit a preview is of, and the ref it must be on.
func (r Request) checkPreview() error {
	p := r.Preview
	if len(r.Commit) != 40 || ValidCommit(r.Commit) != nil {
		return errors.New("build: a preview is built from one full commit")
	}
	if p.Fork {
		if !forkRef().MatchString(p.Ref) {
			return errors.New("build: a fork's preview is built from the ref of its pull or merge request")
		}
		return nil
	}
	if branch, ok := strings.CutPrefix(p.Ref, "refs/heads/"); !ok || ValidBranch(branch) != nil {
		return errors.New("build: a preview of the repository's own branch is built from that branch")
	}
	return nil
}

// Argv is the buildctl command: fixed flags, and every value that came from a user
// is the right-hand side of a key=value argument of a fixed flag, so no input can
// ever become an option (each starts with a fixed prefix: "context=", "filename=",
// "type=docker,name="). There is no shell.
func (r Request) Argv() ([]string, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	if r.Method == MethodRailpack {
		return r.railpackArgv(), nil
	}
	argv := []string{
		"buildctl", "--addr", buildkitSocket, "build",
		"--progress", "plain",
		"--frontend", "dockerfile.v0",
	}
	switch {
	case r.exported && r.Folder != "":
		argv = append(argv, "--local", "dockerfile="+staticSrcDir, "--local", "context="+staticSrcDir, "--local", "src="+exportDir, "--opt", "context:src=local:src")
	case r.exported:
		argv = append(argv, "--local", "context="+exportDir, "--local", "dockerfile="+exportDir)
	case r.Folder != "":
		argv = append(argv, "--local", "dockerfile="+staticSrcDir, "--local", "context="+staticSrcDir, "--opt", "context:src="+r.gitContext())
	case r.Source != nil:
		dir := path.Join(uploadDir, r.ContextDir)
		argv = append(argv, "--local", "context="+dir, "--local", "dockerfile="+dir)
	default:
		argv = append(argv, "--opt", "context="+r.gitContext())
	}
	mounts := r.app()
	if r.Source != nil {
		// An upload's cache mounts are not the Git builds' of the same app: a RUN step that
		// names a mount by id has no app in its cache key in a Git build, so what an upload
		// wrote there would reach other apps through the Git build's layer.
		mounts = "u" + strings.TrimPrefix(mounts, "s")
	}
	argv = append(argv, "--opt", "build-arg:BUILDKIT_CACHE_MOUNT_NS="+mounts)
	// An upload may come from a one-app token, and the builder is every app's (plan 0044).
	if r.Source != nil {
		// cmdline: what BuildKit sets for a frontend it has already started, so no
		// "# syntax=" line brings one of its own, which could name any cache mount.
		// add-hosts: a mount's own id is not in the cache key of a RUN step, so a step
		// filled from this app's cache would be handed to an app that runs the same
		// line. A host name of the app is in the key.
		argv = append(argv, "--opt", "cmdline=builtin", "--opt", "add-hosts=sd-cache-"+mounts+".invalid=127.0.0.1",
			// ADD of a Git repository pinned to a commit is served from the cache without
			// asking the repository, so it would hand over another app's private code.
			"--source-policy-file", uploadPolicyPath)
	}
	if r.Folder == "" { // ServerDock's own Dockerfile of a folder has the usual name
		argv = append(argv, "--opt", "filename="+r.Dockerfile)
	}
	argv = append(argv, "--output", "type=docker,name="+r.Tag)
	if r.Token != "" && !r.exported {
		argv = append(argv, "--secret", r.gitSecret())
	}
	for _, n := range slices.Sorted(maps.Keys(r.BuildArgs)) {
		argv = append(argv, "--opt", "build-arg:"+n+"="+r.BuildArgs[n])
	}
	for i, s := range r.BuildSecrets {
		// The variable's name is ours: the secret's own could be one buildctl reads.
		argv = append(argv, "--secret", "id="+s.Name+",env="+buildSecretEnv+strconv.Itoa(i+1))
	}
	return argv, nil
}

// gitSecret gives buildctl the git credential, from the exec environment.
func (r Request) gitSecret() string {
	return "id=GIT_AUTH_HEADER." + r.Repo.authority() + ",env=" + authEnv
}

// Env is the exec environment: the git credential as an HTTP Authorization value
// (basic, user:token), or nothing.
func (r Request) Env() []string {
	var env []string
	// The build of an exported source gets no git credential; Railpack's always is one.
	if !r.exported && r.Method != MethodRailpack {
		env = r.gitEnv()
	}
	for i, s := range r.BuildSecrets {
		env = append(env, buildSecretEnv+strconv.Itoa(i+1)+"="+s.Value)
	}
	return env
}

// gitEnv is the part of Env that the read of serverdock.toml gets too.
func (r Request) gitEnv() []string {
	if r.Token == "" {
		return nil
	}
	return []string{authEnv + "=basic " + base64.StdEncoding.EncodeToString([]byte(r.Username+":"+r.Token))}
}

// Secrets are the values the build's output is scrubbed of: the token and the
// header value (and its base64 part).
func (r Request) Secrets() []string {
	var out []string
	if r.Token != "" {
		b := base64.StdEncoding.EncodeToString([]byte(r.Username + ":" + r.Token))
		out = []string{r.Token, b, "basic " + b}
	}
	return append(out, r.buildSecretValues()...)
}

func (r Request) buildSecretValues() []string {
	var out []string
	for _, s := range r.BuildSecrets {
		if !s.Unsearched {
			out = append(out, s.Value)
		}
	}
	return append(out, r.Hide...)
}

// LogSecrets are the values of the build's own secrets to scrub its output of.
func (r Request) LogSecrets() []string { return r.buildSecretValues() }

// pruneArgv keeps the cache under capMB.
func pruneArgv(capMB int) []string {
	return []string{"buildctl", "--addr", buildkitSocket, "prune", "--keep-storage", strconv.Itoa(capMB)}
}

// pruneSourcesArgv drops the copies of build folders that BuildKit keeps between builds.
func pruneSourcesArgv() []string {
	return []string{"buildctl", "--addr", buildkitSocket, "prune", "--filter", "type==source.local"}
}

// endClientsArgv ends every buildctl in the builder.
func endClientsArgv() []string { return []string{"killall", "buildctl"} }

// readyArgv answers once buildkitd is up.
func readyArgv() []string {
	return []string{"buildctl", "--addr", buildkitSocket, "debug", "workers"}
}

// resolveArgv resolves a host name inside the BuildKit container (musl getent).
func resolveArgv(host string) []string { return []string{"getent", "ahosts", host} }
