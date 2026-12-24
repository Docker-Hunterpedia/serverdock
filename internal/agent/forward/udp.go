package forward

import (
	"errors"
	"net"
	"net/netip"
	"syscall"
	"time"
)

// maxDatagram is the largest datagram carried, either way; larger ones are dropped.
const maxDatagram = 4 << 10

// udpClient is one sender: its own socket to the target, so that answers find it. All but
// addr and up are under Manager.mu.
type udpClient struct {
	addr   netip.AddrPort // as the listener saw it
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
	delete(p.clients, c.addr)
	m.give(&c.ticket)
	closeQuietly(c.up)
}

func (m *Manager) receive(p *port, pc *net.UDPConn) {
	defer m.wg.Done()
	buf := make([]byte, maxDatagram+1)
	for {
		n, from, err := pc.ReadFromUDPAddrPort(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			m.opt.Log.Warn("a datagram could not be read", "err", err.Error())
			time.Sleep(100 * time.Millisecond)
			continue
		}
		m.datagram(p, pc, from, buf[:n])
	}
}

// datagram passes one datagram of from on to the target.
func (m *Manager) datagram(p *port, pc *net.UDPConn, from netip.AddrPort, data []byte) {
	defer m.recovered(p)
	up, burst := m.client(p, pc, from, len(data))
	m.tellBurst(p, burst)
	if up != nil {
		// A client cut since then has a closed socket: nothing reaches the old target.
		_, _ = up.Write(data)
	}
}

// client returns the socket a datagram of from and of this size goes to, nil to drop it.
func (m *Manager) client(p *port, pc *net.UDPConn, from netip.AddrPort, size int) (up *net.UDPConn, burst bool) {
	peer := from.Addr().Unmap().WithZone("")
	m.mu.Lock()
	defer m.mu.Unlock()
	if p.gone || p.pc != pc {
		return nil, false
	}
	if size > maxDatagram {
		p.trace.dropped++
		return nil, false
	}
	c := p.clients[from]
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
		c = &udpClient{addr: from, up: to, ticket: t}
		p.clients[from] = c
		m.wg.Add(1)
		go m.answers(p, pc, c)
	}
	c.confirmed = c.confirmed || c.answered
	c.last = time.Now()
	return c.up, burst
}

// answers carries the target's datagrams to c until it has been silent too long.
func (m *Manager) answers(p *port, pc *net.UDPConn, c *udpClient) {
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
			m.answer(p, pc, c, buf[:n])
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

// answer sends one datagram of the target to c.
func (m *Manager) answer(p *port, pc *net.UDPConn, c *udpClient, data []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case c.dead:
	case len(data) > maxDatagram:
		p.trace.dropped++
	default:
		c.answered, c.last = true, time.Now()
		// Under the lock, so that nothing is sent after a cut. A UDP write does not wait.
		_, _ = pc.WriteToUDPAddrPort(data, c.addr)
	}
}
