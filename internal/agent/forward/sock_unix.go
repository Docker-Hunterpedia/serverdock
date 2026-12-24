//go:build linux || darwin

package forward

import "syscall"

// options sets the segment cap, and with a buffer size both socket buffers, before the
// socket listens or connects.
func options(buffer int) func(string, string, syscall.RawConn) error {
	return func(_, _ string, c syscall.RawConn) error {
		var err error
		if cerr := c.Control(func(fd uintptr) {
			err = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_MAXSEG, segment)
			if err == nil && buffer > 0 {
				err = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, buffer)
			}
			if err == nil && buffer > 0 {
				err = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_SNDBUF, buffer)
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
