package forward

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// A direction of a connection waits with a small buffer and takes a large one only while
// data flows, so an idle connection holds little.
const (
	idleRead = 2 << 10
	busyRead = 32 << 10
)

var busyReads = sync.Pool{New: func() any { return new([busyRead]byte) }}

// conn is one accepted connection. peer, raw, cancel and ticket are set before it is
// shared; up and dead are under Manager.mu, and big is written under it.
type conn struct {
	peer   netip.Addr
	raw    *net.TCPConn
	cancel context.CancelFunc
	ticket ticket
	up     *net.TCPConn
	dead   bool
	big    [2]atomic.Bool // a large buffer for download, upload (budget.go)
	moved  atomic.Int64   // when a byte last went through, unix nanoseconds
	busy   atomic.Int64   // when it last moved busyBytes within the idle time
}

// cut ends both sides at once: what the kernel still holds for them is thrown away (linger
// 0), so that nothing of a cut connection stays uncounted. Manager.mu is held.
func (c *conn) cut() {
	abort(c.raw)
	if c.up != nil {
		abort(c.up)
	}
	c.close()
}

// close closes both sides. Manager.mu is held.
func (c *conn) close() {
	c.dead = true
	c.cancel()
	closeQuietly(c.raw)
	if c.up != nil {
		closeQuietly(c.up)
	}
}

func abort(c *net.TCPConn) { _ = c.SetLinger(0) }

func (m *Manager) accept(p *port, ln net.Listener) {
	defer m.wg.Done()
	for {
		nc, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			// Out of file descriptors, for one: wait, do not spin.
			m.opt.Log.Warn("a connection could not be accepted", "port", ln.Addr().String(), "err", err.Error())
			time.Sleep(100 * time.Millisecond)
			continue
		}
		m.admit(p, ln, nc)
	}
}

// admit decides about a new connection from its address alone: nothing is read or dialled
// for one that is refused.
func (m *Manager) admit(p *port, ln net.Listener, nc net.Conn) {
	handed := false
	defer func() {
		if !handed {
			closeQuietly(nc)
		}
	}()
	defer m.recovered(p)
	tcp, ok := nc.(*net.TCPConn)
	if !ok {
		return
	}
	shrink(tcp)
	var peer netip.Addr
	if a, ok := nc.RemoteAddr().(*net.TCPAddr); ok {
		peer = a.AddrPort().Addr().Unmap().WithZone("")
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &conn{peer: peer, raw: tcp, cancel: cancel}
	c.moved.Store(time.Now().UnixNano()) // a new connection is not the longest idle one
	f, ok, burst := m.register(p, ln, c)
	m.tellBurst(p, burst)
	if !ok {
		cancel()
		return
	}
	handed = true
	go m.serve(ctx, p, c, f)
}

// register holds c against the limits, or says no. Like every function that holds Manager.mu
// inside a recovered goroutine, it unlocks by defer: recovered takes the lock.
func (m *Manager) register(p *port, ln net.Listener, c *conn) (f Forward, ok, burst bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p.gone || p.ln != ln {
		return f, false, false
	}
	why := refusedAddress
	if m.allowed(p, c.peer) {
		c.ticket, why = m.take(p, c.peer)
	}
	burst = p.trace.add(c.peer, why, m.opt.Now())
	if why != accepted {
		return f, false, burst
	}
	p.conns[c] = struct{}{}
	m.wg.Add(1)
	return p.f, true, burst
}

func (m *Manager) tellBurst(p *port, burst bool) {
	if burst && m.opt.OnBurst != nil {
		m.opt.OnBurst(p.key.proto, p.key.port)
	}
}

func (m *Manager) refuseLater(p *port, c *conn, why result) {
	m.tellBurst(p, m.note(p, c, why))
}

func (m *Manager) note(p *port, c *conn, why result) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !c.dead && p.trace.add(c.peer, why, m.opt.Now()) // a cut is not the visitor's failure
}

// finish waits for the last bytes to leave, then gives back what c holds.
func (m *Manager) finish(ctx context.Context, p *port, c *conn) {
	m.drain(ctx, c)
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(p.conns, c)
	m.give(&c.ticket)
	c.close()
	m.giveBack(c) // after the close, which frees the memory
}

// drain holds a finished connection, counted, until the kernel has nothing left to send on
// either side; after timeouts.drain without progress it is aborted. A closed socket would
// keep its queue for minutes where no limit sees it.
func (m *Manager) drain(ctx context.Context, c *conn) {
	socks := m.sockets(c)
	for _, s := range socks {
		_ = s.CloseWrite() // the end of data follows what is queued
	}
	var last uint64
	end := time.Now().Add(m.t.drain)
	for wait := 5 * time.Millisecond; ctx.Err() == nil && slices.ContainsFunc(socks, func(s *net.TCPConn) bool { return queued(s) > 0 }); wait = min(2*wait, time.Second) {
		var acked uint64
		for _, s := range socks {
			n, _ := acknowledged(s)
			acked += n
		}
		switch {
		case acked != last:
			last, end = acked, time.Now().Add(m.t.drain)
		case !time.Now().Before(end):
			for _, s := range socks {
				abort(s)
			}
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

func (m *Manager) sockets(c *conn) []*net.TCPConn {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c.up == nil {
		return []*net.TCPConn{c.raw}
	}
	return []*net.TCPConn{c.raw, c.up}
}

func (m *Manager) shook(c *conn) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.handshaken(&c.ticket)
}

// dialled keeps up with c, unless c was cut while it was dialled.
func (m *Manager) dialled(c *conn, up *net.TCPConn) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !c.dead {
		c.up = up
	}
	return !c.dead
}

// serve carries one connection. f is the forward as it was when the connection was
// accepted: a change of its target cuts the connection instead.
func (m *Manager) serve(ctx context.Context, p *port, c *conn, f Forward) {
	defer m.wg.Done()
	defer m.finish(ctx, p, c)
	defer m.recovered(p)

	var client net.Conn = c.raw
	if f.Handshake != nil {
		if err := client.SetDeadline(time.Now().Add(m.t.handshake)); err != nil {
			return
		}
		hctx, done := context.WithTimeout(ctx, m.t.handshake)
		secured, err := f.Handshake(hctx, client)
		done()
		m.shook(c)
		if err != nil {
			m.refuseLater(p, c, failedHandshake)
			return
		}
		client = secured
		if err := client.SetDeadline(time.Time{}); err != nil {
			return
		}
	}

	dctx, done := context.WithTimeout(ctx, m.t.dial)
	d := net.Dialer{KeepAliveConfig: m.t.keepalive, Control: options(smallBuffer)}
	up, err := d.DialContext(dctx, "tcp", f.Target.String())
	done()
	if err != nil {
		m.refuseLater(p, c, failedDial)
		return
	}
	// Asked after the dial: a target started again since then drops this connection.
	if f.Verify != nil {
		vctx, done := context.WithTimeout(ctx, m.t.dial)
		err := f.Verify(vctx)
		done()
		if err != nil {
			closeQuietly(up)
			m.refuseLater(p, c, failedDial)
			return
		}
	}
	tcp, ok := up.(*net.TCPConn)
	if !ok || !m.dialled(c, tcp) { // not one byte goes to the old target
		closeQuietly(up)
		return
	}

	var first time.Duration
	if f.Database {
		first = m.t.firstByte
	}
	if f.Greet == nil {
		m.relay(p, c, client, tcp, first, f.Database, nil)
		return
	}
	if !m.greet(ctx, p, c, f, tcp) {
		return
	}
	// The deadline greet set is the one for the whole start, so no first byte is timed.
	s := &tlsStart{done: func() {
		m.shook(c)
		_ = c.raw.SetDeadline(time.Time{})
		_ = tcp.SetDeadline(time.Time{})
	}}
	m.relay(p, c, client, tcp, 0, true, s)
	if !s.over.Load() {
		m.shook(c)
		m.refuseLater(p, c, failedHandshake)
	}
}

// greet runs f.Greet under the handshake's deadline, which stays set.
func (m *Manager) greet(ctx context.Context, p *port, c *conn, f Forward, up *net.TCPConn) bool {
	end := time.Now().Add(m.t.handshake)
	if c.raw.SetDeadline(end) != nil || up.SetDeadline(end) != nil {
		return false
	}
	gctx, done := context.WithTimeout(ctx, m.t.handshake)
	err := f.Greet(gctx, c.raw, up)
	done()
	if err != nil {
		m.shook(c)
		m.refuseLater(p, c, failedHandshake)
		return false
	}
	return true
}

// relay copies both ways until both have ended. One side's end of data is passed on as an
// end of writing, and the other direction goes on; an error ends both. Nothing is closed
// here: finish does, after the last bytes have left.
//
// On a database port the server's end is the end of the connection: a place could otherwise
// be held with nothing at the other end. What the server sent is in the client's socket by
// then, and finish waits until it has left. On an app's port half-open is the app's business.
func (m *Manager) relay(p *port, c *conn, client, up net.Conn, first time.Duration, database bool, s *tlsStart) {
	var fromClient, fromServer func([]byte)
	var over *atomic.Bool
	stop := func() {
		_ = client.SetDeadline(time.Unix(1, 0))
		_ = up.SetDeadline(time.Unix(1, 0))
	}
	if s != nil {
		fromClient, fromServer, over = s.fromClient, s.fromServer, &s.over
		stop = func() { s.stop(client, up) }
	}
	var wg sync.WaitGroup
	one := func(dst, src net.Conn, g *pace, first time.Duration, see func([]byte), whole *atomic.Bool) {
		defer m.recovered(p)
		ok := false
		defer func() {
			if !ok {
				stop()
			}
		}()
		if err := m.copy(dst, src, g, first, see, whole); !errors.Is(err, io.EOF) {
			return
		}
		if w, can := dst.(interface{ CloseWrite() error }); can {
			ok = w.CloseWrite() == nil
		}
	}
	wg.Go(func() {
		one(client, up, &pace{m: m, c: c}, 0, fromServer, over)
		if database {
			stop()
		}
	})
	one(up, client, &pace{m: m, c: c, upload: true}, first, fromClient, nil)
	wg.Wait()
}

// copy moves bytes from src to dst until a read or a write fails. first, when set, is how
// long src may take for its first byte. see, when set, is shown the bytes before they go.
// Until whole, when set, is true, src is read with the large buffer: an answer of MySQL's
// is more than the small one, and what the client sends must not fall inside it.
func (m *Manager) copy(dst, src net.Conn, g *pace, first time.Duration, see func([]byte), whole *atomic.Bool) error {
	if first > 0 {
		if err := src.SetReadDeadline(time.Now().Add(first)); err != nil {
			return err
		}
	}
	small := make([]byte, idleRead)
	var large *[busyRead]byte
	defer func() {
		if large != nil {
			busyReads.Put(large)
		}
	}()
	buf := small
	if whole != nil {
		large = busyReads.Get().(*[busyRead]byte)
		buf = large[:]
	}
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if first > 0 {
				first = 0
				if err := src.SetReadDeadline(time.Time{}); err != nil {
					return err
				}
			}
			if see != nil {
				see(buf[:n])
			}
			if _, err := dst.Write(buf[:n]); err != nil {
				return err
			}
			g.add(n)
		}
		if err != nil {
			return err
		}
		switch {
		case whole != nil && !whole.Load():
		case large == nil && n == len(small):
			large = busyReads.Get().(*[busyRead]byte)
			buf = large[:]
		case large != nil && n < len(small):
			busyReads.Put(large)
			large, buf = nil, small
		}
	}
}
