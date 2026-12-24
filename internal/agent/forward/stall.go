package forward

import (
	"net"
	"time"
)

// A peer that reads nothing is alive and is kept (forward.go), but each such connection
// holds its socket queues, megabytes on a server that may have one gigabyte. So the writes
// that do not move are counted, and only so many may stand: beyond that the one that has
// stood longest is cut. A connection with nothing to send is never one of them.
const (
	stallsAddr = 4 // of one address (IPv6: /64), over all ports
	stallsAll  = 12
	// progress is what a peer must acknowledge within the stall time for a write to count
	// as moving, about 6 KB/s. Less than any byte would do: a peer that reads a trickle
	// would never count.
	progress = 32 << 10
)

// The socket buffers. The kernel doubles what is asked and caps it at rmem_max and wmem_max;
// a low cap costs throughput over long distances and is accepted (plan 0043).
const (
	clientBuffer = 512 << 10
	targetBuffer = 64 << 10
)

// watched is one socket of a connection, watched while a write to it is under way.
type watched struct {
	net.Conn
	tcp *net.TCPConn
	m   *Manager
	p   *port
	c   *conn

	mu               chan struct{} // a lock of one: held before Manager.mu, never after
	timer            *time.Timer
	writing, stalled bool
	since            time.Time // the write began or last moved
	acked            uint64    // what the peer had acknowledged at the last look
	looked           bool
}

func (m *Manager) watch(p *port, c *conn, tcp *net.TCPConn) *watched {
	return &watched{Conn: tcp, tcp: tcp, m: m, p: p, c: c, mu: make(chan struct{}, 1)}
}

func (w *watched) lock()   { w.mu <- struct{}{} }
func (w *watched) unlock() { <-w.mu }

// CloseWrite ends this side's data.
func (w *watched) CloseWrite() error { return w.tcp.CloseWrite() }

// Write is the socket's, timed.
func (w *watched) Write(b []byte) (int, error) {
	w.begin()
	defer w.end()
	return w.Conn.Write(b)
}

func (w *watched) begin() {
	w.lock()
	defer w.unlock()
	w.writing, w.looked, w.since = true, false, time.Now()
	if w.timer == nil {
		w.timer = time.AfterFunc(w.m.t.stall/2, w.look)
	} else {
		w.timer.Reset(w.m.t.stall / 2)
	}
}

func (w *watched) end() {
	w.lock()
	defer w.unlock()
	w.writing = false
	w.timer.Stop()
	if w.stalled {
		w.stalled = false
		w.m.unstall(w)
	}
}

// look runs while a write is under way. The write moves as long as the peer acknowledges
// enough (progress): a slow download is not stalled.
func (w *watched) look() {
	defer w.m.recovered(w.p)
	w.lock()
	defer w.unlock()
	if !w.writing {
		return
	}
	now := time.Now()
	acked, known := acknowledged(w.tcp)
	switch {
	case known && (!w.looked || acked-w.acked >= progress):
		if w.looked { // it moved since the last look
			w.since = now
			if w.stalled {
				w.stalled = false
				w.m.unstall(w)
			}
		}
		w.looked, w.acked = true, acked
	case !w.stalled && now.Sub(w.since) >= w.m.t.stall:
		w.stalled = true
		w.m.stall(w)
	}
	w.timer.Reset(w.m.t.stall / 2)
}

func (m *Manager) unstall(w *watched) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.stalled, w)
}

// stall counts w and cuts the longest stalled write over a limit.
func (m *Manager) stall(w *watched) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if w.c.dead {
		return
	}
	m.stalled[w] = w.since
	addr := group(w.c.peer)
	var oldest, ofAddr *watched
	n := 0
	for x, since := range m.stalled {
		if oldest == nil || since.Before(m.stalled[oldest]) {
			oldest = x
		}
		if group(x.c.peer) != addr {
			continue
		}
		n++
		if ofAddr == nil || since.Before(m.stalled[ofAddr]) {
			ofAddr = x
		}
	}
	switch {
	case n > stallsAddr:
		m.cutStalled(ofAddr)
	case len(m.stalled) > stallsAll:
		m.cutStalled(oldest)
	}
}

func (m *Manager) cutStalled(w *watched) {
	for x := range m.stalled {
		if x.c == w.c {
			delete(m.stalled, x)
		}
	}
	w.p.trace.add(w.c.peer, cutStalled, m.opt.Now())
	w.c.cut()
}
