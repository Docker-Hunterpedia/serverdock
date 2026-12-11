package checks

import (
	"bytes"
	"strconv"
	"strings"
)

// The parsers below read files a hostile or damaged host can shape. Each caps its
// input, never panics and never returns a value outside its stated range
// (FuzzOSRelease, FuzzProcNetTCP).

const (
	maxOSRelease = 64 << 10
	maxProcNet   = 8 << 20
	maxMeminfo   = 64 << 10
)

// OSRelease is the part of /etc/os-release the distribution check uses.
type OSRelease struct {
	ID        string // lower case: "ubuntu"
	IDLike    string // lower case ID_LIKE: "ubuntu debian"
	VersionID string // "24.04"
	Pretty    string // PRETTY_NAME, for display only
	Name      string // NAME, the fallback for display when there is no PRETTY_NAME
}

// ParseOSRelease reads os-release(5): KEY=VALUE lines, values bare or in single or
// double quotes, "#" comments. The last assignment of a key wins. Input beyond 64 KiB is
// ignored. Values are cut at 128 bytes.
func ParseOSRelease(b []byte) OSRelease {
	if len(b) > maxOSRelease {
		b = b[:maxOSRelease]
	}
	var r OSRelease
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = unquoteOS(strings.TrimSpace(v))
		if len(v) > 128 {
			v = v[:128]
		}
		switch strings.TrimSpace(k) {
		case "ID":
			r.ID = strings.ToLower(v)
		case "ID_LIKE":
			r.IDLike = strings.ToLower(v)
		case "VERSION_ID":
			r.VersionID = v
		case "PRETTY_NAME":
			r.Pretty = v
		case "NAME":
			r.Name = v
		}
	}
	return r
}

// unquoteOS removes one pair of quotes and the backslash escapes os-release allows.
func unquoteOS(v string) string {
	if len(v) == 0 {
		return v
	}
	q := v[0]
	if q != '"' && q != '\'' {
		return v
	}
	var sb strings.Builder
	for i := 1; i < len(v); i++ {
		c := v[i]
		switch {
		case c == q:
			return sb.String()
		case c == '\\' && q == '"' && i+1 < len(v) && strings.IndexByte("\"\\$`", v[i+1]) >= 0:
			i++
			sb.WriteByte(v[i])
		default:
			sb.WriteByte(c)
		}
	}
	return sb.String() // no closing quote: what there is
}

// Listener is a TCP socket in the LISTEN state.
type Listener struct {
	Port  int    // 1 to 65535
	Inode uint64 // the socket's inode, as /proc/<pid>/fd shows it
}

// ParseProcNetTCP reads /proc/net/tcp or /proc/net/tcp6 (the IPv4 and IPv6 forms differ
// only in the width of the address) and returns the sockets in the LISTEN state (st 0A).
// Lines it cannot read are skipped. Input beyond 8 MiB is ignored.
func ParseProcNetTCP(b []byte) []Listener {
	if len(b) > maxProcNet {
		b = b[:maxProcNet]
	}
	var out []Listener
	for _, line := range bytes.Split(b, []byte{'\n'}) {
		f := strings.Fields(string(line))
		// sl local rem st tx:rx tr:tm retrnsmt uid timeout inode ...
		if len(f) < 10 || !strings.HasSuffix(f[0], ":") || f[3] != "0A" {
			continue
		}
		_, ph, ok := cutLast(f[1], ':')
		if !ok || len(ph) != 4 {
			continue
		}
		port, err := strconv.ParseUint(ph, 16, 16)
		if err != nil || port == 0 {
			continue
		}
		ino, err := strconv.ParseUint(f[9], 10, 64)
		if err != nil {
			continue
		}
		out = append(out, Listener{Port: int(port), Inode: ino})
	}
	return out
}

func cutLast(s string, sep byte) (before, after string, ok bool) {
	i := strings.LastIndexByte(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+1:], true
}

// Meminfo is the part of /proc/meminfo the memory check uses, in bytes. A field that
// was not found is 0 with its Has flag false.
type Meminfo struct {
	MemTotal, MemAvailable, SwapTotal, SwapFree             uint64
	HasMemTotal, HasMemAvailable, HasSwapTotal, HasSwapFree bool
}

// ParseMeminfo reads /proc/meminfo ("MemTotal:  1016852 kB").
func ParseMeminfo(b []byte) Meminfo {
	if len(b) > maxMeminfo {
		b = b[:maxMeminfo]
	}
	var m Meminfo
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		if len(f) != 2 || f[1] != "kB" {
			continue
		}
		kb, err := strconv.ParseUint(f[0], 10, 64)
		if err != nil || kb > 1<<40 {
			continue
		}
		switch k {
		case "MemTotal":
			m.MemTotal, m.HasMemTotal = kb<<10, true
		case "MemAvailable":
			m.MemAvailable, m.HasMemAvailable = kb<<10, true
		case "SwapTotal":
			m.SwapTotal, m.HasSwapTotal = kb<<10, true
		case "SwapFree":
			m.SwapFree, m.HasSwapFree = kb<<10, true
		}
	}
	return m
}

// ParseKernel reads the major and minor number from a kernel release ("6.8.0-45-generic").
func ParseKernel(s string) (major, minor int, ok bool) {
	s = strings.TrimSpace(s)
	a, rest, found := strings.Cut(s, ".")
	if !found {
		return 0, 0, false
	}
	b := rest
	for i := 0; i < len(rest); i++ {
		if rest[i] < '0' || rest[i] > '9' {
			b = rest[:i]
			break
		}
	}
	x, err1 := strconv.Atoi(a)
	y, err2 := strconv.Atoi(b)
	if err1 != nil || err2 != nil || x < 0 || y < 0 || x > 9999 || y > 9999 {
		return 0, 0, false
	}
	return x, y, true
}

// ParseShow reads `systemctl show` output ("Name=value" lines). The first line for a
// name wins; a line without "=" is ignored.
func ParseShow(b []byte) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok || k == "" || len(k) > 64 {
			continue
		}
		if _, dup := out[k]; !dup {
			out[k] = strings.TrimRight(v, "\r")
		}
	}
	return out
}

// hasDefaultRoute reads /proc/net/route: a usable (RTF_UP) route with destination and
// mask 0.0.0.0.
func hasDefaultRoute(b []byte) bool {
	if len(b) > maxProcNet {
		b = b[:maxProcNet]
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		if fl, err := strconv.ParseUint(f[3], 16, 32); err == nil && fl&1 != 0 {
			return true
		}
	}
	return false
}
