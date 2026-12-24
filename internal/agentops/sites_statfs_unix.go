//go:build unix

package agentops

import "syscall"

// statInodes is the free file entries of the file system holding path. counted is false for
// one that has no fixed number of them (btrfs).
func statInodes(path string) (free uint64, counted bool, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, false, err
	}
	return uint64(st.Ffree), st.Files != 0, nil //nolint:unconvert // field types differ per OS
}
