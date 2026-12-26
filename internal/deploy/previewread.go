package deploy

// Reading one file of a pull request's commit, for a preview from a Compose file (plan 0045,
// B8). It builds nothing, runs where the preview's builds run, and fetches by the rules of a
// preview's build.

import (
	"context"
	"errors"
	"runtime"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// PreviewRead names the file to read. The caller has checked that it may be fetched: for a
// fork, that the commit is approved.
type PreviewRead struct {
	Repo, Ref, Commit, Path string
	Server                  string // the preview's, "" the panel's
	Base                    int64  // the base project's id: its previews share a build cache
	Fork                    bool
	Installation            int64 // of the GitHub App, 0 with any other provider
	GitHubRepo              string
	Credential              int64 // a stored git token, 0 none
}

type repoReader interface {
	ReadRepoFile(ctx context.Context, req build.Request, path string, log *build.LogBuffer) ([]byte, bool, error)
}

// previewReadRequest is what the read fetches with. A fork gets no credential, whatever in
// names.
func (e *BuildEngine) previewReadRequest(ctx context.Context, in PreviewRead) (req build.Request, err error) {
	repo, err := build.ParseRepoURL(in.Repo)
	if err != nil {
		return req, errors.New("the repository's address is not valid")
	}
	// Ref is a branch name to the builder; the preview's ref says what is fetched.
	req = build.Request{Repo: repo, Ref: "pull-request", Commit: in.Commit, Dockerfile: "Dockerfile", Tag: build.ImageTag(1, 1),
		Preview: &build.Preview{Project: in.Base, Fork: in.Fork, Ref: in.Ref}}
	switch {
	case in.Fork:
	case in.Installation != 0:
		if e.GitHub == nil {
			return req, errors.New("the GitHub App is not available on this server")
		}
		tok, err := e.GitHub.Token(ctx, in.Installation, in.GitHubRepo)
		if err != nil {
			return req, errors.New("a GitHub installation token could not be obtained (is the app still installed on the repository?)")
		}
		req.Username, req.Token = "x-access-token", tok
	case in.Credential != 0:
		if req.Username, req.Token, err = e.gitToken(ctx, in.Credential); err != nil {
			return req, errors.New("the git token could not be read")
		}
	}
	return req, nil
}

// ReadPreviewFile reads the file; found false when the commit has none. A fork's read gets
// no credential, whatever in names.
func (e *BuildEngine) ReadPreviewFile(ctx context.Context, in PreviewRead) (data []byte, found bool, err error) {
	req, err := e.previewReadRequest(ctx, in)
	if err != nil {
		return nil, false, err
	}
	target, arch := LocalServer(), runtime.GOARCH
	if in.Server != "" {
		target = RemoteServer(in.Server)
		if arch, err = e.checkTarget(ctx, target); err != nil {
			return nil, false, err
		}
	}
	builder, err := e.place(ctx, target, arch, false, req.Preview)
	if err != nil {
		return nil, false, err
	}
	var reader repoReader
	if builder.Local {
		reader, _ = e.Builder.(repoReader)
	} else {
		if e.Servers == nil {
			return nil, false, errors.New("builder servers are not wired on this server")
		}
		lease, err := e.Servers.For(ctx, builder, agent.CapBuild)
		if err != nil {
			return nil, false, errors.New("the builder server " + builder.Name + " cannot be used")
		}
		defer lease.Release()
		reader = lease.Ops
	}
	if reader == nil {
		return nil, false, errors.New("this builder cannot read a file")
	}
	log := build.NewLogBuffer(req.Secrets())
	return reader.ReadRepoFile(ctx, req, in.Path, log)
}
