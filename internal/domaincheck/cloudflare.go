package domaincheck

import (
	"net/netip"

	"github.com/Docker-Hunterpedia/serverdock/internal/cfranges"
)

// The list lives in internal/cfranges, which the proxy uses too (plan 0041, section D).

// CloudflareListDate is when the embedded list was retrieved (YYYY-MM-DD).
func CloudflareListDate() string { return cfranges.Date() }

// IsCloudflare reports whether a is in Cloudflare's published proxy ranges (an
// IPv4-mapped address is judged as the IPv4 address).
func IsCloudflare(a netip.Addr) bool { return cfranges.Contains(a) }

// CloudflareOverlaps reports whether p shares any address with Cloudflare's published
// proxy ranges (the panel allowlist refuses such a prefix: plan 0015 D9).
func CloudflareOverlaps(p netip.Prefix) bool { return cfranges.Overlaps(p) }
