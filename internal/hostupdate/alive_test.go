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
