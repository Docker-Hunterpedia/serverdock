# 0016 — Install shape: a hardened systemd service, a dedicated user, the binary in the data directory

**Status:** Accepted (2026-12-06, plan 0009 approved). Was: Proposed (plan 0009, M7a; answers Q4 of plan 0002). The maintainer accepted this shape on 2026-12-06 (QM7a-1); the ADR becomes Accepted once the plan 0009 Revision 2 diff is confirmed. Revised for plan 0009 Revisions 1 and 2. · **Date:** 2026-12-06

**Context.** M7a makes ServerDock installable with one command on a fresh VPS and gives it an update command until M7b adds self-update. Plan 0002 (Q4) recommended a systemd service run by a dedicated user with Docker access, `CAP_NET_BIND_SERVICE`, the binary in `/var/lib/serverdock/bin/` and a hardened unit. Facts that shape the choice:

- Access to the Docker socket is root-equivalent: "The `docker` group grants root-level privileges to the user" ([Docker post-install](https://docs.docker.com/engine/install/linux-postinstall/)). Whatever user ServerDock runs as, a control-plane compromise is a host compromise (accepted risk "the control plane is root", `docs/security.md`). Hardening limits the file system, not Docker.
- M7b's self-update swaps the binary from inside the running service, so the binary must sit in a directory the service user can write.
- `admin reset` must run as the uid that owns `DATA` (ADR 0010, decision 10), so that uid must be stable across restarts and reinstalls.
- ServerDock refuses bind roots when it runs in a container, and it must reach the app network.
- The server has no config file: every setting is a flag.
- Migrations run before the proxy starts, so a start that loops or hangs keeps every app offline.

**Decision.**

1. **A systemd service, `serverdock.service`, `Type=notify`.** The server sends `READY=1` only after the interrupted jobs are settled, migrations are done and one health request through the real path succeeded. While migrations run it sends `EXTEND_TIMEOUT_USEC`, **capped at 10 minutes**; at the cap the migration is rolled back and the server exits ([sd_notify](https://www.freedesktop.org/software/systemd/man/latest/sd_notify.html)). `Restart=always` (M7b's swap-and-exit relies on a restart after a clean exit), with **`RestartPreventExitStatus=78`**: every deterministic start refusal (a newer database, a migration checksum or gap, no space for the backup, a bad flag, the migration cap) exits 78 and is not retried. systemd is required.
2. **A static system user and group, `serverdock`** (`useradd --system`, home `/var/lib/serverdock`, shell `/usr/sbin/nologin`). Not `DynamicUser=`. Commands that must run as `DATA`'s owner are run as `sudo -u serverdock serverdock …`, and their refusal for root prints that exact command.
3. **Docker access through `SupplementaryGroups=` in the unit,** set to a **checked** group: the socket is the default one (a non-default `DOCKER_HOST`, `tcp://` and rootless sockets are refused in M7a) and must be owned by uid 0 with mode 0660; gid 0 and the groups `root`, `sudo`, `wheel` and `adm` are refused; otherwise the group must be named `docker` or given explicitly with `--docker-group`. `/etc/group` is not changed.
4. **Ports 80 and 443 through an ambient capability:** `AmbientCapabilities=CAP_NET_BIND_SERVICE`, `CapabilityBoundingSet=CAP_NET_BIND_SERVICE`, `NoNewPrivileges=yes`. Ambient capabilities are "preserved across an execve(2) of a program that is not privileged" ([capabilities(7)](https://man7.org/linux/man-pages/man7/capabilities.7.html)); plan 0009 step 1 verifies the combination on real hosts.
5. **Layout.**

   | Path | Owner, mode | What |
   |---|---|---|
   | `/var/lib/serverdock/` (`DATA`) | `serverdock`, 0700 | database, keys, certificates, deploy logs (unchanged) |
   | `/var/lib/serverdock/bin/serverdock` | `serverdock`, 0755 | the binary; writable by the service user so M7b can swap it |
   | `/var/lib/serverdock/bin/serverdock-release-<V>.txt{,.sig}` | `serverdock`, 0644 | the signed manifest of each installed version (at most two pairs). The new pair is written **before** the binary and the old pair removed **after** it, so the binary's rename is the single commit point and the wrapper always finds a manifest for the binary in place |
   | `/usr/local/bin/serverdock` | root, 0755 | a **root-owned wrapper**. For root: it reads the manifests and signatures **once** into a root-only temp directory, verifies the copies with `/etc/serverdock/keys/` and the floor, and takes the hash from the same bytes; it runs `cache/<sha256>` if present, else copies the binary into the cache, hashes it, renames it on a match and runs it. For other users it runs the binary directly. Every run of the installed binary by root or root-owned code goes through it |
   | `/var/lib/serverdock-cli/` | root, 0700 | the wrapper's **disk cache** of verified copies (one, two during a replacement). Outside `DATA`, not writable by the service under `ProtectSystem=strict`, and **not in `/run`**: on Debian and Ubuntu `/run` is a `noexec` tmpfs of about 10 % of RAM |
   | `/etc/serverdock/keys/` | root, 0644 files | the release key set (current and next): the wrapper's only key source. `keys/retired` lists retired key ids, never re-added, even by a downgrade |
   | `/etc/serverdock/floor` | root, 0644 | the **security floor**: the highest manifest `floor` line ever installed, never an installed version; the wrapper ignores manifests below it; raised by every root install to max(current, the installed manifest's `floor`), lowered only by an explicit, recorded `--allow-below-floor` |
   | `/etc/serverdock/server.env` | root, 0600 | **the user's**: `SERVERDOCK_FLAGS=`; written once when missing, never changed afterwards |
   | `/etc/systemd/system/serverdock.service` | root, 0644 | **ours**: replaced on every install; marked with a header comment |
   | `/etc/systemd/system/serverdock.service.d/` | root | **the user's**: drop-ins; never touched (`doctor` warns when one overrides a hardening setting) |
   | `/etc/systemd/system/serverdock-host-update-{check,upgrade,reboot}.{path,service}` | root, 0644 | **ours** (ADR 0028, plan 0030): three dormant path units and three static oneshot services that run `serverdock host-update run <kind>` through the wrapper; written by install and upgrade unless the opt-out marker exists; marked with the same header comment |
   | `/var/lib/serverdock/host-requests/` | `serverdock`, 0700 | the empty request files the service creates to ask for a server update (ADR 0028) |
   | `/var/lib/serverdock-host/updates/` | root:serverdock 0750, files 0640 | `status.json` and `log.txt` that root writes and the service only reads (ADR 0028); kept by uninstall |
   | `/etc/serverdock/host-updates.off` | root, 0644 | the opt-out marker (`--no-host-updates`, `host-updates disable`); later upgrades respect it |

6. **A hardened unit.** `ProtectSystem=strict` with `ReadWritePaths=/var/lib/serverdock`, `ProtectHome=read-only`, `PrivateTmp`, `PrivateDevices`, `PrivateIPC`, `RemoveIPC`, `ProtectProc=invisible`, `NoExecPaths=/` with `ExecPaths=/var/lib/serverdock/bin/`, the kernel-protection switches, `ProtectClock`, `RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK`, `SystemCallFilter=@system-service`, `MemoryDenyWriteExecute`, `UMask=0077`, `MemoryMax=512M`, `OOMScoreAdjust=-500`, `Environment=GODEBUG=disablethp=1`. Every line is kept only if plan 0009 step 1 shows it works with Docker socket access, Caddy and the bind-root checks. No secret ever goes in an `Environment=` line: systemd exposes unit environment "to unprivileged clients via D-Bus IPC" ([systemd.exec](https://www.freedesktop.org/software/systemd/man/latest/systemd.exec.html)); the agent token stays in a 0600 file (G11).
7. **The installer logic lives in the binary.** `install.sh` is a short POSIX script for fresh installs and repair: it verifies the release with `openssl` and hands over to the verified binary (`serverdock install`). **Updates use `sudo serverdock upgrade`**, and repairs of a working install use `sudo serverdock upgrade --reinstall`: the installed binary, after the wrapper's check, downloads and verifies the new release with its own embedded keys and runs the new binary's installer. `install.sh --reinstall` is only for an install whose wrapper check fails or which has no binary left. "Already installed" is said only for a complete install (our current unit, enabled and active, no pending lifecycle event); anything less continues as a repair. Signals are deferred during placement and unit writes. There is one install path with guards (ownership, verification, the security floor, the server's own database compatibility check, consent for an older version, M7b's update state), a fixed write order, and resumability: re-running the same command finishes an interrupted run.
8. **Supported targets in M7a:** Debian 12 and 13, Ubuntu 22.04, 24.04 and 26.04, amd64 and arm64, Docker Engine 25 or later (plan 0002 Q7). Other systemd distributions are refused unless the user passes an explicit override, and are untested. The docs list only the pairs with a recorded real install.

**Alternatives considered.**

- **Run as root.** No gain over Docker access (both are root-equivalent), and it gives up the capability bounding set, `NoNewPrivileges` and the file-system protections. Rejected.
- **A container image as the install.** Needs host networking, the Docker socket and workarounds for the bind-root checks, and loses systemd supervision and `Type=notify`. Rejected for M7a; it may return later as an alternative.
- **`DynamicUser=yes`.** The uid changes per start, which conflicts with a persistent `DATA` and with `admin reset` as the owner. Rejected.
- **A root-owned binary in `/usr/local/bin`.** M7b would need a root helper to swap it. Rejected; instead the root wrapper refuses to run the service-writable binary unless it matches its signed manifest.
- **An install-state file and `.new` config files (dpkg-style).** Removed in review as code with little value: `server.env` is written once and never touched; changed defaults are announced in the CHANGELOG.

**Consequences.**

- A compromised service can replace its own binary, but root will not run it unless it matches a manifest signed by a release key; `doctor` reports a mismatch. The service user remains root-equivalent through Docker.
- Root commands on an installed system need `openssl` (for the wrapper's check). The first root command after an update pays a copy and a hash of the binary (about 0.2 s) and leaves one verified copy (about 57 MB) in `/var/lib/serverdock-cli/`; later root commands only verify the manifests. Nothing is put in a tmpfs.
- A start that cannot succeed stops after one try (exit 78) instead of looping, and says why; a hung migration ends after 10 minutes with nothing changed.
- `serverdock upgrade` is the update path until M7b; the M7a → M7b hop is one more `upgrade` that rewrites the unit with what M7b needs.
- Hosts without systemd, non-Linux hosts and Docker older than 25 are refused with a reason and a next step.
- Footprint: none at idle. `GODEBUG=disablethp=1` removes the transparent-huge-page RSS steps on hosts with THP set to `always`.
