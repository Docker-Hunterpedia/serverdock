package netdata

import "syscall"

// freeSpace is what a process without root may still write on the disk of dir.
func freeSpace(dir string) (uint64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, false
	}
	// The counts are in fragments, as internal/deploy reads them.
	unit := uint64(st.Frsize) //nolint:unconvert,gosec // the type differs per arch
	if unit == 0 {
		unit = uint64(st.Bsize) //nolint:unconvert,gosec // an old kernel without f_frsize
	}
	return st.Bavail * unit, unit > 0
}
