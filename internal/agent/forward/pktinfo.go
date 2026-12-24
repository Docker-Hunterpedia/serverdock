package forward

import (
	"errors"
	"net"
	"net/netip"
	"strconv"
	"syscall"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// A UDP listener on every address has to answer from the address the client wrote to, or
// the client (or a firewall on its way) drops the answer on a server with several. The
// kernel says which it was (IP_PKTINFO, IPV6_PKTINFO) and is told it again when sending.

// udpKey is one flow: a sender and the address of this server it wrote to.
type udpKey struct {
	from netip.AddrPort
	to   netip.Addr // the zero value: the kernel did not say
}

// datagramConn is a listening socket of one family.
type datagramConn struct {
	c  *net.UDPConn
	v4 *ipv4.PacketConn // nil on an IPv6 socket
	v6 *ipv6.PacketConn
}

// listenUDP binds number on host; on every address ("") that is a socket for each family.
func listenUDP(host string, number uint16) ([]*datagramConn, error) {
	networks := []string{"udp4", "udp6"}
	if a, err := netip.ParseAddr(host); err == nil {
		networks = networks[:1]
		if a.Is6() {
			networks = []string{"udp6"}
		}
	}
	var out []*datagramConn
	for _, network := range networks {
		s, err := listenFamily(network, net.JoinHostPort(host, strconv.Itoa(int(number))))
		if err != nil {
			// A server without IPv6 has only the first socket.
			if len(out) > 0 && (errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EADDRNOTAVAIL)) {
				continue
			}
			for _, s := range out {
				closeQuietly(s.c)
			}
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func listenFamily(network, address string) (*datagramConn, error) {
	a, err := net.ResolveUDPAddr(network, address)
	if err != nil {
		return nil, err
	}
	c, err := net.ListenUDP(network, a)
	if err != nil {
		return nil, err
	}
	s := &datagramConn{c: c}
	if network == "udp4" {
		s.v4 = ipv4.NewPacketConn(c)
		err = s.v4.SetControlMessage(ipv4.FlagDst, true)
	} else {
		s.v6 = ipv6.NewPacketConn(c)
		err = s.v6.SetControlMessage(ipv6.FlagDst, true)
	}
	if err != nil {
		closeQuietly(c)
		return nil, err
	}
	return s, nil
}

func (s *datagramConn) read(buf []byte) (n int, from netip.AddrPort, to netip.Addr, err error) {
	var src net.Addr
	var dst net.IP
	if s.v4 != nil {
		var cm *ipv4.ControlMessage
		n, cm, src, err = s.v4.ReadFrom(buf)
		if cm != nil {
			dst = cm.Dst
		}
	} else {
		var cm *ipv6.ControlMessage
		n, cm, src, err = s.v6.ReadFrom(buf)
		if cm != nil {
			dst = cm.Dst
		}
	}
	if u, ok := src.(*net.UDPAddr); ok {
		from = u.AddrPort()
	}
	if a, ok := netip.AddrFromSlice(dst); ok {
		to = a.Unmap()
	}
	return n, from, to, err
}

// reply sends data to k.from, from k.to. A lost datagram is UDP's own business.
func (s *datagramConn) reply(data []byte, k udpKey) {
	to := net.UDPAddrFromAddrPort(k.from)
	var src net.IP
	if k.to.IsValid() {
		src = k.to.AsSlice()
	}
	if s.v4 != nil {
		_, _ = s.v4.WriteTo(data, &ipv4.ControlMessage{Src: src}, to)
		return
	}
	_, _ = s.v6.WriteTo(data, &ipv6.ControlMessage{Src: src}, to)
}
