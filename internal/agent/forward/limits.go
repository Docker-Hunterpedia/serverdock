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
	maxAppConns     = 300 // with maxDBConns, what keeps the worst case under 150 MB (plan 0043)
	maxDBConns      = 100 // counted on their own, so that busy app ports cannot block them
	maxUDPClients   = 1024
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
	if open >= cl.perPort || e.conns >= cl.perAddr || *total >= most {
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
	return ticket{p: p, e: e, database: p.f.Database, shakes: p.f.Database}, accepted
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
