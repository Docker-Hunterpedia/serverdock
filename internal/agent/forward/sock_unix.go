//go:build linux || darwin

package forward

import "syscall"

// buffers sets both socket buffers before the socket listens or connects.
func buffers(size int) func(string, string, syscall.RawConn) error {
	return func(_, _ string, c syscall.RawConn) error {
		var err error
		if cerr := c.Control(func(fd uintptr) {
			if err = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, size); err == nil {
				err = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_SNDBUF, size)
			}
		}); cerr != nil {
			return cerr
		}
		return err
	}
}

// reply tries once to send data to k.from from k.to, without waiting, and reports whether
// it went.
func (s *datagramConn) reply(data []byte, k udpKey) bool {
	var to syscall.Sockaddr
	a := k.from.Addr()
	if s.v4 != nil {
		to = &syscall.SockaddrInet4{Port: int(k.from.Port()), Addr: a.Unmap().As4()}
	} else {
		sa := &syscall.SockaddrInet6{Port: int(k.from.Port()), Addr: a.As16()}
		if z := a.Zone(); z != "" {
			sa.ZoneId = zoneIndex(z)
		}
		to = sa
	}
	raw, err := s.c.SyscallConn()
	if err != nil {
		return false
	}
	sent := false
	_ = raw.Write(func(fd uintptr) bool {
		_, err := syscall.SendmsgN(int(fd), data, s.oob(k), to, syscall.MSG_DONTWAIT)
		sent = err == nil
		return true // once: never wait for room
	})
	return sent
}
