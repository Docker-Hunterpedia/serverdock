package forward

import (
	"bytes"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// A reply that cannot be sent holds nothing else up.
func TestABlockedReplyHoldsNoLock(t *testing.T) {
	g := newTarget(t, echo)
	m, up, tcp := rig(t, Options{}), freePort(t), freePort(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) }) // before the rig's Close, which waits for the sender
	blocked := make(chan struct{}, 1)
	m.send = func(*datagramConn, []byte, udpKey) bool {
		blocked <- struct{}{}
		<-release
		return false
	}
	apply(t, m, Config{Forwards: []Forward{plain(tcp, g.addr, local), {Proto: UDP, Port: up, Target: udpTarget(t, nil), Allow: []netip.Prefix{local}}}})
	_, _ = udpOpen(t, up).Write([]byte("x"))
	<-blocked
	c := open(t, tcp)
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if !works(c) {
		t.Fatal("a TCP visitor waits for a UDP reply")
	}
}

// One datagram does not start an endless stream: answers do not keep a client.
func TestAnswersDoNotKeepAClient(t *testing.T) {
	pc, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { pc.Close(); <-done })
	go func() {
		defer close(done)
		b := make([]byte, 16)
		_, from, err := pc.ReadFromUDPAddrPort(b)
		for err == nil {
			_, err = pc.WriteToUDPAddrPort([]byte("more"), from)
			time.Sleep(20 * time.Millisecond)
		}
	}()
	m, port := rig(t, Options{}), freePort(t)
	m.t.udpNew = 300 * time.Millisecond
	apply(t, m, udp(port, netip.MustParseAddrPort(pc.LocalAddr().String()), local))
	_, _ = udpOpen(t, port).Write([]byte("x"))
	eventually(t, "the client", func() bool { return active(m) == 1 })
	eventually(t, "it to be forgotten although the target goes on", func() bool { return active(m) == 0 })
}

// Forged UDP senders fill their own table only: one TCP address holding its limit does not
// keep others off a TCP port.
func TestForgedSendersDoNotFillTheTCPTable(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	m := rig(t, Options{Now: func() time.Time { return now }})
	u := &port{key: portKey{UDP, 2000}, f: Forward{Proto: UDP, Port: 2000}}
	for i := range maxTable + 100 {
		tk, _ := m.take(u, netip.AddrFrom4([4]byte{10, 9, byte(i >> 8), byte(i)}))
		m.give(&tk)
	}
	p := &port{key: portKey{TCP, 2001}, f: Forward{Proto: TCP, Port: 2001}, conns: map[*conn]struct{}{}}
	one := netip.MustParseAddr("192.0.2.1")
	for range appClass.perAddr {
		now = now.Add(time.Second)
		m.take(p, one)
	}
	if _, why := m.take(p, netip.MustParseAddr("192.0.2.2")); why != accepted {
		t.Fatal("a new visitor is", resultNames[why])
	}
	// The UDP table empties after its window, not after a minute.
	now = now.Add(2 * time.Second)
	if m.udpTable.entry(u, netip.MustParseAddr("192.0.2.3"), now) == &u.overflow {
		t.Error("idle UDP entries stay")
	}
}

func TestTargetsAreContainersOnly(t *testing.T) {
	containers := []netip.Prefix{netip.MustParsePrefix("172.18.0.0/16"), netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("169.254.0.0/16")}
	for _, to := range []string{"127.0.0.1:80", "169.254.169.254:80", "10.0.0.1:80", "[::1]:80"} {
		cfg := Config{Forwards: []Forward{{Proto: TCP, Port: 2000, Target: netip.MustParseAddrPort(to), Public: true}}, Targets: containers}
		if cfg.Validate() == nil {
			t.Errorf("%s: accepted", to)
		}
	}
	// The bridge's gateway is inside a container subnet and is this server.
	m := New(Options{OwnAddrs: func() ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr("172.18.0.1")}, nil }})
	t.Cleanup(m.Close)
	cfg := Config{Forwards: []Forward{{Proto: TCP, Port: freePort(t), Target: netip.MustParseAddrPort("172.18.0.1:80"), Public: true}}, Targets: containers}
	if _, err := m.Apply(cfg); err == nil || !strings.Contains(err.Error(), "this server") {
		t.Error("an own address:", err)
	}
}

// unsent counts the kernel's sockets of the forwarded port that still have data queued.
func unsent(t *testing.T, port uint16) (sockets, bytes int) {
	t.Helper()
	b, err := os.ReadFile("/proc/net/tcp")
	if err != nil {
		t.Skip("no /proc/net/tcp")
	}
	want := ":" + strings.ToUpper(strconv.FormatUint(uint64(port)|0x10000, 16))[1:]
	for line := range strings.Lines(string(b)) {
		f := strings.Fields(line)
		if len(f) < 5 || !strings.HasSuffix(f[1], want) || f[3] == "0A" { // 0A: listening
			continue
		}
		tx, _, _ := strings.Cut(f[4], ":")
		if n, _ := strconv.ParseUint(tx, 16, 64); n > 1 {
			sockets++
			bytes += int(n)
		}
	}
	return sockets, bytes
}

// reader that takes nothing: a small window, so the data stays with the forwarder.
func deaf(t *testing.T, port uint16) *net.TCPConn {
	t.Helper()
	c := open(t, port)
	_ = c.SetReadBuffer(4 << 10)
	return c
}

// A connection that is cut leaves nothing in the kernel.
func TestACutLeavesNothingQueued(t *testing.T) {
	g := newTarget(t, func(c *net.TCPConn) {
		b := make([]byte, 64<<10)
		for {
			if _, err := c.Write(b); err != nil {
				return
			}
		}
	})
	m, port := rig(t, Options{}), freePort(t)
	apply(t, m, Config{Forwards: []Forward{plain(port, g.addr, local)}})
	deaf(t, port)
	eventually(t, "data to queue", func() bool { _, n := unsent(t, port); return n > 0 })
	apply(t, m, Config{})
	time.Sleep(100 * time.Millisecond)
	if s, n := unsent(t, port); s != 0 {
		t.Fatalf("%d sockets still hold %d bytes", s, n)
	}
}

// A finished connection stays counted until its last bytes have left, and then no longer
// than the drain limit.
func TestAFinishedConnectionIsCountedUntilDrained(t *testing.T) {
	msg := bytes.Repeat([]byte("x"), 300<<10)
	g := newTarget(t, func(c *net.TCPConn) {
		_, _ = c.Write(msg)
		_ = c.CloseWrite()
		_, _ = io.Copy(io.Discard, c)
	})
	m, port := rig(t, Options{}), freePort(t)
	m.t.drain = 5 * time.Second
	apply(t, m, Config{Forwards: []Forward{plain(port, g.addr, local)}})

	// Not deaf: a window that was offered small stays slow, and this one reads after all.
	c := open(t, port)
	_ = c.CloseWrite() // both sides have ended
	time.Sleep(time.Second)
	if s, _ := unsent(t, port); s == 0 || active(m) != 1 {
		t.Fatalf("%d sockets with queued data, %d counted", s, active(m))
	}
	// A client that reads after all gets everything.
	if got, err := io.ReadAll(c); err != nil || !bytes.Equal(got, msg) {
		t.Fatal(len(got), err)
	}
	eventually(t, "it to be given back", func() bool { return active(m) == 0 })

	c = deaf(t, port)
	_ = c.CloseWrite()
	began := time.Now()
	eventually(t, "the drain limit", func() bool { return active(m) == 0 && time.Since(began) > 3*time.Second })
	if s, n := unsent(t, port); s != 0 {
		t.Fatalf("after the limit %d sockets hold %d bytes", s, n)
	}
}

// Writes that do not move are limited per address and in all, the longest first. A
// connection with nothing to send and a slow download that moves are never cut.
func TestStalledWritesAreLimited(t *testing.T) {
	var readers sync.WaitGroup
	t.Cleanup(readers.Wait) // runs after the connections are closed
	sends := newTarget(t, func(c *net.TCPConn) {
		b := make([]byte, 64<<10)
		for {
			if _, err := c.Write(b); err != nil {
				return
			}
		}
	})
	quiet := newTarget(t, echo)
	m, busy, idle := rig(t, Options{}), freePort(t), freePort(t)
	apply(t, m, Config{Forwards: []Forward{plain(busy, sends.addr, local), plain(idle, quiet.addr, local)}})
	from := func(host byte, port uint16) *net.TCPConn {
		d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 4, 0, host)}}
		c, err := d.Dial("tcp", "127.0.0.1:"+strconv.Itoa(int(port)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		_ = c.SetDeadline(time.Now().Add(time.Minute))
		return c.(*net.TCPConn)
	}
	of := func(port uint16) PortStats {
		for _, s := range m.Stats() {
			if s.Port == port {
				return s
			}
		}
		return PortStats{}
	}

	silent := from(9, idle)
	if !works(silent) {
		t.Fatal("not forwarded")
	}
	// Six slow downloads of one address: more than it may have stalled.
	for range 6 {
		c := from(1, busy)
		readers.Go(func() {
			b := make([]byte, 10<<10)
			for {
				if _, err := io.ReadFull(c, b); err != nil {
					return
				}
				time.Sleep(100 * time.Millisecond) // 100 KB/s
			}
		})
	}
	time.Sleep(15 * time.Second) // three times the time a write may stand still
	if s := of(busy); s.Active != 6 || s.Counts["stalled"] != 0 {
		t.Fatalf("a moving download was cut: %d left, %v", s.Active, s.Counts)
	}

	// Readers of nothing: 4 of one address stay.
	apply(t, m, Config{Forwards: []Forward{plain(idle, quiet.addr, local)}})
	apply(t, m, Config{Forwards: []Forward{plain(busy, sends.addr, local), plain(idle, quiet.addr, local)}})
	silent = from(9, idle)
	for range 6 {
		from(2, busy)
	}
	eventually(t, "the address's limit", func() bool { return of(busy).Active == stallsAddr })
	// And 12 in all.
	for host := byte(3); host <= 6; host++ {
		for range 4 {
			from(host, busy)
		}
	}
	eventually(t, "the limit in all", func() bool { return of(busy).Active == stallsAll })
	time.Sleep(8 * time.Second)
	if n := of(busy).Active; n != stallsAll {
		t.Fatal("held", n)
	}
	if !works(silent) {
		t.Fatal("a connection with nothing to send was cut")
	}
}

// A peer that reads a trickle is not moving.
func TestATrickleCountsAsStalled(t *testing.T) {
	var readers sync.WaitGroup
	t.Cleanup(readers.Wait) // runs after the connections are closed
	g := newTarget(t, func(c *net.TCPConn) {
		b := make([]byte, 64<<10)
		for {
			if _, err := c.Write(b); err != nil {
				return
			}
		}
	})
	m, port := rig(t, Options{}), freePort(t)
	apply(t, m, Config{Forwards: []Forward{plain(port, g.addr, local)}})
	// Small segments, so that each little read is acknowledged.
	d := net.Dialer{Control: func(_, _ string, c syscall.RawConn) error {
		return c.Control(func(fd uintptr) {
			_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_MAXSEG, 536)
			_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 4<<10)
		})
	}}
	for range 6 {
		c, err := d.Dial("tcp", "127.0.0.1:"+strconv.Itoa(int(port)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		readers.Go(func() {
			b := make([]byte, 1<<10)
			for {
				if _, err := io.ReadFull(c, b); err != nil {
					return
				}
				time.Sleep(500 * time.Millisecond) // 2 KB/s
			}
		})
	}
	eventually(t, "the address's limit", func() bool { return active(m) == stallsAddr })
}

// Nothing is left that wakes up when there is no connection.
func TestNoStalledStateWithoutConnections(t *testing.T) {
	g := newTarget(t, echo)
	m, port := rig(t, Options{}), freePort(t)
	apply(t, m, Config{Forwards: []Forward{plain(port, g.addr, local)}})
	c := open(t, port)
	if !works(c) {
		t.Fatal("not forwarded")
	}
	c.Close()
	eventually(t, "it to be given back", func() bool { return active(m) == 0 })
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.stalled) != 0 {
		t.Error(len(m.stalled))
	}
}
