# Changelog

All notable changes are listed here. Each release has an honest **Breaking changes** section.

## Unreleased

### Upgrade notes (M3b)
- **Resource limits, OOM reports and the Docker engine version (plan 0005 steps 10 and 11).** `services.set_resources` sets a service's memory limit, CPU limit and no-new-privileges switch (none by default), applied at the next deploy; a limit above the host's memory or CPUs is refused. A service whose process ran out of memory shows on the Overview until its next successful deploy or for 24 hours (the report comes from Docker's event stream, so a kill during a gap in the stream is missed). ServerDock now remembers the Docker engine's version: the first run records it, a later change is shown until an admin acknowledges it (`system.docker_ack`), and an engine older than 28.0.0 gets a standing warning (other machines on the local network may reach app ports directly). Nothing here adds a timer. The Docker release-candidate leg of CI is a separate job and is not required.
- ServerDock now refuses an app network or project network that carries a Docker driver option it does not set (other than the gateway modes, `enable_icc`, `enable_ipv4`/`enable_ipv6` and an MTU of 68 to 65535), for example one added by `default-network-opts` in `daemon.json`. On an upgrade, such a network is reported on the Overview and new deploys are refused until it is fixed; running apps keep serving. Steps: [docs/architecture.md, Network option recovery](docs/architecture.md#network-option-recovery).

- Image registries are resolved and every address checked at each pull (plan 0005 rule 10): a registry whose name resolves to a private-range address or to this host's own needs `allow_private` (`registries.set`), a loopback one needs `--allow-loopback-registry`, and link-local and cloud-metadata addresses are always refused. Registries on a private IP address that worked before need their `allow_private` setting once, and a registry name that ServerDock's own host cannot resolve (a name only the Docker daemon can look up) fails the pull as "could not be checked" until it can. A pull that a registry refuses for missing or wrong credentials is no longer retried.
- **Service DNS (plan 0005 step 9).** Each project gets its own internal Docker network (`serverdock-<install>-p<project>`, a /25 from `10.250.0.0/16`, or from `--project-pool`), and a service is reachable by the other services of its project at its service name (for example `http://api:8080`). **An existing service joins the project network at its next deploy**; nothing changes for a running one before that. During a blue-green deploy the name also answers from the new version until the old one stops. Services of different projects cannot reach each other. A host firewall rule that names the app network's bridge does not cover the project bridges.
- **Volumes and bind mounts (plan 0005 step 8).** A service can have named volumes (`services.set_volumes`); a writable one makes its deploys stop-first, with a maintenance page while the old version stops and the new one starts. Volumes are kept when a service is deleted unless `delete_volumes` is set. Bind mounts are off unless you start the server with `--bind-root DIR` (repeatable); the root must be a directory only root and ServerDock's user can reach, on a `nosuid,nodev` mount (the start warns if it is not), and no two bind sources may overlap. See [Bind mounts and `--bind-root`](docs/architecture.md#bind-mounts-and---bind-root). Volumes are not backed up until M6.
- Environment variables (plain and secret) and registry credentials are stored encrypted under the master key (`DATA/keys/master.key`); keep that file with your backups. A deploy records the variables it was queued with; a change applies at the next deploy.

### Upgrade notes (M2)
- `--internal` is removed: the control plane listens on a unix socket (`--control-socket`, default `DATA/run/cp.sock`), not on TCP.
- `DATA` must be mode 0700 and owned by the user ServerDock runs as; the server refuses to start otherwise (`chmod 700 /var/lib/serverdock`).
- `:80` now only redirects to `:443`, where the panel is served with a self-signed certificate. Docker users must publish port 443 (`-p 443:443`); behind a port mapping such as `-p 8443:443` the redirect still points at 443. A systemd unit needs `AmbientCapabilities=CAP_NET_BIND_SERVICE` to bind 80 and 443 as a non-root user (the M7a unit will carry it).
- If the host's IP changes, name the panel with `--panel-host <name or address>` so the certificate stays valid.

- Lost password or authenticator: stop the server and run `serverdock admin reset` as the user that owns the data directory (`sudo -u serverdock serverdock admin reset`). Docker: `docker run --rm -v <volume>:/data <image> admin reset --data /data --yes` with the server container stopped (`/data` is the path the image's `server --data /data` uses). It clears the admin credentials and signs everyone out; the next server start writes a new setup token to `DATA/setup-token`. It runs pending database migrations like a server start does.

### Added
- **M2: the panel, sign-in and the API** (plan 0003, ADR 0010):
  - the panel is served over HTTPS (a self-signed certificate of its own; `serverdock` prints its fingerprint at every start), `:80` only redirects;
  - first run: a one-time setup token written to `DATA/setup-token`, an admin account with a password (argon2id) and an authenticator app (TOTP), ten recovery codes;
  - sign-in with a second factor, sessions (12 h idle, 7 days at most), step-up confirmation for sensitive changes, back-off without lockout;
  - Settings › Security: the certificate fingerprint and dates, sessions (revoke, sign out everywhere else), API tokens (scoped, with an expiry, shown once), change password, replace the authenticator, new recovery codes;
  - scoped API tokens and a REST API over every action (`POST /api/v1/actions/{name}`) with an OpenAPI 3.1 description (`docs/api/openapi.json`);
  - `serverdock admin reset` for a lost password or authenticator;
  - the interface is a single-page app embedded in the binary (`serverdock version` shows `ui=spa`), checked for WCAG 2.2 AA with axe in eight browser configurations;
  - `DATA` is checked (0700, owned by the running user) and the TOTP seed is encrypted under `DATA/keys/master.key`: keep that file with your backups.
- Planning docs: vision, features, architecture, roadmap, threat model, UI, research.
- ADRs 0001–0006 (AGPL-3.0, Go, outbound agent, embedded Caddy, SvelteKit, MCP-first AI); ADR 0007 accepted (no telemetry).
- Roadmap phase chart (`docs/diagrams/`).
- Claude Code agent team (`.claude/agents/`).
