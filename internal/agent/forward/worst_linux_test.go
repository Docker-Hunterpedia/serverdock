package forward

import (
	"context"
	"crypto/tls"
	"net"
	"net/netip"
	"os"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// sockMemory is what the kernel holds for c's data (SO_MEMINFO).
func sockMemory(c *net.TCPConn) (n int) {
	var v [9]uint32
	l := uint32(unsafe.Sizeof(v))
	onFD(c, func(fd int) {
		if _, _, e := unix.Syscall6(unix.SYS_GETSOCKOPT, uintptr(fd), unix.SOL_SOCKET, unix.SO_MEMINFO, uintptr(unsafe.Pointer(&v[0])), uintptr(unsafe.Pointer(&l)), 0); e == 0 {
			n = int(v[0] + v[4] + v[5] + v[7]) // receive, forward alloc, send queue, backlog
		}
	})
	return n
}

// The worst case: every connection the limits allow stalled both ways, and the whole
// budget taken. It measures what the server holds, the app's sockets included, and takes a
// minute; FORWARD_WORST=1 runs it (plan 0043, "Memory").
func TestWorstCaseMemory(t *testing.T) {
	if os.Getenv("FORWARD_WORST") == "" {
		t.Skip("FORWARD_WORST not set")
	}
	var mu sync.Mutex
	var apps []*net.TCPConn
	push := func(c net.Conn) {
		b := make([]byte, 16<<10)
		for {
			if _, err := c.Write(b); err != nil {
				return
			}
		}
	}
	g := newTarget(t, func(c *net.TCPConn) {
		mu.Lock()
		apps = append(apps, c)
		mu.Unlock()
		push(c)
	})
	cert := selfSigned(t)
	hs := func(ctx context.Context, c net.Conn) (net.Conn, error) {
		s := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}})
		return s, s.HandshakeContext(ctx)
	}
	m := rig(t, clock())
	m.budget, m.share = budgetFor(980 << 20) // a 1 GB server
	var cfg Config
	for i := range 15 {
		f := plain(freePort(t), g.addr, local)
		if i >= 10 {
			f.Database, f.Handshake, f.Allow = true, hs, []netip.Prefix{netip.MustParsePrefix("127.1.0.0/16")}
		}
		cfg.Forwards = append(cfg.Forwards, f)
	}
	apply(t, m, cfg)
	used := func() int {
		runtime.GC()
		var s runtime.MemStats
		runtime.ReadMemStats(&s)
		return int(s.HeapInuse + s.StackInuse)
	}
	before := used()
	var clients sync.WaitGroup
	var conns []net.Conn
	t.Cleanup(func() {
		for _, c := range conns {
			c.Close()
		}
		clients.Wait()
	})
	dial := func(f Forward, from net.IP) {
		d := net.Dialer{LocalAddr: &net.TCPAddr{IP: from}}
		c, err := d.Dial("tcp", "127.0.0.1:"+strconv.Itoa(int(f.Port)))
		if err != nil {
			t.Fatal(err)
		}
		if f.Database {
			s := tls.Client(c, &tls.Config{InsecureSkipVerify: true})
			if err := s.Handshake(); err != nil {
				t.Fatal(err)
			}
			c = s
		}
		conns = append(conns, c)
		clients.Go(func() { push(c) })
	}
	for i := range maxAppConns {
		dial(cfg.Forwards[i%10], net.IPv4(127, 7, byte(i/16), 1))
	}
	for i := range maxDBConns {
		dial(cfg.Forwards[10+i%5], net.IPv4(127, 1, byte(i/8), 1))
	}
	time.Sleep(5 * time.Second)
	// The test's own clients and target are not the forwarder's: their stacks and buffers are
	// taken off. The TLS state of the clients stays in, a few MB.
	const perClient = 2 * (8<<10 + 16<<10)
	measure := func(when string) {
		var client, dialled, app, held int
		m.mu.Lock()
		for _, p := range m.ports {
			for c := range p.conns {
				held++
				client += sockMemory(c.raw)
				if c.up != nil {
					dialled += sockMemory(c.up)
				}
			}
		}
		spent := m.spent
		m.mu.Unlock()
		mu.Lock()
		for _, c := range apps {
			app += sockMemory(c)
		}
		mu.Unlock()
		heap := used() - before - len(conns)*perClient
		t.Logf("%s: %d held, budget %d MB; kernel MB: client side %d, to the target %d, the app's %d; process %d MB; forwarder without the app %d MB",
			when, held, spent>>20, client>>20, dialled>>20, app>>20, heap>>20, (client+dialled+heap)>>20)
	}
	measure("all stalled")
	var all []*conn
	m.mu.Lock()
	for _, p := range m.ports {
		for c := range p.conns {
			all = append(all, c)
		}
	}
	m.mu.Unlock()
	for _, c := range all {
		m.grow(c, false)
		m.grow(c, true)
	}
	time.Sleep(10 * time.Second)
	measure("and the budget taken")
}
