# Plan 0063 — Uptime checks and the status page (Phase 3D: D2, D3)

**Status:** APPROVED with required changes (security and systems reviews, 2026-12-29); the changes are folded in below. Being built. **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md), part 3D, D2 and D3. **Does not need** [plan 0062](0062-rollout-to-servers.md).

"To be proven (Sn)" marks a fact nobody has checked yet, with the step that checks it. No test, build or measurement was run for this plan.

## Goal

1. ServerDock asks an address regularly (HTTP or TCP), if possible from another server than the one that runs the app. It alerts after 3 failures in a row.
2. A status page shows visitors what works, 90 days of history, incidents and planned maintenance. It is private until it is published on a domain of its own.

## Out of scope

- Ping, DNS and UDP checks, checks with a login, a browser or a script.
- Checks from places that are not your servers.
- Subscribers by e-mail, an RSS feed, own CSS, a logo, several languages.
- Watching the panel's own server from outside (D2 says why).

## What exists

| Part | Where | Used for |
|---|---|---|
| One ticker of 15 s, always on | `internal/metrics/metrics.go` `Collector.Run`; a rollup every 40 ticks (10 min) with the hook `Config.OnRollup` | The only clock of this plan |
| Alerts | `internal/alerts/alerts.go` `Engine.Raise/Resolve`, limits per hour, channel per project | Down, back, certificate |
| Rules for addresses | `internal/netpolicy` (`Policy.Check`, `Dialer`, `Control`) | No checks into private networks |
| Work on connected servers | `internal/deploy/serverops.go` (`Resolver.ForRead`), `internal/agent/protocol.go` | One new op |
| Certificates' end dates | Certificate status of domains (plan 0006) | Stays. A check sees what visitors see |
| Domains and HTTPS | `internal/deploy/domainactions.go`, `internal/domainstore`, `internal/proxyspec` (`Domain.Site`, `SiteRef`) | The page's domain |
| Files served by the proxy | Static sites (plan 0043), `DATA/sites/` | The published page |

## Design

### D1 — One clock, and the work spread over it

There is no new timer. On each 15 s tick the collector tells the checker "now" through a hook that only looks at what is due and starts the work on goroutines of its own; it never waits, so a slow check can never delay the metrics.

- Intervals: 30 s, 1 min (default), 5 min, 10 min, 30 min. No free number.
- Each check has a `next_due` time in memory. The check's id only spreads the first one over its interval. Each tick takes, **per asking server**, the due checks, longest overdue first, up to 25. No slot is ever skipped.
- "Busy" is per server: a server whose last call is still running is left alone this tick; the others go on. Its checks stay due.
- A check that was not asked for 3 of its intervals becomes "unknown: checks are running late". It never keeps "up".
- At most 100 checks. At most 25 in one call, 2 at once per server (5 until the S2 measurement; the call may then take 135 s). Time limit of one check: 10 s.
- **The load that can be saved is capped:** a check is refused that would put more than 25 checks per tick, on average, on one asking server (30 s counts half a check per tick, 1 min a quarter). The form says so.
- Without checks: no goroutine and no work.

**The gate:** 50 checks a minute on a 1 GB server beside the apps. Limit: 1 % of one CPU on average and 3 MB more memory. To be proven (S2), before anything else is built on it. If it fails, the shortest interval becomes 1 minute and the round is spread wider.

**How the memory is counted (decided by the coordinating session, 2026-12-30).** The limit stays 3 MB and is read as anonymous memory (`RssAnon`) of the running panel, because pages of the program file can be dropped by the system. State on that day: **still missed**, +3.8 MB (mean of three pairs, see below). The last 0.8 MB was to be found with a heap and goroutine profile; that profile was **not taken**, because the tool that runs commands for the build blocked both ways of taking it. No further cut was made without it.

**Measured: the gate is MISSED on memory. The build stopped here (S6-S9 are not built).** `internal/uptime/measure_test.go` in a container held to 1 GB and 1 CPU, 50 HTTPS checks of 60 s (half with a word) against a second process on a private address, one hour against three minutes without checks: 50 of 50 up; processor +0.218 % of one CPU (limit 1, met); resident memory +4.04 MB (limit 3, missed). Shorter runs gave +5.25 MB (7 min) and +4.58 MB (4 min); in the 4 min run, anonymous +3.64 MB (heap in use +2.5, stacks +0.34), pages of the program's own file +0.76 MB. The measure is a test binary, not the whole panel, whose TLS code and system certificates may be resident already. The fallback above (1 minute as the shortest interval) does not help: the run was already at 1 minute. S4 and S5 were written while the measure ran; they do not count as accepted. Open for the maintainer: accept a higher limit with a written reason, measure inside the running panel, or cut the cost first.

**Measured inside the real panel (second round).** A release build (`make build`) in a container of 1 GB and 1 CPU with its own Docker and 3 running apps; 50 HTTPS checks of 60 s (half with a word) against a second container; three pairs of runs, each a fresh panel start, 3 minutes of settling and 10 minutes measured, without checks and with them. The machine was shared and busy, so its load (1 minute) is beside each number.

| Before the cuts | resident | anonymous | program file | processor | load |
|---|---|---|---|---|---|
| pair 1 none / checks | 58.74 / 74.68 | 14.06 / 19.47 | 44.68 / 55.21 | 0.02 / 0.23 % | 29 / 15 |
| pair 2 none / checks | 67.61 / 74.98 | 15.88 / 19.80 | 51.74 / 55.18 | 0.01 / 0.21 % | 22 / 5 |
| pair 3 none / checks | 67.65 / 72.25 | 15.57 / 19.91 | 52.08 / 52.34 | 0.01 / 0.22 % | 10 / 22 |
| difference, MB | +15.9, +7.4, +4.6 | +5.4, +3.9, +4.3 | +10.5, +3.4, +0.3 | +0.2 % | |

Missed. The pages of the program file differ by up to 9 MB between identical runs (the page cache), so anonymous memory is the steadier figure: mean +4.6 MB. Cuts made then: 2 checks at a time instead of 5, 1 KB connection buffers, the word looked for through a 4 KB window instead of reading the page into memory. Already so: checks spread over their interval, a new connection each time closed at once, no goroutine of a check that lives on. No GC setting and no freeing call was used.

### D2 — Who asks, and what that can tell

A check runs from one server. The form suggests a connected server that does **not** run the app. If there is none, it is the panel's own.

One thing is simply not possible: **the panel sends the alerts, so nobody is told when the panel's own server is down.** A second server does not change that. The page and the guide say: "If this server is down, ServerDock cannot tell you. Use an outside service to watch the panel's address." The status page is served by the panel's server too and is gone with it.

With one server the page also says: "This server checks itself. It does not see when its own network is down." A server that asks its own address does not pass the provider's firewall, so "up" there does not prove that visitors get through. The page says that too.

### D3 — The op `probe_run`

`EnrolledOK`, capability `probe/1`, also local. One call per server and tick, with the checks that are due (at most 25): kind, address, expected status, word, and whether private networks are allowed. The answer per check: ok, a reason code, milliseconds, status, days until the certificate ends. At most 16 KiB. The agent keeps nothing. The agent itself enforces: 25 checks, one call at a time (a second one is refused), 10 s per check, and the address rules below.

**HTTP:** `GET`, no redirects followed, no cookies, a new connection each time, certificate checked with the system's list. Expected: a status range, default "200 to 399". The word is looked for in the first 256 KiB. The answer's text is never stored or sent on. User agent: `ServerDock-Check`.
**TCP:** connect and close.

**The transport is fixed**, as in `health_check`: `Proxy: nil` (never an environment proxy), `DisableKeepAlives`, `DisableCompression`, `MaxResponseHeaderBytes` 16 KiB, redirects answered with `ErrUseLastResponse`, dialled only through the rule's `Control`, `Accept-Encoding: identity`, TLS 1.2 or newer.

Reasons are fixed words: `dns`, `refused`, `unreachable`, `timeout`, `tls`, `certificate_ended`, `status`, `word_missing`, `bad_response`, `address_refused`, `address_own_port`, `networks_unknown`. An error never leaves the agent as Go's text (it holds the full URL).

**The address rule** is its own tested function in `netpolicy` (`ProbeRule`), built on the asking server at every call from fresh data, and applied to the address at the connection, after DNS. In this order:

1. The server's networks cannot be read (interfaces, or Docker does not answer): **unknown** (`networks_unknown`). Nothing is dialled.
2. Never, tick or not: loopback, link-local, unspecified, multicast, reserved, documentation, benchmarking, NAT64, 6to4, Teredo, every metadata address (`169.254.0.0/16`, `fd00:ec2::254`, `100.100.100.200`, `168.63.129.16`, `192.0.0.0/24`), and every Docker, app and project network (the Docker network list).
3. The server's own addresses: only port 80 or 443, with or without the tick. Any other port: refused, with a text that says so.
4. RFC 1918, CGNAT, ULA and every other on-link network (public ones too): only with the tick.
5. Every other public address: allowed.

A refused address is **unknown with the reason, never down**: the address was not asked.

### D4 — Up, down, unknown

- **Down** after 3 failures in a row (fixed at first; the column `fail_after` stays). **Up** again after 2 good answers. The first failure starts the outage's time. A new check is up at its first good answer.
- **Unknown** when the asking server is offline, its agent is too old, its networks cannot be read, the address is refused, checks are late, or ServerDock was stopped. Unknown is never shown as up or down, and it does not count in the percentage. An outage that was open stays open through unknown; no new alert when the answer is still a failure.
- **A server without network.** When a check reaches its limit, the checker first asks all other checks of that asking server once, at once, within the limits of D1. All of them fail and there are at least 3: one `uptime_checker` alert ("All 8 checks from web1 fail. The addresses are down, or web1 has lost its network."), and the single ones are held while it is open. It closes with the first good answer from that server; checks still down then send their own alert. Otherwise: the single alert.
- A paused check asks nothing. A server under a rollout (plan 0062, if built) or a check in a planned maintenance (D9): the state is recorded, the alert is held until it ends.

**Alerts.** `uptime_down`, `uptime_back`, `uptime_checker`, `uptime_certificate` (14 and 3 days before the end). "Back" is a quiet alert with its own key and the length of the outage; the engine's `Resolve` sends nothing, so it is raised like any other. A second outage within the hour of the last message is recorded and shown, but not sent; the guide says so. An alert carries the check's name, the reason, the time and the address's **scheme and host (and port) only**. **Channels:** a check that is linked to an app: that app's channels and those for every alert. A check with a project and no app: that project's channels and those for every alert. A check with no project: like every alert that is about no app (all channels).

### D5 — What is kept

The current state and the sums since the last write are in memory. They are written at a change of state and at the 10 minute rollup, in one transaction. A crash loses at most 10 minutes of answer times, and never a change of state. The time of the last completed round is written at each rollup, also when nothing changed: at the start it says how long ServerDock was stopped.

- 24 hours: half hours with average and slowest answer time.
- 90 days: one row per day (UTC) with good, failed and unknown counts, and seconds down.
- Outages: start, end, reason. Kept 90 days.

100 checks need about 9,000 day rows and 4,800 half hour rows: under 2 MB. The nightly cleaning that exists removes older ones.

### D6 — Checks and apps

A check can belong to a project or to none. If its host is a domain of an app, it is linked and shown on that app's page. When that domain is removed, the check stays and is marked "This domain was removed".

**The address is a secret.** A query or a path may hold a token.

- An address with a user part or a fragment is refused.
- `address` and `word` are sealed with the master key (registered for re-keying, ADR 0033). Both inputs are `sd:"secret"`; the audit target is the check's name and host.
- One function gives the address for display. An administrator's session: all of it. Members: scheme, host and path. **Alerts, read tokens (and MCP) and the public page: scheme and host (and port) only.**

### D7 — The status page is a file

ServerDock writes the page as **one HTML file** and the proxy serves it. A visitor never reaches the API or the database. Many visitors during an outage cost what a static file costs.

- Written at a change of state, a change of its settings or an incident, and at the 10 minute rollup. At most once in 15 s. Written beside and renamed.
- `html/template`, CSS inside with a hash, no JavaScript, no pictures from elsewhere, no cookies. No `style` attribute anywhere.
- Headers, exactly: `Content-Security-Policy: default-src 'none'; style-src 'sha256-…'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `Cache-Control: max-age=30`.
- The new kind of `SiteRef` serves exactly `index.html` at `/` (and `/index.html`) and answers 404 for everything else. The temporary file's name starts with a dot. The file is written only while the page is published, and deleted on unpublish and remove. An enrolled server refuses the kind (`checkSite`).
- It shows "Last updated 14:20" in the page's time zone and refreshes itself each 60 s (`<meta http-equiv="refresh">`; its effect for screen readers is judged in the accessibility review, S8. If it fails there, the page has no refresh and says so).
- If the file is older than 30 minutes, the page cannot know that. So the text says: "This page is written every 10 minutes. If the time above is older, the state is not known."
- Path: `DATA/status/p<id>/index.html` (not under `DATA/sites/`, whose clean-up would match it). `SiteRef` gets a kind for it.

### D8 — Private, then published

- **Private:** only signed-in people see it, as a preview in the panel. `status_pages.preview` returns the HTML as data, shown with `<iframe sandbox="" srcdoc>`: no `allow-scripts`, no `allow-same-origin`. No URL on the panel's origin answers this HTML. (A `srcdoc` frame inherits the panel's policy, so the panel's `style-src` names the hash of the page's one style sheet.)
- **Publish** needs: a domain of its own whose DNS check is good, at least one check, and a dialog that lists what everybody will see: every visitor name, and each address that is set to be shown. Addresses are hidden by default.
- **After publishing, nothing new goes public unseen.** `status_pages.save` on a published page is refused if it adds a check or a visitor name, or turns on "show address", unless the request carries the list of what becomes public and it matches (as `environments.delete` does). Changing the **host** of a check whose address is shown turns "show address" off, and the answer says so.
- **Unpublish** removes the route at once. The name answers 404. Search engines may keep a copy, and the dialog says so. The page has `noindex` until "May be found by search engines" is ticked.

**The domain.** `domains` allows only the kinds `app` and `panel` (migration 0006, a CHECK). A third kind `status` needs the table to be built again. This is a step of its own (S6). The checks are migration `0035_uptime.sql` (0033 and 0034 are taken by `feat/phase-3a`); the domains rebuild takes the next free number. The page's domain gets a certificate as all others do; uploaded certificates, wildcards, tunnels, redirects and test certificates are not offered for it at first.

The rebuild, inside the runner's transaction (foreign keys off):

1. Drop the triggers **on other tables** that name `domains`: `domain_certificates_upload_only`, `port_forwards_check_insert`, `port_forwards_check_update`, `services_ports_update` (and any other the test finds). Without this the rename fails and the panel does not start.
2. Create the new table, copy every row, drop the old one, rename.
3. Create again the 6 indexes (`domains_one_panel`, `_service`, `_certificate`, `_redirect`, `_zone`, `_served_by`) and the 9 triggers of `domains` (`_name_immutable`, `_source_needs_no_certificate`, `_certificate_kind_ins`, `_certificate_kind_upd`, `_wildcard_ins`, `_wildcard_upd`, `_delete_queues_records`, `_ports_insert`, `_ports_update`), and the triggers of step 1.
4. Carry `sqlite_sequence` over, so a removed domain's id is never used again.
5. New rule of the columns: `app` has a service and no status page; `status` has a status page and no service; `panel` has neither.

**Every reader of `domains`**, one decision each (done when a status name gets, renews and loses its certificate in the Pebble test):

| Reader | `status` |
|---|---|
| Route builder (`internal/deploy/domainroutes.go`) | Included: its own join, a `SiteRef` of the status kind. Never the panel's route |
| Certificate issuing, pause and resume (`internal/domainstore/acme.go`) | Included |
| Certificate status and expiry alert | Included, named "status page" |
| DNS records (Cloudflare zones) | Refused: no zone at first (HTTP challenge, direct) |
| Domain check | Included |
| `domains.*` actions | Listed for administrators; changing or removing it is refused with a sentence that points to the status page |
| Names taken (add domain, previews, `forkSiteFree`) | Included: the name is taken |
| Settings summary, support bundle | Counted as they count domains |
| Backup and restore of ServerDock | The row is in the database; the file is written again at the start |
| Moves of apps, promote, environments | Read by service: a status name has none |

Considered and refused: a hidden project with a static site behind the page. It would appear in lists, limits, backups and moves, and each would need an exception.

### D9 — Incidents and maintenance

- **Incident:** title, the checks it touches, and messages with a stage: investigating, found the cause, watching the fix, resolved. Written by a person. Plain text, at most 2,000 characters.
- **An outage is never published as an incident by itself.** The bars show it. The panel offers "Write an incident" at an outage.
- **Maintenance:** title, start, end, checks. Shown 7 days before. Alerts of these checks are held. The time down is recorded, and the bar says "planned".
- An incident or a maintenance names on the page only checks that are on that page, by their visitor names.

## Data model

Migration: next free number (two: S1, S6).

- `uptime_checks`: id, project (may be empty), name, kind, address, expected, word, interval, fail_after, server (empty: the panel's own), allow_private, paused, state, state_since, last reason, certificate end, created.
- `uptime_slots` (check, slot), `uptime_days` (check, day), `uptime_outages`.
- `status_pages`: id, title, intro, zone, published, indexable. `status_page_checks`: page, group name, position, check, visitor name, show_address.
- `status_incidents`, `status_incident_updates`, `status_maintenance`, and the table that joins them to checks.
- `domains`: kind `status`, `status_page_id`.

`address` and `word` are sealed (D6). `uptime_meta` holds the time of the last completed round.

## Actions

| Action | Who |
|---|---|
| `uptime.list`, `uptime.get` | Members, for their projects. Read tokens. MCP: names, states and times, no address |
| `uptime.create`, `update`, `pause`, `resume`, `remove`, `test` | Administrator, session only |
| `status_pages.list`, `get`, `preview` | Administrator, session or read token (`preview`: session only). A token sees addresses as scheme and host only |
| `status_pages.save`, `remove`, `incident_*`, `maintenance_*` | Administrator, session only |
| `status_pages.publish` | Administrator, session only, with the dialog of D8. No code, as on the mock |

`uptime.test` asks once and saves nothing. At most 10 a minute.

## The approved screen: what cannot be true

Mock: `routes/preview-status`, and the uptime pages of `routes/(shell)/preview/fleet`.

| The mock says | True is |
|---|---|
| "Add a second server … to be told" | Not for the panel's own server (D2). Only an outside service helps |
| Every how many seconds: a free number | A list of five |
| A new page without a domain is published at "its address" | It has no address. Publishing needs a domain |
| Times "(Europe/Berlin)" | The page's own time zone |
| 90 full bars on the first day | Days before the check began are empty: "No data" |
| "All systems work" with an unknown check | "Some states are not known" |
| Bars told apart by colour | Each bar also has a text; the list of outages says the same |

## Threats

| # | Threat | Answer | What stays |
|---|---|---|---|
| T1 | A check is used to look into private networks or cloud metadata | The rule of D3: loopback, link-local, metadata and Docker networks always refused; own addresses only 80 and 443; private and on-link ranges need the tick. Judged at the connection, on the asking server. No redirects, no proxy | An administrator can learn if a private port answers |
| T2 | A taken-over panel uses the agent to reach inside | 25 checks per call, one call at a time, 10 s, the same address rules in the agent. The agent cannot verify the tick | With the tick the panel can scan private ranges slowly, and `word` and `status` let it **read an inside page by guessing**. This adds little to what such a panel can do (its containers reach the same network; `docs/security.md`, "A compromised hub drives an enrolled agent"), so it needs no opt-in by root. Said in the threat model |
| T3 | Text of an incident or name runs as code | `html/template`, no script, strict CSP, plain text | — |
| T4 | A published page tells too much | Addresses hidden, the dialog lists everything, reasons never shown to visitors | Names a person chose |
| T5 | Many visitors | A file from the proxy, nothing dynamic | Bandwidth |
| T7 | A token in a check's address leaks | Sealed, `sd:"secret"`, shown in full to an administrator's session only (D6) | It is sent to the address each time, as it must be |
| T6 | ServerDock is used to load another site | Limits of D1, `uptime.test` limited, session only | 100 requests each 30 s |

## Failure modes

| What happens | What the user sees |
|---|---|
| The asking server is offline | "Unknown since 14:20: web1 is not connected" |
| ServerDock was stopped | A gap "Unknown", no false outage |
| The asking server is too slow for its checks | They stay due and are asked longest first. One not asked for 3 intervals is "Unknown: checks are running late" |
| The address is refused by the rule | "Unknown" with the reason |
| The page's file cannot be written | An alert, and the old file stays with its old time |
| The page's DNS changes | As for all domains: a certificate warning in the panel |
| Alert limit of an hour is reached | As today; the check's page has everything |

## Footprint

- Idle without checks: 0.
- With 50 checks a minute: the gate of D1. One connection at a time per check, nothing kept open.
- Writes: one transaction in 10 minutes and one per change of state.
- Program: the panel at most 0.4 MB more, no new dependency. The slim agent: `net/http` client code is probably in it already; to be proven (S2), at most 60 KB gzip more and under its ceiling of 4.45 MB.

## Steps

| Step | Content | Done when |
|---|---|---|
| **S1** (M) | `internal/uptime`: states, times, spreading, sums, tables, sealed columns | Table tests for D4; a stopped clock; a restart in an outage; **all checks time out, one slot times out, one of two servers hangs: every check is asked, or is unknown**; the cap of D1 |
| **S2** (M) | `probe_run`, the address rule, the transport, the hook on the tick, **the measurement** | The rule tested address by address with the tick on; a proxy in the environment is ignored. The gate holds on 1 GB, written into the PR. The metrics tick is never late |
| **S3** (S) | Actions, alerts, "back", one alert for a server without network (tested with mixed intervals) | Pinned list updated. A known token in path and query is in no alert, audit row, log or token answer |
| **S4** (M) | Screens of the checks, the block on the app's page | Accessibility review |
| **S5** (S) | Guide "Uptime checks", links | **D2 can be released here as its own version; measure again before S6** |
| **S6** (M) | Migration of `domains`, kind `status`, route, `SiteRef`, the readers of the table above | `sqlite_master` before and after is equal except for the intended text; `foreign_key_check` is empty; every table that points at `domains` keeps its rows (with the project's own SQLite driver, after all old migrations). A status name is never given the panel's route, is refused where it equals the panel's name or lies under a fork preview's site, and is refused on an enrolled server. All domain tests pass |
| **S7** (M) | Pages, groups, incidents, maintenance, writing the file, the confirmation of R4 | Golden HTML; harmful text stays text; no token in the file |
| **S8** (M) | Editor, preview, publish, unpublish, the public page | Keyboard, screen reader, 200 % zoom, contrast; accessibility review |
| **S9** (S) | Guide "Status page", links, footprint run | — |

## Tests

- **Unit:** states, spreading, percentage with unknown, days over clock changes, address without its query.
- **Integration:** test servers that are slow, refuse, redirect to a private address, change DNS between two answers, end their certificate, send endless text. A connected agent that goes away.
- **By hand on a 1 GB test server:** 50 checks for one hour, memory and CPU before and after.

## Guide

Two guides with pictures: "Uptime checks" and "Status page", in `docs/guides/` and `site/src/data/guides.ts`, each linked from its page. The first says clearly what ServerDock cannot see (D2).

## Reviews required

Security (S2, S6, S7), footprint (S2, S9), systems (S2, S6), accessibility (S4, S8: a public page).

## Only a person can test

- The public page with a real screen reader and on a telephone.
- A real outage of one server, and whether the alert's text helps.
- A real domain with its certificate.

## Questions for the maintainer

1. **Should the status page be served by another server than the panel's?** Recommended, and planned: not in 3D. It would survive an outage of the panel, but needs files and certificates on a connected server. The page says honestly where it lives.

## Review changes and where they are solved

| Review change | Where |
|---|---|
| Sec R1, Sys 2: the address rule | D3 "The address rule", S2. Where the two differ, the stricter one: own addresses only 80 and 443, on-link public networks need the tick |
| Sec R2: fixed transport, fixed words | D3, S2 |
| Sec R3: the address is a secret | D6, D4 (alerts), S1, S3, S7 |
| Sec R4: nothing new public unseen | D8, S7 |
| Sec should 1: T2 and the threat model | Threats T2; `docs/security.md` in S2 |
| Sec should 2: preview | D8, S8 |
| Sec should 3: the served folder | D7, S6, S7 |
| Sec should 4: exact CSP | D7, S6 |
| Sec should 5: kind `status` pinned | S6 |
| Sys 1: no starved checks, cap | D1, S1 |
| Sys 3: the rebuild of `domains` | D8 "The rebuild", S6 |
| Sys 4: every reader of `domains` | D8 table, S6 |
| Sys 5: one alert for a server without network | D4, S3 |
| Sys 6: "back" | D4, S3, the guide |
| Sys should 1: channels | D4 |
| Sys should 2: `DATA/status/` | D7 |
| Sys should 3: release D2 first | S5 |
| Sys should 4: `fail_after` fixed at 3 | D4 |
| Sys should 5: time of the last round | D5, S1 |
