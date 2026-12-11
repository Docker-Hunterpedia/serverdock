# Plan 0015 — ShieldDock: abuse and host protection (Phases 1, 2, 3 and 5)

**Status:** APPROVED, Revision 1a (2026-12-08). **Phase 1 (P1-1 to P1-4) built 2026-12-10: see [Revision (as built, Phase 1)](#revision-as-built-phase-1).** Approved by `reviewer`, `security`, `systems` and `footprint`; the maintainer took every recommended answer. `accessibility` reviews each UI step. The Phase 1 steps also need plan 0011 (M8) to take them in.

**Author:** planner (AI) · **Date:** 2026-12-08

**ShieldDock** is the product name for the whole feature: the proxy guard, the JS challenge, the panel allowlist, host checks, the host firewall, SSH hardening and the add-ons. The UI page is "ShieldDock". The CLI verbs stay short (`serverdock firewall|ssh|protect …`); QSEC-12 asks about renaming `protect` to `shield`.

**Roadmap:**
- Phase 1 M8 (plan 0011): alerts.
- Phase 3 "Server security checks": the read-only part moves to M8 (QSEC-1).
- Phase 2 "Cloudflare awareness".
- Phase 5 "Proxy security": rate limits and IP rules move to Phase 2 (QSEC-2); geo, WAF and forward-auth stay in Phase 5.

Decisions are in [ADR 0019](../decisions/0019-abuse-and-host-protection.md). This plan is AI-written and not confirmed by the maintainer.

**Binding inputs:**
- ADR 0016: the unprivileged service; root only through the wrapper; `sudo -u serverdock` for commands that must run as `DATA`'s owner.
- ADR 0011: tripwire 80 MB.
- Plan 0006: `serverdock_app` and its table swap; never `trusted_proxies`; `internal/domaincheck` `IsCloudflare`.
- Plan 0009 (M7a): `internal/checks`, `doctor`, `system.checks`, the port-owner code, `uninstall`, `upgrade`, the CLI cache. Small follow-ups are listed in step X-0.
- `internal/limits`: `Keyed`, `PeerAddr`.
- `internal/api/panelguard.go`: loopback needs both a loopback Host and a loopback peer.
- `cmd/serverdock/admin.go`: `admin reset` takes the data-directory lock, so it needs the server stopped.

## Revision 1 (review round 1)

2026-12-08. Coordinator decisions: C1 to C6. Reviewer findings: R1 to R16. Each change below says where it landed.

| ID | Change | Source | Where |
|---|---|---|---|
| C1 | Change tickets cut. The panel prints the full validated command with flags. Root never reads the database; service state comes from a child run as the `serverdock` uid that prints capped, strict JSON. Root applies only the struct it showed and strips terminal escapes | coordinator | D15, S7, S17, P3-4 |
| C2 | `addons` table and the separate status file cut. One root-written status file, `/var/lib/serverdock-host/status.json`: directory root 0755, file 0644, `O_NOFOLLOW`, temp file then rename, read at request time. Not under `/run/serverdock` | coordinator | D10, D16, data model |
| C3 | `firewall restore-full` and the full-ruleset snapshot cut | coordinator | D13 |
| C4 | `host_check_ack` cut | coordinator | data model |
| C5 | Alternative B shortened to one paragraph | coordinator | Design |
| C6 | Shirudo kept to one line; the feature is named ShieldDock | coordinator, maintainer | Out of scope, title |
| R1 | Admin IP comes from the session's sshd peer or loginctl `RemoteHost`. sudo drops `SSH_CONNECTION`. If unknown, refuse unless `--admin-ip`. Verified in the spike | systems, security | D12, P3-0 |
| R2 | SSH ports also come from the `ssh.socket` listen address. Key locations come from `sshd -T`. The `prohibit-password` rule is fixed. sshd values are enumerated | systems, security | D12, D14 |
| R3 | Unreadable sshd drop-ins give "unknown", never "off" | reviewer, security | D10, P1-1 |
| R4 | Firewall allows Docker bridges and ICMPv6 neighbour discovery. DHCP and WireGuard/Tailscale go into the spike. Rules are `nft -j` JSON built from `netip` values | systems | D12, P3-0, P3-2 |
| R5 | Deadman: confirmed-state files plus one static restore unit that runs at every boot and from the transient timer, with no binary the service can write. One `flock`, revert matched by id. `confirm` refuses from the same session | systems, security | D13, P3-1 |
| R6 | M7a follow-ups: `upgrade` and `uninstall` refuse while armed; state lives outside what `uninstall` deletes; `uninstall` lists host changes and the commands to remove them | systems, reviewer | X-0, ADR |
| R7 | Panel allowlist: no timer (the active list is worked out per request); never the agent listener; `access reset` explained against `admin reset` | systems, footprint | D9, P1-2 |
| R8 | Never-block out-of-sync state shown in the UI | reviewer | D4, P3-5 |
| R9 | Blind is per peer class, cleared only by the admin; the challenge is off while blind; warning when wide ranges are trusted | security | D2, D17, S19 |
| R10 | Exempt paths are exact matches after Caddy's normalisation; the health path is exempt only for the probe's peer | security | D3 |
| R11 | Ban framing: no strikes on `Sec-Fetch-Site: cross-site`; IPv6 grouping with a quota per prefix | security | D5, D6, S18 |
| R12 | CrowdSec LAPI allowlists; apt `signed-by` plus pinning; console enrolment off; what is shared is stated; fail2ban without mail or whois; `remove` removes only what ServerDock added; separate releases; `MemoryMax=` drop-ins; the nft-only path first on 1 GB; access log narrowed | security, footprint | D16, P3-5 to P3-7 |
| R13 | Challenge bound to day, host and /24 or /64; pooled HMAC; auto mode on a fixed threshold with a budgeted state; non-HTML requests only rate-limited | security, footprint | D17 |
| R14 | Footprint gates: an RSS-delta gate in the attack scenario; struct keys and the behaviour of each full map; a CI benchmark gate; the handler left out when empty; panel-off cost; cumulative and transitive limits in the plugin gate; security review on plugin bumps | footprint | D7, D8, D18, Footprint budget |
| R15 | Threat entries S17, S18 and S19 added | security | Security notes |
| R16 | Plan 0002:95 renumbered (passkeys ADR is now 0020); QSEC-1 and QSEC-2 added; X-2 stays after plan 0009 step 14 | reviewer | plan 0002, Questions, X-2 |

### Revision 1a (fixes after approval, applied in place)

All four reviewers approved Revision 1. These small fixes were applied in place, with no new review round.

| ID | Fix | Where |
|---|---|---|
| 1a-1 | The ADR now matches D8: the first rule added and the last rule removed each cost one load | ADR decision 1 |
| 1a-2 | A "rule" means stored admin configuration only. Bans, auto challenge, blind and expiries never add or remove the handler | D8, P2-1 |
| 1a-3 | Restore unit: no `RemainAfterExit=yes`; `firewall.json` starts with an idempotent `add table`; the first `apply` writes `active/` before arming the timer | D13, P3-1 |
| 1a-4 | `confirm` order: stop the timer, wait for the restore unit, re-check the marker under the lock; "already reverted" if it is gone | D13, P3-1 |
| 1a-5 | The "allowlist reverted" alert is raised on the next request or in housekeeping | D11 |
| 1a-6 | S18 notes that `Sec-Fetch-Site` can be forged | S18 |
| 1a-7 | A /48 that reaches its quota is banned whole | D5, P2-3 |
| 1a-8 | The challenge exclude list uses D3's cleaned path | D17, P2-5 |
| 1a-9 | No `cscli allowlists` means `protect install crowdsec` refuses | D16, P3-0, P3-7 |
| 1a-10 | Auto-mode buckets rotate lazily | D17, P2-5 |
| 1a-11 | P3-0 gates P3-6 and P3-7 | P3-0, P3-6, P3-7, Batching |

## Revision (as built, Phase 1)

2026-12-10, ShieldDock track of the Phase 1 completion (branch `p1-shield`). P1-1 to P1-4 are built. Phases 2, 3 and 5, X-0, X-2 and the rest of X-1 are not started.

### What is built

| Step | Built | Where |
|---|---|---|
| P1-1 Host checks | Service side: SSH password sign-in from `sshd_config` and its includes (first value wins; an unreadable file, a `Match` block that sets a deciding key, `AuthenticationMethods` or an unknown value gives "unknown"), updates (update-notifier, `20auto-upgrades`), public TCP listeners from `/proc/net/tcp{,6}` against the expected ports (22, 80, 443, ServerDock's listeners, services' public ports), the firewall from the status file. 60 s lazy cache. `doctor` adds `ssh-password` (`sshd -T`) and `host-firewall` (ufw, firewalld) and, as root, writes the `checks` part of `/var/lib/serverdock-host/status.json` | `internal/checks/hostsec.go`, `hoststatus.go`, `hostsec_doctor.go`; `internal/shield/hostchecks.go`; `cmd/serverdock/checkscmd.go` |
| P1-2 Panel allowlist | As D9, with the deviations below | `internal/shield/access.go`, `actions.go`; `internal/api` (`Config.Access`, `Actor.WithPeer`); `cmd/serverdock/shieldwiring.go` (`serverdock access reset`) |
| P1-3 Alert sources | Episodes (open once, close after a quiet hour, measured lazily), sources: host check, sign-in surge (50 in 10 minutes, a lazy ring of ten one-minute buckets), allowlist reverted, allowlist reset. Each opening and closing is an audit pair (`shield.alert_opened`, `shield.alert_closed`, actor system) | `internal/shield/episodes.go` |
| P1-4 UI | Overview "ShieldDock" card (each check with a word, a symbol, its source and age, a docs link; the allowlist state; open alerts) and a ShieldDock page (host checks; Panel IP allowlist: state, your address, set up or change with step-up, the trial box with "Keep the new list", Turn off, the console reset command). A "ShieldDock" item in the main navigation | `web/src/lib/shield.ts`, `web/src/routes/(shell)/shield/+page.svelte`, `web/src/routes/(shell)/+page.svelte` |

Docs: [docs/shielddock.md](../shielddock.md) (the target of every docs link) and a "ShieldDock Phase 1 surface" table in [security-evidence.md](../security-evidence.md). Roadmap: the Phase 1 ShieldDock line, Phase 3's "Server security checks" ticked as moved (QSEC-1), new Phase 2 and Phase 3 ShieldDock lines, Phase 5 "Proxy security" narrowed (QSEC-2). This is the roadmap part of X-1; `features.md` and the roadmap diagram are not changed.

### Decisions taken

| # | Decision | Why |
|---|---|---|
| B1 | **No migration.** The allowlist (`meta.panel_access`, with each entry's label and time) and the open episodes (`meta.shield_episodes`) are JSON in meta rows instead of the `panel_access` and `alert_episodes` tables | Both are small and bounded (64 entries, 64 episodes); it keeps this track free of a shared migration number |
| B2 | **No `system.host_checks` action.** `shield.status` carries the checks, the allowlist summary and the open alerts in one read | One request for the Overview card; the plan's two reads would answer the same question twice |
| B3 | **`access.get` is session-only** (admin scope), not a read for tokens and MCP | It carries the requester's address and the allowed ranges, which an AI client has no need to see (rule: nothing an AI provider does not need) |
| B4 | **The trial window is 5 minutes, fixed.** D9 left the length open | Long enough to open the panel from the new address and confirm; short enough that a mistake heals itself quickly |
| B5 | **A requester on loopback may set any list,** and loopback may confirm | Loopback always passes (D9), so it cannot lock itself out; an admin on an SSH tunnel must be able to set a list for others |
| B6 | **`access.disable` applies at once,** with no trial | Removing a restriction cannot lock anyone out |
| B7 | **The allowlist wraps every control-plane route, `/healthz` included** | One rule, no path list to get wrong; the local health probe comes over loopback |
| B8 | **Episodes are delivered nowhere yet.** `shield.Notifier` is nil until M8's channels exist (plan 0011 left notifications unbuilt); episodes show on the Overview and in the audit log | Building delivery here would duplicate M8. **Superseded at integration (2026-12-10):** the Notifier now sends each opening episode once through M8's channels, and a closing episode resolves the alert |
| B9 | **The "allowlist reverted" alert is raised on the first panel request after the deadline only.** M7b's daily housekeeping is another track's; the hook to call from it is `Access.Allowed` (any request) or a sweep, to be wired when housekeeping lands | D11 says "whichever comes first"; until housekeeping exists the request path is the only one |
| B10 | **The host checks' alert source observes a check when somebody reads `shield.status`** (that is when the 60 s cache refreshes); unknown neither opens nor closes an episode | No timer (D10, D11) |
| B11 | **`doctor` answers SSH from `sshd -T` only when it runs; otherwise from the files and says so.** Only an `sshd -T` answer reaches the status file. In the panel, the service's live reading of the files wins; the doctor's answer is used, with its time, when the service gets "unknown" | A live reading is fresher; the doctor's answer covers what the service cannot read |
| B12 | **The firewall check is "warning" only when no firewall manager is active and unexpected ports listen.** No ufw or firewalld on its own is OK | A default VPS with only SSH, 80 and 443 open is fine; a warning there would be noise |
| B13 | **The ShieldDock screens were built from the v2 components without a mockup of their own** (the approved panel v2 mockups have no ShieldDock screen) | The track works without the maintainer; the visual review against a mockup is a maintainer item below |
| B14 | **Signed webhook deliveries pass the panel allowlist on their signature** (integration fix round, 2026-12-10). Exempt only a `POST` whose path is exactly `/api/v1/hooks/github` or `/api/v1/hooks/<24 lowercase hex>` (no further segment, no escaping, `//` or `..`), on a server that serves the hook routes; never the GitHub manifest callback or any other path. The delivery's sender address is recorded as `sender_ip` in its audit row. A setting, "webhooks must also pass the allowlist" (`access.set_hooks`, fresh 2FA, session only; off by default; `meta.panel_access_hooks_strict`), judges deliveries like every other request. `access.get` reports it as `hooks_strict`. Tests: `TestSignedWebhooksPassTheAllowlist`, `TestWebhookSenderIPIsAudited` | GitHub sends from addresses an allowlist cannot name, and the signature already authenticates the delivery; B7's "one rule" otherwise breaks push-to-deploy for anyone who turns the allowlist on |

### Tests run (2026-12-10, this Mac)

- `go test ./internal/shield ./internal/checks ./internal/api ./internal/actions ./internal/domaincheck ./internal/limits`: pass; `-race -count=2` on `internal/shield`: pass. Fuzz `FuzzSSHDConfig` 15 s and `FuzzStatusFile` 10 s: no failure.
- `go test ./cmd/serverdock`: the new tests pass (`TestAccessResetDirectWhenUnlocked`, `TestAccessResetFileWhenServerRuns`, `TestAccessResetAsRootPrintsSudoCommand`, `TestDoctorWritesHostStatusOnlyAsRoot`); the nine failures are the known macOS ones and fail on `main` too.
- `BenchmarkAccessOff`: 1.7 ns/op, 0 B/op, 0 allocs/op.
- Playwright, the eight projects, `web/e2e/shield.spec.ts` with `shell`, `overview` and `server-checks` (updated for the new navigation item and card): 623 passed, 105 skipped by design, 0 failed. Local runs need their own `TMPDIR`: another checkout's Playwright teardown (`sweepLeftovers`) kills every `sdpw-` server under the shared temporary directory.
- `go test ./internal/...`: only the known macOS failure (`TestCreateRefusesBindPropagationOtherThanRprivate`). `TestNoPackageLevelWorkInNewPackages` now also covers `internal/shield`.
- Web: `npm run check` clean; JS total 193.5 KB gzip (main 186.5 KB, +7.0 KB): `web/scripts/size-limits.mjs` raises the baseline by that, with the reason.

### Footprint

No new goroutine, timer or ticker (`TestNoTimer`, `TestNoNewTimer`). Off, the allowlist is one atomic load per panel request (0 allocs). The host checks read a few small files at most once a minute, only when somebody looks. Memory: at most 64 allowlist entries and 64 episodes, an 80-byte surge ring. The idle RSS was not measured on Linux (S2): a `footprint` item.

### Maintainer items

- `reviewer`, `security` (required for P1-2), `systems` (required for P1-2 and P1-3), `accessibility` (required for P1-4) and `footprint` (the +7.0 KB JS raise) reviews of this revision.
- A visual review of the ShieldDock page and card against the panel v2 style (no mockup existed, B13), and the manual screen-reader pass.
- On a real Ubuntu host: `sudo serverdock doctor` writes the status file and the panel shows the firewall and the `sshd -T` answer; a real lockout and `access reset` with the server running.
- S2 idle RSS on Linux with this build.

## Maintainer decisions (2026-12-08)

1. **Enforce on the host too,** only through root CLI commands, each with a deadman; the SSH port and admin IP always allowed; coexist with Docker; off by default.
2. **Proxy protection:** our own handlers, gated plugins, and CrowdSec opt-in.
3. **Panel IP allowlist in M8,** with a console reset and confirm-or-revert.
4. **Also in scope:**
   - (a) fail2ban and CrowdSec as managed add-ons;
   - (b) a per-app JS challenge;
   - (c) SSH changes started from the panel, without the service gaining root.
5. **The feature is named ShieldDock.**

## Goal

1. **M8:** the host's security state is shown on the Overview and in `doctor`, with one alert per episode, and an admin can limit the panel to chosen IPs without a permanent lockout.
2. **Phase 2:** per-app protection that is honest about CDNs: headers, probe packs, rate limit, allow and deny lists, timed bans, never-block, dry-run counters, and the JS challenge.
3. **Phase 3:**
   - a host firewall and SSH hardening, each with a deadman;
   - fail2ban and CrowdSec add-ons;
   - all of it without the service gaining root.
4. **Footprint:** with everything off, idle RSS and CPU are unchanged within noise. Each feature has a gated budget.

## Out of scope

- Shirudo (kernel eBPF or TPM protection).
- Changing the SSH port.
- Managing ufw or firewalld: ShieldDock detects them and stays off.
- Filtering ports that unmanaged containers publish (reported only, QSEC-5).
- CAPTCHAs.
- Bot fingerprinting.
- Geo rules, WAF and forward-auth before Phase 5.
- Remote agents' hosts.
- **M7a changes, except the follow-ups in X-0.**

## Decisions

| # | Decision |
|---|---|
| D1 | **Split:**<br>• **M8:** host checks, alert sources, panel allowlist.<br>• **Phase 2:** the guard, CDN awareness, the plugin gate, the JS challenge.<br>• **Phase 3:** firewall, SSH hardening, add-ons. CrowdSec moves here from "Phase 5?" (QSEC-9).<br>• **Phase 5:** geo, WAF, forward-auth. |
| D2 | **Client IP and blind.**<br>• The key is the direct peer, unless the route names an edge: Cloudflare (peer in `IsCloudflare`, then `CF-Connecting-IP`), or custom CIDRs plus a header (the right-most address that is not trusted).<br>• **Peer classes:** direct, and edge (Cloudflare or configured ranges). An app becomes **blind** for the edge class when more than 50 % of its last 256 requests came from Cloudflare peers and no edge is set. Then only edge-class peers go unenforced; direct peers are still enforced.<br>• Blind stays until the admin configures the edge or clears it. Traffic dropping does not clear it, so an attacker cannot toggle it.<br>• Custom edges are refused when forgeable: a header with no CIDR, or a CIDR wider than /16 (IPv4) or /32 (IPv6).<br>• A warning is shown for any public CIDR wider than /24: "anyone renting an address here can forge client IPs".<br>• The panel uses the same peer classes. |
| D3 | **Evaluation order, pinned by a test:**<br>1. exempt paths;<br>2. peer class (blind);<br>3. never-block;<br>4. deny;<br>5. allow, if set;<br>6. active ban;<br>7. JS challenge;<br>8. probe pack;<br>9. rate limit;<br>10. response headers.<br>**Exempt paths** are exact matches on the path after the same cleaning and decoding Caddy applies before forwarding (the path the upstream receives): ACME HTTP-01, `/.well-known/serverdock/*`, and the app's health path **only when the peer is the probe's own address** (loopback or the host's addresses). |
| D4 | **Allow and Never-block are separate.** Allow means only these addresses may reach the app. Never-block exempts an address from bans, the rate limit, packs, the challenge, and add-on bans.<br>• The never-block list is pushed to fail2ban's `ignoreip` and to a CrowdSec LAPI allowlist by `sudo serverdock protect configure`.<br>• The status file records a hash of the pushed list. When it differs from the current list, the UI says "out of sync: run `sudo serverdock protect configure`". |
| D5 | **Bans.**<br>• 15 minutes, doubling to at most 24 h. Key: `struct{app uint32; p netip.Prefix}`. IPv4 /32, IPv6 /64. When 4 /64s in one /56 are banned within an hour, the /56 is banned instead.<br>• At most 4096 entries, at most 64 per /48 (the quota). **A /48 that reaches its quota is banned whole** (one entry replaces its 64), so it does not fail open.<br>• **Full:** no new ban (fail open), counted and alerted. An active ban is never evicted. Expiry is checked on lookup. |
| D6 | **Packs.**<br>• Literal paths, prefixes and suffixes, no regex. Off by default; 24 h of dry-run when turned on.<br>• A hit answers 404 and adds a strike. 10 strikes in 10 minutes means a ban.<br>• **No strike when `Sec-Fetch-Site: cross-site`**, so a hostile page cannot get its visitors banned.<br>• The strike map holds 8192 keys; when full, strikes are not counted (counted as "strike table full"). |
| D7 | **Rate limit.**<br>• Built on `internal/limits.Keyed`, generalised to a comparable struct key `struct{app uint32; ip netip.Addr}` (IPv6 /64), with no string building per request.<br>• One map of 8192 keys. **Full:** idle buckets are evicted first, then the oldest unblocked one; if every bucket is blocked, an untracked key **passes** (fail open, the `BlockedIfTracked` rule) and "rate table full" is counted.<br>• Default when on: 600 per minute, burst 100. Answers 429 with `Retry-After`. |
| D8 | **Tables, not reloads.**<br>• Guard rules ride in `proxy_apply` as a table swap.<br>• **When no app has a rule, the guard handler is left out of the route entirely.** Adding the first rule, or removing the last, is one Caddy load (a config-hash input). Every other change is a swap (`TestGuardChangeCausesNoLoad`).<br>• **A "rule" is stored admin configuration only:** the `app_guard` and `guard_lists` rows an admin saves. A ban, the auto challenge turning on, blind, or a list entry reaching `expires_at` never adds or removes the handler.<br>• Counters are atomic and reset at restart (the UI says so). |
| D9 | **Panel allowlist (M8).** Control-plane middleware on panel hosts only, **never the agent listener** (its own TLS listener, ADR 0009).<br>• **Rules:** at most 64 CIDRs. Loopback (both-loopback rule) always passes. No CDN ranges in the list. Enabling requires the requester's direct peer to be on the new list.<br>• **No timer.** State in `meta.panel_access`: `{active, pending, deadline}`. Each request works out the effective list: pending while `now < deadline`, otherwise active. `access.confirm`, from an address the pending list allows, promotes pending to active. Boot drops any pending state.<br>• **Cost:** off costs one atomic load per request. An unreadable state means deny, except loopback.<br>• **Console reset:** `sudo -u serverdock serverdock access reset --data /var/lib/serverdock` (as root it prints that command).<br>• **Unlike `admin reset`, it does not need the server stopped**, so apps stay up. If the data-directory lock is free, it writes the database directly under the lock. If a server holds the lock, it writes `DATA/run/access-reset` (0600). The server checks for that file on a **denied** request (at most once per second), clears the list, deletes the file and writes an audit row. |
| D10 | **Host checks (M8).**<br>• **In the service:** listening ports (`/proc/net/tcp{,6}`), updates (`/var/lib/update-notifier/updates-available`, `20auto-upgrades`), SSH password login from `sshd_config` and `sshd_config.d`. **An unreadable file (for example cloud-init's 0600 drop-in) or a `Match` block gives "unknown", never "off".**<br>• **In `doctor` (root):** `sshd -T`, `nft list ruleset`, ufw and firewalld state, port owners. `doctor` writes the `checks` part of `/var/lib/serverdock-host/status.json` (C2): at most 8 KiB, strict JSON, no secrets, with its time.<br>• The service reads the status file at request time and caches it for 60 s. There is no timer. |
| D11 | **Alerts once per episode** (M8 engine).<br>• An episode opens on a bad transition and closes after 1 h of good: one alert on open, one on close.<br>• Sources: host check turned bad; sign-in failure surge (≥ 50 in 10 minutes); allowlist reverted or reset; and later deadman revert, ban storm, blind started, ban, rate or strike table full, guard internal errors, add-on unit stopped, never-block out of sync.<br>• Checked on events and on M7b's daily housekeeping run. No new timer. The "allowlist reverted" alert is raised on the first panel request after the deadline or in housekeeping, whichever comes first. |
| D12 | **Host firewall (Phase 3):** `sudo serverdock firewall plan|apply|confirm|revert|off|status`.<br>• **Table:** one nftables table, `inet serverdock`, generated as **`nft -j` JSON from parsed `netip.Addr`/`netip.Prefix` and port integers**. The input hook policy is accept, and the table ends in a drop.<br>• **Allowed:** established and related; `lo`; **`docker0` and `br-*`**; ICMP and **ICMPv6 neighbour discovery and router advertisements (types 133–137)**; DHCPv4 and DHCPv6 client replies; detected tunnel interfaces (`wg*`, `tailscale0`; shown, removable with `--no-iface`); **the SSH ports**; **the admin's IP**; 80 and 443; `--agent-listen`; the app public ports; `--allow` extras. SSH new connections are limited per source with an nft meter.<br>• **SSH ports** come from sshd's listeners (M7a's port-owner code) plus the `ssh.socket` `Listen` addresses (socket activation, Ubuntu 22.10 and later).<br>• **Admin IP:** the invoking process's audit session (`/proc/self/sessionid`), then loginctl's `RemoteHost`, then the parent chain to the `sshd` session process and its TCP peer. If none is found (web terminal, console), refuse unless `--admin-ip <addr>`.<br>• **App ports and the never-block list:** from `serverdock host-inputs --json`, run as the `serverdock` uid with no capabilities (C1). It prints at most 64 KiB, is decoded strictly (`DisallowUnknownFields`), and every port must be in 1024–65535.<br>• Refused while ufw or firewalld is active. `off` deletes `inet serverdock` and nothing else.<br>• Every external command runs as an argv array, never through a shell. |
| D13 | **Deadman (firewall, sshd, add-on jails).**<br>• **State lives under `/var/lib/serverdock-host/`** (root 0755; `active/` and `pending/` are 0700). It is outside what `uninstall` deletes (X-0).<br>• **`active/`** holds the confirmed state: `firewall.json` (a document that starts with an idempotent `add table inet serverdock`, then deletes it, then recreates it if the firewall is on, so it never fails on a missing table) and `00-serverdock.conf` (empty when SSH hardening is off).<br>• **One static unit,** `serverdock-host-restore.service` (oneshot, root, installed and enabled at the first `apply`; **no `RemainAfterExit=yes`**, so every `systemctl start` runs it again). Fixed argv only:<br>  `nft -j -f /var/lib/serverdock-host/active/firewall.json`<br>  `install -m 0644 …/active/00-serverdock.conf /etc/ssh/sshd_config.d/00-serverdock.conf`<br>  `systemctl reload ssh.service` (failure ignored)<br>  `rm -f …/pending/current`<br>  It runs `Before=network-pre.target ssh.service` at every boot: confirmed rules persist across reboots, and pending changes are reverted. **It never runs the binary that the service can write.**<br>• **`apply`:**<br>  1. take `flock` on `/var/lib/serverdock-host/lock` (one pending change at a time, all areas);<br>  2. on the first `apply`, write the `active/` files for today's state (firewall off, empty drop-in) before anything else, so the restore unit always has something to restore; then write `pending/current` (id, area, deadline, the applying session id);<br>  3. arm `systemd-run --on-active=<N>s --unit=serverdock-deadman-<id> systemctl start serverdock-host-restore.service`;<br>  4. only then apply the change live;<br>  5. print "open a NEW SSH session and run `sudo serverdock <area> confirm`".<br>  If arming fails, nothing is applied.<br>• **`confirm`:** needs the matching id, and **refuses when its login session (audit session id or sshd session pid) equals the applying one**. Order:<br>  1. stop `serverdock-deadman-<id>`;<br>  2. wait until `serverdock-host-restore.service` is inactive;<br>  3. take the lock and re-check `pending/current`. If it is gone, the change was already reverted: say "already reverted" and write nothing to `active/`;<br>  4. otherwise write the new `active/` files (temp file then rename) and remove the marker.<br>  A timer that fires late only restores the confirmed state, so it is harmless.<br>• N defaults to 120 s (30–600). |
| D14 | **SSH hardening (Phase 3):** `sudo serverdock ssh plan|apply|confirm|revert|off|status`.<br>• Writes `00-serverdock.conf`. The first value wins over cloud-init's `50-…`.<br>• **Enumerated values only:** `PasswordAuthentication no`, `KbdInteractiveAuthentication no`, `MaxAuthTries` 3–6, `PermitRootLogin` `prohibit-password` (only set when it is currently `yes`; never loosens `no`) or `no` (refused when the admin's own session is root). `PerSourcePenalties` only if `sshd -T` accepts it (OpenSSH 9.8+; Ubuntu 24.04 has 9.6p1, so it is not available there unless backported, unverified).<br>• **Refused unless:**<br>  – the running sshd includes `sshd_config.d`;<br>  – `sshd -T -C user=<u>,addr=<ip>,host=<h>` names the key locations (`authorizedkeysfile`, `authorizedkeyscommand`);<br>  – **the admin's current session was accepted by public key** (the journal line "Accepted publickey" for that sshd session pid);<br>  – `sshd -t` passes.<br>• Reload, never restart. `sshd -T` is checked after the reload. |
| D15 | **Host changes started in the panel: a printed command.**<br>• The panel builds the change in a form (2FA step-up, audited as `host.command_prepared`), validates it with the same parser the CLI uses, and shows one full command to copy, for example `sudo serverdock firewall apply --allow 8443/tcp --admin-ip 203.0.113.7`.<br>• Root parses its own flags. Anything taken from service state comes from the `host-inputs` child (D12).<br>• Root prints the parsed plan with terminal control characters stripped (C0, C1, ESC and DEL become `?`), asks y/N on `/dev/tty`, and applies only the struct it printed. It never re-reads anything.<br>• The panel reads the outcome from the status file. |
| D16 | **Add-ons (Phase 3):** `sudo serverdock protect install|configure|status|remove fail2ban|crowdsec`.<br>• **On a host under 2 GiB,** it first offers the nft-only path (the firewall's SSH meter plus the guard), then asks for `--yes-low-memory`.<br>• **fail2ban:** from the distro. The `sshd` jail, systemd backend, nftables banaction in its own table, `ignoreip` from never-block plus the admin IP. **No mail or whois actions.** A `MemoryMax=` drop-in (the value comes from the spike).<br>• **CrowdSec:**<br>  – the agent plus `crowdsec-firewall-bouncer-nftables` from CrowdSec's repository;<br>  – the key ships in our signed release and is used with `signed-by=/etc/apt/keyrings/crowdsec.asc`;<br>  – `/etc/apt/preferences.d/serverdock-crowdsec` pins that origin to `crowdsec*` packages only (everything else at −1);<br>  – console enrolment stays off;<br>  – never-block goes in as a **LAPI allowlist** (`cscli allowlists`; the version that has it is confirmed in the spike). **If the installed CrowdSec has no `cscli allowlists`, `protect install crowdsec` refuses;**<br>  – a `MemoryMax=` drop-in for each unit.<br>  – **What is shared:** by default the agent sends signals (attacking IP, scenario, time) to CrowdSec's central API in exchange for the community blocklist. The command says so; `--no-share` turns sharing off and the community list with it.<br>• **Access log (only with CrowdSec):** JSON to `DATA/logs/access.log`, rotated at 10 MB × 2. It records **only 4xx and 5xx responses and challenge failures**, **strips query strings**, and **never logs panel hosts**.<br>• The Caddy bouncer module only if it passes D18.<br>• **`remove`** deletes only the packages ServerDock installed (recorded in the status file), plus the repository, key, pin, drop-ins and allowlist.<br>• **fail2ban and CrowdSec ship in separate releases**, each gated on the spike's measurements.<br>• The ShieldDock page shows each unit's `memory.current`, read when the page asks for it. |
| D17 | **JS challenge (Phase 2), per app: off, on or auto.** **Off while the app is blind.**<br>• **Auto:** turns on when the app's requests pass a fixed 50 per second (configurable) over a 10 s window, and stays on for 30 minutes after the rate drops below it. State: a ring of 10 one-second counters per app (100 apps × 80 B = 8 KB); no hidden history. The buckets rotate lazily on each request, with no ticker. One alert per episode.<br>• **Page:** inline script with a CSP hash, a SHA-256 proof-of-work of about 0.3 s, posted to `/.well-known/serverdock/challenge`. The seed is an HMAC of the 5-minute bucket, host and client prefix; verification is stateless, and posts are rate-limited per IP.<br>• **Cookie:** `__Host-sd_pass` = HMAC(key, UTC day ‖ host ‖ client /24 or /64), using the **resolved** client IP. Secure, HttpOnly, SameSite=Lax. Today's and yesterday's values are accepted.<br>• **HMAC cost:** keyed states from a `sync.Pool`, with the key schedule computed once.<br>• **Key:** `DATA/keys/challenge.key`, 32 bytes, a secret path.<br>• **Exempt:** the exclude list (default `/api/`, `/webhook`, `/hooks/`, `/.well-known/`), matched against **the same cleaned path as D3**; D3's exempt paths; never-block. **Non-HTML requests are never challenged, only rate-limited.**<br>• Never on panel hosts or plain-HTTP ports.<br>• Accessible: a `<noscript>` text, a live status, reduced motion. |
| D18 | **Plugin gate** (CI script, research note `09-proxy-plugins.md`):<br>• licence;<br>• **server binary** gzip delta at most 1 MB per module and **2 MB for all plugins together**;<br>• at most 10 new modules in `go mod graph`;<br>• `GODEBUG=inittrace=1` at most 100 KB;<br>• **S2 run with the module compiled in but not configured**: goroutines and RSS equal to the baseline (within noise);<br>• a network-denied test;<br>• govulncheck clean, and an upstream commit within 12 months.<br>Dependabot bumps of a plugin are labelled `security-review` and never auto-merged. |

## Design

### Data model

- **M8:** `panel_access` (cidr, label, created_by, created_at); `meta.panel_access` (active, pending, deadline as JSON); `alert_episodes` (source, key, opened_at, closed_at, last_sent).
- **Phase 2:** `app_guard` (service_id, headers, packs, rate, challenge mode, exclude paths, edge kind, CIDRs, header, blind_cleared_at); `guard_lists` (scope, kind allow|deny|never, cidr, label, expires_at). Bans live in memory only.
- **Phase 3:** none in the database. Host state is only in `/var/lib/serverdock-host/` (C2).

### Actions

- **Reads (scope `read`):** `system.host_checks`, `access.get`, `guard.get`, `guard.stats` (IPs for admins only), `shield.status`.
- **Admin with 2FA step-up:** `access.set` (writes pending), `access.confirm`, `access.disable`, `guard.set`, `guard.lists_set`, `guard.unban`, `guard.clear_blind`, `host.command_prepare` (returns the command text only).
- **Never allowed for API tokens or MCP:** the `access.*` writes, the list writes, `host.command_prepare`.

### UI (mockups and screenshot review first)

- **Overview:** a "ShieldDock" card with each check as a word plus a symbol, its age and a docs link.
- **ShieldDock › Panel access:** the list; "add my IP"; a pending banner with the deadline and a Confirm button (it re-checks on the next request, with no client timer beyond the countdown); the blind refusal; the console reset command.
- **Service › ShieldDock** (Phase 2): toggles; edge setting; blind banner with "Clear"; per-rule hits and would-block counts; bans; challenge settings.
- **ShieldDock › Host** (Phase 3): firewall, SSH and add-on status; "prepare command"; memory per add-on; the 1 GB warning; never-block out of sync.

### Agent ↔ control plane

No new op. `proxy_apply` gains the guard table (validated again in the agent). `guard.stats` is one local read.

### Alternative B (not chosen, QSEC-3)

A root-owned, socket-activated helper with a fixed list of typed actions, called by the service after a 2FA step-up and audited. Rejected because:
- it adds a root process that parses service input;
- a compromised service (root-equivalent through Docker anyway) could drive every listed action;
- it still cannot prove that a new SSH login works, so SSH changes would need an SSH confirmation regardless.

If chosen, it needs its own threat-model section and a new `security` and `systems` round.

## Footprint budget

Judged against the bench at each phase start: S2 against M8's target (≤ 74 MB), tripwire 80, ceiling 200.

| Feature | Off | On, idle | Worst case (gated) | Idle CPU | Binary gzip |
|---|---|---|---|---|---|
| Host checks (M8) | 0 | < 10 KB cached | — | 0, no timer | +0.1 MB |
| Panel allowlist (M8) | one atomic load per request | < 16 KB | — | 0, **no timer** | +0.05 MB |
| Alert sources (M8) | 0 | SQLite rows | — | 0 | ~0 |
| Guard (P2) | **0: handler not in the route** | ≤ 0.5 MB | **gate: VmRSS delta ≤ 3 MB after the "attack" scenario** (100k distinct IPv4 plus 100k /64s; maps: rate 8192, strikes 8192, bans 4096, 256-entry CDN rings) | 0; **CI benchmark gate:** off path 0 allocs/op; on path ≤ 5 µs and ≤ 1 alloc/op, with realistic headers | ≤ +0.3 MB |
| JS challenge (P2) | 0 | 8 KB auto-mode rings | page ≤ 8 KB | HMAC ~1 µs, pooled | ≤ +0.05 MB |
| Plugins (P2) | must equal the S2 baseline | measured | measured | 0 | ≤ 1 MB each, ≤ 2 MB total |
| Firewall, SSH (P3) | 0 in the service | 0 | — | 0; one transient systemd timer per deadman window | +0.2 MB |
| Access log (P3, CrowdSec only) | 0 | 0 | 20 MB of disk; 4xx/5xx only | small | ~0 |
| **fail2ban (P3)** | **0** | **outside our process: 30 MB or more**, measured in P3-0, capped by `MemoryMax=` | — | its own | 0 |
| **CrowdSec (P3)** | **0** | **outside our process: ~100 MB** plus the bouncer, measured in P3-0, capped | — | its own | bouncer ≤ 1 MB if it passes the gate |

**Raises idle RAM?** No, for ServerDock with features off; at most +0.5 MB when on and idle; at most +3 MB under attack (a gate). **Yes, for add-ons:** CrowdSec alone is more than ServerDock's whole S2 (about 57 MB). This is why add-ons are opt-in, offered after the nft-only path on small hosts, confirmed below 2 GiB, and memory-capped.

## Security notes

These entries go into `docs/security.md` in step X-2.

| # | Threat | Mitigation | Phase |
|---|---|---|---|
| S1 | Forged client IP | Peer only by default; edge headers only from peers in the configured CIDRs; right-most untrusted address; forgeable configs refused; wide public ranges warned (D2) | P2 |
| S2 | CDN makes everyone look the same | Peer classes; blind (D2) | P1, P2 |
| S3 | Panel lockout | Loopback; the requester's IP required; per-request pending deadline; boot revert; console reset (D9) | P1 |
| S4 | SSH or host lockout | Deadman armed first; restore unit at boot; the SSH ports (incl. `ssh.socket`) and admin IP always allowed; publickey session check; `sshd -t`; reload only; confirm from another session (D12–D14) | P3 |
| S5 | Ban table exhaustion | /64 and /56 grouping; 64-per-/48 quota; active bans never evicted; full table fails open with an alert (D5) | P2 |
| S6 | CPU exhaustion through the guard | No regex; struct keys; benchmark gate | P2 |
| S7 | A compromised service steers root | No root listener; root never reads the database; the child runs as the `serverdock` uid with no capabilities and prints capped, strict JSON; root applies only the struct it showed; never removes the SSH or admin rule (D12, D15) | P3 |
| S8 | Panel-printed command social engineering | The command is only text; root shows the parsed plan before asking; the audit row is `host.command_prepared` | P3 |
| S9 | Supply chain: plugins, apt | D18 with security review on bumps; CrowdSec key in our signed release; `signed-by` plus pinning to `crowdsec*` | P2, P3 |
| S10 | Challenge cookie shared or replayed | Bound to day, host and /24 or /64; key file rotation | P2 |
| S11 | Challenge endpoint abuse | Stateless check; one hash; per-IP limit on posts | P2 |
| S12 | Alert flooding or injection | One per episode; escaped, capped fields | P1 |
| S13 | Secrets (bouncer key, challenge key) | Secretbox or a secret path; sentinels; never sent to AI | P2, P3 |
| S14 | Docker-published ports bypass input rules | Reported (QSEC-5) | P3 |
| S15 | sshd drop-in overridden | `00-` prefix; `sshd -T` after reload; `doctor` drift | P3 |
| S16 | Community list blocks shared or CGNAT users | LAPI allowlist from never-block; dry-run first; what is shared is stated | P3 |
| **S17** | **Root reads hostile files** (status file, `active/`, the child's output, `ssh.socket` and `/proc` values) | Root-owned 0755/0700 directories, `Lstat` and `O_NOFOLLOW`, temp file then rename, size caps, strict JSON, `netip` parsing; the child's output treated as hostile; terminal escapes stripped; fuzz tests | P1, P3 |
| **S18** | **Ban framing** (getting innocent visitors banned) | No strikes on `Sec-Fetch-Site: cross-site`; TCP peers cannot be spoofed; never-block; timed bans; unban. **Accepted:** a scanner can forge `Sec-Fetch-Site: cross-site` to avoid strikes, but packs still answer 404 and the rate limit still applies | P2 |
| **S19** | **Forced blind** (an attacker routes through their own Cloudflare zone so the app turns blind) | Blind covers only the edge peer class; direct peers stay enforced; entering blind alerts; only the admin clears it; the challenge is off only for that class | P2 |

**Attack surface increases:**
- **P2:** edge headers and the challenge POST in the request path.
- **P3:** root parsing the child's JSON and its own files; new apt sources; one static root unit.

**No privileges are added to the service.**

## Lockout and false-positive guardrails

- Loopback and the SSH tunnel always reach the panel; `access reset` works with the server running.
- Every remote-dangerous change has a deadman. Confirmation must come from the new state and a different session. Every boot restores the confirmed state.
- The SSH ports and the admin IP are always allowed. An unknown admin IP refuses unless `--admin-ip` is given.
- SSH hardening refuses unless the current session logged in with a key.
- Never-block wins over deny, bans, packs, the challenge and add-on bans. Its out-of-sync state is shown.
- Packs are off by default and start with 24 h of dry-run. Bans are timed. Cross-site requests never add strikes.
- Exempt paths match exactly. Blind only covers its peer class.
- App enforcement fails open on internal errors.
- ufw or firewalld active means ShieldDock's firewall stays off. Under 2 GiB, the nft-only path is offered first.

## Steps (each sized for one implementer session)

### Phase 1 (into M8, plan 0011)

- **P1-1. Host checks** (D10).
  - Tests: `TestSSHPasswordFromConfigAndDropIns`; **`TestUnreadableDropInIsUnknownNeverOff`**; `TestMatchBlockIsUnknown`; `TestUpdatesPendingFromNotifierFile`; `TestListeningPortsFromProcNet`; `TestStatusFileNoFollowCappedStrict`; `TestStatusFileWrittenTempThenRename`; `TestHostChecksUnknownWithoutFile`; `TestHostChecksCached60sNoTimer`; `FuzzSSHDConfig`; `FuzzStatusFile`; `nopkginit`.
  - Footprint: binary diff; S2 median.
  - Reviewers: `reviewer`, `security`, `footprint`.
- **P1-2. Panel allowlist** (D9).
  - Tests: `TestLoopbackAlwaysPasses`; `TestEnableRequiresRequesterOnList`; `TestCDNRangeRefused`; `TestPendingPastDeadlineFallsBackPerRequest`; `TestConfirmOnlyFromAllowedAddress`; `TestBootDropsPending`; `TestUnreadableStateDeniesExceptLoopback`; `TestAgentListenerNeverFiltered`; `TestAccessResetDirectWhenUnlocked`; `TestAccessResetFileWhenServerRuns`; `TestResetFileCheckedOnlyOnDenyAtMostOncePerSecond`; `TestAccessResetAsRootPrintsSudoCommand`; `TestTokensCannotWriteAccess`; `TestOffCostsOneAtomicLoad` (benchmark, 0 allocs/op); `TestNoTimer`.
  - Reviewers: `reviewer`, `security` (required), `systems` (required).
- **P1-3. Alert sources** (D11).
  - Tests: `TestEpisodeOpensOnceClosesAfterHysteresis`; `TestSignInSurgeEpisode`; `TestAllowlistRevertAlerts`; `TestAlertFieldsEscapedAndCapped`; `TestNoNewTimer`.
  - Reviewers: `reviewer`, `systems`, `security`.
- **P1-4. UI:** the Overview ShieldDock card and Panel access.
  - Tests: axe in all 8 projects; a word plus a symbol for each state; the deadline is announced politely without moving focus; no idle request.
  - Reviewers: `reviewer`, `accessibility` (required), `security`.

### Phase 2

- **P2-1. Guard core** (D3, D8).
  - Tests: `TestEvaluationOrderPinned`; `TestGuardChangeCausesNoLoad`; `TestHandlerAbsentWhenNoRules`; `TestFirstAndLastRuleCostOneLoad` (also: a ban, the auto challenge, blind and a list entry reaching `expires_at` cause no load); `TestExemptPathsExactAfterCaddyCleaning` (dot segments, `%2e`, double slashes, case); `TestHealthExemptOnlyForProbePeer`; `TestInternalErrorFailsOpen`; `TestNeverOnPanelHosts`; **CI gate** `BenchmarkGuardOff` (0 allocs/op) and `BenchmarkGuardOn` (≤ 5 µs, ≤ 1 alloc/op, realistic headers).
  - Reviewers: `reviewer`, `security`, `footprint` (required).
- **P2-2. Client IP, peer classes, blind** (D2).
  - Tests: `TestPeerOnlyByDefault`; `TestCFHeaderOnlyFromCFPeer`; `TestRightmostUntrusted`; `TestForgeableEdgeRefused`; `TestWidePublicCIDRWarns`; `TestBlindOnlyForEdgeClass`; `TestDirectPeersStillEnforcedWhileBlind`; `TestBlindClearedOnlyByAdmin`; `FuzzForwardedHeaders`.
  - Reviewers: `reviewer`, `security` (required).
- **P2-3. Rate limit, packs, bans, counters** (D5–D7).
  - Tests: `TestStructKeysNoAllocs`; `TestRateFullUntrackedPasses`; `TestStrikeFullNotCounted`; `TestBanDoublesToMax`; `TestSlash56GroupingAndPer48Quota`; `TestPer48QuotaBansWhole48`; `TestActiveBanNeverEvicted`; `TestBanFullFailsOpenAndAlerts`; `TestNoStrikeOnCrossSite`; `TestPacksLiteralNoRegex`; `TestDryRunCountsOnly`.
  - **Gate:** the "attack" bench scenario, VmRSS delta ≤ 3 MB.
  - Reviewers: `reviewer`, `security`, `footprint` (required).
- **P2-4. Security headers** (off by default; never override an app's header).
  - Tests: `TestHeadersOnlyWhenAbsent`; `TestHSTSOnlyOnHTTPS`.
  - Reviewers: `reviewer`, `security`.
- **P2-5. JS challenge** (D17).
  - Tests: `TestCookieBoundToDayHostPrefix`; `TestTodayAndYesterdayOnly`; `TestUsesResolvedClientIP`; `TestOffWhileBlind`; `TestNonHTMLNeverChallenged`; `TestExcludeAndExemptPaths`; `TestExcludeListUsesCleanedPath` (`/api/../x`, `%2Fapi`, `//api`); `TestNeverOnPanelOrPlainHTTP`; `TestAutoFixedThresholdAndHold`; `TestAutoStateBounded` (fixed size; buckets rotate lazily, no ticker or goroutine); `TestPoWStateless`; `BenchmarkCookieCheck` (pooled, 0 allocs/op); `TestChallengeKeyIsSecretPath`; axe and a screen-reader check of the page.
  - Reviewers: `reviewer`, `security` (required), `accessibility` (required).
- **P2-6. Service › ShieldDock UI** (mockups first).
  - Tests: axe in 8 projects; no idle polling.
  - Reviewers: `reviewer`, `accessibility` (required).
- **P2-7. Plugin gate** (D18): evaluate caddy-ratelimit, caddy-defender and the CrowdSec Caddy bouncer. A plugin is adopted only in a follow-up step.
  - Reviewers: `reviewer`, `security` (required), `footprint` (required).

### Phase 3

- **P3-0. Spike on real hosts (gate)**, on Debian 12 and 13 and Ubuntu 22.04, 24.04 and 26.04:
  - `nft` present, and `nft -j -f` accepted;
  - `sshd_config.d` inclusion and the `ssh.socket` setup;
  - OpenSSH versions, `PerSourcePenalties` and `sshd -T -C` output;
  - **the admin IP under `sudo`** (audit session, loginctl `RemoteHost`, sshd peer; also tmux, `su`, and the web terminal giving "unknown");
  - the "Accepted publickey" journal line per session;
  - the transient timer surviving an SSH drop, and the restore unit at boot;
  - **DHCP renewals and WireGuard/Tailscale** with the table on;
  - Docker 25–29 coexistence (deploy, Docker restart, table delete);
  - ufw and firewalld detection;
  - `cscli allowlists` availability by version (without it, `protect install crowdsec` refuses);
  - fail2ban and CrowdSec idle RSS on a 1 GB VM, which set the `MemoryMax=` values.

  **P3-0 gates P3-6 and P3-7:** neither starts before its measurement is recorded, and their `MemoryMax=` values come from it.

  Reviewers: `reviewer`, `systems` (required), `security` (required).
- **P3-1. Host state directory, restore unit, deadman** (D13).
  - Tests: `TestArmedBeforeApply`; `TestArmFailureAppliesNothing`; `TestRestoreUnitHasNoRemainAfterExit`; `TestFirewallJSONStartsWithIdempotentAddTable` (succeeds with and without the table); `TestFirstApplyWritesActiveBeforeArming`; `TestConfirmAfterRevertSaysAlreadyRevertedAndWritesNothing`; `TestRestoreUnitUsesFixedArgvNoServerdockBinary`; `TestBootRestoresConfirmedAndDropsPending`; `TestLateTimerOnlyRestoresConfirmed`; `TestFlockOnePendingChange`; `TestConfirmNeedsMatchingID`; `TestConfirmRefusedFromSameSession`; `TestStateDirModesAndNoFollow`.
  - Reviewers: `reviewer`, `systems` (required), `security` (required).
- **P3-2. Firewall and the `host-inputs` child** (D12, C1).
  - Tests: `TestPlanAlwaysHasSSHPortsIncludingSocketAndAdminIP`; `TestAdminIPUnknownRefusesWithoutFlag`; `TestRulesBuiltAsJSONFromNetip`; `TestDockerBridgesAndICMPv6NDAllowed`; `TestRefusedWithUfwOrFirewalld`; `TestOffDeletesOnlyOurTable`; `TestHostInputsChildNoCapsCappedStrict`; `FuzzHostInputs`; `TestPrintedPlanStripsControlChars`; `TestAppliesOnlyShownStruct`; `TestArgvNoShell`; e2e with Docker (a deploy keeps serving).
  - Reviewers: `reviewer`, `security` (required), `systems` (required).
- **P3-3. SSH hardening** (D14).
  - Tests: `TestEnumeratedValuesOnly`; `TestRefusesWithoutPublickeySession`; `TestKeyLocationsFromSshdT`; `TestRootLoginNeverLoosenedAndNoRefusedForRootSession`; `TestRefusesIfDropInsNotIncluded`; `TestPerSourcePenaltiesOnlyIfAccepted`; `TestSshdTBeforeAndAfterReload`; e2e: a lockout attempt reverts within N s.
  - Reviewers: `reviewer`, `security` (required), `systems` (required).
- **P3-4. Panel-printed commands** (D15).
  - Tests: `TestPanelCommandUsesCLIParser` (round trip); `TestCommandPrepareNeedsStepUpAndAudits`; `TestTokensCannotPrepare`; `TestNoTTYRefuses`.
  - Reviewers: `reviewer`, `security` (required).
- **P3-5. Add-on frame** (D16).
  - Tests: `TestLowMemoryOffersNftFirstThenTypedConfirm`; `TestCrowdSecKeyPinnedSignedBy`; `TestAptPinOnlyCrowdsecPackages`; `TestRemoveOnlyWhatWeInstalled`; `TestMemoryMaxDropIns`; **`TestNeverBlockOutOfSyncShown`**.
  - Reviewers: `reviewer`, `security` (required), `footprint` (required).
- **P3-6. fail2ban add-on (its own release).**
  - Tests: `TestIgnoreIPFromNeverBlockAndAdmin`; `TestNoMailOrWhoisActions`; `TestOwnNftTable`; e2e ban and unban.
  - Footprint: measured RSS row.
  - Reviewers: `reviewer`, `security`, `footprint` (required).
- **P3-7. CrowdSec add-on and access log (its own release).**
  - Tests: `TestRefusesWithoutCscliAllowlists`; `TestLAPIAllowlistFromNeverBlock`; `TestConsoleEnrolmentOff`; `TestNoShareFlag`; `TestAccessLogOnly4xx5xxNoQueryNoPanel`; `TestAccessLogCapped`; `TestBouncerKeySealedNeverLogged`; e2e: a community decision blocks at the firewall.
  - Footprint: measured RSS row.
  - Reviewers: `reviewer`, `security` (required), `footprint` (required).
- **P3-8. ShieldDock › Host UI** (mockups first).
  - Reviewers: `reviewer`, `accessibility` (required), `security`.

### Phase 5 (outline; its own plan at the time)

Geo rules (database licence and size gate); Coraza through D18 (if it fails, point to CrowdSec AppSec); forward-auth.

### Cross-cutting

- **X-0. M7a follow-ups** (a small PR before P3-1, against plan 0009's code):
  - `upgrade` and `uninstall` refuse while `/var/lib/serverdock-host/pending/current` exists;
  - `uninstall` never deletes `/var/lib/serverdock-host/`;
  - `uninstall` lists the active ShieldDock host changes (`inet serverdock`, the sshd drop-in, the restore unit, the add-ons) and refuses unless they are removed or `--keep-host-changes` is passed. In that case it prints the manual commands: `nft delete table inet serverdock`, `rm /etc/ssh/sshd_config.d/00-serverdock.conf && systemctl reload ssh`, `systemctl disable serverdock-host-restore`, and the add-on removal.

  Tests: `TestUpgradeRefusesWhileArmed`; `TestUninstallRefusesWhileArmed`; `TestUninstallKeepsHostDir`; `TestUninstallListsHostChangesWithCommands`.

  Reviewers: `reviewer`, `systems` (required), `security`.
- **X-1. Roadmap and features edits** (not done now):
  - M8 gains host checks, the panel allowlist and alert sources;
  - Phase 2 gains "ShieldDock app protection (rate limit, IP rules, bans, packs, JS challenge), CDN-aware";
  - Phase 3's "Server security checks" becomes "ShieldDock host: firewall, SSH hardening, fail2ban and CrowdSec add-ons";
  - Phase 5 keeps geo, WAF and forward-auth;
  - `features.md` §4 and the hardening row are split to match; the diagram date is bumped.

  Reviewers: `reviewer`.
- **X-2. Threat model and architecture, after plan 0009 step 14's split:**
  - S1–S19 into `docs/security.md` and its evidence page;
  - Background work rows (the deadman transient timer, the restore unit, the CrowdSec bouncer ticker when on);
  - the footprint table.

  Reviewers: `reviewer`, `security` (required), `footprint`.

### Batching

| Batch | Steps | Reviewers |
|---|---|---|
| A | P1-1, P1-3 | reviewer, security, systems, footprint |
| B | P1-2 | reviewer, security, systems |
| C | P1-4 | reviewer, accessibility, security |
| D | P2-1, P2-2 | reviewer, security, footprint |
| E | P2-3, P2-4 | reviewer, security, footprint |
| F | P2-5, P2-6 | reviewer, security, accessibility |
| G | P2-7 | reviewer, security, footprint |
| H | P3-0 (gate) | reviewer, systems, security |
| I | X-0, P3-1 | reviewer, systems, security |
| J | P3-2, P3-3 | reviewer, security, systems |
| K | P3-4, P3-5 | reviewer, security, footprint |
| L | P3-6 (release; after P3-0's measurement) | reviewer, security, footprint |
| M | P3-7 (release; after P3-0's measurement) | reviewer, security, footprint |
| N | P3-8, X-2 | reviewer, accessibility, security, footprint |

## Test plan

- **Unit and fuzz:** every test named above. Fuzz targets: `FuzzSSHDConfig`, `FuzzStatusFile`, `FuzzForwardedHeaders`, `FuzzHostInputs`, the challenge POST.
- **CI gates:** `BenchmarkGuardOff` and `On`; the attack scenario's RSS delta; the plugin gate.
- **Integration:**
  - the real Caddy (no loads on rule changes, the order test, peer classes);
  - the allowlist through the real proxy;
  - the challenge in Playwright.
- **Real hosts (P3-0, then each P3 step):**
  - the deadman after a killed SSH session and after a reboot;
  - Docker keeps serving;
  - ufw refusal;
  - add-on install and remove leave other rules intact.
- **Manual on a 1 GB VPS (P3-6, P3-7):**
  - ServerDock, fail2ban and CrowdSec RSS, and `MemAvailable` before and after;
  - the nft-only offer and the low-memory confirmation;
  - a deliberate SSH lockout attempt that reverts.
- **Sentinels:** the bouncer key and the challenge key never appear in any output, log, bundle or audit row.

## Reviews required

- **`reviewer`:** the plan and every step.
- **`security`** (required): the plan; P1-2, P2-2, P2-5, P2-7, X-0, every P3 step, X-2.
- **`systems`** (required): the plan; P1-2, P1-3, X-0, P3-0 to P3-3.
- **`footprint`** (required): the plan; P1-1, P2-1, P2-3, P2-7, P3-5 to P3-7, X-2.
- **`accessibility`** (required for UI): P1-4, P2-5, P2-6, P3-8.

## Risks

| # | Risk | Mitigation |
|---|---|---|
| R1 | `nft` missing, or `nft -j` too old | P3-0; offer to install it after asking |
| R2 | The admin IP cannot be found on some setups | `--admin-ip`; P3-0 matrix |
| R3 | Docker's rules interact with our table | Input hook only; bridges allowed; P3-0 e2e |
| R4 | Blind detection misses a non-Cloudflare CDN | Custom edge; would-block view first |
| R5 | Add-on upstream changes | Separate releases; status drift; `remove` |
| R6 | One SSH command per panel change feels slow | Copy button; status shown; alternative B documented |

## Traceability

| Item | Steps |
|---|---|
| M8 alerts | P1-3 |
| Server security checks (read-only, moved to M8) | P1-1, P1-4 |
| Panel allowlist | P1-2, P1-4 |
| Cloudflare awareness | P2-2 |
| Proxy security: rate limits and IP rules (moved to P2) | P2-1, P2-3, P2-6 |
| JS challenge | P2-5 |
| Host firewall, SSH | X-0, P3-0 to P3-4, P3-8 |
| fail2ban, CrowdSec | P3-5 to P3-7 |
| Geo, WAF, forward-auth | Phase 5 |

## Questions for the maintainer

> **Answered 2026-12-08:** the maintainer took every recommended answer below (QSEC-1 to QSEC-12). The CLI verb is therefore `serverdock shield …`.

1. **QSEC-1 — Move the read-only server security checks from Phase 3 into M8?** Recommended: yes. They cost nothing at idle, and the alerts and allowlist need them.
2. **QSEC-2 — Move basic proxy security (rate limits, IP rules, bans) from Phase 5 to Phase 2,** next to Cloudflare awareness? Recommended: yes. Geo, WAF and forward-auth stay in Phase 5.
3. **QSEC-3 — Host changes started in the panel: the printed command (D15) or the root helper (alternative B)?** Recommended: the printed command.
4. **QSEC-4 — Deadman window?** Recommended: 120 s, adjustable from 30 to 600 s.
5. **QSEC-5 — Ports published by unmanaged containers?** Recommended: report them only; tagged `DOCKER-USER` rules later, if asked.
6. **QSEC-6 — SSH brute force by default?** Recommended: key-only plus the nft meter; fail2ban stays opt-in.
7. **QSEC-7 — Panel allowlist: also offer a "phone hotspot" one-time code?** Recommended: no; loopback and the console reset are enough.
8. **QSEC-8 — Challenge binding: day + host + /24 or /64 (the default), or only day + host as first specified?** Recommended: keep the prefix binding. Mobile users re-solve after an address change.
9. **QSEC-9 — CrowdSec in Phase 3?** Recommended: yes.
10. **QSEC-10 — Ban defaults?** Recommended: 10 strikes in 10 minutes; 15 minutes doubling to 24 h; packs off; 24 h of dry-run.
11. **QSEC-11 — CrowdSec signal sharing?** Recommended: on, as CrowdSec ships it, with the cost stated and `--no-share` offered.
12. **QSEC-12 — CLI name: keep `serverdock protect …` or rename it `serverdock shield …` to match ShieldDock?** Recommended: `shield`, which reads better and matches the page. `firewall` and `ssh` stay.

## Sources

Fetched or searched 2026-12-08:
- [mholt/caddy-ratelimit](https://github.com/mholt/caddy-ratelimit): Apache-2.0; sliding window; expired limiters swept.
- [JasonLovesDoggo/caddy-defender](https://github.com/JasonLovesDoggo/caddy-defender): MIT; IP ranges embedded in the binary.
- [hslatman/caddy-crowdsec-bouncer](https://github.com/hslatman/caddy-crowdsec-bouncer): Apache-2.0; streaming mode with a 60 s ticker; needs a LAPI key.
- [Ubuntu noble openssh-server](https://packages.ubuntu.com/km/noble-updates/openssh-server): 1:9.6p1-3ubuntu13.x.
- **Not checked here:** whether `PerSourcePenalties` was backported to Ubuntu 24.04, and which CrowdSec version has `cscli allowlists`; both are P3-0 items.
- Competitor facts and the add-on memory figures come from the maintainer's brief; P3-0 measures the memory figures.
