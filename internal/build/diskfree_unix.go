//go:build unix

package build

import "syscall"

// diskFree returns the space available to unprivileged writers on the file system holding
// path, and that file system's size.
func diskFree(path string) (free, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), uint64(st.Blocks) * uint64(st.Bsize), nil //nolint:unconvert // field types differ per OS
}
