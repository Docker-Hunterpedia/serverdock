# Research 08: Import from Dokploy, then Coolify

Date: 2026-12-28. Versions read: [Dokploy v0.32.1][d-rel] (commit f864942) and [Coolify v4.7.13][c-rel] (commit cd400c4). A few file lists come from Dokploy's `canary` and Coolify's `v4.x` branch.

**How far to trust this**

- Everything was read over the web. Nothing was installed or run.
- The fetch tool returns a summary of each page, not the exact text, and cuts long files at 100,000 characters. Check exact names in the source before coding.
- "Inferred" marks what we concluded but did not read. "Not checked" marks what we did not look at.

## Short answer

- Both APIs can give most of the configuration with secrets. Neither gives volume or database data.
- Dokploy needs a **Full access** key of an owner or admin. Coolify needs `read` plus `read:sensitive`, made by a team admin. Coolify never returns variables that are locked ("shown once").
- On the same server, a first report needs no API key: Docker labels carry project and service names. Git source, schedules and backups need the old panel's own database.
- ServerDock cannot yet take over in place. Data must be copied, and it has no way to load a foreign dump or foreign volume files.
- Same-server hand-over: keep the old Traefik in front and let it send moved domains to ServerDock. Switch ports once, at the end (section 6).
- Coolify and Dokploy both have weak spots around networks. ServerDock can do better with per-network unique names (section 7).

## 1. Dokploy

### Data it holds

Projects, environments, applications, Compose stacks, six database kinds, domains, mounts (bind, volume, file), ports, redirects, basic auth, schedules, backups, volume backups, S3 destinations, registries, Git providers, certificates, servers, SSH keys, networks, preview deployments ([schema folder][d-schema]).

- Basic auth passwords are stored as plain text ([security.ts][d-security]).
- Variables can point to project, environment or vault values with `${{...}}`. Vault values are fetched at deploy and not stored ([docs][d-vars]). An import must resolve or flag them.

### API

- Header `x-api-key`, base path `/api` ([API docs][d-api]). Key types: Full access, Read-only, Custom, or a role (Enterprise); may be limited to projects. A key belongs to one organization ([auth.ts][d-auth]).
- Read-only keys get `"[redacted]"` for anything that looks like a secret, including variables and Compose text ([audit-stream.ts][d-redact]).
- Rate limits exist through the auth library; a third party hit one ([PR][d-rate]). The numbers were not found.
- Routers cover all the items above ([routers][d-routers]). `settings.getDokployVersion` and `getOpenApiDocument` tell us what we are talking to.

| Call | Secrets returned in clear |
|---|---|
| `application.one` | variables, build args, build secrets, domains, mounts, basic auth, ports ([service][d-appsvc]) |
| `compose.one` | variables and Compose text; only the refresh token is masked |
| `postgres.one` and similar | database password (inferred from the service code) |
| `destination.one` / `all` | S3 access key and secret |
| `registry.one` | registry password (`all` leaves it out) |
| `certificate.all` | TLS private key |
| `ssh-key.one` | private key, for owner or admin, if not passphrase protected |
| `github.one` | app private key and secrets, for permitted users |

### Encryption at rest

- Newer versions store variables and Compose variables encrypted as `enc:v1:` text ([PR 4789][d-pr4789]), AES-256-GCM, key derived from `ENCRYPTION_KEY` or else `BETTER_AUTH_SECRET` ([encryption.ts][d-enc]).
- **Surprise:** if decryption fails, the raw ciphertext is returned. An import must refuse any value starting with `enc:v1:`.

### Official export

- Project export makes a passphrase-encrypted `.dokploy` file with settings, variables, credentials, domains, mounts and ports. It has **no** volume or database data, backups, servers, registries, Git providers, S3 destinations, SSH keys, networks or certificates ([docs][d-export], [PR 5690][d-pr5690]). Which release has it was not checked.
- The web server backup is a zip with a dump of Dokploy's Postgres plus `/etc/dokploy`. The encryption key is included only if asked ([web-server.ts][d-wsbackup]).

### Disk and names

- `/etc/dokploy/` holds `traefik/` (with `dynamic/acme.json`), `applications/`, `compose/`, `ssh/`, `logs/`, `schedules/`, `volume-backups/` ([constants][d-const], [Traefik setup][d-traefik]).
- Install creates a Swarm, an attachable overlay `dokploy-network`, services `dokploy-postgres` and `dokploy`, and a plain container `dokploy-traefik` ([install script][d-install]). **Surprise:** the script runs `docker swarm leave --force` first.
- `appName` is `type-words-6chars` ([utils.ts][d-utils]). Applications and databases are Swarm services with that name. Database volume `<appName>-data` (seen for Postgres, inferred for others). Compose uses `-p appName` or `stack deploy appName`, so volumes are `<appName>_<volume>` ([builder][d-compose], [docs][d-volbk]). File mounts live under `/etc/dokploy/applications/<appName>/files`.

## 2. Coolify v4

### Access

- API must be switched on ([docs][c-auth]). Tokens are per team, with abilities ([permissions][c-perm]). Secrets need `read:sensitive` or `root` **and** a team admin ([middleware][c-mw]). Limits: 200 requests a minute ([rate limits][c-rate]).
- Endpoints: projects, environments, applications, databases, services, servers, variables, storages, scheduled tasks, database backups, S3 storages, keys, GitHub apps, shared variables, destinations ([routes][c-routes]). No certificate endpoint.

**With `read:sensitive`** ([controllers][c-ctrl]): variable values, Compose text, commands, basic auth and webhook secrets, database passwords and URLs, S3 keys, SSH private keys, GitHub app secrets, file contents of services.

**Not returned:** variables marked "shown once" (cannot be unlocked), Git HTTPS passwords, TLS certificates, images built on the host, any data. Users and sign-in providers were not seen (inferred).

One third party found the variables endpoint left out some database types and needed `read:sensitive` ([issue/PR][c-serveros]).

### Encryption and names

- Secrets are encrypted with Laravel's app key `APP_KEY`, in `/data/coolify/source/.env` ([restore docs][c-restore]). A database backup does not contain it. Encrypted: variable values, private keys, S3 keys, database passwords, file contents, basic auth and webhook secrets ([models][c-models]). The exact cipher format was not checked.
- Data under `/data/coolify/{applications,databases,services,backups,proxy,ssh,images,source}` ([installer][c-installsh]).
- App container `<uuid>-<timestamp>`, previews `<name>-pr-<id>` ([docker.php][c-dockerphp]). Standalone database host is its uuid; volumes like `postgres-data-<uuid>`, `redis-data-<uuid>` ([Postgres][c-pg], [Redis][c-redis]). Compose volumes `<uuid>_<name>` ([volume model][c-vol]). PostgreSQL 18 and later mounts `/var/lib/postgresql`, not `.../data`.
- Labels: `coolify.managed`, `coolify.type`, `coolify.name`, `coolify.projectName`, `coolify.environmentName`, `coolify.serviceName`, `coolify.resourceName`, uuids, pull request id, plus Traefik or Caddy routing labels ([docker.php][c-dockerphp]).
- Proxy container `coolify-proxy`, networks `coolify` / `coolify-overlay`, certificates in `/traefik/acme.json` or Caddy's `/data` ([proxy.php][c-proxy]).
- Coolify has its own [server transfer (beta)][c-transfer], which keeps even locked secrets, but only between Coolify installs.

## 3. What is hard or impossible to move

Checked against `docs/features.md`, `docs/compose-support.md` and `docs/guides/`.

| Item | Problem |
|---|---|
| Nixpacks, Railpack, Buildpacks | ServerDock builds Dockerfile and static sites. Other builders need a Dockerfile, or a fixed image pushed to a registry. Images built on the host are refused by adoption. |
| Swarm replicas, placement, update and rollback settings | No ServerDock equivalent. Report them; run one copy. |
| Traefik labels and middleware | Redirects and basic auth have an equivalent (plan 0037). Custom middleware chains, forward auth, strip prefix, plugins do not (inferred for the last three). |
| Compose | `build`, external networks, separated networks, `configs`, `secrets` are refused ([compose support](../compose-support.md)). |
| Postgres, MySQL, MongoDB, Redis, ClickHouse | Managed engines exist. Registering an existing database works only for Postgres, MySQL and Redis in the official shape. **No way to load a foreign dump.** |
| MariaDB, libSQL | No managed engine today. `features.md` says "MySQL/MariaDB": please correct one side. |
| Bind mounts | Admin only, under `--bind-root`. File mounts have no matching upload today (inferred). |
| Webhooks | URLs and secrets change. Change them at the Git host. |
| Certificates | Not in either API as a full set (Dokploy returns uploaded ones). Automatic ones sit in `acme.json`. |
| Preview deployments | Recreate; do not move running previews. |
| Scheduled tasks | Dokploy and Coolify run them inside the running container ([Dokploy][d-sched], [Coolify][c-task]). ServerDock starts a new short container. Commands may behave differently. Dokploy server scripts run on the host and have no equivalent. |
| Servers, databases, Compose on other machines | ServerDock runs databases, Compose, templates and adoption only on the panel's own server. |

## 4. Moving data safely

- Databases: use dump and restore where possible. Copy files only when the server is stopped or from an atomic snapshot ([PostgreSQL][pg-file]). `pg_dumpall` carries roles; restoring runs code from the source, so treat it as trusted input only ([docs][pg-all]).
- MongoDB: use its backup methods ([docs][mongo]). Redis: an RDB file can be copied while running; stop AOF rewrites first ([docs][redis]).
- MySQL, MariaDB, ClickHouse, libSQL: not checked. Stop the database before copying (inferred).
- Same major version and same processor type for file copies (inferred).

**Steps per app:** rehearse on a copy; lower DNS TTL the day before; turn off auto-deploy and schedules on the old side; stop writers; final dump or copy; start on ServerDock; check health, row counts, sign-in, upload, a scheduled job; switch traffic. **Way back:** keep the old volumes untouched and the old service only stopped. Data written after the switch is lost on the way back unless copied back. Say this on screen.

**Certificates:** Let's Encrypt allows 5 certificates a week for the same set of names ([limits][le]). Copy the old certificate as an uploaded one to avoid a gap, then change to automatic.

## 5. Same server or another server

| | Another server (recommended first) | Same server |
|---|---|---|
| Ports 80/443 | Free | Held by the old Traefik |
| Downtime | Data copy plus DNS | Data copy only |
| Way back | Point DNS back | Restart old services |
| RAM, disk | New machine | Both run; see below |
| Data access | Our agent on the old server (one command there, unless the panel uses SSH) | Local |

ServerDock's agent on enrolled servers cannot read foreign volumes today. An import mode needs new operations, an ADR and a security review.

**In-place takeover** (adopting the containers where they are) is not realistic for a first version: adoption refuses Swarm containers (all Dokploy applications and databases), images built on the host and shared volumes.

## 6. Same server: check first, then hand over

### 6.1 What the Docker socket alone shows

| Readable | Missing |
|---|---|
| Containers, Swarm services (including ones scaled to 0), image, state, published ports | Git source and branch |
| Dokploy labels `dokploy.project`, `dokploy.environment`, `dokploy.application`, `dokploy.service`, `dokploy.organization.id` and ids ([labels][d-labels], [builder][d-builder]) | Schedules |
| Coolify labels (section 2) | Database backup settings, S3 destinations |
| Compose project and service labels; Traefik labels (domains of Compose apps) | Dokploy application domains (they are files in `/etc/dokploy/traefik/dynamic`) |
| Runtime variables, **including secrets**, already resolved | Which values are secret; build-time variables |
| Networks, volumes; volume sizes through Docker's disk usage report (can be slow) | Database size (needs a query) |

- The version that first set the Dokploy labels was not found. Older installs, or apps not redeployed since, may lack them.
- Coolify's variables in the container include "shown once" ones (inferred).
- With more than one Swarm node, the local socket sees only this node's containers and volumes.

### 6.2 The missing part, without an API key

| | Dokploy | Coolify |
|---|---|---|
| Records | Postgres in `dokploy-postgres`, database `dokploy` | Postgres in `coolify-db`, database `coolify` ([compose][c-compose]) |
| Password | Docker secret; older installs use a fixed fallback ([constants.ts][d-dbconst]) | `DB_PASSWORD` in `/data/coolify/source/.env`, also in the `coolify` container's environment |
| Decryption | `ENCRYPTION_KEY` or the auth secret file inside the `dokploy` container | `APP_KEY`, same places as above |
| Tables | `project`, `environment`, `application`, `compose`, `postgres` and other database tables, `domain`, `mount`, `schedule`, `backup`, `security`, `network` ([schema][d-schema]) | `projects`, `environments`, `applications`, `services`, `service_applications`, `service_databases`, `standalone_*`, `environment_variables`, `local_persistent_volumes`, `scheduled_tasks`, `scheduled_database_backups`, `s3_storages`, `private_keys`, `servers` ([schema dump][c-schema]) |

Useful columns: `applications` has `git_repository`, `git_branch`, `build_pack`, `fqdn`, `ports_exposes`, `ports_mappings`; `environment_variables` has `key`, `value`, `resourceable_type`, `resourceable_id`, `is_shown_once`, `is_buildtime`; `scheduled_tasks` has `frequency`, `command`, `container`. The Coolify file is a test schema and may lag the migrations.

**Safest read:** run a query tool inside the database container (official images normally trust local connections; inferred), force a read-only transaction, select named columns only, never copy the whole database. Refuse unknown versions.

- The `serverdock` user cannot read Coolify's `.env` directly (owner-only folder). Running commands in a foreign container is not read-only by itself, and the Docker socket is root-level power.
- This goes against today's rule that ServerDock does not look into what it did not create. It needs an owner-only button, plain wording, an audit entry and a security review.

| Read the database | Ask for an API key |
|---|---|
| Nothing to create; finds locked Coolify values | Permission-checked and documented |
| Breaks when the schema changes | Stable across versions |
| Needs decryption code per product | Server does the decryption |
| Same server only | Works for another server too |

**Recommendation:** show the Docker-only report first. Then offer "Read Dokploy's records". Keep the API key as the fallback and as the path for another server.

### 6.3 Ports 80 and 443

Today the installer wants both free, and `--listen` defaults to `:80` ([install](../install.md)). A "guest install" option must move both listeners. While ServerDock is not on 80/443, it must not request certificates: the certificate authority checks only 80 and 443, and failures count against limits.

#### Option A: ServerDock becomes the front door early (the proposal)

The old Traefik is recreated on local ports; ServerDock takes 80/443 and passes unmoved domains to it. What breaks it:

1. **Dokploy cannot express this.** Traefik is a plain container with `restart: always`, host ports 80, 443 TCP and 443 UDP on all addresses ([install][d-install], [setup][d-traefik]). Ports come from `TRAEFIK_PORT` / `TRAEFIK_SSL_PORT` of the Dokploy process (default 80 and 443). The same value is the port inside the container and in `traefik.yml`, which is not rewritten if it exists.
2. **Dokploy puts the ports back.** Saving Traefik variables or ports, toggling the dashboard, or updating Traefik recreates the container with 80/443 ([settings router][d-settings]). With ServerDock holding them, the start should fail and the code restarts the previous container (read, not tested): a short outage. If ServerDock is down at that moment (upgrade, crash), Traefik takes the ports and ServerDock cannot start. "Reload" only restarts; a Dokploy update does not recreate Traefik.
3. **HTTP/3.** If UDP 443 stays published on the old Traefik, HTTP/3 browsers reach the **old app** even after it moved. It must be unpublished.
4. **HTTPS pass-through is new code.** Stock Caddy does not pass TLS through by name. [caddy-l4][l4] says it is experimental. ServerDock would add it or write its own splitter.
5. **Client addresses.** Unmoved apps would see one address unless ServerDock sends PROXY protocol and Traefik's static config trusts it ([entry points][t-ep]). Without it, IP allow lists and rate limits misbehave.
6. **HTTP-01** for unmoved apps: ServerDock must forward challenge paths on port 80 to Traefik. TLS-ALPN passes through. Dokploy uses HTTP-01 by default.
7. **One new point of failure** for every app, including unmoved ones.

Ending TLS in Caddy instead of passing it through needs every certificate and every middleware moved first. Do not do that.

**Coolify differs:** its proxy compose is saved in Coolify's database and reused, so edited ports survive restarts ([get config][c-getproxy]). A regenerate writes 80/443 again ([proxy.php][c-proxy]). It will not start on a port that is taken ([CheckProxy][c-checkproxy]). WebSockets pass in both designs (inferred).

#### Option B: the old Traefik stays in front (recommended)

For each moved app, ServerDock writes one file in Traefik's `dynamic` folder: these domains go to ServerDock over plain HTTP on a private host address. Traefik keeps ending TLS.

- Certificates, renewals, HTTP/3 and unmoved apps do not change.
- Way back: delete the file (folder is watched; inferred). Automatic when a health check fails.
- Dokploy's settings actions do not remove it (inferred; test).

Needs, and failure cases:

- Writing into `/etc/dokploy` needs root-level access (through a helper container).
- A new HTTP listener for app domains, not reachable from outside. The host firewall may block container-to-host traffic.
- ServerDock never trusts forwarded headers today. It must trust them from Traefik only, or apps see Traefik's address.
- The file needs a higher priority than Dokploy's own route, or the old app keeps answering.
- **Basic auth, redirects and other middleware must be set on the ServerDock side**, or a protected app becomes open.
- The old app must be stopped and its auto-deploy and schedules off, or two copies write data.
- Do **not** pass TLS through to ServerDock instead: Traefik's challenge route has the highest possible priority and answers 404 for unknown tokens ([router][t-internal], [handler][t-http]), so ServerDock could never pass HTTP-01.

#### The final switch (both options end here)

1. Import certificates from `acme.json` (per resolver: `Certificates[]` with domain, certificate, key; [types][t-acme], [store][t-store]). The file is owner-only and holds private keys.
2. Stop Dokploy (scale to 0). Disable the `dokploy-traefik` systemd timer the installer adds, which can start Traefik again ([install][d-install]).
3. Turn off Traefik's restart policy, stop it, move ServerDock to 80/443.
4. Check every domain. On failure, start Traefik again and move ServerDock back.

A gap of a few seconds is expected (inferred). Keep `/etc/dokploy` until the end of the trial.

#### RAM and disk while both run

- ServerDock: about 50 to 60 MB ([install](../install.md)). Old panels: often 0.7 to 1 GB ([research 01](01-coolify-dokploy.md)).
- Test copies run beside the originals, so their memory counts twice. On a small server, move one app at a time.
- Disk: each copy needs twice its data, plus images and 1 GB free.
- **Warn:** a test copy has the real variables. It can send real mail, charge cards or run jobs. Start it with schedules off.

### 6.4 One volume, two systems

- Stop first. Turn off the old auto-deploy, note the replica count, scale the Swarm service to 0. Global services cannot be scaled ([docs][dk-scale]) and need another method. Check no container still mounts the volume.
- **Copy (recommended):** the old volume stays as it was. Way back: stop the new app, scale the old one up.
- **Reuse in place:** saves disk, but ServerDock only lets a service mount its own volumes, Docker cannot rename volumes, and the way back gets changed data. Not for a first version.
- Never run both on one data folder.

## 7. Networks

### Today in ServerDock

One app network per install (`enable_icc=false`, used by the proxy) plus one internal /25 network per project, with the service name as alias ([architecture](../architecture.md)). Compose files with separated or external networks are refused ([compose support](../compose-support.md)).

### Dokploy and Coolify

- **Dokploy:** every service joins `dokploy-network`. A Networks page creates bridge or overlay networks per server (internal, attachable, IPv6, MTU, subnets), attaches them per service, and can detach a service from `dokploy-network`; networks cannot be edited and changes need a redeploy ([docs][d-net], [schema][d-netschema]). Older "isolated deployments" is being replaced by this.
- **Coolify:** each service stack has its own network. "Connect to predefined network" (off by default) joins the destination's network, normally `coolify`. A project is not a network boundary; networks do not cross servers ([docs][c-net]).
- **Complaints:** short names like `api` or `db` collide on the shared network and reach another project ([Dokploy 6028][d-6028], [Coolify 11154][c-11154]); users must add `dokploy-network` by hand for domains ([discussion][d-1067]); Coolify has had bugs with the setting being ignored ([11371][c-11371]) and services joining every external network ([12668][c-12668]); Docker runs out of address ranges ([Dokploy][d-pool], [Coolify][c-pool]).

### How often Compose files use these

No study with numbers for frontend/backend, `internal: true` or external proxy networks was found. A study of 4,103 GitHub projects found network-related options of any kind in 15.5% ([Ibrahim et al.][study]). It is not about self-hosted apps.

| In the source file | Import should |
|---|---|
| Only default, or one own network shared by all | Use the project network (works today) |
| `frontend` / `backend` | Create the same project networks; until then, refuse. Never merge silently |
| `internal: true` | Keep the block, or refuse. Never open it silently |
| External proxy network (`dokploy-network`, `coolify`, `traefik`) | Drop it, ServerDock's proxy routes directly. Then check whether the app also used it to reach another stack |
| Other external network | Map to a shared network, after showing who is on it |

### Docker facts for the design

- Running containers can be connected and disconnected; aliases are per network and set when connecting ([docs][dk-net]). Changing an alias means reconnecting.
- A container on several networks has one default route. `gw-priority` controls it, but only from Engine 28 ([release notes][dk-28]); ServerDock supports 25 and later.
- `internal` networks have no outside access ([docs][dk-compose]). **ServerDock's app network has outside access, and every app joins it.** Honouring `internal` means some services must not join it.
- `enable_icc` defaults to true ([bridge docs][dk-bridge]).
- Default address pools give about 31 bridge networks (our count from [Moby's list][moby]). ServerDock picks its own ranges: up to about 500 /25s in a /16.
- Bridge networks do not span hosts ([docs][dk-bridge]). Without an overlay, a shared network works on one server only; show that in the panel.

### Recommendation

Show the automatic networks read-only; let a project add networks (with an "internet access" switch); let a network be shared, joined per service. Never put a bare service name on a shared network: use `service.project`. Refuse shared networks across servers. Trade-off: more states to check and clean up.

## 8. How others migrate

- Dokploy moves between its own servers by stopping and streaming volumes, with no database dumps, and ignores scale-down errors ([transfer.ts][d-transfer]). Moved volumes can lose labels and be skipped later ([5990][d-5990]). Users report backups lacking app volumes and restore blocked by an empty volume ([discussion][d-3992]).
- Coolify: [transfer][c-transfer], [move between instances][c-migrate]; restore problems with `APP_KEY` ([3761][c-3761], [11056][c-11056]).
- Easypanel documents volume backups without restore in the UI ([docs][ep]). Dokku documents manual export and import ([docs][dokku]). CapRover: not checked.
- Community importers: [LevelRail reference][o-level], [Temps][o-temps], [Portage][o-portage], a [Coolify to Dokploy same-server guide][o-gist] (leaving the Swarm disconnected containers; from a search summary only).
- "Gaps named when leaving" was not researched well enough to state.

## 9. Summary table

"Auto" moves by itself, "Help" needs a person, "No" does not move.

| Item | Dokploy | Coolify | Result |
|---|---|---|---|
| Projects, services | API, labels | API, labels | Auto |
| Runtime variables | API (full key) | API (`read:sensitive`) | Auto |
| Locked variables | n/a | Not in API | Help |
| Domains | API | API | Auto (DNS by person) |
| Git source | API | API | Help (reconnect Git) |
| Dockerfile, static, image apps | yes | yes | Auto |
| Nixpacks and others | yes | yes | Help |
| Compose | yes | yes | Auto if supported, else Help |
| Postgres, MySQL, Redis, Mongo, ClickHouse data | Not in API | Not in API | Help until a load step exists |
| MariaDB, libSQL | | | No |
| Volumes, files | Not in API | Not in API | Help (agent copy) |
| Basic auth, redirects | yes | yes | Auto |
| Other Traefik middleware, Swarm settings | yes | yes | No |
| Scheduled jobs | yes | yes | Help |
| S3 destinations, registries | secrets readable | mostly | Help (test each) |
| Certificates | partly | No | Help (from `acme.json`) |
| Webhooks, previews, users | | | No (set up again) |

## 10. Recommended import, as a person sees it

1. **Connect** (or "Look at this server").
2. **Report**, read only: each project and service, running or stopped, source, domains, databases and size, volumes, ports, jobs, networks; each marked Auto, Help or No.
3. **Create** in ServerDock, switched off. Refuse `[redacted]` and `enc:v1:` values.
4. **Reconnect** Git, registries, S3.
5. **Rehearse** with a copy of the data.
6. **Switch** one project at a time, with **Go back**.
7. **Finish**: take over ports (same server). Delete nothing automatically.

Build order: Dokploy report and create; "load a dump" and "load files into a volume"; data copy and switch; Coolify.

Trade-offs: copying costs disk and downtime but keeps a true way back. Keeping the old proxy in front is safest but leaves Dokploy installed until the end. Database reading gives a better report but must be maintained for every old version.

## 11. Open questions that need a test on real installs

1. Which labels do real, older Dokploy installs carry?
2. Are Dokploy database passwords and other database volume names as inferred?
3. Does Option B survive Dokploy redeploys, updates and Traefik changes? Can Traefik reach the host listener with a firewall on?
4. Which priority does Dokploy's own route use?
5. Do `acme.json` certificates upload cleanly, and can they later switch to automatic?
6. Do local connections inside both database containers work without a password?
7. Do locked Coolify variables appear in the container?
8. How long is the port switch?
9. Compose apps: do copied volumes keep ownership and permissions?

[d-rel]: https://github.com/Dokploy/dokploy/releases/tag/v0.32.1
[c-rel]: https://github.com/coollabsio/coolify/releases/tag/v4.7.13
[d-schema]: https://github.com/Dokploy/dokploy/tree/canary/packages/server/src/db/schema
[d-routers]: https://github.com/Dokploy/dokploy/tree/canary/apps/dokploy/server/api/routers
[d-security]: https://github.com/Dokploy/dokploy/blob/v0.32.1/packages/server/src/db/schema/security.ts
[d-utils]: https://github.com/Dokploy/dokploy/blob/v0.32.1/packages/server/src/db/schema/utils.ts
[d-netschema]: https://github.com/Dokploy/dokploy/blob/v0.32.1/packages/server/src/db/schema/network.ts
[d-dbconst]: https://github.com/Dokploy/dokploy/blob/v0.32.1/packages/server/src/db/constants.ts
[d-api]: https://docs.dokploy.com/docs/api
[d-auth]: https://github.com/Dokploy/dokploy/blob/v0.32.1/packages/server/src/lib/auth.ts
[d-redact]: https://github.com/Dokploy/dokploy/blob/v0.32.1/packages/server/src/lib/audit-stream.ts
[d-rate]: https://github.com/behzodhalil/yawl/pull/29
[d-appsvc]: https://github.com/Dokploy/dokploy/blob/v0.32.1/packages/server/src/services/application.ts
[d-enc]: https://github.com/Dokploy/dokploy/blob/v0.32.1/packages/server/src/lib/encryption.ts
[d-pr4789]: https://github.com/Dokploy/dokploy/pull/4789
[d-vars]: https://docs.dokploy.com/docs/core/variables
[d-export]: https://docs.dokploy.com/docs/core/project-export-import
[d-pr5690]: https://github.com/Dokploy/dokploy/pull/5690
[d-wsbackup]: https://github.com/Dokploy/dokploy/blob/v0.32.1/packages/server/src/utils/backups/web-server.ts
[d-const]: https://github.com/Dokploy/dokploy/blob/v0.32.1/packages/server/src/constants/index.ts
[d-traefik]: https://github.com/Dokploy/dokploy/blob/v0.32.1/packages/server/src/setup/traefik-setup.ts
[d-settings]: https://github.com/Dokploy/dokploy/blob/v0.32.1/apps/dokploy/server/api/routers/settings.ts
[d-install]: https://github.com/Dokploy/website/blob/main/apps/website/public/install.sh
[d-compose]: https://github.com/Dokploy/dokploy/blob/v0.32.1/packages/server/src/utils/builders/compose.ts
[d-builder]: https://github.com/Dokploy/dokploy/blob/v0.32.1/packages/server/src/utils/builders/index.ts
[d-labels]: https://github.com/Dokploy/dokploy/blob/v0.32.1/packages/server/src/utils/docker/dokploy-labels.ts
[d-volbk]: https://docs.dokploy.com/docs/core/volume-backups
[d-sched]: https://github.com/Dokploy/dokploy/blob/v0.32.1/packages/server/src/utils/schedules/utils.ts
[d-transfer]: https://github.com/Dokploy/dokploy/blob/v0.32.1/packages/server/src/services/transfer.ts
[d-5990]: https://github.com/Dokploy/dokploy/issues/5990
[d-3992]: https://github.com/Dokploy/dokploy/discussions/3992
[d-net]: https://docs.dokploy.com/docs/core/networks
[d-6028]: https://github.com/Dokploy/dokploy/issues/6028
[d-1067]: https://github.com/Dokploy/dokploy/discussions/1067
[d-pool]: https://github.com/Dokploy/dokploy/issues/1941
[c-routes]: https://github.com/coollabsio/coolify/blob/v4.x/routes/api.php
[c-auth]: https://coolify.io/docs/api-reference/authorization
[c-perm]: https://coolify.io/docs/api/permissions
[c-rate]: https://coolify.io/docs/api/rate-limits
[c-mw]: https://github.com/coollabsio/coolify/blob/v4.7.13/app/Http/Middleware/ApiSensitiveData.php
[c-ctrl]: https://github.com/coollabsio/coolify/tree/v4.7.13/app/Http/Controllers/Api
[c-serveros]: https://github.com/serveroshq/panel/pull/257
[c-restore]: https://coolify.io/docs/core/backup-and-recovery/instance-restore
[c-models]: https://github.com/coollabsio/coolify/tree/v4.7.13/app/Models
[c-pg]: https://github.com/coollabsio/coolify/blob/v4.7.13/app/Models/StandalonePostgresql.php
[c-redis]: https://github.com/coollabsio/coolify/blob/v4.7.13/app/Models/StandaloneRedis.php
[c-vol]: https://github.com/coollabsio/coolify/blob/v4.7.13/app/Models/LocalPersistentVolume.php
[c-installsh]: https://github.com/coollabsio/coolify/blob/v4.7.13/scripts/install.sh
[c-dockerphp]: https://github.com/coollabsio/coolify/blob/v4.7.13/bootstrap/helpers/docker.php
[c-proxy]: https://github.com/coollabsio/coolify/blob/v4.7.13/bootstrap/helpers/proxy.php
[c-getproxy]: https://github.com/coollabsio/coolify/blob/v4.7.13/app/Actions/Proxy/GetProxyConfiguration.php
[c-checkproxy]: https://github.com/coollabsio/coolify/blob/v4.7.13/app/Actions/Proxy/CheckProxy.php
[c-compose]: https://github.com/coollabsio/coolify/blob/v4.7.13/docker-compose.prod.yml
[c-schema]: https://github.com/coollabsio/coolify/blob/v4.7.13/database/schema/testing-schema.sql
[c-task]: https://github.com/coollabsio/coolify/blob/v4.7.13/app/Jobs/ScheduledTaskJob.php
[c-transfer]: https://coolify.io/docs/core/infrastructure/servers/server-transfer
[c-migrate]: https://coolify.io/docs/applications/operations/migrate-between-instances
[c-3761]: https://github.com/coollabsio/coolify/issues/3761
[c-11056]: https://github.com/coollabsio/coolify/issues/11056
[c-net]: https://coolify.io/docs/services/configuration/networking
[c-11154]: https://github.com/coollabsio/coolify/discussions/11154
[c-11371]: https://github.com/coollabsio/coolify/issues/11371
[c-12668]: https://github.com/coollabsio/coolify/issues/12668
[c-pool]: https://github.com/coollabsio/coolify/issues/3529
[t-ep]: https://doc.traefik.io/traefik/reference/install-configuration/entrypoints/
[t-internal]: https://github.com/traefik/traefik/blob/v3.8.3/pkg/provider/traefik/internal.go
[t-http]: https://github.com/traefik/traefik/blob/v3.8.3/pkg/provider/acme/challenge_http.go
[t-acme]: https://github.com/traefik/traefik/blob/v3.8.3/pkg/provider/acme/provider.go
[t-store]: https://github.com/traefik/traefik/blob/v3.8.3/pkg/provider/acme/local_store.go
[l4]: https://github.com/mholt/caddy-l4
[le]: https://letsencrypt.org/docs/rate-limits/
[pg-file]: https://www.postgresql.org/docs/current/backup-file.html
[pg-all]: https://www.postgresql.org/docs/current/app-pg-dumpall.html
[mongo]: https://www.mongodb.com/docs/manual/core/backups/
[redis]: https://redis.io/docs/latest/operate/oss_and_stack/management/persistence/
[dk-scale]: https://docs.docker.com/reference/cli/docker/service/scale/
[dk-net]: https://docs.docker.com/engine/network/
[dk-bridge]: https://docs.docker.com/engine/network/drivers/bridge/
[dk-compose]: https://docs.docker.com/reference/compose-file/networks/
[dk-28]: https://docs.docker.com/engine/release-notes/28/
[moby]: https://github.com/moby/moby/blob/master/daemon/libnetwork/ipamutils/utils.go
[study]: https://sailresearch.github.io/sail-website/data/pdfs/EMSE2021_A_Study_of_How_Docker_Compose_is_Used_to_Compose_Multi-component_Systems.pdf
[ep]: https://easypanel.io/docs/backups/volumes
[dokku]: https://dokku.com/docs/advanced-usage/backup-recovery/
[o-level]: https://docs.levelrail.com/migration-reference-coolify-dokploy
[o-temps]: https://temps.sh/docs/import-existing-platform
[o-portage]: https://github.com/Dokploy/dokploy/discussions/6111
[o-gist]: https://gist.github.com/JehadurRE/65c4eaec36e2bea07819ed6d27b5eab9
