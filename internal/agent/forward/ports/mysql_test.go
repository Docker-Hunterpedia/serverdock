package ports

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

func myPacket(seq byte, body []byte) []byte {
	return append([]byte{byte(len(body)), byte(len(body) >> 8), byte(len(body) >> 16), seq}, body...)
}

func greetingOf(caps uint16) []byte {
	b := append([]byte{10}, "9.7.4\x00"...)
	b = append(b, 1, 0, 0, 0)                          // thread id
	b = append(b, "12345678\x00"...)                   // scramble, part 1
	b = binary.LittleEndian.AppendUint16(b, caps)      // capabilities, lower half
	return myPacket(0, append(b, make([]byte, 20)...)) // the rest is not read
}

func requestOf(seq byte, caps uint32, length int) []byte {
	b := make([]byte, length)
	binary.LittleEndian.PutUint32(b, caps)
	return myPacket(seq, b)
}

// Only a greeting that offers TLS, then exactly the request for it, gets through.
func TestMySQLStart(t *testing.T) {
	good, ask := greetingOf(mysqlSSL|mysqlProtocol41), requestOf(1, mysqlSSL|mysqlProtocol41, 32)
	for name, c := range map[string]struct {
		greeting, request []byte
		greeted, passed   bool
	}{
		"tls":                  {good, ask, true, true},
		"no tls offered":       {greetingOf(mysqlProtocol41), ask, false, false},
		"an error instead":     {myPacket(0, []byte("\xff\x69\x04blocked")), ask, false, false},
		"a long greeting":      {myPacket(0, make([]byte, mysqlGreeting+1)), ask, false, false},
		"a short greeting":     {myPacket(0, []byte{10, 0}), ask, false, false},
		"no tls asked":         {good, requestOf(1, mysqlProtocol41, 32), true, false},
		"the old protocol":     {good, requestOf(1, mysqlSSL, 32), true, false},
		"a sign-in in plain":   {good, requestOf(1, mysqlSSL|mysqlProtocol41, 60), true, false},
		"another sequence":     {good, requestOf(2, mysqlSSL|mysqlProtocol41, 32), true, false},
		"tls from the first":   {good, append([]byte{0x16, 3, 1, 0, 200}, make([]byte, 200)...), true, false},
		"nothing but the head": {good, ask[:4], true, false},
	} {
		client, agentClient := net.Pipe()
		server, agentServer := net.Pipe()
		done := make(chan error, 1)
		go func() {
			done <- mysqlStart(context.Background(), agentClient, agentServer)
			agentClient.Close()
			agentServer.Close()
		}()
		end := time.Now().Add(10 * time.Second)
		_, _ = client.SetDeadline(end), server.SetDeadline(end)
		go func() { _, _ = server.Write(c.greeting) }()
		got := make([]byte, len(c.greeting))
		_, err := io.ReadFull(client, got)
		if greeted := err == nil && bytes.Equal(got, c.greeting); greeted != c.greeted {
			t.Error(name, "greeting passed on:", greeted)
		}
		go func() {
			_, _ = client.Write(c.request)
			client.Close()
		}()
		passed, _ := io.ReadAll(server)
		if (len(passed) > 0) != c.passed || c.passed && !bytes.Equal(passed, c.request) {
			t.Errorf("%s: the server got %x", name, passed)
		}
		if err := <-done; (err == nil) != c.passed {
			t.Error(name, err)
		}
		server.Close()
	}
}

func FuzzReadTLSRequest(f *testing.F) {
	f.Add(requestOf(1, mysqlSSL|mysqlProtocol41, 32))
	f.Add([]byte{32, 0, 0, 1})
	f.Fuzz(func(t *testing.T, b []byte) {
		if p, err := readTLSRequest(bytes.NewReader(b)); err == nil && (len(p) != 36 || !bytes.HasPrefix(b, p)) {
			t.Fatalf("%x", p)
		}
	})
}

func FuzzReadGreeting(f *testing.F) {
	f.Add(greetingOf(mysqlSSL))
	f.Add([]byte{1, 0, 0, 0, 10})
	f.Fuzz(func(t *testing.T, b []byte) {
		if p, err := readGreeting(bytes.NewReader(b)); err == nil && (len(p) > 4+mysqlGreeting || !bytes.HasPrefix(b, p)) {
			t.Fatalf("%x", p)
		}
	})
}
