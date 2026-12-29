//go:build !linux

package hostbase

import "syscall"

// ctimeNS on a development machine (macOS names the field Ctimespec).
func ctimeNS(s *syscall.Stat_t) int64 { return int64(s.Ctimespec.Sec)*1e9 + int64(s.Ctimespec.Nsec) } //nolint:unconvert // field types differ per OS
