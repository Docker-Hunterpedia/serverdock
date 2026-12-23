# Plan 0040 — Request logs and app protection: request IDs, a request log per app, firewall rules, rate limits, timed bans, a browser check, Cloudflare lookups

**Status:** APPROVED, revision 3 (two review rounds; the reviews of each diff are still to come. [A table at the end](#where-each-must-fix-finding-went) maps each must-fix finding to its section). **Author:** AI · **Date:** 2026-12-23

**Builds on:** [plan 0015](0015-abuse-and-host-protection.md) (P2-1 to P2-7), [plan 0018](0018-shielddock-revision-2.md) (E1 to E18, features A to E), [ADR 0022](../decisions/0022-shielddock-classification-and-opt-in-budgets.md), [plan 0037](0037-daily-app-features.md) (site rules in the proxy tables). **Depends on [plan 0041](0041-dns-provider-wildcards-and-tunnel.md) track 41-D:** `Visitor()` is the one definition of a visitor's address. **Uses [plan 0039](0039-environments-and-members.md)'s** member list. **Migration:** `0024_app_guard.sql`. The four files 0023 to 0026 land first, in order.

## Goal

| Track | Roadmap line |
|---|---|
| 40-A | The shared base: the policy of an app and how it reaches a server |
| 40-B | "Request-ID tracing"; the log half of "Request logs and Cloudflare lookups" |
| 40-C | "ShieldDock app protection" (rate limit, IP rules, timed bans, probe packs, security headers, CDN-aware); rules, detections and auto-ban of "Proxy firewall in ShieldDock" |
| 40-D | "JS challenge"; "'Under attack' mode with a browser check" |
| 40-E | "country rules and presets"; "Tor and hosting networks blocked on sensitive paths"; "verified search engines never banned" |
| 40-F | The lookup half of "Request logs and Cloudflare lookups" |
| 40-G | Screens, step-up, alerts, console commands |

The lines are ticked when A to G are in. The lookup half of the Cloudflare line is marked "built, not tested against a real account" until somebody has run it with a real zone.

## Out of scope

- **Logpush, Instant Logs, Workers** (Phase 3 at the earliest), and changing anything at Cloudflare. The token here only reads.
- **Request logs or guard data for AI clients:** another open line, with its own ADR and per-token opt-in.
- **Resolving the visitor's address, DNS, tunnels, "can this domain be reached around Cloudflare":** plan 0041.
- **WAF body inspection, regular expressions in rules, user-ordered rules, replay, a bundled country database, automatic bans of address ranges:** rejected (ADR 0022, 0018 E11).
- **Host firewall, fail2ban, CrowdSec:** Phase 3 (0015 D12 to D16).
- **Third-party Caddy plugins.** P2-7 asked for an evaluation; the answer is none. Everything here is standard library code in the handler ServerDock already has.
- **The panel** takes another route in the proxy and never reaches this code.
- **Port 80** is answered by `serverdock_http` (redirect, ACME) and is neither guarded nor logged. It never reaches an app.
- **Cut in the review:** the "Top visitors" table (the request log answers it), the `auto` mode of the browser check (a newsletter would switch it on), /56 and /48 bans, upload of a country file (an action takes at most 64 KiB of input, `internal/actions/actions.go:31`).

## A. The base: policy and transport

**Where it runs.** In `serverdock_app` (`internal/agent/proxy/app.go`, `hosttable.go`), for domains, tunnel names and public ports, before redirects and site rules, on this server and on enrolled ones. An entry holds a pointer to its app's state; **nil means off and costs one nil check**. The entry also keeps, for every app, the time of the last request whose country cannot be known (one comparison of `visit.Via`; country rules need it). A change is a pointer swap, never a Caddy load.

**One policy per app,** plain data in a new package `internal/edgepolicy`, at most 48 KiB as JSON. **Rules for all apps are one more policy, service 0,** stored once per server and checked before the app's own. They are never copied into the apps' policies. **Policy 0 also carries `log_mb`,** so it exists on every server with `guard/1`, even without a single rule; without rules it switches nothing on for any app.

**`guard_put {service, version, policy}`** (`policy` null removes it):

1. The agent validates it again and **puts it in force at once** (one pointer swap for that service).
2. Then it saves `DATA/guard/<service>.json` (0600, temporary file, rename) and answers `{saved, reason}`, as `proxy_apply` does (`internal/agentops/proxyapply.go:293-302`). A full disk never stops "Under attack" from starting; the page then says "on, but lost at the next restart".

**The route or domain carries only `guard: <service id>`, and `closed: true` when the policy restricts who may visit** ("Only these", "Only through Cloudflare").

| The agent has no usable policy for a named service | Result |
|---|---|
| `closed` | 503 for **that app only** |
| not `closed` | the app is served; the page says "Not enforced"; an alert |

**`proxy_apply` is never refused because of a policy,** so one app's policy cannot stop the deploys of a server.

**Order.** The hub reads the policy from the database and sends it while it holds that server's route lock, so two saves cannot arrive in the wrong order. For a newly guarded app: policy first, then route. For a removed one, and for a deleted app: route first, then the policy right after it, not only at the next sync. At an agent's own start: the policy files, then `proxy-state.json`.

**On each sync:** all policies, then the routes, then the removal of policies the agent still holds and nobody wants (it lists them in `guard_read`).

- **This server counts too:** the same three steps run in `Routes.Load`, at start and when Docker is back (`internal/deploy/resync.go:208`, `:821`). Otherwise old files in `DATA/guard` would stay in force after a `state restore`.
- **The agent takes a lower version as well,** because a restored database has one. The route lock keeps the order, not the number.
- **One failed `guard_put` is recorded and shown.** It never ends the sync and never skips the routes.

**What fits in one request.** `proxy_apply` has its own request line limit of 256 KiB (`MaxProxyApplyRequest`, `internal/agent/v1.go`; every other op has 64 KiB). The largest request the other limits allow (200 names of 253 characters with every mark, 100 ports, the rules at their limit, and the fields of this plan and of 0041) is about 224 KiB, and one test builds it. It did not fit 64 KiB, so nothing has to be refused when it is saved. `applyRoutesOnly` (`routes.go:614`) must take the full form as soon as a route names a guard, and a changed `guard` or `closed` changes the route hash.

**"Enforcing" means confirmed.** The page says it only when the version the agent reported equals the saved one. Otherwise: "Not enforced on web1: last confirmed at 14:02", or "not confirmed since ServerDock started".

| Situation | `guard.set` for one app | Rules for all apps |
|---|---|---|
| Server offline | 409, as site rules do | saved; the page lists the servers that do not have it yet; sent at the next sync |
| Agent without `guard/1` | 409 `server_agent_old` | the same list |
| Clock of the server more than 2 minutes off (measured at each sync) | end times under one hour are refused, others get a warning | warning |

**An agent without `guard/1`** gets no new field. The hub sends the 503 page for restricted apps and leaves everything else out, next to `withoutRules` (`serversync.go:231`).

**State version 3.** One function decides the version of `proxy-state.json`. It is 3 when a route is `closed`, or a name uses the tunnel, a wildcard or DNS-01 (0041). An older agent refuses such a file whole. 40-A writes and owns the function; for 0041's names it calls `ApplyArgs.needsNewNames()` (`agentops/domainspec.go`).

**What the agent checks (security).**

- `service` is a number from 0 to 2^53, written in decimal as the file name. Nothing else becomes a path. No symlink is followed.
- Each op has its own `MaxResult`; all are EnrolledOK and only served when the proxy runs: `guard_put`, `guard_read` (256 KiB), `guard_unban`, `requests_read` (256 KiB), `requests_prune`, `netdata_put`. Each gets a line in `TestEnrolledAllowlistPinned`. `guard_read` returns the state of all apps in one answer and **the bans in pages of 1,000**, since 4,096 may not fit.
- **`guard/1` is announced only when the guard's handlers are set** in `agentops.Deps`, as `proxy/1` is with the proxy, so the stubs of 40-S never announce it.
- **The hub drops any answer about a service that is not assigned to that server.**
- The handlers are in a new package `internal/guardops`, linked by the server and the edge agent only. `TestSlimAgentDeps` (`cmd/serverdock-agent/deps_test.go`) forbids it, `internal/guard`, `internal/reqlog` and `internal/netdata` in the slim worker.

**Added by the security review of the ops** (each with a test):

1. A failed save or removal of a policy leaves no older file that a restart would take: the file is removed, else emptied, else the answer says that a restart brings it back.
2. `closed` with a policy that does not restrict answers 503. When a restriction is lifted, the hub sends the route first, then the policy.
3. One agent holds at most 512 policies and 8 MiB of them as JSON. 48 KiB is measured on the encoded form, which fits `guard_put`'s request line.
4. A saved policy is read only from a directory of mode 0700 and a regular file of the agent's own user without group or other write, its size checked first and the number inside equal to its name; temporary files are swept at a start.
5. Files that are not in force are listed by `guard_read` (`unreadable`).
6. Enrolling with another hub removes `DATA/guard`: service numbers collide.
7. No error and no log line quotes a policy.
8. `guard_unban` takes the ban's own address form (IPv4 unmapped /32, IPv6 /64), is scoped to service and domain, and succeeds when there is nothing to remove (`edgepolicy.BanKey`).
9. Pages of bans continue after a key, not a position; text a visitor chose is cleaned (`edgepolicy.VisitorText`).
10. A rollback to an older agent: see "Upgrade and rollback".

Track 40-C enforces "Only these" and "Only through Cloudflare" (`restrictionsEnforced` in `internal/agent/proxy/policy.go`); an app marked as restricted whose policy has not arrived stays closed.

## The visitor's address (the contract of plan 0041, track 41-D)

The app handler calls `Visitor(r, edge ClientEdge) Visit` **once** and hands the `Visit` on: `before(w, r, visit)`. This plan reads no address header and no `CF-` header itself. Country and Ray ID are `visit.Facts`.

| `Via` | Limits per visitor | Automatic ban | "Only these" / "Always allow" by address | Block by address | Country |
|---|---|---|---|---|---|
| Direct | on the address | yes, for the whole app | applies | applies | from the file |
| Direct, but `Local` (this machine or a private network) | on the address, at 10 times the limit | **never** | applies, with a warning when saving | applies | **unknown** for a private address |
| Proxy (one the admin named) | on the address | yes, for the whole app | applies | applies | from the file |
| Tunnel | on the address, per domain, **and a total for the domain** | yes, **for that domain only** | **never satisfied** | applies | from the file |
| Cloudflare | on the address, per domain, **and a total for the domain** | **never. Instead 60 requests a minute** for that address on that domain | **never satisfied** | applies to the claimed address | from the file, for the claimed address |
| Undeclared (Cloudflare, but the name is not marked) | **one shared bucket per app** | never | never satisfied | never matches | **unknown** |
| Unknown | the same shared bucket | never | never satisfied | never matches | **unknown** |

- **An address that came through Cloudflare is a claim, not proof.** A Worker of any Cloudflare customer can call this server's address directly and choose `CF-Connecting-IP` freely [1]. So a claim can slow a visitor down, never let one in.
- **Why no bans on the Cloudflare path:** ten requests for ten probe paths would ban any address the attacker names, and repeating them would double the ban. A tunnel is different: only zones in the tunnel's own account can use it (0041).
- **The other side of it:** somebody whose address is in a Block rule can get around it on the Cloudflare path by claiming another one. The form says so and points to Cloudflare's own rules.
- **The total for the domain** is there because an address that changes with every request never meets a limit per address (0041, section D, rule 1). Each limit, path limits included, has one for Cloudflare and Tunnel visitors without a pass: 100 times its rate. These totals and the shared buckets live in the app's own state, not in the table of addresses, so no flood of addresses can push them out.
- **The shared bucket** is always on when limits, the browser check or Under attack are on: 10 times the per-visitor limit. These visitors are asked for the browser check too; their pass is bound to host, day and the class "unknown".
- **Who has a pass is counted on the pass number, not on the address,** for Cloudflare, Tunnel, Undeclared, Unknown and `Local`. The number is random and part of what is signed (D). So forged traffic cannot use up a real visitor's limit, a real visitor leaves the shared bucket, and a pass that is passed around stays limited.
- **A `Local` peer** may be one person at home or a whole site behind somebody's own nginx. So it gets the higher limit and no ban. An allowlist with a loopback or private address warns: "everyone who comes through a proxy on this machine or network gets in".
- **Partly enforced** is the state word when undeclared or `Local` requests were seen in the last 10 minutes. It is only a message: nothing switches on or off by itself. The way out is "This name is behind Cloudflare" (0041's `domains.dns_set`) or naming the own proxy (below).
- **Cloudflare's ranges are exempt from bans only as the connection's own address,** never as a claimed one. A Worker that goes through a proxied name of another zone arrives with `2a06:98c0:3600::103` [1] and is Unknown (0041); one that calls our address directly can carry any address.
- **Only through Cloudflare** (switch per app): a Direct request to the app's domains gets 403, and so does the app's **public port**. The page shows how many were refused, since a new Cloudflare range that ServerDock does not know yet would show up there. It also says: "Other Cloudflare customers still get through; a tunnel closes this." Authenticated Origin Pulls is not recommended: it does nothing until our own proxy checks the certificate, which needs a plan of its own.

### Address allowlists and proxied names

"Only these" and "Always allow" **by address** need an address that proves itself.

- **`guard.set` refuses them for an app that has a proxied or tunnel domain** (`guard_edge_claims`): "shop.example.com is behind Cloudflare, so ServerDock cannot prove who a visitor is. Use an access rule in Cloudflare for this name."
- **The other way round too:** marking a name proxied, adding a proxied or tunnel name, or moving one to the tunnel is refused while the app has such a rule. 0041 owns those actions and calls one helper, inside its own transaction:

  ```go
  // internal/deploy/edgecheck.go. Nil: allowed. 41-S creates this stub, which allows everything;
  // 40-G fills it in and owns it.
  func CheckEdgeChange(ctx context.Context, tx *sql.Tx, service int64, host string, to EdgeKind) error // EdgeProxied, EdgeTunnel
  ```

  Called by `domains.dns_set` (proxied on), `domains.add` (proxied or tunnel), `domains.set_via` (before the state `moving`) and `domains.move` (a proxied or tunnel name to an app that has such a rule).
- **An app with a direct and a proxied domain** counts as proxied, whole. The rule says who may reach the **app**. On the proxied name it could only refuse everyone or be an open side door. The two clean ways are named in the refusal: an access rule at Cloudflare for the proxied name, or a second app for the private name.
- **If both ever meet** (an old state, a race), the agent stays closed: a claimed address satisfies no list.
- **An "Always allow" rule for all apps** may be saved, but by address it does nothing on the Cloudflare path or through a tunnel. The form names the apps where that is so. `CheckEdgeChange` looks only at the app's own rules.
- **Block and limits work on such an app, and bans as the table above says.** What is learned from a claim stays on that domain, ends by itself and never touches direct traffic.
- **"Only these countries"** is stored as a Block of all others, not as an allowlist. It is allowed on proxied names, and the form says what it is: "a filter, not a lock: a VPN or another Cloudflare customer gets around it".
- **It would refuse every visitor of a site behind an unmarked Cloudflare or an own nginx,** because their country is unknown. So saving it is refused (`guard_country_unknown`) while Undeclared, Unknown or private `Local` requests were seen in the last 10 minutes; for a rule for all apps, on any app. The message names the fix: mark the name as behind Cloudflare, or name the proxy. If such requests start later, the page says "Partly enforced" with the same fix.

**A proxy of the admin's own** (0015 D2, "custom edge"): at most 16 ranges and one header, `X-Forwarded-For` or `X-Real-IP`. 41-D resolves it, this plan stores and checks it and fills `ClientEdge.Trusted` and `ClientEdge.Header`, only for names that are not proxied or tunnelled. Refused: a range wider than /16 (IPv6 /32), and one that **overlaps ServerDock's container networks**, since any app could then forge addresses. Wider than /24 gets a warning: "anyone who rents an address here can forge visitors". 0041's release note about sites that run their own proxy needs this setting in the same release.

## B. Request IDs and the request log

### Request IDs

- Per app: `off`, `separate` or `replace`. The ID is 32 hex characters, 8 of the time and 24 random, so a search knows which piece of the log to open.
- **`separate`** (default for new apps): the app gets `X-ServerDock-Request-Id`; the visitor's own `X-Request-Id` stays untouched. **`replace`**: ours goes in `X-Request-Id` and the visitor's is dropped. Some webhook senders sign that header, Mercado Pago for one [2], and the form says so. A visitor's value is never used as our ID.
- The response carries our ID, also on the 403, 429 and browser check pages.
- **Existing apps stay off. Creating an app never fails because of this:** the setting is stored, and on an older agent it starts after the update.
- **`requests.trace {id, service?}`** finds the line in the request log, then the ID in the output of the project's containers (the existing bounded tail: 5,000 lines, 20 services). It says "output is kept only since 14:02" instead of "nothing found", and that calls between containers show up only if the app forwards the header.

### What is written

- Per app: **Off** (default), **Errors only** (status 400 and up, and what the guard refused) or **All**, with "keep 1 in N" (1 to 1,000) for successful requests.
- **At most 20 error lines and 10 refused lines a second per app.** The rest are counted, so a flood of 404s cannot push an attack out of the log. Lines dropped because the disk is slow are counted too, and the page shows both numbers.
- **One JSON line,** at most 1 KiB: time, ID, method, domain as configured (never the `Host` header as sent), path, status or `aborted`, duration, bytes, visitor address and `Via`, country, user agent (200 characters), Ray ID, the guard's decision and rule.
- **Never:** query strings, any other header, `Referer`, cookies, bodies, logins, panel hosts.
- **Secrets in paths** (changed after the security review of 40-B: the words matched only at the start, and long runs of one kind were written). Written as `[hidden]`:
  - everything after a segment `hooks`, `webhook`, `webhooks`, `reset`, `invite`, `invites`, `invitations`, `activate`, `verify`, `confirm`, `confirmation`, `magic`, `token`, `share` or `unsubscribe`, **at any depth** (`/api/v1/reset/[hidden]`), alone or between `-` and `_` in the segment (`/password-reset/[hidden]`), whatever the case, `;` part or encoding. So a readable page below such a word (`/blog/share/…`, or below the slug `how-to-reset-your-router`) is hidden too, though the slug itself is shown;
  - everything after the app's own prefixes (up to 16, matched at the start of the path);
  - **a random (version 4) UUID** (UUIDs can be shown again per app);
  - a segment with 20 digits in a row, or 20 letters in a row in both cases;
  - a segment of 20 characters or more that mixes letters and digits, **unless it reads as ordinary words**: pieces between `-`, `_`, `.` or spaces, at least two of them words (lower case, or one capital first), the others numbers, and at most one other piece of 8 characters or fewer (a build hash). So slugs, dates and file names with a build hash stay readable.

  A short code elsewhere, or a token made of words, can still get in, and the page says so.
- **Visitor addresses are personal data.** Per app: full, shortened (/24, /48) or none.

### The recorder

- `reverse_proxy` often **returns** a failure instead of writing it: for a dead or slow app the 502 or 504 is written later by Caddy's server (`server.go:792`), outside our handler. A visitor who leaves gives 499, written by the proxy itself (`reverseproxy.go:741`) or returned (`:1774`). A response that breaks midway ends in `panic(http.ErrAbortHandler)` (`:1386`).
- So `after(err, finished)` runs **deferred**, takes the returned error and reads its status. It calls no `recover`: with `finished == false` it writes `aborted`, and the panic goes on. Only the guard's own code has a `recover`, and that one lets `http.ErrAbortHandler` through.
- The wrapper keeps `Unwrap`, so WebSockets, streaming and `Flush` work. It comes from a pool. A WebSocket is logged when it ends.

### Files and writing

- `DATA/requests/<service id>/`, 0600, on the server that serves the app. Two segments of 5 MB, so 10 MB per app; **200 MB per server** (50 to 2,000), beyond which the oldest segment of the largest app goes. Kept at most 7 days (1 to 30). **Busy apps keep less:** the page shows "goes back to 14:02", not a promise of days.
- **At most 40 logged apps per server.** Each has two 4 KiB buffers, made at its first request. A full one is written by a goroutine of its own, so no request waits for the disk, while the second fills; if both are full, the line is dropped and counted. At most one such goroutine per app and 40 in all; no lasting goroutine, no timer (changed after the systems review of 40-B: the request that filled a buffer waited on a stalled disk). **B2 tests a stalled disk at 1,000 requests a second before the buffer size is fixed.**
- One lock per app for write, rotate and flush; one per server for the total. Free disk (1 GiB, below which nothing is written) and the total are looked at only when a buffer is written or a segment rotates.
- A normal stop writes the buffers out, for at most 2 seconds, so a hung disk cannot block it. A crash loses up to 8 KiB per app.
- **Age is enforced on the server itself:** at start and at rotation. The daily housekeeping job sends `requests_prune` with the **full list of what to keep** (service and days), and everything else is deleted, so an app deleted while its server was offline leaves nothing behind. This joins the list of unattended destructive actions (`docs/security.md:346`) as `requests.prune`.

### Reading

- `requests_read` returns pages of at most 200 lines, newest first, through one fixed 64 KiB buffer, with a cursor of segment and offset ("that part of the log is gone" when it was rotated away). One read at a time per server, and the next waits its turn; one search at a time per user in the hub.
- **The agent gets only filters on time, status, method, address and ID.** Pattern, text, path, decision and Ray ID are applied by the hub **after** it has removed the app's secret values, as `logs.search` does (`internal/deploy/livelogs.go:380-385`). The cursor counts lines read, not lines found, so nothing tells whether a secret was there. A search stops after 5,000 lines or 20 seconds and says how far it got.
- `logs.search` gets `sources: ["output", "requests"]`; left out, it means `output`, as today.
- **Members and API tokens see no visitor addresses,** and cannot filter by one, unless an admin switches it on for the installation. The switch names who will see them.
- Neither the support bundle nor ServerDock's own backup holds request logs. Lines go through `agent.CleanLogText`, in the CLI too.

## C. Rules, limits, bans, headers, detections

### Rules

| Action | Meaning | Needs |
|---|---|---|
| **Always allow** | by address: skips everything below, never logins or maintenance. By path only: skips bans, limits and the check, **not** Block or Only these | an address or a path; never only a user agent, method or country |
| **Block** | 403 | any condition |
| **Only these** | everyone else gets 403 | addresses only |
| **Limit** | its own rate | a rate |
| **Browser check** | see D | a path, a country or a network kind |

An end time on the only "Only these" rule of an app would open it to everyone when it ends. Until the rule is saved without one, the app is closed and says why.

- Conditions: addresses and CIDRs, countries (in or not in), network kind (Tor, hosting), path prefix, method, text in the user agent. All must match; values inside one are alternatives. An optional end time. 32 rules per app and 32 for all apps; 1,500 CIDRs per policy and **5,000 per server**.
- Each rule is on, off or in **watch**, which only counts and marks the log line. That is the roadmap's "log" rule.
- **Fixed order,** pinned by a test. The rules for all apps come before the app's own inside each step:
  1. `/.well-known/serverdock/`
  2. the way in: Only through Cloudflare, a closed public port
  3. Always allow by address
  4. Block
  5. Only these
  6. active ban (not on excluded prefixes; limits still count there)
  7. sensitive paths, probe pack
  8. limits per visitor, per /48, and the total of a domain
  9. browser check
  10. limit of the whole app
- A new rule or ban does not end a WebSocket or a download that is already running. The page says so.

### How paths are matched

Caddy cleans a path only inside its matchers and rewrites. `reverse_proxy` copies the URL as it came (`reverseproxy.go:1642-1661`), so **the app gets the raw path**. Therefore, on our own cleaned form:

- **What restricts** (Block, sensitive paths, probe pack, limits, check rules) matches when the raw **or** the decoded, cleaned, lower-case form matches, so `//login`, `/login;x`, `/LOGIN` and `/x/%2e%2e/login` do not slip past. "Cleaned" also cuts each segment at the first `;`, or `/login;x` would miss a match on whole segments.
- **What loosens** (Always allow by path, excluded prefixes) never matches when the raw path holds `%25`, `%2f`, `%5c`, `%2e`, `;`, `\`, `//` or a dot segment, or when cleaning changed it.
- Prefixes match on whole segments. A table test and a fuzz test cover both directions.

### Limits

- **Per visitor** 600 a minute, burst 100, when switched on. **Per IPv6 /48** ten times that, since one person can hold 65,536 /64 networks. Up to 8 path limits, with presets for forms: sign-in 10 a minute, password reset 5, contact form 5, search 60.
- **The whole app** (optional) comes last, counts only what passed everything before, and keeps a quarter for visitors with a pass, so a flood does not lock out people who are already in. 429 with `Retry-After`.

**What a pass counts on** (for the builder of 40-C; from the security review of D's tokens). `appPolicy.passHolder(r, visit)` (`proxy/challenge.go`) says whether the request has a pass, its `class` (1 proven, 2 claimed, 3 none), its `number` and `byNumber`. It does not change the request; `check` removes the cookie, and `stripPass(r)` does so where `check` is not called.

- **Direct and Proxy** (`byNumber` false): every limit counts **on the address**, never on the pass number. A pass changes only which limit applies (no "without a pass" limit, the quarter of the whole-app limit).
- **`Local`, Cloudflare, Tunnel, Undeclared, Unknown** (`byNumber` true): counted on the pass number, **and** every such request of a pass holder counts in a **total per domain for pass holders**, at 100 times the limit's rate, kept in the app's own state. It is on whenever a per-visitor limit is, and **always under "Under attack"**, since a new pass is nearly free and the whole-app limit is optional.
- `check(w, r, visit)` is called after Block, "Only these" and "Only through Cloudflare" (order steps 4, 5 and 2), at the latest at step 9. **Step 1 does not answer `/.well-known/serverdock/challenge`:** `check` does, also for a visitor who is always allowed or a verified search engine, and the path never reaches the app. Apart from that path, `check` is not called for those two.
- A matched "browser check" rule, and the sign-in detection, call `checkRule(w, r, visit, every)`, `every` for a rule with a path.

### Probe pack, strikes and bans

- **The pack:** literal paths scanners ask for (`/.env`, `/wp-login.php`, `/.git/config`…), 404 and one strike. Each path can be switched off. **Sensitive paths** (16 prefixes, presets for sign-in pages): Tor, hosting networks and known tool user agents get 403 there, without a strike.
- **What is a strike:** a probe hit, or a 404, 405 or 410 **from the app**. It counts only when `Sec-Fetch-Site` is not `cross-site`, `Sec-Fetch-Dest` is absent, `document` or `empty`, the path is not an excluded prefix, and it is a **path this visitor has not been counted for yet**. So images on a hostile page, a page with broken pictures and a webhook sender ban nobody.
- **Never a strike:** ServerDock's own answers (login, maintenance, 403, 429), and failed sign-ins, which are alerts only (0018 feature A).
- **The numbers:** 10 different probe paths in 10 minutes, or 30 different missing pages in one hour. A ban lasts 15 minutes and doubles up to 24 hours. IPv4 /32, IPv6 /64.
- **On the Cloudflare path the same numbers and times lead to 60 requests a minute** for that address on that domain, never to a 403. A visitor with a pass is not touched by it. The list of bans shows these as "Slowed".
- **A ban does not cover the excluded prefixes** (`/webhook` and the like). Otherwise ten webhooks aimed at ten probe paths would lock out the sender, GitHub for one. The limits still count there.
- **On a public port, which is plain HTTP, there are no bans:** browsers send no `Sec-Fetch` headers there. Such a visitor is limited to 10 requests a minute for the same time.
- **Off, watch or on.** Switching on starts with 24 hours of watch, which can be skipped. The probe pack and the bans each have their own 24 hours.
- **Never banned:** Always allow, `Local` peers (loopback, private, the server's own), Cloudflare's as a connection, verified search engines (E). A Block rule by a person still applies to all.
- **Search engines on the Cloudflare path** are only claimed ones. There, all of them together share one bucket per domain, with the limit of one visitor, also Under attack. So a forger who claims Googlebot's address gains little; the real one may get 429 meanwhile. For Direct, Proxy and Tunnel the address alone is enough.
- **Ranges are suggested, never banned by themselves:** 4 bans in one /24 or /48 within an hour show "Block this range?" (0018 E11), with a note when a search engine is in it. Only bans of Direct, Proxy and Tunnel visitors count; forged addresses could otherwise suggest blocking a mobile carrier.
- **Honest limit, shown on the page:** a scanner that pretends to be cross-site is never banned. It gets 404 and the limits.
- Bans live in memory. A restart or an update forgets them, along with strikes and passes, and the page says so. Each ban shows its reason, scope, first time, strikes, end and "still trying".

### Security headers (0015 P2-4)

Off by default. `X-Content-Type-Options`, `Referrer-Policy`, `X-Frame-Options` (or `frame-ancestors`), `Permissions-Policy` from a few presets, and HSTS **only on HTTPS**, with a warning before a long time. A header the app sets itself is never changed.

**As built (40-C):** HSTS is added only where this server ends TLS itself, so not behind the tunnel or an own proxy that does. The detections (C4) were built with the track, before the load test. `make guard-load` hands the requests to the handler in one process (no connections), with a country rule and the log, once more with a disk that takes no write until the end. Result (2026-12-23, 4 cores, load 10 to 20): resident memory after the run over "off" +1.7 MB core, +2.0 MB full, +2.4 MB with the blocked disk; peak +15, +12 and +18 MB; the app's limit held within 3 %; visitors with a pass were all answered. The check of a rule that restricts paths also looks past a `.php` script segment. The sign-in check needs 5 of its 20 networks to be proven ones or visitors of this server's tunnel, so an app reached only through names marked as behind Cloudflare does not get it. "Under attack" lasts until its end and at most 25 hours from the agent's receipt of the policy (monotonic clock). A request up to 10 seconds behind another one counts at the later time; further back is a clock set back.

### Detections (C4, built last, after the load test)

- **Distributed sign-in abuse:** 100 answers of 401 or 403 from the app, from 20 or more networks, on a sensitive path in 10 minutes. An alert, and the browser check on that path for 30 minutes when bans are on.
- **Range attack:** the suggestion above, with an alert when Under attack is on.
- **Slow scan:** 60 different missing pages in 24 hours. It lives in the strike table, whose oldest entries go first, so **it does not work during a large attack**, and the page says so.

## D. The browser check and "Under attack"

**Under attack** is one button with an end: 1 hour by default, 24 at most, compared on each request. It switches on, whatever is configured: the check for the whole app, the default limits for everyone, excluded prefixes and pass holders included, and 60 requests a minute for visitors without a pass. A `Local` address without a pass gets ten times that, 600, since a whole site may stand behind it.

- **For the whole app, only page views see the check:** GET and HEAD with `Sec-Fetch-Mode: navigate` or `text/html` in `Accept`, over HTTPS or the tunnel. API calls, webhooks, `Authorization`, WebSockets and the excluded prefixes (`/api/`, `/webhook`, `/hooks/`) do not see the page, **but the limits always count them**, because a visitor chooses these headers.
- **For one path** (a rule, or the sign-in detection), **every method** without a pass is refused: 403 with a link to the page. (As built: a page view gets the check page itself with that 403, so a person needs no extra click.) Otherwise password stuffing, which is a POST, would never meet it.
- **Never asked:** Always allow, verified search engines. On the Cloudflare path the latter only within their one shared bucket (C).
- **The public port:** a pass needs HTTPS. While the check or Under attack is on for an app that has a domain, its public port answers 403, and the form says so before saving. An app with only a port cannot have the check; Under attack then means the strict limits.

**The page** answers 503 with `Retry-After`, `noindex` and `Cache-Control: no-store`. About 3 KB, nothing from outside. CSP: `default-src 'none'`, the script by its hash, `form-action 'self'`, `frame-ancestors 'none'`. A short SHA-256 proof of work, on average at most 2 seconds on a cheap phone (the time varies; some visitors wait several times that), posted to `/.well-known/serverdock/challenge`.

**Without JavaScript:** a **Continue** button in a plain form that works 8 seconds after the page was made; pressed earlier, it says how long to wait. 5 passes per network and 20 per /48 in 10 minutes. Undeclared and Unknown visitors have no network of their own and share 60 per app in 10 minutes. One app may use at most half of the 1,024 places. No picture and no puzzle: the W3C describes how those shut people out [3]. A script can take this path too; the quota and the limits are the answer to that.

**Tokens.** Seed, form token and pass are HMACs with **three different labels** and length-prefixed fields: service, host, visitor network (or class), time. **The pass has one more signed field, the pass number,** 16 random bytes on which its limit is counted; unsigned, a visitor could change it for a fresh limit each time. They are compared in constant time, so none can stand in for another. The return path is inside the signed token, must start with one `/` that is not followed by `/` or `\`, and is written through `html/template`. The key is 32 random bytes in memory.

**The pass:** `__Host-sd_pass`, Secure, HttpOnly, SameSite=Lax, today's and yesterday's day accepted, removed before the app sees the request.

**Accessible:** a real heading, a live region with the state, no movement, zoom and high contrast, focus never moved.

**Another site cannot steer through the check** (security review). `?to=` counts only when `Sec-Fetch-Site` is `same-origin` or `none`, else "/", and there is no page at the check's path while nothing is asked. A check page for any other request (also from a browser that does not send that header) is served with `Content-Security-Policy: sandbox allow-scripts allow-forms`: what it leads to then counts as another site's request, so the app's `SameSite=Strict` cookies stay away and `Sec-Fetch-Site` says `cross-site`.

### The tokens (design of track 40-D, for the security review)

**Key.** One key per process (server or edge agent), not per app: 32 bytes of `crypto/rand`, made at the first token and held in memory only. Service and host are inside every MAC, so a token of one app or name is worthless at another. There is no rotation while the process runs: the short life below bounds a token, and a restart or an update makes a new key. All seeds, form tokens and passes then stop being valid, and visitors are checked again. A change of policy, a proxy reload and a route switch keep the key.

**MAC.** HMAC-SHA-256, full 32 bytes, over a label and then each field, every one of them length-prefixed (2 bytes). The labels are `sd seed v1`, `sd form v1` and `sd pass v1`. It covers **every field of the token** (version, time or day, pass number, return path) and, beside them: **service** (8 bytes, 0 for an app that only has rules for all apps), **host** (the requested name, normalised; the cookie is per name anyway), **`attack_until`** (8 bytes, 0 while "Under attack" is off) and **visitor**: one class byte, then the network. Class 1 is an address that proved itself (Direct, Proxy, `Local`), class 2 a claimed one (Cloudflare, Tunnel), both with the **/24** (IPv4) or /64 (IPv6); class 3 is Undeclared and Unknown, with no address. So a claim never yields a pass for the direct way. Because of `attack_until`, passes, seeds and form tokens made before are **not accepted while "Under attack" is on** (or after its end changes, until the next change). Passes from before an attack work again after it, within their day; passes earned during it do not.

**Seed and form token** are `base64url(version | issued (4 bytes, unix seconds) | pass number (16 random bytes) | return path | MAC)`. Both are made for one page, with the same number, time and path. They are valid for 1 hour (more than 60 seconds in the future is refused). The form token is not accepted until 8 seconds after `issued`. The return path is the request's escaped path and query, at most 1,024 bytes, else `/`. It is checked when the token is made **and** when it is redeemed: it starts with one `/` not followed by `/` or `\`, and has no control character, space or `\`.

**Proof of work.** The puzzle `c` is the first 16 bytes of the seed's MAC in base64url, so it cannot be computed before the page was served. The answer `n` is 1 to 16 decimal digits such that SHA-256 of `c + ":" + n` starts with 16 zero bits. Checking it costs two HMACs and one hash.

**Pass.** `base64url(version | day (4 bytes, days since 1970 UTC) | pass number | MAC)`, 71 characters. `day` is that of the token's `issued`; today and yesterday are accepted, so a pass lives 24 to 48 hours. Its limit is counted on the pass number.

**Replay and sharing.** Nothing is stored per visitor before the check, and a used token is not remembered. A replay gains nothing, because the pass number comes from the token: the same solved seed or the same form token always yields the same pass, with the same number and so the same limit. One served page is at most one pass number. A pass that is copied works only from the same /24 or /64 (classless visitors: see above), for the same name. **A pass is cheap to make, so it never opens a fresh limit** (section C, "What a pass counts on"). Passes by the form are also counted against its quota, on the address (/32 or /64, and the /48), not the /24.

**A changed address.** A pass cookie that is sent and not accepted, or an answer whose token does not match, gets a fresh page that says why (the address changed, or the site tightened its check). The script solves such a page by itself once; on the second one in a row (within 10 minutes, counted in the tab's `sessionStorage`; also when that cannot be read) it explains and waits for the button. So nothing loops.

**The POST** (`/.well-known/serverdock/challenge`) is answered only **after Block, "Only these" and "Only through Cloudflare"**, and has its own limit: 30 a minute per /32 or /64, 300 per /48, 600 per app for visitors without an address. Its table has 1,024 places and, when full, lets the request through: verifying is cheap, and a full table must not shut people out. The body is at most 2 KiB.

**Plain HTTP behind a hop.** When the tunnel, Cloudflare or the admin's own proxy says the visitor came over `http` (`X-Forwarded-Proto`, `CF-Visitor`), no pass could be kept: a page view is sent to `https://` once (marked by a 20 second cookie), and after that, or for anything else, a plain message says that HTTPS is needed. An app with no HTTPS at all shows the browser's connection error after the redirect. The form without JavaScript gives claimed addresses at most half of its 1,024 places. An app without any protection is not looked at, so a `__Host-sd_pass` left over from before reaches it; the value is of no use to it or anywhere else.

**Cookie.** `__Host-sd_pass=<pass>; Path=/; Max-Age=<to the end of tomorrow, UTC>; Secure; HttpOnly; SameSite=Lax`. A request with more than one of this name has none, and the length is checked before any HMAC. It is removed from the request before the app sees it, also while the check is off. Every MAC is compared with `hmac.Equal`. No token or cookie value is logged or put in an error.

**What it does not stop.** The check **stops only simple scripts; a browser-driven bot passes**, and a script that solves the puzzle does so far faster than a phone. The screens and the guide say so in these words. With claimed addresses a forger can get passes without end, since each claimed network is new; the domain's total for pass holders is what holds then. The solving time is an average, not a maximum. A script that does not pose as a page view is never asked: it meets only the limits.

## E. Network data

| Data | Source | In the release? | Update |
|---|---|---|---|
| Search engines: Google | Google's crawler ranges [4], CC BY 4.0 | yes | each release |
| Hosting networks and Bing | AWS (EC2) [6], Oracle [7], Google Cloud; Bing [5] | no: the hub downloads them from the publishers | off; "Download now", or weekly with the daily run |
| Tor exits | `check.torproject.org/torbulkexitlist` [9] | no | off; daily once switched on |
| Country | DB-IP "IP to Country Lite" [10] | no | off; "Download now", or monthly |

- **Country rules use only the file.** The country Cloudflare sends (`XX` unknown, `T1` Tor [1]) is shown in the log, marked "from Cloudflare". It decides nothing until a real zone has shown that a visitor's own `CF-IPCountry` is removed.
- **Why DB-IP:** CC BY 4.0, no account, no key, a link to DB-IP.com wherever results are shown [10]. MaxMind needs a key and asks to delete old copies within 30 days [11], which a server that is switched off cannot promise.
- **Downloads follow ADR 0022, point 7, in full, for every download:** one address in the binary, through `netpolicy`, only public addresses, no redirect, no environment proxy, a timeout, a cap (Tor 512 KiB; country 64 MB unpacked), a minimum count, refused under half the last size, one bad line refuses the file, parsed again at start. DB-IP's file name has the month in it; the current month is tried, then the one before. Tor data older than 7 days is no longer applied.
- **No RAM for the country file.** The hub reads the CSV as a stream (it must be in order, else it is refused) and writes a file of fixed rows: the first address of a range and two letters. Each range ends where the next begins, a gap gets a row "unknown", and neighbours with the same country become one row. The agent keeps every 256th key and reads one block per lookup, with pooled buffers.
- **Keys:** 4 bytes for IPv4 and **8 bytes for IPv6**, the /64. A range that begins inside a /64 counts from the next one, so such a /64 has the country of its first address.
- **The cap is 16 MiB.** The arithmetic, for the 711,243 rows of December 2026 [10]. How many are IPv6 is not published, so all are counted at the larger size, 8 + 2 = 10 bytes:

  | | Rows | File | Index (8 bytes per 256 rows) | Pieces of 32 KiB |
  |---|---|---|---|---|
  | No gaps, nothing merged | 711,243 | 7,112,430 B = 6.8 MiB | 2,779 keys = 22 KB | 218 |
  | Worst case, a gap after every row | 1,422,486 | 14,224,860 B = 13.6 MiB | 5,557 keys = 44 KB | 435 |
  | At the cap | 1,677,721 | 16 MiB | 6,554 keys = 52 KB | 512 |

  One block is 256 × 10 = 2,560 bytes. With 16-byte keys the worst case would be 24.4 MiB. **The download cap is 64 MB:** the CSV has 29.6 MB now and had 23.6 MB in January, about a quarter more in a year, so 40 MB would be reached in about 16 months and 64 MB in more than three years. It is read as a stream, so the cap costs no RAM.
- **A slow disk must not stop the sites.** At most **8 lookups at a time, each waiting at most 50 ms**. Then the country is unknown, and it is counted. The answer is kept with the visitor's rate bucket (2 bytes), so a visitor costs one lookup.
- **Unknown country** never matches "Block these countries". For "Only these countries" it is refused, with 503 instead of 403 when the lookup itself failed, since that passes.
- **The file must be on the server that needs it.** The agent reports the file's hash in `guard_read`. Saving a country rule is refused until that server has the file: "Sending country data to web1", with progress. The same when an app is put on another server. After a sync, a server with another hash gets a `netdata_refresh` job. The transfer is **not** part of the sync, which has 3 minutes in all (`serversync.go:31`).
- **`netdata_put`:** pieces of 32 KiB with an offset and a final SHA-256, about 220 for a country file and at most 512. The old file stays until the new one is checked. An interrupted transfer continues at the next job.
- **Only Google's list is in the release,** because only its page states a licence for reuse; for AWS, Google Cloud, Oracle, Azure and Bing nothing clear was found, so nothing of theirs is in the repository or the release, and each server's owner downloads them. It is sorted binary data searched where it lies; `build/netdata-gen` writes it with its date, and `NOTICE` carries the attribution.
- **Hosting networks and Bing** is one switch. The addresses are compiled in; JSON is read as a stream; per source a cap, a minimum count, and refused under half the last size or above twice its ranges or addresses (small lists have a floor; removing the data is the way to take such a list). A source that fails keeps its last good list and is named; the others are taken. The lists become one file of at most 150 KiB, held in memory on a server, parsed again at start, and sent with `netdata_put` like the country file. A server without it says "not downloaded", never "no match". Search engines are asked before hosting networks, since Bing's addresses are in a hosting network too. The state is in `meta`, as the `netdata` table has rows for Tor and country only.
- **Not included: Microsoft Azure.** Its file's name changes every week [8], so there is no fixed address to compile in; the list's page says so.
- **Presets:** only my country, the EU and EEA, chosen countries.

## F. Cloudflare lookups

- Up to 8 zones, each with a zone ID (32 hex characters) and **a token of its own**: Zone → Analytics → Read [12]. Another table and form than 0041's DNS token; neither falls back to the other. ServerDock cannot see what else a token may do, and says so. The token is checked by one real query before it is stored.
- **`cf_analytics.lookup {zone, kind, value, from, to}`**: a Ray ID, an address, or "blocked at Cloudflare" for a domain, from `firewallEventsAdaptive` [13]. Fixed query texts; the user's values are only variables. **The field with the query string is never asked for,** and paths go through the hiding of section B. The dataset is there on every plan, Free included; the grouped one (`firewallEventsAdaptiveGroups`) is not, so it is not used [16].
- **Ray IDs:** the server gets one with the place of the data centre (`230b030023ae2822-SJC`), and that suffix can differ from the one the visitor sees [1]. So the log search and the lookup compare only the part before the dash. A Ray ID is not guaranteed to be unique [19], and one request gives one event **per rule that matched**, so the answer is always a list.
- **Range:** Cloudflare documents at least 31 days of data [16] and up to 30 days in one query on Free and Pro [14]. The real limits of a zone come from the settings node (`enabled`, `maxDuration`, `notOlderThan`) [15] and are kept for a day. If the range was cut, the answer says to what.
- **Limits:** 20 lookups a minute here, against Cloudflare's 300 per 5 minutes [16]; after a 429, 5 minutes of quiet. An answer with HTTP 200 can still hold errors, so they are always read.
- **Honest wording:** "sampled by Cloudflare". Nothing found reads "Cloudflare has no security event for this Ray ID. That does not prove that the request reached your server", with a link to the request log.
- **The client** uses 41-A's transport in `internal/cloudflare` (fixed host, public addresses, **no redirect**, 10 seconds, 1 MiB) and never passes on Cloudflare's error text. Only when a person presses the button.
- **Unconfirmed until a real account is tried** (40-F is built from the documentation and a fake):
  - the field names (`rayName`, `ruleId`, `clientRequestHTTPMethodName`, and the filters on Ray ID, address, host and action) and the action names (`managedchallenge` or `managed_challenge`; both are asked for);
  - the format of `availableFields`;
  - how `clientRequestPath` is escaped;
  - that the token's permission is enough;
  - how sampling looks in an answer.

## G. Screens, step-up, alerts, console

- **Service › Protection:** the state (Off, Watching, Enforcing, Partly enforced, Not enforced, with the reason), Under attack, limits, bans, rules, sensitive paths, browser check, headers, counters. Where bans are left out on enrolled servers (question 5), the page there says "Bans and the probe pack are not available on this server".
- **Service › Requests:** the list with filters, a detail panel, and from a row **Block…** (address or country, prefilled, with an end time) and **Look up at Cloudflare**; the settings of the log and the ID.
- **ShieldDock:** protection of all apps, active bans with Unban and **View requests**, rules for all apps with the servers that do not have them yet, network data, Cloudflare zones. `shield.status.app_protection` stops saying `not_available`.
- **Step-up.** `Guard` joins the field table of `shield.Classify`, inside the write, with the `version` compared. Weakening, so a passkey or code:
  - removing, disabling, shortening or narrowing Block, "Only these", a limit or a check; adding Always allow;
  - raising a limit; bans, check or headers to a lower mode; ending Under attack early; unban;
  - switching off "Only through Cloudflare"; any change of a trusted proxy;
  - log off, fewer days, fewer hidden prefixes, UUIDs shown, fuller addresses, addresses for members;
  - more excluded prefixes, fewer sensitive paths, a probe path switched off;
  - a Cloudflare token; accepting a refused Tor list.

  Tightening asks for nothing.
- **Nobody locks themselves out:** the panel is not behind the guard. Before saving, the rules are tried against the address of the person saving, and the form wants a tick if they would be refused. Bans start in watch and always end; Under attack always ends.
- **Console** (0018 E15): `serverdock shield off <project/app>` keeps the rules (`enabled = 0`); `serverdock shield unban <address>`. They run as the service user; root gets the command to type. While the server runs they leave a request file in `DATA/run/shield/` and say **"requested"**, not "done". ServerDock looks for it when a request is refused, at most once a second. Audited, with a loud alert. On a remote server with the hub away, a restart of the agent clears bans; rules stay until the hub is back.
- **Alerts** of kind `shield`, one per episode, without addresses: distributed sign-in abuse, ban table full, protection not enforced, log dropping lines, country data missing. The hub asks `guard_read` from the metrics collector's 10-minute hook, which also fires when no service runs here (`internal/metrics/metrics.go:312-328`), only for connected servers with a guarded app, in one short goroutine with a 10-second limit. The proxy acts at once; the message can be 10 minutes late.

**Actions.** None of these is offered to MCP clients, webhooks or change requests.

| Action | Policy | API token | Member (0039) |
|---|---|---|---|
| `guard.get` (state, settings, counters of one app; no visitor address) | read | write scope | **yes** |
| `requests.search`, `requests.trace` | read, audited | write scope, no addresses | **yes**, no addresses unless switched on |
| `logs.search` with `requests` | as today | the same | the same |
| `guard.set`, `guard.rules_set`, `guard.attack_set` | mutate, session only, classified | no | no |
| `guard.bans`, `guard.unban`, `guard.overview`, `guard.settings_set` | admin, session only | no | no |
| `netdata.status`, `.set`, `.refresh`, `.remove`, `.tor_accept` | admin, session only | no | no |
| `cf_analytics.list`, `.zone_set`, `.zone_remove`, `.lookup` | admin, session only | no | no |
| `requests.prune`, `netdata.run_refresh`, `shield.console_apply` | system or console only | no | no |

The three names with "yes" go into `internal/actions/member.go`.

## Data model (`0024_app_guard.sql`)

Additive: five new tables, nothing rebuilt. The form before this one ran cleanly after 0023 and before 0025 on an empty database. **This form, with two watch columns instead of one, still has to be run;** step 40-S does so on an empty and on a filled database before anything builds on it.

```sql
-- 0024: app protection, request logs, network data and Cloudflare lookups (plan 0040).
-- Never edited once merged. Times are INTEGER unix seconds (UTC).

-- The protection and log settings of one app. No row: everything off.
CREATE TABLE app_guard (
	service_id          INTEGER PRIMARY KEY REFERENCES services(id) ON DELETE CASCADE,
	version             INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),       -- compared by every write, reported by the agent
	enabled             INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),  -- 0: `shield off`; the settings stay
	-- The way in.
	cloudflare_only     INTEGER NOT NULL DEFAULT 0 CHECK (cloudflare_only IN (0, 1)),
	proxy_header        TEXT CHECK (proxy_header IS NULL OR proxy_header IN ('X-Forwarded-For', 'X-Real-IP')),
	proxy_cidrs_json    TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(proxy_cidrs_json)),
	-- Request IDs and the request log.
	request_id          TEXT NOT NULL DEFAULT 'off' CHECK (request_id IN ('off', 'separate', 'replace')),
	log_mode            TEXT NOT NULL DEFAULT 'off' CHECK (log_mode IN ('off', 'errors', 'all')),
	log_sample          INTEGER NOT NULL DEFAULT 1 CHECK (log_sample BETWEEN 1 AND 1000),
	log_days            INTEGER NOT NULL DEFAULT 7 CHECK (log_days BETWEEN 1 AND 30),
	log_address         TEXT NOT NULL DEFAULT 'full' CHECK (log_address IN ('full', 'short', 'none')),
	log_country         INTEGER NOT NULL DEFAULT 0 CHECK (log_country IN (0, 1)),
	log_show_uuids      INTEGER NOT NULL DEFAULT 0 CHECK (log_show_uuids IN (0, 1)),
	log_hide_json       TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(log_hide_json)),        -- on top of the built-in prefixes
	-- Limits. NULL: that limit is off. Path limits are rules (guard_rules).
	visitor_per_min     INTEGER CHECK (visitor_per_min IS NULL OR visitor_per_min BETWEEN 1 AND 100000),
	visitor_burst       INTEGER CHECK (visitor_burst IS NULL OR visitor_burst BETWEEN 1 AND 100000),
	app_per_min         INTEGER CHECK (app_per_min IS NULL OR app_per_min BETWEEN 1 AND 10000000),
	-- Probe pack and bans. *_watch_until: that one watches until then and enforces after. Two columns,
	-- so that switching bans on later does not put an enforcing probe pack back into watch.
	probes              TEXT NOT NULL DEFAULT 'off' CHECK (probes IN ('off', 'watch', 'on')),
	probes_watch_until  INTEGER,
	probes_skip_json    TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(probes_skip_json)),     -- pack paths switched off
	bans                TEXT NOT NULL DEFAULT 'off' CHECK (bans IN ('off', 'watch', 'on')),
	bans_watch_until    INTEGER,
	-- Sensitive paths and who is refused there.
	sensitive_json      TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(sensitive_json)),
	sensitive_tor       INTEGER NOT NULL DEFAULT 0 CHECK (sensitive_tor IN (0, 1)),
	sensitive_hosting   INTEGER NOT NULL DEFAULT 0 CHECK (sensitive_hosting IN (0, 1)),
	sensitive_tools     INTEGER NOT NULL DEFAULT 0 CHECK (sensitive_tools IN (0, 1)),
	signin_detect       INTEGER NOT NULL DEFAULT 0 CHECK (signin_detect IN (0, 1)),
	-- Browser check, and prefixes that never see it and never give a strike.
	browser_check       INTEGER NOT NULL DEFAULT 0 CHECK (browser_check IN (0, 1)),
	attack_until        INTEGER,
	excluded_json       TEXT NOT NULL DEFAULT '["/api/","/webhook","/hooks/"]' CHECK (json_valid(excluded_json)),
	-- Response headers: {"nosniff":true,"referrer":"…","frame":"…","permissions":"…","hsts_days":0}.
	headers_json        TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(headers_json)),
	created_at          INTEGER NOT NULL,
	updated_at          INTEGER NOT NULL,
	CHECK ((proxy_header IS NULL) = (proxy_cidrs_json = '[]')),
	CHECK ((visitor_per_min IS NULL) = (visitor_burst IS NULL))
) STRICT;

-- Rules of one app, or of all apps (service_id NULL; their version is guard_settings.version).
CREATE TABLE guard_rules (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id    INTEGER REFERENCES services(id) ON DELETE CASCADE,
	name          TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 64),
	action        TEXT NOT NULL CHECK (action IN ('allow', 'only', 'block', 'limit', 'check')),
	state         TEXT NOT NULL DEFAULT 'on' CHECK (state IN ('on', 'watch', 'off')),
	match_json    TEXT NOT NULL CHECK (json_valid(match_json) AND length(match_json) <= 49152),
	limit_per_min INTEGER CHECK (limit_per_min IS NULL OR limit_per_min BETWEEN 1 AND 100000),
	until         INTEGER,                                   -- NULL: no end
	created_at    INTEGER NOT NULL,
	updated_at    INTEGER NOT NULL,
	CHECK ((action = 'limit') = (limit_per_min IS NOT NULL)),
	CHECK (action <> 'only' OR service_id IS NOT NULL)       -- "only these" is a decision about one app
) STRICT;
CREATE UNIQUE INDEX guard_rules_name ON guard_rules(ifnull(service_id, 0), name COLLATE NOCASE);

-- One row for the installation.
CREATE TABLE guard_settings (
	id               INTEGER PRIMARY KEY CHECK (id = 1),
	version          INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),              -- of policy 0: rules for all apps, log_mb
	enabled          INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),         -- of the rules for all apps
	log_mb           INTEGER NOT NULL DEFAULT 200 CHECK (log_mb BETWEEN 50 AND 2000), -- per server
	member_addresses INTEGER NOT NULL DEFAULT 0 CHECK (member_addresses IN (0, 1)),
	updated_at       INTEGER NOT NULL
) STRICT;
INSERT INTO guard_settings (id, updated_at) VALUES (1, CAST(strftime('%s', 'now') AS INTEGER));

-- Downloaded network data. The files are in DATA/netdata/.
CREATE TABLE netdata (
	kind        TEXT PRIMARY KEY CHECK (kind IN ('tor', 'country')),
	auto        INTEGER NOT NULL DEFAULT 0 CHECK (auto IN (0, 1)),
	list_date   TEXT,                                        -- as the source names it
	entries     INTEGER,
	sha256      TEXT CHECK (sha256 IS NULL OR length(sha256) = 64),
	fetched_at  INTEGER,
	tried_at    INTEGER,
	last_error  TEXT NOT NULL DEFAULT '',                    -- ServerDock's own words
	CHECK ((sha256 IS NULL) = (fetched_at IS NULL))
) STRICT;
INSERT INTO netdata (kind) VALUES ('tor'), ('country');

-- Cloudflare zones for lookups. token: secretbox AppColumns, AAD "cf_analytics/<id>/token". NULL
-- after `admin reset --forget-app-secrets`, and for a moment inside the insert's transaction.
CREATE TABLE cf_analytics (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	label        TEXT NOT NULL CHECK (length(label) BETWEEN 1 AND 64),
	zone_id      TEXT NOT NULL UNIQUE CHECK (length(zone_id) = 32),
	token        BLOB,
	limits_json  TEXT CHECK (limits_json IS NULL OR json_valid(limits_json)),       -- the settings node
	limits_at    INTEGER,
	created_at   INTEGER NOT NULL,
	updated_at   INTEGER NOT NULL,
	last_used_at INTEGER,
	last_error   TEXT NOT NULL DEFAULT ''
) STRICT;
```

- **Nothing about a visitor is in the database.** Bans and counters are in the agent's memory, requests in its files.
- `admin reset --forget-app-secrets` clears each table with its own statement (`internal/auth/adminreset.go:266-329`), so joining `AppColumns()` needs one more: `cf_analytics` → `token = NULL`. Both land together.
- A cloned project or a new environment (0038, 0039) starts with the settings of a new app; the notes say that protection was not copied.

## Budgets

**The lines of ADR 0022 apply.** The core guard stays under the existing tripwires; only the full configuration has lines of its own. The maintainer raised the size ceilings for this wave, not RAM or CPU.

| Configuration | Remote node | Single node | Guard, idle | Guard, under attack |
|---|---|---|---|---|
| Off | 50 MB tripwire | 80 MB tripwire | 0 | 0 |
| **Core:** rules, limits, probe pack, bans, headers, request IDs | **50 MB** | 80 MB | ≤ 0.5 MB | ≤ 3 MB |
| **Full:** plus request log, browser check, country, Tor and hosting, detections | 56 MB | 88 MB, under attack | ≤ 2.5 MB | ≤ 8 MB |

The 56 and 88 MB lines enter `docs/architecture.md` only after they are measured.

**Every structure has a fixed size, is made at first use, and is released when the last app that needs it turns it off** (a test):

| Structure | Bound | Size | When full |
|---|---|---|---|
| Rate buckets, with the country | 8,192 × 32 B | 256 KB | the one of its set with most requests left is replaced |
| /48 buckets | 2,048 × 32 B | 64 KB | the same |
| Bans, "Slowed" ones included | 4,096 × 64 B, **at most half for one app** | 256 KB | the ban nearest its end that is not "still trying" is replaced; else no new ban, and an alert |
| Strikes, with two 128-bit maps of path hashes (one hour, 24 hours) that count different paths, slightly too low: 27 bits stand for 30 pages, 48 for 60 | 8,192 × 64 B | 512 KB | the oldest of its set is replaced |
| Quota of the form without JavaScript | 1,024 × 24 B, at most half for one app | 24 KB | no pass by this way until one ends |
| Rules, compiled: CIDRs as sorted, merged ranges | 5,000 ranges a server | 160 KB | refused when saving |
| Other settings and counters per app, the shared bucket and the totals of its domains included | about 2 KB | 200 KB at 100 apps | |
| Sign-in detection per app | 200 B | 20 KB | |
| Log buffers | 40 apps × 8 KB | 320 KB | the 41st app is refused when saving |
| Tor set | 8,192 × 16 B | 128 KB | the file is refused |
| Country index | every 256th key | 22 KB now, 52 KB at the cap | the file is refused |
| Hosting networks and Bing; Google's crawlers | 150 KiB; Google's list in the binary | the file in memory once used; Google's as mapped pages | a larger file is refused |

- **"Idle" is meant honestly:** the four visitor tables together are about 1.1 MB, more than the 0.5 MB line, so they may not stay after an attack. `guard_read`, which comes every 10 minutes, also releases a table whose entries have all ended. The bench measures idle 30 minutes **after** a load run, not only after a start.
- Rate and strike tables have four places per set and 64 locks, so an insert costs the same under attack. `limits.Keyed` scans its whole map when full and is not used.
- **The remote node has 1.2 MB left, not 2:** 48.8 MB were measured on 2026-12-11 against a tripwire of 50. All four plans together may use that up with everything off, through a larger binary. So the base is measured **before the first merge and after each plan**.
- **If the core guard does not fit in 50 MB on a remote node,** in this order: rate, /48 and strike tables at half size there; then bans and the probe pack only on this server, with rules and limits staying everywhere. If it still does not fit, it goes to the maintainer. **If the full configuration passes 56 MB:** C4, then the request log, stay on this server only. The tripwires are not moved.
- **CPU, as CI gates:**

  | Benchmark | Time | Allocations |
  |---|---|---|
  | `BenchmarkGuardOff` | one nil check, one comparison | 0 |
  | `BenchmarkRequestIDOnly`, over the base path (`BenchmarkGuardOff/domain`) | ≤ 1 µs | ≤ 2 |
  | `BenchmarkGuardOn` (core) | ≤ 5 µs | ≤ 1 |
  | `BenchmarkGuardFull`, with 64 rules and 1,500 CIDRs | ≤ 6 µs | ≤ 2 |

  That needs sorted ranges, a pooled HMAC and a pooled response wrapper. Writing the log line is on top, at most 4 µs. If a gate cannot be met, the new ADR changes it with the measured reason; the test is not loosened quietly.
- **Background work:** nothing parked, no timer, no container. Two rows for `docs/architecture.md`: `guard_read` every 10 minutes per connected server with a guarded app, on the collector's tick; `netdata_refresh`, a queued row on the scheduler while a switch is on or a server lacks the file.
- **Disk:** 200 MB of logs per server by default; country data about 7 MB, at most 16 MiB, twice that while a new file is being checked.
- **Binary: about +0.38 MB gzip** on 21.7 MB (code 0.23, ranges under 0.01), no new module. **Panel JS:** estimated about +18 KB in lazy route chunks; measured +36.6 KB (393.7 to 430.3 KB) for the screens with their review fixes, in the route chunks and one shared chunk of their own that only their pages load. The binary figure is an estimate; the reason is the four roadmap lines.

## Tracks, files and order

Every file has one owner. A file of another plan is changed only in the step named here.

| Track | Owns |
|---|---|
| **40-S** shared step | once, then never again: the migration; op names, capability and pinned test in `internal/agent/protocol.go`; `guard`, `closed` in `internal/agentops/types.go` and `internal/proxyspec`; the `AppColumns()` entry **with** its line in `internal/auth/adminreset.go`; the job kind; the registration lines in `cmd/serverdock/{server,maintenance,m8wiring}.go`; the call for new apps in `internal/deploy/services.go` **and in `internal/deploy/clone.go`** (`:395`, the second place that inserts a service); the call of the typed confirmation in `cmd/serverdock/{statecmd,upgrade}.go`; the stubs of the new files below. **Also, or the ops are never offered or the guard is lost on the way:** the capability constant in `internal/agent/serverinfo.go` and where it is announced, `internal/agentops/serverinfo.go` (`:53`); the guard's handlers in `Deps` and the op table, `internal/agentops/handlers.go` (`:215`); `internal/agentcmd/agentcmd.go` (`:242`, `:271`) and `cmd/serverdock/{agent,deploywiring}.go`, which set the `guardops` handlers without linking them into the slim agent and load the policies before `RestoreProxyState`; `internal/agentops/domainspec.go` (0041's one conversion), which copies `guard` and `closed`; `cmd/serverdock-agent/deps_test.go` |
| **40-A** base | `internal/edgepolicy/`; `internal/agent/proxy/policy.go`; `internal/guardops/{ops,put}.go`; `internal/deploy/guardstore.go`; `internal/agentops/guard.go` (`Client.GuardCall` serves the six ops of every track); and after 41-C1 the six shared files `internal/agent/proxy/{app,applier}.go`, `internal/agentops/{proxystate,proxyapply}.go`, `internal/deploy/{serversync,routes}.go`, plus one edit in `hosttable.go` and `domainroutes.go` |
| **40-B** IDs and log | `internal/agent/proxy/{requestid,recorder}.go`; `internal/reqlog/`; `internal/guardops/requests.go`; `internal/deploy/{requests,livelogs}.go` |
| **40-C** guard | `internal/guard/`; `internal/agent/proxy/{guard,respheaders}.go`; `internal/guardops/guard.go` |
| **40-D** browser check | `internal/agent/proxy/{challenge.go,challenge.html}` |
| **40-E** network data | `internal/netdata/`; `internal/guardops/netdata.go`; `internal/deploy/netdata.go`; the generator in `build/` |
| **40-F** lookups | `internal/cfanalytics/` |
| **40-G** screens and control | `internal/shield/`; `internal/deploy/{guard,edgecheck}.go`; `cmd/serverdock/{shieldcmd,restricted}.go`; three names in `internal/actions/member.go`; `web/src/routes/(shell)/shield/` and the two service tabs; their specs in `web/e2e/` |

**Interfaces fixed in 40-S:** the skeleton `appPolicy` with empty hooks for B, C and D, `before(w, r, visit) (w2, done)` and `after(err, finished)`; `edgepolicy.Policy` with `Validate()` and `Restricts()`; `netdata.Lookup(kind, addr)` with a fake. `CheckEdgeChange` is there already: 41-S creates `internal/deploy/edgecheck.go` with the signature above.

**Order across the plans:**

1. migrations 0023 to 0026, in number order (`checkList` in `internal/store/migrate.go` refuses gaps);
2. plan 0039;
3. 41-S, 0041's shared step, with all its lines in the six shared files;
4. **40-S right after it.** 41-A and 41-B run beside any step **after 40-S**, because it edits 41-A's `adminreset.go`, `statecmd.go` and wiring files. Plan 0042's track 0 also lands after 40-S, because both edit `agent/protocol.go`, `secretbox/registry.go` and `internal/jobs`;
5. 41-D1 and 41-C1;
6. **40-A.** From here on only 40-A edits the six files. Its one edit in `hosttable.go` and `domainroutes.go` (the guard's id on a domain) **lands before 41-C2 starts**. 40-B, C, D and E run beside it, against the skeleton;
7. 41-C2 to 41-C5 and 41-E0 to 41-E5, beside the rest of this plan. **40-F's client starts after 41-A1.** 40-G follows the types, and C4 comes last, after the load test.

`openapi.json`, `api-types.ts` and `size-limits.mjs` are regenerated once, at the merge. Plan 0042: its step 0a lands after 40-S; steps 0b and 0c wait for 0039's tracks B and C and for 41-A and 41-B; its other tracks follow those.

## Upgrade and rollback

- **Upgrade:** no app gets a policy, so nothing changes. New apps get `separate` request IDs.
- **The automatic rollback of a failed update** goes back to a copy made minutes before. Almost nothing can be lost there.
- **The manual way back is the dangerous one:** `state restore` of an older copy, or `upgrade --downgrade-to`. The older hub knows no policies and would open restricted apps to everyone, also on enrolled servers. So both commands **list the apps that are "Only these" or "Only through Cloudflare", say that they will be open to everyone, and ask to type `open`.** `--yes` does not skip this. The list comes from `DATA/restricted-apps.json` (0600), which the hub rewrites whenever the set changes, because the restored database does not know it. A missing file means none; an unreadable one counts as "could not be checked" and asks too.
- The page of "Only these" says the same in one sentence, and `docs/install.md` is corrected.
- **An agent rolled back** refuses a version 3 state file, so all its apps wait until the hub connects, not only the restricted ones. Site logins work that way today (`internal/agentops/proxystate.go:33-37`). The downgrade text says it.
- **A state that cannot be saved takes the older one with it.** When the new state is version 2 or 3 and `proxy-state.json` cannot be written (a full disk, or a configuration that did not load), the older file is removed or emptied, and the result says so. The cost: after a restart of that agent its apps are not served until the hub has sent them again. If the file cannot be removed or emptied either, the reason says that a restart would serve it. A version 1 state (no closed app, no login, no new kind of name) keeps the older file, also when it names guards. The boot part of this server needs no such rule: it serves every name as not running.
- **`guard` without `closed` does not raise the state version.** An agent rolled back to before this plan reads such a file, ignores the field and serves the app without its rules, limits, bans and headers until the agent is updated. An older **hub** sends a newer agent no guard, so each app's own policy stops applying from the first sync; the rules for all apps that the agent has saved **stay active** there, and nothing in the older hub can change or remove them (delete `guard/0.json` in the agent's data directory and restart the agent). Only apps that are `closed` are protected against this. The confirmation of 40-G's rollback commands says so, next to the list of restricted apps: "Other protection (blocks, limits, bans, headers) stops applying too."
- Policy, log and data files stay on disk, unused. The guide names them.

## Security notes

- **New input from strangers:** paths, a few headers, one form post (2 KiB, limited, answered before the app). Values become addresses, numbers or fixed patterns, never text that is passed on.
- **Fail open or closed:** a full table, old data or a missing policy that restricts nobody fails **open**, with an alert. "Only these", "Only through Cloudflare" and their missing policy fail **closed**. A panic in the guard's own code is caught, counted and follows the same split.
- **What a compromised enrolled server learns:** the policies of its own apps and the rules for all apps, addresses in them included. No Cloudflare token, no key that works elsewhere. It can lie in its own logs and counters; that text is cleaned, capped and shown as that server's.
- **What a compromised hub can do on a server:** change protection there, as it can change routes today (`docs/security.md`, A3). It cannot name a path.
- **Request logs are personal data and a target:** 0600, on the serving server only, audited reads, short life, no addresses for members and tokens by default.
- **Accepted:** people behind one address share limits and bans; a scanner that forges `Sec-Fetch-Site` is never banned; a Worker of any Cloudflare customer that calls this server's address directly can choose the visitor's address, which is why such an address never lets anyone in and is only slowed, never banned, and why it can be used to get around a Block rule there.
- **`docs/security.md`** gets these as new entries (S2, S18 and S19 exist only in plan 0015), `requests.prune` in the unattended list, and the outgoing calls: Tor Project, DB-IP, AWS, Oracle, Google, Bing and Cloudflare, each only after a person switched it on.
- **A new ADR** (next free number at the merge) amends 0022: an opt-in, capped request log; country data as a second opt-in download; new gates only if measured.

**Reviews required:** `security` for every track and again for the ops of 40-A and the tokens of D **before** they are built; `systems` for the transport, the log writer, the netdata transfer and the rollback commands; `footprint` for A, B, C and E on both kinds of server; `accessibility` for the check page and all screens.

## Facts

"Page" means that the main session read the page itself on 2026-12-23; "extract" means only a search engine's extract of it, which the implementer opens before building on it.

| Fact | State |
|---|---|
| A Worker that calls an address not proxied by Cloudflare can set `CF-Connecting-IP` to any value; through a proxied name of another zone it arrives as `2a06:98c0:3600::103` [1] | page |
| Pseudo IPv4 with "Overwrite Headers" puts a made-up Class E address (240.0.0.0/4) into `CF-Connecting-IP` [20], and "Remove visitor IP headers" removes that header [18]. Neither leaves a public address, so both visitors are Unknown | page |
| `CF-IPCountry` comes only with IP Geolocation or "Add visitor location headers" on, on all plans; `XX` and `T1` are special [17][18] | page |
| `Cf-Ray` has the data centre as a suffix, which can differ from the visitor's [1]; Ray IDs are not guaranteed to be unique, and a missing event proves nothing [19] | page |
| 300 GraphQL requests in 5 minutes per user; `firewallEventsAdaptive` on **all** plans, with at least 31 days [16] | page |
| Per zone: `enabled`, `availableFields`, `maxPageSize`, `maxNumberOfFields`, `notOlderThan`, `maxDuration` [15] | page |
| The fields `action`, `clientIP`, `clientCountryName`, `clientRequestPath`, `datetime`, `source`, `userAgent` [13]; one event per rule that matched | page |
| Up to 30 days per query on Free and Pro [14]; Zone → Analytics → Read is enough for a zone [12] | extract |
| The name of the Ray ID field and whether it can be a filter | **open;** F1 asks the live schema. Without such a filter the lookup becomes "events of this address around this time" |
| DB-IP: CC BY 4.0 with a link back; `download.db-ip.com/free/dbip-country-lite-YYYY-MM.csv.gz`; 711,243 rows and 29.6 MB in December 2026, released on the 1st; MD5 and SHA-1 only on the page, so the program has nothing to check the file against [10] | page |
| The columns, the order of the rows, the code for "unknown", redirects, and that 29.6 MB is the unpacked size (42 bytes a row fits) | **open;** the download host cannot be reached from the build session. E1 uses a fixture made by hand, E3 confirms |
| Microsoft's file: weekly, the date in its name [8] | extract |
| Reuse terms of the lists (read 2026-12-23): Google's crawler page says CC BY 4.0 [4]; for AWS, Google Cloud, Oracle, Azure and Bing nothing clear was found. The final addresses answer without a redirect (Oracle's is under `/en-us/`) | built so: only Google's list ships |

**Only a real zone can show:** whether a visitor's own `CF-IPCountry` is removed when both settings are off; whether a Worker can remove or change `CF-Worker`; that a Worker's requests come from the published ranges; that tunnel requests carry the same headers; that the token's permission is enough; how sampling looks in an answer. These join 0041's check script in `docs/guides/cloudflare.md`.

## Tests

- **A:** put, apply and reboot in every order, the hub away; a restart between put and apply; a full disk (`saved: false`, still enforcing); a damaged file for a closed and for an open app; an old agent; the largest request; policies before routes at a sync; **a failed domain load keeps the guard on every domain** (`swapHosts` copies fields one by one, `applier.go:207`); an answer about another server's app is dropped; ids like `../..`; golden Caddy files unchanged; **on this server, a policy that the restored database does not know is gone after the start**; a lower version is taken; one failing `guard_put` in a sync still sends all routes; `log_mb` arrives without any rule; a deleted app's policy goes with the next route send; a domain keeps `guard` and `closed` through the one conversion; `guard/1` is announced by the server and the edge agent, not by the slim agent and not by stubs.
- **Address:** each row of the table above, on a domain, the tunnel and a port. An allowlist with a proxied domain is refused in both orders and stays closed if forced. "Only these countries" is refused while visitors without a country were seen, and accepted 10 minutes later.
- **B:** a canary in query, headers, cookies, body and on the panel's host, then a search of the whole data directory; a dead app, a timeout, a visitor who leaves, a response cut midway; WebSocket and streaming; a stalled disk at 1,000 requests a second; two apps rotating at once; a rotated cursor; a search for a secret gives the same cursor whether it is there or not; a member and a token see no address; not in the MCP tool list.
- **C:** the order; paths in both directions, table and fuzzing; each strike rule with a hostile page, a broken page and a webhook; one app cannot fill the ban table; no ban on a port; **on the Cloudflare path strikes never give a 403, only the 60 a minute, and a pass holder with the same claimed address is not slowed**; a new address per request, on the Cloudflare path and in a tunnel, meets the total of the domain, also after 20,000 addresses; a tunnel ban stays on its domain; GitHub's address with ten probe hits still reaches `/webhook`; claimed Googlebot addresses share one bucket; switching bans on leaves an enforcing probe pack enforcing; 4,096 bans over all pages; every table released at the last off; race detector.
- **D:** seed, form token and pass swapped for one another; a changed pass number is refused; `//evil.example` and `/\evil.example`; a POST without a pass on a checked path; no page in a shared cache; the port closed; the way without JavaScript, too early, replayed and over its quota.
- **E:** hostile files; a made file of 711,243 rows with a gap after each stays under the cap; ranges that begin inside a /64; the disk lookup against a plain map; a hung disk (8 lookups, 50 ms, the panel still answers); a server enrolled after the download, offline during it, cut off in the middle.
- **F:** a fake API: 429, 200 with errors, a redirect, clamping, GraphQL syntax in a value.
- **G:** the policy rows with 0039's member columns; each field moved in both directions through `Classify`; both rollback commands with and without restricted apps.
- **Migration:** on a filled database of schema 22 plus 0023; each CHECK with one good and one bad row; `admin reset` with a sealed token leaves none.
- **Load** (`make guard-load`, before the release): one million visitor addresses through a named test proxy, 60 seconds, **once with protection off and once on. The gate is the difference:** ≤ 3 MB core, ≤ 8 MB full. The peak (VmHWM) is recorded against the 100 and 200 MB ceilings. The whole-app limit holds within 5 %; visitors with a pass get answers. Again with a blocked disk **and a country rule**.
- **Bench:** scenarios 2 and 4 with protection off, core, full, and 100 apps with policies; scenario 3 for the slim agent.
- **Real Docker:** both kinds of server; a deploy while a visitor is banned; agent restart.
- **Playwright with axe,** all layouts; the check page also without JavaScript, by keyboard only, with reduced motion.
- **By hand, 1 GB VPS and an enrolled server:** idle memory before and after; Under attack from a phone; a screen reader on the check page.

## Steps

1. **40-S.** *Test: the SQL, golden files, slim agent, leak test.* The base measurement of RAM before the merge.
2. **A1** `guard_put`, files, start. **A2** the pointer in the tables, `guard` and `closed`, version 3. **A3** the hub: store, order, sync, "Enforcing", offline and old servers, the size check.
3. **B1** request IDs, with their benchmark. **B2** the recorder and the writer. **B3** reader, prune, `logs.search`, trace.
4. **C1** the tables, with their benchmarks and release. **C2** path matching, rules, order, limits, presets, headers. **C3** probe pack, strikes, bans, `guard_read`, `guard_unban`.
5. **D1** page, tokens, pass. **D2** the way without JavaScript, checked paths, ports, Under attack.
6. **E1** file format and lookup. **E2** Google's embedded ranges. **E3** Tor, country, hosting networks and Bing: download, transfer, the hash rule.
7. **F1** the schema, the client, limits. **F2** zones and lookups.
8. **G1** actions, `Classify`, `CheckEdgeChange`, member names, console, rollback question. **G2** Protection. **G3** Requests. **G4** ShieldDock. **G5** alerts.
9. The load test, then **C4** the detections, then the load test again.
10. Merge; regenerate the shared files; measure RAM, binary and JS; record them here. Reviews and fixes. ADR, `security.md`, `architecture.md`, `features.md`, `install.md`, two guides, changelog, roadmap.

## Open questions for the maintainer

1. **Country data from DB-IP,** opt-in, with their link on the pages? Recommended: **yes**. Without it there are no country rules, since Cloudflare's header is not trusted for them yet.
2. **Full visitor addresses in the log by default, up to 7 days?** Recommended: **yes**, for admins only; the form names the privacy duty and offers the shorter forms.
3. **Alerts up to 10 minutes late?** Recommended: **yes**. The alternative is a connection held open per protected server.
4. **A test zone and an analytics token** before the release, together with 0041's check script? Recommended: **yes**; without them F ships marked "not tested against a real account".
5. **If the core guard does not fit in 50 MB on enrolled servers,** may bans and the probe pack be left out there? Recommended: **yes**, rules and limits stay. This is a real loss of protection, so the page of such a server says that bans are not available.

Settled in the review, open to objection: request IDs are `separate` for new apps; members and tokens see no visitor addresses unless an admin allows it; address allowlists are refused for apps behind Cloudflare.

## Where each must-fix finding went

M: reviewer, S: security, Y: systems, F: footprint.

| Finding | Section |
|---|---|
| M1 columns of 0024 | Data model |
| M2, Y4 gaps of `Visitor()` | The visitor's address; closed by 0041 track 41-D |
| M3 headers, form presets | C, Security headers; Limits |
| M4, Y2 request size | A, What fits in one request |
| M5, Y1, S12 policy life cycle, ids, attribution, pruning | A; B, Files and writing |
| M6 recorder | B, The recorder |
| M7, S4 strikes and range bans | C, Probe pack, strikes and bans |
| M8, S3 paths | C, How paths are matched |
| M9, S1 blind, exempt Cloudflare addresses | The visitor's address |
| M10 upload | Out of scope |
| M11 rules for all apps | A (service 0); Budgets |
| M12, Y3 order and owners | Tracks, files and order |
| S2 public port | The visitor's address; D |
| S5 check against sign-in abuse | D |
| S6 limits | C, Limits; D, Under attack |
| S7 ban table | Budgets |
| S8 tokens of the check | D, Tokens |
| S9 Always allow | C, Rules |
| S10 secrets in paths | B, What is written |
| S11 search confirms a secret | B, Reading |
| S13 site logins | 0041, section D, rule 4 |
| Y5 rollback | Upgrade and rollback |
| Y6, Y7 country data and slow disk | E |
| Y8 hub and server disagree | A, "Enforcing" means confirmed |
| F1, F2 remote headroom, memory table | Budgets |
| F3 load test | Tests |
| F4, F5 CPU gates, ID-only path | Budgets |
| F7 slim agent | A, What the agent checks |

**Second round** (security and reviewer, by the number in their lists):

| Change | Section |
|---|---|
| Security 1 no bans on the Cloudflare path | The visitor's address; C, Probe pack, strikes and bans |
| Security 2 signed pass number | The visitor's address; D, Tokens |
| Security 3 claimed search engines | C, Probe pack, strikes and bans; D |
| Security 4 bans and webhooks | C, Rules (order); Probe pack, strikes and bans |
| Security 5 Authenticated Origin Pulls | The visitor's address |
| Security 6 site logins | 0041, section D, rule 4 |
| Security 7 unknown country | The visitor's address, table and allowlists |
| Reviewer 1 two watch columns | Data model |
| Reviewer 2 files without an owner | Tracks, 40-S |
| Reviewer 3 and 5 order, plan 0042 | Tracks, Order across the plans |
| Reviewer 4 version function, `edgecheck.go` | A, State version 3; Address allowlists; Tracks |
| Reviewer 6 gaps of the transport | A, Order and On each sync |
| 0041's review: total for the domain | The visitor's address |

## Sources

Pages read on 2026-12-23: 1, 10, 13 and 15 to 20. The others are search extracts, see Facts.

1. [Cloudflare HTTP headers](https://developers.cloudflare.com/fundamentals/reference/http-headers/)
2. [Mercado Pago: webhooks](https://www.mercadopago.com/developers/en/docs/your-integrations/notifications/webhooks)
3. [W3C: Inaccessibility of CAPTCHA](https://www.w3.org/TR/turingtest/)
4. [Google: verify requests from crawlers](https://developers.google.com/crawling/docs/crawlers-fetchers/verify-google-requests)
5. [Bingbot addresses published by Microsoft](https://searchengineland.com/microsoft-list-of-bingbot-ip-addresses-released-376039)
6. [AWS IP address ranges](https://docs.aws.amazon.com/vpc/latest/userguide/aws-ip-ranges.html)
7. [Oracle Cloud IP address ranges](https://docs.oracle.com/iaas/Content/General/Concepts/addressranges.htm)
8. [Azure IP ranges and service tags](https://www.microsoft.com/download/details.aspx?id=56519)
9. [Tor Project: the exit list service](https://blog.torproject.org/node/1848)
10. [DB-IP: IP to Country Lite](https://db-ip.com/db/download/ip-to-country-lite) (rows and size of the December 2026 file; the January size is from a search extract)
11. [MaxMind: keeping data up to date](https://support.maxmind.com/hc/en-us/articles/4408927681307) and [licence key](https://blog.maxmind.com/significant-changes-to-accessing-and-using-geolite-databases/)
12. [Cloudflare: API token permissions](https://developers.cloudflare.com/fundamentals/api/reference/permissions/)
13. [Cloudflare: querying firewall events](https://developers.cloudflare.com/analytics/graphql-api/tutorials/querying-firewall-events/)
14. [Cloudflare: 30 days of analytics on every plan](https://developers.cloudflare.com/changelog/post/2026-10-02-30-days-analytics-on-every-plan/) and [Security Events](https://developers.cloudflare.com/waf/analytics/security-events/)
15. [Cloudflare: settings node](https://developers.cloudflare.com/analytics/graphql-api/features/discovery/settings/)
16. [Cloudflare: GraphQL API limits](https://developers.cloudflare.com/analytics/graphql-api/limits/)
17. [Cloudflare: IP geolocation](https://developers.cloudflare.com/network/ip-geolocation/)
18. [Cloudflare: managed transforms](https://developers.cloudflare.com/rules/transform/managed-transforms/reference/)
19. [Cloudflare: Ray ID](https://developers.cloudflare.com/fundamentals/reference/cloudflare-ray-id/)
20. [Cloudflare: Pseudo IPv4](https://developers.cloudflare.com/network/pseudo-ipv4/)
