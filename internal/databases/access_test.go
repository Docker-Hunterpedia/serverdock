package databases

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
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

// fakePostgres asks for code and answers a wrong password with last.
func fakePostgres(code uint32, last []byte) func(net.Conn) {
	return func(c net.Conn) {
		recv(c)
		switch code {
		case 10:
			c.Write(auth(10, "SCRAM-SHA-256\x00\x00"))
			recv(c)
			c.Write(auth(11, "r=abc,s=c2FsdA==,i=4096"))
		case 5:
			c.Write(auth(5, "salt"))
		default:
			c.Write(auth(code, ""))
		}
		if len(recv(c)) > 0 {
			c.Write(last)
		}
	}
}

// fakeRedis answers DBSIZE with first and AUTH with second.
func fakeRedis(first, second string) func(net.Conn) {
	return func(c net.Conn) {
		if strings.Contains(string(recv(c)), "DBSIZE") {
			io.WriteString(c, first+"\r\n")
		} else {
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

// fakeMongo answers a command with listed, saslStart with a challenge and saslContinue with last.
func fakeMongo(listed, last []byte) func(net.Conn) {
	return func(c net.Conn) {
		m := string(recv(c))
		if strings.Contains(m, "listDatabases") {
			c.Write(mongoMsg(listed))
			return
		}
		c.Write(mongoMsg(bsonDoc("conversationId", int32(1), "payload", []byte("r=abc,s=c2FsdA==,i=15000"), "ok", int32(1))))
		recv(c)
		c.Write(mongoMsg(last))
	}
}

func chException(code uint32) []byte { return binary.LittleEndian.AppendUint32([]byte{2}, code) }

// fakeClickHouse answers the default user with first and another with second.
func fakeClickHouse(first, second []byte) func(net.Conn) {
	return func(c net.Conn) {
		if strings.Contains(string(recv(c)), "\x07default\x00") {
			c.Write(first)
		} else {
			c.Write(second)
		}
	}
}

func TestCheckRefused(t *testing.T) {
	var (
		mongoNo    = bsonDoc("ok", int32(0), "errmsg", "requires authentication", "code", int32(13))
		mongoWrong = bsonDoc("ok", int32(0), "code", int32(18))
		mongoYes   = bsonDoc("ok", int32(1))
	)
	const open, unclear, refused = "open", "unclear", ""
	for name, c := range map[string]struct {
		engine string
		script func(net.Conn)
		want   string
	}{
		"postgres asks and refuses (SCRAM)":   {"postgres", fakePostgres(10, pgDenied), refused},
		"postgres asks and refuses (md5)":     {"postgres", fakePostgres(5, pgDenied), refused},
		"postgres asks and refuses (clear)":   {"postgres", fakePostgres(3, pgDenied), refused},
		"postgres with trust":                 {"postgres", fakePostgres(0, nil), open},
		"postgres takes any password":         {"postgres", fakePostgres(3, auth(0, "")), open},
		"postgres takes any SCRAM proof":      {"postgres", fakePostgres(10, auth(12, "v=x")), open},
		"postgres fails for another reason":   {"postgres", fakePostgres(3, pg('E', "SFATAL\x00C53300\x00Mtoo many C28\x00\x00")), unclear},
		"postgres refuses the address itself": {"postgres", func(c net.Conn) { recv(c); c.Write(pg('E', "SFATAL\x00C28000\x00Mno pg_hba.conf entry\x00\x00")) }, refused},
		"postgres says nothing":               {"postgres", func(c net.Conn) { recv(c) }, unclear},
		"redis with a password":               {"redis", fakeRedis("-NOAUTH Authentication required.", "-WRONGPASS invalid"), refused},
		"redis without a password":            {"redis", fakeRedis(":0", "-ERR AUTH <password> called without any password configured"), open},
		"redis takes any password":            {"redis", fakeRedis("-NOAUTH Authentication required.", "+OK"), open},
		"redis is loading":                    {"redis", fakeRedis("-LOADING", "-LOADING"), unclear},
		"mongodb with sign-in":                {"mongodb", fakeMongo(mongoNo, mongoWrong), refused},
		"mongodb without":                     {"mongodb", fakeMongo(mongoYes, mongoWrong), open},
		"mongodb takes any proof":             {"mongodb", fakeMongo(mongoNo, mongoYes), open},
		"mongodb answers nonsense":            {"mongodb", fakeMongo([]byte{255, 255, 255, 255, 9, 0}, nil), unclear},
		"clickhouse with sign-in":             {"clickhouse", fakeClickHouse(chException(516), chException(516)), refused},
		"clickhouse open default user":        {"clickhouse", fakeClickHouse([]byte{0}, chException(516)), open},
		"clickhouse takes any password":       {"clickhouse", fakeClickHouse(chException(516), []byte{0}), open},
		"clickhouse fails otherwise":          {"clickhouse", fakeClickHouse(chException(210), chException(210)), unclear},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			var d net.Dialer
			err := CheckRefused(ctx, d.DialContext, Access{Engine: c.engine, Addr: served(t, c.script), User: "app", DBName: "app"})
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
	for _, a := range []Access{{Engine: "mysql", Addr: "127.0.0.1:1"}, {Engine: "redis", Addr: "127.0.0.1:1"}} {
		if err := CheckRefused(context.Background(), d.DialContext, a); err == nil {
			t.Error("passed", a)
		}
	}
	// A database that never answers ends with the context, not with the connection.
	addr := served(t, func(c net.Conn) { io.Copy(io.Discard, c) })
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := CheckRefused(ctx, d.DialContext, Access{Engine: "redis", Addr: addr}); err == nil || time.Since(start) > 3*time.Second {
		t.Error(err, time.Since(start))
	}
}
