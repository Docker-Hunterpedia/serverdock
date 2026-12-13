# 0028 — Server (Linux) updates from the panel: three fixed root operations behind dormant path units

**Status:** Proposed (plan [0030](../plans/0030-host-updates-from-the-panel.md), DRAFT). Amends [ADR 0019](0019-abuse-and-host-protection.md) decision 3 for this case only. · **Date:** 2026-12-13

**Context.**

- The maintainer asked on 2026-12-13 that Linux updates "need to be run from the dashboard itself, not just announced". Plan 0023 only announces them (pending count, "Restart needed", a guide) and says ServerDock never runs `apt` or reboots.
- ADR 0019 decision 3: "The panel never triggers root." It prints the command instead. The reason is that a firewall or sshd change can lock the admin out, and only a new SSH session proves SSH still works. A package upgrade, a package-list refresh and a reboot are a different kind of change: they take no argument from the panel and do not change who can reach the server.
- The service runs unprivileged (ADR 0016): `NoNewPrivileges`, `CapabilityBoundingSet=CAP_NET_BIND_SERVICE`, `ProtectSystem=strict` with `ReadWritePaths=/var/lib/serverdock` only. It cannot run `apt`, cannot use sudo, and has no D-Bus right to start units. It is still root-equivalent through the Docker socket (accepted risk), so a new root path is defence in depth, but it must not give the service a typed lever on the host.
- Root must never run a binary the service can write. Every run of the installed binary by root goes through the wrapper `/usr/local/bin/serverdock`, which runs only a verified copy matching a signed manifest (ADR 0016, ADR 0017).
- The footprint promise (ADR 0011): no new idle work.

**Decision.**

1. **The panel may trigger root only for an argument-free, fixed operation that cannot lock the admin out.** This replaces "the panel never triggers root" (ADR 0019 decision 3, second bullet) for exactly three operations:
   - `check`: `apt-get update`, then a simulated `--with-new-pkgs upgrade` that lists the packages;
   - `upgrade`: `apt-get -y --with-new-pkgs upgrade`, non-interactive, keeping every changed configuration file the admin edited (`--force-confdef --force-confold`), with needrestart in list mode;
   - `reboot`: `systemctl reboot`, refused while the server has been up less than 10 minutes or dpkg is busy.

   The firewall, sshd, add-ons and anything else that can lock the admin out stay **CLI-only with the deadman** (ADR 0019 decisions 3 and 4, unchanged). `full-upgrade`, `autoremove`, restarting Docker, scheduling, and any package name, version or flag from the panel are not panel operations.
2. **The trigger is the existence of a file, never its content.** One systemd path unit per operation, `serverdock-host-update-<kind>.path`, with `PathExists=/var/lib/serverdock/host-requests/<kind>` (the service's only writable directory). It starts the matching static oneshot `serverdock-host-update-<kind>.service`. The operation is fixed by the unit, not by the file. Root unlinks the file through a directory descriptor opened without following links, and never opens, reads or follows it.
3. **Root runs only the verified binary.** Each unit's `ExecStart=` is `/usr/local/bin/serverdock host-update run <kind>`: the ADR 0016 wrapper, so the service-writable `DATA/bin/serverdock` runs as root only when it matches a signed manifest. The subcommand takes the kind from its argument list (written by the installer), runs fixed argument vectors with a fixed environment, and refuses anything else.
4. **Root reports through root-owned files; the service only reads them, and only while someone is looking.** Status and log go to `/var/lib/serverdock-host/updates/` (root 0755, files 0644, capped). Package-manager output is untrusted: control characters are stripped and URLs with credentials are redacted before it is written. It is shown only to signed-in users: never in alerts, the audit log, job errors, tokens, MCP or the AI.
5. **Panel actions are session-only and confirmed.** `host.updates_check` (Sensitive), `host.updates_upgrade` and `host.reboot` (destructive: fresh two-factor and the server's name typed). Tokens, MCP and webhooks are denied. They run as one system job kind with one lock key, refused during a self-update (ADR 0018), while the scheduler is paused, and while a ShieldDock deadman is armed. A reboot writes its audit intent first; its outcome is settled after the boot from the change of `boot_id`, never claimed before.
6. **On by default, with an opt-out.** Fresh installs and `sudo serverdock upgrade` install and enable the units on supported Debian and Ubuntu hosts. `--no-host-updates` on install and upgrade, and `sudo serverdock host-updates disable`, remove them and leave a root-owned marker so later upgrades respect the choice. Container installs and other distributions do not get them, and the panel says so.

**Consequences.**

- **Idle cost: none.** Path units are inotify watches held by PID 1; ServerDock adds no goroutine, timer or poll. The service reads the status file only when someone opens Settings › Updates or a run is in progress.
- **Attack surface grows** by six static root units and one root subcommand. A compromised service can make root run, at will: a package-list refresh, an upgrade of already-configured sources, and a reboot at most once per 10 minutes of uptime. It cannot choose a package, a flag, a source or a command. That is less than the Docker socket already gives it.
- **Lockout is unlikely, not impossible.** An upgrade keeps edited configuration files, so sshd and firewall settings stay as they are. A reboot into a kernel that does not boot, or an upgrade that restarts sshd while it is broken, would still lock the admin out. Both are the same risk as the admin typing `sudo apt upgrade` and `sudo reboot`. The provider's console is the way back, and the guide says so.
- **Apps stop when Docker is upgraded.** The preview flags `docker-ce`, `docker.io`, `containerd.io` and `containerd`, and the confirmation says every app stops for tens of seconds. Plan 0023's restart watch reports what came back.
- `upgrade` does not refresh the package lists itself. It installs what the last `check` previewed, so the preview the admin confirmed is what is installed (unless another apt run changed the lists in between).
- `uninstall` removes the six units and the request directory. `/var/lib/serverdock-host/` stays outside what `uninstall` deletes (ADR 0019).
- The RHEL family and container installs show "Not available on this system" with the safe-update guide.

**Alternatives rejected.**

- **Keep printing commands (status quo).** Overruled by the maintainer.
- **A sudoers rule or capabilities for the service.** Breaks ADR 0016 (`NoNewPrivileges`, bounding set).
- **A root helper listening on a socket.** A long-running root process that parses input from the service, with idle RAM. Rejected in ADR 0019 for the same reason.
- **One path unit that reads the requested operation from the file.** Root would parse service-written data. Three units cost three tiny static files and remove the parser.
- **`unattended-upgrades` configured by ServerDock.** It is a policy change on the host, not an operation the admin asked for, and it already exists for those who want it. The panel shows whether it is on.
- **Running the operations through a privileged container over the Docker socket.** Works, but hides root actions from systemd and the journal, and depends on Docker being healthy while Docker itself may be upgrading.
