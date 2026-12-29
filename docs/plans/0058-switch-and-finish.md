# Plan 0058 — Moving in, part 2: switch and finish (Phase 3B: B5, B6)

**Status:** DRAFT, for review. Nothing built. **The same-server parts stand on B0** ([plan 0056](0056-guest-install-and-check-step.md#b0-the-proof-experiments)), which has not run. **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md), B5 and B6. **Builds on:** plans 0056, [0057](0057-load-data.md), [0049](0049-root-helper-and-server-pages.md), [0050](0050-server-firewall.md), [0053](0053-networks.md). **Decision:** [ADR 0055](../decisions/0055-moving-in-beside-the-old-panel.md).
**Screens:** `preview/import/switch`, `finish` and `banner`.

"To be proven (D8)" names an experiment of plan 0056, "(W2)" a step of this one.

## Goal

A tested app gets its visitors: one group at a time, with an automatic return when the check fails, and a Go back button later. When all are switched, ServerDock takes over certificates and ports 80 and 443 in one step, checks every domain, or puts everything back. No domain stops unless a person ticked it. No app that was behind a sign-in becomes open.

Roadmap: Phase 3B, items B5 and B6.

## Out of scope

- Bringing data back that was written in ServerDock after the switch.
- Zero downtime: the last copy needs the old app stopped.
- Changing the old panel's own records or its static proxy settings.
- Switching with Coolify's proxy in the first release. The route file is made so that it fits; its reader is B7.
- Load balancing between old and new, moving a part of the visitors.
- Apps on the host's own network as "Runs outside" (D9).
- HTTP/3.

## What exists

| Part | Where |
|---|---|
| The page for a stopped app, overrides of a route without a reload | `internal/deploy/routes.go`, `stopfirst.go`, `proxyspec.Static` |
| The visitor's address behind a named proxy, read from the right | `internal/agent/proxy/clientaddr.go` (`ClientEdge.Trusted`, `ViaProxy`) |
| A server of its own for one way in | `internal/agent/proxy/tunnelserver.go` |
| A signed answer that shows a name arrives at this ServerDock | the domain check's probe path (`domains.check`) |
| Uploaded certificates, change to automatic | `certificates.add`, `domains.use_certificate`, `domains.use_automatic` |
| DNS at Cloudflare | `domains.dns_set`, `domains.dns_fix` |
| Moves with states that survive a crash | `internal/adopt/run.go`, `return.go`, `after.go`; `internal/deploy/moverun.go` |
| Buttons that need root | `internal/hostjob/table.go`, with a security review for each new job |
| The upstream of a route must be in ServerDock's own app network | the agent's check in `proxy_apply` |

## Design: switch on the same server (B5)

### D1. The way of a visitor

```
visitor → old Traefik (80/443, ends TLS) → ServerDock's inner door → app
```

The old proxy keeps the certificate and renews it. ServerDock gets plain HTTP on this machine.

**The inner door** is one more HTTP server of the embedded proxy.

- Address: the gateway of `docker_gwbridge` (Dokploy), port 7081, or the next free one. Never all addresses. It exists only while at least one group is switched. To be proven (D7).
- **It answers only the old proxy.** Every app of the old Swarm is on the same bridge, so the door looks at the caller's address and closes the connection for any other. The address belongs to the container named in the move, and is read from Docker.
- That address can change when the proxy restarts. There is no polling: a refused caller makes ServerDock read the address again, at most once in 5 seconds, and one that is right then is let in. Until then visitors see the old proxy's 502 for a moment.
- It serves only names of switched groups. Every other name gets 421. The panel is never there.
- The visitor's address comes from `X-Forwarded-For` as `ViaProxy`, trusted from this one address. Traefik drops what the visitor sent (to be proven, D8). Protection, limits and logs see the real visitor. `X-Forwarded-Proto` is set to `https` by us only for requests from the door.
- After a reboot the bridge may come later than ServerDock. The failed listener is tried again when the Docker connection is back, as `RetryFailedPorts` does.
- No secret stands in the route file: the old proxy's settings may be readable by every old app (D6 of B0).

### D2. The route file

One file for each group in `/etc/dokploy/traefik/dynamic/`, called `serverdock-<group id>.yml`. Its shape is the one of experiment D8: the group's hosts, `priority: 1000000`, `tls: {}`, HTTP sent on to HTTPS, one server, the inner door.

- Built from a struct with a fixed template. Host names are ServerDock's validated ones, paths are never part of it. Nothing of the person's text gets in.
- **Written by a helper container**, not by root's helper: it works without the buttons of 0049. ServerDock's own program in the empty image, no network, no capabilities, read-only, and **one mount: that folder**. It writes a new file, syncs it, renames it. It can write and remove only names `serverdock-<number>.yml`. The path is a constant for each kind of panel, and a link in it is refused.
- The agent builds the container's body itself and a test pins every byte of it. The hub sends group, hosts and port.
- After writing, the way is measured (D3 step 3). A file that is there proves nothing.

### D3. The switch, step by step

The unit is a group (0056, D7). One switch at a time. The job is `movein_switch`; each state is written durably **before** the step.

| # | State | What happens | If it fails |
|---|---|---|---|
| 1 | `checking` | The checks of D4. Nothing changed yet | refused, with the reason |
| 2 | `door` | Domains are attached in ServerDock with the "Moving, back in a moment" page (503, `Retry-After`). Then the route file is written | file removed |
| 3 | | **Measure the way:** a request to the old proxy on this server, with the real name and TLS, has to come back with ServerDock's signed answer, within 15 s, for every host | file removed. **The old app was never stopped** |
| 4 | `stopping` | The old apps stop: Swarm to 0, Compose containers stopped with restart policy `no`. For a dump, the database runs until step 5 is over. The test copy is stopped | way back |
| 5 | `copying` | Data once more into **new** volumes or an emptied database, the same way as in the test. Nobody else may have the old data open | way back |
| 6 | `starting` | The real variables instead of the test's; deploy; health check | way back |
| 7 | `watching` | The page is replaced by the app. Measured through the old proxy: the signed answer, and `/` of each host answers no 5xx and is not worse than before step 2. For 60 s | way back |
| 8 | `switched` | Scheduled jobs that ran before are switched on. The test link and the test data are removed | a warning, no way back |

- Step 3 comes before the stop on purpose. The most uncertain part, whether our route wins, is known while the old app still runs. The cost: visitors see the page from step 2 on, a few seconds longer.
- **Outage limit:** the dialog shows an estimate from the test's times, and a limit (three times that, at least 10 minutes, changeable). When it is reached, the way back starts.
- An app that was stopped in the old panel is only copied, gets its domain and stays stopped. Its visitors see the page for a stopped app, not 404 as before; the page says so.
- **The old side stays quiet.** A Git push to the old panel would start the old app again (D9 of B0). Visitors would not notice, but its jobs would run twice. The dialog names the switch to turn off in the old panel and asks for a tick. ServerDock looks again whenever the page is opened and once a day in the daily job: "The old web runs again", with a button that stops it.

### D4. What refuses a switch

- The group was not tested, or an old app has changed since (image, variables, mounts): "Copy and test again".
- **Protection is missing.** For each host the old sign-in and address rules are compared with what ServerDock has. Basic auth needs a login here, a redirect needs a redirect. A host whose old rules are **not known** (records not read, forward auth, custom middleware) needs the person to choose: set a protection, or the statement "This app was open to everybody before", typed as the host's name. There is no "later".
- The old proxy cannot reach the door. It is tried before with the small test program of plan 0053 D6 in the old proxy's network. With ufw active the page shows the one rule: `ufw allow in on docker_gwbridge to any port 7081 proto tcp`. ServerDock's own firewall lets this bridge in already.
- Not enough room for the last copy.
- Two old routes for one host that differ by path, or a path in the rule: refused in this version, with the reason. Our file takes the whole host.
- Another switch, a finish, an update or an app's own job is running.

### D5. Going back

**The way back** (automatic) and **Go back** (the button) are one function, `giveBack`, and run in this order: ServerDock's page goes up; the new app stops; the old database and apps start with their recorded number and restart policy; wait until they run and pass their health check; **then** remove the route file; measure that the old app answers; detach the domains in ServerDock.

- The file is removed last. So visitors see a page, not an error, until the old app is there.
- If the old app does not start, the page stays, there is an alert, and the page of the move shows the commands. It is never called "back".
- **Go back** is there until the finish. The dialog says from when: "Everything written since 14:20 stays in ServerDock's copy and is not in the old app". Typed group name.
- ServerDock was dead in the middle: at the start every state from `door` to `watching` goes the way back before anything else is done. The file with commands in `DATA/moveins/` exists from step 2 on.
- If ServerDock does not run at all, switched apps are down: old proxy, no door. That is the same as with any proxy, and the guide says how to go back by hand: remove the file, start the service.

## Design: switch to a new server (B5)

The new server has ServerDock on 80 and 443. The old one has the agent with `moving-out` on (0056, D4). Steps 1 to 8 are the same, except for the way:

1. The old certificate is copied first (D7) and used here, so the name works here before DNS changes. Without one: "a short time without HTTPS until the new certificate is there".
2. **Late visitors.** DNS answers are remembered for minutes to hours. So the route file on the old server is still written, with the new server's address as `https` target and the name for TLS. Whoever comes to the old address reaches the new app. Their address then is the old server's, unless that is trusted for this app; ServerDock sets this trust while the file is there. To be proven (W4).
3. The measurement of step 3 goes from the old proxy to the new server.
4. After step 7: DNS. A table with each name, its record now and the new address. "Change it at Cloudflare" uses `domains.dns_set` when the zone is connected; else copy and "Check again". Nothing is changed at Cloudflare without the press.
5. When DNS answers with the new address from two public resolvers, `domains.use_automatic` is offered. The file on the old server stays until the person ends the move, at the earliest one day later.

**Finish for a new server** is only: every name points here, the late-visitor files are removed, `moving-out` is switched off, the server entry is removed. No ports change.

## Design: finish (B6)

### D6. The page before

Nothing is changed until the button. The page lists **every host** the old proxy knows (files, labels and records together), each with one of:

| Host | At the finish |
|---|---|
| Switched | served by ServerDock |
| Runs outside, reachable | served by ServerDock from the old container (D9) |
| Runs outside, not reachable | **will stop**; needs its own tick |
| Not moved, or not known | **will stop**; needs its own tick |

And each certificate: until when, or "none: a new one is asked for after the change; HTTPS may show a warning for some minutes".

Refused when: a switch runs; a host has no choice; something other than the old proxy holds 80 or 443; `--listen` or `--https-listen` is in `server.env`; the records of the hosts cannot be read completely ("ServerDock cannot promise that no domain stops").

### D7. Certificates

- The helper of D2, in a second mode with the folder mounted **read only**, reads `acme.json` and gives out only domain, certificate and key of the hosts asked for. The account key stays there. Bounds: 10 MB, 500 certificates.
- Each pair is checked by `certificates.add`'s own code (matching key, name, time left) and stored sealed. It is marked "from Dokploy". The keys are never logged and never in a browser.
- A copied certificate changes to automatic when a third of its life is left, in the daily certificate job, one name after the other. So there is no burst of orders and the limit of the certificate authority is not touched. "Now" is a button. To be proven (D10).

### D8. The change of the ports

Job `movein_finish`. Typed confirmation, a fresh code. `meta.front` becomes `finishing`, with the step in the move's row.

| # | Step | Undo |
|---|---|---|
| 1 | Copy and store the certificates; build the new proxy configuration and validate it without loading | forget them |
| 2 | Write the commands file. **Root job `oldpanel.hold`**: switches off `dokploy-traefik.timer` and `.service`, and arms a timer of 10 minutes that switches them on again and starts the old proxy | `oldpanel.release` with "back" |
| 3 | Old panel to 0 copies, so that it cannot make its proxy new | the recorded number |
| 4 | Old proxy: restart policy `no`, stop with 2 s grace | policy back, start |
| 5 | ServerDock loads 80 and 443, and keeps 8443 | load the guest configuration |
| 6 | Check every host on this server: TLS with the right name and certificate, the signed answer, no 5xx where there was none before. At most 90 s | |
| 7 | `front` = `front`. `oldpanel.release` with "done" ends the timer. The old panel's database goes to 0 | |

- **All or nothing.** One switched or outside host that fails in step 6: everything goes back in the reverse order. The page then says which and why. A host the person had ticked does not count.
- **If ServerDock dies in between:** its next start finds `finishing` and goes back. If it does not start, root's timer brings the old proxy back after 10 minutes. A reboot in between: the old timer was switched off, so ServerDock's start does it; the commands file is the last way. The old proxy and ServerDock cannot both hold the ports, so an old proxy that starts too early only fails to start.
- The route files stay in the old folder. After going back, every switched app works as before the finish.
- The gap: old proxy stopped to new configuration loaded, expected under 5 seconds (to be proven, D12). Running downloads and WebSockets are cut. The page says so.
- Browsers that used HTTP/3 with the old proxy fall back to TCP when nobody answers on UDP 443.
- **8443 stays open** after the finish, so the person's page does not break and they see the result there. "Close port 8443" is a button on the result; it is pressed on the new address. The daily job reminds after 7 days.
- "From outside" is not claimed. ServerDock checks on this server and what DNS says. The result offers a link to each site: "Open it once from your phone".

**Two new root jobs**, `oldpanel.hold` and `oldpanel.release(result: done|back)`. They take no name: the unit names and the container name are constants in the program. They need a security review and the pin test. Without root's helper (`--no-host-jobs`), the page shows the two commands to run by hand, checks that the timer is off, and says that nothing brings the old proxy back if ServerDock fails.

"Give the ports back" stays on the result page until the old panel is removed. It is the same undo.

### D9. "Runs outside ServerDock"

A host whose app cannot move is served from its old container.

- Table `outside_apps`: name, kind and id of the Swarm service or container, port, login rule. Its domains are rows of `domains` with this owner in place of a service.
- **The address is found by the agent**, never sent by the hub: for a Swarm task its address on `docker_gwbridge`, for a Compose container on its bridge. To be proven, also after a reboot (D11). The upstream rule of `proxy_apply` gets one exception: exactly this address, of exactly the recorded service or container, running.
- The address changes with every restart. ServerDock listens to Docker's events for these containers only (the filter is empty without outside apps), and looks again when a connection fails, at most once in 5 seconds. Between, the "not running" page. **An address whose container is gone is never used**, or a stranger's container could get the visitors.
- Not possible: the host's own network, a macvlan, more than one node. Those are in the "will stop" line, before anything changes. An app on the host's network would make ServerDock's proxy a way to every local service.
- Protection, limits, certificates and request logs work as for apps. The old sign-in has to be set again, as in D4.
- The panel lists them apart: "Runs outside ServerDock. No deploys, no backups, no logs." Buttons: open, protection, "Stop serving it" (typed).
- It needs Docker's Swarm to stay on. The page and the update check say so.

### D10. The old panel afterwards

ServerDock deletes nothing by itself (ADR 0055, point 6). From 7 days after the finish, an administrator can press "Remove Dokploy" and type `remove Dokploy`. Earlier only with a second tick.

- Removed: the services `dokploy`, `dokploy-postgres` and, where it exists, `dokploy-redis`; the container `dokploy-traefik`; the two systemd units (third mode of the root job: `oldpanel.release(removed)`); the old apps **that were switched**.
- Kept: all volumes, `/etc/dokploy`, images and everything that was not moved. The page lists the volumes with their size and links to the Docker page, whose own preview and typed count delete them.
- **Never `docker swarm leave`.** With an outside app the page says why. Without one it shows the command.
- After this there is no way back, and the dialog says so.

## Data model

Migration, next free number: `movein_groups` gets the states `checking`, `door`, `stopping`, `copying_final`, `starting_final`, `watching`, `switched`, `returning`, `returned`, and `switched_at`, `outage_limit_s`, `route_sha256`; `movein` gets `finish_step`, `finished_at`, `door_port`, `old_proxy_id`; `movein_hosts(movein_id, host, state, protection, accepted_by, accepted_at, certificate_id)`; `outside_apps`; `domains.outside_id`. `meta.front` also takes `finishing`.

## Actions

Administrators in a session only. **No API token, no AI client, no member.** The table tests pin it.

| Action | Risk | Notes |
|---|---|---|
| `movein.switch_plan` | read | checks of D4, estimate, host list |
| `movein.switch`, `movein.go_back` | destructive, `Confirm` = group | |
| `movein.accept_host` | sensitive | "was open before", "may stop": host typed, in the activity log |
| `movein.finish_plan` | read | |
| `movein.finish`, `movein.give_ports_back` | destructive, **fresh code** | `Confirm` = `take the ports` and `give the ports back` |
| `movein.close_guest_port` | sensitive | refused when asked through 8443 |
| `outside.list` | read, all | |
| `outside.protection_set`, `outside.remove` | sensitive, destructive | |
| `movein.remove_old` | destructive, **fresh code** | `Confirm` = `remove Dokploy` |
| job-only actions for the four jobs | `JobOnly` | as the person who queued |

Each change writes an activity entry. An automatic return and a failed finish also send an alert.

## Agent and proxy changes

- Local ops: `old_route(group, hosts, target)` and its removal, `old_certs(hosts)`, `old_proxy_addr`, `outside_addr`. On an enrolled server the first three also with `movingout/1`, checked by the agent's own switch.
- `proxyspec`: `Domain.Via` gets `oldproxy`, `Domain.Outside`; `Config.Door {listen, peer}`. The tests that no `trusted_proxies` is ever set stay.
- The list of allowed peers is a value in memory that a handler reads: a new address needs no reload.

## Screens

| On the mock | Why it cannot stay | Smallest change |
|---|---|---|
| "answered 200" as the proof | an old app answers too | "Arrives at ServerDock, and the app answers" |
| Go back without a word about data | D5 | the sentence with the time |
| Exact times | estimates | "about", from the test |
| A finish that is ready while a host is unknown | D6 | each host has a line and a choice |
| One tick for all domains that will stop | too easy to miss | one tick for each host |
| Basic auth "keeps working" | only if the records were read | D4 |
| Result "Every domain answers" | seen from this server only | "Checked on this server. Open each once from outside" |
| "Set up again" as done | ServerDock cannot know | ticks of the person, saved with the move |
| Remove Dokploy as if it frees all its disk | volumes are kept | the list, with sizes and the Docker page |
| No sign of the old side starting again | D3 | the line "The old web runs again" |
| Address of the panel after the finish | the page is open on 8443 | the result shows the new address, and the button to close 8443 |

The banner on the project list shows one line: groups switched, or "Switched back: blog". Progress uses a live region that speaks at each step, not each second.

## Security notes

| # | Threat | Answer | What stays |
|---|---|---|---|
| 1 | An app behind a sign-in becomes open | D4: refused without equal protection; unknown is not "none"; compared again in the job | a rule the old records did not show, accepted by a named person |
| 2 | An old app calls the inner door and forges a visitor's address | only the old proxy's address; own bridge address, not public | a container with `NET_RAW` that takes over the proxy's address on that bridge. It could reach the apps directly before |
| 3 | The route file sends visitors elsewhere | fixed template, validated hosts, only our file names | who can write there is root |
| 4 | The helper with a mount of a root folder | body built by the agent, one constant path, no network, one short run, links refused | |
| 5 | Certificate keys leak | only pairs asked for, sealed at once, no log; the account key is not read | |
| 6 | "Runs outside" as a way into the server | the agent finds the address; no loopback, no host network; port fixed by an administrator | the outside app itself has rights ServerDock does not give |
| 7 | Its address is reused | the container is checked at each event and failure; gone means the page | milliseconds |
| 8 | New root jobs | no values, constant names, review, pin test | |
| 9 | A finish locks everybody out | 8443 stays, SSH untouched, undo by ServerDock, then by root's timer, then by hand | both fail and nobody has SSH |
| 10 | A switched app's data in two places | old side stopped and looked at; old volume never written | the old panel deploys it again until the next look |

`docs/security.md` gets the door, the helper, the outside upstream and the two jobs.

## Failure modes

| What happens | What the person sees |
|---|---|
| Our route does not win | "Visitors still reach the old app. Nothing was stopped" |
| ufw blocks the door | the rule to copy, "Check again" |
| The last copy takes too long | way back at the limit, "The old app runs again since 14:31" |
| The new app does not become healthy | way back, with the deploy's log |
| The old app does not start again | the page stays up; red state; alert; commands |
| Old proxy restarts and has a new address | some 502 answers for a moment, then normal |
| Old Traefik is removed or changed by hand | the daily check and each page view: "Visitors do not reach shop/web" |
| Finish: a certificate has under 3 days left | a warning before; automatic right after |
| Finish: port 80 is taken by something new | back, with its name |
| Server restarts during the finish | back at the start; the page says what happened |
| DNS still shows the old server | "2 of 3 names point here"; late visitors come through |

## Footprint budget

- Idle RAM: **0** for installs without a move. With a switched group: one more listener, under 0.5 MB, until the finish. With outside apps: a filter on the event stream that is open anyway.
- Idle CPU: 0. No polling. Two checks in the daily job, only while a move is open.
- The helper: a short process of about 15 MB, for under a second.
- Program: ≤ 95 KB gzip, no new module. Agent for other servers: ≤ 15 KB. Panel JavaScript: ≤ 16 KB on the pages of the move.

After the finish and "Remove Dokploy" the server has several hundred MB more free memory than before the move.

## Steps

| Step | Content | Proof |
|---|---|---|
| W1 (M) | The inner door: server, caller check, `ViaProxy`, retry | an old app on the bridge is refused; forged headers; the proxy's new address after a restart; the Host rule |
| W2 (M) | Route helper: write, remove, pinned body | real Traefik: D8 as a test; a link in the path; names outside the pattern |
| W3 (L, in two parts) | Checks of D4, states 1 to 8, way back, Go back, start after a crash | kill at every state: the old app answers in the end; each refusal; no switch without protection |
| W4 (M) | New server: certificates, late visitors, DNS | two machines; an old DNS answer reaches the new app; the visitor's address |
| W5 (S) | Certificate reader, automatic later | keys in no log; a renewal with a test authority |
| W6 (M) | `outside_apps`, address finding, events, protection | restart and reboot of the container; an address taken by another container is not used |
| W7 (S) | Root jobs `oldpanel.*` with the 10 minute timer | pin test; ServerDock killed after the hold: the old proxy is back |
| W8 (M) | Finish and giving the ports back | kill at each of the 7 steps; one bad host puts all back; the gap measured |
| W9 (S) | Remove the old panel | with an outside app it still answers after it; volumes are there |
| W10 (M) | Pages, banner | words of this plan, axe |
| W11 (S) | Guides, ADR 0055 addition (port 8443, copied certificates), `architecture.md`, `security.md`, `features.md` | the site builds |

W1 to W3 are released together. W6 to W8 are released together: a finish without outside apps would switch off domains.

## Test plan

- **Unit:** file template with odd names; protection comparison (a table: old rule, what is here, result); host list from three sources; state machine with every exit; refusal through 8443; roles, tokens and AI clients refused.
- **Real Docker in CI, one-node Swarm with a real Traefik and test authority:** switch, automatic return for each failure, Go back, finish, going back, outside app. ServerDock killed at every state. ufw on, ServerDock's firewall on.
- **Real Dokploy, before the release:** the exit scenario of plan 0048: Git app, Compose app, Postgres, a volume and MariaDB moved on the same server and to a new one; one app left outside; one app moved back; Dokploy updated in the middle; reboot after the finish.
- **Measured:** the outage of each group, the gap of the ports, requests lost at 10 a second.
- **Browser and accessibility:** both pages, all states of the mock and of this plan; keyboard; the ticks for each host have the host's name in their label; 320 px; dark mode.
- **Manual, small server:** 2 GB with Dokploy and three apps, from install to removal; free memory before and after.

## Guide

`docs/guides/moving-from-dokploy.md`, second half: switching on the same server; moving to a new server and DNS; what Go back brings and what it does not; finishing; apps that run outside; removing Dokploy; by hand when ServerDock does not start. "Going back" is also a page of its own, because it is needed in a hurry. Pictures, `site/src/data/guides.ts`, Guide links on every page.

## Reviews required

`security` (W1, W2, W3's protection rule, W5, W6, W7); `systems` (W3, W4, W6, W8: states and crashes); `reviewer` (plan and each group); `accessibility` (W10); `footprint` (W1, W6, sizes).

## Only a person can test

- Real domains with visitors, a real certificate's renewal after the finish, HTTP/3 browsers with the old address in memory.
- Real DNS with its delays, a real Cloudflare zone.
- A Dokploy that has served for months, with settings nobody remembers.
- That the site opens from outside after the finish.

## Questions for the maintainer

None that hold up the build. Two defaults to know: port 8443 stays open after the finish until a person closes it, and "Remove Dokploy" never deletes volumes.
