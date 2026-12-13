<p align="center">
  <img src="docs/assets/og.png" alt="ServerDock: Your servers. Under control. A self-hosted server manager built to run on a 1 GB VPS beside your apps: 54 MB idle, 0.00% idle CPU, one Go binary, AGPL-3.0." width="100%">
</p>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0-blue.svg" alt="License: AGPL-3.0"></a>
  <img src="https://img.shields.io/badge/release-v0.1.0-brightgreen.svg" alt="Release: v0.1.0">
  <img src="https://img.shields.io/badge/idle%20RAM-54%20MB-c8f36a.svg" alt="Idle RAM: 54 MB">
  <img src="https://img.shields.io/badge/idle%20CPU-0.00%25-c8f36a.svg" alt="Idle CPU: 0.00%">
</p>

# ServerDock

**Anyone can build a server manager. Few sweat the details.**

There are plenty of self-hosted panels, and today an AI can write a new one over a weekend. What is still rare is the care: what happens when a deploy fails at 2 a.m., whether the panel tells you the truth or a hopeful guess, whether it fits on the small server you actually pay for, and whether you can use it from your phone or with a screen reader.

ServerDock is a self-hosted PaaS and server manager built around those details. It runs on a **1 GB VPS beside your apps**.

## Quick start

On a fresh Debian or Ubuntu server with 1 GB of RAM:

    curl -fsSL --proto '=https' https://github.com/Docker-Hunterpedia/serverdock/releases/latest/download/install.sh | sudo sh

What you get:
- A panel at `https://<your server>` with two-factor sign-in, in about 54 MB of RAM.
- Deploys from an image, a git repository or a Compose file, with blue-green switches and automatic rollback.
- HTTPS for your domains, database backups to S3, and alerts when something breaks.

Requirements, what the command does, and verifying it first: **[the install page](https://serverdock.oday-bakkour.com/install/)**.

> **Status: early.** v0.1.0, the first release, was published on 2026-12-12. Use it for apps whose data is backed up elsewhere. See [what works today](#what-works-today) and the [release notes](https://github.com/Docker-Hunterpedia/serverdock/releases/tag/v0.1.0).

Website: [serverdock.oday-bakkour.com](https://serverdock.oday-bakkour.com) (the same docs, rendered, with the benchmark evidence).
Project page: [oday-bakkour.com/projects/serverdock](https://oday-bakkour.com/projects/serverdock).

## The details we care about

| | What it means | Evidence |
|---|---|---|
| **Light** | The panel, agent and proxy idle at about **54 MB RAM and 0.00% CPU** in CI (60 MB on one real amd64 host run, 2026-12-11). Popular panels idle at 0.7–1.2 GB. | CI bench on every change; [research/01](docs/research/01-coolify-dokploy.md), [research/05](docs/research/05-phase0-measurements.md) |
| **No dropped requests** | Blue-green deploys switch traffic without reloading the proxy. A failing new version never takes traffic. | 0 failed requests and 0 proxy reloads across repeated switches under load |
| **Crash-safe** | Kill ServerDock at any of 20 deploy stages and it comes back to a correct state: finished, rolled back, or cleaned up. | `kill -9` test at every blue-green and stop-first stage |
| **Honest** | The UI says `unknown` when it doesn't know, and never reports success before the work is done. Failures come with evidence and a next step. | Rule in [CLAUDE.md](CLAUDE.md); checked in review |
| **Safe** | Typed Docker API calls, never shell strings. 2FA for dangerous actions, an audit log, secrets kept out of logs. | [Threat model](docs/security.md) |
| **Usable** | Works on a phone, at 200% zoom, in dark mode, with forced colours and with a keyboard only. | Zero axe violations in 8 Playwright projects; manual screen-reader passes |
| **Simple** | One Go binary, SQLite inside. No Redis, no Swarm, no Kubernetes. | [Architecture](docs/architecture.md) |
| **Open** | AGPL-3.0, team features included, no telemetry. | [LICENSE](LICENSE) |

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

## What works today

In v0.1.0, for one server:

- **Install in one command** on Debian 12 or 13 and Ubuntu 22.04, 24.04 or 26.04 (amd64 and arm64). The installer checks the host first and installs only a signed release.
- **Deploy from an image, a git repository or a Compose file**: blue-green or stop-first, a health gate, automatic rollback, one-click rollback, live logs and progress. Git builds run with memory, CPU and process caps; GitHub push-to-deploy sets commit statuses.
- **Domains with automatic HTTPS** through the embedded Caddy proxy, and your own certificates (for example a Cloudflare Origin CA certificate), stored once and used by any domain they cover.
- **Databases**: PostgreSQL, MySQL and Redis with encrypted, verified S3 backups and a restore you confirm by typing.
- **Service settings**: encrypted environment variables and secrets, private registries, volumes, per-project networks and CPU and RAM limits.
- **Sign-in** with passkeys, or a password with TOTP and recovery codes. Dangerous actions need a fresh two-factor code, and every action is in the audit log.
- **ShieldDock**: host checks, an optional panel IP allowlist and alerts.
- **Monitoring**: server and service usage, logs, alerts by email, webhook or Telegram, and automatic disk cleanup.
- **The Docker page**: everything Docker runs on the server, with clean-up behind a preview.
- **Its own backups and updates**: an encrypted daily backup of ServerDock's state, and signed self-updates that roll back by themselves if the new version fails.
- **REST API** with an [OpenAPI document](docs/api/openapi.json), and a read-only MCP endpoint for Claude and other AI clients, with secrets removed.
- **A web UI** that works on desktop and phone, in dark and light.

Limits: one server only, and no browser terminal yet. Details: the [v0.1.0 release notes](https://github.com/Docker-Hunterpedia/serverdock/releases/tag/v0.1.0).

## What's next

Phase 2, multi-server and builds (planned, not built): remote servers through an outbound agent, a web terminal, templates, PR previews, GitLab, Gitea and Bitbucket, Cloudflare Tunnel and DNS integration, AI write actions that run as a dry run you approve in the panel, ShieldDock app protection, volume backups with restore tests, and a minimal second user. After that: light built-in AI (Phase 3), teams (Phase 4), and company scale (Phase 5).

![Roadmap phases](docs/diagrams/roadmap-phases.svg)

Order and exit checks: [docs/roadmap.md](docs/roadmap.md).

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

## License

[AGPL-3.0](LICENSE)
