//go:build unix

package build

import "syscall"

// freeInodes is the number of files path's file system can still take; false where it does not
// count them (btrfs) or cannot be read.
func freeInodes(path string) (uint64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil || st.Files == 0 {
		return 0, false
	}
	return uint64(st.Ffree), true //nolint:unconvert // field types differ per OS
}
