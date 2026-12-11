//go:build !linux

package deploy

import "syscall"

// statfsInfo is statfs(2) on a development machine (no f_frsize here: f_bsize).
func statfsInfo(path string) (FsInfo, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return FsInfo{}, err
	}
	return FsInfo{Frsize: uint64(s.Bsize), Blocks: uint64(s.Blocks), Bfree: uint64(s.Bfree), Bavail: uint64(s.Bavail), //nolint:unconvert,gosec // field types differ per OS
		Fsid: [2]int32{s.Fsid.Val[0], s.Fsid.Val[1]}}, nil
}
