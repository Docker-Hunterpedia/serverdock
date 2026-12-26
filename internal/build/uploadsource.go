package build

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"strings"
)

// TarFile is the Source of an upload: the plain tar that was written when it arrived.
type TarFile string

// Open opens the file afresh: a build reads it more than once.
func (f TarFile) Open(context.Context) (io.ReadCloser, error) { return os.Open(string(f)) }

// refuseLinks refuses an upload with a link in any part of one of the paths the build is
// run with (plan 0044): a link stays inside the folder, but what is built must be what the
// settings name. The tar was written by ServerDock, so nothing lies below a link in it.
func refuseLinks(ctx context.Context, src Source, paths ...string) error {
	rc, err := src.Open(ctx)
	if err != nil {
		return errors.New("the uploaded files could not be opened; run serverdock up again")
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return errors.New("the uploaded files could not be read")
		}
		if h.Typeflag != tar.TypeSymlink {
			continue
		}
		name := path.Clean(h.Name)
		for _, p := range paths {
			if p = path.Clean(p); p == name || strings.HasPrefix(p, name+"/") {
				return errors.New("the context folder and the Dockerfile must not be, or lie behind, a link")
			}
		}
	}
}
