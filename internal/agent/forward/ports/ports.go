// Package ports is the server agent's use of the forwarder (plan 0043, D): it turns
// ports_apply's list into the forwarder's configuration and reports what each port does.
// It is apart from agentops so that the slim agent links no forwarder.
package ports

import (
	"errors"
	"log/slog"
	"net/netip"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/forward"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/portca"
)

// Options configure a Server.
type Options struct {
	Log *slog.Logger
	// OnBurst is told about a burst of refusals on a port, at most once an hour per port.
	OnBurst func(proto string, port int)
	// OnOpen is told when the first port opens and when the last one closes: the
	// forwarder's memory is used only in between.
	OnOpen func(open bool)
	// CA is this install's database CA, made at the first use; nil: no database ports.
	CA func() (*portca.CA, error)
}

// Server is the public ports of this server.
type Server struct {
	ca     func() (*portca.CA, error)
	log    *slog.Logger
	onOpen func(bool)
	m      *forward.Manager

	mu     sync.Mutex // one Apply at a time; guards status and open
	status []agentops.PortStatus
	cfg    map[portName]agentops.PortForward // what the forwarder enforces
	open   bool
}

// New returns a Server with no port open.
func New(o Options) *Server {
	var burst func(forward.Proto, uint16)
	if o.OnBurst != nil {
		burst = func(p forward.Proto, n uint16) { o.OnBurst(string(p), int(n)) }
	}
	return &Server{ca: o.CA, log: o.Log, onOpen: o.OnOpen, m: forward.New(forward.Options{Log: o.Log, OnBurst: burst})}
}

// Apply makes the public ports what forwards says.
func (s *Server) Apply(forwards []agentops.PortForward, refuse, targets []netip.Prefix, retry bool) ([]agentops.PortStatus, error) {
	cfg := forward.Config{Refuse: refuse, Targets: targets}
	// A port whose certificate cannot be made is left out, so closed, and told as failed:
	// it stops no other port.
	broken := map[int]string{}
	for i, f := range forwards {
		x, why, err := s.forward(f)
		if err != nil {
			return nil, err
		}
		if why != "" {
			broken[i] = why
			continue
		}
		cfg.Forwards = append(cfg.Forwards, x)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	got, err := s.m.Apply(cfg)
	if err != nil {
		return nil, err
	}
	out := make([]agentops.PortStatus, len(forwards))
	open, next := false, 0
	for i, f := range forwards {
		if why, left := broken[i]; left {
			out[i] = agentops.PortStatus{Proto: f.Proto, Port: f.Port, State: agentops.PortFailed, Error: why}
			continue
		}
		g := got[next]
		next++
		if g.State == forward.StateFailed && retry {
			if again, ok := s.m.Retry(g.Proto, g.Port); ok {
				g = again
			}
		}
		out[i] = agentops.PortStatus{Proto: string(g.Proto), Port: int(g.Port), State: g.State, Error: g.Error}
		open = open || g.State == forward.StateOpen
	}
	s.status, s.cfg = out, map[portName]agentops.PortForward{}
	for _, f := range forwards {
		s.cfg[portName{f.Proto, f.Port}] = f
	}
	if open != s.open && s.onOpen != nil {
		s.onOpen(open)
	}
	s.open = open
	return append([]agentops.PortStatus(nil), out...), nil
}

// forward is the forwarder's entry for one of the list; why is set for one that is left
// out, so closed.
func (s *Server) forward(f agentops.PortForward) (x forward.Forward, why string, err error) {
	x = forward.Forward{Proto: forward.Proto(f.Proto), Port: uint16(f.Port), Public: f.Public}
	if f.Target != "" {
		to, err := netip.ParseAddrPort(f.Target)
		if err != nil {
			return x, "", errors.New("a target is not an address and a port")
		}
		x.Target = to
	}
	for _, a := range f.Allow {
		p, err := netip.ParsePrefix(a)
		if err != nil {
			return x, "", errors.New("an allowed range is not a range")
		}
		x.Allow = append(x.Allow, p.Masked())
	}
	if f.Mode == agentops.PortModeMySQL {
		x.Database, x.Greet, x.Verify = true, mysqlStart, f.Verify
		if x.Target.IsValid() && x.Verify == nil {
			return x, "", errors.New("a database port has no way to check its target")
		}
	} else if f.Mode != "" {
		h, err := s.handshake(f)
		if err != nil {
			if s.log != nil {
				s.log.Warn("the certificate of a database port cannot be made", "port", f.Port, "err", err)
			}
			return x, "the database certificate cannot be made or read (see the server log)", nil
		}
		x.Database, x.Handshake, x.Verify = true, h, f.Verify
		if x.Target.IsValid() && x.Verify == nil {
			return x, "", errors.New("a database port has no way to check its target")
		}
	}
	return x, "", nil
}

func (s *Server) handshake(f agentops.PortForward) (portca.Handshake, error) {
	if s.ca == nil {
		return nil, errors.New("database access is not available on this server")
	}
	ca, err := s.ca()
	if err != nil {
		return nil, err
	}
	if f.Mode == agentops.PortModePostgres {
		return ca.Postgres(f.Names)
	}
	return ca.TLS(f.Names)
}

// Read is the state and activity of every port of the last list.
func (s *Server) Read() []agentops.PortTrace {
	s.mu.Lock()
	defer s.mu.Unlock()
	stats := map[portName]forward.PortStats{}
	for _, x := range s.m.Stats() {
		stats[portName{string(x.Proto), int(x.Port)}] = x
	}
	out := make([]agentops.PortTrace, 0, len(s.status))
	for _, st := range s.status {
		x, f := stats[portName{st.Proto, st.Port}], s.cfg[portName{st.Proto, st.Port}]
		t := agentops.PortTrace{Proto: st.Proto, Port: st.Port, State: st.State, Error: st.Error,
			Service: f.Service, Public: f.Public, Allow: f.Allow, Active: x.Active, Counts: x.Counts, Dropped: x.Dropped}
		for _, seen := range x.Last {
			t.Last = append(t.Last, agentops.PortSeen{Addr: seen.Addr.String(), Result: seen.Result, At: seen.At})
		}
		out = append(out, t)
	}
	return out
}

// Close closes every port and connection.
func (s *Server) Close() { s.m.Close() }

type portName struct {
	proto string
	port  int
}
