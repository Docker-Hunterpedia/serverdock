// Package cfranges holds Cloudflare's published proxy address ranges, as a dated copy built
// into the program (plan 0041, section D; plan 0006, D8). Nothing is fetched at run time: the
// list changes with a release of ServerDock.
package cfranges

import (
	_ "embed"
	"net/netip"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// source is the list with its date and origin in the header. It is parsed on first use, never
// at package load.
//
//go:embed cloudflare-ips.txt
var source string

type list struct {
	date     string
	prefixes []netip.Prefix
}

var parsed = sync.OnceValue(func() list {
	var l list
	for _, line := range strings.Split(source, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
		case strings.HasPrefix(line, "# Retrieved:"):
			l.date = strings.TrimSpace(strings.TrimPrefix(line, "# Retrieved:"))
		case strings.HasPrefix(line, "#"):
		default:
			if p, err := netip.ParsePrefix(line); err == nil {
				l.prefixes = append(l.prefixes, p.Masked())
			}
		}
	}
	return l
})

// Date is when the list was retrieved (YYYY-MM-DD).
func Date() string { return parsed().date }

// Contains reports whether a is in one of the ranges (an IPv4-mapped address is judged as the
// IPv4 address). It does not allocate after the first call.
func Contains(a netip.Addr) bool {
	a = netpolicy.Normalise(a)
	for _, p := range parsed().prefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// Overlaps reports whether p shares any address with the ranges.
func Overlaps(p netip.Prefix) bool {
	p = p.Masked()
	for _, c := range parsed().prefixes {
		if c.Overlaps(p) {
			return true
		}
	}
	return false
}
