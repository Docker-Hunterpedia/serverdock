# Plan 0056 — Moving in, part 1: guest install, check, copy and test (Phase 3B: B0, B1, B2, B4)

**Status:** revision 4, approved. All changes asked for by `security` and `systems` are in (see [Review changes](#review-changes)). **B0 has run** ([research 11](../research/11-move-proof.md)); revision 3 folded it in: see [What B0 showed](#what-b0-showed) and [Not tested](#not-tested). Nothing built. **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md), 3B. **Decision:** [ADR 0055](../decisions/0055-moving-in-beside-the-old-panel.md). **Research:** [08](../research/08-import-dokploy-coolify.md), read over the web only; [11](../research/11-move-proof.md), tried in a lab. Where they differ, 11 counts.
**Next:** [plan 0057](0057-load-data.md) (load data, no need to wait for B0) and [plan 0058](0058-switch-and-finish.md) (switch and finish).
**Screens:** `preview/import` (start, check, choose, copy, banner) of the approved preview.

Dokploy v0.32.1 is the version this plan is written for. "D7 of B0" or "(D7)" behind a fact names the experiment of the [B0 list](#b0-the-proof-experiments) that showed it.

## Goal

A person installs ServerDock on the server that runs their Dokploy. Nothing there changes. They see what would move, what needs them and what cannot move. They start copies of their apps in ServerDock and test them, while the old apps keep serving visitors.

Roadmap: Phase 3B, items B0, B1, B2 and B4.

## Out of scope

- Moving a domain, stopping the old app for good, taking ports 80 and 443: plan 0058.
- The reader for Coolify's records (B7) and ServerDock to ServerDock (B8). The installer and the Docker report know Coolify. Its experiments run now, with B0.
- Taking over without a copy. Reusing the old volume.
- Changing anything in the old panel: its database, its settings, its Git webhooks.
- Building with Nixpacks, Railpack or Buildpacks. More than one copy of an app, Swarm placement and update rules.
- Webhooks, previews, users, S3 destinations and registry logins: listed as "Set up again", never copied.
- A Swarm with more than one node: the check names it and stops there.
- Compose **files** and adoption with separating networks: a later release (roadmap). The move keeps such networks (D14), because it reads the old containers. Pasted files, and plain Docker stacks of the kind `docker`, are still refused with the reason.

## What exists

| Part | Where | Used for |
|---|---|---|
| Port check, install only when 80 and 443 are free | `internal/checks/ports.go` `checkPorts` | D1 |
| Installer, question on the terminal, checks | `cmd/serverdock/installenv.go`, `installplace.go`, `installtmpl.go` | D1, D2 |
| Listeners | `cmd/serverdock/server.go` (`--listen`, `--https-listen`), `internal/agent/proxy/proxy.go` `BuildConfig` | D2, D3 |
| Reading a container ServerDock did not make | `internal/agentops/adopt.go` (`judgeContainer`, `mounts`, `networks`, `AdoptRaw`), `dockerapi/adopt.go` | D6, D10 |
| Dry run, durable states, way back | `internal/adopt/` (`plan.go`, `start.go`, `run.go`, `return.go`) | D9, D12 |
| Copy into a new volume with a check of every entry | `internal/agentops/adoptops.go` `adoptStream`, `volumein.go` `putTar`, `sumVolume` | D12 |
| Database backup and load | `internal/backup/`, plan 0057 | D11 |
| Recording a service as a managed database | `internal/databases/register.go` (`judge`) | D11 |
| "Only these addresses" on an app, with an end time | `internal/guard`, [guide](../guides/app-protection.md) | D13 |
| Stop and Start, own networks | plans [0052](0052-stop-and-start.md), [0053](0053-networks.md) | D12, D14 |

Adoption itself cannot do the move: it refuses every Swarm container, and every Dokploy application and database is one. It also refuses images that were built on the server.

## Design: guest install (B1)

### D1. Recognise who holds the ports

`checkPorts` also says who publishes 80 and 443. The answer is a kind, not only a sentence.

| Kind | How it is told | Offer |
|---|---|---|
| `dokploy` | the container `dokploy-traefik` publishes the port, and a Swarm service `dokploy` exists | guest install |
| `coolify` | the container `coolify-proxy`, and a container `coolify` | guest install |
| `docker` | any other container | guest install; the report lists containers, and moving them is today's adoption. A stack whose networks keep services apart is refused there; the report says so before anybody tries |
| a program on the host (nginx, Apache) | from `/proc` | refused as today |

- A name proves nothing. It only decides which words are shown and which reader is offered. It gives no right.
- On a terminal the installer asks: "Dokploy uses ports 80 and 443. Install beside it, with the panel on port 8443? Nothing of Dokploy is changed. [y/N]". Without a terminal it needs `--beside`.
- **8443 must be free**, else it is refused with the holder's name. There is no option for another port.
- Memory: a guest install needs 250 MB available now. Under that it is refused, with the numbers. The other checks stay. Dokploy and Coolify ask for 2 GB themselves. On a smaller server the installer says: "Testing copies beside the old panel will mostly be refused here. Think of a new server."
- The installer never touches Swarm, Docker's settings or the old panel's folders. A test compares `docker service ls`, `docker ps`, `docker network ls` and `/etc/dokploy` before and after.

### D2. One word in a file: `DATA/front`

The file holds `guest` or `front`. It decides the listeners at start. **No file means `front`.**

| | `guest` | `front` (every install today) |
|---|---|---|
| Panel | `:8443` | `:443` |
| Port 80 | not opened | redirect, HTTP-01 |
| Certificates | none asked for | as today |

- **Why a file and not the database:** it is a fact about this machine. In the database it would come back wrong with a restored state: a finished server would listen on 8443 only again, and every site would be down. So the file is **not** in the state archive, and a restore leaves the one that is there.
- The installer writes it for a guest. The finish of plan 0058 changes it (write, sync, rename). The step of a running finish is in the move's row, never here.
- Any other content is ignored and logged, and counts as `front`.
- Plan 0058 has to change the ports in one moment and back again. The process may bind low ports already (`CAP_NET_BIND_SERVICE`), so this needs no root and no restart. `server.env` belongs to the administrator and is never written. The unit is not changed.
- **How both addresses are set.** Today `:80` and `:443` are the defaults **of the flags** themselves (`cmd/serverdock/server.go`). With `--listen` alone ServerDock stops: `listen tcp :443: bind: address already in use` (seen in the lab). So the installer sets no flags at all. It writes the one word `guest`, before the first start. After parsing, the program looks **which flags were set** (`fs.Visit`) and takes each one that was not from the file: no plain HTTP address, and `:8443` for HTTPS. A look for an empty value would not work, because the value is never empty.
- **One function gives the listeners of now.** Today the address is copied at the start into the health check, the certificate check (`servedLeaf`), `panelAddrs`, the expected ports and `reservedPorts`. The finish changes the ports without a restart, so all of them ask this function. Part of S1.
- **The installer refuses `--beside` for a version of ServerDock that does not know `DATA/front`:** it would try 443.
- If `server.env` has only one of the two flags, the other one still comes from the file. So `:443` is never tried by a guest that did not ask for it.
- By hand, without the installer, both flags are needed: `--listen` and `--https-listen`. The guide says so.
- `--listen` or `--https-listen` in `server.env` win over `front`. Then the finish page of 0058 is refused and says which line to remove.
- 80, 443 and 8443 are always in `reservedPorts`.
- An existing install has no file: it is `front`. Nothing changes for it.

### D3. What a guest does not do

The rule is in one place, the proxy's config generator: **in `guest` it writes no automation at all**, whatever the domains table says. A test loads a config with ten domains and finds no ACME part.

| Thing | As a guest |
|---|---|
| Adding a domain | possible; its state is "Waits for ports 80 and 443". No order, no failure count, no alert |
| The panel's own domain, and that step of the setup | refused, "after the move" |
| The certificate jobs and domain checks | skip guest installs |
| Git webhooks to ServerDock | the Git host does not accept the panel's self-made certificate, so deploys are started by hand until the finish. The page says so |
| Public app ports, backups, updates, alerts | as always |
| `serverdock doctor` | "Guest: Dokploy holds 80 and 443" is good, 8443 not answering is bad |

**Opening the panel.** The installer names the SSH tunnel **first**: `ssh -L 8443:127.0.0.1:8443`, then `https://localhost:8443/setup`. The address `https://SERVER-IP:8443/setup` comes second, with the reason: "Other apps on this server share that address with the panel. Through the tunnel they do not." It says that the provider's firewall may need port 8443, and prints the fingerprint as today.

**Why this matters.** Browsers share cookies between the ports of one host. A guest install always has a neighbour there: the old proxy on 443, and every old container that publishes a port. An administrator who is signed in at the address and opens such an app at the same address sends it the panel's session. `docs/security-risks.md` accepts this risk (SEC6) only because nothing else should run there. So:

- `movein.look` and `doctor` list old containers that publish ports other than 80 and 443, and routes of the old proxy without a host name.
- The start page of the move says: "Do not open these at this server's address while you are signed in here. Use their domain name, or open the panel through the tunnel."
- SEC6 gets a part for guests.

## Design: check step (B2)

### D4. Where the old panel is

- **This server:** the local agent looks.
- **Another server:** one command there installs ServerDock's agent, with root's consent to be read: `serverdock agent moving-out on`. The panel cannot switch that on.

**What such an agent may do is bounded:**

1. It is **move-only.** It takes the `old_*` operations, the copy streams and ping. It refuses everything else: deploy, pull, `proxy_apply`, prune, terminal. One list in the program, pinned by a test. It runs no proxy, because 80 and 443 are taken.
2. The switch, its end (14 days at most) and the address for late visitors (0058) are in `/etc/serverdock/moving-out`. Only root can write it, and it is outside `DATA`. No operation changes it. Longer means: root types `on` again.
3. At the end or with `off`, running streams are cut too, not only new operations refused.
4. Before it asks, the command prints what root agrees to: "The panel at ADDRESS, FINGERPRINT can read all variables, volumes, databases and certificate keys on this server, stop its apps and send their visitors to ADDRESS, until DATE."

**An API key is not built** (see [questions](#questions-for-the-maintainer)). For another server the agent is needed anyway, because no API gives the data. With the agent there, one reader does both cases. A second reader would hold a key with full rights on the old panel, and would have to follow the old API too. Both reviews agree. Security's condition is the list above, and that ADR 0055 says what is worse with the agent: while `moving-out` is on, a panel that was taken over can read and stop everything on that server.

The ops of this plan are `LocalOnly`, except on an agent with `moving-out` on, which announces the capability `movingout/1`. The agent checks its own switch again at every op.

### D5. The report from Docker

A new read-only op `old_look`. It reads containers, Swarm services, their state, images, networks and volumes, and returns named fields.

- New Docker calls: `GET /info` (Swarm state, number of nodes), `GET /services`, `GET /nodes` only when there is more than one. New file `internal/agent/dockerapi/swarm.go`.
- It returns: name, image, running copies, published ports, mounts, networks, **names** of variables, and labels from a fixed list (`dokploy.*`, `coolify.*`, the two Compose names, and the `Host(...)` part of Traefik rules). No value of a variable. Other labels are counted, not shown.
- **It also reads the old proxy's own files:** the `*.yml` files of its dynamic folder and its static file. People edit these by hand, and a rule there need not be in any label or record. A helper that is **never started** holds them, and ServerDock reads the folder with Docker's archive call (changed after the security review of the code; a helper that runs ServerDock's program has no image to run from). The call reads as Docker's daemon, so files with `600` are read too. Its conditions: the empty image, network `none`, no capability, `no-new-privileges`, the body pinned by a policy check, removed on every way out; the path is a constant for each kind of panel, mounted read only as a `bind` mount (never `Binds`); only regular `.yml` and `.yaml` entries are read into memory, everything else is dropped unread, and a `.toml`, a link, a special file or an unread folder makes the result incomplete; the stream is bounded (16 MiB, 20 s, besides 200 files and 2 MiB); parsing is under `recover`; only hosts, paths and kinds leave the op, and errors are fixed sentences. **This does not cover writing the route file of plan 0058**, which goes back to security. On Coolify the static settings are the arguments of the proxy's container, so those are read too (D17). For each host it gives out the paths and the **kinds** of middleware on the router, on its chain and on its entry point: `basicAuth`, `forwardAuth`, `ipAllowList`, `redirectScheme`, `other`. And one more kind for each host, **`otherLock`**, for locks that are no middleware. It is given, without any value, when:
  - the rule has a matcher other than `Host` and a path (`ClientIP`, `Header`, `Method` and so on; a rule that cannot be parsed counts too). The labels are looked at in the same way;
  - the router's TLS options, or the default ones, ask for a client certificate (`clientAuth`);
  - the router is not on the public entry points for 80 and 443, for example on one bound to a VPN address.

  No names, values, users or hashes leave the op. Docker can only give out the whole folder, so the bytes of `acme.json` pass by and are dropped: never kept, parsed, logged or counted.
- **What is not known is never open:** keys are matched without regard to case; a key of a router, an entry point's `http` part, a file or `http` that is not on the list of known ones (`parentRefs` too), a template, `tcp`/`udp` routes, another provider and an unknown TLS option make the report incomplete or the host locked. A host name can lead to several apps: each gets its verdict, and a locked name that matches no app is shown on its own line and no app is "moves".
- Everything is cleaned with `agent.CleanText`. Bounds: 500 services, 200 files, 2 MiB.
- Volume sizes are asked with a button-free second call (`VolumeSizes`, at most 2 minutes). Until then "Size not known yet".
- Projects come from the labels in the **container part** of a Swarm service (`Spec.TaskTemplate.ContainerSpec.Labels`); the labels of the service itself are empty. `dokploy.service` is only on Compose containers (D2).
- **An older Dokploy has no labels, also after its update,** until each app is deployed again. Seen with v0.27.0, updated to v0.32.1; by the source, labels came with v0.31.0. So a missing label is normal and no sign of a broken install. Such an app is under "Project not known". The names come from the records, by the service's name (`appName`), when they are read. The page does not ask anybody to deploy again only for this.
- An address on `docker_gwbridge` is read under `.Containers["<full container id>"].IPv4Address`. The entry's **name** is made from another id and must not be used. A Compose container on its own bridge has no entry there (D7).
- Coolify: volumes of an app are `<uuid>-<name>`, of a service `<uuid>_<name>`, of a database `postgres-data-<uuid>` (C1). There is no container `coolify-realtime`.
- **The report says who can read the old proxy's settings.** The sentence comes from what was **read** (`api.insecure`, the published ports, the files' rights), not from the kind of panel:
  - API open inside only, as seen on Dokploy (D6): "Every app of your old panel can read its proxy's settings, with the password hashes in them."
  - API open and port 8080 published: "Anyone who can reach port 8080 of this server can read them."
  - Files that every user may read (D5): "Every user of this server can read them."
  - API closed: said only when the proxy's settings or arguments show it, on Coolify too. Else "not known".

  In all but the closed case it goes on: "Use new passwords in ServerDock, not the old ones", and a new password is offered first when a login is set.

**Unknown is shown as unknown.** Git source, schedules, database backups and the domains of Dokploy applications are not in Docker. The page says "Not known yet" and offers the records.

### D6. Reading Dokploy's records

A button for an administrator, with a fresh code and an entry in the activity log. It is a separate action, never part of the report.

**What is read.** One fixed SQL text for each known version, in the program. Named columns only. It never says `*`, and it never asks for a variable's value:

| From | What for | Kept as |
|---|---|---|
| `project`, `environment` | names | plain |
| `application`, `compose`, database tables | id, name, `appName`, source type, repository, branch, build type, Dockerfile path, auto-deploy on or off | plain; a login inside a Git address is cut off in the agent |
| `domain` | host, path, port, https, kind of certificate, strip prefix; and `forwardAuthEnabled`, `middlewares`, `customEntrypoint`, `enabled`, which can show a lock (D7) | plain; of `middlewares` only whether there are any |
| `mount` | kind, target, volume name | plain; **never the file's content column** |
| `redirect` (**not** `redirects`), `port` | rules, ports | plain. The columns of `redirect` were not written down in the lab: S4 reads them from a real install first |
| `security` | user name and password | the password becomes ServerDock's own hash in memory; the text is never stored |
| `schedule` | name, time, kind; the command | the command is **sealed**: it may hold a secret |
| `backup`, `destination`, `registry` | names and times | plain, "Set up again" |
| the panel's own settings | whether its nightly clean-up is on (D8): the column `enableDockerCleanup` (E1). Its table is not written down in research 11: S4 looks it up | plain |

**Values come from Docker, not from the records.** The running service holds every variable as the app sees it, with references already filled in. So ServerDock never reads the encrypted columns, never needs the old panel's encryption key, and holds no code for its cipher. What this loses: variables saved but not deployed since, variables of an app that was never deployed, and values used only while building. The page names them, and the person types them. A value that starts with `enc:v1:` or is `[redacted]` is refused.

**How it is read.**

1. The agent finds the container of the Swarm service `dokploy-postgres`, and checks its image is `postgres`.
2. It runs `psql` in there with a fixed argument list, no shell, as the user `dokploy`. No password is asked (D4). The session is `BEGIN TRANSACTION READ ONLY`, with a time limit of 10 s and `lock_timeout` 1 s, and ends with `ROLLBACK`. `SET LOCAL search_path = pg_catalog` comes first and every table is written with `public.`, so nothing in that database can stand in for a function of the check. Not one byte comes from the request.
3. The first statement compares names and types of all columns used with the known set, and reads the newest migration. **Anything unknown: nothing more is read.** The page says "This Dokploy version is not known to ServerDock", and the report from Docker stays usable. The version number of the image is shown but decides nothing: the tag is often `latest`.
4. The answer is one JSON object of at most 4 MiB, decoded strictly in a type with `String() = "[records]"`.

**Rules for the records.** They are secrets. Only an app's variables are encrypted in there. Sign-in passwords, database passwords, schedules' commands and the content of file mounts stand in **plain text** (D4), so naming the columns is what keeps them out.

- Never logged: errors are fixed sentences, and `psql`'s own words are dropped (they can quote data).
- Never sent to a browser: the browser gets the plain fields through a type of its own. A sealed field reaches it only as "has a command".
- Never in an audit row, a job's input, a support bundle or an alert. Never to a token or an AI client.
- The answer as a whole is **not** kept. The plain fields of the table go into the move's report. Only the schedules' commands and the password hashes are kept sealed with the master key, bound to the move's row.
- When a schedule is made from it, its command becomes readable to administrators. Adoption's rule is used (ADR 0045, point 4): a part that looks like a secret becomes a variable first.
- All of it is deleted when the move ends, when the person presses "Forget what was read", or 30 days after the last use at the next start or daily job.
- A sentinel test plants values in every column of a stand-in database and looks for them in all answers, logs, files and database bytes, as `TestAppSecretsNeverLeakThroughDeployReads` does.

### D7. The verdict for each app

Pure Go, one table with tests: `internal/movein/verdict.go`. It gives a word, a reason and what is needed.

| Finding | Verdict |
|---|---|
| Fixed image from a registry; managed engine; MariaDB and libSQL by volume (D11) | Moves by itself |
| Git with a Dockerfile, or a static site | Needs you: connect Git |
| Built with anything else | Needs you: a Dockerfile, or a ready image in a registry |
| Private image | Needs you: the registry's login |
| Values not known (above) | Needs you: type them |
| Traefik rule without an equal here (strip prefix, forward auth, custom middleware) | Needs you: move without it, or leave the app. **Forward auth: moving without it is refused** until the person has set another protection |
| Basic auth from labels or files, or **sign-in not known** (below) | Needs you: set a login. The domain cannot be switched before (0058) |
| Bind mount of a host folder | Needs you: allow the folder, or leave the app |
| A file mount of the old panel | moves as a secret config file (D10) |
| More than one copy, placement, update rules | Moves; the page says "one copy here" |
| Privileged, devices, extra capabilities, the Docker socket, host network | Stays outside |
| One volume used by several apps | They become one group. Two apps writing one volume: Stays outside, because ServerDock gives a volume to one app |

**Whether a host has a sign-in** is the union of three sources: the proxy's files, the labels, the records. One source that shows a rule is enough. "Sign-in not known" is the verdict when a file cannot be read or parsed, when a middleware is of the kind `other`, when a router is in one source and not in another, **or when the host has `otherLock`** (D5). In the records these count as `otherLock` too: middlewares that no file explains, an own entry point, a domain that is switched off. `forwardAuthEnabled` counts as forward auth. Without this, a host that only answered inside a VPN, to one address or to a client certificate would be opened to everybody by our route. "Records read, nothing found" alone never means "open". This is not a theory: a rule written into an app's proxy file by hand, and one on the entry point, were in no record and no label (D17).

**And the old route itself is asked.** ServerDock asks the old proxy on this server for `/` of each host without a password. An answer of 401 or 403, or a redirect to another host, is a sign of a sign-in. If no source shows a rule for it: "sign-in not known". An answer of 200 proves nothing about other paths, so it never makes a host "open". **A failed TLS handshake, or no HTTP answer, means "sign-in not known".** 0058 asks again right before a switch.

How it is asked: `GET /` with the host's name in TLS and in `Host`, no cookie and no login. The connection goes to the old proxy on this machine, never where DNS points. Redirects are not followed. The certificate is not checked, because only the status counts and nothing secret is sent. At most 5 s and 64 KiB for each host. Only the status and the redirect's host are kept, the host through `CleanText`.

**Groups.** Apps that share a database, a volume or a Compose stack are one group. "Uses the database" is found by the database's host name in a variable's value, compared **in the agent**; only the pair of names leaves it. The person can join groups, not split a found one.

### D8. Room for both, and the old panel's nightly clean-up

- Disk: the group's volumes and databases, plus images, plus the 1 GiB that always stays free. A dump is streamed and takes no room of its own; its load is watched by 0057's rule.
- Memory: **every test copy gets a limit**, because old apps mostly have none, and a copy that grows could make the kernel end the old app that serves visitors. The limit is the old one's, else twice the use measured now and at least 128 MB. The sum of these limits plus 100 MB must be available; swap does not count. A limit made only for the test is dropped at the switch, and the page says so.
- Checked when the page is opened and again when a job starts. Too little: the job is refused with the numbers. The page then says "Test one group, stop its copy, then test the next".

**The clean-up.** Dokploy removes unused containers and images every night at 23:50. This is on by default. An app at 0 copies whose image was built on this server is then lost for good, and "Go back" with it. Stopped Compose containers, our helpers that are never started, stopped test copies and our images for a rollback go too. Named volumes stay. **Seen in the lab (E1):** a Git app at 0 could not start again, "No such image", and a stopped Compose app was gone. So:

- **The clean-up is turned off before the first old app is stopped, and given back when none is stopped any more.**
- The switch is turned **in Dokploy, by the person**; ServerDock shows where it is, reads the records again and goes on only when it is off. Without the records the person ticks "I turned the clean-up off". ServerDock does not turn it itself: it reads the old panel's database in a read-only transaction and holds no key for its API, and writing the column alone may not reach the running schedule (not tested).
- What it was before is kept in the move. **Giving it back:** when the last old app that ServerDock stopped runs again (all groups went back, or the move was cancelled), and it was on before, the page says "Turn Dokploy's clean-up on again", and the line stays until the records show it or the person ticks it. While one old app is still stopped, it says the opposite: "Leave the clean-up off". Going back with one of two groups is therefore not the moment.
- **Coolify:** its nightly clean-up left what was stopped with Docker alone (E1). But its own "Stop" button **removes** the containers, and with "delete unused volumes" on, the volume and its data went too. So an old app is stopped only through Docker. The page says: "Do not press Stop in Coolify for these apps." Its option "delete unused volumes" has to be off, checked like the clean-up above.
- **While it is on, or not known, a copy with a pause is refused**, and so is every switch (0058). With records it is read again right before.
- **It is watched as long as something old is stopped.** The switch is read again at every view of the move's page, and once each evening **before** 23:50, by a queued job (`run_after`), not at any hour of the day. S7 looks whose clock Dokploy uses for 23:50. If it is on: an alert, "Turn it off before 23:50, or Go back is lost".
- Without readable records the page keeps the line "Leave the clean-up off. ServerDock cannot check it."
- The page also says: "Do not press Dokploy's clean buttons." They run the same commands. **What stays,** and is said there: a clean-up that is turned on and runs between two looks.
- **ServerDock's own Docker page must not remove the way back.** Images, containers and volumes that a move has recorded are "kept: needed for Go back", in the preview and in the removal itself (`internal/dockerview/prune.go`, beside `keptByDatabase`). This holds while the move is open, and after the finish until the old panel is removed (0058, D10).
- Before each stop, and in the same evening job, ServerDock looks whether the old image and the old Compose containers are still there. If not: "Go back is no longer possible for web", with an alert.

## Design: copy and test (B4)

### D9. A move is saved

One open move for each old panel. Migration, next free number:

| Table | Columns |
|---|---|
| `movein` | id, kind (`dokploy`, `coolify`, `docker`), server_name NULL = this one, old_version, state (`open`, `done`, `cancelled`), report_json (plain fields, those of the records too), sealed BLOB (commands and hashes only), records_at, cleanup (`off`, `on`, `unknown`, `ticked`), created_by, created_at, ended_at |
| `movein_groups` | id, movein_id, name, position, state, reason, job_id, choices_json, sealed_choices BLOB, tested_at, updated_at |
| `movein_items` | id, group_id, old_kind (`service`, `container`), old_id, old_created, old_name, old_copies, old_restart, old_image_id, env_digest, **policy_touched, stop_touched**, service_id NULL, data_way (`none`, `dump`, `volume`) |
| `movein_mounts` | item_id, target, kind, source, volume, bytes |

Group states in this plan: `found`, `chosen`, `creating`, `copying`, `returning`, `starting`, `tested`, `failed`. 0058 adds the rest. States are written before the thing is done, with `WriteTxDurable`, as in `internal/adopt/run.go` `mark`. `policy_touched` and `stop_touched` are written the same way, right before Docker is touched. So ServerDock can tell its own pause from an app that a person stopped a minute before, and starts only what it stopped itself. `env_digest` is keyed with the install's secret, so it cannot be tried against guesses.

### D10. Making the services

One job for each group, one group at a time, `jobs.KindMoveinCopy`. It uses today's actions as the person who pressed the button (`actions.Registry.Invoke`), so every check, limit and activity entry is the known one.

1. Project and environment as chosen. Names come from the old ones, made valid; a clash is asked for on the page.
2. Service from a fixed image (by digest), or from Git with the connection the person chose.
3. Variables: read by a new op `old_values` **now**, sealed at once, never through the browser. All are secret, except those the image sets.
4. Command, health check, user, working directory, memory and CPU limit from the old container, through `judgeContainer`. A new option there lets the move, and only the move, accept `com.docker.swarm.*` labels, Swarm's overlay network and its names, and `Isolation` with exactly the value `default`, which Swarm writes and which means Docker's default (D15). Every other value is refused. Adoption stays as strict as it is. The lab had cgroup v1; the same look at a container under cgroup v2 is still open (S6a).
5. File mounts become secret config files. Their host paths are below `/etc/dokploy/applications/*/files` or `/etc/dokploy/compose/*/files`, which `BindRules.Outside` refuses. So they are read out of the old container through Docker (`ArchiveGetStat`), not from the disk, and only below these two prefixes.
6. **A database that goes the dump way (D11) is not made like this.** Steps 3 and 4 would copy its command and make all variables secret, and `databases.register` refuses both. It is made new, by one internal function of `internal/databases` that takes engine, major version, database name, user and password. The password goes from the old container into it without leaving the program. The action `databases.create` does **not** get these fields. The function is called before the load, because 0057 needs a managed database to load into.
7. Every op that reads or stops something old (`old_values`, `old_scale`, dump, copy) compares id **and** creation time (Swarm: id and version) with `movein_items` right before it acts.
8. Scheduled jobs are created **off**. Backup schedules, webhooks and auto-deploy are not created.
9. **No domain is attached.** It is kept in the choices until 0058 switches it.

**Host names in variables.** Old databases have names such as `shop-db-a1b2c3`. ServerDock's service is called `db`. Every whole host name in a value that belongs to an old service of the same group is replaced. The page lists what changes by name only: "`DATABASE_URL` of web: host `shop-db-a1b2c3` becomes `db`". A name written in the app's code cannot be found, and the test shows it.

### D11. Two ways for data, and the test does what the switch will do

| | Dump and load | Copy of the volume |
|---|---|---|
| For | Postgres, MySQL, MongoDB and Redis (with Dokploy's own command only) of an official image and a major version that ServerDock knows, with one database of the user's own, no other login roles, and names that the function of D10 step 6 takes (a lowercase letter, then lowercase letters, digits and `_`) | everything else: files, MariaDB, libSQL, ClickHouse, Postgres with several databases or other extensions, unknown versions |
| Pause for the test | none | the old app stops until its volume is copied, then starts again |
| How | the old container's own dump program, its output goes through `stream` into 0057's load | a helper mounts the old volume **read only** and is never started; the content goes entry by entry into a new volume (`adoptStream`, `putTar`, `sumVolume`) |

- **The same major version as before**, with the same user, password and database name. So only the host name changes in the apps. It is a managed database from the start (D10 step 6). What that function refuses goes the volume way, as an ordinary app with volume backups, and the page says why. An upgrade to a newer version is a later, separate button (plan 0042).
- **Redis goes the dump way only with exactly the command that Dokploy writes for its own Redis** (fixture from D14). Everything else goes the volume way, as an ordinary app with its own command: a file with settings, `appendonly yes`, a memory limit with a policy. A managed Redis always runs ServerDock's command, so such settings would be gone and nobody would notice.
- A Redis on the volume way counts as a database: its volume is copied only while it is stopped, for the test too.
- MongoDB has a second volume without a name (D5). It belongs to the image and is not copied by the dump way.
- After `old_scale` to 0 the ended container is there for some seconds (D13). The copy waits for that.
- Files of an app that has no database may be copied for the test **while it runs**: "Files that change meanwhile may be missing in the test". The switch always copies while the old app is stopped.
- The page says before the start which apps pause, and for how long as an estimate from size. **Nothing pauses without a tick.**
- Stopping a Swarm app: a new op `old_scale(service id, version, copies)`, only 0 and the number that was recorded. It refuses a service with a `serverdock.*` label and a global service. A Compose container uses `AdoptStop`. The restart policy is recorded and set to `no` until the start, so that a reboot does not start two.
- If ServerDock dies during a pause, the next start sets the group to `returning` and queues a job before any deploy job. The job waits until Docker answers and tries ten times, as `adopt_return` does (`awaitDocker`). It starts only what has `stop_touched`. A file in `DATA/moveins/` holds the commands to do it by hand, as adoption writes it.
- Passwords for the dump program go through the exec's environment, never its arguments. Its output counts only when its exit code was 0, and is as untrusted as an upload: 0057's load runs nothing as root, uses `--binary-mode` and `--nsInclude`, and compares accounts.

### D12. The test copy

- **Real variables are used.** The page says before: "The copy has the real values. It can send mail, charge cards, and take jobs from a queue outside this server." It lists the variables by name whose name looks like mail, payment or a queue, and offers a different value **for the test only**. Those values are sealed beside the group and are gone after the switch.
- A worker without a web port can be tested without internet with a tick (plan 0053, D4).
- One attempt, health check as usual. Failure: the reason, the log of the deploy, "Try again" after a change. The old app is not touched.
- After a test the copy keeps running until the person presses "Stop the copy", or for 24 hours. A job queued with that time (`run_after`) then takes the port away and stops the copy through `services.stop`. There is no timer of its own. If ServerDock was off at that moment, the job runs at the next start. Its data is thrown away at the switch and copied again.
- "Delete this copy" removes what ServerDock made for the group, with a typed name. It never touches the old side.

### D13. The test link

A public port of the app with "Only these addresses", set to the address the person signs in from, ending after 24 hours. After the end the port is closed for everybody. Both exist today: port, guard rule and end time. Nothing new listens.

**The order is fixed,** because the copy holds real data: (1) the address rule with its end is saved; (2) ServerDock waits until the server **confirms** it as `enforcing`, not only `watching`; (3) only then the port is opened. If the rule is refused, not confirmed, or no address is known: no port. Removing or changing this rule closes the port with it. At the end the port is taken away, not only answered with 403.

- If the person is signed in from a loopback or private address (the SSH tunnel), there is no address to allow. Then only the SSH way is offered.
- It is **plain HTTP**. A second HTTPS service on the panel's address is not possible: the app could then set or overwrite the panel's cookies (`deploy/services.go` warns against it today).
- Some apps refuse a sign-in without HTTPS. For them the page shows an SSH tunnel: browsers treat `localhost` as safe.
- An app that sends the browser to its real address shows the **old** app. The page says so next to the link.
- Behind one office address, everybody there can open it.

### D14. Networks

- The old panel's shared network (`dokploy-network`, `coolify`) is dropped: ServerDock's proxy needs none.
- A Compose stack with networks that keep services apart gets own networks (0053) with the same members. A service that is only on `internal` networks gets "no internet".
- Another network outside the stack: shown with who is on it; the person creates a shared network or goes on without it.
- Never merged silently.
- "Networks of the old app to own networks" is one pure function without Dokploy in it. Compose files and adoption can use it in a later release.

### D15. Data from another server

The same steps as on this server, with the old side on the move-only agent of D4. It is built **after** the same-server way works (S12).

- Volumes and dumps go through the path that moves between servers use today (`VolumeOut` to `VolumeIn` in `internal/deploy/moverun.go`), with the old volume as the source. The agent opens the stream; no port is opened on the old server.
- **If the panel is silent for 10 minutes during a pause, the agent starts the old app again by itself.** Before the stop it writes in its own data folder what it stopped. It does the same at its own start. A copy that was running then counts as failed.
- A broken link in the middle: the copy fails, the new volume is removed, the old app starts.

## Actions

All new. Nobody but a signed-in administrator. **No API token, no AI client, no member**; the registry's table tests pin it.

| Action | Risk | Notes |
|---|---|---|
| `movein.look` | read, `SessionOnly`, `AuditRead` | the report of D5, saved without values |
| `movein.read_records` | sensitive, `SessionOnly`, **fresh code** (`RecentCode`) | D6; the activity entry names panel, version and tables |
| `movein.forget_records` | mutate, `SessionOnly` | |
| `movein.get` | read, admin, `SessionOnly` | the plain view for the pages |
| `movein.choose` | sensitive, `SessionOnly` | values the person types: sealed, never returned |
| `movein.copy` | destructive, `SessionOnly`, `Confirm` = the group's name | queues the job; its plan names every pause |
| `movein.stop_copy`, `movein.delete_copy`, `movein.cancel` | mutate, destructive, destructive | |
| `jobs.run_movein_copy` | `JobOnly` | runs as the person who queued it |

The mock says "Only the owner". ServerDock has administrators and members. The words become "Only an administrator".

## Screens

The steps, the verdicts and the banner of the mock stay. What cannot be true:

| On the mock | Why it cannot stay | Smallest change |
|---|---|---|
| Another server: address and API key | D4 | one command to run on that server, and "waiting for it" |
| "Only the owner" | no such role | "Only an administrator" |
| Test link `https://…:9001`, "opens only for you while you are signed in" | D13 | `http://…:9001`, "opens only from 203.0.113.7, until tomorrow 14:00", with the SSH way |
| Ready-made checklists ("Uploaded pictures show") | ServerDock cannot know the app | one general list the person ticks: sign in, open a page with data, upload, a job. ServerDock shows only what it measured: status and time of `/` |
| Exact stop times ("about 4 minutes") | an estimate | "about", from size and the speed of the last copy; before the first copy "not known" |
| "PostgreSQL 16 is copied with a dump and a restore", for every case | D11 | the way and its reason for each database |
| "The same names and passwords keep working" | only when the records were read | else "Set a login" |
| Compose networks "kept" | true with 0053 | wording of 0053 |
| "Remove without that rule" as one tick for all rules | forward auth would open the app | no tick for sign-in rules (D7) |
| Coolify, "Another ServerDock", "A Compose file" as working ways | B7, B8, and the existing Compose page | Coolify: the report, records "later". The other two are links or not shown |
| Sizes in the first moment | a slow question to Docker | "Size not known yet" |

Every page has empty, loading, failed and "the old panel is gone" states, a Guide link, and works at 320 px.

## Security notes

New input: names, texts, SQL answers and files of a foreign system. New reach: running a program in a foreign container, reading Swarm, stopping foreign services.

| # | Threat | Answer | What stays |
|---|---|---|---|
| 1 | The old panel's secrets leak | no variable is read from the records; named columns; sealed; never in browser, log, audit or AI; sentinel test | ServerDock already has the Docker socket, which is root |
| 2 | A stolen session reads the records | administrator, fresh code, alert and activity entry | an attacker with session and code |
| 3 | A foreign container poses as `dokploy-postgres` | the Swarm service's name and image are checked; its answer is untrusted data with strict decoding and bounds; it can only lie about names, and the person confirms them | who can make Swarm services is root already |
| 4 | `psql` changes something | read-only transaction, fixed text, no shell, `ROLLBACK` | the file system of the container is not read-only |
| 5 | Hostile names in the report | `CleanText`, shown as text, ServerDock's own name rules at creation | |
| 6 | A test copy acts on the real world | warning, values for the test, schedules off, no webhook | what the app does by itself |
| 7 | A stranger opens the test | address rule with an end that closes; the app's own sign-in | others behind the same address; HTTP can be read on the way |
| 8 | Two apps write one volume | the old volume is mounted read only; the new one is ServerDock's | |
| 9 | An app that had a sign-in becomes open | D5 and D7: files, labels and records together; not known is not "none"; no login, no switch; the test port opens only after its rule is confirmed | |
| 10 | A taken-over panel uses the other server | move-only agent, root's file, 14 days, streams cut at the end (D4) | while it is on, the panel can read, stop **and redirect visitors** there, to the one address root gave |
| 11 | Old and new both stop after a crash | durable marks, `returning` before any deploy, commands by hand; on another server the agent does it alone after 10 minutes | until ServerDock starts again |
| 12 | An old app on the same address gets the panel's session cookie | tunnel first, the list and the warning of D3 | a person who opens such an app at the address anyway |
| 13 | A dump of the old database brings accounts or commands | 0057, D2 to D4 | as there |

**Accepted, and said in the guide and `docs/security.md`:** for a move ServerDock reads what it did not make. This changes today's rule for this one feature and only after the button.

## Failure modes

| What happens | What the person sees |
|---|---|
| 8443 is taken, or memory is short | the installer refuses and names the holder or the numbers. Nothing was written |
| The provider's firewall blocks 8443 | the installer's last lines say it and give the SSH way |
| Dokploy is updated during the move | the next read compares columns again. Unknown: "not known", the choices stay |
| Dokploy redeploys an app during the test | nothing breaks. `old_id` or image differs: "This app changed since the test. Copy again" |
| Reading the records fails | a fixed sentence and "Try again". The report from Docker stays |
| The clean-up is on or not known | the copy is refused: where to turn it off in Dokploy, then "Check again" |
| The clean-up is turned on again while an old app is stopped | alert the same evening: "Turn it off before 23:50, or Go back is lost" |
| The clean-up ran all the same | "Go back is no longer possible for web: its image is gone", alert |
| A test copy reaches its limit | "The copy was stopped by its test limit (256 MB)", with a field to raise it if there is room. The old app is not touched |
| The state of ServerDock is restored | `DATA/front` stays as it is; open moves are shown as ended by the restore, and nothing old is touched |
| The disk fills while copying | the copy stops at 1 GiB free, the new volume is removed, the old app starts again |
| The old app does not start after a pause | red state, alert, the exact commands. Other groups cannot be started |
| The database does not load | the engine, the step and no quoted rows; "Copy the volume instead" is offered |
| ServerDock restarts | old apps in a pause are started first; the group is `failed` with "ServerDock was restarted" |

## Footprint budget

| Item | Budget |
|---|---|
| Idle RAM and CPU | **0** more. No timer, no polling, no watcher. One short job each evening, only while an old app is stopped. As a guest a little less than today (no certificate part) |
| Beside the old panel | about 60 MB for ServerDock, plus the test copies, checked before each start |
| While reading the records | under 10 MB, for seconds |
| Program | ≤ 125 KB gzip for this plan (110 before the review; the file reader and the move-only agent are new); no new module |
| Panel JavaScript | ≤ 22 KB, loaded only on `/move` |
| Agent | ≤ 25 KB. It is near its ceiling: past this, stop and report |
| Disk | second copies, checked before |

## B0: the proof experiments

**They have run.** The answers are in [research 11](../research/11-move-proof.md), and what they change is in [What B0 showed](#what-b0-showed). The list stays for the next versions of Dokploy and Coolify, and for the things that are [not tested](#not-tested). Wrong commands and expectations are corrected below.

**Rules for whoever runs them**

- Throwaway machines only. Two fresh virtual machines, Ubuntu 24.04, 4 GB RAM, 40 GB disk, one for Dokploy and one for Coolify. **Never a server with real data.** Take a snapshot after the setup.
- Everything as root, in `bash`. `apt-get install -y jq python3 openssl nftables ufw curl`.
- Lab values only (`canary-…`). Never print a password or key into the report: names, counts, lengths and yes or no.
- Write results into `docs/research/11-move-proof.md`: for each number the commands, what was seen, and "as expected" or "different". Paste real field names. Then the reviewer checks the table [What a "no" changes](#what-a-no-changes).
- The installers are read before they run. Dokploy's runs `docker swarm leave --force`.

**The lab listener.** It plays ServerDock and shows who called.

```bash
mkdir -p /root/lab && cat > /root/lab/listen.py <<'EOF'
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
class H(BaseHTTPRequestHandler):
    def do_GET(self):
        b = ("SERVERDOCK-LAB\npeer=%s\nhost=%s\nxff=%s\nproto=%s\n" % (self.client_address[0],
             self.headers.get("Host"), self.headers.get_all("X-Forwarded-For"), self.headers.get("X-Forwarded-Proto"))).encode()
        self.send_response(200); self.send_header("Content-Length", str(len(b))); self.end_headers(); self.wfile.write(b)
    def log_message(self, *a): pass
ThreadingHTTPServer((sys.argv[1], int(sys.argv[2])), H).serve_forever()
EOF
```

**Certificates without a public domain.** Run a test certificate authority (Pebble with its DNS stand-in, answering every name with the machine's address). Point the old Traefik's resolver at it in its static config (`caServer`, and `caCertificates` if this Traefik has it; else the environment variable `LEGO_CA_CERTIFICATES`). Restart Traefik and note exactly what had to be changed. With a real throwaway domain this is not needed; see "Only a person can test".

### Dokploy

**D0 — Install and fill.**

```bash
curl -fsSL https://dokploy.com/install.sh -o /root/lab/dokploy.sh
grep -nE 'DOKPLOY_VERSION|ADVERTISE_ADDR|swarm (leave|init)|dokploy-traefik\.(timer|service)|--publish|-p [0-9]' /root/lab/dokploy.sh
IP=$(hostname -I | awk '{print $1}')
DOKPLOY_VERSION=v0.32.1 ADVERTISE_ADDR=$IP sh /root/lab/dokploy.sh
docker service inspect dokploy --format '{{.Spec.TaskTemplate.ContainerSpec.Image}}'
```

Expected: the image ends in `v0.32.1`. The panel answers on port 3000. Create the first user, a Full access key (`KEY`), and get the list of calls:

```bash
curl -s -H "x-api-key: $KEY" http://127.0.0.1:3000/api/settings.getOpenApiDocument > /root/lab/openapi.json
jq -r '.paths | keys[]' /root/lab/openapi.json | grep -E '^/(project|environment|application|compose|postgres|mysql|mariadb|mongo|redis|domain|mounts|security|redirects|schedule)\.' 
```

With the panel or these calls make project `lab` with:

| App | Made of |
|---|---|
| `web` | image `nginx:1.27-alpine`, port 80, domain `web.lab.test` with HTTPS, a volume at `/data`, a file mount `/usr/share/nginx/html/lab.txt`, basic auth `lab`, variables `LAB_PLAIN=canary-plain` and `LAB_REF=${{project.LAB_SHARED}}` with the project variable `LAB_SHARED=canary-project` |
| `code` | Git, a public repository with a Dockerfile, domain `code.lab.test`, a build argument |
| `nix` | Git, Nixpacks |
| `stack` | Compose: `front` (nginx, domain `stack.lab.test`) and `inner` (redis) with a named volume and two separate networks |
| `pg`, `my`, `maria`, `mongo`, `red` | one of each database, with a few rows |
| a schedule | on `web`, every hour, `echo canary-job` |

Deploy all. Expected: all run.

```bash
svc() { docker service ls --format '{{.Name}}' | grep -E "$1" | head -1; }
task() { docker ps -q --filter "label=com.docker.swarm.service.name=$1" | head -1; }
WEB=$(svc 'web'); PG=$(svc 'pg'); MARIA=$(svc 'maria'); echo "$WEB $PG $MARIA"
```

Expected: three names of the form `…-abc123`. If a name is different, set the variables by hand and note the form.

**D1 — What runs, and what starts the proxy.**

```bash
docker info --format '{{.Swarm.LocalNodeState}} nodes={{.Swarm.Nodes}}'
docker service ls --format '{{.Name}}\t{{.Mode}}\t{{.Replicas}}\t{{.Image}}'
docker ps --format '{{.Names}}\t{{.Image}}\t{{.Ports}}' | grep -v "$WEB"
docker inspect dokploy-traefik --format '{{json .HostConfig.RestartPolicy}} {{json .HostConfig.Binds}} {{json .HostConfig.PortBindings}}'
docker inspect dokploy-traefik --format '{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}'
systemctl list-unit-files 'dokploy*'; systemctl cat dokploy-traefik.timer dokploy-traefik.service
```

Expected: `active nodes=1`; services `dokploy`, `dokploy-postgres` and one for each application and database; container `dokploy-traefik` with policy `always`, ports 80, 443 TCP and 443 UDP, on `dokploy-network`; a bind that holds `/etc/dokploy/traefik/dynamic`; a timer that runs every minute.

**D2 — Labels.**

```bash
for s in "$WEB" "$PG" "$MARIA"; do echo "== $s"; docker service inspect "$s" --format '{{json .Spec.Labels}} {{json .Spec.TaskTemplate.ContainerSpec.Labels}}' | tr ',' '\n' | cut -c1-120; done
docker ps --filter label=com.docker.compose.project --format '{{.Names}}' | while read -r c; do echo "== $c"; docker inspect "$c" --format '{{json .Config.Labels}}' | jq -r 'keys[]'; done
```

Expected: the service's own labels are `{}`; in the container part `dokploy.project`, `dokploy.environment` and `dokploy.application`, databases too; `dokploy.service` only on Compose containers; on an older install nothing until an app is deployed again; Traefik `Host(...)` labels on the Compose service. Repeat with an old install: a second snapshot with `DOKPLOY_VERSION=v0.26.0` (or the oldest that installs), one image app, then the update from D9. Note from which version and after which event the labels are there.

**D3 — Variables are complete in Docker.**

```bash
envs() { docker service inspect "$1" --format '{{range .Spec.TaskTemplate.ContainerSpec.Env}}{{println .}}{{end}}'; }
envs "$WEB" | grep -cx 'LAB_PLAIN=canary-plain'
envs "$WEB" | grep -cx 'LAB_REF=canary-project'
envs "$WEB" | grep -cE '=(enc:v1:|\[redacted\]|.*\$\{\{)'
docker service scale "$WEB"=0 >/dev/null; envs "$WEB" | grep -c canary; docker service scale "$WEB"=1 >/dev/null
```

Expected: `1`, `1`, `0`, then `2` or more also while scaled to 0. Then change `LAB_PLAIN` in the panel **without** a deploy: Docker still has the old value.

**D4 — The database can be read without a password, read only.**

```bash
P=$(task dokploy-postgres)
q() { docker exec "$P" psql -X -At -v ON_ERROR_STOP=1 -U dokploy -d dokploy -c "$1"; }
q 'select 1'
docker exec -e PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10000 -c lock_timeout=1000' "$P" psql -X -At -U dokploy -d dokploy -c 'create table lab_x(i int)'
q "select table_name, column_name, data_type from information_schema.columns where table_schema='public' and table_name in ('project','environment','application','compose','postgres','mysql','mariadb','mongo','redis','libsql','domain','mount','port','redirect','security','schedule','backup','destination','registry','network') order by 1,2" > /root/lab/dokploy-columns.txt; wc -l /root/lab/dokploy-columns.txt
q "select table_schema, table_name from information_schema.tables where table_name like '%drizzle%'"
q "select count(*), max(created_at) from drizzle.__drizzle_migrations"
q "select count(*) filter (where env like 'enc:v1:%'), count(*) filter (where env <> '') from application"
```

Expected: `1` without a password; "cannot execute CREATE TABLE in a read-only transaction"; the column list (it goes into the research file, it holds no data); a migration number; and whether variables are stored encrypted. Note the real names if a table is called differently.

**D5 — Files, owners, volumes.**

```bash
stat -c '%a %U:%G %n' /etc/dokploy /etc/dokploy/traefik /etc/dokploy/traefik/dynamic /etc/dokploy/traefik/dynamic/* /etc/dokploy/applications /etc/dokploy/compose
runuser -u nobody -- ls /etc/dokploy/traefik/dynamic; runuser -u nobody -- cat /etc/dokploy/traefik/dynamic/acme.json | wc -c
for s in $(docker service ls --format '{{.Name}}'); do docker service inspect "$s" --format '{{.Spec.Name}}: {{range .Spec.TaskTemplate.ContainerSpec.Mounts}}{{.Type}} {{.Source}} -> {{.Target}}; {{end}}'; done
docker volume ls --format '{{.Name}}'
for s in pg my maria mongo red; do n=$(svc "$s"); echo "$n: $(envs "$n" | cut -d= -f1 | tr '\n' ' ')"; done
docker cp "$(task "$WEB")":/usr/share/nginx/html/lab.txt - | tar -tv
```

Expected: `acme.json` only for root; a volume `<name>-data` for each database (Postgres is read from the source, the others are a guess); names of the user and password variables; the file mount can be read through Docker.

**D6 — The priority of Dokploy's routes.**

```bash
docker exec dokploy-traefik wget -qO- http://127.0.0.1:8080/api/http/routers | jq -r '.[] | [.name,.rule,(.entryPoints|join("+")),(.priority|tostring)] | @tsv'
docker exec "$(task "$WEB")" wget -qO- -T 5 http://dokploy-traefik:8080/api/http/routers | head -c 200
```

Expected: priorities equal to the length of the rule (about 20 to 60), none set by hand. The second command says whether every app can read the old proxy's settings. If it answers, no secret may ever stand in our route file.

**D7 — The old proxy reaches the host, with a firewall on.**

```bash
GW=$(docker network inspect docker_gwbridge --format '{{(index .IPAM.Config 0).Gateway}}'); echo "$GW"
python3 /root/lab/listen.py "$GW" 7081 & 
hit() { docker exec dokploy-traefik wget -qO- -T 5 "http://$GW:7081/" || echo BLOCKED; }
hit
docker network inspect docker_gwbridge | jq -r --arg i "$(docker inspect dokploy-traefik --format '{{.Id}}')" '.[0].Containers[$i].IPv4Address'
curl -s -m 5 "http://$IP:7081/" || echo NOT-PUBLIC
ufw allow OpenSSH; ufw --force enable; hit
ufw allow in on docker_gwbridge to any port 7081 proto tcp; hit
ufw --force disable
nft -f - <<'EOF'
table inet sdlab {
  chain in {
    type filter hook input priority filter - 10; policy accept;
    iifname "lo" accept
    ct state established,related accept
    meta l4proto { icmp, ipv6-icmp } accept
    iifname { "docker0", "docker_gwbridge" } accept
    iifname "br-*" accept
    tcp dport { 22, 80, 443, 3000, 8443 } accept
    drop
  }
}
EOF
hit; nft delete table inet sdlab
```

Expected: `SERVERDOCK-LAB`, and `peer=` is the address the network list shows for the proxy; `NOT-PUBLIC`; with ufw `BLOCKED`; with the one ufw rule an answer; with rules like plan 0050's an answer. `docker restart dokploy-traefik` and look at the address again: note whether it changed.

**D8 — Our route file wins, and going back works.**

```bash
D=/etc/dokploy/traefik/dynamic; H=web.lab.test
get() { curl -sk -m 5 --resolve "$H:443:127.0.0.1" -H 'X-Forwarded-For: 1.2.3.4' "https://$H/" | head -5; }
serial() { echo | openssl s_client -connect 127.0.0.1:443 -servername "$H" 2>/dev/null | openssl x509 -noout -serial -enddate; }
get; serial
cat > "$D/.serverdock-lab.tmp" <<EOF
http:
  routers:
    serverdock-lab:
      rule: "Host(\`$H\`)"
      entryPoints: [websecure]
      priority: 1000000
      service: serverdock-lab
      tls: {}
    serverdock-lab-http:
      rule: "Host(\`$H\`)"
      entryPoints: [web]
      priority: 1000000
      service: serverdock-lab
      middlewares: [serverdock-lab-https]
  middlewares:
    serverdock-lab-https:
      redirectScheme: { scheme: https, permanent: false }
  services:
    serverdock-lab:
      loadBalancer:
        passHostHeader: true
        servers: [{ url: "http://$GW:7081" }]
EOF
mv "$D/.serverdock-lab.tmp" "$D/serverdock-lab.yml"
for i in $(seq 1 40); do get | grep -q SERVERDOCK-LAB && { echo "after $i x 0.25 s"; break; }; sleep .25; done
get; serial
curl -s -o /dev/null -w '%{http_code} %{redirect_url}\n' --resolve "$H:80:127.0.0.1" "http://$H/"
curl -s -o /dev/null -w '%{http_code}\n' --resolve "$H:80:127.0.0.1" "http://$H/.well-known/acme-challenge/nope"
docker logs --since 2m dokploy-traefik 2>&1 | grep -iE 'serverdock|acme|error'
rm "$D/serverdock-lab.yml"; sleep 2; get
```

Expected: first the old app (401, basic auth). Then `SERVERDOCK-LAB` within 5 seconds (2.3 s were seen; ServerDock says "not active" only after 5), `host=web.lab.test`, `proto=https`, and `xff` is **one** address that is not `1.2.3.4`. The certificate's serial is the same, and no new order is in the log. HTTP answers with a redirect; the challenge path answers 404 from Traefik itself. After `rm` the old app is back. Repeat all for `stack.lab.test`, whose route comes from Docker labels. **Note:** basic auth is gone while our file is there. That is why 0058 refuses to switch without a login.

**D9 — The file survives what Dokploy does.** Put the file back, then after each line run `sha256sum $D/serverdock-lab.yml; get | head -1`:

1. deploy `web` again; 2. add a second domain to `web`, then remove it; 3. change the basic auth of `web`; 4. Web Server page: reload Traefik; 5. switch the Traefik dashboard on, then off; 6. save the Traefik environment; 7. `docker restart dokploy-traefik`; 8. update Dokploy with its own button from v0.32.1 to the newest (or start this snapshot one version lower); 9. deploy `stack` again; 10. reboot.

Expected: the same checksum and `SERVERDOCK-LAB` each time (after 5 and 6 there may be a gap: measure it; after 10 start the listener first). Also note whether 1 brings copies back when the service was scaled to 0:

```bash
docker service scale "$WEB"=0; # then "Deploy" in the panel
docker service inspect "$WEB" --format '{{.Spec.Mode.Replicated.Replicas}}'
```

Expected: `1` again. So the old auto-deploy must be off after a switch, and ServerDock has to look.

**D10 — Certificates.**

```bash
A=$D/acme.json; jq -r 'to_entries[] | "\(.key): \(.value.Certificates|length) certificates, \(.value|keys)"' "$A"
jq '[.[].Certificates[]? | {domain, cert: (.certificate|length), key: (.key|length), more: (keys - ["domain","certificate","key"])}]' "$A"
umask 077; jq -r --arg h "$H" 'first(.[].Certificates[]? | select(.domain.main==$h)) | .certificate' "$A" | base64 -d > /root/lab/c.pem
jq -r --arg h "$H" 'first(.[].Certificates[]? | select(.domain.main==$h)) | .key' "$A" | base64 -d > /root/lab/k.pem
grep -c 'BEGIN CERT' /root/lab/c.pem; head -1 /root/lab/k.pem
[ "$(openssl x509 -in /root/lab/c.pem -pubkey -noout | sha256sum)" = "$(openssl pkey -in /root/lab/k.pem -pubout | sha256sum)" ] && echo PAIR
```

Expected: one resolver `letsencrypt`; each entry has domain, certificate, key; two or more certificates in the chain; `PAIR`. Then run today's ServerDock beside it, with a throwaway data folder: `serverdock server --data /root/lab/sd --listen 127.0.0.1:18080 --https-listen :8443`. Add the domain, upload `c.pem` and `k.pem`, and look: `openssl s_client -connect 127.0.0.1:8443 -servername web.lab.test` shows the same serial. Then, in D12 after the ports are free, start it with `--listen :80 --https-listen :443 --acme-directory` at the test authority and choose "automatic": a **new** serial within 2 minutes. Delete `/root/lab/*.pem` afterwards.

**D11 — ServerDock's proxy reaches a Swarm app without Dokploy.**

```bash
gwip() { id=$(docker inspect "$(task "$1")" --format '{{.Id}}'); docker network inspect docker_gwbridge | jq -r --arg i "$id" '.[0].Containers[$i].IPv4Address' | cut -d/ -f1; }
A1=$(gwip "$WEB"); echo "$A1"; curl -s -m 5 -o /dev/null -w '%{http_code}\n' "http://$A1:80/"
O=$(docker inspect "$(task "$WEB")" --format '{{(index .NetworkSettings.Networks "dokploy-network").IPAddress}}'); curl -s -m 5 -o /dev/null -w '%{http_code}\n' "http://$O:80/"
docker service scale dokploy=0 dokploy-postgres=0
systemctl disable --now dokploy-traefik.timer dokploy-traefik.service
docker update --restart=no dokploy-traefik; docker stop dokploy-traefik
curl -s -m 5 -o /dev/null -w '%{http_code}\n' "http://$(gwip "$WEB"):80/"
reboot
```

After the reboot (define the functions again): `docker ps --format '{{.Names}}'; sleep 180; docker ps -a --filter name=dokploy-traefik --format '{{.Status}}'; curl -s -m 5 -o /dev/null -w '%{http_code}\n' "http://$(gwip "$WEB"):80/"`.

Expected: `200` through `docker_gwbridge`; `000` through the overlay address; `200` after Dokploy and Traefik stopped; after the reboot Traefik is still stopped after 3 minutes, the app runs, its address **may be another**, and it answers `200`. Repeat the first line with Docker 25, 28 and 29 if they can be installed.

**D12 — The change of the ports, and the timer.** Start from the snapshot.

```bash
docker update --restart=no dokploy-traefik; docker stop dokploy-traefik; sleep 130; docker ps --filter name=dokploy-traefik --format '{{.Status}}'
( while :; do printf '%s %s\n' "$(date +%s.%N)" "$(curl -s -m 1 -o /dev/null -w '%{http_code}' http://127.0.0.1:80/)"; sleep .1; done ) > /root/lab/gap.txt &
systemctl disable --now dokploy-traefik.timer dokploy-traefik.service
docker stop dokploy-traefik; python3 /root/lab/listen.py 0.0.0.0 80 &
sleep 5; kill %1; awk '$2=="000"{if(!s)s=$1;e=$1} END{print "gap", e-s}' /root/lab/gap.txt
kill %2; docker start dokploy-traefik; docker update --restart=always dokploy-traefik; systemctl enable --now dokploy-traefik.timer; curl -sk -o /dev/null -w '%{http_code}\n' --resolve "$H:443:127.0.0.1" "https://$H/"
```

Expected, and seen: the timer's service does nothing while the container's `State.Error` is empty, so after a **clean** `docker stop` Traefik does **not** come back in the first line. After a start that failed it came back 2 s after the port was free, with policy `no`. Test the other case too: start the listener on port 80 first, then `docker start dokploy-traefik` (it fails, the port is taken), stop the listener, wait 130 s. Now it should come back. Note both. Then a gap of under 12 seconds; note how much of it is `docker stop` (Traefik may use its whole 10 s grace: try `docker stop -t 2`). At the end the old app answers again.

**D13 — Stopped volumes and copies, MariaDB.**

```bash
V=$(docker service inspect "$MARIA" --format '{{(index .Spec.TaskTemplate.ContainerSpec.Mounts 0).Source}}'); IMG=$(docker inspect "$(task "$MARIA")" --format '{{.Image}}')
envs "$MARIA" > /root/lab/m.env; chmod 600 /root/lab/m.env
docker service scale "$MARIA"=0; sleep 5; docker ps -a --filter volume="$V" --format '{{.Names}} {{.Status}}'
docker volume create lab-copy
docker run --rm --network none -v "$V":/from:ro -v lab-copy:/to alpine sh -c 'tar -C /from --numeric-owner -cf - . | tar -C /to --numeric-owner -xpf -'
list() { docker run --rm --network none -v "$1":/v:ro alpine sh -c 'cd /v && find . -exec stat -c "%a %u:%g %s %n" {} \; | sort | sha256sum'; }
list "$V"; list lab-copy
docker run -d --name lab-maria --network none --env-file /root/lab/m.env -v lab-copy:/var/lib/mysql "$IMG"
sleep 20; docker exec lab-maria sh -c 'MYSQL_PWD="$MARIADB_ROOT_PASSWORD" mariadb -uroot -N -e "select table_schema, count(*) from information_schema.tables group by 1"'
docker logs lab-maria 2>&1 | grep -ciE 'error|corrupt'
docker service scale "$MARIA"=1; rm /root/lab/m.env
```

Expected: after scaling to 0 only stopped containers have the volume, or none; both sums are equal; MariaDB starts from the copy with the same tables and no error; the original starts again. Repeat `list` with a volume of `stack`.

**D14 — Dumps from the running databases.**

```bash
c=$(task "$PG")
docker exec "$c" sh -c 'pg_dump -Fc -U "$POSTGRES_USER" "$POSTGRES_DB"' > /root/lab/pg.dump; head -c 5 /root/lab/pg.dump; echo
docker exec "$c" sh -c 'psql -X -At -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "select count(*) from pg_database where not datistemplate" -c "select count(*) from pg_roles where rolcanlogin"'
m=$(task "$(svc my)"); docker exec "$m" sh -c 'MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysqldump --single-transaction --routines --triggers --events --no-tablespaces -uroot "$MYSQL_DATABASE"' | wc -c
r=$(task "$(svc red)"); docker inspect "$r" --format '{{len .Config.Cmd}} arguments'
g=$(task "$(svc mongo)"); docker inspect "$g" --format '{{.Config.Image}}'; docker exec "$g" sh -c 'command -v mongodump'
```

Expected: `PGDMP`, no password asked; two databases (`postgres` and the user's) and one login role; a MySQL dump that is not empty; Redis started with a password on its command line; `mongodump` in the image.

**D15 — What a Swarm container looks like to our judge.** Save the shape, without values:

```bash
docker inspect "$(task "$WEB")" | jq '.[0] | {Config: (.Config|del(.Env)), HostConfig, Mounts, Networks: (.NetworkSettings.Networks|map_values(keys))}' > /root/lab/swarm-inspect.json
```

Expected: nothing in `HostConfig` that `judgeContainer` would refuse, other than Swarm's own marks. The file becomes a test fixture after its ids are replaced.

**D16 — Memory.** `free -m; docker stats --no-stream --format '{{.Name}} {{.MemUsage}}'` before and with the ServerDock of D10 running for 5 minutes, and `grep VmRSS /proc/$(pgrep -f 'serverdock server')/status`. Expected: ServerDock at about 60 MB.

**D17 — Where a sign-in rule can hide.** In the panel edit `web`'s Traefik file by hand and add a `forwardAuth` and an `ipAllowList` middleware. Then put a middleware on the entry point `websecure` in the static file `/etc/dokploy/traefik/traefik.yml` and restart Traefik. For each of the three: is it in the records (`security`, `redirects`, other tables), in the labels, in the dynamic folder, in the static file, in Traefik's API (`/api/http/routers`, `/api/entrypoints`)? Write a table with yes or no. Expected: files and API show all, records and labels do not. The same on Coolify.

**D18 — The visitor's real address.** With the route file of D8 in place, from **another machine**, over IPv4 and over IPv6: `curl -sk --resolve web.lab.test:443:ADDRESS https://web.lab.test/ | grep xff`. Then with `-H 'X-Forwarded-For: 1.2.3.4'`. Then again with `forwardedHeaders.insecure: true`, and with `trustedIPs`, on the entry point in the static file. Expected: the other machine's address, one only. Note each case in which the bridge's own address or `1.2.3.4` stands there.

**D19 — Who has the proxy's address.** Note Traefik's address on `docker_gwbridge` (D7). Stop Traefik, start another Swarm app (`docker service create --name lab-other nginx:1.27-alpine`), start Traefik, list the addresses again: who has the old one now? Then from an old app with Docker's default rights, as root in the container, try to take Traefik's address on that bridge (`ip addr add`, else a raw socket or forged ARP; `NET_RAW` is there by default) and to call port 7081 with it. Write down whether an answer comes back. Expected: the address can be given to another container; the takeover is not known.

**D20 — The helper's rights.**

```bash
D=/etc/dokploy/traefik/dynamic
h() { docker run --rm --network none --read-only --cap-drop ALL --security-opt no-new-privileges -v "$D":/d"$1" alpine sh -c "$2"; }
h '' 'echo x > /d/.serverdock-t.tmp && sync && mv /d/.serverdock-t.tmp /d/serverdock-t.yml && rm /d/serverdock-t.yml && echo WRITE-OK'
h ':ro' 'wc -c < /d/acme.json; ls /d | wc -l'
```

Expected: `WRITE-OK`, and both numbers. If something is refused, find the one capability it needs (`--cap-add DAC_OVERRIDE` or another) and name exactly that.

**E1 — The nightly clean-up.** Find the switch in the panel and the column in the records (`q` of D4: tables whose columns are like `%leanup%`). Read the commands in the source of this version (`cleanupAll`). Switch it on; scale `code` (built from Git) to 0; stop `stack` with restart policy `no`; make one container that never starts (`docker create --name lab-never alpine true`). Run those commands by hand (expected: `docker container prune -f`, `docker image prune -af`, `docker builder prune -af`, `docker system prune -af`). Then scale `code` to 1 and start `stack`. Expected: `code` cannot start, `stack` and `lab-never` are gone, all named volumes are there. Try also whether the nightly run still happens with `dokploy-traefik` stopped, and with the switch off.

**E2 — A dump loads into a fresh database.** For Postgres, MySQL, Redis and MongoDB: start a fresh official image of the same major version with the same user, password and database name, load the dump of D14 into it with the command lines of plan 0057 D2, and compare the number of rows of each table. Expected: equal. Note each error word for word.

**E3 — Memory on small machines.** A 2 GB and a 1 GB machine: Dokploy idle, then ServerDock, then one test copy with Postgres. `MemAvailable` from `/proc/meminfo` at each point. Then let the copy grow without a limit until the kernel acts (`journalctl -k | grep -i 'killed process'`): whom did it end? Again with a limit on the copy. The same with Coolify. Expected: without a limit an old app can be the victim, with one it is the copy.

**E4 — Giving the ports back.** After D12: `dokploy` and `dokploy-postgres` to 0, ports changed, then all back in reverse order. Expected: the panel starts, its routes work, a deploy works.

**E5 — An app at 0 stays at 0.** With `web` at 0: update Dokploy, restart Docker, reboot. After each, the number of copies. Expected: 0 each time (D9 looks at a deploy only).

**E6 — The proxy on a second bridge.** `docker network connect bridge dokploy-traefik`, then D7 again. Expected, and seen: the proxy has no address on `docker_gwbridge` then, and calls from `172.17.0.2`; a ufw rule for `docker_gwbridge` alone is not enough. Dokploy keeps such extra networks when it makes its proxy new.

**E7 — Cloudflare's header.** From another machine, with the route file in place: `-H 'CF-Connecting-IP: 9.9.9.9'`. Add the header to what the lab listener prints. Expected: Traefik passes it on unchanged, and `xff` is the real caller. Seen: always passed on unchanged. So 0058's door believes it only when the last entry is one of Cloudflare's addresses, and then as a claim.

### Coolify

**C0 — Install and fill.**

```bash
curl -fsSL https://cdn.coollabs.io/coolify/install.sh -o /root/lab/coolify.sh
grep -nE 'LATEST_VERSION=\$1|AUTOUPDATE|ROOT_USER' /root/lab/coolify.sh
AUTOUPDATE=false bash /root/lab/coolify.sh 4.7.13
docker ps --format '{{.Names}}\t{{.Image}}\t{{.Ports}}'
```

Expected: containers `coolify`, `coolify-db`, `coolify-redis`, `coolify-sentinel`, `coolify-proxy-error-pages`, and `coolify-proxy` with 80, 443 TCP and UDP and 8080. Make: `web` (image nginx, domain `web.lab.test`, volume, variable `LAB_PLAIN=canary-plain`, and `LAB_LOCKED=canary-locked` marked "shown once"), `code` (Git with a Dockerfile), one service from a Compose text with a volume, one Postgres and one MariaDB, one scheduled task.

**C1 — Labels, names, volumes.** For each container `docker inspect NAME --format '{{json .Config.Labels}}' | jq -r 'to_entries[] | select(.key|startswith("coolify.")) | "\(.key)=\(.value)"'`, then `docker volume ls`. Expected: `coolify.managed=true`, type, name, project, environment; app containers `<uuid>-<time>`; database containers named by their uuid; volumes `postgres-data-<uuid>` (database), `<uuid>-<name>` (app), `<uuid>_<name>` (service).

**C2 — Locked variables are in the container.** `docker inspect NAME --format '{{range .Config.Env}}{{println .}}{{end}}' | grep -cx 'LAB_LOCKED=canary-locked'`. Expected: `1`.

**C3 — The records.**

```bash
q() { docker exec coolify-db psql -X -At -v ON_ERROR_STOP=1 -U coolify -d coolify -c "$1"; }
q 'select 1'
q "select table_name, column_name, data_type from information_schema.columns where table_schema='public' and table_name in ('projects','environments','applications','services','service_applications','service_databases','environment_variables','local_persistent_volumes','local_file_volumes','scheduled_tasks','scheduled_database_backups','s3_storages','servers') or table_name like 'standalone_%' order by 1,2" > /root/lab/coolify-columns.txt; wc -l /root/lab/coolify-columns.txt
q 'select count(*), max(batch) from migrations'
q "select key, left(value,4), length(value), is_shown_once from environment_variables where key like 'LAB_%'"
```

Expected: `1` without a password; the column list; a migration count; values that are encrypted (they begin with `eyJ`).

**C4 — Our route file.** As D7 and D8 with these differences: folder `/data/coolify/proxy/dynamic`, proxy container `coolify-proxy`, gateway of the network `coolify` (`docker network inspect coolify --format '{{(index .IPAM.Config 0).Gateway}}'`). **Not** the name `host.docker.internal`: it leads to the gateway of another network, where nobody listens. Entry points are called `http` and `https` (note the real names from `docker inspect coolify-proxy --format '{{json .Config.Cmd}}'`). Expected: the same results as D7 and D8.

**C5 — It survives.** After each: deploy `web`; change its domain and back; "Restart proxy"; save the proxy page; Coolify's own update; reboot. Expected: the same checksum, `SERVERDOCK-LAB`.

**C6 — Who starts the proxy again.**

```bash
docker update --restart=no coolify-proxy; docker stop coolify-proxy; sleep 180; docker ps --filter name=coolify-proxy --format '{{.Status}}'
docker start coolify-proxy; for c in coolify coolify-redis coolify-db; do docker update --restart=no "$c"; docker stop "$c"; done
docker stop coolify-proxy; sleep 300; docker ps --format '{{.Names}} {{.Status}}'; systemctl list-timers --all | grep -i coolify; crontab -l 2>/dev/null
```

Expected: with Coolify running the proxy comes back by itself (seen after 8 s, as a new container); with Coolify stopped it stays stopped, also after a reboot.

**C7 — Certificates and outside apps.** D10 with `/data/coolify/proxy/acme.json`. Then, with Coolify and its proxy stopped: `curl` from the host to the app's address on its own network. Expected: a valid pair; `200`, because it is a bridge network.

**C8 — Copies.** D13 with the MariaDB and the volume of the Compose service. Expected: the same.

### What a "no" changes

| If this is not as expected | Then |
|---|---|
| D2: no labels on older installs | the report says "Project not known"; names from the records |
| D3: references are not filled in, or values missing | variables of such apps are typed by the person; no decryption is added without a new plan |
| D4: a password is asked | the agent passes the password from the container's own secret file inside the same `exec`; security looks again |
| D4: no usable migration number | only the column comparison decides |
| D7: blocked by ufw | as designed: 0058 shows the one rule. Blocked without a firewall: 0058's listener has to change first |
| D8 or D9: the route loses or is removed | Switch on the same server is not built; moves go to a new server. Back to the ADR |
| D8: a new certificate order | the router names the old resolver instead of `tls: {}` |
| D10: not automatic later | the finish says "renew by hand", and is not released like that |
| D11: not reachable after stop or reboot | "Runs outside" is not offered for Swarm apps; the finish says before anything changes that this domain will stop |
| D12: gap over 15 s, or Traefik comes back | the finish's order and its words change |
| D13: MariaDB does not start | it stays outside, and the guide shows a dump by hand |
| D15: more differences | each is judged by name; unknown is refused |
| D17: a rule that no source shows | every host then needs the person's word before a switch (0058 D4) |
| D18: visitors appear with the bridge's address | such an address counts as "not known": no ban and no address rule is built on it, and the page says so for apps with such a rule |
| D19: the takeover works | requests through 0058's door are a claim, never proof. The takeover on purpose was not tested, so 0058 is built as if it works (0058 D1) |
| D20: a capability is needed | exactly that one is added and pinned; more than one goes back to security |
| E1: images stay after the clean-up | the refusal of D8 becomes a warning |
| E2: a dump does not load | that engine goes the volume way |
| E4: the panel does not come back | "Give the ports back" is not offered; the finish page says so before anything changes |
| E5: a copy comes back by itself | 0058's look at the old side has to run after a restart too, not only daily |
| E6: no address on the bridge | the door uses the bridge the proxy does have, or the switch is refused with the reason |

### What B0 showed

| Part of this plan | Seen | Effect |
|---|---|---|
| Both listen addresses (D2) | `--listen` alone stops ServerDock | D2: one word sets both |
| Labels (D5) | in the container part only; none on older installs until a deploy | D5: names from the records |
| Address on `docker_gwbridge` (D5) | under the full container id | D5 |
| Records (D6) | readable without a password; table `redirect`; much in plain text | D6 |
| Values in Docker (D6) | complete, references filled in; build arguments only in the image's history | as planned |
| Hidden sign-in rules (D7) | in files and static settings only | D7: files, static settings, and the old route is asked |
| Old proxy's settings (D5) | every old app reads them, with hashes | D5: said in the report |
| Nightly clean-up (D8) | Git app and Compose app lost, volumes kept | D8: off before the first stop, given back at the end |
| Coolify's "Stop" (D8) | removes containers, can lead to a deleted volume | D8: only through Docker |
| Judge (D10) | also `Isolation: default` | D10 |
| Volume copies, MariaDB (D11) | equal, start, 500 rows | as planned |
| Dumps (D11) | all load; Redis not with `appendonly yes` | D11: Dokploy's own command, else the volume; 0057 |
| Memory (D1, D8) | ServerDock 63.5 MB beside Dokploy. On 1 GB the kernel ended the copy that grew, not the old app; tried on Coolify, without running apps | limits stay |

### Not tested

These are assumptions. Nobody has seen them work. None is needed to build; **all but the last three are needed before the release**, on a real rented machine (S13).

| Not tested | What this plan assumes | If wrong |
|---|---|---|
| Swarm services with VIPs, which every normal Dokploy uses; the lab ran with `dnsrr` | the address on `docker_gwbridge` belongs to the container, whatever the service's mode | the report is right all the same; 0058's "Runs outside" is hit |
| cgroup v2, which all four supported current systems use | the same fields in a container's settings; limits work | the judge refuses more than it should: a refused app, no wrong one |
| A real reboot of a whole machine | as a restart of the lab's container | the way back at the start (D11) is tried again there |
| A real machine's firewall | port 8443 needs the provider's rule | words in the installer |
| IPv6 | the report ignores it | a person who opens the test link over IPv6 is refused by the address rule: the safe side |
| ServerDock and a test copy beside Dokploy on 2 GB and 1 GB | the numbers of D8 decide | refused or accepted wrongly; the limit still protects the old app |
| arm64 | nothing special | no release for arm64 of this feature |
| Coolify's own update; an app at 0 on Coolify | Coolify's reader comes later (B7) | B7 |
| A running Nixpacks app | "Needs you" in any case | none |

## Steps

| Step | Content | Done when |
|---|---|---|
| S0 | B0, Dokploy and Coolify | **done**: research 11 |
| S1 (M) | `DATA/front`, listeners, no certificate automation as a guest, domain state, reserved ports, `doctor` with the list of D3, SEC6 for guests; **the function for the listeners of now** | config tests for both; **443 taken by another program: a guest starts, also with only one of the two flags in `server.env`; `--https-listen :443` given on purpose stays `:443`**; health check, certificate check and expected ports follow a change without a restart; odd content of the file; a guest with ten domains sends nothing to a test authority; **a state from before and after a finish restored: the listeners do not change** |
| S2 (M) | installer: recognise, ask, `--beside`, checks, words, tunnel first | install end-to-end on a machine with a stand-in for Dokploy: before and after are the same; `--beside` with an older version is refused |
| S3 (M) | Swarm reads, `old_look` with the proxy's files, `movein` tables, `movein.look` | fixtures from D2, D15 and D17, one without any label; the address by full id; a rule on the entry point; **one fixture for each other lock: `ClientIP`, `Header`, `clientAuth` on the router and as the default, an entry point of its own**; the sentences about who can read the settings; no variable value, user name or hash in the answer; a file that cannot be parsed gives "not known" |
| S4 (M) | first, on a throwaway Dokploy: the columns of `redirect`, of the settings table with `enableDockerCleanup`, and of `mysql`, `mariadb`, `mongo`, `redis`, which research 11 does not list. Then `old_records`, versions, hashes, the clean-up's switch, forgetting | sentinel test, with the columns that stand in plain text; an own entry point and a domain switched off give `otherLock`; unknown column refused; a write is refused by Postgres; a planted function in `public` is not called |
| S5 (S) | verdicts, groups, host name links, room | table tests; each rule in one source only gives a sign-in or "not known"; no source shows a rule and the old route says 401: "not known"; `otherLock`, a failed handshake, no answer: "not known"; 200 never gives "open" |
| S6a (M) | judge option for Swarm, `old_values`, id and time compared | adoption's tests unchanged; `Isolation` `default` passes here only, `hyperv` and others never; a container under cgroup v2 as a second fixture; an app replaced since the look is refused |
| S6b (M) | making services, host names, networks (pure function), choices; the internal function for databases | a group is made, nothing started; a table test for each engine, version and odd name; `databases.create` unchanged |
| S7 (M) | **first the "kept: needed for Go back" of the Docker page, before the first real stop.** `old_scale`, read-only copy, dump way, clean-up refusal and evening look, durable marks, `returning` | the Docker page's preview and removal leave everything a move recorded; the clean-up turned on in the afternoon gives an alert before 23:50; kill at every state, also with Docker down at the start: the old app runs again; an app that a person stopped stays stopped; image gone gives the sentence; the clean-up's line: "leave it off" with one of two groups back, "turn it on again" with the last; Redis with a file of settings, with `appendonly yes`, with a memory policy: the volume way, stopped while copied, the settings kept |
| S8 (M) | test values, limits, deploy, link in the order of D13, end job, stop and delete | the port never answers before the rule is confirmed; closed at its end; other addresses refused; a copy that grows is stopped, the old app is not |
| S9 (M) | pages: start, check, choose, copy, banner | states and words of this plan |
| S10 (M) | move-only agent, root's file, words of consent, 14 days | every other operation refused (list pinned); ended by time in the middle of a stream; the panel cannot make it longer |
| S11 (S) | guide, pictures, `install.md`, `architecture.md`, `security.md`, `features.md`, API docs, addition to ADR 0055 | the site builds, the links work |
| S12 (M) | data from another server (D15), after S7, S10 and 0058's W3b | two machines; link cut and panel killed in the middle of a copy: the old app is back within 10 minutes |
| S13 (S), before the release | a real rented machine: normal Dokploy with VIPs, cgroup v2, a real reboot in the middle of a pause, the provider's firewall, IPv6, 2 GB and 1 GB | the table "Not tested" is filled in, in research 11 |

**What can be built side by side**

| Wave | Steps | Why |
|---|---|---|
| 1, now | S1, S2, S3, S5, S6a, S10 | each has its own files. S5 is pure Go on the types of S3, so these types are written first. S2 needs only the file's name and word from S1. S3 and S10 agree on the list of `old_*` ops. S10 starts once ADR 0055 says what is worse with the agent (D4) |
| 2 | S4 (tables of S3) | |
| 3 | S6b (S3, S5, S6a, and plan 0053), then S7 (S6b, S4, plan 0052, and 0057 L1 to L3; Redis and MongoDB by dump also L3b), then S8 | one after the other |
| with 3 | S9, page by page | |
| last | S11, S12, S13 | |

Tests use names under `example.com`: `domains.add` refuses `.test`.

## Test plan

- **Unit:** kinds of port holders; `front` with and without flags; config without automation; report and record decoding (fuzz); columns known, missing, of another type; verdict table; host name replacement (whole names only); name clashes; room; every action refused to members, tokens and AI clients; no `*` and no value column in the SQL (a test reads the text).
- **Real Docker in CI:** a one-node Swarm with a stand-in panel (a Postgres with D4's columns, a Traefik, labelled services). Look, read, make, pause, copy, test, stop. Kill ServerDock at each state. A full disk. A volume with odd owners and links.
- **Real Dokploy, on a test machine by hand or nightly:** the exit scenario of plan 0048: a Git app, a Compose app, Postgres, MariaDB and a volume; copy and test each.
- **Browser:** every page and state, 320 px, 200% text, dark mode, axe. A page never holds a planted secret (searched in all network answers).
- **1 GB server:** guest install beside a small Dokploy is refused or accepted by the memory rule, with honest numbers. On 2 GB: one group at a time.
- **Upgrade:** v0.3 to this version changes no listener.

## Guide

`docs/guides/moving-from-dokploy.md`: before you start (snapshot, room, port 8443); installing beside Dokploy; the check and what reading the records means; what needs you; copy and test, with the warning about real values. Plan 0058 adds switching, finishing and going back. Pictures, `site/src/data/guides.ts`, a Guide link on every page of the move. `docs/install.md` gets a short part "Ports 80 and 443 are taken".

## Reviews required

`reviewer` (plan and every group of steps); `security` (S1 to S8, S10, S12); `systems` (S1, S6b, S7, S10, S12); `footprint` (S1, S9, agent size); `accessibility` (S9).

## Only a person can test

- A real domain with a real certificate, and its renewal weeks later.
- A real Dokploy that has been used and updated for months.
- Real Git connections, private registries, mail and payment values.
- A provider's firewall, and whether the words are understood by somebody who has never used SSH.

## Review changes

| Review change | Where solved |
|---|---|
| systems 1: the nightly clean-up | D8; refusal in D11's jobs and 0058 D4; failure modes; E1; S7 |
| systems 2: `front` comes back wrong with a restore | D2 (`DATA/front`); S1 |
| systems 3: the managed database cannot be made like that | D10 step 6, D11; S6b |
| systems 4: a test copy can kill the live app | D8, memory; E3; S8 |
| systems 5: no mark of our own stop | D9 (`policy_touched`, `stop_touched`, `returning`), D11; S7 |
| systems 6: no step copies data from another server | D15; S12 |
| systems, experiments E1 to E7 and D12 corrected | B0 |
| systems should 1 to 5 | D14; D12 (end job); D6 (only commands and hashes sealed); D1; S6a and S6b |
| systems, the gap of plan 0053 | Out of scope; D1; roadmap |
| security R1: the cookie risk on a guest | D3, "Opening the panel"; threat 12; S1, S2 |
| security R2: bounds of `moving-out` | D4; threat 10; S10 |
| security R3: rules only in the proxy's files | D5, D7; D17; S3, S5 |
| security R4: order of the test link | D13; S8 |
| security should 1 to 5 | D6 (`search_path`; secrets in commands); D10 step 7; D11; D2 |
| security, experiments D17 to D20 | B0 |
| security on revision 3, R1: locks that are no middleware | D5 (`otherLock`), D6 (`domain`), D7; S3, S4, S5; 0058 D3, D4, D8 |
| security on revision 3, optional 1 and 2 | D5, who can read the settings; D7, how the old route is asked |
| systems on revision 3, 1: the clean-up turned on again | D8, "It is watched"; S7 |
| systems on revision 3, 2: our own Docker page | D8, "kept: needed for Go back"; S7 |
| systems on revision 3, 3: defaults of the flags, copies of the address | D2; S1 |
| systems on revision 3, 4: Redis | D11; S7 |
| systems on revision 3, optional 2 | D2; S2 |

No further look at the plan is needed; the reviews of the code stay.

**Where two changes met,** the simpler safe form was taken:

- Systems wants the names of the middlewares, security only their kinds. Only the kinds leave the helper.
- Systems allows "within a day after" for the end of a test, security wants the port gone at the end. One job queued for that time does both; there is no timer.
- Security's rule for `guest.env` moved to `DATA/front`, because systems removed `guest.env`.

## Questions for the maintainer

1. **Leave out the API key?** ADR 0055 calls it "the other way", and the mock shows it. Recommendation: **yes, leave it out** (D4). For another server the agent is needed for the data anyway. Both reviews call this safe to build on now. ADR 0055 needs its line, with what is worse about the agent (D4), before S10.

## As built up to S4, where it differs

- Records are read from Dokploy v0.32.1 only (newest migration 1798194426675). The fixed SQL goes to `psql` on its standard input: it is too long for one argument.
- The agent turns login passwords into hashes, so no password leaves it.
- The activity entry of `movein.read_records` names the action and "this server", not the panel's version and tables.
- `movein.get` shows the saved look again without looking.
- The look reads the old proxy's files through a helper container that is never started.
- Volume sizes and the memory an app uses are not read yet.
