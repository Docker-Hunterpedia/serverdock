//go:build linux

package hostupdate

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// RunnerAlive answers whether a root runner is alive, from the OFD write lock it holds on
// path for its whole run. It only asks (F_OFD_GETLK) and never takes a lock. No file means no
// runner has run since the boot: not alive. Anything it cannot tell counts as alive, so the
// panel never calls a live run dead.
func RunnerAlive(path string) func() bool {
	return func() bool {
		f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW, 0)
		if err != nil {
			return !errors.Is(err, os.ErrNotExist)
		}
		defer f.Close()
		// A write-lock probe reports any lock, read locks included, so nothing but the runner's own lock
		// is ever mistaken for "not alive" the other way round: a held lock of any kind reads as alive.
		lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0}
		if err := unix.FcntlFlock(f.Fd(), unix.F_OFD_GETLK, &lk); err != nil {
			return true
		}
		return lk.Type != unix.F_UNLCK
	}
}
