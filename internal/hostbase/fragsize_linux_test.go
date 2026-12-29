package hostbase

import (
	"syscall"
	"testing"
)

// Plan 0019 R7d: statfs counts blocks in f_frsize, so system.host (DiskSize) and the disk
// use breakdown agree on a file system where it differs from f_bsize.
func TestFragmentSizeIsFrsizeNotBsize(t *testing.T) {
	s := &syscall.Statfs_t{Bsize: 1024, Frsize: 4096}
	if got := fragmentSize(s); got != 4096 {
		t.Fatalf("fragment size %d, want 4096 (f_frsize)", got)
	}
	s = &syscall.Statfs_t{Bsize: 1024}
	if got := fragmentSize(s); got != 1024 {
		t.Fatalf("with no f_frsize: %d, want f_bsize", got)
	}
}
