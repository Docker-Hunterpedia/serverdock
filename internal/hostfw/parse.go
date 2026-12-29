package hostfw

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

const maxProc = 8 << 20

// Socket is one listening socket of /proc/net.
type Socket struct {
	Proto string
	Addr  netip.Addr
	Port  int
	UID   int
	Inode uint64
}

// ParseProcNet reads /proc/net/{tcp,tcp6,udp,udp6}: listening TCP sockets, and UDP sockets
// that are not connected. Lines it cannot read are skipped.
func ParseProcNet(proto string, b []byte) []Socket {
	if len(b) > maxProc {
		b = b[:maxProc]
	}
	var out []Socket
	for _, line := range bytes.Split(b, []byte{'\n'}) {
		f := strings.Fields(string(line))
		if len(f) < 10 || !strings.HasSuffix(f[0], ":") {
			continue
		}
		local, port, ok := hexAddr(f[1])
		remote, rport, rok := hexAddr(f[2])
		if !ok || !rok || port == 0 {
			continue
		}
		if proto == "tcp" && f[3] != "0A" || proto == "udp" && (rport != 0 || !remote.IsUnspecified()) {
			continue
		}
		uid, err := strconv.ParseUint(f[7], 10, 32)
		if err != nil {
			continue
		}
		ino, err := strconv.ParseUint(f[9], 10, 64)
		if err != nil || ino == 0 {
			continue
		}
		out = append(out, Socket{Proto: proto, Addr: local, Port: port, UID: int(uid), Inode: ino})
	}
	return out
}

// hexAddr reads "0100007F:0016": the address in words of the machine's order.
func hexAddr(s string) (netip.Addr, int, bool) {
	a, p, ok := strings.Cut(s, ":")
	if !ok || len(p) != 4 || len(a) != 8 && len(a) != 32 {
		return netip.Addr{}, 0, false
	}
	b, err := hex.DecodeString(a)
	if err != nil {
		return netip.Addr{}, 0, false
	}
	for i := 0; i < len(b); i += 4 {
		slices.Reverse(b[i : i+4])
	}
	port, err := strconv.ParseUint(p, 16, 16)
	if err != nil {
		return netip.Addr{}, 0, false
	}
	addr, ok := netip.AddrFromSlice(b)
	return addr, int(port), ok
}

// Loopback says only the server itself reaches a socket bound to a.
func Loopback(a netip.Addr) bool { return a.Unmap().IsLoopback() }

// ParseSSHD reads the ports of `sshd -T`.
func ParseSSHD(b []byte) []int {
	var out []int
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		v := ""
		switch strings.ToLower(f[0]) {
		case "port":
			v = f[1]
		case "listenaddress":
			if i := strings.LastIndexByte(f[1], ':'); i >= 0 {
				v = f[1][i+1:]
			}
		}
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 65535 {
			out = append(out, n)
		}
	}
	return out
}

// ParseSocketListen reads the TCP ports of `systemctl show --property=ActiveState,Listen`
// of an active socket unit: "Listen=[::]:22 (Stream)".
func ParseSocketListen(b []byte) []int {
	text := string(b)
	if !strings.Contains(text, "ActiveState=active") {
		return nil
	}
	var out []int
	for _, line := range strings.Split(text, "\n") {
		v, ok := strings.CutPrefix(line, "Listen=")
		if !ok || !strings.HasSuffix(v, "(Stream)") {
			continue
		}
		v = strings.TrimSpace(strings.TrimSuffix(v, "(Stream)"))
		if i := strings.LastIndexByte(v, ':'); i >= 0 {
			v = v[i+1:]
		}
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 65535 {
			out = append(out, n)
		}
	}
	return out
}

// trusted says an interface is one the rules let everything in from.
func trusted(iface string) bool {
	for _, p := range slices.Concat(containerIfaces, vpnIfaces) {
		if prefix, wild := strings.CutSuffix(p, "*"); wild && strings.HasPrefix(iface, prefix) || iface == p {
			return true
		}
	}
	return false
}

// DefaultRouteTrusted reads `ip -j route show table all` and returns the first interface of
// a default route that the rules would trust, "" when there is none. An answer that cannot
// be read is an error.
func DefaultRouteTrusted(b []byte) (string, error) {
	if len(bytes.TrimSpace(b)) == 0 {
		return "", nil
	}
	var routes []struct {
		Dst      string `json:"dst"`
		Dev      string `json:"dev"`
		Type     string `json:"type"`
		Nexthops []struct {
			Dev string `json:"dev"`
		} `json:"nexthops"`
	}
	if err := json.Unmarshal(b, &routes); err != nil {
		return "", err
	}
	for _, r := range routes {
		// The halves are the usual way to send everything through a VPN.
		switch r.Dst {
		case "default", "0.0.0.0/0", "::/0", "0.0.0.0/1", "128.0.0.0/1", "::/1", "8000::/1", "2000::/3":
		default:
			continue
		}
		switch r.Type {
		case "unreachable", "blackhole", "prohibit", "throw":
			continue
		}
		devs := []string{r.Dev}
		for _, n := range r.Nexthops {
			devs = append(devs, n.Dev)
		}
		for _, d := range devs {
			if d != "" && d != "lo" && trusted(d) {
				return d, nil
			}
		}
	}
	return "", nil
}

// ParseWG reads `wg show all listen-port`.
func ParseWG(b []byte) []int {
	var out []int
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		if n, err := strconv.Atoi(f[1]); err == nil && n >= 1 && n <= 65535 {
			out = append(out, n)
		}
	}
	return out
}

// DockerPort is a port Docker publishes: it does not pass an input firewall.
type DockerPort struct {
	Container string `json:"container"`
	Proto     string `json:"proto"`
	Port      int    `json:"port"`
}

const maxDockerPorts = 100

// ParseDockerPS reads `docker ps --format "{{.Names}}\t{{.Ports}}"` and returns what is
// published on an address that is not the server's own.
func ParseDockerPS(b []byte) []DockerPort {
	var out []DockerPort
	for _, line := range strings.Split(string(b), "\n") {
		name, ports, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		for _, p := range strings.Split(ports, ", ") {
			host, inner, ok := strings.Cut(p, "->")
			if !ok {
				continue
			}
			_, proto, _ := strings.Cut(inner, "/")
			i := strings.LastIndexByte(host, ':')
			if i < 0 || proto != "tcp" && proto != "udp" {
				continue
			}
			if a, err := netip.ParseAddr(strings.Trim(host[:i], "[]")); err == nil && Loopback(a) {
				continue
			}
			first, last, isRange := strings.Cut(host[i+1:], "-")
			lo, err := strconv.Atoi(first)
			if err != nil {
				continue
			}
			hi := lo
			if isRange {
				if hi, err = strconv.Atoi(last); err != nil {
					continue
				}
			}
			for n := lo; n >= 1 && n <= hi && n <= 65535 && len(out) < maxDockerPorts; n++ {
				d := DockerPort{Container: cleanName(name), Proto: proto, Port: n}
				if !slices.Contains(out, d) {
					out = append(out, d)
				}
			}
		}
	}
	return out
}
