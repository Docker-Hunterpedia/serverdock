# Plan 0031 — M10b: remote operations (deploy, proxy, inventory on enrolled servers), the Servers page, and retiring the shared agent token

**Status:** DRAFT, revision 0, not yet reviewed. Needs the reviewer's approval and the security and systems reviews of the design before step 1 (the op table is widened here).

**Author:** planner (AI) · **Date:** 2026-12-13

**Roadmap:** Phase 2, first line ("Remote agent (outbound, enrollment token, mTLS) …"): the remote-operations part, named M10b in [plan 0028](0028-m10a-server-enrollment.md)'s milestone map. It also starts "Docker resources view per server" (the read-only inventory only) and serves the Phase 2 exit ("3 servers (one behind NAT) managed from one panel").

**Binding inputs:** `CLAUDE.md`; [ADR 0003](../decisions/0003-outbound-agent.md) (outbound agent, typed ops only); [ADR 0004](../decisions/0004-embedded-caddy.md) (Caddy embedded in the agent); [ADR 0006](../decisions/0006-mcp-first-ai.md) (one action registry for UI, REST, MCP); [ADR 0008](../decisions/0008-footprint-gates.md) and [ADR 0011](../decisions/0011-footprint-ceiling.md) (S2 and S4 gates; the slim agent's 20 MB gate is M10c); [ADR 0009](../decisions/0009-agent-channel-tls.md) (hub CA, decision 8: the op table); [ADR 0012](../decisions/0012-docker-client-and-op-protocol.md) (op protocol v1); [ADR 0027](../decisions/0027-server-enrollment.md) (enrollment; decision 7: "still read-only until M10b"); [ADR 0029](../decisions/0029-raise-binary-ceiling-23mb.md) (23 MB binary ceiling); `docs/security.md` rules 2, 3, 5 and the agent-channel rows; [plan 0029](0029-dashboard-information-architecture.md) (sidebar: Infrastructure › Servers). **This plan proposes [ADR 0030](../decisions/0030-remote-servers-run-their-own-apps.md).**

**Code read (this branch, `claude/gracious-euler-svaajc`):**
- `internal/hub`: `hub.go` (`ServeHTTP`, `attachAs`, `openStream` with the per-op `recheck`, `MaxRemoteStreams` 8, `DefaultMaxSessions` 16), `identity.go` (`stillValid`, `Disconnect`, `ErrRevoked`, `ErrRegistryUnavailable`), `call.go`.
- `internal/agent`: `protocol.go` (`OpSpec{RemoteOK}`, the op table), `v1.go`, `session.go` (`Mode`, `handlerTable`, two-sided LocalOnly), `client.go` (`runOnce` always serves `ModeRemote`).
- `cmd/serverdock/agent.go` (the remote agent: Docker client for logs only, an optional preview proxy `--proxy-listen/--proxy-upstream`); `deploywiring.go` (`localOps`, `localCaller` bound to `hub.LocalID`).
- `internal/agentops` (`types.go`: the agent sets `serverdock.instance` itself; `network_ensure` takes a hub-chosen subnet), `internal/deploy` (`RunnerOps`, `ReconcileOps` with the `events` op, `Routes`, the allocator, `ResolveInterrupted`, `spec.go`: `unless-stopped`), `internal/agent/proxy` (domains need `Panel`: server mode only; the probe key lives in the process).
- `internal/servers` (registry, `servers.list/add/revoke`); migrations `0004_deploy.sql` (`services.public_port UNIQUE`, `deploys_ip_live`), `0018_servers.sql`; `web/src/routes/(shell)/settings/servers/+page.svelte`.

## Goal

An admin picks a server when creating an image service. ServerDock deploys it there with the same health gate, blue-green or stop-first switch and rollback as on the local server, and serves it on its own HTTPS domain from that server. The panel shows each server's real state, and nothing is shown as healthy that has not been seen. Remote agents get exactly the ops this needs, only when enrolled, and they check every request as if the hub were hostile. The shared agent token is removed.

## Out of scope (each with where it goes)

| Not in M10b | Why | Where |
|---|---|---|
| Git-built services, Compose stacks and one-click databases on a remote server | Built images are local-only (`serverdock.invalid/…`, never pullable); databases bring backups and restore (secret-bearing ops) | M11 (builder servers push to a registry), databases after it |
| Public ports (`public_port`) on a remote server | `services.public_port` is unique per install and the remote agent's reserved ports are unknown; domains cover the web case | M11+ |
| Bind mounts on a remote server | Needs agent-side `--bind-root` rules and their host checks | a later Phase 2 plan (not M10c or M10d, which are scoped to the slim agent, SSH install, upgrades and renewal) |
| Uploaded and stored certificates for remote domains | Would send private keys to remote agents; ACME covers the default | a later Phase 2 plan |
| The HTTP reachability probe and certificate-failure details for remote domains | The probe key is in the agent's process; failure events reach no database there | a later Phase 2 plan (one `probe_answer` op and an in-memory failure list) |
| Live Docker events, crash alerts and metrics for remote apps | Each needs a long-held op, so a hub goroutine per server (forbidden here) or an agent-pushed channel | Later Phase 2 plan, with its own footprint review |
| Image clean-up, volume sizes and prune on remote servers | Destructive or wide reads; not needed to deploy | a later Phase 2 plan; disk free space is shown and the pull's free-space check stays |
| Agent upgrades, SSH-assisted install, the slim agent build | M10c by the milestone map | [plan 0032](0032-m10c-slim-agent-and-ssh-install.md) |
| Certificate renewal and re-key of agent identities; master key re-key | | [plan 0033](0033-m10d-certificate-renewal.md) |
| Moving or copying a service between servers; a project across servers | Service DNS is a per-host Docker network | Phase 2 "Move/copy", Phase 5 mesh |
| More than 16 remote servers | `DefaultMaxSessions` | unchanged |

## What this milestone delivers

1. `serverdock agent` on an **enrolled** server serves the deploy, proxy and inventory ops (D2), each checked on the agent (D3). With `--proxy` it runs Caddy in **edge mode** on `:80` and `:443` for its own domains (D1) and re-applies its last route list when it starts (D7).
2. Migration `0019_remote_servers.sql`: a service belongs to a server (`NULL` means this server); each deploy records its server; addresses are unique per server; the registry row gains the server's instance id, app subnet, last facts and last-seen time (D5).
3. A **sync job** runs on every connect of an enrolled server. It reads the server's facts and settles its containers and routes. It adds no idle goroutine or timer (D6).
4. Deploy, redeploy, rollback, restart and delete of an image service on a remote server, with honest outcomes when the server disconnects at any stage (D8, D10).
5. App domains on remote servers with automatic HTTPS from that server (D9).
6. A **Servers** page (`/servers`) and a per-server page (`/servers/[name]`); a server choice in New service; the server shown on every service; a server picker on the Docker page (D12).
7. The shared agent token is removed, with a migration path (D13).

## Decisions

### D1. Routing: each remote server runs its own proxy (ADR 0030 decision 1)

A remote server serves its own apps. `serverdock agent --proxy` starts the embedded Caddy in a new **edge mode** of `internal/agent/proxy`:
- `:80` answers ACME HTTP-01 first, then redirects an app domain that has a certificate to `https://`, answers "being set up" (503) for one that has none, and 421 otherwise. It has no panel hosts and no probe path in M10b.
- `:443` serves the app domains in the route list through the existing `serverdock_app` host-mode handler and one `reverse_proxy`. An unknown SNI gets no certificate, so the handshake fails. There is no panel leaf and no fallback certificate.
- The tls app keeps every M4a rule: an explicit `automate` list, every on-demand path denied, the catch-all policy, `disable_storage_clean`, no OCSP stapling. `DATA/caddy` on that server holds the ACME account and the certificates (0700/0600, as on the hub).
- `--http-listen` and `--https-listen` (default `:80`, `:443`) can be changed for tests. The process needs `CAP_NET_BIND_SERVICE` for the defaults; the guide shows the systemd lines.
- The Phase 0 preview flags `--proxy-listen` and `--proxy-upstream` are removed. The S4 bench moves to `--proxy` (step 11).

**Why not route through the hub:** that would put every remote request through the hub's 1 GB VPS and through the agent channel (8 streams with a 256 KiB window each, shared with operations), or publish container ports on the remote (the inbound surface ADR 0003 avoids). It would also make the hub a single point of failure for every app. **Footprint:** edge mode is the S4 shape (agent + Caddy, tripwire 50 MB). A server without `--proxy` runs workers only (no domains), which is the M10c slim shape (S3, 20 MB gate). A server behind NAT is managed the same way; it serves public traffic only when it has a public address (or, later, the Cloudflare Tunnel item).

### D2. The op table: a third scope, `EnrolledOK`

`agent.OpSpec` gains `EnrolledOK bool`. The zero value stays local-only. The scopes:
- **`RemoteOK`:** any remote session. Only `hello` and `logs`, unchanged.
- **`EnrolledOK`:** only a session whose credential is a registry-held certificate (`cred.serial != ""`). `Session.openStream` refuses it otherwise (`ErrLocalOnly`, "this operation needs an enrolled server"), after the existing per-op registry re-check. That is one indexed read per op, also per second of a remote health gate.
- **Local-only:** everything else.

On the agent, `Mode` gains `ModeEnrolled`. `runOnce` serves `ModeEnrolled` only when the agent runs with an identity (`cfg.Cert != nil`); `handlerTable` includes an `EnrolledOK` spec only in `ModeEnrolled` or `ModeLocal`. So both sides enforce it. `TestEnrolledAllowlistPinned` pins the exact set below; adding an op to it needs a security review.

All timeouts are the existing table's values unless marked **new**. Every op is bounded by the protocol caps (64 KiB request line, `MaxOpBytes` 4 MiB, the result cap). "Own" means the agent's own instance id (D3), never a value from the hub.

| Op | Scope | Arguments and limits (checked on the agent) | Result cap | Timeout | Idempotency |
|---|---|---|---|---|---|
| `server_info` **new** | EnrolledOK | none (`{}`) | 4 KiB | 10 s | read only. Returns `instance`, `agent` (version), `caps` (at most 16, each at most 32 bytes), `docker {engine, api}`, `os`, `arch`, `mem_bytes`, `cpus`, `docker_root_free_bytes` (one `statfs`), `proxy {on, http, https}`, `app_subnet` (from its own network, empty if none), `now_ms` |
| `image_pull` | EnrolledOK | `ref` (policy reference rules), `stall_s` ≤ 600, `auth` ≤ `MaxRegistryAuth` (secret: never logged, echoed or kept), **new** `allow_private` (bool). The agent resolves the registry host itself: loopback, link-local and metadata addresses are always refused; private ones only with `allow_private`; `serveraddress` must equal the host; free space ≥ `MinFreeBytes` | progress ≤ 20,000 lines | 30 min | yes: the same ref gives the same image |
| `image_inspect` | EnrolledOK | exactly one of `ref`, `image_id` | 32 KiB | 45 s | read only |
| `network_ensure` | EnrolledOK | `name` must be `serverdock-<own instance[:8]>`; `subnet` empty on a remote server means **the agent picks** the first free /24 of its pool (10.250.0.0/16, or the agent's `--app-subnet`) that overlaps none of its interfaces, routes or Docker networks; otherwise it must equal the existing network's subnet. Foreign networks, other gateway modes and other options are refused (as today) | 16 KiB | 135 s (3 × 45) | yes |
| `network_inspect` | EnrolledOK | own app network only | 64 KiB | 45 s | read only |
| `project_network_ensure` | EnrolledOK | `name` = `ProjectNetworkName(own instance, project)`; `subnet` empty means the agent picks a free /25 the same way; internal network, options as today | 16 KiB | 135 s | yes |
| `network_remove` | EnrolledOK | an own project network; refused while any container is attached | 16 KiB | 135 s | yes (missing is success) |
| `container_create` | EnrolledOK | `name`, `spec` (re-checked by `policy.CheckCreateAgent` on the exact bytes sent to Docker), `ip` inside the own app subnet, `image_id`. **Remote-only refusals:** any bind mount, any `PortBindings` or published port, any network other than the own app network and own project networks. The agent sets `serverdock.instance` itself | 16 KiB | 135 s | yes: a 409 for a container of the same deploy attempt and image answers `existed` |
| `container_start` | EnrolledOK | `id` (64 hex), owned | 16 KiB | 45 s | yes |
| `container_stop` | EnrolledOK | `id`, owned; `grace` 0 to 300 | 16 KiB | 390 s | yes |
| `container_restart` | EnrolledOK | `id`, owned; `grace` 0 to 300 | 16 KiB | 390 s | no (it restarts); safe to repeat |
| `container_remove` | EnrolledOK | `id`, owned | 16 KiB | 45 s | yes (missing is success) |
| `container_inspect` | EnrolledOK | `id`; labels are ours only, never `Env` | 16 KiB | 45 s | read only |
| `container_list` | EnrolledOK | none; own instance only; the complete list or an error, never a partial list | 512 KiB | 45 s | read only |
| `health_check` | EnrolledOK | `target` an `ip:port` inside the own app subnet, `kind` http or tcp, `path` (policy rules), `timeout_ms` ≤ 2,000 | 16 KiB | 45 s | read only |
| `volume_ensure` | EnrolledOK | `name` = `sd-<own instance[:8]>-s<service>-<name>`, `service`; no driver options | 16 KiB | 135 s | yes |
| `volume_remove` | EnrolledOK | same name rule; never forced; in use is a conflict | 16 KiB | 6 min | yes (missing is success) |
| `proxy_apply` | EnrolledOK | the complete state. **Remote-only rules:** `routes` must be empty (no public ports); `domains` ≤ `MaxDomains`, each upstream inside the own app subnet; `acme` may set only `directory` (an `https://` URL) and `email`; `panel`, `uploaded`, `acme.ca_root_file` and `acme.issuer` are refused. Refused with "this server runs without --proxy" when edge mode is off. Saved to `DATA/proxy-state.json` after a successful apply (D7) | 16 KiB | 20 s | yes: the full state; no Caddy load when the config hash is unchanged |
| `cert_status` | EnrolledOK | `hosts` ≤ `MaxDomains` | 192 KiB | 10 s | read only |
| `docker_inventory` | EnrolledOK | none | 4 MiB | 2 min | read only |
| `hello`, `logs` | RemoteOK | unchanged | | | |

**Stays local-only** (refused by the hub and missing from every remote agent's table): `events`, `container_ports`, `tls_cert_put`, `tls_cert_drop`, `tls_cert_list`, `backup_run`, `backup_verify`, `backup_restore`, `image_list`, `image_remove`, `image_distribution`, `disk_usage`, `docker_volume_sizes`, `docker_prune_preview`, `docker_remove_foreign`.

### D3. The agent assumes a hostile hub (ADR 0030 decision 3)

- **Its own instance id.** At its first start an agent writes `DATA/instance` (32 lowercase hex characters from `crypto/rand`; written with `O_EXCL|O_NOFOLLOW`, mode 0600; the directory rules of `DATA/identity` apply). It is separate from `identity/`, so `agent enroll --force` keeps it. It is never read from a request. Every ownership rule (labels, the app network's name, project network and volume names) uses it, so a hub cannot point the agent at another install's objects on the same host.
- **`agentops.Deps.Remote`** turns on the remote-only refusals of D2 (binds, ports, networks, `proxy_apply` fields, the registry address check, the agent picking subnets). The remote agent builds its handlers with `Remote: true` and `BindCheck: nil` (binds off), and never with `S3Dial`, the uploads manager or `AllowLoopbackRegistry`. `TestRemoteDepsAreLeastPrivilege` checks the wiring.
- **Nothing secret is logged, echoed or stored.** The remote agent's `op failed` log line carries the op name and a cleaned error from the agent's own code, never the arguments. A Docker error text is passed through `CleanText` and cut to 256 bytes before it is logged or returned. `DATA/proxy-state.json` has no secret, because uploads are refused on remote servers.
- **What a compromised hub can still do:** run unprivileged, policy-checked containers with any public image on an enrolled server, read its Docker inventory, and change its app domains. That is what managing a server means. It cannot reach the host through this op set.

### D4. Capabilities, version skew and clock skew (ADR 0030 decision 7)

- `hello` stays frozen and `ProtocolVersion` stays 1. `server_info` returns the agent's capability list. M10b agents list `deploy/1` (the network, container, volume, health and pull ops), `proxy/1` (`proxy_apply`, `cert_status`; only when edge mode is on) and `inventory/1`.
- The hub's per-server ops resolver (D6) sends an op only when the server's last `server_info` lists the capability for it. **Rule for later milestones:** a new optional argument field is sent only when the agent lists the capability that introduced it, because the agent refuses unknown fields.
- **An agent older than M10b** answers `server_info` with `invalid: unknown op`. The server is then shown as "Agent needs an upgrade (it can only send logs)". Every deploy, domain or inventory request for it is refused when it is asked for (409, with the version and what to do). Logs keep working.
- **An agent newer than the hub** lists capabilities the hub ignores, and it accepts the older hub's requests, because fields only grow behind capabilities.
- The Servers page shows the agent's version beside the hub's and flags a difference ("upgrade the agent to match"); a difference alone does not refuse anything. Agents do not update themselves in M10b (M10c).
- **Clock skew.** The hub computes the server's clock offset from `now_ms` and the call's start and end times (`offset = now_ms − midpoint`, with the round trip as its error bound). It is shown on the server page. An offset over 120 s shows a warning ("its clock is off by 4 min: HTTPS certificates and log times may be wrong") and adds a Needs attention entry. The offset is never used for a security or timing decision: op timeouts are durations measured on each side, and certificate checks keep their M10a rules.

### D5. Data model: migration `0019_remote_servers.sql`

```sql
ALTER TABLE services ADD COLUMN server_name TEXT COLLATE NOCASE REFERENCES servers(name) ON DELETE RESTRICT; -- NULL: this server
ALTER TABLE deploys  ADD COLUMN server_name TEXT COLLATE NOCASE;  -- copied from the service in the enqueue transaction; history, no FK
DROP INDEX deploys_ip_live;
CREATE UNIQUE INDEX deploys_ip_live ON deploys(ifnull(server_name, ''), ip) WHERE ip IS NOT NULL AND status IN ('queued', 'running');
CREATE INDEX services_server ON services(server_name) WHERE server_name IS NOT NULL;

ALTER TABLE servers ADD COLUMN instance_id       TEXT;  -- 32 lowercase hex, recorded at the first server_info
ALTER TABLE servers ADD COLUMN instance_reported TEXT;  -- a different id the agent reported; mutations wait for servers.accept_instance
ALTER TABLE servers ADD COLUMN app_subnet        TEXT;  -- the /24 the agent picked; never changed afterwards
ALTER TABLE servers ADD COLUMN info_json         TEXT;  -- the last server_info (≤ 4 KiB) with its time and the clock offset
ALTER TABLE servers ADD COLUMN last_seen_at      TEXT;  -- end of the last session or sync

CREATE TRIGGER services_server_fixed BEFORE UPDATE OF server_name ON services
BEGIN SELECT RAISE(ABORT, 'a service cannot change server'); END;
CREATE TRIGGER services_one_server_per_project BEFORE INSERT ON services
WHEN EXISTS (SELECT 1 FROM services WHERE project_id = NEW.project_id
             AND ifnull(server_name, '') <> ifnull(NEW.server_name, '') COLLATE NOCASE)
BEGIN SELECT RAISE(ABORT, 'all services of a project run on one server'); END;
```

- **`NULL` is this server.** `local` cannot be a `servers` row (0018's check), and SQLite allows `ADD COLUMN … REFERENCES` only with a `NULL` default. Every existing service and deploy stays local with no data rewrite. Code reads it as `Server{Local bool; Name string}` and never compares the string `local`.
- `servers` rows are never deleted (revoke only), so `ON DELETE RESTRICT` never fires today. It protects a future delete action.
- A **project's subnet** (`projects.subnet`) is chosen when its first service deploys. For a remote server the agent picks it (D2), and the hub records the answer. The "never changed afterwards" rule is unchanged.
- **One server per project** is enforced in the database (the trigger above) and checked earlier in `services.create`, which gives a clear 409 ("project shop runs on web1; create the service there or in another project").
- **A service on a revoked or offline server keeps its rows.** It is never marked failed, removed or "stopped" by the hub, because the hub does not know. Its state is computed when read (D6): `unknown`, with the reason (offline since T, or revoked) and the last state the hub saw in this process, if any.
- `TestMigration0019RemoteServers`: the triggers, the per-server address index (the same IP on two servers is allowed; twice on one server is refused), NULLs kept, and the N-5 → N upgrade path.

### D6. The control plane per server: ops resolver, routes, sync, honest state

**Ops resolver** (`internal/deploy/serverops.go`, replacing the direct `localCaller` use). `For(ctx, server) (Ops, error)`:
- This server: the in-process session, exactly as today (the `localCaller` wait of at most 500 ms is kept).
- A remote server: its registry row must be `enrolled`, and the hub must have a session for it whose serial is the row's serial. If not: `ErrServerOffline`, `ErrServerRevoked` or `ErrServerPending`. The session's sync of this connection must be done (`Session.Synced()`), or the caller runs the sync first, single-flight (below). The last `server_info` must list the capabilities this caller needs (`ErrAgentTooOld`). `instance_reported` must be empty for a mutating op (`ErrInstanceChanged`).
- The returned `Ops` is **bound to that session** (its `Seq`). If the session is replaced or closed later, every following op fails with `ErrServerDisconnected`, even after a reconnect, so a job never continues half on one connection and half on another (D10).

**Per-server pieces.** Each remote server gets its own `Routes` (route lock, state map, applier through its `proxy_apply`) and its own allocator view (its `app_subnet`, its `network_inspect`, the deploys with its `server_name`). They are created when the first session of that server attaches and dropped when the server is revoked. State maps and route lists are capped by the existing 100-service install cap. The local `Routes`, reconciler and events stream are unchanged. **Lock order** (`internal/deploy/locks.go`, checked by the `testhooks` build): **server sync → project → service → allocator → route**. Route locks are per server, so a slow remote `proxy_apply` (at most 20 s) never holds up local routes.

**The sync** (`internal/deploy/serversync.go`; system job kind `server_sync`, lock key `server:<name>`, at most one queued per server, timeout 10 min):
1. `ServeHTTP` queues it right after an enrolled session attaches and passes its re-check. That is one insert on the goroutine that already serves the session; no goroutine is added.
2. Under the server's in-memory sync mutex (single-flight; a deploy that needs a sync waits for the running one instead of starting another):
   1. `server_info`. Record `info_json` and the clock offset. Record `instance_id` when it is NULL; when it differs, set `instance_reported` and stop here, so the server shows "instance changed" and only reads run.
   2. `network_ensure` with the recorded `app_subnet`, or empty on the first sync, recording the agent's choice. A refusal (overlap, foreign network) is stored as the server's attention reason; deploys to it are refused with that reason.
   3. `container_list`, then inspect, then **the local resync's settle rules, reused and not copied** (`resync.go` takes an `Ops` and a server). A committed deploy whose job ended without a known outcome is finished (its old container removed). An uncommitted one has its containers removed. In a stop-first gap the candidate is removed before the old version is started again. Orphans (own instance, no row) are removed. Live containers that are stopped are started. Services held by a running job are skipped (`TryLock`), as locally.
   4. Apply that server's routes (`proxy_apply`, only with `proxy/1`).
   5. Mark the session synced and write `last_seen_at`.
3. **Disconnect.** When a remote session ends, `ServeHTTP` writes `last_seen_at` and queues one `server_offline_check` job (system kind, `run_after` now + 5 min, at most one queued per server; it uses the scheduler's existing next-due timer). When it runs and the server has no session, it raises the `server_offline` alert (the M8 engine, deduped one per hour). The next successful sync closes the alert. A connection that flaps inside 5 minutes raises nothing.

**Honest state** (computed when read, never stored as healthy):

| Server state | When | Shown | Services on it |
|---|---|---|---|
| This server | always | "This server" | as today |
| Pending | a token was issued, not used | "Waiting for enrollment (token expires 14:30)" | none possible |
| Connecting | enrolled, session up, sync not done | "Connected, checking…" | last state the hub saw in this process, marked "checking" |
| Connected | session synced | "Connected · checked 2 min ago" | the sync's and later ops' state, with its time |
| Agent needs an upgrade | session up, no `server_info` | "Connected, but its agent (0.x) can only send logs" | `unknown` |
| Instance changed | `instance_reported` set | "Its Docker identity changed: confirm before ServerDock manages it again" | `unknown` |
| Offline | enrolled, no session | "Offline since 13:02" (or "not connected since ServerDock started") | `unknown`, with the last state seen in this process and its time |
| Revoked | revoked | "Revoked: ServerDock no longer manages it; its apps may still run there" | `unknown` |

`services.runtime` (the service page's on-request read) calls `container_inspect` on the service's server when it is connected, so the service page is current when it opens. Lists and the Overview show the state map's value and its age.

### D7. The remote server without the hub (ADR 0030 decision 6)

- After each successful `proxy_apply` the agent writes the arguments to `DATA/proxy-state.json` (0600, `.tmp` + fsync + rename; at most 1 MiB). At start, when edge mode is on, it reads, validates (the same `proxy_apply` checks) and applies that file **before** it dials the hub. A bad or missing file means the agent starts with no routes and logs why.
- Containers use `unless-stopped` and static addresses (M3a), so after a reboot Docker starts them at the addresses the saved routes point to. A remote server that reboots while the hub is down serves its apps again. Caddy renews certificates on that server without the hub.
- The sync on the next connect replaces the saved state with the database's.

### D8. Deploys on a remote server

- **Where it is chosen.** `services.create` takes `server` (optional, default this server). Only image sources may name a remote server (git, Compose and databases answer 409 with the reason). The server must be `enrolled`. It does not need to be connected to create the row, but `deploy: true` needs it connected (D10). The project rule of D5 applies.
- **Settings that are refused for a remote service** (when saved, and again at the check stage): `public_port`, bind mounts, uploaded certificates on its domains. Each refusal names the server and says what is possible instead. Named volumes, resources, health settings, strategies and env all work.
- **The stages are the M3a/M3b runner's, unchanged in order and rules.** Only the `Ops` come from the resolver:
  - `pull`: the image is pulled **on the remote server from the registry**. Images never pass through the hub. Registry credentials are resolved by the hub for that pull only, and the hub's rule-10 address check runs as today; the agent checks the address again from its own resolution (D2). Redeploy and rollback use that server's image id, or pull the recorded digest.
  - `check`: `policy.CheckImage` and `CheckCreate` in the hub as today. The address comes from the server's allocator view. The project network and the named volumes are ensured on that server with names built from its `instance_id`. Resource limits are checked against the server's `mem_bytes` and `cpus` from `server_info` (missing totals fail closed, as locally).
  - `start`, `health`: `container_create` and `container_start`, then `health_check` run by the remote agent against the container's address, every second within the timeout.
  - `switch`, `commit`, `drain`, `stop_old`: the switch is a table swap in the remote Caddy (`proxy_apply`; no Caddy load unless the domain set changed). The commit is the same single database transaction. The old container is stopped only after the commit, and switch and commit run on a context cut off from the job, as today.
- **Env and secrets.** The runner decrypts the env version at the check stage, as today. The values travel only inside `container_create`, and the registry credential only inside `image_pull`, both over the TLS 1.3 mTLS channel (ADR 0030 decision 4: no second seal, because the agent must give Docker plain values and the channel already authenticates both ends). They are never written to the job payload, a log line, an audit row or a deploy reason. The redactor is built from the same secrets and applied to every agent message, reason and kept log, as today. `TestRemoteSecretsNeverLeak` runs a sentinel through every failure path, including the remote agent process's own log.
- **Logs.** Live logs and the kept log tail of a remote container use the `logs` op on its server's session (`follow:false` for the tail, v1). The tail is redacted on the hub when it is kept, as today. With the server offline, the live log says so and the kept tails still show.
- **Restart, redeploy, rollback, delete** run on the service's server through the same resolver. `services.delete` of a remote service needs the server connected. For a **revoked** server it takes `forget: true` (admin, destructive, typed confirmation of the service name): the rows are removed and the answer says the containers and volumes on that server were not touched. `forget` is refused for any other state.
- **Auto-update policies and webhooks** queue ordinary deploys. While the server is offline these end `failed` with `server_offline`. Nothing is retried in a loop.

### D9. Domains for a remote app

- A domain of a remote service goes into **its server's** route list. The panel domain is always this server's. Domain names stay unique per install (`domains.name UNIQUE`).
- ACME only (`cert_source = 'acme'`). Test certificates and the D10a restart budget work unchanged: the budget is counted per name before each `proxy_apply`, in the hub's database, so it still bounds failed validations without certificate events. The debounced `domains_pause` job, which is fed by events, does not run for remote names; the budget alone bounds them (accepted in ADR 0030).
- **Certificate state** for remote names comes from `cert_status` on that server, read when the domain page or the Poller asks (the 5 s / 15 s / 10-minute Poller of M4a, which only runs while a page is open) and by the daily expiry check, once per connected server. With the server offline it is "unknown (web1 is offline)", never "valid".
- `domains.check` on a remote domain runs the DNS part. It compares the records with the address the server's session comes from, labelled "the address web1 connects from; behind NAT this is not the address it serves on". The HTTP probe answers "not available for domains on other servers yet". When the server runs without `--proxy`, adding a domain is refused with the fix.

### D10. Failure modes

| Event | Hub | Remote server | Shown |
|---|---|---|---|
| Disconnect during `pull` or `check` | The op fails with `ErrServerDisconnected`; the job takes the existing transient retry once (15 s) if attempts remain, through a new session that must be synced | nothing changed (maybe a pulled image) | Failed `server_disconnected`, `app_safe` yes |
| Disconnect after `start`, before `switch` | Fails; the candidate is kept for the sync | old version serving, candidate running unrouted | Failed, `app_safe` yes ("the previous version was not touched"); the sync removes the candidate (uncommitted) |
| Disconnect during `switch` (no answer) | No commit; `keep` the candidate; `app_safe` unknown | its table may point at the candidate (healthy) | Failed `server_disconnected`, `app_safe` unknown; the sync re-applies the database's routes (old version), then removes the candidate |
| Disconnect after `commit` | The deploy is **succeeded** (the commit is the truth); drain and `stop_old` are left to the sync | both versions running, new one routed | "Succeeded; the previous version is removed when web1 reconnects" |
| Disconnect in a stop-first gap | Fails; `app_safe` no | maintenance page served, old stopped | Failed, ◆ Needs attention; the sync removes the candidate, starts the old version and applies routes |
| Hub restart mid-deploy | `ResolveInterrupted` (database only) as today; the sync on reconnect settles the containers | apps keep running | Failed (interrupted by restart), `app_safe` from the resolver's rules; containers settled at the sync |
| Agent process restart or server reboot | Session ends, then a sync | saved routes applied at start (D7), Docker restarts the containers | Offline, then Connecting, then Connected |
| Hub down for hours | nothing runs for that server | apps serve, certificates renew | Offline on return, until the sync |
| Revoke during a deploy | The next op fails `ErrRevoked`; the job fails `server_revoked`; nothing further is sent | unchanged | Failed; server Revoked |
| Re-enroll on a new machine (new instance id) | `instance_reported` set; mutations refused | | Instance changed; `servers.accept_instance` (D11) |
| Registry read error | The op fails `ErrRegistryUnavailable`, the session stays (M10a); the job takes the transient retry once | | Failed with "try again" |
| Agent without a needed capability | Refused when asked for (409) | | Agent needs an upgrade |
| Clock skew | Measured, warned over 120 s, never used in decisions | ACME may fail on a wrong clock | Warning on the server page |
| Stream cap (8 per session) reached | The op fails `ErrTooManyStreams`; a deploy stage takes the transient retry once | | "web1 is busy; try again" |
| Remote disk below `MinFreeBytes` | `image_pull` fails `disk_full` (as today) | | Failed with the free space; Needs attention from `docker_root_free_bytes` |
| Compromised or broken remote agent | Every line is strictly parsed, capped and cleaned; it can affect only its own services and the hub's view of it | | |

**Time bounds.** No job waits for a server to come back: an op on a missing session fails at once. A queued deploy for an offline server is refused when it is asked for, and fails at once if the server went away after it was queued.

### D11. Actions

| Action | Risk / scope | Flags | Change |
|---|---|---|---|
| `servers.list` | read | | adds a first row for this server (`kind: local`), and per server: `status` (D6 table), `services` (count), `agent_version` with `hub_version`, `caps`, `docker_version`, `clock_offset_s`, `docker_root_free_bytes`, `last_seen_at`, `attention` (reason codes) |
| `servers.get` **new** | read | | `{name}` (or `local`) → the above plus `instance_id`, `app_subnet`, `cert_not_after`, `enrolled_at/from`, and its services (id, project, name, state, state time) |
| `servers.sync` **new** | mutate / write | | `{name}`: queue a sync now ("Check now"); 409 when offline; no-op when one is queued |
| `servers.accept_instance` **new** | destructive / admin | Sensitive, SessionOnly, typed confirmation of the name | records `instance_reported` as `instance_id` and queues a sync. The dialog says the services there need a redeploy and that volumes made under the old instance are not attached (their names differ) |
| `servers.add`, `servers.revoke` | unchanged | | the revoke dialog names the services on the server and says they keep running unmanaged |
| `services.create` | unchanged | | `server` (optional); the D8 refusals |
| `services.delete` | unchanged | | `forget` (D8) |
| `services.list`, `services.get`, `services.runtime` | unchanged | | `server`, `server_status`, state time |
| `services.deploy` and friends, `domains.add` | unchanged | | refused when asked for while the server is offline, revoked, pending, too old or instance-changed (409, reason and fix) |
| `docker.inventory` | unchanged | | `server` (optional). The 45 s cache keeps **one** answer for the most recently read server (memory unchanged); "Sizes", prune and the previews answer 409 for a remote server |

MCP sees the read actions as today (read tokens). No new action is token-callable beyond its scope's rules, and `servers.accept_instance` is session-only.

### D12. The Servers page and per-server views

Plan 0029 places **Servers** in the sidebar's Infrastructure group. M10b gives it its own URL, **`/servers`**. `/settings/servers` becomes a client-side redirect (`replaceState`) and the Settings home card links to `/servers`, so old bookmarks work.

- **`/servers`**: page header pattern (`h1` "Servers", the subtitle "Where your apps run", primary action "Add server" on the right; the existing add dialog with the command to copy moves here). The list uses `ResponsiveTable` (cards under 768 px). Columns: Name (link), Status (icon + text: never colour alone), Services, Agent (version; "upgrade" flag), Certificate (expiry; a flag at 30 days or less), Last seen. "This server" is the first row. Empty state: "Only this server so far" with a link to the guide. With the agent listener off, the page says how to turn it on (the M10a message).
- **`/servers/[name]`**: `h1` the name, the status line as text in a live region (`role="status"`; updated only by Check now and on load, never by a poll). Sections:
  1. **Status**: a definition list (connection, checked at, agent version against the hub's, Docker version, CPUs and memory, free disk on Docker's data root, clock offset, certificate expiry, enrolled at and from, instance id). Each unknown value says "unknown" and why.
  2. **Needs attention**: one line per reason (offline, agent too old, instance changed, clock, disk, certificate, network refused), each with its fix.
  3. **Services on this server**: name, project, state with its time; links to the service pages.
  4. **Actions**: Check now (`servers.sync`; its result is announced), Docker inventory (a link to `/docker?server=name`), Re-enroll (the M10a dialog), Revoke, and Accept new instance (only in that state, with typed confirmation).
- **New service** (image source): a "Server" select, shown only when at least one server is enrolled. Each option carries its state ("web1, offline"). Choosing a remote server hides Public port and Bind mounts and says why in one line, linked to the guide.
- **Service pages**: the header shows "on web1" (a link). With the server not connected, a banner says what is known and since when, and deploy buttons are disabled with the reason as visible text, not only `disabled`.
- **Docker page**: a server select (the URL keeps `?server=`); for a remote server the Sizes and prune controls are replaced by "Not available for other servers yet".
- **Overview › Needs attention**: one entry per server attention reason, deduplicated per server.
- **Accessibility:** axe in the eight Playwright projects; the selects are native with visible labels; the status icons are `aria-hidden` with the text present; focus returns to the trigger after each dialog; the redirect moves focus to the new page's `h1`. A screen-reader checklist `docs/accessibility/m10b-servers-checklist.md` is added for the maintainer's pass.
- **Polling:** none added. The pages load once; Check now and Refresh re-read. The footer status poll and the domain Poller are unchanged.

### D13. Retiring the shared agent token (ADR 0030 decision 8)

- **Removed:** the token path in `Hub.ServeHTTP` (`authorized`, `tokenNameFree`, the `?id=` parameter), `hub.ValidateToken` and `token.go`, the server's generation of `DATA/agent.token`, the agent's `--agent-token-file` and `SD_AGENT_TOKEN`, and the shared-token branch of `stillValid`. `ServeHTTP` without a client certificate answers **401** "the shared agent token was removed in ServerDock <version>: enroll this server (docs/guides/add-a-server.md)", counted on the failure limiter like any failed credential.
- **The hub** that finds `SD_AGENT_TOKEN` set or `DATA/agent.token` present logs one warning at start ("no longer used; delete it"). `serverdock doctor` lists it. It does not refuse to start, because ignoring a credential only removes access, and it does not delete the file.
- **The agent** without `DATA/identity` exits 78 with "this server is not enrolled: run serverdock agent enroll (the shared token was removed in <version>)". A token given to an enrolled agent was already only warned about (M10a).
- **Migration path for existing agents** (in the guide and the changelog's breaking-changes section): before upgrading the hub, add each token agent's name in Servers › Add server, run the printed command on that host, and restart the agent without the token. An M10a hub accepts both, so this works in any order. After the upgrade, a token agent gets the 401 above. Phase 1 remote agents could only send logs, so no app is affected.
- The bench's S4 scenario and every test that used the token move to an enrolled identity. A test helper `hubtest.EnrolledAgent(t, name)` makes a CA, a registry row and a certificate.

### D14. Footprint budget

| What | Budget | Justification / gate |
|---|---|---|
| Hub idle with no remote server (S2) | **no change** (≤ +0.3 MB noise) | no code runs without servers; CI S2 gate, tripwire 80 MB |
| Hub per connected remote server | the M10a session (yamux's 3 goroutines, the drain goroutine, the 30 s keepalive) plus **< 300 KiB** (`Routes`, state map ≤ 100 entries, last `server_info`, allocator view); **no new goroutine or timer** | `TestNoGoroutinePerServerBeyondSession` counts goroutines with 0 and 3 enrolled fake agents; new report-only scenario **S12** (hub + 3 real agents, idle 10 min): RSS delta per server ≤ 1 MB, idle CPU unchanged |
| Hub background work | none at idle; per connect: one `server_sync` job; per disconnect: one `server_offline_check` row on the existing scheduler timer | two rows added to the Background work table |
| Remote node, edge mode, no domains (S4) | ≤ **+1.0 MB** over the current 48.0 MB median (tripwire 50 MB) | S4 moves from the preview proxy to `--proxy`; above +1 MB needs a written reason and a `footprint` review before merge |
| Remote node with one domain (new report-only S4d) | report only | ACME issuance against Pebble in CI |
| Remote agent without `--proxy` | must stay inside the M10c slim plan's reach | `TestAgentSideImportsNoControlPlane`: `go list -deps` of `internal/agent/...`, `internal/agentops`, `internal/policy` contains none of `internal/store`, `internal/deploy`, `internal/actions`, `internal/servers`, `internal/jobs`, `modernc.org/sqlite` |
| Binary (`-tags spa`, gzip -9) | ≤ **+120 KB** | the 23 MB ceiling (ADR 0029; the last local measure was 22.72 MB, so about 280 KB of room); measured at step 12 against the release container |
| SPA JS | new track `servers` ≤ **+5,500 B** gzip (the Servers page moves from Settings, plus the detail page, the selects and the banners); total about 333.4 KB of the 350 KB hard ceiling; first load unchanged (lazy route chunks) | `web/scripts/size-limits.mjs` |
| CSS | inside the existing 20 KB allowance | |
| Dependencies | **none new** | |

### D15. Security notes

- **New inputs on the agent:** every argument of the `EnrolledOK` ops (D2), each strictly decoded (`decodeStrict`: unknown and duplicate keys refused) and checked against the agent's own instance, subnets and policy. `DATA/proxy-state.json` is validated like a request before it is applied.
- **New inputs on the hub:** `server_info` (4 KiB, strict, cleaned; `instance` must be 32 hex, `caps` bounded; numbers range-checked), the IPs from `container_inspect` (used only inside that server's routes, and only within its recorded subnet), `cert_status` and `docker_inventory` (existing caps). New action inputs: `server` on `services.create` and `docker.inventory` (a valid name or omitted), `forget`, `servers.sync/get/accept_instance` (`NameIn`).
- **Permissions:** creating a service on a server needs the same scope as `services.create`. Accepting a new instance and forgetting a revoked server's service are admin, session-only and typed-confirmed. No API token or MCP client can create enrollment tokens or accept instances.
- **Secrets crossing to remote servers:** env values and registry credentials, only inside the mTLS channel, per op, never stored on the agent (D8). Uploaded certificate keys and S3 credentials never go to a remote server in M10b.
- **Attack surface removed:** the shared token (any holder could connect under an unregistered name). Security open item #3 is closed.
- **Attack surface added:** an enrolled server can now be told to run containers (bounded by the policy and D3), and its edge proxy listens on `:80` and `:443` of that server (the same Caddy rules as the hub's: no on-demand issuance, explicit names). A compromised hub can control the apps on every enrolled server; this is in the threat model (`security.md` A-row for the hub), and the agent limits it to policy-checked containers.
- **Denial of service:** the per-session stream cap (8), the op timeouts and `MaxOpBytes` bound what one server can cost the hub. One `server_sync` is queued per server at a time, so a flapping agent costs at most one queued job and the 1 s to 30 s reconnect back-off.
- **Audit:** every action is audited as today. The sync's container removals and starts run through `reconciler.remove_container` and its siblings with the server in the target (`web1/service 12`).

## Steps

Each step is one implementer session, keeps every existing test green, and is testable on its own. Steps 1 to 3 touch only the agent side; steps 4 to 9 the control plane; step 10 the web; step 11 removes the token; step 12 measures and documents.

1. **Op scope and server facts.** `OpSpec.EnrolledOK`, `ModeEnrolled`, `handlerTable` and `runOnce` (identity → `ModeEnrolled`), `openStream`'s refusal for non-certificate sessions, the `server_info` op and its handler (capabilities, Docker facts, `statfs`, `now_ms`), and `DATA/instance` (create once, keep across `--force`). No Docker op is marked `EnrolledOK` yet except `server_info`. Tests: `TestEnrolledAllowlistPinned` (only `server_info` at this step; step 2 extends the pinned set), `TestEnrolledOpRefusedOnTokenSession`, `TestEnrolledOpNotInRemoteModeTable`, `TestInstanceIDCreatedOnceAndKeptAcrossForceEnroll`, `TestServerInfoBoundedAndStrict`.
2. **Agent-side least privilege and remote handlers.** `agentops.Deps.Remote` and its refusals (binds, ports, networks, the registry address check with `allow_private`, the agent picking subnets in `network_ensure` and `project_network_ensure`, `health_check` targets, `proxy_apply` fields); mark the D2 ops `EnrolledOK`; wire the handlers into `serverdock agent` (Docker client, own instance, `Remote: true`, `BindCheck: nil`). Tests: `TestRemoteCreateRefusesBindsPortsForeignNetworks`, `TestRemoteOwnershipIgnoresHubInstance`, `TestRemotePullRefusesLoopbackLinkLocalMetadata`, `TestRemoteSubnetPickAvoidsHostAndDockerNetworks`, `TestRemoteHealthTargetInsideSubnet`, `TestRemoteDepsAreLeastPrivilege`, `TestRemoteAgentLogsNoArguments` (a sentinel in env and auth through failing ops), `TestAgentSideImportsNoControlPlane`; the pinned allowlist updated to D2's set.
3. **Edge proxy and saved routes.** `proxy` edge mode (config without `Panel`: `:80` ACME + redirect + "being set up", `:443` app domains, the tls app rules), `--proxy`, `--http-listen`, `--https-listen`; the remote `proxy_apply` rules; `DATA/proxy-state.json` written after success and applied at start before dialling; remove `--proxy-listen/--proxy-upstream`. Tests: `TestEdgeConfigGolden` (no panel, no control socket, no on-demand path, no `trusted_proxies`, no HTTP/3), `TestRemoteProxyApplyRefusesPanelUploadsCARootIssuerPorts`, `TestProxyStateSavedAndAppliedBeforeDial`, `TestBadProxyStateStartsEmptyAndSaysWhy`, the M4a invariants (`TestGeneratorInvariants`) over edge mode; a local S4 measurement with `--proxy`.
4. **Migration and registry.** `0019_remote_servers.sql`; `servers.Registry` gains `RecordInfo`, `RecordInstance`, `AcceptInstance`, `RecordSubnet`, `Seen`; `services`/`deploys` read and write `server_name` (NULL = this server) and the enqueue copies it. Tests: `TestMigration0019RemoteServers`, `TestIPUniquePerServer`, `TestProjectRunsOnOneServer`, `TestServiceCannotChangeServer`.
5. **Ops resolver and per-server pieces.** `serverops.go` (`For`, session binding, the errors of D6), per-server `Routes` and allocator views, the lock order with the server sync mutex; `localCaller` becomes the resolver's local case; nothing remote is reachable from actions yet. Tests: `TestResolverRefusesOfflineRevokedPendingTooOldInstanceChanged`, `TestOpsBoundToOneSession` (a replaced session fails the next op), `TestLocalPathUnchanged` (the M3a/M3b suites pass untouched), `TestLockOrderWithServerSync` (`testhooks`).
6. **Sync and offline alerts.** The `server_sync` and `server_offline_check` job kinds, queued from `ServeHTTP` on attach and session end; the sync steps of D6 reusing `resync.go` over an `Ops`; `Session.Synced`; `last_seen_at`; the `server_offline` alert. Tests with an in-process fake enrolled agent (the real `agent.Serve` in `ModeEnrolled` over a pipe with fake Docker handlers): `TestSyncRecordsInfoSubnetAndInstance`, `TestSyncSettlesCommittedAndUncommitted`, `TestSyncStopFirstGapRemovesCandidateFirst`, `TestSyncSkipsBusyService`, `TestInstanceChangeStopsSyncAndBlocksMutations`, `TestOfflineAlertAfterFiveMinutesOnly`, `TestOneQueuedSyncPerServer`.
7. **Remote deploys.** `services.create` with `server` and the D8 refusals; the runner, restart, redeploy, rollback and delete (with `forget`) through the resolver; queue-time refusals; live logs and kept tails from remote sessions; `services.runtime` per server. Tests: `TestRemoteDeployBlueGreen`, `TestRemoteDeployStopFirst`, `TestRemoteRollbackUsesThatServersImage`, the D10 matrix (`TestRemoteDisconnectBeforeStart`, `…AfterStartBeforeSwitch`, `…DuringSwitch`, `…AfterCommit`, `…InStopFirstGap`, `TestRemoteRevokeMidDeploy`, `TestHubRestartMidRemoteDeploy`), `TestOfflineServerRefusedAtQueue`, `TestRemoteServiceRefusesPublicPortBindsAndOtherKinds`, `TestRemoteSecretsNeverLeak` (sentinel suite over the remote path: reasons, stage details, job errors, audit rows, kept logs, the hub's log, the agent's log), `TestForgetOnlyForRevokedServer`.
8. **Remote domains.** Per-server route lists with domains, ACME-only rule, the restart budget per server's apply, `cert_status` reads per server (domain page, Poller, daily expiry check), the `domains.check` wording for remote domains, the "runs without --proxy" refusal. Tests: `TestRemoteDomainGoesToItsServerOnly`, `TestPanelDomainNeverOnRemote`, `TestRemoteCertStatusUnknownWhenOffline`, `TestRestartBudgetCountsRemoteApplies`, `TestUploadRefusedForRemoteDomain`.
9. **Actions and API.** `servers.list` (with the local row), `servers.get`, `servers.sync`, `servers.accept_instance`, the `server` fields and refusals of D11, `docker.inventory` with `server` (one cached answer); regenerate `docs/api/openapi.json` and `web/src/lib/api-types.ts`. Tests: the policy matrix rows for the new actions (`TestRESTActionPolicyMatrix`), `TestAcceptInstanceIsDestructiveSessionOnly`, `TestInventoryCacheHoldsOneServer`, `TestOpenAPIGolden`.
10. **Web.** `/servers` and `/servers/[name]`, the `/settings/servers` redirect, the sidebar link, the New service server select and remote-only hints, the service header and offline banner, the Docker page server select, the Overview entries, the `servers` size track. Tests: `web/e2e/servers.spec.ts` (list states: this server, pending, connected, offline, agent too old, instance changed, revoked; detail; Check now announced; add and revoke dialogs; accept-instance typed confirmation; the redirect and focus), `services.spec.ts` (server select, hidden settings with their reason, disabled deploy with visible reason), `docker.spec.ts` (server select, remote controls replaced), axe in the eight projects, a request count showing no poll on the Servers pages; the screen-reader checklist file.
11. **Retire the shared token.** D13: remove the code, flags and file generation; add the start warning, the `doctor` line and the agent's exit message; move every test to `hubtest.EnrolledAgent`; move the bench (S4 and S12) to enrollment (start the hub to make the CA, stop it, `serverdock servers add`, start it, `agent enroll`, start the agent with `--proxy`). Tests: `TestTokenRequestGets401WithTheMigrationText`, `TestServerWarnsAboutLeftoverToken`, `TestAgentWithoutIdentityExits78`, `TestNoTokenCodeLeft` (a grep test for `SD_AGENT_TOKEN` outside docs and the warning).
12. **Integration, measurements and docs.** The real-binary tests below, the kill-9 matrix, S2/S4/S4d/S12 numbers, the binary and JS deltas recorded in `docs/research/05`, the docs list below, ADR 0030 marked accepted once reviewed, `docs/security-evidence.md` M10b rows.

## Test plan

**Go unit and package tests:** listed per step above. All run in CI without Docker, except where marked.

**Integration (real Docker, real binaries through `internal/testbin`, CI `integration` job):**
- `TestIntegrationRemoteDeployAndDomain`: a hub and a separate `serverdock agent` process with its own data directory and instance id (so on one Docker host, they do not see each other's objects), edge mode on high ports, Pebble as the CA. Enroll, create an image service on the agent's server, deploy, add a domain, `curl --resolve` over HTTPS through the agent's Caddy, redeploy blue-green under load (zero non-2xx, as `TestBlueGreenSwitchWithZeroNon2xx`), roll back.
- `TestIntegrationAgentKillNineMatrix`: kill -9 the agent process at each stage boundary of a deploy (hooks from the `testhooks` build), restart it, and check the D10 outcomes and that two versions never serve after the sync.
- `TestIntegrationRemoteServesWithoutHub`: stop the hub, restart the agent process; its saved routes serve the app; start the hub; the sync settles with no change.
- `TestIntegrationTwoInstancesOnOneHost`: the local install and an agent on the same Docker daemon never list, stop or remove each other's containers, networks or volumes.
- `TestIntegrationRevokeStopsTheNextOp`: revoke during a health gate; the deploy fails `server_revoked`; the app keeps serving.

**Playwright:** `servers.spec.ts`, `services.spec.ts`, `docker.spec.ts` additions (step 10), in the eight projects (desktop, 390 px, 320 px, 200 % zoom, dark, reduced motion, forced colours, WebKit), axe with zero violations.

**Bench:** S2 (gate), S4 with `--proxy` (gate), S4d and S12 (report only), with the goroutine dumps attached to the PR.

**Manual check on 1 GB VPSes (maintainer item; required before the release that ships M10b):**
1. Hub on a 1 GB VPS; two 1 GB remote servers, one behind NAT (or with inbound 80/443 closed, which acts the same for serving).
2. Enroll both from Servers › Add server, using the printed command.
3. Deploy one image app to each with a domain on the public one; HTTPS works from that server's address.
4. While a deploy is in its health gate, stop the agent with `systemctl stop`; check the outcome text and that the old version keeps serving; start it; check the sync.
5. Stop the hub; reboot the public remote server; the app serves again without the hub.
6. Revoke the NAT server; its page and its services say "Revoked"; Overview shows it.
7. Record the hub's RSS with 0 and 2 servers connected and each remote's RSS (`serverdock status`, `ps`), and idle CPU over 10 minutes.
8. Screen-reader pass over the Servers pages (`docs/accessibility/m10b-servers-checklist.md`).

## Docs to amend (step 12)

- `docs/architecture.md`: the Transport and Proxy rows of Key decisions; a new section "Remote servers (M10b)" (routing, the op scopes, sync, honest state, the failure table); the Lock order; the Background work table (two rows: `server_sync`, `server_offline_check`, both "no timer of their own"); the footprint paragraph for M10b; the security summary line "Remote agents are read-only" replaced; the repository layout (`serverops.go`, `serversync.go`).
- `docs/security.md`: row 4 (shared token) removed; rows 116 and 117 updated (enrolled scope, two-sided, pinned); rule 3 (no shared token); the hub-compromise row naming what an enrolled server accepts. `docs/security-risks.md`: open item #3 closed. `docs/security-evidence.md`: the M10b surface with its tests.
- ADR 0009 (pointers on decisions 7 and 8 to ADR 0030), ADR 0012 (the third scope), ADR 0027 (consequence on the token: done).
- `docs/features.md` (remote deploys, per-server pages), `docs/roadmap.md` (Phase 2 line: M10b built; "Docker resources view per server" partly), `docs/ui.md` (Servers in the sidebar, the new screens).
- `docs/guides/add-a-server.md`: running the agent with `--proxy` (a systemd unit with `AmbientCapabilities=CAP_NET_BIND_SERVICE`, `User=` in the docker group, `DATA` 0700), opening 80/443 on that server, deploying to it, moving from the shared token, revoking and forgetting. `docs/install.md`: the agent section without the token.
- The changelog: a **breaking changes** entry for the token and the removed preview flags.
- Plan 0028's milestone map: the M10b, M10c and M10d rows point to plans 0031, 0032 and 0033; the remote features deferred above are listed under "later Phase 2".

## Reviews required

| Review | Why | When |
|---|---|---|
| `reviewer` | plan approval; every step's diff | before step 1; per PR |
| `security` | widens the agent op table; secrets to remote servers; edge proxy on remote hosts; token removal; new destructive actions | the design before step 1; the diff of steps 1–3, 7, 8, 11 |
| `systems` | distributed state, sync and settle rules, failure matrix, version and clock skew, hub restart, lock order | the design before step 1; the diff of steps 5–7 |
| `footprint` | S4 edge mode, S12, binary and JS growth, the background-work rows, the import-graph test | the diff of steps 3, 6, 10, 12 |
| `accessibility` | the Servers pages, selects, banners, the redirect | step 10, with screenshots |

## Questions for the maintainer

None blocks the plan. These defaults are chosen and can be changed at review:
1. **The token is removed in the same release as M10b** (not one release later), because Phase 1 remote agents could only send logs. The 401 text and the guide give the migration.
2. **Remote services in M10b are image services with domains only** (no public ports, binds, uploaded certificates, git builds, Compose or databases). Each refusal says so.
3. **No live events, crash alerts or metrics for remote apps in M10b.** State comes from the sync, ops and page loads, with its time; an offline server raises an alert after 5 minutes.
4. **The Servers page moves to `/servers`**, with a redirect from `/settings/servers`.
