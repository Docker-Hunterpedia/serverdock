package forward

import (
	"net"
	"net/netip"
	"time"
)

// Memory is bounded by construction and nobody is cut for being slow (plan 0043, "Memory").
// Every connection has small socket buffers; one that moves data fast takes a large buffer
// for that direction from a budget that all share, and gives it back when it closes. With
// the budget used up a connection stays small: slower, never cut. The kernel doubles every
// size asked for.
const (
	smallBuffer = 16 << 10
	largeBuffer = 512 << 10

	// segment caps a TCP segment. A window smaller than two segments stalls (Linux waits for
	// room for a whole one), which the small buffers would be on loopback with its 64 KB;
	// Ethernet segments are smaller anyway.
	segment = 8 << 10

	growCost = 2 * largeBuffer // what one large buffer is charged
	// The most the budget and one address's share of it (IPv6: /64) can be: budgetFor.
	budgetMost = 32 << 20
	addrMost   = 8 << 20
	// smallHost is the budget when the server's memory cannot be read: that of 1 GB.
	smallHost = 15 << 20

	// fast is what a direction moves within fastWithin to be worth a large buffer.
	fast       = 256 << 10
	fastWithin = 4 * time.Second // 64 KB/s: reachable with small buffers up to about 300 ms
	// busyBytes within timeouts.idle keeps a large buffer: a byte now and then does not.
	busyBytes = 64 << 10
)

// budgetFor is the budget and one address's share of it on a server with total bytes of
// memory, 0 when unknown. The kernel limits the TCP memory of the whole host
// (net.ipv4.tcp_mem, about 9 % of memory), Caddy's, the panel's and every app's with it, so
// the budget is a 64th of the memory.
func budgetFor(total uint64) (all, addr int) {
	all = smallHost
	if total > 0 {
		all = int(min(total/64, budgetMost))
	}
	return all, min(addrMost, all/2)
}

// shrink makes both buffers of a new client connection small. Right after the accept, not on
// the listener: a listener with a small receive buffer agrees a window scale that leaves no
// room to grow, and one with a large buffer lets a client fill it before the accept. The
// kernel's default does neither.
func shrink(c *net.TCPConn) {
	_ = c.SetReadBuffer(smallBuffer)
	_ = c.SetWriteBuffer(smallBuffer)
}

// direction indexes conn.big.
func direction(upload bool) int {
	if upload {
		return 1
	}
	return 0
}

// grow gives the client side of c a large buffer for one direction, if the budget and its
// address's share have room, or idle connections can be made to give it back.
func (m *Manager) grow(c *conn, upload bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	addr := group(c.peer)
	if c.dead || c.big[direction(upload)].Load() || !m.room(addr) && !m.takeBack(addr) {
		return
	}
	m.spent += growCost
	m.spentBy[addr] += growCost
	c.big[direction(upload)].Store(true)
	c.busy.Store(time.Now().UnixNano())
	if upload {
		_ = c.raw.SetReadBuffer(largeBuffer)
		openWindow(c.raw, 2*largeBuffer)
	} else {
		_ = c.raw.SetWriteBuffer(largeBuffer)
	}
}

func (m *Manager) room(addr netip.Addr) bool {
	return m.spent+growCost <= m.budget && m.spentBy[addr]+growCost <= m.share
}

// takeBack makes connections that have been slow longest small again until addr has room;
// only its own when its share is what is full. A connection with data still queued holds
// its memory and keeps its buffers. Manager.mu is held.
func (m *Manager) takeBack(addr netip.Addr) bool {
	own := m.spentBy[addr]+growCost > m.share
	before := time.Now().Add(-m.t.idle).UnixNano()
	for !m.room(addr) {
		var oldest *conn
		for _, p := range m.ports {
			for c := range p.conns {
				at := c.busy.Load()
				if (c.big[0].Load() || c.big[1].Load()) && at < before && (!own || group(c.peer) == addr) &&
					(oldest == nil || at < oldest.busy.Load()) && queued(c.raw) == 0 && unread(c.raw) == 0 {
					oldest = c
				}
			}
		}
		if oldest == nil {
			return false
		}
		shrink(oldest.raw)
		m.giveBack(oldest)
	}
	return true
}

// giveBack returns what c took. Manager.mu is held.
func (m *Manager) giveBack(c *conn) {
	addr := group(c.peer)
	for i := range c.big {
		if c.big[i].Swap(false) {
			m.spent -= growCost
			m.spentBy[addr] -= growCost
		}
	}
	if m.spentBy[addr] <= 0 {
		delete(m.spentBy, addr)
	}
}

// pace watches one direction of a connection for when it is worth a large buffer.
type pace struct {
	m      *Manager
	c      *conn
	upload bool
	n      int
	since  time.Time
	some   int // bytes since from, for busyBytes
	from   time.Time
}

func (g *pace) add(n int) {
	if g == nil {
		return
	}
	now := time.Now()
	g.c.moved.Store(now.UnixNano())
	if now.Sub(g.from) > g.m.t.idle {
		g.some, g.from = 0, now
	}
	if g.some += n; g.some >= busyBytes {
		g.c.busy.Store(now.UnixNano())
		g.some, g.from = 0, now
	}
	if g.c.big[direction(g.upload)].Load() {
		return
	}
	if g.n == 0 {
		g.since = now
	}
	if g.n += n; g.n < fast {
		return
	}
	if now.Sub(g.since) <= fastWithin {
		g.m.grow(g.c, g.upload)
	}
	g.n = 0
}
