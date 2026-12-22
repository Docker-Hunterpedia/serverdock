# Plan 0031 — M10b: remote operations (deploy and proxy on enrolled servers), the Servers page, and retiring the shared agent token

**Status:** APPROVED, **Revision 2**, built (steps 1 to 13 and the code-review fixes; step 14: docs and the no-Docker measurements done, integration tests and benches pending a Docker host; see "As built") (round 3: reviewer, security, systems and footprint approved; round-3 notes applied in the text).
- Review round 1 is resolved (Revision 1, committed at cb9c5b5).
- Round 2: footprint, systems and security approved; the reviewer asked for changes. All round 2 items are taken; see the "Review round 2" table at the end.
- Approved in review round 3; implementation may start at step 1.

**Author:** planner (AI) · **Date:** 2026-12-13

**Roadmap:** Phase 2, first line ("Remote agent (outbound, enrollment token, mTLS) …"): the remote-operations part, named M10b in [plan 0028](0028-m10a-server-enrollment.md)'s milestone map. It serves the Phase 2 exit ("3 servers (one behind NAT) managed from one panel"). The per-server Docker resources view is **deferred** (D-D).

**Binding inputs:** `CLAUDE.md`; [ADR 0003](../decisions/0003-outbound-agent.md) (outbound agent, typed ops only); [ADR 0004](../decisions/0004-embedded-caddy.md) (Caddy embedded in the agent); [ADR 0006](../decisions/0006-mcp-first-ai.md) (one action registry; MCP output is untrusted data); [ADR 0008](../decisions/0008-footprint-gates.md) and [ADR 0011](../decisions/0011-footprint-ceiling.md); [ADR 0009](../decisions/0009-agent-channel-tls.md) (decision 8: the op table); [ADR 0012](../decisions/0012-docker-client-and-op-protocol.md) (op protocol v1); [ADR 0027](../decisions/0027-server-enrollment.md) (decision 7: "still read-only until M10b"); [ADR 0029](../decisions/0029-raise-binary-ceiling-23mb.md) (23 MB binary ceiling); `docs/security.md` rules 2, 3, 5 and the agent-channel rows; [plan 0029](0029-dashboard-information-architecture.md) (sidebar: Infrastructure › Servers). **This plan proposes [ADR 0030](../decisions/0030-remote-servers-run-their-own-apps.md).** Plans [0032](0032-m10c-slim-agent-and-ssh-install.md) (M10c) and [0033](0033-m10d-certificate-renewal.md) (M10d) build on it.

**Code read (this branch, `claude/gracious-euler-svaajc`; references checked in review round 1):**
- `internal/hub`:
  - `hub.go`: `ServeHTTP`; `attachAs`, whose post-attach re-check is at 345–362 and which logs "agent connected" at 363 even after a failed re-check; `openStream` with the per-op `recheck`; `ErrLocalOnly` at 510 ("remote agents are read-only"); `MaxRemoteStreams` 8; `DefaultMaxSessions` 16.
  - `identity.go`, `call.go`.
- `internal/agent`:
  - `protocol.go`: `logs` is `RemoteOK` (89); `network_ensure` is 45 s (105).
  - `v1.go`.
  - `session.go`: `Mode`, `handlerTable`; `Serve` waits `handlers.Wait()` before returning.
  - `client.go`: `ClientConfig` has no `Ops` field (20–64), and `runOnce` hard-codes `ModeRemote` (229).
  - `local.go`: imports `internal/agent/proxy`.
  - `dockerapi/dockerapi.go` 413–433: `logs` inspects the container for `Config.Tty` only and checks no label.
- `cmd/serverdock`:
  - `agent.go`: the remote agent serves `logs` from the Docker client (148).
  - `deploywiring.go`: `localOps`, `localCaller`.
  - `server.go`: the `--agent-token-file` flag (215), the token check (397–401), `OnDone` → the local reconciler (744).
  - `doctorbundle.go`: lists `agent.token` (203).
- `internal/deploy` readers that assume one server:
  - `routes.go` 740–746 `Routes.rows`; `domainroutes.go` 248 `domainRows`; `resync.go` 124 `loadServices`;
  - `alloc.go` 135–136; `restartcheck.go` 78; `keepset.go` 61;
  - `autoupdate_run.go` 200, 475, 649; `metricsaction.go` 104, 210.
- `internal/deploy`, other: `RunnerConfig` (`runner.go` 40–118: `Ops`, `Alloc`, `Tracker`, `Routes`, `Net`, `AppNet`, `Instance`, `KeepLog`, `Projects`, `Host`, `OOM`); `subnet.go` (`ChooseSubnet` 79, `HostNetworks` 105); `projectnet.go` (`firstFree25` 279); `spec.go` (`unless-stopped`).
- `internal/agentops` (imports `internal/agent/proxy`; the agent sets `serverdock.instance` itself).
- `internal/servers`.
- Migrations: `0004_deploy.sql` (`deploys_ip_live`), `0005_service_config.sql` (`projects.subnet` with the unique index `projects_subnet`; `registries`), `0018_servers.sql`.
- `web/scripts/size-limits.mjs` (the `serversPage` track, 4,900 B).

## Goal

An admin creates a project on a server and deploys image services into it there. The deploys use the same health gate, blue-green or stop-first switch and rollback as on the local server, and each service is served on its own HTTPS domain from that server. The panel shows each server's real state and never shows unseen state as healthy. Remote agents get only the ops this needs, only when enrolled, and they check every request as if the hub were hostile. The shared agent token is removed.

## Out of scope (each with where it goes)

| Not in M10b | Why | Where |
|---|---|---|
| Git-built services, Compose stacks and one-click databases on a remote server | Built images are local-only (`serverdock.invalid/…`); databases bring backups and restore (secret-bearing ops) | M11 (builder servers push to a registry), databases after it |
| Public ports (`public_port`) on a remote server | `services.public_port` is unique per install; the remote's reserved ports are unknown | a later Phase 2 plan |
| Bind mounts on a remote server | Needs agent-side `--bind-root` rules and their host checks | a later Phase 2 plan |
| Uploaded and stored certificates for remote domains | Would send private keys to remote agents | a later Phase 2 plan (with the internal CA, [plan 0033](0033-m10d-certificate-renewal.md) D9) |
| The HTTP reachability probe and certificate-failure details for remote domains | The probe key is in the agent's process; failure events reach no database there | a later Phase 2 plan |
| Live Docker events, crash alerts, metrics and OOM data for remote apps | Each needs a long-held op (a hub goroutine per server) or an agent-pushed channel | a later Phase 2 plan with its own footprint review; until then the panel says "not available", never zero (D6) |
| **The Docker inventory of a remote server and the Docker page's server picker** (D-D) | A wide read of another host; not needed to deploy | a later Phase 2 plan ("Docker resources view per server") |
| Image clean-up, volume sizes and prune on remote servers | Destructive or wide; not needed to deploy | a later Phase 2 plan; free disk space is shown, and the pull's free-space check stays |
| A metadata-address block for containers (`DOCKER-USER` rule) | Host firewall work | an optional later item (ShieldDock host, Phase 3); see D3's honest limits |
| Agent upgrades, SSH-assisted install, the slim agent build | | [plan 0032](0032-m10c-slim-agent-and-ssh-install.md) |
| Certificate renewal of agent identities; master key re-key | | [plan 0033](0033-m10d-certificate-renewal.md) |
| Moving a project or service between servers | Service DNS is a per-host Docker network | Phase 2 "Move/copy" |
| More than 16 remote servers | `DefaultMaxSessions` | unchanged |

## What this milestone delivers

1. `serverdock agent` on an **enrolled** server serves the deploy and proxy ops (D2), each checked on the agent (D3). With `--proxy` it runs Caddy in **edge mode** on `:80` and `:443` for its own domains (D1) and applies its last saved route list when it starts (D7).
2. Migration `0019_remote_servers.sql` (D5):
   - **a project belongs to a server** (`NULL` means this server), and its services inherit it;
   - each deploy records its server as history;
   - addresses and project subnets are unique per server;
   - registry credentials name the servers they may be sent to;
   - the registry row gains the server's instance id, app subnet, last facts and last-seen time.
3. A **sync on each connect**, on the session's existing hello goroutine, that settles the server's containers and routes (D6). No job kind, goroutine or timer is added.
4. Deploy, redeploy, rollback, restart and delete of an image service on a remote server, with stated outcomes when the server disconnects at any stage (D8, D10).
5. App domains on remote servers, with automatic HTTPS from that server (D9).
6. A **Servers** page (`/servers`) and a per-server page (`/servers/[name]`); a server choice in New service's project field (there is no separate New project form); the server shown on every project and service (D12).
7. The shared agent token is removed, with a migration path (D13).
8. A CI check of the release binary's size against the ceiling, added first (D14, D-G).

## Decisions

### D1. Routing: each remote server runs its own proxy (ADR 0030 decision 1)

`serverdock agent --proxy` starts the embedded Caddy in a new **edge mode** of `internal/agent/proxy`:
- `:80` answers ACME HTTP-01 first. It redirects an app domain that has a certificate to `https://`, answers "being set up" (503) for one without, and answers 421 otherwise. There are no panel hosts and no probe path.
- `:443` serves the route list's app domains through the existing `serverdock_app` host-mode handler and one `reverse_proxy`. An unknown SNI gets no certificate, so the handshake fails. There is no panel leaf or fallback certificate.
- The tls app keeps every M4a rule: explicit `automate` names, every on-demand path denied, the catch-all policy, `disable_storage_clean`, no OCSP stapling. `DATA/caddy` on that server holds its ACME account and certificates (0700/0600).
- `--http-listen` and `--https-listen` (default `:80`, `:443`) can be changed for tests. The defaults need `CAP_NET_BIND_SERVICE` (plan 0032's unit grants it only with `--proxy`).
- The Phase 0 preview flags `--proxy-listen/--proxy-upstream` are removed. The S4 bench moves to `--proxy` (step 2).
- **The edge proxy needs the full `serverdock` binary** (`serverdock agent --proxy`). The slim `serverdock-agent` of plan 0032 has no Caddy (D-F).

**Why not route through the hub:**
- Every remote request would cross the hub's 1 GB VPS and the agent channel, which has 8 streams of 256 KiB each, shared with operations.
- Or the remote would have to publish container ports, the inbound surface ADR 0003 avoids.
- The hub would become a single point of failure for every app.

A server without `--proxy` runs workers only, which is the slim shape (S3).

### D2. The op table: a third scope, `EnrolledOK`

`agent.OpSpec` gains `EnrolledOK bool`. The zero value stays local-only.
- **`RemoteOK`:** any remote session. Only `hello` and `logs` (with the new ownership rule of D3).
- **`EnrolledOK`:** only a session that authenticated with a registry-held certificate (`cred.serial != ""`). `Session.openStream` refuses any other session after the existing per-op registry re-check, with the new `ErrLocalOnly` text: "this operation needs this server or an enrolled server" (it replaces "remote agents are read-only", `hub.go:510`).
- **Local-only:** everything else.

On the agent:
- `Mode` gains `ModeEnrolled`.
- **`ClientConfig` gains `Ops map[string]agent.Handler`**, and `runOnce` chooses the mode instead of hard-coding `ModeRemote` (`client.go:229`): `ModeEnrolled` when `Cert != nil`, else `ModeRemote`.
- `handlerTable` includes an `EnrolledOK` spec only in `ModeEnrolled` or `ModeLocal`, so both sides enforce the scope.
- `TestEnrolledAllowlistPinned` pins the exact set below. Adding an op needs a security review (plans 0032 and 0033 add theirs that way).

Timeouts are the existing table's unless marked **new**. Every op is bounded by the protocol caps (64 KiB request line, `MaxOpBytes` 4 MiB, the result cap). "Own" means the agent's own instance id (D3), never a value from the hub.

| Op | Scope | Arguments and limits (checked on the agent) | Result cap | Timeout | Idempotency |
|---|---|---|---|---|---|
| `server_info` **new** | EnrolledOK | `{}` | 4 KiB | 10 s | read. `instance`, `agent` (version), `caps` (≤ 16, ≤ 32 bytes each: `deploy/1`, plus `proxy/1` only with edge mode on), `docker {engine, api}`, `os`, `arch`, `mem_bytes`, `cpus`, `docker_root_free_bytes`, `proxy {on, http, https}`, `app_subnet`, `proxy_state {saved, reason}`, `now_ms` |
| `image_pull` | EnrolledOK | `ref` (policy rules); `stall_s` ≤ 600; `auth` ≤ `MaxRegistryAuth` (secret). **New** `allow_private` bool. The agent resolves the registry host itself: loopback, link-local and metadata addresses are always refused; private ones only with `allow_private`. `serveraddress` must equal the host. Free space must be ≥ `MinFreeBytes` | progress ≤ 20,000 lines | 30 min | yes |
| `image_inspect` | EnrolledOK | exactly one of `ref`, `image_id` | 32 KiB | 45 s | read |
| `network_ensure` | EnrolledOK | `name` must be `serverdock-<own instance[:8]>`. `subnet` empty means **the agent picks** (an existing own network: its subnet; else the first free /24 of its pool, `internal/netpolicy`, D3); otherwise it must equal the existing network's subnet. Foreign networks, other gateway modes and other options are refused | 16 KiB | **135 s (new; 45 s today)**: host read, network list, create, inspect | yes |
| `network_inspect` | EnrolledOK | own app network only | 64 KiB | 45 s | read |
| `project_network_ensure` | EnrolledOK | `name` = `ProjectNetworkName(own instance, project)`; `subnet` empty means the agent picks a free /25 the same way (an existing own network: its subnet). Internal network; options as today | 16 KiB | 135 s | yes |
| `network_remove` | EnrolledOK | an own project network; refused while any container is attached | 16 KiB | 135 s | yes (missing is success) |
| `container_create` | EnrolledOK | `name`; `spec`, re-checked by `policy.CheckCreateAgent` on the exact bytes; `ip` a free host address inside the own app subnet (not network, gateway, broadcast or Docker's dynamic range); `image_id`. **Remote-only refusals:** any bind mount, any `PortBindings` or published port, any network other than the own app network and own project networks. The agent sets `serverdock.instance` | 16 KiB | 135 s | yes: 409 for the same deploy attempt and image answers `existed` |
| `container_start` | EnrolledOK | `id` (64 hex), owned | 16 KiB | 45 s | yes |
| `container_stop` | EnrolledOK | `id`, owned; `grace` 0–300 | 16 KiB | 390 s | yes |
| `container_restart` | EnrolledOK | `id`, owned; `grace` 0–300 | 16 KiB | 390 s | no (it restarts); safe to repeat |
| `container_remove` | EnrolledOK | `id`, owned | 16 KiB | 45 s | yes (missing is success) |
| `container_inspect` | EnrolledOK | `id`; labels ours only; never `Env` | 16 KiB | 45 s | read |
| `container_list` | EnrolledOK | own instance only; complete or an error | 512 KiB | 45 s | read |
| `health_check` | EnrolledOK | `target` must be `ip:port` where `ip` is **the address of a running container carrying the own instance label**, checked against the agent's own filtered list (never a network, gateway or broadcast address); `kind` http or tcp; `path` (policy rules); `timeout_ms` ≤ 2,000 | 16 KiB | 45 s | read |
| `volume_ensure` | EnrolledOK | `name` = `sd-<own instance[:8]>-s<service>-<name>`, `service`; no driver options | 16 KiB | 135 s | yes |
| `volume_remove` | EnrolledOK | same rule; never forced; in use is a conflict | 16 KiB | 6 min | yes (missing is success) |
| `proxy_apply` | EnrolledOK | The complete state. **Remote-only rules:** `routes` must be empty. `domains` ≤ `MaxDomains`, and every upstream is **the address of a running container carrying the own instance label** (the agent's own list, one call per apply). `acme` may set only `directory` (`https://`) and `email`. `panel`, `uploaded`, `acme.ca_root_file` and `acme.issuer` are refused. Refused when edge mode is off. **New result fields:** `saved` (bool) and `save_reason` for `DATA/proxy-state.json` (D7) | 16 KiB | 20 s | yes: full state; no Caddy load when the config hash is unchanged |
| `cert_status` | EnrolledOK | `hosts` ≤ `MaxDomains` | 192 KiB | 10 s | read |
| `hello` | RemoteOK | unchanged | | | |
| `logs` | RemoteOK | unchanged arguments. **New (both remote modes): refused with `refused_unowned` unless the container carries the own instance label**, read from the same inspect that reads `Config.Tty` (`dockerapi.go:421–433` gains `Config.Labels` and `Id`). **The logs request then uses the inspect's 64-hex `Id`, never the name or prefix the caller sent** (R0031-3). Today `dockerapi.go:442` passes the caller's value, so a name re-pointed between the two calls could read another container. `TestLogsUseInspectedID` | | | |

**Stays local-only** (refused by the hub and missing from every remote table): `events`, `container_ports`, `tls_cert_put`, `tls_cert_drop`, `tls_cert_list`, `backup_run`, `backup_verify`, `backup_restore`, `image_list`, `image_remove`, `image_distribution`, `disk_usage`, **`docker_inventory`** (D-D), `docker_volume_sizes`, `docker_prune_preview`, `docker_remove_foreign`.

### D3. The agent assumes a hostile hub (ADR 0030 decision 3)

**Ownership and checks:**
- **Its own instance id:** `DATA/instance`, 32 lowercase hex from `crypto/rand`, written once with `O_EXCL|O_NOFOLLOW`, mode 0600, under the `DATA/identity` directory rules.
  - It is kept across `agent enroll --force` and never read from a request.
  - Every ownership rule uses it: container, volume and network names and labels, `logs`, upstream and health targets.
- **`agentops.Deps.Remote`** turns on the remote-only refusals of D2. The remote agent builds its handlers with `Remote: true` and `BindCheck: nil` (binds off), and never with `S3Dial`, the uploads manager or `AllowLoopbackRegistry`. `TestRemoteDepsAreLeastPrivilege` checks the wiring.
- **Subnet choice moves to an agent-side package, `internal/netpolicy`.** `ChooseSubnet` (`subnet.go:79`), `HostNetworks` (105) and `firstFree25` (`projectnet.go:279`) move there, with no import from the control plane. The hub's local path and the agent call the same code; nothing is duplicated.

**What the agent never logs or returns:**
- Before it logs or returns any error, each op builds a **per-op redactor** from the request's secret material: `Env` values in `container_create`, and the `auth` value in `image_pull`. The redactor uses the forms `internal/redact` already handles. `internal/redact` has no control-plane imports, and `TestAgentSideImportsNoControlPlane` keeps it that way.
- Docker error text is then passed through `CleanText` and cut to 256 bytes.
- The `op failed` log line carries the op name and that cleaned text, never the arguments.
- `DATA/proxy-state.json` has no secret, because uploads are refused on remote servers.

**Honest limits (written into ADR 0030 and `security.md`):**
- A compromised hub can run unprivileged, policy-checked containers with any public image on an enrolled server, and change its app domains.
- **Containers it starts can reach that host's network services and cloud metadata addresses.** ServerDock does not block egress. An optional `DOCKER-USER` metadata block is a later item.
- **Docker keeps environment values in plain text** in the container's `config.v2.json` on that host. Anyone with Docker or root access there can read them.
- It cannot use this op set to mount host paths, publish ports, join host networks, or touch another install's objects.
- **Registry address check (security follow-up C1):** loopback, link-local and metadata addresses are refused as resolved by the agent; DNS rebinding, registry redirects and token realms, which dockerd follows, are not covered.

### D4. Capabilities, version skew and clock skew (ADR 0030 decision 7)

- `hello` stays frozen and `ProtocolVersion` stays 1. `server_info` returns capabilities: `deploy/1` (the network, container, volume, health and pull ops) and `proxy/1` (`proxy_apply` and `cert_status`, only with edge mode on). Plans 0032 and 0033 add `upgrade/1` and `identity/1`.
- The resolver (D6) sends an op only when the last `server_info` lists its capability. **Rule for later milestones:** a new optional argument field is sent only when the agent lists the capability that introduced it.
- **An agent older than M10b** answers `server_info` with `invalid: unknown op`. The panel shows "Agent needs an upgrade (it can only send logs)", and any deploy or domain request for it is refused when asked (409). Logs keep working.
- **An agent newer than the hub** is accepted: fields only grow behind capabilities.
- The Servers page shows the agent's version beside the hub's and flags a difference; a difference alone refuses nothing.
- **Clock skew:**
  - `offset = now_ms − midpoint` of the call, with the round trip as its error bound.
  - Over 120 s it is a warning and a Needs attention entry.
  - It is never used in a decision.

### D5. Data model: migration `0019_remote_servers.sql` (D-A: the project owns the server)

```sql
-- A project runs on one server: set when the project is created, never changed. NULL: this server.
ALTER TABLE projects ADD COLUMN server_name TEXT COLLATE NOCASE REFERENCES servers(name) ON DELETE RESTRICT;
CREATE TRIGGER projects_server_fixed BEFORE UPDATE OF server_name ON projects
WHEN ifnull(OLD.server_name, '') <> ifnull(NEW.server_name, '') COLLATE NOCASE
BEGIN SELECT RAISE(ABORT, 'a project cannot change server'); END;
DROP INDEX projects_subnet;
-- An expression has no column collation in SQLite, so ifnull(...) would compare BINARY: say NOCASE.
CREATE UNIQUE INDEX projects_subnet ON projects(ifnull(server_name, '') COLLATE NOCASE, subnet) WHERE subnet IS NOT NULL;
CREATE INDEX projects_server ON projects(server_name) WHERE server_name IS NOT NULL;

-- History: the server a deploy ran on, copied from its project in the enqueue transaction. No FK.
ALTER TABLE deploys ADD COLUMN server_name TEXT COLLATE NOCASE;
DROP INDEX deploys_ip_live;
CREATE UNIQUE INDEX deploys_ip_live ON deploys(ifnull(server_name, '') COLLATE NOCASE, ip)
  WHERE ip IS NOT NULL AND status IN ('queued', 'running');

-- Registry credentials go only to the servers listed here; this server always may.
CREATE TABLE registry_servers (
  registry_id INTEGER NOT NULL REFERENCES registries(id) ON DELETE CASCADE,
  server_name TEXT NOT NULL COLLATE NOCASE REFERENCES servers(name) ON DELETE CASCADE,
  PRIMARY KEY (registry_id, server_name)
) STRICT;

ALTER TABLE servers ADD COLUMN instance_id  TEXT;  -- 32 lowercase hex; recorded at the first server_info after (re-)enrollment
ALTER TABLE servers ADD COLUMN app_subnet   TEXT;  -- the /24 the agent picked; cleared only by re-enrollment
ALTER TABLE servers ADD COLUMN info_json    TEXT;  -- the last server_info (≤ 4 KiB), its time and the clock offset
ALTER TABLE servers ADD COLUMN last_seen_at TEXT;  -- end of the last session or sync
```

**Design rules:**
- **The project owns the server** (D-A). Services have no server column: every reader reaches the server through `services.project_id → projects.server_name`.
  - The project is created with a server. Projects are created only by `services.create`, through `INSERT OR IGNORE INTO projects` (`services.go:1195`); there is no project-create action. After that the server cannot change.
  - An empty project is deleted with its last service (`delete.go:397`). Creating a service later under the same project name makes a new project, which may be on a different server. The New service form and the guide say so.
  - Service DNS is a per-host network, so a project cannot span servers.
  - The draft's `services_one_server_per_project` and `services_server_fixed` triggers are dropped.
- **Server names are stored in the registry's canonical spelling** (R0031-1). Writers copy `servers.name` as read from the `servers` row, never the user's input. The columns and the two unique expression indexes are also `COLLATE NOCASE`, so a stray spelling cannot create a second key. `TestServerNameMixedCaseSharesIndexes` inserts `Web1` and `web1` rows for the subnet and the live IP, and expects the unique violation.
- **`NULL` is this server.** `local` can never be a `servers` row, and SQLite allows `ADD COLUMN … REFERENCES` only with a `NULL` default. Existing rows stay local with no rewrite. Code reads it as `Server{Local bool; Name string}` and never compares the string `local`.
- **Project subnets are unique per server.** Two servers may use the same /25 (`TestTwoRemoteServersPickSameProjectSubnet`). For a remote project the agent picks the subnet and the hub records it; the "never changed afterwards" rule holds, except after re-enrollment (next point).
- **Re-enrollment** (`servers.add` with `reenroll`, consumed by a new certificate) clears `instance_id`, `app_subnet`, `projects.subnet` for that server's projects, **and that name's `registry_servers` rows** (X0031-2). This happens in the same transaction that records the new certificate (D-C). A new machine under an old name therefore never inherits registry credentials. The re-enroll dialog names the registries whose permission will be cleared. The next sync records what the agent reports. On the same machine the agent's kept instance id and existing networks give back the same values (D2: "an existing own network: its subnet").
- **Services on a revoked or offline server keep their rows.** The hub never marks them failed or stopped. Their state is computed when read (D6).
- **`registry_servers`:** with no row, a registry's credentials are sent to this server only. `registries.set_servers` (D11) edits the list. The pull at the check stage refuses with a reason when the image's registry has credentials not allowed for that server (D8).

### D6. The control plane per server: the ops resolver, readers, the bundle, the sync and honest state

**1. Every local reader is scoped to this server** (blocker in review). Each reader below gains `server` scoping through `projects.server_name`: `IS NULL` for the local instance, `= ?` for a server's bundle.

| Reader | File:line | Local scope | Remote |
|---|---|---|---|
| `Routes.rows` | `routes.go:740–746` | `p.server_name IS NULL` | that server's bundle |
| `Routes.domainRows` | `domainroutes.go:248` | the same (panel domain always local) | that server's bundle |
| `Reconciler.loadServices` | `resync.go:124` | the same | the sync (item 4) |
| allocator's used addresses | `alloc.go:135–136` | `deploys.server_name IS NULL` and local projects | that server's allocator view |
| restart check | `restartcheck.go:78` | local only | not run (no host restart watch for remote servers) |
| keep set for image clean-up | `keepset.go:61` | local only | none (remote clean-up deferred) |
| auto-update | `autoupdate_run.go:200, 475, 649` | unchanged for local | the digest check runs as today. The update deploy goes through the resolver. The "databases in the project" backup-first rule never applies to a remote project (no remote databases) |
| metrics and OOM | `metricsaction.go:104, 210`, `OOMTracker` | local only | **"not available"** for remote services, never zero |
| the job end hook | `server.go:744` `OnDone` → local `ResyncService` | local services only | a remote job ends with the per-service resync of item 5 |

`TestRemoteRowsNeverReachLocalReaders` makes one local and one remote project. It checks that the remote rows reach none of local `Routes`, the reconciler, the restart check, the keep set or metrics, and that remote metrics read "not available".

**2. The per-server runner bundle.** For a remote server, `RunnerConfig` (`runner.go` 40–118) is filled as follows:

| Field | Local (unchanged) | Remote server |
|---|---|---|
| `Ops` | local session | the resolver's session-bound `Ops` (item 3) |
| `Alloc` | local allocator | an allocator over that server's `app_subnet`, its `network_inspect` and `deploys.server_name = name` |
| `Tracker`, `Routes` | local `Routes` and state map | that server's `Routes` (route lock, state map, applier through its `proxy_apply`); an empty route list counts as applied without `proxy/1` |
| `Net` | `Booter` (app network) | a small `NetControl` over the sync's network result (`NetworkStatus` from the last sync; `Run` = `network_ensure`) |
| `AppNet` | `meta.app_subnet` | `servers.app_subnet` (from the agent) |
| `Instance` | install id | `servers.instance_id`; empty fails closed ("not synced") |
| `Projects` | `ProjectNets` with the hub's pool | `ProjectNets` with an empty subnet request, recording the agent's choice |
| `Host` | `Engine` facts | `mem_bytes` and `cpus` from `server_info`; missing totals fail closed (as locally) |
| `OOM` | `OOMTracker` | `nil`: OOM is "not available"; the health gate's OOM reason is never given for remote containers |
| `KeepLog` | local deploy logs | the same `DeployLogs`, reading the tail through the remote `logs` op (`follow:false`) |

Bundles are created when a server's session first passes its re-check, and dropped when the server is revoked. Their size is bounded by the 100-service install cap.

**3. The ops resolver** (`internal/deploy/serverops.go`). `For(ctx, server)` is called **at job start, before the project lock**:
- **This server:** the in-process session, as today (the `localCaller` wait of at most 500 ms is kept).
- **A remote server:**
  - The row must be `enrolled`, with a session whose serial is the row's (plan 0033 also accepts the `next` serial). Otherwise `ErrServerOffline`, `ErrServerRevoked` or `ErrServerPending`.
  - If that session's sync has not finished, the resolver **waits on `Session.Synced(seq)` for at most 60 s**, then fails `ErrServerSyncing` (transient: the job's retry path).
  - The last `server_info` must list the needed capabilities (`ErrAgentTooOld`).
  - The recorded `instance_id` must equal the session's reported one for any mutating op (`ErrInstanceChanged`: "re-enroll this server", D-C).
- The returned `Ops` is **bound to that session's `Seq`**. A replaced or closed session fails every later op with `ErrServerDisconnected`, also after a reconnect. A session replaced by a renewal or an upgrade maps to `ErrServerDisconnected`, **never** to `ErrRevoked` (D-H).
- **The ops-in-use gate (D-H):**
  - Each bundle has one counter, `inUse`. `For` increments it for the job and the job's end decrements it; the sync holds it too.
  - `TryExclusive()` (used by plan 0032's upgrade and plan 0033's renewal) succeeds only at zero. While it is held, `For` fails `ErrServerBusy` (transient).
  - A busy server refuses an upgrade with 409 ("a deploy is running on web1") and makes the daily renewal skip until the next day.
  - Live log streams are not counted: a cut stream ends visibly and the viewer can reconnect.
- **Lock order** (`internal/deploy/locks.go`, `testhooks` build): **project → service → allocator → route**, unchanged. The resolver wait comes before any of them. Route locks are per server.

**4. The sync** (`internal/deploy/serversync.go`; D-B):
- **Where it runs:** on the session's **existing hello goroutine** (`attachAs` `drain.Go`), right after `hello` and only after the post-attach re-check has passed.
- **Hooks:** the hub gets `OnAttach` and `OnDetach` hooks, called only for sessions that passed the re-check. The "agent connected" log line moves after the re-check's success (it was logged at `hub.go:363` even after a failed re-check). A failed re-check logs only the refusal.
- **Bounds:**
  - **The session context (R0031-2).** `s.hello(ctx)` gets the request context (`hub.go:370`), and that context does not end when the yamux session closes; `attachAs` itself waits on `ys.CloseChan()` (389–392).
    - The sync therefore runs on a context that is **also cancelled when `ys.CloseChan()` closes** with no extra goroutine (Y2, reviewer round 3): `attachAs` derives `sctx, cancel` before `drain.Go(func(){ s.hello(sctx) })`, and calls `cancel()` from the existing `AcceptStream` drain goroutine when it returns (`hub.go:373-378`) and again right after the `select` on `ys.CloseChan()` / `ctx.Done()` (389–392), always **before** `drain.Wait()` in the defer (379–382). `context.AfterFunc` cannot watch a channel, so it is not used. `TestSyncStopsWhenSessionCloses` includes a session that closes while its sync waits for a semaphore slot: the handler returns at once.
    - A replaced or dropped session's sync stops at once instead of running its remaining ops until each fails.
    - `TestSyncStopsWhenSessionCloses`.
  - **A global cap of 4 concurrent syncs (F8).** One buffered-channel semaphore in the hub, taken on the hello goroutine before the sync's first op, and released at its end.
    - The wait for a slot ends with the session context. The 3-minute bound (Y-9; 10 minutes in Revision 2) starts after the slot is taken.
    - A waiting session counts as not synced, so the resolver's 60 s wait and `ErrServerSyncing` apply.
  - The sync is bounded by a 3-minute context (`SyncBound`, Y-9) derived from that session context. It holds `inUse` while it runs. There is no job kind, no extra goroutine and no in-memory mutex. One `Session.syncing` flag (compare-and-swap) stops a second concurrent sync on the same session.
- **Steps, in the order of the local resync** (`resync.go`: settle, routes, finish):
  1. `server_info`: record `info_json` and the offset. Record `instance_id` when it is NULL. When it differs, mark the session `instance_changed` (X0031-1):
     - **The sync stops after step 3's reads.** It changes no flags, and **step 4's route apply is skipped**: the hub must not send another machine the routes, upstream addresses or domains of the recorded one.
     - Nothing is sent until re-enrollment.
     - It raises a **takeover-class alert** `server_instance_changed` (the M8 engine, deduplicated hourly, the same severity as plan 0033's session-takeover alert) and the Needs attention entry: "web1's Docker identity changed. If you did not reinstall or move it, revoke it; otherwise re-enroll it".
     - `TestInstanceChangedSkipsRouteApplyAndAlerts`.
  2. `network_ensure` (recorded subnet, or empty on the first sync, recording the agent's choice). A refusal is stored as the server's attention reason.
  3. `container_list` and inspect, then **settle the database flags**: a committed deploy whose job ended with an unknown outcome is finished in the database; `app_safe` is raised; stop-first candidates are flagged. The shared `resync.go` code takes an `Ops`, a server and a per-server state map. Services held by a running job are skipped (`TryLock`).
  4. **Apply that server's routes and confirm** (`proxy_apply` with `proxy/1`; without it an empty list counts as applied). Record `saved`/`save_reason` (D7).
  5. **Finish:** remove uncommitted candidates (in a stop-first gap, before the old version starts), orphans (own instance, no row) and the old containers of finished deploys, and start live containers that are stopped.
  6. Plan 0033: renewal, if due, as the last step (under the gate).
  7. Mark the session synced (`Synced` records the `Seq`) and write `last_seen_at`.
- **Check now:** `servers.sync` calls the same entry point in the request (bounded by the same 3 minutes). It answers 409 when the server is offline or a sync is running.
- **Disconnect:** `OnDetach` writes `last_seen_at` and queues one `server_offline_check` job (system kind, `run_after` now + 5 min, at most one queued per server, on the scheduler's existing timer). If the server is still disconnected when it runs, it raises `server_offline` (the M8 engine, deduplicated hourly); the next sync closes it. A flapping agent costs at most one queued row.

**5. After each remote job** (deploy, restart, redeploy, rollback, delete):
- When its server's **current** session is synced, the job's end runs a per-service resync inline through the resolver. It is bounded by 2 minutes, and the job's worker holds no lock while it runs.
- When the session is not synced, nothing is queued: that session's sync covers the service.
- Plan 0033 adds: after that resync, the renewal-only entry runs when a renewal is due and was skipped.

**6. Honest state** (computed when read):

| Server state | When | Shown | Services on it |
|---|---|---|---|
| This server | always | "This server" | as today |
| Pending | token issued, unused | "Waiting for enrollment (token expires 14:30)" | none possible |
| Connecting | session up, sync not done | "Connected, checking…" | last state seen in this process, marked "checking" |
| Connected | session synced | "Connected · checked 2 min ago" | the sync's and later ops' state, with its time |
| Agent needs an upgrade | session up, no `server_info` | "Connected, but its agent (0.x) can only send logs" | `unknown` |
| Instance changed | reported id ≠ recorded | "Its Docker identity changed: revoke it, or re-enroll it if you reinstalled or moved it" (D-C), with the clean-up pointer; the `server_instance_changed` alert | `unknown` |
| Offline | enrolled, no session | "Offline since 13:02" (or "not connected since ServerDock started") | `unknown`, with the last state seen in this process and its time |
| Revoked | revoked | "Revoked: ServerDock no longer manages it; its apps may still run there" | `unknown` |

`services.runtime` calls `container_inspect` on the service's server when it is connected. Lists and the Overview show the state map's value with its age. Remote metrics and OOM show "not available".

### D7. The remote server without the hub (ADR 0030 decision 6)

- **The result is the truth.** After each successful `proxy_apply` the agent writes the arguments to `DATA/proxy-state.json`, a **versioned** file: `{"v":1,"applied_at":…,"args":{…}}`, 0600, `.tmp` + fsync + rename, at most 1 MiB.
  - A failed write does not fail the apply. The result carries `saved:false` and `save_reason` (cleaned), which the server page shows under Needs attention ("routes are live but not saved; after a restart of web1 its apps wait for the hub").
- **At start**, with edge mode on, the agent reads the file before it dials. An unknown `v`, a parse error or a failed `proxy_apply` check means it starts with no routes and logs why. A file it can read but with fields it does not know (from a newer binary) is applied only for the fields of its own version (`v` 1 fields are fixed; later versions add fields behind a higher `v` that an older binary refuses whole). Plan 0032 keeps a copy for rollback.
- Containers use `unless-stopped` and static addresses (M3a), so a remote server that reboots while the hub is down serves its apps again. Caddy renews certificates without the hub.
- The sync on the next connect replaces the saved state with the database's.
- **`GOMEMLIMIT` by mode:** 20 MiB without `--proxy`, 80 MiB with it, always below the unit's `MemoryHigh` (plan 0032's units: 48 MiB and 128 MiB). S4d measures CPU under a load run.
- **Drain before redial** (an invariant, already true in `session.go`): `Serve` waits for every handler of the old session (`handlers.Wait()`) before it returns, so `RunClient` never redials while an old op still runs. `TestAgentDrainsOldSessionBeforeRedial` pins it.

### D8. Deploys on a remote server

- **Where it is chosen:**
  - **The server is part of the project choice** (R0031-4). In New service, the project field picks an existing project, which shows its server read-only, or names a new one, which shows the "Server" select.
  - `services.create` takes `server` (optional; default this server). Inside the insert transaction, after `INSERT OR IGNORE INTO projects` (`services.go:1195`), it **reads the project's `server_name` back**:
    - when the row was just inserted, the server is the one named;
    - when the project already existed and the named server differs, it answers **409** "project shop is on web1; choose web1 or another project name". This also covers two creates racing on one new name.
  - `TestCreateIntoExistingProjectOtherServerIs409`.
  - Only image sources may be on a remote project; git, Compose and databases answer 409 with the reason.
  - The server must be `enrolled`. `deploy: true` needs it connected (D10).
- **Settings refused for a remote service** (on save, and again at the check stage), each with the server and the alternative: `public_port`, bind mounts, uploaded certificates on its domains. Named volumes, resources, health settings, strategies and env all work.
- **Stages:** the M3a/M3b runner's, unchanged, over the remote bundle (D6 item 2):
  - `pull` runs **on the remote server, from the registry**. Images never pass through the hub.
    - The registry credential is sent only if `registry_servers` allows that server (or the server is this one); otherwise the check refuses: "the credentials stored for ghcr.io are not allowed on web1 (Settings › Registries)".
    - The hub's rule-10 address check runs as today, and the agent checks the address again (D2).
  - `check` builds network and volume names from `servers.instance_id`, and checks resources against `server_info`.
  - `start`, `health`: `health_check` targets the candidate's address (an own running container).
  - `switch`, `commit`, `drain`, `stop_old`: the switch is a table swap in the remote Caddy; the commit is the same database transaction; the old container stops only after the commit. Switch and commit run on a context cut off from the job.
- **Env and secrets:**
  - They are decrypted at the check stage, as today.
  - Values travel only inside `container_create`, and the registry credential only inside `image_pull`, over TLS 1.3 mTLS, with no second seal (ADR 0030 decision 4).
  - They are never written to the job payload, a log, an audit row or a reason.
  - The hub's redactor applies as today, and the agent redacts its own errors (D3).
  - `TestRemoteSecretsNeverLeak` runs a sentinel through every failure path, including the agent process's own log.
- **Logs:** live logs and kept tails use the remote `logs` op (ownership checked on the agent). Offline: the live view says so; kept tails still show.
- **Restart, redeploy, rollback, delete** run through the resolver.
  - `services.delete` needs the server connected.
  - For a **revoked** server, `forget: true` (admin, destructive, typed confirmation of the service name) removes the rows and says the containers and volumes there were not touched. `forget` is refused in any other state.
- **Auto-update and webhooks** queue ordinary deploys; offline means `failed` with `server_offline`, never a retry loop.

### D9. Domains for a remote app

- A domain of a remote service goes into its server's route list. The panel domain is always this server's. Names stay unique per install.
- ACME only, and on a remote server **Let's Encrypt only** (production and staging, exact directory URLs: the agent refuses any other directory, and ZeroSSL because a remote server cannot be given External Account Binding; see the deviations below). Test certificates (`domains.set_test_certs`, checked against that server's `cert_status`) and the D10a restart budget work unchanged: the budget is counted in the hub before each `proxy_apply`, per name. The event-fed `domains_pause` job does not run for remote names; the budget bounds them (ADR 0030).
- **Certificate state** comes from `cert_status` on that server, read by the domain page and its Poller (M4a, only while open) and by the daily expiry check once per connected server. Offline: "unknown (web1 is offline)", never "valid".
- `domains.check` on a remote domain **answers 409** "checking a domain of a service on web1 is not available yet" (built that way: it would compare DNS with this server's addresses and probe this server; the DNS-against-the-session-address part described in earlier revisions was not built, see the deviations). Without `--proxy`, adding a domain is refused with the fix.

### D10. Failure modes

| Event | Hub | Remote server | Shown |
|---|---|---|---|
| Disconnect during `pull` or `check` | `ErrServerDisconnected`; the existing transient retry once (15 s). If the agent is back and synced when the retry runs, it runs on the new session; if the agent is still down, the deploy fails `server_offline` with `app_safe` unknown (plan 0036) | nothing changed (maybe a pulled image) | Failed `server_disconnected` (`server_offline` if the agent is still down), `app_safe` yes (unknown when still down) |
| Disconnect after `start`, before `switch` | fails; candidate kept | old serving, candidate unrouted | Failed, `app_safe` yes; the sync removes the candidate |
| Disconnect during `switch` | no commit; `keep` the candidate; `app_safe` unknown | its table may point at the (healthy) candidate | Failed `server_disconnected`, `app_safe` unknown; the sync re-applies the database's routes, then removes the candidate |
| Disconnect at a stage boundary after the switch's proxy apply | the deploy commits (the commit is database-only) and **succeeds** with the warning "the proxy did not confirm the final routes" (plan 0036). A failure **inside** the switch's own `proxy_apply` is the row above (`TestRemoteDisconnectDuringSwitch`) | the new version is routed or not; the sync settles it | "Succeeded" with the warning |
| Disconnect after `commit` | **succeeded**; drain and `stop_old` left to the sync | both running, new one routed | "Succeeded; the previous version is removed when web1 reconnects" |
| Disconnect in a stop-first gap | fails; `app_safe` no | maintenance page, old stopped | Failed, ◆ Needs attention; the sync removes the candidate, starts the old version, applies routes |
| **Reconnect and sync while a job holds the service lock** | the job's next op fails `ErrServerDisconnected` (bound to the old `Seq`); the sync skips that service (`TryLock`); the job ends and its inline per-service resync (D6 item 5) settles it on the new, synced session | | Failed as in the matching row above; settled within seconds of the job's end |
| Server not yet synced when a job starts | the resolver waits ≤ 60 s for `Synced`, then `ErrServerSyncing` (transient retry) | | "web1 is still being checked; retried" |
| Hub restart mid-deploy | `ResolveInterrupted` (database only); the sync on reconnect settles containers | apps keep running | Failed (interrupted by restart); settled at the sync |
| Agent restart or server reboot | session ends, then a sync | saved routes applied at start (D7), containers restarted by Docker | Offline → Connecting → Connected |
| Routes applied but not saved | the apply result is the truth | live routes; after a restart, none until the hub | Needs attention with `save_reason` |
| Hub down for hours | nothing runs for that server | apps serve, certificates renew | Offline until the sync |
| Revoke during a deploy | the next op, or the health gate, ends the deploy `server_revoked` **at once** (plan 0036 D3: `boundCaller` reads the registry when its session is gone); nothing more is sent | unchanged | Failed; Revoked |
| Agent crash (SIGKILL) | An agent crash also stops that server's proxy. Nothing serves until the agent restarts; then it serves its saved routes until the sync. Only a crash inside the switch's own `proxy_apply` can leave a saved, uncommitted candidate serving | the containers keep running | Offline, then Connected |
| New machine under the same name (instance changed without re-enrollment) | mutations refused (`ErrInstanceChanged`); the sync skips the route apply; the takeover-class alert | nothing sent | "re-enroll this server"; the guide shows how to remove the old instance's containers (`docker rm -f $(docker ps -aq --filter label=serverdock.instance=<old>)`) |
| Registry read error | `ErrRegistryUnavailable`, the session stays; transient retry once | | "try again" |
| Agent missing a capability | refused when asked for (409) | | Agent needs an upgrade |
| Clock skew | measured, warned over 120 s, never used | ACME may fail | warning |
| Stream cap (8) | `ErrTooManyStreams`; transient retry once | | "web1 is busy" |
| Disk below `MinFreeBytes` | `image_pull` fails `disk_full` | | Failed with the free space; Needs attention |
| Compromised or broken agent | strict parse, caps, cleaning; affects only its own services and the hub's view | | |

No job waits for a server beyond the 60 s sync wait. An op on a missing session fails at once.

### D11. Actions

| Action | Risk / scope | Flags | Change |
|---|---|---|---|
| `servers.list` | read | | a first row for this server (`kind: local`); per server: `status` (D6 table), `projects`, `services`, `agent_version`, `hub_version`, `caps`, `docker_version`, `clock_offset_s`, `docker_root_free_bytes`, `last_seen_at`, `attention` |
| `servers.get` **new** | read | | `{name}` (or `local`): the above plus `instance_id`, `app_subnet`, `cert_not_after`, `enrolled_at/from`, `proxy_state`, its projects and services with state and state time |
| `servers.sync` **new** | mutate / write | | `{name}`: the sync now (D6 item 4); 409 when offline or a sync is running |
| `servers.add`, `servers.revoke` | unchanged | | the revoke dialog names the projects on the server and says they keep running unmanaged. A consumed re-enrollment clears the instance, the app subnet, the project subnets and the name's `registry_servers` rows (D5). The re-enroll dialog names the registries that will be cleared (X0031-2) |
| `registries.set_servers` **new** | mutate / admin | **Sensitive, SessionOnly** | `{host, servers[]}`: the servers this registry's credentials may be sent to. The audit row names the servers, never the credential |
| `registries.list` | unchanged | | `servers` per registry |
| `services.create` | unchanged | | `server` (for a new project); the D8 refusals |
| `services.delete` | unchanged | | `forget` (D8) |
| `services.list`, `services.get`, `services.runtime` | unchanged | | `server`, `server_status`, state time; `metrics: "not_available"` for remote |
| `services.deploy` and friends, `domains.add` | unchanged | | refused when asked for while offline, revoked, pending, too old, instance-changed or syncing past the wait (409, reason and fix) |

**MCP:** read tokens see the read actions as today. Strings that come from a remote agent (`server_info` text fields, `cert_status` issuers, agent error texts) are marked in MCP output as **coming from the remote server, untrusted**, as logs already are (ADR 0006). `docker.inventory` is unchanged (local only, D-D).

### D12. The Servers page and per-server views

Plan 0029 places **Servers** in the sidebar's Infrastructure group. Its URL becomes **`/servers`**. `/settings/servers` is a client-side redirect (`replaceState`, focus to the new `h1`), and the Settings home card links to `/servers`.

- **`/servers`:**
  - Header: `h1` "Servers", the subtitle "Where your apps run", and the primary action "Add server" (the existing dialog).
  - `ResponsiveTable` with columns Name, Status (icon + text), Projects, Services, Agent (version, "upgrade" flag), Certificate (expiry, flagged at 30 days or less), Last seen. "This server" is the first row.
  - Empty state: "Only this server so far", with the guide link. With the agent listener off, the M10a message.
- **`/servers/[name]`:**
  - The status line in `role="status"`, updated only by Check now and on load.
  - **Status:** a definition list (connection, checked at, agent vs hub version, Docker, CPUs and memory, free disk, clock offset, certificate expiry, enrolled at/from, instance id, routes saved). Unknown values say "unknown" and why.
  - **Needs attention:** one line per reason, each with its fix.
  - **Projects and services on this server.**
  - **Actions:** Check now (announced), Re-enroll, Revoke.
- **New service** (image source):
  - A "Server" select, tied to the project field (R0031-4) and shown when at least one server is enrolled and the project name is new. Each option carries its state.
  - An existing project shows its server read-only.
  - A hint under the project field: "a project's server is fixed; if all its services are deleted, the name can be reused on another server". Choosing a remote server hides Public port and Bind mounts with a one-line reason.
- **Settings › Registries:** "Servers allowed to use these credentials", a checkbox group (this server checked and fixed).
- **Project and service pages:** "on web1" in the header. When the server is not connected, a banner gives what is known and since when, and deploy buttons are disabled with the reason as visible text. Metrics show "Not available for servers other than this one yet".
- **Overview › Needs attention:** one entry per server reason.
- **Accessibility:**
  - axe in the eight Playwright projects;
  - native selects and checkboxes with visible labels;
  - status icons `aria-hidden` with the text present;
  - focus returns to the trigger after dialogs;
  - the checklist `docs/accessibility/m10b-servers-checklist.md`.
- **Polling:** none added.

### D13. Retiring the shared agent token (ADR 0030 decision 8)

- **Removed:** the token path in `Hub.ServeHTTP` (`authorized`, `tokenNameFree`, `?id=`), `token.go` and `hub.ValidateToken`, the server's generation of `DATA/agent.token`, the token check in server flag validation (`server.go:397–401`), the agent's `--agent-token-file` and `SD_AGENT_TOKEN`, and the shared-token branch of `stillValid`.
- **The hub's answer:** `ServeHTTP` without a client certificate answers **401** "the shared agent token was removed in ServerDock <version>: enroll this server (docs/guides/add-a-server.md)", counted on the failure limiter.
- **The server's `--agent-token-file` flag stays accepted and ignored for at least one release** (`server.go:215`), so an existing unit or `server.env` still starts.
  - It logs one warning at start ("no longer used; remove the flag and delete the file").
  - `SD_AGENT_TOKEN` and a leftover `DATA/agent.token` get the same warning.
  - `serverdock doctor` lists them.
  - `doctor --bundle` keeps excluding `agent.token` while the file may exist (`doctorbundle.go:203`, the list stays, with a comment).
  - The flag is removed in a later release, named in the changelog.
- **The agent** without `DATA/identity` exits 78: "this server is not enrolled: run serverdock agent enroll (the shared token was removed in <version>)".
- **Migration path** (guide and changelog breaking-changes entry):
  1. Before upgrading the hub, add each token agent's name in Servers › Add server.
  2. Run the printed command on that host.
  3. Restart the agent without the token.
  An M10a hub accepts both, so the order is free. Phase 1 remote agents could only send logs, so no app is affected.
- **Tests and bench:** they use `hubtest.EnrolledAgent(t, name)`, and the bench enrollment sequence of step 2.

### D14. Footprint budget (D-G)

| What | Budget | Gate or test |
|---|---|---|
| Hub idle, no remote server (S2) | no change (≤ +0.3 MB noise) | CI S2 gate, tripwire 80 MB |
| Hub heap per connected server | **≤ 300 KiB** | **`TestHeapPerEnrolledServer`**: **`HeapInuse + StackInuse`** (F7: the session goroutines' stacks count), with 0 and with 3 fake enrolled agents (synced, with 20 services each), after a warm-up server. The fake agents share the process, so one measure holds both ends. **Measured at step 14 (median of five runs, four invocations):** 261 to 285 KiB for both ends with the sync; 69 to 88 KiB for a bare session with no sync (both ends); the hub's share, taken as the total less half of the bare session (the agent's end), **217 to 242 KiB, inside 300 KiB**. A single run varies from 170 to 530 KiB (whole spans, and the first run in a process pays one-time costs), which is why the test takes the median of five and asserts the hub's share ≤ 300 KiB and the total ≤ 400 KiB. Earlier single runs read 402 to 504 KiB in total on this machine. **Limits of this measurement:** it is a regression tripwire, not real RSS (`HeapInuse + StackInuse` counts whole spans); the "half the bare session" step assumes both ends are symmetric; the assertion is on the median of 5, and single runs reach 389 to 464 KiB |
| Reconnect burst (F8) | **at most 4 syncs at once** (global semaphore, D6 item 4). Each sync holds about 8 MB transiently (container list, inspects, the route state), so the **peak is about 32 MB above idle** whatever the number of servers, against the hub unit's `MemoryMax=384M`. Up to 16 servers reconnecting after a hub restart sync in at most 4 waves | **`TestReconnectBurstSyncCap`**: 16 fake agents connect at once; at most 4 syncs overlap; the peak `HeapInuse` delta is recorded and stays ≤ 40 MB |
| Hub goroutines per server | the M10a session only; **the sync runs on the existing hello goroutine** (D-B) | `TestNoGoroutinePerServerBeyondSession` (0 and 3 agents, after sync) |
| Hub background work | none at idle. Per disconnect: at most one queued `server_offline_check` row (scheduler timer) | one Background work row |
| Remote node with edge mode, no domains (S4) | ≤ **+1.0 MB** over the current median 48.0 MB (tripwire 50 MB), **median of ≥ 3 runs** | CI S4 gate; above +1 MB needs a written reason and `footprint` review |
| Remote node with one domain (S4d) | report only; RSS and **CPU under a 60 s load run** | Pebble in CI |
| Hub with 3 enrolled agents (S12) | report only: RSS delta per server ≤ 1 MB, idle CPU unchanged | needs step 2's bench enrollment sequence |
| Agent-side packages | no control-plane import | `TestAgentSideImportsNoControlPlane` (`internal/agent/...` except `proxy`, `internal/agentops`, `internal/policy`, `internal/netpolicy`, `internal/redact` contain none of `internal/store`, `internal/deploy`, `internal/actions`, `internal/servers`, `internal/jobs`, `modernc.org/sqlite`) |
| Release binary (`-tags spa`, gzip -9) | ≤ **+120 KB** | **the CI size check of step 1** against the 23 MB ceiling (the last local measure was 22.72 MB). **Measured at step 14: 22,891,627 B** (`CGO_ENABLED=0 go build -tags spa -trimpath -ldflags "-s -w"`, `gzip -9 -c | wc -c`), 108,373 B under the ceiling, so the ceiling stays 23,000,000 B Pre-agreed rule: on a miss, the ceiling may be raised (about 23.5 MB) by an ADR with a written reason (the maintainer approved raising budgets); measured again at step 14 |
| SPA JS | a new track `remoteServers` ≤ **+5,500 B gzip, net of** the existing `serversPage` track (4,900 B, kept for the moved page code). The total goes from **333,381 B** today to **about 338,900 B** after M10b, and about 341 KB after plans 0032 and 0033 (+1,200 B and +900 B), under the 350,000 B ceiling. First load unchanged. **As built (step 12): the `remoteServers` track is +10.5 KB (10,500 B, 10,467 B measured), about twice the plan; the total is 342.7 KB of 350 KB. The maintainer approved raising budgets ("You can raise the sizes and budget it is okay"); the footprint pass is the step-14 review** | `web/scripts/size-limits.mjs` |
| CSS | inside the 20 KB allowance | |
| Dependencies | none new | |

Background work rows added in `docs/architecture.md`:
- `server_offline_check`: a scheduler row, no timer of its own.
- **The edge Caddy's certmagic maintenance loop:** the existing certmagic row, extended to "agent mode with `--proxy`": the 10-minute renew check and the hourly OCSP tick, and with failing names the M4a per-name goroutines, on the remote server.

### D15. Security notes

- **New inputs on the agent:** every `EnrolledOK` argument (strict decoding), checked against its own instance, subnets, container list and policy. `DATA/proxy-state.json` is checked like a request.
- **New inputs on the hub:**
  - `server_info` (4 KiB, strict; `instance` 32 hex; `caps` bounded; numbers range-checked);
  - container IPs (used only in that server's routes and only within its subnet);
  - `cert_status`;
  - new action fields: `server`, `forget`, `servers[]`, `NameIn`.
- **Permissions:**
  - Creating on a server is `services.create`'s scope.
  - `forget` is admin, typed.
  - `registries.set_servers` is admin, Sensitive and session-only.
  - No token or MCP client can mint enrollment tokens or widen where credentials go.
- **Secrets to remote servers:** env values per create and registry credentials per pull (only to allowed servers), inside mTLS. Never uploaded certificate keys or S3 credentials.
- **Logs:** the `logs` op is limited to own-instance containers, so a hub cannot read another install's or a foreign container's logs on that host.
- **Removed:** the shared token (open item #3 closed).
- **Added:**
  - an enrolled server runs containers on request (bounded by policy and D3);
  - its edge proxy listens on `:80`/`:443` (M4a's rules);
  - the honest limits in D3 (host network reach, plain-text env in Docker's files).
- **Denial of service:** per-session stream cap (8), op timeouts, `MaxOpBytes`, one sync per session at a time, at most one queued offline check per server.
- **Audit:** every action as today. The sync's removals and starts run through the reconciler's system actions with the server in the target (`web1/service 12`).

## Steps

Each step is one implementer session, keeps every existing test green, and is testable alone.

1. **Binary size check in CI (D-G).** A CI job builds `-tags spa` with the release flags, gzips it with `-9`, and fails above the ceiling in one constant (23 MB); the ADR 0029 follow-up. It records the measured size in the job summary. Test: the job's own script test (a fake size over and under).
2. **Bench enrollment.** `bench/run.sh` can enroll an agent: start the hub (to make the CA), stop it, run `serverdock servers add`, start it, `agent enroll`, start the agent. S4 switches to `--proxy` once step 5 exists; until then it uses the identity with the preview flags. Test: a dispatched bench run with S4 enrolled; the report notes the median of ≥ 3 runs.
3. **Op scope, server facts, logs ownership.**
   - `OpSpec.EnrolledOK`, `ModeEnrolled`, `ClientConfig.Ops` and the mode choice in `runOnce`, `handlerTable`.
   - `openStream`'s refusal and the new `ErrLocalOnly` text.
   - `server_info` and `DATA/instance`.
   - The `logs` ownership rule in both remote modes.
   - Tests: `TestEnrolledAllowlistPinned` (`server_info` only at this step), `TestEnrolledOpRefusedOnTokenSession`, `TestEnrolledOpNotInRemoteModeTable`, `TestRunOnceModeFollowsIdentity`, `TestInstanceIDCreatedOnceAndKeptAcrossForceEnroll`, `TestServerInfoBoundedAndStrict`, `TestRemoteLogsRefuseUnownedContainer`, `TestLogsUseInspectedID`, `TestAgentDrainsOldSessionBeforeRedial`.
4. **Agent least privilege and handlers.**
   - `internal/netpolicy` (moved code) and `agentops.Deps.Remote` with every D2 refusal.
   - Upstream and health targets checked against the own running-container list; the per-op redactor.
   - Mark the D2 ops `EnrolledOK`; wire them into `serverdock agent`; `GOMEMLIMIT` by mode.
   - Tests: `TestRemoteCreateRefusesBindsPortsForeignNetworks`, `TestRemoteOwnershipIgnoresHubInstance` (logs too), `TestRemotePullRefusesLoopbackLinkLocalMetadata`, `TestRemoteSubnetPickAvoidsHostAndDockerNetworks`, `TestRemoteSubnetPickReturnsExistingOwnNetwork`, `TestUpstreamAndHealthTargetMustBeOwnRunningContainer` (network, gateway, broadcast, a foreign container, a stopped own one), `TestRemoteDepsAreLeastPrivilege`, `TestAgentErrorsRedactRequestSecrets`, `TestRemoteAgentLogsNoArguments`, `TestAgentSideImportsNoControlPlane`, `TestNetpolicySameChoiceAsBefore` (the local path's choices are unchanged), the allowlist pinned to D2.
5. **Edge proxy and saved routes.**
   - `proxy` edge mode; `--proxy`, `--http-listen`, `--https-listen`; the remote `proxy_apply` rules.
   - Versioned `proxy-state.json` with `saved`/`save_reason`, applied at start before dialling.
   - Remove the preview flags; S4 moves to `--proxy`.
   - Tests: `TestEdgeConfigGolden`, `TestRemoteProxyApplyRefusesPanelUploadsCARootIssuerPorts`, `TestProxyStateSavedAndAppliedBeforeDial`, `TestProxyStateUnknownVersionStartsEmpty`, `TestProxyStateWriteFailureReportedNotFatal`, `TestGeneratorInvariants` over edge mode.
6. **Migration and registry.** `0019_remote_servers.sql`; `servers.Registry` gains `RecordInfo`, `RecordInstance`, `RecordSubnet`, `Seen`, and the re-enrollment clearing; projects get their server at creation; deploys copy it; `registry_servers` reads and writes. Tests: `TestMigration0019RemoteServers` (N-5 → N), `TestIPUniquePerServer`, `TestTwoRemoteServersPickSameProjectSubnet`, `TestProjectCannotChangeServer`, `TestReenrollClearsInstanceAndSubnets`, `TestReenrollClearsRegistryServers`, `TestServerNameMixedCaseSharesIndexes`, `TestRegistryCredentialsLocalOnlyByDefault`.
7. **Readers, bundle, resolver, gate.**
   - Scope every reader of the D6 item-1 table; the per-server bundle of item 2.
   - `serverops.go` with the session binding, the 60 s `Synced` wait and the error set; the ops-in-use gate. `localCaller` becomes the resolver's local case.
   - Tests: `TestRemoteRowsNeverReachLocalReaders`, `TestRemoteMetricsNotAvailableNeverZero`, `TestResolverRefusesOfflineRevokedPendingTooOldInstanceChanged`, `TestResolverWaitsForSyncThenSyncing`, `TestOpsBoundToOneSession`, `TestReplacedSessionIsDisconnectedNotRevoked`, `TestOpsInUseGate`, `TestLocalPathUnchanged` (the M3a/M3b suites), `TestLockOrder` (`testhooks`).
8. **Sync, hooks, offline alert, Check now.**
   - The sync on the hello goroutine after the re-check, and the `OnAttach`/`OnDetach` hooks.
   - The moved "agent connected" log; `Session.Synced(seq)` and the `syncing` flag.
   - The shared `resync.go` code over an `Ops`; `server_offline_check` and its alert; `servers.sync`.
   - The session-close cancellation of the sync context and the global cap of 4 syncs.
   - Tests with an in-process fake enrolled agent: `TestSyncRunsOnlyAfterRecheckPasses`, `TestNoConnectedLogAfterFailedRecheck`, `TestSyncStopsWhenSessionCloses`, `TestReconnectBurstSyncCap`, `TestInstanceChangedSkipsRouteApplyAndAlerts`, `TestSyncOrderSettleRoutesFinish`, `TestSyncWithoutProxyCapCountsEmptyRoutesApplied`, `TestSyncStopFirstGapRemovesCandidateFirst`, `TestSyncSkipsBusyService`, `TestInstanceChangeBlocksMutations`, `TestOfflineAlertAfterFiveMinutesOnly`, `TestOneSyncPerSession`, `TestCheckNowReusesSync`.
9. **Remote deploys.**
   - `services.create` with `server` and the D8 refusals.
   - The runner, restart, redeploy, rollback and delete (`forget`) through the resolver; the post-job per-service resync.
   - Queue-time refusals; registry credential checks per server; remote logs and kept tails; `services.runtime` per server.
   - Tests: `TestRemoteDeployBlueGreen`, `TestRemoteDeployStopFirst`, `TestRemoteRollbackUsesThatServersImage`, the D10 matrix including `TestReconnectAndSyncWhileJobHoldsLock`, `TestPostJobResyncOnCurrentSyncedSession`, `TestOfflineServerRefusedAtQueue`, `TestRemoteServiceRefusesPublicPortBindsAndOtherKinds`, `TestRegistryCredentialRefusedForServerNotAllowed`, `TestRemoteSecretsNeverLeak`, `TestForgetOnlyForRevokedServer`, `TestCreateIntoExistingProjectOtherServerIs409`.
10. **Remote domains.** Per-server domain routes, ACME only, the budget per server's apply, `cert_status` reads, the `domains.check` wording, the "without --proxy" refusal. Tests: `TestRemoteDomainGoesToItsServerOnly`, `TestPanelDomainNeverOnRemote`, `TestRemoteCertStatusUnknownWhenOffline`, `TestRestartBudgetCountsRemoteApplies`, `TestUploadRefusedForRemoteDomain`.
11. **Actions, API, MCP.** `servers.list` (local row), `servers.get`, `servers.sync`, `registries.set_servers`, the D11 fields and refusals, the MCP "from the remote server" marking; regenerate `docs/api/openapi.json` and `web/src/lib/api-types.ts`. Tests: `TestRESTActionPolicyMatrix` rows (`registries.set_servers` session-only and Sensitive), `TestMCPMarksRemoteServerStrings`, `TestOpenAPIGolden`.
12. **Web.** `/servers`, `/servers/[name]`, the redirect, the sidebar, the server select tied to New service's project field, the registries named in the re-enroll dialog, the registry servers checkboxes, project and service banners, the Overview entries, the `remoteServers` size track. Tests: `web/e2e/servers.spec.ts` (every D6 state, detail, Check now announced, dialogs, redirect and focus), `services.spec.ts` (server select, hidden settings with their reason, disabled deploy with a visible reason, metrics "not available"), `registries.spec.ts` (servers checkboxes), axe in the eight projects, a request count showing no poll; the checklist file.
13. **Retire the shared token.** D13: remove the code; keep `--agent-token-file` accepted and ignored with its warning; the `doctor` line and the bundle comment; the agent's exit message; tests moved to `hubtest.EnrolledAgent`; the bench already enrolls (step 2). Tests: `TestTokenRequestGets401WithTheMigrationText`, `TestServerStartsWithOldTokenFlagAndWarns`, `TestAgentWithoutIdentityExits78`, `TestNoTokenCodeLeft`.
14. **Integration, measurements, docs.** The integration tests below; the kill-9 matrix; S2, S4 (median of 3), S4d (with CPU under load) and S12 numbers; the binary delta from step 1's check and the JS delta in `docs/research/05`; the docs list; ADR 0030 accepted after review; `docs/security-evidence.md` M10b rows.

## Test plan

**Go unit and package tests:** per step above.

**Integration (real Docker, real binaries through `internal/testbin`, CI `integration` job):**
- `TestIntegrationRemoteDeployAndDomain`:
  - a hub and a separate `serverdock agent --proxy` process with its own data directory and instance id, on high ports, with Pebble;
  - enroll, create a remote project, deploy, add a domain, and `curl --resolve` over HTTPS;
  - a blue-green redeploy under load (zero non-2xx), then a rollback.
- `TestIntegrationAgentKillNineMatrix`: kill -9 the agent at each stage boundary (`testhooks`), restart it, and check the D10 outcomes and that two versions never serve after the sync.
- `TestIntegrationRemoteServesWithoutHub`: stop the hub and restart the agent; the saved routes serve. Start the hub; the sync settles with no change.
- `TestIntegrationTwoInstancesOnOneHost`: the local install and an agent on one Docker daemon never list, stop, remove **or read the logs of** each other's containers, networks or volumes.
- `TestIntegrationRevokeStopsTheNextOp`: revoke during a health gate; the deploy fails `server_revoked`; the app keeps serving.

**Playwright:** step 12, eight projects, axe with zero violations.

**Bench:** S2 (gate), S4 with `--proxy` (gate, median of ≥ 3), S4d and S12 (report only), with goroutine dumps attached to the PR.

**Manual check on 1 GB VPSes (maintainer; before the release that ships M10b):**
1. Hub on a 1 GB VPS; two 1 GB remote servers, one behind NAT.
2. Enroll both from the panel.
3. Deploy one image app to each, with a domain on the public one; HTTPS works from that server.
4. Stop the agent during a health gate; check the outcome text and that the old version serves; start it and check the sync.
5. Stop the hub, reboot the public remote; the app serves again.
6. Revoke the NAT server; its page and services say so.
7. Record the hub's RSS with 0 and 2 servers, each remote's RSS, and idle CPU over 10 minutes.
8. Screen-reader pass (`docs/accessibility/m10b-servers-checklist.md`).

## Docs to amend (step 14)

- `docs/architecture.md`:
  - the Transport and Proxy rows; a section "Remote servers (M10b)" (routing, op scopes, sync, honest state, failure table, the project-owns-server rule);
  - Lock order; Background work (`server_offline_check`, the edge certmagic row);
  - the M10b footprint paragraph; the security summary line; the repository layout (`serverops.go`, `serversync.go`, `internal/netpolicy`).
- `docs/security.md`: row 4 removed; rows 116–117 updated (enrolled scope, two-sided, pinned; `logs` ownership); rule 3; the hub-compromise row with D3's honest limits (host network reach, plain-text env in `config.v2.json`, the optional `DOCKER-USER` item).
- `docs/security-risks.md`: open item #3 closed.
- `docs/security-evidence.md`.
- ADR 0009 (pointers on decisions 7 and 8), ADR 0012 (the third scope), ADR 0027 (the token consequence).
- `docs/features.md`, `docs/roadmap.md` (Phase 2 line: M10b built; the Docker-per-server line unchanged, deferred), `docs/ui.md`.
- `docs/guides/add-a-server.md`: `--proxy` and its unit lines, opening 80/443, projects on a server, registry servers, moving from the shared token, revoke and forget, cleaning up an old instance's containers after a machine change.
- `docs/install.md`.
- The changelog: breaking changes (the token, the preview flags; `--agent-token-file` ignored for one release).
- Plan 0028's milestone map (done in this revision).

## As built: deviations from this plan (step 14)

| # | Plan said | Built | Why |
|---|---|---|---|
| 1 | `domains.check` on a remote domain runs the DNS part against the session's source address (D9) | `domains.check` answers **409** for a domain of a service on another server | The DNS and HTTP checks both compare with this server; the session's source address is wrong behind NAT. Comes with the remote probe in a later plan |
| 2 | `servers.get` lists the server's projects and services with state and state time (D11) | `servers.get` lists services as **`project/service` only** (`apps`); `services.list` has the state, with its own age (R-1) | One state source: the server's state map, read by the service views |
| 3 | A remote server may use "ACME only" with the install's directory (D9) | On a remote server the agent accepts **only the Let's Encrypt directories (production and staging)**, by exact URL (`/directory`); ZeroSSL is refused | ZeroSSL needs External Account Binding, which a remote server cannot be given; an exact path keeps the agent's allowlist from reaching other endpoints on those hosts (step-5 security review) |
| 4 | JS track `remoteServers` ≤ +5,500 B (D14) | **+10.5 KB** (10,467 B); total 342.7 KB of 350 KB | The Servers page, the per-server views and the banners; the maintainer approved raising budgets |
| 5 | The heap test: the difference divided by 3 ≤ 300 KiB | The hub's share (total less half a bare session) ≤ 300 KiB and the total ≤ 400 KiB, median of five | The in-process fake agents add the agent's end to every measure (see D14) |
| 6 | State of a remote service from its server (D6) | Unknown, with the last known state and its age, unless the server's **current session has finished its sync**; server status `sync_failed` (with the reason as attention) when the current session's sync failed; only the current session's sync counts | Code review R-1, R-2 |
| 7 | The remote registry gate (D8) | A remote job whose bundle has no credential gate **fails closed** | Code review R-10 |

**Security follow-ups from the code reviews, as built:** a remote rollback pulls by digest (R-4); live log streams do not enter the ops-in-use gate (R-5); the saved `proxy-state.json` is read like the token files (regular file, the agent's owner, no group or other write), apply and save are serialised, the file is written through its own temporary file, and a config error marks the saved state stale; the registry check limit C1 is stated in D3, ADR 0030 and `docs/security.md`.

**Closed by plan 0036 (the five integration tests are written and run in CI; run URLs are written here after the first green run on the rc commit):** `TestIntegrationRemoteDeployAndDomain`, `TestIntegrationAgentKillNineMatrix`, `TestIntegrationRemoteServesWithoutHub`, `TestIntegrationTwoInstancesOnOneHost`, `TestIntegrationRevokeStopsTheNextOp` ([CI run](https://github.com/Docker-Hunterpedia/serverdock/actions/runs/51029835412) on 1dd7329, 2026-12-22, five PASS lines, `M10B MATRIX rows=9 passed=9`; the full 23 rows passed on the maintainer's machine the same day, and all 23 rows passed in CI on the release code: [run](https://github.com/Docker-Hunterpedia/serverdock/actions/runs/51046435030/job/157607812630)). Follow-up: set `app_safe` explicitly on the resolver's `pickErr` path (a deploy that fails `server_offline` after the retry leaves it unknown).

**Not run at step 14 (no Docker in the build container):** `TestIntegrationRemoteDeployAndDomain`, `TestIntegrationAgentKillNineMatrix`, `TestIntegrationRemoteServesWithoutHub`, `TestIntegrationTwoInstancesOnOneHost`, `TestIntegrationRevokeStopsTheNextOp`, and the benches S2, S4 (median of 3), S4d and S12. No numbers are given for them here. **They are required before release**, and the agent's live heap must be checked against its 20 MiB soft limit (`GOMEMLIMIT` without `--proxy`), because the GC can thrash if the heap approaches it. The manual check on 1 GB VPSes and the screen-reader pass remain the maintainer's.

## Reviews required

| Review | Why | When |
|---|---|---|
| `reviewer` | plan approval; every diff | Revision 2 before step 1; per PR |
| `security` | the widened op table, `logs` ownership, secrets to remote servers, registry server lists, the edge proxy, token removal | the diff of steps 3–5, 9–11, 13 |
| `systems` | sync placement and order, resolver wait, session binding, the gate, failure matrix, readers' scoping | the diff of steps 6–9 |
| `footprint` | size check, heap test, S4/S4d/S12, Background work rows, the import test | steps 1, 2, 5, 8, 12, 14 |
| `accessibility` | the Servers pages, selects, banners, redirect | step 12, with screenshots |

## Questions for the maintainer

None blocks the plan. Defaults (with the coordinator's D-A to D-H, recorded above):
1. The token path is removed in the same release; the server flag is ignored with a warning for one release.
2. Remote services are image services with domains only.
3. No live events, crash alerts, metrics, or Docker inventory for remote servers in M10b.
4. The Servers page moves to `/servers`, with a redirect.

## Review round 1 (2026-12-13)

References were checked against the code. Except where the Resolution column says otherwise, each one points at the code it describes.

| # | From | Finding | Resolution |
|---|---|---|---|
| D-A | coordinator (reviewer 0031-2, systems 0031-1) | The project, not the service, owns the server | D5: `projects.server_name`, set at creation, fixed by a trigger; `projects_subnet` unique per server; the services triggers dropped; `deploys.server_name` kept as history; `TestTwoRemoteServersPickSameProjectSubnet` |
| D-B | coordinator (systems 0031-4/7, reviewer 0031-5/7, footprint) | Sync on the hello goroutine; no job kind or mutex; bounded wait; hooks after the re-check; the "agent connected" log after a failed re-check | D6 items 3 and 4: the sync after `hello` and the re-check; the 60 s `Synced(seq)` wait → `ErrServerSyncing`; `servers.sync` uses the same entry; hooks only after a passed re-check; the log moved (verified at `hub.go:348–363`) |
| D-C | coordinator | Cut `instance_reported` and `servers.accept_instance` | D5: re-enrollment clears instance, app subnet and project subnets; D6/D10: an instance change refuses mutations with "re-enroll this server"; the guide's clean-up command |
| D-D | coordinator | Defer remote `docker_inventory` and the Docker page picker | Out of scope; removed from D2, D11, D12 and the capabilities |
| D-G | coordinator | CI size check first; measure per plan; pre-agreed raise; correct the JS figures | Step 1; D14 (333,381 B → about 338.9 KB; the +5.5 KB track is net of `serversPage`); raise rule recorded |
| D-H | coordinator | One per-server ops-in-use gate; renewal-replaced sessions are disconnected, not revoked | D6 item 3 (`inUse`, `TryExclusive`, `ErrServerBusy`); `TestOpsInUseGate`, `TestReplacedSessionIsDisconnectedNotRevoked` |
| 1 | reviewer (blocker) | Scope every local reader; list them; remote metrics "not available" | D6 item 1 table (all listed references verified; `Routes.rows` is at 740–746); `TestRemoteRowsNeverReachLocalReaders`, `TestRemoteMetricsNotAvailableNeverZero` |
| 2 | reviewer | Define the per-server runner bundle | D6 item 2 table (`RunnerConfig` fields verified at `runner.go` 40–118) |
| 3 | reviewer, systems | Move the subnet helpers to a shared agent-side package | D3: `internal/netpolicy` (verified `subnet.go:79,105`, `projectnet.go:279`); `TestNetpolicySameChoiceAsBefore` |
| 4 | systems, reviewer | Post-job per-service resync on the current synced session; the reconnect-while-locked row | D6 item 5; D10 row; `TestReconnectAndSyncWhileJobHoldsLock`, `TestPostJobResyncOnCurrentSyncedSession` |
| 5 | systems, reviewer 0031-11 | Sync order settle → routes → finish; empty routes applied without `proxy/1` | D6 item 4 steps 3–5; `TestSyncOrderSettleRoutesFinish`, `TestSyncWithoutProxyCapCountsEmptyRoutesApplied` |
| 6 | systems | `proxy-state.json`: the result is the truth, `saved:false` shown, versioned, rollback copy | D7; D2 result fields; plan 0032 keeps the rollback copy |
| 7 | systems | `GOMEMLIMIT` by mode; CPU under load in S4d | D7; D14 S4d row |
| 8 | systems | Drain the old session before redial | D7 (verified: `Serve` waits `handlers.Wait()`); `TestAgentDrainsOldSessionBeforeRedial` |
| 9 | security (HIGH) | `logs` must refuse containers without the own instance label | D2 `logs` row, D3, D15 (verified `protocol.go:89`, `agent.go:148`, `dockerapi.go:413–433`); `TestRemoteLogsRefuseUnownedContainer`; added to `TestIntegrationTwoInstancesOnOneHost` and `TestRemoteOwnershipIgnoresHubInstance` |
| 10 | security | Registry credentials: allowed servers, local by default, admin/session/2FA, refused at check, audit names servers | D5 `registry_servers`; D8; D11 `registries.set_servers`; policy matrix row |
| 11 | security | Upstreams and health targets must be own running containers; honest wording on host network reach and plain-text env | D2 rows; D3 honest limits; ADR 0030 decisions 3 and 4 reworded; `security.md` in the docs step; the `DOCKER-USER` item listed |
| 12 | security | Per-op redactor on the agent | D3; `TestAgentErrorsRedactRequestSecrets` |
| 13 | security | MCP marks remote strings | D11 MCP paragraph; `TestMCPMarksRemoteServerStrings` (inventory is deferred, so `server_info` and `cert_status` texts) |
| 14 | reviewer | Keep the server's `--agent-token-file` accepted and ignored for a release; `doctorbundle.go:203` | D13 (verified `server.go:215, 397–401`, `doctorbundle.go:203`) |
| 15 | reviewer | `network_ensure` is 45 s today; `ErrLocalOnly` text; `ClientConfig` has no `Ops`, `runOnce` hard-codes `ModeRemote` | D2 marks 135 s as new; new `ErrLocalOnly` text; step 3 names the `ClientConfig.Ops` and mode change (all verified) |
| 16 | footprint | Heap test or drop the figure; certmagic row for the edge; S4 median ≥ 3; S12 needs the bench enrollment first | D14: `TestHeapPerEnrolledServer`; the Background work row; median rule; step 2 precedes S12 |

## Review round 2 (2026-12-13)

Verdicts: footprint, systems and security approved; the reviewer asked for changes. References were checked against the code.

| # | From | Finding | Resolution |
|---|---|---|---|
| F7 | footprint | The heap test should count stacks | D14: `TestHeapPerEnrolledServer` measures `HeapInuse + StackInuse` |
| F8 | footprint (coordinator: add the cap) | Reconnect burst: up to 16 syncs of about 8 MB at once | D6 item 4: a global semaphore of 4 syncs, taken on the hello goroutine. D14: about 32 MB peak, stated; `TestReconnectBurstSyncCap` |
| X0031-1 | security | Skip the route re-apply when the instance changed; raise a takeover-class alert | D6 item 4 step 1 (the sync stops after reads, sends nothing; `server_instance_changed` alert); D6 state table, D10 row; `TestInstanceChangedSkipsRouteApplyAndAlerts` |
| X0031-2 | security (coordinator: clear them) | Re-enrollment must not inherit registry permissions | D5 and D11: a consumed re-enrollment deletes the name's `registry_servers` rows in its transaction. The re-enroll dialog names the registries that will be cleared. `TestReenrollClearsRegistryServers` |
| R0031-1 | reviewer | Expression indexes on `ifnull(server_name,'')` compare BINARY | D5: `COLLATE NOCASE` on both expression indexes; writers store the registry's canonical spelling; `TestServerNameMixedCaseSharesIndexes` |
| R0031-2 | reviewer | The sync context must also end when the yamux session closes | D6 item 4 bounds: cancelled on `ys.CloseChan()` (verified: `hello` gets the request context at `hub.go:370`; `attachAs` waits on `CloseChan` at 389–392); `TestSyncStopsWhenSessionCloses` |
| R0031-3 | reviewer | Fetch logs by the inspected 64-hex `Id` | D2 `logs` row (verified: `dockerapi.go:442` uses the caller's value after the inspect at 424); `TestLogsUseInspectedID` |
| R0031-4 | reviewer | The server is chosen in New service's project field; the `INSERT OR IGNORE` path reads the existing project's server and answers 409 on a mismatch; re-creation may land elsewhere | D8 and D12 (verified `services.go:1195`; there is no project-create action, so the "New project form" wording is removed; `delete.go:397` deletes an empty project, which is why a re-created name may land on another server, now documented); `TestCreateIntoExistingProjectOtherServerIs409` |

## Review round 3

Reviewer, security and systems approved Revision 2; footprint approved in round 2. The non-blocking notes are applied in the text: Y1/Z0033-1 (ping after `h.mu.Unlock()`), Y2 (sync cancelled from the drain goroutine, no `context.AfterFunc`), Y3 ("upgrading" window 8 min), Z0032-1 (stage B token content check and `cd -P` removal), Z0033-2 (known gap stated).
