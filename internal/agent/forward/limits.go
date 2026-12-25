package forward

import (
	"net/netip"
	"time"
)

// The limits of one port (plan 0043, "Limits").
type class struct {
	perPort, perAddr int
	// New connections of one address within window; a database port blocks an address that
	// goes over, one minute, doubling.
	rate   int
	window time.Duration
	block  bool
}

var (
	appClass = class{perPort: 128, perAddr: 32, rate: 20, window: time.Second}
	dbClass  = class{perPort: 20, perAddr: 10, rate: 30, window: time.Minute, block: true}
	udpLimit = class{perPort: 256, perAddr: 32, rate: 20, window: time.Second}
)

const (
	maxAppConns   = 300 // with maxDBConns, what keeps the worst case under 150 MB (plan 0043)
	maxDBConns    = 100 // counted on their own, so that busy app ports cannot block them
	maxUDPClients = 1024
	// What keeps one visitor, or a few ports, from taking every place of the others: an
	// address (IPv6: /64) over all TCP ports, and the last places of the app ports, which
	// only a port holding fewer than smallPort takes.
	maxAddrConns = 64
	keptPlaces   = 100
	smallPort    = 32
	// udpShare is the clients above which a UDP port gives a place to a port with fewer
	// when all are taken.
	udpShare        = 64
	handshakesPort  = 5
	handshakesAddr  = 2
	firstBlock      = time.Minute
	longestBlock    = 15 * time.Minute
	maxTable        = 4096
	pruneEvery      = time.Second
	traceEntries    = 50
	burstRefusals   = 50 // in a minute
	burstAlertEvery = time.Hour
)

// entry is what is known of one address (IPv6: its /64) on one port.
type entry struct {
	conns, handshakes int
	since             time.Time // of the window
	n                 int       // new connections in it
	blockedUntil      time.Time
	blockFor          time.Duration
}

// idle reports whether e can be forgotten: nothing held, and no window of quiet or less
// still running.
func (e *entry) idle(now time.Time, quiet time.Duration) bool {
	return e.conns == 0 && e.handshakes == 0 && now.Sub(e.since) >= quiet &&
		(e.blockFor == 0 || now.Sub(e.blockedUntil) >= longestBlock)
}

type tableKey struct {
	port portKey
	addr netip.Addr
}

// group is what an address is counted as: itself, or for IPv6 its /64.
func group(peer netip.Addr) netip.Addr {
	if peer.Is6() {
		if pre, err := peer.Prefix(64); err == nil {
			return pre.Addr()
		}
	}
	return peer
}

type addrTable struct {
	m      map[tableKey]*entry
	pruned time.Time
	quiet  time.Duration // the longest rate window of its ports
}

// entry returns the entry of peer on p, or p's shared one when the table is full.
func (t *addrTable) entry(p *port, peer netip.Addr, now time.Time) *entry {
	peer = group(peer)
	k := tableKey{portKey{p.f.Proto, p.f.Port}, peer}
	if e := t.m[k]; e != nil {
		return e
	}
	if len(t.m) >= maxTable && now.Sub(t.pruned) >= pruneEvery {
		t.pruned = now
		for k, e := range t.m {
			if e.idle(now, t.quiet) {
				delete(t.m, k)
			}
		}
	}
	if len(t.m) >= maxTable {
		return &p.overflow
	}
	if t.m == nil {
		t.m = map[tableKey]*entry{}
	}
	e := &entry{}
	t.m[k] = e
	return e
}

// ticket is what one connection or UDP client holds of the limits, given back once.
type ticket struct {
	addr             netip.Addr // the address counted over all ports (TCP)
	p                *port
	e                *entry
	database, shakes bool
}

type result uint8

const (
	accepted result = iota
	refusedAddress
	refusedRate
	refusedLimit
	failedHandshake
	failedDial
	results
)

var resultNames = [results]string{"accepted", "address", "rate", "limit", "handshake", "dial"}

// take counts a new connection or UDP client of an allowed address against every limit.
// Manager.mu is held.
func (m *Manager) take(p *port, peer netip.Addr) (ticket, result) {
	now := m.opt.Now()
	cl, total, most, open := appClass, &m.appConns, maxAppConns, len(p.conns)
	switch {
	case p.f.Proto == UDP:
		cl, total, most, open = udpLimit, &m.udpClients, maxUDPClients, len(p.clients)
	case p.f.Database:
		cl, total, most = dbClass, &m.dbConns, maxDBConns
	}
	table := &m.table
	if p.f.Proto == UDP {
		table = &m.udpTable
	}
	e := table.entry(p, peer, now)
	if now.Before(e.blockedUntil) {
		return ticket{}, refusedRate
	}
	if now.Sub(e.since) >= cl.window {
		e.since, e.n = now, 0
	}
	if e.n >= cl.rate {
		if cl.block {
			switch {
			case e.blockFor == 0 || now.Sub(e.blockedUntil) >= longestBlock:
				e.blockFor = firstBlock
			default:
				e.blockFor = min(2*e.blockFor, longestBlock)
			}
			e.blockedUntil, e.n = now.Add(e.blockFor), 0
		}
		return ticket{}, refusedRate
	}
	e.n++
	who, tcp := group(peer), p.f.Proto != UDP
	switch {
	case tcp && (m.byAddr[who] >= maxAddrConns || !p.f.Database && open >= smallPort && m.appConns >= maxAppConns-keptPlaces):
		return ticket{}, refusedLimit
	case !tcp && e.conns < cl.perAddr && (open >= cl.perPort || *total >= most):
		// Forged senders must not hold the places: the one longest silent gives its own.
		m.replace(p)
		open = len(p.clients)
	}
	if open >= cl.perPort || e.conns >= cl.perAddr || *total >= most &&
		!(tcp && !p.f.Database && open < smallPort && m.displace(open, who)) {
		return ticket{}, refusedLimit
	}
	if p.f.Database {
		if e.handshakes >= handshakesAddr || p.shaking >= handshakesPort {
			return ticket{}, refusedLimit
		}
		e.handshakes++
		p.shaking++
	}
	e.conns++
	*total++
	if tcp {
		m.byAddr[who]++
	} else {
		who = netip.Addr{}
	}
	return ticket{p: p, e: e, addr: who, database: p.f.Database, shakes: p.f.Database}, accepted
}

// handshaken gives back the place among the unfinished handshakes. Manager.mu is held.
func (m *Manager) handshaken(t *ticket) {
	if t.shakes {
		t.shakes = false
		t.e.handshakes--
		t.p.shaking--
	}
}

// give returns everything a ticket holds. Manager.mu is held.
func (m *Manager) give(t *ticket) {
	if t.e == nil {
		return
	}
	m.handshaken(t)
	t.e.conns--
	if t.addr.IsValid() {
		if m.byAddr[t.addr]--; m.byAddr[t.addr] <= 0 {
			delete(m.byAddr, t.addr)
		}
	}
	switch {
	case t.p.f.Proto == UDP:
		m.udpClients--
	case t.database:
		m.dbConns--
	default:
		m.appConns--
	}
	t.e = nil
}

// replace drops a UDP client to make a place for a new one of p: of p itself when p has
// all it may or holds its share, else of a port that holds more than its share. A client
// that answered back and sent something within the last second is never dropped: it would
// come straight back, and a small flood would go on ending live sessions. The longest silent
// goes; where that one is live, or a share's worth never answered back, as forged senders
// never do, the longest silent of those. With none, the newcomer is refused. Manager.mu is
// held.
func (m *Manager) replace(p *port) {
	from := []*port{p}
	if len(p.clients) < udpShare {
		from = from[:0]
		for _, x := range m.ports {
			if len(x.clients) >= udpShare {
				from = append(from, x)
			}
		}
		if len(from) == 0 { // many ports, none over its share
			for _, x := range m.ports {
				from = append(from, x)
			}
		}
	}
	var of, unheard *port
	var oldest, silent *udpClient
	forged := 0
	for _, x := range from {
		for _, c := range x.clients {
			if oldest == nil || c.last.Before(oldest.last) {
				of, oldest = x, c
			}
			if c.confirmed {
				continue
			}
			if forged++; silent == nil || c.last.Before(silent.last) {
				unheard, silent = x, c
			}
		}
	}
	if forged >= udpShare || unheard != nil && time.Since(oldest.last) < time.Second {
		of, oldest = unheard, silent
	}
	if oldest != nil && (!oldest.confirmed || time.Since(oldest.last) >= time.Second) {
		m.dropClient(of, oldest)
	}
}

// displace frees one app place for a port that holds few, when every place is taken: the
// longest idle connection of the address that holds the most goes, if it holds at least 2
// more than the newcomer's address. A newcomer whose address holds nothing may else take
// from the port that holds the most. So idle connections on many ports do not lock the next
// app out, and a few addresses cannot end other people's. Manager.mu is held.
func (m *Manager) displace(open int, who netip.Addr) bool {
	type holder struct {
		n    int
		idle *conn // the longest idle one
	}
	longer := func(a, b *conn) bool { return b == nil || a.moved.Load() < b.moved.Load() }
	by := map[netip.Addr]holder{}
	var big *port
	for _, x := range m.ports {
		if x.f.Proto != TCP || x.f.Database {
			continue
		}
		for c := range x.conns {
			if c.dead {
				continue
			}
			h := by[group(c.peer)]
			if h.n++; longer(c, h.idle) {
				h.idle = c
			}
			by[group(c.peer)] = h
		}
		if len(x.conns) > open+1 && (big == nil || len(x.conns) > len(big.conns)) {
			big = x
		}
	}
	mine := by[who].n
	var most holder
	for _, h := range by {
		if h.n >= mine+2 && (h.n > most.n || h.n == most.n && longer(h.idle, most.idle)) {
			most = h
		}
	}
	idle := most.idle
	if idle == nil && mine == 0 && big != nil {
		for c := range big.conns {
			if !c.dead && longer(c, idle) {
				idle = c
			}
		}
	}
	if idle == nil {
		return false
	}
	idle.cut()
	delete(idle.ticket.p.conns, idle)
	m.give(&idle.ticket) // at once: finish finds nothing left to give
	m.giveBack(idle)
	return true
}
