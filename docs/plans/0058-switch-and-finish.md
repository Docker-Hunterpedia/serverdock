# Plan 0058 — Moving in, part 2: switch and finish (Phase 3B: B5, B6)

**Status:** revision 4, approved. All changes asked for by `security` and `systems` are in (see [Review changes](#review-changes)). **B0 has run** ([research 11](../research/11-move-proof.md)): see [What B0 showed](#what-b0-showed) and [Not tested](#not-tested). Nothing built. **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md), B5 and B6. **Builds on:** plans 0056, [0057](0057-load-data.md), [0049](0049-root-helper-and-server-pages.md), [0050](0050-server-firewall.md), [0053](0053-networks.md). **Decision:** [ADR 0055](../decisions/0055-moving-in-beside-the-old-panel.md).
**Screens:** `preview/import/switch`, `finish` and `banner`.

"D8 of B0" names an experiment of plan 0056; its result is in research 11. "(W2)" is a step of this plan.

## Goal

A tested app gets its visitors: one group at a time, with an automatic return as long as no visitor has reached the new app, and a Go back button afterwards. When all are switched, ServerDock takes over certificates and ports 80 and 443 in one step, checks every domain, or puts everything back. No domain stops unless a person ticked it. No app that was behind a sign-in becomes open.

Roadmap: Phase 3B, items B5 and B6.

## Out of scope

- Bringing data back that was written in ServerDock after the switch.
- Zero downtime: the last copy needs the old app stopped.
- Changing the old panel's own records or its static proxy settings.
- Switching with Coolify's proxy in the first release. The route file is made so that it fits; its reader is B7. Until then `movein.switch` and `movein.finish` **refuse** Coolify, and a test pins it: root's way back knows Dokploy's names only.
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
visitor → old Traefik (80/443, ends TLS) → TLS again → ServerDock's inner door → app
```

The old proxy keeps the visitors' certificate and renews it.

**The inner door** is one more HTTPS server of the embedded proxy.

- **The door speaks TLS, so that nobody can stand in its place.** The old proxy checks that it talks to this ServerDock:
  - A small authority only for the door, made at the first switch: `DATA/door-ca/`, `0700`, its key `0600`. Made and read like the one in `internal/portca`, but not the same one: clients of databases trust that one. It is limited to one name, `door.serverdock.internal`.
  - The door's certificate is made in memory and renewed in a handshake, as `portca` does. No timer.
  - The route file has the authority's **public** certificate in `rootCAs`, and `serverName: door.serverdock.internal`. No key, no secret. The old proxy trusts it for this one target only.
  - The door chooses the site by the `Host` header, which the old proxy passes on. The name in TLS is always the door's.
  - The folder is in no state backup and is deleted with the last route file. If it is missing, `settleDoor` makes a new one and writes the files again.
  - The check itself was seen in the lab with another target: right certificate 200, unknown authority or other name 500 (W4). The certificate's text inside the route file, in place of a path, is tried in W1a.
- **Fallback, only if W1a shows that an old Traefik cannot do this:** plain HTTP. Then somebody in the door's place can read **and change** everything, passwords and cookies too. For a group whose old app was not on the network shared by all old apps, the page says so before the switch and wants its own tick. The fallback is not built beforehand. With it, condition 7 below needs its explicit mark.
- **One function keeps the door right: `settleDoor`.** It is called at the switch, at every start of ServerDock, when Docker is back, and after each event below. It
  1. reads bridge, gateway and proxy address from Docker;
  2. opens the listener;
  3. writes the route files again, only if they differ;
  4. **measures the signed answer** as in D3 step 3.

  So a network that was made anew, or a proxy put on another bridge while ServerDock was off, is found at the next start. If the measurement fails: an alert with the reason, the ufw rule if the interface has changed, and the Go back button. **Nothing goes back by itself.**
- Address: the gateway of a bridge that the old proxy is on. **The port is chosen once**, at the first switch: 7081, or the next free one, kept in `door_port`. If something else holds it later: an alert that names the holder, and no other port, because the person's ufw rule names this one. Never all addresses. The door exists only while at least one group is switched. For Dokploy this is `docker_gwbridge` (works, D7 of B0). For Coolify it is the gateway of the network `coolify`; `host.docker.internal` is another gateway and does not work (C4).
- **Which bridge, is read each time**, from the networks of the proxy's container. If somebody connected the proxy to `bridge` as well, it has no address on `docker_gwbridge` any more and calls from `bridge` (E6). Then the door is on that gateway, and the rule for ufw names that interface.
- **It answers only the old proxy.** Every app of the old Swarm is on the same bridge, so the door looks at the caller's address and closes the connection for any other. The address is read under the **full id** of the container recorded in the move, not under the entry's name, which is made from another id.
- **The address is looked up fresh and never stored:** at each start of the proxy, of Docker and of ServerDock. It changed at every restart in the lab.
- **The address is never trusted longer than the container has it.** When Traefik stops, Docker gives its address to the next old app: seen in the lab (D19). So, only while a door exists, ServerDock opens a **second** stream of Docker's events, for the types `container` and `network`:
  - Today's stream cannot serve: it asks for containers with our label only. And connect and disconnect are events of the **network**; a filter on the container drops them. So our code picks out the proxy, by `Actor.ID` or the attribute `container`, and a new container by its name.
  - At its stop, its death, and at **any** connect or disconnect the allowed address is emptied **at once**. Then, and at its start, `settleDoor` runs. A connect counts too: put on `bridge`, the proxy loses its address on `docker_gwbridge`, and the next old app may get it.
  - If the stream breaks, the door is closed until the address was read again.

  Meanwhile visitors see the old proxy's 502 for a moment. There is no polling.
- The container is the recorded id, or a new one with the same name, image and mount of the dynamic folder (Dokploy makes its proxy new sometimes). Anything else needs a person.
- It serves only names of switched groups. Every other name gets 421. The panel is never there.
- **Who the visitor is: today's judgement, one step further out.** The old proxy always adds the caller it saw as the **last entry of the last `X-Forwarded-For` line**. Everything before it may be made up (D18, E7 of B0). This last entry takes the place of the peer (`r.RemoteAddr`), and then `Visitor` judges as at the front door (`cfranges`, `Proxied`). So a site behind Cloudflare keeps its visitors' addresses, for ServerDock and for the app. The switch marks a domain as proxied when its DNS says so. The result is always a **claim**: as through a tunnel it may be held against a visitor, never for them.

  Seven conditions, each with a test of that name in W1b:

  | # | Condition | Test |
  |---|---|---|
  | 1 | The caller check comes first, on the real connection. Only then the last entry replaces `r.RemoteAddr` | `TestDoorChecksCallerBeforeEntry` |
  | 2 | "Cloudflare only" is never satisfied at the door: `FromCF` is always false there. Such an app stays closed until the finish, and the page says so before the switch | `TestDoorNeverFromCloudflare` |
  | 3 | Cloudflare's headers, `Forwarded` and `X-Real-Ip` are removed before the app, unless the last entry is in `cfranges`. Also when the entry is a local one, for which today's `StripForged` keeps them | `TestDoorStripsForgedHeaders` |
  | 4 | The new kind (`ViaOldProxy`) is a claim everywhere: `signer` (domain and address), `guardRequest` (`Claimed`), `visitorClass`, `signin` in `challenge.go`, `noteCountry`, `viaName`. Never `ViaDirect`, `ViaProxy` or `Tunnel: true`. Without its own case the first three fall to "no address", and one attacker locks everybody out of a login | `TestDoorKindIsClaimEverywhere` |
  | 5 | A last entry that is missing, unreadable, private or one of this server's own addresses, the public ones too, is `ViaUnknown`. It is never banned | `TestDoorUnknownEntry` |
  | 6 | A Cloudflare entry on a domain not marked as proxied: no ban, and its sign-ins count under domain and address, not in the map of direct visitors as `ViaUndeclared` does today | `TestDoorCloudflareNotDeclared` |
  | 7 | The door is no "public port": `secure()` is true there, because of its TLS. Otherwise bans would land under `:port` and the browser check would refuse everybody | `TestDoorIsNotAPublicPort` |

- A rule "Only these addresses" is not satisfied through the door, because an address there is a claim; nobody gets into such an app until the finish. The page says so before the switch and advises to switch it last, right before the finish.
- **What is learned at the door is kept apart.** Bans, strikes, slowings and the login gate's counts of claimed addresses carry the mark "door" beside service, domain and address (`scope()` in `internal/guard/evaluate.go`; the keys in `siterules.go`), also for `ViaCloudflare` at the door. They hold only for requests through the door. Otherwise a ban made with a forged address would hit the real customer after the finish, for up to 24 hours. Go back deletes those of the group's domains; when the door closes all are deleted, and a start that finds no door deletes what is left.
- `X-Forwarded-Proto` from the old proxy may be made up as well. The door drops it and sets `https` itself: our route file sends plain HTTP on to HTTPS, so what arrives came over HTTPS.
- After a reboot the bridge may come later than ServerDock. `settleDoor` runs again when the Docker connection is back.
- **No secret stands in the route file.** Every old app on Dokploy's network can read the old proxy's whole configuration over its API, with user names and password hashes, and every user of the server can read the files (D5, D6 of B0). So a secret header between the old proxy and the door would be no proof either. The report of 0056 tells the person, and the page before the switch says it again where an old login is taken over: "Use a new password".

**If somebody takes the proxy's address on purpose.** That an address is handed on after a stop was seen. Whether an old app with the right `NET_RAW`, which Docker gives by default, can take it **while the proxy runs** was **not tested**. This plan assumes that it can. The design has to be safe then, and is:

| What the attacker gets | Why it is not more |
|---|---|
| Requests to switched apps, without the old proxy in between | the same apps are open to the internet anyway; logins are asked at the door as everywhere |
| Any last entry it likes, a Cloudflare one with its header too | a claim: passes no address rule, no "Cloudflare only", skips no login |
| By changing the entry it escapes bans and the limits for each visitor | **stays**, until the door closes |
| It can have a stranger banned at the door, and close **new** sign-ins of a domain (100 wrong ones in 5 minutes, `maxName`) | **stays**, until the door closes. Who is signed in already goes on. Nothing of it holds for the panel, SSH, the firewall or after the finish |
| The panel, other apps, the server | not behind the door: 421 |
| It takes the **gateway's** address, so that the old proxy calls it in place of the door | an **outage** of the switched apps, no more: it has no certificate of the door, and the old proxy refuses it (500). Nothing is read or changed. By reasoning; not tested |

W1a tries both on purpose. The two tries are a condition for the **release**. If one shows more than this table, the plan goes back to `security`.

### D2. The route file

One file for each group in `/etc/dokploy/traefik/dynamic/`, called `serverdock-<group id>.yml`. Its shape is the one of experiment D8: the group's hosts, `priority: 1000000`, `tls: {}`, HTTP sent on to HTTPS, one server, the inner door as `https://ADDRESS:PORT`, with a `serversTransport` of the file's own: `serverName` and `rootCAs` (D1), never `insecureSkipVerify`. The route on plain HTTP leaves out `/.well-known/acme-challenge/`, so the old proxy still renews its certificates. In the lab there was no new order: the same certificate stayed.

- Built from a struct with a fixed template. Host names are ServerDock's validated ones, paths are never part of it. Nothing of the person's text gets in.
- **Written by a helper container**, not by root's helper: it works without the buttons of 0049. ServerDock's own program in the empty image, no network, no capabilities, read-only, and **one mount: that folder**. It writes a new file, syncs it, renames it. It can write and remove only names `serverdock-<number>.yml`. The path is a constant for each kind of panel, and a link in it is refused.
- The agent builds the container's body itself and a test pins every byte of it: uid 0 with **no** capability (that is enough to write, sync, rename and remove there, D20), read-only root, no network, `no-new-privileges`, limits of memory and time. The hub sends group, hosts and port; the door's address comes from the agent, and the public certificate from its file.
- It is the helper that already reads these files in plan 0056 (D5), with a mode that writes.
- After writing, the way is measured (D3 step 3). A file that is there proves nothing.

### D3. The switch, step by step

The unit is a group (0056, D7). One switch at a time. The job is `movein_switch`; each state is written durably **before** the step.

| # | State | What happens | If it fails |
|---|---|---|---|
| 1 | `checking` | The checks of D4. Each host is asked for `/` through the old proxy **without a login** (how: 0056, D7); status, "no answer" or "handshake failed", and the host a redirect goes to, are kept. Nothing changed yet | refused, with the reason |
| 2 | `door` | Domains are attached in ServerDock with the "Moving, back in a moment" page (503, `Retry-After`). Then `settleDoor` (D1) opens the door and writes the route file | file removed |
| 3 | | **Measure the way:** a request to the old proxy on this server, with the real name and TLS, has to come back with ServerDock's signed answer, for every host. The old proxy may need **up to 5 s** to notice the file (2.3 s were seen); only after that it counts as "does not win". Only the signed answer counts, never a status: a door that does not answer gives 502, and Coolify answers 503 for a name it does not know | file removed. **The old app was never stopped** |
| 4 | `stopping` | The old panel's clean-up is read once more: it must be off. The old apps stop, **through Docker, never through the old panel**: Swarm to 0, Compose containers stopped with restart policy `no`. For a dump, the database runs until step 5 is over. `old_scale` returns at once, so ServerDock **waits until no running container has the old volume**, with the app's own stop time as the limit. The test copy is stopped | way back |
| 5 | `copying` | **The test's data is deleted first**; it is thrown away anyway, and a small disk needs the room. Then the data once more into **new** volumes or a new database, the same way as in the test. Nobody else may have the old data open | way back |
| 6 | `starting` | The real variables instead of the test's, without a limit that was made for the test only; deploy; health check | way back |
| 7 | `proving` | **Visitors still get the page.** ServerDock waits until the server confirms the app's login and address rules as `enforcing`. Then its own signed request goes through old proxy and door to the new app: the signed answer, no 5xx, not worse than in step 1. **Without a login** the answer is compared with step 1, by **the rule of the closed door** (below) | way back. Nothing is lost |
| 8 | `switched` | `switched_at` is written durably. **Then** the page is replaced by the app. Scheduled jobs that ran before are switched on, the test link is removed. The app is watched for 60 s | an alert and the "Go back" button. **No automatic return** |

**The line is `switched_at`.** Before it, every failure and every crash goes the way back. After it, visitors have written into the new app, and ServerDock never takes that away by itself: not after a 502, not at a start after a crash.

**The rule of the closed door** (step 7, and step 6 of the finish). Before: any 4xx, a redirect to a sign-in, a failed handshake or no answer. Now: a 2xx without a login. That is a **failure**.

- Before was 401, 403 or a redirect to a sign-in: always a failure. No statement of a person switches this off.
- Before was another 4xx, a failed handshake or no answer: a failure too, unless the person has typed the statement of D4 for this host. Such an answer can mean a lock that our question did not fit: an address, a header, a client certificate, a VPN.

More on the steps:

- Step 3 comes before the stop on purpose. The most uncertain part, whether our route wins, is known while the old app still runs. The cost: visitors see the page from step 2 on, a few seconds longer.
- **Outage limit:** the dialog shows an estimate from the test's times, and a limit (three times that, at least 10 minutes, changeable). When it is reached before `switched_at`, the way back starts.
- An app that was stopped in the old panel is only copied, gets its domain and stays stopped. Its visitors see the page for a stopped app, not 404 as before; the page says so.
- **The old panel's clean-up is off before the first stop, and given back.** How is in 0056, D8: the person turns it in Dokploy, ServerDock reads and remembers. After the way back or Go back of the **last** switched group, the page says "Turn Dokploy's clean-up on again" until it is done. After the finish the old panel stands still, and so does its clean-up; after "Give the ports back" the line about it is there again.
- **Coolify's own "Stop" is never used**, by us or by the person: it removes the containers, and with "delete unused volumes" on it deleted a volume with its data (E1 of B0). `docker stop` and policy `no` leave both.
- **The old side stays quiet.** After a restart of the proxy, of Docker and of Dokploy, apps at 0 stayed at 0 (E5). But a Git push to the old panel would start the old app again (D9 of B0). Visitors would not notice, but its jobs would run twice. The dialog names the switch to turn off in the old panel and asks for a tick. ServerDock looks again whenever the page is opened and once a day in the daily job: "The old web runs again", with a button that stops it.

### D4. What refuses a switch

- The group was not tested, or an old app has changed since (image, variables, mounts): "Copy and test again".
- **The old panel's nightly clean-up is on, or not known** (0056, D8). It would remove the old app's image, and "Go back" with it. An old image or container that is gone already refuses too.
- **Protection is missing.** For each host the old sign-in and address rules are compared with what ServerDock has. The old rules are the union of the proxy's **files**, the labels and the records (0056, D7), **read again in the job**, not taken from the saved report. "Files" means the dynamic folder **and the static settings**: `traefik.yml`, on Coolify the arguments of the proxy's container. In the lab a rule written by hand was in neither record nor label. **And the old route is asked without a password** (D3 step 1): if it answers 401, 403 or sends to another host, and no source shows why, the rules of this host are not known. The same for a failed handshake, no answer, and every host with `otherLock` (0056, D5). A 200 proves nothing: `/admin` may be closed all the same. Basic auth needs a login here, a redirect needs a redirect. A middleware on an entry point of the old proxy counts for every host. A host whose old rules are **not known** (a file that cannot be read, forward auth, custom middleware, another lock) needs the person to choose: set a protection, or a statement, confirmed by typing the host's name. There is no "later". Which statement is offered depends on what the old route answered:
  - 401, 403 or a sign-in: "The app itself asks for the sign-in". The rule of the closed door (D3) checks it before any visitor gets in.
  - all else: "This app was open to everybody before". With `otherLock`, a 4xx or no answer, the page first says what was found: "The old address answered only to some visitors, or not on the public ports. After the switch everybody can open it."
- The old proxy cannot reach the door. It is tried before with the small test program of plan 0053 D6 in the old proxy's network. With ufw active the page shows the one rule: `ufw allow in on docker_gwbridge to any port 7081 proto tcp`, with the interface and port that D1 found (blocked without it, open with it: D7). ServerDock's own firewall lets this bridge in already.
- Not enough room for the last copy.
- Two old routes for one host that differ by path, or a path in the rule: refused in this version, with the reason. Our file takes the whole host.
- Another switch, a finish, an update or an app's own job is running.

### D5. Going back

**The way back** (automatic) and **Go back** (the button) are one function, `giveBack`, and run in this order: **look whether the old image, the old containers and the old volume are still there** (if not, Go back is refused with the reason and the new app keeps running); ServerDock's page goes up; the new app stops; the old database and apps start with their recorded number and restart policy; wait until they run and pass their health check; **then** remove the route file; measure that the old app answers; detach the domains in ServerDock and delete what the door learned about them (D1).

- The file is removed last. So visitors see a page, not an error, until the old app is there.
- If the old app does not start, the page stays, there is an alert, and the page of the move shows the commands. It is never called "back".
- **Go back** is there until the finish. The dialog says from when: "Everything written since 14:20 stays in ServerDock's copy and is not in the old app". Typed group name.
- ServerDock was dead in the middle: at the start every state from `door` to `proving` goes the way back, as a job that waits for Docker and is tried again (0056, D11), before any deploy job. With `switched_at` the app stays, and what is missing of step 8 is done. The file with commands in `DATA/moveins/` exists from step 2 on.
- If ServerDock does not run at all, switched apps are down: old proxy, no door. That is the same as with any proxy, and the guide says how to go back by hand: remove the file, start the service.

## Design: switch to a new server (B5)

**Built after the same-server way** (W4). Its data path is step S12 of plan 0056.

The new server has ServerDock on 80 and 443. The old one has the move-only agent with `moving-out` on (0056, D4). Steps 1 to 8 are the same, except for the way:

1. The old certificate is copied first (D7) and used here, so the name works here before DNS changes. Without one: "a short time without HTTPS until the new certificate is there".
2. **Late visitors.** DNS answers are remembered for minutes to hours. So the route file on the old server is still written, with an `https` target. Whoever comes to the old address reaches the new app.
   - **The panel does not choose the target.** Root gives it at the console: `moving-out on --to ADDRESS`; without it, it is the address of the panel the agent is enrolled to. The agent writes only that one, and takes only hosts that the old proxy routes already. Otherwise a taken-over panel could send any site of the old server, passwords and all, to a stranger.
   - In the file `serverName` is the host, and certificates are checked. `insecureSkipVerify` is never written; the template test pins it. Tried in the lab: with `serverName` and the right certificate 200; without `serverName`, with another name or an unknown authority 500. So the file always has `serverName`.
   - **The visitor's address from there is a claim**, by the same code and conditions as at the door (D1), with a mark of its own that is deleted when the late-visitor files go. It is held against a visitor and never for them: every app on the old server leaves with that same address. So "Only these addresses" refuses late visitors, and the page says so.
   - This trust ends by itself with `moving-out`, after 14 days at most, also when nobody finishes the move. After that the old address may belong to somebody else.
3. The measurement of step 3 goes from the old proxy to the new server.
4. After step 7: DNS. A table with each name, its record now and the new address. "Change it at Cloudflare" uses `domains.dns_set` when the zone is connected; else copy and "Check again". Nothing is changed at Cloudflare without the press.
5. When DNS answers with the new address from two public resolvers, `domains.use_automatic` is offered. The file on the old server stays until the person ends the move, at the earliest one day later.

**Finish for a new server** is only: every name points here, the late-visitor files are removed, root switches `moving-out` off there, the server entry is removed. No ports change. If `moving-out` ended before the files were removed, the panel cannot remove them any more: `moving-out off` lists the files that are left and offers to delete them. The page warns 3 days before the end.

## Design: finish (B6)

### D6. The page before

Nothing is changed until the button. The page lists **every host** the old proxy serves. The proxy's own files and the labels say which; the records only add names and logins. A host that is in the files and not in the records has its own line: "Found in the proxy's files only". Each host has one of:

| Host | At the finish |
|---|---|
| Switched | served by ServerDock |
| Runs outside, reachable | served by ServerDock from the old container (D9) |
| Runs outside, not reachable | **will stop**; needs its own tick |
| Not moved, or not known | **will stop**; needs its own tick |

And each certificate: until when, or "none: a new one is asked for after the change; HTTPS may show a warning for some minutes".

**Rules on an entry point** of the old proxy (a sign-in or an address rule for everything) still protect switched apps while the old proxy is in front, and are gone for all of them at the finish. They are listed here, and refused until each host has an equal rule in ServerDock or the typed statement of D4. The same for a client certificate asked for by the default TLS options, and for a host "Runs outside" with `otherLock`.

Refused when: a switch runs; a host has no choice; something other than the old proxy holds 80 or 443; `--listen` or `--https-listen` is in `server.env`; the **files or labels** cannot be read completely ("ServerDock cannot promise that no domain stops"). Records that cannot be read do **not** refuse it: a Dokploy update that renames a column must not keep anybody behind the old proxy.

While a finish runs, ServerDock's own update, a restore of its state and `serverdock upgrade` are refused, and the other way round.

### D7. Certificates

- The helper of D2, in a second mode with the folder mounted **read only**, reads `acme.json` and gives out only domain, certificate and key of the hosts asked for, and only hosts of this move. The resolver's `Account` with its key is never given out. Bounds: 10 MB, 500 certificates.
- Each pair is checked by `certificates.add`'s own code (matching key, name, time left) and stored sealed. It is marked "from Dokploy". The keys are never logged and never in a browser.
- A copied certificate changes to automatic when a third of its life is left, in the daily certificate job, one name after the other. So there is no burst of orders and the limit of the certificate authority is not touched. "Now" is a button. Tried in the lab: after the change to automatic a new certificate came within 25 s, from a test authority (D10).

### D8. The change of the ports

Job `movein_finish`. Typed confirmation, a fresh code. The step is written durably in the move's row (`finish_step`) before it is done. `DATA/front` (0056, D2) stays `guest` until the finish is committed.

| # | Step | Undo |
|---|---|---|
| 1 | Copy and store the certificates; build the new proxy configuration and validate it without loading | forget them |
| 2 | Write the commands file. **Root job `oldpanel.hold`**: switches off `dokploy-traefik.timer` and `.service`, and arms the way back of root (below) | `oldpanel.release` with "back" |
| 3 | Old panel to 0 copies, so that it cannot make its proxy new | the recorded number |
| 4 | Old proxy: restart policy `no`, stop with 2 s grace | policy back, start |
| 5 | ServerDock loads 80 and 443, and keeps 8443 | load the guest configuration |
| 6 | Check every host on this server: TLS with the right name and certificate, the signed answer, no 5xx where there was none before, and the rule of the closed door (D3). "Before" is what step 1 of the switch kept; for a host "Runs outside" the old proxy is asked right before step 2. At most 90 s | everything back |
| 7 | **`finish_step = committed`**, durably. From here it goes **forward**, with the one exception in step 8 | none; "Give the ports back" is a new job |
| 8 | `oldpanel.release` with "done", tried again until root **confirms** it; then `finish_step = released`. Root can also answer **"I already gave the ports back"**: then `finish_step` is cleared, ServerDock stays `guest`, `settleDoor` opens the door, and the page says so | done again at the start |
| 9 | `DATA/front` = `front`, and the flag "guest port open" (below) | done again at the start |
| 10 | The old panel's database to 0. The door is closed and what it learned is deleted. Only now the page says "done" | done again at the start |

- **Why root comes before `front`:** if ServerDock dies with `front` written and root's timer still armed, the timer gives the ports back to the old proxy. ServerDock would then start as `front`, find 443 taken and stop, and every switched app would be down. In this order a start with `committed` begins as `guest`, on 8443, which always works. It asks root first, and only then loads 80 and 443 again.

- **The order is the one tried in the lab for Dokploy (E4),** and back again: all routes answered with their old certificates.
- **Why the timer has to go although the stop is clean:** after a clean stop Dokploy's timer does nothing. After a start that failed on a taken port it starts the proxy as soon as the port is free, even with policy `no` (D12). Any failed try would arm it.
- **Coolify, for later (B7), other order:** first `coolify`, then `coolify-redis` and `coolify-db`: policy `no`, `docker stop`. **Only then** `coolify-proxy`: policy `no`, `docker stop -t 2`. The other way round Coolify starts its proxy again (after 8 s, as a new container, C6). Back: `coolify-proxy` first, for the visitors, then `coolify-db`, `coolify-redis`, `coolify`, each with its recorded policy. The way back on Coolify was not tried as a whole. There is no timer to switch off. Root's way back needs **its own list of names and its own order** for Coolify; Dokploy's must not be reused.
- **All or nothing.** One switched or outside host that fails in step 6: everything goes back in the reverse order. The page then says which and why. A host the person had ticked does not count.
- **If ServerDock dies in between,** its next start reads `finish_step`. Before `committed` it goes back. From `committed` on it goes forward: steps 8 to 10 can be done twice without harm. While root has not confirmed, the page says "The ports are ServerDock's. One last step is still being tried", never "done".
- **Root's way back does not need ServerDock, and survives a reboot.** `oldpanel.hold` writes and **enables** a unit of its own with a timer: 10 minutes after the hold, 4 minutes after each boot, then every 5 minutes. When it runs:
  - ServerDock holds port 80: it does nothing;
  - else it gives the ports back **itself**: restart policy `always`, `docker start dokploy-traefik`, the old timer and service on, the services `dokploy-postgres` and `dokploy` to the recorded number. The old service alone is not enough: it starts the proxy only after a start that failed (D12).
  - it writes down for root that it did so. A later `release(done)` gets the answer "I already gave the ports back";
  - `release` removes the unit and the timer. `hold` twice keeps the first timer.
- **A restored state** from before the finish does not change the ports, because `DATA/front` is not in it. If the file says `front`, moves in the restored state are shown as ended, and nothing goes back by itself.
- The route files stay in the old folder, and `DATA/door-ca/` with them, until the old panel is removed. After going back `settleDoor` opens the door again, and every switched app works as before the finish.
- The gap: old proxy stopped to new configuration loaded, expected under 5 seconds. Seen: the stop takes 0.9 s, 3 s with an open download, and ServerDock took the ports in 0.7 s. The way back took 1.6 s to the first answer. Running downloads and WebSockets are cut. The page says so.
- Browsers that used HTTP/3 with the old proxy fall back to TCP when nobody answers on UDP 443.
- **8443 stays open** after the finish, so the person's page does not break and they see the result there. `front` alone means `:443` only, so a saved flag "guest port open" adds 8443 as an **extra** listener, also after a restart or an update. If it cannot be bound, that is logged and never stops the start. A restore of the state clears the flag. "Close port 8443" is a button on the result; it is pressed on the new address. The daily job reminds after 7 days.
- "From outside" is not claimed. ServerDock checks on this server and what DNS says. The result offers a link to each site: "Open it once from your phone".

**Two new root jobs**, `oldpanel.hold` and `oldpanel.release(result: done|back)`. They take no name: the unit names and the container name are constants in the program. Root takes `hold` and `release(back)` only with the panel's word that a code was asked, as `AllowImportant` does today (`internal/hostjob/table.go`). `release(removed)` (D10) is refused while a hold is armed. They need a security review and the pin test. Without root's helper (`--no-host-jobs`), the page shows the two commands to run by hand, checks that the timer is off, and says that nothing brings the old proxy back if ServerDock fails.

"Give the ports back" stays on the result page until the old panel is removed. It is the same undo.

### D9. "Runs outside ServerDock"

A host whose app cannot move is served from its old container.

- Table `outside_apps`: name, kind and id of the Swarm service or container, port, login rule. Its domains are rows of `domains` with this owner in place of a service.
- **The address is found by the agent**, never sent by the hub: for a Swarm task its address on `docker_gwbridge`, for a Compose container on its own bridge, because it has none on `docker_gwbridge`. It is read under the container's full id, and never stored. This worked with the old proxy stopped and after a restart of the lab, with a new address each time (D11). Not tried with Swarm's VIP services, which a normal Dokploy uses. The upstream rule of `proxy_apply` gets one exception: exactly this address, of exactly the recorded service or container. The agent reads from Docker **right before it accepts it** that the container runs and has the address, and that the address lies in the range of the recorded network. Never the gateway's own address: that is the host.
- The address changes with every restart. ServerDock follows Docker's events for these containers through the second stream of D1, which is open only while a door or an outside app exists, and looks again when a connection fails, at most once in 5 seconds. Between, the "not running" page: that is what each restart of an outside app costs its visitors. How long is measured in W6, and the page says it. **An address whose container is gone is never used**, or a stranger's container could get the visitors.
- Not possible: the host's own network, a macvlan, more than one node. Those are in the "will stop" line, before anything changes. An app on the host's network would make ServerDock's proxy a way to every local service.
- Protection, limits, certificates and request logs work as for apps. The old sign-in has to be set again, as in D4.
- The panel lists them apart: "Runs outside ServerDock. No deploys, no backups, no logs." Buttons: open, protection, "Stop serving it" (typed).
- A Compose container without a restart policy does not come back after a restart of Docker, as before the move (E5). The page says so beside such an app.
- It needs Docker's Swarm to stay on. The page and the update check say so.

### D10. The old panel afterwards

ServerDock deletes nothing by itself (ADR 0055, point 6). From 7 days after the finish, an administrator can press "Remove Dokploy" and type `remove Dokploy`. Earlier only with a second tick.

- Removed: the services `dokploy`, `dokploy-postgres` and, where it exists, `dokploy-redis`; the container `dokploy-traefik`; the two systemd units (third mode of the root job: `oldpanel.release(removed)`); the old apps **that were switched**. All by the **recorded ids with their creation time**, not by name: after 7 days a name may belong to something new. What does not match is left and named.
- Kept: all volumes, `/etc/dokploy`, images and everything that was not moved. The page lists the volumes with their size and links to the Docker page, whose own preview and typed count delete them.
- **Never `docker swarm leave`.** With an outside app the page says why. Without one it shows the command.
- After this there is no way back, and the dialog says so.

## Data model

Migration, next free number: `movein_groups` gets the states `checking`, `door`, `stopping`, `copying_final`, `starting_final`, `proving`, `switched`, `returned` (`returning` is there from 0056), and `switched_at`, `outage_limit_s`, `route_sha256`; `movein` gets `finish_step`, `finished_at`, `guest_port_open`, `door_port`, `old_proxy_id`, `old_proxy_created`, and the ids, creation times and copies of the old panel's own services; `movein_hosts(movein_id, host, source, state, before_status, before_redirect, protection, accepted_by, accepted_at, certificate_id)`; `outside_apps`; `domains.outside_id`. `DATA/front` has two values only, `guest` and `front`.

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

- Local ops: `old_route(group, hosts)` and its removal, `old_rules` (the reader of 0056 D5, asked again), `old_certs(hosts)`, `old_proxy_addr`, `outside_addr`. On an enrolled server the first three also with `movingout/1`, checked by the agent's own switch. **`old_route` has no target field**: here it is the door, on another server what root wrote.
- `proxyspec`: `Domain.Via` gets `oldproxy`, `Domain.Outside`; `Config.Door {listen, peer}`. The guard's request and the login gate's keys get the mark "door". `dockerapi` gets the second event stream. `clientaddr.go` stays the only place that reads a header for the visitor's address, and gets the case of the door. The tests that no `trusted_proxies` is ever set stay.
- The list of allowed peers is a value in memory that a handler reads: a new address needs no reload.

## Screens

| On the mock | Why it cannot stay | Smallest change |
|---|---|---|
| "answered 200" as the proof | an old app answers too | "Arrives at ServerDock, and the app answers" |
| Go back without a word about data | D5 | the sentence with the time |
| "If the check fails, the old app comes back by itself", without an end | D3: only until visitors are let in | "Until your visitors are let in, a failure brings the old app back by itself. After that you decide" |
| Nothing about the nightly clean-up | D4 | a line in the checks, with where to turn it off |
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
| 1 | An app behind a sign-in becomes open | D4: refused without equal protection; files, labels and records; unknown is not "none"; read again in the job. D3 step 7: rules confirmed before the door opens, and the answer without a login compared with before, by the rule of the closed door. Locks that are no middleware (`otherLock`). D6: rules on the entry point | a rule that no source shows and that does not change the answer of `/`; a lock other than a sign-in that a named person has declared open |
| 2 | An old app calls the inner door and forges a visitor's address | only the old proxy's address, looked up fresh, emptied at once when that container stops; not public; only the last entry counts and it is a claim, with the seven conditions of D1; Cloudflare's header only behind a Cloudflare entry | a container that takes over the address while the proxy runs: **not tested, assumed possible**. D1 has the table of what it gets |
| 3 | The route file sends visitors elsewhere | fixed template, validated hosts, only our file names | who can write there is root |
| 4 | The helper with a mount of a root folder | body built by the agent, one constant path, no network, one short run, links refused | |
| 5 | Certificate keys leak | only pairs asked for, sealed at once, no log; the account key is not read | |
| 6 | "Runs outside" as a way into the server | the agent finds the address; no loopback, no host network; port fixed by an administrator | the outside app itself has rights ServerDock does not give |
| 7 | Its address is reused | the container is checked at each event and failure; gone means the page | milliseconds |
| 8 | New root jobs | no values, constant names, review, pin test | |
| 9 | A finish locks everybody out | 8443 stays, SSH untouched, undo by ServerDock, then by root's timer, then by hand | both fail and nobody has SSH |
| 10 | A switched app's data in two places | old side stopped and looked at; old volume never written | the old panel deploys it again until the next look |
| 11 | A taken-over panel sends the old server's visitors elsewhere | the target is root's, hosts only those already routed, TLS checked | hosts of that server can be sent to the address root gave |
| 12 | Trust in the old server outlives the move | it is a claim only, and ends with `moving-out` | |
| 13 | An old app reads the old proxy's settings with the password hashes | no secret of ours is in them; the person is told and offered a new password | the old hashes stay readable until the old proxy is stopped, as before the move |
| 14 | An old app stands in the door's place and gets passwords and cookies | the door has TLS, and the old proxy checks it against ServerDock's own authority | an outage while it does so |
| 15 | A ban made with a forged address outlives the move | what the door learns has its own mark and is deleted | |

`docs/security.md` gets the door, the helper, the outside upstream and the two jobs.

## Failure modes

| What happens | What the person sees |
|---|---|
| Our route does not win | "Visitors still reach the old app. Nothing was stopped" |
| ufw blocks the door | the rule to copy, "Check again" |
| The last copy takes too long | way back at the limit, "The old app runs again since 14:31" |
| The new app does not become healthy, or answers openly where a sign-in was | way back, with the deploy's log or the sentence |
| The new app fails after visitors were let in | alert, and "Go back" with its sentence about data. Nothing happens by itself |
| The old image was removed in the meantime | "Go back is no longer possible for web: its image is gone". The new app keeps running |
| The old app does not start again | the page stays up; red state; alert; commands |
| Old proxy restarts and has a new address | some 502 answers for a moment, then normal |
| The old proxy is put on another network, or its network is made anew, also while ServerDock is off | the door follows; if visitors do not get through, an alert with the new ufw rule and Go back |
| Something else holds the door's port after a restart | an alert with the holder's name, and Go back. No other port is taken |
| Root gave the ports back before ServerDock could finish | "The old proxy has the ports again. All switched apps go on through it", and the finish can be tried again |
| Old Traefik is removed or changed by hand | the daily check and each page view: "Visitors do not reach shop/web" |
| Finish: a certificate has under 3 days left | a warning before; automatic right after |
| Finish: port 80 is taken by something new | back, with its name |
| Server restarts during the finish | before `committed` back, after it forward; the page says what happened |
| "Give the ports back": Dokploy's list shows its newest deployment as "error" | nothing is wrong with the apps; the page says it can happen. Seen once in the lab, the reason was not looked for |
| ServerDock does not start after that restart | root's unit gives the ports back, about 4 minutes after the boot |
| Root's helper does not answer after `committed` | "One last step is still being tried"; the sites are served |
| DNS still shows the old server | "2 of 3 names point here"; late visitors come through |

## Footprint budget

- Idle RAM: **0** for installs without a move. With a switched group: one more listener and a second stream of Docker's events, under 0.5 MB (measured in W1a), until the finish. With outside apps: the same second stream, for as long as they exist. Reason: without it a stranger's container could get the address.
- Idle CPU: 0. No polling. Two checks in the daily job, only while a move is open.
- The helper: a short process of about 15 MB, for under a second.
- Root's unit of D8: only between hold and release.
- Program: ≤ 100 KB gzip, no new module. Agent for other servers: ≤ 15 KB. Panel JavaScript: ≤ 16 KB on the pages of the move.

After the finish and "Remove Dokploy" the server has several hundred MB more free memory than before the move.

## Steps

| Step | Content | Proof |
|---|---|---|
| W1a (M) | The inner door: TLS and its authority, `settleDoor`, caller check with the second event stream. The route file is put there by hand until W2 | **first, with Dokploy's real Traefik: `https`, `serverName`, the certificate's text in the file, a WebSocket, a large upload; if it cannot, stop and report (fallback in D1)**; a server with another certificate at the door's address gets nothing; the key in no log and no file of the old panel; `door-ca` deleted: files written again; an old app on the bridge is refused; **the proxy stops and another container gets its address: refused; connect and disconnect on a running proxy**; the stream breaks: closed; the network changed while ServerDock was off; the port taken after a restart: alert, no other port; the Host rule. **On purpose, with a test program in an old app: take the proxy's address and the gateway's while the proxy runs.** The result goes into research 11 |
| W1b (M) | The visitor at the door: last entry as the peer, the kind `ViaOldProxy`, the mark "door" and its deletion | **the seven tests named in D1**, with forged headers in one line and in several, the old proxy's settings at default and at `insecure`; 60 wrong passwords from one address behind Cloudflare: others still sign in, and a right password is remembered; the app gets the visitor's address; **an address banned at the door is not banned through Cloudflare or directly on the same domain, during the move and after the finish**; Go back deletes the group's only |
| W2 (M) | Route helper: write, remove, pinned body; `old_rules` asked again | real Traefik: D8 as a test; a link in the path; names outside the pattern; `insecureSkipVerify` never |
| W3a (M) | Checks of D4, the answers before, states 1 to 5, way back, start after a crash | each refusal; the clean-up switched on again between the page and the stop: refused; a rule in one source only; a 401 that no source explains: not known; **one test for each other lock: `ClientIP`, `Header`, client certificate, own entry point, domain switched off**; the right statement for each answer; Coolify refused; the route active only after 4 s: accepted; kill at every state: the old app answers in the end; a slow stop: no copy before the volume is free |
| W3b (M) | States 6 to 8, Go back, the look at the old side | **401 before and 200 after goes back, with the statement typed too; 404, a failed handshake or no answer before and 200 after goes back without the statement; an app that writes in the first second after opening is never undone by itself**; kill right before and right after `switched_at`; old image removed: Go back refused, the new app runs |
| W4 (M), last | New server: target from root, certificates, late visitors, DNS. After 0056's S10 and S12 | two machines; an old DNS answer reaches the new app; a certificate that does not fit is refused; a host the old proxy does not route is refused; the trust ends with `moving-out` |
| W5 (S) | Certificate reader, automatic later | keys in no log, `Account` never given out; a renewal with a test authority |
| W6 (M) | `outside_apps`, address finding, events, protection | restart and reboot of the container, the time without an answer measured; an address taken by another container is not used; the gateway's address refused |
| W7 (M) | Root jobs `oldpanel.*`, the unit with its timer | pin test; hold twice; **`release(done)` after the timer has run gets the second answer**; ServerDock killed after the hold; **reboot after the hold with a broken ServerDock program: the old sites answer**; ServerDock holds port 80: nothing happens |
| W8 (M) | Finish and giving the ports back | kill between each two of the 10 steps; **kill after `committed` and between steps 8 and 9, with root's timer due: every site answers, through one proxy or the other**; restart after the finish: 8443 still answers; 8443 taken: ServerDock starts all the same; Coolify refused; one bad host puts all back; root's helper busy after `committed`; an old state restored after the finish; update refused meanwhile; the gap measured |
| W9 (S) | Remove the old panel | with an outside app it still answers after it; volumes are there; a new service with an old name stays |
| W10 (M) | Pages, banner | words of this plan, axe |
| W11 (S) | Guides, ADR 0055 addition (port 8443, copied certificates), `architecture.md`, `security.md`, `features.md` | the site builds |

"W1" elsewhere means W1a and W1b. W1a to W3b are released together. W5 to W8 are released together: a finish without outside apps would switch off domains. W4 comes after them.

### What can be built side by side

| Wave | Steps | Waits for |
|---|---|---|
| 1, now | W7; the part of W5 that changes a certificate to automatic later | nothing. W7 is root jobs only, with its own security review of the code |
| 2 | W1a, then W1b | 0056 S1 merged: both touch the proxy's listeners |
| 2, beside it | W2, then the rest of W5 | 0056 S3: both extend its helper, one after the other |
| 3 | W6 | 0056 S3 (addresses) and W1a (event stream, the upstream rule) |
| 3 | W3a, then W3b | W1, W2, 0056 S7 and S8 |
| 4 | W8, then W9 | W3b, W5, W6, W7 |
| with 3 and 4 | W10, page by page | |
| last | W4, W11 | W4 also needs 0056 S10 and S12 |

Migration numbers are given at the merge: plan 0057 is being built with one too.

### What B0 showed

| Part of this plan | Seen | Effect |
|---|---|---|
| Our route wins and survives (D2, D3) | active after 1.3 to 2.3 s, also on Coolify; the file survived all ten things tried on Dokploy, up to 7.8 s without an answer while its proxy restarted | wait up to 5 s |
| The door's address (D1) | works; ufw needs the rule; another bridge if the proxy is on `bridge` | the bridge is read each time |
| The visitor's address (D1) | last entry real; the rest can be made up, and Cloudflare's header by a direct caller | last entry as the peer; the header only behind a Cloudflare entry |
| Proof or claim (D1) | address handed on after a stop | a claim, for good |
| The helper's rights (D2, D7) | uid 0, no capability | pinned |
| Go back after a night (D4, D5) | image and Compose container gone | clean-up off first, given back |
| Coolify's Stop | removes containers, can lead to a deleted volume | only Docker |
| The old side stays at 0 (D3) | yes; "Deploy" starts it again | as planned |
| Certificates (D7) | copy and later renewal work | as planned |
| Order and gap of the finish (D8) | works in both directions | Coolify has its own order |
| Runs outside (D9) | works; new address at each restart | never stored |
| Old proxy to a new server over TLS (W4) | works with `serverName` | always written |

### Not tested

Assumptions, all of them. None stops the building. The first eight are tried on real rented machines **before the release**, and the result goes into research 11.

| Not tested | What this plan assumes | If wrong |
|---|---|---|
| The door's TLS with the certificate's text inside the route file | works as W4 in the lab | the fallback in D1 |
| Taking the proxy's or the gateway's address on purpose | it works for the attacker; see D1 | more than the table in D1: back to `security` |
| Swarm services with VIPs (every normal Dokploy; the lab had `dnsrr`) | an outside app has its own address on `docker_gwbridge` all the same | "Runs outside" is not offered for Swarm apps: "will stop", with a tick |
| A real reboot of a whole machine | as a restart of the lab's container | D8's way back and the door's retry change |
| A reboot with a broken ServerDock | root's unit gives the ports back | no finish is released without it (W7) |
| IPv6 visitors: what the old proxy writes as last entry, and AAAA records that point to the old server | IPv6 visitors may show a bridge address: "not known" | no ban or limit for them; the finish checks IPv4 and IPv6 apart and names what it could not try |
| cgroup v2 | nothing in this plan depends on it; see 0056 | see 0056 |
| A provider's firewall | 80 and 443 were open for the old proxy already | words |
| arm64 | the same | not released for arm64 |
| Coolify's own update; an app at 0 on Coolify; the whole way back of its finish | nothing: switching with Coolify is not in the first release | B7 |

No further look at the plan is needed. It comes back to `security` only if the two tries of W1a show more than the table in D1, or if the fallback without TLS is needed. The reviews of the code stay.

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

`security` (W1, W2, W3a, W3b, W4, W5, W6, W7); `systems` (W1a, W3a, W3b, W4, W6, W7, W8: states and crashes); `reviewer` (plan and each group); `accessibility` (W10); `footprint` (W1, W6, sizes).

## Only a person can test

- Real domains with visitors, a real certificate's renewal after the finish, HTTP/3 browsers with the old address in memory.
- Real DNS with its delays, a real Cloudflare zone.
- A Dokploy that has served for months, with settings nobody remembers.
- That the site opens from outside after the finish.

## Review changes

| Review change | Where solved |
|---|---|
| systems 1: the automatic return loses what visitors wrote | D3 steps 7 and 8, "The line is `switched_at`"; W3b |
| systems 2: Go back depends on what the night removes | D4, D5; W3a, W3b |
| systems 3: sites behind Cloudflare | D1, "Who the visitor is". Revision 3 had taken this back; revision 4 has it again, with seven conditions of `security`; W1b |
| systems 4: the finish has no point of no return | D8 steps 7 to 10; W8 |
| systems 5: root's timer does not survive a reboot | D8, "Root's way back"; W7 |
| systems 6: nobody reads the old routes | D4, D6, `old_rules` (0056 D5); W2 |
| systems should 1 to 5 | D3 steps 5 and 4; D6 (updates refused); D9 (cost); order of W4 |
| security R1: an app can still become open | D3 steps 1 and 7; D4; D6, entry point; D8 step 6; W3a, W3b |
| security R2: the proxy's old address stays trusted | D1; D19; W1 |
| security R3: the panel chooses the target | New server, point 2; agent changes; W4 |
| security R4: trust in the old server's address | New server, point 2; threat 12; W4 |
| security should 1 to 5 | D8 (root jobs); D10; D2 and D7; D9; New server, finish |
| security on revision 3, R1: locks that are no middleware | D3, the rule of the closed door; D4; D6; D8 step 6; W3a, W3b; 0056 D5 to D7 |
| security on revision 3, R2, and its decision on Cloudflare | D1, seven conditions and the mark "door"; D5; D8 step 10; W1b |
| security on revision 3, R3: somebody in the door's place | D1, TLS with an authority of its own; D2; W1a |
| security on revision 3, optional 3 | D4, the two statements |
| systems on revision 3, 1: Cloudflare | D1; W1b |
| systems on revision 3, 2 and 3: events, changes while off | D1, second stream and `settleDoor`; W1a |
| systems on revision 3, 4: root before `front` | D8 steps 7 to 9; W7, W8 |
| systems on revision 3, 5: 8443 after a restart | D8, "guest port open"; W8 |
| systems on revision 3, Coolify and optional 3 | Out of scope; D8; W3a, W8 |

**Where two changes met,** the simpler safe form was taken:

- Systems wants today's full judgement at the door, security wants a claim if the address can be taken over. Both are done: today's judgement, starting from the last entry, and its result is always a claim. The cost: "Only these addresses" and "Cloudflare only" are not satisfied through the door.
- Security wants a door that nobody can replace, systems one function for every change. The authority is part of `settleDoor`, so a lost one is repaired like a changed bridge.
- The records are no longer needed for the finish (systems), but a rule that is not known still refuses (security). So files and labels decide, and a file that cannot be read refuses.
- `finishing` as a third value of `front` is gone. The move's row has the step, and the file has two values.

## Questions for the maintainer

None that hold up the build. Two defaults to know: port 8443 stays open after the finish until a person closes it, and "Remove Dokploy" never deletes volumes.
