package forward

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
)

// A port whose server speaks first: the target is dialled, what Greet passes on arrives
// before anything else, and a refusal there ends both sides.
func TestGreet(t *testing.T) {
	m := rig(t, Options{})
	got := make(chan string, 8)
	g := newTarget(t, func(c *net.TCPConn) {
		_, _ = c.Write([]byte("hello"))
		b, _ := io.ReadAll(c)
		got <- string(b)
	})
	port := freePort(t)
	greet := func(_ context.Context, client, target net.Conn) error {
		b := make([]byte, 5)
		if _, err := io.ReadFull(target, b); err != nil {
			return err
		}
		if _, err := client.Write(b); err != nil {
			return err
		}
		if _, err := io.ReadFull(client, b); err != nil {
			return err
		}
		if string(b) != "start" {
			return errors.New("refused")
		}
		_, err := target.Write(b)
		return err
	}
	apply(t, m, Config{Forwards: []Forward{{Proto: TCP, Port: port, Target: g.addr, Database: true, Greet: greet,
		Allow: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/16")}}}})
	for send, want := range map[string]string{"start": "startmore", "plain": ""} {
		c := open(t, port)
		b := make([]byte, 5)
		if _, err := io.ReadFull(c, b); err != nil || string(b) != "hello" {
			t.Fatal(string(b), err)
		}
		_, _ = c.Write([]byte(send))
		if want == "" {
			if !closed(c) {
				t.Fatal("not closed")
			}
		} else {
			_, _ = c.Write([]byte("more"))
			_ = c.CloseWrite()
		}
		if s := <-got; s != want {
			t.Errorf("%s: the target got %q", send, s)
		}
	}
	// The refused one, and the one that was passed on and never finished any TLS.
	eventually(t, "both to be counted", func() bool { return count(m, resultNames[failedHandshake]) == 2 })
}
