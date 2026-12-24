package databases

// MySQL's checks (protocol 10, over TLS, as a client from outside would sign in). The
// packet layouts are those of MySQL's protocol documentation.

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strings"
)

const (
	myLongPassword     = 0x1
	myProtocol41       = 0x200
	mySSL              = 0x800
	mySecureConnection = 0x8000
	myPluginAuth       = 0x80000
	myPlugin           = "caching_sha2_password"
	myAccessDenied     = 1045
)

// mySession is one connection after TLS; seq is the number of the next packet.
type mySession struct {
	c   net.Conn
	seq byte
}

func (s *mySession) read() ([]byte, error) {
	p, seq, err := myPacket(s.c)
	s.seq = seq + 1
	return p, err
}

func myPacket(r io.Reader) ([]byte, byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, 0, errUnclear
	}
	n := int(h[0]) | int(h[1])<<8 | int(h[2])<<16
	if n < 1 || n > 64<<10 {
		return nil, 0, errUnclear
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		return nil, 0, errUnclear
	}
	return p, h[3], nil
}

func mySend(w io.Writer, seq byte, p []byte) error {
	n := len(p)
	if _, err := w.Write(append([]byte{byte(n), byte(n >> 8), byte(n >> 16), seq}, p...)); err != nil {
		return errUnclear
	}
	return nil
}

// myConnect reads the greeting and switches to TLS. The certificate is not checked: the
// hop to the container on this server's own network is the one the forwarder passes
// through, and no authority is known here before the database is asked.
func myConnect(c net.Conn) (*mySession, []byte, error) {
	greeting, _, err := myPacket(c)
	if err != nil || greeting[0] != 10 {
		return nil, nil, errUnclear
	}
	head := make([]byte, 32)
	binary.LittleEndian.PutUint32(head, myLongPassword|myProtocol41|mySSL|mySecureConnection|myPluginAuth)
	binary.LittleEndian.PutUint32(head[4:], 1<<20)
	head[8] = 45 // utf8mb4_general_ci
	if err := mySend(c, 1, head); err != nil {
		return nil, nil, err
	}
	secured := tls.Client(c, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}) //nolint:gosec // see above
	if err := secured.Handshake(); err != nil {
		return nil, nil, fmt.Errorf("%w: it offers no TLS", errUnclear)
	}
	return &mySession{c: secured, seq: 2}, head, nil
}

// mySignIn signs in as user. refused is true only for a plain "access denied".
func mySignIn(c net.Conn, user, password string) (s *mySession, refused bool, err error) {
	s, head, err := myConnect(c)
	if err != nil {
		return nil, false, err
	}
	if strings.ContainsRune(user, 0) || strings.ContainsRune(password, 0) {
		return nil, false, errUnclear
	}
	// Random bytes match no stored hash, so the server asks for the password itself, which
	// TLS carries. An empty answer is how a client says that it has none.
	var answer []byte
	if password != "" {
		answer = make([]byte, 32)
		if _, err := rand.Read(answer); err != nil {
			return nil, false, err
		}
	}
	hello := append(append(head, user...), 0, byte(len(answer)))
	hello = append(append(append(hello, answer...), myPlugin...), 0)
	if err := mySend(s.c, s.seq, hello); err != nil {
		return nil, false, err
	}
	for range 4 { // a switch of method, the request for the password, the result
		p, err := s.read()
		if err != nil {
			return nil, false, err
		}
		switch {
		case p[0] == 0x00:
			return s, false, nil
		case p[0] == 0xff && len(p) >= 3:
			if binary.LittleEndian.Uint16(p[1:]) == myAccessDenied {
				return nil, true, nil
			}
			return nil, false, errUnclear
		case p[0] == 0xfe && strings.HasPrefix(string(p[1:]), myPlugin+"\x00"):
			if err := mySend(s.c, s.seq, answer); err != nil {
				return nil, false, err
			}
		case len(p) == 2 && p[0] == 0x01 && p[1] == 0x04:
			if err := mySend(s.c, s.seq, append([]byte(password), 0)); err != nil {
				return nil, false, err
			}
		default:
			return nil, false, errUnclear
		}
	}
	return nil, false, errUnclear
}

func myMustRefuse(c net.Conn, user, password string) error {
	_, refused, err := mySignIn(c, user, password)
	switch {
	case err != nil:
		return err
	case !refused:
		return ErrNotRefused
	}
	return nil
}

// mysqlNoSignIn: the anonymous account without a password, which MySQL lets run commands
// when it exists.
func mysqlNoSignIn(c net.Conn, _ Access, _ string, _ func() (net.Conn, error)) error {
	return myMustRefuse(c, "", "")
}

func mysqlWrongPassword(c net.Conn, a Access, wrong string, _ func() (net.Conn, error)) error {
	return myMustRefuse(c, a.User, wrong)
}

// myOpenAccounts counts the accounts that are not only for the server itself, not locked,
// and have nothing stored to check a password against.
const myOpenAccounts = "SELECT COUNT(*) FROM mysql.user WHERE authentication_string = '' AND plugin <> 'mysql_no_login' " +
	"AND account_locked <> 'Y' AND host NOT IN ('localhost', '127.0.0.1', '::1')"

// mysqlAccounts: the app user signs in with its stored password, and root's list of
// accounts holds none that is reachable and needs no password.
func mysqlAccounts(c net.Conn, a Access, _ string, dial func() (net.Conn, error)) error {
	if _, refused, err := mySignIn(c, a.User, a.Password); err != nil || refused {
		return fmt.Errorf("%w: the stored password does not sign in", errUnclear)
	}
	conn, err := dial()
	if err != nil {
		return err
	}
	s, refused, err := mySignIn(conn, "root", a.RootPassword)
	if err != nil || refused {
		return errNoList
	}
	if err := mySend(s.c, 0, append([]byte{0x03}, myOpenAccounts...)); err != nil { // COM_QUERY
		return errNoList
	}
	// One column: its count, its definition, EOF, then the row.
	var p []byte
	for i := range 4 {
		if p, err = s.read(); err != nil || p[0] == 0xff || i == 0 && (len(p) != 1 || p[0] != 1) {
			return errNoList
		}
	}
	if int(p[0]) != len(p)-1 {
		return errNoList
	}
	if string(p[1:]) != "0" {
		return fmt.Errorf("%w: an account that can be reached has no password", ErrNotRefused)
	}
	return nil
}
