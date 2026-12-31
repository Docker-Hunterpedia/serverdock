# ServerDock — Features

*Draft 1, 2026-11-20. AI-written; not yet confirmed by the maintainer. Phases refer to [roadmap.md](roadmap.md). "From" credits where the idea comes from in [research/](research/).*

Legend: **P1** MVP · **P2** multi-server & builds · **P3** switching, ShieldDock security, many servers · **P4** daily comfort and teams · **P5** company/scale. (MCP: read-only in P1, write actions in P2. AI is through MCP only: ADR 0053.)

## 1. Install, update, operate ServerDock itself

| Feature | Phase | From / note |
|---|---|---|
| One-command install (`curl … \| sh`), readable script, installs Docker only after asking | P1 | all |
| One-time setup token printed to console (no open setup window) | P1 | Portainer CVE lesson |
| Self-update from the UI: start a candidate, health-check it, then hand over; old version keeps running if the new one fails | P1 | our differentiator |
| Automatic encrypted backup of ServerDock's own state before every update; restore + **"rehearse restore"** dry run | P1 | Coolify (pre-update backup) + ours |
| Signed releases (cosign), verified on self-update | P1 | security baseline |
| ServerDock's own state backup is also copied to the backup S3 target (uploaded, read back and checked, 7 copies kept; a visible switch, on by default; restore by the documented manual steps) | P1 | ADR 0023 |
| Light, dark or system theme; a Getting started checklist; Dismiss for notices; a services filter with collapsible projects; real container names with a copyable `docker exec` command (a browser terminal is P2) | P1 | plan 0020 |
| `serverdock bench`: reproducible idle RAM/CPU report | P1 | gap nobody fills |
| Pre-flight checks: Docker version/API, ports 80/443, DNS, disk, cgroup v2 | P1 | CapRover lesson |
| Control plane on your laptop (desktop/CLI mode), nothing public | P5 | Openship, Kamal |

## 2. Deploy apps

| Feature | Phase | From / note |
|---|---|---|
| Deploy from Docker image | P1 | all |
| Deploy from Dockerfile in a git repo | P1 | all |
| Deploy Docker Compose stacks (parsed with compose-go, policy-checked) | P1 | Dokploy, Komodo |
| Railpack auto-build (no Dockerfile needed) (**built, plan 0045**; [guide](guides/git-providers.md#without-a-dockerfile-railpack); tried against real Railpack only with a minimal app) | P2 | Railway; Nixpacks is deprecated |
| GitHub / GitLab / Gitea / Bitbucket integration, push-to-deploy webhooks, commit status (**built, plan 0038** for GitLab, Gitea/Forgejo and Bitbucket Cloud); PR comment is open | P1 (GitHub, generic webhook) / P2 (others) | Coolify, Dokploy |
| Zero-downtime blue-green handover with **post-deploy health gate and automatic rollback** | P1 | Kamal + ours |
| One-click rollback to any previous deploy using a **per-deploy config snapshot** (image + env + compose + routes); a deleted version's image is pulled again by digest, or rollback says it is unavailable | P1 | Openship |
| Auto-cancel superseded deploys; per-app deploy lock | P1 | Coolify |
| Pre/post-deploy commands (migrations) — **built, plan 0037** | P2 | Dokploy request |
| PR preview deployments, **including Compose** (**built, plan 0045**; [guide](guides/previews.md); Bitbucket and a pull request comment are open; not yet tried with a real GitHub App update or GitLab merge request) | P2 | Coolify, Dokploy #2028 |
| Compose change review: diff before apply (**built, plan 0044**; [guide](guides/first-deploy.md#applying-a-file-again)) | P2 | Openship |
| Environment variables & secrets, encrypted at rest, reveal is explicit and audited; shared variables | P1 | ours |
| Environments (prod / staging) per project (**built, plan 0039**; [guide](guides/environments.md)) | P2 | Dokploy |
| Scheduled jobs / cron per app — **built, plan 0037** | P2 | all |
| Move or copy an app to another server (**built, plan 0046**; [guide](guides/moving-apps.md); tested with one Docker daemon only) | P2 | Dokploy #812 (top request), Openship |
| Registry-less push: send only missing layers to the target server | P5 | Uncloud |
| **Import from Dokploy, then Coolify**: a report first, then projects, apps, databases, domains, variables and data; the old server keeps running until you switch. CapRover only if people ask | P3 | Temps. Moved from P5 by the maintainer 2026-12-28 |

## 3. Builds

| Feature | Phase | From / note |
|---|---|---|
| Local build with cgroup memory/CPU caps so builds can't OOM your apps | P1 | ours |
| Dedicated **builder server** (agent role `builder`, BuildKit started on demand) (**built, plan 0045**; [guide](guides/builds-elsewhere.md); not yet tried with an arm64 server and an amd64 panel) | P2 | Komodo, Coolify, Dokploy |
| Build in CI (generated GitHub Actions workflow → registry → deploy) (**built, plan 0045**; [guide](guides/builds-elsewhere.md#github-actions); not yet run in a real repository) | P2 | ours |
| Registry cache; optional built-in registry (Zot) | P4 | |

## 4. Domains, proxy, TLS

| Feature | Phase | From / note |
|---|---|---|
| Embedded Caddy: automatic HTTPS, HTTP/2/3, WebSockets, atomic JSON config (no labels) | P1 | research/03 |
| Routing/TLS decoupled from app health: a cert/DNS problem means "needs action", not "down" | P1 | Openship |
| Actionable domain diagnostics: "DNS points elsewhere", "port not listening", "rate-limited by Let's Encrypt" | P1 | Kamal pain |
| Wildcard domains via DNS-01 (Cloudflare first, more providers later) (**built, plan 0041**; [guide](guides/dns-cloudflare.md)) | P2 | Coolify. Uses the same stored DNS provider token as the DNS provider integration ([§14](#14-big-phase-2-features-maintainer-2026-12-11)): one token, one place to rotate it |
| Redirects, basic auth and maintenance mode (**built, plan 0037**); custom error pages | P2 | Coolify, Openship |
| Cloudflare-aware: real client IP, "is anything bypassing the CDN?" check (**built, plans 0040 and 0041**) | P2 | ours. Request logs with Cloudflare lookups build on it ([§14](#14-big-phase-2-features-maintainer-2026-12-11)) |
| SSO forward-auth in front of any app | P5 | Cosmos. Rate limiting and IP/country rules moved to P2 (ShieldDock app protection, QSEC-2, and the proxy firewall in [§14](#14-big-phase-2-features-maintainer-2026-12-11)) |

## 5. Databases & backups

| Feature | Phase | From / note |
|---|---|---|
| One-click Postgres, MySQL/MariaDB, Redis/Valkey | P1 | all |
| MongoDB, ClickHouse (**built, plan 0042**; [guide](guides/databases.md)); others | P2 | |
| Scheduled backups to S3-compatible storage (zstd, encrypted) | P1 | all |
| Volume backups (**built, plan 0042**; [guide](guides/volume-backups.md)); incremental copies (open) | P2 | Cosmos, Coolify |
| **Automated restore tests**: every 1 to 90 days a scheduled database backup is restored into a throwaway container and read back; also on demand — **built, plan 0038** | P2 | gap nobody fills |
| Restore with approval and a pre-restore snapshot | P1 | ours |
| Load a dump into a managed database, or an archive of files into a new volume (**built, plan 0057**; [guide](guides/loading-data.md)) | P2 | |

## 6. Servers & multi-server

| Feature | Phase | From / note |
|---|---|---|
| Local server managed in-process (single binary) | P1 | Beszel/PocketBase model |
| Remote servers via **outbound agent** (works behind NAT/CGNAT, no inbound ports, no stored SSH keys) | P2 | Portainer Edge, Komodo. **Built (M10a/M10b, plans 0028 and 0031, ADR 0027, ADR 0030):** per-server enrollment and certificate, no shared token; image services deployed to an enrolled server with the same health gate, blue-green or stop-first switch and rollback; each remote server serves its own domains with `serverdock agent --proxy`; honest per-server state (never healthy unseen, "not available" for metrics); the Servers page. Since then also there: builds from Git and from a folder you send (plan 0045), volume backups (plan 0042), the Docker page and moving apps (plan 0046). Not yet for remote servers: Compose services, databases, public ports, static sites, bind mounts, templates, adoption, uploaded certificates, metrics and crash alerts |
| One-time SSH-assisted agent install (key used once, then discarded) | P2 | ours (**built**, M10c, plan 0032, shipped in v0.1.1) |
| The server's own pages: overview, services, logs, updates, disk, terminal, settings, check everything with fixes, repair (**built, plan 0049**, [guide](guides/your-server.md); on the server ServerDock runs on, connected servers come with 3D) | P1 | [ADR 0054](decisions/0054-root-helper-for-buttons.md) |
| Server overview: Docker info, disk, cgroup, OS updates available (Docker of connected servers **built, plan 0046**; system updates of connected servers open) | P2 | |
| Private networking between servers (WireGuard mesh) | P5 | Uncloud |
| Cloud provisioning (Hetzner first) | P5 | Coolify |

## 7. Observability

| Feature | Phase | From / note |
|---|---|---|
| Host + container metrics from cgroup v2 (no `docker stats` polling), SQLite rollups | P1 | research/03 |
| Live logs streamed only while someone watches; streams always cancelled | P1 | Dokploy CPU-storm lesson |
| Cross-service log search (grep on the agent) over app container logs | P1 | ours. Corrected 2026-12-11: the embedded proxy keeps no access log ([plan 0011](plans/0011-m8-observability.md), Out of scope), so P1 search covers app services only. Proxy access logs came with the request logs in [§14](#14-big-phase-2-features-maintainer-2026-12-11) (P2, **built, plan 0040**) |
| Request ID tracing from proxy to app logs (**built, plan 0040**; [guide](guides/request-logs.md)) | P2 | ours |
| Alerts (container down, restart loop, disk/RAM thresholds, cert expiry, backup failed, and a check that every service came back after Docker or the server restarted) | P1 | all |
| Notifications: email, webhook, Telegram, Discord, Slack, ntfy (the last three **built, plan 0038**) | P1 (email, webhook, Telegram) / P2 (rest) | all |
| Request analytics from the proxy log | P4 | Coolify |
| Prometheus `/metrics` endpoint; log/OTLP export | P4 | Dokploy |
| Uptime checks and public status page | P3 | Temps, ServerOS. Moved from P5 by the maintainer 2026-12-28 (§15) |

## 8. Web terminal & files

| Feature | Phase | From / note |
|---|---|---|
| Container shell in the browser (xterm.js), authenticated like REST, short-lived tickets (**built, plan 0047**; [guide](guides/terminal.md); on the panel's own server only) | P2 | all |
| Host root shell: off by default; when enabled needs admin + fresh 2FA code + typed hostname confirmation each time (**built, plan 0047**; [guide](guides/server-shell.md)) | P2 | ours |
| File browser for volumes (read; write behind permission) | P4 | Coolify |

## 9. AI: through MCP only (ADR 0006, ADR 0053)

| Feature | Phase | From / note |
|---|---|---|
| **One typed action registry** behind UI, REST, CLI, MCP — AI can never do more than the caller | P1 | research/03 |
| MCP endpoint, **read-only**, scoped `read` tokens, secret redaction, tool output treated as untrusted | P1 | ours, Coolify, Dokploy |
| MCP investigation tools: failing services, explain deploy failure, what changed (**built, plan 0038**); search logs, logs around a time, trace request (**built, plan 0047**; [guide](guides/mcp.md); no run with a real AI client yet), audit trail (open) | P2 | ours |
| MCP write actions: a client asks → `pending_approval` → approve in the panel → execute; destructive needs typed confirmation — **built, plan 0038** | P2 | research/03 |
| Claude Code skills (`/serverdock:investigate` and `/serverdock:change`; **built, plan 0047**; [guide](guides/mcp.md#skills-for-claude-code); no run with a real AI client yet) | P2 | Temps |
| **"Ask your AI"** on failed deploys, logs and alerts: copies a ready question for the MCP client you already use | P3 | instead of a built-in AI with an API key (ADR 0053) |
| Plain explanations of common failures, without AI ("restarted 5×, out of memory at the 512 MB limit") | P3 | ours |
| A built-in AI, an API key in ServerDock, or a chat in the panel | not planned | ADR 0053, maintainer 2026-12-28 |

## 10. Templates (one-click apps)

| Feature | Phase | From / note |
|---|---|---|
| Template catalog in Compose format with variables (**built, plan 0044**; [guide](guides/templates.md)) | P2 | all |
| **CI-tested templates**: each template is installed, health-checked and upgraded in CI; pinned versions (**built, plan 0044**, for the templates in the program; its first run is open) | P2 | gap: catalogs rot |
| Import Coolify's templates (Dokploy's are **built**, ADR 0051) | P4 | research/01 |
| Easy community contribution format (**built, plan 0044**; [guide](guides/templates.md#contribute-a-template)) | P2 | Runtipi |

## 11. Teams, access, API

| Feature | Phase | From / note |
|---|---|---|
| Single admin + 2FA (TOTP), passkeys | P1 | TOTP in M2; passkeys in M4b (after M6; plan 0002 Revision 1), once the panel has a domain and a trusted certificate |
| Clear sign-in and guided first setup: one card, Show/Hide password, a Caps Lock hint, one-time code cells, a cancellable passkey request, a six-step wizard with an optional panel address, and one status icon for each meaning (error, warning, high, info, ok), never colour alone | P1 | plan 0025, maintainer 2026-12-11 |
| REST API (OpenAPI) + CLI (`serverdock app`, **built, plan 0038**) | P1 (API) / P2 (CLI) | all |
| Organizations, projects, roles (owner/admin/developer/viewer), per-project access — **free** | P4 | paywalled elsewhere |
| OIDC/SAML SSO | P4 | Dokploy Enterprise |
| Hash-chained audit log, exportable | P1 (log) / P4 (export) | ours |
| GitOps: whole platform state as a file in git with drift detection | P4 | Komodo Resource Sync |
| External secret managers (1Password, Vault, Bitwarden) | P4 | Kamal |
| Plugins / extension points | P5 | Dokku |
| HA control plane (Postgres backend) | P5 | |

## 12. Added after the gap check (2026-11-20)

These are features competitors have that the first draft missed. They were found by checking every feature in [research/](research/) against this file.

| Feature | Phase | From |
|---|---|---|
| Private registry credentials (GHCR, Docker Hub, self-hosted) | P1 | all |
| Persistent volumes & bind mounts (policy-checked), per-project private network with service DNS names | P1 | all, Uncloud. Own and shared networks and "no internet" per service (plan 0053; [guide](guides/networks.md)) |
| Automatic disk cleanup: old images (per-service versions kept, 1–10), with a disk-use breakdown; never removes what ServerDock did not pull | P1 | common pain (disk full) |
| Docker resources view: all containers, images, volumes, networks on a server (incl. ones ServerDock didn't create), prune with preview | P1 | Dokploy, Portainer. **Built (plan 0022, ADR 0025):** a read-only Docker page with four tabs; clean-up of foreign objects only by an admin after a preview, a typed confirmation, in a signed-in session; never unattended |
| Multiple processes from one repo (web + worker), replicas on one server (**built, plan 0043**; [guide](guides/workers-and-copies.md)) | P2 | Dokku (Procfile), Coolify |
| Deploy from a local folder / upload (`serverdock up`) (**built, plan 0044**; [guide](guides/cli.md#send-a-folder-from-your-computer-serverdock-up)) | P2 | Dokploy, Openship |
| `[skip ci]` commit markers — **built, plan 0038** | P2 | Coolify |
| Cloudflare Tunnel support (expose apps with no public IP) (**built, plan 0041**; [guide](guides/cloudflare-tunnel.md)) | P2 | Coolify |
| More DB engines: MongoDB, ClickHouse (**built, plan 0042**), KeyDB/Dragonfly, libSQL | P2 | Coolify, Dokploy |
| More notifications: Pushover, Gotify — **built, plan 0038** | P2 | Coolify, Dokploy |
| Container image vulnerability scanning (opt-in, on the builder) | P3 | Coolify v4.7 |
| Custom proxy config snippets (advanced escape hatch) | P4 | Coolify |
| Project export/import between ServerDock instances | P3 | Dokploy, Coolify |
| Server hardening checks: pending security updates, SSH password login, open ports, firewall status | **P1** | 1Panel, Coolify (OS patching). Moved to P1 by QSEC-1 and built as ShieldDock's host checks ([plan 0015](plans/0015-abuse-and-host-protection.md) P1-1); installing and restarting are run from the panel (next row) |
| Server (Linux) updates from the panel: check, install (`apt-get upgrade`) and restart from the server's Updates tab, with a live log; root runs three fixed operations behind dormant path units | **P1** | Plan 0030, [ADR 0028](decisions/0028-host-updates-from-the-panel.md); opt out with `--no-host-updates` |
| Scriptable procedures / multi-step actions (built on the action registry) | P5 | Komodo |
| Same app on several servers with load balancing | P5 | Coolify, Dokploy (Swarm) |
| "Deploy to ServerDock" shareable links / buttons | P5 | Openship |
| GitHub Actions self-hosted runners on builder servers | P5 | Coolify |
| Error tracking (Sentry-compatible) as an optional plugin, not core | P5 | Temps |

**Built (plan 0051):** one page per project (canvas, grid, previews, variables, settings), shared variables for a project or environment, title and description, empty environments, delete a whole project.

### Coverage check

| Tool | Their key features | Covered? |
|---|---|---|
| Coolify | git deploys, previews, DB backups, 280+ templates, multi-server, build servers, MCP, teams, OIDC, Cloudflare Tunnels, vuln scan, OS patching | Yes (phases above) |
| Dokploy | Compose, 600+ templates, build servers, move between servers, AI log analysis, CLI/MCP, Vault, export/import, Docker/network UI | Yes |
| Openship | desktop control plane, config snapshots, TLS decoupled from health, Compose diff, maintenance pages, deploy links | Yes; mail server is out of scope |
| Komodo | outbound agent, GitOps sync, procedures, builders | Yes |
| Portainer | edge agent, Docker resource management | Yes; Kubernetes/Swarm are out of scope |
| Dokku / Kamal | git push, Procfile processes, zero-downtime proxy, secrets adapters | Yes |
| Uncloud | WireGuard mesh, registry-less push, service DNS | Yes (P1 DNS, P5 mesh/push) |
| Cosmos | proxy security, SSO in front of apps, restic backups | Yes; VPN and storage pooling are out of scope |
| CapRover / Easypanel | one-click apps, polished UX | Yes |
| Temps | importers, observability, agent skills | Yes; error tracking only as a plugin |
| ServerOS | updates of many servers, CVE watch, uptime checks and status pages, SSO | Yes (§15, P4); hosted panel, white label, serverless and audit packs are not planned |
| Sentinel-Monitor | CVE and end-of-support watch without root, dependency scan, read-only MCP | Yes (§15) |

## 13. Added after the final gap check (2026-11-20)

Sources: [research/04-final-gap-check.md](research/04-final-gap-check.md). It covers the most-reacted user requests on GitHub, commercial PaaS features, and what running in production needs.

| Feature | Phase | Why / from |
|---|---|---|
| **Per-app CPU/RAM limits** and reservations, restart policy, shm size | P1 | Protects a 1 GB box; Coolify #4661 |
| **Stop-first deploy strategy**, chosen automatically when a writable volume is attached; blue-green drains connections with a graceful stop timeout | P1 | Avoids two copies writing to one volume; Coolify #4692 |
| **Keep logs of the last N deploys** per service (compressed, disk-capped) | P1 | Blue-green would otherwise delete them |
| Restart and "redeploy without rebuild" (env changes) | P1 | Coolify #3560 |
| Live build and image-pull progress | P1 | Komodo #77, #1198 |
| Deploy context variables (`SD_FQDN`, `SD_COMMIT`, `SD_PR`, `SD_ENV`) | P1 | Coolify #4757 |
| **Update available** notice for app images (rare registry digest check) | P1 | Portainer #3434 (180) |
| Build concurrency setting; **size-capped BuildKit cache** | P1 | Dokploy #2000; Coolify #12542 (20+ GB cache) |
| Readable container names (`sd-<project>-<service>`) | P1 | Coolify #3569 |
| API/MCP token expiry + last-used | P1 | security |
| **IPv6**: Caddy, AAAA checks in diagnostics | P1 | Coolify #2484 |
| IPv6 for container networks (**built, off by default, plan 0043**; [guide](guides/ipv6-for-apps.md)); v6-only agents (open) | P2 | Coolify #2484. Moved from P1 by the maintainer 2026-12-10 (ingress over IPv6 is built in M4a) |
| `serverdock uninstall` (keep apps or remove all, dry-run first); `start/stop/status` | P1 | trust; Dokploy #1689 |
| `serverdock doctor --bundle` (redacted support archive); docs site; empty-state hints; in-UI docs links | P1 | onboarding complaints |
| Docker API version negotiation, published supported Docker range, warning when the host Docker version changes; Docker RC in CI | P1 | Docker 29 broke Portainer (#12925, 327) |
| Telemetry: none by default (ADR 0007) | P1 | trust |
| **Auto-update policies for apps/templates** (patch/minor, time window) through the health gate + rollback, backup first. **Built for registry-image services in [plan 0021](plans/0021-auto-update-policies.md) ([ADR 0024](decisions/0024-unattended-app-updates.md)):** an admin turns it on per service in a signed-in session; patch or minor only, never a major version; a 24-hour settle period, pull by digest, backup first, the health gate and rollback; a failure pauses it. Templates and floating tags (`follow`) are later | P2 | Komodo #314, #979; Cloudron |
| Minimal multi-user (admin + member) before full RBAC (**built, plan 0039**; [guide](guides/people.md)) | P2 | Dokploy #707 (58) |
| Per-repo config as code (`serverdock.toml`) (**built, plan 0044**; [guide](guides/config-file.md)) | P2 | Dokploy #4008 |
| **Adopt existing Compose stacks/containers**; import `.env` files (**import built, plan 0037**; adopting what runs **built, plan 0044**; [guide](guides/adopting.md)) | P2 | Portainer #1857, Komodo #377 |
| Config files edited in the panel and written into the container before it starts (**built, plan 0038**); Compose with repo-relative files (policy-checked) | P2 | Portainer #6390 |
| **One-off run commands** (`serverdock app run shop/web -- cmd`) in a fresh container, audited — **built, plan 0038** | P2 | Heroku |
| **Release phase**: migrations run once on the new image before handover; failure aborts; rollback warns if the schema is ahead (**built, plan 0043**; [guide](guides/migrations.md)) | P2 | Heroku |
| **Static sites served by Caddy** (no container), SPA fallback, atomic switch (**built, plan 0043**; [guide](guides/static-sites.md)) | P2 | CapRover #905; Netlify/Vercel |
| **TCP/UDP exposure**; external DB access with TLS + IP allowlist (off by default) (**built, plan 0043**; [guide](guides/public-ports.md)) | P2 | Coolify #3976; Railway |
| Promote staging → prod (the same image), clone a project — **built, plan 0038** | P2 | Heroku pipelines |
| Preview lifecycle: auto-delete on PR close/TTL, per-server cap, DB seed per preview, previews from CI images, fork PRs need approval (**built, plan 0045, without previews from CI images**) | P2 | Dokploy #2462, #2386 |
| DB major-version upgrade (guided, old volume kept; **built, plan 0042**; [guide](guides/database-upgrades.md)); optional PgBouncer (**built, plan 0042**; [guide](guides/databases.md#connection-pooler-for-postgres)) | P2 | pg_upgrade |
| Backup targets: local disk, SFTP (**built, plan 0042**; [guide](guides/volume-backups.md)) | P2 | Dokploy #416 |
| Build for the target server's CPU architecture; templates tested on arm64 (**built, plan 0045**; not yet tried with an arm64 server and an amd64 panel) | P2 | Hetzner CAX, Oracle free tier |
| Master key re-key; agent cert renewal/revocation; server decommission | P2 | security. **Server decommission built (plan 0047 F2):** a revoked server can be removed from the list on its page, after a check that nothing still points to it; [guide](guides/add-a-server.md). Nothing is sent to the machine |
| Bring-your-own TLS certificate (uploaded chain + key, e.g. a Cloudflare Origin CA certificate for "Full (strict)"). **Stored certificates (plan 0027, [ADR 0026](decisions/0026-stored-certificates.md)):** upload once under Settings › Certificates, then any domain whose names (a wildcard covers one label) the certificate covers can choose it; Replace switches every domain at once, Delete is refused while in use, one expiry alert per certificate | **P1** | Dokploy; pulled forward into M4a by the maintainer 2026-12-01 ([plan 0006](plans/0006-m4a-domains-https.md)); stored certificates 2026-12-11 ([plan 0027](plans/0027-settings-home-and-certificates.md)) |
| Internal CA for private names (**built, plan 0046**; [guide](guides/internal-ca.md)) | P2 | companies |
| Per-project alert routing (**built, plan 0038**); per service (**built, plan 0047**) | P2 | Dokploy #572 |
| Compose conformance test suite (behave like `docker compose`) (**built, plan 0044**; [what a file may hold](compose-support.md)) | P2 | Coolify #7655, #5921 |
| Postgres point-in-time recovery (WAL-G) | P4 | Coolify #7423 |
| **Scale-to-zero**: sleep idle apps/previews, Caddy wakes them on request | P4 | Dokploy #2154; Fly autostop |
| Usage & cost view per project (from existing metrics) | P4 | Railway/Vercel |
| One-click DB password rotation with redeploy of dependents | P4 | security |
| Azure DevOps, Codeberg git sources | P4 | Dokploy #1949, #2021 |
| Required second-person approval for prod deploys | P4 | reuses the approval flow |
| Terraform/Pulumi provider (generated from OpenAPI) | P4 | Dokploy #1555 (66) |
| Rootless Docker / Podman runtime | P5 | Portainer #2991; keep the runtime abstraction from P1 |
| GPU containers with an explicit `gpu` permission | P5 | self-hosted AI models |
| Air-gapped install bundle | P5 | companies/government |

### Product rules added

- **No upsell banners, ever.** Security policies stay configurable (Portainer #8452, #6904).
- **Updates never overwrite user config**, never report success on failure, retry on registry rate limits, and show release notes before applying. Stable and edge channels.
- **Upgrades are tested from old versions** (N-5 → N), not only N-1 → N.
- Cron jobs have an explicit timezone.

## 14. Big Phase 2 features (maintainer 2026-12-11)

The maintainer's decision of 2026-12-11: record the big features for Phase 2 here; the small ones ship before the first release ([plan 0026](plans/0026-small-pre-release-items.md)). Each row still needs its own plan before work starts.

| Feature | Phase | From / note |
|---|---|---|
| **DNS provider integration, Cloudflare first** (**built, plan 0041**; [guide](guides/dns-cloudflare.md); records and certificates run against a real Cloudflare account, wildcards not yet).<br>• One API token per zone: zone-scoped, IP-filtered to this server and with an expiry. It is checked against the provider before it is stored, sealed with secretbox and listed in `AppColumns`.<br>• Optional "Create the DNS record for me" on Add domain, and **Fix it** on `dns_none`, `dns_elsewhere` and `dns_aaaa_elsewhere`.<br>• A proxied (orange cloud) toggle. The record is removed with the domain, after a confirmation.<br>• Only the A and AAAA records ServerDock created, each marked with a Cloudflare record comment. **No general record editor.**<br>• A signed-in session to store or replace the token and to change the panel domain through it.<br>• The same token serves DNS-01 wildcard certificates (§4 row), so there is one token to rotate. | P2 | maintainer 2026-12-11. Dokploy (Settings › DNS Providers, v0.30.0), Coolify (automatic DNS) |
| **Request logs and Cloudflare lookups** (**built, plan 0040**; [guide](guides/request-logs.md); the lookups have not been run against a real Cloudflare account).<br>• An opt-in proxy access log per service: Off, errors only, or all (sampled). Capped and rotated, query strings stripped, panel hosts never logged, and the logger chosen independent of the Host header's case. Reuses the access log rules of [plan 0015](plans/0015-abuse-and-host-protection.md) D16.<br>• Searched on demand through the M8 log search; nothing is indexed in the background.<br>• `Cf-Ray` and `CF-Connecting-IP` recorded per request only when the peer is in Cloudflare's published ranges; never through `trusted_proxies`.<br>• A separate **read-only** Cloudflare analytics token: on-demand Ray ID and IP lookups, and "blocked at Cloudflare" per service, through the GraphQL Analytics API. Query variables only, the time range clamped to what the zone's plan allows (its settings node), rate-limited, and results marked "sampled" when they are.<br>• Not Logpush ingestion, Instant Logs or Workers (Phase 3 at the earliest). | P2 | maintainer 2026-12-11. Extends the P1 log search (§7) and "Cloudflare-aware" (§4) |
| **Proxy firewall in ShieldDock** (**built, plan 0040**; [guide](guides/app-protection.md); not run against a real Cloudflare account).<br>• Block, rate-limit, log and allow rules; country rules; rate-limit presets.<br>• "Under attack" mode per service, with a browser check.<br>• Detections: distributed sign-in abuse, range attacks, slow scans.<br>• Optional auto-ban with expiry and a bans table. Verified search engine crawlers are never banned.<br>• Block Tor exits and hosting networks on sensitive paths.<br>• "View requests" and "Block…" from request-log rows.<br>• Any change that weakens protection needs a signed-in session (ADR 0022, changed by ADR 0052). | P2 | maintainer 2026-12-11. Builds on ShieldDock app protection ([plan 0015](plans/0015-abuse-and-host-protection.md) P2-1 to P2-7, [plan 0018](plans/0018-shielddock-revision-2.md)) and on the request logs above |
| **Installable app (PWA) with push notifications** (Web Push as another notification channel) (**built, plan 0047**; [guide](guides/phone-app.md); not tried on a real phone) | P2 | maintainer 2026-12-11 |
| **Database data explorer** (the browser **built, plan 0047**; [guide](guides/databases.md#looking-at-the-data); "Ask AI for SQL" is not planned, ADR 0053).<br>• Read-only table browser for Postgres and MySQL; a Redis key browser. | P2 | maintainer 2026-12-11 |

## 15. Server care and ShieldDock (maintainer 2026-12-28)

From the public pages and docs of [ServerOS](https://serveros.com/features) and the README and source of [Sentinel-Monitor](https://github.com/neshala/sentinel-monitor) v0.5.4 (MIT), read 2026-12-28. Neither was installed. Not built. Each needs its own plan.

| Feature | Phase | From / note |
|---|---|---|
| **Known vulnerabilities** in ShieldDock: the CVEs in the server's packages, worst first, a mark on those used in attacks (CISA KEV), and whether a waiting update fixes them. A loud alert only for high, critical and exploited ones, one per episode. Also as a read-only MCP tool | P3 | Sentinel-Monitor (without root), ServerOS OS Watch (its docs: not in self-hosted panels yet). Rules for the plan are below |
| **End of support** in ShieldDock: the system, the databases and the runtimes ServerDock knows about, against [endoflife.date](https://endoflife.date), with a warning 90 days before | P3 | Sentinel-Monitor |
| **System updates of connected servers**: host checks, check, install and restart for every server; a rollout to a few servers at a time that stops at the first failure; services that must not restart are left out unless a person says so | P3 | ServerOS. The panel's own server is built (plan 0030). Needs a security review: root work on another server through the agent |
| **Uptime checks and a public status page**: check sites and ports, alert when one stops answering, a page for customers with incidents | P3 | ServerOS, Temps. A check from the same server cannot see that the server itself is down: run it from another connected server, or say so in the panel |
| **Vulnerable app dependencies**: read `package-lock.json`, `composer.lock`, `Cargo.lock` and similar when an app is built from Git (opt-in) | P3 | Sentinel-Monitor |
| **Find what already runs**: a read-only list of system services outside Docker, with their ports; adopting containers on connected servers | P3 | ServerOS. Adopting on the panel's own server is built (plan 0044) |
| **Alerts for failed SSH sign-ins** | P3 | ServerOS. The panel's own sign-in surge alert is built |
| **Copy a project to staging with its real data** | P3 | ServerOS. [Environments](guides/environments.md) are built and start empty |
| **Database health**: connections, slow queries, latency | P3 | Sentinel-Monitor |

Rules for the vulnerability plan:

- **Read without root.** `/var/lib/dpkg/status` is readable by everybody, so the service needs no new rights.
- **Look up the source package, not the installed one.** OSV lists Ubuntu problems by source name. Tried 2026-12-28 with version 3.0.13-0ubuntu3.1: `openssl` gives 62 entries, its installed package `libssl3t64` gives none.
- **Unknown is never OK.** When a source cannot be reached, say so with the time of the last good answer; do not show "none" or "not exploited".
- **Nothing leaves unasked** (ADR 0007). Asking OSV sends the server's package names and versions, so it is opt-in and the panel says what is sent. The plan compares it with downloading the lists.
- **No second program.** Built into ServerDock, a scan a few times a day, within the footprint budgets.

## Explicitly not building

Mandatory Docker Swarm, Kubernetes, Nixpacks, Cloud Native Buildpacks, Traefik label magic, built-in mail server/CDN, Mongo dependency.
