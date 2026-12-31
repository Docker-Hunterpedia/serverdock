// Package hostchange has the few things that every change of the way into the server needs,
// while it waits to be kept: a lock, a timer that takes it back also when ServerDock is
// dead, and state files that are whole or not there. Plain functions; what waits, what is
// taken back and what "open" means stay with each change.
package hostchange

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// Run runs a program with fixed arguments, without a shell.
type Run func(ctx context.Context, argv ...string) ([]byte, error)

// Lock takes the flock at path, 0600 and root's, so that the service cannot open it and
// hold a timer up. It is created when it is missing. A zero wait does not wait.
func Lock(ctx context.Context, path string, wait time.Duration) (release func(), err error) {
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

// ArmTimer starts command after seconds, by a transient timer of systemd's named unit. A
// timer of that name is replaced.
func ArmTimer(ctx context.Context, run Run, unit string, seconds int, command ...string) ([]byte, error) {
	for _, verb := range []string{"stop", "reset-failed"} {
		_, _ = run(ctx, "systemctl", verb, unit+".timer", unit+".service")
	}
	// Without AccuracySec systemd may make 60 s into 84 s (research 10).
	argv := []string{"systemd-run", "--collect", "--quiet", "--unit=" + unit,
		"--on-active=" + strconv.Itoa(seconds) + "s", "--timer-property=AccuracySec=100ms"}
	return run(ctx, append(argv, command...)...)
}

// StopTimer stops the timer of unit. Only call it once nothing waits any more.
func StopTimer(ctx context.Context, run Run, unit string) {
	// A unit that is not there is not an error worth saying.
	_, _ = run(ctx, "systemctl", "stop", unit+".timer")
}

// WriteFile replaces path atomically: a temporary file, synced, renamed, without following
// a link.
func WriteFile(path string, b []byte, uid, gid int, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp := filepath.Join(dir, fmt.Sprintf(".%s.%d.tmp", filepath.Base(path), os.Getpid()))
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	err = f.Chown(uid, gid)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return SyncDir(dir)
}

// SyncDir makes a rename or a removal in path last.
func SyncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
