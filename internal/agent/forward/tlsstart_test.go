package forward

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"
)

// record is a TLS record of the given type with n bytes in it.
func record(kind byte, n int) []byte {
	r := []byte{kind, 3, 3, byte(n >> 8), byte(n)}
	return append(r, make([]byte, n)...)
}

func TestRecordsAreFollowedAcrossAnySplit(t *testing.T) {
	stream := bytes.Join([][]byte{record(22, 300), record(20, 1), record(23, 0), record(23, 700), record(21, 2)}, nil)
	for _, step := range []int{1, 3, 5, 7, 301, len(stream)} {
		var r records
		var begun, ended []byte
		for b := stream; len(b) > 0; b = b[min(step, len(b)):] {
			r.scan(b[:min(step, len(b))], func(k byte) { begun = append(begun, k) }, func(k byte) { ended = append(ended, k) })
		}
		if want := []byte{22, 20, 23, 23, 21}; !bytes.Equal(begun, want) || !bytes.Equal(ended, want) {
			t.Error(step, begun, ended)
		}
	}
}

const startLimit = 2 * time.Second

// passThrough is a database port whose target takes the client's TLS itself, as MySQL does
// after its request for TLS.
func passThrough(t *testing.T, serve func(*net.TCPConn)) (*Manager, uint16) {
	t.Helper()
	g := newTarget(t, serve)
	m, port := rig(t, Options{}), freePort(t)
	m.t.handshake, m.t.firstByte = startLimit, 300*time.Millisecond
	apply(t, m, Config{Forwards: []Forward{{Proto: TCP, Port: port, Target: g.addr, Database: true,
		Greet: func(context.Context, net.Conn, net.Conn) error { return nil }, Allow: []netip.Prefix{one32}}}})
	return m, port
}

// cutAtTheLimit waits for the forwarder to end c, which must be at the limit of the start.
func cutAtTheLimit(t *testing.T, m *Manager, c net.Conn, since time.Time) {
	t.Helper()
	if _, err := io.Copy(io.Discard, c); err != nil && !closedError(err) {
		t.Fatal("still open: ", err)
	}
	if d := time.Since(since); d < startLimit-200*time.Millisecond || d > startLimit+3*time.Second {
		t.Fatal("ended after ", d)
	}
	eventually(t, "the count", func() bool { return count(m, resultNames[failedHandshake]) == 1 })
}

func closedError(err error) bool {
	ne, ok := err.(net.Error)
	return !ok || !ne.Timeout()
}

// slowed delays each write of a client, and can end them after its first record of
// application data, which in TLS 1.3 is its certificate.
type slowed struct {
	net.Conn
	delay   time.Duration
	stop    bool
	stopped bool
}

func (s *slowed) Write(b []byte) (int, error) {
	n := len(b)
	if s.stopped {
		return n, nil
	}
	if s.stop {
		for i := 0; i+recordHeader <= len(b); {
			end := i + recordHeader + int(binary.BigEndian.Uint16(b[i+3:]))
			if b[i] == recordData {
				b, s.stopped = b[:end], true
				break
			}
			i = end
		}
	}
	time.Sleep(s.delay)
	_, err := s.Conn.Write(b)
	return n, err
}

// signIn sends a line and reads it back, as a client's sign-in and its answer.
func signIn(t *testing.T, c net.Conn) {
	t.Helper()
	if !works(c) {
		t.Fatal("no answer")
	}
}

func TestPassedThroughTLSHasOneLimit(t *testing.T) {
	cert := selfSigned(t)
	server := func(c *net.TCPConn) {
		// As MySQL, it asks for a certificate, which a client need not have.
		s := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12, ClientAuth: tls.RequestClientCert})
		_, _ = io.Copy(s, s)
	}
	for name, v := range map[string]uint16{"TLS 1.2": tls.VersionTLS12, "TLS 1.3": tls.VersionTLS13} {
		config := &tls.Config{InsecureSkipVerify: true, MinVersion: v, MaxVersion: v}
		t.Run(name+" a slow client finishes and may then be idle", func(t *testing.T) {
			t.Parallel()
			m, port := passThrough(t, server)
			c := tls.Client(&slowed{Conn: open(t, port), delay: startLimit / 5}, config)
			signIn(t, c)
			time.Sleep(startLimit + 500*time.Millisecond)
			signIn(t, c)
			if count(m, resultNames[failedHandshake]) != 0 {
				t.Fatal(m.Stats())
			}
		})
		t.Run(name+" data sent too early", func(t *testing.T) {
			t.Parallel()
			m, port := passThrough(t, server)
			var hello bytes.Buffer
			_ = tls.Client(&recorder{w: &hello}, config).Handshake()
			c, since := open(t, port), time.Now()
			_, _ = c.Write(append(hello.Bytes(), record(recordData, 40)...))
			_, _ = io.Copy(io.Discard, c)
			if time.Since(since) > startLimit/2 {
				t.Fatal("the server did not end it")
			}
			eventually(t, "the count", func() bool { return count(m, resultNames[failedHandshake]) == 1 })
		})
	}
	// Its certificate is application data, and the server waits for the rest.
	t.Run("TLS 1.3 stopped after the certificate", func(t *testing.T) {
		t.Parallel()
		m, port := passThrough(t, server)
		raw, since := open(t, port), time.Now()
		s := &slowed{Conn: raw, stop: true}
		if err := tls.Client(s, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13}).Handshake(); err != nil || !s.stopped {
			t.Fatal(err, s.stopped)
		}
		cutAtTheLimit(t, m, raw, since)
	})
}

type recorder struct {
	net.Conn
	w io.Writer
}

func (r *recorder) Write(b []byte) (int, error) { return r.w.Write(b) }
func (r *recorder) Read([]byte) (int, error)    { return 0, io.EOF }

// What a client that wants to hold a place can do, against a server that waits for ever:
// MySQL with its handshake, and with early data it did not offer, which it throws away.
func TestPassedThroughTLSCannotBeHeld(t *testing.T) {
	flight := bytes.Join([][]byte{record(22, 90), record(20, 1), record(recordData, 30), record(recordData, 50)}, nil)
	retry := bytes.Join([][]byte{record(22, 90), record(20, 1)}, nil)
	// answering sends the next of its answers for each record of the handshake, and waits.
	answering := func(answers ...[]byte) func(*net.TCPConn) {
		return func(c *net.TCPConn) {
			h := make([]byte, recordHeader)
			for {
				if _, err := io.ReadFull(c, h); err != nil {
					return
				}
				if _, err := io.CopyN(io.Discard, c, int64(binary.BigEndian.Uint16(h[3:]))); err != nil {
					return
				}
				if h[0] == recordHandshake && len(answers) > 0 {
					_, _ = c.Write(answers[0])
					answers = answers[1:]
				}
			}
		}
	}
	// late answers the hello, and sends one more record a moment later.
	late := func(then []byte) func(*net.TCPConn) {
		return func(c *net.TCPConn) {
			if _, err := io.ReadFull(c, make([]byte, 205)); err != nil {
				return
			}
			_, _ = c.Write(record(22, 90))
			time.Sleep(startLimit / 4)
			_, _ = c.Write(then)
			_, _ = io.Copy(io.Discard, c)
		}
	}
	hello := record(recordHandshake, 200)
	read := func(t *testing.T, c net.Conn, n int) {
		if _, err := io.ReadFull(c, make([]byte, n)); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		server func(*net.TCPConn)
		client func(*testing.T, net.Conn)
	}{
		"silent after the request for TLS": {answering(), func(*testing.T, net.Conn) {}},
		"part of a record":                 {answering(), func(_ *testing.T, c net.Conn) { _, _ = c.Write(hello[:40]) }},
		"one byte at a time": {answering(flight), func(_ *testing.T, c net.Conn) {
			go func() {
				for _, b := range hello {
					if _, err := c.Write([]byte{b}); err != nil {
						return
					}
					time.Sleep(startLimit / 4)
				}
			}()
		}},
		"early data with the hello": {answering(flight), func(_ *testing.T, c net.Conn) {
			_, _ = c.Write(append(bytes.Clone(hello), record(recordData, 40)...))
		}},
		"early data after the answer": {answering(flight), func(t *testing.T, c net.Conn) {
			_, _ = c.Write(hello)
			read(t, c, len(flight))
			_, _ = c.Write(record(recordData, 40))
		}},
		"early data around a second hello": {answering(retry, flight), func(t *testing.T, c net.Conn) {
			_, _ = c.Write(hello)
			read(t, c, len(retry))
			_, _ = c.Write(append(record(recordData, 40), hello...))
			read(t, c, len(flight))
		}},
		"the server says more, but no data": {late(record(20, 1)), func(t *testing.T, c net.Conn) {
			_, _ = c.Write(hello)
			read(t, c, 95)
			_, _ = c.Write(record(recordData, 40))
		}},
		"data from the server after part of the client's": {late(record(recordData, 40)), func(t *testing.T, c net.Conn) {
			_, _ = c.Write(hello)
			read(t, c, 95)
			_, _ = c.Write(record(recordData, 400)[:40])
		}},
		"part of a record of data": {answering(flight), func(t *testing.T, c net.Conn) {
			_, _ = c.Write(hello)
			read(t, c, len(flight))
			_, _ = c.Write(record(recordData, 400)[:40])
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, port := passThrough(t, tc.server)
			c, since := open(t, port), time.Now()
			tc.client(t, c)
			cutAtTheLimit(t, m, c, since)
		})
	}
}

// An unfinished start counts among the two an address may have, until it is finished.
func TestPassedThroughTLSKeepsItsPlaceUntilDone(t *testing.T) {
	m, port := passThrough(t, echo)
	hello, data := record(recordHandshake, 4), record(recordData, 4)
	send := func(c net.Conn, r []byte) {
		_, _ = c.Write(r)
		if _, err := io.ReadFull(c, make([]byte, len(r))); err != nil {
			t.Fatal(err)
		}
	}
	a, b := open(t, port), open(t, port)
	send(a, hello)
	send(b, hello)
	if !closed(open(t, port)) || count(m, "limit") != 1 {
		t.Fatal("the place was given back with the request", m.Stats())
	}
	send(a, data)
	eventually(t, "a free place", func() bool { return works(open(t, port)) })
}
