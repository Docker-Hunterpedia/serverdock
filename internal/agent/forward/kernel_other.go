//go:build !linux

package forward

import "net"

// The product runs on Linux. Elsewhere nothing is known of a socket's queue: a finished
// connection is closed at once.

func queued(*net.TCPConn) int { return 0 }

func acknowledged(*net.TCPConn) (uint64, bool) { return 0, false }

func openWindow(*net.TCPConn, int) {}

func totalMemory() uint64 { return 0 }

func unread(*net.TCPConn) int { return 0 }
