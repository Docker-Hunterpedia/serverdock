package domains

import (
	"net/netip"
	"strings"
)

// maxHostHeader bounds the input of NormaliseHost: a name of 253 characters, a
// bracketed IPv6 literal and a port fit well inside it.
const maxHostHeader = 300

// NormaliseHost is the one Host function every lookup uses (plan 0006, D2): the
// Host header of a request, the TLS server name of a handshake, a --panel-host
// value, the keys of the host table and the uploaded-certificate map.
//
// It lowercases, strips the port (bracketed IPv6 aware) and strips one trailing dot.
// The result is one of:
//   - a domain name: letters, digits, hyphens and dots only, labels of 1 to 63
//     characters, at most 253 characters, no leading, trailing or doubled dot;
//   - an IPv4 literal in canonical form ("203.0.113.5");
//   - an IPv6 literal in canonical form and in brackets ("[2001:db8::1]"), so the
//     key is itself a valid input and NormaliseHost(NormaliseHost(h)) is stable.
//
// ok is false for anything else: an empty value, a non-ASCII byte (a non-ASCII Host
// is 421), a space or control character, userinfo or a path, a bare IPv6 literal
// without brackets, an IPv6 zone, a port that is not 0 to 65535, a last label of
// digits that is not an IPv4 literal. Callers answer 421 (or a handshake that gets
// the panel leaf) for !ok; they never look the value up.
func NormaliseHost(h string) (key string, ok bool) {
	if h == "" || len(h) > maxHostHeader {
		return "", false
	}
	for i := 0; i < len(h); i++ {
		if c := h[i]; c <= 0x20 || c >= 0x7f {
			return "", false
		}
	}
	if h[0] == '[' {
		end := strings.IndexByte(h, ']')
		if end < 0 || !validPortSuffix(h[end+1:]) {
			return "", false
		}
		a, err := netip.ParseAddr(h[1:end])
		if err != nil || !a.Is6() || a.Zone() != "" {
			return "", false
		}
		return "[" + a.String() + "]", true
	}
	host := h
	if i := strings.IndexByte(h, ':'); i >= 0 {
		if !validPortSuffix(h[i:]) {
			return "", false
		}
		host = h[:i]
	}
	host = strings.ToLower(host)
	host = strings.TrimSuffix(host, ".")
	if host == "" || len(host) > MaxNameLen {
		return "", false
	}
	last := host
	for _, l := range strings.Split(host, ".") {
		if l == "" || len(l) > MaxLabelLen {
			return "", false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return "", false
			}
		}
		last = l
	}
	if allDigits(last) {
		// Digits in the last place: only a canonical IPv4 literal is a host.
		a, err := netip.ParseAddr(host)
		if err != nil || !a.Is4() || a.String() != host {
			return "", false
		}
	}
	return host, true
}

// validPortSuffix accepts "" or ":" followed by up to five digits that are at most
// 65535 (an empty port, "host:", is allowed by RFC 3986).
func validPortSuffix(s string) bool {
	if s == "" {
		return true
	}
	if s[0] != ':' || len(s) > 6 {
		return false
	}
	n := 0
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
		n = n*10 + int(s[i]-'0')
	}
	return n <= 65535
}
