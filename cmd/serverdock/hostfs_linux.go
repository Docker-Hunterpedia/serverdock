//go:build linux

package main

import "golang.org/x/sys/unix"

// statfs says the type of the file system at path and the bytes free for anyone.
func statfs(path string) (int64, uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return int64(st.Type), st.Bavail * uint64(st.Bsize), nil //nolint:unconvert // field types differ per arch
}
