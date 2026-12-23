package domaincheck

import (
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// The DNS half for another server and what Cloudflare says about a name (plan 0041, section B).

// Remote is the server of an app that is not on this one, with the address entered for it.
type Remote struct {
	Server     string // cleaned by the caller
	IPv4, IPv6 string // "": not entered
}

func (r *Remote) addrs() []string {
	var out []string
	for _, a := range []string{r.IPv4, r.IPv6} {
		if a != "" {
			out = append(out, a)
		}
	}
	return out
}

// CloudflareFacts is what the control plane knows about a name at Cloudflare.
type CloudflareFacts struct {
	Proxied         bool   // the domain is marked proxied
	SSLMode         string // the zone's mode as last read; "": not known
	DeepName        bool   // more than one level below its zone
	ChangedOutside  bool   // one of ServerDock's records was changed by somebody
	OriginVisibleBy string // a DNS-only domain of the same server
}

// ownCopy is the text of the codes this plan adds, and of the ones that read differently for
// another server. <check> is the SSL mode and <zone> the other domain.
var ownCopy = map[string]domains.Message{
	"cf_ssl_flexible": {Heading: "▲ Redirect loop at Cloudflare", Happened: "The SSL/TLS mode of this zone is <check>, and <name> is behind Cloudflare's proxy.",
		ToDo: "In Cloudflare, set SSL/TLS to Full (strict). ServerDock redirects HTTP to HTTPS, so this mode makes the site unreachable."},
	"cf_ssl_not_strict": {Heading: "◇ Cloudflare does not check the certificate", Happened: "The SSL/TLS mode of this zone is Full.",
		ToDo: "Full (strict) is safer. Set it once the certificate here is ready."},
	"cf_deep_name": {Heading: "◇ Not covered by Cloudflare's free certificate", Happened: "<name> is more than one level below its zone.",
		ToDo: "Order a certificate for it in Cloudflare, or turn the proxy off for this name."},
	"cf_origin_visible": {Heading: "◇ The server's address is public anyway", Happened: "<zone> points to the same server without Cloudflare's proxy, so anyone can find the address behind <name>.",
		ToDo: "If the address should stay hidden, proxy every name of this server."},
	"dns_changed_outside": {Heading: "▲ Record changed in Cloudflare", Happened: "Somebody changed ServerDock's record of <name> in Cloudflare, so ServerDock leaves it alone.",
		ToDo: "Change it back in Cloudflare, or delete it there and use Fix it."},
}

var remoteCopy = map[string]domains.Message{
	"dns_ok": {Heading: "● DNS points to the server", Happened: "<name> points to <addr>, the address entered for <server>.",
		ToDo: "Nothing. Whether the address reaches the server is not checked from here."},
	"dns_elsewhere": {Heading: "▲ Points to another address", Happened: "<name> points to <addr>, which is not the address entered for <server>.",
		ToDo: "Change the record to <ipv4>, or correct the server's address in Settings > DNS."},
	"dns_aaaa_elsewhere": {Heading: "▲ IPv6 address is wrong", Happened: "The A record is right, but the AAAA record points to <addr6>, not to the address entered for <server>.",
		ToDo: "Fix the AAAA record, or delete it."},
}

// copyFor is domains.CopyFor with the texts above first.
func copyFor(code string, a domains.Args, remote bool) (domains.Message, bool) {
	m, ok := ownCopy[code]
	if !ok && remote {
		m, ok = remoteCopy[code]
	}
	if !ok {
		return domains.CopyFor(code, a)
	}
	var pairs []string
	for k, v := range a {
		pairs = append(pairs, "<"+k+">", v)
	}
	fill := strings.NewReplacer(pairs...).Replace
	return domains.Message{Code: code, Heading: m.Heading, Happened: fill(m.Happened), ToDo: fill(m.ToDo)}, true
}
