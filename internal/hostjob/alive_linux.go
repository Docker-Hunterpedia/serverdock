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

// HoldAlive takes an OFD write lock on path for the whole run of a helper and returns the
// function that drops it. The file is uid:gid 0640 (set on the descriptor every time, also
// when it already exists), so only root and that group can open it; they only ask and never
// take a lock. Without the lock nobody could tell a live run from a dead one, so a failure is
// an error and the run must not start.
func HoldAlive(path string, uid, gid int) (func(), error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW, 0o640)
	if err != nil {
		return nil, err
	}
	lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0}
	err = f.Chown(uid, gid)
	if err == nil {
		err = f.Chmod(0o640)
	}
	if err == nil {
		err = unix.FcntlFlock(f.Fd(), unix.F_OFD_SETLK, &lk)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}
