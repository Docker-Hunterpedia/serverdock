# Research: CapRover and Dokku for the compare page

*Researched 2026-12-30 by an AI research agent; not yet confirmed by the maintainer. **Every source below was read on 2026-12-30**, unless a line says otherwise. The Coolify and Dokploy cells were not checked again and keep 2026-11-20 ([notes](01-coolify-dokploy.md)).*

**How it was read.** Pages were fetched with a tool that turns a page into text and answers questions about it. The short quotes are as that tool returned them. Before a cell is published, a person or agent opens its link once and compares the words. No software was installed and nothing was measured.

**"Not found in their docs"** means: not on the pages named in that row. It does not mean the tool cannot do it.

**How sure:** *High* = the project's own page says it. *Medium* = put together from several of its pages, or its own page without a method. *Low* = a third party, or something we did not find.

Versions: CapRover v1.17.0, 2026-12-12 ([releases](https://github.com/caprover/caprover/releases)). Dokku v0.38.34, 30 October; the page shows no year ([releases](https://github.com/dokku/dokku/releases)).

## The two claims to verify

| Claim | Result | Source |
|---|---|---|
| CapRover lists two-factor sign-in and login alerts under its paid Pro | **Confirmed.** Pro is "subscription-backed" and its controls include "two-factor authentication, login alerts". The changelog of 1.11.0 (2023-08-27) calls both "Premium features". | [Server docs](https://caprover.com/docs/server), [changelog](https://raw.githubusercontent.com/caprover/caprover/master/CHANGELOG.md) |
| Dokku's web dashboard is the paid Dokku Pro | **Confirmed.** Pro is "a commercial offering that provides a familiar Web UI". The page of community clients lists command-line tools only. | [Dokku docs: Pro](https://dokku.com/docs/enterprise/pro/), [clients](https://dokku.com/docs/community/clients/) |

CapRover Pro's price was not found: [pro.caprover.com](https://pro.caprover.com/) gave the tool only its title. Dokku Pro showed $849 for a lifetime licence, called "Limited time pricing" ([pro.dokku.com](https://pro.dokku.com/)). Neither price should go on the page.

---

# The rows of the table

## Footprint

### Minimum server

| | Cell | Source | How sure |
|---|---|---|---|
| CapRover | 1 GB RAM | [Get started](https://caprover.com/docs/get-started.html): "At least 1 GiB RAM and 5 GiB free disk space" | High |
| Dokku | 1 GB RAM, or less with swap *(2 GB with K3s)* | [Installation](https://dokku.com/docs/getting-started/installation/): "1GB of system memory, or add swap memory" | High |

Both equal ServerDock's 1 GB. The page must not suggest that only ServerDock fits a small server.

### Panel memory when idle

| | Cell | Source | How sure |
|---|---|---|---|
| CapRover | About 130 MiB *(their website, with NGINX)* | [caprover.com, memory section](https://caprover.com/#memory): "CapRover & NGINX: ~130 MiB", a "typical idle footprint". No method given. | Medium |
| Dokku | Not found in their docs *(one blog: 95 MB)* | [Architecture](https://dokku.com/docs/development/architecture/) describes a script and plugins and mentions no background service of its own. The figure is from [selfhostable.dev](https://selfhostable-dev.pages.dev/blog/coolify-vs-caprover-vs-dokku), 2026-01-28. | Low |

That blog gives CapRover 210 MB, on a 4 GB ARM server, and does not say how it measured. For CapRover the project's own figure is the fairer one. None of these compare directly with our CI figure; the page's note on method must say so.

### What it runs

| | Cell | Source | How sure |
|---|---|---|---|
| CapRover | Node.js, NGINX, Docker Swarm | [package.json](https://raw.githubusercontent.com/caprover/caprover/master/package.json) (`express`, `dockerode`), [how it works](https://caprover.com/docs/fundamentals/how-caprover-works): Swarm is set up even on one server | High |
| Dokku | Bash and Go plugins, NGINX, state in files | [Architecture](https://dokku.com/docs/development/architecture/): "Bash for orchestration", Go for complex logic, "a file-based state system"; [proxies](https://dokku.com/docs/networking/proxy-management/): NGINX is the default | High |

## Deploying

### Git push, image, Compose

| | Cell | Source | How sure |
|---|---|---|---|
| CapRover | Git and image yes; Compose import is experimental | [caprover.com](https://caprover.com/): "Compose import is experimental"; [Compose](https://caprover.com/docs/deployments/other/docker-compose): a "subset", with `build` and `networks` not to be relied on; [Git](https://caprover.com/docs/deployments/git) | High |
| Dokku | Git push and image yes; Compose: not found in their docs | [Git](https://dokku.com/docs/deployment/methods/git/), [image](https://dokku.com/docs/deployment/methods/image/). The menu of the docs has Git, image and archive as methods. | High; Compose: Low |

### Automatic HTTPS

| | Cell | Source | How sure |
|---|---|---|---|
| CapRover | Yes | [caprover.com](https://caprover.com/): "Let's Encrypt certificates with automatic renewal". One per hostname: "Wildcard DNS does not create a wildcard TLS certificate" ([domains](https://caprover.com/docs/domains)). | High |
| Dokku | Yes, with its official Let's Encrypt plugin | [dokku-letsencrypt](https://github.com/dokku/dokku-letsencrypt): renewal needs `letsencrypt:cron-job --add` once; DNS-01 is supported | High |

### Rollback

| | Cell | Source | How sure |
|---|---|---|---|
| CapRover | Yes, to a kept image; going back by itself: not found in their docs | [Builds and logs](https://caprover.com/docs/deployments/builds-logs): "Revert to this version"; variables, domains and data stay as they are | High; second half: Low |
| Dokku | A failed deploy leaves the old version running; a command to go back later: not found in their docs | [Docker local scheduler](https://dokku.com/docs/deployment/schedulers/docker-local/): "the previously running containers are left in place" | High; second half: Low |

Dokku's behaviour on a failed check is real protection and must be in the cell. With K3s there is also `rollback-on-failure`, off by default ([K3s](https://dokku.com/docs/deployment/schedulers/k3s/), first part of the page read). Looked for a rollback command in: builds, image, registry, Git, Docker local. An older image can be deployed again with `git:from-image`; the docs do not call that a rollback.

### Databases with S3 backups

| | Cell | Source | How sure |
|---|---|---|---|
| CapRover | Databases yes; S3 backups: not found in their docs | Databases are one-click apps ([caprover.com](https://caprover.com/)). [Backup](https://caprover.com/docs/server/backup) covers CapRover's own settings, not "database contents"; [app data](https://caprover.com/docs/data-persistence/backup-data) tells you to use the database's own dump. | High; S3: Medium |
| Dokku | Yes, with its official plugins | [dokku-postgres](https://github.com/dokku/dokku-postgres): "AWS S3 and S3 compatible services", schedule and encryption. Only the Postgres plugin was read, the first 100,000 characters. | High for Postgres; Medium for the others |

### One-click templates

| | Cell | Source | How sure |
|---|---|---|---|
| CapRover | Yes, 370 | [caprover.com](https://caprover.com/): "370 verified manifests". Its [compare page](https://caprover.com/compare/coolify/) says "300+". "Verified" is their word; what it means was not found. | High |
| Dokku | Not found in their docs *(official plugins for databases)* | Menu of the docs; [plugin list](https://dokku.com/docs/community/plugins/) | Low |

### PR preview deploys

| | Cell | Source | How sure |
|---|---|---|---|
| CapRover | Not found in their docs | Read: [Git](https://caprover.com/docs/deployments/git), [CI/CD](https://caprover.com/docs/deployments/ci-cd), changelog | Low |
| Dokku | Yes, through its official GitHub Action | [dokku/github-action](https://github.com/dokku/github-action): review apps to "preview pull request changes", with `review-apps:create` and `review-apps:destroy` | High |

## Servers and teams

### Multiple servers

| | Cell | Source | How sure |
|---|---|---|---|
| CapRover | Yes, as a Docker Swarm; nodes are added over SSH | [Multi-node](https://caprover.com/docs/scaling/multi-node): needs a registry; "Local volumes and bind mounts stay on their node" | High |
| Dokku | Yes, as a K3s cluster; nodes are added over SSH | [K3s](https://dokku.com/docs/deployment/schedulers/k3s/): "For multi-server support"; 2 GB for each node ([installation](https://dokku.com/docs/getting-started/installation/)). Pro can switch between separate servers ([docs](https://pro.dokku.com/docs/features/multiple-servers/)). | High |

### Teams and roles

| | Cell | Source | How sure |
|---|---|---|---|
| CapRover | One administrator | Its own [compare page](https://caprover.com/compare/coolify/): "Single administrator". The maintainer called several users "out of scope" ([#1315](https://github.com/caprover/caprover/discussions/1315), 2022-01-22). | High |
| Dokku | Several SSH keys; limits per app through a community plugin; teams in the paid Pro | [Users](https://dokku.com/docs/deployment/user-management/): scoping "can be added through plugins"; [dokku-acl](https://github.com/dokku-community/dokku-acl); [Pro teams](https://pro.dokku.com/docs/features/team-management/) | High |

## Safety and openness

### How it controls servers

| | Cell | Source | How sure |
|---|---|---|---|
| CapRover | Docker API and Swarm; SSH to add a server | [package.json](https://raw.githubusercontent.com/caprover/caprover/master/package.json) has the Docker API client `dockerode`; [how it works](https://caprover.com/docs/fundamentals/how-caprover-works); [multi-node](https://caprover.com/docs/scaling/multi-node) | Medium: from the dependency, the code was not read |
| Dokku | Shell and Go plugins on the server; you send commands over SSH | [Architecture](https://dokku.com/docs/development/architecture/), [Docker local](https://dokku.com/docs/deployment/schedulers/docker-local/): logs come "via the `docker` cli" | Medium: the page does not list every way it calls Docker |

### 2FA and passkeys

| | Cell | Source | How sure |
|---|---|---|---|
| CapRover | 2FA in the paid Pro; passkeys: not found in their docs | [Server docs](https://caprover.com/docs/server) | High; passkeys: Low |
| Dokku | Sign-in is by SSH key; no web sign-in without Pro. 2FA in Pro: not found in its docs | [Users](https://dokku.com/docs/deployment/user-management/); Pro: [users](https://pro.dokku.com/docs/features/user-management/), [access](https://pro.dokku.com/docs/getting-started/accessing/) | High; Pro's 2FA: Low |

An SSH key is not a weaker sign-in than a password with 2FA, so Dokku's cell must not read like a gap. Pro can also trust a sign-in proxy such as Authelia ([docs](https://pro.dokku.com/docs/features/reverse-proxy-authentication/)).

### AI access (MCP)

| | Cell | Source | How sure |
|---|---|---|---|
| CapRover | Not found in their docs *(unofficial servers exist)* | Read: CI/CD, server, latest five releases. Unofficial: [better-caprover-mcp](https://github.com/guilhermebkel/better-caprover-mcp) | Medium |
| Dokku | Not found in their docs *(unofficial servers exist)* | Read: menu of the docs and of Pro's docs, plugin list. Unofficial: [dokku-mcp](https://github.com/dokku-mcp/dokku-mcp) | Medium |

### Licence

| | Cell | Source | How sure |
|---|---|---|---|
| CapRover | Apache-2.0; Pro is a paid extra | [LICENSE](https://raw.githubusercontent.com/caprover/caprover/master/LICENSE); [terms](https://github.com/caprover/caprover/blob/master/TERMS_AND_CONDITIONS.md): Pro is "an optional service" | High. The licence of Pro's own code was not found. |
| Dokku | MIT; Pro has a commercial licence | [LICENSE](https://raw.githubusercontent.com/dokku/dokku/master/LICENSE) (the MIT wording); [Pro licence](https://pro.dokku.com/docs/license/): "Commercial License" | High |

### Hosted cloud option

| | Cell | Source | How sure |
|---|---|---|---|
| CapRover | Not found in their docs | [caprover.com](https://caprover.com/), both compare pages | Medium |
| Dokku | Not found in their docs | [dokku.com](https://dokku.com/); Pro is "an add-on to your existing self-hosted Dokku installation" ([pro.dokku.com](https://pro.dokku.com/)) | Medium |

---

# What they do better than ServerDock

ServerDock's side is from [features.md](../features.md), read the same day.

## CapRover

1. **Full control of the web server.** You can "edit the full per-app NGINX template" ([caprover.com](https://caprover.com/)). ServerDock plans custom proxy snippets for Phase 4.
2. **One app on several servers.** Swarm runs copies of a stateless app across nodes ([scaling](https://caprover.com/docs/scaling), [multi-node](https://caprover.com/docs/scaling/multi-node)). ServerDock plans this for Phase 5.
3. **Any Docker service setting.** A service override and a JavaScript hook before each deploy reach options the dashboard does not have ([advanced](https://caprover.com/docs/applications/advanced)). Their docs warn that both can break things.
4. **Years of use.** Version 1.0.0 is from 2019-01-19 ([changelog](https://raw.githubusercontent.com/caprover/caprover/master/CHANGELOG.md)). ServerDock is new.
5. **A public demo today** ([demo](https://captain.server.demo.caprover.com/?demo=true), linked from their home page; not opened by us).

## Dokku

1. **More ways to build.** Heroku and Cloud Native Buildpacks, Nixpacks, Railpack, Dockerfile and Lambda ([builders](https://dokku.com/docs/deployment/builders/builder-management/), from the menu of the docs). ServerDock leaves out Nixpacks and Cloud Native Buildpacks on purpose.
2. **Plugins in any language.** "Write dokku plugins in any language" ([dokku.com](https://dokku.com/)), with 27 official ones in the [list](https://dokku.com/docs/community/plugins/), among them ClickHouse, Elasticsearch and RabbitMQ. ServerDock plans extension points for Phase 5.
3. **Choice of proxy.** NGINX, Caddy, HAProxy, Traefik or OpenResty ([proxies](https://dokku.com/docs/networking/proxy-management/)). ServerDock has Caddy only.
4. **A path to Kubernetes** with the same commands, through K3s ([K3s](https://dokku.com/docs/deployment/schedulers/k3s/)). Kubernetes is out of scope for ServerDock.
5. **A freer licence and a long history.** MIT, copyright from 2014 ([LICENSE](https://raw.githubusercontent.com/dokku/dokku/master/LICENSE)). ServerDock is AGPL-3.0.

---

# Rows that would be fair to them (a proposal only)

Each needs a Coolify and a Dokploy cell with a source and a new date first.

| Row | ServerDock | CapRover | Dokku |
|---|---|---|---|
| Custom proxy settings | Planned | Full NGINX template per app | Five proxies; NGINX templates |
| One app on several servers | Planned | Yes, Swarm | Yes, K3s |
| Plugins | Planned | Service override and a hook before deploys | Yes, any language |
| Build methods | To be written from features.md | Dockerfile and `captain-definition` | Buildpacks, Nixpacks, Railpack, Dockerfile, Lambda |
| Free web dashboard | Yes | Yes | In the paid Pro |
| First release | 2026 (check) | 1.0.0 in 2019 | Copyright from 2014 |

The first four show where ServerDock is behind. "Free web dashboard" is in our favour, so it should come only together with at least two of them.

---

# Five columns on a phone

Below 64rem the page shows two columns: ServerDock and one other tool. A group of radio buttons above the table, "Compare ServerDock with", offers Coolify, Dokploy, CapRover, Dokku and "All four"; Coolify is chosen at first. The choice is plain HTML and CSS (`:has(:checked)`), so it needs no JavaScript, no inline code and no change to the site's Content-Security-Policy. A browser without `:has()` does not show the buttons and shows all tools, stacked with their names as today. From 64rem, and in print, all five columns show and the buttons are hidden. Nothing scrolls sideways at 320 px.

---

# Not verified

- CapRover Pro: price, the licence of its code, and whether it is needed on each server.
- Idle memory of both: no figure with a method, none measured by us.
- Everything marked "not found in their docs": only the pages named were read.
- Dokku's other database plugins, and the second part of the K3s and Postgres pages.
- The Dokku release year, and how much the community plugin dokku-acl is maintained.

**Older notes this corrects:** [02-other-tools.md](02-other-tools.md) says of Dokku "no built-in backup scheduling". The official Postgres plugin has scheduled backups to S3. That file was not changed.
