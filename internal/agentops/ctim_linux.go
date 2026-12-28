package agentops

import (
	"syscall"
	"time"
)

func changeTime(sys *syscall.Stat_t) time.Time {
	return time.Unix(int64(sys.Ctim.Sec), int64(sys.Ctim.Nsec)) //nolint:unconvert // field types differ per architecture
}
