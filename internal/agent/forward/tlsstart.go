package forward

import (
	"encoding/binary"
	"sync"
	"sync/atomic"
	"time"
)

// After f.Greet the TLS handshake is between the client and the server, and MySQL sets no
// time on it: a client that stops inside it is held for ever. So the connection keeps its
// place among the unfinished handshakes, and the deadline of its start, until the record
// headers show that the handshake is over:
//
//   - the client sent a whole record of application data, after the server had answered its
//     last handshake record, and
//   - the server sent application data after that.
//
// TLS 1.3 also sends the client's part of the handshake as application data (MySQL asks for
// a certificate, so that is two records), and a server throws away early data it did not
// offer. Neither gets an answer. Only the 5-byte headers are read, and nothing is kept.

const (
	recordHandshake = 22
	recordData      = 23
	recordHeader    = 5
)

// records follows one direction of a TLS connection, from header to header.
type records struct {
	head [recordHeader]byte
	have int // bytes of head
	left int // bytes of the record still to come
}

// scan calls begin when a header is complete and end when its record is.
func (r *records) scan(b []byte, begin, end func(kind byte)) {
	for len(b) > 0 {
		if r.have < recordHeader {
			n := copy(r.head[r.have:], b)
			r.have, b = r.have+n, b[n:]
			if r.have < recordHeader {
				return
			}
			r.left = int(binary.BigEndian.Uint16(r.head[3:]))
			begin(r.head[0])
		}
		n := min(r.left, len(b))
		r.left, b = r.left-n, b[n:]
		if r.left == 0 {
			r.have = 0
			end(r.head[0])
		}
	}
}

// tlsStart watches one connection until its handshake is over.
type tlsStart struct {
	over atomic.Bool // the fast path: nothing is looked at any more
	done func()      // gives back the place and lifts the deadline

	mu             sync.Mutex
	stopped        bool // the relay is ending the connection: its deadlines stay
	client, server records
	answered       bool // the server spoke since the client's last handshake record
	sent           bool // the client's application data passed, after an answer
}

// fromClient sees what the client sent, before the server gets it.
func (s *tlsStart) fromClient(b []byte) {
	if s.over.Load() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.client.scan(b, func(kind byte) {
		if kind == recordHandshake {
			s.answered, s.sent = false, false
		}
	}, func(kind byte) {
		if kind == recordData && s.answered {
			s.sent = true
		}
	})
}

// fromServer sees what the server sent, before the client gets it.
func (s *tlsStart) fromServer(b []byte) {
	if s.over.Load() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answered = true
	s.server.scan(b, func(kind byte) {
		if kind == recordData && s.sent && !s.stopped && !s.over.Load() {
			s.over.Store(true)
			s.done()
		}
	}, func(byte) {})
}

// stop ends both directions. A handshake that ends at the same moment lifts nothing.
func (s *tlsStart) stop(client, up interface{ SetDeadline(time.Time) error }) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
	_ = client.SetDeadline(time.Unix(1, 0))
	_ = up.SetDeadline(time.Unix(1, 0))
}
