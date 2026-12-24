package forward

import (
	"bytes"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"
)

// udpTarget answers each datagram with itself, or with reply.
func udpTarget(t testing.TB, reply []byte) netip.AddrPort {
	t.Helper()
	pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		b := make([]byte, 64<<10)
		for {
			n, from, err := pc.ReadFromUDPAddrPort(b)
			if err != nil {
				return
			}
			out := b[:n]
			if reply != nil {
				out = reply
			}
			_, _ = pc.WriteToUDPAddrPort(out, from)
		}
	})
	t.Cleanup(func() { pc.Close(); wg.Wait() })
	return netip.MustParseAddrPort(pc.LocalAddr().String())
}

func udpOpen(t testing.TB, port uint16) *net.UDPConn {
	t.Helper()
	c, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func ask(c *net.UDPConn, send []byte, wait time.Duration) []byte {
	if _, err := c.Write(send); err != nil {
		return nil
	}
	_ = c.SetReadDeadline(time.Now().Add(wait))
	b := make([]byte, 64<<10)
	n, err := c.Read(b)
	if err != nil {
		return nil
	}
	return b[:n]
}

func udp(port uint16, to netip.AddrPort, allow ...netip.Prefix) Config {
	return Config{Forwards: []Forward{{Proto: UDP, Port: port, Target: to, Allow: allow}}}
}

func active(m *Manager) int { return m.Stats()[0].Active }

func TestUDPForwardsAndForgets(t *testing.T) {
	m, port := rig(t, Options{}), freePort(t)
	m.t.udpNew, m.t.udpSilence = 300*time.Millisecond, 2*time.Second
	apply(t, m, udp(port, udpTarget(t, nil), local))
	once, talker := udpOpen(t, port), udpOpen(t, port)
	if string(ask(once, []byte("a"), time.Second)) != "a" || string(ask(talker, []byte("b"), time.Second)) != "b" {
		t.Fatal("not forwarded")
	}
	// It answers the answer: a sender that is really there.
	if string(ask(talker, []byte("c"), time.Second)) != "c" {
		t.Fatal("the second")
	}
	time.Sleep(700 * time.Millisecond)
	if n := active(m); n != 1 {
		t.Fatal("the one that never answered back is forgotten, the other kept:", n)
	}
	eventually(t, "silence to end it", func() bool { return active(m) == 0 })
}

func TestUDPRefusalsAndSizes(t *testing.T) {
	m, port := rig(t, Options{}), freePort(t)
	to := udpTarget(t, nil)
	apply(t, m, udp(port, to, other))
	if ask(udpOpen(t, port), []byte("x"), 200*time.Millisecond) != nil || active(m) != 0 || count(m, "address") != 1 {
		t.Fatal("not listed", m.Stats())
	}
	apply(t, m, udp(port, to, local))
	c := udpOpen(t, port)
	if ask(c, make([]byte, maxDatagram+1), 200*time.Millisecond) != nil || active(m) != 0 || m.Stats()[0].Dropped != 1 {
		t.Fatal("a large datagram", m.Stats())
	}
	if got := ask(c, make([]byte, maxDatagram), time.Second); len(got) != maxDatagram {
		t.Fatal("4 KiB", len(got))
	}
	// A large answer is dropped too.
	apply(t, m, udp(port, udpTarget(t, bytes.Repeat([]byte("x"), maxDatagram+1)), local))
	if ask(udpOpen(t, port), []byte("x"), 300*time.Millisecond) != nil || m.Stats()[0].Dropped != 2 {
		t.Fatal("a large answer", m.Stats())
	}
}

func TestUDPOwnAddressesAreRefused(t *testing.T) {
	m, port := rig(t, Options{}), freePort(t)
	apply(t, m, udp(port, udpTarget(t, nil), local))
	// Set after Apply: with it the test's target would be an own address.
	m.mu.Lock()
	m.own = []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	m.mu.Unlock()
	if ask(udpOpen(t, port), []byte("x"), 200*time.Millisecond) != nil || active(m) != 0 {
		t.Fatal("this server's own address")
	}
	// The product's list has loopback in it, and all of loopback is then refused.
	own, err := interfaceAddrs()
	if err != nil || len(own) == 0 {
		t.Fatal(own, err)
	}
	m.own = own
	if m.allowed(&forged, netip.MustParseAddr("127.9.9.9")) {
		t.Error("loopback")
	}
}

var forged = port{f: Forward{Proto: UDP, Public: true}}

func TestUDPApplyCuts(t *testing.T) {
	a, b := udpTarget(t, []byte("a")), udpTarget(t, []byte("b"))
	m, port := rig(t, Options{}), freePort(t)
	apply(t, m, udp(port, a, local))
	c := udpOpen(t, port)
	if string(ask(c, []byte("x"), time.Second)) != "a" {
		t.Fatal("not forwarded")
	}
	apply(t, m, udp(port, a, local, other))
	if active(m) != 1 {
		t.Fatal("cut although still allowed")
	}
	apply(t, m, udp(port, b, local))
	if active(m) != 0 || string(ask(c, []byte("x"), time.Second)) != "b" {
		t.Fatal("the target changed")
	}
	apply(t, m, udp(port, b, other))
	if active(m) != 0 || ask(c, []byte("x"), 200*time.Millisecond) != nil {
		t.Fatal("no longer allowed")
	}
	if m.udpClients != 0 {
		t.Error("not given back", m.udpClients)
	}
}

// A target that does not listen yet does not end the client, and nothing spins.
func TestUDPTargetNotListening(t *testing.T) {
	m, port := rig(t, Options{}), freePort(t)
	m.t.udpNew = 300 * time.Millisecond
	apply(t, m, udp(port, netip.MustParseAddrPort("127.0.0.1:9"), local))
	ask(udpOpen(t, port), []byte("x"), 100*time.Millisecond)
	if active(m) != 1 {
		t.Fatal(m.Stats())
	}
	eventually(t, "it to be forgotten", func() bool { return active(m) == 0 })
}

// On a server with several addresses a UDP answer leaves from the one the client wrote to,
// with the listener on every address.
func TestUDPAnswersFromTheAddressWrittenTo(t *testing.T) {
	m, port := rig(t, Options{}), freePort(t)
	m.opt.Host = ""
	apply(t, m, udp(port, udpTarget(t, nil), local))
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// One sender to two addresses: two flows, each answered from its own.
	for _, to := range []string{"127.0.0.2", "127.0.0.1", "127.0.0.2"} {
		server := netip.AddrPortFrom(netip.MustParseAddr(to), port)
		if _, err := c.WriteToUDPAddrPort([]byte(to), server); err != nil {
			t.Fatal(err)
		}
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		b := make([]byte, 64)
		n, from, err := c.ReadFromUDPAddrPort(b)
		if err != nil || string(b[:n]) != to || from != server {
			t.Fatalf("wrote to %s: %q from %s, %v", to, b[:n], from, err)
		}
	}
	if active(m) != 2 {
		t.Error("flows", active(m))
	}
}
