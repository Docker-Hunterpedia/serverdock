//go:build integration

package databases

// The start of a MySQL connection through the forwarder, against the real image. MySQL sets
// no time on the TLS handshake inside its protocol, so the forwarder does: what a client
// that wants to hold a place can send is ended after 10 s, a slow one is not, and a signed-in
// one may be idle for as long as it likes.

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"
)

// askForTLS connects and asks for TLS inside MySQL's protocol.
func askForTLS(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Error(err)
		return nil
	}
	_ = c.SetDeadline(time.Now().Add(time.Minute))
	if greeting, _, err := myPacket(c); err != nil || greeting[0] != 10 {
		t.Error(greeting, err)
		return nil
	}
	req := make([]byte, 36)
	req[0], req[3] = 32, 1
	binary.LittleEndian.PutUint32(req[4:], 0x800|0x200|0x8000|0x80000) // TLS, protocol 4.1, its sign-in
	binary.LittleEndian.PutUint32(req[8:], 1<<24)
	req[12] = 45
	if _, err := c.Write(req); err != nil {
		t.Error(err)
		return nil
	}
	return c
}

// gated is what a client's TLS writes through: each write may be delayed, and everything
// after the first record of application data dropped.
type gated struct {
	net.Conn
	delay   time.Duration
	stop    bool
	stopped bool
}

func (g *gated) Write(b []byte) (int, error) {
	n := len(b)
	if g.stopped {
		return n, nil
	}
	if g.stop {
		for i := 0; i+5 <= len(b); {
			end := i + 5 + int(binary.BigEndian.Uint16(b[i+3:]))
			if b[i] == 23 {
				b, g.stopped = b[:end], true
				break
			}
			i = end
		}
	}
	time.Sleep(g.delay)
	_, err := g.Conn.Write(b)
	return n, err
}

// helloOf is the first record a client of this TLS version sends.
func helloOf(version uint16) []byte {
	a, b := net.Pipe()
	go func() {
		_ = tls.Client(a, &tls.Config{InsecureSkipVerify: true, MinVersion: version, MaxVersion: version}).Handshake()
	}()
	h := make([]byte, 5)
	_, _ = io.ReadFull(b, h)
	h = append(h, make([]byte, binary.BigEndian.Uint16(h[3:]))...)
	_, _ = io.ReadFull(b, h[5:])
	b.Close()
	return h
}

// withEarlyData adds an empty early_data extension to a ClientHello, after which a server
// throws away the records it cannot read.
func withEarlyData(hello []byte) []byte {
	h := append([]byte(nil), hello...)
	p := 5 + 4 + 2 + 32
	p += 1 + int(h[p])
	p += 2 + int(binary.BigEndian.Uint16(h[p:]))
	p += 1 + int(h[p]) // where the extensions' length is
	h = append(h, 0, 42, 0, 0)
	binary.BigEndian.PutUint16(h[p:], binary.BigEndian.Uint16(h[p:])+4)
	binary.BigEndian.PutUint16(h[3:], binary.BigEndian.Uint16(h[3:])+4)
	n := int(h[6])<<16 | int(h[7])<<8 | int(h[8]) + 4
	h[6], h[7], h[8] = byte(n>>16), byte(n>>8), byte(n)
	return h
}

// hostIsSeenAs is the address a connection of this host to the gateway comes from, which
// need not be the gateway's: a host may rewrite it.
func hostIsSeenAs(t *testing.T, gateway string) string {
	t.Helper()
	l, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := net.Dial("tcp", net.JoinHostPort(gateway, strconv.Itoa(l.Addr().(*net.TCPAddr).Port)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	return got.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap().String() + "/32"
}

// signedIn signs in over TLS that is already up, as mySignIn does after its own.
func signedIn(c net.Conn, user, password string) (*mySession, error) {
	s := &mySession{c: c, seq: 2}
	answer := make([]byte, 32) // matches nothing stored, so the password is asked for
	hello := binary.LittleEndian.AppendUint32(nil, myLongPassword|myProtocol41|mySSL|mySecureConnection|myPluginAuth)
	hello = append(binary.LittleEndian.AppendUint32(hello, 1<<20), 45)
	hello = append(append(hello, make([]byte, 23)...), user...)
	hello = append(append(hello, 0, byte(len(answer))), answer...)
	if err := mySend(c, s.seq, append(append(hello, myPlugin...), 0)); err != nil {
		return nil, err
	}
	for range 4 {
		p, err := s.read()
		switch {
		case err != nil:
			return nil, err
		case p[0] == 0x00:
			return s, nil
		case p[0] == 0xfe:
			err = mySend(c, s.seq, answer)
		case len(p) == 2 && p[0] == 0x01 && p[1] == 0x04:
			err = mySend(c, s.seq, append([]byte(password), 0))
		default:
			return nil, errUnclear
		}
		if err != nil {
			return nil, err
		}
	}
	return nil, errUnclear
}

// resumedAndIdle signs in twice with one session cache, leaves the second connection, whose
// TLS session is the first's, idle for longer than the limit of its start, and uses it.
func resumedAndIdle(t *testing.T, addr, name, password string, version uint16) {
	config := &tls.Config{InsecureSkipVerify: true, MinVersion: version, MaxVersion: version, ClientSessionCache: tls.NewLRUClientSessionCache(1)}
	ping := func(s *mySession) error {
		if err := mySend(s.c, 0, []byte{0x0e}); err != nil {
			return err
		}
		p, err := s.read()
		if err == nil && p[0] != 0x00 {
			err = errUnclear
		}
		return err
	}
	for i := range 2 {
		c := askForTLS(t, addr)
		if c == nil {
			return
		}
		defer c.Close()
		secured := tls.Client(c, config)
		s, err := signedIn(secured, "app", password)
		if err == nil {
			err = ping(s) // a TLS 1.3 session ticket is taken in while reading
		}
		if err != nil {
			t.Error(name, "sign-in", i+1, err)
			return
		}
		if i == 0 {
			continue
		}
		if !secured.ConnectionState().DidResume {
			t.Error(name, "the session was not resumed")
		}
		time.Sleep(12 * time.Second)
		if err := ping(s); err != nil {
			t.Error(name, "an idle resumed connection was cut:", err)
		}
	}
}

func startOfMySQL(t *testing.T, addr, password string) {
	t.Helper()
	bogus := append([]byte{23, 3, 3, 0, 40}, make([]byte, 40)...)
	// ended reads until the connection is closed and says how long that took.
	ended := func(c net.Conn, since time.Time) time.Duration {
		_, _ = io.Copy(io.Discard, c)
		return time.Since(since)
	}
	held := map[string]func(net.Conn){
		"silent after the request": func(net.Conn) {},
		"part of a record":         func(c net.Conn) { _, _ = c.Write(helloOf(tls.VersionTLS13)[:40]) },
		"one byte every 3 s": func(c net.Conn) {
			go func() {
				for _, b := range helloOf(tls.VersionTLS13) {
					if _, err := c.Write([]byte{b}); err != nil {
						return
					}
					time.Sleep(3 * time.Second)
				}
			}()
		},
		"TLS 1.3 stopped after the certificate": func(c net.Conn) {
			g := &gated{Conn: c, stop: true}
			if err := tls.Client(g, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13}).Handshake(); err != nil || !g.stopped {
				t.Error("no certificate record:", err)
			}
		},
		"early data": func(c net.Conn) {
			_, _ = c.Write(append(withEarlyData(helloOf(tls.VersionTLS13)), bogus...))
		},
	}
	// Two at a time: an address may have no more unfinished.
	places := make(chan struct{}, 2)
	var wg sync.WaitGroup
	for name, send := range held {
		places <- struct{}{}
		wg.Go(func() {
			defer func() { <-places }()
			c := askForTLS(t, addr)
			if c == nil {
				return
			}
			defer c.Close()
			since := time.Now()
			send(c)
			if d := ended(c, since); d < 8*time.Second || d > 15*time.Second {
				t.Error(name, "ended after", d)
			}
		})
	}
	wg.Wait()
	time.Sleep(time.Second) // the places come back once the connections have drained

	for name, v := range map[string]uint16{"TLS 1.2": tls.VersionTLS12, "TLS 1.3": tls.VersionTLS13} {
		resumedAndIdle(t, addr, name, password, v)
		// The server ends this one, and does not wait for the limit.
		if c := askForTLS(t, addr); c != nil {
			since := time.Now()
			_, _ = c.Write(append(helloOf(v), bogus...))
			answered := make([]byte, 1)
			_, _ = io.ReadFull(c, answered)
			_ = c.(*net.TCPConn).CloseWrite()
			if d := ended(c, since); d > 5*time.Second {
				t.Error(name, "data too early ended after", d)
			}
			c.Close()
		}
		// Really slow, and within the limit: the server answers its sign-in.
		c := askForTLS(t, addr)
		if c == nil {
			continue
		}
		s := tls.Client(&gated{Conn: c, delay: 2500 * time.Millisecond}, &tls.Config{InsecureSkipVerify: true, MinVersion: v, MaxVersion: v})
		since := time.Now()
		ctx, done := context.WithTimeout(context.Background(), time.Minute)
		if err := s.HandshakeContext(ctx); err != nil {
			t.Error(name, "slow handshake:", err)
		}
		done()
		login := []byte{0, 0, 0, 2}
		login = binary.LittleEndian.AppendUint32(login, 0x800|0x200|0x8000|0x80000)
		login = append(login, 0, 0, 0, 1, 45)
		login = append(login, make([]byte, 23)...)
		login = append(login, "nobody\x00\x00mysql_native_password\x00"...)
		login[0] = byte(len(login) - 4)
		_, _ = s.Write(login)
		if n, err := s.Read(make([]byte, 64)); n == 0 {
			t.Error(name, "slow client got no answer after", time.Since(since), err)
		}
		c.Close()
	}
}
