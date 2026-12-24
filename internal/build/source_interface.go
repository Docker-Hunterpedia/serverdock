package build

import (
	"context"
	"io"
)

// Source is where a build's files come from when BuildKit does not fetch them itself (plan
// 0044, C: an upload). A Request without one is built from its Git repository.
type Source interface {
	// Open returns the build context as a plain tar, never a compressed one. The builder
	// unpacks it as its own user and closes it.
	Open(ctx context.Context) (io.ReadCloser, error)
}
