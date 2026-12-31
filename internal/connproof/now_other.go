//go:build !linux

package connproof

// Now is 0 where there is no CLOCK_MONOTONIC to share: the firewall is Linux only.
func Now() int64 { return 0 }
