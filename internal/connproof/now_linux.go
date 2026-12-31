//go:build linux

package connproof

import "golang.org/x/sys/unix"

// Now is CLOCK_MONOTONIC in nanoseconds, 0 when it cannot be read.
func Now() int64 {
	var ts unix.Timespec
	if unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts) != nil {
		return 0
	}
	return ts.Nano()
}
