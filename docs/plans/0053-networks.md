# Plan 0053 — Networks: visible, one's own, and shared (Phase 3A: A11)

**Status:** revision 3; approved with changes by `systems` and `security`, all required changes in. S1 measured; see "S1 results". **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md), A11. **Decision:** [ADR 0056](../decisions/0056-networks-of-ones-own.md) (amended by S10). **Proof:** [research 10](../research/10-phase-3a-proof.md) and D4. **Page:** [plan 0051](0051-project-page-and-shared-variables.md). **Screens:** `preview/project/networks`, `preview/project/docker-networks`, and the network items of the canvas, card menu and service page.

## Goal

A project shows which of its services can reach each other. An administrator can keep them apart, cut one off from the internet, share a network with another project of the same server, and test a connection.

## Out of scope

- Networks across servers (Phase 5). Host, macvlan, overlay and custom drivers, Swarm, chosen subnets, IPs or aliases, driver options, MTU and IPv6 on these networks.
- Joining ServerDock services to a network that ServerDock did not make. Removing foreign networks from this page (the Docker page's prune with preview stays).
- Rules inside a network (ports, one direction). Cutting a service off from the server itself. Limits on builds.
- **Compose files and adoption with separating networks: later** (in the roadmap, after 3B). Today's refusal stays, so ADR 0056 point 5 holds only in its second half (nothing is merged silently) until a later release keeps such networks. No approved control of A11 needs it.
- MCP tools and API-token writes.

## What exists

| Network | Who is on it | How names work |
|---|---|---|
| App network `serverdock-<id8>`, /24 (`--app-subnet` up to /20), has a way out, `enable_icc=false` | every app, database, pooler, extra process, task; static address per deploy, none for tasks | none; the proxy, health checks and public ports dial the address |
| Project network `serverdock-<id8>-p<project>`, /25, `internal` | every container deployed since M3b, its own project only | the service name; extra processes and tasks have no name |
| Own bridges of the builder and the tunnel | those two containers | — |
| None | volume, site, restore-test and convert helpers | — |

- A pooler is an ordinary service. Environments and previews are project rows, each with its own project network: **a preview cannot name or reach production's database today.**
- The create policy allows exactly the app network and the container's own project network. Docker stores endpoints, so restarts and reboots keep them.
- Compose files and adopted containers that separate services are refused. On a connected server the agent picks each /25. A project lives on one server.

**An upgrade changes nothing for running apps.** The new tables are empty, and no container is connected or disconnected until an administrator saves a change.

## Design

### D1. Model

- Migration (next free number): `networks(id INTEGER PRIMARY KEY AUTOINCREMENT (never reused, it names the Docker network), server_name, project_id NULL = shared, name, subnet, created_at)`, `network_members(network_id, service_id)` (both cascade), `services.no_internet`, `services.network_rev`, `services.network_applied_rev`, and the triggers of D4.
- **Project network:** stays. A service that is in **no own network** is on it (ADR 0056 point 2).
- **Own network:** belongs to one project row, `internal`, /25. A service in one or more leaves the project network.
- **Shared network:** belongs to a server, `internal`, /25, members from any project of that server. Joining one **adds** to what the service has, or sharing a database would cut it off from its own project.
- **No internet is a property of a service**, not of a network: the way out is per container. A per-network flag would say something false about a member.
- A pooler is always in its database's networks and has no choice of its own: apart, it cannot work.
- Limits: 10 own networks a project, 20 shared a server, 5 a service.
- **Ranges** come from the project pool (512 /25 in the default /16). Own and shared networks may not take the last 64 free ones, so they cannot stop a new project from deploying. Today `projects.subnet` alone is kept unique, so allocating and the overlap check for both kinds read `projects.subnet` and `networks.subnet` under one lock per server. The agent's picker sees only Docker and the host today: under `networks/1` the hub sends the recorded ranges to avoid.
- Docker names `serverdock-<id8>-n<id>`, labelled with the install and the project or `shared`. Older programs do not match the name and leave them alone. No bridge name is set, so Docker calls each `br-<12 of the network id>`: rule 5 of plan 0050 lets them in.

### D2. Names

| Network | Name that resolves |
|---|---|
| Project and own | `db` (main process only, as today) |
| Shared | `db.<project>.internal` only, never `db` |

Decided by the maintainer (2026-12-29): the `.internal` suffix is added to ADR 0056's `service.project`, because several project names are real top-level domains (`shop`, `app`, `dev`). Once a service has left the network, the short form could be answered by a stranger's server, which would then receive the app's password. Two projects with a `db` get `db.shop.internal` and `db.blog.internal`; bare `db` still means one's own. Saved and copied values keep the bare name: whoever uses another project's service types the long one. A project whose name changes (move swap) gets its aliases connected again.

### D3. Joining and leaving

One idempotent agent op, `network_apply(container, networks[name, alias], internet on/off)`, and a read op for what a container is on, behind the capability `networks/1`.

- The agent checks: the container is this install's (app or task); each network carries this install's labels, is `internal`, and is its project network, an own network of its project, a shared one, or the no-internet app bridge; never an alias on either app bridge. Endpoints on foreign networks are left and reported.
- **Order:** connect first. **No disconnect unless every connect of the whole change succeeded**; otherwise every affected service stays pending. The one exception: internet off (D4) may still go on for a container whose own two steps succeed. Across services all connects run before all disconnects, so pairs that stay connected never lose each other.
- **A shared join needs containers without `NET_RAW`.** One made before plan 0043, or by an agent without `noraw/1`, could pose as another project's service: "deploy again" (after updating the agent, where that is the cause). The agent checks `CapDrop` and the alias's shape on **every** apply.
- A shared join is also refused when service and project form a cloud metadata name (`metadataNames` in `policy/refs.go`: service `metadata` in project `google`).
- **Refusals are checked before saving** (`NET_RAW`, metadata name, limits, D4's rules), so a change that cannot be applied is not stored.
- **An alias change** (a project name swaps in a move) cannot be made on a live endpoint: the one exception to the order below is disconnect, then connect with the new name. If the connect fails, the container stays off that network (narrower, never wider), pending, and is retried.
- **Membership is current configuration**, not part of a deploy snapshot. Rollback, restart and Start use today's networks.
- **Live change:** save in one transaction and raise `network_rev` of each affected service; apply to every container of it in any state. `network_applied_rev` is set to the revision that was read only when all of them succeeded, so a change saved during an apply stays pending. No restart. **Connections over a network a service leaves are closed**; the app reconnects.
- **Locking:** reading the desired set and applying one container happen under one network lock per server. Networks are ensured before the lock is taken, and every call to Docker or the agent under it has a time limit (30 s; a timeout leaves the service pending).
- **Deploy:** create is unchanged; the runner applies before the first start. Blue-green: both versions hold the same names during the health gate, as today, also in shared networks. Stop-first: the old container is applied again before it is started back.
- **Tasks** (before and after commands, cron, one-off): `task_start` creates and starts in one agent op. A service with a membership or no internet uses `task_create`, `network_apply`, `task_begin` instead; the run fails when the agent lacks `files/1` or `networks/1`.
- **Every start in the hub applies first**, through one function: deploy, stop-first, reconciler finish, Start, and **Restart** (`ContainerRestart` in `restart.go` starts too). A test lists the callers of `ContainerStart`, `ContainerRestart` and `TaskStart`. Starts inside the agent (after a restore, a volume hold, an adoption's return) and Docker's own restarts keep the stored endpoints; live changes reach stopped containers too, so only a pending service can start with old ones.
- **Failure:** fail closed. A deploy that cannot apply does not start the container. A live change that cannot be applied stays pending; the page says "Not applied yet: web can still reach db". Applied at the next resync, deploy or Retry. No timer.
- **Repair:** the resync (start and reconnect) applies services that have a membership, `no_internet` or a pending revision, **and every container Docker shows on an `-n` or `-off` network**, and makes a missing network again. A delete raises its members' `network_rev` in the same transaction. The first ensure of a new row refuses a Docker network that already has containers (a restored state can hand out an id again). It also removes every `-n` network of this install, own **or shared**, that has no row and no container, and retries removals that failed. If Docker will not repair a stopped container whose network was removed by hand, the page says "deploy again".

### D4. No internet

The app network is **swapped** for a second app bridge per server, `serverdock-<id8>-off`: `internal`, `enable_icc=false`, the same size as the app network. A container with app address `10.a.x.37` gets `10.b.y.37` there (same host number). Internet off: connect the bridge, then disconnect the app network; on again: the reverse. New containers are created as today and swapped **before the first start**. Tasks have no static address and take a dynamic one.

The agent translates the address back to the app range in container list and inspect, health, the create repeat ("already exists"), `StaticAddr` checks and `ownRunningAddrs` (one helper, from the host number; database readiness dials the real address). So the hub, `deploys.ip`, the allocator and the health arguments stay as they are, and the bridge's range may change if it has to be made again.

| Way | Why not, or why |
|---|---|
| **Swap the app network (chosen)** | off from the first instruction, stored by Docker, host still reaches the container; costs one bridge and a translation in the agent |
| Only leave the app network | the container loses its address: hub adapter, health by container, many readers |
| `DOCKER-USER` or an nft rule of ours | needs root (none on connected servers), two backends, must be in place before every start and survive reloads; fails open |
| Drop the default route | needs `NET_ADMIN` in the container's namespace; gone at every restart |
| Only at the next deploy | the approved screen and ADR 0056 point 8 say it applies at once |

**Measured 2026-12-29** (throwaway systems; Docker 28.5.2, iptables backend, Ubuntu 24.04, Debian 13, and reachability only on Debian 12): the host reaches a container that is only on the internal, `icc=false` bridge plus an internal project network, also after a Docker restart, with the same static address, and the app network does not come back. Internet and outside names: yes before the swap, no after (the host's resolver was not a loopback one). Two containers on that bridge cannot reach each other; on the project network they can. Swapped before the first start: reachable, no internet. Stopped, swapped back, started: reachable, internet. Swapped back live: internet.

- **Refused** while the service has a domain or redirect, a public port or database access from outside, and each of those is refused while it has no internet. This is **one check at the write**: database triggers on domains, port forwards and `services.no_internet`, so the dashboard, Compose, repository config, previews, templates and moves all meet it; actions turn it into a message naming what to remove.
- Refused on Docker before 25.0.5, where an internal network can still send name lookups out (CVE-2024-29018; also fixed in 23.0.11 and 26.0.0). The hub checks, and so does the agent.
- **"No internet" is shown only** when the applied revision is current and inspect shows internal networks only; else "Not applied yet".
- **A foreign endpoint with a way out** (connected by hand) makes the claim false: the page says "has internet through X", never "No internet".
- **What it claims:** no route to the internet or the local network. **What it does not:** the server itself is still reachable on a bridge address (proxy, panel, public ports), and builds still have internet.

### D5. Isolation claimed, and its proof

Claim: **two containers reach each other directly only if they share a project, own or shared network.** Not claimed against: public ports, database access and domains through the server's own address; shared volumes and server folders; the Docker socket; root; Docker with its packet filter off (detected with the IPv6 check's reader; the page then says "networks do not separate anything here").

Proof (real Docker): for every pair of a scenario, from inside the source, by name and by **every address of the target**, TCP connect; the expected table equals the page's matrix. Docker 25, 28, 29 with iptables and 29 with nftables on Ubuntu 24.04; a shorter run (matrix, host's dial, swap) on Debian 12 and 13, Ubuntu 22.04 and 26.04.

- Plan 0050: no change. Rule 5 covers the bridges, and an internal bridge never carries a default route.
- These bridges are IPv4 only; an offline service also loses the app network's IPv6. MTU does not matter: the traffic never leaves the server.
- **IPv6 link-local:** `enable_icc=false` does not stop it. Measured 2026-12-29 (Docker 28.5.2, iptables, Ubuntu 24.04 and Debian 12, app bridge and an internal one): Docker turns IPv6 off inside containers of an IPv4-only network, so there is no such address and no way across; with IPv6 turned on there by hand, a container reached the other on `[fe80::…%eth0]` while IPv4 stayed closed. So the promise rests on IPv6 being off in the container, not on the rule. The agent checks that after each start and apply (an endpoint with an IPv6 address: IPv6 is turned off for it at create, or the page says "not separated"). S1 and the matrix test every bridge, **also today's app bridge**, on Docker 25 and 29 and on 26.0.0 and 26.0.1 (CVE-2024-32473: IPv6 left on).
- Containers that ServerDock did not make but that are on an own or shared network are shown as members.
- Host, custom and Swarm networks are never made or joined. The Docker page lists them.

### D6. Connection test

A short-lived helper that **shares the source container's network** (`NetworkMode: container:<id>`), from the empty helper image with ServerDock's own binary mounted read only, running `net-probe <name> <port>`. Nothing runs inside the user's container and its image needs no tool.

- The request holds two service ids and, for another project, a shared network. The server builds the name and port; no free text.
- No capabilities, `no-new-privileges`, read-only, 64 MB, 10 s; one at a time per server, 10 a minute per person. It carries a label of its own (`serverdock.probe`), is removed afterwards, and leftovers are swept by that label at start.
- Results: reached (time, and which network the answering address is on), name not found, refused (reached, nothing listens), timeout, not tested (not running, no port, ServerDock runs in a container).
- **The agent checks for itself:** the source is a running app or task container of this install; the target is only a service name or `service.project.internal`, the port 1 to 65535; the create policy is exact (no other mount, no environment, no capability, not root); output is read with a cap and strictly decoded; an answering address outside this install's ranges is "name not found".
- **It proves** that a name resolves and a TCP connection opens now from the source's place. Not UDP, not the password, not that others are kept out.

### D7. Lifecycle

| Case | What happens |
|---|---|
| New environment (copy), Copy project | own networks, members and `no_internet` are copied; **shared memberships are not** (staging must not reach another project's data by itself). The form says which |
| Preview, fork or not | same copy; **never in a shared network**, refused by the server. A preview that needs a domain for a service without internet keeps it offline and says why |
| Move to another server | own networks move along; shared memberships cannot follow: the plan lists who loses whom and asks for a tick (in `movePlanHash`). `networks/1` and, for no internet, the Docker version are **checked when the move is planned and queued**, not after the source stopped. The source keeps its memberships, so Go back restores them |
| Move into an existing project | a network of the same name is joined and the plan says so; else it is made |
| Agent without `networks/1` | controls are off with "Update the agent on <server>"; a deploy that needs them **fails** rather than reaching more |
| Delete a service or project | memberships cascade; own networks are removed with the project |
| Delete a network | project page: takes its services out, then removes it, after a confirm. Docker page: only when empty |
| Remove a server, uninstall | empty shared rows are deleted; uninstall removes our `-n` and `-off` networks by label |
| State backup and restore | rows are in the database; networks are made again at deploy or resync; an unused range that now overlaps is chosen again; the resync applies the restored settings, so a separation or "internet off" made after the backup is undone (said on the restore page) |
| Downgrade to v0.2.0 | the database is restored from `pre-migrate-*.db`, so **everything done since the upgrade is lost**. v0.2.0 does not undo networks, and **a v0.2.0 redeploy silently reopens a separated app**. Offline ones look broken to it. First "Open project" and allow internet everywhere (guide and release notes) |

### D8. Actions, roles, audit

| Action | Who | Notes |
|---|---|---|
| `projects.networks` (networks, members, matrix inputs, pending, warnings) | member, admin; read token | names only |
| `networks.save` (add, remove, no internet), `networks.delete`, `networks.preset`, `services.networks_set` | **admin, session only** | deltas, so two people do not overwrite each other; returns what is pending |
| `networks.shared_create`, `shared_delete`; membership of a shared network | admin, session only | the dialog names the other projects that gain access |
| `networks.test` | member and admin, session | the fixed probe; rate limited |
| `docker.networks` (Docker page rows) | as the Docker page today | |

**Confirmation:** a shared join or delete, removing a network or a membership, internet on, and any other save that lets something new be reached need a `confirm` value that names what becomes reachable. The server computes the same list and refuses a different one; the page's dialog sends it. No 2FA code.

Session only, because a change here widens or closes what code can reach; ADR 0037 gives members no settings. No AI tool. Every change and repair writes an audit entry. `member.go`, its golden file, `heldRules`, `previewRules`, `pinned.go` and `swapGuard` are extended with tests.

### D9. Screens

Project Networks tab (`/projects/{p}/networks`), "Networks" in the card menu, "Show networks" on the canvas (frames for own networks, kept in the browser), "Who can reach this app" on the service page, and Docker > Networks. The matrix is computed in the browser from one function that a test compares with the Go rule. A link "uses db" whose ends share no network is marked "cannot reach" on the card, the matrix and the save dialog, which lists the pairs that lose each other before saving.

## What the approved screens must change

| On the screen | Why it cannot stay | Smallest change |
|---|---|---|
| "Turning internet off or on restarts the services", "Save and restart" | it applies live | "applies at once"; "Connections between services that part are closed" |
| "cannot call out through this network"; "A service also in another network can still use that one" | the way out is per service | "No internet: these services cannot call out." A service that leaves stays off until allowed on its Networking section, which gains an Internet line with that switch. Mixed members: half-ticked box |
| No internet for any service | a domain or public port needs the app network | the box names who blocks it |
| Preset "Protect the database" makes one network | `web` would stay in the project network and lose `api` | two: `database` (data and its users) and `app` (all services that are not data). The dialog lists lost pairs; off, with the reason, when no user of the data is seen |
| Remove, leaving, joining a shared network, internet on: no question | each opens access at once | a confirm naming what becomes reachable (D8) |
| `db.shop` | may resolve on the internet | `db.shop.internal` |
| Shared card: "wordpress can reach db. No other service of shop is visible" | it works both ways, on every port | "db here and wordpress, reports in blog can reach each other" |
| Shared card has no way to join | — | "Change services" on the card; shared networks in the service's Networks dialog; one card per shared network |
| Docker page names `serverdock-web`, `serverdock-shop` | Docker names cannot be changed without downtime | "Website access", "Website access, without internet", "Project shop", with the real name under it |
| "Made by Dokploy" | a name proves nothing | "Dokploy (by its name)" for the two known names, else "Not ServerDock"; "ServerDock's proxy" among the app network's members |
| Test result "to:80" without a port; fixed "Answered in 1 ms" | nothing to dial | "listens on no port"; measured results |
| "Who can reach whom" | the settings, not a measurement | say so; show pending changes and database access from outside |
| "Internet: No" from domains only | a public port is also a way in | count ports and database access |

## Footprint budget

- Idle RAM and CPU: **0**. No timer, goroutine or cache. The probe is one short process.
- Docker: one bridge per network made, plus one per server once a service goes offline.
- Program ≤ 90 KB gzip, agent included; panel JavaScript ≤ 14 KB, lazy. Each step reports sizes; release and agent are near their ceilings, so past the budget, stop and report.

## Security notes and threats

New inputs: network names (`^[a-z][a-z0-9-]{0,29}$`), service and network ids. New surface: connecting live containers, a helper in a container's network.

| # | Threat | Answer | What stays |
|---|---|---|---|
| 1 | Broken-into web app reaches the database | own networks; D5 proof | public paths through the server |
| 2 | A preview or copy reaches production data | never or not by default shared (D7), server-side | what variables point at through public addresses |
| 3 | A member of a shared network takes another's name or address | only the server sets aliases, only `service.project.internal`; no join with `NET_RAW` | every member reaches every other on all ports |
| 4 | A connected agent or hub is asked to join a foreign or app network with a name | agent checks labels, `internal`, no alias on app bridges | a taken-over hub is already root |
| 5 | A separation saved but not applied | revisions, honest text, fail closed at deploy | running apps keep the old reach until applied |
| 6 | "No internet" that leaks | swapped before first start, tasks too, Docker floor, foreign endpoints shown | builds; the server's own ports |
| 7 | The probe as a scanner | ids only, fixed program, limits | a member learns whether a port answers |
| 8 | A network removed or changed by hand | resync repair | until the next resync |

### Accepted risks, in the words of the guide and `docs/security.md`

- Separation is between containers only: public domains, public ports and an open database stay reachable through the server's address.
- "No internet" is no barrier against data leaving through something else on the server or a peer that has internet. Builds have internet.
- Apps with internet can still reach the cloud provider's metadata address.
- Members of a shared network reach each other on all ports.
- A copied `db.shop.internal` may be asked at the server's DNS when the target is gone.
- A change that is still pending leaves the old reach.
- Apps made before `NET_RAW` was dropped need a deploy before they can be shared.
- Going back to an older version opens separated apps.

## S1 results (measured 2026-12-29, before any code)

Docker 25.0.5, 26.0.0, 26.0.1, 28.5.2 and 29.10.2 (iptables) and 29.10.2 (nftables), each in a throwaway `docker:*-dind` system, with a resolver on the host's loopback. All six gave the same answers. Nothing contradicts the design.

| Question | Result |
|---|---|
| Internal-only container, loopback resolver on the host, an outside name | not found (25.0.5 and later) |
| Outgoing connection that is open during "internet off" | stops carrying data; a connection inside a kept network keeps working |
| Internet off before the first start; live swap; swap back; restart | as in D4; the host reaches the off address, two containers on the off bridge do not reach each other |
| `db.shop.internal` as alias, musl and glibc | resolves on both |
| `db` after leaving the network that had it | the question goes to the host's resolver (the reason for D2) |
| A helper with `NetworkMode: container:<id>` | resolves and connects as the source; refused while the source is stopped |
| Connect to a network the container is on, disconnect from one it is not on | an error on both: the agent inspects first, so the op is idempotent |
| Connect or disconnect on a stopped or never-started container | works; inspect shows no address, only the configured one |
| Stopped container whose network was removed | start fails; after the network is made again **with the same name it starts**, so the repair needs no deploy |
| A host route over a network's range | Docker makes the network anyway; a more specific route cuts the host off from its members, not the members from each other. ServerDock's own overlap check is the only guard, also for the off bridge |
| IPv6 link-local | **not measurable here: this kernel has no IPv6.** The earlier measurement in D5 stands, and the agent's check stays |

## Steps

| Step | Content | Done when |
|---|---|---|
| S1 (S) | Measure the rest: Docker 25 and 29; nftables backend; a loopback resolver on the host; an outgoing connection open during the swap (first try not conclusive); a VPN route over a network's range; dotted alias on glibc and musl; the helper in a container's network; a stopped container whose network was removed; IPv6 link-local between containers on every bridge, Docker 25, 28, 29 | results in research 10; a "no" changes D3, D4 or D6 before S2 |
| S2 (M) | Migration, range lock and reserve, ensure/remove/apply/read ops, capability, agent checks | refusals tested; real Docker joins and leaves |
| S3 (M) | Apply on every start and restart, instances, processes, tasks, pooler, resync repair, orphans, uninstall | restart, blue-green, stop-first, task, missing network |
| S4 (M) | No internet: second bridge, swap, address translation, triggers, version floor | deploy, restart, rollback and resync tests pass for an offline app and database; no internet at first start |
| S5 (M) | Actions, order, revisions, shared networks, `NET_RAW` refusal, preset, roles, audit, delete paths | roles and tokens pinned; no gap for pairs that stay |
| S6 (M) | Environments, copy, previews, moves and Go back, older agents | each row of D7 |
| S7 (S) | `net-probe`, helper policy, `networks.test` | works from a distroless image; all result kinds |
| S8 (M) | Networks tab, dialogs, canvas frames, card menu, service page | screens with the changes above |
| S9 (S) | Docker > Networks with range, members and create/remove of shared | foreign ones read only |
| S10 (S) | Guide, pictures, website data, Guide links, ADR (amends 0056 point 3 to `service.project.internal`; records D1 and D4, and point 5 for Compose files and adoption later), `architecture.md`, `security.md`, API docs and types | site builds; links work |

Review together: S1 to S4 (reviewer, systems, security); S5 to S7 (reviewer, security, systems); S8 to S10 (reviewer, accessibility, footprint).

## Test plan

- **Unit:** reach rule (Go and browser from one table); names, limits, reserve and concurrent allocation of both range kinds; apply order and "no disconnect after a failed connect"; a save during an apply stays pending; lock time limits; agent refusals; address translation (/24 and /20); triggers through every writer; roles, tokens, preview refusal; missing or wrong `confirm`; metadata name and `NET_RAW` refused before saving; alias change with a failed reconnect; ids not reused and a first ensure with containers refused; probe arguments and output; "No internet" wording while pending; upgrade from a v0.2.0 database applies nothing.
- **Real Docker:** D5's matrix; live join and leave with no restart and a connection that stays open inside a kept network; blue-green with health gate in own and shared networks; stop-first restore; Restart; daemon restart; removed own, shared and second app bridge repaired; two projects with `db` in one shared network; offline from first start, then on, then off; a task and a cron run of an offline app; a `NET_RAW` container refused; pooler; move with shared membership; connected server, and an agent without the capability; a second install on one server untouched.
- **Five distributions:** only the short run of D5.
- **Browser:** add, change, remove, both presets, matrix, test, pending state, "has internet through", service dialog, canvas frames, Docker page; member sees no admin control; 320 px, 200% text, dark mode.
- **Accessibility:** axe on both pages and dialogs; keyboard and screen reader pass: matrix headers, half-ticked box, announcements of save and test results.
- **Manual, 1 GB VPS:** upgrade (nothing changes), protect a database, test, cut a worker off, reboot, check again; idle memory as before.

## Guide

`docs/guides/` "Networks": what ServerDock makes by itself; own networks and the presets (a new service starts in the project network and cannot reach one that left it); shared networks: copied values, templates and `${{project.…}}` values keep the bare `db`, so users of another project type `db.<project>.internal`; no internet and what it does not stop; the test; previews and copies; moving; going back to an older version (what is lost and what reopens). In `site/src/data/guides.ts` with pictures, a Guide link on the Networks tab and on Docker > Networks, `features.md` and release notes.

## Reviews required

`reviewer` (plan and each group), `security` (D3 to D6, D8, threats), `systems` (D3, D4, D7), `accessibility` (S8, S9), `footprint` (sizes, probe).

## Questions for the maintainer

None open. Shared names as `db.<project>.internal` were approved on 2026-12-29.

## Built (2026-12-29): what differs from the plan

- **Canvas and card menu (plan 0051), not built here.** Component: `web/src/lib/networks/ProjectNetworks.svelte` (prop `project`), now at `/projects/[project]/networks`; join it as the tab.
  The card menu's "Networks" links to that route. "Show networks" frames need one read, `projects.networks {project}`, made once when switched on:
  `networks[]{id,name,shared,members[]{project,service}}` draws the frames, `services[]{name,pending,no_internet,internet,doubt}` marks the cards, and `doubt` is shown above the canvas.
  Say "apart" only through `verdict()` in `web/src/lib/networks/reach.ts`.
  Kinds in `services[].kind`: app, database, pooler (follows `database`), static (draw in no frame).
- The service page has "Who can reach this app" with its own Internet line (`ServiceReach.svelte`); the Networks dialog has no "No internet" box.
- **Security review changes.** Docker's filter is read on every view and apply (unit, `daemon.json`, `bridge-nf-call-iptables`, 26.0.0/26.0.1). Off: new separations are refused and the page says so; not judged: "Not certain", no refusal. Projects change in groups that share a network, so one failure holds up only its group. A failed repair leaves the service pending and raises the alert `networks_not_applied`. Tasks are always joined between create and start. The test helper dials only inside the source's ranges. `projects.networks` is not an MCP tool.
- A move never joins a shared network; it names one of the same name on the new server. In an existing project it asks a tick for the own networks it joins. The new server's Docker version and filter are asked when the move is planned.
- A quarter of `--project-pool`, at most 64 free /25, stays for new projects. A network with no room is refused before it is saved.
- **Systems review.** A connected server's reconciler applies before it starts; an agent without `networks/1` starts nothing that is to be separated, and the server's alert says so. A good deploy settles the pending state. Repair runs outside the container-event handler and the sync, one at a time per server, 3 minutes at most. The sweep and the making of networks take turns. An endpoint on a network that was removed or made again is made again. A migration column `networks.made` tells a new network from one to make again.
- **Found by the new handler tests:** the agent's `network_apply` and `network_sweep` replies were refused by the strict decoder (an embedded struct), so no apply could succeed after the security changes.
- **Real-container cases** of the systems review: `internal/deploy/networks_cases_integration_test.go` and `networks_daemon_integration_test.go`. The second needs a throwaway daemon and is skipped in CI. The tagged part of `split-tests.sh` has 35 minutes, and its two jobs 70.
- **CI:** the job `integration-packages` of `ci.yml` needs `SD_TEST_BINARY` (a static `cmd/serverdock`). Its `internal/deploy` step and the step "networks on real containers" build and set it; the connection test fails in CI without it.

## Later (left open by the reviews of 2026-12-31)

- A container joined by hand to a **project** network is not seen for a service with no settings: the server lists own and shared networks and the bridge without internet only.
- An endpoint whose network was removed and made again is taken off and then connected. A kill in between loses the fixed address until the next deploy.
- The bridge without internet does not avoid a recorded range whose network is missing (`docker network prune` while a project is stopped).
- The connection test's helper should be given this install's networks only.
- A Start or Restart that applied everything does not end "Not applied yet"; a deploy, "Apply now" or a resync does.
- A repair that gets no lease is logged and waits for the next sync.
- One lock for all saves: one server that hangs delays the others.
- After everything is opened again the revision stays above 0, so an old agent still refuses the service.
- The three first real-container tests run twice in one CI job.
- More than 100 containers on a server's own networks always reads "Not certain".

## Built after the last reviews

- A deploy makes the service's networks, and the bridge without internet, before it stops or starts anything. The server says before a save what room it has. The bridge comes from `--project-pool` where that is set.
- A service the server lists on a network the settings do not put it in is in doubt, with a warning, never "No". "Other projects" says "None by the settings".
- The guards of an adoption and of a move see services of other projects in `networks.save`, and the members of a deleted shared network.

## Restore and firewall (merged 2026-12-31)

- **Restore (plan 0054).** The id of a network is AUTOINCREMENT, so a restore raises it with the others and no network made after the backup gets its name again. Ranges Docker has are avoided. While any container runs outside ServerDock after a restore, the automatic repair changes no network on that server and marks the services not applied; an outside container that is started again keeps the networks it has. "Apply now" and a deploy are a person's decision and apply the saved settings.
- **Firewall (plan 0050).** Its table has only an `input` chain. Docker's forward rules, and so the separation between bridges, are not touched. Containers reach the server's own ports with and without the firewall, as the guide says.

### The hold, after the systems review (2026-12-31)

- While held, the repair reads each container and says "not applied" only of what differs from the saved settings. The project's page says why and what to do.
- The repair runs again after "Apply now", after an outside app is removed and after a deploy, so the alert clears by itself.
- "Apply now" (and every other change) names the services of other projects that it applies too.
- Checked on real containers (`TestOutsideNetworksAreKeptUntilApplyNow`), and once by hand on Ubuntu 24.04 with systemd: a restore from the page with the firewall on, separated apps and an app added after the backup.
- Later: `outsideUp` lists the containers once per service; `Prepare` does not check Docker's version for a service without internet.


### Joined with the project page (2026-12-31)

Networks is a tab of the project page and an entry of the card menu. **Not built** of this plan's items there: "Show networks" (frames on the canvas) and the "cannot reach" mark on a "uses db" link, the card and the save dialog's link pairs.
