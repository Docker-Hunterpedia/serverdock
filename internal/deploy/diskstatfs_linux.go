//go:build linux

package deploy

import "syscall"

// statfsInfo is statfs(2). The block counts are in units of f_frsize (the fragment
// size), not f_bsize: a file system whose two differ would be misread with f_bsize.
func statfsInfo(path string) (FsInfo, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return FsInfo{}, err
	}
	fr := uint64(s.Frsize) //nolint:unconvert,gosec // field types differ per OS
	if fr == 0 {
		fr = uint64(s.Bsize) //nolint:unconvert,gosec // an old kernel without f_frsize
	}
	return FsInfo{Frsize: fr, Blocks: uint64(s.Blocks), Bfree: uint64(s.Bfree), Bavail: uint64(s.Bavail), //nolint:unconvert,gosec // field types differ per OS
		Fsid: [2]int32{s.Fsid.X__val[0], s.Fsid.X__val[1]}}, nil
}
