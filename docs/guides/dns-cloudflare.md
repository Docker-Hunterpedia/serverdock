# DNS with Cloudflare

A DNS record is the entry that says which address a name goes to. ServerDock can make those records for your domains in a Cloudflare zone, switch Cloudflare's proxy on for them, and get wildcard certificates. All of it is optional: without a zone you make the records yourself, at any provider. You find it under **Settings › DNS**.

**You need:** to be an administrator, signed in to the dashboard (API tokens are refused), and a domain that is already a zone in your Cloudflare account.

**It takes** about 10 minutes.

> The tests run against a fake Cloudflare. With a real account, v0.2.0 on a real server did these: adding a zone's token, creating a proxied A record from **Add domain**, and getting the Let's Encrypt certificate by DNS check. **Not tested with a real account:** tunnels, wildcards, and changing or deleting records, other than the deletion when a domain is removed.

## Connect your zone, step by step

### 1. Open the DNS settings

In the menu, under **Settings**, press **DNS**. If the menu does not list it, press **All settings** and then **DNS**.

![The dashboard with the menu. Highlighted: DNS under Settings.](images/dns-cloudflare-1-open.webp)

### 2. Enter the server's public address

The records ServerDock makes point at this address. Under **This server's address**, press **Change address**. Your hosting provider's control panel shows the address.

![The card This server's address with nothing entered. The button Change address is highlighted.](images/dns-cloudflare-2-address.webp)

### 3. Save the address

Type the **Public IPv4 address** (1), and the IPv6 address if the server has one. Press **Save address** (2). Saving changes no record.

For an enrolled server, enter the address on that server's own page instead (**Servers**, then the server).

![The window Address of this server. Highlighted: 1, Public IPv4 address; 2, Save address.](images/dns-cloudflare-3-address-form.webp)

### 4. Press Add zone

Under **Zones**, press **Add zone**.

![The card Zones with no zone yet. The button Add zone is highlighted.](images/dns-cloudflare-4-add.webp)

### 5. Make a token at Cloudflare and add it

A token is a password that lets ServerDock change one thing in your Cloudflare account. Open [Cloudflare's token page](https://dash.cloudflare.com/profile/api-tokens) (the window links to it) and make an API token with these permissions:

| Permission | What ServerDock uses it for |
|---|---|
| Zone · DNS · Edit | records, and certificates by DNS check |
| Zone · Zone · Read | finding the zone's and the account's id |
| Zone · Zone Settings · Read | the SSL mode warning. Without it the page says "SSL mode not checked" |

Limit it to **one zone**, to your server's address and to an end date ([how to restrict tokens](https://developers.cloudflare.com/fundamentals/api/how-to/restrict-tokens/)).

> **Do not use the Global API Key:** it can do everything in your account. ServerDock refuses a token that can see more than one zone. It cannot check what other rights the token has, and it cannot read back whether the address limit is set. It warns when there is no end date.

Back in the dashboard, type the **Zone** (1), such as `example.com`, paste the **API token** (2) and press **Add zone** (3). ServerDock checks the token by making a test record and deleting it, stores it encrypted and never shows it again.

![The window Add a zone with the permissions listed. Highlighted: 1, Zone; 2, API token; 3, Add zone.](images/dns-cloudflare-5-token.webp)

### 6. Check that it works

The zone is listed with the state **Working**. You also see when the token ends, the zone's SSL mode and how many records ServerDock made.

![The table of zones with example.com. Highlighted: the state Working.](images/dns-cloudflare-6-zone.webp)

## Give an app a name, with its record, step by step

### 1. Open the app's domains

Open your app, press the **Domains** tab (1), then **Add domain** (2).

![The Domains tab of the app web. Highlighted: 1, Domains; 2, Add domain.](images/dns-cloudflare-7-domains.webp)

### 2. Type the name and tick the record

Type the **Domain name** (1). The box **Create the DNS record for me** (2) appears when the name is inside a stored zone and an address is entered. Tick it, then press **Add domain** (3).

![The Add domain page. Highlighted: 1, Domain name; 2, Create the DNS record for me; 3, Add domain.](images/dns-cloudflare-8-form.webp)

The same box is on the install page of a [template](templates.md) with a domain in a stored zone, and it is ticked there already.

### 3. Confirm

The window says what will happen, the record included. Press **Add** with the name.

![The window that asks to add new.example.com. Its button Add new.example.com is highlighted.](images/dns-cloudflare-9-confirm.webp)

### 4. See the record

On the domain's page, the card **DNS** lists the record. **In Cloudflare** means it is there.

![The DNS card of the domain. Highlighted: the A record of new.example.com, In Cloudflare.](images/dns-cloudflare-10-record.webp)

**Settings › Panel address** has the same box for the panel's own name. That record is never behind Cloudflare's proxy.

## Make or fix a record later

1. Open the app, then **Domains**, then press the domain.
2. In the card **DNS**, press **Create record**. If ServerDock's own record is wrong or missing, the button is **Fix it**.
3. Read the window and confirm.

![The DNS card of a domain with no record. The button Create record is highlighted.](images/dns-cloudflare-fix.webp)

## Turn on Cloudflare's proxy (the orange cloud)

1. Open the domain's page and find the card **Cloudflare proxy**.
2. Press **Turn on Cloudflare's proxy** (with a stored zone). Without one the button is **Mark as proxied**, which is accepted only when DNS already answers with Cloudflare's addresses.
3. Read the window and confirm. Both need a signed-in session.

![The card Cloudflare proxy. The button Turn on Cloudflare's proxy is highlighted.](images/dns-cloudflare-proxy.webp)

- The zone's SSL mode must not be Flexible or Off: visitors would get a redirect loop. Use Full (strict).
- Cloudflare's free certificate covers one level below the zone. For a deeper name ServerDock asks you to confirm that you have a certificate for it.
- With a stored zone, a proxied name on this server gets its certificate by DNS check. On an enrolled server this is a tick box in the window, because it is a matter of trust (see [Wildcards](#wildcards)).

What your app then sees as the visitor's address is in [Visitor addresses](first-deploy.md#visitor-addresses-and-ipv6).

## Wildcards

Add `*.example.com` as a domain. It serves one level: `a.example.com`, not `a.b.example.com` and not `example.com`, which you add on its own. A name that has its own domain in ServerDock goes to that domain. A name that has its own DNS record goes where the record says. The page says so as soon as you type the name.

![The Add domain page with *.example.com typed. Highlighted: what a wildcard serves.](images/dns-cloudflare-wildcard.webp)

A wildcard certificate can only come from a DNS check (Let's Encrypt's DNS-01), so automatic HTTPS needs a stored zone. You can upload a certificate instead, but only for an app on this server. Adding a wildcard needs a signed-in session; API tokens cannot.

ServerDock needs outgoing port 53 for the check, to see that the record is there.

**On an enrolled server** the token stays on the main server and the key stays on the enrolled one. The agent asks the main server to make each check record, so the main server must be reachable when a certificate is renewed. The agent has to be recent enough, or the domain is refused. Know what you give away:

- a server with a DNS check for `example.com` can get certificates for `example.com`, `*.example.com` and every name below it. ServerDock asks you to confirm when that includes names of apps on other servers, and refuses when it includes the panel's name;
- after you remove the name or revoke the server, it keeps its certificates and keys, and for up to 30 days it can get new ones for names it proved. If you no longer trust it, revoke the certificates at Let's Encrypt, or add a CAA record.

A certificate by DNS check also fails when `_acme-challenge` of the name is a CNAME record: remove it at Cloudflare.

## Private names

A name such as `wiki.corp.internal` gets no DNS record at Cloudflare and no certificate from Let's Encrypt. It is served with [the internal CA](internal-ca.md).

## What ServerDock never touches

ServerDock changes and deletes only records that it made. It marks each with a comment, and reads the record again before it changes it. It leaves these alone:

- a record that you or another program made. Delete it in Cloudflare first if ServerDock should make one for that name;
- a record of ServerDock's that somebody has changed since;
- your zone settings, the SSL mode included.

**When you change a server's address,** ServerDock lists the records that still hold the old one, and changes them only when you press the button below the list.

**When you revoke a server,** ServerDock lists the records that point at it and offers to delete them.

## Remove a domain and its record

1. On the domain's page, press **Remove** with the name, at the bottom.
2. The window lists the records ServerDock deletes. Tick **Keep ServerDock's DNS records at Cloudflare** to leave them.
3. Press the **Remove** button with the name.

![The window that removes a domain. Highlighted: Keep ServerDock's DNS records at Cloudflare.](images/dns-cloudflare-remove.webp)

A record that could not be deleted waits in **Settings › DNS** under **Waiting to be deleted**. It is tried once a day, and you can press **Delete now**.

![The card Waiting to be deleted with one record. The button Delete now is highlighted.](images/dns-cloudflare-pending.webp)

**Removing a zone** (**Remove** in the zones table) does not delete records: you choose to forget them, and they stay at Cloudflare.

## After a restore from backup

ServerDock changes nothing at Cloudflare until you press **This machine replaces the old one** in **Settings › DNS**. Confirm only when the old machine no longer runs ServerDock. Until then certificates by DNS check are not renewed and tunnels are not started or stopped.

![The notice Restored from a backup. The button This machine replaces the old one is highlighted.](images/dns-cloudflare-restored.webp)

## If something goes wrong

| What you see | What to do |
|---|---|
| A zone says **Token refused**, and **Needs attention** says so: the token was removed, expired or cut | Records at Cloudflare stay as they are and sites keep running. Nothing new can be made, and certificates by DNS check are not renewed. Press **Replace token**; paused names of the zone are resumed. |
| A record says **Not confirmed by Cloudflare yet** | Cloudflare did not answer. The change may have been made all the same, and ServerDock does not claim it was not. The next **Fix it** searches for ServerDock's own record before it makes another. |
| A TXT record called `_serverdock-check-…` in your zone | A token check got no answer. Delete it. |
| **Create the DNS record for me** is not there | The name is outside every stored zone, or no address is entered for the app's server |
| A redirect loop in the browser | Set the zone's SSL mode to Full (strict) in Cloudflare |

![The zones table with the state Token refused. The button Replace token is highlighted.](images/dns-cloudflare-token-replace.webp)
