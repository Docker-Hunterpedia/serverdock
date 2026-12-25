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
// headers show that the handshake is over: the client sent a whole record of application
// data, and the server sent application data after that. The client's record counts only
//
//   - when the server has spoken since the client's last handshake record, or
//   - when its header came after the server's Finished of TLS 1.2, which is a handshake
//     record right after the server's own change of cipher spec, with no handshake record
//     of the client in between. In a resumed session the client speaks last, so there only
//     this holds.
//
// TLS 1.3 also sends the client's part of the handshake as application data (MySQL asks for
// a certificate, so that is two records), and a server throws away early data it did not
// offer. Neither gets an answer. A server of TLS 1.3 that asks for a second hello can look
// as if it had sent a Finished, so that mark ends nothing by itself. Only the 5-byte headers
// are read, and nothing is kept.

const (
	recordCipher    = 20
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
	late           bool // the client's current record began after the server's Finished
	sent           bool // the client's application data passed, after an answer
	changed        bool // the server's last record changed its cipher, and the client sent none since
	finished       bool // the server sent its Finished of TLS 1.2
}

// fromClient sees what the client sent, before the server gets it.
func (s *tlsStart) fromClient(b []byte) {
	if s.over.Load() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A handshake record counts from its header and again from its end: what the server
	// says in between cannot be its answer.
	handshake := func(kind byte) {
		if kind == recordHandshake {
			s.answered, s.sent, s.changed = false, false, false
		}
	}
	s.client.scan(b, func(kind byte) {
		s.late = s.finished
		handshake(kind)
	}, func(kind byte) {
		handshake(kind)
		if kind == recordData && (s.answered || s.late) {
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
		s.finished = s.finished || s.changed && kind == recordHandshake
		s.changed = kind == recordCipher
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
