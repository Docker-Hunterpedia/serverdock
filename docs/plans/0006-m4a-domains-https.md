# Plan 0006 — Phase 1 M4a: domains and automatic HTTPS

**Status:** DRAFT, **Revision 1 (review fixes)** for round 2. Round 1 (2026-12-01): `reviewer`, `security`, `systems` and `footprint` all REVISE; every finding is resolved in place and listed in [Revision 1](#revision-1-review-fixes). `footprint` approved the second app ticker with conditions (now in the plan). The maintainer answered QM4a-1 to QM4a-4 as recommended; **QM4a-5 is new** (see [Questions](#questions-for-the-maintainer)). Not approved yet.

**Author:** planner (AI) · **Date:** 2026-12-01, revised 2026-12-01

**Roadmap:** Phase 1, milestone M4a of [plan 0002](0002-phase-1-mvp-solo.md) (run order 5; part of the **early usable version** with M3a, M3b and M7a, plan 0002 Revision 1). It serves these roadmap items:
- "Domains with automatic HTTPS (embedded Caddy) and actionable diagnostics; TLS problems never take a running app down": all of it.
- "Bring-your-own certificate per domain (e.g. Cloudflare Origin CA for Full (strict))": all of it. **The maintainer pulled this forward from Phase 2 on 2026-12-01** (`docs/features.md` and `docs/roadmap.md` are updated in the same change as this plan).
- "IPv6 support": the ingress and diagnostics part (decision D17). IPv6 container networks stay open.
- "Accessible, phone-usable UI": the new screens.
- The `SD_FQDN` context variable that M3b leaves empty.

This plan is AI-written and not confirmed by the maintainer.

**Binding inputs:**
- **Plan 0002:** phase-wide rules 1–11; the M4a section (listed in [Traceability](#traceability)); Revision 1 (milestone order, the two accepted risks); the footprint allocation (S2 ≤ 61 MB, S4 ≤ 46.9 MB, slack S2 +2, S4 +0.5) and the rule 3 written exception for Caddy's 10 s metrics ticker.
- **Plan 0004 (M3a):** the route lock, the `serverdock_app` handler and its table, "a deploy never reloads the proxy", bind isolation, k taken ports cost k + 1 loads.
- **Plan 0005 (M3b), as merged on `phase-1-m3b`** (reconciled in Revision 1 from `reviewer`'s reading of that branch): migration 0005; secretbox split into **`AdminColumns()` and `AppColumns()`**; the start and `admin reset` refusal when app ciphertexts exist and the key is missing, wrong or unusable; `--forget-app-secrets`; `env_lost` in its own column rather than the shared `needs_attention` slot; the `TestGenerateV5Fixture` pattern; the hand-off "0006 sets `SD_FQDN`; domains are service settings, read at run time". M4a does not touch project networks, volumes or env.
- **ADRs:** [0004](../decisions/0004-embedded-caddy.md) with addendum A; [0008](../decisions/0008-footprint-gates.md); [0010](../decisions/0010-panel-tls-and-auth.md) (decision 2: the panel domain belongs to M4); [0011](../decisions/0011-footprint-ceiling.md); [0012](../decisions/0012-docker-client-and-op-protocol.md).
- **[`docs/security.md`](../security.md) Draft 4:** the A1 row "ACME on-demand abuse"; rules 10 and 12; gaps G5 (re-enrol after a first-run relay) and G15 (the IP panel after M4); SEC6; the accepted risks "public panel domain with phishable sign-in until M4b" and "no out-of-band sign-in notice".
- **Code at `main` (3aff830):** `internal/agent/proxy/proxy.go` (`BuildConfig`, the panel server, `default_sni`/`fallback_sni` = `localhost`, `disable_storage_clean`, `disable_ocsp_stapling`), `app.go` (the port-keyed table), `applier.go`.
- **Pinned sources read by `systems` in round 1:** Caddy v2.11.9 (`modules/caddytls/automation.go`, `tls.go`; `modules/caddyhttp/server.go`) and certmagic v0.25.6 (`handshake.go`, `config.go`, `async.go`, `certificates.go`). Facts taken from them are cited with file and line as `systems` reported them; step 1 re-checks each one in a run.

## Revision 1 (review fixes)

Where reviewers disagreed, the choice and the reason are in the "Resolution" column. `security` and `accessibility` win ties on their own topics.

### `reviewer`

| # | Finding | Resolution |
|---|---|---|
| R1 | Domain load isolation has no mechanism | **Dropped** (agrees with systems S7). The generator alone decides which domains go in (D4); a load that fails after the domain set changed keeps the previous config and reports the error; port isolation is unchanged. `TestKBadNewDomainsCostAtMostKPlusOneLoads` is replaced by `TestGeneratorRejectedDomainCostsNoLoad` and `TestFailedDomainSetLoadLeavesTableAndConfigUnchanged`. |
| R2 | Every reload restarts ACME for failing names | **New D10a**: failing names are counted per hour from `cert_failed` events and **paused** (left out of `automate`) before Let's Encrypt's limit, and during a rate-limit window; a scheduled job resumes them. "Try again now" no longer reloads (D10). V6 and V19 measure the reset. Risk R2 updated. |
| R3 | Staging and internal certificates count as "valid" | **D6 rewritten**: "trusted" means in date **and** verifies against the system roots. The IP redirect, IP sign-in refusal (D14) and re-enrol prompt need a trusted panel certificate. Staging is now **per domain** and refused while the domain holds a trusted certificate (D9). Tests added. |
| R4 | Uploads missing from D6; the "nothing uploaded" handshake | D6 now reads the cache **or** the upload map. `:80` redirects whenever an upload is present, expired or not (D11 keeps serving it). The manager returns the panel leaf for listed names with no upload (D12, systems S2 option a), so "waiting" and `cert_key_lost` names get the fallback leaf. |
| R5 | App domain equal to a `--panel-host` name | **Refused** at add and **left out with `route_error`** at boot (D4, D16). `TestAppDomainCannotBeAPanelHost`. |
| R6 | M3b reconciliation changes D11 | Done now, not at step 1: `key_ciphertext` in `AppColumns()`; uploaded keys count for the start and `admin reset` refusal; `TestGenerateV6Fixture`; `cert_key_lost INTEGER` column instead of a shared `needs_attention` slot. |
| R7 | ADR 0004 change accepted only at the end; D1 contradicts D12 | **The maintainer accepts ADR 0004 addendum B at the step 1 gate.** D1 reworded: rule 12 holds because only database names are automated **and every on-demand path is denied** (global deny permission). Step 14 also fixes `architecture.md` (on-demand wording, control-socket section), `security.md` rule 12 and row 93, and the `proxy.go` comment. |
| R8 | HTTP-01 on `:443` behind Cloudflare | Answered by systems S12: every Caddy HTTP server, `:443` included, calls `HandleHTTPChallenge` before its handlers (`caddyhttp/server.go` L709). D5 and D18 say so; `TestChallengeAnsweredOnTheHTTPSServer`. |
| R9 | Boot order for uploads | Uploads are put into the map **before** the first load that lists them (D12, boot order). `TestUploadedCertServedFromTheFirstDomainLoad`. |
| R10 | Stop rule | Split: a named fallback is taken → Revision 2 reviewed, work continues; a finding with no fallback → stop. No-fallback items listed (V2, V5, V7). D7 has a fallback now. |
| R11 | V11/V12 scope | V11 covers `default_sni`/`fallback_sni` with the manager and exact-name matching; V12 is answered (systems S13) and kept as a test of both switch directions. |
| R12 | D12 fallback | **Adopted:** the fallback is a small custom `tls.certificates` loader reading the same map (one load per upload; the key stays out of the JSON). `load_pem` is not used. |
| R13 | Step boundary | The uploaded-name policy, manager and deny modules all move to step 5; step 4's goldens have no uploaded policy. |
| R14 | Missing named tests | Added: `TestMoveDomainIsATableSwap`, `TestCreateWithDomainIsOneTransactionAndOneLoad`, `TestAcmeEmailChangeIsOneLoad`, `TestCertKeyLostServesFallbackLeafWithItsCopy`, `TestNoRedirectForUntrustedPanelCert`, `TestAppDomainCannotBeAPanelHost`. (`acme.set` no longer switches staging, so "moves storage" became the per-domain `TestStagingDomainRefusedWhileTrusted` and `TestStagingToProductionIsOneLoad`.) |
| R15 | "Try again now" cost and limits | It now calls the tls app's `Manage` for that one name, **no reload** (V18; fallback: the button is dropped). Limits: once a minute per domain **and** 10 a minute per install. `domains.check` is limited per credential and per install. |
| R16 | Accuracy | IPv6: Go sets `IPV6_V6ONLY=0` itself on wildcard `tcp` listeners, so `net.ipv6.bindv6only` does not matter (V17 confirms); hosts with IPv6 disabled get IPv4 only; the test skips with a message there. Let's Encrypt wording: "5 failed validations per identifier per account per hour". |

### `security`

| # | Finding | Resolution |
|---|---|---|
| S-1 | "Valid" checks dates, not trust; staging plus HSTS can lock users out | D6 "trusted" (system roots, cached by SHA-256). Staging per domain, refused while the domain holds a trusted certificate, and never settable on the panel domain (D9). The IP redirect also stops after a recent `unauthorized`, `dns` or `connection` failure (S-11). `TestNoRedirectForUntrustedPanelCert` (staging, internal, custom CA). |
| S-2 | Agent re-check refuses expired uploads at boot | The agent re-checks **structure and safety only** (PEM shape, sizes, key matches leaf, key type and size). Dates and name coverage are checked only at upload in the control plane. A refused put sets `cert_put_refused` on the domain, never a silent fallback. `TestExpiredUploadStillServedAfterRestart`. |
| S-3 | The probe reaches containers and scans the LAN | **Stronger than (c): private and special addresses are never probed.** The probe dials only global unicast addresses that are not on the host, not in `meta.app_subnet`, project networks or any Docker network, not CGNAT, ULA or RFC 1918 (D8). At most 2 IPv4 and 2 IPv6 per check, one 4 s deadline. `domains.check` is `admin`. Probe nonce is exactly 32 hex characters; any other probe path is 404. The address classes live in a new minimal `internal/netpolicy` with a dial-time check (M5 extends it). Tests added. |
| S-4 | Open redirect and header injection | Targets are built from the configured name (or the already-validated literal Host) plus `r.URL.EscapedPath()` and `RawQuery`; never `RequestURI`, never the client's Host for the panel target. One Host normaliser for every lookup. `TestRedirectTargetsIgnoreAbsoluteFormAndDoubleSlash`, `TestHostNormalisationTable`. |
| S-5 | Secretbox column class | `AppColumns()`; the wrong-key start refusal test covers uploaded keys (agrees with R6). |
| S-6 | G5 prompt only resets TOTP | The prompt is a checklist: new authenticator, new password, new recovery codes, sign out other sessions, each through M2's flows. It clears only when the authenticator was changed after the trusted certificate appeared; Dismiss is audited. |
| S-7 | Origin detection trusts uploader strings | Cloudflare's published Origin CA roots (RSA and ECC) are embedded (lazily, dated, source URL); `cloudflare_origin = 1` only when the chain verifies to one of them. Step 3 test. |
| S-8 | Origin copy over-promises | Copy adds "this doesn't stop anyone reaching this server directly"; accepted risk added. |
| S-9 | App domain = `--panel-host` | Refused (R5). |
| S-10 | Plaintext keys in `DATA/caddy` | Hand-off to plan 0010: `DATA/caddy` is inside the encrypted part of the state archive and documented as sensitive as the master key. Step 8 tests `SecretPaths` and modes (0600/0700); plan 0009's `doctor` checks drift. The internal issuer's `pki` root key is named. |
| S-11 | Redirect follows a domain that changes hands | Adopted the cheap fix: no IP redirect while the newest `cert_failed` for the panel domain is `unauthorized`, `dns` or `connection` and no newer `cert_obtained` exists. |
| S-12 | Sign-in stays open on the IP after the redirect | **Adopted, and put to the maintainer as QM4a-5** (it changes product behaviour beyond QM4a-3): with a trusted panel domain and keep-IP off, session sign-in, setup and recovery routes are refused on non-loopback IP hosts with a link to the domain; Bearer-token requests stay allowed. It reopens by itself if the domain stops being trusted. |
| S-13 | "Public IP literals" undefined | Every non-loopback literal (private LAN ones included) redirects; table test. |
| Nits | CAA/DNS text; `--acme-directory` scheme; audit rows with chain; SPA key handling; exact-name manager; `domains.check` writes | All adopted: cleaned and cut like CA text; https only except loopback; audit row keeps only SHA-256, issuer and SANs; the key is never in a store, URL, history state or storage and is cleared on navigation; the manager matches exact names only; the check is `admin`. |

### `systems`

| # | Finding | Resolution |
|---|---|---|
| Y1 | Deny permission is global, not per policy | D12: the **global** `automation.on_demand.permission` is `serverdock_deny`; the uploaded policy has explicit issuers (never used). `TestDenyPermissionNeverIssuesOnDemand` covers a listed name with an empty map entry. |
| Y2 | Waiting and `cert_key_lost` names fail the handshake | Option (a): the manager returns the panel leaf for listed names with no upload. `TestWaitingUploadNameServesFallbackLeaf`. |
| Y3 | Boot order | Decrypt → `tls_cert_put` → `tls_cert_list` → first load. `TestNoUploadedNameHandshakesAgainstAnEmptyMapAtBoot`. |
| Y4 | Manager certificates are never cached | D6 reads the cache or the map; expired uploads still redirect on `:80`. |
| Y5 | "Valid" must be trusted; global staging breaks live sites | D6 trusted; staging per domain and refused while trusted (agrees with S-1). |
| Y6 | Reloads reset back-off; "Try again" as a reload | D10a pause, Try again via `Manage` (agrees with R2, R15). |
| Y7 | Domain load isolation unreachable | Dropped (agrees with R1). |
| Y8 | Panel domain depends on Docker at boot | The base config loaded at `Start` (from the database, no Docker) holds the panel domain, ACME settings, events, the uploaded policy **and the app domain names** (their host entries start as "not running" until the first route apply). `TestPanelDomainServedWithDockerDown`, `TestAppCertificatesManagedWithDockerDown`. |
| Y9 | Event path to the database | D7: a Go callback injected in server mode only, running `domains.record_cert_event` through the registry as the system invoker; nil in agent mode. It never takes the route lock, and no route-lock path holds a write transaction across `proxy_apply` (step 6 checks M3a's code). `TestEventDuringLoadUnderRouteLockDoesNotDeadlock`. |
| Y10 | Heal state on read | Adopted (D10): a trusted cached certificate newer than `cert_error_at` is ● Secure; "Setting up" with no event for 15 minutes is ▲ "No result yet". |
| Y11 | Failing names hold a goroutine and timer up to 30 days | Measured (V10 with failing names) and bounded at the domain cap; a Background work row; D10a pauses shorten it. |
| Y12 | V3 answered; non-standard ports | D5's fallback dropped. Non-standard ports set the ACME issuer's `challenges.http.alternate_port` and `tls-alpn.alternate_port`. |
| Y13 | V12 answered | Recorded; the brief window where a stale managed certificate wins during a switch is accepted. |
| Y14 | Manager handshake cost | The map holds `tls.Certificate` with `Leaf` set. |
| Y15 | Allowlist timing | Host and Origin allowlists follow the **committed** config after a successful load, for set and clear. |
| Y16 | Upgrades; doc corrections | Recorded: 0006 is additive; step 14 fixes the three stale texts. |

### `footprint`

| # | Finding | Resolution |
|---|---|---|
| F1 | Second ticker: approved with conditions | Exact counts per state in the rule 3 amendment and in `TestAppTickerCountsPerState`; not rebuilt by a table swap, certificate-map swap or event. The rejected alternative (sharing the panel's `reverse_proxy`) is recorded. If V15 shows ports and domains can share one server, one `reverse_proxy` is used and the amendment is dropped. **The amendment and the Background work row land in step 4.** |
| F2 | Internal issuer's `pki` timer | Golden: no `pki` app unless `--tls-issuer internal`; Background row; S12 reports the Pebble/ACME variant. |
| F3 | ARI at idle | V10 records the cadence; the certmagic Background row says "with domains: renew check and ARI fetch per certificate, CA-paced" (step 4). ARI kept; OCSP stays off. |
| F4 | Nothing guards the no-domain estimate | No-domain golden asserting absences (no ACME policy, `automate`, events app, `pki`, route B; listed differences only). S2 RSS recorded at step 4. |
| F5 | S12 method | Idle window starts after issuance and after the ACME client's idle connections close; two numbers (same process, after restart); median of per-run medians; `bench/run.sh` scenario 12, report-only, runnable in CI with Pebble; ≤ 61 MB kept. |
| F6 | Issuance peak for one name only | Also N = 10 at once; certmagic's concurrency from source (V20); memory at the cap of 200 stated. |
| F7 | S4 checkpoints | Every Go step records the CI full-run S4 median against M3b's; local QUICK S4 only as a same-machine A/B screen; **step 5 stops if the median is above 47.4 MB**; step 14 is the release number with VmHWM as a watch figure. |
| F8 | S4 bench burst through `:80` | Step 4 asserts the burst still gets 308 (`TestS4BurstHostIsAPanelHost`). |
| F9 | Binary method; lazy tables | Comparison named (same toolchain, `-trimpath`, server build, gzip); step 14 against M3b's released binary; the Cloudflare prefixes, Origin roots and copy tables built with `sync.OnceValue` and covered by `nopkginit`. |
| F10 | SPA poll | `domains.list` never runs DNS or the probe (one database read plus one `cert_status` op); back-off to 15 s after 2 minutes; listed in architecture's SPA timers; the idle-request test covers Overview with a "Setting up" domain. |
| F11 | Minor | HMAC key created on first `:80` provision in server mode. The `load_pem` copy concern is gone (R12). **Pushed back** on deleting stored files when a domain is removed: see [Pushed back](#pushed-back-in-revision-1). |

### Pushed back in Revision 1

- **Deleting a removed domain's stored certificate files (footprint F11, optional).** Kept as D9: re-adding a name must reuse its stored certificate, because Let's Encrypt allows only 5 certificates per exact name per 7 days. Disk grows only with *distinct* names, at about 10 KB each, which is bounded in practice. M7b's housekeeping job may later remove files for names removed more than 90 days ago (note to plan 0010).
- **Security S-3(c), "collapse private results into `reach_unknown`".** Went further instead: private addresses are not probed at all, so there is nothing to collapse. Security's goal is met more strongly; the cost is that a homelab name pointing to a LAN address other than the host's own always shows "unknown".

## Entry gate

1. **M3b is merged** (PR #15) with its CI bench numbers recorded (S2, full S4 median, binary gzip). M4a uses its secretbox classes and migration 0005, and M3b's numbers are the M4a baseline.
2. **This plan is approved by `reviewer`**, with sign-off from `security` (required), `systems` (required) and `footprint` (required for the ticker amendment).
3. **The maintainer has answered QM4a-1 to QM4a-5.**
4. **Step 1 gate.** Step 1 (the spike) finishes before any other step starts. Its findings go into this plan as Revision 2.
   - A finding that only selects a **named fallback** (D7, D10, D12, V15's two outcomes) is reviewed by the step's reviewers, and work continues.
   - A finding with **no fallback** (V2, V5, V7) stops the milestone until the plan is revised.
   - **The maintainer accepts ADR 0004 addendum B** (D1, D2, D3, D12) before step 2 starts.

## Goal

1. **A service can have domains.** Each domain serves the service's container port over HTTPS on `:443`, with HTTP/1.1 and HTTP/2.
2. **Certificates are automatic by default** (Let's Encrypt over ACME, HTTP-01 and TLS-ALPN-01), **or uploaded per domain** (a chain plus a private key, for example a Cloudflare Origin CA certificate).
3. **TLS problems never take a running app down.** A failed issuance, a rate limit, a bad domain, an expiring or replaced certificate: none of them stops another app, the panel, or this app's existing HTTPS.
4. **M3a's reload guarantees hold.** Deploys, rollbacks, restarts, certificate events, certificate uploads and "Try again now" never reload the proxy. Exposure changes (public ports, domains, the panel domain) reload it, as public ports already do.
5. **Diagnostics that say what to do.** DNS, reachability and certificate problems are shown in plain words with the fix; anything ServerDock cannot decide is shown as "unknown", never guessed.
6. **The panel can have its own domain**, with a trusted certificate, HSTS, the IP panel redirecting to it only while its certificate is trusted, a break-glass to keep the IP panel, and a re-secure checklist (G5, G15).
7. **IPv6:** clients reach the panel and apps over IPv6; diagnostics check AAAA records.
8. **Footprint:** S2 ≤ 61 MB, S4 ≤ 46.9 MB, **no new timer of ours** (the D10a resume job uses the existing scheduler timer), no new runtime dependency.

## Out of scope

- **Wildcard domains and DNS-01** (Phase 2). An uploaded wildcard certificate is allowed (D11), but each name is still added as its own domain.
- **Redirects, `www` ↔ apex redirects, basic auth, custom error pages, path routing** (Phase 2). Two names for one app are two domains.
- **Real client IPs behind Cloudflare** (`CF-Connecting-IP`, trusted proxies), **limiting a domain to Cloudflare's addresses**, and the "is anything bypassing the CDN" check (Phase 2, `features.md` §4). Apps see Cloudflare's address in `X-Forwarded-For`, and the UI says so.
- **Cloudflare Tunnel** (Phase 2).
- **HTTP/3** (no UDP listener, kept from M2).
- **IPv6 container networks and IPv6-only remote agents.** The app and project networks stay IPv4; Caddy proxies IPv6 clients to IPv4 containers (D17).
- **An internal CA for private names** (Phase 2). A hidden `--tls-issuer internal` flag exists for the bench and tests only (D9).
- **Certificates for IP addresses.**
- **An uploaded certificate, or test certificates, for the panel domain.** The panel domain uses production ACME only.
- **Notifications for certificate problems** (M8). M4a shows them in the panel.
- **Domains on remote agents.** Every new op is `LocalOnly`.
- **Passkeys** (M4b, plan 0013). M4a records that the panel domain becomes the relying-party ID.

## Decisions

Each decision is numbered so reviews and later plans can cite it. Facts not yet confirmed in a run are marked **"verify at step 1"** and listed in [step 1](#steps-each-one-pr-sized-in-order). Facts `systems` read in the pinned sources are cited with file and line.

1. **D1. Certificate names are listed explicitly; every on-demand path is denied.** ACME-sourced domains go into the tls app's `certificates.automate` list, generated from the database. **Rule 12 holds because only names an admin added are ever automated, and the global `automation.on_demand.permission` is a deny-all module** (D12), so no handshake can make Caddy order a certificate. This replaces ADR 0004's "on-demand TLS gated by our DB" and is recorded in **ADR 0004 addendum B, accepted by the maintainer at the step 1 gate**. Why explicit names: issuance and renewal start as soon as a domain is saved, not at a visitor's first handshake, and diagnostics can show progress. The cost is that adding or removing a domain is a proxy reload (D3).

2. **D2. One HTTPS server for the panel and every domain; per-request answers come from the in-memory table.** `:443` can only be held by one Caddy server, so the panel server becomes the **HTTPS server**. Its routes:
   1. **Panel hosts** (IP literals, `localhost`, `--panel-host` names, the panel domain) → the `serverdock_panel` handler (the IP → domain redirect and the IP sign-in refusal, D14) → the panel's existing `reverse_proxy` to the control-plane socket. HSTS is added only on the panel domain (D15).
   2. **Every other host** → the `serverdock_app` handler in **host mode** (looks the normalised `Host` up in the table: upstream, static page, or 421 for an unknown name) → **one** app `reverse_proxy` dialing `{http.vars.sd_upstream}`.

   The public-port server (plain HTTP, one listener per public port, M3a) is unchanged; its handler stays in port mode. The table gains a host map beside the port map and is swapped atomically as one value, so a deploy switch updates a service's port and its domains together. **Unknown hosts are answered by Caddy with 421 and never reach the control plane.**
   - **Host normalisation, one function for every lookup** (route A matching, route B, `:80`): lowercase, strip the port (bracketed IPv6 aware), strip one trailing dot, ASCII only (a non-ASCII Host is 421). Table test `TestHostNormalisationTable`.

3. **D3. What reloads the proxy.** The Caddy config depends only on things an admin changes deliberately; everything that changes by itself goes through the table, the certificate map or the certificate cache.

   | Change | Proxy effect |
   |---|---|
   | Deploy switch, rollback, redeploy, restart, maintenance page, "not running" | table swap, **no load** (M3a, unchanged) |
   | Certificate obtained, renewed, failed or expired | **nothing**: the handlers read trust and validity per request (D6) |
   | Uploading or replacing a certificate for a domain that already uses an upload | certificate-map swap, **no load** (D12; fallback: one load) |
   | "Try again now" on a failed automatic certificate | the tls app's `Manage` for that one name, **no load** (D10; V18) |
   | Moving a domain to another service; keep-IP toggle | table swap, no load |
   | Adding or removing a domain; switching a domain between automatic and uploaded, or between test and production certificates; a D10a pause or resume | **one load** |
   | Setting, changing or clearing the panel domain; changing the ACME email | one load |
   | Adding, changing or clearing a public port | one load (M3a, unchanged) |

   Every load keeps Revision 9's behaviour: a connection being opened at that instant can be closed before its request is read, on every app and the panel. **A load also restarts certmagic's attempts for every failing automatic name** (`ManageAsync` is tied to the app context, Caddy `tls.go` ~L630, certmagic `async.go` `doWithRetry`); D10a bounds what that costs.
   - **No per-domain load isolation.** The generator decides which domains go in (D4). If a load fails after the domain set changed, Caddy keeps the previous config, the applier keeps the previous table, and the error is reported on the action and in the log. Port bind isolation is unchanged from M3a.

4. **D4. Per-route validation, and boot from the database.** The route generator validates each domain on its own: name rules (D16); its service exists and has a container port; the name is unique; **it is not the panel domain and not one of the current `--panel-host` names** (which can change between restarts). A failing domain is **left out** with `route_error` and a reason; the rest load. **The config is always generated from the database**, never from a file (Caddy's `persist: false` stays).
   - **Boot order** (systems Y3, Y8): (1) decrypt uploaded keys and fill the manager map with `tls_cert_put`, then compare `tls_cert_list`; (2) `Start` loads the **base config from the database, with no Docker call**: the panel and its leaf, the panel domain, ACME settings, the events subscription, the uploaded-name policy, **and every valid app domain** (route B present; host entries "not running" until the first route apply); (3) the reconciler's first route apply swaps in real upstreams and adds public ports (a load only if ports exist). So certificates for the panel and apps are managed even while Docker is down, and no uploaded name ever handshakes against an empty map.

5. **D5. Challenges: HTTP-01 and TLS-ALPN-01, both on.** Caddy enables both by default and tries the other when one fails ([Caddy, Automatic HTTPS](https://caddyserver.com/docs/automatic-https); [RFC 8555 §8.3](https://www.rfc-editor.org/rfc/rfc8555#section-8.3), [RFC 8737](https://www.rfc-editor.org/rfc/rfc8737)). TLS-ALPN-01 helps when a provider blocks port 80; HTTP-01 is the one that works through Cloudflare's proxy.
   - **Every Caddy HTTP server answers HTTP-01 before its handlers, whatever `automatic_https` says** (`caddyhttp/server.go` L709, systems Y12). So `:80`, `:443` (which matters when Cloudflare follows its own HTTP→HTTPS redirect to the origin) and the public-port server all answer challenge paths; that is harmless.
   - **`:80`** is answered by one handler, `serverdock_http`, after Caddy's challenge handling: the diagnostics probe (D8); the redirects (D6, D14); anything else 421. There is no `reverse_proxy` on `:80`, so plain HTTP never reaches an app through a domain.
   - TLS-ALPN-01 with our TLS connection policy (`default_sni`/`fallback_sni` = `localhost`): **verify at step 1** (V4).
   - **Non-standard listen ports** (behind Docker port mapping, and the Pebble tests): certmagic's solvers would bind `:80`/`:443` themselves when free, so the ACME issuer sets `challenges.http.alternate_port` and `challenges.tls-alpn.alternate_port` to the listen ports (systems Y12). The external ports must still be 80 and 443 for a real CA.

6. **D6. Trust and validity are read per request, never tracked by us.** Two predicates, both computed in the handlers (which get the tls app in `Provision`) and in `cert_status`:
   - **`present(name)`**: an uploaded certificate is in the manager map (expired or not), **or** a managed certificate for the name is in Caddy's cache and in date. Manager certificates are never cached by certmagic (`handshake.go` L352-359), so the map is checked first.
   - **`trusted(name)`**: a managed certificate in date that **verifies against the system roots** (`x509.Certificate.Verify` with the system pool; results cached by SHA-256 in a map bounded at 2 × the domain cap, entries dropped when the certificate leaves the cache). Staging, `--tls-issuer internal` and private-directory certificates are present but not trusted.
   - **`:80` for an app domain:** `present` and not a test-certificate domain → `308` to HTTPS; otherwise a static 503 page "HTTPS for this address isn't ready yet. The site owner can see why in ServerDock." with `Retry-After: 60` (QM4a-2). A test-certificate domain gets the variant "This address uses test certificates that browsers don't trust; open https://… directly to test it." An expired upload still redirects (D11 keeps serving it; diagnostics show ✕).
   - **`:80` and `:443` for panel hosts:** see D14; the panel redirect needs `trusted`.
   - The cache lookup API at Caddy v2.11.9 and its cost: **verify at step 1** (V7, no fallback).

7. **D7. Certificate events update the database through an in-process callback.** A small `events.handlers.serverdock_certs` module (registered lazily in server mode) subscribes to `cert_obtained` and `cert_failed` only (never a per-handshake event).
   - **The path:** the module calls a Go function injected only in server mode (nil in agent mode, golden test). It runs `domains.record_cert_event` through the registry as the system invoker and writes `cert_obtained_at`, or `cert_error_*` and the D10a counters, with a 2 s bound, in certmagic's goroutine. No new goroutine. A failed write is logged and dropped; the read rules (D10) heal the display.
   - **No deadlock:** the callback never takes the route lock, and no route-lock path holds a database write transaction across `proxy_apply` (step 6 checks M3a's code and changes any path that does). `TestEventDuringLoadUnderRouteLockDoesNotDeadlock`.
   - Event names, payload fields and synchronous `Emit`: **verify at step 1** (V8). **Fallback** if events are unusable: no database writes; the certificate state comes only from `cert_status` and the D10 read rules (errors shown as "No result yet" without the CA's reason), D10a counts nothing and a rate-limit window is not seen, and the plan's diagnostics copy says less. M8's expiry alerts then use only the daily housekeeping job.

8. **D8. DNS pre-checks run only on demand, in the control plane, say "unknown" when they cannot decide, and never probe private addresses.** `domains.check` (`admin`; also run by the Add form before saving):
   1. resolve A and AAAA with the host's resolver (one overall 4 s deadline for the whole check, "as seen by this server");
   2. compare each address with the host's interface addresses (decisive for "points here");
   3. for addresses not on an interface, **probe at most 2 IPv4 and 2 IPv6 addresses, and only if they are global unicast**: not loopback, link-local, metadata, multicast, unspecified, RFC 1918, CGNAT (100.64/10), ULA (fc00::/7), documentation ranges, `meta.app_subnet`, any project network or any Docker network subnet (read just before). The probe is `GET http://<addr>/.well-known/serverdock/probe/<nonce>` with `Host: <name>`, port 80, no redirects, no proxy, 256 bytes read. The nonce is exactly 32 lowercase hex characters; the `:80` handler answers that shape with `HMAC-SHA256(k, nonce|host)` and gives 404 for any other path under `/.well-known/serverdock/`. `k` is random, created on the first `:80` provision in server mode, and lives only in memory. A matching answer proves the address reaches this server (also through NAT or a forwarding proxy);
   4. an address in Cloudflare's published ranges (an embedded, dated list from [cloudflare.com/ips](https://www.cloudflare.com/ips/), built lazily) is "behind Cloudflare's proxy" and is not probed;
   5. CAA records through the DNS library certmagic already links (`github.com/miekg/dns`; V14), else CAA problems come only from the ACME error.
   - **Private addresses that are not on the host** get `reach_unknown` without any request ("points to a private address that isn't this server's"), so the check cannot map a LAN or containers.
   - The dial-time address check lives in a new minimal **`internal/netpolicy`** (the rule 10 address classes plus a `net.Dialer.Control` check on the IP actually dialed). M5 (plan 0007) extends it with https-only, redirects and the per-target allowlist.
   - A server that cannot reach its own public address (no hairpin NAT) gets `reach_unknown`. **ServerDock cannot test from inside whether a cloud firewall lets the internet reach ports 80 and 443**; the copy says so, and an ACME connection error later names the firewall.
   - Everything taken from DNS (addresses, CAA values) is cleaned with `agent.CleanText`, cut, stored in `dns_check_json` and rendered as text.
   - `domains.list` never runs a lookup or the probe (footprint F10).

9. **D9. CA choice: Let's Encrypt only; test certificates per domain; other directories by console flag.**
   - Default issuer: one ACME issuer, Let's Encrypt production. **No ZeroSSL fallback** (Caddy's default adds it).
   - **Test certificates are a per-domain option** ("Use Let's Encrypt staging for this domain: test certificates, not trusted by browsers"). Test and production names sit in two automation policies. **Turning test certificates on is refused while the domain has a trusted certificate** (switching issuer would make Caddy's cleanup evict the production certificate, `tls.go` L538-575, systems Y5); turning them off is always allowed (production certificates are reloaded from storage if present). **The panel domain never uses test certificates.** This replaces Revision 0's global staging switch, which would have broken every live site.
   - Settings › HTTPS keeps only an optional contact email (Let's Encrypt no longer sends expiry emails, [ended 4 June 2025](https://letsencrypt.org/2025/06/26/expiration-notification-service-has-ended.html)).
   - Console flags: `--acme-directory URL` (**https only**, except a loopback host for tests), `--acme-ca-root FILE` (PEM roots trusted **only** for the ACME directory), and the hidden `--tls-issuer internal` (Caddy's internal issuer with `install_trust: false`, for the bench and tests only; it adds the `pki` app and its root key under `DATA/caddy`, and its maintenance timer is measured at step 1 and listed as Caddy's). With a private directory or the internal issuer, certificates are not `trusted` (D6), so the panel never redirects to them.
   - **Rate limits** ([Let's Encrypt](https://letsencrypt.org/docs/rate-limits/)): 50 certificates per registered domain per 7 days; **5 per exact set of names per 7 days**; **5 failed validations per identifier per account per hour**; 300 new orders per account per 3 hours; 10 new accounts per IP per 3 hours. Caddy issues one certificate per name. ServerDock therefore **keeps certificates in storage when a domain is removed**, so re-adding a name reuses it (`ManageAsync` loads from storage first, systems Y13). Caddy's own retries back off up to a day for up to 30 days and try Let's Encrypt staging first after a failure ([Caddy docs](https://caddyserver.com/docs/automatic-https)); whether that applies to a custom directory: V9. A load restarts this cycle (D3), which D10a bounds.
   - **Shorter lifetimes:** Let's Encrypt plans 64-day certificates from 10 February 2027 and 45-day from 16 February 2028 ([announcement](https://letsencrypt.org/2025/12/02/from-90-to-45.html)). certmagic renews by remaining lifetime and ARI; ServerDock's thresholds for automatic certificates are relative to lifetime (D10).
   - OCSP stapling stays disabled. ARI stays on.

10. **D10. Certificate states, read rules and "Try again now".** A domain's certificate is shown as one of: **● Secure** (a trusted or uploaded in-date certificate is served), **… Setting up HTTPS**, **◇ Test certificate** (present, test domain), **⏸ Paused** (D10a), **▲ Needs action**, **✕ Expired**, **◌ Unknown** (the agent did not answer).
    - **Read rules (heal themselves, no timer):** a present certificate whose NotBefore is after `cert_error_at` means the error is old (● Secure); "Setting up" with no event for 15 minutes since the domain was added or last resumed becomes ▲ "No result yet"; ▲ also when the last attempt failed, or when less than a sixth of an automatic certificate's lifetime is left and a renewal failed, or when an uploaded certificate is within 14 days of expiry.
    - The Overview "Needs attention" list shows every ▲, ✕ and ⏸ from M4a.
    - **"Try again now"** calls the tls app's `Manage` for that one name from the module that already holds it: **no reload**. Limits: once a minute per domain, 10 a minute per install, refused while paused or during a rate-limit window. Its dedupe and back-off behaviour: **verify at step 1** (V18). **Fallback:** the button is dropped and the copy says "ServerDock retries automatically; next attempt about <time>".

11. **D10a. Pausing failing names to stay under Let's Encrypt's limits** (reviewer R2, systems Y6). Each `cert_failed` event for an automatic name increments a counter in a one-hour window on the domain row. **A name with no trusted certificate in storage is left out of `automate` ("⏸ Paused") while** (a) its window count has reached the threshold `P` or (b) its last error was a rate limit and `cert_retry_after` is in the future. `P` is set at step 1 from V19 so that ServerDock's worst case stays at or under 4 failed validations per name per hour (default `P = 2` until measured). A name that **has** a trusted certificate is never paused, because removing it from `automate` would evict the certificate it is serving.
    - Pausing and resuming are loads (one each; they batch when several names change together). The resume is a `domains.resume_acme` job on the **existing scheduler "next due" timer** (rule 3; the timer exists only while some name is paused), run by the system invoker (unattended work, listed in `security.md`).
    - The copy: "Paused to stay under Let's Encrypt's limits after repeated failures. ServerDock tries again at 14:20 UTC. Fix the problem shown below first."

12. **D11. Bring-your-own certificate per domain (maintainer decision 2026-12-01).** Each app domain has one **certificate source**: **automatic** (ACME, the default) or **uploaded** (a chain plus a private key). The main use is a **Cloudflare Origin CA certificate** behind Cloudflare in "Full (strict)" mode.
    - **Storage.** The chain is stored as text (public). The private key is sealed with M3b's secretbox under the master key, AAD `domain_certificates/<domain name>/key` (domain names are never edited, so the AAD has no row id). **`key_ciphertext` is in `secretbox.AppColumns()`**, so M3b's start and `admin reset` refusal (app ciphertexts present with a missing, wrong or unusable key) counts uploaded keys. **The key is never returned, logged, shown again or sent to MCP; there is no reveal**, only replace or switch to automatic. Upload, replace and switch are audited; the audit row holds the SHA-256, issuer and SANs, never the key (`sd:"secret"`) and not the chain.
    - **`--forget-app-secrets`** (M3b) also deletes uploaded keys after listing those domains, and sets `cert_key_lost = 1` on each. Such a domain serves the fallback leaf (D12) until a new upload or a switch to automatic; nothing switches to ACME by itself.
    - **Validation at upload, in the control plane, before anything is stored** (each refusal names the problem in plain words and never echoes PEM):
      - **size** before parsing: chain ≤ 32 KiB, key ≤ 16 KiB, at most 5 certificates;
      - **PEM only:** `CERTIFICATE` blocks in the chain; one `PRIVATE KEY`, `RSA PRIVATE KEY` or `EC PRIVATE KEY` block; anything else (including encrypted keys, `Proc-Type: 4,ENCRYPTED`, or non-whitespace text between blocks) is refused with "upload the key without a passphrase";
      - **the key matches the leaf** (`tls.X509KeyPair`);
      - **the leaf covers the domain** (`x509.Certificate.VerifyHostname`; a wildcard covers exactly one label);
      - **dates:** not valid yet by more than 5 minutes, or expired: refused; fewer than 14 days left: accepted with a warning;
      - **chain order:** the leaf (the certificate that matches the key) must be first; otherwise the chain is reordered and the user is told; each certificate must be signed by the next one present (`CheckSignatureFrom`). The chain is **not** checked against system roots;
      - **strength:** RSA 2048–8192 bits, or ECDSA P-256/P-384; other key types refused; a leaf signed with SHA-1 or MD5 refused; the leaf must not be a CA and its extended key usage must include server authentication or be absent.
    - **The agent re-checks structure and safety only** (PEM shape, sizes, key matches leaf, key type and size). Dates and name coverage are never re-checked after upload, so an expired upload or a check tightened in a later release never silently drops a certificate at boot. A put the agent refuses sets `cert_put_refused = 1` on the domain with its own copy.
    - **Cloudflare Origin CA recognition:** Cloudflare's published Origin CA roots (RSA and ECC) are embedded, dated, with their source URL ([Cloudflare, Origin CA](https://developers.cloudflare.com/ssl/origin-configuration/origin-ca/)), built lazily. `cloudflare_origin = 1` only when the leaf's chain verifies to one of them; issuer strings are not trusted. Cloudflare says these certificates only protect traffic between Cloudflare and the origin, and visitors see errors if the proxy is paused or off (same source).
    - **Lifecycle.** Expiry is computed when read (no timer): **30 days** left shows ◇ "Expires in N days"; **14 days** adds ▲ to Overview "Needs attention"; **3 days** makes it urgent (first in the list). Expired is ✕. Cloudflare sends no expiry notices for Origin certificates (same source). M8 notifies at the same thresholds from the daily housekeeping job (note to plan 0011). **An expired upload keeps being served** and keeps the `:80` redirect (D6).
    - An uploaded certificate is never sent to a CA, never renewed by ServerDock, and never in `automate`.

13. **D12. How an uploaded certificate reaches Caddy: a certificate-manager module reading an in-memory map, never the JSON config.**
    - **Preferred:** a `tls.get_certificate.serverdock` module reads one `atomic.Pointer` to an immutable map `name → *tls.Certificate` (with `Leaf` set, so certmagic does not parse the leaf on every handshake, `certificates.go` L505-517). One automation policy lists the **uploaded names** as subjects with this manager and explicit issuers (never used). **Any policy with managers runs in on-demand mode, and the permission comes only from the global `automation.on_demand.permission`** (`caddytls/automation.go` L294-340, systems Y1), so the global permission is **`tls.permission.serverdock_deny`**, which refuses every name. Without it, a manager that returned nothing would let Caddy order a certificate during a visitor's handshake.
    - **Exact names only:** the manager answers only for a name that is exactly in its map, never by matching SNI against wildcards.
    - **No upload yet** (`byo_waiting`, `cert_key_lost`, `cert_put_refused`): if the manager returned nothing, the deny would fail the handshake before certmagic's default-certificate fallback (`handshake.go` L352-366, L395+, systems Y2). So the manager **returns the panel leaf** for a listed name without an upload. Visitors see a certificate warning (browsers) or Cloudflare error 526, which the copy says.
    - **Replacing a certificate is one pointer swap:** no reload; new handshakes get the new certificate, open connections keep the old one, so no request is dropped. The private key never appears in the Caddy JSON config.
    - Manager semantics with our `default_sni`/`fallback_sni`, the on-demand mode and the cache order: **verify at step 1** (V11). **Fallback:** a small custom `tls.certificates.serverdock` loader module that reads the same map at provision. Uploading or replacing then costs one load; the key still stays out of the JSON config.
    - **Switching sources** is one load each way. Automatic → uploaded: the old managed certificate may still win for a moment, because Caddy starts the new app before cleaning up the old one and the cache is read before managers (`tls.go` L528-575, systems Y13); accepted. Uploaded → automatic: visitors get the fallback leaf until Let's Encrypt issues; the dialog says so.
    - The agent receives certificates through `tls_cert_put` / `tls_cert_drop` (D13), one per request.

14. **D13. Agent ops (all `LocalOnly`, op protocol v1, strict decode, capped results).**

    | Op | Args | Result | Rules |
    |---|---|---|---|
    | `proxy_apply` (changed) | adds `domains: [{host, upstream \| static, test}]`, `panel: {domain?, keep_ip}`, `acme: {directory, email?, ca_root_file?, issuer}`, `uploaded: [host]` | unchanged (no per-domain failure list) | hosts canonical A-labels (D16); at most 200 domains; upstreams as in M3a; the remote agent never builds an app server or domain routes (golden unchanged) |
    | `cert_status` | `hosts` (≤ 200) | per host: `source`, `present`, `trusted`, `not_before`, `not_after`, `issuer`, `sha256` | public data only; reads the cache and the map |
    | `tls_cert_put` | `host`, `chain_pem`, `key_pem` | `{sha256}` | structure and safety re-check only (D11); `key_pem` never echoed, logged or in an error; request ≤ 64 KiB (`TestWorstCaseCertPutFitsTheRequestLine`) |
    | `tls_cert_drop` | `host` | `{}` | |
    | `tls_cert_list` | — | `[{host, sha256}]` | for the boot comparison |
    | `cert_manage` | `host` | `{}` | "Try again now" (D10); only for a name in `automate` |

15. **D14. The panel domain.**
    - **Setting it** is `panel.set_domain` (admin, **Sensitive**: fresh 2FA, tokens denied, `SessionOnly`). The flow runs the DNS check first. Saving is one load; **the Host and Origin allowlists follow the committed config after a successful load** (systems Y15), for set and clear.
    - **"The panel domain is trusted for redirects"** means: `trusted(panel domain)` (D6), **and** no `cert_failed` of kind `unauthorized`, `dns` or `connection` newer than the last `cert_obtained` (security S-11: the name may have changed hands), **and** keep-IP is off.
    - **The IP → domain redirect** happens only while that holds. It applies to `GET` and `HEAD` requests on **every non-loopback IP literal** (public or private) and on `--panel-host` names, on `:443` and `:80`: `308` to `https://<panel domain>` + `r.URL.EscapedPath()` + `?RawQuery`. The target is built only from the configured name; `RequestURI` and the client's Host are never used (`TestRedirectTargetsIgnoreAbsoluteFormAndDoubleSlash`: absolute-form targets, `//evil` paths, encoded CR/LF, Hosts with ports or trailing dots). **Not redirected** (QM4a-3): `localhost`, `127.0.0.1`, `::1` (SSH tunnels) and `/api/` requests. When the condition stops holding, the IP panel answers again instead of redirecting to a broken page.
    - **IP sign-in refusal (QM4a-5, security S-12).** While the panel domain is trusted for redirects, the session sign-in, setup and recovery-code routes answer 403 on non-loopback IP hosts with "Sign in at https://<panel domain>". Requests with `Authorization: Bearer` stay allowed, and existing IP sessions keep working until they expire. It lifts by itself when the condition stops holding.
    - **Break-glass, two ways, both audited:** the Settings switch "Keep the panel working on the IP address" (`panel.set_keep_ip`, Sensitive), and the server flag **`--panel-keep-ip`** for an admin who cannot reach the panel (edit the unit, restart). At start, when the flag's value differs from the last start, the server writes an audit row through the system invoker and logs it.
    - **Sessions** are host-scoped `__Host-` cookies, so the first visit to the domain needs a new sign-in; the UI says so.
    - **Re-secure checklist (G5, security S-6).** When the panel domain is first trusted for redirects (seen on its `cert_obtained` event or lazily on a `panel.status` read), `meta.totp_reenrol = pending`. Settings › Security and Overview show: "Your sign-in was set up over a self-signed connection, which someone on the network could have watched. Now that the panel has a trusted certificate: 1. set up your authenticator again, 2. change your password, 3. make new recovery codes, 4. sign out other sessions", each linking to M2's flow (step 10 confirms each flow exists; a missing one is added as a small action). It clears when the authenticator was changed after the trusted certificate appeared; "Dismiss" clears it and is audited.
    - **Passkeys (M4b):** the change dialog says "Changing this later signs you out everywhere and, once passkeys exist, removes them".
    - **The panel domain must not be** an app domain, one of `--panel-host`, an IP literal, or a reserved name (D16).
    - **Panel behind Cloudflare's proxy:** warned against, not refused (QM4a-4).

16. **D15. HSTS on the panel domain only, without `includeSubDomains` or `preload`.** A `headers` handler adds `Strict-Transport-Security: max-age=31536000` (QM4a-1) **only when `Host` is the panel domain**. Browsers ignore HSTS received over a connection with certificate errors ([RFC 6797 §8.1](https://www.rfc-editor.org/rfc/rfc6797#section-8.1)). Because the panel domain never uses test certificates (D9), no setting can put an HSTS-pinned panel name on an untrusted certificate.

17. **D16. Domain name rules (fuzzed).** Trimmed; one trailing dot removed; IDNA (UTS 46, lookup profile) to ASCII; lowercased. Then: total ≤ 253; labels 1–63 letters, digits and hyphens, no leading or trailing hyphen; at least two labels; last label not all digits; no IP literal; no `*`; not `localhost` and not under `.localhost`, `.local`, `.internal`, `.test`, `.example`, `.invalid`, `.onion`, `.home.arpa`; **not one of the current `--panel-host` names**. Public-suffix-only names are refused by the CA, and the error is shown. The UI shows the Unicode form and, when it differs, the ASCII form. `golang.org/x/net/idna` must already be linked (V14). At most **10 domains per service and 200 in total**.

18. **D17. IPv6: dual-stack ingress, IPv4 containers.** Caddy's wildcard listeners accept IPv6: Go sets `IPV6_V6ONLY=0` itself for wildcard `tcp` listeners, so `net.ipv6.bindv6only` does not matter (V17 confirms); hosts with IPv6 disabled get IPv4 only, and `TestListenersAcceptIPv6` skips there with a message. Upstreams stay IPv4. Diagnostics check AAAA records, and a wrong AAAA record is a named problem, because **Let's Encrypt prefers IPv6 when a name has an AAAA record and falls back to IPv4 only on a network-level failure of the first HTTP-01 request** ([Let's Encrypt, IPv6 support](https://letsencrypt.org/docs/ipv6-support/)). Settings › HTTPS lists the host's public interface addresses to put in DNS.

19. **D18. Cloudflare and other proxies.**
    - **Automatic HTTPS through Cloudflare's proxy works with HTTP-01**; TLS-ALPN-01 cannot (Cloudflare terminates TLS). If Cloudflare redirects the challenge to HTTPS, it reaches `:443`, which answers challenges too (D5). Community reports say WAF rules, Bot Fight Mode or cache rules on the challenge path can break HTTP-01 ([Let's Encrypt community](https://community.letsencrypt.org/t/fyi-for-github-pages-or-vercel-netlify-with-cloudflare/231054), [Cloudflare community](https://community.cloudflare.com/t/let-lets-encrypt-bot-bypass-always-use-https/200274)); these are anecdotal, the copy names them as things to check, and the behaviour is **verified at step 11 on a real zone**.
    - **Diagnostics** report: "behind Cloudflare's proxy" (D8); an Origin certificate whose name does **not** resolve to Cloudflare (grey cloud): "Browsers will reject this certificate"; for any domain, the certificate this server actually serves for the name (a local TLS handshake to `127.0.0.1:<https port>` with that SNI: subject, issuer, expiry, SHA-256, covers the name or not), so "the served certificate doesn't cover this name" (Cloudflare error 526) is caught.
    - **Other CDNs or proxies** show as "points to another server" unless the probe confirms they forward to here.

20. **D19. Storage and backup of certificate material.** Caddy's storage stays `DATA/caddy`: the ACME account key, managed certificates and **their private keys, unsealed**, locks, and with `--tls-issuer internal` the `pki` root key. `DATA/caddy` is added to `datadir.SecretPaths` (excluded from `doctor --bundle`); its files must be 0600 and directories 0700 (V13; step 8 test; plan 0009's `doctor` reports drift). **Plan 0010 must put `DATA/caddy` inside the encrypted part of the state archive and document it as sensitive as the master key.** Uploaded keys live sealed in the database. `disable_storage_clean` stays on; stored certificates of removed domains are kept on purpose (D9).

21. **D20. `SD_FQDN`.** The deploy's `check` stage sets `SD_FQDN` to the service's **primary domain** (its oldest app domain), read at run time. Adding or removing a domain does not redeploy; the Domains page says "Apps see the new SD_FQDN after the next deploy".

## Design

### Overview: the proxy after M4a

```
:80   server "main"   (Caddy answers ACME HTTP-01 first)  [serverdock_http]      (no reverse_proxy)
        1 /.well-known/serverdock/probe/<32 hex>  -> HMAC(k, nonce|host); other /.well-known/serverdock/* -> 404
        2 panel hosts (non-loopback IP literals, --panel-host): GET/HEAD and panel trusted-for-redirects
             -> 308 https://<panel domain><path>?<query>     else -> 308 https://<host><port><path>?<query> (M2)
          localhost / loopback literals -> 308 https://<host><port>... (M2, never to the domain)
        3 panel domain: trusted -> 308 https://<domain>...; else 503 "not ready"
          app domain: present and not test -> 308 https://<domain>...; test -> 503 test variant; else 503 "not ready"
        4 anything else -> 421
:443  server "https"  TLS: managed certs by SNI (cache) -> manager (uploaded names) -> panel leaf (default/fallback SNI)
        (Caddy answers ACME HTTP-01 here too)
        route A: host in {IP literals, localhost, --panel-host, panel domain}
                 [headers: HSTS only for the panel domain]
                 [serverdock_panel: IP->domain redirect; IP sign-in refusal]  [reverse_proxy -> cp.sock]
        route B: any other host (only when at least one app domain exists)
                 [serverdock_app host mode: upstream | static | 421]  [reverse_proxy {http.vars.sd_upstream}]
:<port> server "apps" (M3a, unchanged): [serverdock_app port mode] [reverse_proxy {http.vars.sd_upstream}]
tls app: load_files [panel leaf]; automate [production names not paused] + [test names not paused];
         policies: ACME production; ACME staging; manager policy for uploaded names (explicit issuers, never used);
         automation.on_demand.permission = serverdock_deny (global); disable_ocsp_stapling; disable_storage_clean
events app: cert_obtained, cert_failed -> serverdock_certs -> injected callback (server mode only)
```

- **Tickers (footprint F1; amends plan 0002 rule 3's written exception, landing in step 4).** Caddy starts one upstream-health metrics goroutine (10 s ticker, in-memory gauge) per `reverse_proxy` handler. Exact counts, asserted by `TestAppTickerCountsPerState`:

  | State | Caddy metrics tickers |
  |---|---|
  | no public port, no app domain (panel domain or not) | 1 (the panel's, since M1) |
  | public ports only | 2 |
  | app domains only (an upload-waiting domain counts) | 2 |
  | both | 3 |

  The count is the same however many services or domains exist; a table swap, a certificate-map swap or a certificate event never rebuilds a ticker, only a load does. **Rejected alternative** (recorded in the amendment): route B sharing the panel's `reverse_proxy` with `sd_upstream` set to the control socket would save the ticker but put app and control-plane traffic through one handler and transport, weakening "route B never reaches the control plane". **If V15 shows that public ports and domains can share one server and one `reverse_proxy`, that is used and the amendment is dropped.**
- **One `Applier`, two hashes.** A **config hash** (port set, domain set with test flags and pause state, uploaded-name set, panel domain, ACME settings) and a **table hash** (per-port and per-host answers, keep-IP). A config change loads; a table-only change swaps the table; certificates go through `tls_cert_put`/`drop`. The table is stored after every successful load (M3a rule). A failed load changes neither.
- **Remote agents.** None of this is built in agent mode: every new module is registered lazily in server mode; the event callback is nil; the remote agent's Caddy config stays byte-identical (golden).

### Data model: migration `0006_domains.sql`

Once step 2 merges, 0006 is never edited. It is additive (no table rebuild). `foreign_keys(1)` holds.

```sql
CREATE TABLE domains (
  id                     INTEGER PRIMARY KEY AUTOINCREMENT,
  name                   TEXT NOT NULL UNIQUE,      -- ASCII form, lowercase, no trailing dot; never edited
  kind                   TEXT NOT NULL CHECK (kind IN ('app', 'panel')),
  service_id             INTEGER REFERENCES services(id) ON DELETE CASCADE,
  cert_source            TEXT NOT NULL DEFAULT 'acme' CHECK (cert_source IN ('acme', 'upload')),
  test_certs             INTEGER NOT NULL DEFAULT 0 CHECK (test_certs IN (0, 1)),
  route_error            TEXT,                      -- set by the generator when the domain is left out
  cert_error_code        TEXT,                      -- mapped code (Diagnostics)
  cert_error_detail      TEXT,                      -- cleaned CA problem text, <= 300 chars
  cert_error_at          TEXT,
  cert_retry_after       TEXT,                      -- from a rate-limit error
  cert_obtained_at       TEXT,
  cert_fail_window_start TEXT,                      -- D10a
  cert_fail_count        INTEGER NOT NULL DEFAULT 0 CHECK (cert_fail_count >= 0),
  paused_until           TEXT,                      -- D10a; NULL = not paused
  cert_key_lost          INTEGER NOT NULL DEFAULT 0 CHECK (cert_key_lost IN (0, 1)),
  cert_put_refused       INTEGER NOT NULL DEFAULT 0 CHECK (cert_put_refused IN (0, 1)),
  dns_check_json         TEXT,                      -- last on-demand check, cleaned, display only
  dns_checked_at         TEXT,
  created_at             TEXT NOT NULL,
  CHECK ((kind = 'panel') = (service_id IS NULL)),
  CHECK (kind = 'app' OR (cert_source = 'acme' AND test_certs = 0)),
  CHECK (cert_source = 'acme' OR test_certs = 0)
) STRICT;
CREATE UNIQUE INDEX domains_one_panel ON domains(kind) WHERE kind = 'panel';
CREATE INDEX domains_service ON domains(service_id);

CREATE TABLE domain_certificates (
  domain_id         INTEGER PRIMARY KEY REFERENCES domains(id) ON DELETE CASCADE,
  chain_pem         TEXT NOT NULL,             -- public; leaf first, as normalised at upload
  key_ciphertext    BLOB NOT NULL,             -- secretbox AppColumns, AAD "domain_certificates/<domain name>/key"
  sha256            TEXT NOT NULL,
  issuer            TEXT NOT NULL,             -- cleaned issuer DN, for display
  sans_json         TEXT NOT NULL,
  not_before        TEXT NOT NULL,
  not_after         TEXT NOT NULL,
  cloudflare_origin INTEGER NOT NULL CHECK (cloudflare_origin IN (0, 1)),
  actor_kind        TEXT NOT NULL, actor_id TEXT NOT NULL,
  uploaded_at       TEXT NOT NULL
) STRICT;
```

- **Separate flag columns, not a shared `needs_attention` slot** (M3b's `env_lost` lesson): `cert_key_lost` and `cert_put_refused` can coexist with an ACME error and are cleared by different events (a new upload, a switch to automatic, a successful put).
- **`meta` keys:** `acme_email`, `panel_keep_ip` (`0`/`1`; effective = this OR `--panel-keep-ip`), `panel_keep_ip_flag_last`, `totp_reenrol` (`pending` with a timestamp, or absent).
- **No certificate validity is copied into the database**; event facts only (D6, D10).
- **A domain with `cert_source = 'upload'` and no `domain_certificates` row** is "waiting": routed, served the panel leaf by the manager, no ACME order.
- **Fixture:** `internal/store/testdata/v6.db` generated by `TestGenerateV6Fixture` (M3b's `TestGenerateV5Fixture` pattern), with an upgrade test from `v5.db`.

### Route generation (`internal/domains`, through M3a's route lock)

- `deploy.applyRoutes` (the one route lock) reads services, active deploys, domains (with test flags and pause state), the uploaded-name set, panel domain, keep-IP, ACME settings and the current `--panel-host` list, builds port and host answers from the same per-service answer (M3a rule), validates each domain (D4), and calls `proxy_apply`. **No other code calls `proxy_apply`.** The boot's base config (D4) is built by the same generator with every host answer "not running".
- **The route lock never holds a database write transaction across `proxy_apply`** (D7).
- **Service delete** removes its domains by cascade; the route apply after it is one load if the service had domains.

### Diagnostics and the UI copy

Diagnostics run only when asked; certificate problems come from events and the read rules. Every message has a heading (the state word), what happened, and what to do. `<…>` values come from the check and are cleaned. CA problem text is untrusted (it can quote a page fetched from the domain): cleaned with `agent.CleanText`, cut to 300 characters, rendered as text.

| Code | Shown as | What happened | What to do |
|---|---|---|---|
| `dns_ok` | ● DNS points here | `<name>` points to `<addr>`, which is this server. | Nothing. "We can't test from inside whether your provider's firewall lets the internet reach ports 80 and 443." |
| `dns_reaches` | ● Reaches this server | `<addr>` isn't on this server, but a test request to it arrived here (for example through NAT or a forwarding proxy). | Nothing. |
| `dns_none` | ▲ No address records | `<name>` has no A or AAAA record yet. | At your DNS provider, add an A record for `<name>` pointing to `<ipv4>` (and an AAAA record pointing to `<ipv6>` if you use IPv6). New records can take from a few minutes to an hour to show up. |
| `dns_nxdomain` | ▲ Name doesn't exist | DNS says `<name>` does not exist. | Check the spelling, and that the domain is registered and its name servers are set. |
| `dns_elsewhere` | ▲ Points to another server | `<name>` points to `<addr>`, which is not this server, and a test request to it didn't arrive here. | Change the A record to `<ipv4>`. |
| `dns_aaaa_elsewhere` | ▲ IPv6 address is wrong | The A record is right, but the AAAA record points to `<addr6>`, which doesn't reach this server. Let's Encrypt tries IPv6 first, so the certificate will fail. | Fix the AAAA record to `<ipv6>`, or delete it. |
| `dns_cloudflare` | ◇ Behind Cloudflare's proxy | Requests for `<name>` go to Cloudflare first (orange cloud). | This works with automatic HTTPS or an Origin certificate. In Cloudflare, set SSL/TLS to **Full (strict)** once the certificate here is ready. If issuing fails, check that no Cloudflare WAF, bot or cache rule blocks `/.well-known/acme-challenge/`. Your app sees Cloudflare's addresses as visitor IPs. |
| `dns_unknown` | ◌ Couldn't check DNS | This server couldn't look up `<name>` (`<timeout \| resolver error>`). | Try again. If it keeps failing, check this server's DNS settings. |
| `reach_unknown` | ◌ Couldn't confirm | `<name>` points to `<addr>`, and ServerDock couldn't confirm it reaches this server. *(Private address:)* "It's a private address that isn't this server's; ServerDock doesn't test private addresses." *(Public:)* "Some routers don't let a server reach its own public address." | If you know `<addr>` reaches this server, continue. |
| `caa_blocks` | ▲ Your DNS blocks Let's Encrypt | A CAA record on `<zone>` allows only `<cas>`. | Add a CAA record `0 issue "letsencrypt.org"`, or upload a certificate instead. |
| `acme_connection` | ▲ Let's Encrypt couldn't connect | Let's Encrypt couldn't reach `<addr>` on port 80 or 443. | Open ports 80 and 443 to the internet in your provider's firewall (and on this server's firewall, if it has one). |
| `acme_unauthorized` | ▲ Another server answered | Let's Encrypt reached a server that isn't this one (an old server, a parked page, or a proxy that doesn't forward to here). | Make sure every A and AAAA record for `<name>` points to this server. |
| `acme_dns` | ▲ Let's Encrypt couldn't find the name | Let's Encrypt's DNS lookup for `<name>` failed. | Wait for new records to spread, then press "Try again now". |
| `acme_rate_limited` | ⏸ Let's Encrypt rate limit | Let's Encrypt won't issue a new certificate for `<name>` until `<time UTC>` (`<limit>`). | Nothing to do: ServerDock tries again then. Removing and re-adding the domain doesn't help. |
| `acme_paused` | ⏸ Paused | Several attempts failed in the last hour, so ServerDock paused to stay under Let's Encrypt's limits. | Fix the problem shown with the last error. ServerDock tries again at `<time UTC>`. |
| `acme_no_result` | ▲ No result yet | Let's Encrypt hasn't finished after 15 minutes and ServerDock has no error to show. | Check DNS below, then press "Try again now". |
| `acme_rejected` | ▲ Let's Encrypt won't issue for this name | `<cleaned detail>` | Use a name you control under a public domain, or upload a certificate. |
| `acme_other` | ▲ Certificate request failed | `<cleaned detail>` | Press "Try again now", or check the docs link. |
| `test_cert` | ◇ Test certificate | This domain uses Let's Encrypt's staging service. Browsers will show a warning. | When testing is done, switch to real certificates. |
| `byo_waiting` | … Waiting for your certificate | This domain uses an uploaded certificate, and none is uploaded yet. Visitors see a certificate warning, or Cloudflare error 526. | Upload the certificate and key, or switch to automatic HTTPS. |
| `byo_expiring` | ◇ / ▲ Expires in `<n>` days | The uploaded certificate expires on `<date UTC>`. ServerDock can't renew uploaded certificates. | Create a new certificate (for Origin certificates, in Cloudflare › SSL/TLS › Origin Server) and replace this one. |
| `byo_expired` | ✕ Certificate expired | The uploaded certificate expired on `<date UTC>`. Browsers, and Cloudflare in Full (strict), reject it. | Replace it now, or switch to automatic HTTPS. |
| `byo_origin_not_proxied` | ▲ Browsers will reject this certificate | This is a Cloudflare Origin certificate, which only Cloudflare trusts, but `<name>` doesn't go through Cloudflare's proxy (it points straight to `<addr>`). | In Cloudflare DNS, turn the proxy on (orange cloud) for `<name>`, or switch to automatic HTTPS. |
| `served_mismatch` | ▲ Wrong certificate served | This server sends a certificate for `<sans>` when asked for `<name>`. Cloudflare in Full (strict) shows error 526, and browsers show a warning. | Upload a certificate that covers `<name>`, or switch to automatic HTTPS. |
| `cert_key_lost` | ▲ Certificate key lost | The private key was deleted with the lost master key. Visitors see a certificate warning, or Cloudflare error 526. | Upload the certificate and key again, or switch to automatic HTTPS. |
| `cert_put_refused` | ▲ Certificate couldn't be loaded | ServerDock couldn't load the stored certificate at start (`<check>`). Visitors see a certificate warning, or Cloudflare error 526. | Upload the certificate again, or switch to automatic HTTPS. |

ACME problem types are mapped from RFC 8555 error URNs (`connection`, `unauthorized`, `dns`, `caa`, `rateLimited`, `rejectedIdentifier`; [RFC 8555 §6.7](https://www.rfc-editor.org/rfc/rfc8555#section-6.7)), with recorded problem documents as fixtures (Pebble enforces no rate limits, per its [README](https://github.com/letsencrypt/pebble)).

### Actions added or changed in the registry

| Action | Risk | Scope | Flags | Notes |
|---|---|---|---|---|
| `domains.list` | read | read | — | route error, source, test flag, certificate state (one `cert_status`), last DNS check, attention codes; never a lookup or probe |
| `domains.check` | read | **admin** | rate-limited: 6 a minute per credential, 20 a minute per install | `{name}`; D8; stores the cleaned result on the row if the domain exists |
| `domains.add` | mutate | admin | — | `{service, name, source: acme \| upload, test: bool}`; one load |
| `domains.remove` | mutate | admin | — | one load; the stored certificate is kept (D9) |
| `domains.move` | mutate | admin | — | `{name, service}`; table swap |
| `domains.set_test_certs` | mutate | admin | — | `{name, test}`; on refused while `trusted`; never on the panel domain; one load |
| `domains.retry` | mutate | admin | once a minute per domain, 10 a minute per install | D10; `cert_manage`, no load |
| `domains.set_certificate` | mutate | admin | **Sensitive** | `{name, chain_pem, key_pem}` (`key_pem` `sd:"secret"`; the audit row keeps SHA-256, issuer, SANs only); validates (D11), seals, `tls_cert_put`; switches the source if needed (then one load) |
| `domains.use_automatic` | mutate | admin | — | drops the upload and its row after the load; one load |
| `domains.resume_acme` | mutate | admin | **JobOnly**, system invoker | D10a; one load |
| `domains.record_cert_event` | mutate | admin | ConsoleOnly (system), `System` = "record a certificate event from the embedded proxy on the domain's row" | D7 |
| `services.create` (changed) | mutate | admin | — | optional `domain`, in the same transaction; one load |
| `services.get`, `services.list` (changed) | read | read | — | domains with states; `SD_FQDN` preview |
| `panel.status` | read | read | — | panel domain, certificate state, trusted-for-redirects, keep-IP (and whether it is the flag), re-secure checklist |
| `panel.set_domain` | mutate | admin | **Sensitive, SessionOnly** | `{name \| null}`; one load |
| `panel.set_keep_ip` | mutate | admin | **Sensitive, SessionOnly** | table swap |
| `acme.get` | read | read | — | email (only to `admin`), directory (from the flag), issuer |
| `acme.set` | mutate | admin | — | `{email?}`; one load. (No staging switch here any more, so it no longer needs Sensitive; security S-1's reason for Sensitive moved with the switch to the per-domain action.) |
| `auth.totp_reenrol_dismiss` | mutate | admin | SessionOnly | audited |

- `domains.resume_acme` and `domains.record_cert_event` are listed under unattended work in `security.md`.
- MCP gets `domains.list`, `panel.status` and `acme.get` only.
- OpenAPI and web types are regenerated; the route matrix covers every new action in all 24 credential cases plus the app-origin case.

### UI (SPA)

The maintainer's rule applies: **mockups first, a visual review with screenshots, wireframes only as labelled previews**. Steps 12 and 13 each start with mockups reviewed before code.

1. **Service › Domains** (new; sub-navigation Deploys · Environment · **Domains** · Settings).
   - A table at ≥ 768 px (`<caption>`, the `.table-wrap` scroll box) and cards below: Domain (link to `https://<name>`, Unicode and ASCII forms when they differ), HTTPS state (word + symbol, D10), Certificate ("Let's Encrypt, valid until 3 Mar 2027 UTC" / "Uploaded, Cloudflare Origin CA, valid until …" / "Test certificate"), DNS (last check and when), and a "Details" link.
   - **Add domain** form: "Domain name" (hint with the A record, plus the AAAA line when the host has IPv6); "Certificate": a radio group **Automatic (Let's Encrypt), recommended** / **I'll upload my own (for example a Cloudflare Origin certificate)**; under Automatic, a checkbox "Use test certificates while I set this up (browsers will warn)"; a **Check DNS** button whose result appears in a `role="status"` region below the field; then **Add domain** → confirmation dialog "Applied now: https://shop.example.com will serve shop/api. ServerDock asks Let's Encrypt for a certificate; this usually takes under a minute." If the check found a problem: "DNS doesn't point here yet. You can add the domain now; HTTPS starts working once DNS is fixed." If another automatic domain is failing: "Each change restarts the failing certificate's attempts; ServerDock pauses them if needed to stay under Let's Encrypt's limits."
   - Empty state: "No domains yet. Add one to serve this app over HTTPS." + docs link.
   - While any domain is "Setting up HTTPS", the page polls `domains.list` **only while visible**: every 5 s for 2 minutes, then every 15 s, for at most 10 minutes, then a Refresh button (A12 stale rule). A state change is announced once in the `role="status"` region.
2. **Domain details** (`/services/[project]/[name]/domains/[domain]`): `<h1>` the domain + state. Headed sections: **HTTPS** (state, source, issuer, valid from/until, SHA-256, last error with its copy, **Try again now**, the test-certificate switch); **DNS** (each record with its result, **Check again**); **What this server serves** (from the local handshake); **Certificate** (Upload / Replace, Switch to automatic); **Remove domain** (dialog names the domain and says the app stays reachable on its public port, if it has one).
3. **Upload certificate** (on Domain details): **Certificate chain (PEM)** and **Private key (PEM)**, each a labelled `<textarea>` (monospace, `autocomplete="off"`, `spellcheck="false"`) with a **Choose file** button (`<input type="file" accept=".pem,.crt,.cer,.key">`, read in the browser into the field). Above the fields:
   > **About Cloudflare Origin certificates.** A Cloudflare Origin certificate is a free certificate that only Cloudflare trusts. Use it when this domain stays proxied through Cloudflare (orange cloud) with SSL/TLS set to **Full (strict)**. If you turn the proxy off, visitors' browsers will reject it. It doesn't stop anyone from reaching this server directly; ServerDock can't yet limit this domain to Cloudflare. Cloudflare doesn't remind you before it expires; ServerDock warns you 30, 14 and 3 days ahead.

   And: "The private key is stored encrypted and is never shown again. To change it, upload a new one." Submit goes through the step-up dialog. Errors go to the error summary, linked to the field. **The key text is never put in a store, URL, history state or browser storage; the field is cleared on success and on navigating away** (also after a failed submit).
4. **New service:** an optional "Domain" field (automatic certificate), with the same hint.
5. **Settings › HTTPS** (new): contact email (optional; "Let's Encrypt no longer sends expiry emails; ServerDock shows certificate problems on the Overview"); the CA in use (read-only, from the flag); **This server's addresses** (public IPv4 and IPv6 from the interfaces; "behind NAT, use your public address").
6. **Settings › Panel address** (new): current access; **Panel domain** field with Check DNS, the Cloudflare warning when proxied, the passkey note, the new-sign-in note, and "Once the domain works, signing in on the IP address is switched off (except over an SSH tunnel)" (QM4a-5); Save (step-up); state and certificate; once trusted, "Open the panel at https://panel.example.com"; **Keep the panel working on the IP address** switch (step-up), shown as "on (set by the server flag)" and disabled with that reason when the flag is set.
7. **Settings › Security:** the re-secure checklist (G5) with a link per item and "Dismiss".
8. **Overview:** "Needs attention" entries for ▲/✕/⏸ domains (named, with the short reason and a link), the panel certificate, uploaded certificates expiring (urgent first), the re-secure checklist, and an info line when keep-IP is on. **Services list:** a Domain column (primary domain + state symbol). The **IP sign-in page**, when refused (QM4a-5), shows "Sign in at https://panel.example.com" as a link, not an error.

**Accessibility (plan 0002 rule 6; M2 and M3a rules carry over):**
- States are a word plus a symbol; dates are absolute with timezone.
- Every row control's name includes the domain ("Check DNS again for shop.example.com").
- The DNS result and polling updates use one `role="status"` region; an action's failure uses the page's `role="alert"` region once; polling never moves focus and stops when the page is hidden.
- Radio groups have `<fieldset>`/`<legend>`; upload fields have visible labels, hints linked with `aria-describedby`, and the file button names its target ("Choose a file for the private key").
- Dialogs: target and consequence named, verb-specific buttons, default focus on Cancel, Escape closes, focus returns to the opener.
- 44 px targets, reflow at 320 px, both themes, forced colours, reduced motion, keyboard-only, zero axe violations in all 8 Playwright projects, and a manual screen-reader pass by the maintainer (a checklist like M3a's).

### Planner defaults (the maintainer may change any)

- 10 domains per service, 200 in total; the primary domain is the oldest.
- Let's Encrypt production, no ZeroSSL; HTTP-01 and TLS-ALPN-01; ECDSA P-256 keys for ACME certificates.
- HSTS `max-age=31536000`, no `includeSubDomains`, no `preload` (QM4a-1).
- Upload limits: chain 32 KiB, key 16 KiB, 5 certificates, RSA 2048–8192 or ECDSA P-256/P-384.
- Upload warnings at 30, 14 and 3 days; automatic-certificate warning when a renewal failed and less than a sixth of the lifetime is left.
- D10a: pause after `P` failures in an hour (`P` from step 1, default 2).
- `domains.check`: 6 a minute per credential, 20 per install; "Try again now": once a minute per domain, 10 per install.

## Footprint rules for new Go code (S4)

- **No package-level work** in `internal/domains`, `internal/netpolicy` or the new proxy code. Named explicitly under the `nopkginit` test, because they are the likeliest package-level values: **the Cloudflare prefix list, the Cloudflare Origin CA roots and the diagnostics copy tables** (all `sync.OnceValue`), and the probe HMAC key (created on the first `:80` provision in server mode).
- **Agent mode runs none of it.** Every new Caddy module is registered on first use in server mode; the event callback is nil in agent mode. The remote op table stays `{hello, logs}`. The remote Caddy config is byte-identical (golden).
- **No new runtime dependency.** ACME, the events app and the internal issuer are expected to be linked through `caddyhttp` → `caddytls`; IDNA and DNS through Caddy's dependencies. **Step 1 confirms each with `go version -m` and a binary diff (same toolchain, `-trimpath`, server build, gzip); any that is not linked gets a plan 0002 rule 4 row before it is used.**
- **No new timer of ours.** New work runs inside requests, actions, the route lock, certmagic's goroutines (events) or the boot sequence; the D10a resume runs on the existing scheduler timer.
- **Caddy and certmagic background work that M4a turns on**, listed in architecture.md Background work **in step 4** (footprint F1c, F3; systems Y11):
  - certmagic maintenance (10-minute tick, since M1) now does real work with domains: a renew check and an **ARI fetch per certificate, paced by the CA's Retry-After** (cadence recorded at step 1);
  - **one goroutine and timer per failing automatic name** (certmagic's `doWithRetry`, up to 30 days; bounded by the 200-domain cap and shortened by D10a pauses);
  - the storage lock refresher, only while a lock is held;
  - with the hidden `--tls-issuer internal` only: the `pki` app's maintenance timer;
  - the second app metrics ticker (table above).

## Footprint budget

**Allocation (plan 0002):** S2 ≤ 61 MB, S4 ≤ 46.9 MB (slack +2 / +0.5). Ceilings 200 / 100 MB; tripwires 80 / 50 MB. **Baseline: M3b's recorded CI numbers** (entry gate 1). Every step is judged by the CI full-run median plus an explained cause (plan 0002).

| | M3b (estimate) | M4a estimate | Limit | Cost |
|---|---|---|---|---|
| **S2 live watcher** (no domains) | ≈ 55 MB | **+0.3–0.6 MB** | ≤ 61 (tripwire 80) | code pages only; no ACME policy, `automate`, events app, `pki` or route B in the config (golden) |
| **S12: S2 with 2 domains** (new, report-only, Pebble) | — | **+1–2.5 MB** over S2 | report; must stay ≤ 61 | ACME client and x509 code pages; ≈ 10 KB per cached certificate; one more `reverse_proxy` and ticker |
| **S4** | ≈ 46.7 MB | **+0–0.2 MB** | 46.9 (tripwire 50) | file-backed pages of new code; nothing registered in agent mode |
| Idle CPU | 0.00 % | 0.00 % without domains; with domains one more 10 s in-memory tick, certmagic's 10-minute renew check and CA-paced ARI fetches | < 1 % / < 0.5 % | |
| Peak during issuance | — | measured for 1 name and for **10 names added at once**; expected ≤ 5 MB for one | report | ACME client, key generation, JSON; certmagic's own concurrency limit from source (V20) |
| At the 200-domain cap | — | managed cache ≈ 2 MB; upload map ≈ 1–2 MB; ≤ 200 failing-name goroutines in the worst case (≈ 0.8 MB of stacks), shortened by D10a | report | |
| Binary (gzip) | ≈ 20.3 MB | **≈ +0.2–0.4 MB**, reported against **M3b's released binary** | ≤ 40 MB | our code; Caddy's ACME code is expected to be linked already |
| SPA JS | M3b + | ≈ +10–15 KB total; per-route chunks reported in steps 12–13 | ≤ 250 KB first load | |
| Disk | — | `DATA/caddy`: ≈ 10 KB per distinct name, kept after removal | — | |

**Raises idle RAM?** With no domains, only code (≤ 0.6 MB). With domains, a bounded amount per certificate and one more ticker goroutine, justified by the feature. No new timer of ours.

**S12 method (footprint F5).** `bench/run.sh` scenario 12, **report-only**, runnable in CI with Pebble (not a gate), so a Caddy bump that changes the domain cost is visible:
- two app domains with automatic certificates from Pebble (the reported number); an internal-issuer variant is recorded only as a comparison, because it adds the `pki` timer and no ACME client;
- the idle window starts only **after both certificates are issued and the ACME client's idle keep-alive connections have closed** (wait past the transport's idle timeout, checked in a goroutine dump);
- two numbers: **in the same process after issuance**, and **after a restart with the stored certificates**;
- the statistic is the gates' one: the median of per-run medians.

**When things are measured (footprint F7).**
- **Every Go step's PR records the CI full-run S4 median** (CI runs the full, non-QUICK S2 and S4 bench on every ready PR) against M3b's recorded median, and the S2 median. Local QUICK S4 is only a screen, run as same-machine A/B pairs.
- **Step 4:** S2 RSS and idle goroutines with no domains (the S2 shape changes there); the S4 burst assertion.
- **Step 5 is the judged S4 checkpoint** (the agent-side code lands): **if its S4 median is above 47.4 MB (46.9 + 0.5 slack), stop before step 6 and write the reason** for `footprint`.
- **Step 11:** issuance peaks (1 and 10 names); goroutine dumps with 0, 1, 2 managed and 0, 1, 2 failing names.
- **Step 14:** the release numbers: full S4 against M3b's CI median (VmHWM as a watch figure only), S2, S12, peaks, binary, SPA, all in research 05.

## Security notes

- **New inputs (validated at the boundary, fuzzed):** domain names (`FuzzDomainName`), Host values (`FuzzHostNormalise`), uploaded PEM (`FuzzCertUpload`, both processes), ACME email (`FuzzEmail`), the probe path on `:80`, op arguments (`FuzzProxyApplyDomains`, `FuzzCertPut`), CA problem text and DNS-derived text (cleaned, cut, rendered as text).
- **Parsing untrusted PEM.** Size caps before parsing; standard library only; RSA capped at 8192 bits; parsed in the control plane at upload and re-checked for structure and safety in the agent; errors never echo PEM.
- **Private keys.**
  - Uploaded keys: secretbox `AppColumns`, AAD bound to the domain name; never in a response, log, error, audit row, job payload, Caddy JSON config, OpenAPI example or MCP output; `Sensitive` to upload; no reveal; the SPA never stores the key text. The sentinel suite plants an uploaded key.
  - ACME keys, the account key and (internal issuer only) the `pki` root key: certmagic's file storage under `DATA/caddy`, **unsealed**; 0600/0700 checked; in `SecretPaths`; inside the encrypted part of the state archive (plan 0010).
  - In memory: the agent holds parsed keys, as Caddy holds managed ones. Accepted: reading the process memory already needs root.
- **ACME abuse (A1 row 93).** Only admin-added names are automated, and the global on-demand permission denies every name (D1, D12). Closes the "Planned (M4)" row.
- **The probe (D8).** `admin` only; only public, non-host addresses are probed (never private, CGNAT, ULA, Docker or app networks); at most 4 addresses and one deadline per check; fixed port, path and nonce shape; no redirects, no proxy; the answer is compared, never shown. It cannot map a LAN or containers. A public address's port 80 being open is already visible to anyone on the internet.
- **Host routing.** Only route A reaches the control plane, and only for panel hosts (`TestAppDomainNeverReachesTheControlPlane`). An app domain can never equal a panel host (D4, D16). The Host and Origin allowlists gain only the panel domain, after a successful load.
- **Redirects.** Targets are built from configured names and the escaped path and query only (D14), with one Host normaliser (D2).
- **Sibling subdomains.** An app at `app.example.com` and the panel at `panel.example.com` are the same site, so `SameSite=Strict` does not separate them. CSRF is still stopped by the `X-SD-CSRF` header and the exact `Origin` check (M2), and the `__Host-` prefix stops a sibling from setting the panel's cookies. The panel-domain page recommends a parent no untrusted app shares.
- **IP → domain redirect and IP sign-in refusal.** Only while the panel domain is trusted for redirects (trusted roots, no recent failure that suggests the name moved, keep-IP off); loopback and Bearer requests exempt; the panel domain never uses test certificates, so HSTS cannot pin a name to an untrusted certificate.
- **Break-glass.** The UI switch is Sensitive and audited; the flag is console-level and audited at start.
- **G15 closed** by D14 and D15. **G5's M4 part closed** by the re-secure checklist (authenticator, password, recovery codes, other sessions).
- **Accepted risks added by M4a** (written into `docs/security.md` at step 14):
  - an app domain behind Cloudflare sees Cloudflare's addresses as client IPs until Phase 2;
  - **a domain with an Origin certificate can still be reached directly, bypassing Cloudflare**, until Phase 2 adds limiting it to Cloudflare's addresses;
  - the panel behind Cloudflare's proxy makes the sign-in back-off key on Cloudflare addresses (warned, QM4a-4);
  - plain HTTP on an app domain before its first certificate shows a ServerDock page, not the app (QM4a-2);
  - an expired uploaded certificate keeps being served;
  - managed certificate keys and the ACME account key are stored unsealed in `DATA/caddy` (as sensitive as the master key);
  - stored certificates of removed domains stay on disk;
  - ServerDock cannot see from inside whether a cloud firewall blocks 80/443; private-address names always show "unknown";
  - every exposure change restarts failing ACME attempts (bounded by D10a);
  - during a switch from automatic to uploaded, the old managed certificate can be served for a moment.
- **Remote agents:** every new op is `LocalOnly`; the remote agent's config is unchanged.

## Steps (each one PR-sized, in order)

1. **Spike: verify against Caddy v2.11.9 and Pebble; ADR 0004 addendum B for the maintainer.**
   - Do: a throwaway program plus the CI Pebble harness (`ghcr.io/letsencrypt/pebble` and `pebble-challtestsrv`, pinned by digest, test-only, started by the integration job). Answer each item from the source **and a run**, and write the answers as Revision 2. Items already read in the source by `systems` (V3, V12, the on-demand permission, the manager's place in the handshake, the reload reset) are confirmed in a run.
     - **V1** ACME issuer, internal issuer (`pki` app) and events app linked today (binary diff 0).
     - **V2** *(no fallback)* the `automate` loader manages names with every server's `automatic_https` disabled.
     - **V3** HTTP-01 answered by every server, `:443` included (`server.go` L709).
     - **V4** TLS-ALPN-01 with our connection policy.
     - **V5** *(no fallback)* issuance is asynchronous; a failing name never fails `caddy.Load`.
     - **V6** the cache survives `caddy.Load`; unrelated additions neither re-issue nor drop certificates; **Pebble authorizations counted across N unrelated reloads while one name keeps failing** (the reset D10a bounds).
     - **V7** *(no fallback)* the cache lookup API a handler can call per request, and its cost.
     - **V8** event names, payloads, synchronous `Emit` (fallback in D7).
     - **V9** staging-first retries for Let's Encrypt and for a custom directory.
     - **V10** goroutines and timers with 0, 1, 2 managed **and 0, 1, 2 failing** names; ARI cadence; lock refresher; the `pki` timer.
     - **V11** the manager with the **global** deny permission: a listed name with an empty map entry gets the panel leaf from the manager and never an order; `default_sni`/`fallback_sni` interplay; exact-name matching (fallback in D12).
     - **V12** both directions of a source switch (stale managed certificate briefly wins; accepted).
     - **V13** certmagic file modes.
     - **V14** `golang.org/x/net/idna` and `github.com/miekg/dns` linked.
     - **V15** whether ports and domains can share one server and one `reverse_proxy` (both outcomes acceptable: share → drop the ticker amendment; not → keep it).
     - **V16** Pebble: a short validity setting, challtestsrv AAAA `::1`, both challenge ports, `alternate_port` behaviour.
     - **V17** Go's wildcard `tcp` listener sets `IPV6_V6ONLY=0` regardless of `bindv6only`.
     - **V18** `tlsApp.Manage({name})` from a module: dedupe with an attempt in progress, back-off reset (fallback in D10).
     - **V19** `cert_failed` events per attempt (with Caddy's challenge switching), to set `P` in D10a.
     - **V20** certmagic's issuance concurrency limit.
   - Gate: the [step 1 gate](#entry-gate); **the maintainer accepts ADR 0004 addendum B**.
   - Tests: the harness issues one certificate in CI; goroutine dumps committed under `bench/results/`.
   - Footprint: goroutine dumps; binary diff; CI S4 median recorded.
   - Reviewers: `reviewer`, `systems` (required), `security` (required), `footprint` (required).

2. **Schema 0006, domain and Host name rules.**
   - Do: migration 0006, `TestGenerateV6Fixture` and `v6.db`; `internal/domains` normalisation and validation (D16) and the shared Host normaliser (D2); the store layer.
   - Tests: migrations fresh and from `v5.db`; `TestOnePanelDomainAtMost`; `TestPanelKindHasNoServiceUsesProductionACME`; `TestTestCertsOnlyForAutomaticAppDomains`; `TestDomainsCascadeWithTheService`; `TestNameRulesTable`; `TestAppDomainCannotBeAPanelHost`; `TestHostNormalisationTable`; `TestUnicodeAndASCIIFormsShownWhenTheyDiffer`; `FuzzDomainName`; `FuzzHostNormalise`.
   - Footprint: CI S4 median recorded.
   - Reviewers: `reviewer`, `security` (required), `systems`.

3. **Uploaded-certificate validation and storage (built, not registered).**
   - Do: the parser and every D11 check; reordering; Origin CA recognition by signature against the embedded roots; the sealed store in `AppColumns()`; the start and `admin reset` refusal counting uploaded keys; `--forget-app-secrets` and `cert_key_lost`.
   - Tests: `TestUploadRefusesKeyThatDoesNotMatch`; `TestWildcardCoversOneLabelOnly`; `TestUploadRefusesExpiredAndNotYetValid`; `TestUploadWarnsUnder14Days`; `TestChainReorderedWhenLeafIsNotFirst`; `TestChainRefusedWhenALinkIsNotSigned`; `TestWeakKeysAndSHA1Refused`; `TestEncryptedKeyRefusedWithAPlainMessage`; `TestJunkBetweenPEMBlocksRefused`; `TestSizeCapsCheckedBeforeParsing`; `TestCloudflareOriginRecognisedOnlyBySignature` (a self-signed certificate with Cloudflare's issuer name is not recognised); `TestRefusalsNeverEchoPEM`; `TestUploadedKeyOpensOnlyForItsDomain`; `TestUploadedKeysCountForTheWrongKeyRefusalAtStart`; `TestAdminResetRefusesWithUploadedKeysAndAWrongKey`; `TestForgetAppSecretsDeletesUploadedKeysAndFlagsDomains`; `FuzzCertUpload`.
   - Footprint: CI S4 median recorded.
   - Reviewers: `reviewer`, `security` (required).

4. **Proxy config: the HTTPS server, `:80` handler, host table, `automate` with production and test policies, events; the applier's two hashes; the ticker amendment.**
   - Do: `BuildConfig` with domains (D2, D5, D9, D15; no uploaded policy yet); `serverdock_http`, `serverdock_panel` (redirect only; the sign-in refusal is step 10), the host mode of `serverdock_app`; `alternate_port`s; the config/table split (no domain isolation); the redirect rules moved into Go with the M2 tests kept; the base config at `Start` (D4) without uploads. **Land the plan 0002 rule 3 amendment and the architecture Background work rows here** (footprint F1c, F3).
   - Tests: **the no-domain golden** (no ACME policy, no `automate`, no events app, no `pki` app, no route B; only the listed differences from M3b, the `:80` handler); goldens with domains, test domains, a paused domain, the panel domain; `TestAgentBuildConfigGolden` unchanged; `TestNoPKIAppUnlessInternalIssuer`; `TestPanelRedirectHostAllowlist` and `TestPanelServedOnHTTPSAndHTTPOnlyRedirects` still pass; `TestS4BurstHostIsAPanelHost` (the bench burst still gets 308); `TestUnknownHostIs421FromCaddy`; `TestAppDomainNeverReachesTheControlPlane`; `TestDeploySwitchUpdatesPortAndDomainsWithoutALoad`; `TestAddDomainIsOneLoad`; `TestGeneratorRejectedDomainCostsNoLoad`; `TestFailedDomainSetLoadLeavesTableAndConfigUnchanged`; `TestHTTPRedirectOnlyWhenPresent` (fake cache and map; expired upload still redirects; test domain gets the variant page); `TestProbeAnswersOnlyTheNonceShape`; `TestRedirectTargetsIgnoreAbsoluteFormAndDoubleSlash`; `TestHSTSOnlyOnThePanelDomainWithoutIncludeSubDomainsOrPreload`; `TestChallengeAnsweredOnTheHTTPSServer`; `TestListenersAcceptIPv6`; `TestAppTickerCountsPerState` (all four states; no rebuild on a table swap or event); `nopkginit`.
   - Footprint: CI S2 and S4 medians; S2 RSS and idle goroutines with no domains.
   - Reviewers: `reviewer`, `systems` (required), `security` (required), `footprint` (required).

5. **Certificates in the agent: the manager and deny modules, the uploaded policy, the map, `cert_status`, `tls_cert_*`, `cert_manage`, the event module.**
   - Do: D12 (or its loader fallback, per V11), D13, the D7 module (callback nil in agent mode); the boot put pass before the first load; `RemoteOK` unchanged.
   - Tests: `TestUploadedCertServedWithoutALoad`; `TestReplaceSwapsForNewHandshakesOnly`; `TestDenyPermissionNeverIssuesOnDemand` (a listed name with an empty entry); `TestWaitingUploadNameServesFallbackLeaf`; `TestManagerMatchesExactNamesOnly`; `TestManagerCertHasLeafSet`; `TestNoUploadedNameHandshakesAgainstAnEmptyMapAtBoot`; `TestUploadedCertServedFromTheFirstDomainLoad`; `TestCertPutChecksStructureOnly` (an expired certificate is accepted); `TestCertPutKeyNeverInLogsOrErrors`; `TestWorstCaseCertPutFitsTheRequestLine`; `TestCertStatusReturnsPublicDataOnly`; `TestEventCallbackNilInAgentMode`; `TestRemoteAgentServesNoNewOp`; goleak.
   - Footprint: **the judged CI full-run S4 median; stop before step 6 if above 47.4 MB.**
   - Reviewers: `reviewer`, `security` (required), `systems`, `footprint` (required).

6. **Control plane: domain actions, route generation, boot, `SD_FQDN`, events into the database, D10 read rules.**
   - Do: `domains.list/add/remove/move/set_test_certs`, `services.create` with a domain, per-route validation, boot from the database, `SD_FQDN`, `domains.record_cert_event`, the D10 read rules; check that no route-lock path holds a write transaction across `proxy_apply`; registration, OpenAPI, types, route matrix.
   - Tests: `TestOneInvalidDomainDoesNotBlockTheOthers`; `TestBootWithAFailingDomainServesTheRest`; `TestBootNeverReadsAConfigFile`; `TestPanelDomainServedWithDockerDown`; `TestAppCertificatesManagedWithDockerDown`; `TestPanelHostChangeAtRestartLeavesTheCollidingDomainOut`; `TestDomainNeedsAContainerPort`; `TestDomainUniqueAcrossServicesAndPanel`; `TestMoveDomainIsATableSwap`; `TestCreateWithDomainIsOneTransactionAndOneLoad`; `TestStagingDomainRefusedWhileTrusted`; `TestStagingToProductionIsOneLoad`; `TestServiceDeleteRemovesItsDomainsInOneLoad`; `TestSDFQDNIsThePrimaryDomainAtTheCheckStage`; `TestCertEventWritesTheRowAndIsSystemOnly`; `TestEventDuringLoadUnderRouteLockDoesNotDeadlock`; `TestOldErrorHiddenByANewerCertificate`; `TestSettingUpBecomesNoResultAfter15Minutes`; `TestAddDomainNeedsAdmin`.
   - Footprint: CI S4 median recorded.
   - Reviewers: `reviewer`, `systems` (required), `security`.

7. **Uploaded certificates wired; D10a pauses.**
   - Do: `domains.set_certificate`, `domains.use_automatic`, source switching, `cert_put_refused`; the D10a counter, pause rule and `domains.resume_acme` job; `domains.retry` through `cert_manage` (or its fallback).
   - Tests: `TestSetCertificateIsSensitiveAndDeniesTokens`; `TestSetCertificateAuditRowsHoldFingerprintNotKeyOrChain`; `TestSwitchSourceIsOneLoad`; `TestExpiredUploadStillServedAfterRestart`; `TestRefusedPutSetsItsFlag`; `TestCertKeyLostServesFallbackLeafWithItsCopy`; `TestWaitingForCertificateMakesNoACMEOrder`; `TestUseAutomaticKeepsTheUploadUntilTheLoadSucceeds`; `TestNameWithoutTrustedCertPausedAfterPFailures`; `TestNameWithTrustedCertNeverPaused`; `TestRateLimitPausesUntilRetryAfter`; `TestResumeJobUsesTheSchedulerTimer`; `TestRetryIsNoLoadAndRateLimitedPerDomainAndInstall`; `TestRetryRefusedWhilePaused`.
   - Footprint: CI S4 median recorded.
   - Reviewers: `reviewer`, `security` (required), `systems` (required).

8. **ACME settings and flags.**
   - Do: `acme.get/set` (email only); `--acme-directory` (https only, loopback allowed), `--acme-ca-root`, hidden `--tls-issuer internal`; no ZeroSSL; `DATA/caddy` in `SecretPaths`.
   - Tests: `TestDefaultIssuerIsLetsEncryptOnly`; `TestAcmeEmailChangeIsOneLoad`; `TestACMEDirectoryMustBeHTTPSExceptLoopback`; `TestCARootTrustedOnlyForTheDirectory`; `TestEmailOptionalAndValidated`; `TestCaddyStorageIsASecretPathWithPrivateModes`; `TestInternalIssuerNeverInstallsTrust`; `TestNoRedirectForUntrustedPanelCert` (staging is impossible on the panel; internal issuer and a custom CA give present-but-untrusted).
   - Footprint: CI S4 median recorded.
   - Reviewers: `reviewer`, `security` (required).

9. **Diagnostics.**
   - Do: `internal/netpolicy` (address classes, dial-time check); `domains.check` (D8) with its limits; the Cloudflare list; CAA (if V14 holds); the served-certificate handshake; the error mapping and copy.
   - Tests: `TestCheckTableWithAFakeResolver` (every DNS code); `TestProbeConfirmsThroughNAT`; `TestProbeRefusesAppSubnetAndDockerNetworks`; `TestProbeNeverDialsPrivateCGNATOrULA`; `TestProbeAddressCountCapped`; `TestPrivateProbeResultIsNotAnOracle` (no request is sent; the result is `reach_unknown`); `TestProbeNoRedirectsNoProxyOneDeadline`; `TestCheckIsAdminAndRateLimitedPerCredentialAndInstall`; `TestCloudflareRangeDetected`; `TestOriginCertNotProxiedIsFlagged`; `TestServedMismatchIsFlagged`; `TestACMEProblemMapping`; `TestCAAndDNSTextCleanedAndCut`; `TestDomainsListNeverResolvesOrProbes`.
   - Footprint: CI S4 median recorded.
   - Reviewers: `reviewer`, `security` (required), `systems`.

10. **Panel domain.**
    - Do: D14 and D15: `panel.status/set_domain/set_keep_ip`, allowlists from the committed config, trusted-for-redirects, the redirect rules, the IP sign-in refusal (QM4a-5), `--panel-keep-ip` with its start-up audit row, the re-secure checklist and `auth.totp_reenrol_dismiss` (adding any missing M2 flow it links to).
    - Tests: `TestSetPanelDomainIsSensitiveSessionOnly`; `TestAllowlistsFollowTheCommittedConfig` (a failed load adds nothing; clearing removes it); `TestIPRedirectsOnlyWhileTrustedForRedirects` (fake cache; an `unauthorized` failure newer than the last success stops it); `TestEveryNonLoopbackLiteralRedirects` (public and private literals, table); `TestLoopbackAndAPINeverRedirect`; `TestIPSignInRefusedWhileTrustedAndBearerAllowed`; `TestIPSignInReopensWhenTheDomainStopsBeingTrusted`; `TestKeepIPSwitchAndFlag`; `TestKeepIPFlagAuditedAtStartWhenItChanges`; `TestReSecureChecklistClearsOnlyOnAuthenticatorChange`; `TestPanelDomainCannotBeAnAppDomainOrAPanelHost`.
    - Footprint: CI S4 median recorded.
    - Reviewers: `reviewer`, `security` (required), `systems`, `footprint`.

11. **Integration suite with Pebble.**
    - Do: the named tests on CI's integration job; the manual Cloudflare notes (D18).
    - Tests (Pebble with `PEBBLE_VA_NOSLEEP=1` and `PEBBLE_WFE_NONCEREJECT=0`):
      - `TestPebbleIssuesOverHTTP01`; `TestPebbleIssuesOverTLSALPN01` (HTTP-01 port closed);
      - `TestIssuanceFailureLeavesAppsAndPanelServing`;
      - `TestDeployDuringIssuanceCausesNoLoad`;
      - `TestAddDomainUnderLoadIsOneLoad`;
      - `TestRetryNowCausesNoLoad`;
      - `TestFailingNameAuthorizationsStayUnderTheLimitAcrossReloads` (counts Pebble authorizations; D10a);
      - `TestCertificateSurvivesRestartWithoutReissue`; `TestRemovedAndReaddedDomainReusesTheStoredCert`;
      - `TestBootWithAFailingDomainServesTheRest` (real Caddy); `TestPanelDomainServedWithDockerDown` (real Caddy);
      - `TestIssuanceOverIPv6Only`;
      - `TestIPPanelAnswersAgainWhenTheDomainCertExpires` (short validity, Pebble stopped; per V16, else a clock hook);
      - `TestKeepIPFlagKeepsTheIPPanel`; `TestHSTSHeaderOnTheRealPanelDomain`;
      - `TestCertFailureShowsInNeedsAttention`;
      - `TestUploadedCertServedAndReplacedUnderLoad` (zero dropped requests, zero loads);
      - `TestKill9DuringIssuanceThenRestart`;
      - `TestDockerRestartKeepsDomainsServing`.
    - Footprint: issuance peaks (1 and 10 names); goroutine dumps with managed and failing names.
    - Reviewers: `reviewer`, `systems` (required), `security`, `footprint`.

12. **UI: Service › Domains, Domain details, upload, New service domain.**
    - Do: mockups and a screenshot review first; then UI items 1–4; Playwright fixtures; per-route chunk sizes.
    - Screen states: empty; setting up (polling, back-off); secure; test certificate; paused; each ▲ code; waiting for upload; upload errors with the summary; upload success; uploaded expiring at 30/14/3 days and expired; Origin not proxied; key lost; remove and switch dialogs.
    - Tests (all 8 projects): zero axe violations; add a domain and see it become Secure (Pebble-backed); the DNS result is announced once and focus does not move; upload by paste and by file; **no key text in the DOM, history state or storage after success, after a failed submit and after navigating away**; step-up required; no requests while idle once nothing is setting up; **Overview with a "Setting up" domain present but not open sends no requests**; keyboard-only; 44 px targets; no CSP violations.
    - Reviewers: `reviewer`, `accessibility` (required), `security` (required).

13. **UI: Settings › HTTPS, Settings › Panel address, Security checklist, Overview, Services list, IP sign-in notice.**
    - Do: mockups and a screenshot review first; UI items 5–8.
    - Screen states: no email / email; addresses with and without IPv6; panel domain unset, setting up, trusted, failed, keep-IP by switch and by flag; Cloudflare warning; re-secure checklist; Overview with each attention kind; the IP sign-in notice.
    - Tests (all 8 projects): zero axe violations; set the panel domain with step-up and land on the domain (Pebble-backed, with the Pebble root trusted only in the test browser); the IP redirects once trusted and not for `localhost`; IP sign-in shows the notice; keep-IP switch; dismiss the checklist; dialogs (target, consequence, Cancel focus, Escape).
    - Reviewers: `reviewer`, `accessibility` (required), `security` (required).

14. **Record and close.**
    - Do: `docs/security.md` (row 93 built; rule 12 reworded per D1; G15 closed; G5's M4 part; the new inputs and tests; the accepted risks above; the unattended list with `domains.record_cert_event` and `domains.resume_acme`; the close-out); ADR 0004 addendum B status; `docs/architecture.md` (L63 "on-demand TLS gated by our DB", the control-socket section's "manages no certificates", the proxy shape, the reload table, the SPA-timers list with the Domains poll; storage and backup); the `disable_storage_clean` comment in `proxy.go`; plan 0002 (M4a status); the roadmap (tick only what is built; IPv6 stays partly open); research 05 (S2, full S4 against M3b's CI median with VmHWM as a watch figure, S12, peaks, binary against M3b's release, SPA); the screen-reader checklist; the release note on `SD_FQDN`.
    - Tests: links resolve; CI green; full S4 green; sentinel suite green; the manual real-domain check done.
    - Reviewers: `reviewer`, `security` (required), `systems`, `footprint`, `accessibility`.

## Test plan

- **Unit:** every test named in the steps.
- **Integration (CI, Pebble):** step 11's list, plus the M3a and M3b suites unchanged (the reload-free deploy tests must pass with domains configured).
- **Sentinel suite (rule 7):** plant an uploaded private key, an ACME email and the probe HMAC key. The uploaded key and the HMAC key are never in the database bytes (only the ciphertext), responses, audit rows, job rows, server or Caddy logs (at the sentinel test's DEBUG level), the Caddy JSON config, browser storage, or OpenAPI examples. The email appears only in `acme.get` for `admin` and in the database.
- **Route matrix:** every new action; Sensitive and SessionOnly actions deny tokens and MCP; `domains.check` denies `read` and `write` tokens; `domains.record_cert_event` and `domains.resume_acme` are 404 for every credential; the IP sign-in refusal; the app-origin case.
- **Fuzz:** `FuzzDomainName`, `FuzzHostNormalise`, `FuzzCertUpload` (both processes), `FuzzEmail`, `FuzzProxyApplyDomains`, `FuzzCertPut`; seeds in CI; 5 minutes each locally.
- **Playwright + axe** in all 8 projects; **a manual screen-reader pass for steps 12–13** by the maintainer.
- **Bench:** see the footprint section.
- **Manual real-domain check (required for exit, on the maintainer's Hetzner test host or a 1 GB VPS):**
  - point a real name at the server; add it with test certificates, then switch to production; see ● Secure;
  - add an AAAA record that points elsewhere and see `dns_aaaa_elsewhere`;
  - a second name behind Cloudflare's proxy with automatic HTTPS and Full (strict), with "Always Use HTTPS" on and off; a third name with an uploaded Origin certificate; turn its proxy off and see `byo_origin_not_proxied`; record which Cloudflare settings changed the outcome (D18);
  - set the panel domain; see the IP redirect, the IP sign-in notice, HSTS and the re-secure checklist; turn on `--panel-keep-ip` and restart;
  - firewall ports 80 and 443 at the provider and see `acme_connection`, then the pause;
  - record idle VmRSS with 0 and 3 domains in research 05.

## Reviews required

- **`reviewer`:** the plan and every step.
- **`security`** (required): the plan; steps 1–10, 12, 13 and 14.
- **`systems`** (required): the plan (D1, D3, D4 boot order, D6, D7, D10a, D12); steps 1, 4, 6, 7, 11 (required), 2, 5, 9, 10 and 14.
- **`footprint`** (required on 1, 4, 5 and 14): steps 1, 4 (ticker amendment, Background rows, no-domain golden), 5 (judged S4), 10, 11 and 14.
- **`accessibility`** (required on UI steps): steps 12, 13 and 14.

## Risks

| # | Risk | Likelihood | Mitigation |
|---|---|---|---|
| R1 | A step 1 finding has no fallback (V2, V5, V7) | low | step 1 first; the milestone stops until the plan is revised |
| R2 | Let's Encrypt limits after repeated failures, re-adds or reloads (every load restarts failing names) | medium | D10a pauses (counted, scheduled resume); certificates kept after removal; "Try again" without a reload, limited and refused while paused |
| R3 | A user locks themselves out with the panel redirect or the IP sign-in refusal | low | only while trusted for redirects; loopback and Bearer exempt; keep-IP switch and flag; reopens by itself |
| R4 | Cloudflare settings break HTTP-01 | medium | `:443` answers challenges too; diagnostics name the likely settings; Origin certificates as the alternative; manual check |
| R5 | An uploaded certificate expires unnoticed | medium | 30/14/3-day warnings now; notifications in M8 |
| R6 | A wrong AAAA record fails issuance | medium | named diagnostic |
| R7 | The second ticker or ACME code raises idle RAM | low | per-state counts; no-domain golden; S12 |
| R8 | The probe says "unknown" often (hairpin, private names) | medium | honest copy; interface comparison first |
| R9 | Caddy upgrades change the manager, permission or cache APIs we use | medium | tests pinned on every Caddy bump, as for addendum A |
| R10 | Same-site sibling apps under the panel's parent domain | low | CSRF header, Origin check, `__Host-` cookies; copy |
| R11 | Many failing names hold certmagic goroutines | low | 200-domain cap; D10a; measured |

## Traceability

### Roadmap items → steps

| Item | Steps |
|---|---|
| Domains with automatic HTTPS and diagnostics; TLS never takes a running app down | 1, 2, 4, 5, 6, 7, 8, 9, 11, 12 |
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
| Panel domain: certificate, IP → domain redirect while valid (now "trusted"), HSTS (G15), TOTP re-enrol (G5, now a checklist); passkey RP-ID note | D14, D15; step 10 |
| Console break-glass, audited | D14 (`--panel-keep-ip`); step 10 |
| Certmagic failures and expiry in "needs attention" from M4a | D10; steps 6, 13 |
| HSTS without `includeSubDomains`/`preload` | D15; step 4 |
| Panel domain optional; accepted phishing risk | D14; unchanged accepted risk |
| IDNA validation; only the panel domain reaches the control plane; fresh 2FA to change it | D16, D2, D14 |
| Footprint S2 ≤ 61, S4 ≤ 46.9; certmagic timers measured; full S4 | Footprint budget; steps 1, 4, 5, 14 |
| Tests: goldens, invalid route, boot, Pebble issuance/failure/reload safety, IPv6, redirect while valid, break-glass, HSTS, needs attention, Playwright | steps 4, 6, 10, 11, 12, 13 |

### Notes this plan hands to later plans

- **0007 (M5):** `internal/netpolicy` exists (address classes and the dial-time check); M5 adds https-only, redirects, the per-target allowlist and the BuildKit pre-check on top.
- **0009 (M7a):** `doctor --bundle` excludes `DATA/caddy`; `doctor` reports ports 80/443 bound, the panel domain, keep-IP and drift from 0600/0700 under `DATA/caddy`; the install docs explain DNS records, firewalls and Cloudflare; the early-use guide keeps recommending IP access over an SSH tunnel (which QM4a-5 keeps open); the cut-down loaded bench uses S12's Pebble variant or `--tls-issuer internal`, saying which.
- **0010 (M7b):** `DATA/caddy` goes **inside the encrypted part** of the state archive and is documented as sensitive as the master key; uploaded keys restore only with the matching master key (else `--forget-app-secrets` and `cert_key_lost`); the housekeeping job may remove stored certificates of names removed more than 90 days ago.
- **0011 (M8):** notifications for `cert_failed`, pauses, renewal failures near expiry and uploads at 30/14/3 days (from the daily job, not a timer).
- **0012 (M9):** MCP exposes `domains.list`, `panel.status`, `acme.get` only.
- **0013 (M4b):** the RP ID is the panel domain; the change dialog from D14 gains the passkey count.

## Questions for the maintainer

Each has a recommended answer, and the design assumes it. QM4a-1 to QM4a-4 are answered (below); **QM4a-5 is new in Revision 1.**

1. **QM4a-1 — HSTS lifetime on the panel domain.** **Recommended: one year (`max-age=31536000`), without `includeSubDomains` or `preload`.**
2. **QM4a-2 — What does `http://<app domain>` show before its first certificate?** **Recommended: a ServerDock "not ready" page (503), not the app over plain HTTP.**
3. **QM4a-3 — Which IP requests redirect to the panel domain?** **Recommended: browser page loads (GET/HEAD) on IP literals and `--panel-host` names only; never `localhost`/loopback (SSH tunnels) and never `/api/` (scripts with API tokens).** (Revision 1 defines "IP literal" as every non-loopback literal, private LAN ones included; security S-13.)
4. **QM4a-4 — Panel domain behind Cloudflare's proxy?** **Recommended: warn and recommend "DNS only", don't refuse.**
5. **QM4a-5 — Refuse sign-in on the IP address once the panel domain works?** (security S-12) While the panel domain has a trusted certificate and keep-IP is off, the sign-in, setup and recovery-code pages on any non-loopback IP address answer "Sign in at https://panel.example.com" instead of a form. SSH-tunnel access (`localhost`) and API tokens keep working, existing IP sessions run until they expire, and IP sign-in reopens by itself if the domain's certificate stops being trusted or keep-IP is turned on. **Recommended: yes.** It finishes what G15 asks for (no more typing a password on a self-signed page once a trusted one exists), at no cost to the tunnel path the early-use guide recommends.

## Sources

External facts used above (fetched or searched 2026-12-01):
- Let's Encrypt, rate limits: https://letsencrypt.org/docs/rate-limits/
- Let's Encrypt, IPv6 support: https://letsencrypt.org/docs/ipv6-support/
- Let's Encrypt, expiration emails ended 4 June 2025: https://letsencrypt.org/2025/06/26/expiration-notification-service-has-ended.html
- Let's Encrypt, 90 → 64 → 45-day certificates: https://letsencrypt.org/2025/12/02/from-90-to-45.html ; profiles: https://letsencrypt.org/docs/profiles
- Caddy, Automatic HTTPS: https://caddyserver.com/docs/automatic-https
- Pebble: https://github.com/letsencrypt/pebble
- Cloudflare, Origin CA certificates and root certificates: https://developers.cloudflare.com/ssl/origin-configuration/origin-ca/
- Cloudflare IP ranges: https://www.cloudflare.com/ips/
- Cloudflare and HTTP-01 (community reports, anecdotal): https://community.letsencrypt.org/t/fyi-for-github-pages-or-vercel-netlify-with-cloudflare/231054 , https://community.cloudflare.com/t/let-lets-encrypt-bot-bypass-always-use-https/200274
- RFC 8555: https://www.rfc-editor.org/rfc/rfc8555 ; RFC 8737: https://www.rfc-editor.org/rfc/rfc8737 ; RFC 6797 §8.1: https://www.rfc-editor.org/rfc/rfc6797#section-8.1

Pinned sources read by `systems` in round 1 (module cache): Caddy v2.11.9 `modules/caddytls/automation.go` (L238, L294-340), `modules/caddytls/tls.go` (L528-575, ~L630), `modules/caddyhttp/server.go` (L709); certmagic v0.25.6 `handshake.go` (L352-366, L395+), `async.go` (`doWithRetry`), `certificates.go` (L505-517), `config.go` (~L795). Everything else about Caddy and certmagic internals is "verify at step 1".

## Maintainer answers (2026-12-01)

The maintainer accepted every recommended answer:
- **QM4a-1:** HSTS on the panel domain is one year, without `includeSubDomains` or `preload`.
- **QM4a-2:** before its first certificate, `http://<app domain>` shows the "being set up" page, never the app over plain HTTP.
- **QM4a-3:** only browser page loads on the public IP redirect to the panel domain; loopback and `/api/` never redirect.
- **QM4a-4:** a panel domain behind Cloudflare's proxy is warned against, not refused.

Bring-your-own certificates per domain (D11, D12) are in scope by the maintainer's decision of the same day.

**QM4a-5** (new in Revision 1) is open.

**QM4a-5 (maintainer, 2026-12-01): yes.** Once the panel domain has a trusted certificate and keep-IP is off, password sign-in, setup and recovery codes are refused on non-loopback IP addresses with a pointer to the domain; SSH tunnels, API tokens and existing sessions keep working, and IP sign-in reopens by itself if the domain stops being trusted.
