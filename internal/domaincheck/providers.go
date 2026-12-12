package domaincheck

import (
	"context"
	"strings"
)

// ProviderResult names the DNS provider of a domain and links to that provider's own
// help page for adding a record. It is shown only when the name servers are in the
// table below; the URL is a constant of this file, never taken from DNS data.
type ProviderResult struct {
	Name    string `json:"name" doc:"the DNS provider, from the domain's name servers"`
	HelpURL string `json:"help_url" doc:"the provider's help page for adding a DNS record (a fixed address)"`
}

// provider is one row of the table: a name-server suffix (with its leading dot), the
// provider's name and a help page that was opened and checked on the date noted.
type provider struct {
	suffix string
	name   string
	url    string
}

// providers ships with Cloudflare only. Another provider is added only with a help URL
// that was checked, and a test.
var providers = []provider{
	// checked 2026-12-11
	{".ns.cloudflare.com", "Cloudflare", "https://developers.cloudflare.com/dns/manage-dns-records/how-to/create-dns-records/"},
}

// providerFor matches name-server host names against the table. The match is on whole
// labels at the end of the host (case-insensitive, a trailing dot ignored), so
// "ns.cloudflare.com.evil.example" does not match.
func providerFor(hosts []string) *ProviderResult {
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))
		for _, p := range providers {
			if strings.HasSuffix(h, p.suffix) && len(h) > len(p.suffix) {
				return &ProviderResult{Name: p.name, HelpURL: p.url}
			}
		}
	}
	return nil
}

// maxNSQueries bounds the walk up from the name to find its name servers.
const maxNSQueries = 4

// wantsProvider says which findings that tell the person to add or change a record at their
// DNS provider: the only ones that get a help link.
func wantsProvider(code string) bool {
	switch code {
	case "dns_none", "dns_elsewhere", "dns_aaaa_elsewhere":
		return true
	}
	return false
}

// provider asks for the NS records of the name, then of its parents (never the bare TLD),
// at most maxNSQueries, and stops at the first answer. Any error leaves the provider
// unknown: the result is otherwise unchanged.
func (c *Checker) provider(ctx context.Context, name string) *ProviderResult {
	if c.Resolver == nil {
		return nil
	}
	for i, zone := range caaParents(name) {
		if i >= maxNSQueries {
			break
		}
		hosts, err := c.Resolver.LookupNS(ctx, zone)
		if err != nil {
			return nil
		}
		if len(hosts) > 0 {
			return providerFor(hosts)
		}
	}
	return nil
}
