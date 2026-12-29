package hostbase

import "syscall"

// fragmentSize is the unit statfs counts blocks in: f_frsize (f_bsize on a kernel that
// reports none).
func fragmentSize(s *syscall.Statfs_t) uint64 {
	if s.Frsize > 0 {
		return uint64(s.Frsize) //nolint:unconvert,gosec // field types differ per OS
	}
	return uint64(s.Bsize) //nolint:unconvert,gosec // field types differ per OS
}
