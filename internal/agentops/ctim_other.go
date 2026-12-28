//go:build !linux

package agentops

import (
	"syscall"
	"time"
)

// changeTime is not known elsewhere: ServerDock runs on Linux, other systems only build and test it.
func changeTime(*syscall.Stat_t) time.Time { return time.Time{} }
