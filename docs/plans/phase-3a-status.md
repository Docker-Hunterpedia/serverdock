# Phase 3A (v0.3.0): where it stands

A handover for whoever continues. State of 2026-12-29, branch `feat/phase-3a`. Read this, then [plan 0048](0048-phase-3.md). Remove this file before the pull request is merged.

## Done

| Part | Plan | State |
|---|---|---|
| Web packages, PostgreSQL 17.11 templates (takes over #91, #92, #93) | 0048 A15 | Built. The full browser tests have not run |
| Root helper: frame, services, logs, time zone, disk, swap, automatic updates (S1 to S3) | 0049 | Built, reviewed by `security` and `systems`, passes on Ubuntu 22.04, 24.04, 26.04 and Debian 12, 13. The swap file is **not tested yet**: the test machine had its own |
| SSH keys, terminal switch, backup folder (S4) | 0049 | Built, reviewed, `TestE2EHostAccess` passes on the same five |
| Check and repair (S5) | 0049 | Built, reviewed by `security` and `systems`, their required changes are in; `TestE2EHostRepair` passes on the same five |

## Next, in this order

1. S6: the server pages, from the approved screens on the branch `mock/phase-3-screens`: `web/src/routes/(shell)/servers/[name]/` and `web/src/lib/preview/`; the index of all screens is `/preview`. That branch is a model with demo data and is never merged.
2. [Plan 0050](0050-server-firewall.md): firewall, with the ufw button.
3. [Plan 0051](0051-project-page-and-shared-variables.md): project page and shared variables; [plan 0052](0052-stop-and-start.md): Stop and Start.
4. [Plan 0053](0053-networks.md): networks. Its S1 measures first.
5. Still without a detailed plan: A7 restore ServerDock (needs reviews), A8 update button, A12 why it failed, A14 lost login.
6. 0049 S7 and A13: guides with pictures, website data, `docs/security.md`, sizes.

Plans 0050, 0051 and 0053 are approved by `systems` and `security`, 0052 by `security`; all required changes are in them.

## Decided by the maintainer

- Every server command becomes a button. Only the first install and a lost login stay commands.
- An approved control is delivered unless it cannot be true or is unsafe. "Not built yet" is work, not a reason to drop it.
- "Turn ufw off and use this firewall" is built; ufw stays on until Keep.
- A database in a shared network is `db.<project>.internal`.
- Everything new ships with its guide and a Guide link. One pull request for the whole part.

Set by the author of the plans and told to the maintainer, who may change them: what an administrator stopped, only an administrator starts; automatic deploys never start a stopped app, an API token must say `start: true`; only a signed-in administrator connects a service to a shared variable; networks of Compose files and of adopted containers are read in a later release; until then a file that separates services is refused, as today.

## For the pages (S6)

- The approved Settings screen says scheduled tasks follow the server's time zone. **They do not**: backups, tasks and update windows keep their own. Correct the text.
- Restart and upgrade of the server need a recent 2FA code (`web/src/lib/HostUpdates.svelte`). Adding an SSH key and turning the terminal on need a code of their own each time.
- A completely full disk cannot be cleaned by a button: the page shows the two commands from `clean_commands`. `masked_timers` needs a notice.
- Follow in the logs reads again every 3 seconds; Download saves the lines shown.
- A backup target is a folder **inside** the allowed one. A disk mounted later needs a restart of ServerDock.
- `docs/api/openapi.json` changed: regenerate the web types; the `screens` check is stale until its pictures are refreshed from the CI artifact.
- Check page: `host.check` gives the lines, with `fix.code` saying whether a code is asked. The approved screen also has Version, Backup, Apps, DNS and IPv6: compose them from what the panel already knows.
- The other servers' tabs say "On this server only" until 3D.

## Testing

- The five systems were run as privileged containers with systemd (not as whole machines), on amd64. `/.dockerenv` has to be removed in them, or ServerDock takes them for containers and offers no server buttons; Ubuntu 26.04 needs a cgroup v2 mount.
- Some tests of `cmd/serverdock` (SSH keys, terminal, updates.set) fail when they are run as root; run them as another user.
- `cmd/serverdock` tests do not compile on macOS (`Ctim` in `hostupdate_test.go`); use Linux.
- The scenarios `TestE2EHost*` change the whole machine: only in a throwaway system with systemd, as root, with `SERVERDOCK_E2E_SYSTEMD=1` and a release set from `internal/e2e/mkrelease`. They also need `openssh-server`, `openssh-client`, `sudo` and Docker. In CI the label `ci:full` runs them; use it once, at the end.
- Not tested yet: swap, arm64, a real upgrade from v0.2.0 with the button "Turn on server buttons", a restart of a whole server, `golangci-lint`, the browser tests.
- `ufw disable` with Docker (FORWARD policy) is measured before the ufw button ships.
- The nightly runs on `main` of 2026-12-27 and 2026-12-28 failed; the fixes were merged after them. Check that a later one passes before a release.

## Learned in the reviews

- systemd allows five starts in ten seconds, timers and sockets too: `reset-failed` before a restart.
- An answer cut off by a time limit is never "succeeded".
- A process name proves nothing, and any user can start an `sshd`. Root looks for itself and trusts no value from the panel.
- The service has `NoExecPaths=/`: nothing can be executed inside its mount namespace, in tests either.
- OpenSSH 9.8 and later refuses a caller for a while after wrong keys (`PerSourcePenalties`).

## Limits

Merging, releasing, tags, signing keys and GitHub settings are the maintainer's ([RELEASING.md](../../RELEASING.md)). No direct push to `main`.
