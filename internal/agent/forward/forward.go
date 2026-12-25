// Package forward is the agent's TCP and UDP forwarder (plan 0043, D): ports of this server
// that carry visitors' connections to a container, with a list of who may connect and limits
// that hold before anything is read or dialled. It parses no visitor bytes itself: a
// database port's TLS is the Handshake its Forward brings.
//
// One goroutine per open port, per direction of a connection and per UDP client, and no
// timer: with no connection nothing wakes up.
//
// An established TCP connection has no write deadline and no TCP_USER_TIMEOUT: a peer that
// reads nothing for a while (a database client working through a result) is alive, and both
// would end it, the second also while its kernel answers every window probe. A peer that is
// gone is found by keepalive when the connection is idle, and by the kernel's retransmission
// and probe limits (tcp_retries2, about 15 minutes) when data is on its way.
package forward

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"
	"time"
)

// Proto is "tcp" or "udp".
type Proto string

// The two protocols.
const (
	TCP Proto = "tcp"
	UDP Proto = "udp"
)

// What a configuration may hold.
const (
	MinPort           = 1024
	MaxForwards       = 50
	MaxRanges         = 200 // in all forwards together
	MaxDatabaseRanges = 50
)

// Forward is one public port.
type Forward struct {
	Proto Proto
	Port  uint16
	// Target is the one address the port's traffic goes to; the zero value closes the port
	// (a deploy's gap). Only addresses, never names: nothing is looked up.
	Target netip.AddrPort
	// Allow lists who may connect; Public opens the port to everyone instead.
	Allow  []netip.Prefix
	Public bool
	// Database gives the port the database limits and needs one of Handshake and Greet.
	// Handshake ends TLS on an accepted connection before the target is dialled.
	Database  bool
	Handshake func(ctx context.Context, c net.Conn) (net.Conn, error)
	// Greet is for a protocol whose server speaks first: it is run once the target is
	// dialled and verified, and passes on what must precede the client's TLS. For both, the
	// forwarder sets the deadline; ctx ends with it and when the connection is cut. After
	// Greet the deadline lasts until the TLS between the two is done (tlsstart.go).
	Greet func(ctx context.Context, client, target net.Conn) error
	// Verify, when set, is asked once the target is dialled and before a byte goes to
	// it: an error ends the connection. A database uses it to refuse a container that
	// was started again since it was checked (plan 0043, D).
	Verify func(ctx context.Context) error
}

// Config is the complete list: what it does not name is closed.
type Config struct {
	Forwards []Forward
	// Refuse are addresses that are never accepted on any port: the containers' subnets.
	Refuse []netip.Prefix
	// Targets are the ranges a target may be in: the containers' subnets. A loopback,
	// link-local or own address of this server is no target even inside them.
	Targets []netip.Prefix
}

// State of a port after Apply.
const (
	StateOpen    = "open"
	StateWaiting = "waiting" // no target
	StateFailed  = "failed"  // the port could not be bound; closed until Retry
)

// Status is what became of one forward.
type Status struct {
	Proto Proto
	Port  uint16
	State string
	Error string
}

// Options configure a Manager. The zero value is the product's.
type Options struct {
	Host string // the address to listen on; "" is every address
	Log  *slog.Logger
	Now  func() time.Time // for the limits
	// OwnAddrs are this server's addresses, refused as senders of UDP so that no forward
	// can feed another.
	OwnAddrs func() ([]netip.Addr, error)
	// OnBurst is told about a burst of refusals on a port, at most once an hour per port.
	OnBurst func(Proto, uint16)
}

// The time limits.
type timeouts struct {
	handshake  time.Duration // until TLS is done
	firstByte  time.Duration // a database client's first byte after TLS
	dial       time.Duration
	udpNew     time.Duration // a UDP client that never answered back
	udpSilence time.Duration // one that did
	drain      time.Duration // how long a finished connection's last bytes may stand still
	idle       time.Duration // without busyBytes for this long, a large buffer may be taken back
	// keepalive finds an idle peer that is gone, on both sides of a connection.
	keepalive net.KeepAliveConfig
}

var defaultTimeouts = timeouts{
	handshake: 10 * time.Second, firstByte: 10 * time.Second, dial: 10 * time.Second,
	udpNew: 5 * time.Second, udpSilence: time.Minute,
	drain: 30 * time.Second, idle: 10 * time.Second,
	// Gone after 1 minute of silence and 8 probes 30 s apart: 5 minutes.
	keepalive: net.KeepAliveConfig{Enable: true, Idle: time.Minute, Interval: 30 * time.Second, Count: 8},
}

// Manager holds the open ports.
type Manager struct {
	opt Options
	t   timeouts

	applyMu sync.Mutex // one Apply, Retry or Close at a time
	wg      sync.WaitGroup

	mu     sync.Mutex // everything below, and the fields of ports and their connections
	ports  map[portKey]*port
	refuse []netip.Prefix
	own    []netip.Addr
	// UDP has a table of its own: its senders can be forged, and must not push TCP's
	// addresses into the shared entry.
	table, udpTable addrTable
	byAddr          map[netip.Addr]int // TCP connections of an address, over all ports
	budget, share   int                // of large buffers, in all and of one address (budget.go)
	spent           int                // of the budget
	spentBy         map[netip.Addr]int // of it, by address
	// Counted over all ports.
	appConns, dbConns, udpClients int
	closed                        bool

	// Set by New; tests change them.
	send            func(*datagramConn, []byte, udpKey) bool
	loopbackTargets bool
}

type portKey struct {
	proto Proto
	port  uint16
}

type port struct {
	key    portKey // never changes: read without the lock
	f      Forward
	ln     net.Listener
	udp    []*datagramConn // IPv4 and IPv6 apart
	failed string
	gone   bool // its listener is closed for good

	conns    map[*conn]struct{}
	clients  map[udpKey]*udpClient
	overflow entry // shared by addresses the full table has no room for
	shaking  int   // unfinished handshakes
	trace    trace
}

// New makes a Manager with no open port.
func New(opt Options) *Manager {
	if opt.Log == nil {
		opt.Log = slog.New(slog.DiscardHandler)
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.OwnAddrs == nil {
		opt.OwnAddrs = interfaceAddrs
	}
	all, share := budgetFor(totalMemory())
	return &Manager{budget: all, share: share, opt: opt, t: defaultTimeouts, ports: map[portKey]*port{}, send: (*datagramConn).reply,
		udpTable: addrTable{quiet: time.Second}, table: addrTable{quiet: time.Minute}, spentBy: map[netip.Addr]int{}, byAddr: map[netip.Addr]int{}}
}

func interfaceAddrs() ([]netip.Addr, error) {
	as, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, a := range as {
		if n, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(n.IP); ok {
				out = append(out, ip.Unmap())
			}
		}
	}
	return out, nil
}

// Validate reports why cfg cannot be applied. Apply also refuses a target that is an
// address of this server.
func (cfg Config) Validate() error { return cfg.validate(false) }

func (cfg Config) validate(loopbackTargets bool) error {
	if len(cfg.Forwards) > MaxForwards {
		return fmt.Errorf("at most %d forwarded ports", MaxForwards)
	}
	seen, ranges := map[portKey]bool{}, 0
	for _, f := range cfg.Forwards {
		k := portKey{f.Proto, f.Port}
		what := string(f.Proto) + " port " + strconv.Itoa(int(f.Port))
		switch {
		case f.Proto != TCP && f.Proto != UDP:
			return fmt.Errorf("%s: the protocol is tcp or udp", what)
		case f.Port < MinPort:
			return fmt.Errorf("%s: forwarded ports start at %d", what, MinPort)
		case seen[k]:
			return fmt.Errorf("%s is listed twice", what)
		case f.Public && len(f.Allow) > 0:
			return fmt.Errorf("%s: open to everyone or a list, not both", what)
		case !f.Public && len(f.Allow) == 0:
			return fmt.Errorf("%s: nobody may connect; list addresses or say that it is public", what)
		case f.Target != (netip.AddrPort{}) && !validTarget(f.Target, cfg.Targets, loopbackTargets):
			return fmt.Errorf("%s: the target is not a container's address and port", what)
		case f.Database && (f.Proto != TCP || f.Public || (f.Handshake == nil) == (f.Greet == nil)):
			return fmt.Errorf("%s: a database port is TCP, has a list and requires TLS", what)
		case f.Database && len(f.Allow) > MaxDatabaseRanges:
			return fmt.Errorf("%s: at most %d ranges", what, MaxDatabaseRanges)
		}
		seen[k] = true
		if ranges += len(f.Allow); ranges > MaxRanges {
			return fmt.Errorf("at most %d address ranges in all", MaxRanges)
		}
		for _, p := range f.Allow {
			switch {
			case !p.IsValid() || p.Addr().Is4In6() || p.Addr().Zone() != "":
				return fmt.Errorf("%s: %s is not an address range", what, p)
			case p.Bits() == 0:
				return fmt.Errorf("%s: %s is everyone; say that the port is public instead", what, p)
			case f.Database && (p.Addr().Is4() && p.Bits() < 16 || !p.Addr().Is4() && p.Bits() < 32):
				return fmt.Errorf("%s: %s is too wide for a database", what, p)
			}
		}
	}
	for _, p := range slices.Concat(cfg.Refuse, cfg.Targets) {
		if !p.IsValid() {
			return errors.New("a range of the containers is not valid")
		}
	}
	return nil
}

func validTarget(t netip.AddrPort, in []netip.Prefix, loopbackOK bool) bool {
	a := t.Addr().Unmap()
	return a.IsValid() && t.Port() != 0 && !a.IsUnspecified() && !a.IsMulticast() && a.Zone() == "" &&
		(loopbackOK || !a.IsLoopback()) && !a.IsLinkLocalUnicast() &&
		slices.ContainsFunc(in, func(p netip.Prefix) bool { return p.Contains(a) })
}

// Apply makes the open ports what cfg says. Ports that are gone or have no target are closed
// first, then new ones are bound. Every connection and UDP client whose port is gone, whose
// address is no longer allowed or whose target changed is cut before Apply returns; the
// others go on. An error means that nothing was changed; a port that cannot be bound is its
// own Status.
func (m *Manager) Apply(cfg Config) ([]Status, error) {
	if err := cfg.validate(m.loopbackTargets); err != nil {
		return nil, err
	}
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	own, err := m.opt.OwnAddrs()
	if err != nil {
		return nil, fmt.Errorf("this server's addresses cannot be read: %w", err)
	}
	for _, f := range cfg.Forwards {
		if f.Target.IsValid() && slices.Contains(own, f.Target.Addr().Unmap()) {
			return nil, fmt.Errorf("%s port %d: the target is an address of this server", f.Proto, f.Port)
		}
	}
	next := map[portKey]Forward{}
	for _, f := range cfg.Forwards {
		f.Allow = slices.Clone(f.Allow)
		if f.Target.IsValid() {
			f.Target = netip.AddrPortFrom(f.Target.Addr().Unmap(), f.Target.Port())
		}
		next[portKey{f.Proto, f.Port}] = f
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errors.New("the forwarder is closed")
	}
	m.own = own
	m.refuse = m.refuse[:0]
	for _, p := range cfg.Refuse {
		if a := p.Addr(); a.Is4In6() && p.Bits() >= 96 {
			p = netip.PrefixFrom(a.Unmap(), p.Bits()-96)
		}
		m.refuse = append(m.refuse, p)
	}
	for k, p := range m.ports {
		f, keep := next[k]
		if !keep {
			m.closePort(p)
			delete(m.ports, k)
			continue
		}
		moved := f.Target != p.f.Target || f.Database != p.f.Database
		p.f = f
		if !f.Target.IsValid() {
			m.closePort(p)
			continue
		}
		for c := range p.conns {
			if moved || !m.allowed(p, c.peer) {
				c.cut()
			}
		}
		for a, c := range p.clients {
			if moved || !m.allowed(p, a.from.Addr().Unmap()) {
				m.dropClient(p, c)
			}
		}
	}
	var out []Status
	for _, f := range cfg.Forwards {
		k := portKey{f.Proto, f.Port}
		p := m.ports[k]
		if p == nil {
			p = &port{key: k, f: next[k], conns: map[*conn]struct{}{}, clients: map[udpKey]*udpClient{}}
			m.ports[k] = p
		}
		m.open(p)
		out = append(out, p.status(k))
	}
	return out, nil
}

// Retry binds a port again that could not be bound.
func (m *Manager) Retry(proto Proto, number uint16) (Status, bool) {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	k := portKey{proto, number}
	p := m.ports[k]
	if p == nil || m.closed {
		return Status{}, false
	}
	p.failed = ""
	m.open(p)
	return p.status(k), true
}

// open binds p when it has a target and is not bound. m.mu is held.
func (m *Manager) open(p *port) {
	if !p.f.Target.IsValid() || p.failed != "" || p.ln != nil || p.udp != nil {
		return
	}
	var err error
	if p.f.Proto == TCP {
		var ln net.Listener
		// The listener keeps the kernel's buffers (budget.go).
		lc := net.ListenConfig{KeepAliveConfig: m.t.keepalive, Control: options(0)}
		if ln, err = lc.Listen(context.Background(), "tcp", net.JoinHostPort(m.opt.Host, strconv.Itoa(int(p.f.Port)))); err == nil {
			p.ln, p.gone = ln, false
			m.wg.Add(1)
			go m.accept(p, ln)
		}
	} else {
		var socks []*datagramConn
		if socks, err = listenUDP(m.opt.Host, p.f.Port); err == nil {
			p.udp, p.gone = socks, false
			for _, s := range socks {
				m.wg.Add(1)
				go m.receive(p, s)
			}
		}
	}
	if err != nil {
		p.failed = err.Error()
	}
}

func (p *port) status(k portKey) Status {
	s := Status{Proto: k.proto, Port: k.port, State: StateOpen}
	switch {
	case !p.f.Target.IsValid():
		s.State = StateWaiting
	case p.failed != "":
		s.State, s.Error = StateFailed, p.failed
	}
	return s
}

// closePort closes the listener and cuts everything on it. m.mu is held.
func (m *Manager) closePort(p *port) {
	p.gone = true
	for c := range p.conns {
		c.cut()
	}
	for _, c := range p.clients {
		m.dropClient(p, c)
	}
	if p.ln != nil {
		_ = p.ln.Close()
		p.ln = nil
	}
	for _, s := range p.udp {
		closeQuietly(s.c)
	}
	p.udp = nil
}

// Close closes every port and connection and returns when no goroutine is left.
func (m *Manager) Close() {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	m.mu.Lock()
	m.closed = true
	for _, p := range m.ports {
		m.closePort(p)
	}
	clear(m.ports)
	m.mu.Unlock()
	m.wg.Wait()
}

// allowed reports whether peer (unmapped) may use p. m.mu is held.
func (m *Manager) allowed(p *port, peer netip.Addr) bool {
	peer = peer.WithZone("")
	has := func(x netip.Prefix) bool { return x.Contains(peer) }
	if !peer.IsValid() || slices.ContainsFunc(m.refuse, has) {
		return false
	}
	// A UDP sender's address can be forged: this server's own are refused, and with a loopback
	// address among them (the product's list always has one) all of loopback.
	if p.f.Proto == UDP && (slices.Contains(m.own, peer) || peer.IsLoopback() && slices.ContainsFunc(m.own, netip.Addr.IsLoopback)) {
		return false
	}
	return p.f.Public || slices.ContainsFunc(p.f.Allow, has)
}

// recovered ends a goroutine's panic: a bug here must not stop the sites in this process.
func (m *Manager) recovered(p *port) {
	if v := recover(); v != nil {
		m.mu.Lock()
		p.trace.panics++
		m.mu.Unlock()
		m.opt.Log.Error("a forwarded connection failed", "port", p.key.port, "panic", v, "stack", string(debug.Stack()))
	}
}

func closeQuietly(c io.Closer) { _ = c.Close() }
