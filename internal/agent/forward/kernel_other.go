//go:build !linux

package forward

import "net"

// The product runs on Linux. Elsewhere nothing is known of a socket's queue: a finished
// connection is closed at once, and a blocked write counts as stalled.

func queued(*net.TCPConn) int { return 0 }

func acknowledged(*net.TCPConn) (uint64, bool) { return 0, false }
