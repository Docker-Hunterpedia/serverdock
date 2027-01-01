package deploy

// Reading the lock files of the commit an app runs, for the dependency check (plan 0061,
// D3). It builds nothing and runs where the app is built.

import (
	"context"
	"database/sql"
	"errors"
	"runtime"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/lockfile"
)

// ErrBuiltElsewhere: the app is built on another server, which this release does not read.
var ErrBuiltElsewhere = errors.New("this app is built on another server")

type repoFilesReader interface {
	ReadRepoFiles(ctx context.Context, req build.Request, appDir string, names []string, dir string, log *build.LogBuffer) ([]build.RepoFile, error)
}

// ReadLockFiles writes the lock files of folder, and of the root, of the service's
// repository at commit into dir.
func (e *BuildEngine) ReadLockFiles(ctx context.Context, service int64, commit, folder, dir string) ([]lockfile.File, error) {
	var g gitRow
	var ok bool
	var server string
	if err := e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var err error
		if g, ok, err = loadGit(ctx, tx, service); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT COALESCE(p.server_name, '') FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, service).Scan(&server)
	}); err != nil {
		return nil, errors.New("the app's repository could not be looked up")
	}
	if !ok {
		return nil, errors.New("the app no longer builds from git")
	}
	target, arch := LocalServer(), runtime.GOARCH
	if server != "" {
		target = RemoteServer(server)
		var err error
		if arch, err = e.checkTarget(ctx, target); err != nil {
			return nil, errors.New("the app's server could not be asked where the app is built")
		}
	}
	builder, err := e.place(ctx, target, arch, false, nil)
	if err != nil {
		return nil, err
	}
	reader, can := e.Builder.(repoFilesReader)
	if !builder.Local || !can {
		return nil, ErrBuiltElsewhere
	}
	repo, err := build.ParseRepoURL(g.repoURL)
	if err != nil {
		return nil, errors.New("the repository's address is not valid")
	}
	req := build.Request{Repo: repo, Ref: g.branch, Commit: commit, Dockerfile: "Dockerfile", Tag: build.ImageTag(service, 1)}
	switch {
	case g.kind == "github":
		if e.GitHub == nil {
			return nil, errors.New("the GitHub App is not available on this server")
		}
		tok, err := e.GitHub.Token(ctx, g.installation.Int64, g.githubRepo.String)
		if err != nil {
			return nil, errors.New("a GitHub installation token could not be obtained")
		}
		req.Username, req.Token = "x-access-token", tok
	case g.credentialID.Valid:
		if req.Username, req.Token, err = e.gitToken(ctx, g.credentialID.Int64); err != nil {
			return nil, errors.New("the git token could not be read")
		}
	}
	got, err := reader.ReadRepoFiles(ctx, req, folder, lockfile.Names, dir, build.NewLogBuffer(req.Secrets()))
	if err != nil {
		return nil, err
	}
	out := make([]lockfile.File, len(got))
	for i, f := range got {
		out[i] = lockfile.File{Name: f.Name, Root: f.Root, Path: f.Path, Why: f.Why}
	}
	return out, nil
}
