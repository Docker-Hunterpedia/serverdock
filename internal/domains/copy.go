package domains

import (
	"regexp"
	"strings"
	"sync"
)

// The diagnostic copy of plan 0006 ("Diagnostics and the UI copy"). Every message has a
// heading (symbol and state word), what happened, and what to do. Values filled into
// <...> places are cleaned by the caller (agent.CleanText, cut); the text here is fixed.
// Nothing is built from a CA's or a resolver's words except through those values, and
// the UI renders every field as text.

// Message is one row of the copy table, filled in.
type Message struct {
	Code     string `json:"code"`
	Heading  string `json:"heading" doc:"the state symbol and word"`
	Happened string `json:"happened"`
	ToDo     string `json:"todo"`
}

// Args fills the <...> places of a row, keyed without the angle brackets: name, addr,
// addr6, ipv4, ipv6, zone, cas, time, limit, n, detail, portal, issuer, date, sans, reason,
// check, cause. A flag selects a variant of the row: "private" (reach_unknown for a
// non-public address), "trusted" (acme_rate_limited for a name that is not paused),
// "urgent" (byo_expiring within 14 days), "streak" (acme_paused after the first time).
type Args map[string]string

type row struct {
	heading, happened, todo string
}

var rows = sync.OnceValue(func() map[string]row {
	return map[string]row{
		"dns_ok": {"● DNS points here", "<name> points to <addr>, which is this server.",
			"Nothing. We can't test from inside whether your provider's firewall lets the internet reach ports 80 and 443."},
		"dns_reaches": {"● Reaches this server", "<addr> isn't on this server, but a test request to it arrived here.", "Nothing."},
		"dns_none": {"▲ No address records", "<name> has no A or AAAA record yet.",
			"At your DNS provider, add an A record for <name> pointing to <ipv4> (and an AAAA record pointing to <ipv6> if you use IPv6). New records can take from a few minutes to an hour to show up."},
		"dns_nxdomain": {"▲ Name doesn't exist", "DNS says <name> does not exist.",
			"Check the spelling. If it is right, add an A record for <name> pointing to <ipv4> at your DNS provider (and an AAAA record pointing to <ipv6> if you use IPv6). New records can take from a few minutes to an hour to show up. If it still does not show, check that the domain is registered and its name servers are set."},
		"dns_elsewhere": {"▲ Points to another server", "<name> points to <addr>, which is not this server, and a test request to it didn't arrive here (another server answered).",
			"Change the A record to <ipv4>. If a load balancer or CDN of yours is meant to sit in front of this server, that is fine, as long as it passes this name's requests on ports 80 and 443 through to this server."},
		"dns_aaaa_elsewhere": {"▲ IPv6 address is wrong", "The A record is right, but the AAAA record points to <addr6>, which doesn't reach this server. Let's Encrypt tries IPv6 first, so the certificate will fail.",
			"Fix the AAAA record to <ipv6>, or delete it."},
		"dns_cloudflare": {"◇ Behind Cloudflare's proxy", "Requests for <name> go to Cloudflare first (orange cloud).",
			"This works with automatic HTTPS or an Origin certificate. In Cloudflare, set SSL/TLS to Full (strict) once the certificate here is ready. If issuing fails, check that no Cloudflare WAF, bot or cache rule blocks /.well-known/acme-challenge/. Your app sees Cloudflare's addresses as visitor IPs."},
		"dns_private": {"▲ Points to a private address", "<name> points to <addr>, which is a private or special address on this server. Let's Encrypt can't reach it from the internet.",
			"Point the record at this server's public address: <ipv4> (and <ipv6> for IPv6), or delete the record if it is not meant for this server."},
		"dns_unknown": {"◌ Couldn't check DNS", "This server couldn't look up <name> (<cause>).",
			"Try again. If it keeps failing, check this server's DNS settings."},
		"reach_unknown": {"◌ Couldn't confirm", "<name> points to <addr>, and ServerDock couldn't confirm it reaches this server. <why>",
			"If you know <addr> reaches this server, continue."},
		"caa_blocks": {"▲ Your DNS blocks Let's Encrypt", "A CAA record on <zone> allows only <cas>.",
			"Add a CAA record 0 issue \"letsencrypt.org\", or upload a certificate instead."},
		"acme_connection": {"▲ Let's Encrypt couldn't connect", "Let's Encrypt couldn't reach <addr> on port 80 or 443.",
			"Open ports 80 and 443 to the internet in your provider's firewall (and on this server's firewall, if it has one). ServerDock keeps retrying automatically."},
		"acme_unauthorized": {"▲ Another server answered", "Let's Encrypt reached a server that isn't this one.",
			"Make sure every A and AAAA record for <name> points to this server. ServerDock keeps retrying automatically."},
		"acme_dns": {"▲ Let's Encrypt couldn't find the name", "Let's Encrypt's DNS lookup for <name> failed.",
			"Wait for new records to spread. ServerDock keeps retrying automatically."},
		"acme_rate_limited": {"⏸ Let's Encrypt rate limit", "Let's Encrypt won't issue a new certificate for <name> until <time> (<limit>).",
			"Nothing to do: ServerDock tries again then. Removing and re-adding the domain doesn't help."},
		"acme_paused": {"⏸ Paused", "Several attempts failed recently, so ServerDock paused to stay under Let's Encrypt's limits.",
			"Fix the problem shown with the last error, then press Try again now, or wait: ServerDock tries again at <time>."},
		"acme_paused_untried": {"⏸ Paused", "Paused before a check could run: several setting changes in a short time restarted it.",
			"It retries by itself at <time>."},
		"acme_identifier_paused": {"▲ Let's Encrypt paused this name", "After many failed attempts, Let's Encrypt stopped accepting requests for <name> from this server's account. ServerDock won't retry on its own.",
			"Fix the problem, then unpause the name at Let's Encrypt using the link from its message (shown as text): <portal>. Then press Try again now."},
		"acme_contact_default": {"▲ Contact email problem", "Let's Encrypt rejected the account contact default. This can happen on a first start with several domains and no contact email.",
			"Set a contact email in Settings > HTTPS. A restart alone may not clear it."},
		"acme_no_result": {"▲ No result yet", "Let's Encrypt hasn't finished after 15 minutes and ServerDock has no error to show.",
			"Check DNS below. ServerDock keeps retrying automatically."},
		"acme_rejected": {"▲ Let's Encrypt won't issue for this name", "<detail>",
			"Use a name you control under a public domain, or upload a certificate."},
		"acme_other": {"▲ Certificate request failed", "<detail>",
			"ServerDock keeps retrying automatically. If it keeps failing, see the docs link."},
		"dns_token": {"▲ Cloudflare refused the token", "The DNS record for the certificate of <name> could not be made: Cloudflare refused the zone's token.",
			"Check the token in Settings > DNS. It may be revoked, expired or missing a permission."},
		"dns_api_down": {"▲ Cloudflare did not answer", "The DNS record for the certificate of <name> could not be made: Cloudflare did not answer or did not accept the request.",
			"Nothing to do for now: ServerDock keeps retrying. If it keeps failing, check this server's connection to api.cloudflare.com."},
		"dns_hub_away": {"▲ The ServerDock server was not reachable", "This app's server could not ask the ServerDock server to make the DNS record for <name>.",
			"Check that the app's server is connected. It retries on its own."},
		"dns_hold": {"▲ DNS changes are on hold", "The panel was restored from a backup, so no DNS record was made for <name>.",
			"Confirm in Settings > DNS that this machine replaces the old one."},
		"dns_refused": {"▲ The DNS record was refused", "The ServerDock server would not make the DNS record for <name>: this server may not prove that name.",
			"See Needs attention. If nothing is listed there, remove the domain and add it again."},
		"dns_port53": {"▲ The name servers could not be reached", "The zone's name servers or Let's Encrypt could not be reached while checking <name>.",
			"Check outgoing ports 53 and 443."},
		"dns_not_seen": {"▲ The DNS record was not seen", "The record for <name> was created, but the name servers did not show it in time.",
			"Nothing to do for now: ServerDock keeps retrying."},
		"dns_failed": {"▲ DNS check failed", "The DNS check failed; see the server log.",
			"ServerDock keeps retrying. Check the zone's token in Settings > DNS."},
		"dns_cname": {"▲ The check's name is a CNAME", "_acme-challenge of <name> is a CNAME record that points elsewhere. ServerDock does not follow it, so no certificate can be requested by DNS check.",
			"Remove that CNAME record at Cloudflare."},
		"dns_limit": {"▲ Too many DNS checks", "ServerDock did not make the record for the DNS check of <name>: too many records of this server's checks are still open, or it asked too often.",
			"ServerDock keeps retrying. Left-over records are removed once they are 15 minutes old."},
		"waits_for_ports": {"… Waits for ports 80 and 443", "<name> is saved. Another panel on this server holds ports 80 and 443, so ServerDock asks for no certificate and visitors of <name> do not reach it yet.",
			"Nothing. It starts when ServerDock takes over ports 80 and 443 at the end of the move."},
		"test_cert": {"◇ Test certificate", "This domain uses Let's Encrypt's staging service. Browsers will show a warning.",
			"When testing is done, switch to real certificates."},
		"not_public": {"◇ Not publicly trusted", "The certificate comes from <issuer>, which browsers don't trust by default.",
			"That's expected with a private certificate authority. For a public site, use Let's Encrypt."},
		"no_roots": {"◌ Can't check trust", "This server has no system CA certificates, so ServerDock can't confirm certificates are trusted.",
			"Install your system's CA certificates package (for example ca-certificates)."},
		"proxy_config_failed": {"▲ Proxy configuration not applied", "The proxy couldn't apply the latest configuration: <reason>. Apps keep serving with the previous configuration; new domains and changes wait.",
			"Fix the cause, then press Try again."},
		"byo_waiting": {"… Waiting for your certificate", "This domain uses an uploaded certificate, and none is uploaded yet. Visitors see a certificate warning, or Cloudflare error 526.",
			"Upload the certificate and key, or switch to automatic HTTPS. A private name is signed with the internal CA instead."},
		"byo_expiring": {"◇ Expires in <n> days", "The uploaded certificate expires on <date>. ServerDock can't renew uploaded certificates.",
			"Create a new certificate (for Origin certificates, in Cloudflare > SSL/TLS > Origin Server) and replace this one."},
		"byo_expired": {"✕ Certificate expired", "The uploaded certificate expired on <date>. Browsers, and Cloudflare in Full (strict), reject it.",
			"Replace it now, or switch to automatic HTTPS."},
		"byo_origin_not_proxied": {"▲ Browsers will reject this certificate", "This is a Cloudflare Origin certificate, which only Cloudflare trusts, but <name> doesn't go through Cloudflare's proxy.",
			"In Cloudflare DNS, turn the proxy on (orange cloud) for <name>, or switch to automatic HTTPS."},
		"served_mismatch": {"▲ Wrong certificate served", "This server sends a certificate for <sans> when asked for <name>.",
			"Upload a certificate that covers <name>, or switch to automatic HTTPS."},
		"cert_key_lost": {"▲ Certificate key lost", "The private key was deleted with the lost master key. Visitors see a certificate warning, or Cloudflare error 526.",
			"Upload the certificate and key again, or switch to automatic HTTPS."},
		"cert_put_refused": {"▲ Certificate couldn't be loaded", "ServerDock couldn't load the stored certificate at start (<check>).",
			"Upload the certificate again, or switch to automatic HTTPS."},
	}
})

const (
	reachPrivate = "It's a private or special address, or one on a network this server is directly connected to, and it isn't this server's; ServerDock doesn't test those."
	reachPublic  = "Some routers don't let a server reach its own public address."
)

var placeholderRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`<[a-z0-9]+>`) })

// CopyCodes lists every code the table has (for tests and the docs).
func CopyCodes() []string {
	out := make([]string, 0, len(rows()))
	for c := range rows() {
		out = append(out, c)
	}
	return out
}

// CopyFor fills the row of code. The second result is false for a code with no row.
// A <...> place with no value becomes "(unknown)" rather than appearing as text.
func CopyFor(code string, a Args) (Message, bool) {
	r, ok := rows()[code]
	if !ok {
		return Message{}, false
	}
	heading, happened, todo := r.heading, r.happened, r.todo
	switch code {
	case "reach_unknown":
		why := reachPublic
		switch {
		case a["private"] != "":
			why = reachPrivate
		case a["notsent"] != "":
			why = "ServerDock didn't send a test request this time (" + a["notsent"] + ")."
		}
		happened = strings.ReplaceAll(happened, "<why>", why)
	case "acme_rate_limited":
		if a["trusted"] != "" {
			heading = "▲ Let's Encrypt rate limit"
		} else {
			heading = "⏸ Let's Encrypt rate limit (paused name)"
		}
	case "acme_paused":
		if a["streak"] != "" {
			happened += " It has paused this name <n> times in a row, so it waits longer each time."
		}
		if a["available"] != "" {
			todo = "Fix the problem shown with the last error, then press Try again now (available from <available> when the recent-attempts window is still full), or wait: ServerDock tries again at <time>."
		}
	case "byo_expiring":
		if a["urgent"] != "" {
			heading = "▲ Expires in <n> days"
		}
		switch a["site"] {
		case "own":
			happened = "The certificate expires on <date>. ServerDock can't renew it."
			todo = "Make a new signing request on the domain's page, and install what your authority signs."
		case "internal":
			happened = "The certificate of the internal CA expires on <date>. ServerDock signs a new one by itself when it can reach the server."
			todo = "Check that the server is connected, or sign one now on the domain's Certificate page."
		}
	case "byo_expired":
		switch a["site"] {
		case "own":
			happened = "The certificate expired on <date>. Browsers reject it."
			todo = "Make a new signing request on the domain's page, or switch to automatic HTTPS."
		case "internal":
			happened = "The certificate of the internal CA expired on <date>. Devices reject it."
			todo = "Check that the server is connected, then sign a new one on the domain's Certificate page."
		}
	}
	// One pass over the template: a place with a value gets it, one without becomes
	// "(unknown)". A value is never read again, so angle brackets inside it (a CA's HTML
	// error page, say) stay as they are.
	fill := func(s string) string {
		return placeholderRe().ReplaceAllStringFunc(s, func(m string) string {
			if v, ok := a[m[1:len(m)-1]]; ok {
				return v
			}
			return "(unknown)"
		})
	}
	return Message{Code: code, Heading: fill(heading), Happened: fill(happened), ToDo: fill(todo)}, true
}
