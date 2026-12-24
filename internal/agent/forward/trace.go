package forward

import (
	"cmp"
	"net/netip"
	"slices"
	"time"
)

// What is kept of a port, in memory, for admins.
type trace struct {
	counts          [results]uint64
	dropped, panics uint64
	last            []Seen // a ring of traceEntries
	next            int
	// The refusals of the running minute, and when an alert last said so.
	since, told time.Time
	refusals    int
}

// Seen is one attempt to use a port.
type Seen struct {
	Addr   netip.Addr
	Result string // "accepted", "address", "rate", "limit", "handshake", "dial" or "stalled"
	At     time.Time
}

// add records an attempt and reports whether an alert about a burst is due now.
func (t *trace) add(a netip.Addr, r result, now time.Time) bool {
	t.counts[r]++
	s := Seen{Addr: a, Result: resultNames[r], At: now}
	if len(t.last) < traceEntries {
		t.last = append(t.last, s)
	} else {
		t.last[t.next] = s
		t.next = (t.next + 1) % traceEntries
	}
	if r == accepted || r == failedDial || r == cutStalled {
		return false
	}
	if now.Sub(t.since) >= time.Minute {
		t.since, t.refusals = now, 0
	}
	t.refusals++
	if t.refusals < burstRefusals || now.Sub(t.told) < burstAlertEvery {
		return false
	}
	t.told = now
	return true
}

// PortStats are the counters of one port.
type PortStats struct {
	Proto   Proto
	Port    uint16
	Active  int               // connections or UDP clients now
	Counts  map[string]uint64 // by Seen.Result
	Dropped uint64            // datagrams over the size limit
	Panics  uint64
	Last    []Seen // the newest last
}

// Stats returns the counters of every forward, ordered by protocol and port.
func (m *Manager) Stats() []PortStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []PortStats
	for k, p := range m.ports {
		s := PortStats{Proto: k.proto, Port: k.port, Active: len(p.conns) + len(p.clients), Counts: map[string]uint64{}, Dropped: p.trace.dropped, Panics: p.trace.panics}
		for r, n := range p.trace.counts {
			if n > 0 {
				s.Counts[resultNames[r]] = n
			}
		}
		s.Last = append(append(s.Last, p.trace.last[p.trace.next:]...), p.trace.last[:p.trace.next]...)
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b PortStats) int { return cmp.Or(cmp.Compare(a.Proto, b.Proto), cmp.Compare(a.Port, b.Port)) })
	return out
}
