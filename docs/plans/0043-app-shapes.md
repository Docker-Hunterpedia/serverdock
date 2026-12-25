# Plan 0043 — App shapes: processes and replicas, the release step, static sites, TCP/UDP ports and database access, IPv6

**Status:** APPROVED after two review rounds (reviewer, security, systems). The reviews of each diff are still to come. **Author:** AI (planner) · **Date:** 2026-12-23

**Builds on:** plan 0037 (commands around a deploy) and plans [0039](0039-environments-and-members.md) to [0042](0042-volume-backups-and-databases.md). **Migration:** `0027_app_shapes.sql`. [Plan 0044](0044-config-file-adopt-up-and-templates.md) (0028) follows; what both share is fixed in "The seam with plan 0044".

The sizes and memory figures below were estimates. **Measured on the merged state of plans 0043 and 0044 (226faacb, 2026-12-25), against the state pushed before it:**

| What | Before | After | Limit |
|---|---|---|---|
| Server binary, `gzip -9` | 23.87 MB | 24.80 MB | 25.5 MB |
| Slim agent, `gzip -9` | 4.17 MB | 4.20 MB | 4.25 MB |
| Panel JavaScript, total / first load | 460.5 / 44.7 KB | 514.0 / 44.8 KB | 519 KB |
| Server at idle, difference (one pair, on a busy machine) | | +1.9 MB, 1.8 MB of it mapped program pages; no CPU tick in 60 s | |
| Slim agent at idle | 14.9 MB | 14.9 MB | 20 / 25 MB |
| Forwarder with no port / 50 quiet ports | | 0 / 50 goroutines, no visible memory | |
| One idle connection: TCP, TCP with TLS, UDP client | | 19.9 KB, 33.6 KB, 10.6 KB | |
| One static site in the proxy's configuration | | 278 bytes (an app's: 254) | |

The bench of CI (scenarios 2 and 4) gives the absolute memory figures; they are recorded in `docs/architecture.md`.

## Goal

| Track | Roadmap line (Phase 2) |
|---|---|
| A | "Web + worker processes from one repo; replicas on one server" |
| B | "Release phase semantics for migrations (a command before a deploy is built, plan 0037)" |
| C | "Static sites served by Caddy" |
| D | "TCP/UDP exposure; external DB access with TLS + IP allowlist" |
| E | "IPv6 for container networks" |

## Out of scope

| Left out | Why |
|---|---|
| Replicas on several servers, autoscaling, scaling without a deploy | Phase 5, or a second way to create containers with its own crash rules |
| Sticky sessions, weights, active health checks by the proxy | Each needs state or a timer. An app with sessions in memory stays at one replica; the page says so |
| A process with its own image, variables, volumes, domain or DNS name | That is another service |
| `tcp` and `http` checks for extra processes | "Still running" covers a worker; an image can bring its own Docker check |
| **Stopping the app for an incompatible migration** | The hardest crash order of the first draft, and not asked for. It stays open in `features.md`. The way that exists: maintenance page, then a stop-first deploy; the guide shows it |
| Automatic undo of a migration, automatic backup before a release | ServerDock can't know what a migration did (question 2) |
| Static sites and TCP/UDP ports on enrolled servers | Files and listeners there need their own review. Processes, replicas and the release step do work there |
| Spreading TCP connections over replicas | One target is enough for the line; the form says which |
| Ports below 1024, port ranges, PROXY protocol, SNI routing, client certificates | Not asked for. The container sees the gateway's address as the client |
| IPv6 on project networks, turning IPv6 on by itself, servers with IPv6 only | Project networks are internal. "v6-only agents" in `features.md` stays open |

## Where each must-fix finding went

R = reviewer, S = security, Y = systems.

| Finding | Section |
|---|---|
| R1 the switch checks one container | A, "A deploy"; owner `switch.go` |
| R2, Y5 kept logs overwrite each other | A, "Which log is kept" |
| R3, Y5 alerts | A, "State and alerts" |
| R4, Y5, Y10 owners and order | "Tracks and files" |
| R5 what 0044 gets | "The seam with plan 0044" |
| Reviewer, false sentence on replaced deploys | "The deploy queue" |
| S1, Y6 sessions that outlive a change | D, "Applying a change" |
| S2 another container poses as the database | D, "Raw sockets" |
| S3 allowlist | D, "Who may connect" |
| S4, S5 attack limits, traces, shared process | D, "Limits" |
| S6 weakening an opened database | D, "While access is open" |
| S7 two policies in one action, reads for MCP | Actions |
| S8 past logins and protection | D, "Ports of an app" |
| S9, Y6 a stale forward reaches another app | D, "Applying a change" |
| S10 state restore | D, "After a state restore" |
| S11, Y8 IPv6 | E |
| S12, Y9 tar limits, power cut, label | C, "Publishing" |
| S13, Y1, Y2, Y3 the stopped release | **cut**; Out of scope |
| Y4 a retry skips the migration for another image | B, rule 4 |
| Y7 pools stop an enrolled server | A, "Load balancing" |

## A. Processes and replicas

**One idea: a deploy has several containers.** Today it has one. There is still one service, one build, one snapshot and one commit point.

- The **main process** is today's service. It alone receives visitors and has the service's DNS name.
- **Extra processes** share its image, variables, config files and mounts. Each has its own command, limits and replicas.
- One service per process was rejected: copied secrets, a webhook for several services, a group rollback, and a crash between two commits.

```json
{ "replicas": 2,
  "processes": [
    { "name": "worker", "command": ["node", "worker.js"], "replicas": 1,
      "memory_mb": 256, "cpus_milli": 500,
      "health": { "kind": "running", "timeout_s": 60, "passes": 3 } } ] }
```

`name`: `^[a-z][a-z0-9-]{0,19}$`, not `web`. `health.kind` of an extra process is `running`, or `container` (Docker's own check of the image) once plan 0044 has built that kind.

### Limits

| Rule | Value |
|---|---|
| Replicas per process; extra processes; containers per service | 10; 5; 20 |
| Containers per project, once a service wants more than one | 80, so two versions of 20 still fit the project network's 125 addresses |
| Containers per server, once a service wants more than one | 150 of 190 static addresses |
| Managed database, or its pooler | 1 container |
| A writable mount | 1 replica of each process |
| Enrolled server without `instances/1` | refused, `server_agent_old` |

They are checked when saved, when queued and at the `check` stage. An install above 80 or 150 with single containers keeps working. When the memory limits add up to more than the server has, the form warns; blue-green needs that sum twice.

### A deploy

| Stage | Change |
|---|---|
| `check` | reserves all addresses in one transaction, or none |
| `start`, `health` | starts all; one loop asks every container that has not passed, once a second, up to the longest `timeout_s`. **All must pass** |
| `switch` | **every** container is inspected again, workers too, before any route changes. One that died after its check fails the deploy |
| `commit` | once |
| failure before the commit | candidates are **always looked up by label**, not only by a known id, and removed in parallel. A lost create answer today leaves one behind (`rundeploy.go:1656`) |
| `stop_old` | all old containers, up to five at a time, each with its grace |

- **Stop-first starts the old version again only when no candidate is left**, otherwise `leaveKept` as today. `gateOld` then checks every old container, not one address.
- 0042's rule "Two servers never share a volume" holds: its hook in `startOld` and `startStopped` is asked **once per service, before the first container starts**. This plan adds containers behind it and never beside it.
- **Blue-green overlaps for every process.** A worker that must never run twice needs stop-first; the form says so.
- **Restart** goes one container at a time and waits for each.
- **Rollback** takes the old image and variables with today's processes and replicas, as with today's command.
- A changed setting works from the next deploy: "Saved. Redeploy to use it."

### Names and addresses

- Container 1 keeps today's name; container *k* ≥ 2 ends in `-i<k>`. An older agent refuses that name (`agentops/handlers.go`), hence `instances/1`. A container of an extra process carries one label more, `io.serverdock.process` with the process's name; images may not set it.
- `deploys.ip` stays container 1's address, so its readers work. All addresses are in `deploy_instances`.

### Load balancing

- `proxy_apply` gets `pools` (address lists) and `pool` (an index) on a route or domain. `upstream` stays the first running container. A service with one container sends neither.
- The agent takes the next address from an atomic counter in the table it swaps already. **No Caddy load, no timer.**
- **A pool never blocks a server.** The agent leaves out members that are not running and still refuses addresses outside the static range. Today one upstream that isn't running refuses the whole request on an enrolled server (`proxyapply.go:222-231`, `remote.go:217`). The hub strips `pools` for an agent without `instances/1`, next to `withoutRules`, because arguments are decoded strictly.
- An older agent that starts from `proxy-state.json` ignores `pools` and uses the first address, so the file's version stays.
- **Accepted:** a replica that runs but doesn't answer keeps getting requests until it stops.
- **Size:** the largest `proxy_apply` was calculated at 47 to 49 KB (0040); this adds at most 7.4 KB. 0040's test is extended, with the larger of the live and saved replica counts, and a save that wouldn't fit is refused.

### Which log is kept

There is one log file per deploy, and the last container removed wins (`deploylog.go:247`). New rule: **after a failure, the log of the container that failed; otherwise container 1's.** The header names the container. The rule is one function used by its three callers (`switch.go:691`, `reconcileactions.go:161`, `rundeploy.go:1826`).

### State and alerts

- A service is **Running** only when all its containers run, otherwise "2 of 3 running".
- **An alert is decided from the state of the whole service, not from one event.** Today any container that reports `running` clears it (`alerts.go:745`). It clears when all run. "Service stopped" is raised when no main replica runs; otherwise "1 of 3 containers of shop/web stopped".
- **Memory and CPU:** the sum over containers is compared with the **sum of their limits**, not with one container's (`alerts.go:793-835`). Without a limit on every container, the server's size counts, as today. One hot worker is not seen on its own; an out-of-memory kill still raises its alert.

### What becomes "per container"

| File | Today | Then |
|---|---|---|
| `switch.go` | one address in the override, one inspect | all |
| `resync.go` | one running container means the service is up | each stopped container of the live deploy is started. A missing one is shown, not made again |
| `reconcileactions.go:229` | the first that can't start ends the loop | goes on with the others, then reports |
| `restart.go`, `restartcheck.go`, `stopfirst.go` | one address | all |
| `livelogs.go`, `runtimeaction.go` | the first running one; at most 3, a name without suffix | the one asked for, default container 1; 40 and the new name |
| `alloc.go` | one address | n, in one transaction |
| `metricsaction.go` | one limit | the sum |

## B. The release step

The command before a deploy becomes the release step: **"Before the new version starts (migrations)"**. The API name stays.

1. It runs in the **new** image with the new variables, **once per deploy**, for all processes together.
2. If it fails, the deploy stops. The old version serves on and no visitor sees the new one.
3. **A failed command may have changed the database already.** ServerDock says so.
4. **After the command has started, any failure of the deploy is final: no automatic retry.** Today a retry pulls the tag again (`rundeploy.go:837`, `:867`) and could migrate with one image and start another. Failures before it are retried as today.
5. If ServerDock stops meanwhile, the deploy fails as interrupted and the next one runs the command again. So it must be safe to run twice. Migration tools are.
6. **Two commands never overlap.** Today `endLeftovers` looks only for rows that say `running` and ignores a failed stop (`tasks.go:480-502`), while the boot marks such a row cancelled and ends the container separately (`cron.go:639-647`). New: before the command, `endLeftovers` lists this service's task containers by label and ends those of deploy commands, **whatever their row says**; the kind comes from the row, and a container without a row counts too. If the list fails, or one isn't confirmed gone, the deploy fails before its command starts.

| Strategy | During the command | The migration must |
|---|---|---|
| Blue-green | the old version serves, then both run for a moment | work with old **and** new code: add first, remove in a later release |
| Stop-first | the old version serves until it is stopped | work with the old code until then |

**Rollback warns, never blocks.** `deploys.release_ran` is written before the command's container starts. A target gets the warning when a later deploy has it: "2 releases after #41 ran a command that may have changed the database. A rollback doesn't undo that. Version #41 must work with the database as it is now." `services.versions` carries `schema_ahead`, `services.rollback` returns the text, and the CLI prints it before it asks. One-off commands and cron jobs are not counted; the guide says so.

## C. Static sites

**A service whose deploy ends in files instead of a container.** `static` is set at creation and can't be added or removed later; `dir` and `spa` can change.

```json
{ "static": { "dir": "/usr/share/nginx/html", "spa": true } }
```

| Source | `dir` is |
|---|---|
| A repository with a Dockerfile, or an image | a folder in the image; `/` is refused |
| A folder of a repository, without a Dockerfile (**only if C1 passes**) | a folder in the repository |

For the last one ServerDock uses its own constant Dockerfile: `FROM scratch`, `COPY --from=src / /site/`. The repository folder is the named context `src`, since BuildKit takes the Dockerfile from the repository when the main context is a Git address [1][2]. The two-line file is written into the builder by a fixed command without user text. **C1 proves this first, once for this plan and 0044.** If it fails, both refuse the folder by name and ask for a Dockerfile. There are no framework presets.

### C1: proven / not proven

Run on BuildKit `moby/buildkit:v0.34.2-rootless` (the pinned digest), Docker 29.10.1 and `docker:25-dind`, amd64, 2026-12-23. The proof is `internal/build/static_integration_test.go` (`go test -tags integration -run StaticSource ./internal/build`; in CI with the other integration tests, about 35 s, needs no internet but the two images).

**Verdict: the folder and the file work (a, c). b holds except for argument lists.**

**Not proven, and it is so for today's Dockerfile builds too:** BuildKit hands the token to git as `-c http.<url>.extraheader=Authorization: basic <base64>`. While a fetch runs, **every user of the server can read it** in the process list (checked once as `nobody` on the host). A repository's RUN steps can't see those processes (own PID namespace), though they can mount the secret (G18). Smallest ways on, for `security` to choose:

1. Accept it and write it into `docs/security.md`: the exposure lasts one fetch; GitHub App tokens are read-only, for one repository, for one hour; stored tokens are not.
2. Fetch ourselves in the builder, with `GIT_CONFIG_COUNT=1`, `GIT_CONFIG_KEY_0=http.http(s)://<authority>/.extraheader` and `GIT_CONFIG_VALUE_0=Authorization: basic …` in the exec environment, and give BuildKit the checkout as a local context. **Proven:** that fetch and checkout leave the header in no argument list and no file. **Not proven:** building from the checkout (`.git` left out, links). It changes ADR 0021 ("no checkout").

**The call** (argv for the builder's exec; the credential as `build.Request.Env()` makes it):

```
sh -c "mkdir -p /tmp/sd-src && printf '%s' '<constant Dockerfile>' > /tmp/sd-src/Dockerfile"

buildctl --addr unix:///run/user/1000/buildkit/buildkitd.sock build --progress plain
  --frontend dockerfile.v0
  --local dockerfile=/tmp/sd-src --local context=/tmp/sd-src
  --opt context:src=<https URL>.git#<commit or branch>[:<folder>]
  --output type=tar            (the image: type=docker,name=<tag>)
  --secret id=GIT_AUTH_HEADER.<host[:port] as in the URL>,env=SD_GIT_AUTH_HEADER
```

| Use | Dockerfile (constant) | Extra |
|---|---|---|
| Folder (0043) | `FROM scratch` / `COPY --from=src / /site/` | |
| One file (0044) | `FROM scratch` / `ARG CONFIG_GLOB` / `COPY --from=src ["${CONFIG_GLOB}", "/out/"]` | `--opt build-arg:CONFIG_GLOB=<path, last character in brackets>` |

**For 0044 A1:** `serverdock.toml` is passed as `serverdock.tom[l]`; the path must pass `ValidPath` and end in a letter or digit. The results are told apart:

| In the repository | Result |
|---|---|
| A regular file, or a link to one inside the repository | exit 0, one regular entry `out/<name>` |
| Nothing there (the file or its folder) | exit 0, **no entry** |
| A link that leads out of the repository (file or folder on the way), or a `../` path | exit not 0 |
| A folder | exit 0, its content, not one entry `out/<name>`: refuse |

Without the brackets a missing file and a link that leads out give the same error. BuildKit does not bound the tar: the reader stops at 64 KiB. A pinned commit works.

**Folder names** (BuildKit alone, without `ValidPath`): a leading `-`, spaces, `#` and `:` name exactly that folder. `..` and `site/../..` give the repository's root, never anything above it. A link used as the folder, to inside or outside, is refused ("contains non-directory"), as are a missing folder and a file. `ValidPath` stays in front: it refuses the `-`, space, `#`, `:` and `..` cases. Links **inside** the folder arrive as links, absolute targets included: C2 skips them, as planned. `.git` is not in the output.

**Token, proven absent from:** build logs, tar and image output, image config, history and layers, provenance (`mode=max` on an OCI output; these calls ask for none), BuildKit's history records, the builder's log and its state volume. A wrong token fails on a commit not yet held, and on a branch.

**Limit to know:** BuildKit serves a **pinned commit it already holds without asking the server again**, so a wrong or withdrawn token still gets it from the shared cache (`--no-cache` does not change that). A branch is looked up with the token.

**The never-started container** (Docker 29.10.1 and 25): a `FROM scratch` image has no command and create refuses that ("no command specified"), so `POST /containers/create` gets `{"Image": …, "Cmd": ["/serverdock-never-started"], "HostConfig": {"NetworkMode": "none"}, "Labels": …}`. `GET /containers/{id}/archive?path=/site` returns the tar (entries `site/…`), the state stays `created`, then `DELETE /containers/{id}?v=1`. The test goes through `docker create`, `docker cp` and `docker rm`, which call these.

**Not tested:** https (the test server is plain http), submodules, Git LFS, a `.dockerignore` in the repository.

### Publishing

New ops, local-only: `site_put {service, deploy, image_id, dir}`, `site_remove`, `site_list`.

1. A **never-started** helper container is made from the image: network none, its own create check in `internal/policy` after the pattern of `CheckRestoreTest`, and exactly three labels: `serverdock.managed`, `serverdock.instance`, `serverdock.site`. `dir` is read as plain tar with 0042's archive reader and its rules.
2. One `site_put` runs at a time. At its start and before each `site_put` the agent removes leftover helpers: **only containers with exactly these three `serverdock.*` labels, this install's instance id among them, that were never started** (the rule of `restoreTestLabels`, `restoretest.go:145`). A container that isn't ours can inherit the label from its image, and another install may use the same Docker. An image that carries `serverdock.*` labels itself is refused, as today. None of the three is a service label, so the resync never starts one. The Docker view shows the helper as ServerDock's own.
3. Files go to `DATA/sites/s<service>/tmp-<random>/` through `os.Root`, 0644 and 0755. Links and special files are skipped and counted; the deploy page warns.
4. **Limits count every tar entry, directories and skipped ones too:** 50,000 entries, 1 GiB read, depth 32, path 1,024 bytes. Free space **and free inodes** are checked before and during the work.
5. **Files and folders are synced to disk, then renamed** to `d<deploy>`, and the parent is synced. So "it exists" means "it is whole", also after a power cut.
6. **Disk at worst: 2 GiB for one site while it publishes** (the live and the new folder, 1 GiB each), 1 GiB at rest.

**Stages:** `pull` → `check` → (`before_deploy`) → `extract` → `health` (index.html is there) → `switch` → `commit` → `stop_old`, which removes the older folders once the proxy has confirmed (a download that is open keeps its file). A rollback unpacks its version again from the image.

### Serving

- GET and HEAD through `os.Root`, `index.html` for folders, ranges, ETag, `nosniff`, `no-cache` for HTML, `Cache-Control: private` when the site has logins. Never a listing, never a name that begins with a dot except `/.well-known/`.
- **SPA:** an unknown path without an extension gets `index.html`; otherwise `404.html` or a plain 404.
- Logins, site rules, 0040's guard and domains run in front, as for every app. The switch is the same table swap.
- The state is **"Published"**, never "Running". Restart, one-off commands, cron jobs, processes, volumes, ports, live output and metrics are refused or hidden: "A static site has no container."
- The resync checks the live folder and publishes it again from the image when it is missing.

## D. Public ports and database access

**A small forwarder in the agent** (`internal/agent/forward`), not a port published by Docker: policy refuses those, and they bypass `ufw` [3]. Caddy's layer-4 module is a third-party plugin, which 0040 rules out.

- Ports 1024 to 65535, never ServerDock's own, never one that a service or another forward has. 50 forwards, 200 ranges in all. From 32768 to 60999 the form warns that outgoing connections use these ports too.
- Traffic goes to **the first running main container**; the form says so. When that one dies, the port moves to another replica at the next container event.
- **A restart or update of ServerDock cuts every forwarded connection**, because the local agent is the same process. Ports stay closed until the first container list is read. A port that another program holds stays closed until "Try again". The form and the guide say all three.
- `TestNoTCPControlListener` changes to "no UDP socket unless a UDP forward exists".
- **As built (D2):** the SSH ports are read from `sshd_config` and what it includes, 22 when it names none. The app side is `internal/agent/forward/ports`, apart from `agentops` so that the slim agent links no forwarder.
- **A target is swapped in place.** Before `proxy_apply` only what is gone or has no target is closed; the old target stays while its container runs, and the list after it moves the port with no closed moment. A port stays on the copy it goes to while that copy runs. **Every deploy cuts the open connections of the port.**
- **One `ports_apply` inside an apply of the routes has 5 seconds**; the confirmation before a container is stopped keeps the caller's time.
- **While a change is unconfirmed** it is sent again with a back-off (5 s to 5 min; no timer otherwise), `ports.list` shows what the agent enforces, and a close or a narrowing raises a loud alert. A port that could not be opened is a line of Needs attention.
- **The agent applies closures and narrowing before it asks Docker**, with the targets and refused ranges it last checked. A bad entry gets its own result. The whole project pool is refused, also for networks made later, and the list is sent again after a project network is made.
- **A held port is held for everybody:** `ports.set` says "confirm it first". A token that opens or widens a port raises a notice each time. The refusal alert is quiet.

### Ports of an app

- `ports.set` refuses managed databases, poolers and static sites.
- **It refuses the service's web port over TCP**, because a forward would pass logins, maintenance, the guard and forged `X-Forwarded-*` headers straight to the app. **"Web port" means the saved and the live deploy's container port**, while the service has a public port or a domain. Routes use the live one (`routes.go:794`), so a saved but undeployed change must not free it. The reverse is refused too: a domain, a public port or a new container port that would make a forwarded port the web port. A plain TCP server without either can be forwarded.
- **Checked again when the hub builds the list**, because a deploy or a rollback can change the live port: a TCP forward to a port that a route of that service uses is withheld and shown as closed, with the reason. During a switch the ports of both versions count.
- **Open to everyone needs `public: true`.** An empty list without it is refused, and so is `0.0.0.0/0` or `::/0` in a list.

### Raw sockets

All apps share one bridge. `enable_icc=false` filters IP, not ARP, and Docker gives containers `NET_RAW`, so a hostile app could pose as the database towards the agent. This follows from the design; nobody has tested it.

- **Every app, task and database container is created with `CapDrop: ["NET_RAW"]`**, in 43-S, with or without the forwarder. Both policy checks accept exactly that list. It is sent only to agents with `noraw/1`; without it the request is what it is today. The restore-test containers drop it too (the agent builds and checks those itself).
- **The two ServerDock containers that are no app's stay as they are.** The tunnel already drops `ALL`. The builder runs as uid 1000 on the builds' own network, not the app network; a process of uid 1000 got no raw socket in a busybox container. That was not tested on BuildKit itself.
- **`databases.open_access` is refused while a container on the app network, in any state, was made without the drop**, and names the apps to redeploy. A stopped one counts, because a failed stop-first deploy or the resync can start it again. While access is open, the agent never starts one made without the drop.
- When a program can't start because of the drop, the deploy error says so.
- `ping` usually keeps working, because Docker sets `ping_group_range` [4]. **But an image whose `ping` carries the file capability can fail:** the kernel refuses to start a program that can't get a capability its file asks for [5]. S3 tests Alpine, Debian and Ubuntu. The drop stays either way; the release notes name what stops working.

### Database access from outside

Off by default. The database is not restarted and its configuration is not changed.

| Engine | How TLS works |
|---|---|
| Postgres | The agent answers the SSLRequest and ends TLS; also direct TLS. `N` to a GSS request. No TLS, a cancel without TLS, or bytes sent before the handshake: refused [6] |
| Redis, MongoDB, ClickHouse | TLS from the first byte; the agent ends it |
| MySQL, **last step of the track** | Passed through, because the server speaks first and its sign-in depends on TLS [7][8]. The agent closes the connection unless the client's first packet is the 32-byte TLS request |

- TLS 1.2 or later. The agent makes a CA for this install (`DATA/ports-ca/`, 0600, in no state backup, server certificates only, path length 0) and a certificate with the names the admin enters. It renews in a handshake, without a timer. "Don't install this CA system-wide."
- **Postgres string:** `sslmode=verify-full`, the CA, and `require_auth=scram-sha-256`, so nobody can ask the client for a cleartext password. Postgres accepts SCRAM from a client that saw TLS while its own side has none [9]; `channel_binding=require` can't work.
- **MySQL string:** it always forces `VERIFY_CA` and comes with **MySQL's own CA**, read again after a restore or upgrade. If D5's proof fails, MySQL is refused by name.
- The hop between agent and container is plain. With `NET_RAW` gone, only root on the server can read it.

### Who may connect

- For a database a list is required: up to 50 ranges, none wider than IPv4 /16 or IPv6 /32, no IPv4-mapped ranges. The peer's address is unmapped before it is compared, before a byte is read.
- **On every port, addresses of containers are always refused**: ServerDock's whole network pool and every Docker subnet found at each apply. For UDP the server's own addresses too, which also stops two forwards from feeding each other. Apps on this server use the service name.

### Limits

| | App port | Database port |
|---|---|---|
| Connections per port | 128 | **20** (Postgres allows 100 in all by default) |
| Connections per address (IPv6: per /64) | 32 | 10 |
| New connections per address | 20 a second | 30 a minute, then a block of 1 minute, doubling to 15 |
| Unfinished handshakes | – | 5 per port, 2 per address |
| UDP clients per port; per address | 256; 32 | – |

- **Over all ports** an address (IPv6: per /64) holds at most **64** TCP connections, and the last **100** of the 300 app places go only to a port that holds fewer than 32, so that idle connections on a few ports do not lock the other apps out. With every place taken, a port that holds fewer than 32 takes the longest idle connection of the address that holds the most, if that address holds at least 2 more than the newcomer's; a newcomer whose address holds nothing may else take from the port that holds the most. When every UDP place or a port's is taken, a client gives way: the longest silent of all; where that one answered back and sent something within the last second, or at least 64 never answered back, the longest silent of those that never did. A client that answered back and sent within the last second is never dropped, so where nobody may give way the newcomer is refused. A port with fewer than 64 takes from one with more.
- **The form and the guide say:** visitors behind one shared address (a proxy, an office, a mobile carrier) share its cap: 32 connections on one app port and 64 over all ports (10 on a database port).
- **A large buffer** is taken back from a connection that has moved less than 64 KiB in 10 s and has nothing queued, when another needs it.
- In all: 300 TCP connections of apps, 1,024 UDP clients, and **100 database connections counted on their own**, so busy app ports can't block them. **One deadline of 10 s** covers the time until TLS is done; dialing and every write have their own.
- **MySQL's TLS is between client and server**, so the forwarder follows the 5-byte record headers (nothing else is read or kept). The connection keeps its place among the unfinished handshakes and its 10 s until the client has sent a whole record of type 23, **and** the server has sent one after that. The client's record counts after the server answered its last handshake record, or, for a resumed session, after the server's Finished of TLS 1.2 (type 22 right after type 20), where the client speaks last. That mark ends nothing by itself: a TLS 1.3 server that asks for a second hello sends the same types. The server's side is read with the large buffer until then. The client's record alone is not enough: in TLS 1.3 its certificate is one, and a server throws away early data it did not offer. The other engines' TLS ends in the agent, under the same 10 s.
- On a database port the server's end closes the connection at once, after what it sent has left; on an app's port half-open stays.
- A database connection whose client sends nothing for 10 s after TLS is closed. One that talks but never signs in is held only by the limits above: seeing a sign-in would need a parser for each engine.
- A UDP client is forgotten after 5 s if it never answered back, otherwise after 60 s of silence. Datagrams up to 4 KiB; larger ones are dropped and counted. An answer goes only to an address that sent something.
- **Every goroutine of the forwarder recovers from a panic**, closes its connection and counts it. A bug there must not stop all sites.
- **A trace:** per port, counters and the last 50 addresses with result and time, in memory, for admins only. A burst of refusals raises one alert per port and hour. The table of addresses holds 4,096 entries; beyond that, unknown addresses share one limit.

### While access is open

Otherwise a token could weaken the password after a person has opened the port.

- **To open:** every password variable of the template (MySQL's root too) has at least 20 characters; the database accepts the stored password; nothing is queued, and no saved change waits for a deploy.
- **It must also refuse:** a sign-in with a wrong password **and** a command without sign-in. Otherwise `trust`, or Redis without `requirepass`, would look fine. The agent tries both **over the forwarder's own network path**, never over the container's loopback, where the Postgres image trusts everyone. It uses a few fixed packets per engine and no client library. No clear refusal within 30 s counts as "not refused".
- The form lists the cron jobs and deploy commands that the database service already has, and the person confirms them.
- **While open** these need a **person with a fresh code** (`accessGate`, the pattern of `bindPerson`, `volumes.go:482`): command, variables, files, source, a deploy with another image, promote, rollback to another image, and everything that runs a command with the database's password: `services.set_deploy_commands`, `services.run_command`, `cron.create`, `cron.update`, `cron.run`. Tokens and webhooks for such changes are refused with the reason.
- **One exception: automatic patch and minor updates that an admin switched on** (ADR 0024) stay allowed, with the same repository and a pinned digest. Without them an opened database would get no security fixes.
- **After every deploy of an opened database, such an update included, both refusals are tested again** before the port points at the new container. If one is not refused, access is closed and an alert says why.
- Not checked, and the page says so: extra users made inside the database, and what an app that uses the database does with its password. Such an app can change that password.

### Applying a change

`ports_apply` is its own op with the complete list (at most about 15 KB), under the same route lock.

1. Forwards that are gone or lose their target are **closed first**, before `proxy_apply`. So a port can move from a forward to a web port.
2. Then `proxy_apply`, then the full list.
3. **It cuts every TCP connection and UDP client** whose forward is gone, whose address is no longer allowed, or whose target changed.
4. The hub builds targets with `ownRunningContainer`. The agent checks again that the address belongs to a running container of **that service**.

- **No old container is stopped or removed before `ports_apply` is confirmed**: in the switch, before a stop-first stop (the forward has no target during the gap), and in delete before any container is touched. If it fails, the switch is reverted, or nothing is deleted. Otherwise the freed address, which is given out again first (`alloc.go:166`), could belong to another app.
- **The same holds for a candidate.** If the commit fails after the port has moved to it, `revert` (`switch.go:302`) also sends the previous targets. If that isn't confirmed, the candidate is kept (`f.keep`), as for routes, and the resync removes it only after a confirmed `ports_apply`. After a failed stop-first deploy, `revert` leaves the forward without a target, and it is set again once the old version passes its gate.
- A service without a forward sends nothing here and can't fail by it.
- A port that can't be bound is a result per port, not a failed apply. The page never says "open" before the agent has said so.

### After a state restore

`prepareRestored` in `internal/statebackup/restore.go` works on the extracted copy before it is put in place. It **deletes database forwards and sets the others to `held`**. A held port stays closed until a signed-in admin confirms it (`ports.confirm`), with a line in Needs attention. A copy from before 0027 has no such table and is left alone.

## E. IPv6 for container networks

**Only the app network, only outgoing, `off` unless asked for.** Visitors over IPv6 already work through the proxy, which keeps dialing IPv4.

- `--app-ipv6=off|on` for `server` and `agent`. The network gets a random private /64, and Docker translates it [10]. The container create request does not change.
- **The agent decides alone, once per start, never inside a deploy.** An existing network stays as it is. If the network is missing at the start and the option is `on`, the conditions are checked and the network is made with IPv6. A network that vanishes later is made again as it was. So nothing turns on in the middle of a deploy, and the hub sends no new field.
- **For an existing IPv6 network the firewall checks run again at each start.** One that fails gives a warning in Settings › Server and in Needs attention; the network stays.
- An existing install changes by "Gateway mode recovery" in `docs/architecture.md`, with its downtime, then a start with `on`.

| `on` is refused, with the reason, when | Why |
|---|---|
| the server has no IPv6 default route | apps would try addresses that lead nowhere |
| Docker Engine is older than 27 | its IPv6 firewall was not on by default before 27.0.1 [11] |
| the default route's interface has `accept_ra=1` while IPv6 forwarding is off | Docker turns forwarding on; the kernel then ignores router advertisements [12][13], and **the server can lose its own IPv6** |
| `daemon.json` or Docker's systemd unit turns `iptables` or `ip6tables` off, or chooses `nftables`, or can't be read | apps could reach each other over IPv6 |
| after creation, `bridge-nf-call-ip6tables` is not 1 | the same; the still empty network is removed and made without IPv6 |

"Refused" means that ServerDock starts and uses IPv4; Settings › Server shows "IPv6 for apps: off" and why. `enable_icc=false` covers IPv6 on Docker 27 too [14]. E1 proves it on every Docker version in the CI; **the option does not ship if that fails**.

## Data model: `0027_app_shapes.sql`

This SQL was run in the reviews and applies on the real schema, after 0001 to 0026 and before 0028. S1 still tests it on filled tables. The triggers know only the **saved** container port; the live one is checked in Go (D, "Ports of an app").

```sql
-- 0027: processes and replicas, the release step, static sites and public ports
-- (docs/plans/0043). Never edited once merged: later changes get the next number.
--
-- Nothing is rebuilt. A later rebuild of services, domains or databases must make the
-- triggers on them again.

-- The main process is the service itself. Extra processes are a JSON list, checked in Go.
ALTER TABLE services ADD COLUMN replicas INTEGER NOT NULL DEFAULT 1 CHECK (replicas BETWEEN 1 AND 10);
ALTER TABLE services ADD COLUMN processes_json TEXT CHECK (processes_json IS NULL OR (json_valid(processes_json) AND length(processes_json) <= 32768));

-- A static site: {"dir": "/site", "spa": true}. NULL: an app with containers.
ALTER TABLE services ADD COLUMN static_json TEXT CHECK (static_json IS NULL OR (json_valid(static_json) AND length(static_json) <= 1024));
-- 1: a folder of ready files, built with ServerDock's own Dockerfile.
ALTER TABLE git_sources ADD COLUMN static_folder INTEGER NOT NULL DEFAULT 0 CHECK (static_folder IN (0, 1));

-- 1: the release step (before_deploy) was started. Written before its container starts, so a
-- crash never looks like "nothing ran".
ALTER TABLE deploys ADD COLUMN release_ran INTEGER NOT NULL DEFAULT 0 CHECK (release_ran IN (0, 1));
UPDATE deploys SET release_ran = 1 WHERE id IN (
	SELECT deploy_id FROM deploy_stages WHERE stage = 'before_deploy' AND state IN ('ok', 'failed', 'running'));

-- Every container of a deploy. k = 1 is the main process's first and has the address that
-- deploys.ip holds too. live = 1 only while the deploy is queued or running: then the address
-- is reserved. The live version's addresses are held through services.active_deploy_id, as before.
CREATE TABLE deploy_instances (
	deploy_id   INTEGER NOT NULL REFERENCES deploys(id) ON DELETE CASCADE,
	k           INTEGER NOT NULL CHECK (k BETWEEN 1 AND 20),
	process     TEXT NOT NULL DEFAULT '',               -- '' is the main process
	replica     INTEGER NOT NULL CHECK (replica BETWEEN 1 AND 10),
	server_name TEXT COLLATE NOCASE,                    -- as in deploys: NULL is the panel's server
	ip          TEXT NOT NULL,
	live        INTEGER NOT NULL DEFAULT 1 CHECK (live IN (0, 1)),
	PRIMARY KEY (deploy_id, k),
	UNIQUE (deploy_id, process, replica)
) STRICT, WITHOUT ROWID;
INSERT INTO deploy_instances (deploy_id, k, process, replica, server_name, ip, live)
SELECT id, 1, '', 1, server_name, ip, status IN ('queued', 'running') FROM deploys WHERE ip IS NOT NULL;
CREATE UNIQUE INDEX deploy_instances_ip_live ON deploy_instances(ifnull(server_name, '') COLLATE NOCASE, ip) WHERE live = 1;
CREATE TRIGGER deploy_instances_release AFTER UPDATE OF status ON deploys
WHEN NEW.status NOT IN ('queued', 'running')
BEGIN
	UPDATE deploy_instances SET live = 0 WHERE deploy_id = NEW.id AND live = 1;
END;

-- Public TCP and UDP ports, and access to a database from outside.
CREATE TABLE port_forwards (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id     INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	proto          TEXT NOT NULL CHECK (proto IN ('tcp', 'udp')),
	public_port    INTEGER NOT NULL CHECK (public_port BETWEEN 1024 AND 65535),
	container_port INTEGER NOT NULL CHECK (container_port BETWEEN 1 AND 65535),
	mode           TEXT NOT NULL CHECK (mode IN ('plain', 'postgres', 'mysql', 'tls')),  -- plain: an app; the others: a database
	allow_json     TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(allow_json) AND json_type(allow_json) = 'array'),
	public         INTEGER NOT NULL DEFAULT 0 CHECK (public IN (0, 1)),   -- 1: everyone, said on purpose
	names_json     TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(names_json) AND json_type(names_json) = 'array'),
	held           INTEGER NOT NULL DEFAULT 0 CHECK (held IN (0, 1)),     -- 1: closed since a state restore, until an admin confirms
	created_at     INTEGER NOT NULL,                    -- unix seconds, UTC
	updated_at     INTEGER NOT NULL,
	UNIQUE (proto, public_port),
	CHECK (proto = 'tcp' OR mode = 'plain'),
	CHECK (mode = 'plain' OR public = 0),
	CHECK ((json_array_length(allow_json) = 0) = (public = 1))
) STRICT;
CREATE INDEX port_forwards_service ON port_forwards(service_id);

-- One TCP port has one owner; a database is never open without TLS; a forward never goes
-- around the web entry of a service. The same rules are refused earlier, in words, in Go.
CREATE TRIGGER port_forwards_check_insert BEFORE INSERT ON port_forwards
BEGIN
	SELECT RAISE(ABORT, 'the port is the public port of a service')
	WHERE NEW.proto = 'tcp' AND EXISTS (SELECT 1 FROM services WHERE public_port = NEW.public_port);
	SELECT RAISE(ABORT, 'a database needs database access, and only a database can have it')
	WHERE (NEW.mode = 'plain') = EXISTS (SELECT 1 FROM databases WHERE service_id = NEW.service_id);
	SELECT RAISE(ABORT, 'a connection pooler cannot be opened')
	WHERE EXISTS (SELECT 1 FROM db_poolers WHERE service_id = NEW.service_id);
	SELECT RAISE(ABORT, 'the port is the web port of the service')
	WHERE NEW.proto = 'tcp' AND NEW.mode = 'plain' AND EXISTS (
		SELECT 1 FROM services s WHERE s.id = NEW.service_id AND s.container_port = NEW.container_port
		AND (s.public_port IS NOT NULL OR EXISTS (SELECT 1 FROM domains d WHERE d.service_id = s.id)));
END;
CREATE TRIGGER port_forwards_check_update BEFORE UPDATE OF service_id, proto, public_port, container_port, mode ON port_forwards
BEGIN
	SELECT RAISE(ABORT, 'the port is the public port of a service')
	WHERE NEW.proto = 'tcp' AND EXISTS (SELECT 1 FROM services WHERE public_port = NEW.public_port);
	SELECT RAISE(ABORT, 'a database needs database access, and only a database can have it')
	WHERE (NEW.mode = 'plain') = EXISTS (SELECT 1 FROM databases WHERE service_id = NEW.service_id);
	SELECT RAISE(ABORT, 'a connection pooler cannot be opened')
	WHERE EXISTS (SELECT 1 FROM db_poolers WHERE service_id = NEW.service_id);
	SELECT RAISE(ABORT, 'the port is the web port of the service')
	WHERE NEW.proto = 'tcp' AND NEW.mode = 'plain' AND EXISTS (
		SELECT 1 FROM services s WHERE s.id = NEW.service_id AND s.container_port = NEW.container_port
		AND (s.public_port IS NOT NULL OR EXISTS (SELECT 1 FROM domains d WHERE d.service_id = s.id)));
END;
CREATE TRIGGER services_ports_insert BEFORE INSERT ON services
WHEN NEW.public_port IS NOT NULL
BEGIN
	SELECT RAISE(ABORT, 'the port is used by a port forward')
	WHERE EXISTS (SELECT 1 FROM port_forwards WHERE proto = 'tcp' AND public_port = NEW.public_port);
END;
CREATE TRIGGER services_ports_update BEFORE UPDATE OF public_port, container_port ON services
BEGIN
	SELECT RAISE(ABORT, 'the port is used by a port forward')
	WHERE NEW.public_port IS NOT NULL
		AND EXISTS (SELECT 1 FROM port_forwards WHERE proto = 'tcp' AND public_port = NEW.public_port);
	SELECT RAISE(ABORT, 'the web port of the service has a port forward')
	WHERE (NEW.public_port IS NOT NULL OR EXISTS (SELECT 1 FROM domains WHERE service_id = NEW.id))
		AND EXISTS (SELECT 1 FROM port_forwards WHERE service_id = NEW.id AND proto = 'tcp' AND mode = 'plain' AND container_port = NEW.container_port);
END;
CREATE TRIGGER domains_ports_insert BEFORE INSERT ON domains
WHEN NEW.service_id IS NOT NULL
BEGIN
	SELECT RAISE(ABORT, 'the web port of the service has a port forward')
	WHERE EXISTS (SELECT 1 FROM port_forwards f JOIN services s ON s.id = f.service_id
		WHERE f.service_id = NEW.service_id AND f.proto = 'tcp' AND f.mode = 'plain' AND f.container_port = s.container_port);
END;
CREATE TRIGGER domains_ports_update BEFORE UPDATE OF service_id ON domains
WHEN NEW.service_id IS NOT NULL
BEGIN
	SELECT RAISE(ABORT, 'the web port of the service has a port forward')
	WHERE EXISTS (SELECT 1 FROM port_forwards f JOIN services s ON s.id = f.service_id
		WHERE f.service_id = NEW.service_id AND f.proto = 'tcp' AND f.mode = 'plain' AND f.container_port = s.container_port);
END;
-- A service that becomes a database (plan 0044, databases.register) must have no forward.
CREATE TRIGGER databases_ports_insert BEFORE INSERT ON databases
WHEN EXISTS (SELECT 1 FROM port_forwards WHERE service_id = NEW.service_id)
BEGIN
	SELECT RAISE(ABORT, 'close the public ports of the service first');
END;
CREATE TRIGGER databases_ports_update BEFORE UPDATE OF service_id ON databases
WHEN EXISTS (SELECT 1 FROM port_forwards WHERE service_id = NEW.service_id)
BEGIN
	SELECT RAISE(ABORT, 'close the public ports of the service first');
END;
-- The same for a connection pooler: it is never reached from outside.
CREATE TRIGGER db_poolers_ports_insert BEFORE INSERT ON db_poolers
WHEN EXISTS (SELECT 1 FROM port_forwards WHERE service_id = NEW.service_id)
BEGIN
	SELECT RAISE(ABORT, 'close the public ports of the service first');
END;
CREATE TRIGGER db_poolers_ports_update BEFORE UPDATE OF service_id ON db_poolers
WHEN EXISTS (SELECT 1 FROM port_forwards WHERE service_id = NEW.service_id)
BEGIN
	SELECT RAISE(ABORT, 'close the public ports of the service first');
END;
```

- A retry before the release command gets new addresses: its rows are deleted and written again in the transaction that sets `deploys.ip`.
- **A trigger is the last line, never the message.** `services.create`, `services.set_public_port` and `services.update` check first and answer in words ("port 5000 is a public port of shop/db"). Today `checkPort` (`services.go:1248`) reads only `services`, so the trigger's error would reach the user as "the action failed; see the server log", and a Compose apply could stop half way.
- **Copy test of 0039:** `replicas`, `processes_json`, `static_json` and `static_folder` are copied; `port_forwards` is noted ("the copy has no public ports").

## The deploy queue

**No new job kind.** Deploy, redeploy, rollback, automatic updates and 0042's `data_deploy` use the one runner.

| Place | What changes |
|---|---|
| `snapfreeze.go` | `replicas`, `processes`, `static` are frozen when queued. If they change **while** a deploy is being queued, the request is refused with "try again", as for the other settings (`equal`). A deploy already in the queue keeps what it froze |
| `snapshot.go` | the new fields, absent in ordinary deploys; the time limit uses the longest health timeout and one grace |
| `stages.go` | `extract` |
| `interrupted.go`, `runner.go`, `jobs/`, `autoupdate_record.go` | read for the kind and for one container; no change expected, a test each |
| `promote.go` | the image is promoted, not processes or replicas; the confirm page lists processes that differ |
| Engine switches | one function gives mode and default port; a test fails when an engine is missing |

## A restart in the middle

Each row is a test that stops the process there and starts it again.

| Stopped | Expected |
|---|---|
| after some new containers were made; after the switch, before the commit | failed (interrupted), all new ones removed, the old version serves |
| after the commit, before all old ones stopped | succeeded; the resync removes the old ones |
| stop-first with some old ones stopped; in a restart of 3 replicas | every stopped one is started |
| during the release command | the command is ended, the deploy failed, the warning shows on a rollback |
| during the release command, with a second deploy queued and Docker slow or not answering | the second deploy ends the first command, or fails before its own command starts; the two never overlap |
| during `site_put`; after the rename, before the commit | temporary files, helper and unused folder are removed; the old site serves |
| power cut during `site_put` | never a folder with empty files |
| between `proxy_apply` and `ports_apply`, or after a port was saved | ports are closed at the start, then the full list is applied |
| after a restore of the state | no database port opens; the others wait for a person |

## Actions

| Action | Risk, scope | API token | Member |
|---|---|---|---|
| `services.set_processes`, `services.set_static` | mutate, admin | yes | no |
| `services.create` with `static` | as today | as today | no |
| `ports.set`, `ports.close` (apps) | mutate, admin | yes | no |
| `ports.confirm` (after a restore) | mutate, admin, session only | no | no |
| **`databases.open_access`** (also changes ranges and names) | mutate, admin, **sensitive** and session only | no | no |
| `databases.close_access` | mutate, admin | yes: closing is safe | no |
| `ports.list`, `ports.activity`, `databases.access_ca` | read, **admin scope**, so no MCP tool (`mcp.go:114`) | admin only | no |
| `logs.live`, `logs.search`, runtime actions with `instance` | as today | as today | as today |

None is in `member.go`, and none can be a change request. Audit rows hold port, service and the number of ranges.

**Agent:** `site_put`, `site_remove`, `site_list`, `ports_apply`, `ports_read` and `db_ca_read` are local-only, pinned by the allowlist test. New capabilities: `instances/1`, `noraw/1`.

**CLI:** `app status` ("web 2/2, worker 1/1"); `app scale APP web=2 worker=1 [--deploy]`; `app logs --instance worker.1`; `app ports APP`, `ports open` (with `--allow` or `--public`), `ports close`; the warning in `app rollback`. A database is opened in the panel only.

## Panel

| Screen | Change |
|---|---|
| Service › Settings › Processes | table with command, copies, memory and CPU; the overlap note |
| Overview, Logs | "3 of 3 running" with the list; a picker when there is more than one container |
| Settings › Commands; Roll back dialog | the new wording and the table of B in two sentences; the warning as the dialog's description |
| New service; Settings of a static site | "Static site" with its sources; folder and SPA |
| Settings › Ports | the list with the real state, who may connect, "Everyone on the internet" as its own choice, activity, held ports |
| Database page › Access from outside | off, or port, ranges, string, CA, activity, Close |
| Settings › Server | IPv6 for apps, with the reason |

States are text, never colour alone. A change is announced once, not once per container.

## Upgrade, older agents, rollback of ServerDock

- **Upgrade:** nothing that runs is made again, no port opens, no network changes. `NET_RAW` goes at each app's next deploy.
- **Older agent:** single containers work as before. Processes and replicas are refused when saved and again at `check`; the page names the server.
- **Going back** means restoring the backup made before the upgrade. Then containers the old version doesn't know are removed as orphans, and a service deployed since then needs a redeploy. Static sites are gone, but `DATA/sites/` stays. All forwarded ports close. An IPv6 app network stays usable: the previous release ignores the IPv6 subnet and accepts mode `nat` (`dockerapi/network.go:99-145`, `:352`). E2 tests it.

## Footprint

| What | Idle | In use |
|---|---|---|
| Processes, replicas, release step, IPv6 | **0** in ServerDock; pools about 5 KB at the limit | 2 small file reads per container every 15 s, as today |
| Static sites | **0**, and no web server container per site | one open file per request, no cache |
| Forwarder | **0 without a port**; about 15 KB per open port | about 20 KB per idle plain connection, 37 KB with TLS, 10 KB per UDP client. **With every limit reached and every connection stalled: about 130 MB on a 1 GB server, about 69 MB of it sockets** (see "Memory" below) |

**Measured in D1** (Go 1.27, amd64, 4 cores under a load of 20 to 40 from other builds, loopback; `internal/agent/forward/measure_test.go`):

| What | Measured |
|---|---|
| Idle plain TCP connection (heap and stacks, without kernel socket buffers) | 17 to 21 KB; the estimate above said 10 KB |
| Idle TLS connection | 36 to 39 KB |
| UDP client | 9 to 10 KB |
| One connection, one way: direct / forwarded / TLS ended here | 1,560 / 790 / 430 MB/s |
| `forward` linked into a release binary, gzip: full / slim | +45 KB / +84 KB. The slim agent is not wired to it, so it gains nothing |

**Memory** (decided after two security reviews of D1: bound it by construction and cut nobody for being slow). Every connection has small socket buffers: 16 KB asked each way, which the kernel doubles, on the client side right after the accept and on the target side before connecting. A direction that moves 256 KB within 4 s takes a 512 KB buffer for that direction from a budget for the process of **a 64th of the server's memory, at most 32 MiB** (about 15 MiB on 1 GB, 30 on 2 GB; 15 MiB when the memory cannot be read), at most **8 MiB** of it, and never more than half, for one address (IPv6: per /64); it gives it back when the connection closes. With the budget used up a connection stays small: slower, never cut. The segment size is capped at 8 KB, because a window below two segments stalls (loopback's segments are 64 KB). The app limit went from 500 to **300** to keep the worst case under 150 MB.

**The host's TCP memory.** `net.ipv4.tcp_mem` caps the TCP memory of the whole host at about 9 % of RAM (about 90 MB on 1 GB, under pressure from about 60 MB), so stalled clients on one port could squeeze Caddy, the panel and every app. Hence the budget follows the memory. **Accepted:** about 69 MB of forwarder sockets at 400 stalled connections on 1 GB. The apps' own sockets count against the same cap (below), so in that worst case the host is under TCP memory pressure and the kernel holds socket buffers back.

**Worst case**, measured (`TestWorstCaseMemory`, `FORWARD_WORST=1`): 300 app and 100 database connections stalled both ways and the whole budget of a 1 GB server taken, on a loopback with MTU 1500.

| Whose | Measured |
|---|---|
| The forwarder's sockets, both sides | 69 MB (54 MB without the budget; 84 MB with the 32 MiB budget of 2 GB and more) |
| The forwarder's process (heap and stacks; includes a few MB of the test's own TLS clients) | 48 MB |
| 1,024 UDP clients and a full address table, from the idle figures | about 11 MB |
| **ServerDock's, in all** | **about 128 MB** on 1 GB (130 MB with 64 KB segments), about 144 MB from 2 GB |
| The apps' own sockets on the same server, not ServerDock's | 362 MB when nothing holds them back. Any server in front of the app has this; a container's memory limit and `net.ipv4.tcp_mem` bound it |

**Throughput over delay** (one connection, a delay link of TUN devices, Linux 6.18, load 50 to 70 on 4 cores):

| | 50 ms down / up | 100 ms down / up |
|---|---|---|
| Small (budget used up) | 0.99 / 0.35 MB/s | 0.50 / 0.25 MB/s |
| With a large buffer | 16 / 11 MB/s | 7.6 / 3.4 MB/s |

Raising a receive buffer at run time also needs `TCP_WINDOW_CLAMP`; only 6.18 was measured, so on an older kernel an upload may stay at the small figure. The listener keeps the kernel's buffers: a small one would agree a window scale that cannot grow, and a large one let a client put 350 KB into a socket before the accept.

A finished connection stays counted until the kernel has sent what is queued; it is reset after 30 s **without progress**. A cut connection is reset at once (linger 0). **UDP** has an address table of its own, whose entries are idle after their 1 s window, so forged senders cannot fill TCP's. Only the client's own datagrams keep it; an answer is sent outside the lock, tried once and dropped if it cannot go. **A target** must be in one of the container subnets the caller gives (`Config.Targets`) and is never a loopback, link-local or own address of the server.

**Established TCP connections have no write deadline and no `TCP_USER_TIMEOUT`.** A peer that reads nothing for a while is alive. `TCP_USER_TIMEOUT` was tried and rejected: on Linux 6.18 it also ends a connection whose peer answers every window probe, once the window has been closed that long (tcp(7) says the same). A peer that is gone is found by keepalive on both sides when idle (1 minute, then 8 probes 30 s apart: 5 minutes), and otherwise by the kernel's `tcp_retries2` limit: about 15 minutes with data under way, up to about 30 after a long pause. `TestDeadPeers` drops the packets in its own network namespace and needs root, so **CI may skip it**.

**UDP answers leave from the address the client wrote to** (`IP_PKTINFO`, `IPV6_PKTINFO`; one socket per family). IPv6 is proven only in CI.

- **Reason for the forwarder's memory:** a listener is the feature, and only an admin opens one. "Background work" gets one row: a goroutine per open port, connection and UDP client, no timer. The single-node ceiling (200 MB) and both worker limits stay.
- **Release binary: about +155 KB gzip** (A 35, B 5, C 30, D 65, E 8, actions 12), no new module. The slim agent gets only the name check, `pools`, the `NET_RAW` rule and E: about +6 KB.
- **Panel JS: about +16 KB gzip**, all in lazy route chunks.

## Security notes

- **New listeners on the internet.** Each needs an admin. Range, limits and one deadline come before the first parser, which reads 8 bytes (Postgres) or one 36-byte packet (MySQL). Both are fuzzed.
- **Database access:** TLS, a range and a person with a fresh code, always; an audit row and an alert to the other admins when it opens.
- **UDP amplification** stays possible when the app answers more than it was asked. Open to everyone needs `public`; the guide explains it. Accepted.
- **New secret at rest:** the ports CA's key. It signs only this install's database certificates; if lost, clients download a new CA.
- **Static files come from an untrusted image:** limits on every entry, links skipped, `os.Root` on both sides, nothing executed, dotfiles never served.
- **An enrolled server** can't be sent a port or a site. A hostile one can lie about how many containers run, as today about one.
- **IPv6:** a container can reach the server's `[::]` listeners, IPv6 addresses of the local network and IPv6 metadata addresses, as it can over IPv4. Risk B10 gets that sentence. ServerDock can't see every way to turn Docker's firewall off; the guide names the command to check.
- **`docs/security.md`** also gets the forwarder under A1 and `NET_RAW` under A4; `docs/security-unattended.md` gets the removal of old site folders.

## The seam with plan 0044

- **Types and `Validate()`** for `replicas`, `processes`, `static` and ports are in S2. 0044 calls them and adds no rules. The health kind `container` is known to `Validate()` and refused until 0044 builds it.
- **Processes:** the panel owns the list. A file may change the command and replica count of a process that exists; the count is never above the panel's number, and the deploy page says when it was lowered. A process only in the file is refused: "add it on the Processes card first". **Compose and templates can't change a process.** A Compose service with several replicas is only shown as a suggestion. A template may create processes when it is installed, because its installer confirms them.
- **`user` and `working_dir`** apply to every process, cron job and one-off command. A health check from a file is for the main process. Tasks ignore `entrypoint`.
- **`static`:** `dir` and `spa`; refused on a service that isn't static. `serverdock up` with a folder uses the same build step if C1 passes, otherwise both refuse by name.
- **Ports are never opened by a file, Compose, a template or adoption.** They are shown as suggestions with the exact address, and a person opens them. Ports below 1024 are named as not possible, with a free one suggested. The one published web port works as today. There is no key for stopping the app before a release.
- **`databases.register`** refuses while the service has a forward (also in SQL) or more than one container.

## Tracks and files

Every file has one owner. **43-S writes every line that this plan needs in a file whose owner is another track or plan, once, as a call to a stub.**

| Track | Owns | New lines, without tests |
|---|---|---|
| **43-S** shared | `0027_*.sql`; `deploy/{snapshot,snapfreeze,stages,clone}.go`; `agent/protocol.go`; `agentops/types.go`; `policy/{create,create_m3b}.go`; `agent/serverinfo.go`, `agentops/serverinfo.go`, `agentcmd/agentcmd.go` (capabilities, `--app-ipv6`); `cmd/serverdock/` wiring. In `deploy/services.go`: the forward check in `checkPort`, the check of a new `container_port`, `static` in create. One line each: `accessGate` in `deploy/{command,env,files,services,promote,deployactions,deploycommands,cronactions,oneoff}.go`, the port error text in `domainactions.go`, the call in `statebackup/restore.go` | 900 |
| **43-A** containers, pools | `deploy/{instances,processes}.go` (new); **after 43-S** `deploy/{services,promote}.go` ("2 of 3 running", the process list on the confirm page); `deploy/{alloc,spec,rundeploy,switch,stopfirst,restart,resync,reconciler,reconcileactions,restartcheck,runtimeaction,livelogs,deploylog,interrupted,routes,domainroutes,serversync,delete,metricsaction}.go`; `agentops/{handlers,proxyapply,domainspec}.go`; `proxyspec/` (the pool fields); `agent/proxy/{app,applier,hosttable}.go`; `alerts/alerts.go` | 2,100 |
| **43-B** release step | `deploy/release.go` (new); `deploy/{deploycommands,tasks,cron,deployactions,versions}.go` | 300 |
| **43-C** static sites | `build/{argv,static,run,builder}.go`; one line in `dockerview/classify.go`; `deploy/{static,builds,buildrun,keepset}.go`; `agentops/sites.go`; `agent/proxy/sites.go`; `policy/site.go` | 1,100 |
| **43-D** ports | `agent/forward/`, `portca/`; `agentops/ports.go`; `deploy/{ports,accessgate}.go`; `databases/access.go`; `localops/dbca.go`; `statebackup/restoredports.go` (all new) | 2,200 |
| **43-E** IPv6 | `agent/dockerapi/network.go`; `agentops/network6.go`, `checks/ipv6.go` (new); `deploy/subnet.go` | 350 |
| **43-F** panel | the pages above, `web/e2e/` | 1,900 |
| **43-G** CLI and guides | `appcli/`, `docs/` | 350 |

In A's files the stubs are `rn.releaseStarted` (B), `rn.static` and `sites.serve` (C), `ports.before`, `ports.after` (D).

**Order across the plans:** migrations 0023 to 0027 in number order, then 0039 to 0042 as they plan it. **43-S waits for** 0039; 40-A and **40-B** (`livelogs.go`); 41-A (`alerts/`, `restore.go`) and 41-C; 0042's step 0b (its hooks in the deploy files), and its 0c if that touches `cmd/serverdock/server.go`. From then on 43 owns the files above. 42-B7, the last step of 0042, may land after 43-S and then adds its lines to the two `serverinfo.go` and `agentcmd.go`. 42-C's line in `internal/alerts` goes in before A5. C2 also needs 42-B2 (`archive.go`), D4 needs 0042's sign-in check for databases.

**Order inside:** C1 first, since it needs nothing else and 0044 waits for it. After S: **A, B, C2, C4, D1, D3 and E in parallel; C3 after A4; D2 after A3; D4 after D2 and D3; MySQL (D5) last.** F follows the types; G is last. `openapi.json`, `api-types.ts` and `size-limits.mjs` are regenerated at the merge only.

## Steps

Each is one session and ends with its tests green.

| Step | Work |
|---|---|
| **C1** | **Proof:** a folder and a file of a private Git source as a named context on the pinned BuildKit; a never-started `FROM scratch` container read on Docker 25 |
| **S1** | Migration on a filled 0026 database: backfill, every trigger and CHECK. With S2: `services.create`, `set_public_port` and `update` against a forward, through the API, answer in words |
| **S2** | Snapshot, freeze, types with `Validate()`, op names, capabilities, copy and member tests, stubs. Today's goldens pass |
| **S3** | `NET_RAW`: both checks, `noraw/1`; `ping` on Alpine, Debian and Ubuntu; an ARP test that succeeds before the drop and fails after it |
| **A1** | Allocation of n, names, the agent's check |
| **A2** | Start, gate, switch, commit, stop; candidates by label; kept log |
| **A3** | Pools, stripping, dropping, the size test |
| **A4** | Restart, resync, restart check, crash table |
| **A5** | `set_processes`, status, logs, runtime actions, alerts and limits, the process list for promote |
| **B1** | `release_ran`, no retry after the command, the warning, `endLeftovers` by label |
| **C2** | `site_put`, `site_remove`, `site_list` |
| **C3** | The deploy path, the folder build, resync, clean-up, refusals |
| **C4** | Serving, SPA, rules in front |
| **D1** | The forwarder with every limit, without ServerDock. `security` approved D1 as written in its second review |
| **D2** | `ports_apply`, its order in deploy, `revert` and delete, app ports with the live web port, activity. The server's soft memory limit (`serverMemLimit`, 64 MiB) was set without the forwarder, whose worst case is 48 MB of heap and stacks on top of about 14 MB idle: **while ports are open, raise the soft limit by the forwarder's need, or prove by measurement that the garbage collector stays calm** |
| **D3** | CA, Postgres, TLS from the first byte; the two refusal checks for these engines |
| **D4** | `databases.open_access`, `accessGate`, the checks after each deploy, alert, state restore |
| **D5** | MySQL: proof first, then pass-through and its refusal checks, or refused by name |
| **E1** | **Proof:** isolation over IPv6 on Docker 27 and the newest; a server with router advertisements |
| **E2** | The option, each refusal, status, the previous release on such a network |
| **F1–F4** | Processes and overview; commands and rollback; static site; ports, database access, IPv6 |
| **G1, M1** | CLI; merge and generated files |
| **M2** | Measurements, reviews, fixes; the figures replace the estimates here |
| **G2** | Guides (workers, migrations, static sites, ports, database access, IPv6), `architecture.md`, `security.md`, `features.md` with the parts that stay open, `roadmap.md`, changelog with the `NET_RAW` note, one ADR (next free number) |

## Tests

**Unit:** every limit and refusal; the policy rows for admin, member, token, webhook and MCP; the freeze with each new field; the largest `proxy_apply` with the fields of 0040, 0041 and this plan; pool rotation under the race detector; the allowlist with mapped, wide and container ranges; back-off and a full address table; a panic inside a connection; the IPv6 refusals from recorded files. Fuzzing: Postgres and MySQL first bytes, the tar reader, the site path.

**Integration with Docker:**

- **A:** web × 3 and worker × 1, blue-green under constant requests with none lost; **replica 2 dies between health and switch**; a worker fails and **its** log is kept; the worker restarts while web is down and the alert stays; a lost create answer in stop-first; one container that can't start doesn't stop the others; an enrolled server, also with a pool member that just stopped and with a downgraded agent.
- **B:** a real migration on Postgres; a failure half way; a registry error after the command; a kill during the command with a second deploy queued.
- **C:** each source; a foreign container with the label `serverdock.site` and a helper of another install, which both stay; an image with links, devices, `../` names and a million folders; a full disk; a rollback whose folder is gone.
- **D:** `psql` 16 and 17 with the string shown and with `sslmode=disable`; `redis-cli --tls`; `mongosh`; ClickHouse; `mysql` with the string, without TLS and with a wrong CA, and 100 broken handshakes (does MySQL block the gateway?). A client outside the range, and a container as client. **Closing or narrowing cuts an open session.** A deploy and a delete while `ports_apply` fails. **The commit fails with a forward open**, blue-green and stop-first: the port is back on the old version before the candidate goes. A port moves from a forward to a web port. **Live on 3000, saved 4000, a forward to 3000 is refused**; a rollback that makes a forwarded port the web port closes it. A state restore with an open database. A token that tries each gated change and command. Opening Postgres with `trust` and Redis without a password is refused; an automatic update that ends in such a state closes access and alerts. A stopped container without the drop blocks opening.
- **E:** outgoing IPv6; none between two apps; each refusal; an old network untouched; a network removed during a deploy.

**Browser (Playwright with axe, all layouts):** processes with a limit error; log picker; rollback warning; new static site; opening and closing ports, one that fails, one held; database access from off to on with a code; a member sees none of it.

**By hand on a 1 GB VPS:** 2 replicas and a worker deployed blue-green with memory watched; idle memory with nothing used (must equal today), then with a static site, 5 TCP ports and a UDP port, then under 300 app and 100 database connections; a database reached from another network, with `ufw` on; IPv6 at a provider with router advertisements, the server's own IPv6 checked an hour later.

## Reviews required

| Review | What |
|---|---|
| `security` | every diff of D; S3; C2; E1; the actions |
| `systems` | A2, A4, B1, D2's order and `revert`, D4's restore |
| `accessibility` | F |
| `footprint` | A3, C4, D1, M2 |

## Risks

| Risk | What the plan does |
|---|---|
| Code that still assumes one container | the table in A; tests with 3 containers on every path |
| Dropping `NET_RAW` breaks an app that needs it (`arping`, packet capture, some `ping`) | S3 finds the common cases; the release notes name them; it takes effect at the next deploy, not at the upgrade |
| Files that four plans change | 43-S comes after them and writes all lines at once |
| A database on the internet | off by default; range, TLS, person, limits, alert |
| IPv6 forwarding costs the server its own IPv6 | refused on that sign; a check by hand |

## Questions for the maintainer

| # | Question | Default |
|---|---|---|
| 1 | Should a rollback behind a migration be blocked, or warned about? | Warned. In an emergency it may be right |
| 2 | Offer a backup of the database before each release? | No; a link to "Back up now" |
| 3 | Database certificate: own CA, or a domain's certificate? | Own CA. It works without a domain |
| 4 | MySQL from outside, although clients can check only its CA and not its name? | Yes, if D5's proof passes; the string always forces that check |
| 5 | Static sites and ports only on the panel's server for now? | Yes |
| 6 | 10 replicas, 20 containers per service, 80 per project, 150 per server? | Yes; they follow from the networks |
| 7 | Drop `NET_RAW` for all apps without a way to keep it? | Yes. An exception would open the gap again for every database |

## Facts

Read on 2026-12-23 through `raw.githubusercontent.com` by a model that quoted the pages. Docker's firewall page [3] was also read as a file from `docs.docker.com`.

1. Dockerfile from the Git context: <https://raw.githubusercontent.com/moby/buildkit/master/frontend/dockerui/context.go> (`master`; we pin v0.34.2)
2. Named contexts: <https://raw.githubusercontent.com/moby/buildkit/master/frontend/dockerui/namedcontext.go>
3. Published ports and `ufw`; `iptables` and `ip6tables` off: <https://docs.docker.com/engine/network/packet-filtering-firewalls/>
4. `ping_group_range`, Docker 25, except with user-namespace remapping: <https://raw.githubusercontent.com/moby/moby/v25.0.0/daemon/oci_linux.go>
5. `execve` fails with EPERM when a file's capability can't be had: <https://raw.githubusercontent.com/mkerrisk/man-pages/master/man7/capabilities.7>
6. Postgres request codes: <https://raw.githubusercontent.com/postgres/postgres/REL_17_STABLE/src/include/libpq/pqcomm.h>
7. MySQL: greeting first, then the 32-byte request: <https://raw.githubusercontent.com/mysql/mysql-server/8.4/sql-common/client.cc>
8. MySQL sign-in with and without TLS: <https://raw.githubusercontent.com/mysql/mysql-server/8.4/sql/auth/sha2_password.cc>
9. SCRAM flag `y`: <https://raw.githubusercontent.com/postgres/postgres/REL_17_STABLE/src/backend/libpq/auth-scram.c>
10. IPv6 networks: <https://raw.githubusercontent.com/docker/docs/main/content/manuals/engine/daemon/ipv6.md>
11. `ip6tables` by default from 27.0.1: <https://raw.githubusercontent.com/docker/docs/main/content/manuals/engine/release-notes/27.md>
12. Docker turns forwarding on: <https://raw.githubusercontent.com/moby/moby/master/daemon/libnetwork/drivers/bridge/setup_ip_forwarding.go>
13. `accept_ra`: <https://raw.githubusercontent.com/torvalds/linux/master/Documentation/networking/ip-sysctl.rst>
14. Docker 27: `enable_icc=false` over IPv6, and `bridge-nf-call-ip6tables`, which is set **when an IPv6 network is made**: <https://raw.githubusercontent.com/moby/moby/v27.0.1/libnetwork/drivers/bridge/setup_ip_tables_linux.go>, <https://raw.githubusercontent.com/moby/moby/v27.0.1/libnetwork/drivers/bridge/setup_bridgenetfiltering.go>

| Not confirmed | Step |
|---|---|
| The pinned BuildKit behaves like `master` in 1 and 2, with the Git token; a never-started `FROM scratch` container on Docker 25 | C1: done, see "C1: proven / not proven" |
| ARP poisoning works today and stops with the drop; `ping` in the common images | S3 |
| Docker's DNS returns all replicas for one name | A2 |
| Clients of Redis, MongoDB and ClickHouse work when TLS ends in front of the server | D3 |
| MySQL's image makes its own `ca.pem` and has TLS on; whether MySQL blocks the gateway after broken handshakes | D5: confirmed with MySQL 8.4.6 and 9.7.4. The image runs with `skip_name_resolve`, so nothing is blocked. MySQL's `connect_timeout` does **not** bound the TLS handshake inside its protocol (both versions: a client that stopped there was still connected after 200 s), so the forwarder does, see below |
| Isolation between apps over IPv6 in practice | E1 |
| All sizes and memory figures | M2 |
