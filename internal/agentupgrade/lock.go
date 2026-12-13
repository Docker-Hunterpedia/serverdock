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
func (l Layout) lock() (func(), error) {
	f, err := openLock(l.Data + "/" + LockFile)
	if err != nil {
		return nil, err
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
