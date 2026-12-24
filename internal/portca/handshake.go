package portca

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"time"
)

// Handshake ends TLS on a connection a forwarder accepted (forward.Forward.Handshake). The
// caller sets the connection's deadline. What it returns carries what the client sent inside
// TLS and nothing else: no byte read before the handshake reaches the database.
type Handshake = func(ctx context.Context, c net.Conn) (net.Conn, error)

// TLS is for the engines whose clients begin with TLS: Redis, MongoDB, ClickHouse.
func (c *CA) TLS(names []string) (Handshake, error) {
	cfg, err := c.config(names)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, conn net.Conn) (net.Conn, error) { return serve(ctx, conn, cfg) }, nil
}

func (c *CA) config(names []string) (*tls.Config, error) {
	l, err := c.leaf(names)
	if err != nil {
		return nil, err
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: l.get}, nil
}

// serve returns a nil interface on failure, never a nil *tls.Conn inside one.
func serve(ctx context.Context, conn net.Conn, cfg *tls.Config) (net.Conn, error) {
	s := tls.Server(conn, cfg)
	if err := s.HandshakeContext(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// The request codes of the Postgres protocol (libpq/pqcomm.h).
const (
	sslRequest    = 80877103
	gssEncRequest = 80877104
)

const alpnPostgres = "postgresql"

var errNotTLS = errors.New("portca: the client did not ask for TLS")

// Postgres answers the SSLRequest and ends TLS, and takes the direct TLS of libpq 17. It
// says no to GSS encryption. Everything else is refused: a startup message or a cancel
// request without TLS, and bytes sent before the handshake.
func (c *CA) Postgres(names []string) (Handshake, error) {
	cfg, err := c.config(names)
	if err != nil {
		return nil, err
	}
	cfg.NextProtos = []string{alpnPostgres}
	return func(ctx context.Context, conn net.Conn) (net.Conn, error) { return postgres(ctx, conn, cfg) }, nil
}

func postgres(ctx context.Context, conn net.Conn, cfg *tls.Config) (net.Conn, error) {
	// The bytes before TLS are read without a context: end them with it.
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return nil, err
		}
	}
	defer context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })()
	var first [1]byte
	if _, err := io.ReadFull(conn, first[:]); err != nil {
		return nil, err
	}
	// A TLS record of type handshake: direct TLS. A request begins with its length, whose
	// first byte is 0.
	if first[0] == 0x16 {
		s, err := serve(ctx, &replay{Conn: conn, head: first[:]}, cfg)
		if err != nil {
			return nil, err
		}
		// As Postgres does: without the protocol's name it could be another protocol's
		// connection, sent here on purpose.
		if s.(*tls.Conn).ConnectionState().NegotiatedProtocol != alpnPostgres {
			return nil, errors.New("portca: direct TLS without the postgresql protocol name")
		}
		return s, nil
	}
	head := first[:]
	for gss := false; ; gss = true {
		code, err := request(conn, head)
		head = nil
		switch {
		case err != nil:
			return nil, err
		case code == sslRequest:
			if _, err := conn.Write([]byte{'S'}); err != nil {
				return nil, err
			}
			return serve(ctx, conn, cfg)
		case code == gssEncRequest && !gss: // once, as a client does
			if _, err := conn.Write([]byte{'N'}); err != nil {
				return nil, err
			}
		default:
			return nil, errNotTLS
		}
	}
}

// request reads one 8-byte request: its length, which is 8, and its code. A client waits for
// the answer before it sends more, so more in the same read is refused.
func request(conn net.Conn, head []byte) (uint32, error) {
	var b [9]byte
	n := copy(b[:], head)
	for n < 8 {
		m, err := conn.Read(b[n:])
		n += m
		if err != nil && n < 8 {
			return 0, err
		}
	}
	if n != 8 {
		return 0, errors.New("portca: bytes before the handshake")
	}
	if binary.BigEndian.Uint32(b[:4]) != 8 {
		return 0, errNotTLS
	}
	return binary.BigEndian.Uint32(b[4:8]), nil
}

// replay gives back the bytes that were read to tell what the connection is.
type replay struct {
	net.Conn
	head []byte
}

func (r *replay) Read(p []byte) (int, error) {
	if len(r.head) > 0 {
		n := copy(p, r.head)
		r.head = r.head[n:]
		return n, nil
	}
	return r.Conn.Read(p)
}
