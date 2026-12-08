//go:build releasetestkeys

package release

import (
	"fmt"
	"io"
	"os"
	"syscall"
)

// requiredOwnerUID is the owner a test-build control file must have: root. A var, so the tests of this file (which
// run as an ordinary user) can name their own uid.
var requiredOwnerUID uint32 = 0

// ReadRootOwnedFile reads a control file of the test build (the kill-after file and the test-keys file of the
// install end-to-end job). It opens the path without following a symbolic link, then judges the open descriptor,
// not the path: it must be a regular file, owned by root, not writable by group or others, and at most max bytes.
// Judging the descriptor leaves no gap between the check and the read. The file is never created. A release build
// has no such function (TestReleaseBuildEmbedsOnlyProductionKeyIDs).
func ReadRootOwnedFile(path string, max int64) ([]byte, error) {
	// O_NONBLOCK: a FIFO in its place must not hold the caller; it is refused below as not a regular file.
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	switch {
	case !fi.Mode().IsRegular():
		return nil, fmt.Errorf("%s is not a regular file", path)
	case !ok || st.Uid != requiredOwnerUID:
		return nil, fmt.Errorf("%s is not owned by root", path)
	case fi.Mode().Perm()&0o022 != 0:
		return nil, fmt.Errorf("%s can be written by group or others", path)
	case fi.Size() > max:
		return nil, fmt.Errorf("%s is larger than %d bytes", path, max)
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, max)
	}
	return b, nil
}
