package forward

import (
	"net"

	"golang.org/x/sys/unix"
)

// onFD runs f on c's file descriptor, if c is still open.
func onFD(c *net.TCPConn, f func(fd int)) {
	if raw, err := c.SyscallConn(); err == nil {
		_ = raw.Control(func(fd uintptr) { f(int(fd)) })
	}
}

// totalMemory is the server's memory in bytes, 0 when unknown.
func totalMemory() uint64 {
	var i unix.Sysinfo_t
	if unix.Sysinfo(&i) != nil {
		return 0
	}
	return uint64(i.Totalram) * uint64(i.Unit) //nolint:unconvert // 32 bits on some
}

// queued is what the kernel has not yet had acknowledged on c (SIOCOUTQ), 0 when unknown
// and for a socket that was reset: it still reports the bytes it will never send.
func queued(c *net.TCPConn) (n int) {
	onFD(c, func(fd int) {
		info, err := unix.GetsockoptTCPInfo(fd, unix.IPPROTO_TCP, unix.TCP_INFO)
		if err == nil && info.State == unix.BPF_TCP_CLOSE {
			return
		}
		if q, err := unix.IoctlGetInt(fd, unix.SIOCOUTQ); err == nil {
			n = q
		}
	})
	return n
}

// unread is what c has received and the forwarder not yet read (SIOCINQ).
func unread(c *net.TCPConn) (n int) {
	onFD(c, func(fd int) {
		if q, err := unix.IoctlGetInt(fd, unix.SIOCINQ); err == nil {
			n = q
		}
	})
	return n
}

// acknowledged is how many bytes c's peer has acknowledged.
func acknowledged(c *net.TCPConn) (n uint64, known bool) {
	onFD(c, func(fd int) {
		if info, err := unix.GetsockoptTCPInfo(fd, unix.IPPROTO_TCP, unix.TCP_INFO); err == nil {
			n, known = info.Bytes_acked, true
		}
	})
	return n, known
}

// openWindow lets c advertise a window up to n again: shrinking the receive buffer lowered
// the limit, and raising the buffer alone does not.
func openWindow(c *net.TCPConn, n int) {
	onFD(c, func(fd int) { _ = unix.SetsockoptInt(fd, unix.IPPROTO_TCP, unix.TCP_WINDOW_CLAMP, n) })
}
