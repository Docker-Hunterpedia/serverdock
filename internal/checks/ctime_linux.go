//go:build linux

package checks

import "syscall"

// ctimeNS is the inode change time in nanoseconds.
func ctimeNS(s *syscall.Stat_t) int64 { return int64(s.Ctim.Sec)*1e9 + int64(s.Ctim.Nsec) } //nolint:unconvert // field types differ per OS
