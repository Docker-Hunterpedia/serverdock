//go:build !linux

package hostbase

import "syscall"

// fragmentSize on a development machine, which has no f_frsize: f_bsize.
func fragmentSize(s *syscall.Statfs_t) uint64 { return uint64(s.Bsize) } //nolint:unconvert,gosec // field types differ per OS
