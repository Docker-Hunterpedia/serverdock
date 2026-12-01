# Plan 0006 — Phase 1 M4a: domains and automatic HTTPS

**Status:** **APPROVED (2026-12-01) by `reviewer`, `security`, `footprint` and `systems`** (round 3, with conditions, all applied in [Revision 3](#revision-3-final-review-fixes); `systems` approved on the condition of the D3 fallback wording fix — keep the last committed TLS/domain part, not none — which is applied). Implementation starts after M3b merges and the step 1 gate passes. Round 1: all four REVISE ([Revision 1](#revision-1-review-fixes)). Round 2: `footprint` APPROVES; the others REVISE ([Revision 2](#revision-2-review-fixes)). The maintainer answered QM4a-1 to QM4a-5 (all as recommended).

**Author:** planner (AI) · **Date:** 2026-12-01, revised twice on 2026-12-01

**Roadmap:** Phase 1, milestone M4a of [plan 0002](0002-phase-1-mvp-solo.md) (run order 5; part of the **early usable version** with M3a, M3b and M7a, plan 0002 Revision 1). It serves these roadmap items:
- "Domains with automatic HTTPS (embedded Caddy) and actionable diagnostics; TLS problems never take a running app down": all of it.
- "Bring-your-own certificate per domain (e.g. Cloudflare Origin CA for Full (strict))": all of it. **The maintainer pulled this forward from Phase 2 on 2026-12-01** (`docs/features.md` and `docs/roadmap.md` are updated in the same change as this plan).
- "IPv6 support": the ingress and diagnostics part (decision D17). IPv6 container networks stay open.
- "Accessible, phone-usable UI": the new screens.
- The `SD_FQDN` context variable that M3b leaves empty.

This plan is AI-written and not confirmed by the maintainer.

**Binding inputs:**
- **Plan 0002:** phase-wide rules 1–11; the M4a section (listed in [Traceability](#traceability)); Revision 1 (milestone order, the two accepted risks); the footprint allocation (S2 ≤ 61 MB, S4 ≤ 46.9 MB, slack S2 +2, S4 +0.5) and the rule 3 written exception for Caddy's 10 s metrics ticker.
- **Plan 0004 (M3a):** the route lock, the `serverdock_app` handler and its table, **"a deploy never reloads the proxy"** (this plan keeps it as an invariant: no route-table apply triggers a Caddy config load), bind isolation, k taken ports cost k + 1 loads.
- **Plan 0005 (M3b), as merged on `phase-1-m3b`:** migration 0005; secretbox split into **`AdminColumns()` and `AppColumns()`**; the start and `admin reset` refusal when app ciphertexts exist and the key is missing, wrong or unusable; `--forget-app-secrets`; `env_lost` in its own column; the `TestGenerateV5Fixture` pattern; the QM3b-11 inside-the-action check (fresh 2FA, tokens denied); the hand-off "0006 sets `SD_FQDN`; domains are service settings, read at run time". M4a does not touch project networks, volumes or env.
- **ADRs:** [0004](../decisions/0004-embedded-caddy.md) with addendum A; [0008](../decisions/0008-footprint-gates.md); [0010](../decisions/0010-panel-tls-and-auth.md) (decision 2: the panel domain belongs to M4); [0011](../decisions/0011-footprint-ceiling.md); [0012](../decisions/0012-docker-client-and-op-protocol.md).
- **[`docs/security.md`](../security.md) Draft 4:** the A1 row "ACME on-demand abuse"; rules 10 and 12; gaps G5 and G15; SEC6; the accepted risks "public panel domain with phishable sign-in until M4b" and "no out-of-band sign-in notice".
- **Code at `main` (3aff830):** `internal/agent/proxy/proxy.go`, `app.go`, `applier.go`; `internal/api/routes.go` (the auth routes: `POST /api/v1/setup/enroll`, `/api/v1/setup/complete`, `/api/v1/auth/login`, `/api/v1/auth/2fa`, `/api/v1/auth/reauth`, `/api/v1/auth/logout`); `internal/auth/authactions.go` (`auth.password_change`, `auth.totp_reenroll_begin`, `auth.totp_reenroll_confirm`, `auth.recovery_regenerate`, `auth.sessions_revoke`).
- **Pinned sources** (module cache, read by `systems` in rounds 1 and 2): Caddy v2.11.9 and certmagic v0.25.6. Facts taken from them are cited with file and line; step 1 re-checks each one in a run.

## Revision 1 (review fixes)

Round 1. Where reviewers disagreed, the choice and the reason are in the "Resolution" column. `security` and `accessibility` win ties on their own topics. Some resolutions here were changed again in Revision 2 (marked "→ R2").

### `reviewer`

| # | Finding | Resolution |
|---|---|---|
| R1 | Domain load isolation has no mechanism | **Dropped** (agrees with systems S7). The generator alone decides which domains go in (D4). `TestKBadNewDomainsCostAtMostKPlusOneLoads` replaced by `TestGeneratorRejectedDomainCostsNoLoad`. → R2: a failed load now also leaves deploy switches working (D3, Revision 2 Y-S4). |
| R2 | Every reload restarts ACME for failing names | New D10a: failing names are paused before Let's Encrypt's limit. → R2: the pause is applied by a job, never by a deploy. |
| R3 | Staging and internal certificates count as "valid" | D6 "trusted" = in date **and** verifies against the system roots. Staging per domain (D9). |
| R4 | Uploads missing from D6; the "nothing uploaded" handshake | D6 reads the cache **or** the upload map; the manager returns the panel leaf for listed names with no upload. |
| R5 | App domain equal to a `--panel-host` name | Refused at add and left out with `route_error` at boot. |
| R6 | M3b reconciliation changes D11 | `AppColumns()`; uploaded keys count for the start and `admin reset` refusal; `TestGenerateV6Fixture`; separate flag columns. |
| R7 | ADR 0004 change accepted only at the end; D1 vs D12 | The maintainer accepts ADR 0004 addendum B at the step 1 gate; D1 reworded (global deny permission). |
| R8 | HTTP-01 on `:443` behind Cloudflare | Every Caddy HTTP server answers HTTP-01 before its handlers (`caddyhttp/server.go` L709). |
| R9 | Boot order for uploads | Uploads are in the map before the first load that lists them. |
| R10 | Stop rule | Split into named-fallback and no-fallback items. → R2: every V-item is now classified. |
| R11 | V11/V12 scope | Covered. |
| R12 | D12 fallback | A custom `tls.certificates` loader reading the same map. |
| R13 | Step boundary | The uploaded policy moves to step 5. |
| R14 | Missing named tests | Added. |
| R15 | "Try again now" cost and limits | Made a no-reload `Manage` call. → **R2: dropped** (Y-S2); "Try again now" is now the resume path. |
| R16 | Accuracy | IPv6 listener note; Let's Encrypt wording. |

### `security`

| # | Finding | Resolution |
|---|---|---|
| S-1 | "Valid" checks dates, not trust | D6 trusted; staging per domain; never on the panel domain; S-11 condition. |
| S-2 | Agent re-check refuses expired uploads at boot | The agent re-checks structure and safety only; a refused put sets `cert_put_refused`. |
| S-3 | The probe reaches containers and scans the LAN | Private and special addresses are never probed; at most 2 + 2 addresses; `admin` only; fixed nonce shape; new minimal `internal/netpolicy`. → R2: netpolicy's address list widened (X6). |
| S-4 | Open redirect and header injection | Targets from the configured name plus escaped path and query; one Host normaliser. |
| S-5 | Secretbox column class | `AppColumns()`. |
| S-6 | G5 prompt only resets TOTP | A four-item re-secure checklist. → R2: it clears only after re-enrolment on the panel domain (X5). |
| S-7 | Origin detection trusts uploader strings | Recognition by signature against the embedded Origin CA roots. |
| S-8 | Origin copy over-promises | Copy and accepted risk added. |
| S-9 | App domain = `--panel-host` | Refused. |
| S-10 | Plaintext keys in `DATA/caddy` | Inside the encrypted state archive (plan 0010); modes tested. |
| S-11 | Redirect follows a domain that changes hands | No IP redirect after a recent `unauthorized`, `dns` or `connection` failure. |
| S-12 | Sign-in stays open on the IP | Put to the maintainer as QM4a-5 (answered yes). → R2: route list, host set and loopback test made exact (X1–X4). |
| S-13 | "Public IP literals" undefined | Every non-loopback literal. |
| Nits | CAA/DNS text; directory scheme; audit rows; SPA key; exact names; check writes | All adopted. |

### `systems`

| # | Finding | Resolution |
|---|---|---|
| Y1 | Deny permission is global | Global `automation.on_demand.permission` = `serverdock_deny`. |
| Y2 | Waiting names fail the handshake | The manager returns the panel leaf for listed names with no upload. |
| Y3 | Boot order | Decrypt → put → list → first load. |
| Y4 | Manager certificates are never cached | D6 reads the cache or the map. |
| Y5 | "Valid" must be trusted; global staging | Trusted; staging per domain. → R2: D9's eviction reason corrected (Y-S3). |
| Y6 | Reloads reset back-off | D10a; "Try again" changed. → R2: reworked. |
| Y7 | Domain load isolation unreachable | Dropped. |
| Y8 | Panel domain depends on Docker at boot | Base config at `Start` from the database. |
| Y9 | Event path | Injected callback; no deadlock test. |
| Y10 | Heal state on read | Read rules. → R2: `acme_started_at` column (R6). |
| Y11 | Failing names hold goroutines | Measured; Background row. |
| Y12 | V3 answered; non-standard ports | `alternate_port`s. |
| Y13 | V12 answered | Recorded. |
| Y14 | Manager handshake cost | `Leaf` set. |
| Y15 | Allowlist timing | From the committed config. |
| Y16 | Upgrades; doc corrections | Recorded. |

### `footprint`

| # | Finding | Resolution |
|---|---|---|
| F1 | Second ticker | Per-state counts, test, rejected alternative, V15 drop rule, amendment in step 4. |
| F2 | `pki` timer | Golden; Background row; S12 from Pebble. |
| F3 | ARI | Background row. |
| F4 | No-domain estimate unguarded | No-domain golden; S2 at step 4. |
| F5 | S12 method | Specified. |
| F6 | Peak for one name only | N = 10; V20; cap stated. |
| F7 | S4 checkpoints | CI median on every Go step; step 5 stop rule. |
| F8 | S4 burst | `TestS4BurstHostIsAPanelHost`. |
| F9 | Binary method; lazy tables | Specified. |
| F10 | SPA poll | Specified. |
| F11 | Minor | Adopted except deleting stored files (pushed back, see below). |

### Pushed back in Revision 1

- **Deleting a removed domain's stored certificate files** (footprint F11): kept. `footprint` accepted this in round 2.
- **Security S-3(c)**: went further (no private probes at all). `security` agreed in round 2.

## Revision 2 (review fixes)

Round 2 (2026-12-01). **The invariant both `reviewer` and `systems` rely on is now stated in D3: no route-table apply (deploy, switch, rollback, restart, resync) ever triggers a Caddy config load; only admin changes and the pause/resume jobs do.**

### `systems`

| # | Finding | Resolution |
|---|---|---|
| Y-S1 (blocking) | `caddytls.TLS.managing` is an unlocked map; `HasCertificateForSubject` races with `Manage`/`Cleanup` | D6 never calls `HasCertificateForSubject` or reads `TLS.managing`. It uses the package-level `caddytls.AllMatchingCertificates` (takes `certCacheMu`, `tls.go` L925) and decides managed versus uploaded itself (uploaded = the manager map; the file-loaded panel leaf is excluded by its SHA-256). V7 runs `-race` with concurrent reads during loads. |
| Y-S2 (blocking) | `Manage` on a failing name starts a new retry loop each time | **Runtime `Manage`, the `cert_manage` op and V18 are dropped.** "Try again now" is offered only on a Paused name (or one whose rate-limit window has passed) and runs the same path as `domains.resume_acme`: one load, rate-limited. A failing name that is not paused is already being retried; its copy says so. |
| Y-S3 (blocking) | ACME staging and production both get issuer key `""`, so `Cleanup` evicts nothing on a switch | **Staging → production is two loads**: first without the name (so `Cleanup` removes it from the cache), then with the production policy. D3, D9 and tests updated. D9's reason for refusing production → staging is corrected: it does **not** evict either; the refusal stays as a product rule (the production certificate would keep being served until renewal, then be replaced by an untrusted one). |
| Y-S4 (blocking) | A failed config load makes the database and the proxy disagree | (a) The applier **always swaps the table** against the running config, and attempts a config load only when the config hash differs from the **last attempted** hash, so a failed config is not retried on every deploy; the failure is shown in "Needs attention" until a new config loads or the admin presses "Try again" (M3a's retry). (b) If the base config fails at `Start` (for example a deleted `--acme-ca-root` file), the server falls back to the M3b-shaped panel-only base and reports it. `TestFailedConfigLoadDoesNotBlockDeploySwitch`, `TestBaseConfigFailureFallsBackToPanelOnly`. |
| D10a (with reviewer) | Define `paused_until`; rolling hour; boot; ⏸ only when applied; undercount; boot loads | Adopted: `paused_until` defined; **rolling hour** over stored failure times; the applied pause flag is read from the database at boot, so crash-loop restarts stay paused; ⏸ only when the name is out of the applied config; event writes are best effort, so `P = 2` against Let's Encrypt's 5 leaves margin, dropped events are counted, and events before the registry is wired at boot are dropped and logged. **Systems' "evaluate the pause in the generator at every apply" is not adopted**, because it would let a deploy trigger a load; the reviewer's applied-flag design is used instead. A boot with public ports does two loads; **V19 measures with both** (the M3a boot shape is kept, see Pushed back). |
| Trusted names | A trusted name that keeps failing renewal is never paused, and reloads reset its attempts | Stated honestly as an accepted risk (renewal starts with about a third of the lifetime left; no outage while the certificate is valid). The false "bounded by D10a" wording is removed. |
| 7 / R6 | No column for the 15-minute rule | `acme_started_at`, set on add, resume, source switch and test → production switch. |
| R7 part | Present-but-not-publicly-trusted state; trust cache | New state **◇ Not publicly trusted** (non-test domain whose certificate is present but not trusted, for example a private directory); the trust cache is cleared on every load instead of swept. |

### `reviewer`

| # | Finding | Resolution |
|---|---|---|
| D10a (blocking) | The callback must only record counts; the pause must be its own load by a job | The callback records failure times and, when the threshold or a rate limit is reached, enqueues **`domains.pause_acme`** (JobOnly, system invoker, existing scheduler). That job sets the **applied pause flag** through the route lock as one load and schedules `domains.resume_acme`. The generator reads only the flag, never `paused_until` against the clock. `TestDeployAfterPauseRecordedCausesNoLoad`, `TestPauseAppliedByJobAsOneLoad`, `TestPausedUntilPassingDoesNotChangeTheConfigHash`. Added to D3, the actions table and the unattended list. |
| R2 | D7's events fallback silently removes D10a and S-11 | Named replacements: rate limits → a `domains.check_acme` job 15 minutes after `acme_started_at` pauses a name with no present certificate for an hour; S-11 → the redirect needs only `trusted`, recorded as an accepted risk that **`security` decides at the step 1 gate** if the fallback is taken. |
| R4 | Classify V-items | Every V-item has a class in step 1: no fallback (V2, V5, **V6**, V7), named fallback (V4, V8, V11, V14, V15, V16, V19), informational (V1, V3, V9, V10, V12, V13, V17, V20). V4's fallback (HTTP-01 only) and V19's outcome when one restart already exceeds 4 failed validations are written. |
| R5 | Re-secure trigger | Triggered on `trusted(panel domain)`, not "trusted for redirects". |
| R6 | 15-minute rule column | `acme_started_at` (above). |
| R7 | Wording and edge cases | QM4a-5 is answered everywhere; "turning on is refused while trusted"; a waiting name has no map entry, so `present()` is false and `:80` returns the 503 page; a host with no system CA roots makes `trusted()` always false, so `panel.status` says "this server has no system CA certificates" and plan 0009's `doctor` checks roots. |

### `security`

| # | Finding | Resolution |
|---|---|---|
| X1 (must) | Refuse sign-in whatever headers the request carries | The refused routes answer 403 on affected hosts regardless of `Authorization` or cookies; the note now says token-authenticated **action** routes are simply not in the refused set. `TestIPSignInRefusedEvenWithABearerHeader`. |
| X2 (must) | List the routes exactly; enforce in the control plane | Refused: `POST /api/v1/setup/enroll`, `/api/v1/setup/complete`, `/api/v1/auth/login`, `/api/v1/auth/2fa` (recovery codes go through it), **`/api/v1/auth/reauth`**, and the actions `auth.password_change`, `auth.totp_reenroll_begin`, `auth.totp_reenroll_confirm`, `auth.recovery_regenerate`. So existing IP sessions keep read access and non-Sensitive actions only. Logout and `auth.sessions_revoke` stay allowed (removing access always works). Enforced in the control plane on the **matched route** after its own path normalisation, not by a Caddy prefix match. `TestIPSignInRefusalMatchesNormalisedRoutes` (`//`, trailing slash, `%2F`). |
| X3 (must) | Same host set as the redirect | Every panel host except loopback and the panel domain: non-loopback IP literals **and `--panel-host` names**. Test extended. |
| X4 (must) | "Loopback" means the TCP peer | The sign-in exemption needs the TCP peer to be loopback **and** a loopback Host. The control plane already receives the peer from Caddy in the single `X-Forwarded-For` value that Caddy always overwrites (M2, G2), so no new header is needed. The GET redirect exemption stays Host-based. `TestRemoteClientWithLocalhostHostIsNotExempt`. |
| X5 | Checklist clears only after re-enrolment on the panel domain | The audit row of `auth.totp_reenroll_confirm` records the request Host; the checklist clears only when it is the panel domain. Copy: "do this at https://<panel domain>". (X2 already refuses re-enrolment on IP hosts.) |
| X6 | netpolicy gaps | IPv4-mapped IPv6 is unmapped before classifying; refused: everything in the IANA IPv4 and IPv6 Special-Purpose Address Registries that is not globally reachable, NAT64 (`64:ff9b::/96`, `64:ff9b:1::/48`), 6to4 (`2002::/16`), Teredo (`2001::/32`); `Dialer.Control` re-checks after unmapping. Test cases added. |
| X7 | Removing an upload needs more than `admin` | When an upload exists, `domains.use_automatic` and `domains.remove` run an inside-the-action check (QM3b-11 mechanism): fresh 2FA, tokens denied, audited denials. |
| X8 nits | Nonce, name validation, `Verify` inputs, directory change | The nonce is crypto-random per probe, generated by the control plane, never caller-supplied; `domains.check` validates `name` with D16 before any lookup; `trusted()` calls `Verify` with `DNSName` = the name, intermediates from the cached chain and the current time, cached by (SHA-256, name); the `--acme-directory` help and docs say changing it after the panel domain is HSTS-pinned replaces the panel's certificate. `acme.set` stays `admin` and **must become Sensitive if it ever gains a directory or issuer field**. |

### `footprint` (APPROVE; nits)

| # | Finding | Resolution |
|---|---|---|
| F1 | Rate-limit wording; removal drops in-memory state | "5 certificates per exact set of identifiers per 7 days" (with Caddy's one name per certificate, that set is the one name). Removing a domain drops it from the managed cache (`Cleanup` → `RemoveManaged`) and from the upload map; only the files on disk stay. |
| F2 | "Up to two" ticker goroutines | Fixed in "Raises idle RAM?". |
| F3 | Cap consistency | The 200-domain cap appears in D16, the budget table and R11 together. |

### Pushed back in Revision 2

- **Building public ports into the base config so boot is one load** (systems, offered as an option). Not done: M3a's boot loads the panel alone first so a taken port can never stop the panel from starting, and its bind isolation runs in the route apply. Moving ports into `Start` would put bind failures on the path whose fallback is "panel only", dropping every domain because one port is taken. V19 measures the two boot loads instead, as systems allowed.
- **An install-wide minimum interval between loads** (reviewer and systems, offered as an option for trusted names). Not done: it would delay an admin's deliberate change with no outage to prevent (a trusted certificate keeps serving). Recorded as an accepted risk instead.

## Revision 3 (final review fixes)

Round 3 (2026-12-01): `reviewer` and `security` APPROVE with conditions, `footprint` approved in round 2, `systems` REVISE on two items. All applied.

| From | # | Finding | Resolution |
|---|---|---|---|
| `systems` | 1 | The panel-only boot fallback doesn't survive the next load; after one failed domain-set load, later port changes fail too | **General one-level fallback (D3):** when a load that includes the TLS/domain part fails, the applier tries once more with the same config **minus the TLS/domain part** (M3a's panel-plus-ports shape, keeping the current table). If that works it is committed and the TLS/domain part shows `proxy_config_failed`. One extra load, only on failure. The boot fallback (D4) is the same rule. `TestBadACMESettingsAtBootStillServePublicPorts`, `TestPortChangeAfterFailedDomainLoadStillApplies`. |
| `systems`, `reviewer` | 2 | `domains.pause_acme` must re-check when it runs | Under the route lock the job does nothing unless the domain still exists, is still `cert_source = 'acme'`, is neither `trusted` nor `present`, and has no `cert_obtained` newer than the failure that queued it. `domains.resume_acme` does nothing for a removed or uploaded domain (D10a). `TestPauseJobSkipsANameThatGotACertificate`. |
| `reviewer` | 3 | A pause load that fails | ⏸ is read from the **last successful config** (the applier's committed state), not from `acme_paused` (D10). `TestPauseNotShownWhenItsLoadFailed`. |
| `reviewer` | 4 | `acme_rate_limited` always shows ⏸ | ⏸ only for a paused name; a trusted name whose renewal is rate-limited shows ▲ with the same text. |
| `security` | C1 | `trusted_proxies` must never be set | D2 and the security notes: the HTTPS server (and every server) never sets `trusted_proxies`; Phase 2 must handle app client IPs per route, never server-wide. Step 4: a golden assertion with domains configured, and `TestForgedXFFOnSocketIgnoredByCaddyOverHTTPS` with an app domain present. Hand-off note for the Phase 2 Cloudflare work. |
| `security` | 6 | Events-fallback risk | **Accepted by `security`**; written into the accepted risks with the lapsed or transferred domain named. If V8 fails, step 1's notes say so; step 1 may also evaluate the middle option (stop the redirect while the panel certificate is in its renewal window and no newer certificate shows). |

## Revision 4 (step 1 spike results)

Run on 2026-12-02 against Caddy v2.11.9, certmagic v0.25.6 and Pebble v2.10.1 (built from the module-cache source that `go.sum` already pins; no image or binary was downloaded). Code, results and goroutine dumps: `spike/m4a/` (build tag `m4aspike`, one test per process, `spike/m4a/run.sh`; `results.txt` is one full run, `-race` everywhere except V20's memory figure). **No product code changed.**

**Gate outcome.** No STOP: V2, V5, V6 and V7 held. Named fallbacks taken: none. **V8's assumption failed as written** (the config-driven event subscription has a data race in Caddy) and has a **verified workaround that is not the D7 fallback**: it needs a decision (see "Decisions for the maintainer and reviewers"). V15 resolves to "keep the amendment". Five findings outside the V-list matter for later steps (E1 to E5 below).

### V1 to V20

| V | Class | Held? | Finding | Evidence |
|---|---|---|---|---|
| V1 | info | yes | The ACME issuer, `pki`, `caddyevents` and certmagic are linked today: a build of `./cmd/serverdock` contains `caddytls.(*ACMEIssuer)` (15 symbols), `caddypki.(*PKI)` (15), `caddyevents.(*App)` (10), `caddytls.AllMatchingCertificates` (2), `certmagic.(*ACMEIssuer)` (43). No rule 4 row. | `go list -deps ./cmd/serverdock`; `go tool nm` counts |
| V2 | **no fallback** | **yes** | `automate` names are managed and issued with `automatic_https: {disable: true}` on every server. | `TestV2V5V8V13`: `good.example.com` gets a Pebble certificate |
| V3 | info | yes | HTTP-01 is answered on a TLS server whose `automatic_https` is disabled: a plain listener 308-redirected Pebble's HTTP-01 request to the HTTPS server, which answered it, and the certificate was issued with TLS-ALPN-01 off. Source: `server.go` L709 runs `HandleHTTPChallenge` before the routes. The policy used is the one for the request `Host` (`tls.go` L810-L840). | `TestV3HTTP01AnsweredOnHTTPSServer` |
| V4 | fallback: HTTP-01 only | **yes** | TLS-ALPN-01 works through our connection policy (`tls1.2` minimum, `default_sni`/`fallback_sni` = `localhost`, h1+h2): certificate issued with HTTP-01 disabled, 0 HTTP-01 fetches at Pebble. The fallback is not needed. | `TestV4TLSALPN` |
| V5 | **no fallback** | **yes** | `caddy.Load` with one good and one failing name returns in 4 to 13 ms with no error, in every one of 6 loads; issuance is asynchronous. **Only a missing `trusted_roots_pem_files` file fails a load.** A dead directory, an `http://` directory, an e-mail without `@`, an e-mail with a newline and an uppercase name all load and fail later at the CA (`invalidContact`, connection). So D3's example "an ACME email Caddy rejects" is wrong: Caddy does not reject it (E2). | `TestV2V5V8V13`, `TestV6V19...`, `TestV5BadInputsAtLoad` |
| V6 | **no fallback** | **yes** | Over 6 loads (two "boot" loads, two unrelated name additions, an e-mail change, a removal) with one failing name: the good name's certificate was never dropped or re-issued (1 Pebble validation, 1 issuance for it in total), and 2,235 concurrent handshakes during the loads saw 0 failures and 0 panel-leaf answers. Unrelated names issue once each. **Failing name: 2 failed validations and 2 orders per load restart, 12 over the 6 loads** (see V19). | `TestV6V19ReloadsWithAFailingName` (`-race`) |
| V7 | **no fallback** | **yes** | 13,932 `caddytls.AllMatchingCertificates` calls (8,361 matches) from 8 goroutines while 40 loads changed names and issuer settings: no race reported. Cost: about 2.7 µs, 448 B and 5 allocations per call (2.4 µs, 96 B and 4 allocations with no match), because the lookup is a map read per label with a wildcard probe. A single uncached `x509.Verify` against the system pool costs about 210 to 320 µs (failed-verify path), so D6's cache by (SHA-256, name) is needed. **The race detector did find a different race** (E1), unrelated to this call. | `TestV7AllMatchingCertificatesRace` (`-race`) |
| V8 | fallback: D7 | **partly (see E1)** | Names and payloads: `cert_obtained` data = `renewal`, `identifier`, `issuer`, `storage_path`, `private_key_path`, `certificate_path`, `metadata_path`, `csr_pem` (and `remaining` on renewal); `cert_failed` data = `renewal`, `identifier`, `issuers` (list), `error`. **`error` is a Go `error`**: `errors.As(err, &acme.Problem{})` works (types seen: `urn:ietf:params:acme:error:connection` status 400 and `...:unauthorized` status 403), so rate limits can be classified without string matching. `Emit` is **synchronous in certmagic's goroutine, and `cert_obtained` fires before the certificate is cached**: a handler that sleeps 1.5 s delayed the first served certificate by 1.55 to 1.58 s. The 2 s bound in D7 therefore also bounds that delay. **`Emit` skips its handlers once the load's context is cancelled** (`app.go`, the `ctx.Done()` check before each handler), so an event from an issuance that a later load cancelled is not delivered (the logs show `job failed ... context canceled`). **The assumption that a config subscription is usable failed: E1.** | `TestV2V5V8V13`, `TestV8EmitIsSynchronousAndErrorsClassify`; `tls.go` L1087-L1090; certmagic `config.go` L771-L806, L1097-L1133 |
| V9 | info | yes (copy) | **Let's Encrypt:** attempt 0 of each issuance cycle goes to production, **every retry goes to staging first** (`acmeissuer.go` L448 `useTestCA := attempts > 0`, `acmeclient.go` L178), and a staging success is followed at once by a production attempt (L398). certmagic fills `TestCA` only when the CA is Let's Encrypt production (L194-L199) and Caddy passes `TestCA` through unchanged (`caddytls/acmeissuer.go` L258). **A custom `--acme-directory` has no test CA, so each retry hits the same directory** (retry intervals 1, 2, 2, 5, 10, 10, 10, 20 min..., `async.go` L260). So only the first attempt per load reaches Let's Encrypt production; for a custom directory every attempt counts. | source lines above |
| V10 | info | yes | Goroutines in the test process (9 at baseline: 2 listeners, `maintainAssets`, harness): +2 for the first managed name (the shared ACME rate-limiter loop and a connection of the ACME client), +3 for two; **per failing name +1 `doWithRetry` (waiting on its 60 s to 30 min timer) and +1 `keepLockfileFresh` (5 s loop)**; both together: 15 (0/1), 19 (0/2), 17 (1/1), 20 (2/2). The `pki` app (internal issuer) adds +1 (`maintenanceForCA`, a ticker loop). The always-on `maintainAssets` goroutine carries a 10-minute renewal ticker and a 1-hour OCSP ticker (stapling is disabled but the ticker stays); **ARI is refreshed from that renewal tick** (`maintain.go` L169-L173, only when the stored `RetryAfter` has passed), with no goroutine of its own. After `caddy.Stop` 4 more than baseline remain (harness goroutines; not examined further). Dumps: `spike/m4a/testdata/`. | `TestV10Goroutines` |
| V11 | fallback: the loader (D12) | **yes** | The manager with the global deny works with our `default_sni`/`fallback_sni`: an uploaded name gets the upload; a listed name with no entry, an unlisted name, a subdomain of an uploaded name, no SNI and SNI `localhost` all get the panel leaf; **0 Pebble orders**, 0 deny calls. A map swap changes the next handshake with no load; removing the entry returns the panel leaf at once. **A nil answer from the manager makes the handshake fail** (the deny runs once, `tls: internal error`), which confirms why D12 returns the panel leaf. The fallback is not needed. | `TestV11ManagerWithDeny` |
| V12 | info | yes | Automatic to uploaded: the upload is served from the first handshake after the load (no moment where the old managed certificate wins was seen) and stays. Uploaded to automatic: the previously stored managed certificate is served at once with no new order; a name that never had one gets the panel leaf until issuance succeeds. | `TestV12SourceSwitch` |
| V13 | info | yes, with one exception | Storage root and every directory 0700; account key, certificate, key and metadata files 0600 (`filestorage.go` L82-L86). **Lock files `locks/*.lock` are 0644** (`filestorage.go` L411) inside a 0700 directory. The step 8 test should assert 0700 directories and 0600 for files other than `locks/`. | `TestV2V5V8V13` listing |
| V14 | fallback: no CAA / rule 4 row | **yes** | `golang.org/x/net/idna` (90 symbols) and `github.com/miekg/dns` (4) are in today's binary. No fallback, no rule 4 row. | `go tool nm` |
| V15 | both acceptable | **keep the amendment** | One server cannot hold plain-HTTP public ports and TLS domains: Caddy loads it, but the connection policy wraps **every** listener (the plain port answers "Client sent an HTTP request to an HTTPS server"). So the ports server stays separate and the plan 0002 rule 3 amendment lands in step 4 as written. (Sharing the panel's `reverse_proxy` with route B does work technically, one handler with `dial {http.vars.sd_upstream}` serving a unix socket and a TCP upstream, and stays rejected for the reasons already given.) | `TestV15OneServerOneReverseProxy` |
| V16 | fallback: clock hook | **yes** | Pebble's profile `validityPeriod` is honoured (44 s certificate). With `automation.renew_interval: 2s` (**test config only**) certmagic renewed it 4 to 33 s after issuance (ARI-dependent) with `cert_obtained renewal=true`, so the expiry test needs **no clock hook**. challtestsrv's default AAAA `::1` is dialed first by Pebble (`va.go` `resolveIP`; a failing name mapped to `::2` fails with "Failed to connect to [::2]:28443"). Both challenge ports work through `alternate_port`. | `TestV16ShortValidityRenewal`, V3, V4, V6 |
| V17 | info | yes | A wildcard `tcp` listener has `IPV6_V6ONLY=0` and answers on `127.0.0.1` and `[::1]` (measured on darwin/arm64; Go's `ipsock_posix.go` sets it the same way for Linux). `TestListenersAcceptIPv6` should also run on the Linux CI. | `TestV17WildcardListenerDualStack` |
| V19 | fallback: one challenge type | **yes: no fallback** | **A failing name costs 2 failed validations per load restart**: TLS-ALPN-01 first, then HTTP-01, each in its own order (acmez retries with the other challenge type on `connection`, `dns`, `unauthorized`, `tls` and `serverInternal` problems, `client.go` L124 and L584; at most 3 orders). **One `cert_failed` event per restart.** The two boot loads therefore use **4 failed validations**, exactly the 4 the plan allows; the pause load (a third load) takes the name out of the config. **One restart does not exceed 4, so the fallback is not taken.** Retries after the first attempt go to staging for Let's Encrypt (V9). **There is no headroom**: if the boot-time event is dropped (D7: events before the registry is wired) and an admin changes anything before the second event, a third restart reaches 6, above Let's Encrypt's 5, and the rate-limit branch of D10a handles it. | `TestV6V19ReloadsWithAFailingName`: per load "bad validations=2 INVALID=4 (2 authz + 2 order lines) orders=2" |
| V20 | info | yes | certmagic runs up to 1,000 issuance jobs at once (`async.go` L14). Ten names issued together in 3.4 to 5.2 s; goroutines 4 to 37 at the peak; Go heap in use +4.7 MiB at the peak (no `-race`). Matches the plan's "at most 5 MB for one; report for 10" budget row. | `TestV20IssuanceConcurrency` |

### Findings outside the V-list

| # | Finding | Evidence | Consequence |
|---|---|---|---|
| **E1** | **Caddy's events app has a data race.** Caddy starts apps in map-iteration order (`caddy.go` L446); the events app applies `subscriptions` in its `Start` (`caddyevents/app.go` L148 to L185), while certmagic goroutines started by the tls app's `Start` call `Emit`/`ShouldEmit`, which read the same map without a lock (L208, L230). With a config subscription the race detector reported it in about one run in three (5 of about 15 runs with `-race`; 5 reports in `TestEventsViaConfigControl`). In a production build the same accesses can overlap in the first milliseconds after a load and would be a "concurrent map read and map write" crash of the whole process. **Workaround verified:** subscribe from a module's `Provision` (`ctx.App("events")` then `app.On("cert_obtained", h)`), which runs before any app starts: 25 loads with managed and failing names under `-race`, 0 reports, events delivered (45 of the 50 expected within the 2.5 s windows). | `results.txt` (`TestEventsViaConfigControl` fails, `TestEventsSubscribedInProvisionHaveNoRace` passes); `modules_test.go` `Deny.Provision` | D7 and step 4 and 5: subscribe in `Provision`; no `apps.events.subscriptions` in the config; a `-race` test of the subscription. If the maintainer does not want a Provision-time subscription, the D7 fallback (no events) is the only other safe path. |
| **E2** | **Caddy expands `{env.NAME}` and `{file.PATH}` placeholders in the ACME issuer's e-mail, CA and test CA** (`caddytls/acmeissuer.go` L136 to L160), and in `automate` and policy subjects (`tls.go` L241, `automation.go` L187). `{env.SPIKE_PROBE}` as the e-mail reached the CA as `probe-value`. | `TestEmailPlaceholderIsExpanded` | A boundary rule, not a risk if kept: e-mail, directory URL and domain names must never contain `{` or `}`. `TestEmailOptionalAndValidated` and `TestACMEDirectoryMustBeHTTPSExceptLoopback` must include braces; add a golden test that no generated issuer or subject value contains `{`. |
| **E3** | **Names Caddy treats as local (an IP literal, a name with a space, a wildcard, an empty name) made the `pki` app try to install its local CA root into the host trust store with `sudo`** (`pki.ca.local ... installing root certificate`; it failed here only because no terminal was available). This happened in the first run of `TestV5BadInputsAtLoad` and in V10's internal-issuer scenario. The committed tests no longer use such names, and the internal-issuer scenario sets `install_trust: false`. | first-run logs (not kept); `v5b_test.go`, `v10_test.go` | D16 must keep those names out of `automate` (it does), the generator must be unit-tested to refuse them, and `--tls-issuer internal` must set `install_trust: false` (D9 says so; `TestInternalIssuerNeverInstallsTrust` covers it). `TestNoPKIAppUnlessInternalIssuer` stays. |
| **E4** | certmagic picks the account e-mail of a **second** account-less name from the most recent folder under `users/`; during a concurrent first registration that folder is `default` and the account can be registered as `mailto:default`, which the CA rejects, after which certmagic remembers `default` for the process (`account.go` L229-L262, L345, L474). **Seen once** in a long V10 run (two failing names, then every later fresh-storage issuance in that process failed with `invalidContact`); **not reproduced** in 32 targeted runs (20 with two good names, 12 with two failing names, fresh storage each). | one occurrence in the earlier full run (not kept); `TestNoEmailTwoNamesFreshStorage`, `TestNoEmailTwoFailingNamesFreshStorage` | Low likelihood (first start with two or more domains and no e-mail). Mitigations for the plan owner to choose: a recorded e-mail is optional by QM; the first start with several names and no account could issue the first name before the others; or set `account_key`. A `cert_failed` with `invalidContact` should show a clear message and "Try again" must work after a restart. |
| E5 | The spike used Pebble v2.10.1 **built from the pinned module source**; the official `ghcr.io/letsencrypt/pebble` image was not pulled, so the CI image itself is untested by the spike (same version). The `-mod=mod` build added an indirect `go.mod` line, which was reverted. | `spike/m4a/README.md` | Step 11's CI harness should pin the image to v2.10.1 by digest and run the same tests once. |

### Decisions for the maintainer and reviewers

1. **ADR 0004 addendum B** (D1, D2, D3, D12 and the event subscription) is drafted in `docs/decisions/0004-embedded-caddy.md` with status **proposed**. **The maintainer must accept it before step 2 starts.** Nothing in the spike contradicts D1, D2, D3 or D12.
2. **V8 and E1:** accept the **Provision-time event subscription** (recommended; D7 stays otherwise) or take the **D7 fallback** (no events; `security` already accepted its risk in round 3). Needs `reviewer` and `systems` sign-off on the changed D7 text.
3. **Decision text that must change** (for the planner to edit in a Revision 5 after the gate; not edited here):
   - **D3**: the example "an ACME email Caddy rejects" (V5); only a missing CA-root file fails a load.
   - **D7**: the subscription mechanism (E1); the note that a slow callback delays the first served certificate by its own duration (V8); classify `error` with `errors.As(acme.Problem)`.
   - **D9, D10a**: the 2 failed validations per restart and the staging-first retries (V9, V19); `P = 2` stays but has no headroom, so keep the "pause load is a third load" order and the rate-limit branch; for a custom directory every retry counts.
   - **D9 and the settings text**: e-mail and directory refuse `{` and `}` (E2).
   - **D16 and step 4**: a unit test that the generator never emits a name Caddy treats as local (E3).
   - **D19 and step 8**: lock files are 0644 in a 0700 directory (V13).
   - **Entry gate item 4 and step 1**: the findings are Revision 4, not Revision 3 (only these two references were edited).
4. The step 11 and 4 test lists gain: the subscription `-race` test (E1), the placeholder and brace refusals (E2), the generator refusal (E3).

## Entry gate

1. **M3b is merged** (PR #15) with its CI bench numbers recorded (S2, full S4 median, binary gzip). They are the M4a baseline.
2. **This plan is approved by `reviewer`**, with sign-off from `security` (required), `systems` (required) and `footprint` (given in round 2).
3. **The maintainer has answered QM4a-1 to QM4a-5** (done, 2026-12-01).
4. **Step 1 gate.** Step 1 finishes before any other step starts. Its findings go into this plan as Revision 4.
   - **No fallback** (V2, V5, V6, V7): a finding that breaks the decision stops the milestone until the plan is revised.
   - **Named fallback** (V4, V8, V11, V14, V15, V16, V19): the fallback is taken, reviewed by the step's reviewers, and work continues. If V8's fallback is taken, the redirect relies on `trusted` alone; **`security` accepted that risk in round 3**, and step 1's notes record it.
   - **Informational** (V1, V3, V9, V10, V12, V13, V17, V20): recorded; V1 or V14 showing an unlinked module triggers a plan 0002 rule 4 row.
   - **The maintainer accepts ADR 0004 addendum B** (D1, D2, D3, D12) before step 2 starts.

## Goal

1. **A service can have domains.** Each domain serves the service's container port over HTTPS on `:443`, with HTTP/1.1 and HTTP/2.
2. **Certificates are automatic by default** (Let's Encrypt over ACME, HTTP-01 and TLS-ALPN-01), **or uploaded per domain** (a chain plus a private key, for example a Cloudflare Origin CA certificate).
3. **TLS problems never take a running app down.** A failed issuance, a rate limit, a bad domain, a failed proxy config, an expiring or replaced certificate: none of them stops another app, the panel, or this app's existing HTTPS.
4. **M3a's reload guarantee holds as an invariant: no route-table apply ever triggers a Caddy config load.** Deploys, rollbacks, restarts, resyncs, certificate events and certificate uploads never reload the proxy. Exposure changes (public ports, domains, the panel domain) and the D10a pause/resume jobs reload it.
5. **Diagnostics that say what to do**, and "unknown" when ServerDock cannot decide.
6. **The panel can have its own domain**, with a trusted certificate, HSTS, the IP panel redirecting to it and refusing sign-in only while its certificate is trusted, a break-glass, and a re-secure checklist (G5, G15).
7. **IPv6:** clients reach the panel and apps over IPv6; diagnostics check AAAA records.
8. **Footprint:** S2 ≤ 61 MB, S4 ≤ 46.9 MB, **no new timer of ours** (the D10a jobs use the existing scheduler timer), no new runtime dependency.

## Out of scope

- **Wildcard domains and DNS-01** (Phase 2). An uploaded wildcard certificate is allowed (D11), but each name is still added as its own domain.
- **Redirects, `www` ↔ apex redirects, basic auth, custom error pages, path routing** (Phase 2).
- **Real client IPs behind Cloudflare**, **limiting a domain to Cloudflare's addresses**, and the "is anything bypassing the CDN" check (Phase 2).
- **Cloudflare Tunnel** (Phase 2).
- **HTTP/3** (no UDP listener, kept from M2).
- **IPv6 container networks and IPv6-only remote agents** (D17).
- **An internal CA for private names** (Phase 2). A hidden `--tls-issuer internal` flag exists for the bench and tests only (D9).
- **Certificates for IP addresses.**
- **An uploaded certificate, or test certificates, for the panel domain.**
- **Notifications for certificate problems** (M8).
- **Domains on remote agents.** Every new op is `LocalOnly`.
- **Passkeys** (M4b, plan 0013).

## Decisions

Facts not yet confirmed in a run are marked **"verify at step 1"** with their V-item. Facts read in the pinned sources are cited with file and line.

1. **D1. Certificate names are listed explicitly; every on-demand path is denied.** ACME-sourced domains go into the tls app's `certificates.automate` list, generated from the database. **Rule 12 holds because only names an admin added are ever automated, and the global `automation.on_demand.permission` is a deny-all module** (D12). This replaces ADR 0004's "on-demand TLS gated by our DB" and is recorded in **ADR 0004 addendum B, accepted by the maintainer at the step 1 gate**.

2. **D2. One HTTPS server for the panel and every domain; per-request answers come from the in-memory table.** The panel server becomes the **HTTPS server** on `:443`:
   1. **Panel hosts** (IP literals, `localhost`, `--panel-host` names, the panel domain) → `serverdock_panel` (the IP → domain redirect, D14) → the panel's existing `reverse_proxy` to the control-plane socket. HSTS only on the panel domain (D15).
   2. **Every other host** → `serverdock_app` in **host mode** (upstream, static page, or 421 for an unknown name) → **one** app `reverse_proxy` dialing `{http.vars.sd_upstream}`.

   The public-port server is unchanged. The table gains a host map beside the port map, swapped atomically as one value. **Unknown hosts get 421 from Caddy and never reach the control plane.**
   - **No server ever sets `trusted_proxies`** (security C1), so Caddy always replaces `X-Forwarded-For` with the real peer, which the loopback-peer exemption (D14) and the per-IP sign-in back-off rely on. Phase 2's Cloudflare client-IP work must handle app client IPs **per route, never server-wide**. Golden-asserted with domains configured.
   - **Host normalisation, one function for every lookup:** lowercase, strip the port (bracketed IPv6 aware), strip one trailing dot, ASCII only (a non-ASCII Host is 421). `TestHostNormalisationTable`.

3. **D3. What reloads the proxy.**
   - **Invariant: no route-table apply ever triggers a Caddy config load.** The applier keeps a **config hash** and a **table hash**. It **always swaps the table** against the running config, and attempts a config load **only when the config hash differs from the last attempted hash**. The config hash includes only admin-controlled inputs and the **applied** pause flags (D10a), never anything a deploy, the clock or an event changes. A failed config load is not retried on the next deploy; it is shown in "Needs attention" ("The proxy configuration couldn't be applied: <reason>; apps keep serving with the previous configuration") until a new config loads or the admin presses "Try again" (M3a's retry path). The table may then name hosts or ports the running config does not serve yet; those answer 421 or are not listening, which is the truth.
   - **One-level fallback (Revision 3).** When a load that includes the TLS/domain part (the `automate` list, the ACME, staging and uploaded policies, the events subscription, route B, the panel domain) fails, the applier tries **once more with the new port and table part plus the last committed TLS/domain part** (Revision 3, systems): (1) load the new full config; (2) if that fails, load the new port/table part with the **last committed** TLS/domain part, so working domains and their certificates keep serving and a later port change still applies while a domain change keeps failing; (3) only when no TLS/domain part has ever been committed in this process (boot, D4) is the retry M3a's panel-plus-ports shape with no TLS/domain part. If the retry works, it is committed, and the TLS/domain change shows `proxy_config_failed` with the first load's error. That costs one extra load, only on failure. Port bind isolation (M3a) runs inside whichever load is attempted. So one bad admin input (an ACME email Caddy rejects, a domain that fails provisioning) never takes working HTTPS sites down and never keeps public-port apps down, at boot or later. Test: `TestFailedDomainChangeKeepsWorkingDomainsServing` (step 4: a rejected ACME email or a failing new domain leaves the existing domains and their certificates served, with zero cache evictions).

   | Change | Proxy effect |
   |---|---|
   | Deploy switch, rollback, redeploy, restart, maintenance page, "not running", resync | table swap, **no load** |
   | Certificate obtained, renewed, failed or expired; `paused_until` passing | **nothing** (D6 reads trust per request; the pause changes only through its jobs) |
   | Uploading or replacing a certificate for a domain that already uses an upload | certificate-map swap, **no load** (D12; fallback: one load) |
   | Moving a domain to another service; keep-IP toggle | table swap, no load |
   | Adding or removing a domain; switching a domain between automatic and uploaded; production → test (only before any trusted certificate) | **one load** |
   | **Test → production** | **two loads**: first without the name, so `Cleanup` evicts the staging certificate (staging and production share issuer key `""`, `caddytls/tls.go` L640-652, so a direct switch would keep the staging certificate until renewal), then with the production policy |
   | `domains.pause_acme` / `domains.resume_acme` (D10a), including "Try again now" on a paused name | one load each (jobs, through the route lock) |
   | Setting, changing or clearing the panel domain; changing the ACME email | one load |
   | Adding, changing or clearing a public port | one load (M3a) |

   Every load keeps Revision 9's behaviour (a connection being opened at that instant can be closed before its request is read), and **restarts certmagic's attempts for every failing automatic name** (`ManageAsync` is tied to the app context, `tls.go` ~L630; certmagic `async.go` `doWithRetry`). D10a bounds this for names without a trusted certificate; for trusted names it is an accepted risk.
   - **No per-domain load isolation.** The generator decides which domains go in (D4). Port bind isolation is unchanged from M3a.

4. **D4. Per-route validation, and boot from the database.** The generator validates each domain: name rules (D16); its service exists and has a container port; the name is unique; **not the panel domain and not one of the current `--panel-host` names**. A failing domain is **left out** with `route_error`; the rest load. The config is always generated from the database (`persist: false`).
   - **Boot order:** (1) decrypt uploaded keys and fill the manager map with `tls_cert_put`, then compare `tls_cert_list`; (2) `Start` loads the **base config from the database, with no Docker call**: the panel and its leaf, the panel domain, ACME settings, events, the uploaded-name policy, and every valid app domain that is not paused (route B present; host entries "not running" until the first route apply); (3) the reconciler's first route apply swaps in real upstreams and adds public ports (a load only if ports exist, M3a's boot shape).
   - **If the base config fails to load** (for example the `--acme-ca-root` file is gone), `Start` falls back to the M3b-shaped panel-only base, logs the reason, and shows it in "Needs attention". The reconciler's first route apply then uses D3's one-level fallback, so public ports load (panel plus ports, without the TLS/domain part) even while the TLS/domain part keeps failing; app domains wait for the next successful full load.

5. **D5. Challenges: HTTP-01 and TLS-ALPN-01, both on.** Caddy tries the other when one fails ([Caddy, Automatic HTTPS](https://caddyserver.com/docs/automatic-https); [RFC 8555 §8.3](https://www.rfc-editor.org/rfc/rfc8555#section-8.3), [RFC 8737](https://www.rfc-editor.org/rfc/rfc8737)).
   - **Every Caddy HTTP server answers HTTP-01 before its handlers, whatever `automatic_https` says** (`caddyhttp/server.go` L709), so `:80`, `:443` (Cloudflare following its own redirect) and the public-port server all answer challenge paths.
   - **`:80`** is answered by `serverdock_http` after Caddy's challenge handling: the probe (D8); the redirects (D6, D14); anything else 421. No `reverse_proxy` on `:80`.
   - TLS-ALPN-01 with our connection policy: **verify at step 1** (V4). **Fallback:** HTTP-01 only (`challenges.tls-alpn.disabled`); the copy then says port 80 is required, and `acme_connection` names port 80 only.
   - **Non-standard listen ports:** the ACME issuer sets `challenges.http.alternate_port` and `challenges.tls-alpn.alternate_port` to the listen ports.

6. **D6. Presence and trust are read per request, never tracked by us.** Computed in the handlers and in `cert_status`, **without touching `caddytls.TLS.managing`** (an unlocked map written by `Manage` and `Cleanup`, `tls.go` L575, L652; read by `HasCertificateForSubject`, L931-947, which is therefore never called):
   - **Lookup:** the package-level `caddytls.AllMatchingCertificates(name)` (takes `certCacheMu`, `tls.go` L925) for managed certificates, excluding the file-loaded panel leaf by its SHA-256; the manager map for uploads. Race-checked in V7.
   - **`present(name)`**: an upload is in the map (expired or not), **or** a managed certificate in date matches the name. A waiting upload name has no map entry, so it is not present.
   - **`trusted(name)`**: a managed certificate in date for which `x509.Certificate.Verify` succeeds with the system roots, `DNSName` = the name, intermediates from the cached chain, and the current time. Results are cached by (SHA-256, name); **the cache is cleared on every load**. Staging, `--tls-issuer internal` and private-directory certificates are present but not trusted. **A host with no system CA roots** makes `trusted()` always false; `panel.status` then says "this server has no system CA certificates, so ServerDock can't confirm the panel's certificate is trusted", and plan 0009's `doctor` checks for roots.
   - **`:80` for an app domain:** `present` and not a test domain → `308` to HTTPS; otherwise a 503 page "HTTPS for this address isn't ready yet. The site owner can see why in ServerDock." (`Retry-After: 60`, QM4a-2); a test domain gets the variant "This address uses test certificates that browsers don't trust; open https://… directly to test it." An expired upload still redirects; a waiting upload name gets the 503 page.
   - **Panel hosts:** see D14.

7. **D7. Certificate events update the database through an in-process callback.** `events.handlers.serverdock_certs` (registered lazily in server mode) subscribes to `cert_obtained` and `cert_failed` only.
   - **The path:** a Go function injected only in server mode (nil in agent mode) runs `domains.record_cert_event` through the registry as the system invoker, in certmagic's goroutine, with a 2 s bound. No new goroutine. Events that fire **before the registry is wired at boot** are dropped and logged. Writes are **best effort**: a failed write is dropped, logged, and counted in an in-memory "dropped certificate events" counter shown in `panel.status` and by `doctor`.
   - **No deadlock:** the callback never takes the route lock and never runs a load; no route-lock path holds a database write transaction across `proxy_apply`. `TestEventDuringLoadUnderRouteLockDoesNotDeadlock`.
   - Event names, payloads and synchronous `Emit`: **verify at step 1** (V8). **Fallback** if events are unusable: no event writes; certificate state comes from `cert_status` and the D10 read rules; **D10a's replacement** is a `domains.check_acme` job scheduled at `acme_started_at` + 15 minutes, which pauses a name with no present certificate for one hour (then resumes as usual); **S-11's replacement**: the redirect relies on `trusted` alone, so it can follow a lapsed or transferred panel domain for the rest of its certificate's lifetime; **accepted by `security` in round 3** (see the accepted risks). Step 1 may evaluate the middle option: stop the redirect while the panel certificate is in its renewal window and no newer certificate shows.

8. **D8. DNS pre-checks run only on demand, in the control plane, say "unknown" when they cannot decide, and never probe private addresses.** `domains.check` (`admin`; also run by the Add form):
   0. `name` is validated with D16 **before any lookup**;
   1. resolve A and AAAA with the host's resolver (one 4 s deadline for the whole check);
   2. compare each address with the host's interface addresses;
   3. for addresses not on an interface, **probe at most 2 IPv4 and 2 IPv6 addresses, and only if `internal/netpolicy` classes them as public**. The probe is `GET http://<addr>/.well-known/serverdock/probe/<nonce>` with `Host: <name>`, port 80, no redirects, no proxy, 256 bytes read. **The nonce is 32 lowercase hex characters from `crypto/rand`, generated per probe by the control plane, never supplied by the caller.** The `:80` handler answers that shape with `HMAC-SHA256(k, nonce|host)` and gives 404 for any other path under `/.well-known/serverdock/`. `k` is random, created on the first `:80` provision in server mode, memory only;
   4. an address in Cloudflare's published ranges (embedded, dated, built lazily) is "behind Cloudflare's proxy" and is not probed;
   5. CAA records through `github.com/miekg/dns` if linked (V14; **fallback:** no CAA pre-check, CAA problems come from the ACME error).
   - **`internal/netpolicy` (new, minimal; M5 extends it):** an address is unmapped first (IPv4-mapped IPv6 → IPv4), then classed. **Public** means none of: every entry in the [IANA IPv4](https://www.iana.org/assignments/iana-ipv4-special-registry/) and [IPv6 Special-Purpose Address Registries](https://www.iana.org/assignments/iana-ipv6-special-registry/) that is not marked globally reachable (loopback, link-local, RFC 1918, CGNAT 100.64/10, ULA fc00::/7, documentation, benchmarking, unspecified, multicast and the rest); cloud metadata addresses; **NAT64** `64:ff9b::/96` and `64:ff9b:1::/48`; **6to4** `2002::/16`; **Teredo** `2001::/32`; the host's own addresses; `meta.app_subnet`, project networks and every Docker network subnet (read just before). The dial goes through a `net.Dialer.Control` that **re-checks the IP actually dialed, after unmapping**.
   - **Non-public addresses that are not on the host** get `reach_unknown` with no request sent.
   - No hairpin NAT gives `reach_unknown`. **ServerDock cannot test from inside whether a cloud firewall lets the internet reach ports 80 and 443**; the copy says so.
   - DNS-derived text is cleaned with `agent.CleanText`, cut, stored in `dns_check_json` and rendered as text. `domains.list` never runs a lookup or the probe.

9. **D9. CA choice: Let's Encrypt only; test certificates per domain; other directories by console flag.**
   - One ACME issuer, Let's Encrypt production. **No ZeroSSL fallback.**
   - **Test certificates are a per-domain option.** Test and production names sit in two automation policies. **Turning test certificates on is refused while the domain has a trusted certificate**: not because it evicts (it does not; staging and production share issuer key `""`), but because the production certificate would keep being served until renewal and then be replaced by an untrusted one. **Turning them off is two loads** (D3). **The panel domain never uses test certificates.**
   - Settings › HTTPS has only an optional contact email (Let's Encrypt no longer sends expiry emails, [ended 4 June 2025](https://letsencrypt.org/2025/06/26/expiration-notification-service-has-ended.html)). **`acme.set` stays `admin`, and must become Sensitive if it ever gains a directory or issuer field.**
   - Console flags: `--acme-directory URL` (https only, except a loopback host for tests; its help and the docs say "changing this after the panel domain has a certificate replaces the panel's certificate, and browsers that saw HSTS refuse an untrusted one"), `--acme-ca-root FILE` (roots trusted only for the directory), hidden `--tls-issuer internal` (`install_trust: false`; adds the `pki` app, its timer and its root key under `DATA/caddy`).
   - **Rate limits** ([Let's Encrypt](https://letsencrypt.org/docs/rate-limits/)): 50 certificates per registered domain per 7 days; **5 certificates per exact set of identifiers per 7 days** (Caddy issues one name per certificate, so the set is that one name); **5 failed validations per identifier per account per hour**; 300 new orders per account per 3 hours; 10 new accounts per IP per 3 hours. Removing a domain drops it from the in-memory cache (`Cleanup` → `RemoveManaged`) and the upload map, but **keeps its files**, so re-adding the name reuses the stored certificate (`ManageAsync` loads from storage first). Caddy's own retries back off up to a day for up to 30 days and try staging first after a failure ([Caddy docs](https://caddyserver.com/docs/automatic-https)); for a custom directory: V9.
   - **Shorter lifetimes:** 64-day certificates from 10 February 2027, 45-day from 16 February 2028 ([announcement](https://letsencrypt.org/2025/12/02/from-90-to-45.html)). Thresholds for automatic certificates are relative to lifetime.
   - OCSP stapling stays disabled; ARI stays on.

10. **D10. Certificate states, read rules and "Try again now".** States: **● Secure** (trusted, or an in-date upload), **… Setting up HTTPS**, **◇ Test certificate**, **◇ Not publicly trusted** (present, not a test domain, not trusted: a private directory or the internal issuer), **⏸ Paused** (only when the name is out of the **last successfully loaded** config, read from the applier's committed state, never from the `acme_paused` column, so a pause whose load failed is not shown as paused; D10a), **▲ Needs action**, **✕ Expired**, **◌ Unknown**.
    - **Read rules (no timer):** a present certificate whose NotBefore is after `cert_error_at` hides the old error; "Setting up" with no event for 15 minutes since **`acme_started_at`** becomes ▲ "No result yet"; ▲ also when the last attempt failed, when less than a sixth of an automatic certificate's lifetime is left and a renewal failed, when an upload is within 14 days of expiry, or when the last config load failed (D3).
    - "Needs attention" on the Overview shows every ▲, ✕ and ⏸.
    - **"Try again now"** is offered only on a ⏸ Paused name (including one paused by a rate limit whose `cert_retry_after` has passed). It enqueues `domains.resume_acme` now: one load. Limits: once a minute per domain, 10 a minute per install; refused while a rate-limit window is still open. A failing name that is not paused gets no button: certmagic is already retrying it, and the copy says "ServerDock keeps retrying automatically".

11. **D10a. Pausing failing names to stay under Let's Encrypt's limits.**
    - **Recording (callback, no load):** each `cert_failed` for an automatic name appends its time to `cert_fail_times` (the last 5, JSON) and records the error. When the **rolling one-hour count** reaches `P`, or the error is a rate limit with `cert_retry_after` in the future, and the name has **no trusted certificate**, the same write enqueues a `domains.pause_acme` job (once per name; skipped if one is queued or the name is already paused).
    - **`paused_until`** = the later of: the oldest of the last `P` failure times + 60 minutes, and `cert_retry_after` (capped at 7 days).
    - **Applying (job, one load):** `domains.pause_acme` (JobOnly, system invoker, existing scheduler) sets **`acme_paused = 1`** and `paused_until` through the route lock and applies, which is one load because the applied flag is in the config hash. It schedules `domains.resume_acme` at `paused_until` on the existing "next due" timer. `domains.resume_acme` sets `acme_paused = 0` and `acme_started_at = now` and applies (one load). **The generator reads only `acme_paused`**, never `paused_until` against the clock, so a deploy never changes the config hash.
    - **Re-check when the job runs (Revision 3).** Under the route lock, `domains.pause_acme` **does nothing** unless the domain still exists, is still `cert_source = 'acme'`, is neither `trusted` nor `present` (D6), and has no `cert_obtained_at` newer than the failure that queued it; otherwise a pause load would evict a certificate that was just obtained. `domains.resume_acme` does nothing for a domain that was removed or switched to an upload. `TestPauseJobSkipsANameThatGotACertificate`.
    - **A pause whose load fails** leaves `acme_paused = 1` in the database while Caddy still manages the name; the UI reads ⏸ from the last successful config (D10), and D3's fallback and `proxy_config_failed` apply.
    - **Boot:** `acme_paused` is read from the database, so a paused name stays out of the base config and crash-loop restarts cannot re-start its attempts; the resume job's `run_after` persists in the jobs table.
    - **`P`** is set at step 1 from V19 so ServerDock's worst case stays at or under 4 failed validations per name per hour, counting the two boot loads; default `P = 2`. Event writes are best effort (D7), so a dropped event can undercount by one; `P = 2` against Let's Encrypt's 5 leaves that margin, and dropped events are counted (D7).
    - **Trusted names are never paused** (leaving them out of `automate` would evict the certificate they serve). Every load restarts their renewal attempts, so repeated admin changes during a renewal failure can use up the hour's failed validations for that name. There is no outage while the certificate is valid: renewal starts with about a third of the lifetime left (≈30 days on a 90-day certificate, ≈15 on a 45-day one) and certmagic keeps retrying. Accepted risk; ▲ shows once a sixth of the lifetime is left.
    - Copy: "Paused to stay under Let's Encrypt's limits after repeated failures. ServerDock tries again at 14:20 UTC. Fix the problem shown below first, then press Try again now."

12. **D11. Bring-your-own certificate per domain (maintainer decision 2026-12-01).** Each app domain has one **certificate source**: **automatic** (default) or **uploaded**. The main use is a **Cloudflare Origin CA certificate** behind Cloudflare in "Full (strict)".
    - **Storage.** The chain is stored as text. The private key is sealed with secretbox, AAD `domain_certificates/<domain name>/key`, in **`secretbox.AppColumns()`**, so M3b's start and `admin reset` refusal counts uploaded keys. **The key is never returned, logged, shown again or sent to MCP; there is no reveal.** Upload, replace and switch are audited; the audit row holds the SHA-256, issuer and SANs only.
    - **Removing an upload is protected** (security X7): when an upload exists, `domains.use_automatic` and `domains.remove` (which deletes the key by cascade) run an inside-the-action check, the QM3b-11 mechanism: fresh 2FA, tokens denied, denials audited.
    - **`--forget-app-secrets`** also deletes uploaded keys and sets `cert_key_lost = 1`; such a domain serves the fallback leaf until a new upload or a switch to automatic.
    - **Validation at upload, in the control plane, before anything is stored** (refusals never echo PEM):
      - size before parsing: chain ≤ 32 KiB, key ≤ 16 KiB, at most 5 certificates;
      - PEM only: `CERTIFICATE` blocks; one `PRIVATE KEY`, `RSA PRIVATE KEY` or `EC PRIVATE KEY`; encrypted keys, `Proc-Type: 4,ENCRYPTED` or text between blocks refused ("upload the key without a passphrase");
      - the key matches the leaf (`tls.X509KeyPair`);
      - the leaf covers the domain (`VerifyHostname`; a wildcard covers exactly one label);
      - dates: not valid yet by more than 5 minutes, or expired: refused; fewer than 14 days left: warning;
      - chain order: the leaf first (reordered and reported otherwise); each certificate signed by the next one present; not checked against system roots;
      - strength: RSA 2048–8192 or ECDSA P-256/P-384; SHA-1 or MD5 leaf signatures refused; the leaf is not a CA and its EKU includes server authentication or is absent.
    - **The agent re-checks structure and safety only** (PEM shape, sizes, key matches leaf, key type and size). A refused put sets `cert_put_refused = 1`.
    - **Cloudflare Origin CA recognition** by signature against Cloudflare's embedded Origin CA roots (RSA and ECC, dated, source URL; [Cloudflare, Origin CA](https://developers.cloudflare.com/ssl/origin-configuration/origin-ca/)), never by issuer strings.
    - **Lifecycle** (computed on read): 30 days ◇; 14 days ▲ in "Needs attention"; 3 days urgent; expired ✕. Cloudflare sends no expiry notices (same source). M8 notifies at the same thresholds from the daily job. **An expired upload keeps being served** and keeps the `:80` redirect.
    - An uploaded certificate is never sent to a CA, renewed, or put in `automate`.

13. **D12. How an uploaded certificate reaches Caddy: a certificate-manager module reading an in-memory map, never the JSON config.**
    - **Preferred:** `tls.get_certificate.serverdock` reads one `atomic.Pointer` to an immutable map `name → *tls.Certificate` (with `Leaf` set, `certificates.go` L505-517). One automation policy lists the uploaded names with this manager and explicit issuers (never used). Policies with managers run in on-demand mode and take their permission only from the global `automation.on_demand.permission` (`automation.go` L294-340), which is **`tls.permission.serverdock_deny`**.
    - **Exact names only.** For a listed name with no upload (`byo_waiting`, `cert_key_lost`, `cert_put_refused`) the manager **returns the panel leaf**, because a nil answer plus the deny would fail the handshake before certmagic's default fallback (`handshake.go` L352-366, L395+). Visitors see a certificate warning or Cloudflare error 526.
    - **Replacing a certificate is one pointer swap**, no reload; new handshakes get the new certificate.
    - V11 confirms the manager with our `default_sni`/`fallback_sni`. **Fallback:** a custom `tls.certificates.serverdock` loader reading the same map at provision (one load per upload; the key still stays out of the JSON).
    - **Switching sources** is one load each way. Automatic → uploaded: the old managed certificate may win for a moment (`tls.go` L528-575; accepted). Uploaded → automatic: the fallback leaf until Let's Encrypt issues.
    - Certificates reach the agent through `tls_cert_put` / `tls_cert_drop`.

14. **D13. Agent ops (all `LocalOnly`, op protocol v1, strict decode, capped results).**

    | Op | Args | Result | Rules |
    |---|---|---|---|
    | `proxy_apply` (changed) | adds `domains: [{host, upstream \| static, test, paused}]`, `panel: {domain?, keep_ip}`, `acme: {directory, email?, ca_root_file?, issuer}`, `uploaded: [host]` | adds `config_error` | at most 200 domains; the agent swaps the table always and loads only on a new config hash (D3); remote agent unchanged |
    | `cert_status` | `hosts` (≤ 200) | per host: `source`, `present`, `trusted`, `not_before`, `not_after`, `issuer`, `sha256` | public data only; via `AllMatchingCertificates` and the map |
    | `tls_cert_put` | `host`, `chain_pem`, `key_pem` | `{sha256}` | structure and safety only; `key_pem` never echoed or logged; ≤ 64 KiB request |
    | `tls_cert_drop` | `host` | `{}` | |
    | `tls_cert_list` | — | `[{host, sha256}]` | boot comparison |

15. **D14. The panel domain.**
    - **Setting it** is `panel.set_domain` (admin, **Sensitive**, `SessionOnly`). One load; **the Host and Origin allowlists follow the committed config** after a successful load, for set and clear.
    - **"Trusted for redirects"** means `trusted(panel domain)`, **and** no `cert_failed` of kind `unauthorized`, `dns` or `connection` newer than the last `cert_obtained`, **and** keep-IP is off.
    - **Affected hosts:** every panel host except loopback and the panel domain itself, that is **every non-loopback IP literal (public or private) and every `--panel-host` name**.
    - **The IP → domain redirect:** while trusted for redirects, `GET`/`HEAD` on affected hosts, on `:443` and `:80`, get `308` to `https://<panel domain>` + `r.URL.EscapedPath()` + `?RawQuery`, built only from the configured name. Not redirected: `localhost`, `127.0.0.1`, `::1` Hosts (this exemption is Host-based) and `/api/` paths.
    - **The sign-in refusal (QM4a-5, answered yes).** While trusted for redirects, on affected hosts, the control plane answers **403 with "Sign in at https://<panel domain>"** to these routes, **whatever headers the request carries** (cookies, `Authorization` or none):
      - `POST /api/v1/setup/enroll`, `POST /api/v1/setup/complete`;
      - `POST /api/v1/auth/login`, `POST /api/v1/auth/2fa` (recovery codes go through it), `POST /api/v1/auth/reauth`;
      - the actions `auth.password_change`, `auth.totp_reenroll_begin`, `auth.totp_reenroll_confirm`, `auth.recovery_regenerate`.

      So an existing IP session keeps read access and non-Sensitive actions until it expires, but cannot get fresh 2FA or change credentials there. Logout and `auth.sessions_revoke` stay allowed (removing access always works). Token-authenticated action routes are not in the refused set, so API scripts keep working. **The check runs in the control plane on the matched route after its own path normalisation**, not as a Caddy prefix match.
      - **The loopback exemption for the refusal needs both** a loopback Host **and** a loopback TCP peer. The peer is the single `X-Forwarded-For` value that Caddy always overwrites and the control plane already trusts only on its socket (M2, G2), so a remote client sending `Host: localhost` is not exempt.
      - It lifts by itself when the condition stops holding.
    - **Break-glass:** the Settings switch "Keep the panel working on the IP address" (`panel.set_keep_ip`, Sensitive) and the flag **`--panel-keep-ip`** (audited at start when it changes).
    - **Sessions** are host-scoped `__Host-` cookies; the first visit to the domain needs a new sign-in.
    - **Re-secure checklist (G5).** Raised when `trusted(panel domain)` first holds (seen on its `cert_obtained` event or lazily on a `panel.status` read), whatever keep-IP says: `meta.totp_reenrol = pending`. Settings › Security and Overview show: "Your sign-in was set up over a self-signed connection, which someone on the network could have watched. At https://<panel domain>: 1. set up your authenticator again, 2. change your password, 3. make new recovery codes, 4. sign out other sessions", each linking to the M2 action (`auth.totp_reenroll_*`, `auth.password_change`, `auth.recovery_regenerate`, `auth.sessions_revoke`). **It clears only when `auth.totp_reenroll_confirm` succeeded on a request whose Host was the panel domain, after the certificate became trusted** (the audit row records the Host). "Dismiss" clears it and is audited.
    - **Passkeys (M4b):** the change dialog warns that changing the domain later removes passkeys.
    - **The panel domain must not be** an app domain, a `--panel-host` name, an IP literal or a reserved name.
    - **Behind Cloudflare's proxy:** warned against, not refused (QM4a-4).

16. **D15. HSTS on the panel domain only, without `includeSubDomains` or `preload`.** `Strict-Transport-Security: max-age=31536000` (QM4a-1) only when `Host` is the panel domain. Browsers ignore HSTS over connections with certificate errors ([RFC 6797 §8.1](https://www.rfc-editor.org/rfc/rfc6797#section-8.1)), and the panel domain never uses test certificates.

17. **D16. Domain name rules (fuzzed).** Trimmed; one trailing dot removed; IDNA (UTS 46, lookup) to ASCII; lowercased. Total ≤ 253; labels 1–63 LDH, no leading or trailing hyphen; at least two labels; last label not all digits; no IP literal; no `*`; not `localhost` or under `.localhost`, `.local`, `.internal`, `.test`, `.example`, `.invalid`, `.onion`, `.home.arpa`; **not a current `--panel-host` name**. The UI shows the Unicode form and, when it differs, the ASCII form. `golang.org/x/net/idna` must be linked (V14; else a rule 4 row). **At most 10 domains per service and 200 in total** (the same cap is used in the budget table and R11).

18. **D17. IPv6: dual-stack ingress, IPv4 containers.** Go sets `IPV6_V6ONLY=0` itself on wildcard `tcp` listeners (V17), so `net.ipv6.bindv6only` does not matter; hosts with IPv6 disabled get IPv4 only, and `TestListenersAcceptIPv6` skips there. Diagnostics check AAAA, because **Let's Encrypt prefers IPv6 and falls back to IPv4 only on a network-level failure of the first HTTP-01 request** ([Let's Encrypt, IPv6 support](https://letsencrypt.org/docs/ipv6-support/)).

19. **D18. Cloudflare and other proxies.**
    - **Automatic HTTPS through Cloudflare's proxy works with HTTP-01**; `:443` answers challenges too. Community reports name WAF rules, Bot Fight Mode and cache rules as things that break it ([Let's Encrypt community](https://community.letsencrypt.org/t/fyi-for-github-pages-or-vercel-netlify-with-cloudflare/231054), [Cloudflare community](https://community.cloudflare.com/t/let-lets-encrypt-bot-bypass-always-use-https/200274)); anecdotal, **verified at step 11 on a real zone**.
    - **Diagnostics:** "behind Cloudflare's proxy"; an Origin certificate on a name that does not resolve to Cloudflare; the certificate this server actually serves for the name (a local handshake), so "doesn't cover this name" (error 526) is caught.

20. **D19. Storage and backup of certificate material.** `DATA/caddy` holds the ACME account key, managed certificates and **their private keys, unsealed**, locks, and with `--tls-issuer internal` the `pki` root key. It is in `datadir.SecretPaths`; files 0600, directories 0700 (V13; step 8 test; plan 0009's `doctor` reports drift). **Plan 0010 puts `DATA/caddy` inside the encrypted part of the state archive.** `disable_storage_clean` stays on.

21. **D20. `SD_FQDN`** is the service's oldest app domain, set at the `check` stage. Domain changes apply at the next deploy.

## Design

### Overview: the proxy after M4a

```
:80   server "main"   (Caddy answers ACME HTTP-01 first)  [serverdock_http]      (no reverse_proxy)
        1 /.well-known/serverdock/probe/<32 hex>  -> HMAC(k, nonce|host); other /.well-known/serverdock/* -> 404
        2 affected panel hosts (non-loopback IP literals, --panel-host): GET/HEAD and trusted-for-redirects
             -> 308 https://<panel domain><path>?<query>     else -> 308 https://<host><port><path>?<query> (M2)
          localhost / loopback literal Hosts -> 308 https://<host><port>... (M2, never to the domain)
        3 panel domain: trusted -> 308; else 503 "not ready"
          app domain: present and not test -> 308; test -> 503 test variant; else 503 "not ready"
        4 anything else -> 421
:443  server "https"  TLS: managed (cache) -> manager (uploaded names; panel leaf if none) -> panel leaf (default/fallback SNI)
        (Caddy answers ACME HTTP-01 here too)
        route A: panel hosts  [HSTS only for the panel domain] [serverdock_panel: redirect]  [reverse_proxy -> cp.sock]
                 (the sign-in refusal is enforced in the control plane on the matched route)
        route B: any other host (only when at least one app domain exists)
                 [serverdock_app host mode]  [reverse_proxy {http.vars.sd_upstream}]
:<port> server "apps" (M3a, unchanged)
tls app: load_files [panel leaf]; automate [production names, applied-not-paused] + [test names, applied-not-paused];
         policies: ACME production; ACME staging; manager policy for uploaded names;
         automation.on_demand.permission = serverdock_deny (global); disable_ocsp_stapling; disable_storage_clean
events app: cert_obtained, cert_failed -> serverdock_certs -> injected callback (server mode only)
```

- **Tickers (plan 0002 rule 3 amendment, landing in step 4; approved by `footprint`).** One 10 s Caddy upstream-health ticker per `reverse_proxy` handler. `TestAppTickerCountsPerState`:

  | State | Caddy metrics tickers |
  |---|---|
  | no public port, no app domain (panel domain or not) | 1 (the panel's, since M1) |
  | public ports only | 2 |
  | app domains only (an upload-waiting domain counts) | 2 |
  | both | 3 |

  Never rebuilt by a table swap, a certificate-map swap or an event; only by a load. **Rejected alternative:** sharing the panel's `reverse_proxy` for route B. **If V15 shows ports and domains can share one server and one `reverse_proxy`, that is used and the amendment is dropped.**
- **One `Applier`, two hashes, last-attempted rule** (D3).
- **Remote agents:** nothing new is built in agent mode; the remote Caddy config stays byte-identical.

### Data model: migration `0006_domains.sql`

Once step 2 merges, 0006 is never edited. Additive (no table rebuild). `foreign_keys(1)` holds.

```sql
CREATE TABLE domains (
  id                INTEGER PRIMARY KEY AUTOINCREMENT,
  name              TEXT NOT NULL UNIQUE,      -- ASCII form, lowercase, no trailing dot; never edited
  kind              TEXT NOT NULL CHECK (kind IN ('app', 'panel')),
  service_id        INTEGER REFERENCES services(id) ON DELETE CASCADE,
  cert_source       TEXT NOT NULL DEFAULT 'acme' CHECK (cert_source IN ('acme', 'upload')),
  test_certs        INTEGER NOT NULL DEFAULT 0 CHECK (test_certs IN (0, 1)),
  route_error       TEXT,
  acme_started_at   TEXT,                      -- add, resume, source switch, test -> production
  cert_error_code   TEXT,
  cert_error_detail TEXT,                      -- cleaned CA problem text, <= 300 chars
  cert_error_at     TEXT,
  cert_retry_after  TEXT,
  cert_obtained_at  TEXT,
  cert_fail_times   TEXT NOT NULL DEFAULT '[]', -- D10a: JSON array of the last 5 failure times
  acme_paused       INTEGER NOT NULL DEFAULT 0 CHECK (acme_paused IN (0, 1)),  -- applied pause; jobs only
  paused_until      TEXT,
  cert_key_lost     INTEGER NOT NULL DEFAULT 0 CHECK (cert_key_lost IN (0, 1)),
  cert_put_refused  INTEGER NOT NULL DEFAULT 0 CHECK (cert_put_refused IN (0, 1)),
  dns_check_json    TEXT,
  dns_checked_at    TEXT,
  created_at        TEXT NOT NULL,
  CHECK ((kind = 'panel') = (service_id IS NULL)),
  CHECK (kind = 'app' OR (cert_source = 'acme' AND test_certs = 0)),
  CHECK (cert_source = 'acme' OR (test_certs = 0 AND acme_paused = 0))
) STRICT;
CREATE UNIQUE INDEX domains_one_panel ON domains(kind) WHERE kind = 'panel';
CREATE INDEX domains_service ON domains(service_id);

CREATE TABLE domain_certificates (
  domain_id         INTEGER PRIMARY KEY REFERENCES domains(id) ON DELETE CASCADE,
  chain_pem         TEXT NOT NULL,
  key_ciphertext    BLOB NOT NULL,             -- secretbox AppColumns, AAD "domain_certificates/<domain name>/key"
  sha256            TEXT NOT NULL,
  issuer            TEXT NOT NULL,
  sans_json         TEXT NOT NULL,
  not_before        TEXT NOT NULL,
  not_after         TEXT NOT NULL,
  cloudflare_origin INTEGER NOT NULL CHECK (cloudflare_origin IN (0, 1)),
  actor_kind        TEXT NOT NULL, actor_id TEXT NOT NULL,
  uploaded_at       TEXT NOT NULL
) STRICT;
```

- **`acme_paused` is written only by `domains.pause_acme` and `domains.resume_acme`** (and cleared by `domains.remove` with the row).
- Separate flag columns, not a shared `needs_attention` slot (M3b's `env_lost` lesson).
- **`meta` keys:** `acme_email`, `panel_keep_ip`, `panel_keep_ip_flag_last`, `totp_reenrol`, `proxy_config_error` (the last failed config load's reason and hash, cleared by the next successful load).
- **Fixture:** `v6.db` generated by `TestGenerateV6Fixture`, with an upgrade test from `v5.db`.

### Route generation (`internal/domains`, through M3a's route lock)

- `deploy.applyRoutes` reads services, active deploys, domains (test flags, **applied** pause flags), the uploaded-name set, panel domain, keep-IP, ACME settings and the current `--panel-host` list, builds answers, validates each domain, and calls `proxy_apply`. **No other code calls `proxy_apply`.** The boot base config uses the same generator.
- The route lock never holds a database write transaction across `proxy_apply`.
- Service delete cascades its domains; the apply after it is one load if it had domains.

### Diagnostics and the UI copy

Every message has a heading (state word), what happened, and what to do. `<…>` values are cleaned. CA problem text is cleaned, cut to 300 characters and rendered as text.

| Code | Shown as | What happened | What to do |
|---|---|---|---|
| `dns_ok` | ● DNS points here | `<name>` points to `<addr>`, which is this server. | Nothing. "We can't test from inside whether your provider's firewall lets the internet reach ports 80 and 443." |
| `dns_reaches` | ● Reaches this server | `<addr>` isn't on this server, but a test request to it arrived here. | Nothing. |
| `dns_none` | ▲ No address records | `<name>` has no A or AAAA record yet. | At your DNS provider, add an A record for `<name>` pointing to `<ipv4>` (and an AAAA record pointing to `<ipv6>` if you use IPv6). New records can take from a few minutes to an hour to show up. |
| `dns_nxdomain` | ▲ Name doesn't exist | DNS says `<name>` does not exist. | Check the spelling, and that the domain is registered and its name servers are set. |
| `dns_elsewhere` | ▲ Points to another server | `<name>` points to `<addr>`, which is not this server, and a test request to it didn't arrive here. | Change the A record to `<ipv4>`. |
| `dns_aaaa_elsewhere` | ▲ IPv6 address is wrong | The A record is right, but the AAAA record points to `<addr6>`, which doesn't reach this server. Let's Encrypt tries IPv6 first, so the certificate will fail. | Fix the AAAA record to `<ipv6>`, or delete it. |
| `dns_cloudflare` | ◇ Behind Cloudflare's proxy | Requests for `<name>` go to Cloudflare first (orange cloud). | This works with automatic HTTPS or an Origin certificate. In Cloudflare, set SSL/TLS to **Full (strict)** once the certificate here is ready. If issuing fails, check that no Cloudflare WAF, bot or cache rule blocks `/.well-known/acme-challenge/`. Your app sees Cloudflare's addresses as visitor IPs. |
| `dns_unknown` | ◌ Couldn't check DNS | This server couldn't look up `<name>` (`<timeout \| resolver error>`). | Try again. If it keeps failing, check this server's DNS settings. |
| `reach_unknown` | ◌ Couldn't confirm | `<name>` points to `<addr>`, and ServerDock couldn't confirm it reaches this server. *(Non-public:)* "It's a private or special address that isn't this server's; ServerDock doesn't test those." *(Public:)* "Some routers don't let a server reach its own public address." | If you know `<addr>` reaches this server, continue. |
| `caa_blocks` | ▲ Your DNS blocks Let's Encrypt | A CAA record on `<zone>` allows only `<cas>`. | Add a CAA record `0 issue "letsencrypt.org"`, or upload a certificate instead. |
| `acme_connection` | ▲ Let's Encrypt couldn't connect | Let's Encrypt couldn't reach `<addr>` on port 80 or 443. | Open ports 80 and 443 to the internet in your provider's firewall (and on this server's firewall, if it has one). ServerDock keeps retrying automatically. |
| `acme_unauthorized` | ▲ Another server answered | Let's Encrypt reached a server that isn't this one. | Make sure every A and AAAA record for `<name>` points to this server. ServerDock keeps retrying automatically. |
| `acme_dns` | ▲ Let's Encrypt couldn't find the name | Let's Encrypt's DNS lookup for `<name>` failed. | Wait for new records to spread. ServerDock keeps retrying automatically. |
| `acme_rate_limited` | ⏸ Let's Encrypt rate limit (paused name) / ▲ Let's Encrypt rate limit (a trusted name whose renewal was refused; never paused) | Let's Encrypt won't issue a new certificate for `<name>` until `<time UTC>` (`<limit>`). | Nothing to do: ServerDock tries again then. Removing and re-adding the domain doesn't help. |
| `acme_paused` | ⏸ Paused | Several attempts failed in the last hour, so ServerDock paused to stay under Let's Encrypt's limits. | Fix the problem shown with the last error, then press **Try again now**, or wait: ServerDock tries again at `<time UTC>`. |
| `acme_no_result` | ▲ No result yet | Let's Encrypt hasn't finished after 15 minutes and ServerDock has no error to show. | Check DNS below. ServerDock keeps retrying automatically. |
| `acme_rejected` | ▲ Let's Encrypt won't issue for this name | `<cleaned detail>` | Use a name you control under a public domain, or upload a certificate. |
| `acme_other` | ▲ Certificate request failed | `<cleaned detail>` | ServerDock keeps retrying automatically. If it keeps failing, see the docs link. |
| `test_cert` | ◇ Test certificate | This domain uses Let's Encrypt's staging service. Browsers will show a warning. | When testing is done, switch to real certificates. |
| `not_public` | ◇ Not publicly trusted | The certificate comes from `<issuer>`, which browsers don't trust by default. | That's expected with a private certificate authority. For a public site, use Let's Encrypt. |
| `no_roots` | ◌ Can't check trust | This server has no system CA certificates, so ServerDock can't confirm certificates are trusted. | Install your system's CA certificates package (for example `ca-certificates`). |
| `proxy_config_failed` | ▲ Proxy configuration not applied | The proxy couldn't apply the latest configuration: `<reason>`. Apps keep serving with the previous configuration; new domains and changes wait. | Fix the cause, then press **Try again**. |
| `byo_waiting` | … Waiting for your certificate | This domain uses an uploaded certificate, and none is uploaded yet. Visitors see a certificate warning, or Cloudflare error 526. | Upload the certificate and key, or switch to automatic HTTPS. |
| `byo_expiring` | ◇ / ▲ Expires in `<n>` days | The uploaded certificate expires on `<date UTC>`. ServerDock can't renew uploaded certificates. | Create a new certificate (for Origin certificates, in Cloudflare › SSL/TLS › Origin Server) and replace this one. |
| `byo_expired` | ✕ Certificate expired | The uploaded certificate expired on `<date UTC>`. Browsers, and Cloudflare in Full (strict), reject it. | Replace it now, or switch to automatic HTTPS. |
| `byo_origin_not_proxied` | ▲ Browsers will reject this certificate | This is a Cloudflare Origin certificate, which only Cloudflare trusts, but `<name>` doesn't go through Cloudflare's proxy. | In Cloudflare DNS, turn the proxy on (orange cloud) for `<name>`, or switch to automatic HTTPS. |
| `served_mismatch` | ▲ Wrong certificate served | This server sends a certificate for `<sans>` when asked for `<name>`. | Upload a certificate that covers `<name>`, or switch to automatic HTTPS. |
| `cert_key_lost` | ▲ Certificate key lost | The private key was deleted with the lost master key. Visitors see a certificate warning, or Cloudflare error 526. | Upload the certificate and key again, or switch to automatic HTTPS. |
| `cert_put_refused` | ▲ Certificate couldn't be loaded | ServerDock couldn't load the stored certificate at start (`<check>`). | Upload the certificate again, or switch to automatic HTTPS. |

ACME problem types are mapped from RFC 8555 error URNs ([§6.7](https://www.rfc-editor.org/rfc/rfc8555#section-6.7)), with recorded problem documents as fixtures (Pebble enforces no rate limits).

### Actions added or changed in the registry

| Action | Risk | Scope | Flags | Notes |
|---|---|---|---|---|
| `domains.list` | read | read | — | never a lookup or probe |
| `domains.check` | read | **admin** | 6 a minute per credential, 20 per install | D8 |
| `domains.add` | mutate | admin | — | `{service, name, source, test}`; one load |
| `domains.remove` | mutate | admin | **inside-the-action check when an upload exists** (fresh 2FA, tokens denied) | one load; files kept |
| `domains.move` | mutate | admin | — | table swap |
| `domains.set_test_certs` | mutate | admin | — | turning on refused while trusted; never on the panel domain; off = two loads |
| `domains.retry` | mutate | admin | once a minute per domain, 10 per install | only on a paused name; enqueues `domains.resume_acme` now |
| `domains.set_certificate` | mutate | admin | **Sensitive** | `key_pem` `sd:"secret"`; audit row: SHA-256, issuer, SANs |
| `domains.use_automatic` | mutate | admin | **inside-the-action check when an upload exists** | one load |
| `domains.pause_acme` | mutate | admin | **JobOnly**, system invoker | D10a; one load |
| `domains.resume_acme` | mutate | admin | **JobOnly**, system invoker | D10a; one load |
| `domains.check_acme` | mutate | admin | **JobOnly**, system invoker; **only if D7's fallback is taken** | D7 |
| `domains.record_cert_event` | mutate | admin | ConsoleOnly (system), `System` = "record a certificate event from the embedded proxy on the domain's row" | D7 |
| `services.create` (changed) | mutate | admin | — | optional `domain`; one transaction, one load |
| `services.get`, `services.list` (changed) | read | read | — | domains with states |
| `panel.status` | read | read | — | domain, state, trusted-for-redirects, keep-IP source, re-secure checklist, no-roots warning, dropped-event count |
| `panel.set_domain` | mutate | admin | **Sensitive, SessionOnly** | one load |
| `panel.set_keep_ip` | mutate | admin | **Sensitive, SessionOnly** | table swap |
| `acme.get` | read | read | — | email only to `admin` |
| `acme.set` | mutate | admin | — | `{email?}`; one load; **becomes Sensitive if it ever gains a directory or issuer field** |
| `auth.totp_reenrol_dismiss` | mutate | admin | SessionOnly | audited |
| `auth.totp_reenroll_confirm` (changed) | — | — | — | audit row records the request Host (X5) |

- **Unattended work** added to `security.md`: `domains.record_cert_event`, `domains.pause_acme`, `domains.resume_acme` (and `domains.check_acme` if used).
- MCP gets `domains.list`, `panel.status` and `acme.get` only.
- OpenAPI and web types regenerated; the route matrix covers every new action.

### UI (SPA)

**Mockups first, a visual review with screenshots, wireframes only as labelled previews** (maintainer rule).

1. **Service › Domains** (sub-navigation Deploys · Environment · **Domains** · Settings).
   - Table at ≥ 768 px (`<caption>`, `.table-wrap`) and cards below: Domain (Unicode and ASCII when they differ), HTTPS state (word + symbol), Certificate, DNS, "Details".
   - **Add domain**: "Domain name" (hint with the A and AAAA records); "Certificate" radio group **Automatic (Let's Encrypt), recommended** / **I'll upload my own (for example a Cloudflare Origin certificate)**; under Automatic, "Use test certificates while I set this up (browsers will warn)"; **Check DNS** with its result in a `role="status"` region; **Add domain** → confirmation dialog naming the domain, the service and what happens next (with the DNS-not-ready and other-domain-failing notes).
   - Empty state with a hint and docs link.
   - While a domain is "Setting up", polling `domains.list` only while visible: 5 s for 2 minutes, then 15 s, for at most 10 minutes, then a Refresh button; one announcement per state change.
2. **Domain details** (`/services/[project]/[name]/domains/[domain]`): HTTPS (state, source, issuer, dates, SHA-256, last error with its copy, **Try again now** only when paused, the test-certificate switch); DNS (**Check again**); What this server serves; Certificate (Upload / Replace, Switch to automatic: step-up when an upload exists); Remove domain (step-up when an upload exists).
3. **Upload certificate**: **Certificate chain (PEM)** and **Private key (PEM)** labelled textareas (monospace, `autocomplete="off"`, `spellcheck="false"`) each with a **Choose file** button. Above them:
   > **About Cloudflare Origin certificates.** A Cloudflare Origin certificate is a free certificate that only Cloudflare trusts. Use it when this domain stays proxied through Cloudflare (orange cloud) with SSL/TLS set to **Full (strict)**. If you turn the proxy off, visitors' browsers will reject it. It doesn't stop anyone from reaching this server directly; ServerDock can't yet limit this domain to Cloudflare. Cloudflare doesn't remind you before it expires; ServerDock warns you 30, 14 and 3 days ahead.

   "The private key is stored encrypted and is never shown again." Step-up on submit; errors in the summary linked to the field; **the key text never goes into a store, URL, history state or browser storage, and is cleared on success and on navigating away**.
4. **New service:** optional "Domain" field.
5. **Settings › HTTPS:** contact email; the CA in use (read-only); this server's addresses; the no-roots warning when it applies.
6. **Settings › Panel address:** current access; **Panel domain** with Check DNS, the Cloudflare warning, the passkey note, the new-sign-in note, and "Once the domain works, signing in on the IP address is switched off, except over an SSH tunnel"; Save (step-up); state; "Open the panel at …" once trusted; **Keep the panel working on the IP address** (step-up; "on (set by the server flag)" and disabled when the flag is set).
7. **Settings › Security:** the re-secure checklist ("do this at https://<panel domain>") with a link per item and "Dismiss". On an IP host the links say they open the panel domain.
8. **Overview:** "Needs attention" entries for ▲/✕/⏸ domains, a failed proxy config, the panel certificate, expiring uploads (urgent first), the checklist, keep-IP info. **Services list:** a Domain column. **The refused IP sign-in page** shows "Sign in at https://panel.example.com" as a link, not an error.

**Accessibility (plan 0002 rule 6; M2 and M3a rules carry over):** states as word plus symbol, absolute dates with timezone; every row control's name includes the domain; one `role="status"` region for results and polling, the page's `role="alert"` once for failures, no focus moves, polling stops when hidden; `<fieldset>`/`<legend>` for radio groups; visible labels and `aria-describedby` hints on upload fields; file buttons name their target; dialogs name target and consequence, verb buttons, Cancel focused, Escape closes, focus returns; 44 px targets, reflow at 320 px, both themes, forced colours, reduced motion, keyboard-only; zero axe violations in all 8 projects; a manual screen-reader pass by the maintainer.

### Planner defaults (the maintainer may change any)

- 10 domains per service, 200 in total; primary domain = oldest.
- Let's Encrypt production, no ZeroSSL; HTTP-01 and TLS-ALPN-01; ECDSA P-256 for ACME certificates.
- HSTS one year, no `includeSubDomains`, no `preload`.
- Upload limits: chain 32 KiB, key 16 KiB, 5 certificates, RSA 2048–8192 or ECDSA P-256/P-384.
- Upload warnings at 30, 14 and 3 days; automatic warning when a renewal failed and a sixth of the lifetime is left.
- D10a: `P` from step 1 (default 2), rolling hour, pause capped at 7 days.
- `domains.check`: 6 a minute per credential, 20 per install; "Try again now": once a minute per domain, 10 per install.

## Footprint rules for new Go code (S4)

- **No package-level work** in `internal/domains`, `internal/netpolicy` or the new proxy code. Named under `nopkginit`: the Cloudflare prefix list, the Origin CA roots, the netpolicy range tables and the copy tables (`sync.OnceValue`), and the probe HMAC key (created on the first `:80` provision).
- **Agent mode runs none of it.** The remote op table stays `{hello, logs}`; the remote Caddy config is byte-identical.
- **No new runtime dependency** (V1, V14; binary diff with the same toolchain, `-trimpath`, server build, gzip; a rule 4 row if anything is not linked).
- **No new timer of ours.** The D10a jobs use the existing scheduler timer.
- **Caddy and certmagic background work** listed in architecture.md Background work **in step 4**: certmagic maintenance now with real work (renew check and CA-paced ARI fetch per certificate); one goroutine and timer per failing automatic name (up to 30 days; at most 200; fewer with D10a pauses); the lock refresher while a lock is held; the `pki` timer with `--tls-issuer internal` only; the second app metrics ticker.

## Footprint budget

**Allocation:** S2 ≤ 61 MB, S4 ≤ 46.9 MB (slack +2 / +0.5). Ceilings 200 / 100 MB; tripwires 80 / 50 MB. **Baseline: M3b's CI numbers.** Each step is judged by the CI full-run median plus an explained cause.

| | M3b (estimate) | M4a estimate | Limit | Cost |
|---|---|---|---|---|
| **S2 live watcher** (no domains) | ≈ 55 MB | **+0.3–0.6 MB** | ≤ 61 | code pages only (no-domain golden) |
| **S12: S2 with 2 domains** (report-only, Pebble) | — | **+1–2.5 MB** over S2 | report; ≤ 61 | ACME and x509 code pages; ≈ 10 KB per certificate; one more `reverse_proxy` and ticker |
| **S4** | ≈ 46.7 MB | **+0–0.2 MB** | 46.9 | file-backed pages; nothing registered in agent mode |
| Idle CPU | 0.00 % | 0.00 % without domains; with domains one or two more 10 s in-memory ticks, the 10-minute renew check and CA-paced ARI fetches | < 1 % / < 0.5 % | |
| Peak during issuance | — | 1 name and **10 at once**; expected ≤ 5 MB for one | report | certmagic's concurrency from V20 |
| At the 200-domain cap | — | managed cache ≈ 2 MB; upload map ≈ 1–2 MB; ≤ 200 failing-name goroutines (≈ 0.8 MB stacks) in the worst case | report | |
| Binary (gzip) | ≈ 20.3 MB | **≈ +0.2–0.4 MB** against M3b's released binary | ≤ 40 MB | |
| SPA JS | M3b + | ≈ +10–15 KB; per-route chunks in steps 12–13 | ≤ 250 KB first load | |
| Disk | — | `DATA/caddy` ≈ 10 KB per distinct name, kept after removal | — | |

**Raises idle RAM?** With no domains, only code (≤ 0.6 MB). With domains, a bounded amount per certificate and **up to two more ticker goroutines** (one for app domains, one for public ports, per the ticker table). No new timer of ours.

**S12 method:** `bench/run.sh` scenario 12, report-only, runnable in CI with Pebble; the Pebble variant is the reported number (the internal-issuer variant adds the `pki` timer and is a comparison only); the idle window starts after both certificates are issued and the ACME client's idle connections have closed; two numbers (same process after issuance; after a restart); median of per-run medians.

**When things are measured:** every Go step's PR records the CI full-run S4 and S2 medians against M3b's; QUICK S4 only as same-machine A/B screens; step 4: S2 RSS and goroutines with no domains, and the S4 burst assertion; **step 5 is the judged S4 checkpoint, and work stops before step 6 if its median is above 47.4 MB**; step 11: peaks and goroutine dumps with managed and failing names; step 14: release numbers (full S4 against M3b's CI median with VmHWM as a watch figure, S2, S12, peaks, binary, SPA) in research 05.

## Security notes

- **New inputs (fuzzed):** domain names, Host values, uploaded PEM (both processes), ACME email, the probe path, op arguments, CA and DNS text (cleaned, cut, text only), netpolicy classification (`FuzzNetpolicyClassify`).
- **Parsing untrusted PEM:** size caps first; standard library only; RSA ≤ 8192 bits; errors never echo PEM.
- **Private keys:** uploaded keys in secretbox `AppColumns`, never shown, Sensitive to upload, step-up to remove; the SPA never stores them; the sentinel suite plants one. ACME keys, the account key and the `pki` root key are unsealed in `DATA/caddy` (0600/0700, `SecretPaths`, encrypted archive).
- **ACME abuse (row 93):** only admin-added names; global on-demand deny.
- **The probe:** `admin`; name validated first; crypto-random nonce per probe; only public addresses after unmapping (IANA special-purpose, NAT64, 6to4, Teredo, host, Docker and app networks refused); re-checked at dial; at most 4 per check; no redirects or proxy.
- **Host routing:** only route A reaches the control plane; app domains can never equal panel hosts; allowlists follow the committed config.
- **Redirects:** targets from configured names and the escaped path and query only.
- **Sign-in refusal:** exact routes and actions, on the same host set as the redirect, whatever headers the request carries, enforced on the matched route in the control plane; the loopback exemption needs a loopback TCP peer as well as a loopback Host.
- **Sibling subdomains:** CSRF header, exact Origin check and `__Host-` cookies; copy recommends a separate parent.
- **G15 closed** (D14, D15). **G5's M4 part closed** (re-secure checklist done on the panel domain).
- **Accepted risks added by M4a** (written into `docs/security.md` at step 14):
  - Cloudflare's addresses as client IPs for apps until Phase 2;
  - a domain with an Origin certificate can still be reached directly, bypassing Cloudflare;
  - the panel behind Cloudflare's proxy keys the sign-in back-off on Cloudflare addresses (QM4a-4);
  - an app domain shows a ServerDock page over plain HTTP before its first certificate (QM4a-2);
  - an expired upload keeps being served;
  - managed keys and the ACME account key are unsealed in `DATA/caddy`;
  - stored certificates of removed domains stay on disk;
  - ServerDock can't see a cloud firewall from inside; non-public names always show "unknown";
  - **every load restarts renewal attempts for trusted names that are failing renewal; they are never paused, so repeated admin changes can use up that name's failed validations for the hour; no outage while the certificate is valid** (D10a);
  - during a switch from automatic to uploaded, the old managed certificate can be served for a moment;
  - an existing IP session keeps read access and non-Sensitive actions until it expires, after the domain becomes trusted;
  - **if D7's events fallback is taken (accepted by `security`, round 3):** the redirect relies on `trusted` alone, so it can keep sending admins to a panel domain that has lapsed or been transferred to someone else for the rest of the certificate's lifetime (up to about 90 days). Step 1's notes record it if V8 fails; step 1 may also evaluate the middle option of stopping the redirect while the panel certificate is in its renewal window and no newer certificate shows;
  - **no server sets `trusted_proxies`** (a rule, not a risk): Phase 2's Cloudflare client-IP work must be per route, never server-wide.
- **Remote agents:** every new op is `LocalOnly`.

## Steps (each one PR-sized, in order)

1. **Spike: verify against Caddy v2.11.9 and Pebble; ADR 0004 addendum B for the maintainer.**
   - Do: a throwaway program plus the CI Pebble harness (`ghcr.io/letsencrypt/pebble` and `pebble-challtestsrv`, pinned by digest, test-only). Answer each item from the source and a run; write Revision 4.

     | V | Question | Class |
     |---|---|---|
     | V1 | ACME issuer, internal issuer (`pki`) and events app linked today (binary diff 0) | informational (rule 4 row if not) |
     | V2 | `automate` manages names with every server's `automatic_https` disabled | **no fallback** |
     | V3 | HTTP-01 answered on every server, `:443` included (`server.go` L709) | informational (confirm) |
     | V4 | TLS-ALPN-01 with our connection policy | fallback: HTTP-01 only, copy changed (D5) |
     | V5 | issuance is asynchronous; a failing name never fails `caddy.Load` | **no fallback** |
     | V6 | the cache survives `caddy.Load`; unrelated additions neither re-issue nor drop certificates; Pebble authorizations across N reloads while one name fails | **no fallback** |
     | V7 | `AllMatchingCertificates` per request: cost, and **`-race` with concurrent reads during loads** | **no fallback** |
     | V8 | event names, payloads, synchronous `Emit` | fallback: D7 |
     | V9 | staging-first retries for Let's Encrypt and for a custom directory | informational (copy) |
     | V10 | goroutines and timers with 0/1/2 managed and 0/1/2 failing names; ARI cadence; lock refresher; `pki` timer | informational (Background rows) |
     | V11 | the manager with the global deny: an empty entry gets the panel leaf and never an order; `default_sni`/`fallback_sni`; exact names | fallback: the loader (D12) |
     | V12 | both directions of a source switch | informational (confirm) |
     | V13 | certmagic file modes | informational (test) |
     | V14 | `x/net/idna` and `miekg/dns` linked | fallback: no CAA pre-check; rule 4 row for IDNA |
     | V15 | ports and domains in one server and one `reverse_proxy` | both outcomes acceptable (drop or keep the amendment) |
     | V16 | Pebble: short validity, challtestsrv AAAA `::1`, both challenge ports, `alternate_port` | fallback: a clock hook in the expiry test |
     | V17 | Go's wildcard listener sets `IPV6_V6ONLY=0` | informational (test skip) |
     | V19 | failed validations per load restart, **including the two boot loads**, with Caddy's challenge switching; sets `P` | fallback: if one restart already exceeds 4, limit each attempt to one challenge type (HTTP-01 unless port 80 is closed) and re-measure; if still above 4, stop and revise |
     | V20 | certmagic's issuance concurrency limit | informational (peak test) |

     (V18 was dropped in Revision 2 together with runtime `Manage`.)
   - Gate: the [step 1 gate](#entry-gate), including the maintainer's acceptance of addendum B.
   - Tests: the harness issues one certificate in CI; goroutine dumps committed.
   - Footprint: goroutine dumps; binary diff; CI S4 median.
   - Reviewers: `reviewer`, `systems` (required), `security` (required), `footprint` (required).

2. **Schema 0006, domain and Host name rules.**
   - Do: migration 0006, `TestGenerateV6Fixture`, `v6.db`; D16; the shared Host normaliser; the store layer.
   - Tests: migrations fresh and from `v5.db`; `TestOnePanelDomainAtMost`; `TestPanelKindHasNoServiceUsesProductionACME`; `TestTestCertsOnlyForAutomaticAppDomains`; `TestUploadedDomainsAreNeverPaused`; `TestDomainsCascadeWithTheService`; `TestNameRulesTable`; `TestAppDomainCannotBeAPanelHost`; `TestHostNormalisationTable`; `TestUnicodeAndASCIIFormsShownWhenTheyDiffer`; `FuzzDomainName`; `FuzzHostNormalise`.
   - Footprint: CI S4 median.
   - Reviewers: `reviewer`, `security` (required), `systems`.

3. **Uploaded-certificate validation and storage (built, not registered).**
   - Do: every D11 check; reordering; Origin recognition by signature; the sealed store in `AppColumns()`; the refusal counting uploaded keys; `--forget-app-secrets` and `cert_key_lost`.
   - Tests: `TestUploadRefusesKeyThatDoesNotMatch`; `TestWildcardCoversOneLabelOnly`; `TestUploadRefusesExpiredAndNotYetValid`; `TestUploadWarnsUnder14Days`; `TestChainReorderedWhenLeafIsNotFirst`; `TestChainRefusedWhenALinkIsNotSigned`; `TestWeakKeysAndSHA1Refused`; `TestEncryptedKeyRefusedWithAPlainMessage`; `TestJunkBetweenPEMBlocksRefused`; `TestSizeCapsCheckedBeforeParsing`; `TestCloudflareOriginRecognisedOnlyBySignature`; `TestRefusalsNeverEchoPEM`; `TestUploadedKeyOpensOnlyForItsDomain`; `TestUploadedKeysCountForTheWrongKeyRefusalAtStart`; `TestAdminResetRefusesWithUploadedKeysAndAWrongKey`; `TestForgetAppSecretsDeletesUploadedKeysAndFlagsDomains`; `FuzzCertUpload`.
   - Footprint: CI S4 median.
   - Reviewers: `reviewer`, `security` (required).

4. **Proxy config, `:80` handler, host table, policies, events; the applier's last-attempted rule; the ticker amendment.**
   - Do: `BuildConfig` with domains (no uploaded policy yet); `serverdock_http`, `serverdock_panel` (redirect), host mode; `alternate_port`s; the config/table split with **"always swap the table; load only on a new config hash; never retry a failed hash on a deploy"**; the base config at `Start` with the **panel-only fallback**; D6 via `AllMatchingCertificates`, with the trust cache cleared on each load. Land the rule 3 amendment and the Background work rows.
   - Tests: the no-domain golden; goldens with domains, test domains, an applied pause, the panel domain; `TestAgentBuildConfigGolden` unchanged; `TestNoPKIAppUnlessInternalIssuer`; the M2 redirect tests; `TestS4BurstHostIsAPanelHost`; `TestUnknownHostIs421FromCaddy`; `TestAppDomainNeverReachesTheControlPlane`; `TestDeploySwitchUpdatesPortAndDomainsWithoutALoad`; **`TestFailedConfigLoadDoesNotBlockDeploySwitch`**; **`TestFailedConfigHashIsNotRetriedOnDeploy`**; **`TestBaseConfigFailureFallsBackToPanelOnly`**; **`TestBadACMESettingsAtBootStillServePublicPorts`**; **`TestPortChangeAfterFailedDomainLoadStillApplies`**; **`TestNoTrustedProxiesInAnyServerWithDomains`** (golden); **`TestForgedXFFOnSocketIgnoredByCaddyOverHTTPS`** (with an app domain present); `TestAddDomainIsOneLoad`; `TestGeneratorRejectedDomainCostsNoLoad`; `TestHTTPRedirectOnlyWhenPresent` (expired upload redirects; waiting upload name gets 503; test domain variant); `TestTrustedNeedsSystemRootsAndTheName`; `TestTrustCacheClearedOnLoad`; `TestNeverReadsTLSManaging` (a lint test that `HasCertificateForSubject` is not called); `TestProbeAnswersOnlyTheNonceShape`; `TestRedirectTargetsIgnoreAbsoluteFormAndDoubleSlash`; `TestHSTSOnlyOnThePanelDomainWithoutIncludeSubDomainsOrPreload`; `TestChallengeAnsweredOnTheHTTPSServer`; `TestListenersAcceptIPv6`; `TestAppTickerCountsPerState`; `nopkginit`.
   - Footprint: CI S2 and S4 medians; S2 RSS and goroutines with no domains.
   - Reviewers: `reviewer`, `systems` (required), `security` (required), `footprint` (required).

5. **Certificates in the agent: manager and deny modules, uploaded policy, map, `cert_status`, `tls_cert_*`, event module.**
   - Do: D12 (or the loader), D13, the D7 module (nil callback in agent mode); the boot put pass before the first load.
   - Tests: `TestUploadedCertServedWithoutALoad`; `TestReplaceSwapsForNewHandshakesOnly`; `TestDenyPermissionNeverIssuesOnDemand` (a listed name with no map entry: handshake gets the panel leaf, no order, and `:80` gives 503 because the name is not present); `TestWaitingUploadNameServesFallbackLeaf`; `TestManagerMatchesExactNamesOnly`; `TestManagerCertHasLeafSet`; `TestNoUploadedNameHandshakesAgainstAnEmptyMapAtBoot`; `TestUploadedCertServedFromTheFirstDomainLoad`; `TestCertPutChecksStructureOnly`; `TestCertPutKeyNeverInLogsOrErrors`; `TestWorstCaseCertPutFitsTheRequestLine`; `TestCertStatusReturnsPublicDataOnly`; `TestRemovedDomainLeavesCacheAndMap`; `TestEventCallbackNilInAgentMode`; `TestRemoteAgentServesNoNewOp`; goleak.
   - Footprint: **the judged CI full-run S4 median; stop before step 6 if above 47.4 MB.**
   - Reviewers: `reviewer`, `security` (required), `systems`, `footprint` (required).

6. **Control plane: domain actions, route generation, boot, `SD_FQDN`, events into the database, read rules.**
   - Do: `domains.list/add/remove/move/set_test_certs`, `services.create` with a domain, per-route validation, boot, `SD_FQDN`, `domains.record_cert_event` (drop and log before the registry is wired; dropped-event counter), the D10 read rules with `acme_started_at`; check no route-lock path holds a write transaction across `proxy_apply`; registration, OpenAPI, types, route matrix.
   - Tests: `TestOneInvalidDomainDoesNotBlockTheOthers`; `TestBootWithAFailingDomainServesTheRest`; `TestBootNeverReadsAConfigFile`; `TestPanelDomainServedWithDockerDown`; `TestAppCertificatesManagedWithDockerDown`; `TestPanelHostChangeAtRestartLeavesTheCollidingDomainOut`; `TestDomainNeedsAContainerPort`; `TestDomainUniqueAcrossServicesAndPanel`; `TestMoveDomainIsATableSwap`; `TestCreateWithDomainIsOneTransactionAndOneLoad`; `TestStagingDomainTurnOnRefusedWhileTrusted`; **`TestTestToProductionIsTwoLoadsAndEvictsTheStagingCert`**; `TestServiceDeleteRemovesItsDomainsInOneLoad`; `TestSDFQDNIsThePrimaryDomainAtTheCheckStage`; `TestCertEventWritesTheRowAndIsSystemOnly`; `TestEventsBeforeRegistryAreDroppedAndCounted`; `TestEventDuringLoadUnderRouteLockDoesNotDeadlock`; `TestOldErrorHiddenByANewerCertificate`; `TestSettingUpBecomesNoResultAfter15MinutesFromAcmeStartedAt`; `TestNotPubliclyTrustedState`; `TestNoRootsWarning`; `TestAddDomainNeedsAdmin`.
   - Footprint: CI S4 median.
   - Reviewers: `reviewer`, `systems` (required), `security`.

7. **Uploaded certificates wired; D10a.**
   - Do: `domains.set_certificate`, `domains.use_automatic` and `domains.remove` with the inside-the-action check, source switching, `cert_put_refused`; D10a: failure times, the rolling count, `domains.pause_acme`, `domains.resume_acme`, `domains.retry` on paused names.
   - Tests: `TestSetCertificateIsSensitiveAndDeniesTokens`; `TestSetCertificateAuditRowsHoldFingerprintNotKeyOrChain`; **`TestRemovingAnUploadNeedsFreshTwoFactorAndDeniesTokens`** (both actions); `TestSwitchSourceIsOneLoad`; `TestExpiredUploadStillServedAfterRestart`; `TestRefusedPutSetsItsFlag`; `TestCertKeyLostServesFallbackLeafWithItsCopy`; `TestWaitingForCertificateMakesNoACMEOrder`; `TestUseAutomaticKeepsTheUploadUntilTheLoadSucceeds`; **`TestDeployAfterPauseRecordedCausesNoLoad`**; **`TestPauseAppliedByJobAsOneLoad`**; **`TestPausedUntilPassingDoesNotChangeTheConfigHash`**; `TestRollingHourCountsAcrossTheBoundary`; `TestPausedUntilIsTheLaterOfWindowAndRetryAfter`; `TestNameWithTrustedCertNeverPaused`; `TestPausedNameStaysOutAtBoot`; `TestPauseShownOnlyWhenApplied`; **`TestPauseNotShownWhenItsLoadFailed`**; **`TestPauseJobSkipsANameThatGotACertificate`** (a certificate obtained, the name switched to an upload, or the domain removed after the job was queued: no load, no pause; the same for `domains.resume_acme` on a removed or uploaded domain); `TestRateLimitedTrustedNameShowsNeedsActionNotPaused`; `TestResumeJobUsesTheSchedulerTimer`; `TestRetryOnlyOnPausedNamesAndRateLimited`.
   - Footprint: CI S4 median.
   - Reviewers: `reviewer`, `security` (required), `systems` (required).

8. **ACME settings and flags.**
   - Do: `acme.get/set` (email); the flags (directory https-only except loopback, with the HSTS help line; CA root; internal issuer); no ZeroSSL; `DATA/caddy` in `SecretPaths`.
   - Tests: `TestDefaultIssuerIsLetsEncryptOnly`; `TestAcmeEmailChangeIsOneLoad`; `TestACMEDirectoryMustBeHTTPSExceptLoopback`; `TestCARootTrustedOnlyForTheDirectory`; `TestEmailOptionalAndValidated`; `TestCaddyStorageIsASecretPathWithPrivateModes`; `TestInternalIssuerNeverInstallsTrust`; `TestNoRedirectForUntrustedPanelCert` (internal issuer, custom CA).
   - Footprint: CI S4 median.
   - Reviewers: `reviewer`, `security` (required).

9. **Diagnostics and `internal/netpolicy`.**
   - Do: netpolicy (unmapping, the IANA tables, NAT64/6to4/Teredo, Docker and app networks, `Dialer.Control` re-check); `domains.check` with its limits; Cloudflare list; CAA; the served-certificate handshake; the copy.
   - Tests: `TestCheckTableWithAFakeResolver`; `TestCheckValidatesTheNameBeforeAnyLookup`; `TestNonceIsGeneratedPerProbe`; `TestProbeConfirmsThroughNAT`; `TestProbeRefusesAppSubnetAndDockerNetworks`; `TestProbeNeverDialsNonPublic`; **`TestNetpolicyUnmapsAndRefusesNAT64SixToFourTeredo`**; **`TestNetpolicySpecialPurposeTable`**; **`TestDialControlRechecksAfterUnmapping`**; `TestProbeAddressCountCapped`; `TestPrivateProbeResultIsNotAnOracle`; `TestProbeNoRedirectsNoProxyOneDeadline`; `TestCheckIsAdminAndRateLimitedPerCredentialAndInstall`; `TestCloudflareRangeDetected`; `TestOriginCertNotProxiedIsFlagged`; `TestServedMismatchIsFlagged`; `TestACMEProblemMapping`; `TestCAAndDNSTextCleanedAndCut`; `TestDomainsListNeverResolvesOrProbes`; `FuzzNetpolicyClassify`.
   - Footprint: CI S4 median.
   - Reviewers: `reviewer`, `security` (required), `systems`.

10. **Panel domain.**
    - Do: D14 and D15: `panel.*`, allowlists from the committed config, trusted-for-redirects, the redirect, **the sign-in refusal on the matched routes and actions**, the peer-and-Host loopback rule, `--panel-keep-ip`, the re-secure checklist (Host recorded on `auth.totp_reenroll_confirm`), `auth.totp_reenrol_dismiss`.
    - Tests: `TestSetPanelDomainIsSensitiveSessionOnly`; `TestAllowlistsFollowTheCommittedConfig`; `TestIPRedirectsOnlyWhileTrustedForRedirects`; `TestEveryNonLoopbackLiteralAndPanelHostRedirects`; `TestLoopbackAndAPINeverRedirect`; **`TestIPSignInRefusedOnEveryAffectedHost`** (non-loopback literals and `--panel-host` names; each listed route and action); **`TestIPSignInRefusedEvenWithABearerHeader`**; **`TestIPSignInRefusalMatchesNormalisedRoutes`** (`//`, trailing slash, `%2F`); **`TestRemoteClientWithLocalhostHostIsNotExempt`**; `TestLoopbackPeerAndHostIsExempt`; `TestLogoutAndSessionRevokeStayAllowed`; `TestTokenActionRoutesNotRefused`; `TestIPSignInReopensWhenTheDomainStopsBeingTrusted`; `TestKeepIPSwitchAndFlag`; `TestKeepIPFlagAuditedAtStartWhenItChanges`; **`TestReSecureChecklistRaisedOnTrustedEvenWithKeepIP`**; **`TestReSecureChecklistClearsOnlyAfterReenrolOnThePanelDomain`**; `TestPanelDomainCannotBeAnAppDomainOrAPanelHost`.
    - Footprint: CI S4 median.
    - Reviewers: `reviewer`, `security` (required), `systems`, `footprint`.

11. **Integration suite with Pebble.**
    - Tests (Pebble with `PEBBLE_VA_NOSLEEP=1`, `PEBBLE_WFE_NONCEREJECT=0`):
      - `TestPebbleIssuesOverHTTP01`; `TestPebbleIssuesOverTLSALPN01` (unless V4's fallback);
      - `TestIssuanceFailureLeavesAppsAndPanelServing`;
      - `TestDeployDuringIssuanceCausesNoLoad`; `TestDeployWhilePauseRecordedCausesNoLoad`;
      - `TestAddDomainUnderLoadIsOneLoad`;
      - `TestFailingNameAuthorizationsStayUnderTheLimitAcrossReloadsAndBoot` (counts Pebble authorizations, two boot loads included);
      - `TestCertificateSurvivesRestartWithoutReissue`; `TestRemovedAndReaddedDomainReusesTheStoredCert`;
      - `TestTestToProductionServesTheProductionCert` (two loads; two Pebble instances);
      - `TestBootWithAFailingDomainServesTheRest`; `TestPanelDomainServedWithDockerDown`; `TestBaseConfigFailureFallsBackToPanelOnly` (real Caddy);
      - `TestIssuanceOverIPv6Only`;
      - `TestIPPanelAnswersAgainWhenTheDomainCertExpires`;
      - `TestKeepIPFlagKeepsTheIPPanel`; `TestHSTSHeaderOnTheRealPanelDomain`;
      - `TestCertFailureShowsInNeedsAttention`;
      - `TestUploadedCertServedAndReplacedUnderLoad`;
      - `TestKill9DuringIssuanceThenRestart`; `TestKill9WhilePausedStaysPaused`;
      - `TestDockerRestartKeepsDomainsServing`;
      - `TestConcurrentCertStatusDuringLoadsIsRaceFree` (`-race`).
    - Footprint: issuance peaks (1 and 10 names); goroutine dumps with managed and failing names.
    - Reviewers: `reviewer`, `systems` (required), `security`, `footprint`.

12. **UI: Service › Domains, Domain details, upload, New service domain.**
    - Do: mockups and a screenshot review first; UI items 1–4.
    - Screen states: empty; setting up; secure; test certificate; not publicly trusted; paused (with Try again now); each ▲ code; waiting for upload; upload errors; upload success; expiring at 30/14/3 and expired; Origin not proxied; key lost; remove and switch dialogs with step-up.
    - Tests (all 8 projects): zero axe violations; add a domain and see it become Secure (Pebble); the DNS result announced once without moving focus; upload by paste and by file; no key text in the DOM, history state or storage after success, after a failed submit and after navigating away; step-up required to upload and to remove an upload; no requests while idle once nothing is setting up; Overview with a "Setting up" domain sends no requests; keyboard-only; 44 px; no CSP violations.
    - Reviewers: `reviewer`, `accessibility` (required), `security` (required).

13. **UI: Settings › HTTPS, Settings › Panel address, Security checklist, Overview, Services list, refused IP sign-in page.**
    - Do: mockups and a screenshot review first; UI items 5–8.
    - Screen states: no email / email; addresses; no roots; panel domain unset, setting up, trusted, failed, keep-IP by switch and by flag; Cloudflare warning; checklist on the domain and on the IP; Overview with each attention kind, including a failed proxy config; the refused sign-in page.
    - Tests (all 8 projects): zero axe violations; set the panel domain with step-up and land on it (Pebble root trusted only in the test browser); the IP redirects once trusted and not for `localhost`; the IP sign-in page shows the link; keep-IP switch; the checklist clears after re-enrolling on the domain; dialogs (target, consequence, Cancel focus, Escape).
    - Reviewers: `reviewer`, `accessibility` (required), `security` (required).

14. **Record and close.**
    - Do: `docs/security.md` (row 93 built; rule 12 per D1; G15 closed; G5's M4 part; new inputs and tests; the accepted risks above; unattended list with `domains.record_cert_event`, `domains.pause_acme`, `domains.resume_acme`; close-out); ADR 0004 addendum B status; `docs/architecture.md` (the on-demand wording at L63, the control-socket section's "manages no certificates", the proxy shape, the reload table and invariant, Background work, SPA timers, storage and backup); the `disable_storage_clean` comment in `proxy.go`; plan 0002; the roadmap; research 05; the screen-reader checklist; the `SD_FQDN` release note.
    - Tests: links resolve; CI green; full S4 green; sentinel suite green; the manual real-domain check done.
    - Reviewers: `reviewer`, `security` (required), `systems`, `footprint`, `accessibility`.

## Test plan

- **Unit:** every test named in the steps.
- **Integration (CI, Pebble):** step 11, plus the M3a and M3b suites unchanged with domains configured.
- **Sentinel suite (rule 7):** an uploaded private key, an ACME email and the probe HMAC key. The key and the HMAC key never appear in the database bytes (only the ciphertext), responses, audit rows, job rows, server or Caddy logs (DEBUG), the Caddy JSON config, browser storage or OpenAPI examples. The email appears only in `acme.get` for `admin` and in the database.
- **Route matrix:** every new action; Sensitive, SessionOnly and inside-the-action checks deny tokens and MCP; `domains.check` denies `read` and `write` tokens; ConsoleOnly and JobOnly actions are 404 for every credential; the IP sign-in refusal on affected hosts with every credential kind; the app-origin case.
- **Fuzz:** `FuzzDomainName`, `FuzzHostNormalise`, `FuzzCertUpload` (both processes), `FuzzEmail`, `FuzzProxyApplyDomains`, `FuzzCertPut`, `FuzzNetpolicyClassify`; seeds in CI; 5 minutes each locally.
- **Playwright + axe** in all 8 projects; a **manual screen-reader pass for steps 12–13** by the maintainer.
- **Bench:** the footprint section.
- **Manual real-domain check (required for exit, on the maintainer's Hetzner test host or a 1 GB VPS):**
  - a real name with test certificates, then production (two loads); ● Secure;
  - an AAAA record pointing elsewhere: `dns_aaaa_elsewhere`;
  - a name behind Cloudflare's proxy with automatic HTTPS and Full (strict), with "Always Use HTTPS" on and off; a name with an uploaded Origin certificate; proxy off: `byo_origin_not_proxied`; record which Cloudflare settings changed the outcome;
  - the panel domain: IP redirect, refused IP sign-in, SSH-tunnel sign-in still working, HSTS, the checklist; `--panel-keep-ip` and restart;
  - firewall 80 and 443 at the provider: `acme_connection`, then ⏸ Paused, then Try again now after opening them;
  - idle VmRSS with 0 and 3 domains in research 05.

## Reviews required

- **`reviewer`:** the plan and every step.
- **`security`** (required): the plan; steps 1–10, 12, 13 and 14.
- **`systems`** (required): the plan (D3 invariant and applier, D4 boot, D6, D7, D10a, D12); steps 1, 4, 6, 7, 11 (required), 2, 5, 9, 10 and 14.
- **`footprint`** (APPROVED in round 2; required on 1, 4, 5 and 14): steps 1, 4, 5, 10, 11 and 14.
- **`accessibility`** (required on UI steps): steps 12, 13 and 14.

## Risks

| # | Risk | Likelihood | Mitigation |
|---|---|---|---|
| R1 | A step 1 finding has no fallback (V2, V5, V6, V7) | low | step 1 first; stop and revise |
| R2 | Let's Encrypt limits for names without a trusted certificate after failures and reloads | medium | D10a pauses applied by jobs; files kept after removal; "Try again" only on paused names |
| R2b | Repeated admin changes during a renewal failure use up a trusted name's hourly validations | low | no outage while valid; renewal starts with a third of the lifetime left; accepted risk |
| R3 | A user locks themselves out with the panel redirect or the IP sign-in refusal | low | only while trusted for redirects; SSH tunnel exempt (peer and Host); keep-IP switch and flag; reopens by itself |
| R4 | Cloudflare settings break HTTP-01 | medium | `:443` answers challenges; diagnostics; Origin certificates; manual check |
| R5 | An uploaded certificate expires unnoticed | medium | 30/14/3-day warnings; M8 notifications |
| R6 | A wrong AAAA record fails issuance | medium | named diagnostic |
| R7 | Idle RAM | low | per-state ticker counts; no-domain golden; S12 |
| R8 | The probe says "unknown" often | medium | honest copy |
| R9 | Caddy upgrades change the APIs we use | medium | tests pinned on every Caddy bump; `AllMatchingCertificates` instead of internals |
| R10 | Same-site sibling apps | low | CSRF, Origin, `__Host-` |
| R11 | Many failing names hold certmagic goroutines | low | **200-domain cap** (D16); D10a; measured |
| R12 | A failed proxy config leaves new domains waiting | low | deploys keep working (table swaps); D3's one-level fallback keeps panel and public ports loading; shown in "Needs attention" |

## Traceability

### Roadmap items → steps

| Item | Steps |
|---|---|
| Domains with automatic HTTPS and diagnostics; TLS never takes a running app down | 1, 2, 4, 5, 6, 7, 8, 9, 11, 12 |
| Bring-your-own certificate per domain | 3, 5, 7, 9, 12 |
| IPv6 (ingress and diagnostics) | 4, 9, 11 |
| Accessible UI | 12, 13 |
| `SD_FQDN` | 6 |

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
| Panel domain: certificate, redirect while valid (trusted), HSTS (G15), re-enrol (G5); passkey note | D14, D15; step 10 |
| Console break-glass, audited | D14; step 10 |
| Certmagic failures and expiry in "needs attention" from M4a | D10; steps 6, 13 |
| HSTS without `includeSubDomains`/`preload` | D15; step 4 |
| Panel domain optional; accepted phishing risk | D14 |
| IDNA validation; only the panel domain reaches the control plane; fresh 2FA to change it | D16, D2, D14 |
| Footprint S2 ≤ 61, S4 ≤ 46.9; certmagic timers measured; full S4 | Footprint budget; steps 1, 4, 5, 14 |
| Tests | steps 4, 6, 10, 11, 12, 13 |

### Notes this plan hands to later plans

- **0007 (M5):** `internal/netpolicy` exists (unmapping, IANA special-purpose tables, NAT64/6to4/Teredo, Docker and app networks, the dial-time re-check); M5 adds https-only, redirects, the per-target allowlist and the BuildKit pre-check.
- **Phase 2 (Cloudflare awareness, real client IPs):** never set `trusted_proxies` on a server; trust Cloudflare's client-IP header per route (app domains marked as behind Cloudflare), so the panel's loopback-peer exemption and per-IP sign-in back-off keep seeing the real peer (security C1).
- **0009 (M7a):** `doctor --bundle` excludes `DATA/caddy`; `doctor` reports ports 80/443, the panel domain, keep-IP, drift from 0600/0700 under `DATA/caddy`, **missing system CA roots**, and the dropped-certificate-event count; install docs explain DNS, firewalls and Cloudflare; the early-use guide keeps recommending the SSH tunnel; the cut-down loaded bench uses S12's Pebble variant or the internal issuer, saying which.
- **0010 (M7b):** `DATA/caddy` inside the encrypted part of the state archive; uploaded keys restore only with the matching master key; housekeeping may remove stored certificates of names removed more than 90 days ago; the D10a jobs are scheduler jobs, covered by the quiesce check.
- **0011 (M8):** notifications for `cert_failed`, pauses, renewal failures near expiry, failed proxy configs and uploads at 30/14/3 days.
- **0012 (M9):** MCP exposes `domains.list`, `panel.status`, `acme.get` only.
- **0013 (M4b):** the RP ID is the panel domain; passkey sign-in on the panel domain only, consistent with the IP sign-in refusal.

## Questions for the maintainer

All answered (see below). Revision 2 adds no new question: every round-2 fix is a design correction inside decisions already taken.

1. **QM4a-1 — HSTS lifetime.** Recommended: one year, no `includeSubDomains`, no `preload`.
2. **QM4a-2 — `http://<app domain>` before its first certificate.** Recommended: a ServerDock "not ready" page.
3. **QM4a-3 — Which IP requests redirect.** Recommended: browser page loads on IP literals and `--panel-host` names; never loopback Hosts or `/api/`. (Revision 1: every non-loopback literal.)
4. **QM4a-4 — Panel behind Cloudflare's proxy.** Recommended: warn, don't refuse.
5. **QM4a-5 — Refuse sign-in on the IP once the panel domain works.** Recommended: yes. (Revision 2 makes the routes, host set and loopback test exact; the behaviour the maintainer approved is unchanged.)

## Sources

External facts (fetched or searched 2026-12-01):
- Let's Encrypt, rate limits: https://letsencrypt.org/docs/rate-limits/
- Let's Encrypt, IPv6 support: https://letsencrypt.org/docs/ipv6-support/
- Let's Encrypt, expiration emails ended: https://letsencrypt.org/2025/06/26/expiration-notification-service-has-ended.html
- Let's Encrypt, 90 → 64 → 45 days: https://letsencrypt.org/2025/12/02/from-90-to-45.html ; profiles: https://letsencrypt.org/docs/profiles
- Caddy, Automatic HTTPS: https://caddyserver.com/docs/automatic-https
- Pebble: https://github.com/letsencrypt/pebble
- Cloudflare, Origin CA: https://developers.cloudflare.com/ssl/origin-configuration/origin-ca/
- Cloudflare IP ranges: https://www.cloudflare.com/ips/
- Cloudflare and HTTP-01 (anecdotal): https://community.letsencrypt.org/t/fyi-for-github-pages-or-vercel-netlify-with-cloudflare/231054 , https://community.cloudflare.com/t/let-lets-encrypt-bot-bypass-always-use-https/200274
- IANA IPv4 Special-Purpose Address Registry: https://www.iana.org/assignments/iana-ipv4-special-registry/ ; IPv6: https://www.iana.org/assignments/iana-ipv6-special-registry/
- RFC 8555: https://www.rfc-editor.org/rfc/rfc8555 ; RFC 8737: https://www.rfc-editor.org/rfc/rfc8737 ; RFC 6797 §8.1: https://www.rfc-editor.org/rfc/rfc6797#section-8.1

Pinned sources (module cache, read by `systems`; `tls.go` L605, L810, L925, L931 also checked by the planner): Caddy v2.11.9 `modules/caddytls/automation.go` (L238, L294-340), `modules/caddytls/tls.go` (L528-575, L605-652, L925-947), `modules/caddyhttp/server.go` (L709); certmagic v0.25.6 `handshake.go` (L352-366, L395+), `config.go` (L486-493, ~L795), `async.go` (`doWithRetry`), `certificates.go` (L505-517). Everything else is "verify at step 1".

## Maintainer answers (2026-12-01)

The maintainer accepted every recommended answer:
- **QM4a-1:** HSTS on the panel domain is one year, without `includeSubDomains` or `preload`.
- **QM4a-2:** before its first certificate, `http://<app domain>` shows the "being set up" page, never the app over plain HTTP.
- **QM4a-3:** only browser page loads on the public IP redirect to the panel domain; loopback and `/api/` never redirect.
- **QM4a-4:** a panel domain behind Cloudflare's proxy is warned against, not refused.
- **QM4a-5:** yes. Once the panel domain has a trusted certificate and keep-IP is off, password sign-in, setup and recovery codes are refused on non-loopback IP addresses with a pointer to the domain; SSH tunnels, API tokens and existing sessions keep working, and IP sign-in reopens by itself if the domain stops being trusted.

Bring-your-own certificates per domain (D11, D12) are in scope by the maintainer's decision of the same day.
