# Plan 0068 — "Is this blocked, and why?" (Phase 3C: C7)

**Status:** Approved with changes worked in; built in 3C; no question open (the maintainer decided on the permission for each token). **Author:** AI · **Date:** 2026-12-30
**Parent:** [plan 0048](0048-phase-3.md), C7 (v0.5.0). **Builds on:** [plan 0040](0040-request-logs-and-app-protection.md) (app protection), [plan 0041](0041-dns-provider-wildcards-and-tunnel.md) (who the visitor is). **Screen:** none in the approved mock; see "Screen".

| Review change | Where solved |
|---|---|
| 1 proof of what is in force; 5 usable verdict; 6 hidden parts | D6; D3; D3 |
| 2 a ban's own scope; 3 own proxy on a private network; 4 `Partly` | D5 |
| 7 ranges, change of 0040's rule; 8 typed text in logs and errors; 9 two places | "Roles" and T3; "What was typed"; "Limits" |
| 10 AI clients, rule names, permission for each token | "Roles", "Permission for each token" |
| 11 facts; 12 members and wiring; 13 SSH line cut | "What can refuse"; D1, S3, "Screen"; Out of scope |

## Goal

Somebody says "I cannot open your site". You type their address, a range or the URL into ShieldDock and read: blocked, blocked for some requests, not blocked, or not known. With it: which ban or rule, until when, and a button to lift a ban. The answer always says what ServerDock cannot see.

## Out of scope

Sending a request to the typed URL or looking its name up: **ServerDock never does either here.** Asking Cloudflare: **Cloudflare lookups** does that for administrators, and is linked. **SSH and the server's firewall:** the firewall (0050) leaves ports 80 and 443 open to everybody, and SSH protection (0060) bans nobody, so one sentence links to the server's firewall page. Changing rules (linked), lifting several bans at once, past refusals (the request log), other programs' rules.

## What can refuse a visitor today

"Singles out": it depends on who the visitor is. "Everybody": anyone can meet it.

| What | Where | Kind |
|---|---|---|
| Name not known here (421), app not running or closed (503), maintenance | `internal/agent/proxy/{hosttable,policy,siterules}.go` | Everybody, every request |
| Only through Cloudflare | `guard.State.Before` step 2 | Everybody who comes directly. "Always allow" does not win over it |
| Always allow **by address** | step 3 | Lets through all below up to the site's login, for a proven address. Static only without a path, method or browser condition |
| Block rule | step 4 | Singles out with an address, country or network condition; else everybody on that path, method or browser. "Every country but these" also **refuses when the country cannot be looked up**: that line is "not known", never "does not match" |
| Only these addresses | step 5 | Singles out. It can hold addresses only, and still closes after its end |
| Always allow **by path** | step 5 | Skips bans, limits and the check there; not Block, Only these, sensitive paths or probes |
| Bans, slowed addresses | step 6, `internal/guard/bans.go` | Singles out; not on excluded prefixes |
| Sensitive paths | step 7 | Tor and hosting: singles out. Tools such as curl: everybody |
| Probe pack; limits, Under attack; browser check, sign-in detection | steps 7 to 9, `AppLimit`, `challenge.go` | Everybody. How full a counter is cannot be read |
| Site login | `siterules.go` | Everybody. After 10 wrong passwords an address waits up to 5 minutes; who waits cannot be read |
| Public TCP/UDP port, database port | `port_forwards.allow_json`, `internal/agent/forward` | The address list singles out. Limits on connections of each address: everybody. **A database port shuts an address out for 1 to 15 minutes** (`limits.go`); who is shut out cannot be read, so administrators get a link to the port's last 50 attempts |
| The panel's own address list | `internal/shield/access.go` | Singles out, panel only |
| Lists at Cloudflare | `internal/cfanalytics` | **ServerDock manages none** |

Rules and detections in **Watch** refuse nobody: "would block", never blocked.

## Design

### D1 — One explainer beside the guard

New file `internal/guard/explain.go`: `Explain(all, own *Set, q Question) []Finding`. It uses the real guard's compiled rules, `ranges`, `cleanPath`, `under` and `Loose`, in the order of `Before`, and answers each condition with **yes, some, no or unknown**. It touches no counter, strike, bucket or cache. A test holds the two together. The hub calls it with the policies of `loadGuards` and the bans of `guard_read`: **no new agent message**, so every agent with `guard/1` works. There is no import cycle: `internal/deploy` links `internal/guard` already, through the proxy.

### D2 — What may be typed

- One field, and a second one, **"Visitor's address (optional)"**, shown when the first holds a URL. **Address:** IPv4 or IPv6, also in brackets. A zone (`%eth0`) is refused. `::ffff:203.0.113.7` is read as the IPv4 address, `::ffff:203.0.113.0/120` as `/24`; a mapped range shorter than /96 is refused.
- **Range:** `203.0.113.9/24` is read as `203.0.113.0/24`; `/32` and `/128` as one address; `/0` is refused. The page says what it used.
- **URL:** `http` or `https`, without a scheme `https`; at most 2,048 bytes, no control characters. Names go through `domains.NormaliseHost`, an international one in its ASCII form. The query and fragment are dropped **in the browser**, and again by the server: they can hold tokens and no rule reads them.
- **A name or password in the URL:** the browser cuts it off before sending, clears it from the field and says "The password was removed and not sent." The server refuses any user part.

### D3 — What the answer means

**The verdict** counts only what singles out this address or range, and what refuses everybody outright (closed, not running, maintenance, Only through Cloudflare for a direct visitor). With a URL, a rule whose path matches counts too.

| Word | When |
|---|---|
| **Blocked** | All of that refuses every request. Exceptions, such as excluded prefixes, are named |
| **Blocked for some requests** | It holds for a path, a method, a rate, a part of the range or one way in; or the address is slowed. It says which |
| **Not blocked by ServerDock** | Everything needed was read, and nothing of the kind was found |
| **Not known** | Something that could refuse could not be read. **It never becomes "not blocked"** |

**"For everybody on this app"** is a short list of its own: limits, probe pack, sensitive paths, browser check, login, port limits. It is always shown and does not change the verdict of an address. "Not blocked" goes on: "but everybody meets these: …". **Hidden parts** come in `hidden[]`, and the headline says what it covers: "Not blocked by ServerDock on the web addresses of 12 apps." A URL or port whose only answer is hidden gets "Not known to you: ask an administrator".

A block that was found stays, although another server is silent; that one is named. One line per app, blocked first, at most 100. **In every result:** "ServerDock can only see its own rules. Cloudflare, your provider's firewall, another program on the server or the app itself can still refuse this visitor." For a name behind Cloudflare it comes first.

### D4 — An address, a range, a URL

- **Address:** every app on every server; for administrators also port lists and the panel. **IPv6:** a ban holds for a whole /64, and lifting lifts all of it; the page says so.
- **Range:** "all of it" when a rule covers it, "a part of it" when it touches one. Country, Tor and hosting lists are not tried: "type one address to check them".
- **Private or the server's own address:** no visitor from the internet, and bans never apply to it. **Cloudflare's own** (`cfranges.Contains`): "This address belongs to Cloudflare, not to one visitor", and how to find the real one.
- **URL alone:** what everybody meets at this path and which rules sort visitors, as a page view (GET) from an ordinary browser. **URL and address** is the exact case; the page suggests it.
- **Host:** the exact name, else the wildcard one label up, as `hostTable.lookup`. The panel's name gives the panel's list; the server's address with a public port gives that app. **An unknown host:** "ServerDock does not serve this name, so it cannot say": not known.

### D5 — The way in decides

The guard believes an address only by how the visitor came (`Visitor` in `clientaddr.go`), so each line says for which way it holds. The typed address is the visitor's; the page never asks for headers.

| The name is | Rules by address | Bans |
|---|---|---|
| not marked | All. The line says "for a visitor who comes straight to this server" | See below |
| behind the admin's own proxy, public address | All | See below |
| behind an own proxy **on this machine or a private network** | All; the visitor limit is ten times higher | **None applies and none is made** |
| marked as behind Cloudflare, or in the tunnel | Block matches; "always allow" and "only these" never do. Somebody who calls the server directly is judged as direct | See below |

- **The ban's own domain and `per_min` decide, not the way in** (`State.banned`). A ban of the whole app refuses on every name of it, also through Cloudflare. A ban of one domain holds only there, for claimed addresses, and never touches direct traffic. A ban of the public port holds only there. `per_min` 0 refuses, else it slows.
- The ranges of the own proxy tell which row holds; mixed ranges give "depends on the way in".
- `AppGuard.Partly` only **adds** "some visitors came another way: not known for them", with "Mark as proxied". It removes no block, and its absence proves nothing.

### D6 — Saved is not in force

**The proof comes from the same `guard_read` that brings the bans**, not from `GuardStatus`, which says "off" when nothing is wanted although a server may still enforce. Its first page lists the policies held and the unreadable ones. For **both** the app and the rules for all apps (service 0): the same version is held, or none is wanted and none held. Anything else, `Unreadable`, or a refused route change is "not known: web1 does not hold the saved rules". Versions are compared, not hashes: an ended Under attack changes the hash alone. A missing country or Tor list, or one with another hash than the hub's copy, is "not known" for that rule. The search engine list has no hash, so an older agent may judge a crawler differently; the page says so for hosting rules.

**A server that is away** is "not known: web1 is not connected. It goes on enforcing what it last had." Up to 4 servers are read at a time, 12 seconds in all, at most 20 pages each, keeping only matches. A list not read to its end is "not known".

### D7 — Lift the ban

- **Lift this ban…** calls the existing `guard.unban` with the ban's app, domain and network, one button per ban, only when `can('guard.unban')`; others read "An administrator can lift it". The dialog says "It can be banned again for new strikes." A rule is not a ban: its line links to the rule.
- `guard.unban` answers success also when nothing was there. So the page **asks again**: "Lifted", or "It is still there". Refused or without an answer: "The server took the request; whether it is lifted is not known." Another reason that still refuses stays visible.

## Action, roles, AI clients

**One migration** (next free number): the column `can_check_blocked` on `api_tokens`, 0 for every row. No question or answer is stored, and the typed text is not in the page's address. `guard.check`: `{what, address?}` → `{read_as, covers, verdict, lines[], everybody[], not_known[], hidden[]}`. Risk read, scope read, `POST`. What is shown depends on the **kind** of actor and its scope, not on the role alone: `MCPActor` carries its owner's role.

**Roles**

| Who | Sees |
|---|---|
| Administrator, signed in | Everything: rule names, ranges, bans with strikes, numbers, port lists, the panel's list |
| Any token without the permission, over MCP or REST | Nothing: the tool is not listed, and the action is refused |
| Member signed in; allowed API token with write scope | Verdict, app, kind, until, and names of an app's **own** rules, addresses in them masked. A rule for all apps has no name. Members see every project (plan 0039) |
| Allowed API token with read scope; MCP client with an allowed token | The same without any rule name: kind, the rule's number, until. A name can hold a person, and is free text for a model |

- **Who may not see addresses** (`seesAddresses`; MCP never may) gets no address beside the typed one, no strikes, hits or "since", and **no number for a range**. A range is always judged as the whole /24 or /48 around it, and the page says which: "at least one address in 203.0.113.0/24 is banned" or "none"; rules "all", "a part" or "none". Wider ranges are refused. Port lists and the panel are in `hidden[]`.
- **This changes a rule of plan 0040**, that members and tokens "cannot filter by" an address. The ADR and `docs/security.md` say it: a member and an allowed token can test one address they already have. Questions by members and over REST leave no entry in the activity log; MCP calls do, without the address.
- **Limits:** 20 questions a minute for each person or token. **Two places on the server:** one for signed-in people, one for tokens and AI clients, one question at a time in each. A signed-in person waits up to 5 seconds; an administrator's check after a lift goes first.
- **What was typed** never reaches a log or an error. Both input fields are tagged `sd:"secret"`, so the row of a denied call holds neither. Input that cannot be decoded gives **one fixed sentence**, made before the audit sees the error, because the decoder's own names the unknown field. The MCP recorder, which runs before decoding, writes only `address`, `range`, `url` or `unreadable`.
- **Permission for each token (decided by the maintainer).** It is **off for every token, existing and new**, until an administrator turns it on; an update gives no token anything new. The tick "May ask whether an address is blocked" is in the dialog for a new token, and a small action `tokens.allow_check` (administrator, session only, in the activity log) turns it on or off for an existing one. As with log access (ADR 0046) it works only for an administrator's own tokens: a member's token cannot have it, and it ends when the owner is no longer an administrator. Upload-only tokens never get it.
- **Where it is checked:** in `guard.check` itself, for every actor that is a token, so MCP and REST are the same and neither is a way around. Permission and owner's role are read from the database on each call, and for the MCP tool list, as `mayPropose` does.
- **AI clients.** With the permission the action is the MCP tool `guard_check` (never `AuditRead`, which would remove it); it joins `remoteTextActions`. `guard.bans`, `guard.unban` and `guard.get` stay closed. An ADR (next free number) records this: it is the decision and the permission that plan 0040 asked for.

## Screen

Tab **Is this blocked?** in ShieldDock, route `/shield/check`. From top to bottom: **Guide** link, the field, **Check**; the verdict in words with a symbol, and what was read, with the time; the lines (app and way in, what refuses, for which requests, until when, button or link); "For everybody on this app"; "Not known" and "For administrators"; D3's sentence. Focus goes to the verdict, announced once. "Until" has its time zone. "Not known" never gets a green tick. The approved mock has no such page; the longer tab row is checked at 390 px.

**Members reach nothing under `/shield` today** (`ADMIN_PAGES`, `web/src/lib/me.svelte.ts`). They get this page only: an exception for `/shield/check`, a menu entry, `ShieldTabs` without the administrators' tabs, and a link from the app's Protection page. The link on Bans is for administrators.

## Threats

| # | Threat | Answer | What stays |
|---|---|---|---|
| T1 | The server calls a typed address (SSRF) | No request, no DNS; tested with every dial forbidden | — |
| T2 | A password or token in the URL | D2, "What was typed" | An API client sends what it sends; it is refused and not kept |
| T3 | A member or AI client looks for hidden addresses | Tokens only with the permission; no addresses, no numbers, whole /24 or /48, 20 a minute | **It can test an address it has, and trying the 256 of a /24 takes 13 minutes.** In the guide |
| T4 | False comfort | "By ServerDock", D3, D5, D6 | A counter near its limit, a waiting login or port are not seen |
| T5 | Text from a server or a rule name | Cleaned, shown as text, marked untrusted; other servers' apps dropped (`appsOn`) | A taken-over server can lie about its bans and the versions it holds |

**Failures:** server away, agent too old, no answer in time or settings unreadable: "Not known", with the reason. Bans end with a restart, and the page says so. Asked too often or the place taken: "Try again in a moment", and the old answer is taken away.

## Footprint

Idle: nothing. One question: up to 4 policy sets at a time, 20 ban pages of 128 KiB per server, one page held at a time. Memory and time with 100 apps, 1,500 ranges and 4,096 bans are **to be measured (S2)**; the aim is under 10 MB and 1 second here. Program about +20 KB gzip, page about +5 KB: estimates, measured in S5. The slim agent gets nothing.

## Steps

| Step | Content | Proof |
|---|---|---|
| **S1** (M) | `guard/explain.go` | Agreement test and fuzz |
| **S2** (M) | Input; `guard.check`: hosts, ways in, bans, policies held, ports, maintenance, login | Table tests with stub servers; memory and time |
| **S3** (M) | Roles, ranges, places, what was typed; the token's permission (migration, `tokens.allow_check`, dialog and list), MCP tool, ADR; `memberApps`, golden files, route matrix, `api-types.ts`. `guard.check` needs no entry in `held.go` or `previewguard.go` (it changes nothing); `tokens.allow_check` gets what those lists ask of a changing action | A test for each row of "Roles" |
| **S4** (M) | The page, lifting, members' access, the panel's list (**the first thing to drop** if this grows: `access.check` has a page) | Browser tests, also as a member |
| **S5** (S) | Guide with pictures, website, Guide link, `docs/security.md`, `mcp.md`, sizes | Site built and its gates run before the push |

## Tests

- **Agreement (the most important):** random policies, bans, addresses, ways in and requests. "Blocked": `Before` refuses each request outside the exceptions. "Not blocked": every refusal has a reason from the "everybody" list. "Some": one refused and one let through, or a rate. It includes an app-wide ban on a Cloudflare name, a domain's ban against direct traffic, and a private own proxy. Changing the order in `Explain` must break it.
- **Not known:** the last rule for all apps removed, and `shield off`, each with the server away; service 0 behind; unreadable policy; missing list with "every country but these"; old agent; list not read to its end; timeout. None gives "not blocked". `Partly` set by a local peer adds its sentence and changes no verdict.
- **Input fuzz:** mapped forms, zones, host bits, `/0`, international names, user parts, `%2f` and `;`. **Privacy:** a password and a token are in no request of the browser, and in no log row or error after a normal call, a denied call, an unknown field, a wrong type and a URL without a scheme.
- **Permission:** after the migration every old token, and a new one without the tick, is refused over MCP and REST and does not see the tool; turning it off, or an owner who becomes a member, ends it at the next call; a member cannot turn it on.
- **Roles:** member, allowed read and write token, MCP of an administrator; halving a range tells nothing more; `guard.unban` refused to each; a member on every other `/shield` page is refused. A hanging server and a busy token do not stop an administrator.
- **Lifting:** a /64, one of two bans, one already gone, a lost answer. **By hand on a 1 GB server:** a real ban from another network, lifted, then the visitor gets in. **Page:** keyboard, screen reader words, 390 px, dark mode. **Only a person can test:** a real Cloudflare zone, and whether the words are understood by somebody who did not set the rules up.

## Guide and reviews

`docs/guides/is-this-blocked.md` and its entry in `site/src/data/guides.ts`: ask the visitor for their address, and why it may change; what the words mean, and what everybody meets; lifting a ban and why it can come back; behind Cloudflare; what ServerDock cannot see; what members and AI clients can ask. `app-protection.md` and `mcp.md` link to it. **Reviews required:** `reviewer` (diffs), `security` (S2, S3), `systems` (D5, D6), `accessibility` (S4), `footprint` (S2, S5).