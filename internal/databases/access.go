package databases

// The two refusal checks before a database is opened to the outside (plan 0043, D, "While
// access is open"): the running database must refuse a sign-in with a wrong password and a
// command without sign-in. Its settings are not asked: trust, or a Redis without a password,
// look right in them. A few fixed packets per engine, no client library. The dialer and the
// address are the forwarder's own path to the container, never its loopback, where the
// Postgres image trusts everyone.

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

// RefusalTimeout is how long the checks may take: no clear refusal in it is "not refused".
const RefusalTimeout = 30 * time.Second

// Access is one running database as the outside would reach it.
type Access struct {
	Engine string // postgres, redis, mongodb or clickhouse
	Addr   string // the container's address and port
	User   string // the database's user ("" for redis)
	DBName string
}

// ErrNotRefused means that the database let in what it must refuse.
var ErrNotRefused = errors.New("the database does not ask for its password")

var errUnclear = errors.New("the database gave no clear refusal")

// Dialer is net.Dialer.DialContext.
type Dialer func(ctx context.Context, network, addr string) (net.Conn, error)

// check is one of the two questions on a connection of its own: nil when it was refused.
type check func(c net.Conn, a Access, wrong string) error

var refusals = map[string][2]check{
	"postgres":   {postgresNoSignIn, postgresWrongPassword},
	"redis":      {redisNoSignIn, redisWrongPassword},
	"mongodb":    {mongoNoSignIn, mongoWrongPassword},
	"clickhouse": {clickhouseNoSignIn, clickhouseWrongPassword},
}

// CheckRefused returns nil only when the database clearly refused both. ErrNotRefused (with
// the reason) means it is open; any other error means that nothing could be told, which the
// caller treats the same: the port stays closed.
func CheckRefused(ctx context.Context, dial Dialer, a Access) error {
	checks, ok := refusals[a.Engine]
	if !ok {
		return fmt.Errorf("access from outside cannot be checked for %q", a.Engine)
	}
	ctx, cancel := context.WithTimeout(ctx, RefusalTimeout)
	defer cancel()
	for i, what := range []string{"a command without sign-in", "a sign-in with a wrong password"} {
		var b [24]byte
		if _, err := rand.Read(b[:]); err != nil {
			return err
		}
		if err := func() error {
			conn, err := dial(ctx, "tcp", a.Addr)
			if err != nil {
				return fmt.Errorf("%w: it cannot be reached", errUnclear)
			}
			defer conn.Close()
			deadline, _ := ctx.Deadline()
			if err := conn.SetDeadline(deadline); err != nil {
				return err
			}
			defer context.AfterFunc(ctx, func() { conn.Close() })()
			return checks[i](conn, a, base64.RawURLEncoding.EncodeToString(b[:]))
		}(); err != nil {
			return fmt.Errorf("%s was not refused: %w", what, err)
		}
	}
	return nil
}

// ---- postgres (protocol 3.0) ----

// pgMessage reads one message of the server.
func pgMessage(r io.Reader) (byte, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, errUnclear
	}
	n := binary.BigEndian.Uint32(h[1:])
	if n < 4 || n > 64<<10 {
		return 0, nil, errUnclear
	}
	body := make([]byte, n-4)
	if _, err := io.ReadFull(r, body); err != nil {
		return 0, nil, errUnclear
	}
	return h[0], body, nil
}

// pgRefusal is nil for an ErrorResponse of class 28, invalid authorization.
func pgRefusal(kind byte, body []byte) error {
	if kind == 'E' {
		for _, f := range strings.Split(string(body), "\x00") {
			if strings.HasPrefix(f, "C28") {
				return nil
			}
		}
	}
	return errUnclear
}

func pgSend(c net.Conn, kind byte, body []byte) error {
	m := []byte{}
	if kind != 0 {
		m = append(m, kind)
	}
	m = binary.BigEndian.AppendUint32(m, uint32(len(body)+4))
	_, err := c.Write(append(m, body...))
	return err
}

// pgStart sends the startup message and returns what the server asks for: the authentication
// code and its data. A refusal at once is code -1.
func pgStart(c net.Conn, a Access) (int, []byte, error) {
	body := binary.BigEndian.AppendUint32(nil, 3<<16)
	body = append(body, "user\x00"+a.User+"\x00database\x00"+a.DBName+"\x00\x00"...)
	if err := pgSend(c, 0, body); err != nil {
		return 0, nil, errUnclear
	}
	kind, msg, err := pgMessage(c)
	if err != nil {
		return 0, nil, err
	}
	if kind != 'R' || len(msg) < 4 {
		return -1, nil, pgRefusal(kind, msg)
	}
	switch code := binary.BigEndian.Uint32(msg); code {
	case 0:
		return 0, nil, fmt.Errorf("%w: it lets anyone in (trust)", ErrNotRefused)
	case 3, 5, 10: // cleartext, md5, SASL
		return int(code), msg[4:], nil
	}
	return 0, nil, errUnclear
}

func postgresNoSignIn(c net.Conn, a Access, _ string) error {
	// Being asked for a password is the refusal: the server takes no query before it.
	_, _, err := pgStart(c, a)
	return err
}

func postgresWrongPassword(c net.Conn, a Access, wrong string) error {
	code, data, err := pgStart(c, a)
	if err != nil || code == -1 {
		return err
	}
	switch code {
	case 3:
		err = pgSend(c, 'p', []byte(wrong+"\x00"))
	case 5:
		var h [16]byte
		if _, rerr := rand.Read(h[:]); rerr != nil {
			return rerr
		}
		err = pgSend(c, 'p', []byte(fmt.Sprintf("md5%x\x00", h)))
	case 10:
		if !strings.Contains(string(data), "SCRAM-SHA-256\x00") {
			return errUnclear
		}
		first := "n,,n=,r=" + wrong[:24]
		msg := binary.BigEndian.AppendUint32([]byte("SCRAM-SHA-256\x00"), uint32(len(first)))
		if err := pgSend(c, 'p', append(msg, first...)); err != nil {
			return errUnclear
		}
		kind, body, err := pgMessage(c)
		if err != nil {
			return err
		}
		if kind != 'R' || len(body) < 4 || binary.BigEndian.Uint32(body) != 11 {
			return pgRefusal(kind, body)
		}
		nonce, ok := scramNonce(string(body[4:]))
		if !ok {
			return errUnclear
		}
		// A random proof is the proof of no password.
		if err := pgSend(c, 'p', []byte("c=biws,r="+nonce+",p="+wrongProof(wrong))); err != nil {
			return errUnclear
		}
	}
	if err != nil {
		return errUnclear
	}
	kind, body, err := pgMessage(c)
	if err != nil {
		return err
	}
	if kind == 'R' {
		return fmt.Errorf("%w: it took a wrong password", ErrNotRefused)
	}
	return pgRefusal(kind, body)
}

// scramNonce is r= of a SCRAM server-first message.
func scramNonce(serverFirst string) (string, bool) {
	for _, f := range strings.Split(serverFirst, ",") {
		if v, ok := strings.CutPrefix(f, "r="); ok && v != "" {
			return v, true
		}
	}
	return "", false
}

// wrongProof is 32 bytes that are no proof of anything, from the random wrong password.
func wrongProof(wrong string) string {
	return base64.StdEncoding.EncodeToString([]byte(wrong)[:32])
}

// ---- redis ----

// redisAsk sends one command and returns the first line of the reply.
func redisAsk(c net.Conn, args ...string) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
	}
	if _, err := io.WriteString(c, b.String()); err != nil {
		return "", errUnclear
	}
	line, err := bufio.NewReader(io.LimitReader(c, 512)).ReadString('\n')
	if err != nil {
		return "", errUnclear
	}
	return line, nil
}

func redisNoSignIn(c net.Conn, _ Access, _ string) error {
	line, err := redisAsk(c, "DBSIZE")
	switch {
	case err != nil:
		return err
	case strings.HasPrefix(line, "-NOAUTH"):
		return nil
	case strings.HasPrefix(line, ":"):
		return fmt.Errorf("%w: it answers commands without one", ErrNotRefused)
	}
	return errUnclear
}

func redisWrongPassword(c net.Conn, _ Access, wrong string) error {
	line, err := redisAsk(c, "AUTH", wrong)
	switch {
	case err != nil:
		return err
	case strings.HasPrefix(line, "-WRONGPASS"):
		return nil
	case strings.HasPrefix(line, "+OK"):
		return fmt.Errorf("%w: it took a wrong password", ErrNotRefused)
	}
	return errUnclear
}

// ---- mongodb (OP_MSG and just enough BSON) ----

const opMsg = 2013

// bsonDoc builds a document of strings, 32-bit numbers and binary values, in order.
func bsonDoc(pairs ...any) []byte {
	b := []byte{0, 0, 0, 0}
	for i := 0; i+1 < len(pairs); i += 2 {
		name := pairs[i].(string) + "\x00"
		switch v := pairs[i+1].(type) {
		case string:
			b = append(append(b, 0x02), name...)
			b = binary.LittleEndian.AppendUint32(b, uint32(len(v)+1))
			b = append(append(b, v...), 0)
		case int32:
			b = append(append(b, 0x10), name...)
			b = binary.LittleEndian.AppendUint32(b, uint32(v))
		case []byte:
			b = append(append(b, 0x05), name...)
			b = binary.LittleEndian.AppendUint32(b, uint32(len(v)))
			b = append(append(b, 0), v...)
		}
	}
	b = append(b, 0)
	binary.LittleEndian.PutUint32(b, uint32(len(b)))
	return b
}

type mongoReply struct {
	ok      bool
	code    int32
	conv    int32
	payload []byte
}

// bsonReply reads the fields of a reply that the checks use; a type it does not know ends it.
func bsonReply(d []byte) (mongoReply, error) {
	var r mongoReply
	seen := false
	if len(d) < 5 {
		return r, errUnclear
	}
	for d = d[4 : len(d)-1]; len(d) > 0; {
		kind := d[0]
		name, rest, found := strings.Cut(string(d[1:]), "\x00")
		if !found {
			return r, errUnclear
		}
		d = d[len(d)-len(rest):]
		size := 0
		switch kind {
		case 0x01, 0x09, 0x11, 0x12: // double, date, timestamp, int64
			size = 8
		case 0x10:
			size = 4
		case 0x08:
			size = 1
		case 0x07: // object id
			size = 12
		case 0x0a: // null
		case 0x02, 0x03, 0x04, 0x05:
			if len(d) < 4 {
				return r, errUnclear
			}
			n := int(binary.LittleEndian.Uint32(d))
			switch kind {
			case 0x02:
				size = 4 + n
			case 0x05:
				size = 5 + n
			default:
				size = n
			}
		default:
			return r, errUnclear
		}
		if size < 0 || size > len(d) {
			return r, errUnclear
		}
		v := d[:size]
		d = d[size:]
		switch {
		case name == "ok" && kind == 0x01:
			r.ok, seen = binary.LittleEndian.Uint64(v) == 0x3ff0000000000000, true
		case name == "ok" && kind == 0x10:
			r.ok, seen = binary.LittleEndian.Uint32(v) == 1, true
		case name == "code" && kind == 0x10:
			r.code = int32(binary.LittleEndian.Uint32(v))
		case name == "conversationId" && kind == 0x10:
			r.conv = int32(binary.LittleEndian.Uint32(v))
		case name == "payload" && kind == 0x05 && len(v) >= 5:
			r.payload = v[5:]
		}
	}
	if !seen {
		return r, errUnclear
	}
	return r, nil
}

func mongoAsk(c net.Conn, doc []byte) (mongoReply, error) {
	m := binary.LittleEndian.AppendUint32(nil, uint32(16+4+1+len(doc)))
	m = binary.LittleEndian.AppendUint32(m, 1) // request id
	m = binary.LittleEndian.AppendUint32(m, 0)
	m = binary.LittleEndian.AppendUint32(m, opMsg)
	m = binary.LittleEndian.AppendUint32(m, 0) // flags
	m = append(append(m, 0), doc...)
	if _, err := c.Write(m); err != nil {
		return mongoReply{}, errUnclear
	}
	var h [16]byte
	if _, err := io.ReadFull(c, h[:]); err != nil {
		return mongoReply{}, errUnclear
	}
	n := int(binary.LittleEndian.Uint32(h[:4]))
	if n < 16+4+1+5 || n > 64<<10 || binary.LittleEndian.Uint32(h[12:]) != opMsg {
		return mongoReply{}, errUnclear
	}
	body := make([]byte, n-16)
	if _, err := io.ReadFull(c, body); err != nil {
		return mongoReply{}, errUnclear
	}
	if body[4] != 0 || int(binary.LittleEndian.Uint32(body[5:])) != len(body)-5 {
		return mongoReply{}, errUnclear
	}
	return bsonReply(body[5:])
}

// MongoDB's error codes.
const (
	mongoUnauthorized = 13
	mongoAuthFailed   = 18
)

func mongoNoSignIn(c net.Conn, _ Access, _ string) error {
	r, err := mongoAsk(c, bsonDoc("listDatabases", int32(1), "$db", "admin"))
	switch {
	case err != nil:
		return err
	case r.ok:
		return fmt.Errorf("%w: it answers commands without one", ErrNotRefused)
	case r.code == mongoUnauthorized:
		return nil
	}
	return errUnclear
}

func mongoWrongPassword(c net.Conn, a Access, wrong string) error {
	first := "n,,n=" + strings.NewReplacer("=", "=3D", ",", "=2C").Replace(a.User) + ",r=" + wrong[:24]
	r, err := mongoAsk(c, bsonDoc("saslStart", int32(1), "mechanism", "SCRAM-SHA-256", "payload", []byte(first), "$db", "admin"))
	switch {
	case err != nil:
		return err
	case !r.ok && r.code == mongoAuthFailed:
		return nil
	case !r.ok:
		return errUnclear
	}
	nonce, ok := scramNonce(string(r.payload))
	if !ok {
		return errUnclear
	}
	r, err = mongoAsk(c, bsonDoc("saslContinue", int32(1), "conversationId", r.conv, "payload", []byte("c=biws,r="+nonce+",p="+wrongProof(wrong)), "$db", "admin"))
	switch {
	case err != nil:
		return err
	case r.ok:
		return fmt.Errorf("%w: it took a wrong password", ErrNotRefused)
	case r.code == mongoAuthFailed:
		return nil
	}
	return errUnclear
}

// ---- clickhouse (native protocol) ----

// clickhouseRevision is old enough that the server's first answer has no later fields.
const clickhouseRevision = 54429

// clickhouseHello signs in: nil when the server refused it for its credentials.
func clickhouseHello(c net.Conn, user, password, database, open string) error {
	var m []byte
	str := func(s string) { m = append(binary.AppendUvarint(m, uint64(len(s))), s...) }
	m = binary.AppendUvarint(m, 0) // Hello
	str("ServerDock")
	m = binary.AppendUvarint(binary.AppendUvarint(binary.AppendUvarint(m, 1), 0), clickhouseRevision)
	str(database)
	str(user)
	str(password)
	if _, err := c.Write(m); err != nil {
		return errUnclear
	}
	r := bufio.NewReader(io.LimitReader(c, 64<<10))
	kind, err := binary.ReadUvarint(r)
	switch {
	case err != nil:
		return errUnclear
	case kind == 0: // Hello: signed in
		return fmt.Errorf("%w: %s", ErrNotRefused, open)
	case kind != 2: // Exception
		return errUnclear
	}
	var code [4]byte
	if _, err := io.ReadFull(r, code[:]); err != nil {
		return errUnclear
	}
	switch binary.LittleEndian.Uint32(code[:]) {
	case 192, 193, 194, 516: // unknown user, wrong password, password required, authentication failed
		return nil
	}
	return errUnclear
}

// ClickHouse takes no command before a sign-in: the nearest thing is the user that every
// server has, without a password.
func clickhouseNoSignIn(c net.Conn, _ Access, _ string) error {
	return clickhouseHello(c, "default", "", "default", "the default user needs no password")
}

func clickhouseWrongPassword(c net.Conn, a Access, wrong string) error {
	return clickhouseHello(c, a.User, wrong, a.DBName, "it took a wrong password")
}
