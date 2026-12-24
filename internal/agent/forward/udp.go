package forward

import (
	"errors"
	"net"
	"net/netip"
	"slices"
	"syscall"
	"time"
)

// maxDatagram is the largest datagram carried, either way; larger ones are dropped.
const maxDatagram = 4 << 10

// udpClient is one sender: its own socket to the target, so that answers find it. All but
// key, sock and up are under Manager.mu.
type udpClient struct {
	key    udpKey
	sock   *datagramConn // the listener its datagrams came to
	up     *net.UDPConn
	ticket ticket
	last   time.Time
	// answered: the target sent it something. confirmed: it sent again after that, which a
	// forged sender address cannot know to do.
	answered, confirmed, dead bool
}

// dropClient forgets c. m.mu is held.
func (m *Manager) dropClient(p *port, c *udpClient) {
	if c.dead {
		return
	}
	c.dead = true
	delete(p.clients, c.key)
	m.give(&c.ticket)
	closeQuietly(c.up)
}

func (m *Manager) receive(p *port, s *datagramConn) {
	defer m.wg.Done()
	buf := make([]byte, maxDatagram+1)
	for {
		n, from, to, err := s.read(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			m.opt.Log.Warn("a datagram could not be read", "err", err.Error())
			time.Sleep(100 * time.Millisecond)
			continue
		}
		m.datagram(p, s, udpKey{from: from, to: to}, buf[:n])
	}
}

// datagram passes one datagram on to the target.
func (m *Manager) datagram(p *port, s *datagramConn, key udpKey, data []byte) {
	defer m.recovered(p)
	up, burst := m.client(p, s, key, len(data))
	m.tellBurst(p, burst)
	if up != nil {
		// A client cut since then has a closed socket: nothing reaches the old target.
		_, _ = up.Write(data)
	}
}

// client returns the socket a datagram of key and of this size goes to, nil to drop it.
func (m *Manager) client(p *port, s *datagramConn, key udpKey, size int) (up *net.UDPConn, burst bool) {
	peer := key.from.Addr().Unmap().WithZone("")
	m.mu.Lock()
	defer m.mu.Unlock()
	if p.gone || !slices.Contains(p.udp, s) {
		return nil, false
	}
	// No answer can come from a broadcast or a group address.
	if size > maxDatagram || key.to.IsMulticast() || key.to == netip.AddrFrom4([4]byte{255, 255, 255, 255}) {
		p.trace.dropped++
		return nil, false
	}
	c := p.clients[key]
	if c == nil {
		why := refusedAddress
		var t ticket
		if m.allowed(p, peer) {
			t, why = m.take(p, peer)
		}
		var to *net.UDPConn
		if why == accepted {
			var err error
			if to, err = net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(p.f.Target)); err != nil {
				m.give(&t)
				why = failedDial
			}
		}
		burst = p.trace.add(peer, why, m.opt.Now())
		if why != accepted {
			return nil, burst
		}
		c = &udpClient{key: key, sock: s, up: to, ticket: t}
		p.clients[key] = c
		m.wg.Add(1)
		go m.answers(p, c)
	}
	c.confirmed = c.confirmed || c.answered
	c.last = time.Now()
	return c.up, burst
}

// answers carries the target's datagrams to c until it has been silent too long.
func (m *Manager) answers(p *port, c *udpClient) {
	defer m.wg.Done()
	defer m.forget(p, c)
	defer m.recovered(p)
	buf := make([]byte, maxDatagram+1)
	for {
		until, dead := m.expiry(c)
		if dead || !time.Now().Before(until) || c.up.SetReadDeadline(until) != nil {
			return
		}
		n, err := c.up.Read(buf)
		var ne net.Error
		switch {
		case err == nil:
			m.answer(p, c, buf[:n])
		case errors.Is(err, syscall.ECONNREFUSED): // the target is not listening yet
		case errors.As(err, &ne) && ne.Timeout(): // the client may have sent since
		default:
			return
		}
	}
}

func (m *Manager) forget(p *port, c *udpClient) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dropClient(p, c)
}

// expiry is when c is forgotten if nothing more comes.
func (m *Manager) expiry(c *udpClient) (time.Time, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ttl := m.t.udpNew
	if c.confirmed {
		ttl = m.t.udpSilence
	}
	return c.last.Add(ttl), c.dead
}

// answer sends one datagram of the target to c. The send is outside the lock, is tried once
// and does not wait: a reply that cannot go now (a forged sender the kernel cannot resolve
// fills the socket) is dropped. An answer does not keep c: only its own datagrams do, or one
// forged byte would be streamed to without end.
func (m *Manager) answer(p *port, c *udpClient, data []byte) {
	if !m.answerable(p, c, len(data)) {
		return
	}
	if !m.send(c.sock, data, c.key) {
		m.mu.Lock()
		defer m.mu.Unlock()
		p.trace.dropped++
	}
}

func (m *Manager) answerable(p *port, c *udpClient, size int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case c.dead:
		return false
	case size > maxDatagram:
		p.trace.dropped++
		return false
	}
	c.answered = true
	return true
}
