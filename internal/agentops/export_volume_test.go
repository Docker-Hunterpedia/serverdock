package agentops

import (
	"testing"
	"time"
)

// SetAliveEvery and SetReadStall shorten the volume ops' waits for a test.
func SetAliveEvery(t *testing.T, d time.Duration) {
	old := aliveEvery
	aliveEvery = d
	t.Cleanup(func() { aliveEvery = old })
}

func SetReadStall(t *testing.T, d time.Duration) {
	old := readStall
	readStall = d
	t.Cleanup(func() { readStall = old })
}

// SetDiskProbes puts figures in place of the disk's, looked at every few milliseconds.
func SetDiskProbes(d *Deps, free, inodes func() uint64) {
	d.freeBytes = func(string) (uint64, error) { return free(), nil }
	d.freeInodes = func(string) (uint64, bool) { return inodes(), true }
	d.diskEvery = time.Millisecond
}
