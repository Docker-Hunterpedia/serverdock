package forward

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync/atomic"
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
		// A resumed TLS 1.2 handshake ends with the client's record, which nothing answers.
		t.Run(name+" a resumed session may be idle", func(t *testing.T) {
			t.Parallel()
			shared := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12, ClientAuth: tls.RequestClientCert}
			m, port := passThrough(t, func(c *net.TCPConn) {
				s := tls.Server(c, shared)
				_, _ = io.Copy(s, s)
			})
			resuming := config.Clone()
			resuming.ClientSessionCache = tls.NewLRUClientSessionCache(1)
			first := tls.Client(open(t, port), resuming)
			signIn(t, first)
			c := tls.Client(open(t, port), resuming)
			signIn(t, c)
			if !c.ConnectionState().DidResume {
				t.Fatal("not resumed")
			}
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
		"early data with a second hello": {answering(retry, flight), func(t *testing.T, c net.Conn) {
			_, _ = c.Write(hello)
			read(t, c, len(retry))
			_, _ = c.Write(append(bytes.Clone(hello), record(recordData, 40)...))
			read(t, c, len(flight))
		}},
		// The second hello is there before the server asks for it, so its answer follows
		// its change of cipher as a Finished does.
		"two hellos at once, then early data": {answering(retry, flight), func(t *testing.T, c net.Conn) {
			_, _ = c.Write(append(bytes.Clone(hello), hello...))
			read(t, c, len(retry)+len(flight))
			_, _ = c.Write(record(recordData, 40))
		}},
		"two hellos at once": {answering(retry, flight), func(_ *testing.T, c net.Conn) {
			_, _ = c.Write(append(bytes.Clone(hello), hello...))
		}},
		"the second hello's header sent early": {answering(retry, flight), func(t *testing.T, c net.Conn) {
			_, _ = c.Write(append(bytes.Clone(hello), hello[:recordHeader]...))
			read(t, c, len(retry))
			_, _ = c.Write(append(bytes.Clone(hello[recordHeader:]), record(recordData, 40)...))
			read(t, c, len(flight))
			_, _ = c.Write(record(recordData, 40))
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

// The server's end is the end of a database connection, and what the server had sent still
// reaches the client, however late it reads. An app's port stays half-open for as long as
// the app likes.
func TestAServerThatEndedDoesNotKeepADatabaseClient(t *testing.T) {
	forwarded := func(t *testing.T, kind string, serve func(*net.TCPConn)) (*Manager, *net.TCPConn) {
		t.Helper()
		g := newTarget(t, serve)
		m, port := rig(t, Options{}), freePort(t)
		// Longer than the test waits: no deadline of the start is what ends these.
		m.t.handshake, m.t.firstByte = time.Minute, time.Minute
		f := plain(port, g.addr, one32)
		switch kind {
		case "handshake":
			f.Database, f.Handshake = true, func(_ context.Context, c net.Conn) (net.Conn, error) { return c, nil }
		case "greet":
			f.Database, f.Greet = true, func(context.Context, net.Conn, net.Conn) error { return nil }
		}
		apply(t, m, Config{Forwards: []Forward{f}})
		c := open(t, port)
		_, _ = c.Write([]byte("x"))
		return m, c
	}
	gone := func(m *Manager) func() bool { return func() bool { return m.Stats()[0].Active == 0 } }
	for _, kind := range []string{"handshake", "greet"} {
		for _, size := range []int{16 << 10, 4 << 20} {
			t.Run(kind+" all of "+strconv.Itoa(size)+" bytes reach a slow reader", func(t *testing.T) {
				t.Parallel()
				sent := bytes.Repeat([]byte("0123456789abcdef"), size/16)
				m, c := forwarded(t, kind, func(s *net.TCPConn) {
					_, _ = s.Read(make([]byte, 1))
					_, _ = s.Write(sent)
				})
				time.Sleep(time.Second)
				if got, err := io.ReadAll(c); err != nil || !bytes.Equal(got, sent) {
					t.Fatal(len(got), err)
				}
				// It says nothing and does not close.
				eventually(t, "the place to come back", gone(m))
			})
		}
	}
	// The server ends its writing after the first byte and goes on reading.
	halfClosed := func(got chan<- string) func(*net.TCPConn) {
		return func(s *net.TCPConn) {
			_, _ = io.ReadFull(s, make([]byte, 1))
			_ = s.CloseWrite()
			b, _ := io.ReadAll(s)
			got <- string(b)
		}
	}
	for _, kind := range []string{"handshake", "greet", "app"} {
		t.Run(kind+" half-closed by the server", func(t *testing.T) {
			t.Parallel()
			got := make(chan string, 1)
			m, c := forwarded(t, kind, halfClosed(got))
			if _, err := io.ReadAll(c); err != nil {
				t.Fatal(err)
			}
			if kind != "app" {
				eventually(t, "the place to come back", gone(m))
				if s := <-got; s != "" {
					t.Fatalf("the server got %q", s)
				}
				return
			}
			time.Sleep(500 * time.Millisecond)
			_, _ = c.Write([]byte("late"))
			if m.Stats()[0].Active != 1 {
				t.Fatal("an app's connection was cut")
			}
			_ = c.CloseWrite()
			if s := <-got; s != "late" {
				t.Fatalf("the server got %q", s)
			}
		})
	}
	// A client that hello'd and was answered sends what the server cannot read: the alert
	// is application data too, so the start counts as over, and the server ends.
	t.Run("a bad record after the server's answer", func(t *testing.T) {
		t.Parallel()
		m, port := passThrough(t, func(s *net.TCPConn) {
			_, _ = io.ReadFull(s, make([]byte, 205))
			_, _ = s.Write(append(record(22, 90), record(recordData, 30)...))
			_, _ = io.ReadFull(s, make([]byte, 45))
			_, _ = s.Write(record(recordData, 19))
		})
		c := open(t, port)
		_, _ = c.Write(record(recordHandshake, 200))
		_, _ = io.ReadFull(c, make([]byte, 130))
		_, _ = c.Write(record(recordData, 40))
		eventually(t, "the place to come back", gone(m))
	})
	// The server gives up on a client that never signs in.
	t.Run("TLS done and no sign-in", func(t *testing.T) {
		t.Parallel()
		cert := selfSigned(t)
		m, port := passThrough(t, func(c *net.TCPConn) {
			s := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
			if s.Handshake() == nil {
				time.Sleep(200 * time.Millisecond)
			}
		})
		c := tls.Client(open(t, port), &tls.Config{InsecureSkipVerify: true})
		if err := c.Handshake(); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the place to come back", gone(m))
	})
}

// MySQL's answer to a hello is more than the small buffer. Read in two, a record of the
// client's could count between the halves, and the second half as the server's reply.
func TestTheServersAnswerIsReadWhole(t *testing.T) {
	m := rig(t, Options{})
	var over atomic.Bool
	from, src := net.Pipe()
	dst, to := net.Pipe()
	go func() { _, _ = io.Copy(io.Discard, to) }()
	var reads []int
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = m.copy(dst, src, &pace{m: m, c: &conn{}}, 0, func(b []byte) { reads = append(reads, len(b)) }, &over)
		dst.Close()
	}()
	answer := make([]byte, 2300)
	// Something short first, as a change of cipher: it does not give the large buffer back.
	_, _ = from.Write(answer[:6])
	_, _ = from.Write(answer)
	_, _ = from.Write(answer)
	over.Store(true)
	// After the start a short read gives the large buffer back, as on any connection.
	_, _ = from.Write(answer[:100])
	_, _ = from.Write(answer)
	from.Close()
	<-done
	if want := []int{6, 2300, 2300, 100, idleRead, 2300 - idleRead}; !slices.Equal(reads, want) {
		t.Fatal(reads)
	}
}

// The relay is ending the connection while the server's last record completes the start: its
// deadlines must stay.
func TestAStartThatEndsWhileTheRelayStopsLiftsNothing(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		done := 0
		s := &tlsStart{done: func() { done++ }}
		s.fromServer(record(recordHandshake, 1))
		s.fromClient(record(recordData, 1))
		if stopped {
			a, b := net.Pipe()
			defer a.Close()
			defer b.Close()
			s.stop(a, b)
		}
		s.fromServer(record(recordData, 1))
		if want := map[bool]int{false: 1, true: 0}[stopped]; done != want {
			t.Errorf("stopped %v: done %d times", stopped, done)
		}
	}
}
