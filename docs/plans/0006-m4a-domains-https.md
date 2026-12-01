# Plan 0006 — Phase 1 M4a: domains and automatic HTTPS

**Status:** DRAFT, for `reviewer` approval with `security` (required), `systems` (required) and `footprint` sign-off. Not approved, and not confirmed by the maintainer.

**Author:** planner (AI) · **Date:** 2026-12-01

**Roadmap:** Phase 1, milestone M4a of [plan 0002](0002-phase-1-mvp-solo.md) (run order 5; part of the **early usable version** with M3a, M3b and M7a, plan 0002 Revision 1). It serves these roadmap items:
- "Domains with automatic HTTPS (embedded Caddy) and actionable diagnostics; TLS problems never take a running app down": all of it.
- "Bring-your-own certificate per domain (e.g. Cloudflare Origin CA for Full (strict))": all of it. **The maintainer pulled this forward from Phase 2 on 2026-12-01** (`docs/features.md` and `docs/roadmap.md` are updated in the same change as this plan).
- "IPv6 support": the ingress and diagnostics part (decision D17). IPv6 container networks stay open.
- "Accessible, phone-usable UI": the new screens.
- The `SD_FQDN` context variable that M3b leaves empty.

**How this plan was written.** The planner had no shell, so it could not create the `m4a-plan` branch or run `git show origin/phase-1-m3b:…`. It used the copy of plan 0005 in the main checkout (status APPROVED, 2026-11-28). **If the branch copy differs, step 1 reconciles this plan with it** (migration number, secretbox column list, `--forget-app-secrets`, the `SD_FQDN` hand-off).

**Binding inputs:**
- **Plan 0002:** phase-wide rules 1–11; the M4a section (listed in [Traceability](#traceability)); Revision 1 (milestone order, the two accepted risks); the footprint allocation (S2 ≤ 61 MB, S4 ≤ 46.9 MB) and the rule 3 written exception for Caddy's 10 s metrics ticker.
- **Plan 0004 (M3a):** the route lock, the `serverdock_app` handler and its table, "a deploy never reloads the proxy", bind isolation, k taken ports cost k + 1 loads.
- **Plan 0005 (M3b):** migration 0005, secretbox columns and AAD rules, `--forget-app-secrets` and `env_lost`, the hand-off "0006 sets `SD_FQDN`; domains are service settings, read at run time". M4a does not touch project networks, volumes or env.
- **ADRs:** [0004](../decisions/0004-embedded-caddy.md) with addendum A; [0008](../decisions/0008-footprint-gates.md); [0010](../decisions/0010-panel-tls-and-auth.md) (decision 2: the panel domain belongs to M4); [0011](../decisions/0011-footprint-ceiling.md); [0012](../decisions/0012-docker-client-and-op-protocol.md).
- **[`docs/security.md`](../security.md) Draft 4:** the A1 row "ACME on-demand abuse"; rule 12; gaps G5 (re-enrol TOTP) and G15 (the IP panel after M4); SEC6; the accepted risks "public panel domain with phishable sign-in until M4b" and "no out-of-band sign-in notice".
- **Code at `main` (3aff830):** `internal/agent/proxy/proxy.go` (`BuildConfig`, the panel server, `default_sni`/`fallback_sni` = `localhost`, `disable_storage_clean`, `disable_ocsp_stapling`), `app.go` (the port-keyed table), `applier.go`.

## Entry gate

1. **M3b is merged** (PR #15) with its CI bench numbers recorded. M4a uses its secretbox columns and migration 0005.
2. **This plan is approved by `reviewer`**, with sign-off from `security` (required) and `systems` (required).
3. **The maintainer has answered [QM4a-1 to QM4a-4](#questions-for-the-maintainer)** (each has a recommended answer that the design assumes).
4. Step 1 (the spike) finishes before any other step starts. Its findings are written into this plan as Revision 1 and reviewed. **A finding that breaks a decision stops the milestone until the plan is revised.**

## Goal

1. **A service can have domains.** Each domain serves the service's container port over HTTPS on `:443`, with HTTP/1.1 and HTTP/2.
2. **Certificates are automatic by default** (Let's Encrypt over ACME, HTTP-01 and TLS-ALPN-01), **or uploaded per domain** (a chain plus a private key, for example a Cloudflare Origin CA certificate).
3. **TLS problems never take a running app down.** A failed issuance, a rate limit, a bad domain, an expiring or replaced certificate: none of them stops another app, the panel, or this app's existing HTTPS.
4. **M3a's reload guarantees hold.** Deploys, rollbacks, restarts and certificate events never reload the proxy. Exposure changes (public ports, domains, the panel domain) reload it, as public ports already do.
5. **Diagnostics that say what to do.** DNS, reachability and certificate problems are shown in plain words with the fix; anything ServerDock cannot decide is shown as "unknown", never guessed.
6. **The panel can have its own domain**, with a trusted certificate, HSTS, the IP panel redirecting to it only while its certificate is valid, a break-glass to keep the IP panel, and a prompt to re-enrol TOTP (G5, G15).
7. **IPv6:** clients reach the panel and apps over IPv6; diagnostics check AAAA records.
8. **Footprint:** S2 ≤ 61 MB, S4 ≤ 46.9 MB, **no new timer of ours**, no new runtime dependency.

## Out of scope

- **Wildcard domains and DNS-01** (Phase 2). An uploaded wildcard certificate is allowed (D11), but each name is still added as its own domain.
- **Redirects, `www` ↔ apex redirects, basic auth, custom error pages, path routing** (Phase 2). Two names for one app are two domains.
- **Real client IPs behind Cloudflare** (`CF-Connecting-IP`, trusted proxies) and the "is anything bypassing the CDN" check (Phase 2, `features.md` §4). Apps see Cloudflare's address in `X-Forwarded-For`, and the UI says so.
- **Cloudflare Tunnel** (Phase 2).
- **HTTP/3** (no UDP listener, kept from M2).
- **IPv6 container networks and IPv6-only remote agents.** The app and project networks stay IPv4; Caddy proxies IPv6 clients to IPv4 containers (D17).
- **An internal CA for private names** (Phase 2). A hidden `--tls-issuer internal` flag exists for the bench and tests only (D9).
- **Certificates for IP addresses** (Let's Encrypt offers short-lived IP certificates; not used).
- **An uploaded certificate for the panel domain.** The panel domain uses ACME only in M4a.
- **Notifications for certificate problems** (M8). M4a shows them in the panel.
- **Domains on remote agents.** Every new op is `LocalOnly`.
- **Passkeys** (M4b, plan 0013). M4a records that the panel domain becomes the relying-party ID.

## Decisions

Each decision is numbered so reviews and later plans can cite it. Facts that the planner could not confirm from source are marked **"verify at step N"** and listed again in [step 1](#steps-each-one-pr-sized-in-order).

1. **D1. Certificate names are listed explicitly; no on-demand issuance.** ACME-sourced domains go into the tls app's `certificates.automate` list, generated from the database. There is no `on_demand` policy for issuance, so rule 12 ("on-demand TLS only for domains in our DB") holds trivially: Caddy asks a CA only for names an admin added. **This replaces ADR 0004's "on-demand TLS gated by our DB"**, recorded in ADR 0004 addendum B (step 1). Why: issuance and renewal start as soon as a domain is saved, not at a visitor's first handshake; diagnostics can show progress; no permission module is needed. The cost is that adding or removing a domain is a proxy reload (D3).

2. **D2. One HTTPS server for the panel and every domain; per-request answers come from the in-memory table.** `:443` can only be held by one Caddy server, so the panel server becomes the **HTTPS server**. Its routes:
   1. **Panel hosts** (IP literals, `localhost`, `--panel-host` names, the panel domain) → the `serverdock_panel` handler (the IP → domain redirect, D14) → the panel's existing `reverse_proxy` to the control-plane socket. HSTS is added only on the panel domain (D15).
   2. **Every other host** → the `serverdock_app` handler in **host mode** (looks the `Host` up in the table: upstream, static page, or 421 for an unknown name) → **one** app `reverse_proxy` dialing `{http.vars.sd_upstream}`.

   The public-port server (plain HTTP, one listener per public port, M3a) is unchanged; its handler stays in port mode. The table gains a host map beside the port map and is swapped atomically as one value, so a deploy switch updates a service's port and its domains together. **Unknown hosts are answered by Caddy with 421 and never reach the control plane** ("only the panel domain routes to the control plane", plan 0002).

3. **D3. What reloads the proxy.** The Caddy config depends only on things an admin changes deliberately; everything that changes by itself goes through the table or the certificate cache.

   | Change | Proxy effect |
   |---|---|
   | Deploy switch, rollback, redeploy, restart, maintenance page, "not running" | table swap, **no load** (M3a, unchanged) |
   | Certificate obtained, renewed, failed or expired | **nothing**: the handlers read validity from Caddy's certificate cache per request (D6) |
   | Uploading or replacing an uploaded certificate for a domain that already uses an upload | certificate-map swap, **no load** (D12; verify at step 1, fallback in D12) |
   | Moving a domain to another service | table swap, no load |
   | Keep-IP-panel toggle | table swap, no load |
   | Adding or removing a domain; switching a domain between automatic and uploaded | **one load** (the `automate` list or the certificate policy changes) |
   | Setting, changing or clearing the panel domain | one load |
   | ACME settings (email, staging) | one load |
   | Adding, changing or clearing a public port | one load (M3a, unchanged) |
   | "Try again now" on a failed certificate | one forced load (D10; verify at step 1) |

   A load that fails because of one new domain drops that domain and loads again, like a taken port: **k bad new domains cost at most k + 1 loads**, and the dropped domain gets `route_error`. Loads keep Revision 9's behaviour (a connection being opened at that instant can be closed before its request is read).

4. **D4. Per-route validation, and boot from the database.** The route generator validates each domain on its own (name rules D16, its service exists and has a container port, the name is unique and is not the panel's). A failing domain is **left out** with `route_error` and a reason; the rest load. **At boot the config is generated from the database minus failing routes**, never from a file (Caddy's `persist: false` stays). The first load at boot is the panel alone (as today); the second adds ports and domains.

5. **D5. Challenges: HTTP-01 on `:80` and TLS-ALPN-01 on `:443`, both on.** Caddy enables both by default and tries the other when one fails ([Caddy, Automatic HTTPS](https://caddyserver.com/docs/automatic-https): "requires port 80 … requires port 443 to be externally accessible"; [RFC 8555 §8.3](https://www.rfc-editor.org/rfc/rfc8555#section-8.3), [RFC 8737](https://www.rfc-editor.org/rfc/rfc8737)). TLS-ALPN-01 helps when a provider blocks port 80; HTTP-01 is the one that works through Cloudflare's proxy.
   - **`:80`** is answered by one handler, `serverdock_http`, in this order: the ACME HTTP-01 challenge (Caddy's own handling or, if Caddy does not do it on a server with `automatic_https` disabled, an explicit call to the tls app's `HandleHTTPChallenge`; **verify at step 1**); the diagnostics probe (D8); then the redirects (D6, D14); anything else 421. There is no `reverse_proxy` on `:80`, so plain HTTP never reaches an app through a domain.
   - TLS-ALPN-01 must work with our TLS connection policy (`default_sni`/`fallback_sni` = `localhost`); **verify at step 1**.
   - Non-standard ports (`--listen`, `--https-listen` other than 80/443, as behind Docker port mapping and in the Pebble tests): the external ports must still be 80 and 443 for a real CA; the plan sets the http app's `http_port`/`https_port` to the listen ports so Caddy treats them correctly (**verify at step 1**).

6. **D6. Certificate validity is read from Caddy's cache per request, not tracked by us.** The `:80` handler redirects an app domain to HTTPS **only while a currently valid certificate for that name is in the cache**; otherwise it serves a static 503 "HTTPS for this address is being set up" page with `Retry-After: 60` (QM4a-2). The same check drives the IP → panel-domain redirect (D14). The handlers get the tls app in `Provision` and call its cache lookup (an API such as `AllMatchingCertificates`; **verify at step 1** for Caddy v2.11.9). No timer, no copy of the state, and the answer is always the truth at that moment. Reads for the UI go through a `LocalOnly` op, `cert_status` (D13).

7. **D7. Certificate events update the database, synchronously, without a new goroutine.** A small `events.handlers.serverdock_certs` module (registered lazily, like the app handler) subscribes to the tls app's `cert_obtained` and `cert_failed` events only (never a per-handshake event). It calls a callback that writes `cert_obtained_at` or `cert_error_*` on the domain row with a 2 s bound, in certmagic's own goroutine; a failed write is logged and dropped (the next event or the next read corrects the UI). Event names, payload fields (error, renewal, remaining attempts) and that `Emit` runs handlers synchronously: **verify at step 1** (plan 0002 asked for this spike). Expiry alerts in M8 use these events and the daily housekeeping job, never a timer of ours.

8. **D8. DNS pre-checks run only on demand, in the control plane, and say "unknown" when they cannot decide.** `domains.check` (also run by the Add form before saving) does:
   1. resolve A and AAAA with the host's resolver (5 s, "as seen by this server");
   2. compare each address with the host's interface addresses;
   3. for each address not on an interface: send `GET http://<addr>/.well-known/serverdock/probe/<nonce>` with `Host: <name>` (port 80, 2 s, no redirects, no proxy, 256 bytes read). The `:80` handler answers any probe with `HMAC-SHA256(k, nonce|host)`, where `k` is random per process and lives only in memory. A matching answer proves the address reaches this server (also through NAT or a proxy that forwards port 80). The dialer refuses loopback, link-local, metadata, multicast and unspecified addresses; private ranges are allowed (homelab LANs), because the request carries only a nonce and nothing from the response is shown;
   4. an address in Cloudflare's published ranges (an embedded, dated list from [cloudflare.com/ips](https://www.cloudflare.com/ips/), about 22 prefixes) is reported as "behind Cloudflare's proxy";
   5. CAA records, if a DNS library is already linked (certmagic is expected to link `github.com/miekg/dns`; **verify at step 1**); otherwise CAA problems are reported only from the ACME error.

   A server that cannot reach its own public address (no hairpin NAT) gets "unknown", with words saying so. **ServerDock cannot test from inside whether a cloud firewall lets the internet reach ports 80 and 443**; the copy says that plainly, and an ACME connection error later names the firewall.

9. **D9. CA choice: Let's Encrypt only, staging as a switch, other directories by console flag.**
   - Default issuer: one ACME issuer, Let's Encrypt production. **No ZeroSSL fallback** (Caddy's default adds it), so behaviour and diagnostics are predictable.
   - Settings › HTTPS has an optional contact email and a **"Use Let's Encrypt staging (test certificates, not trusted by browsers)"** switch. Let's Encrypt no longer sends expiry emails ([ended 4 June 2025](https://letsencrypt.org/2025/06/26/expiration-notification-service-has-ended.html)), so the email is optional and the copy does not promise reminders.
   - Console flags: `--acme-directory URL` (another ACME CA), `--acme-ca-root FILE` (PEM roots trusted **only** for the ACME directory, for Pebble and private CAs), and the hidden `--tls-issuer internal` (Caddy's internal issuer with `install_trust: false`, for the bench's S2-loaded scenario and tests only; its extra timers, if any, are measured at step 1).
   - **Rate limits** ([Let's Encrypt](https://letsencrypt.org/docs/rate-limits/)): 50 certificates per registered domain per 7 days; **5 per exact set of names per 7 days**; **5 authorization failures per name per account per hour**; 300 new orders per account per 3 hours; 10 new accounts per IP per 3 hours. Caddy issues one certificate per name. ServerDock therefore **keeps certificates in storage when a domain is removed**, so removing and re-adding a name reuses the stored certificate instead of ordering a new one (test in step 11). When Caddy retries Let's Encrypt after a failure it tries staging first ([Caddy docs](https://caddyserver.com/docs/automatic-https): "During retries with Let's Encrypt, Caddy switches to their staging environment"), and backs off up to a day between attempts for up to 30 days. Whether this also applies to a custom directory: **verify at step 1**.
   - **Certificate lifetimes are getting shorter.** Let's Encrypt plans 64-day certificates from 10 February 2027 and 45-day certificates from 16 February 2028 ([announcement](https://letsencrypt.org/2025/12/02/from-90-to-45.html)). certmagic renews by remaining lifetime and ARI, so nothing changes in ServerDock; "expiring soon" thresholds for ACME certificates are relative to lifetime (D10), not fixed days.
   - OCSP stapling stays disabled (`disable_ocsp_stapling`, as today).

10. **D10. Certificate states, retries and "needs attention".** A domain's certificate is shown as one of: **● Secure** (a valid certificate is served), **… Setting up HTTPS** (no certificate yet, no failure), **▲ Needs action** (the last attempt failed, or less than a sixth of the lifetime is left and a renewal failed, or an uploaded certificate is within 14 days of expiry), **✕ Expired**, **◌ Unknown** (the agent did not answer). The Overview "Needs attention" list shows every ▲ and ✕ from M4a (plan 0002, security Revision 1).
    - **"Try again now"** (for a failed ACME certificate) forces a reload so Caddy starts a fresh attempt. It is limited to once per minute per domain and refused while the last error was a rate limit, until its retry time. Whether a forced reload resets certmagic's back-off and what it does to an attempt in progress: **verify at step 1**; if it does not, the button is dropped and the copy says "ServerDock retries automatically; next attempt about <time>".

11. **D11. Bring-your-own certificate per domain (maintainer decision 2026-12-01).** Each app domain has one **certificate source**: **automatic** (ACME, the default) or **uploaded** (a chain plus a private key). The main use is a **Cloudflare Origin CA certificate** behind Cloudflare in "Full (strict)" mode.
    - **Storage.** The chain is stored as text (it is public). The private key is sealed with M3b's secretbox under the master key, AAD `domain_certificates/<domain name>/key` (domain names are never edited, so the AAD has no row id). **The key is never returned, logged, shown again or sent to MCP; there is no reveal**, only replace or switch back to automatic. Upload, replace and switch are audited (the key field is tagged `sd:"secret"`, so audit rows never hold it). `secretbox.Columns()` gains the column; M3b's `--forget-app-secrets` also deletes uploaded keys and flags those domains `cert_key_lost` (they then serve the fallback leaf until a new upload or a switch to automatic; nothing switches to ACME by itself).
    - **Validation at upload** (control plane, before anything is stored; every refusal names the problem in plain words):
      - **size:** chain ≤ 32 KiB, key ≤ 16 KiB, at most 5 certificates;
      - **PEM only:** `CERTIFICATE` blocks in the chain; one `PRIVATE KEY`, `RSA PRIVATE KEY` or `EC PRIVATE KEY` block; anything else (including encrypted keys, `Proc-Type: 4,ENCRYPTED`, or non-whitespace text between blocks) is refused with "upload the key without a passphrase";
      - **the key matches the leaf** (`tls.X509KeyPair`);
      - **the leaf covers the domain**, using `x509.Certificate.VerifyHostname` (a wildcard covers exactly one label: `*.example.com` covers `shop.example.com`, not `example.com` or `a.b.example.com`);
      - **dates:** not yet valid more than 5 minutes ahead is refused; expired is refused; fewer than 14 days left is accepted with a warning;
      - **chain order:** the leaf (the certificate that matches the key) must come first; if it is elsewhere, the chain is reordered and the user is told; each certificate must be signed by the next one when the next one is present (`CheckSignatureFrom`). The chain is **not** checked against system roots, because Origin CA certificates are not in them;
      - **strength:** RSA 2048–8192 bits, or ECDSA P-256/P-384; DSA, Ed25519 and other key types are refused; a leaf signed with SHA-1 or MD5 is refused; the leaf must not be a CA certificate, and its extended key usage must include server authentication or be absent.
    - **Cloudflare Origin CA certificates** are recognised by their issuer (organisation and common name; the exact strings are **verified at step 3** against a real Origin certificate) and stored as `cloudflare_origin`. Cloudflare says these certificates only protect traffic between Cloudflare and the origin, and visitors see errors if the proxy is paused or off ([Cloudflare, Origin CA](https://developers.cloudflare.com/ssl/origin-configuration/origin-ca/)). The UI says so before the upload and on the domain page (copy in [UI](#ui-spa)).
    - **Lifecycle.** Expiry is computed when read (no timer): **30 days** left shows ◇ "Expires in N days" on the domain; **14 days** adds ▲ to Overview "Needs attention"; **3 days** makes it urgent (first in the list, "Expires in 2 days, replace it now"); expired is ✕. Cloudflare sends no expiry notices for Origin certificates (same source), so these warnings matter. M8 sends notifications at the same thresholds from the daily housekeeping job (note to plan 0011). **An expired uploaded certificate keeps being served** (nothing better exists, and switching to ACME by itself would surprise the user); the UI says what to do.
    - **Source of truth:** an uploaded certificate is never sent to a CA, never renewed by ServerDock, and never in Caddy's `automate` list.

12. **D12. How an uploaded certificate reaches Caddy: a certificate-manager module reading an in-memory map, never the JSON config.**
    - **Preferred:** a small `tls.get_certificate.serverdock` module reads one `atomic.Pointer` to an immutable map `name → *tls.Certificate`, in the agent process. One automation policy lists the uploaded names as subjects with this manager and a deny-all permission module (`tls.permission.serverdock_deny`), so Caddy can never use on-demand issuance for them (rule 12). **Replacing a certificate is one pointer swap: no reload, and new handshakes get the new certificate while open connections keep the old one, so no request is dropped.** The private key never appears in the Caddy JSON config, so it cannot reach a config log. Caddy's documentation for `get_certificate` managers says little; whether a manager implies on-demand mode, whether the result is cached, and the order versus the certificate cache: **verify at step 1** from the source.
    - **Fallback, if step 1 shows the manager path is unsuitable:** the uploaded certificates are loaded with `load_pem` in the tls app, which makes an upload or replace a reload (one load, the same class as adding a domain), and the key is in the in-memory config. The fallback then also needs a test that Caddy never logs the config at any level we use, and `security` re-reviews this decision.
    - **Switching sources.** Automatic → uploaded and uploaded → automatic are one load each (the name moves between policies). During the switch to automatic, visitors get the fallback leaf until Let's Encrypt issues (seconds when DNS is right); the dialog says so. That a name removed from `automate` stops being served from the managed cache, so the uploaded certificate takes over: **verify at step 1**.
    - The agent receives certificates through `tls_cert_put` / `tls_cert_drop` (D13), one per request, so a request line stays under the 64 KiB cap.

13. **D13. Agent ops (all `LocalOnly`, op protocol v1, strict decode, capped results).**

    | Op | Args | Result | Rules |
    |---|---|---|---|
    | `proxy_apply` (changed) | adds `domains: [{host, upstream \| static}]`, `panel: {domain?, keep_ip}`, `acme: {directory, email?, staging, ca_root_file?, issuer}`, `uploaded: [host]` | adds `failed_domains` | hosts canonical A-labels (D16); at most 200 domains; upstreams as in M3a (IPv4 in `meta.app_subnet`); the remote agent never builds an app server or HTTPS domain routes (golden test unchanged) |
    | `cert_status` | `hosts` (≤ 200) | per host: `source`, `not_before`, `not_after`, `issuer`, `sha256` | public data only; read from the cache and the upload map |
    | `tls_cert_put` | `host`, `chain_pem`, `key_pem` | `{sha256}` | re-parsed with the same checks as D11 in the agent; `key_pem` never echoed, logged or put in an error; the request is ≤ 64 KiB (`TestWorstCaseCertPutFitsTheRequestLine`) |
    | `tls_cert_drop` | `host` | `{}` | |
    | `tls_cert_list` | — | `[{host, sha256}]` | for the resync at boot |

    At boot, after the second load, the control plane decrypts each uploaded key and sends `tls_cert_put` for every uploaded domain, then compares `tls_cert_list`.

14. **D14. The panel domain.**
    - **Setting it** is `panel.set_domain` (admin, **Sensitive**: fresh 2FA, tokens denied, `SessionOnly`). The Add flow runs the DNS check first and shows the result. Saving adds the name to the control plane's Host and Origin allowlists at once (G8), adds it to the `automate` list and the panel route (one load), and starts issuance.
    - **The IP → domain redirect** happens **only while the panel domain's certificate is valid** (D6) and keep-IP is off. When the certificate is missing or expired, the IP panel answers again instead of redirecting to a broken page (plan 0002, security Revision 1). It applies to `GET` and `HEAD` requests for public IP literals and `--panel-host` names, on `:443` and `:80` (`308` to `https://<domain><uri>`). **Not redirected** (QM4a-3): `localhost`, `127.0.0.1` and `::1` (SSH-tunnel access, which the early-use guide recommends), and `/api/` requests (scripts using an API token keep working on the IP; HTTP clients drop `Authorization` on a cross-host redirect).
    - **Break-glass, two ways, both audited:** a Settings switch "Keep the panel working on the IP address" (`panel.set_keep_ip`, Sensitive), and the server flag **`--panel-keep-ip`** for an admin who cannot reach the panel at all (edit the unit, restart). The flag is not a new subcommand, so plan 0002's CLI list is unchanged. At start, when the flag's value differs from the last start, the server writes an audit row through the system invoker ("IP panel redirect turned off by --panel-keep-ip") and logs it.
    - **Sessions** are host-scoped `__Host-` cookies, so the first visit to the domain needs a new sign-in; the UI says so before the change.
    - **TOTP re-enrol prompt (G5).** When the panel domain first has a valid certificate (seen on a `cert_obtained` event for it, or lazily on the first `panel.status` read that finds one), `meta.totp_reenrol = pending`. Settings › Security and Overview show "Your authenticator was set up over a self-signed connection. Set it up again now that the panel has a trusted certificate", linking to M2's change-authenticator flow. A TOTP change after that time clears it; "Dismiss" clears it and is audited.
    - **Passkeys (M4b).** The panel domain becomes the WebAuthn relying-party ID in M4b; changing it later invalidates passkeys. M4a's change dialog already says "Changing this later will sign you out everywhere and, once passkeys exist, remove them".
    - **The panel domain must not be** an app domain, one of `--panel-host`, an IP literal, or a reserved name (D16).
    - **Panel behind Cloudflare's proxy:** warned against, not refused (QM4a-4). ServerDock does not trust Cloudflare's client-IP headers in Phase 1, so every sign-in through Cloudflare looks like it comes from a few Cloudflare addresses, and an attacker's failed attempts slow sign-in for everyone behind the same edge. The copy recommends "DNS only" (grey cloud) for the panel.

15. **D15. HSTS on the panel domain only, without `includeSubDomains` or `preload`.** A `headers` handler in the panel route adds `Strict-Transport-Security: max-age=31536000` (QM4a-1) **only when `Host` is the panel domain**. Browsers ignore HSTS received over a connection with certificate errors ([RFC 6797 §8.1](https://www.rfc-editor.org/rfc/rfc6797#section-8.1)), so it is safe to send before the certificate is valid. App domains get no HSTS from ServerDock; apps decide.

16. **D16. Domain name rules (fuzzed).** Input is trimmed, one trailing dot is removed, and the name is converted with IDNA (UTS 46, lookup profile) to its ASCII form, lowercased. Then: total length ≤ 253; labels 1–63 of letters, digits and hyphens, not starting or ending with a hyphen; at least two labels; the last label not all digits; no IP literal; no `*`; not `localhost` and not under the special-use suffixes `.localhost`, `.local`, `.internal`, `.test`, `.example`, `.invalid`, `.onion`, `.home.arpa`. Public-suffix-only names (for example `co.uk`) are not checked here (the public suffix list is large); the CA refuses them and the error is shown. The UI shows the Unicode form and, when it differs, the ASCII form next to it (homograph awareness). The IDNA package must already be linked (`golang.org/x/net/idna`, expected through Caddy; **verify at step 1**), otherwise rule 4 of plan 0002 applies. At most **10 domains per service** and **200 in total** (planner defaults).

17. **D17. IPv6: dual-stack ingress, IPv4 containers.** Caddy's `:80` and `:443` listeners already accept IPv6 (Go listens on both families for `":443"` on Linux; a test pins it). Upstreams stay IPv4 container addresses. Diagnostics check AAAA records, and a wrong AAAA record is a named problem, because **Let's Encrypt prefers IPv6 when a name has an AAAA record and falls back to IPv4 only on a network-level failure of the first HTTP-01 request** ([Let's Encrypt, IPv6 support](https://letsencrypt.org/docs/ipv6-support/)). The Settings › HTTPS page lists the host's public IPv4 and IPv6 interface addresses to put in DNS. Container networks with IPv6 change the exposure rules (research 06) and stay out of scope.

18. **D18. Cloudflare and other proxies in front of a domain.**
    - **Automatic HTTPS through Cloudflare's proxy works with HTTP-01**; TLS-ALPN-01 cannot (Cloudflare terminates TLS). Community reports say some Cloudflare settings (WAF rules, Bot Fight Mode, cache rules on the challenge path) can break HTTP-01, and that "Always Use HTTPS" is usually fine because Let's Encrypt follows redirects ([Let's Encrypt community](https://community.letsencrypt.org/t/fyi-for-github-pages-or-vercel-netlify-with-cloudflare/231054), [Cloudflare community](https://community.cloudflare.com/t/let-lets-encrypt-bot-bypass-always-use-https/200274)); these are anecdotal, so the copy names them as things to check, and the exact Cloudflare behaviour is **verified at step 11 on a real zone** (manual check).
    - **Diagnostics** report: "behind Cloudflare's proxy" (D8); for a domain with an Origin certificate whose name resolves **not** to Cloudflare: "Browsers will reject this certificate" (grey cloud with an Origin certificate); for any domain: the certificate this server actually serves for the name (a local TLS handshake to `127.0.0.1:<https port>` with that SNI; subject, issuer, expiry, SHA-256, and whether it covers the name), so "proxied through Cloudflare but the served certificate doesn't cover this name" (Cloudflare shows error 526 in Full (strict)) is caught even if the cache and the database disagree.
    - **Other CDNs or proxies** show as "points to another server"; the copy says that if a proxy forwards port 80 to this server, the probe will still confirm it.

19. **D19. Storage and backup of certificate material.** Caddy's storage stays `DATA/caddy` (ACME account key, certificates, private keys, locks). `DATA/caddy` is added to `datadir.SecretPaths` (excluded from `doctor --bundle`, plan 0009) and to the state archive (plan 0010), so a restore does not re-order every certificate (rate limits). Uploaded certificates live in the database (keys sealed), so they are in the state archive already. certmagic's file modes are **verified at step 1** (expected 0600 files, 0700 directories; `DATA` is 0700 regardless). `disable_storage_clean` stays on (no daily cleaning timer); stored certificates of removed domains are kept on purpose (D9) and are small.

20. **D20. `SD_FQDN`.** The deploy's `check` stage sets `SD_FQDN` to the service's **primary domain** (its oldest app domain), read at run time as plan 0005 hands off. Adding or removing a domain does not redeploy; the Domains page says "Apps see the new SD_FQDN after the next deploy".

## Design

### Overview: the proxy after M4a

```
:80   server "main"   [serverdock_http]                       (no reverse_proxy)
        1 ACME HTTP-01 challenge
        2 /.well-known/serverdock/probe/<nonce>  -> HMAC(k, nonce|host)
        3 panel hosts (IP, localhost, --panel-host): GET/HEAD and panel cert valid and not keep-ip and not loopback
             -> 308 https://<panel domain><uri>   else -> 308 https://<host><port><uri>  (M2)
        4 panel domain / app domain: cert valid -> 308 https://<host><uri>; else 503 "being set up"
        5 anything else -> 421
:443  server "https"  TLS (managed certs by SNI; uploaded certs via the manager; else the panel leaf)
        route A: host in {IP literals, localhost, --panel-host, panel domain}
                 [headers: HSTS only for the panel domain] [serverdock_panel: IP->domain redirect] [reverse_proxy -> cp.sock]
        route B: any other host
                 [serverdock_app host mode: upstream | static | 421] [reverse_proxy {http.vars.sd_upstream}]
:<port> server "apps" (M3a, unchanged): [serverdock_app port mode] [reverse_proxy {http.vars.sd_upstream}]
tls app: load_files [panel leaf]; automate [ACME domains]; policies: ACME issuer for automated names,
         manager+deny-permission for uploaded names; disable_ocsp_stapling; disable_storage_clean
events app: cert_obtained, cert_failed -> serverdock_certs (callback, no goroutine)
```

- **Tickers.** Route B adds one `reverse_proxy` handler, so **one more 10 s Caddy upstream-health metrics ticker once at least one app domain exists** (Caddy starts one per `reverse_proxy` handler; ADR 0004 addendum A). Total app tickers: at most two (one for public ports, one for domains), however many services or domains. This **amends plan 0002 rule 3's written exception**, needs `footprint` sign-off, and is counted by `TestAtMostTwoAppTickers`. A single server for ports and domains is not possible: Caddy turns on TLS for every listener of a server that has TLS policies except the HTTP port (**verify at step 1**), and public ports are plain HTTP.
- **One `Applier`, two hashes.** The applier compares a **config hash** (port set, domain set, uploaded-name set, panel domain, ACME settings) and a **table hash** (per-port and per-host answers, keep-IP). A config change loads (with port and domain isolation); a table-only change swaps the table; a certificate change goes through `tls_cert_put`/`drop` and swaps the certificate map. The table is stored after every successful load, so table and config never diverge (M3a rule).
- **Remote agents.** None of this is built in agent mode: the handlers, the event sink and the manager module are registered lazily in server mode only; the remote agent's Caddy config stays byte-identical (golden test).

### Data model: migration `0006_domains.sql`

Once step 2 merges, 0006 is never edited. `foreign_keys(1)` holds.

```sql
CREATE TABLE domains (
  id                INTEGER PRIMARY KEY AUTOINCREMENT,
  name              TEXT NOT NULL UNIQUE,      -- ASCII form, lowercase, no trailing dot; never edited
  kind              TEXT NOT NULL CHECK (kind IN ('app', 'panel')),
  service_id        INTEGER REFERENCES services(id) ON DELETE CASCADE,
  cert_source       TEXT NOT NULL DEFAULT 'acme' CHECK (cert_source IN ('acme', 'upload')),
  route_error       TEXT,                      -- set by the generator when the domain is left out
  cert_error_code   TEXT,                      -- from cert_failed (mapped code, see Diagnostics)
  cert_error_detail TEXT,                      -- cleaned CA problem text, <= 300 chars
  cert_error_at     TEXT,
  cert_retry_after  TEXT,                      -- from a rate-limit error
  cert_obtained_at  TEXT,
  needs_attention   TEXT CHECK (needs_attention IS NULL OR needs_attention IN ('cert_key_lost')),
  dns_check_json    TEXT,                      -- last on-demand check, for display only
  dns_checked_at    TEXT,
  created_at        TEXT NOT NULL,
  CHECK ((kind = 'panel') = (service_id IS NULL)),
  CHECK (kind = 'app' OR cert_source = 'acme')
) STRICT;
CREATE UNIQUE INDEX domains_one_panel ON domains(kind) WHERE kind = 'panel';
CREATE INDEX domains_service ON domains(service_id);

CREATE TABLE domain_certificates (
  domain_id         INTEGER PRIMARY KEY REFERENCES domains(id) ON DELETE CASCADE,
  chain_pem         TEXT NOT NULL,             -- public; leaf first, as normalised at upload
  key_ciphertext    BLOB NOT NULL,             -- secretbox, AAD "domain_certificates/<domain name>/key"
  sha256            TEXT NOT NULL,             -- leaf fingerprint
  issuer            TEXT NOT NULL,             -- cleaned issuer DN, for display
  sans_json         TEXT NOT NULL,
  not_before        TEXT NOT NULL,
  not_after         TEXT NOT NULL,
  cloudflare_origin INTEGER NOT NULL CHECK (cloudflare_origin IN (0, 1)),
  actor_kind        TEXT NOT NULL, actor_id TEXT NOT NULL,
  uploaded_at       TEXT NOT NULL
) STRICT;
```

- **`meta` keys:** `acme_email`, `acme_staging` (`0`/`1`), `panel_keep_ip` (`0`/`1`; the effective value is this OR `--panel-keep-ip`), `panel_keep_ip_flag_last` (for the start-up audit row), `totp_reenrol` (`pending` with a timestamp, or absent).
- **No certificate state is copied into the database** beyond event facts; validity is always read from the cache (D6).
- **A domain with `cert_source = 'upload'` and no `domain_certificates` row** is "waiting for a certificate": it is routed (route B) and served with the fallback leaf until an upload; no ACME order is made for it.
- **Fixture:** `internal/store/testdata/v6.db`, with an upgrade test from `v5.db`.

### Route generation (`internal/domains`, through M3a's route lock)

- `deploy.applyRoutes` (the one route lock) gains the domains: it reads services, active deploys, domains, uploaded-name set, panel domain, keep-IP and ACME settings, builds the port and host answers from the same per-service answer (upstream only for the service's own running container, M3a rule), validates each domain (D4), and calls `proxy_apply`. **No other code calls `proxy_apply`** (M3a rule).
- **Every caller is unchanged** (events watcher, switch, commit, re-applies, resync, delete) plus the new domain and panel actions.
- **Service delete** removes its domains by cascade inside the existing delete; the route apply after it is a load if the service had domains (as for a public port).

### Diagnostics and the UI copy

Diagnostics run only when asked (`domains.check`, the Add form, "Check again"); certificate problems come from events. Every message has a heading (the state word), what happened, and what to do. `<…>` is filled from the check. CA problem text is untrusted (it can quote a page fetched from the domain), so it is cleaned with `agent.CleanText`, cut to 300 characters and rendered as text.

| Code | Shown as | What happened | What to do |
|---|---|---|---|
| `dns_ok` | ● DNS points here | `<name>` points to `<addr>`, which is this server. | Nothing. *(If addresses came only from the interface list:)* "We can't test from inside whether your provider's firewall lets the internet reach ports 80 and 443." |
| `dns_reaches` | ● Reaches this server | `<addr>` isn't on this server, but a test request to it arrived here (for example through NAT or a forwarding proxy). | Nothing. |
| `dns_none` | ▲ No address records | `<name>` has no A or AAAA record yet. | At your DNS provider, add an A record for `<name>` pointing to `<ipv4>`(and an AAAA record pointing to `<ipv6>` if you use IPv6). New records can take from a few minutes to an hour to show up. |
| `dns_nxdomain` | ▲ Name doesn't exist | DNS says `<name>` does not exist. | Check the spelling, and that the domain is registered and its name servers are set. |
| `dns_elsewhere` | ▲ Points to another server | `<name>` points to `<addr>`, which is not this server, and a test request to it didn't arrive here. | Change the A record to `<ipv4>`. |
| `dns_aaaa_elsewhere` | ▲ IPv6 address is wrong | The A record is right, but the AAAA record points to `<addr6>`, which doesn't reach this server. Let's Encrypt tries IPv6 first, so the certificate will fail. | Fix the AAAA record to `<ipv6>`, or delete it. |
| `dns_cloudflare` | ◇ Behind Cloudflare's proxy | Requests for `<name>` go to Cloudflare first (orange cloud). | This works with automatic HTTPS or an Origin certificate. In Cloudflare, set SSL/TLS to **Full (strict)** once the certificate here is ready. If issuing fails, check that no Cloudflare WAF, bot or cache rule blocks `/.well-known/acme-challenge/`. Your app sees Cloudflare's addresses as visitor IPs. |
| `dns_unknown` | ◌ Couldn't check DNS | This server couldn't look up `<name>` (`<timeout \| resolver error>`). | Try again. If it keeps failing, check this server's DNS settings. |
| `reach_unknown` | ◌ Couldn't confirm | `<name>` points to `<addr>`, but this server couldn't reach that address to test it. Some routers don't let a server reach its own public address. | If your DNS provider shows `<addr>` as this server's address, continue. |
| `caa_blocks` | ▲ Your DNS blocks Let's Encrypt | A CAA record on `<zone>` allows only `<cas>`. | Add a CAA record `0 issue "letsencrypt.org"`, or switch this domain to an uploaded certificate. |
| `acme_connection` | ▲ Let's Encrypt couldn't connect | Let's Encrypt couldn't reach `<addr>` on port 80 or 443. | Open ports 80 and 443 to the internet in your provider's firewall (and on this server's firewall, if it has one). |
| `acme_unauthorized` | ▲ Another server answered | Let's Encrypt reached a server that isn't this one (an old server, a parked page, or a proxy that doesn't forward to here). | Make sure every A and AAAA record for `<name>` points to this server. |
| `acme_dns` | ▲ Let's Encrypt couldn't find the name | Let's Encrypt's DNS lookup for `<name>` failed. | Wait for new records to spread, then press "Try again now". |
| `acme_rate_limited` | ▲ Let's Encrypt rate limit | Let's Encrypt won't issue a new certificate for `<name>` until `<time UTC>` (`<limit>`). | Nothing to do: ServerDock tries again then. Removing and re-adding the domain doesn't help. |
| `acme_rejected` | ▲ Let's Encrypt won't issue for this name | `<cleaned detail>` | Use a name you control under a public domain, or upload a certificate. |
| `acme_other` | ▲ Certificate request failed | `<cleaned detail>` | Press "Try again now", or check the docs link. |
| `byo_waiting` | … Waiting for your certificate | This domain uses an uploaded certificate, and none is uploaded yet. Visitors see a certificate warning. | Upload the certificate and key, or switch to automatic HTTPS. |
| `byo_expiring` | ◇ / ▲ Expires in `<n>` days | The uploaded certificate expires on `<date UTC>`. ServerDock can't renew uploaded certificates. | Create a new certificate (for Origin certificates, in Cloudflare › SSL/TLS › Origin Server) and replace this one. |
| `byo_expired` | ✕ Certificate expired | The uploaded certificate expired on `<date UTC>`. Browsers (and Cloudflare in Full (strict)) reject it. | Replace it now, or switch to automatic HTTPS. |
| `byo_origin_not_proxied` | ▲ Browsers will reject this certificate | This is a Cloudflare Origin certificate, which only Cloudflare trusts, but `<name>` doesn't go through Cloudflare's proxy (it points straight to `<addr>`). | In Cloudflare DNS, turn the proxy on (orange cloud) for `<name>`, or switch to automatic HTTPS. |
| `served_mismatch` | ▲ Wrong certificate served | This server sends a certificate for `<sans>` when asked for `<name>`. Cloudflare in Full (strict) shows error 526, and browsers show a warning. | Upload a certificate that covers `<name>`, or switch to automatic HTTPS. |
| `cert_key_lost` | ▲ Certificate key lost | The private key was deleted with the lost master key. | Upload the certificate and key again, or switch to automatic HTTPS. |

The ACME problem types are mapped from the RFC 8555 error URNs (`connection`, `unauthorized`, `dns`, `caa`, `rateLimited`, `rejectedIdentifier`; [RFC 8555 §6.7](https://www.rfc-editor.org/rfc/rfc8555#section-6.7)); the mapping is a table with recorded problem documents as test fixtures (Pebble enforces no rate limits, per its [README](https://github.com/letsencrypt/pebble)).

### Actions added or changed in the registry

Inputs name domains by their name and services as `"<project>/<service>"`. Token powers follow M3a: changes to **where an app is exposed** need `admin`.

| Action | Risk | Scope | Flags | Notes |
|---|---|---|---|---|
| `domains.list` | read | read | — | per domain: route error, source, certificate state (via `cert_status`), last DNS check, attention codes; filter by service |
| `domains.check` | read | write | rate-limited (10 per minute per install) | `{name}`; runs D8; stores the result on the row if the domain exists; also used before Add |
| `domains.add` | mutate | admin | — | `{service, name, source: acme \| upload}`; one load; returns warnings (shares a name with the panel's `--panel-host`, DNS not checked yet) |
| `domains.remove` | mutate | admin | — | `{name}`; one load; the stored certificate is kept (D9) |
| `domains.move` | mutate | admin | — | `{name, service}`; table swap |
| `domains.retry` | mutate | admin | once a minute per domain | D10 |
| `domains.set_certificate` | mutate | admin | **Sensitive** | `{name, chain_pem, key_pem}` (`key_pem` tagged `sd:"secret"`); validates (D11), seals, `tls_cert_put`; switches the source to `upload` if needed (then one load) |
| `domains.use_automatic` | mutate | admin | — | `{name}`; drops the upload and its row after the load; one load |
| `services.create` (changed) | mutate | admin | — | optional `domain`, added in the same transaction |
| `services.get`, `services.list` (changed) | read | read | — | domains with states; `SD_FQDN` preview |
| `panel.status` | read | read | — | panel domain, certificate state, keep-IP (and whether it is the flag), redirect active, re-enrol prompt |
| `panel.set_domain` | mutate | admin | **Sensitive, SessionOnly** | `{name \| null}`; one load |
| `panel.set_keep_ip` | mutate | admin | **Sensitive, SessionOnly** | `{keep: bool}`; table swap |
| `acme.get` | read | read | — | email (shown only to `admin`), staging, directory (from the flag), issuer |
| `acme.set` | mutate | admin | — | `{email?, staging}`; one load; the dialog warns that switching re-issues every automatic certificate |
| `auth.totp_reenrol_dismiss` | mutate | admin | SessionOnly | audited |
| `domains.record_cert_event` | mutate | admin | ConsoleOnly (system), `System` = "record a certificate event from the embedded proxy (obtained or failed) on the domain's row" | listed in `docs/security.md` unattended work |

- MCP gets `domains.list`, `panel.status` and `acme.get` only, never certificate material (none exists in any read).
- OpenAPI and web types are regenerated; the route matrix covers every new action in all 24 credential cases plus the app-origin case.

### UI (SPA)

The design rule in the maintainer's memory applies: **mockups first, a visual review with screenshots, wireframes only as labelled previews**. Step 12 and 13 each start with mockups reviewed before code.

1. **Service › Domains** (new; sub-navigation Deploys · Environment · **Domains** · Settings).
   - A table at ≥ 768 px (`<caption>`, the M3a/leftovers `.table-wrap` scroll box) and cards below: Domain (link to `https://<name>`, Unicode and ASCII forms when they differ), HTTPS state (word + symbol, D10), Certificate (automatic: "Let's Encrypt, valid until 3 Mar 2027 UTC"; uploaded: "Uploaded, Cloudflare Origin CA, valid until …"), DNS (last check and when), and a "Details" link.
   - **Add domain** form: "Domain name" (hint: "For example shop.example.com. At your DNS provider, point an A record at 203.0.113.5" plus the AAAA line when the host has IPv6); "Certificate": radio group **Automatic (Let's Encrypt), recommended** / **I'll upload my own (for example a Cloudflare Origin certificate)**; a **Check DNS** button whose result appears in a `role="status"` region below the field (never an alert); then **Add domain** → confirmation dialog "Applied now: https://shop.example.com will serve shop/api. ServerDock asks Let's Encrypt for a certificate; this usually takes under a minute." If the DNS check found a problem, the dialog says "DNS doesn't point here yet. You can add the domain now; HTTPS starts working once DNS is fixed."
   - Empty state: "No domains yet. Add one to serve this app over HTTPS." + docs link.
   - While any domain is "Setting up HTTPS", the page polls `domains.list` every 5 s **only while visible**, for at most 10 minutes, then shows a Refresh button (A12 stale rule). A state change is announced once in a `role="status"` region.
2. **Domain details** (`/services/[project]/[name]/domains/[domain]`): `<h1>` the domain + state. Sections as headed lists: **HTTPS** (state, source, issuer, valid from/until, SHA-256, last error with the D-table copy, **Try again now**); **DNS** (each record with its result, **Check again**); **What this server serves** (from the local handshake: subject, issuer, expiry, covers the name yes/no); **Certificate** (Upload / Replace certificate, Switch to automatic); **Remove domain** (dialog names the domain and says the app stays reachable on its public port, if it has one).
3. **Upload certificate** (on Domain details): two fields, **Certificate chain (PEM)** and **Private key (PEM)**, each a labelled `<textarea>` (monospace, `autocomplete="off"`, `spellcheck="false"`) with a **Choose file** button beside it (`<input type="file" accept=".pem,.crt,.cer,.key">`, read in the browser into the field). Above the fields, an explanation in plain words:
   > **About Cloudflare Origin certificates.** A Cloudflare Origin certificate is a free certificate that only Cloudflare trusts. Use it when this domain stays proxied through Cloudflare (orange cloud) with SSL/TLS set to **Full (strict)**. If you turn the proxy off, visitors' browsers will reject it. Cloudflare doesn't remind you before it expires; ServerDock warns you 30, 14 and 3 days ahead.

   And: "The private key is stored encrypted and is never shown again. To change it, upload a new one." Submit goes through the step-up dialog. Errors go to the error summary, linked to the field ("The certificate doesn't cover shop.example.com. It covers: *.example.org"). After success the key field is cleared and the page shows the stored certificate's details.
4. **New service:** an optional "Domain" field (automatic certificate only), with the same hint.
5. **Settings › HTTPS** (new): contact email (optional; "Let's Encrypt no longer sends expiry emails; ServerDock shows certificate problems on the Overview"); the staging switch with its warning; the CA in use (read-only, from the flag); **This server's addresses** (public IPv4 and IPv6 from the interfaces, to put in DNS; "behind NAT, use your public address").
6. **Settings › Panel address** (new): current access ("You're signed in at https://203.0.113.5"); **Panel domain** field with Check DNS, a Cloudflare warning when the check says proxied, the passkey note, the "you'll sign in again at the new address" note; Save (step-up); state and certificate; once valid, "Open the panel at https://panel.example.com"; **Keep the panel working on the IP address** switch (step-up) with its explanation, shown as "on (set by the server flag)" and disabled with that reason when the flag is set.
7. **Settings › Security:** the TOTP re-enrol banner (G5) with "Set up again" and "Dismiss".
8. **Overview:** "Needs attention" entries for ▲/✕ domains (named, with the short reason and a link), the panel certificate, uploaded certificates expiring (urgent ones first), the re-enrol prompt, and an info line when keep-IP is on. **Services list:** a Domain column (primary domain + state symbol).

**Accessibility (plan 0002 rule 6; M2 and M3a rules carry over):**
- States are a word plus a symbol; dates are absolute with timezone.
- Every row control's name includes the domain ("Check DNS again for shop.example.com").
- The DNS check result and polling updates use one `role="status"` region; failures of an action use the page's `role="alert"` region once; polling never moves focus and stops when the page is hidden.
- The radio group has a `<fieldset>`/`<legend>`; the upload fields have visible labels, hints linked with `aria-describedby`, and the file button names its target ("Choose a file for the private key").
- Dialogs: target and consequence named, verb-specific buttons, default focus on Cancel, Escape closes, focus returns to the opener.
- 44 px targets, reflow at 320 px, both themes, forced colours, reduced motion, keyboard-only, zero axe violations in all 8 Playwright projects, and a manual screen-reader pass by the maintainer (a checklist like M3a's).

### Planner defaults (the maintainer may change any)

- 10 domains per service, 200 in total; one primary domain (the oldest) for `SD_FQDN`.
- Let's Encrypt production, no ZeroSSL fallback; HTTP-01 and TLS-ALPN-01 on; ECDSA P-256 keys for ACME certificates (Caddy's default).
- HSTS `max-age=31536000`, no `includeSubDomains`, no `preload`.
- Upload limits: chain 32 KiB, key 16 KiB, 5 certificates, RSA 2048–8192 or ECDSA P-256/P-384.
- Uploaded-certificate warnings at 30, 14 and 3 days; ACME warning when a renewal failed and less than a sixth of the lifetime is left.
- `domains.check`: 10 per minute; "Try again now": once a minute per domain.

## Footprint rules for new Go code (S4)

- **No package-level work** in `internal/domains` or the new proxy code (`sync.OnceValue`; the `nopkginit` test covers the new packages).
- **Agent mode runs none of it.** The new Caddy modules (`serverdock_http`, `serverdock_panel`, the host mode of `serverdock_app`, `serverdock_certs`, the manager and the deny permission) are registered on first use in server mode. The remote op table stays `{hello, logs}`. The remote Caddy config is byte-identical (golden).
- **No new runtime dependency.** ACME, the events app and the internal issuer are expected to be linked already through `caddyhttp` → `caddytls`; IDNA and DNS through Caddy's own dependencies. **Step 1 confirms each with `go version -m` and a binary-size diff; any that is not linked gets a plan 0002 rule 4 row (gzip delta, QUICK S4 delta, why) before it is used.**
- **No new timer of ours.** New work runs inside requests, actions, the route lock, certmagic's own goroutines (events) or the boot sequence. certmagic's maintenance already runs (since M1); with managed certificates it does real work on its existing 10-minute tick.

## Footprint budget

**Allocation (plan 0002):** S2 ≤ 61 MB, S4 ≤ 46.9 MB. Ceilings 200 / 100 MB; tripwires 80 / 50 MB. **Baseline:** M3b's CI numbers (not yet known; the plan 0005 estimate is S2 ≈ 54.5–55.5, S4 ≈ 46.5–46.8).

| | M3b (estimate) | M4a estimate | Limit | Cost |
|---|---|---|---|---|
| **S2 live watcher** (no domains) | ≈ 55 MB | **+0.3–0.6 MB** | ≤ 61 (tripwire 80) | code pages; the HTTPS server's route B is not built without domains |
| **S2 with 2 domains** (new local scenario S12, internal issuer and Pebble variants) | — | **+1–2.5 MB** over S2 | report; must stay ≤ 61 | ACME client and x509 code pages touched once; ≈ 10 KB per cached certificate; one more `reverse_proxy` and its ticker |
| **S4** | ≈ 46.7 MB | **+0–0.2 MB** | 46.9 (tripwire 50), full-run median plus cause | file-backed pages of new code only; nothing registered in agent mode |
| Idle CPU | 0.00 % | 0.00 % with no domains; one more 10 s in-memory tick with domains; certmagic's 10-minute check now iterates a few certificates | < 1 % / < 0.5 % | |
| Peak during one issuance | — | measured in step 11; expected **≤ 5 MB** transient | report | ACME client, key generation, JSON |
| Uploaded certificates | — | ≈ 5–10 KB each in the manager map | report | parsed chain and key |
| Binary (gzip) | ≈ 20.3 MB | **≈ +0.2–0.4 MB** (our code; Caddy's ACME code is expected to be linked already) | ≤ 40 MB | |
| SPA JS | M3b + | ≈ +10–15 KB total; per-route chunks reported in steps 12–13 | ≤ 250 KB first load | three screens |
| Disk | — | `DATA/caddy`: ≈ 10 KB per certificate, kept after removal | — | |

**Raises idle RAM?** With no domains, only code (≤ 0.6 MB). With domains, a bounded amount per certificate and one more ticker goroutine, justified by the feature (HTTPS on a domain is the milestone). No new background work of ours.

**When things are measured:** QUICK S4 at steps 4, 5 and 10; **a full, non-QUICK S4 run at step 5 and at step 14** (also required by plan 0002 rule 4 if any QUICK S4 delta is above 0.5 MB); idle goroutine dumps with 0, 1 and 2 managed certificates at step 1 and step 11; S2, S12 and the issuance peak at step 14.

## Security notes

- **New inputs (all validated at the boundary and fuzzed):** domain names (`FuzzDomainName`), uploaded PEM chains and keys (`FuzzCertUpload`, run in both processes), ACME email (`FuzzEmail`, simple RFC 5321 length and character rules), the probe path and host on `:80`, the new op arguments (`FuzzProxyApplyDomains`, `FuzzCertPut`), and CA problem text (cleaned, cut, rendered as text).
- **Parsing untrusted PEM.** Size caps before parsing; standard library only (`encoding/pem`, `crypto/x509`, `crypto/tls`); RSA size capped at 8192 bits to bound key-check cost; the parse runs in the control plane and again in the agent; errors never echo PEM content, only which check failed.
- **Private keys.**
  - Uploaded keys: secretbox with AAD bound to the domain name; never in a response, log, error, audit row, job payload, Caddy config, OpenAPI example or MCP output; `Sensitive` to upload (fresh 2FA, tokens denied); no reveal; the sentinel suite plants an uploaded key and searches the database bytes (the ciphertext must not contain it), logs, Caddy logs, audit rows and responses.
  - ACME keys and the account key: certmagic's file storage under `DATA/caddy` (0700 data directory), added to `datadir.SecretPaths`.
  - In memory: the agent holds parsed keys in the manager map, as Caddy holds managed ones. Accepted: anyone who can read the process memory is already root.
- **ACME abuse (A1 row 93).** No on-demand issuance; only admin-added names are ever requested; the uploaded-name policy has a deny-all permission module. Closes the "Planned (M4)" row.
- **The probe (D8).** Outbound requests go only to addresses the name resolves to, on port 80, with a fixed path, no body, no redirects and no proxy; loopback, link-local, metadata, multicast and unspecified addresses are refused; `domains.check` needs `write` and is rate-limited. Accepted: private addresses can be probed with a nonce-only request (homelab LANs); the response is compared, never shown. The HMAC key is per process and in memory only; the probe answer reveals nothing.
- **Host routing.** Only route A reaches the control plane, and only for panel hosts; route B never can (`TestAppDomainNeverReachesTheControlPlane`). The control plane's Host and Origin allowlists gain only the panel domain (G8). App domains on route B get no panel cookies: `__Host-` cookies are host-only.
- **Sibling subdomains.** An app at `app.example.com` and the panel at `panel.example.com` are the same site, so `SameSite=Strict` does not separate them. CSRF is still stopped by the `X-SD-CSRF` header and the exact `Origin` check (M2), and the `__Host-` prefix stops a sibling from setting or overwriting the panel's cookies (cookie tossing). The panel-domain page recommends a name that no untrusted app shares a parent with, and `security` reviews the wording.
- **IP → domain redirect.** Only while the certificate is valid; loopback and `/api/` exempt (D14); a public IP literal is never redirected to a name the client chose (the target is the configured domain only).
- **Break-glass.** The UI switch is Sensitive and audited; the flag is console-level (editing the unit) and audited at start.
- **G15 closed** by D14 and D15; **G5's M4 part closed** by the re-enrol prompt.
- **Accepted risks added by M4a** (written into `docs/security.md` at step 14):
  - an app domain behind Cloudflare sees Cloudflare's addresses as client IPs until Phase 2;
  - the panel behind Cloudflare's proxy makes the sign-in back-off key on Cloudflare addresses (warned, not refused; QM4a-4);
  - plain HTTP on an app domain before its first certificate shows a ServerDock page, not the app (QM4a-2);
  - an expired uploaded certificate keeps being served;
  - stored certificates of removed domains stay on disk;
  - ServerDock cannot see from inside whether a cloud firewall blocks 80/443;
  - the probe may reach private addresses with a nonce-only request.
- **Remote agents:** every new op is `LocalOnly`; the remote agent's config is unchanged.

## Steps (each one PR-sized, in order)

1. **Spike: verify against Caddy v2.11.9 and Pebble; ADR 0004 addendum B (draft); reconcile with M3b.**
   - Do: a throwaway test program plus a CI-ready Pebble harness (`ghcr.io/letsencrypt/pebble` and `pebble-challtestsrv`, pinned by digest, test-only, started by the integration job), and answer each item below **from the source at the pinned version and a run**, writing the answers into this plan as Revision 1:
     - **V1** the ACME issuer, the internal issuer (and its `pki` app) and the events app are linked through `caddyhttp` today (`go version -m`, binary diff 0);
     - **V2** the `automate` loader with an ACME policy manages names while every server has `automatic_https` disabled;
     - **V3** whether `:80` answers HTTP-01 by itself on such a server, or the handler must call `HandleHTTPChallenge`;
     - **V4** TLS-ALPN-01 with our connection policy (`default_sni`/`fallback_sni`);
     - **V5** issuance is asynchronous, and a failing name never fails `caddy.Load`;
     - **V6** the certificate cache survives `caddy.Load`; adding an unrelated name neither re-issues nor drops existing certificates; what a forced reload does to an attempt in progress and to back-off (D10's "Try again now");
     - **V7** the cache lookup API a handler can call per request, and its cost;
     - **V8** event names, payloads and synchronous `Emit` (D7);
     - **V9** the staging-on-retry behaviour for Let's Encrypt and for a custom directory;
     - **V10** goroutines and timers with 0, 1 and 2 managed certificates (ARI inside maintenance, lock refresher only while a lock is held, the internal issuer's timers);
     - **V11** `get_certificate` manager semantics (on-demand implied? cached? order versus the cache?) and a deny-all permission module (D12), else adopt the fallback;
     - **V12** a name removed from `automate` stops being served from the managed cache;
     - **V13** certmagic file modes;
     - **V14** `golang.org/x/net/idna` and `github.com/miekg/dns` are linked;
     - **V15** Caddy enables TLS on every listener of a server with TLS policies except the HTTP port; `http_port`/`https_port` with non-standard listen ports;
     - **V16** Pebble facts: a short certificate validity setting (for the expiry test), challtestsrv answering AAAA `::1`, both challenge ports.
   - Also: read plan 0005 on the merged M3b and fix this plan's references; draft ADR 0004 addendum B (D1, D2, D3, D12).
   - Tests: the harness issues one certificate in CI; the goroutine dumps are committed under `bench/results/`.
   - Footprint: goroutine dumps; binary diff.
   - Reviewers: `reviewer`, `systems` (required), `security` (required), `footprint` (required).

2. **Schema 0006, domain name rules.**
   - Do: migration 0006 and `v6.db`; `internal/domains` name normalisation and validation (D16); the store layer.
   - Tests: migrations fresh and from `v5.db`; `TestOnePanelDomainAtMost`; `TestPanelKindHasNoServiceAndUsesACME`; `TestDomainsCascadeWithTheService`; `TestNameRulesTable` (IDNA, reserved suffixes, lengths, IP literals, trailing dot, wildcard refused); `TestUnicodeAndASCIIFormsShownWhenTheyDiffer`; `FuzzDomainName`.
   - Footprint: QUICK S4.
   - Reviewers: `reviewer`, `security` (required), `systems`.

3. **Uploaded-certificate validation and storage (built, not registered).**
   - Do: the parser and every D11 check; reordering; Cloudflare Origin recognition (strings verified against a real Origin certificate, recorded); the sealed store; `secretbox.Columns()`; `--forget-app-secrets` extension and `cert_key_lost`.
   - Tests: `TestUploadRefusesKeyThatDoesNotMatch`; `TestWildcardCoversOneLabelOnly`; `TestUploadRefusesExpiredAndNotYetValid`; `TestUploadWarnsUnder14Days`; `TestChainReorderedWhenLeafIsNotFirst`; `TestChainRefusedWhenALinkIsNotSigned`; `TestWeakKeysAndSHA1Refused` (RSA 1024, DSA, Ed25519, P-521, SHA-1); `TestEncryptedKeyRefusedWithAPlainMessage`; `TestJunkBetweenPEMBlocksRefused`; `TestSizeCapsCheckedBeforeParsing`; `TestCloudflareOriginRecognised`; `TestRefusalsNeverEchoPEM`; `TestUploadedKeyOpensOnlyForItsDomain`; `TestForgetAppSecretsDeletesUploadedKeysAndFlagsDomains`; `FuzzCertUpload`.
   - Reviewers: `reviewer`, `security` (required).

4. **Proxy config: the HTTPS server, `:80` handler, host table, `automate`, issuer, events; the applier's two hashes.**
   - Do: `BuildConfig` with domains (D2, D5, D9, D15); `serverdock_http`, `serverdock_panel`, the host mode of `serverdock_app`; the config/table split and domain load isolation in `Applier.Apply`; non-standard ports; the redirect rules moved from Caddy routes into the handler with the M2 tests kept.
   - Tests: goldens (no domains: identical behaviour to M3b; domains; panel domain; uploaded names; staging); `TestAgentBuildConfigGolden` unchanged; `TestPanelRedirectHostAllowlist` and `TestPanelServedOnHTTPSAndHTTPOnlyRedirects` still pass; `TestUnknownHostIs421FromCaddy`; `TestAppDomainNeverReachesTheControlPlane`; `TestDeploySwitchUpdatesPortAndDomainsWithoutALoad`; `TestAddDomainIsOneLoad`; `TestKBadNewDomainsCostAtMostKPlusOneLoads`; `TestHTTPRedirectOnlyWithAValidCert` (fake cache); `TestProbeAnswersAnyHostWithTheHMAC`; `TestHSTSOnlyOnThePanelDomainWithoutIncludeSubDomainsOrPreload`; `TestListenersAcceptIPv6`; `TestAtMostTwoAppTickers`; `TestTableAndConfigNeverDivergeAfterAFailedDomainLoad`; `nopkginit`.
   - Footprint: QUICK S4; S2 idle goroutines unchanged with no domains.
   - Reviewers: `reviewer`, `systems` (required), `security` (required), `footprint`.

5. **Certificates in the agent: the manager map, `cert_status`, `tls_cert_*` ops, the event sink.**
   - Do: D12 (or its fallback, per step 1), D13, D7's callback; `RemoteOK` unchanged.
   - Tests: `TestUploadedCertServedWithoutALoad`; `TestReplaceSwapsForNewHandshakesOnly`; `TestDenyPermissionNeverIssuesOnDemand`; `TestCertPutReChecksInTheAgent`; `TestCertPutKeyNeverInLogsOrErrors`; `TestWorstCaseCertPutFitsTheRequestLine`; `TestCertStatusReturnsPublicDataOnly`; `TestEventCallbackBoundedAndDropsOnFailure`; `TestRemoteAgentServesNoNewOp`; goleak.
   - Footprint: QUICK S4, **then a full S4 run**.
   - Reviewers: `reviewer`, `security` (required), `systems`, `footprint` (required).

6. **Control plane: domain actions, route generation, boot, `SD_FQDN`, events into the database.**
   - Do: `domains.list/add/remove/move`, `services.create` with a domain, per-route validation through the route lock, boot from the database minus failing routes, `SD_FQDN`, `domains.record_cert_event`, the "needs attention" computation on read; registration, OpenAPI, types, route matrix.
   - Tests: `TestOneInvalidDomainDoesNotBlockTheOthers`; `TestBootWithAFailingDomainServesTheRest`; `TestBootNeverReadsAConfigFile`; `TestDomainNeedsAContainerPort`; `TestDomainUniqueAcrossServicesAndPanel`; `TestServiceDeleteRemovesItsDomainsInOneLoad`; `TestSDFQDNIsThePrimaryDomainAtTheCheckStage`; `TestCertEventWritesTheRowAndIsSystemOnly`; `TestNeedsAttentionComputedOnRead`; `TestAddDomainNeedsAdmin` (route matrix).
   - Reviewers: `reviewer`, `systems` (required), `security`.

7. **Uploaded certificates wired: actions and boot resync.**
   - Do: `domains.set_certificate`, `domains.use_automatic`, source switching (one load), the boot `tls_cert_put` pass and `tls_cert_list` comparison.
   - Tests: `TestSetCertificateIsSensitiveAndDeniesTokens`; `TestSetCertificateAuditRowsHoldNoKey`; `TestSwitchSourceIsOneLoad`; `TestUploadedCertsRestoredAtBoot`; `TestWaitingForCertificateMakesNoACMEOrder`; `TestUseAutomaticKeepsTheUploadUntilTheLoadSucceeds`.
   - Reviewers: `reviewer`, `security` (required), `systems`.

8. **ACME settings and flags.**
   - Do: `acme.get/set`; `--acme-directory`, `--acme-ca-root`, hidden `--tls-issuer internal`; no ZeroSSL fallback; storage in `SecretPaths`.
   - Tests: `TestDefaultIssuerIsLetsEncryptOnly`; `TestStagingSwitchUsesTheStagingDirectory`; `TestCARootTrustedOnlyForTheDirectory`; `TestEmailOptionalAndValidated`; `TestCaddyStorageIsASecretPath`; `TestInternalIssuerNeverInstallsTrust`.
   - Reviewers: `reviewer`, `security` (required).

9. **Diagnostics.**
   - Do: `domains.check` (D8), the Cloudflare list (dated, with its source URL in a comment), CAA (if V14 holds), the served-certificate handshake, the error mapping and the copy table; `domains.retry` (D10).
   - Tests: `TestCheckTableWithAFakeResolver` (every DNS code); `TestProbeConfirmsThroughNAT` (two network namespaces or a forwarding listener); `TestProbeRefusesLoopbackLinkLocalMetadata`; `TestProbeNoRedirectsNoProxyBounded`; `TestCloudflareRangeDetected`; `TestOriginCertNotProxiedIsFlagged`; `TestServedMismatchIsFlagged`; `TestACMEProblemMapping` (recorded problem documents); `TestCAProblemTextCleanedAndCut`; `TestRetryRateLimitedAndRefusedDuringARateLimit`; `TestCheckIsRateLimited`.
   - Reviewers: `reviewer`, `security` (required), `systems`.

10. **Panel domain.**
    - Do: D14 and D15: `panel.status/set_domain/set_keep_ip`, the Host and Origin allowlists, the redirect rules, `--panel-keep-ip` with its start-up audit row, the re-enrol state and `auth.totp_reenrol_dismiss`.
    - Tests: `TestSetPanelDomainIsSensitiveSessionOnly`; `TestHostAndOriginAllowlistsGainOnlyThePanelDomain`; `TestIPRedirectsOnlyWhileTheCertIsValid` (fake cache); `TestLoopbackAndAPINeverRedirect`; `TestKeepIPSwitchAndFlag`; `TestKeepIPFlagAuditedAtStartWhenItChanges`; `TestReenrolPromptRaisedOnceAndClearedByATOTPChange`; `TestPanelDomainCannotBeAnAppDomainOrAPanelHost`.
    - Footprint: QUICK S4.
    - Reviewers: `reviewer`, `security` (required), `systems`, `footprint`.

11. **Integration suite with Pebble.**
    - Do: the named tests below on CI's integration job (Pebble and challtestsrv as pinned containers), plus the manual Cloudflare check notes (D18).
    - Tests (Pebble with `PEBBLE_VA_NOSLEEP=1` and `PEBBLE_WFE_NONCEREJECT=0`, per its [README](https://github.com/letsencrypt/pebble)):
      - `TestPebbleIssuesOverHTTP01`; `TestPebbleIssuesOverTLSALPN01` (HTTP-01 port closed);
      - `TestIssuanceFailureLeavesAppsAndPanelServing` (a name pointing nowhere: zero non-2xx on another app's domain and on the panel during the failures);
      - `TestDeployDuringIssuanceCausesNoLoad` (blue-green under load on a domain: zero non-2xx, zero `Load` calls);
      - `TestAddDomainUnderLoadIsOneLoad` (other apps' drop counts as in M3a's reload cases);
      - `TestCertificateSurvivesRestartWithoutReissue` (Pebble order count unchanged);
      - `TestRemovedAndReaddedDomainReusesTheStoredCert`;
      - `TestBootWithAFailingDomainServesTheRest` (real Caddy);
      - `TestIssuanceOverIPv6Only` (challtestsrv answers only AAAA `::1`);
      - `TestIPPanelAnswersAgainWhenTheDomainCertExpires` (short validity, Pebble stopped so renewal fails; per V16, else a test hook on the clock);
      - `TestKeepIPFlagKeepsTheIPPanel`; `TestHSTSHeaderOnTheRealPanelDomain`;
      - `TestCertFailureShowsInNeedsAttention`;
      - `TestUploadedCertServedAndReplacedUnderLoad` (zero dropped requests, zero loads);
      - `TestKill9DuringIssuanceThenRestart` (issuance resumes; apps reachable; no stale config);
      - `TestDockerRestartKeepsDomainsServing` (regenerated upstreams, M3a rule).
    - Footprint: issuance peak; goroutine dumps with 0/1/2 certificates.
    - Reviewers: `reviewer`, `systems` (required), `security`, `footprint`.

12. **UI: Service › Domains, Domain details, upload, New service domain.**
    - Do: mockups and a screenshot review first; then UI items 1–4; Playwright fixtures; per-route chunk sizes.
    - Screen states: empty; setting up (polling); secure; each ▲ code from the copy table; waiting for upload; upload errors with the summary; upload success; uploaded expiring at 30/14/3 days and expired; Origin not proxied; remove dialog; switch-to-automatic dialog.
    - Tests (all 8 projects): zero axe violations; add a domain and see it become Secure (Pebble-backed e2e); the DNS result is announced once and focus does not move; upload by paste and by file; the key field is empty after success and no key text is in the DOM; step-up required; no requests while idle once nothing is setting up; keyboard-only; 44 px targets; no CSP violations.
    - Reviewers: `reviewer`, `accessibility` (required), `security` (required).

13. **UI: Settings › HTTPS, Settings › Panel address, Security banner, Overview, Services list.**
    - Do: mockups and a screenshot review first; UI items 5–8.
    - Screen states: no email / email; staging on; addresses with and without IPv6; panel domain unset, setting up, secure, failed, keep-IP by switch and by flag; Cloudflare warning; re-enrol banner; Overview with each attention kind.
    - Tests (all 8 projects): zero axe violations; set the panel domain with step-up and land on the domain (Pebble-backed); the IP redirects once valid and not for `localhost`; keep-IP switch; dismiss the banner; dialogs (target, consequence, Cancel focus, Escape).
    - Reviewers: `reviewer`, `accessibility` (required), `security` (required).

14. **Record and close.**
    - Do: `docs/security.md` (row 93 built; G15 closed; G5's M4 part; the new inputs and tests; the accepted risks above; the unattended list with `domains.record_cert_event`; the close-out); ADR 0004 addendum B accepted; `docs/architecture.md` (the proxy shape, reload table, Background work: the second app ticker, certmagic doing real work, no new timer of ours; storage and backup); plan 0002 (rule 3's exception amended, M4a status); the roadmap (tick only what is built; IPv6 stays partly open); measurements in research 05 (S2, full S4, S12, issuance peak, binary, SPA); the screen-reader checklist; the release note ("apps see `SD_FQDN` after their next deploy").
    - Tests: links resolve; CI green; full S4 green; sentinel suite green; the manual real-domain check done (below).
    - Reviewers: `reviewer`, `security` (required), `systems`, `footprint`, `accessibility`.

## Test plan

- **Unit:** every test named in the steps.
- **Integration (CI, Pebble):** step 11's list, plus the M3a and M3b suites unchanged (the reload-free deploy tests must pass with domains configured).
- **Sentinel suite (rule 7):** plant an uploaded private key, an ACME email and a probe HMAC key. The uploaded key and the HMAC key are never in the database bytes (only the ciphertext), responses, audit rows, job rows, server or Caddy logs (at the sentinel test's DEBUG level), the Caddy JSON config, or OpenAPI examples. The email appears only in `acme.get` for `admin` and in the database.
- **Route matrix:** every new action; Sensitive and SessionOnly actions deny tokens and MCP; `domains.record_cert_event` is 404 for every credential; the app-origin case.
- **Fuzz:** `FuzzDomainName`, `FuzzCertUpload` (both processes), `FuzzEmail`, `FuzzProxyApplyDomains`, `FuzzCertPut`; seeds in CI; 5 minutes each locally.
- **Playwright + axe** in all 8 projects; **a manual screen-reader pass for steps 12–13** by the maintainer.
- **Bench:** see the footprint section.
- **Manual real-domain check (required for exit, on the maintainer's Hetzner test host or a 1 GB VPS):**
  - point a real name at the server; add it to an app; see ● Secure from Let's Encrypt **staging**, then production;
  - add an AAAA record that points elsewhere and see `dns_aaaa_elsewhere`;
  - put a second name behind Cloudflare's proxy: automatic HTTPS with Full (strict); then upload a Cloudflare Origin certificate for a third name; turn the proxy off and see `byo_origin_not_proxied`; record what Cloudflare settings changed the outcome (D18);
  - set the panel domain; see the IP redirect, HSTS, the re-enrol banner; turn on `--panel-keep-ip` and restart;
  - firewall port 80 and 443 at the provider and see `acme_connection`;
  - record idle VmRSS with 0 and 3 domains in research 05.

## Reviews required

- **`reviewer`:** the plan and every step.
- **`security`** (required): the plan; steps 1–10, 12, 13 and 14 (private keys, PEM parsing, the probe, Host routing, the panel redirect, HSTS, break-glass).
- **`systems`** (required): the plan (D1, D3, D6, D12 and the boot order); steps 1, 4, 6, 11 (required), 2, 5, 7, 9, 10 and 14.
- **`footprint`** (required on 1, 5 and 14): steps 1, 4, 5 (full S4), 10, 11 and 14; the second app ticker (amends plan 0002 rule 3).
- **`accessibility`** (required on UI steps): steps 12, 13 and 14.

## Risks

| # | Risk | Likelihood | Mitigation |
|---|---|---|---|
| R1 | A step 1 finding breaks a decision (V3, V6, V11 are the likeliest) | medium | step 1 first; named fallbacks (D5, D10, D12); the milestone stops until the plan is revised |
| R2 | Let's Encrypt rate limits after repeated failures or re-adds | medium | certificates kept after removal; Caddy's staging-first retries; "Try again" limited and refused during a rate limit; the copy says re-adding doesn't help |
| R3 | A user locks themselves out with the panel redirect | low | redirect only while valid; loopback and `/api/` exempt; keep-IP switch and flag |
| R4 | Cloudflare settings break HTTP-01 in ways we can't see | medium | diagnostics name the likely settings; uploaded Origin certificates as the alternative; manual check on a real zone |
| R5 | An uploaded certificate expires unnoticed | medium | 30/14/3-day warnings on the Overview now; notifications in M8 |
| R6 | A wrong AAAA record fails issuance | medium | named diagnostic; Let's Encrypt's IPv6 preference explained |
| R7 | The second app ticker or ACME code raises idle RAM | low | measured with 0/1/2 certificates; zero-domain installs pay only code pages |
| R8 | Hairpin-less networks make the probe say "unknown" | medium | honest "unknown" with words; interface comparison first |
| R9 | Caddy upgrades change the manager or cache APIs we use | medium | tests pinned on every Caddy bump, as for addendum A |
| R10 | Same-site sibling apps under the panel's parent domain | low | CSRF header, Origin check, `__Host-` cookies; copy recommends a separate parent |

## Traceability

### Roadmap items → steps

| Item | Steps |
|---|---|
| Domains with automatic HTTPS and diagnostics; TLS never takes a running app down | 1, 2, 4, 5, 6, 8, 9, 11, 12 |
| Bring-your-own certificate per domain (maintainer, 2026-12-01) | 3, 5, 7, 9, 12 |
| IPv6 (ingress and diagnostics part) | 4, 9, 11 |
| Accessible UI | 12, 13 |
| `SD_FQDN` (M3b hand-off) | 6 |

### Plan 0002 M4a section → where

| Requirement | Where |
|---|---|
| Per-route validation; failing routes left out with a reason | D4; steps 4, 6 |
| Boot from the DB minus failing routes, never a stale file | D4; step 6 |
| ACME HTTP-01/TLS-ALPN-01 for explicit domains; `:80` serves challenges | D1, D5; steps 1, 4, 11 |
| Per-host redirect only once a valid certificate exists | D6; step 4 |
| Spike on certificate state through Caddy events; M8 alerts use certmagic | D7; step 1 |
| Diagnostics on demand, `unknown` when undecidable | D8; step 9 |
| IPv6 dual-stack | D17; steps 4, 11 |
| Panel domain: certificate, IP → domain redirect while valid, HSTS (G15), TOTP re-enrol (G5); passkey RP-ID note | D14, D15; step 10 |
| Console break-glass, audited | D14 (`--panel-keep-ip`); step 10 |
| Certmagic failures and expiry in "needs attention" from M4a | D10; steps 6, 13 |
| HSTS without `includeSubDomains`/`preload` | D15; step 4 |
| Panel domain optional; accepted phishing risk | D14; unchanged accepted risk |
| IDNA validation; only the panel domain reaches the control plane; fresh 2FA to change it | D16, D2, D14 |
| Footprint S2 ≤ 61, S4 ≤ 46.9; certmagic timers measured; full S4 if QUICK > 0.5 MB | Footprint budget; steps 1, 5, 14 |
| Tests: goldens, invalid route, boot, Pebble issuance/failure/reload safety, IPv6, redirect while valid, break-glass, HSTS, needs attention, Playwright | steps 4, 6, 10, 11, 12, 13 |

### Notes this plan hands to later plans

- **0009 (M7a):** `doctor --bundle` excludes `DATA/caddy`; `doctor` reports ports 80/443 bound, the panel domain and keep-IP; the install docs explain DNS records, firewalls and Cloudflare; the early-use guide keeps recommending IP access over an SSH tunnel; the cut-down loaded bench uses `--tls-issuer internal` with 1–2 domains.
- **0010 (M7b):** the state archive includes `DATA/caddy` (avoid re-issuing on restore); uploaded keys restore only with the matching master key (else `--forget-app-secrets` and `cert_key_lost`); the daily housekeeping job may later remove stored certificates of names removed long ago.
- **0011 (M8):** notifications for `cert_failed`, ACME renewal failures near expiry and uploaded certificates at 30/14/3 days (from the daily job, not a timer).
- **0012 (M9):** MCP exposes `domains.list`, `panel.status`, `acme.get` only.
- **0013 (M4b):** the RP ID is the panel domain; the change dialog from D14 gains the passkey count.

## Questions for the maintainer

Each has a recommended answer, and the design assumes it.

1. **QM4a-1 — HSTS lifetime on the panel domain.** **Recommended: one year (`max-age=31536000`), without `includeSubDomains` or `preload`.** A shorter value only matters if you later move the panel name to a site without HTTPS.
2. **QM4a-2 — What does `http://<app domain>` show before its first certificate?** **Recommended: a ServerDock "HTTPS is being set up" page (503), not the app over plain HTTP.** The app stays reachable on its public port if it has one; no app traffic or cookies ever travel unencrypted through a domain.
3. **QM4a-3 — Which IP requests redirect to the panel domain?** **Recommended: browser page loads (GET/HEAD) on the public IP and `--panel-host` names only; never `localhost`/loopback (SSH tunnels) and never `/api/` (scripts with API tokens).**
4. **QM4a-4 — Panel domain behind Cloudflare's proxy?** **Recommended: warn and recommend "DNS only", don't refuse.** Behind the proxy, sign-in back-off sees Cloudflare's addresses, so one attacker can slow sign-in for others; trusting Cloudflare's client-IP header is Phase 2.

## Sources

External facts used above (fetched or searched 2026-12-01):
- Let's Encrypt, rate limits: https://letsencrypt.org/docs/rate-limits/
- Let's Encrypt, IPv6 support (IPv6 preferred; IPv4 fallback only on a network-level failure of the first HTTP-01 request): https://letsencrypt.org/docs/ipv6-support/
- Let's Encrypt, expiration emails ended 4 June 2025: https://letsencrypt.org/2025/06/26/expiration-notification-service-has-ended.html
- Let's Encrypt, 90 → 64 → 45-day certificates: https://letsencrypt.org/2025/12/02/from-90-to-45.html ; profiles: https://letsencrypt.org/docs/profiles
- Caddy, Automatic HTTPS (challenge ports, retries and staging, background issuance): https://caddyserver.com/docs/automatic-https
- Pebble (image, ports 14000/15000, validation ports 5002/5001, env vars, no rate limits): https://github.com/letsencrypt/pebble
- Cloudflare, Origin CA certificates (trusted only by Cloudflare; Full (strict); no expiry notices; up to 200 SANs, one-level wildcards): https://developers.cloudflare.com/ssl/origin-configuration/origin-ca/
- Cloudflare IP ranges: https://www.cloudflare.com/ips/
- Cloudflare and HTTP-01 (community reports, anecdotal): https://community.letsencrypt.org/t/fyi-for-github-pages-or-vercel-netlify-with-cloudflare/231054 , https://community.cloudflare.com/t/let-lets-encrypt-bot-bypass-always-use-https/200274
- RFC 8555 (ACME; HTTP-01 §8.3; errors §6.7): https://www.rfc-editor.org/rfc/rfc8555
- RFC 8737 (TLS-ALPN-01): https://www.rfc-editor.org/rfc/rfc8737
- RFC 6797 §8.1 (HSTS ignored over connections with certificate errors): https://www.rfc-editor.org/rfc/rfc6797#section-8.1

Not confirmed from a source and therefore marked "verify at step 1": every Caddy and certmagic internal named in V1–V16 (`get_certificate` manager semantics, cache lookups, events, HTTP-01 handling with `automatic_https` disabled, staging-first retries for custom directories, linked modules).

## Maintainer answers (2026-12-01)

The maintainer accepted every recommended answer:
- **QM4a-1:** HSTS on the panel domain is one year, without `includeSubDomains` or `preload`.
- **QM4a-2:** before its first certificate, `http://<app domain>` shows the "being set up" page, never the app over plain HTTP.
- **QM4a-3:** only browser page loads on the public IP redirect to the panel domain; loopback and `/api/` never redirect.
- **QM4a-4:** a panel domain behind Cloudflare's proxy is warned against, not refused.

Bring-your-own certificates per domain (D11, D12) are in scope by the maintainer's decision of the same day.
