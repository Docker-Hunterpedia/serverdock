<div align="center">
  <a href="https://serverdock.oday-bakkour.com">
    <img src="docs/assets/og.png" alt="ServerDock: Your servers. Under control. Deploy apps and databases on the server you already pay for. 85 MB of memory and 0.01% CPU when idle, one program to install." width="100%">
  </a>
  <br><br>

  <a href="https://github.com/Docker-Hunterpedia/serverdock/releases/latest"><img src="https://img.shields.io/badge/release-v0.3.0-fafafa?labelColor=18181b" alt="Latest release: v0.3.0"></a> <a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0-fafafa?labelColor=18181b" alt="License: AGPL-3.0"></a> <img src="https://img.shields.io/badge/Debian%20%C2%B7%20Ubuntu-amd64%20%C2%B7%20arm64-fafafa?labelColor=18181b" alt="Debian and Ubuntu, amd64 and arm64">

  <p>
    <a href="https://serverdock.oday-bakkour.com"><b>Website</b></a> ·
    <a href="https://serverdock.oday-bakkour.com/docs/"><b>Docs</b></a> ·
    <a href="https://serverdock.oday-bakkour.com/templates/"><b>Templates</b></a> ·
    <a href="docs/roadmap.md"><b>Roadmap</b></a> ·
    <a href="CHANGELOG.md"><b>Changelog</b></a>
  </p>
</div>

# ServerDock

ServerDock is a free, self-hosted platform for your apps, databases and servers. Deploy from an image, a Git push or a Compose file, with automatic HTTPS, backups and one-click rollback. It is one Go program that idles at about 85 MB, so it fits on a **1 GB VPS beside your apps**.

## 🚀 Getting started

Run this on a fresh Debian or Ubuntu server:

```bash
curl -fsSL --proto '=https' https://serverdock.oday-bakkour.com/install.sh | sudo sh
```

Open the address it prints, enter the setup token, and deploy your first app. The [first deploy guide](docs/guides/first-deploy.md) goes through it step by step. If you prefer to check the installer before you run it, follow [Verify first](docs/install.md#verify-first-recommended).

> [!NOTE]
> ServerDock is young: the latest release is v0.3.0. Use it for apps whose data is also backed up elsewhere.

## ✨ Features

- **Applications**: deploy an image, a Git repository, a Compose file or a folder from your computer (Linux for now). A new version gets traffic only when it is healthy, and you can go back to an old one in one click.
- **Builds**: a Dockerfile, or no Dockerfile with Railpack. Build on this server, on a builder server or in GitHub Actions.
- **Push to deploy**: GitHub, GitLab, Gitea, Forgejo and Bitbucket Cloud, with a commit status for each deploy.
- **Preview deployments**: a copy of a project for each pull request, removed when it is closed.
- **Databases**: PostgreSQL, MySQL, Redis, MongoDB and ClickHouse, with major version upgrades and a read-only data browser.
- **Backups**: databases, volumes and ServerDock itself, encrypted, to S3, SFTP or a folder. Restore tests check on a schedule that a backup can be read back.
- **Templates**: 441 ready apps with search and logos. ServerDock tests 8 of them; 433 come from the community collection of Dokploy.
- **Projects and environments**: staging beside production, variables that services share, and one page that shows which services use each other.
- **Networks**: choose which services reach each other, share a network between projects, or cut a service off the internet.
- **Your server without SSH**: services, logs, updates, disk space, SSH keys and a firewall, with buttons. A firewall change you do not keep goes back after 60 seconds.
- **Domains and HTTPS**: Let's Encrypt, your own certificates, wildcards, Cloudflare DNS and Cloudflare Tunnel.
- **More than one server**: a new server connects out to your panel, with no open port and no stored SSH key. Move an app between servers from the panel.
- **ShieldDock**: checks of the server, and for each app rate limits, blocking by address or country, bans and a request log.
- **Plain answers**: why a deploy or a build failed, and what to do next.
- **Jobs and workers**: scheduled commands, commands before and after a deploy, workers and several copies of an app.
- **Monitoring and alerts**: usage, logs and disk clean-up, with alerts by e-mail, Telegram, Discord, Slack, ntfy, Gotify, Pushover, webhook or on your phone.
- **Web terminal**: a shell in an app's container, and one on the server that stays off until root turns it on.
- **People**: invite members who can deploy without being administrators. Sign in with passkeys or two-factor codes, and see every action in the audit log.
- **API, command line and AI**: a REST API, `serverdock app` and `serverdock up`, and an MCP server for clients such as Claude. An AI client can ask for a change; nothing runs until you approve it.
- **All of it is open source**: no paid edition, no account and no telemetry.

<details>
<summary><b>What has not been tried on the real thing yet</b></summary>
<br>

These parts are built and tested in CI, but not yet against the real service or device:

- Cloudflare wildcards and Tunnel with a real Cloudflare account, and backups to a real S3 service. Making a DNS record and getting its certificate has worked with a real one.
- GitLab, Gitea and Bitbucket pushes, and the GitHub Actions workflow in a real repository.
- Moving an app between two real machines.
- Most community templates. They are not tested by ServerDock, and each starts behind a login until you open it.

The [roadmap](docs/roadmap.md) has the full list.
</details>

## 📸 Screenshots

<table>
  <tr>
    <td width="50%"><img src="site/public/screens/canvas-1600.webp" alt="A project's board with lines between the services that use each other"><br><sub><b>Project board</b>: what uses what</sub></td>
    <td width="50%"><img src="site/public/screens/templates-1600.webp" alt="The Templates page with search, categories and logos"><br><sub><b>Templates</b>: 441 apps with search</sub></td>
  </tr>
  <tr>
    <td><img src="site/public/screens/service-1600.webp" alt="The page of one app with its state, address and buttons"><br><sub><b>An app</b>: state, address and deploys</sub></td>
    <td><img src="site/public/screens/environment-1600.webp" alt="Environment variables edited as one text, with secrets hidden"><br><sub><b>Environment</b>: variables as one text, secrets hidden</sub></td>
  </tr>
  <tr>
    <td><img src="site/public/screens/shield-1600.webp" alt="The ShieldDock page with what it protects and what is on"><br><sub><b>ShieldDock</b>: what is protected, and what to switch on</sub></td>
    <td><img src="site/public/screens/metrics-1600.webp" alt="The Monitoring page with processor, memory and disk usage"><br><sub><b>Monitoring</b>: usage of the server and each app</sub></td>
  </tr>
</table>

## ⚡ Small, and measured

| | ServerDock |
|---|---|
| Memory when idle | **85 MB** with the proxy, 13 MB on a connected worker server ([measurements](docs/research/05-phase0-measurements.md#v030-measurements)) |
| CPU when idle | **0.01 %** |
| Failed requests during a deploy under load | **0**, in 3 of 3 runs |
| Killed in the middle of a deploy | Tested at 20 stages: it finishes, rolls back or cleans up |
| Needs | 1 GB of RAM. No Redis, no Swarm, no Kubernetes |

Popular panels idle at 0.7 to 1.2 GB ([research](docs/research/01-coolify-dokploy.md)).

## 🧰 Everyday commands

| Command | What it does |
|---|---|
| `sudo serverdock status` | Is it running, and what is queued |
| `sudo serverdock doctor` | Checks the server and says how to fix each problem |
| `serverdock up` | Sends the folder you are in, builds it on the server and deploys it |
| `serverdock app deploy shop/web` | Deploys an app from a Linux computer or a CI job |
| `sudo serverdock uninstall` | Removes ServerDock and keeps its data; your apps keep running, without their domains |

Updates are in **Settings › Updates**. Each one is verified, runs as a trial and rolls back by itself if it fails. More in [Install, update and recover](docs/install.md).

## 📚 Documentation

[First deploy](docs/guides/first-deploy.md) · [Add a server](docs/guides/add-a-server.md) · [Databases](docs/guides/databases.md) · [Templates](docs/guides/templates.md) · [AI clients (MCP)](docs/guides/mcp.md) · [REST API](docs/api/openapi.json) · [Architecture](docs/architecture.md) · [Security](docs/security.md) · [All docs](https://serverdock.oday-bakkour.com/docs/)

## 🔐 Security

Report a vulnerability privately, as described in [SECURITY.md](SECURITY.md). Releases are signed. Check them against these key ids, which are published here and not in the release:

| Key | Key id |
|---|---|
| `current` | `0c1792caeeda08e1` |
| `next` | `abaefd7f0b492a7c` |

## 🤝 Contributing

```bash
make web     # build the web UI (needs Node, see web/.nvmrc)
make build   # build the program with the UI in it
make test    # run the tests
```

[CONTRIBUTING.md](CONTRIBUTING.md) has the full setup. ServerDock is written with AI agents and led by a person: plans, reviews and decisions are in [docs/plans](docs/plans/) and [docs/decisions](docs/decisions/).

If ServerDock saves you a server bill, a ⭐ helps other people find it.

## 📄 License

[AGPL-3.0](LICENSE). Material from others is listed in [NOTICE](NOTICE). Designed and maintained by [Oday Bakkour](https://oday-bakkour.com/).
