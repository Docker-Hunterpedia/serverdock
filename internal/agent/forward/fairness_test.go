package forward

// Who gives way when every place is taken (plan 0043, D): the security review's scenarios.

import (
	"bytes"
	"net"
	"testing"
	"time"
)

// Eight addresses hold a whole UDP port with sessions that answered back. A newcomer still
// keeps its session while forged senders trickle in: one, two or eight of them in a round
// trip, as 5, 50 and 200 a second make with 40 ms.
func TestNewcomersGetThroughATrickle(t *testing.T) {
	pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() { // answers with the address it saw: the session's socket
		b := make([]byte, 64)
		for {
			_, from, err := pc.ReadFromUDPAddrPort(b)
			if err != nil {
				return
			}
			_, _ = pc.WriteToUDPAddrPort([]byte(from.String()), from)
		}
	}()
	from := func(t *testing.T, port uint16, b, c, d byte) *net.UDPConn {
		s, err := net.DialUDP("udp", &net.UDPAddr{IP: net.IPv4(127, b, c, d)}, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	}
	for _, perTrip := range []int{1, 2, 8} {
		m, port := rig(t, clock()), freePort(t)
		apply(t, m, udp(port, pc.LocalAddr().(*net.UDPAddr).AddrPort(), local))
		for a := range 8 {
			for range udpShare / 2 {
				h := from(t, port, 31, 0, byte(1+a))
				if ask(h, []byte("a"), 3*time.Second) == nil || ask(h, []byte("b"), 3*time.Second) == nil {
					t.Fatal("no session")
				}
			}
		}
		lost, forged := 0, 0
		for i := range 20 {
			visitor := from(t, port, 32, 0, byte(1+i))
			socket := ask(visitor, []byte("a"), 3*time.Second)
			for range perTrip {
				forged++
				_, _ = from(t, port, 33, byte(forged/250), byte(1+forged%250)).Write([]byte("x"))
			}
			time.Sleep(5 * time.Millisecond)
			if got := ask(visitor, []byte("b"), 3*time.Second); socket == nil || !bytes.Equal(got, socket) {
				lost++
			}
		}
		if lost > 0 {
			t.Errorf("%d forged a round trip: %d of 20 newcomers lost their session", perTrip, lost)
		}
	}
}

// An app has 128 quiet clients. Five addresses that open all they can, spread over small
// ports, end none of those connections, and the next app is still served.
func TestAFewAddressesDoNotEndQuietConnections(t *testing.T) {
	g := newTarget(t, echo)
	m := rig(t, clock())
	var cfg Config
	for range 12 {
		cfg.Forwards = append(cfg.Forwards, plain(freePort(t), g.addr, local))
	}
	apply(t, m, cfg)
	held := func() (n int) {
		for _, s := range m.Stats() {
			n += s.Active
		}
		return n
	}
	var quiet []net.Conn
	for i := range appClass.perPort {
		quiet = append(quiet, dialFrom(t, cfg.Forwards[0].Port, 14, byte(1+i)))
	}
	eventually(t, "the quiet clients", func() bool { return held() == len(quiet) })
	for a := range 5 {
		for i := range maxAddrConns {
			dialFrom(t, cfg.Forwards[1+i%10].Port, 15, byte(1+a))
		}
	}
	eventually(t, "every place to be taken", func() bool { return held() == maxAppConns })
	for range 3 {
		if !served(dialFrom(t, cfg.Forwards[11].Port, 15, 200)) {
			t.Fatal("the next app is refused")
		}
	}
	lost := 0
	for _, c := range quiet {
		if !served(c) {
			lost++
		}
	}
	if lost > 0 {
		t.Fatalf("%d of %d quiet connections were ended", lost, len(quiet))
	}
}
