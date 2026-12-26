package forward

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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

// A finished connection stays counted until its last bytes have left, and is aborted only
// after a time without progress.
func TestAFinishedConnectionIsCountedUntilDrained(t *testing.T) {
	msg := bytes.Repeat([]byte("x"), 24<<10) // more than the reader's buffer holds
	g := newTarget(t, func(c *net.TCPConn) {
		_, _ = c.Write(msg)
		_ = c.CloseWrite()
		_, _ = io.Copy(io.Discard, c)
	})
	m, port := rig(t, Options{}), freePort(t)
	m.t.drain = 8 * time.Second
	apply(t, m, Config{Forwards: []Forward{plain(port, g.addr, local)}})

	c := slowReader(t, port, 1)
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

	c = slowReader(t, port, 1)
	_ = c.CloseWrite()
	// The limit starts when the forwarder has handed the kernel everything. Whether that fits
	// its small send buffer depends on how the kernel packs it, so the reader takes a little
	// until it has.
	little := make([]byte, 512)
	for end := time.Now().Add(10 * time.Second); !sentItsEnd(t, port, c); time.Sleep(50 * time.Millisecond) {
		if _, err := io.ReadFull(c, little); err != nil || time.Now().After(end) {
			t.Fatal("the forwarder did not hand everything over:", err)
		}
	}
	began := time.Now()
	if s, _ := unsent(t, port); s == 0 {
		t.Fatal("nothing is left to drain")
	}
	eventually(t, "the drain limit", func() bool { return active(m) == 0 && time.Since(began) > 6*time.Second })
	if s, n := unsent(t, port); s != 0 {
		t.Fatalf("after the limit %d sockets hold %d bytes", s, n)
	}
}

// sentItsEnd reports whether the forwarder's socket to c has queued its end of data: states
// FIN_WAIT1, LAST_ACK and CLOSING.
func sentItsEnd(t *testing.T, port uint16, c net.Conn) bool {
	t.Helper()
	b, err := os.ReadFile("/proc/net/tcp")
	if err != nil {
		t.Skip("no /proc/net/tcp")
	}
	local, remote := fmt.Sprintf(":%04X", port), fmt.Sprintf(":%04X", c.LocalAddr().(*net.TCPAddr).Port)
	for line := range strings.Lines(string(b)) {
		f := strings.Fields(line)
		if len(f) > 3 && strings.HasSuffix(f[1], local) && strings.HasSuffix(f[2], remote) {
			return f[3] == "04" || f[3] == "09" || f[3] == "0B"
		}
	}
	return false
}

// slowReader connects from 127.4.0.host with a small window and small segments, so that
// each little read is acknowledged.
func slowReader(t *testing.T, port uint16, host byte) *net.TCPConn {
	t.Helper()
	d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 4, 0, host)}, Control: func(_, _ string, c syscall.RawConn) error {
		return c.Control(func(fd uintptr) {
			_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_MAXSEG, 536)
			_ = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 4<<10)
		})
	}}
	c, err := d.Dial("tcp", "127.0.0.1:"+strconv.Itoa(int(port)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_ = c.SetDeadline(time.Now().Add(time.Minute))
	return c.(*net.TCPConn)
}

// read takes perSecond bytes a second until the connection ends, and reports how many came.
func read(c net.Conn, perSecond int) (n int) {
	b := make([]byte, perSecond/10)
	for {
		got, err := io.ReadFull(c, b)
		n += got
		if err != nil {
			return n
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// A target that never stops sending.
func endless(t *testing.T) *target {
	return newTarget(t, func(c *net.TCPConn) {
		b := make([]byte, 64<<10)
		for {
			if _, err := c.Write(b); err != nil {
				return
			}
		}
	})
}

// clock moves on at each look, so that no address is ever over its rate.
func clock() Options {
	var n atomic.Int64
	return Options{Now: func() time.Time { return time.Unix(1_000_000+n.Add(1), 0) }}
}

// Slow is not a fault: lines of 8 and 40 KB a second are kept, however many there are.
func TestSlowReadersAreKept(t *testing.T) {
	m, port := rig(t, Options{}), freePort(t)
	var readers sync.WaitGroup
	t.Cleanup(readers.Wait) // runs after the connections are closed
	apply(t, m, Config{Forwards: []Forward{plain(port, endless(t).addr, local)}})
	for i := range 12 {
		c := open(t, port)
		rate := []int{8 << 10, 40 << 10}[i%2]
		readers.Go(func() { read(c, rate) })
	}
	time.Sleep(15 * time.Second)
	if n := active(m); n != 12 {
		t.Fatal("of 12 slow downloads are left", n)
	}
}

// Strangers that read nothing cost a database client that pauses nothing.
func TestAPausedDatabaseClientSurvivesStrangers(t *testing.T) {
	msg := bytes.Repeat([]byte("row\n"), 1<<20)
	g := newTarget(t, func(c *net.TCPConn) {
		_, _ = c.Write(msg)
		_ = c.CloseWrite()
		_, _ = io.Copy(io.Discard, c)
	})
	m, db, app := rig(t, Options{}), freePort(t), freePort(t)
	apply(t, m, Config{Forwards: []Forward{
		{Proto: TCP, Port: db, Target: g.addr, Database: true, Allow: []netip.Prefix{one32},
			Handshake: func(_ context.Context, c net.Conn) (net.Conn, error) { return c, nil }},
		plain(app, endless(t).addr, local)}})
	c := open(t, db)
	if _, err := c.Write([]byte("select")); err != nil {
		t.Fatal(err)
	}
	for i := range 16 {
		slowReader(t, app, byte(10+i/4))
	}
	time.Sleep(12 * time.Second) // it thinks
	_ = c.SetDeadline(time.Now().Add(time.Minute))
	_ = c.CloseWrite()
	if got, err := io.ReadAll(c); err != nil || !bytes.Equal(got, msg) {
		t.Fatal("the database client got", len(got), "of", len(msg), err)
	}
}

// A client that has ended its side and reads slowly gets everything.
func TestAHalfClosedSlowClientGetsEverything(t *testing.T) {
	msg := bytes.Repeat([]byte("x"), 100<<10)
	g := newTarget(t, func(c *net.TCPConn) {
		_, _ = c.Write(msg)
		_ = c.CloseWrite()
		_, _ = io.Copy(io.Discard, c)
	})
	m, port := rig(t, Options{}), freePort(t)
	m.t.drain = 2 * time.Second
	apply(t, m, Config{Forwards: []Forward{plain(port, g.addr, local)}})
	c := slowReader(t, port, 1)
	_ = c.CloseWrite()
	if n := read(c, 8<<10); n != len(msg) {
		t.Fatal("got", n, "of", len(msg))
	}
}

// held is what the kernel holds in the forwarder's own sockets: the queues of those on its
// port and of those it dialled to the target.
func held(t *testing.T, port uint16, to netip.AddrPort) (total int) {
	t.Helper()
	b, err := os.ReadFile("/proc/net/tcp")
	if err != nil {
		t.Skip("no /proc/net/tcp")
	}
	hex := func(p uint16) string { return fmt.Sprintf(":%04X", p) }
	for line := range strings.Lines(string(b)) {
		f := strings.Fields(line)
		if len(f) < 5 || f[3] == "0A" || (!strings.HasSuffix(f[1], hex(port)) && !strings.HasSuffix(f[2], hex(to.Port()))) {
			continue
		}
		tx, rx, _ := strings.Cut(f[4], ":")
		for _, q := range []string{tx, rx} {
			n, _ := strconv.ParseUint(q, 16, 64)
			total += int(n)
		}
	}
	return total
}

// 128 answers of 500 KB that nobody reads: what the forwarder's sockets hold is bounded by
// their small buffers, and nobody is cut.
func TestUnreadAnswersAreBounded(t *testing.T) {
	answer := make([]byte, 500<<10)
	g := newTarget(t, func(c *net.TCPConn) {
		_, _ = c.Write(answer)
		_, _ = io.Copy(io.Discard, c)
	})
	m, port := rig(t, clock()), freePort(t)
	apply(t, m, Config{Forwards: []Forward{plain(port, g.addr, local)}})
	for i := range 128 {
		d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 5, 0, byte(1+i/32))}}
		c, err := d.Dial("tcp", "127.0.0.1:"+strconv.Itoa(int(port)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
	}
	time.Sleep(3 * time.Second)
	n, kept := held(t, port, g.addr), active(m)
	t.Logf("%d connections, %d KB queued in the forwarder's sockets", kept, n>>10)
	if kept != 128 || n > 128*128<<10 {
		t.Fatal(kept, "connections hold", n)
	}
}

// Fast connections take large buffers from one budget, an address only its share of it,
// and give them back. The others go on with small ones.
func TestFastConnectionsShareABudget(t *testing.T) {
	m, down, up := rig(t, clock()), freePort(t), freePort(t)
	m.budget, m.share = budgetFor(1 << 30) // whatever this machine has
	all1, addr1 := m.budget/growCost*growCost, m.share/growCost*growCost
	sink := newTarget(t, func(c *net.TCPConn) { _, _ = io.Copy(io.Discard, c) })
	apply(t, m, Config{Forwards: []Forward{plain(down, endless(t).addr, local), plain(up, sink.addr, local)}})
	spent := func() (all, most int) {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, n := range m.spentBy {
			most = max(most, n)
		}
		return m.spent, most
	}
	var clients sync.WaitGroup
	var conns []net.Conn
	var got atomic.Int64
	start := func(port uint16, host byte, n int) {
		for range n {
			d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 6, 0, host)}}
			c, err := d.Dial("tcp", "127.0.0.1:"+strconv.Itoa(int(port)))
			if err != nil {
				t.Fatal(err)
			}
			conns = append(conns, c)
			clients.Go(func() {
				b := make([]byte, 32<<10)
				for {
					var n int
					var err error
					if port == up {
						n, err = c.Write(b)
					} else {
						n, err = c.Read(b)
					}
					got.Add(int64(n))
					if err != nil {
						return
					}
				}
			})
		}
	}
	closeAll := func() {
		for _, c := range conns {
			c.Close()
		}
		conns = nil
		clients.Wait()
	}
	t.Cleanup(closeAll)

	start(up, 1, 1)
	eventually(t, "an upload to take a large buffer", func() bool { all, _ := spent(); return all == growCost })
	start(down, 1, 15)
	eventually(t, "the address's share", func() bool { _, most := spent(); return most == addr1 })
	for host := byte(2); host <= 6; host++ {
		start(down, host, 12)
	}
	eventually(t, "the whole budget", func() bool { all, _ := spent(); return all == all1 })
	time.Sleep(time.Second)
	held := func() (n int) {
		for _, s := range m.Stats() {
			n += s.Active
		}
		return n
	}
	if all, most := spent(); all > all1 || most > addr1 || held() != len(conns) {
		t.Fatal(all, most, held(), len(conns))
	}
	before := got.Load()
	start(down, 7, 1) // nothing is left for it, and it is served
	eventually(t, "data", func() bool { return got.Load() > before+1<<20 })
	closeAll()
	eventually(t, "the budget to come back", func() bool { all, _ := spent(); return all == 0 && held() == 0 })
}

// A small window must not be smaller than two segments: over loopback's 64 KB segments a TLS
// upload would all but stop.
func TestASmallConnectionKeepsMoving(t *testing.T) {
	const size = 64 << 20
	got := make(chan int64, 1)
	g := newTarget(t, func(c *net.TCPConn) {
		n, _ := io.Copy(io.Discard, c)
		got <- n
	})
	cert := selfSigned(t)
	m, port := rig(t, Options{}), freePort(t)
	m.spent = m.budget // nothing left to grow with
	apply(t, m, Config{Forwards: []Forward{{Proto: TCP, Port: port, Target: g.addr, Database: true, Allow: []netip.Prefix{one32},
		Handshake: func(ctx context.Context, c net.Conn) (net.Conn, error) {
			s := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}})
			return s, s.HandshakeContext(ctx)
		}}}})
	c := tls.Client(open(t, port), &tls.Config{InsecureSkipVerify: true})
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	b := make([]byte, 64<<10)
	for range size / len(b) {
		if _, err := c.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if n := <-got; n != size {
		t.Fatal("arrived", n)
	}
}

func TestTheBudgetFollowsTheServersMemory(t *testing.T) {
	for _, c := range []struct {
		total     uint64
		all, addr int
	}{
		{1 << 30, 16 << 20, 8 << 20},
		{980 << 20, 980 << 14, 980 << 13}, // a "1 GB" server as it reports itself
		{2 << 30, 32 << 20, 8 << 20},
		{16 << 30, 32 << 20, 8 << 20},
		{512 << 20, 8 << 20, 4 << 20},
		{0, smallHost, smallHost / 2},
	} {
		if all, addr := budgetFor(c.total); all != c.all || addr != c.addr {
			t.Errorf("%d bytes: %d and %d", c.total, all, addr)
		}
	}
}

// dialFrom connects to a forwarded port from 127.net.0.host.
func dialFrom(t *testing.T, port uint16, net2, host byte) *net.TCPConn {
	t.Helper()
	d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, net2, 0, host)}}
	c, err := d.Dial("tcp", "127.0.0.1:"+strconv.Itoa(int(port)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c.(*net.TCPConn)
}

func served(c net.Conn) bool {
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	return works(c)
}

// Idle connections of a few addresses on a few ports do not lock the other apps out.
func TestIdleConnectionsLeaveRoomForOtherApps(t *testing.T) {
	g := newTarget(t, echo)
	one := func(addresses, ports int) {
		m := rig(t, clock())
		var cfg Config
		for range 11 {
			cfg.Forwards = append(cfg.Forwards, plain(freePort(t), g.addr, local))
		}
		apply(t, m, cfg)
		for a := range addresses {
			for k := range ports {
				for range appClass.perAddr {
					dialFrom(t, cfg.Forwards[(a+k)%ports].Port, 8, byte(1+a))
				}
			}
		}
		if !served(dialFrom(t, cfg.Forwards[10].Port, 8, 200)) {
			t.Errorf("%d addresses on %d ports lock out another app", addresses, ports)
		}
		m.Close()
	}
	one(1, 10)
	one(4, 3)
	one(6, 3) // the per-address cap alone would let these take every place
}

// With every UDP place taken, a new visitor of another port still gets one.
func TestAFullUDPForwarderStillServesAnotherPort(t *testing.T) {
	m := rig(t, clock())
	to := udpTarget(t, nil)
	var cfg Config
	for range 5 {
		cfg.Forwards = append(cfg.Forwards, Forward{Proto: UDP, Port: freePort(t), Target: to, Allow: []netip.Prefix{local}})
	}
	apply(t, m, cfg)
	clients := 0
	for p := range 4 {
		for i := range udpLimit.perPort {
			c, err := net.DialUDP("udp", &net.UDPAddr{IP: net.IPv4(127, byte(20+p), byte(i), 1)}, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(cfg.Forwards[p].Port)})
			if err != nil {
				t.Fatal(err)
			}
			_, _ = c.Write([]byte("x"))
			c.Close()
			if clients++; clients%64 == 0 { // not faster than the socket is read
				time.Sleep(20 * time.Millisecond)
			}
		}
	}
	count := func() (n int) {
		for _, s := range m.Stats() {
			n += s.Active
		}
		return n
	}
	eventually(t, "the places to fill", func() bool { return count() > maxUDPClients*9/10 })
	for _, f := range []Forward{cfg.Forwards[4], cfg.Forwards[0]} {
		if got := ask(udpOpen(t, f.Port), []byte("hello"), 3*time.Second); string(got) != "hello" {
			t.Fatalf("a visitor of port %d got %q", f.Port, got)
		}
	}
	if n := count(); n > maxUDPClients {
		t.Fatal(n, "clients")
	}
}

// Idle connections give their large buffers back to one that moves.
func TestIdleConnectionsGiveBuffersBack(t *testing.T) {
	msg := make([]byte, 4<<20)
	g := newTarget(t, func(c *net.TCPConn) {
		_, _ = c.Write(msg)
		_, _ = io.Copy(io.Discard, c) // then nothing more, and open
	})
	m, port := rig(t, clock()), freePort(t)
	m.t.idle = 500 * time.Millisecond
	m.budget, m.share = 2*growCost, 2*growCost
	apply(t, m, Config{Forwards: []Forward{plain(port, g.addr, local)}})
	of := func(host byte) int {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.spentBy[netip.AddrFrom4([4]byte{127, 9, 0, host})]
	}
	download := func(host byte) {
		c := dialFrom(t, port, 9, host)
		_ = c.SetDeadline(time.Now().Add(30 * time.Second))
		if _, err := io.CopyN(io.Discard, c, int64(len(msg))); err != nil {
			t.Fatal(err)
		}
	}
	download(1)
	download(1)
	eventually(t, "the budget to be taken", func() bool { return of(1) == 2*growCost })
	time.Sleep(time.Second)
	download(2)
	eventually(t, "a buffer for the one that moves", func() bool { return of(2) == growCost })
	if of(1) != growCost || active(m) != 3 {
		t.Fatal("the idle one holds", of(1), "and", active(m), "are connected")
	}
}

// Every place taken by five addresses, six connections each on ten ports: no port holds
// enough to be refused the last places, and the next app is still served.
func TestAFullForwarderStillServesTheNextApp(t *testing.T) {
	g := newTarget(t, echo)
	m := rig(t, clock())
	var cfg Config
	for range 11 {
		cfg.Forwards = append(cfg.Forwards, plain(freePort(t), g.addr, local))
	}
	apply(t, m, cfg)
	var first net.Conn
	for a := range 5 {
		for p := range 10 {
			for range 6 {
				c := dialFrom(t, cfg.Forwards[p].Port, 12, byte(1+a))
				if first == nil {
					first = c
				}
			}
		}
	}
	held := func() (n int) {
		for _, s := range m.Stats() {
			n += s.Active
		}
		return n
	}
	eventually(t, "every place to be taken", func() bool { return held() == maxAppConns })
	for _, f := range []Forward{cfg.Forwards[10], cfg.Forwards[10], cfg.Forwards[10]} {
		if !served(dialFrom(t, f.Port, 12, 200)) {
			t.Fatal("the next app is refused")
		}
	}
	if n := held(); n != maxAppConns {
		t.Fatal(n, "connections")
	}
	// Another newcomer takes its place from the addresses that hold 60, on any port.
	if !served(dialFrom(t, cfg.Forwards[1].Port, 12, 201)) {
		t.Error("a new address is refused while others hold 60")
	}
}

// A flood of senders that never answer back does not end a real session of the same port:
// its datagrams go on from the same socket.
func TestAFloodDoesNotEndARealSession(t *testing.T) {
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
	m, port := rig(t, clock()), freePort(t)
	apply(t, m, udp(port, pc.LocalAddr().(*net.UDPAddr).AddrPort(), local))
	visitor := udpOpen(t, port)
	socket := ask(visitor, []byte("a"), 3*time.Second)
	if again := ask(visitor, []byte("b"), 3*time.Second); len(socket) == 0 || !bytes.Equal(socket, again) {
		t.Fatal("no session:", socket, again)
	}
	for i := range udpLimit.perPort + 100 {
		c, err := net.DialUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 30, byte(i/250), byte(1+i%250))}, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = c.Write([]byte("x"))
		c.Close()
		if i%64 == 63 { // not faster than the socket is read
			time.Sleep(20 * time.Millisecond)
		}
	}
	eventually(t, "the port to be full", func() bool { return active(m) == udpLimit.perPort })
	time.Sleep(200 * time.Millisecond)
	if got := ask(visitor, []byte("c"), 3*time.Second); !bytes.Equal(got, socket) {
		t.Fatalf("the session was ended: %q, then %q", socket, got)
	}
}

// A byte now and then does not keep a large buffer from a connection that moves.
func TestATrickleDoesNotKeepABuffer(t *testing.T) {
	msg := make([]byte, 4<<20)
	g := newTarget(t, func(c *net.TCPConn) {
		_, _ = c.Write(msg)
		for {
			time.Sleep(50 * time.Millisecond)
			if _, err := c.Write([]byte("x")); err != nil {
				return
			}
		}
	})
	m, port := rig(t, clock()), freePort(t)
	m.t.idle = 500 * time.Millisecond
	m.budget, m.share = 2*growCost, 2*growCost
	apply(t, m, Config{Forwards: []Forward{plain(port, g.addr, local)}})
	of := func(host byte) int {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.spentBy[netip.AddrFrom4([4]byte{127, 13, 0, host})]
	}
	download := func(host byte) {
		c := dialFrom(t, port, 13, host)
		_ = c.SetDeadline(time.Now().Add(time.Minute))
		if _, err := io.CopyN(io.Discard, c, int64(len(msg))); err != nil {
			t.Fatal(err)
		}
		go func() { _, _ = io.Copy(io.Discard, c) }() // the trickle is read
	}
	download(1)
	download(1)
	eventually(t, "the budget to be taken", func() bool { return of(1) == 2*growCost })
	time.Sleep(time.Second)
	download(2)
	eventually(t, "a buffer for the one that moves", func() bool { return of(2) == growCost })
}
