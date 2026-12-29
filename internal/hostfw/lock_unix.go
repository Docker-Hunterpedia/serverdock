package hostfw

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// lockWait is how long an operation waits for the firewall lock: a unit or a Keep holds it
// for a moment only.
const lockWait = 30 * time.Second

// lockFile takes the flock at path, 0600 and root's, so that the service cannot open it and
// hold the timer up. It is created when it is missing.
func lockFile(ctx context.Context, path string, wait time.Duration) (release func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	// A file that was made with another mode (flock(1) makes 0644) is closed again.
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) || ctx.Err() != nil {
			_ = f.Close()
			return nil, err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (h *Host) lock(ctx context.Context) (func(), error) {
	return lockFile(ctx, h.Sys.P(LockPath), lockWait)
}

// LockRead lets one root read run at a time: a second gets an error at once.
func (h *Host) LockRead(ctx context.Context) (func(), error) {
	return lockFile(ctx, h.Sys.P("/run/serverdock-firewall-read.lock"), 0)
}
