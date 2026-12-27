# DNS with Cloudflare

ServerDock can make the DNS records of your domains in a Cloudflare zone, switch Cloudflare's proxy on for them, and get wildcard certificates. All of it is optional. Without a zone you make the records yourself, at any provider.

The tests run against a fake Cloudflare. With a real account, v0.2.0 on a real server did these: adding a zone's token, creating a proxied A record from **Add domain**, and getting the Let's Encrypt certificate by DNS check. **Not tested with a real account:** tunnels, wildcards, and changing or deleting records, other than the deletion when a domain is removed.

![The DNS settings with one working zone, example.com, and the server's IPv4 address.](images/dns-cloudflare-zones.webp)

## The token

Make an API token on [Cloudflare's token page](https://dash.cloudflare.com/profile/api-tokens) with these permissions:

| Permission | What ServerDock uses it for |
|---|---|
| Zone · DNS · Edit | records, and certificates by DNS check |
| Zone · Zone · Read | finding the zone's and the account's id |
| Zone · Zone Settings · Read | the SSL mode warning. Without it the page says "SSL mode not checked" |

![The Add a zone dialog, listing the token permissions and asking for the zone and the API token.](images/dns-cloudflare-add-zone.webp)

Limit it to **one zone**, to your server's address and to an end date. Do not use the Global API Key: it can do everything in your account. ServerDock refuses a token that can see more than one zone. It cannot check what other rights the token has, and it cannot read back whether the address limit is set. It warns when there is no end date.

Add it in **Settings > DNS**, with **Add zone**. It needs a signed-in administrator; API tokens are refused. ServerDock checks the token by making a test record and deleting it, stores it encrypted and never shows it again.

## Creating and fixing records

First enter the public address of the server: **Settings > DNS** for this server, the server's own page for an enrolled one. When you change an address, ServerDock lists the records that still hold the old one, and changes them only when you ask.

- On **Add domain**, tick **Create the DNS record for me**.
- When you install a [template](templates.md) with a domain in a stored zone, the same box is there, ticked.
- On the domain's page, **Create record** or **Fix it** makes a missing record or corrects ServerDock's own one.
- **Settings > Panel address** has the same for the panel's name. That record is never behind Cloudflare's proxy.

## What ServerDock never touches

ServerDock changes and deletes only records that it made. It marks each with a comment, and reads the record again before it changes it. It leaves these alone:

- a record that you or another program made. Delete it in Cloudflare first if ServerDock should make one for that name;
- a record of ServerDock's that somebody has changed since;
- your zone settings, the SSL mode included.

Removing a domain deletes ServerDock's records, unless you tick **Keep ServerDock's DNS records at Cloudflare**. A record that could not be deleted waits in **Settings > DNS** under "Waiting to be deleted", is tried once a day, and can be tried with **Delete now**. Removing a zone does not delete records: you choose to forget them, and they stay at Cloudflare.

When you revoke a server, ServerDock lists the records that point at it and offers to delete them.

**After a restore from backup** ServerDock changes nothing at Cloudflare until you press **This machine replaces the old one** in Settings > DNS. Confirm only when the old machine no longer runs ServerDock. Until then certificates by DNS check are not renewed and tunnels are not started or stopped.

## Cloudflare's proxy (the orange cloud)

On the domain's page, **Cloudflare proxy** has **Turn on Cloudflare's proxy** (with a stored zone) or **Mark as proxied** (without one; accepted only when DNS already answers with Cloudflare's addresses). Both need a signed-in session.

- The zone's SSL mode must not be Flexible or Off: visitors would get a redirect loop. Use Full (strict).
- Cloudflare's free certificate covers one level below the zone. For a deeper name ServerDock asks you to confirm that you have a certificate for it.
- With a stored zone, a proxied name on this server gets its certificate by DNS check. On an enrolled server this is a tick box in the dialog, because it is a matter of trust (see below).

What your app then sees as the visitor's address is in [Visitor addresses](first-deploy.md#visitor-addresses-and-ipv6).

## Private names

A name such as `wiki.corp.internal` gets no DNS record at Cloudflare and no certificate from Let's Encrypt. It is served with [the internal CA](internal-ca.md).

## Wildcards

Add `*.example.com` as a domain. It serves one level: `a.example.com`, not `a.b.example.com` and not `example.com`, which you add on its own. A name that has its own domain in ServerDock goes to that domain. A name that has its own DNS record goes where the record says.

A wildcard certificate can only come from a DNS check (Let's Encrypt's DNS-01), so automatic HTTPS needs a stored zone. You can upload a certificate instead, but only for an app on this server. Adding a wildcard needs a signed-in session; API tokens cannot.

ServerDock needs outgoing port 53 for the check, to see that the record is there.

**On an enrolled server** the token stays on the main server and the key stays on the enrolled one. The agent asks the main server to make each check record, so the main server must be reachable when a certificate is renewed. The agent has to be recent enough, or the domain is refused. Know what you give away:

- a server with a DNS check for `example.com` can get certificates for `example.com`, `*.example.com` and every name below it. ServerDock asks you to confirm when that includes names of apps on other servers, and refuses when it includes the panel's name;
- after you remove the name or revoke the server, it keeps its certificates and keys, and for up to 30 days it can get new ones for names it proved. If you no longer trust it, revoke the certificates at Let's Encrypt, or add a CAA record.

A certificate by DNS check also fails when `_acme-challenge` of the name is a CNAME record: remove it at Cloudflare.

## When something goes wrong

**The token is removed, expired or cut.** The zone shows as refused and **Needs attention** says so. Records at Cloudflare stay as they are and sites keep running. Nothing new can be made, and certificates by DNS check are not renewed. Use **Replace token**; paused names of the zone are resumed.

**Cloudflare does not answer.** A change may have been made all the same. ServerDock does not claim it was not: a new record is shown as not confirmed, and the next look at the name (**Fix it**) searches for ServerDock's own record before it makes another. A token check that got no answer may leave a `_serverdock-check-…` TXT record: delete it.
