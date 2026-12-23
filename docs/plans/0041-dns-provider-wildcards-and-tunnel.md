# Plan 0041 — Cloudflare DNS, wildcard domains (DNS-01) and Cloudflare Tunnel

**Status:** APPROVED (reviewer, security, systems, footprint; diff reviews still to come). Revision 3 with the edits of the second reviews; the table at the end maps each must-fix finding to its section. **Author:** AI · **Date:** 2026-12-23

**Builds on:** [plan 0006](0006-m4a-domains-https.md) (domains, certificates), [ADR 0004](../decisions/0004-embedded-caddy.md) with its addenda, [plan 0031](0031-m10b-remote-operations.md) (enrolled servers), [plan 0038](0038-operator-tools.md) (its branch is this one's base). **Shares with:** [plan 0039](0039-environments-and-members.md) (members), [plan 0040](0040-request-logs-and-app-protection.md) (uses `Visitor()`). **Migration:** `0025_dns_and_tunnel.sql`. 0023, 0024 and 0026 belong to the other plans; all four land on the shared branch first, in order.

## Goal

Three open Phase 2 lines, each built completely:

| Track | Roadmap line |
|---|---|
| 41-A, 41-B | "DNS provider integration, Cloudflare first" |
| 41-C, 41-D | "Wildcard domains (DNS-01), Cloudflare awareness" |
| 41-E | "Cloudflare Tunnel for servers with no public IP" |
| 41-F | the screens of all three |

Tracks and steps carry the prefix `41-`, because plan 0040 uses the same letters. A bare letter in brackets, like (C), means the section of this file.

## Out of scope, with the reason

- **A general DNS record editor**, and changing a record ServerDock did not make: the roadmap line forbids both.
- **Other DNS providers.** The code has one interface with five methods, so a second provider is a new file. Until then a wildcard works at any provider with an uploaded certificate (C).
- **The panel through a tunnel, or behind Cloudflare's proxy.** The sign-in limits, the panel allowlist and the loopback rule (plan 0015 D9) judge the direct peer. Question 3.
- **Tunnels for SSH, TCP or private networks.** Raw ports are another roadmap line.
- **Rate limits, IP rules, bans, request logs, the analytics token, and the setting for a proxy other than Cloudflare in front:** plan 0040. This plan gives it the visitor's address, also behind such a proxy (D).
- **Changing Cloudflare's SSL mode or other zone settings.** That needs a wider token and affects names ServerDock knows nothing about. ServerDock reads the mode, warns and links to the setting.
- **The hub running the certificate order for an enrolled server** from that server's signing request. It would remove the trust question in C, at the price of a second ACME client. Noted by the security review as the stronger option; not needed for these lines.

## What was checked, and what was not

- **In the code and the pinned libraries' source** (Caddy 2.11.9, certmagic 0.25.6): everything said about them below, with file and line where it matters.
- **Outside facts** come from Cloudflare's and Let's Encrypt's documentation, read on 2026-12-23. The main pages were read in full or searched as local copies; where only a search extract was available, [Outside facts](#outside-facts) marks the row "extract". It also lists what only the pinned image or a real zone can show.
- **The SQL below was not run by the author**, who had no shell. The main session runs it before the build, and step 41-S again with data; until then it is a draft.

## Data model (`0025_dns_and_tunnel.sql`)

Additive: no table is rebuilt, and no other plan's migration touches these tables or `domains`.

```sql
-- 0025: Cloudflare DNS, wildcard domains and tunnels (docs/plans/0041). Never edited once merged.

-- One Cloudflare zone and its token. token: secretbox AppColumns, AAD "dns_zones/<id>/token".
-- NULL after `admin reset --forget-app-secrets`, and for a moment inside the insert's own
-- transaction (the AAD needs the id).
CREATE TABLE dns_zones (
	id                INTEGER PRIMARY KEY AUTOINCREMENT,
	provider          TEXT NOT NULL DEFAULT 'cloudflare',
	name              TEXT NOT NULL UNIQUE,          -- ASCII, lowercase
	cf_zone_id        TEXT NOT NULL,                 -- Cloudflare's id
	cf_account_id     TEXT NOT NULL,
	token             BLOB,
	token_hint        TEXT NOT NULL DEFAULT '',      -- last 4 characters
	token_expires_at  TEXT,                          -- NULL: not known, or no end date
	can_read_settings INTEGER NOT NULL DEFAULT 0 CHECK (can_read_settings IN (0, 1)),
	state             TEXT NOT NULL CHECK (state IN ('ok', 'refused', 'unreachable')),
	state_detail      TEXT NOT NULL DEFAULT '',      -- ServerDock's own words, never Cloudflare's text
	ssl_mode          TEXT,
	checked_at        TEXT,
	created_at        TEXT NOT NULL,
	updated_at        TEXT NOT NULL,
	CHECK (token IS NOT NULL OR state = 'refused')
) STRICT;

-- Every record ServerDock made or is about to make. The row is written BEFORE the call.
CREATE TABLE dns_records (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	zone_id      INTEGER NOT NULL REFERENCES dns_zones(id) ON DELETE RESTRICT,
	domain_id    INTEGER REFERENCES domains(id) ON DELETE SET NULL,
	kind         TEXT NOT NULL CHECK (kind IN ('address', 'tunnel', 'challenge')),
	server_name  TEXT COLLATE NOCASE,                -- NULL: this server. No foreign key: a record outlives its server
	cf_record_id TEXT,                               -- NULL until Cloudflare returned it
	type         TEXT NOT NULL CHECK (type IN ('A', 'AAAA', 'CNAME', 'TXT')),
	name         TEXT NOT NULL,
	content      TEXT NOT NULL,
	proxied      INTEGER NOT NULL DEFAULT 0 CHECK (proxied IN (0, 1)),
	state        TEXT NOT NULL CHECK (state IN ('creating', 'ok', 'missing', 'changed_outside', 'delete_pending')),
	detail       TEXT NOT NULL DEFAULT '',
	created_at   TEXT NOT NULL,
	updated_at   TEXT NOT NULL,
	CHECK ((kind = 'challenge') = (type = 'TXT')),
	CHECK ((kind = 'tunnel') = (type = 'CNAME')),
	CHECK (state <> 'ok' OR cf_record_id IS NOT NULL)
) STRICT;
CREATE UNIQUE INDEX dns_records_one ON dns_records(zone_id, name, type) WHERE kind <> 'challenge';
CREATE UNIQUE INDEX dns_records_challenge ON dns_records(zone_id, name, content) WHERE kind = 'challenge';
CREATE INDEX dns_records_domain ON dns_records(domain_id) WHERE domain_id IS NOT NULL;

-- The public address of a server, entered by an admin. server_name NULL: this server.
CREATE TABLE server_addresses (
	server_name TEXT COLLATE NOCASE REFERENCES servers(name) ON DELETE CASCADE,
	ipv4        TEXT,
	ipv6        TEXT,
	updated_at  TEXT NOT NULL,
	CHECK (ipv4 IS NOT NULL OR ipv6 IS NOT NULL)
) STRICT;
CREATE UNIQUE INDEX server_addresses_server ON server_addresses(ifnull(server_name, '') COLLATE NOCASE);

-- One tunnel a server. secret: secretbox AppColumns, AAD "tunnels/<id>/secret". A row with state
-- 'lost' keeps the id, so the page can say which tunnel to delete at Cloudflare.
CREATE TABLE tunnels (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	server_name   TEXT COLLATE NOCASE REFERENCES servers(name) ON DELETE RESTRICT,
	cf_account_id TEXT NOT NULL,
	cf_tunnel_id  TEXT NOT NULL UNIQUE,
	name          TEXT NOT NULL,
	secret        BLOB,
	state         TEXT NOT NULL CHECK (state IN ('on', 'removing', 'lost')),
	created_at    TEXT NOT NULL,
	updated_at    TEXT NOT NULL,
	CHECK (secret IS NOT NULL OR state = 'lost')
) STRICT;
CREATE UNIQUE INDEX tunnels_server ON tunnels(ifnull(server_name, '') COLLATE NOCASE) WHERE state <> 'lost';

ALTER TABLE domains ADD COLUMN zone_id   INTEGER REFERENCES dns_zones(id) ON DELETE RESTRICT;
ALTER TABLE domains ADD COLUMN challenge TEXT NOT NULL DEFAULT 'http'
	CHECK (challenge IN ('http', 'dns') AND (challenge = 'http' OR (zone_id IS NOT NULL AND kind = 'app')));
ALTER TABLE domains ADD COLUMN via       TEXT NOT NULL DEFAULT 'direct'
	CHECK (via IN ('direct', 'tunnel', 'moving') AND (via = 'direct' OR kind = 'app'));
ALTER TABLE domains ADD COLUMN via_to    TEXT
	CHECK (via_to IN ('direct', 'tunnel') AND (via = 'moving') = (via_to IS NOT NULL));
ALTER TABLE domains ADD COLUMN proxied   INTEGER NOT NULL DEFAULT 0
	CHECK (proxied IN (0, 1) AND (proxied = 0 OR kind = 'app'));
CREATE INDEX domains_zone ON domains(zone_id) WHERE zone_id IS NOT NULL;

-- A wildcard needs a way to be served. The test is cert_source, not certificate_id: `admin reset
-- --forget-app-secrets` clears certificate_id and keeps the domain.
CREATE TRIGGER domains_wildcard_ins BEFORE INSERT ON domains
WHEN substr(NEW.name, 1, 2) = '*.' AND (NEW.kind <> 'app' OR (NEW.challenge <> 'dns' AND NEW.via <> 'tunnel' AND NEW.cert_source <> 'upload'))
BEGIN SELECT RAISE(ABORT, 'a wildcard needs a DNS check, a tunnel or an uploaded certificate'); END;
CREATE TRIGGER domains_wildcard_upd BEFORE UPDATE OF challenge, via, cert_source ON domains
WHEN substr(NEW.name, 1, 2) = '*.' AND NEW.challenge <> 'dns' AND NEW.via <> 'tunnel' AND NEW.cert_source <> 'upload'
BEGIN SELECT RAISE(ABORT, 'a wildcard needs a DNS check, a tunnel or an uploaded certificate'); END;

-- Whatever deletes a domain (its own action, a service or project delete by cascade), its records
-- are queued for deletion. "Keep the records" deletes the rows first, in the same transaction.
CREATE TRIGGER domains_delete_queues_records BEFORE DELETE ON domains
BEGIN
	DELETE FROM dns_records WHERE domain_id = OLD.id AND state IN ('missing', 'changed_outside');
	UPDATE dns_records SET state = 'delete_pending' WHERE domain_id = OLD.id;
END;
```

- **The restore hold** is one `meta` row, `cloudflare_hold`; no table (A).
- **`via_to`** says where a `moving` name is going; the review asked for the state, and without the direction it could not be finished after a restart.
- **The reset** (`internal/auth/adminreset.go:256-333`) clears each table with its own statement, and joining `secretbox.AppColumns()` alone would make it refuse the new master key **after** the admin was deleted. It gets two statements: `dns_zones` → `token = NULL`, state `refused`; `tunnels` → `secret = NULL`, state `lost`. Step 41-S writes them together with the `AppColumns()` entries, so the reset never breaks between two steps. Its report counts both and names the tunnels. Joining `AppColumns()` still covers re-key and the start check.

## Permissions

One table for every new or changed action, pinned by `rest_test.go`. "People" means a signed-in user session. **No new write is offered to MCP clients, webhooks or change requests, and no action here goes into plan 0039's member list**: members see a domain's record state inside `domains.list`, which they already have.

| Action | Policy | Admin API token | Member |
|---|---|---|---|
| `dns.zones_list`, `tunnel.status` | read, admin | yes | no |
| `dns.zone_set`, `dns.zone_remove` | Sensitive, session only | no | no |
| `dns.address_set` | Sensitive, session only: it can move every site to another address | no | no |
| `dns.confirm_machine` (ends the restore hold) | Sensitive, session only | no | no |
| `domains.add` | as today | yes, also with `dns.create`: the record can only hold the address a person entered | no |
| … with `proxied`, `via: tunnel`, a wildcard, or DNS-01 on an enrolled server | fresh 2FA inside the action, as `uploadGate` does (`domainactions.go:207`) | **no** | no |
| `domains.move` | as today; new: refused when the name is proxied or goes through the tunnel and the target app has an address allowlist (D, rule 2) | as today | no |
| `domains.remove`, `services.delete` with `keep_dns` | as today | as today | as in 0039 |
| `domains.dns_fix` | mutate, admin | yes: it only writes the entered address or the own tunnel | no |
| `domains.dns_set` (proxied, DNS-01) | Sensitive, session only: marking a name as proxied makes ServerDock believe a header | no | no |
| `domains.set_via` (also Finish) | Sensitive, session only | no | no |
| `panel.dns_set` | Sensitive, session only | no | no |
| `tunnel.create`, `tunnel.remove` | Sensitive, session only | no | no |
| `servers.revoke` with `delete_dns` | as today, plus fresh 2FA inside the action, as other deletions ask | no, as today (session only) | no |
| `dns.sweep_records`, `tunnel.ensure` | system only; the first is destructive and joins the list in `docs/security.md` | no | no |

`dns.zone_set` and `tunnel.create` run inside the request and never as a job, because a job's arguments are stored. Both token fields carry `sd:"secret"`, and their characters are checked before a header is built.

## 41-A. The token and the Cloudflare client

- **The client is our own** (`internal/cloudflare`): standard library, on the `netpolicy` dialer, host fixed to `api.cloudflare.com`, no redirect followed, 10 s per call, 1 MiB per answer, strict decoding of the fields used. `libdns/cloudflare` would add a module and still lack comments, `proxied`, zone settings and tunnels. Plan 0040 F builds on the same transport.
- **Cloudflare's own error text is never passed on**: not in errors, alerts, `state_detail` or the page. Its numeric code is mapped to ServerDock's words; an unknown code is shown as the number.
- **One token per zone** ([features §14](../features.md)), made by the admin at Cloudflare with these permissions ([reference](https://developers.cloudflare.com/fundamentals/api/reference/permissions/)):

  | Permission | For |
  |---|---|
  | Zone · DNS · Edit | records and DNS-01 |
  | Zone · Zone · Read | finding the zone's and the account's id |
  | Zone · Zone Settings · Read | the SSL mode warning; without it the page says "SSL mode not checked" |

  The form shows this list and advises limiting the token to this one zone, to this server's address and to an end date ([restrict tokens](https://developers.cloudflare.com/fundamentals/api/how-to/restrict-tokens/)). It warns when there is no end date, and says that the address limit cannot be read back.
- **Verified before it is stored, by use.** `dns.zone_set` `{zone, token}`:
  1. `GET /zones?name=` must return exactly this zone, active;
  2. a token that sees **more than this one zone is refused**: "This token can see 7 zones. Make one for example.com only. ServerDock cannot check for further rights it may have.";
  3. a TXT record `_serverdock-check-<random>.<zone>` is created and deleted: this proves the edit right and the address limit together, which the verify endpoint does not;
  4. the SSL mode is read, which sets `can_read_settings`;
  5. the end date is read from the [verify endpoint](https://developers.cloudflare.com/api/resources/user/subresources/tokens/methods/verify/), and from the account's own one for an account-owned token. Not found: "end date unknown", not a failure.

  Only then is it sealed and stored. A failure stores nothing. If the test record could not be deleted, the answer names it. A successful `dns.zone_set` also **resumes the zone's paused DNS-01 names** in one load, except names Let's Encrypt itself paused.
- **Removing a zone** is refused while a domain uses it for DNS-01 or while ServerDock's records are in it, and lists them. For a zone that can no longer be reached (token revoked, zone moved away), `forget_records: true` drops the rows and the answer lists what stays at Cloudflare.
- **It is not plan 0040's analytics token**: another table, another form; neither falls back to the other.
- **Rate:** the client runs two calls at a time, at most 200 in five minutes, and obeys `Retry-After`. Cloudflare allows 1,200 in five minutes for one user, dashboard and all tokens together, and then answers 429 to every call for five minutes ([limits](https://developers.cloudflare.com/fundamentals/api/reference/limits/)).

| Event | What keeps working | What is shown |
|---|---|---|
| API down, timeout, 5xx, 429 | sites, certificates, routes; adding a domain without a record | "Cloudflare did not answer; the record was not created. Try again." The domain itself is added |
| Token revoked, expired or used from another address (401, 403) | the same; existing certificates until they expire | the zone turns `refused`; one alert `dns_token_failed`; Replace token |
| Token ends within 14 days | everything | an alert through the existing expiry check |
| A record deletion fails | the domain is gone here | the record stays `delete_pending`: "Still in Cloudflare; retried once a day", and Delete now |

No answer ever says "created" before Cloudflare returned the record's id.

### The restore hold

A state archive holds the whole database, the install id included, so a restored copy passes every ownership check of B and could change or delete the live install's records.

- `statebackup.Restore` writes `cloudflare_hold` into the **extracted copy before it is moved into place** (`restore.go:401-440`), not in the audit step after it: a crash in between must not leave a restored database without it. The audit row and the console output mention it.
- While it is set, ServerDock makes **no DNS write, no sweep, no DNS-01 answer and no tunnel start or stop**. Reads work; sites and existing certificates are not touched. A cloudflared container that already runs on this machine is left alone. DNS-01 names report `dns_hold`.
- Needs attention says: "This panel was restored from a backup. If the old machine still runs, both would change the same DNS records." **This machine replaces the old one** (`dns.confirm_machine`) asks for this server's address again and ends the hold. Its dialog first lists the `delete_pending` records, because the next sweep deletes them. A restore of an archive with no zone and no tunnel sets no hold; a hold that is set ends only by `dns.confirm_machine`, never by itself (removing the zones under the hold must not end it).
- **Not covered: a copy of `DATA` made by hand** (a VPS snapshot, `cp -a`). ServerDock cannot tell it from the original. The guide says so.

## 41-B. Records: create, fix, proxied, remove

- **Which records are ServerDock's.** A record is changed or deleted only when **all** of this holds, read again by id right before the call: its id is in `dns_records`; its comment starts with `serverdock:<first 8 of the install id>`; type and name match; its content is what ServerDock last wrote, compared as an address or as unquoted text. The full comment is `serverdock:1a2b3c4d managed, do not edit`, 41 characters. One gap stays: an edit in the moment between that read and the write.
- **What a read can find:**

  | At Cloudflare | Row here | Result |
  |---|---|---|
  | as written | `ok` | nothing to do |
  | other content, comment or type | any | `changed_outside`: "Somebody changed this record in Cloudflare", and ServerDock leaves it alone |
  | 404 on read | any | `missing`; Fix it creates it again. 404 on delete: done |
  | our comment, and type, name and content are what would be written now | none, or `creating` without an id | **adopted**: this is a crash after the call, or an older database |
  | the same | `delete_pending` without an id | its id is stored, then it is **deleted** like any own record |
  | the list was read, and no record has our comment, type, name and content | `delete_pending` without an id | the row is dropped. A failed or partial read keeps it |
  | anything else at that name | none | foreign |

  The two rows without an id cover a crash after Cloudflare made the record and before ServerDock stored its id, followed by the removal of the domain. Without them the record would stay for good and could be taken over.

- **Types.** A and AAAA for a direct domain, a CNAME for a tunnel domain (E), a TXT for a certificate check (C). The roadmap line names only A and AAAA; the CNAME is added on purpose, because a tunnel has no address.
- **A foreign A, AAAA or CNAME** stops the creation: "shop.example.com already points to 203.0.113.9. ServerDock did not make that record and won't change it. Delete it in Cloudflare, then press Create record." There is no "take over".
- **The address is entered, not guessed.** Behind NAT the interfaces show private addresses, and a remote server's session shows only its router. `dns.address_set` `{server?, ipv4, ipv6}` stores it once per server; the form is prefilled with this server's public interface addresses when it has some. Private and special addresses are refused. When it changes, the answer lists the own records that hold the old address and updates them only with `update_records: true`.
- **`domains.add` gets `dns: {create, proxied}`.** The domain is committed first and the record made after it, so a Cloudflare failure never undoes the domain. The answer carries both results. **Adding a name again while its record is `delete_pending`** takes that row back in the same transaction as the domain, so nothing deletes the record the site now needs.
- **`domains.dns_fix`** `{name}` is **Fix it** on `dns_none`, `dns_elsewhere` and `dns_aaaa_elsewhere`. It creates a missing record and corrects an own one. For a foreign record it changes nothing and says which record to change by hand. The check runs again afterwards and shows what DNS answers now.
- **Proxied** (`domains.dns_set` `{name, proxied}`):
  - **Without a stored zone** the action only sets `domains.proxied`, for a record made by hand. That tells ServerDock how to read the visitor's address (D). No record changes, the name stays on HTTP-01, and the answer says that nothing was checked with Cloudflare. The page offers "Mark as proxied" only when DNS really answers with Cloudflare addresses for the name, and the action looks that up again. Marking is a step-up change.
  - **Flexible or Off is refused** when the mode can be read. ServerDock redirects HTTP to HTTPS, and with Flexible that "creates a redirect loop that makes your site inaccessible" ([redirect loops](https://developers.cloudflare.com/ssl/troubleshooting/too-many-redirects/)). **Full** works, with a hint that Full (strict) is safer. **Not readable:** allowed, and it says so.
  - **With a zone, on this server, the name switches to DNS-01**, so renewals do not depend on what Cloudflare does with the HTTP-01 request. **On an enrolled server it keeps HTTP-01** unless the admin accepts DNS-01 there (C).
  - **HTTP-01 behind the proxy:** Let's Encrypt follows up to 10 redirects, also to HTTPS, and ignores the certificate there ([challenge types](https://letsencrypt.org/docs/challenge-types/)). Caddy answers the check on every one of its servers, :443 included (`caddyhttp/server.go:709`). So Cloudflare's "Always Use HTTPS" should not stop a renewal. It can stop the **first** certificate under Full (strict), because Cloudflare refuses the origin until it has one. A Cloudflare challenge page or firewall rule on that path stops it as well. The form names all three.
  - Under Full (strict), visitors get error 526 until the first certificate is there; the page says that too.
  - **The mode is only the zone's, and only as last read.** Cloudflare can raise it by itself (Automatic SSL/TLS), and a configuration rule can set another one for a single name ([encryption modes](https://developers.cloudflare.com/ssl/origin-configuration/ssl-modes/)). So the page shows the time of reading, and the check reads it again. The value `origin_pull` (Enterprise) counts as strict.
  - **Turning it off** returns the name to HTTP-01, unless it is a wildcard. Otherwise its zone could never be removed.
  - **Names deeper than one level** (`a.b.example.com`, and so also `*.apps.example.com`) are not covered by Cloudflare's free certificate ([limits](https://developers.cloudflare.com/ssl/edge-certificates/universal-ssl/limitations/)): a warning that must be acknowledged.
- **Removal deletes ServerDock's own records by default;** `keep_dns: true` keeps them. The confirmation of a domain, service or project lists them, and also **names the hand-made and `changed_outside` records that stay** and have to be deleted by hand. Rows become `delete_pending` by trigger, so no path can forget one. The daily run retries, and re-checks in one transaction right before each delete that no domain uses the name. No new timer.
- **Revoking a server** lists its records and tunnel CNAMEs and offers `delete_dns`. The hub does this alone, with the zone token. Until none is left, one standing alert `dns_revoked_server` stays: an address of a cancelled VPS can go to a stranger, who then gets a valid certificate for the name.
- **The panel's domain** can be created and fixed the same way (`panel.dns_set`), always DNS-only. Changing or clearing the panel's domain removes its own record like any other, and the dialog says so.
- **`domains.check` learns remote servers for its DNS half**: it compares DNS with that server's address, where today it answers 409. The probe half stays "not checked from here". New findings: `cf_ssl_flexible`, `cf_ssl_not_strict`, `cf_deep_name`, `dns_changed_outside`, and `cf_origin_visible` (a proxied name's server is also named by a DNS-only domain here, so its address is public).

## 41-C. Wildcards and DNS-01

### Names

`*.example.com` is one new form, read by a new `domains.ParseDomainName`, which takes an exact name or one star as the first label. `ParseName`, `CheckAppDomain` and `proxyspec.ValidName` stay as they are, since they also guard the panel domain. Let's Encrypt gives wildcards only by DNS-01 ([challenge types](https://letsencrypt.org/docs/challenge-types/)). It counts as one name in the limits of 10 and 200.

| Accept a wildcard | Stay strict |
|---|---|
| `domainstore/store.go:170` (add) and `:242` (`dbName`: get, remove, retry) | panel domain (`panel.set_domain`, `proxyapply.go:69`) |
| `domainactions.go:127`, `:140`, `:430`, `:926` | redirect target (`siteactions.go:354`, `proxyspec.go:328`) |
| `domaincheckaction.go:82`, `:111`; `domaincheck/check.go:211` (it looks up a random label under the star) | `--panel-host` |
| `domainroutes.go:310-312`; `proxyspec.go:302`, `:390`, `:421` | the `Host` header (`NormaliseHost`) |
| `agentops/certs.go:70`, `:106`; `agentops/proxyapply.go:44`; `agent/proxy/uploads.go:115` | **the domain field of `services.create`** (`services.go:437`): it shares the store's add, so a wildcard there would go around the fresh 2FA |

- **The store refuses a wildcard, and an exact name that another server's DNS-01 covers, unless the caller says that it checked the 2FA**, as `RemoveTx` does for a domain with a certificate. `services.create` (`services.go:1385`) never says so. A star is refused there already (`services.go:437`); 41-S only changes that message to "add this name on the service's Domains page".
- **Never the primary domain**, in both places that choose it: `Primary` (`domainstore/source.go:230`), which becomes `SD_FQDN`, and the list (`domainactions.go:414-422`). `SD_FQDN` must be a real address.
- **Redirecting a wildcard to a name that only the wildcard serves is refused**, because it would loop. This needs no new code: the target must already be a stored exact name of the same service (`siteactions.go:354`, `:370`). A test pins it.

### Which name gets a request

One table and one lookup, on every listener, pinned by a table test:

1. the panel's domain and hosts, always;
2. an exact name;
3. the wildcard one label up;
4. otherwise 421, as today.

- **Every exact name below a wildcard blocks it, whichever server the name's app is on** (the other servers' names, and on an enrolled server the panel's names, are sent as block rows; a change of domains sends the lists of the servers with a wildcard again; a list with no room for them is refused). A row on that server blocks also when it cannot be served: it has a route error, is hidden during the switch from test to production certificates (`domainroutes.go:304`), or is not running. It then answers the "not running" page. `build()` sends such rows with `block: true` where it skips them today, but only to a server that has a wildcard.
- **A block row is a table value, not configuration.** `swapHosts` takes its names from the part that is already loaded (`applier.go:193-211`), so it would drop a new block row without a word. It therefore takes block rows from the wanted state directly, and `Hash()` leaves them out. That is safe: such a row can only answer "not running".
- **`via` is compared with the listener after the lookup.** A tunnel name asked for on :443, or a direct one on the socket, gets 421 and never a second lookup. So `shop.example.com` can never fall through to another app of `*.example.com`.
- Removing an exact name hands its visitors, cookies included, to the wildcard's app. The remove dialog says so.
- **A name two levels deep never matches here, although DNS sends it.** At Cloudflare a record for `*.example.com` also answers for `a.b.example.com` ([wildcard records](https://developers.cloudflare.com/dns/manage-dns-records/reference/wildcard-dns-records/)). Such a visitor gets 421, since the certificate does not cover the name either. The form says that the wildcard serves one level.
- **An exact DNS record of any type hides the wildcard record** for that name and everything below it (same page). The check says so when a name under a stored wildcard does not resolve to this server. On Cloudflare's advanced name servers (Enterprise) even the TXT record of a running DNS check does this to its parent name, for the minute it exists; the guide mentions it.

### Certificates

- **Automation policies**, in this order: exact HTTP-01 (production, test), exact DNS-01 (production, test), exact uploads, managed wildcards (production, test), wildcard uploads, catch-all. Caddy takes the first match, and the reviewer showed that a wildcard ahead of the uploads breaks `TestUploadedCertServedWithoutALoad` and `TestUploadedCertServedFromTheFirstDomainLoad`.
- **TLS connection policies** (`proxy.go:466-482`), in this order: exact uploads, every other exact name, wildcard uploads, base. The SNI matcher accepts wildcards (`matchers.go:78`), so an uploaded `*.example.com` would otherwise take `shop.example.com` away from its own certificate. The second and third exist only while a wildcard upload exists. One handshake test for each pair.
- **An exact name keeps its own certificate** although a wildcard covers it: Caddy skips a covered name only when it is not in `automate`, and ServerDock lists every name there.
- **On-demand certificates stay banned** (ADR 0004 addendum B). `*.example.com` is one certificate ordered from the explicit list. `foo.example.com` gets it; `a.b.example.com` gets none. `TestWildcardHandshakeNeverOrders` proves it.
- **"Has a certificate" becomes two questions.** The redirect on port 80 keeps asking `present` (`httpmods.go:317`), which also learns the one-label lookup for uploaded wildcards; it must not ask "trusted", because an upload never is (`trust.go:94-118`). The restart budget, the pause job and the status page ask "is there this name's **own**", else a failing name would look healthy. `CertStatus` gains `covered_by`: "Served with the certificate of *.example.com; its own is still being issued".
- **Uploads for a wildcard** must hold exactly that name. Refused on enrolled servers, as every upload is today.
- **Tunnel names leave the certificate machinery everywhere**, not only `automate`: `autoNames` (`domainroutes.go:214`), `BootBudget` (`:470`), `eligibleNames` (`domainactions.go:1055`), `PauseEligible` (`acme.go:298`), `CertExpiries` (`housekeeping.go:1188`) and the page's `Derive`. One helper decides, and one test covers all six. A `moving` name stays in.
- **One conversion** from `agentops.DomainSpec` to `proxyspec.Domain` (`agentops/domainspec.go`), used by `BootPart` (`domainroutes.go:426-428` copies only three fields today) and by the agent's `domainPart`. A test shows that the boot part equals the first apply, so a restart costs no second load.
- **`Hash()` and `tlsKey`** learn `challenge` and `via`. `proxied` and `block` are table values: changing them loads nothing. Golden files show that this server's configuration without the new kinds of names is byte for byte as before; the enrolled server's changes in one field (`events`, see below).
- **`proxy-state.json`** needs version 3 when a name uses DNS-01, a wildcard or the tunnel, so that an older agent refuses the file whole instead of serving a tunnel name openly. **One function chooses the version, and plan 0040's step 40-A writes and owns it.** For these names it calls `ApplyArgs.needsNewNames()` in `agentops/domainspec.go`, which 41-S provides. So no action accepts a new kind of name before 41-C2, which comes after 40-A (Tracks). A test in 41-C2 shows that a tunnel name alone gives version 3.

### How the DNS check runs

A Caddy module of about 150 lines, `dns.providers.serverdock`, has the two methods certmagic needs (append and delete a TXT record). It passes the name and the value to a Go function in the same process. **The token is never in Caddy's configuration.** `libdns` 1.1.1 is already linked and only becomes a direct dependency. certmagic asks the zone's name servers for the record (up to 2 minutes) before it tells Let's Encrypt; that needs outgoing port 53. The TTL is 60 s. Two values under one name are supported: a wildcard and its base need that, and Let's Encrypt allows it ([challenge types](https://letsencrypt.org/docs/challenge-types/)).

**The challenge rows make it safe to repeat.** The row (zone, name, value) is written before the call. `present` always lists the TXT records of that name first, and an identical value counts as success; what Cloudflare answers to a duplicate is not documented, so nothing depends on it. Cloudflare returns TXT content as quoted strings, so it is compared unquoted.

**Left-over records are removed lazily, with no timer:** rows older than 15 minutes are deleted at hub start, at each later DNS-01 request and in the daily run. Never younger ones: at a hub restart, an order on another server may still need its record.

### Enrolled servers: the token stays on the hub, the key stays on the server

An agent cannot call the hub (the first stream an agent opens ends the session), so the hub keeps one question open with **one new op**, EnrolledOK, capability `dns01/1`:

`dns01_next {wait_s, done?: {id, ok, code}}` → `{id, op: present|cleanup, name, value}`, or empty after at most 10 minutes, like `task_wait`. The answer to one request travels in the next question.

- **The lease** is a new resolver method: not counted as an op in use, because a parked call would block agent upgrades and certificate renewal for good (`TryExclusive`, `serverops.go:442`), but it **refuses a server whose Docker identity changed**, which `ForStream` does not, and it needs `dns01/1`.
- **It runs only while a connected server has a DNS-01 name:** one goroutine on the hub and one of the session's 8 streams. It starts after the sync has finished and released its slot, or when the first such name is applied to a live session, and stops when the last one is gone. The reason for the idle cost: renewals start in the agent at times the hub does not know; a timer would cost more and be slower.
- **On the agent** the queue is package-level, so it survives a Caddy load. A request stays open until it is answered, is offered again to a new session, and is withdrawn when certmagic gives up. After 5 minutes without a hub it fails with "the ServerDock server was not reachable".
- **The hub trusts nothing in the request.**
  - The name must be `_acme-challenge.` plus the base of a DNS-01 domain that the hub's own database puts on **that** server; the value must be 43 base64url characters; the panel rule below is applied again.
  - `cleanup` may name only a record that this server's own `present` made.
  - Name, server and session are checked once more right before the call to Cloudflare, since a revoke can happen in between.
  - One request at a time, at most 8 records open and 120 requests an hour per server. Refused answers count.
- **Back-off:** an answer that comes early and is empty, malformed or refused, and any error, waits 1 s, doubling to 5 minutes. After 10 refusals in a session the loop stops for that session and raises one alert `dns01_refused`.

### DNS-01 on an enrolled server is a trust decision

The record name is the same for `example.com` and `*.example.com`, and the hub sees only an opaque value. So **any** DNS-01 name with base B lets that server get certificates for B **and** `*.B`, whether the name has a star or not.

**It can reach further down than that.** The hub cannot see which certificate authority the value is for. The industry's rules let an authority also issue for names at **any depth below** the one it checked ([IETF ACME list](https://mailarchive.ietf.org/arch/msg/acme/9DK9E2ctDNqsiLNuwkpPdt07qiQ), extract, from the security review). Let's Encrypt does not do that, but a compromised server can choose another authority. So below, "covered by B" always means **B or any name below B**.

- **Refused** when the panel's domain or a `--panel-host` is covered by B. Checked in both orders: in `domains.add` and `domains.dns_set`, and in `panel.set_domain`; and by the hub again on each request. A `--panel-host` added later at start cannot be refused; the hub then stops answering for that name and Needs attention says why.
- **When names on other servers are covered by B, at any depth**, the answer lists them and wants fresh 2FA. The same when such a name is added later. The list that was shown is sent back; if it changed meanwhile, the answer is 409.
- **Otherwise** the form explains it and suggests a level of its own, `*.apps.example.com`. Adding a wildcard always needs fresh 2FA.
- **Certificates outlive the decision.** The server keeps the key and the certificate, and its Let's Encrypt account can reuse a passed check: 30 days now, 10 days from 2027-02-10, 7 hours from 2028-02-16 ([64 days](https://letsencrypt.org/2026/10/07/64-day-certs), [45 days](https://letsencrypt.org/2025/12/02/from-90-to-45)). The dialog says "up to 30 days", which stays true. The revoke and remove dialogs say so, with the remedy: revoke the certificate at Let's Encrypt, or a CAA record bound to the account. `docs/security.md` must not claim that removal ends it.
- DNS-01 and tunnels need an agent with `proxy/1`. An older agent gets no new field (its strict decoder would refuse the whole apply): adding such a name answers `server_agent_old`, and the hub leaves such names out next to `withoutRules` (`serversync.go:231`).
- **A hub that stays away until the certificate ends takes the site's HTTPS with it.** certmagic starts to renew when a third of the lifetime is left (`maintain.go:1015`) and keeps trying: about 30 days with today's certificates, 21 with the 64-day ones, 15 with the 45-day ones. So a short outage costs nothing, but the margin halves by 2028. HTTP-01 names do not depend on the hub, and the form says so.

### Failures that reach the page

certmagic drops the error type when its zone lookup fails (`solvers.go:387`), `events.go:189-199` keeps only ACME problems, and an enrolled server sends no certificate events at all (`tlsgen.go:154-158`). So:

- **The DNS-01 module records its last outcome and time per name** (in memory, at most 200 names). When an order fails with no ACME problem:

  | The module's record | Code | Text |
  |---|---|---|
  | failed | `dns_token`, `dns_api_down`, `dns_hub_away`, `dns_hold` | its own |
  | never called | `dns_port53` | "The zone's name servers or Let's Encrypt could not be reached. Check outgoing ports 53 and 443." |
  | succeeded | `dns_not_seen` | "The record was created, but the name servers did not show it in time." |

- **Enrolled servers get the event subscription too** (`denyModule`). The agent keeps the last failure code and time per name, for HTTP-01 names as well. `cert_status` returns them only when the request has `failures: true`, sent only to agents with `dns01/1`, because both sides decode strictly.
- **The daily check asks every connected server's `cert_status`.** Today it asks only this one (`housekeeping.go:1188-1240`), and a missing end date raises no alert (`alerts.go:945`), so a renewal that fails for weeks on another server would be noticed by nobody. A server that cannot be asked for 7 days gets its own line in Needs attention.
- **DNS failures do not count as Let's Encrypt failures:** they are not added to `cert_fail_times` and never ask for a pause (`acme.go:494-585`). The **restart budget stays** for DNS-01 names, so the bound in `docs/architecture.md:284` stays true.

## 41-D. Knowing the visitor's address (the contract with plan 0040)

One function in `internal/agent/proxy/clientaddr.go`, the only place that reads such headers. The app handler calls it **once per request**, right after the lookup, and hands the result on: `before(w, r, visit)` (plan 0040), `rules.answer(w, r, visit)` (site rules), then `StripForged(r, visit)` just before `next.ServeHTTP`. Port mode, host mode and the tunnel's socket all go this way.

```go
type Via uint8

const (
	ViaUnknown    Via = iota // the zero value is the careful one
	ViaDirect                // the peer is the visitor
	ViaCloudflare            // a claim made by Cloudflare's network, see the rules
	ViaTunnel                // the same claim, through this server's own tunnel
	ViaUndeclared            // the peer is Cloudflare, but the route does not say so
	ViaProxy                 // through another proxy the admin named
)

// ClientEdge is what the route says about the way in. It never comes from the request.
type ClientEdge struct {
	Proxied bool           // the domain is marked proxied
	Tunnel  bool           // set by the handler of the socket server, from its own configuration
	Trusted []netip.Prefix // the admin's own proxy: plan 0040 stores, checks and fills these two,
	Header  string         // and this function resolves them. Header is in Go's canonical spelling
}

// EdgeFacts are what Cloudflare says about the visitor: "" unless Via is Cloudflare or Tunnel, and
// "" for a value that does not have its fixed form.
type EdgeFacts struct {
	Country string // CF-IPCountry: two characters, XX (unknown) and T1 (Tor) included
	Ray     string // Cf-Ray: hex, a dash, a place code
}

type Visit struct {
	Addr  netip.Addr // the visitor; the peer for ViaUndeclared; not valid for ViaUnknown
	Peer  netip.Addr // the connection's address; not valid on the tunnel's socket
	Local bool       // the peer is this machine, or a loopback, private or special address
	Via   Via
	Facts EdgeFacts
}

func Visitor(r *http.Request, edge ClientEdge) Visit

// StripForged removes the headers a visitor could have forged and sets the address the app is told.
func StripForged(r *http.Request, v Visit)
```

The review of plan 0040 named the type `Edge`. That name is taken in this package (`proxy.go:77`, the listener of an enrolled server), so it is `ClientEdge`.

The first row that fits wins:

| Request came from | Route | `Via` | `Addr` |
|---|---|---|---|
| the tunnel's socket | tunnel, moving | Tunnel | `CF-Connecting-IP` |
| a peer in `Trusted` | with a trusted proxy | Proxy | see below |
| a peer in Cloudflare's ranges | domain marked proxied | Cloudflare | `CF-Connecting-IP` |
| a peer in Cloudflare's ranges | not marked, or a public port | **Undeclared** | the peer |
| any other peer | any | Direct | the peer (on a proxied name: it went around Cloudflare) |
| one of the first three, but the header does not give a usable address | | **Unknown** | none |

- **Usable for Cloudflare and the tunnel** means: exactly one line with one public address, not `2a06:98c0:3600::103`, and no foreign `CF-Worker`: a line that names a zone the domain is not in, or more than one such line, gives Unknown, whatever the address is. Cloudflare sends that fixed address when a Worker of another zone calls a **proxied** name ([headers](https://developers.cloudflare.com/fundamentals/reference/http-headers/)), so it is no visitor. **To our server's own address a Worker can send any address it likes** (rule 1). The `CF-Worker` check sorts out honest Workers; it is not a protection.
- **Two zone settings change the header:** "Remove visitor IP headers" takes it away, so every visitor is Unknown ([managed transforms](https://developers.cloudflare.com/rules/transform/managed-transforms/reference/)). Pseudo IPv4 with "Overwrite Headers" puts an invented address from 240.0.0.0/4 there and keeps the real one in `CF-Connecting-IPv6` ([Pseudo IPv4](https://developers.cloudflare.com/network/pseudo-ipv4/)); then, and only then, that second header is used, under the same rules. The guide names both settings.
- **The admin's own proxy:** all lines of `Header` are read as one list, from the right. The visitor is the first address that is not in `Trusted`. An entry that is not an address, only trusted ones, or more than 32 entries gives Unknown. Plan 0040 refuses ranges that overlap ServerDock's container networks.
- **`Local`** is true when the peer's address is not public (`netpolicy.Public`) or equals the connection's own local address, which is how a program on this machine looks when it uses the public address. On the tunnel's socket there is no peer address and it is false.

**Rules for everyone who uses the result:**

1. **`ViaCloudflare` and `ViaTunnel` are claims, not proof.** Anyone with a Cloudflare account can write a Worker that calls this server directly from Cloudflare's network, with **any `CF-Connecting-IP` they like**: "The destination can therefore receive a value chosen by the Worker" ([headers](https://developers.cloudflare.com/fundamentals/reference/http-headers/)). The page does not say which `Host` such a request can carry; this plan assumes ours, so marking the name does not stop it. So:
   - a claim can only be held **against** a visitor, never for them. A ban learned from one applies to that one domain, ends by itself, and never reaches direct traffic, other domains or the panel. A stranger can get a real visitor refused there; that is the price. It never skips a login;
   - **a count per claimed address limits nobody who changes the address on every request.** Whatever counts per claimed address also needs a count for the whole domain (rule 4; plan 0040 for its limits).

   **The cure** is Authenticated Origin Pulls with a certificate of the admin's own zone or name ([origin pulls](https://developers.cloudflare.com/ssl/origin-configuration/authenticated-origin-pull/)). Switching it on at Cloudflare does nothing alone: ServerDock's proxy would have to demand that certificate per name. Not in this plan; it is the first follow-up, and until then no page or guide recommends it as if it helped. Through a tunnel the connection is already authenticated, so there a stranger's Worker has to go through the zone and arrives with the fixed address: the stronger way today.
2. **Such a claim never satisfies an address allowlist.** So plan 0040 refuses to save "Only these" and "Always allow" by address for an app with a proxied or tunnel domain, and points to Cloudflare's own rules. The same check runs the other way round, through plan 0040's helper `CheckEdgeChange(ctx, tx, service, host, to EdgeKind) error` (`internal/deploy/edgecheck.go`), inside this plan's own transaction: in `domains.dns_set` when proxied is switched on, in `domains.add` with `proxied` or the tunnel, in `domains.move` for the target app when the name is proxied, `tunnel` or `moving`, and in `domains.set_via` before the state `moving`. 41-S creates it as a stub that allows everything; 40-G fills it in. **These refusals are not the lock:** plan 0040 checks the rule on each request too, so a claimed address never matches an allowlist, even if a refusal was missed. Block rules work there.
3. **Undeclared, Unknown and Local: rate limit only, never an automatic ban.** Many visitors can share that peer: Cloudflare's, or an own proxy nobody declared.
4. **Never "no limit".** For plan 0040's own limits, Undeclared and Unknown share one bucket per app. Site logins (plan 0037) count wrong passwords like this:

   | `Via` | Counted per | Remembered password |
   |---|---|---|
   | Direct, Proxy, **Undeclared** | address, exactly as today | as today |
   | Cloudflare, Tunnel | domain and address, **and 100 wrong tries in 5 minutes for the whole domain** | for that domain and address. It goes on when the domain is full, and stops at 200 wrong tries from that one address, as today |
   | Unknown | one count for the whole app, 50 wrong tries in 5 minutes instead of 10 | **never** |

   **Why a count for the whole domain:** without it, somebody who claims a new address for every try could guess as fast as the server checks. When it is full, new sign-ins on that domain get 429; remembered passwords go on. A stranger can cause that wait on purpose, which is the smaller harm.

   **Where the counts live.** Today's `wrong` map holds 4,096 addresses and drops the oldest when it is full (`siterules.go:191`, `:325`, `:337-352`), so it cannot hold them:

   - Counts per domain and per app live in their own map, one entry for each name or app of this server. Addresses never push them out.
   - Claimed addresses never evict Direct ones: they have a map of their own, with the same limit.
   - While a domain is full, a refused try adds no address entry. **One exception:** an address with a remembered password on that domain is still counted, in at most as many entries as there are remembered passwords (2,048). A remembered password is compared before any count (`siterules.go:134`). Without the exception, somebody who fills the domain and then claims the address of a signed-in person could guess that password without a limit. Claimed addresses have a remembered-password map of their own (2,048), with an index by domain and address, because today's map holds only digests. The wrong count of such an address is dropped only when its window ends or its last remembered password is dropped, never to make room. **Left over, and named in the residual risks:** whoever knows a signed-in person's address can shut it out with 200 tries in 5 minutes, as today.

   **Why Undeclared keeps today's way:** a browser sends the password with every request, one check is 600,000 hash rounds, one runs at a time, and more than 8 waiting for one app are refused (`siterules.go:187-195`, `:256-284`). Without the shortcut, a site that is behind Cloudflare today without a mark would answer much of each page with 503 after the upgrade. Unknown can only happen on a name somebody marked, sent through a tunnel or put behind a named proxy. The guide says that logins are slow there until the missing header is fixed.

**Where the ranges come from:** the embedded list `internal/domaincheck/cloudflare-ips.txt` (retrieved 2026-12-02) moves to a small package `internal/cfranges`; `domaincheck` keeps its three functions as one-line forwards, so no caller changes. Refreshing it goes on the release checklist. An outdated list judges real Cloudflare addresses as visitors.

**`X-Forwarded-*` for the app.** Neither `trusted_proxies` nor `trusted_proxies_unix` is used: the second keeps the incoming `X-Forwarded-For`, whose first entry the visitor writes. Caddy builds the header from `r.RemoteAddr`, and for a unix peer, which has no address, it drops `X-Forwarded-For`, `-Proto` and `-Host` (`reverseproxy.go:961-971`). So `StripForged`, right before the app's `reverse_proxy`:

- sets `r.RemoteAddr` to the visitor's address with port 0 for Cloudflare, Tunnel and Proxy. Caddy then writes `X-Forwarded-For` with that one address, and `X-Forwarded-Host`, by its normal path for an untrusted peer. Nothing the visitor sent survives;
- changes nothing there for Direct, Undeclared and Unknown: the app gets the peer, as today, and on the socket no `X-Forwarded-For` at all rather than a wrong one.

The socket server's own `reverse_proxy` sets the constant `X-Forwarded-Proto: https`.

**Cloudflare's own headers towards the app** are `CF-Connecting-IP`, `CF-Connecting-IPv6`, `True-Client-IP`, `CF-IPCountry` and `Cf-Ray`. Spellings with `_` or `.`, which some app servers read as the same name, reach no app on any way in: Caddy drops them before our handler (we never set `expected_underscore_headers` or `expected_dot_headers`; a test through `Load` fails if someone does). The table is about the dashed names. **An upgrade must not break an app that reads them today:**

| Request | Headers |
|---|---|
| `Local` peer: somebody's own cloudflared or proxy beside ServerDock | **stay, as today** |
| Undeclared: the peer is Cloudflare | **stay, as today** |
| Cloudflare, Tunnel, Proxy | stay |
| Direct from a public address, on a domain or a public port | removed: only a forger, or a proxy on another machine that nobody declared, sends them |
| Unknown, unless the peer is `Local` | removed |

**What this leaves open**, and the guide and `docs/security.md` say it:

- **A `Local` peer can still forge them towards an app:** another container on this server, a machine on the private network, and every visitor of an own proxy that passes such headers through. This is as today. The answer is plan 0040's trusted proxy setting, whose address the app then gets in `X-Forwarded-For`.
- **Another Cloudflare customer can send an address of their choice** to any name and any public port, marked or not (rule 1). So behind Cloudflare the `X-Forwarded-For` that the app gets is a claim too.
- So an app must not grant rights because of these headers. ServerDock itself never does.

- **`Forwarded` and `X-Real-IP` are left as sent, on every way in.** Caddy replaces the `X-Forwarded-For` of an own proxy, so on another public machine these two are the only way it still tells the app the visitor, and removing them would break that common nginx setup. A direct visitor can forge them, as today.
- **6to4 and Teredo peers are not `Local`:** they can be anybody on the internet.
- **Cloud 1:1 NAT:** where the public address is not on an interface, a proxy on the same machine that connects to that address is not seen as `Local`, if the cloud shows it with the public address. It then loses the five headers; pointing it at loopback or the private address keeps them.

All this needs no new placeholder and no change of the configuration, unlike header operations.

**Cost.** Budget: **0 allocations and at most 1 µs** for a direct request with an IPv4 or IPv6 peer, the check of Cloudflare's ranges and `StripForged` included, and at most 2 allocations for the others (the new `RemoteAddr`). `BenchmarkVisitor` measures direct, undeclared, Cloudflare, tunnel and own proxy; a normal test with `testing.AllocsPerRun` fails on the first allocation of a direct request.

**Tests:** each row of the tables with forged, doubled and damaged values of every header. For the upgrade: an app behind a loopback peer, a private peer and a peer with this machine's public address still receives all five headers, and the same request from another public address does not.

## 41-E. Cloudflare Tunnel (built last)

**What it is.** `cloudflared` on the server dials out to Cloudflare, so a server with no public address and no open port can serve sites. Opt-in per server, for this server and enrolled ones. `docs/architecture.md` promises zero extra containers; this is the written exception, and nothing exists until an admin turns it on.

### What the admin must accept

The first version of this plan said that a locally managed tunnel stops people in the Cloudflare account from pointing it elsewhere. **That was wrong.** The security review read cloudflared's source: it dials the private addresses that Cloudflare's side sends, with no local switch, and a configuration pushed from the account replaces the local rules. Cloudflare's documentation agrees on the first part: the old local switch `warp-routing.enabled` is gone since 2023.9.0, and private traffic flows as soon as a route is added in the account ([configuration file](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/do-more-with-tunnels/local-management/configuration-file/)). So the form says, above the button:

> **Anyone who can manage tunnels in this Cloudflare account can reach this server's network:** its SSH and panel ports, other machines on the same network, and the cloud provider's metadata address.

**What blocking it would take.** ServerDock's service has no firewall rights. It would need root-side rules for the tunnel container's subnet that drop private, link-local and metadata destinations, both forwarded and to the host itself, for IPv4 and IPv6, installed by a root unit like the server update units and put back after each Docker restart and firewall reload. **Recommended: do not build that here.** Say it plainly, keep the tunnel opt-in, give the rules in the guide for admins who want them (tested in 41-E1), and block it when ServerDock gets a root-side firewall (plan 0015 D12 to D16, Phase 3). The maintainer has been told and may still object: question 2.

Local management stays, for a smaller reason: ServerDock then needs no standing token for the account, and the normal path has one rule that never changes.

### Setting it up

`tunnel.create` `{server?, account_token}`:

1. uses a **second token, once, and never stores it**: Account · Cloudflare Tunnel · Edit ([create a tunnel](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/get-started/create-remote-tunnel-api/)). Such a token can change every tunnel of the account, so it does not belong in the database;
2. creates a locally managed tunnel (`config_src: "local"`, a 32-byte secret made here, [API](https://developers.cloudflare.com/api/resources/zero_trust/subresources/tunnels/subresources/cloudflared/methods/create/));
3. seals the secret and calls `ensure`.

`tunnel.remove` stops the container, removes the CNAMEs and, **only when a token is given again**, deletes the tunnel at Cloudflare. Otherwise it says that the unused tunnel is still listed there. It is refused while domains use the tunnel, and lists them.

### The container

- **Image** `cloudflare/cloudflared`, pinned by version and multi-arch digest as a constant in the binary, so neither the hub nor a user can name another. `--no-autoupdate`. Cloudflare supports a release for one year ([downloads](https://developers.cloudflare.com/tunnel/downloads/)), so the release checklist gains a line: move the pin at least every 6 months. The page warns when it is older than a year.
- **Limits, provisional until 41-E1 measured them under load:** 128 MB without swap and half a CPU, with `GOMEMLIMIT=100MiB` so that Go cleans up before the kernel kills it. All of this server's tunnel traffic goes through this one process: a kill or a throttled CPU takes every tunnelled site down. If the load test passes 100 MB or is throttled, the limits go up, not the warning away. The log is limited like every service's (`local`, `max-size` 10m, `max-file` 3, `deploy/spec.go:86`).
- **Rights:** 64 processes, all capabilities dropped, `no-new-privileges`, read-only file system, restart `unless-stopped`, the service's own uid and gid; **refused when that uid is 0**. No published port, no Docker socket. Its own network with inter-container traffic off; it is not on any app network.
- **Its only mount** is `DATA/run/tunnel/`, read-only: `config.yml`, `credentials.json` (0600) and `origin.sock`. The secret is not in the environment or the command line, where `docker inspect` shows it. The directory joins `datadir.SecretPaths()`; `doctor` exempts the one socket by its exact name; the support bundle and state archives leave it out (a test for each).
- **The mounted directory is never deleted or recreated while a container exists**, because the container would keep the old one. Only files inside it are replaced.
- **Outgoing port 7844**, UDP with TCP as fallback ([firewall](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/configure-tunnels/tunnel-with-firewall/)). A blocked port is the first thing the status text names.

### Who owns its life

One idempotent function, `ensure(wanted, or none)`, in `internal/tunnel`, on the server that runs it. Containers carry `serverdock.tunnel=<install id>` and a hash of the configuration.

- **What it does:** finds all containers with that label; keeps a ready one with the right hash; else starts a new one on the same tunnel, waits up to 60 s until it reports ready, and only then removes the others. If it does not get ready it is removed, the old one stays, and that is shown. Then it removes the old image by id. So a crash during a replacement, a new pin, a container somebody removed and one without a row are all the same case.
- **When it runs:** at start, after the trial period of an update is done; after a server's sync; on admin actions; in the daily run. Never during the restore hold.
- **Re-enrolling a server name** removes its address row, sets the tunnel's secret to NULL and its state to `lost`, in the enrollment transaction (`servers.go:226-238`). A new machine never gets the old tunnel's credentials, and the page still names the tunnel to delete.
- **`uninstall`** stops and removes the container, and lists it first (`uninstall.go:83-110`, `258-300` find only app containers today). The Docker page shows it as ServerDock's: `sdLabelKeys` (`dockerinv.go:91`) and `sdClass` (`classify.go:131`) learn the label. The reconciler ignores it.

### The socket

The configuration file has one rule, a catch-all without a hostname, in the documented form for a socket ([configuration file](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/do-more-with-tunnels/local-management/configuration-file/)): `service: unix:/etc/serverdock-tunnel/origin.sock`. Adding a domain restarts nothing.

**The socket is how a tunnel request is recognised.** Only this container has the directory mounted; app containers cannot mount anything in `DATA` (`internal/policy/bind.go`). A TCP port on a Docker bridge would be reachable by every app container, which could then forge `CF-Connecting-IP`. Caddy gets one more server on that socket, present only while a tunnel exists (one load to add or remove it):

- it uses the same handler and lookup as :443 (C), so plan 0040's policies apply; names that are not `tunnel` or `moving`, the panel's included, get 421;
- it has the same timeouts and size limits as :443 (10 s for the headers, 2 minutes idle, 64 KiB of headers);
- it speaks HTTP. The connection from cloudflared to Cloudflare is encrypted and visitors see Cloudflare's certificate, so a tunnel name needs none here. The page says "Certificate: Cloudflare's", never "valid until";
- when `X-Forwarded-Proto` says that the visitor used `http`, it redirects to `https`. Cloudflare sets that header itself and overwrites a visitor's own ([headers](https://developers.cloudflare.com/fundamentals/reference/http-headers/));
- it has its own `reverse_proxy`, so Caddy starts one more 10 s metrics ticker while a tunnel exists (Budgets);
- on an enrolled server it is part of the saved proxy state, so it comes back after a reboot while the hub is away.

### DNS and moving a name

A CNAME, always proxied, to `<tunnel id>.cfargotunnel.com`. That works only for a zone in the tunnel's own account ([DNS records](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/routing-to-tunnel/dns/)), so another account is refused before anything is written. The other way round, a CNAME from a foreign account to our tunnel is prohibited and gets error 1014 ([proxy status](https://developers.cloudflare.com/dns/proxy-status/)). A wildcard works too; ServerDock serves one level of it (C).

`domains.set_via` moves a name without an outage, through the stored state `moving`, in which it is **served both ways** and is in `automate`:

1. **To the tunnel:** state `moving`, one load, then the record.
2. **To direct:** state `moving`, one load, then the certificate, and the record only when that is there; "Switch now" skips the wait and says that visitors will see a certificate error. The certificate can only be ordered beforehand by DNS-01, so the rules of C for enrolled servers apply. Without DNS-01 the page says that there will be a gap. **A wildcard** without an uploaded certificate gets `challenge = 'dns'` in the same UPDATE that sets `moving`, since the trigger `domains_wildcard_upd` aborts otherwise. Where DNS-01 is not possible or not accepted, the move is refused.
3. **The record:** A and AAAA cannot stand beside a CNAME, so **one batch call** replaces them. Cloudflare runs it as one database transaction, deletes first and creations last, and applies nothing when one part fails ([batch](https://developers.cloudflare.com/dns/manage-dns-records/how-to/batch-record-changes/)). So the name never ends without a record. The ownership check of B runs right before it, as always.
4. **Done** when the DNS check sees the new answer, or the admin presses Finish. It is looked at when the page is opened, on a certificate event and in the daily run; there is no poller. The state survives a restart, and the page always says which way the name works now.

### Enrolled servers and status

- Ops `tunnel_apply` (the complete wanted state, or none) and `tunnel_status`, both EnrolledOK, capability `tunnel/1`, only with `proxy/1`. The tunnel's own credentials must go there, because cloudflared runs there; they open that one tunnel only. The account token never goes. The agent validates the ids, builds the configuration from constants and refuses any other field.
- **Status, only when asked:** the container's state, plus `cloudflared tunnel ready` run inside it ([ready](https://developers.cloudflare.com/api/tooling/tunnels/ready/index.md)). Its metrics must be told to listen on the container's loopback (`--metrics 127.0.0.1:20241`), because in a container cloudflared listens on every address by default ([metrics](https://developers.cloudflare.com/tunnel/monitoring)). Three states: Connected; Starting; Not connected, with the reason.
- **A tunnel that loses its connection raises no immediate alert**, since only a poller would see it. The daily run looks once and raises `tunnel_down`; the page says that this is once a day, and the guide suggests an outside uptime check.

## Failure modes

| Event | Result |
|---|---|
| ServerDock restarts | tunnel visitors get 502 for the seconds until the socket is back; the container stays |
| The hub restarts during a DNS-01 order elsewhere | the record stays, the agent offers its request again |
| Server or Docker restarts | Docker starts cloudflared, ServerDock makes the socket again; order does not matter |
| Tunnel deleted at Cloudflare | "Not connected: Cloudflare does not know this tunnel"; create it again |
| Hub revokes a server | its records and CNAMEs are offered for deletion, with a standing alert; the agent keeps its saved routes, tunnel and certificates, and the dialog says so |
| Hub away for weeks | DNS-01 renewals on other servers fail; the daily check cannot ask them either; both are shown when it is back |
| State restored | the hold; see A |

## Upgrade and rollback

- **Upgrade:** without a zone, a wildcard, a proxied name or a tunnel, this server's Caddy configuration, the idle goroutines and the containers are unchanged (golden and leak tests).
- **Existing apps keep the headers they read:** behind Cloudflare without a mark, and behind an own cloudflared or proxy on this machine or a private network, nothing changes (D, with a test).
- **One small change remains:** an app behind an own proxy on **another machine with a public address** no longer gets `CF-Connecting-IP` and the like, because ServerDock cannot tell that proxy from a forger. The release notes say so, with the way out: the trusted proxy setting of plan 0040, which must be in the same release.
- **Rollback:** the older program refuses the newer database, so the update's own rollback restores the copy made before. Wildcards, zones and tunnels made since are gone from the panel, while their records and the cloudflared container stay. The release notes give the command to remove the container and how to find records by their comment. After the next upgrade such records are adopted (B), and `ensure` removes the container (E).
- **An older agent** keeps working; the new kinds of names are refused for it. **An agent rolled back** below `dns01/1` refuses a version 3 state file and starts with the copy the upgrade kept (`proxy-state.prev.json`, plan 0032). At the next connect the hub sends its routes without the names it cannot serve, and the page lists them.

## Budgets

| | Off (the default) | On |
|---|---|---|
| Idle RAM and CPU, this server | 0 | DNS: 0. Tunnel: the container |
| Idle, per enrolled server with a DNS-01 name | 0 | about 20 KB on each side, one wake and one registry read in 10 minutes, 1 of 8 streams |
| Last-failure list | at most 200 names, under 40 KB | the same |
| `Visitor()` per request | 0 allocations, at most 1 µs (D) | at most 2 allocations |
| Containers | 0 | 1 with a tunnel |
| Timers | 0 | **1 with a tunnel:** Caddy's 10 s metrics ticker of the socket server's `reverse_proxy` |

**Rows for "Background work" in `docs/architecture.md`:**

| What | Interval | When |
|---|---|---|
| Caddy's upstream-health metrics ticker, extended row | 10 s, sets a gauge in memory | one more while a tunnel exists: at most 4 in all instead of 3. It cannot be switched off. Same written exception as the ones before; `TestAppTickerCountsPerState` gets the states "tunnel only" and "all four" |
| The hub's `dns01_next` question | one parked call, renewed every 10 minutes; after errors 1 s, doubling to 5 minutes | only while a connected server has a DNS-01 name |
| Removal of left-over check records | none: lazy | hub start, the next DNS-01 request, the daily run |
| The daily run, three short tasks | its existing queued job | record deletions, `cert_status` of each connected server, `ensure` |

- **An enrolled agent has 1.2 MB left** below its 50 MB tripwire (48.8 MB measured, 2026-12-11), and the footprint review estimates about 50 MB with all four plans in and **everything off**, because the program is larger. So the base is measured first (S2 and S4 before the merge, then after each plan). If it goes over, that is reported; the tripwire is not raised here.
- **New bench variants:** S2 and S4 with a wildcard certificate, and with the tunnel's socket server. **Not built yet (2026-12-23): put off until before the release,** when S2 and S4 are run with and without them.
- **cloudflared is not measured.** Assumed: 20 to 40 MB idle, from a user's report of about 22 MB each ([thread](https://community.cloudflare.com/t/cloudflared-on-raspberry-pi/772794)). Cloudflare itself recommends 4 GB and 4 CPUs for a host that runs it ([requirements](https://developers.cloudflare.com/tunnel/downloads/system-requirements/)); that is sized for thousands of users, but the guide says that ServerDock's use on a small server is outside that advice. 41-E1 measures, with a **connected** tunnel (a quick tunnel, which needs no account, or the maintainer's test account):
  - memory and CPU at rest for 30 minutes;
  - memory (`memory.peak`), CPU and throttling with 200 connections at once, and during a 1 GB download;
  - the limit of open files inside the container.

  **Without a connected tunnel the form says "Memory: not measured"**, the limits stay provisional, and the maintainer decides whether E goes on. Above 60 MB at rest the plan goes back to the maintainer. Another user saw about 20 MB of traffic a day each way at rest ([issue](https://github.com/cloudflare/cloudflared/issues/1415)).
- **The idle CPU budget (under 1% for a single node, under 0.5% for a remote one) counts ServerDock's own processes, not optional containers.** cloudflared gets its own line, at most 0.5% at rest, and the form shows the measured number beside its memory.
- **Binary: about +210 KB gzip** (client 40, records and actions 90, DNS-01 and the op 40, tunnel 40), no new module, on about 21.7 MB. **Panel JS: about +15 KB** (Settings › DNS 4.5, domain pages 6, tunnel 3.5, shared 1) on about 367 KB, all in lazy route chunks. Estimates; the growth is the three features themselves.
- The coordinator reports that the maintainer approved raising both ceilings for Phase 2. Nothing is cut for size. The panel's JS already has a ceiling of 500 KB (ADR 0036) and stays far below it. The idle budgets are unchanged.

## Tracks and the files each owns

**Step 41-S** writes everything that is shared, once, and wires stubs, so that nobody edits another track's file later:

- the migration; the two `AppColumns()` entries with their two statements in `adminreset.go`; `agentops/types.go`, `agent/protocol.go` with its pinned allowlist, the capability names; the new fields of `proxyspec.Domain` and `TLSPart`; alert kinds; `cmd/serverdock/{server,maintenance,m8wiring}.go` with the three daily tasks; the calls to B's record functions in `domainactions.go`; `clientaddr.go` with the types of D and a `Visitor` that returns today's answer (Direct, the peer); the call `tunnelServer()` in `proxy.go`, which returns nothing yet; `needsNewNames()` in `agentops/domainspec.go`; the stub `internal/deploy/edgecheck.go` with the signature in D, and its calls in `domains.add` and `domains.move`; the message in `services.go:437`;
- **the wiring of the new ops:** `internal/agentops/{handlers,client,serverinfo}.go` (op table, `Deps`, `CertStatus`, capabilities), `RemoteDeps` in `internal/agentcmd/agentcmd.go`, `localOps` in `cmd/serverdock/deploywiring.go`, and `CertStatus` in `internal/agent/proxy/domains.go:84`. **A capability is announced only when its dependency is set**, as `CapUpgrade` is today (`serverinfo.go:45`), so a stub never announces `dns01/1` or `tunnel/1`;
- **the lines that one track needs in another track's file:**

  | Line | Needed by | File of | What 41-S writes |
  |---|---|---|---|
  | the star in `domaincheckaction.go:82`, `:111` and `domaincheck/check.go:211` | 41-C1 | 41-B | calls to `ParseDomainName` and to `domains.LookupName`, which returns the name itself until 41-C1 |
  | the panel rule in `panelactions.go` | 41-C4 | 41-B | a call to a check in `deploy/dns01.go`, which allows everything until 41-C4 |
  | the tunnel and address reset in `servers.go:226-238` | 41-E | 41-B | both statements, complete |
  | the seven-day line in `internal/alerts/` | 41-C5 | 41-A | the alert kind and its text, complete; 41-C5 raises it from `housekeeping.go` |

- **all lines this whole plan needs in six files that plan 0040 track A owns afterwards:**

  | File | Lines of this plan |
  |---|---|
  | `agent/proxy/app.go` (and `hosttable.go`, then 41-C) | the one call of `Visitor`, its result to `rules.answer`, `StripForged` before `next` |
  | `agent/proxy/applier.go` | `swapHosts` copies `proxied`, takes block rows from the wanted state (C), and passes the tunnel flag |
  | `agentops/proxystate.go` | none. 40-A writes the version function and calls `needsNewNames()` |
  | `agentops/proxyapply.go` | `domainPart` uses the one conversion and the star-aware name check (`:44`); `checkRemoteApply` knows the new fields |
  | `deploy/serversync.go` | the new names are left out for an agent without the capability, next to `withoutRules` (`:231`); after a finished sync, calls to start or stop the `dns01_next` loop and to `ensure`, both stubs |
  | `deploy/routes.go` | none. Checked: it hands the domain part on whole (`:576`), and that is built in `domainroutes.go` |

  The stubs answer as today: `ParseDomainName` refuses a star until 41-C1, and `domains.add` and `domains.dns_set` ask one gate in `domainactions.go` that refuses wildcards until 41-C2 and DNS-01 until 41-C3. So none can exist before 40-A's version function, also when 41-B is finished early.

**`internal/api/rest_test.go`:** each track adds its inputs to the per-file map that plan 0039's step A2 creates, from its own test file. Nobody edits the shared list.

After that each file has **one owner**. If a step of this plan after 40-A needs a line in one of the six files, plan 0040 track A writes it. Plan 0040's own shared step, 40-S, adds its lines to `adminreset.go`, `statecmd.go` and the wiring files right after 41-S; 41-A owns them from then on.

| Track | Owns |
|---|---|
| 41-A Client, token, hold, reset | `internal/cloudflare/`; `internal/deploy/{dnszones,cfhold}.go`; `internal/domainstore/zones.go`; `internal/auth/adminreset.go`; `internal/statebackup/restore.go`; `cmd/serverdock/{statecmd,server,maintenance,m8wiring}.go`; `internal/alerts/`; `internal/housekeeping/` |
| 41-B Records | `internal/deploy/{dnsrecords,domaincheckaction,panelactions,delete,deployactions}.go`; `internal/domainstore/records.go`; `internal/domaincheck/` without `cloudflare.go`; `internal/servers/{servers,actions}.go` |
| 41-C Wildcards, DNS-01 | `internal/domains/`; `internal/proxyspec/`; `internal/agent/proxy/{proxy,tlsgen,hosttable,httpmods,trust,status,uploads,events,dns01}.go`; `internal/agentops/{certs,domainspec,dns01}.go`; `internal/deploy/{domainactions,domainroutes,serverops,housekeeping,dns01,newnames}.go`; `internal/domainstore/{store,source,acme}.go`. Plan 0040 changes three of these: `proxyspec` in 40-S, and one edit each in `hosttable.go` and `domainroutes.go` in 40-A, after 41-C1 and before 41-C2 |
| 41-D Visitor's address | `internal/agent/proxy/{clientaddr,siterules}.go`; `internal/cfranges/`; `internal/domaincheck/cloudflare.go` |
| 41-E Tunnel | `internal/tunnel/`; `internal/agent/dockerapi/tunnel.go`; `internal/agent/proxy/tunnelserver.go`; `internal/agentops/{tunnel,dockerinv}.go`; `internal/deploy/tunnel.go`; `internal/domainstore/tunnels.go`; `internal/dockerview/classify.go`; `internal/datadir/datadir.go`; `internal/checks/doctor.go`; `cmd/serverdock/uninstall.go` |
| 41-F Screens | `web/src/routes/(shell)/settings/dns/`, the domain pages, the server page's tunnel card, `web/e2e/` |

**Order across the plans** (the shared proxy files are never edited by two plans at once):

1. migrations 0023 to 0026, in order;
2. plan 0039; it edits `uploadGate` in `domainactions.go` and adds an alert kind, both before 41-C and 41-A;
3. 41-S, then **40-S right after it** (it edits `adminreset.go`, `statecmd.go` and the wiring files);
4. 41-D1 and 41-C1;
5. 40-A, which owns the six files from here on and writes the version function. Its edits in `hosttable.go` and `domainroutes.go` are done before 41-C2 starts;
6. 41-C2 to 41-C5, then 41-E0 to 41-E5, beside the rest of plan 0040.

**41-A and 41-B can run beside any step after 40-S**, because they touch no proxy file; 40-F's client starts after 41-A1. 41-E1 only measures and can start earlier. 41-F follows the types.

**Plan 0042:** its step 0a lands after 40-S; steps 0b and 0c wait for 0039's tracks B and C and for 41-A and 41-B; its other tracks follow those.

## Screens

- **Settings › DNS:** the zones with their state, end date and SSL mode; Add zone, with the permission list and a link to Cloudflare's form; Replace token; Remove; this server's address; the restore hold when there is one.
- **Add domain:** "Create the DNS record for me" when the zone is stored; Direct or Tunnel when the server has one; a wildcard explains what it needs and, on an enrolled server, which names it covers.
- **A domain's page:** the record as ServerDock last saw it, Fix it, the Proxied switch with its warnings (also without a zone), the certificate's source and last failure, the progress of a move with Finish, and the records in the Remove dialog.
- **A server's page:** its address and the tunnel card: the network warning, memory or "not measured", status, version, remove. The Revoke dialog lists its records.

Every switch says what will happen before it does, and every result is announced through the existing live region.

**Carried from the reviews of 41-B into 41-F** (each needs the small API addition named, then its screen):

- **The list of pending deletions.** No field shows the `delete_pending` records of a removed name. 41-F adds the list to the Settings › DNS answer and shows it, with Delete now (`domains.dns_fix` on that name).
- **`keep_dns` for environments.** `environments.delete` takes no `keep_dns`, so it always deletes the records. 41-F adds the input and the choice in its dialog.
- **The Revoke dialog** with `delete_dns` must handle `mfa_required` (ask for the second factor, then send the same call again).

## Security notes

- **New secrets:** the zone token (it can change every record of that zone, not only ours, so a stolen database plus its key means DNS takeover of the zone) and the tunnel secret. Both sealed, never returned, never logged, `%v` prints nothing. The account token exists only during one request.
- **New ways in:** answers from Cloudflare (bounded, decoded strictly, own words only), `dns01_next` answers from an agent (treated as hostile, C), and tunnel requests (the socket).
- **`docs/security.md`** gets: rule 12 on wildcards and DNS-01 on enrolled servers, without claiming that removal ends it; a rule that the zone token never leaves the hub; the four rules of D; and the residual risks: the Cloudflare account reaches a tunnelled server's network; anyone with a Cloudflare account can forge the visitor's address towards any name, until origin pulls are checked; a program on this machine or its private network can still forge Cloudflare's headers towards an app; certificates outlive a revoked server; the read-then-write gap; a hand-made copy of `DATA`; Cloudflare reads tunnel and proxied traffic. `dns.sweep_records` joins the unattended destructive actions.
- **An ADR** (number given at the merge): own client instead of a library, the token on the hub only, DNS-01 as the trust decision, the container exception **with its network reach**, and the socket.

**Reviews required:** `security` for 41-A to 41-E, and again for the DNS-01 op and the socket server **before** they are built; `systems` for the op, `ensure`, the hold and the migration; `footprint` for 41-E1, the agent's total with plan 0040, `BenchmarkVisitor`, and both sizes; `accessibility` for 41-F.

## Outside facts

### Settled by the documentation

Rows marked "extract" were read only as a search extract; the implementer opens that page before building on it.

| Step | Fact | Page |
|---|---|---|
| 41-A1 | 1,200 calls in 5 minutes for one user in all, then five minutes of 429, with `retry-after` | [limits](https://developers.cloudflare.com/fundamentals/api/reference/limits/) |
| 41-A2 | Zone Read is what Cloudflare's own example uses to list zones; Zone Settings Read gives read access to the settings, and the mode is `off`, `flexible`, `full`, `strict` or `origin_pull` | [encryption modes](https://developers.cloudflare.com/ssl/origin-configuration/ssl-modes/), [permissions](https://developers.cloudflare.com/fundamentals/api/reference/permissions/) |
| 41-A2 | extract: the verify endpoint returns `status` and, when set, `expires_on`; account-owned tokens have their own under `/accounts/{id}/tokens/verify` | [verify](https://developers.cloudflare.com/api/resources/user/subresources/tokens/methods/verify/) |
| 41-A2 | extract: the address filter of a token is **not** applied to verify, so the TXT test is needed | [restrict tokens](https://developers.cloudflare.com/fundamentals/api/how-to/restrict-tokens/) |
| 41-B1 | extract: a comment has at most 100 characters on Free and 500 on paid plans; ours has 41 | [record attributes](https://developers.cloudflare.com/dns/manage-dns-records/reference/record-attributes/) |
| 41-C1 | a DNS wildcard answers for all levels below it, but not for a name that has a record of its own | [wildcard records](https://developers.cloudflare.com/dns/manage-dns-records/reference/wildcard-dns-records/) |
| 41-B1 | extract: TXT content is made of quoted strings of up to 255 bytes | [create a record](https://developers.cloudflare.com/api/resources/dns/subresources/records/methods/create/) |
| 41-C4 | wildcards only by DNS-01; several TXT values under one name are allowed, a wildcard and its base being the example | [challenge types](https://letsencrypt.org/docs/challenge-types/) |
| 41-C4 | a CAA record can bind issuing to one account (`accounturi`) and to one kind of check | [CAA](https://letsencrypt.org/docs/caa/) |
| 41-C4 | extract: reuse of a passed check: 30 days, 10 from 2027-02-10, 7 hours from 2028-02-16 | [64 days](https://letsencrypt.org/2026/10/07/64-day-certs), [45 days](https://letsencrypt.org/2025/12/02/from-90-to-45) |
| 41-D1 | **a Worker that calls an address not proxied by Cloudflare can set any `CF-Connecting-IP`**; one that calls a proxied name of another zone arrives with `2a06:98c0:3600::103`; one of the same zone can change it through `x-real-ip`. `CF-Worker` names the Worker's zone | [headers](https://developers.cloudflare.com/fundamentals/reference/http-headers/) |
| 41-D1 | a connection from Cloudflare's ranges does not prove that the request passed the zone; origin pulls with an own certificate do, on every plan, but not with the shared one, and only if the origin demands it. They do not exist for tunnels, whose connection is authenticated | [origin pulls](https://developers.cloudflare.com/ssl/origin-configuration/authenticated-origin-pull/) |
| 41-D1 | what "Remove visitor IP headers" and Pseudo IPv4 do to the header | [managed transforms](https://developers.cloudflare.com/rules/transform/managed-transforms/reference/), [Pseudo IPv4](https://developers.cloudflare.com/network/pseudo-ipv4/) |
| 41-D1 | `CF-IPCountry` comes only with IP Geolocation or the location headers switched on. `Cf-Ray` ends in a place code that can differ from the one the visitor sees | [headers](https://developers.cloudflare.com/fundamentals/reference/http-headers/) |
| 41-D1 | extract: overriding `Host` in a rule is for Enterprise only | [origin rules](https://developers.cloudflare.com/rules/origin-rules/) |
| 41-E0 | `X-Forwarded-Proto` carries the visitor's scheme; a visitor's own value is overwritten | [headers](https://developers.cloudflare.com/fundamentals/reference/http-headers/) |
| 41-E1 | extract: `config_src: "local"`; the `tunnel_secret` has at least 32 bytes in base64 (that part also in [tunnel permissions](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/configure-tunnels/remote-tunnel-permissions/)) | [create a tunnel](https://developers.cloudflare.com/api/resources/zero_trust/subresources/tunnels/subresources/cloudflared/methods/create/) |
| 41-E1 | `service: unix:/path`; the last rule must be a catch-all; private traffic needs only a route in the account, with no local switch | [configuration file](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/do-more-with-tunnels/local-management/configuration-file/) |
| 41-E1 | port 7844, UDP and TCP, is needed; 443 is optional and only for updates and extras | [firewall](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/configure-tunnels/tunnel-with-firewall/) |
| 41-E1 | extract: in a container the metrics listen on `0.0.0.0` unless `--metrics` says otherwise | [metrics](https://developers.cloudflare.com/tunnel/monitoring) |
| 41-E4 | extract: a batch call is one transaction, deletes first; what resolvers see still changes at different moments | [batch](https://developers.cloudflare.com/dns/manage-dns-records/how-to/batch-record-changes/) |
| 41-E4 | a CNAME to another Cloudflare account is prohibited, error 1014 | [proxy status](https://developers.cloudflare.com/dns/proxy-status/) |

### Not settled by the documentation

| Step | Fact | How it is settled | Until then, or if it is wrong |
|---|---|---|---|
| 41-A2 | `GET /zones` lists every zone the token can **edit**, and returns the account id with Zone Read | **real zone** | the refusal of wide tokens says "can see" and claims no more |
| 41-A2 | Zone Settings Read is enough for the SSL mode | **real zone** | "SSL mode not checked" |
| 41-B1 | how AAAA content comes back (short or long IPv6 form) | **real zone** | compared as an address, never as text |
| 41-B3 | HTTP-01 behind the proxy with "Always Use HTTPS", first certificate and renewal | **real zone**; Let's Encrypt's side and Caddy's code are known (B) | the form warns |
| 41-C4 | what Cloudflare answers to an identical TXT record | **real zone** | nothing depends on it: ServerDock looks first |
| 41-D1 | Cloudflare overwrites or removes a visitor's own `CF-Connecting-IP`, `CF-IPCountry` and `Cf-Ray` on every plan. For the country the documentation says nothing when the setting is off | **real zone** | the address is a claim anyway (rule 1); the country may be shown, but plan 0040 takes no decision from it |
| 41-D1 | which `Host` a Worker of another zone can send straight to our address, and whether it can remove or change `CF-Worker` | **real zone** | assumed: any `Host`, and yes. The `CF-Worker` check stays, but is not called a protection |
| 41-D1 | whether a Worker's `connect()` really leaves from outside Cloudflare's published ranges, as an extract of [TCP sockets](https://developers.cloudflare.com/workers/runtime-apis/tcp-sockets/) says | **real zone** | nothing depends on it: from outside it is Direct with its own address, from inside it is a claim like any other |
| 41-E1 | `tunnel ready` in the pinned image, its exit code, and that it honours `--metrics` | the pinned image | use the `/ready` address through a small exec, or E stops until the design is changed |
| 41-E1 | a private route and a pushed configuration really reach the host's network, and the guide's rules stop it | the pinned image with **a real account** | the warning on the form stays as it is |

**What needs a real Cloudflare account** (a script in `docs/guides/cloudflare.md`, one run with a test zone): the rows marked so above, and also that a comment comes back as written, error 526 and the redirect loop, the address filter, an established tunnel with its `CF-Connecting-IP` and its memory under traffic, and a foreign CNAME to the tunnel. Until somebody has run it, the guide and the changelog say "not yet tested against a real account".

## Steps, each with its test

1. **41-S.** The migration, sealed columns, shared fields, ops, capabilities, stubs, wiring, and all lines in the six shared proxy files. Before it: the base measurements (S2, S4). *Test: the SQL on a scratch database after 0001 to 0022 plus the 0023 and 0024 of the other plans, once empty and once filled with domains of every kind; every CHECK and trigger with one good and one bad row; a service deleted by cascade queues its records; a reset with both new sealed columns filled; an agent with the stubs announces neither `dns01/1` nor `tunnel/1`; golden files, leak test and every existing proxy test unchanged. One size test, shared with plan 0040, encodes the largest allowed `proxy_apply` with the fields of both plans; it fits that op's own line limit of 256 KiB, not the 64 KiB of the other ops.*
2. **41-A1** the client and the fake API. *Test: 401, 403, 429 with `Retry-After`, 5xx, timeout, redirect, oversized answer; no Cloudflare text in any error.* **41-A2** zone actions, states, alerts, resume. *Test: each refusal; a token for two zones; the test record that cannot be deleted; the policy rows.* **41-A3** the hold and the reset. *Test: a crash at each point of a restore; every write refused under the hold; a reset with **every** `AppColumns()` entry seeded, plus a wildcard upload, leaves no ciphertext and makes a new key.*
3. **41-B1** ownership, create, adopt, delete. *Test: the invariant test below; a crash between Cloudflare's answer and the stored id, then the domain removed: the record is found and deleted, and an unreadable zone keeps the row.* **41-B2** addresses, Fix it, the check for remote servers. *Test: each row of the "what a read can find" table.* **41-B3** proxied and the SSL findings. *Test: on and off for exact names and wildcards, here and on an enrolled server, with and without a zone; marking without a zone changes no record and no challenge, and is refused when DNS does not answer with Cloudflare; `CheckEdgeChange` is called inside the transaction by `domains.dns_set`, `domains.add` and `domains.move` (41-E4 tests `domains.set_via`), and its refusal leaves nothing changed.* **41-B4** removal, `keep_dns`, re-adding, the daily run, revoke and re-enroll. *Test: re-add at each state; the sweep against a name added in between; the revoke alert ends with the last record.*
4. **41-C1** names, the store, the lookup. *Test: the caller table; the routing table on both listeners with hidden, failing, tunnel and `moving` rows; a new block row takes effect without a load; a redirect to a name only the wildcard serves is refused; fuzzing of `ParseDomainName`. `domains.add` still refuses a star.* **41-C2** (after 40-A) wildcards opened in `domains.add`, policies, the two certificate questions, tunnel names out of all six places, the one conversion. *Test: a handshake per policy pair; boot part equals first apply; `TestWildcardHandshakeNeverOrders`; both upload tests above; each new kind of name alone gives state version 3.* **41-C3** the DNS-01 module here. *Test: Pebble.* **41-C4** `dns01_next`, the lease, the hub's checks, the trust rules. *Test: Pebble through an agent; a hostile agent that answers at once, forever; hub restart in mid-order; a lost answer; agent upgrade while the call is parked; both orders of the panel rule and of the list of names on other servers, each with a name one and three labels below B.* **41-C5** failures on the page, the daily check of all servers. *Test: each code; a renewal that fails on another server raises the alert.*
   - **41-C4, from the 41-S security review:** `syncDNS01` gets the sync's lease, which is released when the sync returns, so the DNS-01 loop takes its own lease.
5. **41-D1** `Visitor` with the own proxy, `StripForged`, `cfranges`, the site logins. *Test: the tables of D; every header forged, doubled and damaged on each way in, a public port included; **the upgrade test with a loopback, a private and an own-address peer, whose app still gets every header**; `BenchmarkVisitor` and 0 allocations for a direct request; Pseudo IPv4 and a removed visitor header; site logins: Undeclared as before the upgrade, Unknown never answered from memory and never locking out another app, **a new claimed address on every try stops at the domain's 100** while remembered passwords go on; **5,000 claimed addresses** afterwards lift neither that count nor the wait of a Direct visitor; with the domain full, guesses from a remembered address stop at 200; a public address of the attacker's choice with a foreign `CF-Worker`, or with two such lines, gives Unknown.*
6. **41-E0** the socket server. *Test: names of each `via`; the panel's name; `X-Forwarded-*`; `TestAppTickerCountsPerState` with the tunnel states (at most 4); reboot of an agent with the hub away.* **41-E1** measure and pin cloudflared, at rest **and under load**, set its final limits, and settle the open rows above. *Test: the numbers, written here.* **41-E2** the container and `ensure`. *Test, with real Docker: a crash at each point, two containers, none, a wrong hash, a new pin; limits, user and mount; another container cannot reach the socket; uninstall; the Docker page; doctor and the bundle.* **41-E3** create, remove, status. *Test: the fake API; the account token in no log, job or audit row.* **41-E4** the CNAME and `domains.set_via`. *Test: a failure and a crash at each step, both ways, for an exact name and a wildcard; the fake API runs a batch as one transaction; a name is never without a record at the end.* **41-E5** enrolled servers. *Test: agent integration; re-enrollment never gets the old secret.*
   - **41-E1, measured on 2026-12-23** (4 cores, Docker 29.10, amd64). Pinned: cloudflared 2026.12.2, `sha256:1984c699f48667554b8249e4f4953bf3d217ec20a9f6974a3770fb79712087e4` (multi-arch index with linux/amd64 and linux/arm64), 99.4 MB on disk. **Only without a connection**, since no Cloudflare account and no tunnel host was reachable: the container as ServerDock makes it, given an edge address that nothing answers, over 34 minutes: memory 15.5 to 17.7 MiB (`docker stats`), cgroup peak 26.8 MiB, resident 37 to 39 MiB with shared pages, CPU 1.24 s in all (0.06 % of one core), 7 processes, never throttled or restarted, open-file limit 20,000 (the daemon's default). On arm64 nothing was run. **Not measured, and waiting for a real account:** memory and CPU of a connected tunnel at rest, under 200 connections and a 1 GB download, and the text shown for a tunnel deleted at Cloudflare. So **the limits stay provisional**, and the form says "Memory: not measured".
   - **41-E1, from the 41-S security review:** the agent validates the tunnel id, account and secret in `tunnel_apply` (`agentops/tunnel.go`), and `ensureTunnel` takes its own lease.
7. **41-F1** Settings › DNS. **41-F2** the domain pages. **41-F3** the tunnel card and the Revoke dialog. *Test: Playwright with axe on all layouts, each with a failure.*
8. Merge; regenerate `openapi.json`, `api-types.ts` and the size file once. Measure and record here.
9. Reviews and fixes. Then `docs/guides/cloudflare.md`, `security.md`, `architecture.md` (the container exception, the background rows of Budgets, "What reloads the proxy"), `features.md`, `roadmap.md`, changelog, ADR.

**Used by several steps:**

- **The fake Cloudflare API** (`internal/cloudflare/cftest`, an HTTP server in the test process): zones, records with comments, settings, tunnels, and every failure of 41-A1. The **invariant test** runs random sequences of actions, crashes, re-adds and a restored second install against a zone with foreign records, and checks that no foreign record ever changed and that the second install changed nothing at all.
- **Pebble with challtestsrv** (the existing CI job): the fake API writes its TXT records there. certmagic's zone lookup needs a resolver setting for this; it is reachable only from tests.
- **By hand on a 1 GB VPS:** idle memory with everything off, with a wildcard, with the tunnel; a reboot with the tunnel on; the agent's total with plan 0040.

## Risks

| Risk | Answer |
|---|---|
| The tunnel opens the server's network to the Cloudflare account | said on the form; opt-in; question 2 |
| cloudflared needs more memory than assumed, or cannot be measured | 41-E1 first, also under load; its cap is set from the result; "not measured" is shown |
| An enrolled server is at its memory tripwire before anything is switched on | the base is measured first, then after each plan; reported, not hidden by raising the line |
| Cloudflare's API differs from the documents | the table above and the script, before the roadmap lines are ticked |
| The DNS-01 op widens what an agent can ask | the hub checks every request against its own database; security review before it is built |
| Three plans touch the same proxy files | the order above, one owner per file |
| Track 41-C is large | five steps; 41-C1 and 41-C2 are useful alone |

## Questions only the maintainer can answer

| # | Question | Recommended |
|---|---|---|
| 1 | Can somebody run the check script with a real Cloudflare account and a test zone before the lines are ticked? | Yes; until then they are marked "built, not tested against a real account" |
| 2 | Is one opt-in container per server acceptable, **although everyone who can manage tunnels in that Cloudflare account can then reach the server's network**? | Yes, with the warning on the form. If not, E is left out and the roadmap line stays open |
| 3 | Should the panel itself be reachable through a tunnel? | No, not in Phase 2 |

Settled in the review round, and open to objection: a token that can see several zones is refused; DNS-01 on an enrolled server follows the rules in C; a service's own DNS records are deleted with it unless `keep_dns` is set.

## Where each must-fix finding went

R: reviewer, S: security, Y: systems, FP: footprint, 40: the reviews of plan 0040, M: a decision of the main session.

| Finding | Section |
|---|---|
| R1 policy order, R2 connection policies, R3 port 80 | C, Certificates |
| R4 callers that meet a wildcard | C, Names |
| R5, S9 exact names block the wildcard; `via` after the lookup | C, Which name gets a request |
| R6, S2 trust on enrolled servers | C, DNS-01 on an enrolled server |
| R7, Y9 failures on the page and in the daily check | C, Failures that reach the page |
| R8 forwarded headers | D, `X-Forwarded-*` for the app |
| R9, S3, S4 the `Visitor` contract | D |
| R10, S8, Y3 life cycle of a record | B; Data model (trigger, states) |
| R11 tunnel names and certificates | C, Certificates |
| R12, Y10 life of the tunnel container | E, Who owns its life; The container |
| R13 tracks and owners | Tracks |
| R14, S1 permissions | Permissions |
| R15 measuring cloudflared | Budgets; step 41-E1 |
| S5 reach into the server's network | E, What the admin must accept; question 2 |
| S6, Y5 `admin reset` | Data model; step 41-A3 |
| S7, Y4 a restored copy | A, The restore hold |
| S10, Y1, Y2 the DNS-01 op | C, How the DNS check runs; Enrolled servers |
| S11 certificates outlive trust | C, DNS-01 on an enrolled server; Security notes |
| Y6 migration number | header and Tracks: 0025 stays, the four files land in order |
| Y7 budget and pause | C, Failures that reach the page; A (resume) |
| Y8 fields lost at start | C, Certificates |
| Y11 `moving` | E, DNS and moving a name; Data model |
| FP8 one more ticker; the 15-minute clean-up without a timer | Budgets; C, How the DNS check runs; step 41-E0 |
| FP9 budget and benchmark for `Visitor()` | D, Cost; step 41-D1 |
| FP12 cloudflared under load, `GOMEMLIMIT`, log limits, idle CPU | E, The container; Budgets; step 41-E1 |
| 40: shared lines in one step, one version function, track prefix, no fallback | Tracks; C, Certificates |
| 40: the interface, the own proxy, one call per request | D |
| 40: proxied without a zone | B, Proxied; Permissions |
| 40: Unknown and site logins | D, rule 4 (Undeclared stays as today, with the reason) |
| M: headers at the upgrade | D, Cloudflare's own headers towards the app; Upgrade; step 41-D1 |
| M: a claim never satisfies an allowlist; `CheckEdgeChange` | D, rule 2; steps 41-B3 and 41-E4 |
| M: a stranger's Worker can claim any address | D, rules 1 and 4; Security notes |
| M: 40-S and 40-A in the order; who writes the version function | Tracks, Order across the plans; C, Certificates |
| Second security review: 1 logins, 2 the Worker's address, 3 depth of the trust rule, 4 a record without an id, 5 policy gaps | D, rule 4; D, "Usable"; C, DNS-01 on an enrolled server; B, what a read can find; Permissions and D, rule 2 |
| Second reviewer's round: 1 where the counts live, 2 files without an owner | D, rule 4; Tracks, step 41-S |
