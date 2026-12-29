//go:build !linux

package hostjob

// Monotonic is 0 where there is no CLOCK_MONOTONIC to share: SSH protection is Linux only.
func Monotonic() int64 { return 0 }
