package domaincheck

import (
	_ "embed"
	"net/netip"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// cloudflareIPs is Cloudflare's published list of proxy addresses with its date and
// source in the header. It is parsed on first use, never at package load, and never
// refreshed at run time (D8).
//
//go:embed cloudflare-ips.txt
var cloudflareIPs string

type cfList struct {
	date     string
	prefixes []netip.Prefix
}

var cloudflare = sync.OnceValue(func() cfList {
	var l cfList
	for _, line := range strings.Split(cloudflareIPs, "\n") {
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

// CloudflareListDate is when the embedded list was retrieved (YYYY-MM-DD).
func CloudflareListDate() string { return cloudflare().date }

// IsCloudflare reports whether a is in Cloudflare's published proxy ranges (an
// IPv4-mapped address is judged as the IPv4 address).
func IsCloudflare(a netip.Addr) bool {
	a = netpolicy.Normalise(a)
	for _, p := range cloudflare().prefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// CloudflareOverlaps reports whether p shares any address with Cloudflare's published
// proxy ranges (the panel allowlist refuses such a prefix: plan 0015 D9).
func CloudflareOverlaps(p netip.Prefix) bool {
	p = p.Masked()
	for _, c := range cloudflare().prefixes {
		if c.Overlaps(p) {
			return true
		}
	}
	return false
}
