package forward

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	if os.Getenv(peerEnv) != "" {
		peer()
		return
	}
	goleak.VerifyTestMain(m)
}

var (
	local = netip.MustParsePrefix("127.0.0.0/8")
	other = netip.MustParsePrefix("192.0.2.0/24")
	one32 = netip.MustParsePrefix("127.0.0.1/32") // a database's list may not be as wide as local
)

// rig is a Manager on loopback whose "own addresses" do not include loopback, so that tests
// can send UDP from it.
func rig(t testing.TB, opt Options) *Manager {
	t.Helper()
	opt.Host = "127.0.0.1"
	if opt.OwnAddrs == nil {
		opt.OwnAddrs = func() ([]netip.Addr, error) { return nil, nil }
	}
	m := New(opt)
	m.loopbackTargets = true // the tests' targets are on loopback
	t.Cleanup(m.Close)
	return m
}

// given holds the ports freePort has handed out, so that one test gets no port twice.
var given sync.Map

// freePort is free for TCP and for UDP: a test that holds hundreds of UDP sockets otherwise
// gets the number of one of them now and then, and its forward cannot open.
func freePort(t testing.TB) uint16 {
	t.Helper()
	for range 100 {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := uint16(ln.Addr().(*net.TCPAddr).Port)
		u, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)})
		ln.Close()
		if err != nil {
			continue
		}
		u.Close()
		if _, dup := given.LoadOrStore(port, true); !dup {
			return port
		}
	}
	t.Fatal("no free port")
	return 0
}

// target is a TCP server that runs serve for each connection and counts them.
type target struct {
	addr  netip.AddrPort
	conns atomic.Int64
}

func newTarget(t testing.TB, serve func(*net.TCPConn)) *target {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g := &target{addr: netip.MustParseAddrPort(ln.Addr().String())}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var open []net.Conn
	wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			g.conns.Add(1)
			mu.Lock()
			open = append(open, c)
			mu.Unlock()
			wg.Go(func() {
				defer c.Close()
				serve(c.(*net.TCPConn))
			})
		}
	})
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		for _, c := range open {
			c.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
	return g
}

func echo(c *net.TCPConn) { _, _ = io.Copy(c, c) }

// targets is where the tests' targets are.
var targets = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}

func apply(t testing.TB, m *Manager, cfg Config) []Status {
	t.Helper()
	cfg.Targets = targets
	st, err := m.Apply(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func open(t testing.TB, port uint16) *net.TCPConn {
	t.Helper()
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(int(port)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	return c.(*net.TCPConn)
}

// works sends a line and reads it back.
func works(c net.Conn) bool {
	if _, err := c.Write([]byte("ping\n")); err != nil {
		return false
	}
	b := make([]byte, 5)
	_, err := io.ReadFull(c, b)
	return err == nil && string(b) == "ping\n"
}

// closed waits for the other side to end the connection.
func closed(c net.Conn) bool {
	_, err := c.Read(make([]byte, 1))
	var ne net.Error
	return err != nil && !(errors.As(err, &ne) && ne.Timeout())
}

func eventually(t testing.TB, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("waiting for " + what)
		}
	}
}

func plain(port uint16, to netip.AddrPort, allow ...netip.Prefix) Forward {
	return Forward{Proto: TCP, Port: port, Target: to, Allow: allow}
}

func count(m *Manager, result string) (n uint64) {
	for _, s := range m.Stats() {
		n += s.Counts[result]
	}
	return n
}

func TestValidate(t *testing.T) {
	containers := []netip.Prefix{netip.MustParsePrefix("172.18.0.0/16")}
	to := netip.MustParseAddrPort("172.18.0.2:5432")
	hs := func(_ context.Context, c net.Conn) (net.Conn, error) { return c, nil }
	db := func(allow string) Forward {
		return Forward{Proto: TCP, Port: 5432, Target: to, Database: true, Handshake: hs, Allow: []netip.Prefix{netip.MustParsePrefix(allow)}}
	}
	many := make([]netip.Prefix, 101)
	for i := range many {
		many[i] = other
	}
	for why, c := range map[string][]Forward{
		"protocol":        {{Proto: "sctp", Port: 2000, Public: true}},
		"low port":        {{Proto: TCP, Port: 80, Public: true}},
		"twice":           {{Proto: TCP, Port: 2000, Public: true}, {Proto: TCP, Port: 2000, Public: true}},
		"nobody":          {{Proto: TCP, Port: 2000}},
		"both":            {{Proto: TCP, Port: 2000, Public: true, Allow: []netip.Prefix{other}}},
		"everyone":        {plain(2000, to, netip.MustParsePrefix("0.0.0.0/0"))},
		"everyone v6":     {plain(2000, to, netip.MustParsePrefix("::/0"))},
		"mapped":          {plain(2000, to, netip.MustParsePrefix("::ffff:192.0.2.0/120"))},
		"no port":         {plain(2000, netip.AddrPortFrom(to.Addr(), 0), other)},
		"unspecified":     {plain(2000, netip.MustParseAddrPort("0.0.0.0:1"), other)},
		"multicast":       {plain(2000, netip.MustParseAddrPort("224.0.0.1:1"), other)},
		"wide database":   {db("10.0.0.0/15")},
		"wide v6":         {db("2001:db8::/31")},
		"public database": {{Proto: TCP, Port: 5432, Public: true, Database: true, Handshake: hs}},
		"udp database":    {{Proto: UDP, Port: 5432, Database: true, Handshake: hs, Allow: []netip.Prefix{other}}},
		"no handshake":    {{Proto: TCP, Port: 5432, Database: true, Allow: []netip.Prefix{other}}},
		"two starts": {{Proto: TCP, Port: 5432, Database: true, Handshake: hs, Allow: []netip.Prefix{other},
			Greet: func(context.Context, net.Conn, net.Conn) error { return nil }}},
		"database ranges": {{Proto: TCP, Port: 5432, Database: true, Handshake: hs, Allow: many[:51]}},
		"ranges in all":   {plain(2000, to, many[:100]...), plain(2001, to, many...)},
		"too many": func() (fs []Forward) {
			for i := range MaxForwards + 1 {
				fs = append(fs, Forward{Proto: TCP, Port: uint16(2000 + i), Public: true})
			}
			return fs
		}(),
	} {
		if (Config{Forwards: c, Targets: containers}).Validate() == nil {
			t.Errorf("%s: accepted", why)
		}
	}
	good := Config{Forwards: []Forward{db("10.1.0.0/16"), {Proto: UDP, Port: 5432, Target: to, Public: true}}, Targets: containers}
	if err := good.Validate(); err != nil {
		t.Error(err)
	}
}

func TestForwardsAndHalfCloses(t *testing.T) {
	// The server reads to the end of the request before it answers.
	g := newTarget(t, func(c *net.TCPConn) {
		b, _ := io.ReadAll(c)
		_, _ = c.Write(bytes.ToUpper(b))
		_ = c.CloseWrite()
	})
	m, port := rig(t, Options{}), freePort(t)
	st := apply(t, m, Config{Forwards: []Forward{plain(port, g.addr, local)}})
	if st[0].State != StateOpen {
		t.Fatal(st)
	}
	c := open(t, port)
	_, _ = c.Write([]byte("hello"))
	_ = c.CloseWrite()
	if b, err := io.ReadAll(c); err != nil || string(b) != "HELLO" {
		t.Fatal(string(b), err)
	}
	eventually(t, "the connection to be given back", func() bool { return m.Stats()[0].Active == 0 })
}

func TestARefusedAddressIsNeitherReadNorDialled(t *testing.T) {
	g := newTarget(t, echo)
	m, port := rig(t, Options{}), freePort(t)
	for name, cfg := range map[string]Config{
		"not listed":   {Forwards: []Forward{plain(port, g.addr, other)}},
		"a container":  {Forwards: []Forward{{Proto: TCP, Port: port, Target: g.addr, Public: true}}, Refuse: []netip.Prefix{local}},
		"mapped range": {Forwards: []Forward{plain(port, g.addr, local)}, Refuse: []netip.Prefix{netip.MustParsePrefix("::ffff:127.0.0.0/104")}},
	} {
		apply(t, m, cfg)
		c := open(t, port)
		if !closed(c) {
			t.Errorf("%s: not closed", name)
		}
	}
	if g.conns.Load() != 0 || count(m, "address") != 3 {
		t.Errorf("%d dials, %v", g.conns.Load(), m.Stats())
	}
}

func TestApplyCutsOnlyWhatIsNoLongerAllowed(t *testing.T) {
	a, b := newTarget(t, echo), newTarget(t, echo)
	m, one, two := rig(t, Options{}), freePort(t), freePort(t)
	both := Config{Forwards: []Forward{plain(one, a.addr, local), plain(two, a.addr, local)}}
	apply(t, m, both)
	c1, c2 := open(t, one), open(t, two)
	if !works(c1) || !works(c2) {
		t.Fatal("not forwarded")
	}
	// The same again, and a wider list, cut nothing.
	apply(t, m, both)
	apply(t, m, Config{Forwards: []Forward{plain(one, a.addr, local, other), plain(two, a.addr, local)}})
	if !works(c1) || !works(c2) {
		t.Fatal("cut although still allowed")
	}
	// A narrower list cuts that port's connection alone.
	apply(t, m, Config{Forwards: []Forward{plain(one, a.addr, other), plain(two, a.addr, local)}})
	if !closed(c1) || !works(c2) {
		t.Fatal("narrowed")
	}
	// Another target cuts, and new connections go there.
	apply(t, m, Config{Forwards: []Forward{plain(two, b.addr, local)}})
	if !closed(c2) {
		t.Fatal("the target changed")
	}
	c3 := open(t, two)
	if !works(c3) || b.conns.Load() != 1 {
		t.Fatal("not the new target")
	}
	// No target closes the port; a removed forward too.
	st := apply(t, m, Config{Forwards: []Forward{plain(two, netip.AddrPort{}, local)}})
	if st[0].State != StateWaiting || !closed(c3) {
		t.Fatal(st)
	}
	if _, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(int(two))); err == nil {
		t.Fatal("a port without a target listens")
	}
	apply(t, m, Config{Forwards: []Forward{plain(two, b.addr, local)}})
	c4 := open(t, two)
	if !works(c4) {
		t.Fatal("not open again")
	}
	apply(t, m, Config{})
	if !closed(c4) || len(m.Stats()) != 0 {
		t.Fatal("removed")
	}
	// An invalid list changes nothing.
	apply(t, m, both)
	if _, err := m.Apply(Config{Forwards: []Forward{{Proto: TCP, Port: 1}}}); err == nil || !works(open(t, one)) {
		t.Fatal("an invalid list", err)
	}
}

func TestAPortAnotherProgramHoldsStaysClosedUntilRetry(t *testing.T) {
	g := newTarget(t, echo)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(ln.Addr().(*net.TCPAddr).Port)
	m := rig(t, Options{})
	other := freePort(t)
	cfg := Config{Forwards: []Forward{plain(port, g.addr, local), plain(other, g.addr, local)}}
	st := apply(t, m, cfg)
	if st[0].State != StateFailed || st[0].Error == "" || st[1].State != StateOpen {
		t.Fatal(st)
	}
	ln.Close()
	if st = apply(t, m, cfg); st[0].State != StateFailed {
		t.Fatal("bound without being asked", st)
	}
	if s, ok := m.Retry(TCP, port); !ok || s.State != StateOpen || !works(open(t, port)) {
		t.Fatal(s, ok)
	}
}

func TestConnectionLimits(t *testing.T) {
	g := newTarget(t, echo)
	var now atomic.Int64
	m := rig(t, Options{Now: func() time.Time { return time.Unix(1_000_000, 0).Add(time.Duration(now.Load())) }})
	port := freePort(t)
	apply(t, m, Config{Forwards: []Forward{plain(port, g.addr, local)}})
	var held []*net.TCPConn
	for range appClass.perAddr {
		now.Add(int64(time.Second)) // not the rate's test
		c := open(t, port)
		if !works(c) {
			t.Fatal("refused inside the limit", len(held))
		}
		held = append(held, c)
	}
	now.Add(int64(time.Second))
	if !closed(open(t, port)) || count(m, "limit") != 1 {
		t.Fatal("over the address's limit")
	}
	held[0].Close()
	eventually(t, "room", func() bool { return m.Stats()[0].Active < appClass.perAddr })
	if !works(open(t, port)) {
		t.Fatal("a closed connection was not given back")
	}
}

func TestRates(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	m := rig(t, Options{Now: func() time.Time { return now }})
	peer := netip.MustParseAddr("192.0.2.7")
	app := &port{key: portKey{TCP, 2000}, f: Forward{Proto: TCP, Port: 2000}}
	db := &port{key: portKey{TCP, 5432}, f: Forward{Proto: TCP, Port: 5432, Database: true}}
	try := func(p *port) result {
		tk, why := m.take(p, peer)
		m.give(&tk)
		return why
	}
	allows := func(p *port, n int) {
		t.Helper()
		for i := range n {
			if why := try(p); why != accepted {
				t.Fatalf("attempt %d: %v", i, resultNames[why])
			}
		}
		if try(p) != refusedRate {
			t.Fatalf("more than %d", n)
		}
	}
	allows(app, appClass.rate)
	now = now.Add(time.Second)
	allows(app, appClass.rate)
	// A database blocks: 1, 2, 4, 8, 15, 15 minutes.
	for _, minutes := range []int{1, 2, 4, 8, 15, 15} {
		allows(db, dbClass.rate)
		now = now.Add(time.Duration(minutes)*time.Minute - time.Second)
		if try(db) != refusedRate {
			t.Fatalf("free before %d minutes", minutes)
		}
		now = now.Add(time.Second)
	}
	now = now.Add(longestBlock)
	allows(db, dbClass.rate)
	now = now.Add(time.Minute)
	allows(db, dbClass.rate) // forgiven: one minute again
}

// The limits over all ports, databases counted on their own, and the bounded table.
func TestTotalsAndTheTable(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	m := rig(t, Options{Now: func() time.Time { return now }})
	addr := func(i int) netip.Addr { return netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)}) }
	fill := func(proto Proto, database bool, first uint16) (n int) {
		var tickets []ticket
		for i := range 3000 {
			p := &port{key: portKey{proto, first + uint16(i/100)}, f: Forward{Proto: proto, Port: first + uint16(i/100), Database: database}}
			if tk, why := m.take(p, addr(i)); why == accepted {
				m.handshaken(&tk)
				tickets = append(tickets, tk)
			}
		}
		return len(tickets)
	}
	if got := fill(TCP, false, 2000); got != maxAppConns {
		t.Error("app connections", got)
	}
	if got := fill(TCP, true, 3000); got != maxDBConns {
		t.Error("database connections", got)
	}
	if got := fill(UDP, false, 4000); got != maxUDPClients {
		t.Error("udp clients", got)
	}
	// Unfinished handshakes: 2 an address, 5 a port.
	m.dbConns, m.table = 0, addrTable{quiet: time.Minute}
	p := &port{key: portKey{TCP, 5999}, f: Forward{Proto: TCP, Port: 5999, Database: true}}
	got := 0
	for i := range 20 {
		if _, why := m.take(p, addr(i/4)); why == accepted {
			got++
		}
	}
	if got != handshakesPort || p.shaking != handshakesPort {
		t.Error("handshakes", got, p.shaking)
	}
	for i := range maxTable + 500 {
		m.table.entry(&port{f: Forward{Proto: TCP, Port: 6000}}, addr(100_000+i), now).since = now
	}
	full := &port{f: Forward{Proto: TCP, Port: 6001}}
	if len(m.table.m) > maxTable || m.table.entry(full, addr(1<<20), now) != &full.overflow {
		t.Error("the table grew past its bound", len(m.table.m))
	}
	// Idle entries make room.
	later := now.Add(time.Hour)
	if m.table.entry(full, addr(1<<20), later) == &full.overflow {
		t.Error("nothing was pruned")
	}
	// An IPv6 address is its /64.
	a, b := netip.MustParseAddr("2001:db8::1"), netip.MustParseAddr("2001:db8::ffff:2")
	if m.table.entry(full, a, later) != m.table.entry(full, b, later) {
		t.Error("two addresses of one /64 are counted apart")
	}
}

func TestDatabasePort(t *testing.T) {
	// A start that reads one byte: 'y' is TLS done, or asked for.
	read := func(c net.Conn) error {
		b := make([]byte, 1)
		if _, err := io.ReadFull(c, b); err != nil || b[0] != 'y' {
			return errors.New("no TLS")
		}
		return nil
	}
	for name, hooks := range map[string]struct {
		hs    func(context.Context, net.Conn) (net.Conn, error)
		greet func(context.Context, net.Conn, net.Conn) error
	}{
		"handshake": {hs: func(_ context.Context, c net.Conn) (net.Conn, error) { return c, read(c) }},
		"greet":     {greet: func(_ context.Context, c, _ net.Conn) error { return read(c) }},
	} {
		t.Run(name, func(t *testing.T) {
			hs, greet := hooks.hs, hooks.greet
			g := newTarget(t, echo)
			m := rig(t, Options{})
			m.t.handshake, m.t.firstByte = time.Second, 300*time.Millisecond
			// After Greet the TLS is between the two ends. The echo sends each record
			// back, so two of them make the start look finished.
			finish := func(c net.Conn) {
				if greet == nil {
					return
				}
				for _, r := range [][]byte{record(recordHandshake, 4), record(recordData, 4)} {
					_, _ = c.Write(r)
					if _, err := io.ReadFull(c, make([]byte, len(r))); err != nil {
						t.Fatal(err)
					}
				}
			}
			port := freePort(t)
			apply(t, m, Config{Forwards: []Forward{{Proto: TCP, Port: port, Target: g.addr, Database: true, Handshake: hs, Greet: greet, Allow: []netip.Prefix{one32}}}})
			if !closed(open(t, port)) { // says nothing
				t.Fatal("no deadline for the handshake")
			}
			bad := open(t, port)
			_, _ = bad.Write([]byte("n"))
			if !closed(bad) || hs != nil && g.conns.Load() != 0 {
				t.Fatal("dialled without TLS")
			}
			quiet := open(t, port)
			_, _ = quiet.Write([]byte("y"))
			if !closed(quiet) {
				t.Fatal("a silent client stays")
			}
			good := open(t, port)
			_, _ = good.Write([]byte("y"))
			finish(good)
			if !works(good) {
				t.Fatal("not forwarded")
			}
			time.Sleep(1500 * time.Millisecond) // past both deadlines
			if !works(good) {
				t.Fatal("a deadline of the start stayed")
			}
			// A finished handshake gives its place back: more than two may work at once.
			for range 3 {
				c := open(t, port)
				_, _ = c.Write([]byte("y"))
				finish(c)
				if !works(c) {
					t.Fatal("a place among the unfinished handshakes was kept")
				}
			}
			// Two unfinished handshakes an address; the third is refused at once.
			a, b := open(t, port), open(t, port)
			if !closed(open(t, port)) || count(m, "limit") != 1 {
				t.Fatal("a third unfinished handshake", m.Stats())
			}
			// A cut ends a handshake under way.
			apply(t, m, Config{})
			if !closed(a) || !closed(b) || !closed(good) {
				t.Fatal("not cut")
			}
		})
	}
}

// What the database hook is for: TLS ended here, plain to the target, half-close kept.
func TestTLSEndedByTheHook(t *testing.T) {
	g := newTarget(t, echo)
	cert := selfSigned(t)
	m, port := rig(t, Options{}), freePort(t)
	hs := func(ctx context.Context, c net.Conn) (net.Conn, error) {
		s := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
		return s, s.HandshakeContext(ctx)
	}
	apply(t, m, Config{Forwards: []Forward{{Proto: TCP, Port: port, Target: g.addr, Database: true, Handshake: hs, Allow: []netip.Prefix{one32}}}})
	c := tls.Client(open(t, port), &tls.Config{InsecureSkipVerify: true})
	msg := bytes.Repeat([]byte("0123456789abcdef"), 64<<10)
	go func() {
		_, _ = c.Write(msg)
		_ = c.CloseWrite()
	}()
	if got, err := io.ReadAll(c); err != nil || !bytes.Equal(got, msg) {
		t.Fatal(len(got), err)
	}
}

// quickKeepalive finds an idle dead peer in about 4 s instead of 5 minutes.
var quickKeepalive = net.KeepAliveConfig{Enable: true, Idle: time.Second, Interval: time.Second, Count: 3}

// A peer that reads nothing for longer than any bound here is alive: nothing ends it, on
// either side, and not one byte is lost.
func TestAPeerThatPausesReadingIsKept(t *testing.T) {
	const size = 32 << 20 // more than the socket buffers on the way hold
	sent := bytes.Repeat([]byte("0123456789abcdef"), size/16)
	got := make(chan int64, 1)
	g := newTarget(t, func(c *net.TCPConn) {
		var wg sync.WaitGroup
		wg.Go(func() { _, _ = c.Write(sent) })
		defer wg.Wait()             // closing before all is written would cut it short
		time.Sleep(8 * time.Second) // the target pauses too, before it reads the client's bytes
		n, _ := io.Copy(io.Discard, c)
		got <- n
	})
	m, port := rig(t, Options{}), freePort(t)
	m.t.keepalive = quickKeepalive
	apply(t, m, Config{Forwards: []Forward{plain(port, g.addr, local)}})
	c := open(t, port)
	_ = c.SetDeadline(time.Now().Add(time.Minute))
	wrote := make(chan error, 1)
	go func() {
		_, err := c.Write(sent)
		_ = c.CloseWrite()
		wrote <- err
	}()
	time.Sleep(8 * time.Second)
	if m.Stats()[0].Active != 1 {
		t.Fatal("cut while paused")
	}
	if n, err := io.CopyN(io.Discard, c, size); err != nil || n != size {
		t.Fatal(n, err)
	}
	if err := <-wrote; err != nil {
		t.Fatal(err)
	}
	if n := <-got; n != size {
		t.Fatal("the target got", n)
	}
}

func TestAPanicStaysInItsConnection(t *testing.T) {
	g := newTarget(t, echo)
	m := rig(t, Options{})
	db, app := freePort(t), freePort(t)
	apply(t, m, Config{Forwards: []Forward{
		{Proto: TCP, Port: db, Target: g.addr, Database: true, Allow: []netip.Prefix{one32},
			Handshake: func(context.Context, net.Conn) (net.Conn, error) { panic("a bug") }},
		plain(app, g.addr, local),
	}})
	for range 3 { // more than the handshake limit of one address: each was given back
		if !closed(open(t, db)) {
			t.Fatal("not closed")
		}
		eventually(t, "it to be given back", func() bool { s := m.Stats(); return s[0].Active+s[1].Active == 0 })
	}
	if !works(open(t, app)) {
		t.Fatal("the other port")
	}
	var panics uint64
	for _, s := range m.Stats() {
		panics += s.Panics
	}
	if panics != 3 {
		t.Error("counted", panics)
	}
}

func TestBurstAlertOnceAnHour(t *testing.T) {
	var tr trace
	now, told := time.Unix(1_000_000, 0), 0
	for range 200 {
		if tr.add(netip.MustParseAddr("192.0.2.1"), refusedAddress, now) {
			told++
		}
		now = now.Add(time.Second / 2)
	}
	if told != 1 || len(tr.last) != traceEntries {
		t.Error(told, len(tr.last))
	}
	now = now.Add(time.Hour)
	for range burstRefusals {
		if tr.add(netip.Addr{}, refusedRate, now) {
			told++
		}
	}
	if told != 2 {
		t.Error("an hour later", told)
	}

	// Through the manager.
	var bursts atomic.Int64
	m := rig(t, Options{OnBurst: func(Proto, uint16) { bursts.Add(1) }})
	port := freePort(t)
	apply(t, m, Config{Forwards: []Forward{plain(port, netip.MustParseAddrPort("127.0.0.1:9"), other)}})
	for range burstRefusals + 5 {
		closed(open(t, port))
	}
	eventually(t, "the alert", func() bool { return bursts.Load() == 1 })
}

// Connections that come and go while the list changes: for the race detector and goleak.
func TestApplyUnderLoad(t *testing.T) {
	a, b := newTarget(t, echo), newTarget(t, echo)
	m, port := rig(t, Options{}), freePort(t)
	apply(t, m, Config{Forwards: []Forward{plain(port, a.addr, local)}})
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(int(port)))
				if err == nil {
					_ = c.SetDeadline(time.Now().Add(time.Second))
					works(c)
					c.Close()
				}
				time.Sleep(2 * time.Millisecond)
			}
		})
	}
	for i := range 60 {
		to := a.addr
		if i%2 == 0 {
			to = b.addr
		}
		switch i % 5 {
		case 0:
			apply(t, m, Config{})
		case 1:
			apply(t, m, Config{Forwards: []Forward{plain(port, to, other)}})
		default:
			apply(t, m, Config{Forwards: []Forward{plain(port, to, local)}})
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
	m.Close()
	if m.appConns != 0 {
		t.Error("not given back", m.appConns)
	}
	if _, err := m.Apply(Config{}); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Error("applied after Close", err)
	}
}
