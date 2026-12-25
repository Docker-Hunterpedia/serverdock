package ports

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
)

// MySQL speaks first and asks for TLS inside its own protocol, so its connections are
// passed through: the server's greeting goes to the client, and the client's first packet
// must be the request for TLS (Protocol::SSLRequest). What follows is TLS between the two,
// and the server does nothing else with the connection after that request. The layouts are
// those of MySQL's protocol documentation.

const (
	mysqlSSL        = 0x800   // CLIENT_SSL
	mysqlProtocol41 = 0x200   // CLIENT_PROTOCOL_41
	mysqlRequest    = 32      // the length of the request's payload
	mysqlGreeting   = 1 << 10 // the longest greeting taken; MySQL's is under 100 bytes
)

var errMySQL = errors.New("not the start of a MySQL connection with TLS")

// mysqlStart passes on the greeting and the client's request for TLS, and nothing else.
func mysqlStart(_ context.Context, client, server net.Conn) error {
	greeting, err := readGreeting(server)
	if err != nil {
		return err
	}
	if _, err := client.Write(greeting); err != nil {
		return err
	}
	request, err := readTLSRequest(client)
	if err != nil {
		return err
	}
	_, err = server.Write(request)
	return err
}

// readGreeting reads the server's first packet, with its header, and takes it only when it
// is a greeting of protocol 10 that offers TLS. An error packet is not passed on.
func readGreeting(r io.Reader) ([]byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, err
	}
	n := int(h[0]) | int(h[1])<<8 | int(h[2])<<16
	if n < 1 || n > mysqlGreeting || h[3] != 0 {
		return nil, errMySQL
	}
	p := make([]byte, 4+n)
	copy(p, h[:])
	body := p[4:]
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	// The version ends with a zero; then the thread id (4), the first part of the scramble
	// (8), a zero and the lower two bytes of the capabilities.
	end := 1
	for end < len(body) && body[end] != 0 {
		end++
	}
	at := end + 1 + 4 + 8 + 1
	if body[0] != 10 || at+2 > len(body) || binary.LittleEndian.Uint16(body[at:])&mysqlSSL == 0 {
		return nil, errMySQL
	}
	return p, nil
}

// readTLSRequest reads exactly the 36 bytes of an SSLRequest: 32 of payload, sequence 1,
// with the capabilities for TLS and protocol 4.1.
func readTLSRequest(r io.Reader) ([]byte, error) {
	p := make([]byte, 4+mysqlRequest)
	if _, err := io.ReadFull(r, p[:4]); err != nil {
		return nil, err
	}
	if p[0] != mysqlRequest || p[1] != 0 || p[2] != 0 || p[3] != 1 {
		return nil, errMySQL
	}
	if _, err := io.ReadFull(r, p[4:]); err != nil {
		return nil, err
	}
	if binary.LittleEndian.Uint32(p[4:])&(mysqlSSL|mysqlProtocol41) != mysqlSSL|mysqlProtocol41 {
		return nil, errMySQL
	}
	return p, nil
}
