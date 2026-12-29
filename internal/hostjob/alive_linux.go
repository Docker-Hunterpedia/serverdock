package hostjob

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// Alive says whether a helper holds the lock at path (hostbase.HostJobAlivePath). It only asks
// and never takes a lock. No file: no helper has run since the start of the server. What
// cannot be told counts as alive, so that a live job is never called dead.
func Alive(path string) bool {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	defer f.Close()
	lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0}
	if err := unix.FcntlFlock(f.Fd(), unix.F_OFD_GETLK, &lk); err != nil {
		return true
	}
	return lk.Type != unix.F_UNLCK
}
