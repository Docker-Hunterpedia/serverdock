package build

import (
	"context"
	"errors"
	"io"
)

// Source is where a build's files come from when BuildKit does not fetch them itself (plan
// 0044, C: an upload). A Request without one is built from its Git repository.
type Source interface {
	// Open returns the build context as a plain tar, never a compressed one. The builder
	// unpacks it as its own user and closes it.
	Open(ctx context.Context) (io.ReadCloser, error)
}

// checkUpload refuses an upload request that also names a repository.
func (r Request) checkUpload() error {
	if r.Repo.URL != "" || r.Ref != "" || r.Commit != "" || r.Username != "" || r.Token != "" {
		return errors.New("build: an upload has no repository, branch, commit or credential")
	}
	return nil
}
