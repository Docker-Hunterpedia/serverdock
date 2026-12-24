package databases

// The checks before a database is opened to the outside (plan 0043, D, "While access is
// open"): the running database must refuse a sign-in with a wrong password and a command
// without sign-in. Those two say nothing about other users and rules, so the stored password
// must also work, and the server's own list of them may hold no reachable entry that needs
// no password. Its settings are not asked: trust, or a Redis without a password, look right
// in them. A few fixed packets per engine, no client library. The dialer and the address are
// the forwarder's own path to the container, never its loopback, where the Postgres image
// trusts everyone.

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"io"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
)

// RefusalTimeout is how long the checks may take: no clear refusal in it is "not refused".
const RefusalTimeout = 30 * time.Second

// Access is one running database as the outside would reach it.
type Access struct {
	Engine string // postgres, mysql, redis, mongodb or clickhouse
	Addr   string // the container's address and port
	User   string // the database's user ("" for redis)
	DBName string
	// Password is the stored one; secret.
	Password string `json:"-"`
	// RootPassword is MySQL's, which alone may read its list of accounts; secret.
	RootPassword string `json:"-"`
	// Authority is MySQL's own certificate authority (PEM), read from its container.
	Authority string
}

// The password is in the value: printing and logging it leave it out.
func (a Access) String() string             { return "database access: " + a.Engine }
func (a Access) GoString() string           { return a.String() }
func (a Access) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, a.String()) }
func (a Access) LogValue() slog.Value       { return slog.StringValue(a.String()) }

// ErrNotRefused means that the database let in what it must refuse.
var ErrNotRefused = deploy.ErrDatabaseNotRefused

var errUnclear = errors.New("the database gave no clear refusal")

// Dialer is net.Dialer.DialContext.
type Dialer func(ctx context.Context, network, addr string) (net.Conn, error)

// check is one question on a connection of its own: nil when the database is closed in it.
// random is a fresh word nobody knows.
type check func(c net.Conn, a Access, random string, dial func() (net.Conn, error)) error

var refusals = map[string][3]check{
	"postgres":   {postgresNoSignIn, postgresWrongPassword, postgresRules},
	"mysql":      {mysqlNoSignIn, mysqlWrongPassword, mysqlAccounts},
	"redis":      {redisNoSignIn, redisWrongPassword, redisUsers},
	"mongodb":    {mongoNoSignIn, mongoWrongPassword, mongoAuthorization},
	"clickhouse": {clickhouseNoSignIn, clickhouseWrongPassword, clickhouseUsers},
}

// errNoList is the refusal when the server's list of users or rules cannot be read.
var errNoList = errors.New("its list of users and sign-in rules cannot be read, so it stays closed")

// CheckRefused returns nil only when the database clearly refused both, took the stored
// password, and listed no way in without one. ErrNotRefused (with the reason) means it is
// open; any other error means that nothing could be told, which the
// caller treats the same: the port stays closed.
func CheckRefused(ctx context.Context, dial Dialer, a Access) error {
	checks, ok := refusals[a.Engine]
	if !ok {
		return fmt.Errorf("access from outside cannot be checked for %q", a.Engine)
	}
	ctx, cancel := context.WithTimeout(ctx, RefusalTimeout)
	defer cancel()
	if a.Password == "" {
		return errors.New("there is no stored password to check with")
	}
	for i, what := range []string{"a command without sign-in was not refused", "a sign-in with a wrong password was not refused", "the other ways in could not be ruled out"} {
		var b [24]byte
		if _, err := rand.Read(b[:]); err != nil {
			return err
		}
		if err := func() error {
			var opened []net.Conn
			defer func() {
				for _, c := range opened {
					c.Close()
				}
			}()
			// Every connection ends with the checks.
			again := func() (net.Conn, error) {
				conn, err := dial(ctx, "tcp", a.Addr)
				if err != nil {
					return nil, fmt.Errorf("%w: it cannot be reached", errUnclear)
				}
				opened = append(opened, conn)
				deadline, _ := ctx.Deadline()
				if err := conn.SetDeadline(deadline); err != nil {
					return nil, err
				}
				context.AfterFunc(ctx, func() { conn.Close() })
				return conn, nil
			}
			conn, err := again()
			if err != nil {
				return err
			}
			return checks[i](conn, a, base64.RawURLEncoding.EncodeToString(b[:]), again)
		}(); err != nil {
			return fmt.Errorf("%s: %w", what, err)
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
	case 10: // SASL
		return int(code), msg[4:], nil
	case 3, 5: // a connection string asks for scram-sha-256; a cleartext password would also cross the last hop
		return 0, nil, fmt.Errorf("%w: it does not ask for scram-sha-256", ErrNotRefused)
	}
	return 0, nil, errUnclear
}

func postgresNoSignIn(c net.Conn, a Access, _ string, _ func() (net.Conn, error)) error {
	// Being asked for a password is the refusal: the server takes no query before it.
	_, _, err := pgStart(c, a)
	return err
}

func postgresWrongPassword(c net.Conn, a Access, wrong string, _ func() (net.Conn, error)) error {
	code, data, err := pgStart(c, a)
	if err != nil || code == -1 {
		return err
	}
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
	kind, body, err = pgMessage(c)
	if err != nil {
		return err
	}
	if kind == 'R' {
		return fmt.Errorf("%w: it took a wrong password", ErrNotRefused)
	}
	return pgRefusal(kind, body)
}

// pgOpenRules counts the rules a client from outside could meet that do not ask for a
// scram-sha-256 password, and all rules. Loopback and the socket are not reachable.
// It also says whether the file was changed since the server last read it (the view shows
// the file, the server uses what it loaded) and whether the file includes others, which this
// cannot check the same way. pg_stat_file tells whole seconds, so a change in the second of
// a reload counts as after it. Not in the second of the server's own start: the image writes
// the file just before it starts the server.
const pgOpenRules = `SELECT concat_ws(' ',
 count(*) FILTER (WHERE error IS NOT NULL OR (type <> 'local' AND auth_method NOT IN ('scram-sha-256','reject')
 AND NOT coalesce(address IN ('localhost','samehost') OR (address LIKE '127.%' AND netmask LIKE '255.%') OR (address = '::1' AND netmask = 'ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff'), false))),
 count(*),
 (SELECT (m > t OR (m = t AND pg_conf_load_time() - pg_postmaster_start_time() > interval '1 second'))::int
 FROM (SELECT (pg_stat_file(current_setting('hba_file'))).modification AS m, date_trunc('second', pg_conf_load_time()) AS t) x),
 (SELECT count(*) FROM unnest(string_to_array(pg_read_file(current_setting('hba_file')), E'\n')) l WHERE l ~ '^\s*include(_dir|_if_exists)?\s'))
 FROM pg_hba_file_rules`

// pgSignIn signs in with the stored password and leaves the connection ready for a query.
func pgSignIn(c net.Conn, a Access, random string) error {
	code, data, err := pgStart(c, a)
	if err != nil || code != 10 || !strings.Contains(string(data), "SCRAM-SHA-256\x00") {
		return errStoredPassword
	}
	bare := "n=,r=" + random[:24]
	msg := binary.BigEndian.AppendUint32([]byte("SCRAM-SHA-256\x00"), uint32(len(bare)+3))
	if err := pgSend(c, 'p', append(msg, "n,,"+bare...)); err != nil {
		return errUnclear
	}
	kind, body, err := pgMessage(c)
	if err != nil || kind != 'R' || len(body) < 4 || binary.BigEndian.Uint32(body) != 11 {
		return errStoredPassword
	}
	final, ok := scramFinal(a.Password, bare, string(body[4:]))
	if !ok {
		return errUnclear
	}
	if err := pgSend(c, 'p', []byte(final)); err != nil {
		return errUnclear
	}
	for range 100 {
		kind, body, err := pgMessage(c)
		switch {
		case err != nil || kind == 'E':
			return errStoredPassword
		case kind == 'Z':
			return nil
		case kind == 'R' && (len(body) < 4 || binary.BigEndian.Uint32(body) != 12 && binary.BigEndian.Uint32(body) != 0):
			return errStoredPassword
		}
	}
	return errUnclear
}

func postgresRules(c net.Conn, a Access, random string, _ func() (net.Conn, error)) error {
	if err := pgSignIn(c, a, random); err != nil {
		return err
	}
	if err := pgSend(c, 'Q', []byte(pgOpenRules+"\x00")); err != nil {
		return errUnclear
	}
	answer := ""
	for range 100 {
		kind, body, err := pgMessage(c)
		switch {
		case err != nil || kind == 'E':
			return errNoList
		case kind == 'D' && len(body) >= 6 && int(binary.BigEndian.Uint32(body[2:])) == len(body)-6:
			answer = string(body[6:])
		case kind == 'Z':
			f := strings.Fields(answer) // open rules, all rules, changed since the load, includes
			switch {
			case len(f) != 4 || f[1] == "0":
				return errNoList
			case f[0] != "0":
				return fmt.Errorf("%w: pg_hba.conf has a rule that lets a client in without a scram-sha-256 password", ErrNotRefused)
			case f[2] != "0":
				return errors.New("pg_hba.conf was changed after the server last read it, so the rules in use are not known: reload the settings, then try again")
			case f[3] != "0":
				return errors.New("pg_hba.conf includes other files, whose rules in use cannot be checked: put the rules into it, reload the settings, then try again")
			}
			return nil
		}
	}
	return errNoList
}

// errStoredPassword is the refusal when the stored password does not sign in: an unknown
// user would otherwise look like a closed database.
var errStoredPassword = errors.New("the database does not take the stored password")

// scramFinal is the client's last SCRAM-SHA-256 message with the proof of password, for the
// client-first-message without its header and the server's answer to it.
func scramFinal(password, bare, serverFirst string) (string, bool) {
	nonce, ok := scramNonce(serverFirst)
	var salt []byte
	iter := 0
	for _, f := range strings.Split(serverFirst, ",") {
		if v, found := strings.CutPrefix(f, "s="); found {
			salt, _ = base64.StdEncoding.DecodeString(v)
		}
		if v, found := strings.CutPrefix(f, "i="); found {
			iter, _ = strconv.Atoi(v)
		}
	}
	// The count is the server's: bounded, so that it cannot keep this process busy.
	if !ok || len(salt) == 0 || iter < 1 || iter > 1_000_000 {
		return "", false
	}
	salted, err := pbkdf2.Key(sha256.New, password, salt, iter, sha256.Size)
	if err != nil {
		return "", false
	}
	mac := func(key []byte, m string) []byte {
		h := hmac.New(sha256.New, key)
		h.Write([]byte(m))
		return h.Sum(nil)
	}
	proof := mac(salted, "Client Key")
	stored := sha256.Sum256(proof)
	final := "c=biws,r=" + nonce
	for i, b := range mac(stored[:], bare+","+serverFirst+","+final) {
		proof[i] ^= b
	}
	return final + ",p=" + base64.StdEncoding.EncodeToString(proof), true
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

func redisCommand(args ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
	}
	return b.String()
}

// redisAsk sends one command and returns the first line of the reply.
func redisAsk(c net.Conn, args ...string) (string, error) {
	if _, err := io.WriteString(c, redisCommand(args...)); err != nil {
		return "", errUnclear
	}
	line, err := bufio.NewReader(io.LimitReader(c, 512)).ReadString('\n')
	if err != nil {
		return "", errUnclear
	}
	return line, nil
}

func redisNoSignIn(c net.Conn, _ Access, _ string, _ func() (net.Conn, error)) error {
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

func redisWrongPassword(c net.Conn, _ Access, wrong string, _ func() (net.Conn, error)) error {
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

var redisEmptyHash = fmt.Sprintf("#%x", sha256.Sum256(nil))

// redisUsers signs in and reads ACL LIST: a user that is on and needs no password is a way in.
func redisUsers(c net.Conn, a Access, _ string, _ func() (net.Conn, error)) error {
	r := bufio.NewReader(io.LimitReader(c, 256<<10))
	line := func() (string, bool) {
		l, err := r.ReadString('\n')
		return strings.TrimSuffix(l, "\r\n"), err == nil
	}
	if _, err := io.WriteString(c, redisCommand("AUTH", a.Password)); err != nil {
		return errUnclear
	}
	if l, ok := line(); !ok || l != "+OK" {
		return errStoredPassword
	}
	if _, err := io.WriteString(c, redisCommand("ACL", "LIST")); err != nil {
		return errUnclear
	}
	head, ok := line()
	count, found := strings.CutPrefix(head, "*")
	n, err := strconv.Atoi(count)
	if !ok || !found || err != nil || n < 1 || n > 1000 {
		return errNoList
	}
	for range n {
		head, ok := line()
		length, found := strings.CutPrefix(head, "$")
		size, err := strconv.Atoi(length)
		if !ok || !found || err != nil || size < 0 || size > 64<<10 {
			return errNoList
		}
		b := make([]byte, size+2)
		if _, err := io.ReadFull(r, b); err != nil {
			return errNoList
		}
		words := strings.Fields(string(b))
		// "#…" is a password's hash; this one is the empty password's.
		if slices.Contains(words, "on") && (slices.Contains(words, "nopass") || slices.Contains(words, redisEmptyHash)) {
			return fmt.Errorf("%w: a user of its ACL needs no password", ErrNotRefused)
		}
	}
	return nil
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
	done    bool
	code    int32
	conv    int32
	payload []byte
	authz   string // parsed.security.authorization of getCmdLineOpts
}

// bsonEach walks the elements of a document; a type it does not know ends it.
func bsonEach(d []byte, f func(name string, kind byte, v []byte)) error {
	if len(d) < 5 {
		return errUnclear
	}
	for d = d[4 : len(d)-1]; len(d) > 0; {
		kind := d[0]
		name, rest, found := strings.Cut(string(d[1:]), "\x00")
		if !found {
			return errUnclear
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
				return errUnclear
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
			return errUnclear
		}
		if size < 0 || size > len(d) {
			return errUnclear
		}
		f(name, kind, d[:size])
		d = d[size:]
	}
	return nil
}

// bsonReply reads the fields of a reply that the checks use.
func bsonReply(d []byte) (mongoReply, error) {
	var r mongoReply
	seen := false
	err := bsonEach(d, func(name string, kind byte, v []byte) {
		switch {
		case name == "ok" && kind == 0x01:
			r.ok, seen = binary.LittleEndian.Uint64(v) == 0x3ff0000000000000, true
		case name == "ok" && kind == 0x10:
			r.ok, seen = binary.LittleEndian.Uint32(v) == 1, true
		case name == "done" && kind == 0x08:
			r.done = v[0] == 1
		case name == "code" && kind == 0x10:
			r.code = int32(binary.LittleEndian.Uint32(v))
		case name == "conversationId" && kind == 0x10:
			r.conv = int32(binary.LittleEndian.Uint32(v))
		case name == "payload" && kind == 0x05 && len(v) >= 5:
			r.payload = v[5:]
		case name == "parsed" && kind == 0x03:
			_ = bsonEach(v, func(name string, kind byte, v []byte) {
				if name == "security" && kind == 0x03 {
					_ = bsonEach(v, func(name string, kind byte, v []byte) {
						if name == "authorization" && kind == 0x02 && len(v) > 5 {
							r.authz = string(v[4 : len(v)-1])
						}
					})
				}
			})
		}
	})
	if err != nil || !seen {
		return mongoReply{}, errUnclear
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

func mongoNoSignIn(c net.Conn, _ Access, _ string, _ func() (net.Conn, error)) error {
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

func mongoWrongPassword(c net.Conn, a Access, wrong string, _ func() (net.Conn, error)) error {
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

// mongoAuthorization signs in and asks how the server was started: without authorization
// every client that signs in as nobody may do everything.
func mongoAuthorization(c net.Conn, a Access, random string, _ func() (net.Conn, error)) error {
	bare := "n=" + strings.NewReplacer("=", "=3D", ",", "=2C").Replace(a.User) + ",r=" + random[:24]
	r, err := mongoAsk(c, bsonDoc("saslStart", int32(1), "mechanism", "SCRAM-SHA-256", "payload", []byte("n,,"+bare), "$db", "admin"))
	if err != nil || !r.ok {
		return errStoredPassword
	}
	final, ok := scramFinal(a.Password, bare, string(r.payload))
	if !ok {
		return errUnclear
	}
	more := []byte(final)
	for range 2 { // the proof, then the empty message some servers wait for
		if r, err = mongoAsk(c, bsonDoc("saslContinue", int32(1), "conversationId", r.conv, "payload", more, "$db", "admin")); err != nil || !r.ok {
			return errStoredPassword
		}
		if r.done {
			break
		}
		more = []byte{}
	}
	if !r.done {
		return errStoredPassword
	}
	r, err = mongoAsk(c, bsonDoc("getCmdLineOpts", int32(1), "$db", "admin"))
	switch {
	case err != nil || !r.ok:
		return errNoList
	case r.authz != "enabled":
		return fmt.Errorf("%w: its authorization setting is not enabled", ErrNotRefused)
	}
	return nil
}

// ---- clickhouse (native protocol) ----

// clickhouseRevision is old enough that the server's first answer has no later fields.
const clickhouseRevision = 54429

// chString appends a string of the native protocol.
func chString(m []byte, s string) []byte {
	return append(binary.AppendUvarint(m, uint64(len(s))), s...)
}

func chUvarints(m []byte, n ...uint64) []byte {
	for _, v := range n {
		m = binary.AppendUvarint(m, v)
	}
	return m
}

// chReader reads the native protocol; after a failure every read is zero and err is set.
type chReader struct {
	r   *bufio.Reader
	err error
}

func (r *chReader) uvarint() uint64 {
	if r.err != nil {
		return 0
	}
	n, err := binary.ReadUvarint(r.r)
	r.err = err
	return n
}

func (r *chReader) bytes(n uint64) []byte {
	if r.err == nil && n > 64<<10 {
		r.err = errUnclear
	}
	if r.err != nil {
		return nil
	}
	b := make([]byte, n)
	_, r.err = io.ReadFull(r.r, b)
	return b
}

func (r *chReader) str() string { return string(r.bytes(r.uvarint())) }

// clickhouseHello signs in. refused is true when the server refused the credentials.
func clickhouseHello(c net.Conn, user, password, database string) (r *chReader, refused bool, err error) {
	m := chString([]byte{0}, "ServerDock") // Hello
	m = chUvarints(m, 1, 0, clickhouseRevision)
	m = chString(chString(chString(m, database), user), password)
	if _, err := c.Write(m); err != nil {
		return nil, false, errUnclear
	}
	r = &chReader{r: bufio.NewReader(io.LimitReader(c, 256<<10))}
	switch kind := r.uvarint(); {
	case r.err != nil:
		return nil, false, errUnclear
	case kind == 0:
		r.str()     // name
		r.uvarint() // major
		r.uvarint() // minor
		r.uvarint() // revision
		r.str()     // time zone
		r.str()     // display name
		r.uvarint() // patch
		return r, false, r.err
	case kind != 2: // Exception
		return nil, false, errUnclear
	}
	code := r.bytes(4)
	if r.err != nil {
		return nil, false, errUnclear
	}
	switch binary.LittleEndian.Uint32(code) {
	case 192, 193, 194, 516: // unknown user, wrong password, password required, authentication failed
		return nil, true, nil
	}
	return nil, false, errUnclear
}

func clickhouseRefuses(c net.Conn, user, password, database, open string) error {
	_, refused, err := clickhouseHello(c, user, password, database)
	switch {
	case err != nil:
		return err
	case !refused:
		return fmt.Errorf("%w: %s", ErrNotRefused, open)
	}
	return nil
}

// clickhouseQuery runs a query with one String value as its result.
func clickhouseQuery(c net.Conn, r *chReader, query string) (string, error) {
	m := chString([]byte{1}, "")                                         // Query, no id
	m = chString(chString(chString(append(m, 1), ""), ""), "0.0.0.0:0")  // the client's own query
	m = chString(chString(chString(append(m, 1), ""), ""), "ServerDock") // over TCP
	m = chUvarints(m, 1, 0, clickhouseRevision)
	m = chUvarints(chString(m, ""), 0)       // quota key, patch
	m = chString(m, "")                      // no settings
	m = chString(chUvarints(m, 2, 0), query) // to the end, not compressed
	m = chString(chUvarints(m, 2), "")       // the empty block that ends the data
	m = append(m, 1, 0, 2, 255, 255, 255, 255, 0, 0, 0)
	if _, err := c.Write(m); err != nil {
		return "", errUnclear
	}
	value := ""
	for range 100 {
		kind := r.uvarint()
		if r.err != nil {
			return "", errNoList
		}
		switch kind {
		case 1: // Data
			r.str()            // table
			for r.err == nil { // block info
				field := r.uvarint()
				if field == 0 {
					break
				}
				r.bytes(map[uint64]uint64{1: 1, 2: 4}[field])
			}
			cols, rows := r.uvarint(), r.uvarint()
			if cols > 1 || rows > 1 {
				return "", errNoList
			}
			for range cols {
				r.str() // name
				if t := r.str(); t != "String" {
					return "", errNoList
				}
				for range rows {
					value = r.str()
				}
			}
		case 3: // Progress
			for range 5 {
				r.uvarint()
			}
		case 6: // ProfileInfo
			r.uvarint()
			r.uvarint()
			r.uvarint()
			r.bytes(1)
			r.uvarint()
			r.bytes(1)
		case 5: // EndOfStream
			return value, nil
		default:
			return "", errNoList
		}
	}
	return "", errNoList
}

// clickhouseOpenUsers counts the users that need no password and may come from elsewhere
// than the server itself, all users, and names them.
const clickhouseOpenUsers = `SELECT concat(toString(countIf(has(arrayMap(t -> toString(t), auth_type), 'no_password') AND NOT (
 arrayAll(i -> i IN ('::1', '127.0.0.1', '::1/128', '127.0.0.1/32', '127.0.0.0/8'), host_ip) AND arrayAll(n -> n = 'localhost', host_names)
 AND empty(host_names_regexp) AND empty(host_names_like)))), '\x01', toString(count()), '\x01', arrayStringConcat(groupArray(name), '\x02')) FROM system.users`

// maxUsersTried bounds the sign-ins with an empty password.
const maxUsersTried = 100

func clickhouseUsers(c net.Conn, a Access, _ string, dial func() (net.Conn, error)) error {
	r, refused, err := clickhouseHello(c, a.User, a.Password, a.DBName)
	if err != nil || refused {
		return errStoredPassword
	}
	answer, err := clickhouseQuery(c, r, clickhouseOpenUsers)
	if err != nil {
		return err
	}
	f := strings.SplitN(answer, "\x01", 3)
	if len(f) != 3 || f[1] == "0" {
		return errNoList
	}
	if f[0] != "0" {
		return fmt.Errorf("%w: a user needs no password", ErrNotRefused)
	}
	names := strings.Split(f[2], "\x02")
	if n, err := strconv.Atoi(f[1]); err != nil || n != len(names) {
		return errNoList
	}
	if len(names) > maxUsersTried {
		return fmt.Errorf("it has more than %d users, too many to check, so it stays closed", maxUsersTried)
	}
	// An empty password looks like any other in the list: it is tried.
	for _, name := range names {
		conn, err := dial()
		if err != nil {
			return err
		}
		if err := clickhouseRefuses(conn, name, "", "", "a user signs in with an empty password"); err != nil {
			return err
		}
	}
	return nil
}

// ClickHouse takes no command before a sign-in: the nearest thing is the user that every
// server has, without a password.
func clickhouseNoSignIn(c net.Conn, _ Access, _ string, _ func() (net.Conn, error)) error {
	return clickhouseRefuses(c, "default", "", "default", "the default user needs no password")
}

func clickhouseWrongPassword(c net.Conn, a Access, wrong string, _ func() (net.Conn, error)) error {
	return clickhouseRefuses(c, a.User, wrong, a.DBName, "it took a wrong password")
}
