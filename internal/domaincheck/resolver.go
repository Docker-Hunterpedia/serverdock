package domaincheck

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/miekg/dns"
)

// Status is how a name's answer ended.
type Status int

// A resolver answer is either a normal one (possibly with no records) or a name that
// does not exist.
const (
	StatusOK Status = iota
	StatusNXDomain
)

// ErrNoResolver is returned when the host has no resolver configured.
var ErrNoResolver = errors.New("no resolver configured")

// Resolver looks names up. The real one asks the resolvers of /etc/resolv.conf; tests
// give a fake. A lookup that fails (a timeout, SERVFAIL, no resolver) is an error and
// says nothing about the name.
type Resolver interface {
	// LookupAddrs returns the A (v6 false) or AAAA (v6 true) addresses of name,
	// following CNAMEs as the resolver does.
	LookupAddrs(ctx context.Context, name string, v6 bool) ([]netip.Addr, Status, error)
	// LookupCAA returns the CAA records at name (none is not an error).
	LookupCAA(ctx context.Context, name string) ([]CAA, error)
	// LookupNS returns the NS host names at name (none, including NXDOMAIN, is not an
	// error). Used only for the provider help link.
	LookupNS(ctx context.Context, name string) ([]string, error)
}

// SystemResolver asks the resolvers listed in a resolv.conf file with miekg/dns (the
// standard library cannot tell NXDOMAIN from "no data" and cannot read CAA). It
// does not read /etc/hosts and does not apply search domains: a certificate authority
// does neither either. Limits: names that only nsswitch knows (mDNS, a local daemon)
// are not seen, the options of resolv.conf (timeout, attempts, rotate) are ignored, and
// at most three servers are asked, each for at most one second, in order.
type SystemResolver struct {
	// Path is the resolv.conf file; empty means /etc/resolv.conf.
	Path string
	// Port overrides the resolvers' port (tests); empty means the file's (53).
	Port string
}

const maxAnswers = 32

func (r SystemResolver) servers() ([]string, error) {
	path := r.Path
	if path == "" {
		path = "/etc/resolv.conf"
	}
	conf, err := dns.ClientConfigFromFile(path)
	if err != nil || len(conf.Servers) == 0 {
		return nil, ErrNoResolver
	}
	port := conf.Port
	if r.Port != "" {
		port = r.Port
	}
	out := make([]string, 0, 3)
	for _, s := range conf.Servers {
		out = append(out, net.JoinHostPort(s, port))
		if len(out) == 3 {
			break
		}
	}
	return out, nil
}

// exchange asks the servers in turn until one gives an answer that is not SERVFAIL or
// REFUSED. A truncated UDP answer is asked again over TCP.
func (r SystemResolver) exchange(ctx context.Context, name string, qtype uint16) (*dns.Msg, error) {
	servers, err := r.servers()
	if err != nil {
		return nil, err
	}
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), qtype)
	m.RecursionDesired = true
	m.SetEdns0(1232, false)
	var last error = ErrNoResolver
	for _, s := range servers {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		in, _, err := (&dns.Client{Net: "udp", Timeout: time.Second}).ExchangeContext(ctx, m, s)
		if err == nil && in.Truncated {
			in, _, err = (&dns.Client{Net: "tcp", Timeout: time.Second}).ExchangeContext(ctx, m, s)
		}
		if err != nil {
			last = err
			continue
		}
		if in.Rcode == dns.RcodeServerFailure || in.Rcode == dns.RcodeRefused {
			last = errors.New("the resolver answered " + dns.RcodeToString[in.Rcode])
			continue
		}
		return in, nil
	}
	return nil, last
}

// LookupAddrs implements Resolver.
func (r SystemResolver) LookupAddrs(ctx context.Context, name string, v6 bool) ([]netip.Addr, Status, error) {
	qt := dns.TypeA
	if v6 {
		qt = dns.TypeAAAA
	}
	in, err := r.exchange(ctx, name, qt)
	if err != nil {
		return nil, StatusOK, err
	}
	switch in.Rcode {
	case dns.RcodeSuccess:
	case dns.RcodeNameError:
		return nil, StatusNXDomain, nil
	default:
		return nil, StatusOK, errors.New("the resolver answered " + dns.RcodeToString[in.Rcode])
	}
	var out []netip.Addr
	for _, rr := range in.Answer {
		var raw net.IP
		switch x := rr.(type) {
		case *dns.A:
			if !v6 {
				raw = x.A
			}
		case *dns.AAAA:
			if v6 {
				raw = x.AAAA
			}
		}
		if a, ok := netip.AddrFromSlice(raw); ok {
			out = append(out, a.Unmap())
		}
		if len(out) == maxAnswers {
			break
		}
	}
	return out, StatusOK, nil
}

// LookupCAA implements Resolver.
func (r SystemResolver) LookupCAA(ctx context.Context, name string) ([]CAA, error) {
	in, err := r.exchange(ctx, name, dns.TypeCAA)
	if err != nil {
		return nil, err
	}
	switch in.Rcode {
	case dns.RcodeSuccess, dns.RcodeNameError:
	default:
		return nil, errors.New("the resolver answered " + dns.RcodeToString[in.Rcode])
	}
	var out []CAA
	for _, rr := range in.Answer {
		if c, ok := rr.(*dns.CAA); ok {
			out = append(out, CAA{Flag: c.Flag, Tag: c.Tag, Value: c.Value})
			if len(out) == maxAnswers {
				break
			}
		}
	}
	return out, nil
}

// LookupNS implements Resolver.
func (r SystemResolver) LookupNS(ctx context.Context, name string) ([]string, error) {
	in, err := r.exchange(ctx, name, dns.TypeNS)
	if err != nil {
		return nil, err
	}
	switch in.Rcode {
	case dns.RcodeSuccess, dns.RcodeNameError:
	default:
		return nil, errors.New("the resolver answered " + dns.RcodeToString[in.Rcode])
	}
	var out []string
	owner := dns.Fqdn(name)
	for _, rr := range in.Answer {
		// Only records owned by the name asked about: a resolver's answer may carry others.
		if n, ok := rr.(*dns.NS); ok && strings.EqualFold(n.Hdr.Name, owner) {
			out = append(out, n.Ns)
			if len(out) == maxAnswers {
				break
			}
		}
	}
	return out, nil
}

// cause is the short, fixed reason shown for a failed lookup. Never the error text:
// a resolver's words are not shown.
func cause(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timed out"
	case errors.Is(err, ErrNoResolver):
		return "no resolver is configured"
	}
	return "resolver error"
}
