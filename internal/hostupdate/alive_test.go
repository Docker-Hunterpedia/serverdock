//go:build linux

package hostupdate

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// B4: the probe sees a held OFD lock, a dropped one and a missing file.
func TestRunnerAliveProbe(t *testing.T) {
	p := filepath.Join(t.TempDir(), "run.alive")
	probe := RunnerAlive(p)
	if probe() {
		t.Error("no file: a runner cannot be alive")
	}
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if probe() {
		t.Error("an unlocked file: not alive")
	}
	lk := unix.Flock_t{Type: unix.F_WRLCK}
	if err := unix.FcntlFlock(f.Fd(), unix.F_OFD_SETLK, &lk); err != nil {
		t.Skip("OFD locks are not available:", err)
	}
	if !probe() {
		t.Error("a held lock: alive")
	}
	f.Close()
	if probe() {
		t.Error("a dropped lock: not alive")
	}
}

// A read lock from another descriptor never makes a live run read as dead, and it cannot
// share the file with the runner's write lock.
func TestRunnerAliveProbeSeesReadLocks(t *testing.T) {
	p := filepath.Join(t.TempDir(), "run.alive")
	probe := RunnerAlive(p)
	runner, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	wr := unix.Flock_t{Type: unix.F_WRLCK}
	if err := unix.FcntlFlock(runner.Fd(), unix.F_OFD_SETLK, &wr); err != nil {
		t.Skip("OFD locks are not available:", err)
	}
	stranger, _ := os.Open(p)
	defer stranger.Close()
	rd := unix.Flock_t{Type: unix.F_RDLCK}
	if err := unix.FcntlFlock(stranger.Fd(), unix.F_OFD_SETLK, &rd); err == nil {
		t.Error("a read lock was granted beside the runner's write lock")
	}
	if !probe() {
		t.Error("a live run read as dead")
	}
	// Only a read lock held (no runner): any lock reads as alive.
	runner.Close()
	if err := unix.FcntlFlock(stranger.Fd(), unix.F_OFD_SETLK, &rd); err != nil {
		t.Fatal(err)
	}
	if !probe() {
		t.Error("a read lock was taken for no lock")
	}
}
