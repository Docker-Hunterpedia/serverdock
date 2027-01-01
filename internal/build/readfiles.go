package build

// Lock files are read for the dependency check (plan 0061, D3) by the same kind of run as
// serverdock.toml: a constant Dockerfile, one COPY for each fixed name, and nothing built.
// The app's folder lands in out/app and the root of the repository in out/root, so that two
// files of one name never replace each other. The files are written to disk as they come
// and are never parsed here: whoever can push writes them.

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// The limits of the read.
const (
	MaxLockBytes  = 8 << 20
	MaxLockTotal  = 16 << 20
	lockReadLimit = 2 * time.Minute
	filesDir      = "/tmp/sd-files"
)

// RepoFile is one file that was found.
type RepoFile struct {
	Name string
	Root bool // from the root of the repository, not the app's folder
	// Path is where it was written. "" with Why: it was there and was not taken.
	Path string
	Why  string
}

// Why a file was not taken.
const (
	FileTooLarge = "too large"
	FileNotPlain = "not a plain file"
)

// ErrNoCommit: without the commit that runs, the newest code of the branch would be read.
var ErrNoCommit = errors.New("the commit that runs is not known")

type fileSpec struct {
	arg, glob, target string
}

// fileSpecs are the COPY lines: the names in the app's folder and, apart, in the root.
func fileSpecs(appDir string, names []string) []fileSpec {
	var out []fileSpec
	for i, n := range names {
		if appDir != "" && appDir != "." {
			out = append(out, fileSpec{fmt.Sprintf("APP%d", i), configGlob(path.Join(appDir, n)), "/out/app/"})
		}
		out = append(out, fileSpec{fmt.Sprintf("ROOT%d", i), configGlob(n), "/out/root/"})
	}
	return out
}

func filesDockerfile(specs []fileSpec) string {
	var b strings.Builder
	b.WriteString("FROM scratch\n")
	for _, s := range specs {
		fmt.Fprintf(&b, "ARG %s\nCOPY --from=src [\"${%s}\", \"%s\"]\n", s.arg, s.arg, s.target)
	}
	return b.String()
}

// ReadRepoFiles reads the named files of the app's folder and of the root at req.Commit into
// dir, and builds nothing.
func (b *Builder) ReadRepoFiles(ctx context.Context, req Request, appDir string, names []string, dir string, log *LogBuffer) (files []RepoFile, err error) {
	if req.Source != nil {
		return nil, errors.New("build: an upload's files are not read by a builder")
	}
	if req.Commit == "" || ValidCommit(req.Commit) != nil {
		return nil, ErrNoCommit
	}
	if _, err := req.Argv(); err != nil {
		return nil, &Failure{Code: CodeBuild, Msg: "the build settings are not valid: " + agent.CleanText(err.Error(), 200)}
	}
	appDir = strings.Trim(appDir, "/")
	for _, n := range names {
		for _, p := range []string{n, path.Join(appDir, n)} {
			if err := ValidConfigPath(p); err != nil {
				return nil, &Failure{Code: CodeConfig, Msg: "the app's folder is not valid"}
			}
		}
	}
	set, err := b.settings(ctx)
	if err != nil {
		return nil, err
	}
	bctx, cancel := context.WithTimeoutCause(ctx, lockReadLimit, errBuildTimeout)
	defer cancel()
	id, release, err := b.acquireCache(bctx, set, b.cacheFor(req.Preview), log, false)
	if err != nil {
		return nil, b.ctxFailure(bctx, err)
	}
	defer func() {
		if release(err != nil && bctx.Err() != nil) {
			err = stillRunning(err, b.name())
		}
	}()
	if err := b.precheck(bctx, id, req.Repo); err != nil {
		return nil, b.ctxFailure(bctx, err)
	}
	return b.filesFromGit(bctx, id, req, appDir, names, dir, log)
}

// filesFromGit is the run itself, on a builder that is running.
func (b *Builder) filesFromGit(bctx context.Context, id string, req Request, appDir string, names []string, dir string, log *LogBuffer) ([]RepoFile, error) {
	specs := fileSpecs(appDir, names)
	failed := &Failure{Code: CodeConfig, Msg: "the repository could not be read"}
	write := "mkdir -p " + filesDir + " && printf '%s' '" + filesDockerfile(specs) + "' > " + filesDir + "/Dockerfile"
	if code, err := b.exec(bctx, id, []string{"sh", "-c", write}, nil, io.Discard, log); err != nil || code != 0 {
		return nil, failed
	}
	argv := []string{"buildctl", "--addr", buildkitSocket, "build", "--progress", "plain", "--frontend", "dockerfile.v0",
		"--local", "dockerfile=" + filesDir, "--local", "context=" + filesDir,
		"--opt", "context:src=" + req.gitAddress(""), "--output", "type=tar"}
	for _, s := range specs {
		argv = append(argv, "--opt", "build-arg:"+s.arg+"="+s.glob)
	}
	if req.Token != "" {
		argv = append(argv, "--secret", "id=GIT_AUTH_HEADER."+req.Repo.authority()+",env="+authEnv)
	}
	pr, pw := io.Pipe()
	type got struct {
		files []RepoFile
		err   error
	}
	done := make(chan got, 1)
	go func() {
		f, err := filesFromOutput(pr, names, dir)
		_, _ = io.Copy(io.Discard, pr) // buildctl is not stopped in the middle of writing
		done <- got{f, err}
	}()
	code, xerr := b.exec(bctx, id, argv, req.gitEnv(), pw, log)
	_ = pw.Close()
	out := <-done
	log.Flush()
	if xerr != nil || code != 0 {
		if bctx.Err() != nil {
			return nil, b.ctxFailure(bctx, errors.New("the read did not end"))
		}
		return nil, failed
	}
	if out.err != nil {
		return nil, failed
	}
	return out.files, nil
}

// filesFromOutput reads BuildKit's tar and accepts exactly out/app/<name> and
// out/root/<name> of the names asked for. A file that is too large, or not a plain file, is
// reported and not written.
func filesFromOutput(r io.Reader, names []string, dir string) ([]RepoFile, error) {
	want := map[string]RepoFile{}
	for _, n := range names {
		want["out/app/"+n] = RepoFile{Name: n}
		want["out/root/"+n] = RepoFile{Name: n, Root: true}
	}
	tr := tar.NewReader(io.LimitReader(r, MaxLockTotal+1<<20))
	var out []RepoFile
	total := int64(0)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, errors.New("the builder's answer could not be read")
		}
		entry := strings.TrimSuffix(path.Clean(h.Name), "/")
		if h.Typeflag == tar.TypeDir && (entry == "out" || entry == "out/app" || entry == "out/root") {
			continue
		}
		f, ok := want[entry]
		if !ok {
			// A folder of one of the names, and what is in it.
			parts := strings.SplitN(entry, "/", 4)
			if len(parts) >= 3 {
				if _, named := want[strings.Join(parts[:3], "/")]; named {
					continue
				}
			}
			return nil, errors.New("the builder's answer holds something that was not asked for")
		}
		delete(want, entry)
		switch {
		case h.Typeflag != tar.TypeReg:
			f.Why = FileNotPlain
		case h.Size > MaxLockBytes || total+h.Size > MaxLockTotal:
			f.Why = FileTooLarge
		default:
			total += h.Size
			w, err := os.CreateTemp(dir, "lock-*")
			if err != nil {
				return nil, err
			}
			_, err = io.Copy(w, tr)
			if cerr := w.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				_ = os.Remove(w.Name())
				return nil, err
			}
			f.Path = filepath.Clean(w.Name())
		}
		out = append(out, f)
	}
}
