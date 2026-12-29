// Package netprobe is the connection test of plan 0053 D6: resolve one name and open one
// TCP connection to it, from inside the network of the container the helper shares. It is
// the only program that runs in that helper; it sends nothing and reads nothing.
package netprobe

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The results.
const (
	Reached  = "reached"
	NotFound = "not_found"
	Refused  = "refused" // reached, nothing listens
	Timeout  = "timeout"
)

// Result is what the helper prints, one JSON line.
type Result struct {
	Result string `json:"result"`
	Addr   string `json:"addr,omitempty"`
	Millis int64  `json:"ms"`
}

// Run probes name:port within limit. It connects only to an address inside one of within, the
// networks of the container whose place it takes: a name that goes nowhere there may be
// answered by the server's own resolver with a stranger's address, which is "not found".
func Run(ctx context.Context, name string, port int, limit time.Duration, within []netip.Prefix) Result {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	start := time.Now()
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, name)
	if err != nil || len(addrs) == 0 {
		var de *net.DNSError
		if errors.As(err, &de) && de.IsTimeout {
			return Result{Result: Timeout, Millis: time.Since(start).Milliseconds()}
		}
		return Result{Result: NotFound, Millis: time.Since(start).Milliseconds()}
	}
	ip := ""
	for _, a := range addrs {
		if at, ok := netip.AddrFromSlice(a.IP); ok && slices.ContainsFunc(within, func(p netip.Prefix) bool { return p.Contains(at.Unmap()) }) {
			ip = at.Unmap().String()
			break
		}
	}
	if ip == "" {
		return Result{Result: NotFound, Millis: time.Since(start).Milliseconds()}
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(ip, strconv.Itoa(port)))
	res := Result{Result: Reached, Addr: ip, Millis: time.Since(start).Milliseconds()}
	switch {
	case err == nil:
		conn.Close()
	case errors.Is(err, syscall.ECONNREFUSED):
		res.Result = Refused
	default:
		res.Result = Timeout
	}
	return res
}

// Main is "net-probe <name> <port> <range>[,<range>…]".
func Main(args []string, out io.Writer) int {
	if len(args) != 3 {
		return 2
	}
	port, err := strconv.Atoi(args[1])
	if err != nil || port < 1 || port > 65535 {
		return 2
	}
	within, err := Ranges(args[2])
	if err != nil {
		return 2
	}
	if json.NewEncoder(out).Encode(Run(context.Background(), args[0], port, 5*time.Second, within)) != nil {
		return 1
	}
	return 0
}

// Ranges reads "10.0.0.0/25,10.1.0.0/25": at least one, and nothing wider than a /8.
func Ranges(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, part := range strings.Split(s, ",") {
		p, err := netip.ParsePrefix(part)
		if err != nil || p.Bits() < 8 {
			return nil, errors.New("not a list of address ranges")
		}
		out = append(out, p.Masked())
	}
	return out, nil
}
