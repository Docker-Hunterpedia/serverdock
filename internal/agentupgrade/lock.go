package agentupgrade

import (
	"errors"
	"os"
	"syscall"
)

// LockFile is DATA/upgrade.lock: held (flock) for the whole of an upgrade, so the op and a manual
// `upgrade` never run together, even in two processes.
const LockFile = "upgrade.lock"

// lock takes the upgrade lock without waiting. The returned func releases it.
func (l Layout) lock() (func(), error) { return l.lockWith(nil) }

// lockWith is lock with a step run on the open lock file before it is locked (the installer gives
// the file to the agent user there). A step error refuses the lock.
func (l Layout) lockWith(prep func(*os.File) error) (func(), error) {
	f, err := openLock(l.Data + "/" + LockFile)
	if err != nil {
		return nil, err
	}
	if prep != nil {
		if err := prep(f); err != nil {
			f.Close()
			return nil, err
		}
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, refuse("an upgrade is already running")
		}
		return nil, err
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

func openLock(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
}

// LockAs is Lock for the installer, which runs as root: the lock file it creates must belong to the
// agent user, or the agent (no privileges) could never open it. fchown is called on the open file,
// never on its path (the data directory is writable by the agent), and only after the file is
// shown to be a regular file with no other link.
func (l Layout) LockAs(fchown func(*os.File) error) (func(), error) {
	return l.lockWith(func(f *os.File) error {
		st, err := f.Stat()
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return errors.New(LockFile + " is not a regular file")
		}
		sys, ok := st.Sys().(*syscall.Stat_t)
		if !ok {
			return errors.New(LockFile + ": the link count could not be read")
		}
		if sys.Nlink != 1 {
			return errors.New(LockFile + " has more than one link")
		}
		return fchown(f)
	})
}
