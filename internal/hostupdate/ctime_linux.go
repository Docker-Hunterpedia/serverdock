//go:build linux

package hostupdate

import (
	"os"
	"syscall"
	"time"
)

// fileCTime is the change time of an open file (what root reads with fstatat before it unlinks the request).
func fileCTime(f *os.File) time.Time {
	st, err := f.Stat()
	if err != nil {
		return time.Time{}
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		return time.Unix(int64(sys.Ctim.Sec), int64(sys.Ctim.Nsec)) //nolint:unconvert // field types differ per arch
	}
	return time.Time{}
}
