# Plan 0018 — ShieldDock, revision 2: one weakening check, alerts that say whether they need you, and opt-in heavier protection

**Status:** APPROVED, Revision 1a (2026-12-11). The maintainer accepted every recommended answer to QR2-1 to QR2-10 on 2026-12-11. `reviewer` and `security` approved after Revision 1 and the small fixes in Revision 1a. The maintainer approved writing this plan, with every idea in it, on 2026-12-11.

**Author:** planner (AI) · **Date:** 2026-12-11

**Extends:** [plan 0015](0015-abuse-and-host-protection.md) (APPROVED, Revision 1a; Phase 1 built). Every D-number below (D2, D3, D5 …) is a decision from plan 0015, and every P-step (P2-1 …) is one of its steps. This plan changes none of 0015's decisions. It adds to them, and where one of its items changes how a 0015 step is built, the step is named.

**Decisions:** [ADR 0019](../decisions/0019-abuse-and-host-protection.md) (accepted) and a new [ADR 0022](../decisions/0022-shielddock-classification-and-opt-in-budgets.md) (Proposed, drafted with this plan). ADR 0022 also holds the written exception to ADR 0019 for the opt-in Tor list refresh.

## Revision 1 (review round 1)

2026-12-11. Findings from `security` (SEC-1 to SEC-10) and `reviewer` (REV-1 to REV-10). Each row says where the change landed.

| ID | Finding | Change | Where |
|---|---|---|---|
| SEC-1 | The classification must run inside the write's lock and transaction, against the stored state; it needs explicit allowlist states | `Classify` runs under `a.mu` and inside the same `WriteTx` as the write, against `a.state`. Phase 2 guard writes use a compare-and-swap on a `version` column. `Settings.Allowlist` models four states: off, active, trial (active plus pending and deadline), unreadable. Leaving unreadable weakens. Concurrent-writes test added | E1, E4, N-1, R-4, S33 |
| SEC-2 | Alert channels and the digest switch are outside the classifier | `Settings.Delivery` (channels and the digest switch) is classified. Removing, disabling or retargeting a channel, or turning the digest off, weakens. A loud alert goes to every enabled channel, including the one being changed, **before** the change applies. `notify.set`, `notify.delete` and `housekeeping.set_task` become `Sensitive` | E18, N-3, S34 |
| SEC-3 | `access.disable` and `hooks_strict` off must be loud | Maintainer decision: always loud, even from a fresh-2FA session (this also settles REV item 11 of the reviewer's notes) | E5, Phase 1 tables |
| SEC-4 | Tor list hardening | Minimum entry count; refuse a shrink of more than 50 %; refuse addresses that are not global unicast; B does nothing on blind routes; the file is re-parsed at boot with the same strict parser; `netpolicy` checks the address actually dialled after DNS resolution; no environment proxy | E17, B, O-B2, ADR 0022, S35 |
| SEC-5 | Feature A slow-scan framing and privacy | A 404 counts only when the request is not cross-site and not a subresource (`Sec-Fetch-Site`, `Sec-Fetch-Dest`); A never counts on blind routes; alert texts carry no flagged address; addresses live in memory only, with the 24-hour flagged set | A, O-A, S36 |
| SEC-6 | Maintenance bypass | Loopback, private and edge-range addresses are never added automatically; the admin sees the address before it is added; the docs and UI say the page is not an access control | E14, R-5, S37 |
| SEC-7 | Country rules | State word "Cloudflare visitors only"; the UI recommends Authenticated Origin Pulls or a secret header per zone; in allow mode, an unknown country is refused unless the admin explicitly lets it through | D, O-D, S38 |
| SEC-8 | Hourly cap starvation | 5 of the 30 hourly slots are reserved for loud alerts | E5, N-2, S39 |
| SEC-9 | Kept-open path tricks | Kept-open paths do not apply when the raw path contains `%2f`, `%5c` (any case), `;` or `\` | E14, R-5, S26 |
| SEC-10 | Threat entries | S33 to S39 added (items 1, 2, 4 to 8); S26 updated (item 9) | Security notes |
| REV-1 | The zero value must be loud | The internal flag is inverted: `Quiet bool` on `notify.Message`, `alerts.Alert` and `Episode`. A missing value in the episodes JSON means loud. `TestPlainAlertIsLoud`. The outward words stay "needs action" (`needs_action` is derived as not quiet and not handled) | E5, N-2 |
| REV-2 | A quiet open episode must not swallow a later loud one | An event that is louder than its open episode escalates it: the episode turns loud and one loud notification goes out under its own key. `TestQuietEpisodeEscalatesOnLoudEvent` | E5, N-1 |
| REV-3 | Order and migration | Order: `fix-realhost-backend` → N-A → `fix-realhost-panel` and plan 0017 step 4 → N-B. N-A's migration is **0013**, after that branch's `0012_alert_delivery.sql`, and builds on its rewritten `Engine.raise` (`outcome()`, `send_state`). Handled alerts get `send_state = 'digest'`. `raise` clears `digested_at` on a repeat | Binding inputs, N-2, Batching |
| REV-4 | The digest path was unspecified | The digest is one call that waits for the send result through `takeSlot`; rows are marked only after at least one channel accepted it; no channels and a full cap are defined; a restart between send and mark can only duplicate, never skip; `SweepExpired` shares the `c.reverted` compare-and-swap with `allowedSlow` | E6, N-2 |
| REV-5 | Plan 0017 deletes the Overview ShieldDock card | N-4 no longer touches the card; the state lines are on the ShieldDock page. Loud open ShieldDock alerts feed the Overview's Needs attention (recommended; QR2-9) | E7, N-4 |
| REV-6 | JS budget | N-4 always gets its own measured `JS_TRACKS` entry, a `footprint` review and maintainer approval (QR2-8 is now required). The entry is capped so the total stays under the hard 250 KB after plan 0017's measured result | N-4, K1, QR2-8 |
| REV-7 | Remote budget and binary ceiling | A remote node with the **core** guard on stays at 50 MB; 56 MB applies to the **full** configuration only. The 22.5 MB binary ceiling is an explicit question (QR2-10), not a consequence | Footprint, ADR 0022, QR2-10 |
| REV-8 | Classify specification | A field→rule table walked at run time (a field without a rule is unknown, so weakens); one mutation test per field; prefixes normalised (IPv4-mapped to IPv4, `Masked()`); entry equality defined; a guard key added or removed defined; `access.set` compares against the active list | E1, E2, E4, N-1, R-4 |
| REV-9 | `access.check` with IPv6 keys | An IPv6 key (a /64) is "blocked" when the /64 is not fully contained in one list prefix; keys that are not IP addresses are skipped | N-4 |
| REV-10 | Steps | The console status becomes a ShieldDock section of the existing `serverdock status` (`statuscmd.go`), not a new verb. R-A is merged into the first R batch | N-3, Batching |

### Revision 1a (fixes after approval, applied in place)

| ID | Fix | Where |
|---|---|---|
| 1a-1 | `fix-realhost-backend`'s `0012_alert_delivery.sql` now allows `send_state = 'digest'` (its commit `05903c4`: the CHECK list, the comment "digest: held for the daily digest", and the `SendState` doc in `alerts.go`). Migration 0013 only adds `quiet` and `digested_at`; the "if 0012 differs" escape hatch is removed; `TestHandledRowWritesSendStateDigest` runs against the real migrated schema | Phase 1 data model, N-2 |
| 1a-2 | Settings › Notifications shows `digest` as "Held for the daily digest" | N-2, N-4 |
| 1a-3 | Making `notify.set`, `notify.delete` and `housekeeping.set_task` `Sensitive` also refuses API tokens, MCP and webhooks: a breaking change, with an upgrade and CHANGELOG note | E3, E18, N-3 |
| 1a-4 | A refused Tor refresh alert names its cause; the admin can accept the refused list explicitly, with step-up, an audit row and a loud alert | E17, B, O-B2 |
| 1a-5 | Status: APPROVED, pending the maintainer's answers to QR2 | header |

**Roadmap:**
- Phase 1 ShieldDock line (built): the "Phase 1 now" items below improve it, with no new background work.
- Phase 2 "ShieldDock app protection: rate limit, IP rules, timed bans, probe packs, JS challenge, CDN-aware" (plan 0015 P2-1 to P2-7): the shortlist items join it.
- Phase 2 "maintenance mode" (the "Wildcard domains, redirects, basic auth, maintenance mode, Cloudflare awareness" line): item 3 is the per-service maintenance page.
- Phase 5 "Proxy security (geo rules …)": feature D gives country rules **only from Cloudflare's header**. The bundled-database geo rules stay in Phase 5, and this plan still rejects bundling one.

**Binding inputs:**
- `CLAUDE.md`: footprint budgets; a written reason for any raise; never log, return or send secrets; honest state.
- `docs/architecture.md`: Footprint budget (single node: tripwire 80 MB, ceiling 200 MB; remote node: tripwire 50 MB, ceiling 100 MB; release binary ceiling 22 MB gzip, measured at 21.79 MB) and Background work (every timer has a row; lazy work is listed).
- Plan 0015: D2 (client IP, peer classes, blind), D3 (evaluation order and the cleaned path), D5 (bans), D6 (packs, strikes), D7 (rate limit), D8 (tables, not reloads), D9 (allowlist), D11 (episodes), D17 (the challenge and its 10-second ring); the guard footprint gates (≤ 0.5 MB on and idle, ≤ 3 MB attack delta, ≤ 5 µs and ≤ 1 alloc/op on the on path, 0 allocs/op off, ≤ +0.3 MB of binary).
- Code at `main` (`9819485`):
  - `internal/shield/` (`access.go`: `Propose`, `Confirm`, `Disable`, `Reset` and `SetHooksStrict` take `a.mu`; `allowedSlow` and the `c.reverted` compare-and-swap; `actions.go`; `episodes.go`);
  - `internal/alerts/alerts.go` (`Engine`, `ShieldEpisode`, `takeSlot`, the hourly cap);
  - `internal/notify/notify.go` (Telegram `sendMessage`, the webhook body, e-mail, the `netpolicy` dialer, `Proxy: nil`) and `internal/notify/actions.go` (`notify.set`, `notify.delete`: admin scope, not `Sensitive`);
  - `internal/housekeeping/` (the daily job, its `Task` list, `housekeeping.set_task`: admin scope, not `Sensitive`);
  - `internal/limits/` (`Keyed`, `PeerAddr`);
  - `cmd/serverdock/shieldwiring.go` (`access reset`, the reset file, `shieldNotifier`) and `cmd/serverdock/statuscmd.go` (`serverdock status`, read-only);
  - `internal/agent/proxy/` (`app.go` and `hosttable.go`, the port and host tables; `proxy.go`, `Static`, `Maintenance()`, `NotRunning()`);
  - `internal/store/readonly.go` (`OpenReadOnly`, which works while a server runs);
  - `internal/actions/policy.go` (the `mfa_required` refusal).
- **Branch `fix-realhost-backend`** (in progress in parallel): it adds migration `0012_alert_delivery.sql` and rewrites `Engine.raise` around `outcome()` and a `send_state` column. N-A is built on top of it, after it merges.
- **Branch `fix-realhost-panel` and plan 0017 step 4:** plan 0017 removes the Overview's ShieldDock card and keeps Needs attention. N-B is built after both.
- **JS budget:** `web/scripts/size-limits.mjs` has a hard limit of 250 KB, and about 247.5 KB is in use (plan 0017's count). Plan 0017 needs room too. N-4 gets its own measured entry (REV-6).
- **UI rule (maintainer):** mockups come first, then a visual review with screenshots. Wireframes are only labelled previews.
- **Review rule (maintainer):** steps are batched two or three at a time, with one combined review per batch.

## Why a new plan, not "Revision 2" inside 0015

A new plan, for three reasons:

1. **0015 is approved, and its Phase 1 is built and recorded.** A Revision 2 inside it would put an approved plan back into review, mixing approved text with draft text in one file. A new plan can be reviewed, approved or cut on its own, and 0015 stays the record of what was decided and built.
2. **Size.** 0015 is already about 490 lines. This plan adds a Phase 1 batch, about a dozen Phase 2 steps, five opt-in features, a footprint raise and an ADR exception. Inside 0015, a reader would have to tell three layers of revision apart.
3. **The new decisions are cross-cutting.** One classification, alert urgency, and per-feature "on" budgets get their own ADR (0022), and a plan of their own matches that.

What it costs: a reader of 0015 must also know about 0018. When this plan is approved, a one-line pointer goes at the top of 0015 and in `docs/shielddock.md` (step X-R2, not done now).

## Goal

1. **One weakening check.** A single function compares the stored state of ShieldDock's settings with the proposed one and answers `weakens`, inside the write itself. Both the step-up gate and the alerts use it, so they can never disagree.
2. **Alerts say whether they need you.** Loud is the default. Only alerts known not to need action are quiet, and handled ones are collected into one daily digest.
3. **Silencing the alarm is itself an alarm.** Removing, disabling or retargeting an alert channel, or turning the digest off, is classified, needs a fresh code, and is announced loudly on every channel before it applies.
4. **Phase 1 now:** the parts of this plan that work on what Phase 1 already has, with no new background work and near-zero footprint.
5. **Phase 2 shortlist:** explained bans, verified search engines that are never banned, path-scoped rate limits, a per-service maintenance page, a console way out (`shield unban`, `shield off`), and honest per-service state.
6. **Opt-in heavier features A to E:** off by default. Each one's cost applies only while it is on, against an "on" budget of its own.
7. **Footprint:** with ShieldDock off, nothing changes (tripwire 80 MB, S2 within noise). The raises are written down, measured on the bench before any budget line in `docs/architecture.md` changes, and each has a stated fallback if it fails.

## Out of scope

- Everything plan 0015 puts out of scope (eBPF and TPM protection, changing the SSH port, managing ufw or firewalld, CAPTCHAs, bot fingerprinting, remote agents' hosts).
- Phase 3 (host firewall, SSH hardening, add-ons): this plan changes none of it. The classifier and urgency flags will be used there later, through 0015's own steps.
- The rejected items listed next.
- Delivery channels beyond the existing webhook, Telegram and e-mail.
- **Remote nodes:** the Tor list (B) and the top-talkers view (C) work on the control node only at first. Remote nodes enforce A, B (hosting list only), D and E only if the full-configuration remote budget allows it (see FP-R2). Their views come with plan 0015's remote stats, whenever those are planned.
- Changing the panel allowlist's rules (the requester on the list, the 5-minute trial, loopback). Phase 1 now only adds the classification, warnings and wording on top.
- The Overview page: plan 0017 owns it. This plan only feeds loud ShieldDock alerts into Needs attention through `shield.status`.
- Any doc edit other than this plan and ADR 0022. Those edits are step X-R2, after approval.

## Still rejected

| Idea | Why not, in one line |
|---|---|
| A full request log or replay | Unbounded disk and memory, and a store of visitors' personal data. Counters, explained bans and the in-memory top talkers answer the same questions. |
| A bundled GeoIP database | Tens of MB of binary, licence terms, and a file that goes stale. Cloudflare's country header (D) is free where it can be trusted. |
| Automatically banning a shared user agent | User agents are forged and shared, so this would ban real visitors and integrations. The UA pack (E) only blocks the request, on sensitive paths. |
| Automatic Cloudflare trust | Trusting Cloudflare headers without the admin naming the edge lets anyone with a Cloudflare zone forge client addresses (D2, S19). |
| User-ordered rules | A fixed evaluation order (D3) is tested once and cannot be put in an order that locks people out. |
| An AI rule form | Protection rules are security settings that must be reviewed by a person, and the AI would need visitors' addresses, which it has no need to see. |
| Web push | It needs a service worker, VAPID keys and a push service, for little that Telegram's loud and silent messages do not already give. |

## Decisions

| # | Decision |
|---|---|
| E1 | **One classifier, run inside the write.**<br>• `shield.Classify(stored, proposed Settings) Verdict` returns `Weakens bool` and `Reasons []string` (fixed codes such as `allowlist.widened`, `allowlist.off`, `allowlist.leave_unreadable`, `hooks.signature_only`, `delivery.channel_removed`, `delivery.channel_retargeted`, `delivery.digest_off`, `guard.rule_removed`, `guard.rate_raised`, `never_block.added`, `unknown`).<br>• **`stored` is always read inside the same lock and transaction as the write:** the allowlist and `hooks_strict` under `a.mu` (as `Propose`, `Confirm`, `Disable`, `Reset` and `SetHooksStrict` already hold it), against `a.state`, with the `WriteTx` inside the lock. Channel and task writes read their stored rows inside their own `WriteTx`. Phase 2 guard writes carry the `version` they were based on and write with `UPDATE … WHERE version = ?`; a mismatch answers "changed meanwhile, reload" and nothing is written.<br>• The step-up gate, the audit row (`weakens`, `reasons`) and the alert all use the verdict computed there. No other code decides whether a change weakens.<br>• **How it works:** `Classify` walks a field→rule table over `Settings` at run time. A field with no rule gives `unknown`, so it weakens (E2). |
| E2 | **Unknown counts as weakening.** These all return `Weakens: true` with the reason `unknown`: a field with no rule (at run time, as well as failing `TestEveryFieldHasARule`), a value the classifier cannot compare (a new rule kind, a malformed stored value), and a containment it cannot prove. One mutation test per field moves it once in its weakening direction and once in its tightening direction, and checks both verdicts. |
| E3 | **Tightening an app rule never prompts.** For guard settings (Phase 2), a session change that only tightens needs no fresh two-factor code. A weakening one does: the action returns the existing `mfa_required` refusal, which the SPA already handles. **Every change to the panel allowlist keeps step-up, whatever the verdict,** because tightening it can lock the admin out (the actions stay `Sensitive`). Alert-channel writes and `housekeeping.set_task` become `Sensitive` (E18), **which also refuses API tokens, MCP clients and webhooks for them: a breaking change, announced in the upgrade notes and the CHANGELOG (N-3).** Who may call each action does not change otherwise: plan 0015's rules for tokens and MCP stand. |
| E4 | **Allowlist states and containment.**<br>• `Settings.Allowlist` is one of four states: **off**; **active** (a list); **trial** (an active list plus a pending list and its deadline); **unreadable** (only loopback passes, the tightest state).<br>• **Normalising:** every prefix is unmapped (an IPv4-mapped prefix becomes IPv4 with 96 fewer bits) and `Masked()`. Two entries are equal when their normalised prefixes are equal; labels and times are ignored, and so is order (a list is a set). A change of labels only is "same": no alert, but step-up still applies.<br>• **Containment** is conservative. A list weakens if it admits any address the other did not. A prefix counts as covered only when **one** prefix of the other list contains it. A prefix covered only by the union of several is unprovable, so it weakens (E2).<br>• **What is compared:** `access.set` compares the trial list against the **active** list (what comes back at revert), whatever trial is pending. `access.confirm` compares the pending list against the active list. `access.disable` and `access reset` compare off against the effective state. **Leaving unreadable** (a reset or a new list while the stored state is unreadable) **weakens**. Off to any list tightens; any list to off weakens. |
| E5 | **Alert urgency, loud by default.**<br>• Internally each alert carries `Quiet bool` and `Handled bool`, so **the zero value is loud** (`alerts.Alert{}`, `notify.Message{}`, and an episode stored without the field).<br>• **Loud** (neither): sent at once, with sound. **Quiet:** sent at once, silently (Telegram `disable_notification`). **Handled:** not sent on its own; it goes into the daily digest.<br>• Outward, in the API, the panel and the webhook body, the word is `needs_action` = not quiet and not handled.<br>• **Always loud,** whoever does it and however fresh their 2FA: `access.disable`, `hooks_strict` turned off, `access reset`, any weakening from the console or an unknown path, and every E18 delivery change (maintainer decision, SEC-3).<br>• **Quiet** only for a weakening that is not on that list, made in a fresh-2FA session (for example a wider trial list, or a guard rule removed in Phase 2).<br>• **Escalation:** an event louder than its open episode turns the episode loud and sends one loud notification under its own key (`…:escalated`), so a quiet episode can never swallow a later loud event.<br>• **Cap reservation:** of the 30 notifications an hour, quiet, handled and digest messages may use at most 25; the last 5 are kept for loud alerts. |
| E6 | **One daily digest,** sent by a new task (`shield_digest`) of the existing daily housekeeping job. It holds the handled alerts and the ShieldDock episodes that closed since the last digest, as counts and fixed words, with no client addresses. The exact path is specified in N-2. Nothing to report means no message. The digest itself is quiet, takes one non-reserved slot of the hourly cap, and can be switched off with `housekeeping.set_task`, which is classified as weakening (E18). |
| E7 | **Honest state words.** ShieldDock never shows a protection as working when it is not.<br>• **Phase 1,** on the ShieldDock page: "Off: every address can reach the sign-in page"; "On trial until 14:05: reverts unless kept"; "Unreadable: only an SSH tunnel reaches the panel"; "Alerts show here only: no notification channel is set up"; "App protection: not available yet; ShieldDock does not filter app traffic".<br>• **Phase 2,** per service: Off · **Watching only, nothing blocks yet** · Enforcing · Enforcing for direct visitors only (blind) · **Not enforced** (a ban that is recorded but traffic still gets through, with the reason) · for country rules, **Cloudflare visitors only**.<br>• **Overview:** loud open ShieldDock alerts appear in Needs attention, through `shield.status` (recommended; QR2-9). |
| E8 | **Own-address warnings come before saving,** from a check action (`access.check`, later `guard.check`). The write refuses with `needs_ack` until the warnings are acknowledged (`ack_warnings: true`). The hard refusals of D9 stay as they are. |
| E9 | **Data that ships in the signed release is never fetched at run time.** This covers Google's and Bing's crawler ranges, the hosting-network list and the country code list. They are generated by `go generate` from a reviewed script, committed with a reviewable diff, and embedded. The **only** exception is the opt-in Tor list refresh (E17), written up in ADR 0022. |
| E10 | **Opt-in features have "on" budgets.** Each of A to E allocates nothing until the first service turns it on, and releases its tables when the last service turns it off. The 0015 guard figures stay the gate for the **core** guard (features A to E off), on the control node and on remote nodes (50 MB). The new, higher figures apply only to the **full** configuration (every feature on). |
| E11 | **Explained bans.** Each ban records:<br>• a reason code (`pack`, `rate`, `slow_scan`, `manual`, `console`);<br>• where it applies (one service, or all);<br>• when it was first decided;<br>• its strikes;<br>• a **still-trying** counter (blocked requests since the ban).<br>Unban (panel, console or expiry) also clears the key's strikes. When 4 or more addresses in one IPv4 /24 (or one IPv6 /48) are banned within an hour, the page **suggests** a deny rule for the range. It never adds a range ban by itself. The suggestion is worked out when the page is read, from the ban table, with no extra state. |
| E12 | **Verified search engines are never auto-banned.** Google's and Bing's published crawler ranges ship embedded (E9). They are checked **only when a ban is about to be decided**, never on the request path: a match means no ban, and a `spared_search_engine` count goes up. Packs still answer 404 and the rate limit still answers 429. A manual ban of such an address warns first but is allowed. |
| E13 | **Path-scoped rate limits and pack scope.** A rate rule may carry one literal path prefix, matched on D3's cleaned path at a segment boundary (`/login` matches `/login` and `/login/x`, not `/loginx`). There are at most 8 rate rules per service. The key becomes `struct{app uint32; rule uint8; ip netip.Addr}` in the same single 8192-key map (D7), with no string building. A pack may be scoped to path prefixes the same way. |
| E14 | **Per-service maintenance page,** a table swap that reuses `proxy.Maintenance()` (503, `Retry-After`). It lasts from 5 minutes to 24 hours.<br>• **It is not an access control,** and the UI and docs say so: kept-open paths, the admin's address, and anything that reaches the container another way still get through.<br>• **Kept-open paths** (literal prefixes on the cleaned path, at most 16, for webhooks for example) and D3's exempt paths still reach the app. **A kept-open path does not apply when the raw path contains `%2f`, `%5c` (any case), `;` or `\`**: such a request gets the page.<br>• **The admin's address gets through:** the requester's resolved client address when the page was turned on, plus up to 8 extra ranges. **Loopback, private and edge-range addresses** (Cloudflare or a configured edge) **are never added automatically;** in that case nothing is added and the admin is told why. The address to be added is shown in the form before saving.<br>• **API clients get JSON:** when `Accept` asks for JSON and not HTML, or the path is under a JSON prefix (default `/api/`), the answer is `{"error":"maintenance","message":…,"retry_after":N}`.<br>• **No "service stopped" alert** while the page is up.<br>• **The page lifts lazily:** the proxy compares `until` on each request to the service. A `maintenance_end` row in the jobs table, due at `until` on the scheduler's existing timer, cleans up and raises a quiet "maintenance page lifted" alert.<br>It lives in `serverdock_app`'s tables, not in the guard, so it needs no guard rule and causes no Caddy load. |
| E15 | **Console way out:**<br>• `serverdock shield unban [ADDR\|--all] [--service NAME]`;<br>• `serverdock shield off SERVICE` (turns the guard off for the service and keeps its rules);<br>• **a ShieldDock section in the existing `serverdock status`** (Phase 1 now, read-only).<br>`unban` and `off` follow `access reset`: run as the service user (as root they print the `sudo -u serverdock` command). With the data directory free they write directly. While a server runs they leave a small, strict JSON request file in `DATA/run/shield/`, which the server acts on at the next refused request (guard or panel), at most once a second. Each one is audited (actor `console`) and raises a loud alert. |
| E16 | **Sensitive paths:** a per-service list of at most 16 literal prefixes on the cleaned path. Features B, D (optionally) and E apply only there; A uses its own sign-in paths (at most 4). |
| E17 | **The Tor list refresh** is the only run-time fetch. It is opt-in (feature B with Tor on), runs once a day as one row of a new system job kind `shield_tor_refresh` on the scheduler's existing timer, fetches one compiled-in URL through `netpolicy` (the dialled address is checked after DNS resolution; no environment proxy), caps the size, parses strictly, and refuses implausible lists (too few entries, a shrink of more than 50 %, addresses that are not global unicast). It keeps the previous list when anything fails, raises an alert that names the cause, lets the admin accept a list refused only for plausibility (step-up, audited, loud alert), and re-parses the stored file at boot with the same parser. When the list is older than 7 days, Tor matching stops (fail open) and an alert says so. It needs a `security` review and the exception in ADR 0022. |
| E18 | **Alert delivery is a protected setting.**<br>• `Settings.Delivery` holds the enabled channels (name, kind, and a hash of the target: the webhook URL, the Telegram chat id, the SMTP host and recipients) and the `shield_digest` switch.<br>• **Weakens:** removing a channel, disabling it, retargeting it (a target hash change), turning the digest off. **Tightens:** adding or enabling a channel, turning the digest on. Changing only a label or a secret with the same target is "same".<br>• `notify.set`, `notify.delete` and `housekeeping.set_task` become **`Sensitive`** (fresh two-factor in a session). That also refuses API tokens, MCP clients and webhooks for these three actions: a breaking change, with an upgrade note and a CHANGELOG entry (N-3).<br>• **Before a weakening change applies,** a loud alert ("Alert channel 'ops' is being removed", "The daily digest is being turned off") is sent to **every enabled channel in the stored state, including the one being removed or retargeted** (to its old target). The send waits for its result (at most 10 s per channel, using the reserved loud slots). The change then applies in a `WriteTx` that checks the stored row is unchanged (its `updated_at`) and classifies again. A row that changed meanwhile answers "changed meanwhile, reload" and nothing is written.<br>• A failed send does not block the change (a broken channel must stay removable). The alert row records it and the panel shows it. |

## Phase 1 now

These items run on what Phase 1 already has: the panel allowlist, `hooks_strict`, the episodes and the M8 channels. They need no Phase 2 guard, add no timer, goroutine or ticker, and add near-zero memory. They can be built next, in the order set in REV-3.

| Item | What goes in now | Why it fits Phase 1 | What waits for Phase 2 |
|---|---|---|---|
| **1. Weakening classifier** | `shield.Classify` with the four allowlist states, `hooks_strict` and delivery (E18). It runs inside each write's lock and transaction. Audit rows carry `weakens` and `reasons`. A new event source, `protection_weakened`. The allowlist keeps step-up on every change | The settings exist, so the check and the alert can work today. Pure functions, no state | Guard rules, conditional step-up, the version compare-and-swap |
| **2. Loud by default, quiet alerts, digest** | `Quiet` and `Handled` on today's four sources and the new one; escalation; the reserved loud slots; Telegram silent flag; `needs_action` in the webhook body; e-mail subject marker; the `shield_digest` housekeeping task, which also sweeps an expired trial and quiet event episodes (closing 0015's B9) | The episodes and channels exist. The digest rides the daily job that already runs | "Banned but still getting through" (needs bans) |
| **2b. Alert-channel protection** | E18: classified channel and digest changes, `Sensitive` actions, the loud alert before the change | Silencing the alarm is the first thing a hijacked session would do, and the channels exist today | — |
| **7. Own-address warning, honest state** | `access.check` with warnings; `ack_warnings`; the Phase 1 state words of E7 on the ShieldDock page; loud alerts in Needs attention | The allowlist is the only rule today that can catch the requester | "Watching only", "Not enforced", guard-rule warnings |
| **4. Console** | A ShieldDock section in `serverdock status`: the allowlist state (off, active, trial and deadline, unreadable), `hooks_strict`, the open episodes and the reset command | `access reset` already covers the only lockout Phase 1 can cause; the status helps decide whether to use it | `shield unban`, `shield off` (nothing to unban or turn off yet) |

**Not chosen for Phase 1:**
- **3 (maintenance page):** it needs D3's cleaned path and D2's resolved client address, so it comes after P2-1 and P2-2.
- **5, 6, 8 and A to E:** they need the guard.

### Phase 1 design

**Classifier rules (Phase 1).**

| Change | Verdict | Step-up | Alert |
|---|---|---|---|
| Allowlist off → a list (trial) | tightens | yes (always, E3) | none |
| A trial list that admits an address the **active** list did not (E4) | weakens | yes | `protection_weakened`, quiet, at `access.set`, because the trial applies at once |
| Confirm a trial that weakens | weakens | yes | none: the alert was raised at `access.set`. The audit row of `access.confirm` carries the verdict |
| Labels only changed | same | yes | none |
| Any write while the stored state is unreadable (leaving unreadable) | weakens | yes, or console | loud |
| `access.disable` | weakens | yes | **loud, always** (SEC-3) |
| `access reset` from the console | weakens | — | `allowlist_reset`, loud |
| Trial reverted (deadline) | system | — | `allowlist_reverted`, handled (digest) |
| `hooks_strict` on → off | weakens | yes (already Sensitive) | **loud, always** (SEC-3) |
| `hooks_strict` off → on | tightens | yes (already Sensitive) | none |
| Channel removed, disabled or retargeted; digest off | weakens | yes (now Sensitive) | loud, to every channel, before the change (E18) |
| Channel added or enabled; digest on | tightens | yes (now Sensitive) | none |

**Urgency of today's sources.**

| Source | Urgency | Why |
|---|---|---|
| `host_check` (warning) | loud | Only the admin can fix the host |
| `sign_in_surge` | quiet | The sign-in limiters already throttle; you should know, but there is nothing to do at once (QR2-2) |
| `allowlist_reverted` | handled | It healed itself: the previous list is back (QR2-3) |
| `allowlist_reset` | loud | A console reset removed protection; if it was not you, someone has a shell on the server |
| `protection_weakened` (new) | loud for the always-loud list, the console and unknown paths; quiet otherwise | E5 |
| Any episode closing | handled | Goes to the digest, as the "resolved" note it is today |
| Every other alert kind (deploys, disk, certificates …) | loud (zero value) | Unchanged behaviour |

**Delivery.**
- `notify.Message` gains `Quiet bool`.
- Telegram sends `disable_notification: true` only when `Quiet` is set.
- The webhook body gains `"needs_action": bool` (additive; existing receivers ignore it).
- An e-mail subject reads `[ServerDock, action needed]` unless the message is quiet.
- The digest is one quiet message of kind `digest`.

**The digest path (N-2).**
1. The task first calls `Access.SweepExpired`. It loads `a.cur` and, when the trial's deadline has passed, uses **the same `c.reverted.CompareAndSwap(false, true)` as `allowedSlow`**, so "allowlist reverted" is raised exactly once, whether a request or housekeeping sees it first. Then it calls `Episodes.Sweep`.
2. It selects the rows to report (`send_state = 'digest' AND digested_at IS NULL`, and ShieldDock alerts resolved since `alerts_digest_last`) and **keeps their ids**. The message lists at most 50 lines, then "and N more".
3. It calls `Engine.SendDigest(ctx, msg)`, which queues one work item on the alert worker and **waits for its result** (bounded by the task's context, at most 1 minute). The worker takes a non-reserved slot with `takeSlot` and sends to every enabled channel.
4. **Accepted by at least one channel:** one `WriteTx` sets `digested_at` on exactly the kept ids and writes `alerts_digest_last`. Rows that arrived during the send wait for the next digest.
5. **No channel enabled:** nothing is sent. The rows are marked as digested, with the task result "no channel: shown in the panel only". A channel added later does not receive a backlog.
6. **Cap reached, or every channel failed:** nothing is marked. The task result says why, and the rows go into the next run's digest.
7. **A restart between the send and the mark** leaves the rows unmarked, so the next run sends them again: a duplicate is possible, a skip is not.
8. `raise` clears `digested_at` when a handled alert happens again, so a repeat appears in the next digest.

**Own-address warnings (`access.check`).** Input: the proposed entries. Output: the verdict and a list of warnings `{code, text}`:
- `other_sessions_blocked`: N other active sessions (`sessions.ip_key`) come from addresses the new list blocks.
- `recent_signins_blocked`: you signed in from M addresses in the last 30 days (`auth_known_ips`) that the new list blocks.
- `single_family`: you came over IPv6 (IPv4) and the list has no IPv4 (IPv6) entry, so if your browser switches families you will be blocked.
- `exact_address_only`: you are on the list only through a single address (/32 or /128); a changing address will lock you out until the trial ends or a console reset.

**Matching rules for stored keys:** an IPv4 key is blocked when no list prefix contains it. An IPv6 key is a /64, and it counts as **blocked when the /64 is not fully contained in one list prefix** (the conservative reading of E4). A key that does not parse as an address or a prefix (a unix-socket peer, for example) is skipped. The texts name counts and families, never other people's addresses. `access.set` returns `needs_ack` (409) while warnings exist and `ack_warnings` is false.

**State words** (E7) come from `shield.status`, which gains:
- `alerts_delivered` (false when no channel is enabled);
- `app_protection: "not_available"` (Phase 2 changes it to a per-service summary);
- `needs_action` and `handled` on each open alert. The Overview's Needs attention lists the open ones with `needs_action`.

### Phase 1 data model

- **Migration 0013** (after `fix-realhost-backend`'s `0012_alert_delivery.sql`): `alerts` gains only `quiet INTEGER NOT NULL DEFAULT 0` and `digested_at INTEGER`. Handled alerts use `send_state = 'digest'`, which 0012 already allows (its CHECK list and comment: "digest: held for the daily digest", `fix-realhost-backend` commit `05903c4`). The defaults keep today's rows and kinds loud.
- **Meta:** `alerts_digest_last` (unix seconds), and `housekeeping_off_shield_digest` (the existing switch pattern).
- **`meta.shield_episodes` JSON:** each episode gains an optional `quiet` (absent means loud). The existing tolerant decoder keeps older rows.

### Phase 1 steps

- **N-1. Classifier inside the writes, and the "protection weakened" source** (E1 to E5, Phase 1 rules for the allowlist and `hooks_strict`).
  - `internal/shield/classify.go`: `Settings{Allowlist AllowlistState; HooksStrict bool; Delivery DeliveryState}` with `AllowlistState{Mode off|active|trial|unreadable; Active, Pending []netip.Prefix; Deadline time.Time}`; the field→rule table; normalisation; `Classify`.
  - `Propose`, `Confirm`, `Disable`, `Reset` and `SetHooksStrict` build `stored` from `a.state` under `a.mu`, classify, and write in the same critical section. The verdict goes into the audit args and decides the alert.
  - `Episode` gains `Quiet`; `observe` escalates a quiet open episode on a loud event, with `Transition.Escalated`; `shieldNotifier` sends an escalation under the key `…:escalated`.
  - Tests: `TestAllowlistOffToListTightens`; `TestListToOffWeakens`; `TestWiderListWeakens`; `TestNarrowerListTightens`; `TestUnionCoverIsUnknownSoWeakens`; `TestMappedAndUnmaskedPrefixesNormalised`; `TestLabelOnlyChangeIsSame`; `TestOrderIgnored`; `TestSetComparesAgainstActive` (with a trial pending); `TestLeavingUnreadableWeakens`; `TestHooksStrictOffWeakens`; `TestEveryFieldHasARule` and `TestUnknownFieldWeakensAtRunTime` (a field without a rule, injected in the test); `TestMutationPerField`; **`TestConcurrentWritesClassifiedAgainstStoredState`** (two writes racing under `-race`: each verdict matches the state it replaced); `TestAllowlistChangesAlwaysStepUp` (a tightening `access.set` without fresh 2FA is still refused); `TestDisableAlwaysLoud` and `TestHooksOffAlwaysLoud` (from a fresh-2FA session); `TestConsoleResetLoud`; **`TestQuietEpisodeEscalatesOnLoudEvent`**; `TestWeakeningAuditCarriesReasons`; `TestNoTimer` still passes.
  - Footprint: none at idle (pure functions; one allocation per allowlist write).
  - Reviewers: `reviewer`, `security` (required), `systems` (required: the locking).
- **N-2. Loud by default, quiet delivery, the reserved slots and the daily digest** (E5, E6). Built on `fix-realhost-backend` after it merges.
  - Migration 0013 (`quiet`, `digested_at` only). `alerts.Alert` gains `Quiet` and `Handled`. A handled alert is recorded with `send_state = 'digest'` (allowed by 0012) and never sent on its own. `raise` clears `digested_at` on a repeat.
  - Settings › Notifications (the recent alerts list) shows `send_state = 'digest'` as "Held for the daily digest".
  - `takeSlot(loud bool)`: quiet, handled and digest messages are refused once 25 slots are used; loud ones may use all 30.
  - `ShieldEpisode` passes the episode's urgency.
  - `notify`: Telegram `disable_notification`, the webhook field, the e-mail subject.
  - `Access.SweepExpired` (sharing the `c.reverted` compare-and-swap) and the `shield_digest` task, following the digest path above. `alerts.recent` returns `needs_action` and `handled`. `housekeeping.set_task` accepts `shield_digest`.
  - Tests: **`TestPlainAlertIsLoud`** (`alerts.Alert{}` and `notify.Message{}` go out with sound); `TestExistingKindsStayLoud`; `TestEpisodeWithoutFieldIsLoud`; `TestTelegramSilentOnlyWhenQuiet` (request body); `TestWebhookBodyHasNeedsAction`; `TestEmailSubjectMarksAction`; `TestHandledIsNotSentAlone`; `TestRepeatClearsDigestedAt`; **`TestFiveSlotsReservedForLoud`**; `TestDigestWaitsForResult`; `TestDigestOneMessageCountsNoAddresses`; `TestDigestEmptySendsNothing`; `TestDigestMarksOnlyKeptIdsAfterAccept`; `TestDigestNoChannelMarksAndSaysSo`; `TestDigestCapOrFailureMarksNothing`; `TestRestartBetweenSendAndMarkDuplicatesNeverSkips`; **`TestSweepAndRequestRaiseRevertedOnce`** (race); `TestDigestTaskSwitchable`; `TestMigration0013KeepsOldRowsLoud`; **`TestHandledRowWritesSendStateDigest`** (against the real migrated schema, so 0012's CHECK accepts it); a Playwright check of the "Held for the daily digest" wording.
  - Footprint: once a day, a few queries and at most one message. No idle change.
  - Reviewers: `reviewer`, `security` (notification content), `systems` (required: housekeeping order, marking, restarts).
- **N-3. Alert-channel protection and the console status** (E18, E15 read-only part).
  - `Settings.Delivery` rules. `notify.set`, `notify.delete` and `housekeeping.set_task` become `Sensitive`. **Breaking change:** `Sensitive` needs fresh two-factor in a session, so API tokens, MCP clients and webhooks can no longer call these three actions. The step adds an upgrade note and a CHANGELOG entry ("Notification channels and housekeeping task switches can now be changed only from a signed-in session with a fresh two-factor code; API tokens and MCP clients that called `notify.set`, `notify.delete` or `housekeeping.set_task` get `mfa_required`"). Their `Execute` reads the stored rows, classifies, sends the loud pre-change alert when the change weakens (to every enabled stored channel, including the one changing, at its old target; waits for the result), then writes in a `WriteTx` that checks `updated_at` and classifies again.
  - `serverdock status` gains a ShieldDock section in `statuscmd.go` (text and `--json`), read through the existing read-only database path: the allowlist state, `hooks_strict`, the open episodes (cleaned, capped) and `ResetCommand`. Terminal control characters in stored labels and titles are replaced (C0, C1, ESC, DEL become `?`).
  - Tests: `TestChannelRemoveWeakensAndAlertsAllFirst` (the removed channel receives it); `TestRetargetAlertsOldTarget`; `TestDisableChannelWeakens`; `TestDigestOffWeakensAndAlerts`; `TestLabelOrSecretOnlyIsSame`; `TestNotifyWritesAreSensitive`; `TestSetTaskIsSensitive`; `TestTokensAndMCPRefusedForChannelAndTaskWrites`; the CHANGELOG entry is present; `TestFailedPreAlertDoesNotBlockRemoval`; `TestChangedMeanwhileRefused`; `TestPreAlertUsesReservedSlot`; `TestStatusShieldSectionWhileServerRuns` (no lock taken); `TestStatusShieldStripsControlChars`; `TestStatusShieldJSONShape`.
  - Footprint: none at idle; CLI output only.
  - Reviewers: `reviewer`, `security` (required), `systems`.
- **N-4. Own-address warnings and honest state (UI).** A mockup comes first: the ShieldDock page's allowlist form with the warning list and "Save anyway", the state lines, and the step-up prompt now shown for channel edits in Settings › Notifications. No change to the Overview card (plan 0017 removes it); Needs attention reads `needs_action` from `shield.status`.
  - `access.check` (session-only, admin, read); `ack_warnings` on `access.set`; the `shield.status` fields.
  - SPA: the warnings appear in a list before Save, with a checkbox "I understand" that enables "Save anyway". The state lines appear on the ShieldDock page, each with a word and a glyph.
  - Tests: `TestCheckWarnsOtherSessions`; `TestCheckWarnsRecentSignins`; `TestCheckIPv6KeyBlockedUnlessWhole64Contained`; `TestCheckSkipsNonAddressKeys`; `TestCheckWarnsSingleFamily`; `TestCheckWarnsExactAddressOnly`; `TestWarningsNameNoOtherAddresses`; `TestSetNeedsAckWhileWarnings`; `TestCheckIsSessionOnly` (tokens and MCP refused); `TestStatusSaysAlertsShownHereOnly`; `TestNeedsAttentionListsLoudShieldAlerts`; Playwright in all 8 projects (axe zero, CSP zero; the warnings are announced politely; focus moves to the warning list; 44 px targets); no idle request.
  - **JS:** its own measured `JS_TRACKS` entry in `web/scripts/size-limits.mjs`, capped at 1.5 KB gzip **and** at whatever keeps the total under the hard 250 KB after plan 0017's measured result, whichever is smaller. It needs a `footprint` review and **maintainer approval** (QR2-8) before N-B merges. If it does not fit, the UI is cut (a plain list, no new component) until it does.
  - Reviewers: `reviewer`, `accessibility` (required), `security`, `footprint` (required: the JS entry), and a **visual design review** against the mockup.

**Batches and order:** `fix-realhost-backend` merges → **N-A** = N-1, N-2 (`reviewer`, `security`, `systems`) → `fix-realhost-panel` and plan 0017 step 4 merge → **N-B** = N-3, N-4 (`reviewer`, `security`, `systems`, `accessibility`, `footprint`, visual review).

## Phase 2: the shortlist

### Design

**Bans (E11, E12).** The ban entry from D5 grows to `struct{key; reason uint8; scope uint32; firstAt int64; strikes uint16; stillTrying atomic.Uint32; passed atomic.Uint32}`, about 64 bytes. Across 4096 entries that is about +64 KB worst case, inside the attack gate.

- **`stillTrying`** goes up on each request the ban blocks.
- **`passed`** goes up on each request from a banned key that was let through. The reasons it can be let through:
  - dry-run;
  - an exempt path;
  - an internal error (fail open);
  - a route of the service that the guard does not cover.

  A ban with `passed > 0` in its lifetime shows as **Not enforced** with the reason, and raises a loud alert (one per episode).
- A ban that was decided but not stored because the table was full (D5 fails open) shows as "Not enforced: ban table full".
- When the host check sees a service's port published around the proxy, the service state says "reachable around ShieldDock on port N".
- **Verified search engines:** the embedded range table (two sorted `[]netip.Prefix`, a few hundred entries) is searched in `decideBan` only.

**Path-scoped rate limits (E13).** `RateRule{PathPrefix string; PerMinute, Burst int}`.
- The prefix is ≤ 128 bytes, starts with `/`, and contains no `%`, `..`, `//`, `;`, `\` or control bytes. It is compared on the cleaned path that D3 already computes once per request.
- With no prefix, the rule covers the whole service, as 0015 has it.
- The rule used is fixed by specificity: the longest prefix first, then no prefix. That is not user ordering.

**Classifier, Phase 2 rules.** `Settings` gains `Guard map[uint32]GuardConfig` (keyed by service id), and the `app_guard` row gains `version`.
- **Weakens:**
  - removing a rule, a pack or a list entry;
  - raising a rate or a burst;
  - moving from enforce to dry-run;
  - adding a never-block entry;
  - widening an allow list;
  - turning the challenge off;
  - any change to the edge setting (forgeable addresses, D2), which is unknown and so weakens;
  - removing a country or UA rule, or letting unknown countries through in allow mode;
  - turning an opt-in feature off;
  - `shield off` for a service.
- **Tightens:** the opposites.
- **A key added or removed:** a service that gains a `GuardConfig` is compared against the zero config (so adding rules tightens). A config removed while the service still exists weakens (every rule removed). A config that goes away because the service is deleted is not a guard write and is not classified (`services.delete` is its own action, with its own audit).
- `guard.set` and `guard.lists_set` read the row and its `version`, classify against it, and write with `WHERE version = ?` in the same `WriteTx`. A mismatch answers "changed meanwhile, reload". They are non-Sensitive actions that return `mfa_required` from `Execute` when the change weakens and the session's fresh-2FA window is closed. `guard.unban` weakens, so it needs step-up, as in 0015.

**Own-address warning for guard rules (E8).** `guard.check` warns when a deny entry, pack, rate rule, country rule or UA rule would catch the requester's own address, for example their panel peer in a deny range, or their country through Cloudflare. It also warns when an allow list leaves them out. "The requester" is the panel peer: the honest wording is "the address you reach the panel from".

**Honest per-service state (E7).** `guard.get` returns `state: off | watching | enforcing | partial | not_enforced` with the reasons:
- `partial`: blind for the edge class;
- `not_enforced`: the ban cases above;
- `watching`: every enforcing part is in dry-run.

The UI shows the word and a glyph: "Watching only, nothing blocks yet".

**Maintenance page (E14).**
- **Data:** `service_maintenance(service_id PK, until INTEGER, keep_open_json, allow_json, message, set_by, set_at)`.
- **Tables:** the port and host table entries gain `maint *maintEntry{until int64; keepOpen []string; allow []netip.Prefix; jsonPrefixes []string; body, jsonBody []byte}`, built once per table.
- **Handler:** a nil `maint` costs one pointer compare. Otherwise the handler checks, in order:
  1. `now < until`;
  2. the exempt paths;
  3. the kept-open paths, skipped when the raw path contains `%2f`, `%5c` (any case), `;` or `\`;
  4. the allow list, against the resolved client address (D2's resolver, shared with the guard).

  Then it answers the page.
- **Admin address:** `maintenance.set` takes `allow_me: true` and the server works out the address. The form first shows it ("Your address 203.0.113.7 will get through"). A loopback, private or edge-range address is not added, and the form says so ("You reach the panel through Cloudflare or a private network, so your address cannot be added; add a range by hand or use a kept-open path").
- **Message:** an optional ≤ 280 characters of plain text, with the `Static` rules (no `{`, no control characters).
- **Edge:** if the service is blind for the edge class, the UI says "Your address cannot be recognised through Cloudflare until the edge is set; you will see the page too".
- **Ending:** `maintenance.end`, or the `maintenance_end` job. At boot, rows already past `until` end at once.
- **Alerts:** the alerts engine skips `service_unhealthy` for a service under maintenance.

**Console way out (E15).**
- **Request files:** `DATA/run/shield/` (0700) holds files named `<kind>-<16 hex>.json`, at most 512 bytes each, opened with `O_NOFOLLOW`, regular, owned by the service uid, decoded strictly (`DisallowUnknownFields`). The kinds are `unban` (`{"addr":…|"all":true,"service":…}`) and `off` (`{"service":…}`).
- **Pick-up:** on a guard deny or a panel deny, at most once a second (the same throttle as the reset file). At most 16 files per look, and any extra files are deleted. Each file is deleted after it is applied.
- **With the server stopped:**
  - `unban` says "ServerDock is not running, so nothing is banned (bans live in memory)" and writes nothing;
  - `off` writes `app_guard.enabled = 0` (and bumps `version`) with an audit row.
- **With the server running,** the CLI tells the admin to open the app or the panel now.
- **Remote services:** `off` writes the row and the next `proxy_apply` carries it. Running the CLI on a remote host is out of scope.

### Phase 2 steps

These slot into 0015's Phase 2 order, shown in the Batching table.

- **R-1. Research** (`researcher`; a research note under `docs/research/`). It confirms, with sources:
  - Google's and Bing's crawler range files (current URLs, formats, sizes);
  - the Tor bulk exit list (URL, format, comment lines, typical entry count, which sets E17's minimum, update rate, terms);
  - a hosting-network list source with an AGPL-compatible licence, or the clouds' own published ranges, and its size as embedded;
  - Cloudflare's `CF-IPCountry` values (`XX`, `T1`) and when the header is present; Authenticated Origin Pulls and secret-header setups to recommend.

  It runs first in batch R-B, before R-2, and gates R-2, O-B1, O-B2 and O-D. (N-2 confirms the Telegram `disable_notification` parameter itself.) Reviewers: `reviewer`, `security`.
- **R-2. Explained bans, verified search engines, /24 suggestion** (E11, E12; after P2-3).
  - Tests: `TestBanRecordsReasonScopeFirstStrikes`; `TestStillTryingCounts`; `TestPassedMakesNotEnforced` (dry-run, exempt path, internal error); `TestUnbanClearsStrikes`; `TestBanFullReportsNotEnforced`; `TestSearchEngineNeverBanned` (packs still 404, rate still 429); `TestSearchEngineCheckedOnlyInDecideBan` (counts lookups); `TestManualBanOfCrawlerWarns`; `TestSlash24SuggestionNeverBans`; `TestEmbeddedRangesParsedOnFirstUse` (`nopkginit`); `go generate` diff test (the committed file matches the script's parse of its pinned input).
  - Footprint: ban entry size in the attack gate; binary diff for the ranges.
  - Reviewers: `reviewer`, `security` (required), `footprint`.
- **R-3. Path-scoped rate limits and pack scope** (E13; after P2-3).
  - Tests: `TestRatePrefixSegmentBoundary`; `TestRatePrefixUsesCleanedPath` (`/login/../x`, `%2Flogin`, `//login`); `TestLongestPrefixFirst`; `TestEightRulesMax`; `TestPrefixValidation`; `TestPackScope`; `BenchmarkGuardOn` with 8 rules stays inside the core gate (≤ 5 µs, ≤ 1 alloc).
  - Reviewers: `reviewer`, `security`, `footprint` (required).
- **R-4. Classifier on guard settings, version compare-and-swap, conditional step-up, own-address warnings, honest state** (E1 to E3, E7, E8; after R-3).
  - Tests: one `TestClassify…` per weakening and tightening rule listed above; `TestMutationPerField` covers `GuardConfig`; `TestEdgeChangeIsUnknownSoWeakens`; `TestGuardKeyAddedComparedToZero`; `TestGuardConfigRemovedWeakens`; **`TestGuardVersionMismatchWritesNothing`**; **`TestConcurrentGuardWritesClassifiedAgainstStoredState`** (race); `TestTighteningNeedsNoStepUp`; `TestWeakeningReturnsMfaRequired`; `TestGuardCheckWarnsOwnAddress` (deny, pack, rate, allow); `TestStateWords` (off, watching, enforcing, partial, not_enforced); `TestWeakeningAlertQuietFromSession`.
  - Reviewers: `reviewer`, `security` (required), `systems` (required).
- **R-5. Maintenance page** (E14; after P2-1 and P2-2).
  - Tests: `TestMaintenanceIsTableSwapNoLoad`; `TestKeptOpenPathsPass` (cleaned-path cases); **`TestKeptOpenRefusedForEncodedSlashBackslashSemicolon`** (`%2f`, `%2F`, `%5c`, `;`, `\`); `TestExemptPathsPass`; `TestAdminAddressPasses` (direct, and edge-resolved); **`TestLoopbackPrivateEdgeNeverAddedAutomatically`**; `TestFormShowsAddressBeforeAdding`; `TestBlindSaysAdminNotRecognised`; `TestJSONForAPIClients` (Accept, prefix); `TestRetryAfterFromRemaining` (capped at 3600); `TestLiftsAtUntilWithoutJob` (the proxy alone); `TestEndJobCleansAndAlertsQuietly`; `TestBootEndsPastRows`; `TestNoUnhealthyAlertWhileUp`; `TestMessageValidated`; `BenchmarkAppNoMaintenance` (0 allocs, unchanged).
  - Footprint: one pointer per table entry. The job row uses the existing scheduler timer (the Background work scheduler row gains the kind's name in X-R2; no new row).
  - Reviewers: `reviewer`, `security` (required), `systems` (required: the job, boot, the lazy lift), `accessibility` (the page text and the "not an access control" wording).
- **R-6. Console `shield unban` and `shield off`** (E15).
  - Tests: `TestUnbanStoppedSaysNothingBanned`; `TestOffStoppedWritesRowAndAudits`; `TestRequestFileWhenRunning` (0600, `O_NOFOLLOW`, ≤ 512 B); `TestRequestFilePickedUpOnDenyAtMostOncePerSecond`; `TestRequestFileStrictJSON`; `TestForeignOwnerIgnored`; `TestSymlinkRefused`; `TestAtMost16FilesPerLook`; `TestConsoleActionsAuditedAndLoud`; `TestAsRootPrintsSudo`.
  - Reviewers: `reviewer`, `security` (required), `systems` (required).
- **R-7. UI: Service › ShieldDock additions** (built with or right after P2-6; mockups first). It covers:
  - the state word;
  - the bans table (reason, scope, first seen, strikes, still trying, not enforced);
  - the /24 suggestion;
  - rate rules with paths;
  - the own-address warnings;
  - the maintenance card (duration, kept-open paths, "let me through" with the address shown, message, time left, end now, and "this page is not an access control").

  Tests: axe and CSP in 8 projects; a word plus a glyph for each state; the countdown is announced politely without moving focus; no idle polling. Reviewers: `reviewer`, `accessibility` (required), `security`, `footprint` (its JS entry), visual design review.

## Opt-in heavier features (off by default)

Each feature is a per-service switch inside `app_guard`. Its cost exists only while at least one service has it on (E10). They all start in 24 hours of dry-run when turned on, like packs (D6), except C, which only observes. **On a route that is blind for the edge class (D2), A and B do nothing at all**: no counting, no matching, no blocking. The UI says "not active: this route is blind".

### A. Status-aware detection

- **Input:** sign-in paths (≤ 4, POST only), failure statuses (default 401 and 403, each 300 to 599) and success statuses (default 200 to 399), all set by the admin.
- **Status capture:** the guard wraps the `ResponseWriter` to read the status, only for services with A on. The wrapper comes from a `sync.Pool` to keep it at 1 alloc; the budget allows 2.
- **Counters:** three bounded maps of 8192 keys each, in memory only, with lazy two-bucket windows (`{cur, prev uint16; slot uint32}`, rotated on touch, no ticker):
  - failed sign-ins per address;
  - failed sign-ins per /24 (/48 for IPv6);
  - 404, 405 and 410 per address (slow scan). **A response counts only when the request is not cross-site and not a subresource:** `Sec-Fetch-Site` is absent, `none`, `same-origin` or `same-site`, and `Sec-Fetch-Dest` is absent, `document` or `empty`. So a hostile page cannot make its visitors' browsers build up 404s through images or scripts. A scanner that forges the headers to look cross-site escapes the count but still meets packs and the rate limit (as S18 accepts).
- **When a map is full:** not counted, and a "detection table full" counter goes up.
- **Thresholds:**
  - 10 failures per address in 10 minutes, or 30 per /24 in 10 minutes: a quiet episode, **alert only, never a ban**. The alert text names the service and the counts, **never the address**; the addresses are on the ShieldDock page, for admins only;
  - an address that crossed its threshold is kept in a 512-entry flagged set, in memory only, for 24 hours (the oldest is dropped when full). A success status from it on a sign-in path raises **"a flagged address then signed in"**, loud, with no address in the text;
  - 30 or more counted 404s from one address in a sliding hour is a **slow-scan ban** (reason `slow_scan`, D5 timing, with E12's search engine check).
- **Never-block** addresses are never counted.

### B. Tor and hosting-network lists on sensitive paths

- **One shared range table:** a sorted `[]struct{lo, hi [16]byte; src uint8}`, searched with a binary search. It is built when the first service turns B on and dropped when the last turns it off. It is swapped as an immutable value when the Tor list changes.
- **Hosting list:** embedded in the release (E9), from R-1's source.
- **Tor list:** E17's refresh, control node only (Out of scope).
- **Action:** on sensitive paths only, and never on blind routes, 403, or the JS challenge when P2-5 is on for the service ("challenge instead of block"). Never-block wins.
- **The page shows** the list ages and counts, and "Tor list stale: not blocking Tor" when it is older than 7 days.
- **The refresh, step by step:**
  1. job kind `shield_tor_refresh`, at most one queued; queued when Tor is first turned on, and 24 hours after each run; deleted when the last service turns Tor off;
  2. GET of a compiled-in HTTPS URL, through the `netpolicy` dialer, which **checks the address actually dialled after DNS resolution** (public addresses only). The transport has `Proxy: nil` (no environment proxy), TLS is verified, there are no redirects, and the timeout is 30 s;
  3. the body is capped at 512 KiB, and a larger body fails the run;
  4. the parse is line by line: `#` comment lines and empty lines are skipped. Every other line must be one IP address (`netip.ParseAddr`, no zone, no prefix, no spaces) that **is global unicast** (not private, loopback, link-local, multicast or unspecified). There are at most 8192 entries. **One bad line rejects the whole file;**
  5. **plausibility:** fewer entries than the minimum (set in R-1 at about a third of the typical count, and never below 100), or **fewer than half the previous list's entries**, rejects the file;
  6. the list is written to `DATA/shield/tor-exits.txt` (0600, temp file then rename), with `meta.shield_tor_fetched_at` and the count;
  7. any failure keeps the previous file and records the reason as a fixed text. **A refused list raises an alert that names the cause** (for example "Tor list refused: it shrank by more than 50 %", "refused: 37 entries, below the minimum of 300", "refused: line 12 is not a public address"). For a plausibility refusal (minimum or shrink), the admin can **accept the refused list explicitly** (`guard.tor_accept`, session-only, step-up), which is audited and raises a loud alert; a parse or address refusal cannot be accepted. The refused body is kept in memory until the next run for this purpose only;
  8. **at boot,** the stored file is parsed again with the same parser and the same checks. A file that fails gives no Tor list (fail open) and an alert, until the next refresh.

  This needs a `security` review.

### C. In-memory top talkers during an attack

- **Sketch:** a Space-Saving sketch of 64 counters (address, count, error) per guarded service, about 2 KB, capped at 100 services (200 KB).
- **When it runs:** allocated only when the service's request rate passes the D17 attack threshold, using the same 10-second lazy ring. It counts until 30 minutes after the rate drops.
- **What is kept:** a snapshot of the last attack, until the next attack or a restart. There is no log and nothing is written to disk.
- **Who sees it:** admins in a session only (`guard.top_talkers`, session-only, like `access.get`). From the list, an admin can "ban" or "add to deny" with one action each. The own-address warning applies.

### D. Country rules from Cloudflare's header

- **Rule:** allow or deny, with ≤ 64 ISO 3166-1 alpha-2 codes. Codes are checked against an embedded list (E9) that adds Cloudflare's `XX` and `T1`. The scope is the whole service or sensitive paths only.
- **When the header is read:** only when the service's edge is set to Cloudflare (D2) **and** the TCP peer is in Cloudflare's embedded ranges. Otherwise it is never read.
- **Unknown country** (a missing or invalid header, or `XX`):
  - in deny mode, it is let through and counted;
  - **in allow mode, it is refused**, unless the admin explicitly turns on "let unknown countries through" (off by default; turning it on is classified as weakening).
- **State word "Cloudflare visitors only":** the rule judges only requests that come through Cloudflare. Anyone who reaches the origin directly is not judged by country. The UI recommends Cloudflare's Authenticated Origin Pulls, or a secret header per zone checked by an allow rule, to close the direct path, and links to the docs.
- **The UI says "blocks nothing"** when the edge is not Cloudflare, or when no recent request (D2's 256-entry ring) came from a Cloudflare peer.

### E. User-agent pack

- **One pack kind:** ≤ 32 literal substrings (printable ASCII, 3 to 64 bytes) matched case-insensitively against the first 512 bytes of `User-Agent` with no allocation, plus an optional "empty user agent" match.
- **Scope:** **sensitive paths only**. A service with no sensitive paths cannot turn it on.
- **A hit answers 403 and adds no strike,** because user agents are forged and shared (see Still rejected).

### Opt-in steps

- **O-0. Shared parts:**
  - sensitive paths (E16), with validation shared with E13;
  - the per-feature "on" plumbing (allocate on first on, release on last off);
  - the "do nothing on blind routes" rule for A and B;
  - the pooled status-capturing writer;
  - a `full` benchmark configuration.

  Tests: `TestFeatureTablesAbsentUntilOn`; `TestReleasedWhenLastOff`; `TestSensitivePathValidation`; `TestAAndBInactiveOnBlindRoutes`; `BenchmarkGuardFull` (provisional gate ≤ 6 µs, ≤ 2 allocs); `BenchmarkGuardOn` (core) unchanged at ≤ 5 µs, ≤ 1 alloc; `BenchmarkGuardOff` 0 allocs. Reviewers: `reviewer`, `footprint` (required), `security`.
- **O-A. Status-aware detection.**
  - Tests: `TestFailedSigninsPerAddrAndPer24AlertOnly` (no ban ever); `TestFlaggedThenSignedInLoud`; `TestAlertTextsCarryNoAddress`; `TestFlaggedSetMemoryOnly24h`; `TestSlowScanBans` (with dry-run first); **`TestCrossSiteAndSubresource404sNotCounted`**; `TestNeverCountedOnBlindRoute`; `TestSlowScanSparesSearchEngines`; `TestMapsBounded8192AndCountFull`; `TestLazyBucketsNoTicker`; `TestNeverBlockNotCounted`; `TestWriterPooled`.
  - Gate: the attack scenario with A on.
  - Reviewers: `reviewer`, `security` (required), `footprint` (required).
- **O-B1. Range table and hosting list.**
  - Tests: `TestRangeTableBuiltOnFirstOnDroppedOnLastOff`; `TestBinarySearchBoundaries` (v4, v6, mapped); `TestSensitivePathsOnly`; `TestNothingOnBlindRoute`; `TestChallengeInsteadOfBlock`; `TestNeverBlockWins`; `TestDryRunFirst`; the `go generate` diff test.
  - Footprint: binary diff (the hosting list), idle-on RSS.
  - Reviewers: `reviewer`, `security`, `footprint` (required).
- **O-B2. Tor list refresh** (E17, ADR 0022 exception).
  - Tests: `TestTorJobQueuedOnlyWhenOn` and `TestTorJobDeletedWhenOff`; `TestAtMostOneQueued`; `TestFetchThroughNetpolicy` (a private address is refused); **`TestDialledAddressCheckedAfterDNS`** (a name that resolves to a private address is refused at connect time); **`TestNoEnvironmentProxy`** (`HTTPS_PROXY` set, ignored); `TestNoRedirects`; `TestBodyCap512KiB`; `TestStrictParseRejectsWholeFileOnBadLine`; **`TestNonGlobalUnicastRejected`**; `TestMax8192`; **`TestBelowMinimumRejected`**; **`TestShrinkOverHalfRejected`**; `TestKeepsPreviousOnFailure`; **`TestRefusalAlertNamesCause`**; **`TestAcceptRefusedListNeedsStepUpAuditsAndAlertsLoud`**; `TestParseRefusalCannotBeAccepted`; **`TestBootReparsesWithSameParser`** (a tampered file gives no list and an alert); `TestStaleAfter7DaysStopsMatchingAndAlerts`; `TestWrittenTempThenRename0600`; `FuzzTorList`; `TestURLCompiledIn` (no setting can change it).
  - Footprint: the Background work row.
  - Reviewers: `reviewer`, `security` (required), `systems` (required), `footprint`.
- **O-C. Top talkers.**
  - Tests: `TestSketchAllocatedOnlyDuringAttack`; `TestSketchFixedSize`; `TestSnapshotKeptUntilNextAttack`; `TestTopTalkersSessionOnly`; `TestNothingWritten` (no file, no audit of addresses beyond the admin's own actions).
  - Reviewers: `reviewer`, `security`, `footprint` (required).
- **O-D. Country rules.**
  - Tests: `TestHeaderReadOnlyFromTrustedCloudflarePeerWithEdgeSet`; `TestForgedHeaderFromDirectPeerIgnored`; `TestUnknownPassesInDenyMode`; **`TestUnknownRefusedInAllowModeByDefault`**; `TestLetUnknownThroughIsWeakening`; `TestCodesValidated`; `TestBlocksNothingWording`; `TestCloudflareVisitorsOnlyWording`.
  - Reviewers: `reviewer`, `security` (required).
- **O-E. UA pack.**
  - Tests: `TestUASubstringCaseInsensitiveNoAlloc`; `TestEmptyUA`; `TestSensitivePathsRequired`; `TestNoStrikeOnUAHit`; `TestLimits` (32 entries, 3 to 64 bytes, printable).
  - Reviewers: `reviewer`, `security` (required).
- **O-UI. Opt-in UI** (mockups first): the per-feature switches, each with what it costs ("uses up to N MB while on"), its dry-run state, sensitive paths, the list ages, "not active: this route is blind", the country "blocks nothing" and "Cloudflare visitors only" wording with the origin-protection recommendation, and top talkers.
  - Tests: axe and CSP in 8 projects; no idle polling; a word plus a glyph for each state.
  - Reviewers: `reviewer`, `accessibility` (required), `security`, `footprint` (its JS entry), visual design review.

## Data model (summary)

| When | Change |
|---|---|
| Phase 1 now | Migration 0013: `alerts.quiet`, `alerts.digested_at` only (handled rows use `send_state = 'digest'`, already allowed by 0012). Meta: `alerts_digest_last`, `housekeeping_off_shield_digest`. Episodes JSON: `quiet` (absent means loud) |
| Phase 2 | `app_guard` (0015) also gains `version`, `rate_rules_json` (with prefixes), `pack_scope_json`, `sensitive_paths_json`, `enabled` (for `shield off`) and one JSON column per opt-in feature (`detect_json`, `ranges_json`, `top_talkers`, `country_json`, `ua_json`). New table `service_maintenance`. Bans stay in memory, with the larger entry |
| B (Tor on) | `DATA/shield/tor-exits.txt` (0600); meta `shield_tor_fetched_at`, `shield_tor_count`, `shield_tor_error` |

## Actions and CLI (summary)

- **Phase 1 now:**
  - `access.check` (admin, session-only, read);
  - `access.set` gains `ack_warnings`;
  - `shield.status` gains `alerts_delivered`, `app_protection`, and `needs_action` and `handled` on alerts;
  - `alerts.recent` gains `needs_action` and `handled`;
  - `notify.set`, `notify.delete` and `housekeeping.set_task` become `Sensitive`; `housekeeping.set_task` accepts `shield_digest`;
  - `serverdock status` gains a ShieldDock section.
- **Phase 2:**
  - `guard.set` and `guard.lists_set`: version compare-and-swap and conditional step-up (E1, E3);
  - `guard.check`;
  - `guard.get` (`state`, reasons);
  - `guard.stats` (explained bans, the /24 suggestions, `spared_search_engine`; addresses for admins only);
  - `guard.top_talkers` (session-only);
  - `guard.tor_accept` (session-only, step-up, audited, loud alert: accepts a Tor list refused only for plausibility);
  - `maintenance.set` and `maintenance.end` (admin scope; plan 0015's token rules for guard writes do not apply, because a maintenance page is an availability action like a stop: tokens with admin scope may use it, and MCP needs the usual approval);
  - `serverdock shield unban|off`.
- **Never for tokens or MCP:** as in plan 0015, plus `access.check`, `guard.check` and `guard.top_talkers` (they carry addresses), and now the `Sensitive` channel and task writes.

## Agent ↔ control plane

No new op.
- `proxy_apply` carries the guard table extensions and the maintenance entries. The agent validates them again (prefix rules, the raw-path refusals, list sizes, the message rules).
- The embedded tables (search engines, hosting list, country codes, Cloudflare ranges) are in both binaries, so they are never sent.
- The Tor list is not sent: control node only.

## Footprint budget

**With ShieldDock off, nothing changes:** tripwire 80 MB and S2 within noise. The guard handler is not in the route (D8) and `BenchmarkGuardOff` is 0 allocs. Phase 1 now adds no idle work.

| Budget | Today | Proposed | Written reason |
|---|---|---|---|
| Single-node tripwire (idle) | 80 MB | **unchanged** | — |
| New line: single node, ShieldDock fully on, under attack | — | **tripwire 88 MB, ceiling 200 MB** | It is not an idle figure, and it only exists when an admin turned every feature on and an attack is running. 88 is 80 plus the 8 MB attack delta below. The ceiling stays the ADR 0011 ceiling |
| Remote node | 50 MB | **50 MB with the guard off, and 50 MB with the core guard on. New line: 56 MB with the full configuration on.** If the measured full figure is above 56 MB, feature A stays on the control node only | The guard enforces in the remote proxy too (0015 D8), and the core guard fits the existing line. A's three 8192-key maps are the largest part of the full configuration, so they are the first to stay home |
| Release binary ceiling | 22 MB gzip | **22.5 MB gzip, subject to the maintainer's decision (QR2-10)** | Protection data must ship signed and offline (E9): the hosting list, the crawler ranges, the country codes, plus the code of A to E. The release is at 21.79 MB with no new dependency; this adds none either |
| Guard, on and idle | ≤ 0.5 MB | **≤ 2.5 MB (full configuration)**; core stays ≤ 0.5 MB | Almost all of it is B's range table while B is on. A's maps and C's sketches are empty at idle |
| Guard, attack RSS delta | ≤ 3 MB | **≤ 8 MB (full)**; core stays ≤ 3 MB | Core 3 MB, plus A's maps (about 3 × 8192 × ~64 B with map overhead, ~2.5 MB), plus the larger ban entries (~0.1 MB), plus C (≤ 0.2 MB), plus headroom for transient GC |
| Guard on-path bench | ≤ 5 µs, 1 alloc | **≤ 6 µs, 2 allocs (full)**; core stays ≤ 5 µs, 1 alloc; **off stays 0 allocs** | A needs a status-capturing writer (pooled, but budgeted as 1), B a binary search (~100 ns), E a substring scan of ≤ 32 × 64 bytes, D one header read |
| Guard binary growth | +0.3 MB | **+0.6 MB** | The embedded lists plus the code of A to E |
| Background-work row | — | **one row: the opt-in Tor list refresh** (`shield_tor_refresh`, a jobs-table row on the scheduler's existing timer, daily, only while a service has B with Tor on) | The only run-time fetch (E17). The maintenance end job is another kind on the existing scheduler row, not a new row |

**Interpretation to confirm (QR2-7):** the maintainer's figures are read as the **full** configuration, and plan 0015's figures stay as a regression gate for the **core** guard. That is stricter than replacing them.

**All figures above are estimates.** **FP-R2 (footprint step)** measures them before any line in `docs/architecture.md` changes:
- **Scenarios** (`bench/run.sh`, the 1 vCPU / 1 GB CI VM, the median of at least 3 runs):
  - S2 with ShieldDock off (must equal the baseline within noise: a hard gate);
  - S2 full-on idle;
  - the 0015 attack scenario (100k IPv4 plus 100k /64s) in the core and in the full configuration, with sign-in failures, 404 scans and an attack-level rate so A and C are active;
  - S4 with the guard off, with the core guard on (must stay within 50 MB), and with the full configuration on;
  - the release-container binary;
  - `BenchmarkGuardOff`, `On` and `Full` with realistic headers.
- **Records:** `docs/research/05-phase0-measurements.md` gains the figures; `docs/architecture.md` gains the new lines only after `footprint` approves the record (and, for the binary, after the maintainer's answer to QR2-10).
- **Until then:** the full-configuration gates in CI are marked **provisional**, and no tagged release may expose an opt-in switch whose figure has not passed.

**If a figure fails:**

| Figure | What happens |
|---|---|
| S2 off not within noise | Blocking: a bug, fixed before merge. No raise is ever asked for the off state |
| Remote node with the core guard on > 50 MB | Blocking, as plan 0015's remote gate; the core is trimmed, not the budget |
| Full attack delta > 8 MB | Halve A's maps to 4096 keys and C's cap to 50 services, then measure again. If it still fails, the largest feature ships without its switch in that release, and the figure goes back to the maintainer with the measurement |
| Single node fully on under attack > 88 MB | The same cuts. The tripwire is not raised again without a new maintainer decision |
| Remote node with the full configuration > 56 MB | A stays on the control node only (decided). If it is still over without A, the remote guard ships with the core features only |
| Binary > 22.5 MB, or the maintainer keeps 22 MB | Cut the hosting list to the largest providers (R-1 gives the size per provider). If it still fails, B ships without the hosting list (Tor only) until the ceiling is decided again |
| Idle-on > 2.5 MB | Store B's table as packed IPv4 (`[2]uint32`) and IPv6 halves separately, then measure again. If it still fails, the figure goes back to the maintainer |
| Full bench > 6 µs or > 2 allocs | Profile. The feature that adds the most stays off in that release |
| Core figures (0015) exceeded | Blocking, as plan 0015 says |

## Security notes

New entries, continuing 0015's S1 to S19. They go into `docs/security.md` in X-R2.

| # | Threat | Mitigation | Phase |
|---|---|---|---|
| S20 | **The classifier says "tightens" for a weakening change**, so step-up is skipped and no alert fires | Unknown weakens at run time (E2); the field→rule table and its tests; one mutation test per field; normalised prefixes and conservative containment (E4); the allowlist always steps up whatever the verdict; one function for both the gate and the alert | P1, P2 |
| S21 | **Quiet or digest alerts hide an intrusion** | Loud is the zero value; disable, `hooks_strict` off, resets, console and unknown-path weakening and delivery changes are always loud; a louder event escalates its episode; the panel and Needs attention show everything | P1 |
| S22 | **The digest or alert text leaks personal data or secrets** to a third-party channel | Fixed words, counts and service names only; no client addresses; no secrets (an existing rule, tested with sentinels) | P1 |
| S23 | **Own-address warnings leak other admins' addresses** | Warnings name counts and address families only; `access.check` is session-only and admin-only | P1 |
| S24 | **The console status prints hostile stored text** to a terminal | Labels and titles are cleaned (C0, C1, ESC, DEL become `?`); the read-only open cannot write | P1 |
| S25 | **Console request files are planted or raced** | `DATA/run/shield` is 0700; files are 0600, `O_NOFOLLOW`, regular, owned by the service uid, ≤ 512 bytes, strict JSON, at most 16 per look, picked up at most once a second; every action is audited and loud | P2 |
| S26 | **Maintenance kept-open paths become a bypass** | Literal prefixes on D3's cleaned path, segment boundary, validated twice; never a pattern; **not applied when the raw path contains `%2f`, `%5c`, `;` or `\`**; the guard still runs on kept-open paths when it has rules | P2 |
| S27 | **A forged country header** | Read only with the edge set to Cloudflare and the TCP peer in Cloudflare's ranges; otherwise never read | P2 |
| S28 | **The Tor list fetch is a hostile input or an SSRF lever** | A compiled-in URL; `netpolicy` on the dialled address after DNS; no environment proxy; TLS; no redirects; a 512 KiB cap; strict whole-file parse; ≤ 8192 entries; a fuzz test; `security` review; the ADR 0022 exception | P2 |
| S29 | **Search-engine sparing is abused** by attackers inside crawler ranges | Ranges ship in the signed release, never fetched; sparing covers only the ban, so packs still 404 and the rate limit still applies; they can be denied by hand | P2 |
| S30 | **The UA pack bans shared clients** | No strike or ban from a UA hit; sensitive paths only; dry-run first | P2 |
| S31 | **Top talkers expose visitors' addresses** | Memory only, session-only for admins, never sent to AI or channels, gone at restart | P2 |
| S32 | **A shipped list goes stale or is wrong** (a hosting provider renumbers) | The age shown in the UI; refreshed at each release by the reviewed `go generate`; the action is limited to sensitive paths; dry-run first; never-block wins | P2 |
| **S33** | **Classify-then-write race** (SEC-1): a verdict computed against a state that changed before the write, so a weakening is labelled tightening | The verdict is computed under the same lock (`a.mu`) and in the same `WriteTx` as the write, against the stored state; Phase 2 writes compare-and-swap on `version`; channel writes re-check `updated_at`; concurrent-writes tests under `-race`; leaving unreadable weakens | P1, P2 |
| **S34** | **Silencing the alarm** (SEC-2): a hijacked session removes, disables or retargets the alert channels, or turns the digest off, before acting | Delivery is classified; the writes are `Sensitive`; a loud alert reaches every enabled channel, including the one being changed (at its old target), before the change applies; reserved loud slots | P1 |
| **S35** | **Tor list poisoning** (SEC-4): an emptied, shrunken or doctored list, or one with private or special addresses that would block internal traffic | Minimum entry count; refuse a shrink of more than 50 %; only global unicast; the stored file re-parsed at boot with the same checks; B does nothing on blind routes; fail open when stale or rejected | P2 |
| **S36** | **Slow-scan framing** (SEC-5): a hostile page makes visitors' browsers request missing URLs so they get banned; flagged addresses leak through alerts | Only requests that are not cross-site and not subresources count; never on blind routes; alert texts carry no address; the flagged set is memory only, for 24 hours | P2 |
| **S37** | **Maintenance allow-list bypass** (SEC-6): an automatically added loopback, private or Cloudflare address lets everyone behind it through | Those addresses are never added automatically; the address is shown before it is added; the page is documented as not an access control | P2 |
| **S38** | **Country rules bypassed at the origin** (SEC-7): a visitor skips Cloudflare and reaches the origin directly, or an unknown country slips through an allow list | "Cloudflare visitors only" wording; Authenticated Origin Pulls or a per-zone secret header recommended; in allow mode unknown is refused unless the admin explicitly chooses otherwise (a weakening change) | P2 |
| **S39** | **Hourly cap starvation** (SEC-8): a flood of quiet or digest messages uses the cap, so a loud alert is suppressed | 5 of the 30 slots are reserved for loud alerts | P1 |

**Attack surface added:**
- **Phase 1 now:** one session-only read action, a CLI read section, a new field in outgoing messages, and a pre-change send on channel and task writes.
- **Phase 2:**
  - path-prefix inputs;
  - a maintenance message;
  - console request files;
  - `CF-IPCountry` from trusted peers;
  - `User-Agent` substring matching;
  - one outbound HTTPS fetch (opt-in).

**No privilege is added to the service.** Secrets: none new. The challenge key and the notification secrets stay as they are.

## Steps and batching (all phases)

| Batch | Steps | When | Reviewers |
|---|---|---|---|
| **N-A** | N-1, N-2 | after `fix-realhost-backend` merges | reviewer, security, systems |
| **N-B** | N-3, N-4 | after `fix-realhost-panel` and plan 0017 step 4 merge | reviewer, security, systems, accessibility, footprint, visual review |
| (0015 D) | P2-1, P2-2 | unchanged | as 0015 |
| (0015 E) | P2-3, P2-4 | unchanged | as 0015 |
| R-B | R-1 (research, first), R-2, R-3 | after 0015 E | reviewer, security, footprint |
| R-C | R-4, R-5 | after R-B | reviewer, security, systems, accessibility |
| (0015 F) | P2-5, P2-6 | P2-6 is built together with R-7 | as 0015 |
| R-D | R-6, R-7 | with 0015 F | reviewer, security, systems, accessibility, footprint, visual review |
| (0015 G) | P2-7 | unchanged | as 0015 |
| O-1 | O-0, O-A | after R-D | reviewer, security, footprint |
| O-2 | O-B1, O-B2 | after O-1 | reviewer, security, systems, footprint |
| O-3 | O-C, O-D, O-E | after O-2 | reviewer, security, footprint |
| O-4 | O-UI, FP-R2, X-R2 | last | reviewer, accessibility, footprint, security, visual review |

**X-R2. Docs, after approval and with O-4.** It covers:
- `docs/shielddock.md` (Phase 1 now first, at N-B, including "the maintenance page is not an access control" later with R-5; the rest with O-4);
- the pointer at the top of plan 0015;
- `docs/security.md` S20 to S39;
- `docs/architecture.md` (the Background work row, the scheduler row's new kinds, the footprint lines, only after FP-R2);
- `docs/features.md` (the maintenance row, the proxy security row);
- the roadmap.

Reviewers: `reviewer`, `security`, `footprint`.

## Test plan

- **Unit and fuzz:** every test named in the steps. The fuzz targets are `FuzzTorList`, `FuzzShieldRequestFile`, `FuzzRatePrefix`, `FuzzMaintenanceInput` and `FuzzClassifyAllowlist` (random prefix sets: a list that admits a new address is never "tightens").
- **Race:** `-race -count=2` on `internal/shield`, `internal/alerts` and `internal/notify`, including the concurrent-writes and once-only reverted tests.
- **CI gates:**
  - `BenchmarkGuardOff` (0 allocs);
  - `BenchmarkGuardOn`, core (≤ 5 µs, ≤ 1 alloc);
  - `BenchmarkGuardFull` (provisional ≤ 6 µs, ≤ 2 allocs);
  - the core attack delta (≤ 3 MB);
  - the full attack delta (provisional ≤ 8 MB);
  - `BenchmarkAppNoMaintenance` (0 allocs);
  - `TestNoTimer` and `TestNoNewTimer` across `internal/shield`;
  - `nopkginit` for every new package and embedded table;
  - the `JS_TRACKS` entries.
- **Integration:**
  - the real Caddy: the maintenance swap causes no load, the guard and maintenance order, the edge-resolved admin address, the raw-path refusals;
  - the alerts engine against a fake Telegram (the silent flag) and a webhook receiver; the pre-change alert reaching the channel being deleted;
  - housekeeping running the digest after the M8 tasks, and a restart between the send and the mark.
- **Playwright** (8 projects, axe zero, CSP zero): the N-4 warnings and state lines; the step-up prompt on channel edits; the R-7 and O-UI screens; the maintenance page text.
- **Manual on a 1 GB VPS** (Ubuntu 24.04):
  - Phase 1 now: an allowlist change that triggers each warning; a wider trial list arrives quietly on Telegram, while `access.disable` and a console reset arrive with sound; deleting a Telegram channel first sends "being removed" to that same chat; the next day's digest; `serverdock status` while the server runs.
  - Phase 2: a maintenance page with a kept-open webhook path and the admin let through, and `%2f` in that path refused; `shield off` and `shield unban` from SSH while locked out of an app; FP-R2's scenarios, with `MemAvailable` before and after the full attack.
- **Sentinels:** no notification secret, no client address in a digest or an A alert, and no top-talker address in any log, audit row, bundle or outgoing message.

## Reviews required

- **`reviewer`:** the plan and every batch.
- **`security`** (required): the plan; N-1, N-2, N-3, N-4, R-1, R-2, R-4, R-5, R-6, O-A, O-B2, O-D, O-E, X-R2; ADR 0022 and its exception to ADR 0019.
- **`systems`** (required): the plan; N-1 (the locking), N-2 (housekeeping, marking, restarts), N-3 (the pre-change send and re-check), R-4 (version compare-and-swap; one classifier for the gate and the alert), R-5 (the job, boot, the lazy lift), R-6 (request files), O-B2 (the job, staleness, boot re-parse), FP-R2.
- **`footprint`** (required): the plan and its raises; N-4's JS entry; R-2, R-3, R-7's JS, O-0, O-A, O-B1, O-C, O-UI's JS, FP-R2, X-R2.
- **`accessibility`** (required for UI): N-4, R-5 (the page text), R-7, O-UI.
- **Visual design review** (mockups first, then screenshots): N-4, R-7, O-UI.

## Risks

| # | Risk | Mitigation |
|---|---|---|
| K1 | **JS budget:** about 1 KB left before plan 0017, which needs room too | N-4 has its own measured entry, capped so the total stays under 250 KB after 0017's measured result; `footprint` review and maintainer approval are required (QR2-8); the UI is cut if it does not fit |
| K2 | Admins ignore quiet alerts | Loud is the default; only known-safe items are quiet; the always-loud list; escalation; Needs attention |
| K3 | The digest time drifts with the housekeeping run (24 hours after each run, not a fixed clock time) | It is stated in the UI ("sent with the daily housekeeping run"). A fixed time would need a timer (QR2-4) |
| K4 | The conservative containment (E4) calls a harmless reshuffle of ranges "weakening" | Only effect: one quiet alert and the step-up the allowlist already needs |
| K5 | A hosting-network list blocks legitimate users behind VPNs or cloud desktops | Sensitive paths only, dry-run first, never-block, challenge instead of block, opt-in |
| K6 | The Tor list source changes format or goes away | Strict parse and plausibility checks fail safe; the previous list is kept; stale means fail open with an alert |
| K7 | A's statuses are wrong for an app (200 with an error page) | Admin-set statuses; alert only for sign-ins; dry-run first |
| K8 | The full figures fail on the bench | The fallback table above; features ship without their switch rather than over budget |
| K9 | Two places compute the client address (guard and maintenance) | One resolver from P2-2, shared; a test pins that both call it |
| K10 | **The parallel branch changes** `Engine.raise` and the alerts schema differently from what N-2 assumes | N-A waits for `fix-realhost-backend` to merge; N-2 starts by reading 0012 and records the mapping |
| K11 | Making channel edits `Sensitive` adds a step-up prompt to M8's Settings › Notifications | One prompt per change window, the same as other sensitive settings; covered in N-4's mockup and tests |
| K12 | A broken channel delays its own removal by the 10 s pre-change send | The send is bounded, a failure never blocks the change, and the panel says so |

## Questions for the maintainer

> [!note] Answered 2026-12-11: the maintainer accepted the recommended answer to every question below.

1. **QR2-1:** Keep plan 0015's token and MCP rules for guard writes unchanged, rather than letting tokens make tightening-only changes? Recommended: yes, keep them.
2. **QR2-2:** `sign_in_surge` quiet, since the limiters already throttle? Recommended: yes.
3. **QR2-3:** "Allowlist reverted" as handled (digest only)? Recommended: yes, because it healed itself.
4. **QR2-4:** The digest goes out with the housekeeping run, not at a fixed clock time? Recommended: yes, because it adds no timer.
5. **QR2-5:** The Tor list and top talkers on the control node only at first? Recommended: yes.
6. **QR2-6:** The hosting-list source is chosen after R-1, on licence and size. Recommended: the clouds' own published ranges, if no clearly licensed aggregate exists.
7. **QR2-7:** The proposed figures apply to the full configuration, and 0015's figures stay the core gate? Recommended: yes.
8. **QR2-8 (required before N-B merges):** Approve N-4's own JS entry, at most 1.5 KB and never pushing the total over 250 KB after plan 0017? Recommended: yes, with the cap.
9. **QR2-9:** Loud open ShieldDock alerts appear in the Overview's Needs attention? Recommended: yes.
10. **QR2-10:** Raise the release binary ceiling from 22 MB to 22.5 MB gzip for the embedded protection data and features A to E, applied only after FP-R2 measures it? Recommended: yes. If not, B ships without the hosting list.

## Sources

Searched 2026-12-11; R-1 confirms each one before it is used:
- [Tor Project: Changes to the Tor Exit List Service](https://blog.torproject.org/node/1848) and [check.torproject.org bulk API](https://check.torproject.org/api/bulk): the bulk exit list (`https://check.torproject.org/torbulkexitlist`) gives one address per line; the format is not formally specified, so R-1 fetches and pins it.
- [Google: Verify requests from Google crawlers and fetchers](https://developers.google.com/crawling/docs/crawlers-fetchers/verify-google-requests?hl=en): published JSON range files in CIDR form (file names differ between page versions; R-1 pins the current one).
- **Not checked here:** Bing's range file, `CF-IPCountry` values, Authenticated Origin Pulls details, Telegram's `disable_notification` wording (the Bot API page was too long to read in one fetch; N-2 confirms it), and a hosting-network list's licence. All but the Telegram item are R-1 items.
