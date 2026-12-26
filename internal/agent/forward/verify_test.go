package forward

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
)

// Nothing reaches a target that Verify refuses, and it is asked for every connection.
func TestVerifyStandsBeforeEveryConnection(t *testing.T) {
	var reached atomic.Int32
	g := newTarget(t, func(c *net.TCPConn) {
		b := make([]byte, 64)
		for {
			n, err := c.Read(b)
			if n > 0 {
				reached.Add(1)
				_, _ = c.Write(b[:n])
			}
			if err != nil {
				return
			}
		}
	})
	var ok atomic.Bool
	m, port := rig(t, clock()), freePort(t)
	f := plain(port, g.addr, netip.MustParsePrefix("127.21.0.0/16"))
	f.Database = true
	f.Handshake = func(_ context.Context, c net.Conn) (net.Conn, error) { return c, nil }
	f.Verify = func(context.Context) error {
		if ok.Load() {
			return nil
		}
		return errors.New("started again")
	}
	apply(t, m, Config{Forwards: []Forward{f}})
	if served(dialFrom(t, port, 21, 1)) {
		t.Fatal("served though refused")
	}
	ok.Store(true)
	if !served(dialFrom(t, port, 21, 2)) {
		t.Fatal("refused though verified")
	}
	ok.Store(false)
	before := reached.Load()
	if served(dialFrom(t, port, 21, 3)) || reached.Load() != before {
		t.Fatal("the target was reached", reached.Load())
	}
}
