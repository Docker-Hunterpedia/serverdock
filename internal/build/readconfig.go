package build

// serverdock.toml is read before the build (plan 0044, A): from a Git repository by a small
// BuildKit run with a constant Dockerfile (the proof is static_integration_test.go), from an
// upload by walking its tar here. The file is whatever whoever can push wrote, so it is bounded
// and must be a plain file; nothing of it reaches a command but through the checked path.

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"path"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// CodeConfig is the failure of a build whose serverdock.toml is wrong or cannot be read.
const CodeConfig = "config"

// MaxConfigBytes is the largest serverdock.toml that is read.
const MaxConfigBytes = 64 << 10

// maxConfigOutput bounds what of BuildKit's tar is kept: the file, its headers and padding.
const maxConfigOutput = 256 << 10

// ConfigStep has serverdock.toml read before a build.
type ConfigStep struct {
	// Path is the file's path from the root of the repository (or of the upload).
	Path string
	// Use is given the file (found false: there is none) before anything is built; it may
	// change what req builds. Its error ends the build, and must hold no value of the file.
	Use func(data []byte, found bool, req *Request) error
}

const (
	configDir        = "/tmp/sd-cfg"
	configDockerfile = "FROM scratch\nARG CONFIG_GLOB\nCOPY --from=src [\"${CONFIG_GLOB}\", \"/out/\"]\n"
)

// ValidConfigPath checks where serverdock.toml may be: a path as ValidPath takes it that ends
// in a letter or digit, which the read needs (see configGlob).
func ValidConfigPath(p string) error {
	if err := ValidPath(p, false); err != nil {
		return err
	}
	c := p[len(p)-1]
	if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
		return errors.New("the path of the config file must end in a letter or a digit")
	}
	return nil
}

// configGlob matches the path and nothing else (its last character in brackets). Given as a
// pattern, a file that is missing ends well with nothing, where a link that leads out of the
// repository still fails.
func configGlob(p string) string { return p[:len(p)-1] + "[" + p[len(p)-1:] + "]" }

var errConfigLarge = errors.New("serverdock.toml is over 64 KiB")

// cappedBuffer keeps at most n bytes and notes that more came. It never fails, so buildctl
// is not stopped in the middle of writing.
type cappedBuffer struct {
	b    bytes.Buffer // not embedded: io.Copy would use its ReadFrom and pass the limit
	n    int
	over bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := c.n - c.b.Len(); len(p) > room {
		c.b.Write(p[:max(room, 0)])
		c.over = true
	} else {
		c.b.Write(p)
	}
	return len(p), nil
}

func (c *cappedBuffer) Bytes() []byte { return c.b.Bytes() }

func (b *Builder) config(ctx context.Context, id string, req *Request, log *LogBuffer, set Settings) error {
	step := req.Config
	if err := ValidConfigPath(step.Path); err != nil {
		return &Failure{Code: CodeConfig, Msg: "the path of serverdock.toml is not valid"}
	}
	log.Line("== reading " + step.Path)
	var data []byte
	var found bool
	var err error
	if req.Source != nil {
		data, found, err = configFromSource(ctx, req.Source, step.Path)
	} else {
		data, found, err = b.configFromGit(ctx, id, *req, step.Path, log, set)
	}
	if err != nil {
		return err
	}
	if req.Source == nil && req.Commit == "" {
		// The build that follows is pinned to the commit the file was read at.
		log.Flush()
		if req.Commit = log.Commit(); ValidCommit(req.Commit) != nil {
			// Only a branch gives its commit here. A tag builds unpinned, as without this
			// step, unless there is a file that has to be from the same commit as the code.
			req.Commit = ""
			if found {
				return &Failure{Code: CodeConfig, Msg: "serverdock.toml needs a branch: the commit could not be learned, so the file and the code could not be taken from the same one. Build from a branch (a branch may only need another build), or switch the file off"}
			}
		}
	}
	if !found {
		log.Line("== there is no " + step.Path + ": the settings of the panel count")
	}
	if step.Use == nil {
		return nil
	}
	if err := step.Use(data, found, req); err != nil {
		return &Failure{Code: CodeConfig, Msg: agent.CleanText(err.Error(), 480)}
	}
	return nil
}

func configArgv(req Request, p string) []string {
	argv := []string{
		"buildctl", "--addr", buildkitSocket, "build", "--progress", "plain",
		"--frontend", "dockerfile.v0",
		"--local", "dockerfile=" + configDir,
		"--local", "context=" + configDir, // only for .dockerignore; without it the log shows an error
		"--opt", "context:src=" + req.gitAddress(""),
		"--opt", "build-arg:CONFIG_GLOB=" + configGlob(p),
		"--output", "type=tar",
	}
	if req.Token != "" {
		argv = append(argv, "--secret", "id=GIT_AUTH_HEADER."+req.Repo.authority()+",env="+authEnv)
	}
	return argv
}

func (b *Builder) configFromGit(ctx context.Context, id string, req Request, p string, log *LogBuffer, set Settings) ([]byte, bool, error) {
	write := "mkdir -p " + configDir + " && printf '%s' '" + configDockerfile + "' > " + configDir + "/Dockerfile"
	if code, err := b.exec(ctx, id, []string{"sh", "-c", write}, nil, io.Discard, log); err != nil || code != 0 {
		return nil, false, &Failure{Code: CodeConfig, Msg: "serverdock.toml could not be read: the builder did not take the step"}
	}
	out := &cappedBuffer{n: maxConfigOutput}
	code, err := b.exec(ctx, id, configArgv(req, p), req.gitEnv(), out, log)
	log.Flush()
	// A fetch that failed (a wrong token, no such branch) is not the file's fault: it is
	// said as any failed build says it.
	if err == nil && code != 0 && (code == 137 || log.Contains("failed to fetch remote") || log.Contains("fatal: ")) {
		return nil, false, b.classify(log, code, set)
	}
	if err != nil || code != 0 {
		msg := "serverdock.toml could not be read from the repository (the fetch failed, or the path leads out of the repository)"
		if tail := log.Tail(2); len(tail) > 0 {
			msg += ": " + strings.Join(tail, " / ")
		}
		return nil, false, &Failure{Code: CodeConfig, Msg: agent.CleanText(msg, 480)}
	}
	if out.over {
		return nil, false, errAsConfig(errConfigLarge)
	}
	data, found, err := configFromOutput(out.Bytes(), path.Base(p))
	if err != nil {
		return nil, false, errAsConfig(err)
	}
	return data, found, nil
}

func errAsConfig(err error) error { return &Failure{Code: CodeConfig, Msg: err.Error()} }

var errNotAFile = errors.New("serverdock.toml is not a plain file (a folder, or a link that does not lead to a file)")

// configFromOutput reads BuildKit's tar: nothing (the file is missing) or one plain file
// out/<name>. Anything else means the path is not a file.
func configFromOutput(b []byte, name string) ([]byte, bool, error) {
	tr := tar.NewReader(bytes.NewReader(b))
	var data []byte
	found := false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return data, found, nil
		}
		if err != nil {
			return nil, false, errors.New("serverdock.toml could not be read from the builder's answer")
		}
		entry := strings.TrimSuffix(path.Clean(h.Name), "/")
		if h.Typeflag == tar.TypeDir && entry == "out" {
			continue
		}
		if h.Typeflag != tar.TypeReg || entry != "out/"+name || found {
			return nil, false, errNotAFile
		}
		if h.Size > MaxConfigBytes {
			return nil, false, errConfigLarge
		}
		if data, err = io.ReadAll(tr); err != nil {
			return nil, false, errors.New("serverdock.toml could not be read from the builder's answer")
		}
		found = true
	}
}

// configFromSource finds the file in an upload's tar. A link anywhere in its path, a folder
// or anything else in its place is refused.
func configFromSource(ctx context.Context, src Source, p string) ([]byte, bool, error) {
	rc, err := src.Open(ctx)
	if err != nil {
		return nil, false, errAsConfig(errors.New("the uploaded files could not be opened; run serverdock up again"))
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	var data []byte
	found := false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return data, found, nil
		}
		if err != nil {
			return nil, false, errAsConfig(errors.New("the uploaded files could not be read"))
		}
		entry := strings.TrimPrefix(path.Clean("/"+h.Name), "/")
		switch {
		case entry == p:
			if h.Typeflag != tar.TypeReg || found {
				return nil, false, errAsConfig(errNotAFile)
			}
			if h.Size > MaxConfigBytes {
				return nil, false, errAsConfig(errConfigLarge)
			}
			if data, err = io.ReadAll(tr); err != nil {
				return nil, false, errAsConfig(errors.New("the uploaded files could not be read"))
			}
			found = true
		case strings.HasPrefix(p, entry+"/") && h.Typeflag != tar.TypeDir:
			return nil, false, errAsConfig(errors.New("the path of serverdock.toml has a link or a file where a folder should be"))
		}
	}
}

// ReadRepoFile reads one file of the repository req builds, in a run of its own, and builds
// nothing: the short read a builder does for the panel (plan 0045).
func (b *Builder) ReadRepoFile(ctx context.Context, req Request, p string, log *LogBuffer) (data []byte, found bool, err error) {
	if req.Source != nil {
		return nil, false, errors.New("build: an upload's file is not read by a builder")
	}
	if _, err := req.Argv(); err != nil {
		return nil, false, &Failure{Code: CodeBuild, Msg: "the build settings are not valid: " + agent.CleanText(err.Error(), 200)}
	}
	if err := ValidConfigPath(p); err != nil {
		return nil, false, &Failure{Code: CodeConfig, Msg: "the path of serverdock.toml is not valid"}
	}
	set, err := b.settings(ctx)
	if err != nil {
		return nil, false, err
	}
	if req.TimeoutS != 0 {
		set.TimeoutS = req.TimeoutS
	}
	bctx, cancel := context.WithTimeoutCause(ctx, time.Duration(set.TimeoutS)*time.Second, errBuildTimeout)
	defer cancel()
	if req.Preview != nil && req.Preview.Fork {
		defer b.endFork(ctx, log)
	}
	id, release, err := b.acquireCache(bctx, set, b.cacheFor(req.Preview), log, false)
	if err != nil {
		return nil, false, b.ctxFailure(bctx, err)
	}
	defer func() {
		if release(err != nil && bctx.Err() != nil) {
			err = stillRunning(err, b.name())
		}
	}()
	if err := b.precheck(bctx, id, req.Repo); err != nil {
		return nil, false, b.ctxFailure(bctx, err)
	}
	if req.Commit == "" {
		log.WatchBranch(req.Ref)
	}
	data, found, err = b.configFromGit(bctx, id, req, p, log, set)
	if err != nil {
		err = b.ctxFailure(bctx, err)
		var f *Failure
		if errors.As(err, &f) && f.Code == CodeConfig { // the reader is serverdock.toml's
			err = &Failure{Code: f.Code, Msg: strings.ReplaceAll(f.Msg, "serverdock.toml", "the file")}
		}
		return nil, false, err
	}
	return data, found, nil
}
