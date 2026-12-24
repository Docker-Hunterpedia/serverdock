package forward

import (
	"net"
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

// grow gives the client side of c a large buffer for one direction, upload or download, if
// the budget and its address's share have room.
func (m *Manager) grow(c *conn, upload bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	addr := group(c.peer)
	if c.dead || m.spent+growCost > m.budget || m.spentBy[addr]+growCost > m.share {
		return false
	}
	m.spent += growCost
	m.spentBy[addr] += growCost
	c.took += growCost
	if upload {
		_ = c.raw.SetReadBuffer(largeBuffer)
		openWindow(c.raw, 2*largeBuffer)
	} else {
		_ = c.raw.SetWriteBuffer(largeBuffer)
	}
	return true
}

// giveBack returns what c took. Manager.mu is held.
func (m *Manager) giveBack(c *conn) {
	addr := group(c.peer)
	m.spent -= c.took
	if m.spentBy[addr] -= c.took; m.spentBy[addr] <= 0 {
		delete(m.spentBy, addr)
	}
	c.took = 0
}

// pace watches one direction of a connection until it has been given its large buffer.
type pace struct {
	m      *Manager
	c      *conn
	upload bool
	moved  int
	since  time.Time
	grown  bool
}

func (g *pace) add(n int) {
	if g == nil || g.grown {
		return
	}
	if g.moved == 0 {
		g.since = time.Now()
	}
	if g.moved += n; g.moved < fast {
		return
	}
	g.grown = time.Since(g.since) <= fastWithin && g.m.grow(g.c, g.upload)
	g.moved = 0
}
