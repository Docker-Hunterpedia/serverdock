//go:build !linux && !darwin

package forward

import (
	"net"
	"syscall"
)

func buffers(int) func(string, string, syscall.RawConn) error { return nil }

func (s *datagramConn) reply(data []byte, k udpKey) bool {
	_, _, err := s.c.WriteMsgUDP(data, s.oob(k), net.UDPAddrFromAddrPort(k.from))
	return err == nil
}
