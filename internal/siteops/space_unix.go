//go:build unix

package siteops

import "syscall"

// statSpace is Deps.Space from the system. A file system with no fixed number of file entries
// (btrfs) reports none, so they are not counted there.
func statSpace(path string) (bytes, inodes uint64, counted bool, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, false, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), uint64(st.Ffree), st.Files != 0, nil //nolint:unconvert // field types differ per OS
}
