package forward

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The other side of TestMemory runs in its own process (this test binary again), so that
// only the forwarder's memory is in this one.
const peerEnv = "FORWARD_TEST_PEER"

// peer is a target that holds what it accepts, and dials what it is told on stdin:
// "<source address> <port> <tls>". It answers "ok" or "no".
func peer() {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		os.Exit(1)
	}
	fmt.Println(ln.Addr())
	go func() {
		var held []net.Conn
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			held = append(held, c)
			go func() { _, _ = io.Copy(c, c) }()
		}
	}()
	var held []net.Conn
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		f := strings.Fields(in.Text())
		d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(f[0])}, Timeout: 10 * time.Second}
		c, err := d.Dial("tcp", "127.0.0.1:"+f[1])
		if err == nil && f[2] == "true" {
			c = tls.Client(c, &tls.Config{InsecureSkipVerify: true})
		}
		if err == nil {
			_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		}
		if err != nil || !works(c) {
			fmt.Println("no")
			continue
		}
		held = append(held, c)
		fmt.Println("ok")
	}
}

func used() uint64 {
	runtime.GC()
	runtime.GC()
	var s runtime.MemStats
	runtime.ReadMemStats(&s)
	return s.HeapInuse + s.StackInuse
}

// Thousands of attempts hold no more than the limits allow, and each held connection costs
// little. The figures are logged; plan 0043 has them.
func TestMemory(t *testing.T) {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), peerEnv+"=1")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { in.Close(); _ = cmd.Wait() }()
	lines := bufio.NewScanner(out)
	if !lines.Scan() {
		t.Fatal("no peer")
	}
	to := netip.MustParseAddrPort(lines.Text())
	cert := selfSigned(t)
	hs := func(ctx context.Context, c net.Conn) (net.Conn, error) {
		s := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}})
		return s, s.HandshakeContext(ctx)
	}
	m := rig(t, Options{})
	m.t.udpNew = time.Minute // before any goroutine reads it
	var cfg Config
	ports := make([]uint16, 15)
	for i := range ports {
		ports[i] = freePort(t)
		f := plain(ports[i], to, local)
		if i >= 10 { // database ports
			f.Database, f.Handshake, f.Allow = true, hs, []netip.Prefix{netip.MustParsePrefix("127.1.0.0/16")}
		}
		cfg.Forwards = append(cfg.Forwards, f)
	}
	apply(t, m, cfg)

	// attempts connections, each from an address of its own, spread over five ports.
	dial := func(net2, attempts int, database bool) (held int) {
		for i := range attempts {
			p := ports[i%10]
			if database {
				p = ports[10+i%5]
			}
			fmt.Fprintf(in, "127.%d.%d.%d %d %t\n", net2, i/250, 1+i%250, p, database)
			if !lines.Scan() {
				t.Fatal("the peer ended")
			}
			if lines.Text() == "ok" {
				held++
			}
		}
		return held
	}
	before, goroutines := used(), runtime.NumGoroutine()
	n := dial(0, 3000, false)
	appBytes := used() - before
	if n != maxAppConns || runtime.NumGoroutine()-goroutines > 2*maxAppConns+10 {
		t.Fatalf("%d held, %d goroutines", n, runtime.NumGoroutine()-goroutines)
	}
	before = used()
	d := dial(1, 600, true)
	dbBytes := used() - before
	if d != maxDBConns {
		t.Fatal("database connections held:", d)
	}
	// UDP clients; their own sockets here are closed again, the target is one goroutine.
	up := freePort(t)
	cfg.Forwards = append(cfg.Forwards, Forward{Proto: UDP, Port: up, Target: udpTarget(t, nil), Allow: []netip.Prefix{local}})
	apply(t, m, cfg)
	before = used()
	for i := range 300 {
		c, err := net.DialUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 2, byte(i/10), 1)}, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(up)})
		if err != nil {
			t.Fatal(err)
		}
		ask(c, []byte("x"), 50*time.Millisecond)
		c.Close()
	}
	udpBytes := used() - before
	m.mu.Lock()
	clients := m.udpClients
	m.mu.Unlock()
	if clients == 0 || clients > maxUDPClients {
		t.Fatal("udp clients held:", clients)
	}
	perApp, perDB, perUDP := appBytes/uint64(n), dbBytes/uint64(d), udpBytes/uint64(clients)
	t.Logf("heap and stacks per idle connection: plain %d bytes, TLS %d bytes, UDP client %d bytes (%d held); table entries %d", perApp, perDB, perUDP, clients, len(m.table.m))
	if perApp > 40<<10 || perDB > 100<<10 || perUDP > 40<<10 {
		t.Error("over the bound", perApp, perDB, perUDP)
	}
}

// Bytes one way, without and through the forwarder.
func BenchmarkThroughput(b *testing.B) {
	const chunk = 64 << 10
	cert := selfSigned(b)
	sink := newTarget(b, func(c *net.TCPConn) {
		_, _ = io.Copy(io.Discard, c)
		_, _ = c.Write([]byte{1})
	})
	m := rig(b, Options{})
	plainPort, tlsPort := freePort(b), freePort(b)
	apply(b, m, Config{Forwards: []Forward{plain(plainPort, sink.addr, local),
		{Proto: TCP, Port: tlsPort, Target: sink.addr, Database: true, Allow: []netip.Prefix{one32},
			Handshake: func(ctx context.Context, c net.Conn) (net.Conn, error) {
				s := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}})
				return s, s.HandshakeContext(ctx)
			}}}})
	run := func(addr string, secure bool) func(*testing.B) {
		return func(b *testing.B) {
			raw, err := net.Dial("tcp", addr)
			if err != nil {
				b.Fatal(err)
			}
			defer raw.Close()
			c := raw
			if secure {
				c = tls.Client(raw, &tls.Config{InsecureSkipVerify: true})
			}
			buf := make([]byte, chunk)
			b.SetBytes(chunk)
			for b.Loop() {
				if _, err := c.Write(buf); err != nil {
					b.Fatal(err)
				}
			}
			_ = c.(interface{ CloseWrite() error }).CloseWrite()
			if _, err := io.ReadFull(c, buf[:1]); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.Run("direct", run(sink.addr.String(), false))
	b.Run("forwarded", run("127.0.0.1:"+strconv.Itoa(int(plainPort)), false))
	b.Run("tls", run("127.0.0.1:"+strconv.Itoa(int(tlsPort)), true))
}
