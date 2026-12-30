# Plan 0068 — "Is this blocked, and why?" (Phase 3C: C7)

**Status:** DRAFT, for review. Planned now, built in part 3C (v0.5.0). **Author:** AI · **Date:** 2026-12-30
**Parent:** [plan 0048](0048-phase-3.md), C7. **Builds on:** [plan 0040](0040-request-logs-and-app-protection.md) (app protection), [plan 0041](0041-dns-provider-wildcards-and-tunnel.md) (who the visitor is), [plan 0050](0050-server-firewall.md), [plan 0060](0060-ssh-protection.md). **Screen:** none in the approved mock; see "Screen".

## Goal

Somebody says "I cannot open your site". You type their address, a range or the URL into ShieldDock and read: blocked, blocked for some requests, not blocked, or not known. With it: which ban or rule, until when, and a button to lift a ban. The answer always says what ServerDock cannot see.

## Out of scope

Sending a request to the typed URL or looking its name up: **ServerDock never does either here.** Asking Cloudflare: **Cloudflare lookups** does that already, for administrators, and is linked. Changing rules (linked), lifting several bans at once, past refusals (the request log has them), rules of other programs.

## What can refuse a visitor today

"Static": the address alone decides. "Request": it also depends on path, method, browser or rate.

| What | Where | Answer |
|---|---|---|
| Domain not known here (421), app not running, protection missing so the app is closed (503) | `internal/agent/proxy/{hosttable,policy}.go` | Static, for everybody |
| Only through Cloudflare | `guard.State.Before` step 2 | Depends on the way in, not on the address |
| Always allow by address | step 3 | Static; wins over all below. Counts only for a proven address |
| Block rule | step 4 | Static with addresses, country or Tor/hosting only; request with path, method or user agent |
| Only these addresses | step 5 | Static |
| Bans and slowed addresses | step 6, `internal/guard/bans.go` | Static, except excluded prefixes and paths always allowed. **Slowed** (Cloudflare 60, public port 10 a minute) is "some" |
| Sensitive paths, probe pack | step 7 | Request |
| Limits per visitor, rule and app; Under attack | step 8, `AppLimit` | Request (rate). How full a counter is cannot be read |
| Browser check, sign-in abuse detection | step 9, `challenge.go` | Request |
| Maintenance; site login (HTTP Basic) | `internal/agent/proxy/siterules.go` | Everybody; needs a password. After 10 wrong ones an address waits up to 5 minutes, and **who waits cannot be read today** |
| Allowed addresses of a public TCP/UDP port or a database | `port_forwards.allow_json`, `internal/agent/forward` | Static |
| The panel's own address list | `internal/shield/access.go` | Static, panel only |
| The server's firewall (0050) | root's settings | Static for SSH. **It never refuses a site's visitor:** ports 80 and 443 are open to everybody |
| SSH protection (0060) | — | **It bans nobody.** It only turns sign-in methods off; fail2ban and CrowdSec are not built (its C5) |
| Lists at Cloudflare | `internal/cloudflare`, `internal/cfanalytics` | **ServerDock manages none.** It reads events only |

Rules and detections in **Watch** refuse nobody: shown as "would block", never as blocked.

## Design

### D1 — One explainer beside the guard

New file `internal/guard/explain.go`: `Explain(all, own *Set, q Question) []Finding`. It uses the compiled rules, `ranges`, `cleanPath`, `under` and `Loose` of the real guard, in the order of `Before`, but answers each condition with **yes, some, no or unknown**. It counts nothing, strikes nobody and touches no counter, bucket or country cache. A second implementation elsewhere would drift; a test holds the two together (see Tests). The hub calls it with the policies from `loadGuards` and the bans from `guard_read`. **No new agent message**, so it works with every agent that has `guard/1`. Whether `internal/deploy` can import `internal/guard` without a cycle is **to be proven (S1)**.

### D2 — What may be typed

One field, and a second one, **"Visitor's address (optional)"**, shown when the first holds a URL.

- **Address:** IPv4 or IPv6, also in brackets. A zone (`%eth0`) is refused. The mapped form `::ffff:203.0.113.7` is read as the IPv4 address, `::ffff:203.0.113.0/120` as `/24`; a mapped range shorter than /96 is refused.
- **Range:** `203.0.113.9/24` is read as `203.0.113.0/24`, and the page says which range it used.
- **URL:** `https://shop.example.com/login`, or without a scheme, then `https`. The query and the fragment are dropped **in the browser**: they can hold tokens and no rule reads them. The server drops them too, for API and MCP callers.
- **A URL with a name or password in it:** the browser cuts it off before sending, clears it from the field and says "The password was removed and not sent." The server refuses any user part and never repeats the input in an error.
- Only `http` and `https`; at most 2,048 bytes; no control characters. Names go through `domains.NormaliseHost`, with an international name turned into its ASCII form first.

### D3 — What the answer means

| Word | When |
|---|---|
| **Blocked** | Every request in question is refused. Exceptions, such as excluded prefixes, are named |
| **Blocked for some requests** | A path, method, browser, rate, check, part of the range, or one way in decides. It says which |
| **Not blocked by ServerDock** | Everything was read, and nothing refuses |
| **Not known** | Something that could refuse could not be read. **It never becomes "not blocked"** |

A block that was found stays "blocked" although another server is silent; the silent one is named. One line per app, blocked first, at most 100 lines; apps with nothing found are only counted.

**In every result:** "ServerDock can only see its own rules. Cloudflare, your provider's firewall, another program on the server or the app itself can still refuse this visitor." For a name behind Cloudflare the sentence comes first and links to Cloudflare lookups (administrators).

### D4 — An address, a range, a URL

- **Address:** every app on every server, public ports with an address list, and for administrators the panel and SSH.
- **IPv6:** a ban holds for a whole /64. The page says "banned with its network 2001:db8:1:2::/64", and lifting lifts all of it.
- **An address inside a rule's range** is blocked by that rule; the range is shown to those who may see addresses.
- **Range:** "all of it" when a rule covers it, "a part of it" when it only touches one. Bans inside are counted. Country, Tor and hosting lists are not tried for a range: "type one address to check them". `/0` is refused.
- **Private or the server's own address:** no visitor from the internet, and bans never apply to it (`Before` skips a local peer). **Cloudflare's own address** (`cfranges.Contains`): "This address belongs to Cloudflare, not to one visitor", and how to find the real one.
- **URL alone:** what everybody meets at this path, and which rules sort visitors, judged as a page view (GET) from an ordinary browser. **URL and address** is the exact case, and the page suggests it after a URL.
- **Host:** the exact name, else the wildcard one label up, as `hostTable.lookup`. The panel's name gives the panel's list; the server's address with a public port gives that app. **A host ServerDock does not know:** "ServerDock does not serve this name, so it cannot say", which is "not known".

### D5 — The way in decides

The guard believes an address only by how the visitor came (`Visitor` in `clientaddr.go`). So each line says for which way it holds:

| The name is | Judged as |
|---|---|
| direct, or behind the admin's own proxy | Proven: all rules, full bans |
| marked as behind Cloudflare | Claimed: a block matches, "always allow" and "only these" do not, a ban slows. Somebody who calls the server directly is judged as direct |
| in ServerDock's tunnel | Claimed: as above, but a ban refuses |
| not marked, but Cloudflare is seen in front (`AppGuard.Partly`) | "Not known: ServerDock sees Cloudflare instead of the visitor", with "Mark as proxied" |

The typed address is the **visitor's**, the one ServerDock works out from `X-Forwarded-For` or Cloudflare's header. The page never asks for headers.

### D6 — Saved is not in force

Rules come from the database; what counts is what the server confirmed. For each app `GuardStatus` is asked: confirmed version = saved version, else the line is "not known: web1 has not confirmed the saved rules". `closed` and "switched off at the console" are said as they are. A missing country or Tor list gives "not known" for that rule. The hub's own copy of the lists is used, and a server with another hash is "not known" for that rule.

**A connected server that is away** is "not known: web1 is not connected. It goes on enforcing what it last had." The bans of up to 4 servers are read at a time, 12 seconds in all, at most 8 pages each. A list not read to its end is "not known".

### D7 — Lift the ban

- The button **Lift this ban…** calls the existing `guard.unban` with the ban's app, domain and network. No new way to lift. It is there only when `can('guard.unban')`; others read "An administrator can lift it".
- One button per ban: an address can be banned in several apps. A rule is not a ban: its line links to the rule on the app's Protection page. The dialog names the app, the network and "It can be banned again for new strikes."
- `guard.unban` answers success also when there was nothing. So the page **asks again** and shows the new answer: "Lifted", or "It is still there". Without an answer: "The server took the request; its answer is not known." Another reason that still refuses stays visible.

## Data model, action, roles, MCP

**No migration.** Nothing is stored, and the typed text is not put into the page's address, so it is in no browser history or server log. `guard.check`: `{what, address?}` → `{read_as, verdict, lines[], not_known[], notes[]}`. Risk read, scope read, `POST` like every action.

| Who | Sees |
|---|---|
| Administrator, signed in | Everything: rule names, ranges, bans, panel list, SSH, port lists |
| Member, and API tokens | Verdict, app, kind, until; the name of an app's **own** rule, with an address in it masked. A member sees every project (plan 0039), so there is no other project to hide. A rule **for all apps** is only called that, without its name: `guard.get` refuses those rules to members today |
| | No addresses of rules or bans beside the typed one, unless `seesAddresses` allows it. For a range: numbers only, and no range wider than /24 or /48 |
| | Panel, SSH and port lists: "for administrators", not "not blocked" |
| MCP client | As a member, whoever owns the token (`seesAddresses` is always false for MCP). No link or offer to lift |

- `guard.check` joins `memberApps` in `internal/actions/member.go`, its golden file, `previewguard.go`, `held.go` and `api-types.ts`. By its flags it becomes the MCP tool `guard_check` (`mcp.Exposed`). It joins `remoteTextActions`.
- **`guard.bans`, `guard.unban` and `guard.get` stay closed to MCP.** Plan 0040 left guard data for AI clients to a decision of its own, so S3 writes a short ADR (next free number).
- **MCP writes its arguments to the activity log before the tool runs.** The redactor knows `://name:password@`, but not a password without a scheme, nor a query. So for this tool the log says only which kind was asked. A test pins it.
- **Limit:** 20 questions a minute for each person or token, one at a time on the server.

## Screen

A new tab **Is this blocked?** in ShieldDock (`ShieldTabs.svelte`, route `/shield/check`), and a link "Not in the list? Ask why an address is blocked" on Bans. ShieldDock must open for members with this tab only; what else they reach there today is **to be proven (S4)**. From top to bottom: **Guide** link, the field, **Check**; the verdict in words with a symbol, and what was read ("203.0.113.7, in 12 apps on 2 servers, at 14:02"); the lines (app and way in, what refuses, for which requests, until when, button or link); "Not known" as its own block; D3's sentence.

Focus goes to the verdict, which is announced once. "Until" is a time with its zone; no end reads "no end". "Not known" never gets a green tick. **The approved mock has no such page**, so nothing on it can be untrue, but its tab row grows by one: checked at 390 px.

## Threats

| # | Threat | Answer | What stays |
|---|---|---|---|
| T1 | The field makes the server call a stranger's address (SSRF) | No request, no DNS; a test runs with every dial forbidden | — |
| T2 | A password or token in the URL | D2; no input in errors, logs or the activity log | A script that calls the API sends what it sends; it is refused and not kept |
| T3 | A member or AI client finds out hidden addresses by asking | No addresses in answers, ranges at most /24 or /48, 20 a minute | **It can test an address it already suspects.** That is the purpose; in the guide |
| T4 | False comfort | Four words, "by ServerDock", D3's sentence, D6 | A counter near its limit is not seen |
| T5 | Text from a server or a rule name (also for an AI client) | Cleaned, shown as text, marked untrusted; an answer about another server's app is dropped (`appsOn`) | A taken-over server can lie about its own bans |
## Failure modes

Server away, agent too old, no answer in time or settings unreadable: its apps are under "Not known", with the reason. A restart forgets bans, and the page says so. A ban that ends or comes while asking: the answer carries its time. Asked too often, or another check runs: "Try again in a moment", and the old answer is taken away.

## Footprint

Idle: nothing. No timer, cache or table. One question: up to 4 policy sets compiled at a time and dropped, 8 ban pages of 128 KiB per server. Peak memory and time with 100 apps, 1,500 ranges and 4,096 bans are **to be measured (S2)**; the aim is under 10 MB and 1 second here. Program about +20 KB gzip, page about +5 KB gzip, loaded with its tab: estimates, measured in S5. The slim agent gets nothing.

## Steps

| Step | Content | Proof |
|---|---|---|
| **S1** (M) | `guard/explain.go`; no import cycle | The agreement test and fuzz below |
| **S2** (M) | Reading the input; `guard.check`: hosts, ways in, bans of all servers, confirmed state, ports, maintenance, login | Table tests with stub servers; memory and time |
| **S3** (S) | Roles, masking, limits, MCP tool, activity log, ADR, pins | A test for each row of the roles table |
| **S4** (M) | Panel list and SSH for administrators; the page, lifting, the links | Browser tests, also as a member |
| **S5** (S) | Guide with pictures, website, Guide link, `docs/security.md`, MCP guide, sizes | Site built and its gates run before the push |

The SSH line needs plan 0050 merged. It uses what root last read, with its time, and never asks root for this page. If 0050 is not there, the line is left out and the page says so.

## Tests

- **Agreement (the most important):** random policies, addresses, ways in and requests. "Blocked": `Before` refuses each request outside the named exceptions. "Not blocked": it refuses none. "Some": one refused and one let through are found, or the reason is a rate. Reverting one order rule in `Explain` must break it.
- **Input fuzz:** mapped forms, zones, host bits, `/0`, brackets, international names, user parts with and without scheme, `%2f` and `;` in paths. No input text in any error.
- **Each row of "What can refuse"**, each way in of D5, watch and ended rules; an "only these" rule that has ended still closes.
- **Not known:** server away, old agent, unconfirmed version, missing list, 9 ban pages, timeout. None gives "not blocked".
- **Roles:** member, read and write token, MCP of an administrator: no address, no all-apps rule name, no panel data; `guard.unban` refused to each.
- **Privacy:** a password and a token typed in the browser are not in the request; those sent by an MCP client are not in the activity log or server log.
- **Lifting:** a /64, one of two bans, a ban already gone, a lost answer. **By hand on a 1 GB server:** a real ban from another network, found and lifted, then the visitor gets in.
- **Page:** keyboard, screen reader words, 390 px, dark mode. **Only a person can test:** a visitor behind a real Cloudflare zone, and whether the four words are understood by somebody who did not set the rules up.

## Guide and reviews

`docs/guides/is-this-blocked.md` and its entry in `site/src/data/guides.ts`: a visitor says "I cannot get in"; ask for their address, and why it may be another one tomorrow; what the four words mean; lifting a ban and why it can come back; a rule instead of a ban; behind Cloudflare; what ServerDock cannot see; asking with an AI client. `app-protection.md` and `mcp.md` link to it.

**Reviews required:** `reviewer` (plan, diffs), `security` (D2, roles, MCP, T1 to T3), `systems` (D5, D6), `accessibility` (S4), `footprint` (S2, S5).

## Questions for the maintainer

1. **May every MCP read token use the tool, or only one that an administrator marked for it?** Recommended: every one. It answers about an address the person already has, shows no other address, and changes nothing. The plan is written on this.
