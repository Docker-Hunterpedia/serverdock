# 09 — Server care, security data and "no SSH needed" (Phase 3B and 3C)

Researched 2026-12-28, for the Phase 3 plan. AI-written, not yet confirmed by the maintainer. Nothing was installed or downloaded as a program; all facts come from reading web pages. Pages were read through a summarising fetch tool, so check an exact number or quote at its link before you build on it.

Marks: **C** = confirmed at a primary source. **S** = secondary source only. **I** = inferred. **?** = not checked.

## Short answer

- **Vulnerabilities:** do not use the full OSV downloads on a small server. Debian has a per-release file of about 2 MB. Ubuntu's smallest official per-release file is about 14 MB compressed (OVAL). Downloading lists sends nothing about the server.
- **End of support:** endoflife.date works. Ship a small snapshot inside the binary and refresh it.
- **App dependencies:** write small lock file parsers and ask OSV (opt-in). Do not import osv-scalibr. Image scanners stay on the builder.
- **No SSH:** this conflicts with a settled decision (the panel never triggers root; firewall and SSH changes are printed commands confirmed from a new SSH session). Phase 3 needs a new ADR.
- **Competitors moved:** Coolify and Dokploy both added server security or patching screens in late 2026.

## Changed since the earlier research

| Earlier statement | Now |
|---|---|
| Plan 0015 D12: our own `inet serverdock` nft table next to Docker | Docker's install page says: "Firewall rules created with nft are not supported on a system with Docker installed." **C** [docs](https://docs.docker.com/engine/install/debian/). Our table only filters input, so it may work (**I**), but it is outside what Docker supports. Test it, or decide to use iptables-nft. |
| Docker's nftables backend | Still experimental; latest Engine 29.10.2 (2026-12-10). There is no `DOCKER-USER` chain in that mode. **C** [docs](https://docs.docker.com/engine/network/firewall-nftables/), [notes](https://docs.docker.com/engine/release-notes/29/) |
| Plan 0015: version with `cscli allowlists` not known | Added in CrowdSec 1.6.6. **S** [release mirror](https://newreleases.io/project/github/crowdsecurity/crowdsec/release/v1.6.6). Docs: [allowlists](https://docs.crowdsec.net/docs/next/local_api/centralized_allowlists/) |
| Gap check 04: tools ask for security features | Coolify 4.5 has Server Patching (beta): check, install, reboot, automatic security updates. **C** [docs](https://coolify.io/docs/core/infrastructure/servers/server-patching). Dokploy merged a remote-server Security dialog on 2026-11-04 (fail2ban, ports, SSH drop-in, keys, updates, logins). **C** [PR #5866](https://github.com/Dokploy/dokploy/pull/5866). Release notes up to v0.32.1 do not mention it (**?** whether shipped). |
| `PerSourcePenalties` on Ubuntu 24.04 | Still not checked. Keep it in the spike. |

## 1. Known vulnerabilities

### Sources

| Source | Size | Update | Licence | Notes |
|---|---|---|---|---|
| OSV.dev API | per query | continuous | Debian data CC BY 4.0, Ubuntu CC BY-SA 4.0 **C** [data](https://google.github.io/osv.dev/data/) | No rate limit stated **C** [api](https://google.github.io/osv.dev/api/). `querybatch` returns only IDs and dates, so details need one more request per ID **C** [docs](https://google.github.io/osv.dev/post-v1-querybatch/) |
| OSV.dev `Ubuntu/all.zip` | **1,003 MB** | 2026-12-28 | as above | **C** [metadata](https://storage.googleapis.com/storage/v1/b/osv-vulnerabilities/o?prefix=Ubuntu/all.zip). Too big |
| OSV.dev `Debian/all.zip` | 95 MB | 2026-12-28 | as above | **C** [metadata](https://storage.googleapis.com/storage/v1/b/osv-vulnerabilities/o?prefix=Debian/all.zip). Per-release exports were stopped **S** [list](https://groups.google.com/g/osv-discuss/c/V7ZSZEMewGA) |
| Canonical OSV tarball | 73 MB xz (all releases) | on change | CC BY-SA 4.0 | **C** [index](https://security-metadata.canonical.com/osv/), [licence](https://security-metadata.canonical.com/osv/LICENSE) |
| Canonical VEX tarball | 88 MB xz | daily | **?** | **C** [index](https://security-metadata.canonical.com/vex/). One project measured 265 MB RSS to import it **S** [PR](https://github.com/77ph/fleetvuln/pull/53) |
| Canonical OVAL, one release | CVE: jammy 15.2 MB, noble 13.6 MB, resolute 7.1 MB (bz2). USN: about 2 MB or less | 2026-12-28 | **?** | **C** [index](https://security-metadata.canonical.com/oval/). USN files list only fixed problems (**I**) |
| Ubuntu notices API | pages of JSON (2,064 notices for noble) | live | **?** | **C** [sample](https://ubuntu.com/security/notices.json?limit=1&release=noble). Canonical calls its security API a work in progress, not for automation **S** [search of ubuntu.com](https://www.ubuntu.com/security/cves/about) |
| Debian tracker JSON | over 10 MB, served uncompressed | continuous | **?** | [url](https://security-tracker.debian.org/tracker/data/json) |
| Debian `debsecan` file | **about 2 MB** zlib for bookworm | with the tracker | **?** (no clear statement found) | **C** [file](https://security-tracker.debian.org/tracker/debsecan/release/1/bookworm). Holds CVE, source package, fixed version, urgency, source-to-binary names; format written by [security_db.py](https://salsa.debian.org/security-tracker-team/security-tracker/-/blob/master/lib/python/security_db.py). Read the format; do not copy GPL code |

### Accuracy

- Ubuntu tracks by source package; binary names are listed beside it. **C** [docs](https://documentation.ubuntu.com/security/security-updates/osv/). This matches the rule already in features.md §15.
- A fix that needs Ubuntu Pro is marked with a `Ubuntu:Pro:…` ecosystem and an `availability` field. **C** same page. The panel must say "fix needs Ubuntu Pro", not "a waiting update fixes it".
- OSV Ubuntu records carry Ubuntu's own priority (for example "high") beside CVSS. **C** [record](https://api.osv.dev/v1/vulns/UBUNTU-CVE-2024-6387). Debian records had urgency "not yet assigned" in the sample. **C** [record](https://api.osv.dev/v1/vulns/DEBIAN-CVE-2024-6387)
- Backports: compare the distro's fixed version string with dpkg's version rules. Never compare upstream versions. (**I**, needs a small Go comparison with tests.)
- "Is it fixed by a waiting update?" = candidate version from the apt simulation we already run (plan 0030) is at least the fixed version. (**I**)

### Exploited and likely to be exploited

- **CISA KEV:** CC0, 1,867 entries, about 2 MB of JSON, version 2026.12.23. **C** [feed](https://www.cisa.gov/sites/default/files/feeds/known_exploited_vulnerabilities.json), [licence](https://www.cisa.gov/sites/default/files/licenses/kev/license.txt). Keep only CVE ID and date added.
- **EPSS:** daily gzip CSV, free, attribution asked, no named licence; size not checked. **C** [data](https://www.first.org/epss/data), [FAQ](https://www.first.org/epss/faq). Recommendation: leave it out of the first version. KEV plus the distro priority is enough to sort.

### Options

| Option | Leaves the server | Cost | Verdict |
|---|---|---|---|
| A. OSV API | every package name and version, plus the IP | tiny disk; many requests at first (`openssl` alone gave 62 entries) | simplest; must be opt-in |
| B. Distro lists (debsecan; Ubuntu OVAL) | only "which release" | Debian about 2 MB, Ubuntu about 16 MB per refresh; parse peak not measured | **recommended** |
| C. A compact index built by the project's CI, signed, downloaded by panels | only "which release" | likely 1–3 MB (**I**) | best for small servers, but the project must keep a pipeline alive; Ubuntu data is share-alike |

## 2. End of support (endoflife.date)

- API v1, schema 1.2.1, 490 products, one full dump (about 3.1 MB). **C** [full](https://endoflife.date/api/v1/products/full)
- Has ubuntu, debian, postgresql, mysql, mariadb, redis, valkey, mongodb, nodejs, php, python, go, docker-engine, clickhouse, nginx. **C** [list](https://endoflife.date/api/v1/products)
- MIT licence; product descriptions come from Wikipedia (CC BY-SA), so do not ship descriptions. The README still calls the API beta. **C** [README](https://github.com/endoflife-date/endoflife.date/blob/master/README.md)
- **Show phases, not one date.** Debian 12: regular security support ended 2026-07-11, LTS until 2028-06-30, ELTS (paid) until 2033. **C** [debian](https://endoflife.date/api/v1/products/debian)
- **Soon:** Ubuntu 22.04 standard support ends 2027-06-01 (extended 2032). The 90-day warning starts about March 2027. **C** [ubuntu](https://endoflife.date/api/v1/products/ubuntu)
- Offline: embed only the products and fields we use (a few KB, **I**) and show the snapshot date.

## 3. App dependencies and images

| Tool | Licence | Linux amd64 download (version, date) | Notes |
|---|---|---|---|
| osv-scanner | Apache-2.0 | binary 63 MB (v2.8.1, 2026-12-22) | Has offline mode. [repo](https://github.com/google/osv-scanner), [release](https://api.github.com/repos/google/osv-scanner/releases/latest) |
| osv-scalibr (library) | Apache-2.0 | — | 80 direct dependencies, including containerd, BuildKit and SQLite. **C** [go.mod](https://github.com/google/osv-scalibr/blob/main/go.mod). Would blow our binary ceiling (**I**) |
| Trivy | Apache-2.0 (**?** not re-read) | 53 MB tar.gz (v0.77.0, 2026-12-01) | [release](https://api.github.com/repos/aquasecurity/trivy/releases/latest). Supply-chain compromise in March 2026: pin by digest. **C** [advisory](https://github.com/aquasecurity/trivy/security/advisories/GHSA-69fq-xp46-6x23) |
| Grype | Apache-2.0 (**?**) | 33 MB (v0.124.0, 2026-12-17) | Database about 65 MB download, 900 MB or more on disk. **S** [Anchore](https://anchore.com/blog/grype-db-schema-evolution-from-v5-to-v6-smaller-faster-better/), [issue](https://github.com/anchore/grype/issues/3245) |
| Syft | Apache-2.0 (**?**) | 32 MB (v1.58.0, 2026-12-16) | SBOM only. [release](https://api.github.com/repos/anchore/syft/releases/latest) |

- OSV offline data per ecosystem: npm 226 MB, PyPI 39 MB, Packagist 12 MB. **C** [npm](https://storage.googleapis.com/storage/v1/b/osv-vulnerabilities/o?prefix=npm/all.zip), [PyPI](https://storage.googleapis.com/storage/v1/b/osv-vulnerabilities/o?prefix=PyPI/all.zip), [Packagist](https://storage.googleapis.com/storage/v1/b/osv-vulnerabilities/o?prefix=Packagist/all.zip)
- Memory of these scanners on a 1 GB server: not measured. Old reports of out-of-memory exist for Trivy. **S** [issue](https://github.com/aquasecurity/trivy/issues/1295)

**Realistic opt-in:** at build time, parse `package-lock.json`, `composer.lock`, `Cargo.lock`, `go.mod`, `poetry.lock` or `requirements.txt` with our own code; send names and versions to OSV (opt-in, say what is sent); keep IDs and fixed versions; re-check daily. Image scanning: a throwaway container on the builder server only, never on a 1 GB panel server.

## 4. Firewall and SSH from a web panel

### How others do it

| Tool | Firewall | Lock-out protection found | Source |
|---|---|---|---|
| Cockpit | firewalld | Network changes revert unless "Keep" is pressed (NetworkManager checkpoint). This is for network settings, not proven for firewalld rules | [apps](https://cockpit-project.org/applications), **S** [bug search](https://bugzilla.redhat.com/show_bug.cgi?id=2056362) |
| CloudPanel | UFW | Only advice to restrict port 22 to your IP | [docs](https://cloudpanel.io/docs/v2/admin-area/security) |
| RunCloud | firewalld | Hand-made rules are overwritten; 80, 443 and its own port must stay open | **S** [docs](https://runcloud.io/docs/server/security/) |
| Ploi | UFW | Keeps its own management IPs allowed on the SSH port; fail2ban installed but off | [firewall](https://ploi.io/documentation/server/how-do-i-manage-firewall-rules), [fail2ban](https://ploi.io/documentation/server/how-do-i-enable-fail2ban-on-my-server) |
| HestiaCP | iptables + ipset + fail2ban | **?** | [README](https://github.com/hestiacp/hestiacp) |
| 1Panel | ufw/firewalld (**?**), SSH page | **?** | [SSH docs](https://1panel.pro/docs/v1/user_manual/system/ssh/) |
| ServerOS | adds firewall rules from a fixed job list | **?** | [security](https://serveros.com/security) |
| Coolify | none; use the provider's firewall | — | **S** [docs](https://coolify.io/docs/core/infrastructure/servers/firewall) |
| Dokploy | shows ufw status; SSH hardening, fail2ban | 60 s revert if it cannot reconnect over SSH. Automated review flagged a key-removal lock-out; **?** whether fixed before merge | [PR #5866](https://github.com/Dokploy/dokploy/pull/5866) |

### Traps

- Ports published by Docker skip ufw. **C** [docs](https://docs.docker.com/engine/network/packet-filtering-firewalls/). An input-only table has the same limit. The UI must list published ports and say the firewall does not cover them, or add `DOCKER-USER` rules (iptables mode only).
- Offering "listen on 127.0.0.1 only" for a published port is a cheap fix that users ask for. [Dokploy #4715](https://github.com/Dokploy/dokploy/issues/4715)
- Debian 12 has no rsyslog by default, so there is no `auth.log`. **C** [notes](https://www.debian.org/releases/bookworm/amd64/release-notes/ch-information.en.html). fail2ban needs the systemd backend.
- Reading the journal needs the `systemd-journal` group (or `adm`). **C** [man](https://www.freedesktop.org/software/systemd/man/latest/systemd-journald.service.html). Failed-SSH alerts need that new right, or a root helper.

### Confirm or revert

- Plan 0015 D13 (arm a timer first, restore at boot) is a good base. Keep it.
- From the browser, "the panel still answers" proves HTTPS and the admin's IP. It proves nothing about SSH (**I**).
- For SSH changes made from the panel: show the keys, require at least one key before turning passwords off, never let the last key be removed, and offer "confirm after a new key sign-in appears in the journal" for people who use SSH. People who never use SSH can confirm without it, but lose SSH as a way back, so say that. (**I**)

### fail2ban and CrowdSec footprint

- fail2ban: about 35–40 MB, reports up to much higher. **S**, anecdotes [forum](https://forum.virtualmin.com/t/limit-fail2ban-memory-usage/104831)
- CrowdSec: the official minimum is 100 MB free RAM and 1 GB disk. **S** [docs via search](https://docs.crowdsec.net/u/getting_started/intro/). 1.7.8 was a security release. [post](https://www.crowdsec.net/blog/crowdsec-1-7-8-security-release-fixes-high-severity-waf-bypass-and-lapi-dos-vulnerabilities)
- Both stay add-ons outside our budget, as plan 0015 says.

## 5. Everything by button

### What panels offer (only what was confirmed)

| Task | Seen in | ServerDock today (from our docs) |
|---|---|---|
| Updates, reboot | Coolify, Cockpit, RunCloud, ServerOS, Ploi (security centre) | panel server only |
| Start, stop, restart system services | RunCloud, ServerOS, CloudPanel (**S**), 1Panel (SSH service) | containers only |
| System logs / journal | RunCloud, ServerOS | app and proxy logs only |
| Firewall | Cockpit, CloudPanel, RunCloud, Ploi, HestiaCP | status check only |
| SSH settings and keys | Dokploy, RunCloud, 1Panel, ServerOS (own users) | status check only |
| Linux users | RunCloud | none |
| Terminal | Cockpit, RunCloud, aaPanel, Coolify | built, panel server only |
| File manager | Cockpit Files, Ploi, HestiaCP, aaPanel (**?** for the last two) | P4 |
| Docker clean-up | Coolify [docs](https://coolify.io/docs/core/infrastructure/servers/automated-docker-cleanup) | built; container logs already capped |
| Scheduled server restarts | RunCloud | none |
| Restore the panel itself | asked for in Coolify [#1684](https://github.com/coollabsio/coolify/discussions/1684) (63 votes), [#2389](https://github.com/coollabsio/coolify/issues/2389) | CLI only ([ADR 0023](../decisions/0023-state-archives-off-site.md)) |

Sources: [Cockpit](https://cockpit-project.org/applications), [RunCloud servers](https://runcloud.io/docs/category/servers), [ServerOS](https://serveros.com/features), [Ploi](https://ploi.io/features), [aaPanel](https://github.com/aaPanel/aaPanel). Swap and time zone screens: not checked in any panel.

### Demand

No tracker ranks these tasks clearly. Seen: Cockpit 2FA setup (23) [#15860](https://github.com/cockpit-project/cockpit/issues/15860) and automatic updates on Debian (18) [#15269](https://github.com/cockpit-project/cockpit/issues/15269); Dokploy file browser (33) [#1627](https://github.com/Dokploy/dokploy/issues/1627) and "Graceful server reboot" (9) [#1896](https://github.com/Dokploy/dokploy/issues/1896); Coolify instance restore (above).

### How they do root work

| Tool | Method |
|---|---|
| Cockpit | Raises the signed-in Linux user's rights through sudo or polkit. **S** [guide](https://docs.cockpit-project.org/cockpit-guide/360/guide/privileges.html) |
| HestiaCP | Web user may run every panel script with `NOPASSWD` sudo. **C** [advisory](https://github.com/hestiacp/hestiacp/security/advisories/GHSA-cr7q-frhq-xw4v) |
| Coolify | SSH as root; non-root needs passwordless sudo and is still root-level. **C** [docs](https://coolify.io/docs/core/infrastructure/servers/non-root-user) |
| 1Panel | Core and agent services, apparently as root (**I**) |
| ServerOS | Daemon with a fixed job list, path limits, no remote shell, approval for six risky jobs. **C** as a vendor claim [security](https://serveros.com/security) |
| Dokploy | Root over SSH; plus the Docker socket (**I**) |
| ServerDock | Three fixed, argument-free operations behind root path units (plan 0030) |

### Holes this caused

| Tool | Example |
|---|---|
| Cockpit | CVE-2026-4631, unauthenticated code execution: login host and user names reached the `ssh` command line. [oss-security](https://www.openwall.com/lists/oss-security/2026/04/10/5) |
| 1Panel | Injection in the firewall IP field (CVE-2023-37477); agent certificate check bypass (CVE-2025-54424); IP allowlist bypass by `X-Forwarded-For` (CVE-2025-66508). [advisories](https://github.com/1Panel-dev/1Panel/security/advisories) |
| HestiaCP | Many 2026 user-to-root bugs: `eval`, `sed` built from names, symlinks followed as root. [advisories](https://github.com/hestiacp/hestiacp/security/advisories) |
| Coolify | Cross-tenant and compose-validation holes, 2026-12-01. [advisories](https://github.com/coollabsio/coolify/security/advisories) |
| Dokploy | World-writable `/etc/dokploy` gave root (CVE-2026-129315); command injection in several fields. [advisories](https://github.com/Dokploy/dokploy/security/advisories) |
| CloudPanel | File manager sign-in bypass before 2.3.1 (CVE-2023-35885). **S** [Wiz](https://www.wiz.io/vulnerability-database/cve/cve-2023-35885) |
| aaPanel | 2026 injection reports, no vendor confirmation found. **S** [example](https://app.opencve.io/cve/CVE-2026-101007) |

Lesson (**I**): the repeated causes are text reaching a shell, root following files an unprivileged user can change, and a wide sudo rule. A root helper must take typed values, never run a shell, and never trust paths from the service.

### Lost access

| Tool | Way back (all need the server's shell or console) |
|---|---|
| 1Panel | `1pctl reset mfa` and others **S** [CLI](https://1panel.cn/docs/v2/installation/cli) |
| CloudPanel | `clpctl user:reset:password`, `user:disable:mfa` [docs](https://cloudpanel.io/docs/v1/cloudpanel-cli/cli-commands) (v1) |
| Coolify | `artisan root:reset-password`; 2FA reset by another command [docs](https://coolify.io/docs/core/backup-and-recovery/reset-root-password) |
| Dokploy | `pnpm run reset-password` in the container [docs](https://docs.dokploy.com/docs/core/reset-password) |
| ServerDock | `admin reset` removes every account and needs the service stopped ([install.md](../install.md)) |

No reviewed tool gets rid of the console for this. ServerDock should keep a console path, and can reduce the need: recovery codes, a second admin, passkeys, and a gentler `admin reset-password <user>` that does not remove everyone (check what [People › Lost access](../guides/people.md#lost-access) already covers).

### Design choice for Phase 3

| Way | For | Against |
|---|---|---|
| Path units, one per fixed job (today) | no root process reads input | cannot carry arguments |
| **Socket-activated root helper** (plan 0015 alternative B) | buttons for everything; 0 idle RAM; typed requests | a root parser of service input; needs its own threat model |
| Printed command (today for firewall, SSH) | safest | needs SSH, against the new requirement |
| Host shell in the browser | built | not a button; panel server only |

The service is in the Docker group, which is already root-equivalent (plan 0015, 0030), so a helper adds little real power to a stolen panel (**I**). It does add it to a stolen admin session, so keep fresh 2FA and typed confirmation. Recommended: the helper, a short fixed list, and the same helper on agents (their install can add it; agents need an upgrade step that runs as root).

## 6. Many servers

### Rolling updates

- Pattern: batches and a failure limit, as Ansible `serial` and `max_fail_percentage`. [docs](https://docs.ansible.com/projects/ansible/latest/playbook_guide/playbooks_strategies.html)
- ServerOS advertises rollout "a few machines at a time". [features](https://serveros.com/features). Stop-at-first-failure was not found in its pages.
- Ubuntu phased updates: each machine decides by its machine ID, so two servers can see different lists. Security updates are never phased. **C** [docs](https://ubuntu.com/server/docs/explanation/software/about-apt-upgrade-and-phased-updates/). So each server is checked and confirmed with its own list (plan 0030's list hash still works).
- Minimum (**I**): choose a canary; then N at a time; one server at a time for the panel's own, last; after each: agent back, boot ID changed if rebooted, services running, uptime checks green; stop on first failure and leave the rest; optional window with a time zone; Docker updates need a separate tick.

### Uptime checks and status page

- Uptime Kuma (MIT), Gatus (Apache-2.0), Upptime (MIT, runs on GitHub Actions). [kuma](https://github.com/louislam/uptime-kuma), [gatus](https://github.com/TwiN/gatus), [upptime](https://github.com/upptime/upptime)
- Gatus defaults: alert after 3 failures, resolve after 2 successes. [README](https://github.com/TwiN/gatus/blob/master/README.md)
- Minimum useful set: HTTP(S) and TCP checks; expected status, keyword, response time, certificate days; failure and success counts; a public page with groups and 90 days of daily bars; manual incident notes; maintenance windows. Run checks from another agent, or say the panel cannot see its own outage.

### Database health

| Engine | No restart, on already | Opt-in | Overhead |
|---|---|---|---|
| Postgres | activity and database statistics views | `pg_stat_statements`: needs preload and a **restart**, shared memory for 5,000 statements; keep `track_planning` off | no official figure [docs](https://www.postgresql.org/docs/current/pgstatstatements.html) |
| MySQL | Performance Schema is on by default; memory grows with load | slow log: off by default, turn on live, default threshold 10 s | [PS](https://dev.mysql.com/doc/refman/8.4/en/performance-schema-startup-configuration.html), [slow log](https://dev.mysql.com/doc/refman/8.4/en/slow-query-log.html) |
| MariaDB | Performance Schema is **off** by default, needs a restart | slow log | [docs](https://mariadb.com/docs/server/reference/system-tables/performance-schema/performance-schema-overview) |
| Redis | slow log on (10 ms, 128 entries) | latency monitor off; small cost | [redis.conf](https://github.com/redis/redis/blob/unstable/redis.conf) (unstable branch) |

Query text can hold personal data and secrets: show it only to admins on request, never store it in alerts, never send it to MCP by default (**I**, follows our own rules).

## 7. What Dokploy and Coolify users still ask for

Reactions or votes as listed on 2026-12-28; lists were cut off, so this is not complete. Sources: [Dokploy issues](https://github.com/Dokploy/dokploy/issues?q=is%3Aissue+is%3Aopen+sort%3Areactions-desc), [Dokploy discussions](https://github.com/Dokploy/dokploy/discussions?discussions_q=is%3Aopen+sort%3Atop), [Coolify issues](https://github.com/coollabsio/coolify/issues?q=is%3Aissue+is%3Aopen+sort%3Areactions-desc), [Coolify feature requests](https://github.com/coollabsio/coolify/discussions/categories/feature-requests).

Fits a small single binary and we do not have it (by our feature list):

| Ask | Count | Where in our plan |
|---|---|---|
| Coolify: move a resource between teams/projects (#2029) | 87 | P4 teams; check |
| Coolify: Tailscale integration (#4975); Dokploy #4312 | 76; 10 | not planned |
| Coolify: restore the instance from a backup (#1684) | 63 | **gap** |
| Dokploy: file browser (#1627, disc. #1260) | 33; 16 | P4 |
| Dokploy: security hardening roadmap (disc. #4360) | 21 | Phase 3B |
| Dokploy: WAF (#1547) | 20 | P5 |
| Dokploy: private templates (#2414) | 18 | check |
| Dokploy: volume ownership and permissions (#497) | 15 | **gap**, small |
| Dokploy: incremental backup (disc. #2435) | 11 | open in §5 |
| Dokploy: publish ports on 127.0.0.1 only (#4715) | 10 | **check**, small |
| Dokploy: graceful server reboot (#1896) | 9 | partly built |

Also a warning: Dokploy's new interface drew 42 reactions asking for the old one within days ([#6476](https://github.com/Dokploy/dokploy/issues/6476)).

## Recommendation table

| Need | Recommendation | Cost (RAM, disk, network) | Risk |
|---|---|---|---|
| CVEs in packages | Option B: debsecan file; Ubuntu per-release OVAL; parse in a short-lived child of our own binary | idle 0; peak not measured; disk under 5 MB after reducing; 2–16 MB per refresh | XML parse peak on 1 GB; licences of debsecan data and OVAL not confirmed |
| Exploited mark | KEV only; EPSS later | 2 MB per refresh, tiny on disk | low |
| End of support | embedded snapshot + refresh | few KB; 3 MB per refresh | API may change |
| App dependencies | own parsers + OSV `querybatch`, opt-in | small | names and versions leave the server |
| Image scanning | throwaway scanner on the builder only | 1–2 GB disk on builder (**S**) | supply chain; pin digests |
| Firewall, SSH | root helper + plan 0015 deadman + confirm in the panel | 0 idle | lock-out; Docker support statement |
| fail2ban / CrowdSec | add-ons as planned | about 40 MB / 100 MB or more | breaks 80 MB promise if on by default |
| Server tasks by button | same helper, short fixed list | 0 idle | the main new attack surface |
| Rolling updates | canary, batches, stop on first failure | small | half-updated fleet; agent needs root parts |
| Uptime and status page | built in, from another agent | a timer and rows; measure | public page is a new unauthenticated surface |
| DB health | on-demand reads; opt-ins shown with "restart needed" | 0 idle | secrets in query text |

## Gaps worth adding to Phase 3 (ranked)

1. An ADR and threat model for running root jobs from the panel (without it, "no SSH" cannot be planned).
2. The root parts and their upgrade path on connected servers.
3. Restore the panel from a backup by button, with rehearse first.
4. Services page: list, start, stop, restart, and read the journal of system services.
5. SSH keys screen with last-key protection (before password sign-in can be turned off by button).
6. A published-ports view with "local only", so the firewall page is honest.
7. Host basics: swap file, time zone, host disk use and clean-up (journal size, apt cache). Cheap, fixed operations. Demand not measured.
8. A gentler lost-password command.
9. Scheduled reboot and update window.

Leave out: Linux user management, host file manager, host cron editor. Each takes free text into root, and demand seen was low or is for app files.

## Open questions

To test on a real server (Debian 12, 13; Ubuntu 22.04, 24.04, 26.04):

1. Peak RSS and time to parse Ubuntu noble and jammy OVAL, and the debsecan file, on 1 GB.
2. Do OVAL results match `pro security-status` and `debsecan` for the same server? How are Pro-only fixes shown in OVAL?
3. Our `inet serverdock` table with Docker 29 in iptables mode: deploy, restart Docker, delete the table. Compare with iptables-nft rules.
4. `PerSourcePenalties`, `ssh.socket`, and confirm-or-revert from a phone browser.
5. Does the journal keep `sshd` failures across reboots on each image?
6. RSS of fail2ban and CrowdSec on 1 GB (already in plan 0015 P3-0).
7. Cost of uptime checks (for example 50 checks at 60 s).
8. `pg_stat_statements` memory on our 1 GB Postgres template.

For the maintainer:

1. May the panel run root actions by button (a new root helper), changing ADR 0019?
2. "No SSH" for connected servers too, including firewall and SSH settings, or updates and reboot first?
3. Is a project-hosted vulnerability index acceptable, or only official sources?
4. Are vulnerability checks off until turned on, even though downloading lists sends almost nothing?
5. Is one console step for lost access acceptable as the only exception to "no SSH"?

## Not checked

- Licences of the Debian tracker data, OVAL and VEX files; scanner licences marked **?**.
- Whether the sources support `If-Modified-Since`.
- 1Panel, aaPanel and HestiaCP lock-out handling; how ServerOS stops a failed rollout; how RunCloud, Ploi and CloudPanel run root work.
- Sizes of the EPSS file, the trixie debsecan file, and OSV data for Go and crates.io.
- No tool was installed or run.
