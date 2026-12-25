package portca

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

var testNames = []string{"db.example.com"}

// pair is a TCP pair on loopback: a pipe would not buffer what a client sends early.
func pair(t *testing.T) (client, server net.Conn) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	client, err = net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	server, err = l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []net.Conn{client, server} {
		c.SetDeadline(time.Now().Add(10 * time.Second))
		t.Cleanup(func() { c.Close() })
	}
	return client, server
}

type shaken struct {
	got string // what the database's side would be sent
	err error
}

// accept runs a handshake and reads what comes through it.
func accept(t *testing.T, h Handshake, server net.Conn) <-chan shaken {
	t.Helper()
	out := make(chan shaken, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		c, err := h(ctx, server)
		if err != nil {
			server.Close()
			out <- shaken{err: err}
			return
		}
		b := make([]byte, 5)
		_, err = io.ReadFull(c, b)
		out <- shaken{got: string(b), err: err}
	}()
	return out
}

func clientConfig(t *testing.T, ca *CA, alpn ...string) *tls.Config {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca.CertPEM()) {
		t.Fatal("no CA")
	}
	return &tls.Config{RootCAs: roots, ServerName: testNames[0], NextProtos: alpn}
}

func req(code uint32) []byte {
	return binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 8), code)
}

func secured(client net.Conn, cfg *tls.Config) error {
	s := tls.Client(client, cfg)
	if err := s.Handshake(); err != nil {
		return err
	}
	_, err := s.Write([]byte("hello"))
	return err
}

func readByte(t *testing.T, c net.Conn) byte {
	t.Helper()
	var b [1]byte
	if _, err := io.ReadFull(c, b[:]); err != nil {
		t.Fatal(err)
	}
	return b[0]
}

func TestPostgresHandshakes(t *testing.T) {
	ca, _ := newCA(t)
	h, err := ca.Postgres(testNames)
	if err != nil {
		t.Fatal(err)
	}
	for name, steps := range map[string][]uint32{
		"SSLRequest":               {sslRequest},
		"GSS, then SSLRequest":     {gssEncRequest, sslRequest},
		"direct TLS of version 17": nil,
	} {
		client, server := pair(t)
		done := accept(t, h, server)
		for _, code := range steps {
			client.Write(req(code))
			if got, want := readByte(t, client), map[uint32]byte{sslRequest: 'S', gssEncRequest: 'N'}[code]; got != want {
				t.Fatal(name, string(got))
			}
		}
		if err := secured(client, clientConfig(t, ca, alpnPostgres)); err != nil {
			t.Fatal(name, err)
		}
		if r := <-done; r.got != "hello" {
			t.Error(name, r)
		}
	}
	// libpq 16 sends no protocol name after an SSLRequest.
	client, server := pair(t)
	done := accept(t, h, server)
	client.Write(req(sslRequest))
	readByte(t, client)
	if err := secured(client, clientConfig(t, ca)); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.got != "hello" {
		t.Error(r)
	}
}

func TestPostgresRefusals(t *testing.T) {
	ca, _ := newCA(t)
	h, err := ca.Postgres(testNames)
	if err != nil {
		t.Fatal(err)
	}
	startup := append(binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 18), 3<<16), "user\x00app\x00\x00"...)
	cancel := append(binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 16), 80877102), make([]byte, 8)...)
	for name, c := range map[string]struct {
		send   []byte
		answer string // all the client may be told
	}{
		"a startup message without TLS": {startup, ""},
		"a cancel without TLS":          {cancel, ""},
		"bytes behind the SSLRequest":   {append(req(sslRequest), startup...), ""},
		"bytes behind the GSS request":  {append(req(gssEncRequest), req(sslRequest)...), ""},
		"GSS twice":                     {req(gssEncRequest), "N"},
		"another request":               {req(1234), ""},
		"another length":                {[]byte{0, 0, 0, 9, 4, 210, 22, 47, 0}, ""},
		"an HTTP request":               {[]byte("GET / HTTP/1.1\r\n\r\n"), ""},
		"cut off":                       {[]byte{0, 0, 0}, ""},
	} {
		client, server := pair(t)
		done := accept(t, h, server)
		client.Write(c.send)
		var told []byte
		if c.answer != "" {
			told = append(told, readByte(t, client))
			client.Write(c.send) // the second
		}
		client.(*net.TCPConn).CloseWrite()
		if r := <-done; r.err == nil || r.got != "" {
			t.Error(name, r)
		}
		rest, _ := io.ReadAll(client)
		if string(append(told, rest...)) != c.answer {
			t.Errorf("%s: the client was told %q", name, append(told, rest...))
		}
	}
	// Plaintext after the 'S' is not passed on either.
	client, server := pair(t)
	done := accept(t, h, server)
	client.Write(req(sslRequest))
	readByte(t, client)
	client.Write(startup)
	client.(*net.TCPConn).CloseWrite()
	if r := <-done; r.err == nil || r.got != "" {
		t.Error("plaintext after S:", r)
	}
	// Direct TLS without the protocol's name is another protocol's connection.
	for _, alpn := range [][]string{nil, {"http/1.1"}} {
		client, server := pair(t)
		done := accept(t, h, server)
		_ = secured(client, clientConfig(t, ca, alpn...))
		if r := <-done; r.err == nil || r.got != "" {
			t.Error("direct TLS with", alpn, r)
		}
	}
}

func TestTLSFromTheFirstByte(t *testing.T) {
	ca, _ := newCA(t)
	h, err := ca.TLS(testNames)
	if err != nil {
		t.Fatal(err)
	}
	client, server := pair(t)
	done := accept(t, h, server)
	if err := secured(client, clientConfig(t, ca)); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.got != "hello" {
		t.Error(r)
	}
	for name, send := range map[string][]byte{"redis": []byte("*1\r\n$4\r\nPING\r\n"), "postgres": req(sslRequest), "mongodb": bytes.Repeat([]byte{1}, 64)} {
		client, server := pair(t)
		done := accept(t, h, server)
		client.Write(send)
		client.(*net.TCPConn).CloseWrite()
		if r := <-done; r.err == nil || r.got != "" {
			t.Error(name, "in plain text:", r)
		}
	}
	// Nothing older than TLS 1.2, and a client that checks the name or the CA says no.
	other, _ := newCA(t)
	for name, change := range map[string]func(*tls.Config){
		"TLS 1.1":      func(c *tls.Config) { c.MinVersion, c.MaxVersion = tls.VersionTLS10, tls.VersionTLS11 },
		"another name": func(c *tls.Config) { c.ServerName = "other.example.com" },
		"another CA":   func(c *tls.Config) { c.RootCAs = clientConfig(t, other).RootCAs },
	} {
		cfg := clientConfig(t, ca)
		change(cfg)
		client, server := pair(t)
		done := accept(t, h, server)
		if err := secured(client, cfg); err == nil {
			t.Error(name, "was accepted by the client")
		}
		client.Close()
		if r := <-done; r.err == nil {
			t.Error(name, r)
		}
	}
}

// Whatever a client starts with, nothing gets through without TLS and nothing but the
// answers S and N is said to it in plain text. (A finished handshake needs a peer that
// answers, so no input alone can pass.)
func FuzzPostgresFirstBytes(f *testing.F) {
	ca, _ := newCA(f)
	cfg, err := ca.config(testNames)
	if err != nil {
		f.Fatal(err)
	}
	cfg.NextProtos = []string{alpnPostgres}
	f.Add(req(sslRequest))
	f.Add(req(gssEncRequest))
	f.Add(append(req(gssEncRequest), req(sslRequest)...))
	f.Add([]byte{0x16, 3, 1, 0, 5, 1, 0, 0, 1, 0})
	f.Add([]byte{0, 0, 0, 8})
	f.Fuzz(func(t *testing.T, data []byte) {
		c := &scripted{in: bytes.NewReader(data)}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		got, err := postgres(ctx, c, cfg)
		if err == nil || got != nil {
			t.Fatalf("%x passed", data)
		}
		out := c.out.Bytes()
		for len(out) > 0 && (out[0] == 'N' || out[0] == 'S') {
			out = out[1:]
		}
		// Past them only TLS records: a handshake (0x16) or an alert (0x15).
		if len(out) > 0 && out[0] != 0x16 && out[0] != 0x15 {
			t.Fatalf("%x: told %q", data, c.out.Bytes())
		}
	})
}

// scripted is a connection that sends what it holds and ends.
type scripted struct {
	net.Conn
	in  *bytes.Reader
	out bytes.Buffer
}

func (s *scripted) Read(p []byte) (int, error)  { return s.in.Read(p) }
func (s *scripted) Write(p []byte) (int, error) { return s.out.Write(p) }
func (s *scripted) Close() error                { return nil }
func (s *scripted) SetDeadline(time.Time) error { return nil }
func (s *scripted) SetReadDeadline(time.Time) error {
	return nil
}
func (s *scripted) SetWriteDeadline(time.Time) error { return nil }
func (s *scripted) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (s *scripted) RemoteAddr() net.Addr             { return &net.TCPAddr{} }

// A client that says nothing ends with the context, whatever deadline the socket had.
func TestPostgresEndsWithTheContext(t *testing.T) {
	ca, _ := newCA(t)
	h, err := ca.Postgres(testNames)
	if err != nil {
		t.Fatal(err)
	}
	for name, ctx := range map[string]func() (context.Context, context.CancelFunc){
		"a deadline": func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 100*time.Millisecond)
		},
		"a cancel": func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(100*time.Millisecond, cancel)
			return ctx, cancel
		},
	} {
		_, server := pair(t)
		c, cancel := ctx()
		start := time.Now()
		if _, err := h(c, server); err == nil || time.Since(start) > 3*time.Second {
			t.Error(name, err, time.Since(start))
		}
		cancel()
	}
}
