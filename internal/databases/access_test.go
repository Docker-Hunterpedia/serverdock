package databases

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"
)

// served answers every connection with script and returns the address.
func served(t *testing.T, script func(net.Conn)) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				c.SetDeadline(time.Now().Add(5 * time.Second))
				script(c)
			}()
		}
	}()
	return l.Addr().String()
}

func recv(c net.Conn) []byte {
	b := make([]byte, 4096)
	n, _ := c.Read(b)
	return b[:n]
}

func pg(kind byte, body string) []byte {
	return append(binary.BigEndian.AppendUint32([]byte{kind}, uint32(len(body)+4)), body...)
}

func auth(code uint32, data string) []byte {
	return pg('R', string(binary.BigEndian.AppendUint32(nil, code))+data)
}

var pgDenied = pg('E', "SFATAL\x00C28P01\x00Mpassword authentication failed\x00\x00")

const storedPw = "the-stored-password-0123456789"

// scramOK is whether final is the proof of the stored password for bare and serverFirst.
func scramOK(bare, serverFirst, final string) bool {
	want, _ := scramFinal(storedPw, bare, serverFirst)
	return final == want
}

const serverFirst = "r=abc,s=c2FsdA==,i=4096"

func row(v string) []byte {
	b := binary.BigEndian.AppendUint32([]byte{0, 1}, uint32(len(v)))
	return pg('D', string(b)+v)
}

// fakePostgres asks for code, answers a wrong password with last, and takes the stored one:
// the rules query is then answered with rules ("" is an error).
func fakePostgres(code uint32, last []byte, rules string) func(net.Conn) {
	return func(c net.Conn) {
		recv(c)
		if code != 10 {
			c.Write(auth(code, "salt"))
			if len(recv(c)) > 0 {
				c.Write(last)
			}
			return
		}
		c.Write(auth(10, "SCRAM-SHA-256\x00\x00"))
		first := string(recv(c))
		_, bare, _ := strings.Cut(first, "n,,")
		c.Write(auth(11, serverFirst))
		final := recv(c)
		if len(final) < 5 {
			return
		}
		if !scramOK(bare, serverFirst, string(final[5:])) {
			c.Write(last)
			return
		}
		c.Write(append(append(auth(12, "v=x"), auth(0, "")...), pg('Z', "I")...))
		recv(c)
		if rules == "" {
			c.Write(pg('E', "SERROR\x00C42501\x00Mpermission denied\x00\x00"))
			return
		}
		c.Write(append(append(pg('T', ""), row(rules)...), pg('Z', "I")...))
	}
}

// fakeRedis answers DBSIZE with first, a wrong AUTH with second, and the stored password
// with OK and the ACL list (nil: an error).
func fakeRedis(first, second string, acl []string) func(net.Conn) {
	return func(c net.Conn) {
		m := string(recv(c))
		switch {
		case strings.Contains(m, "DBSIZE"):
			io.WriteString(c, first+"\r\n")
		case strings.Contains(m, storedPw):
			io.WriteString(c, "+OK\r\n")
			recv(c)
			if acl == nil {
				io.WriteString(c, "-ERR unknown command 'ACL'\r\n")
				return
			}
			fmt.Fprintf(c, "*%d\r\n", len(acl))
			for _, l := range acl {
				fmt.Fprintf(c, "$%d\r\n%s\r\n", len(l), l)
			}
		default:
			io.WriteString(c, second+"\r\n")
		}
	}
}

func mongoMsg(doc []byte) []byte {
	m := binary.LittleEndian.AppendUint32(nil, uint32(21+len(doc)))
	m = append(m, make([]byte, 8)...)
	m = binary.LittleEndian.AppendUint32(m, opMsg)
	return append(append(m, 0, 0, 0, 0, 0), doc...)
}

// nested is a document whose one element is the document inner under name.
func nested(name string, inner []byte) []byte {
	b := append([]byte{0, 0, 0, 0, 3}, name+"\x00"...)
	b = append(append(b, inner...), 0)
	binary.LittleEndian.PutUint32(b, uint32(len(b)))
	return b
}

// optsReply is getCmdLineOpts with the authorization setting.
func optsReply(authz string) []byte {
	p := nested("parsed", nested("security", bsonDoc("authorization", authz)))
	ok := bsonDoc("ok", int32(1))
	b := append(append([]byte{}, p[:len(p)-1]...), ok[4:]...)
	binary.LittleEndian.PutUint32(b, uint32(len(b)))
	return b
}

// fakeMongo answers a command with listed, a wrong proof with last, and takes the stored
// password: getCmdLineOpts is then answered with opts.
func fakeMongo(listed, last, opts []byte) func(net.Conn) {
	return func(c net.Conn) {
		m := string(recv(c))
		if strings.Contains(m, "listDatabases") {
			c.Write(mongoMsg(listed))
			return
		}
		_, bare, _ := strings.Cut(m, "n,,")
		bare, _, _ = strings.Cut(bare, "\x02$db")
		bare, _, _ = strings.Cut(bare, "\x00")
		bare = strings.TrimSuffix(bare, "\x02")
		c.Write(mongoMsg(bsonDoc("conversationId", int32(1), "payload", []byte(serverFirst), "ok", int32(1))))
		proof := string(recv(c))
		want, _ := scramFinal(storedPw, bare, serverFirst)
		if !strings.Contains(proof, want) {
			c.Write(mongoMsg(last))
			return
		}
		done := bsonDoc("conversationId", int32(1), "ok", int32(1))
		done = append(append(done[:len(done)-1], 0x08), "done\x00\x01\x00"...)
		binary.LittleEndian.PutUint32(done, uint32(len(done)))
		c.Write(mongoMsg(done))
		recv(c)
		c.Write(mongoMsg(opts))
	}
}

func chException(code uint32) []byte { return binary.LittleEndian.AppendUint32([]byte{2}, code) }

func chHello() []byte {
	hello := chString([]byte{0}, "ClickHouse")
	return chUvarints(chString(chString(chUvarints(hello, 26, 8, 54429), "UTC"), "ch"), 1)
}

// chAnswer is the query's header block, the block with its one value, and the end.
func chAnswer(value string) []byte {
	block := func(rows uint64) []byte {
		m := chString([]byte{1}, "")
		m = append(m, 1, 0, 2, 255, 255, 255, 255, 0)
		m = chString(chString(chUvarints(m, 1, rows), "v"), "String")
		for range rows {
			m = chString(m, value)
		}
		return m
	}
	return append(append(append(block(0), block(1)...), 3, 1, 1, 0, 0, 0), 5)
}

// fakeClickHouse answers the default user with first and a wrong password with second, and
// takes the stored one: the users query is then answered with users ("" is an error).
func fakeClickHouse(first, second []byte, users string) func(net.Conn) {
	return func(c net.Conn) {
		m := string(recv(c))
		switch {
		case strings.Contains(m, "\x07default\x00"):
			c.Write(first)
		case strings.Contains(m, storedPw):
			c.Write(chHello())
			recv(c)
			if users == "" {
				c.Write(chException(497))
				return
			}
			c.Write(chAnswer(users))
		default:
			c.Write(second)
		}
	}
}

func TestCheckRefused(t *testing.T) {
	var (
		mongoNo    = bsonDoc("ok", int32(0), "errmsg", "requires authentication", "code", int32(13))
		mongoWrong = bsonDoc("ok", int32(0), "code", int32(18))
		mongoYes   = bsonDoc("ok", int32(1))
		on         = optsReply("enabled")
		userOK     = "user default on sanitize-payload #abc ~* &* +@all"
		userOff    = "user old off nopass ~* +@all"
		userEmpty  = "user empty on " + fmt.Sprintf("#%x", sha256.Sum256(nil)) + " ~* +@all"
		ch516      = chException(516)
	)
	const open, unclear, refused = "open", "unclear", ""
	for name, c := range map[string]struct {
		engine string
		script func(net.Conn)
		want   string
	}{
		"postgres asks and refuses (SCRAM)":  {"postgres", fakePostgres(10, pgDenied, "0 6 0 0"), refused},
		"postgres with md5":                  {"postgres", fakePostgres(5, pgDenied, "0 6 0 0"), open},
		"postgres asks in cleartext":         {"postgres", fakePostgres(3, pgDenied, "0 6 0 0"), open},
		"postgres with trust":                {"postgres", fakePostgres(0, nil, ""), open},
		"postgres takes any SCRAM proof":     {"postgres", fakePostgres(10, auth(12, "v=x"), "0 6 0 0"), open},
		"postgres has an open rule":          {"postgres", fakePostgres(10, pgDenied, "1 7 0 0"), open},
		"postgres rules cannot be read":      {"postgres", fakePostgres(10, pgDenied, ""), unclear},
		"postgres changed since the load":    {"postgres", fakePostgres(10, pgDenied, "0 6 1 0"), unclear},
		"postgres includes a file":           {"postgres", fakePostgres(10, pgDenied, "0 6 0 1"), unclear},
		"postgres lists no rule":             {"postgres", fakePostgres(10, pgDenied, "0 0 0 0"), unclear},
		"postgres fails for another reason":  {"postgres", fakePostgres(10, pg('E', "SFATAL\x00C53300\x00Mtoo many C28\x00\x00"), "0 6 0 0"), unclear},
		"postgres says nothing":              {"postgres", func(c net.Conn) { recv(c) }, unclear},
		"redis with a password":              {"redis", fakeRedis("-NOAUTH Authentication required.", "-WRONGPASS invalid", []string{userOK, userOff}), refused},
		"redis without a password":           {"redis", fakeRedis(":0", "-ERR AUTH <password> called without any password configured", nil), open},
		"redis takes any password":           {"redis", fakeRedis("-NOAUTH Authentication required.", "+OK", nil), open},
		"redis has a user without one":       {"redis", fakeRedis("-NOAUTH x", "-WRONGPASS x", []string{userOK, "user guest on nopass ~* +@all"}), open},
		"redis has an empty password":        {"redis", fakeRedis("-NOAUTH x", "-WRONGPASS x", []string{userOK, userEmpty}), open},
		"redis without ACL LIST":             {"redis", fakeRedis("-NOAUTH x", "-WRONGPASS x", nil), unclear},
		"redis is loading":                   {"redis", fakeRedis("-LOADING", "-LOADING", nil), unclear},
		"mongodb with sign-in":               {"mongodb", fakeMongo(mongoNo, mongoWrong, on), refused},
		"mongodb without":                    {"mongodb", fakeMongo(mongoYes, mongoWrong, on), open},
		"mongodb takes any proof":            {"mongodb", fakeMongo(mongoNo, mongoYes, on), open},
		"mongodb without authorization":      {"mongodb", fakeMongo(mongoNo, mongoWrong, optsReply("disabled")), open},
		"mongodb options cannot be read":     {"mongodb", fakeMongo(mongoNo, mongoWrong, mongoNo), unclear},
		"mongodb answers nonsense":           {"mongodb", fakeMongo([]byte{255, 255, 255, 255, 9, 0}, nil, nil), unclear},
		"clickhouse with sign-in":            {"clickhouse", fakeClickHouse(ch516, ch516, "0\x011\x01app"), refused},
		"clickhouse open default user":       {"clickhouse", fakeClickHouse(chHello(), ch516, "0\x011\x01app"), open},
		"clickhouse takes any password":      {"clickhouse", fakeClickHouse(ch516, chHello(), "0\x011\x01app"), open},
		"clickhouse has a user without one":  {"clickhouse", fakeClickHouse(ch516, ch516, "1\x012\x01app\x02guest"), open},
		"clickhouse takes an empty password": {"clickhouse", fakeClickHouse(ch516, ch516, "0\x012\x01app\x02guest"), refused},
		"clickhouse users cannot be read":    {"clickhouse", fakeClickHouse(ch516, ch516, ""), unclear},
		"clickhouse fails otherwise":         {"clickhouse", fakeClickHouse(chException(210), chException(210), "0\x011\x01app"), unclear},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			var d net.Dialer
			err := CheckRefused(ctx, d.DialContext, Access{Engine: c.engine, Addr: served(t, c.script), User: "app", DBName: "app", Password: storedPw})
			switch c.want {
			case refused:
				if err != nil {
					t.Error(err)
				}
			case open:
				if !errors.Is(err, ErrNotRefused) {
					t.Error(err)
				}
			case unclear:
				if err == nil || errors.Is(err, ErrNotRefused) {
					t.Error(err)
				}
			}
		})
	}
}

func TestCheckRefusedIsNeverAGuess(t *testing.T) {
	var d net.Dialer
	for _, a := range []Access{{Engine: "mysql", Addr: "127.0.0.1:1", Password: storedPw}, {Engine: "redis", Addr: "127.0.0.1:1", Password: storedPw}, {Engine: "redis", Addr: "127.0.0.1:1"}} {
		if err := CheckRefused(context.Background(), d.DialContext, a); err == nil {
			t.Error("passed", a)
		}
	}
	// A database that never answers ends with the context, not with the connection.
	addr := served(t, func(c net.Conn) { io.Copy(io.Discard, c) })
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := CheckRefused(ctx, d.DialContext, Access{Engine: "redis", Addr: addr, Password: storedPw}); err == nil || time.Since(start) > 3*time.Second {
		t.Error(err, time.Since(start))
	}
}

// A user nobody knows must not look like a closed database, and the password is never
// printed.
func TestCheckRefusedNeedsTheStoredPassword(t *testing.T) {
	var d net.Dialer
	a := Access{Engine: "postgres", Addr: served(t, fakePostgres(10, pgDenied, "0 6 0 0")), User: "nobody", DBName: "app", Password: "another-password-0123456789"}
	err := CheckRefused(context.Background(), d.DialContext, a)
	if err == nil || !strings.Contains(err.Error(), "stored password") {
		t.Error(err)
	}
	var log bytes.Buffer
	slog.New(slog.NewTextHandler(&log, nil)).Info("x", "a", a)
	j, _ := json.Marshal(a)
	if out := fmt.Sprintf("%v %+v %#v %s %v", a, a, a, a, err) + log.String() + string(j); strings.Contains(out, a.Password) {
		t.Error(out)
	}
}
