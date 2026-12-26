<p align="center">
  <img src="docs/assets/og.png" alt="ServerDock: Your servers. Under control. A self-hosted server manager built to run on a 1 GB VPS beside your apps: 54 MB idle, 0.00% idle CPU, one Go binary, AGPL-3.0." width="100%">
</p>

<p align="center">
  <a href="https://github.com/Docker-Hunterpedia/serverdock/releases/tag/v0.1.1"><img src="https://img.shields.io/badge/release-v0.1.1-brightgreen.svg" alt="Release: v0.1.1"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0-blue.svg" alt="License: AGPL-3.0"></a>
  <img src="https://img.shields.io/badge/idle%20RAM-54%20MB-c8f36a.svg" alt="Idle RAM: 54 MB">
  <img src="https://img.shields.io/badge/idle%20CPU-0.00%25-c8f36a.svg" alt="Idle CPU: 0.00%">
  <img src="https://img.shields.io/badge/servers-Debian%20%C2%B7%20Ubuntu%20%C2%B7%20amd64%20%C2%B7%20arm64-555.svg" alt="Servers: Debian, Ubuntu, amd64, arm64">
</p>

<p align="center">
  <a href="https://serverdock.oday-bakkour.com">Website</a> ·
  <a href="https://serverdock.oday-bakkour.com/install/">Install</a> ·
  <a href="https://serverdock.oday-bakkour.com/docs/">Docs</a> ·
  <a href="https://serverdock.oday-bakkour.com/philosophy/">Philosophy</a> ·
  <a href="docs/roadmap.md">Roadmap</a> ·
  <a href="https://github.com/Docker-Hunterpedia/serverdock/releases/tag/v0.1.1">Release notes</a>
</p>

# ServerDock

**Your own PaaS, on the server you already pay for.** Deploy apps and databases from an image or a git push, with automatic HTTPS, backups and one-click rollback, on a **1 GB VPS beside your apps**.

## Quick start

On a fresh Debian or Ubuntu server, as a user who can use sudo:

    curl -fsSL --proto '=https' https://serverdock.oday-bakkour.com/install.sh | sudo sh

Then open the address it prints, sign in with the one-time setup token, and deploy your first app. The panel itself runs in about 54 MB of RAM.

> **Status: early.** v0.1.1 was published on 2026-12-22; it is the first release that manages more than one server. Use it for apps whose data is backed up elsewhere. See [what works today](#what-works-today).

<details>
<summary>Prefer to verify before running anything?</summary>

The short address forwards to `install.sh` of the latest GitHub release. The installer checks a signed release manifest before it installs, but `install.sh` itself is the one file nothing checks. To check it yourself first, follow **[Verify first](docs/install.md#verify-first-recommended)**: download from GitHub, check the signature against the [release keys](#release-keys), then run it.
</details>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: light)" srcset="site/public/screens/overview-light-1600.webp">
    <img src="site/public/screens/overview-dark-1600.webp" alt="The ServerDock Overview: server usage bars for CPU, memory, disk and swap, the services running, and recent activity." width="100%">
  </picture>
</p>

## Why ServerDock

Self-hosting is meant to save you money and give you control. A panel that needs 2 GB of RAM, runs shell commands as root, and breaks on update takes both away. **A server manager should be smaller than the apps it runs.** ServerDock is built on six rules ([the full philosophy](https://serverdock.oday-bakkour.com/philosophy/)):

| Rule | What it means |
|---|---|
| **Light, and we prove it** | One Go binary with SQLite inside: no Redis, no Swarm, no Kubernetes. Idle memory and CPU are measured in CI on every change, and a release that grows past its budget doesn't ship. |
| **Safe by design** | No shell strings, ever: typed Docker API calls, so there is no command to inject. Dangerous actions need a fresh 2FA code, every action is audited, and releases are signed. |
| **Honest about state** | The panel says `unknown` when it doesn't know and never reports success before the work is done. Failures come with the evidence and a next step. |
| **Simple to start, simple to leave** | One command installs it. Your apps are plain Docker containers. No account and no telemetry. |
| **Fully open** | AGPL-3.0, all of it. Multiple servers are included; roles and SSO are planned for the open project, not a paid edition. |
| **AI with guardrails** | AI tools read your server through a read-only MCP endpoint with secrets removed. Future write actions run as a dry run you approve in the panel. |

### The evidence

| | Measured |
|---|---|
| Idle memory and CPU | **54 MB and 0.00 %** in CI on 2026-11-28; **74 MB and 0.01 %** in CI on 2026-12-25, with more of Phase 2 built. 56–64 MiB on a real server with one app running (2026-12-11). Popular panels idle at 0.7–1.2 GB ([research](docs/research/01-coolify-dokploy.md)). |
| Zero-downtime deploys | Blue-green switches without reloading the proxy: 0 failed requests and 0 reloads across repeated switches under load. |
| Crash safety | Killed at each of 20 deploy stages, it comes back finished, rolled back or cleaned up. |
| Accessibility | Zero axe violations in 8 browser setups (phone, 200 % zoom, dark mode, forced colours, keyboard only). |

## What works today

In v0.1.1:

- **Install in one command** on Debian 12 or 13 and Ubuntu 22.04, 24.04 or 26.04 (amd64 and arm64). The installer checks the host first and installs only a signed release.
- **Deploy from an image, a git repository or a Compose file**: blue-green or stop-first, a health gate, automatic rollback, one-click rollback, live logs and progress. Git builds run with memory, CPU and process caps; GitHub push-to-deploy sets commit statuses.
- **Domains with automatic HTTPS** through the embedded Caddy proxy, and your own certificates (for example a Cloudflare Origin CA certificate), stored once and used by any domain they cover.
- **More than one server**: enroll a server with one printed command. It connects out to your panel, gets its own certificate, which renews by itself, and runs its own apps, and its own domains if you install it with `--proxy` ([guide](docs/guides/add-a-server.md)).
- **Databases**: PostgreSQL, MySQL and Redis with encrypted, verified S3 backups and a restore you confirm by typing.
- **Service settings**: encrypted environment variables and secrets, private registries, volumes, per-project networks and CPU and RAM limits.
- **Sign-in** with passkeys, or a password with TOTP and recovery codes. Dangerous actions need a fresh two-factor code, and every action is in the audit log.
- **ShieldDock**: host checks, an optional panel IP allowlist and alerts.
- **Monitoring**: server and service usage, logs, alerts by email, webhook or Telegram, and automatic disk cleanup.
- **The Docker page**: everything Docker runs on the server, with clean-up behind a preview.
- **Its own backups and updates**: an encrypted daily backup of ServerDock's state, and signed self-updates that roll back by themselves if the new version fails.
- **REST API** with an [OpenAPI document](docs/api/openapi.json), and a read-only MCP endpoint for Claude and other AI clients, with secrets removed.
- **A web UI** that works on desktop and phone, in dark and light.

From the next release on, two [skills for Claude Code](docs/guides/mcp.md#skills-for-claude-code) (find out what is wrong; ask for a change that you approve in the panel). In Claude Code 2.1.275 or later:

    /plugin install serverdock --marketplace Docker-Hunterpedia/serverdock#vX.Y.Z

Put the release tag in place of `vX.Y.Z`. The skills are read from the repository; the release signature does not cover them.

Limits: no browser terminal yet, and a fresh install that is interrupted near its end needs one manual step before you run it again. Details: the [v0.1.1 release notes](https://github.com/Docker-Hunterpedia/serverdock/releases/tag/v0.1.1).

## What's next

Phase 2, multi-server and builds, is under way. Remote servers are in v0.1.1. Built and coming with the next release:

- **Apps:** environments, scheduled and one-off commands, workers and copies, static sites, TCP and UDP ports, app templates, `serverdock.toml`, `serverdock up`, and a command line (`serverdock app`).
- **Data:** volume backups with restore, backups to a folder or over SFTP, restore tests, MongoDB and ClickHouse, major database upgrades, and database access from outside.
- **Traffic:** Cloudflare DNS, wildcard domains and Tunnel, protection and a request log for each app.
- **People and tools:** a second user, push to deploy from GitLab, Gitea and Bitbucket, more alert channels, and changes that an AI client asks for and you approve in the panel.

- **Builds and servers:** builder servers, Railpack, deploys from GitHub Actions, previews of pull requests, and moving an app to another server.
- **Looking inside:** a web terminal, a shell on the server, a read-only data explorer, logs for AI clients if you allow it, and alerts on your phone.

Much of this has not yet been tried against the real services or on real devices; the [roadmap](docs/roadmap.md) says what is open. After that: light built-in AI (Phase 3), teams (Phase 4), and company scale (Phase 5).

```mermaid
flowchart LR
    P0["<b>Phase 0</b><br/>Foundations<br/>✓ done"]
    P1["<b>Phase 1</b><br/>Solo on one server<br/>v0.1.0 released"]
    P2["<b>Phase 2</b><br/>Multi-server and builds<br/>started in v0.1.1"]
    P3["<b>Phase 3</b><br/>Light built-in AI"]
    P4["<b>Phase 4</b><br/>Teams"]
    P5["<b>Phase 5</b><br/>Company scale"]
    P0 --> P1 --> P2 --> P3 --> P4 --> P5
    classDef done fill:#1f6f3f,stroke:#3fb950,color:#ffffff
    classDef now fill:#7a5a00,stroke:#d29922,color:#ffffff
    classDef later fill:#30363d,stroke:#8b949e,color:#ffffff
    class P0,P1 done
    class P2 now
    class P3,P4,P5 later
```

Order and exit checks: [docs/roadmap.md](docs/roadmap.md).

## Your first ten minutes

1. **Install** with the command above. It checks the server (systemd, ports 80 and 443, memory, disk, Docker) and asks before installing Docker if it is missing.
2. **Sign in.** Open the printed address, check the certificate fingerprint it showed you, and enter the setup token from `sudo cat /var/lib/serverdock/setup-token`. Create your admin account with an authenticator app.
3. **Give the panel a domain** (Settings › Panel address) so it gets a trusted certificate. Passkeys work from then on.
4. **Deploy an app**: New service › Docker image, for example `traefik/whoami`, port 80. Add a domain to it and HTTPS is automatic.
5. **Set a backup passphrase** (Settings › Backups) so ServerDock backs up its own state every day, and add an S3 target to keep copies off the server.

The full walk-through: [first deploy guide](docs/guides/first-deploy.md).

## Everyday commands

| Command | What it does |
|---|---|
| `sudo serverdock status` | Is it running, is the program the signed one, what jobs are queued |
| `sudo serverdock doctor` | Checks the server and ServerDock, with a fix for each problem |
| `sudo serverdock doctor --bundle` | A redacted archive to attach to a bug report |
| `sudo serverdock bench` | Measures ServerDock's own memory and CPU on your server |
| `sudo -u serverdock serverdock admin reset` | Locked out? Resets the admin sign-in, with the service stopped first ([how](docs/install.md)) |
| `sudo serverdock uninstall` | Removes ServerDock and keeps its data; your apps keep running in Docker, but their domains stop answering until another proxy is in front |

Updates: **Settings › Updates › Update now**. Each update is verified, runs as a trial and rolls back by itself if the new version fails. More in [Install, update and recover](docs/install.md).

## Built with AI, led by a human

AI can build almost anything you ask for. Getting the *right* thing still needs someone to set the goals, check the work and say no.

ServerDock is written by AI agents under one maintainer's direction, and every change follows the same path:

```
idea → plan → plan review → build → tests → reviews by specialists → maintainer decides → merge
```

- **Plans first.** Each milestone has a written plan in [docs/plans/](docs/plans/) with steps, tests and a memory budget.
- **Specialist reviewers.** Separate agents review security, distributed-system failure modes, memory footprint and accessibility. A change merges only when the required ones approve.
- **Measured, not claimed.** Memory and CPU are benchmarked in CI on every change, against published ceilings.
- **The maintainer decides.** Trade-offs, accepted risks and merges are the maintainer's call, and they are recorded in the plans.

The agents and their roles are in [CLAUDE.md](CLAUDE.md) and [.claude/agents/](.claude/agents/).

## Build from source

This is for working on ServerDock; to run it, use the [Quick start](#quick-start).

```sh
make web     # build the web UI (needs Node; see web/.nvmrc)
make build   # build the binary with the UI embedded
make test    # run the tests
```

See [CONTRIBUTING.md](CONTRIBUTING.md) for the full setup.

## Docs

| Doc | What's in it |
|---|---|
| [Vision](docs/vision.md) | Problem, promise, audience, non-goals |
| [Features](docs/features.md) | Full feature list by phase |
| [Architecture](docs/architecture.md) | Design, key decisions, footprint budget |
| [Roadmap](docs/roadmap.md) | Phases, milestones and exit checks |
| [Security](docs/security.md) | Threat model, rules and accepted risks |
| [UI](docs/ui.md) · [Wireframes](docs/wireframes/README.md) | Screens and UI principles |
| [Plans](docs/plans/) · [Decisions](docs/decisions/) | Milestone plans and ADRs |
| [Research](docs/research/) | Other tools, measurements and options |

## Release keys

Releases are signed. Check a release against these key ids, published here and not in the release itself:

| Key | Key id |
|---|---|
| `current` | `0c1792caeeda08e1` |
| `next` | `abaefd7f0b492a7c` |

How they are kept and how to verify: [SECURITY.md](SECURITY.md#release-signing-keys).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md).

## Maintainer

ServerDock is designed, directed and maintained by **[Oday Bakkour](https://oday-bakkour.com/)**, developer and maintainer.
Project page: [oday-bakkour.com/projects/serverdock](https://oday-bakkour.com/projects/serverdock).

If ServerDock saves you a server bill, a star on GitHub helps other people find it.

## License

[AGPL-3.0](LICENSE). Material from others is listed in [NOTICE](NOTICE).
