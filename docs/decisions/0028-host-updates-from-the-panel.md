# 0028 — Server (Linux) updates from the panel: three fixed root operations behind dormant path units

**Changed by [0052](0052-two-factor-at-sign-in-counts-for-the-session.md):** installing updates and restarting need the signed-in session and the typed name, not a fresh code.

**Status:** Accepted (implemented in the M10a PR), Revision 2 (plan [0030](../plans/0030-host-updates-from-the-panel.md), review rounds 1 and 2 resolved). Amends [ADR 0019](0019-abuse-and-host-protection.md) decision 3 for this case only. · **Date:** 2026-12-13

**Context.**

- **The request.** On 2026-12-13 the maintainer asked that Linux updates "need to be run from the dashboard itself, not just announced". Plan 0023 only announces them, and says ServerDock never runs `apt` or reboots the server.
- **ADR 0019 decision 3: "The panel never triggers root."** The panel prints the command instead. The reason is that a firewall or sshd change can lock the admin out, and only a new SSH session proves SSH still works. Refreshing the package lists, upgrading packages and rebooting are a different kind of change: they take no argument from the panel, and they are not meant to change who can reach the server.
- **The service cannot run any of this itself.** It runs unprivileged (ADR 0016): `NoNewPrivileges`, `CapabilityBoundingSet=CAP_NET_BIND_SERVICE`, and `ProtectSystem=strict` with `ReadWritePaths=/var/lib/serverdock` only. It cannot run `apt`, cannot use sudo, and has no D-Bus right to start units. It is still root-equivalent through the Docker socket (an accepted risk), so a new root path is defence in depth. Even so, it must never give the service a typed lever on the host.
- **The wrapper.** Every run of the installed binary by root goes through `/usr/local/bin/serverdock` (ADR 0016, ADR 0017). For root, the wrapper verifies the signed manifests and runs a root-owned cached copy, `/var/lib/serverdock-cli/cache/<sha256>`, whose hash matches one of them. It never runs the service-writable `DATA/bin/serverdock` itself.
- **The footprint promise** (ADR 0011): no new idle work.

**Decision.**

1. **The panel may trigger root only for an argument-free, fixed operation that cannot lock the admin out.** This replaces "the panel never triggers root" (ADR 0019 decision 3, second bullet) for exactly three operations:
   - **`check`:** `apt-get update`, then a simulated `--with-new-pkgs upgrade` that lists the packages.
   - **The refresh limit.** `apt-get update` runs at most once per 5 minutes, whichever operation runs it. Root enforces this on a shared last-refresh time: `check` is refused within the limit, and `upgrade` skips the refresh and uses the lists from the last one.
   - **`upgrade`:**
     - `apt-get update` first (unless the limit skips it), then the same simulation;
     - if the simulation differs from the one the admin last checked, the upgrade is refused and the new list is shown for review. The comparison is a hash of every `Inst` line after cleaning, including lines the parser could not read;
     - otherwise `apt-get -y --with-new-pkgs upgrade` runs, non-interactive, with `--force-confdef --force-confold` and `UCF_FORCE_CONFFOLD=1`, and with needrestart set to list only and suspended;
     - no `--allow-*` or `--force-yes` option is ever passed.
   - **`reboot`:** `systemctl reboot --check-inhibitors=yes`. It is refused:
     - when the server has been up less than 10 minutes;
     - after 3 panel reboots in 24 hours;
     - while dpkg is busy or was interrupted;
     - after an upgrade that failed, until a check succeeds.

   The firewall, sshd, add-ons and anything else that can lock the admin out stay **CLI-only, with the deadman** (ADR 0019 decisions 3 and 4, unchanged). These are never panel operations: `full-upgrade`, `autoremove`, restarting Docker, scheduling, and any package name, version or flag from the panel.
2. **The trigger is whether a file exists, never what it contains.** Each operation has a systemd path unit, `serverdock-host-update-<kind>.path`, with `PathExists=/var/lib/serverdock/host-requests/<kind>`, in the service's only writable directory. It starts the matching static oneshot `serverdock-host-update-<kind>.service`, which has a start limit. The unit decides the operation; the file does not.
   - Root checks the request directory (opened without following links, owned by the service user) **before** removing anything.
   - Root removes the entry through that directory descriptor. It never opens, reads or follows the entry.
   - A request older than 120 s by `st_ctime` is refused.
3. **Root runs only the verified binary.** Each unit's `ExecStart=` is `/usr/local/bin/serverdock host-update run <kind>`.
   - The subcommand takes the kind from its argument list, which the installer wrote. It runs fixed argument vectors with a fixed environment and refuses anything else.
   - It holds the install lock for the whole run, so it never overlaps `install`, `upgrade`, `uninstall` or another run.
   - Old signed releases stay runnable down to the security floor, so **a security fix to `host-update run` or to the wrapper must raise the manifest floor**.
4. **Root reports through files it owns. The service only reads them, and only while someone is looking.**
   - Status and log go to `/var/lib/serverdock-host/updates/`: root:serverdock, the directory 0750 and the files 0640, size-capped. Root sets the owner and mode explicitly, and refuses to write into a directory with any other owner or mode.
   - Every run records the `boot_id`. A run that still says `running` under another `boot_id` is reported as interrupted.
   - Package-manager output is untrusted. Before it is written, control characters, escape sequences, bidi and zero-width characters are stripped. Then the credentials in **every URL on every line** (userinfo, query values, long path tokens) are redacted.
   - That output, and the package list, are shown only to signed-in admins. They never reach alerts, the audit log, job errors, tokens, MCP or the AI.
5. **Panel actions are session-only and confirmed.**
   - `host.updates_check` is Sensitive.
   - `host.updates_upgrade` and `host.reboot` are destructive: fresh two-factor, and the server's name typed.
   - Tokens, MCP and webhooks are denied.
   - They run as one system job kind, with at most one queued or running at a time. They are refused during a self-update (ADR 0018), while the scheduler is paused, and while a ShieldDock deadman is armed. A reboot is also refused while other jobs run.
   - A reboot writes its audit intent first. Its outcome is settled after the boot from the change of `boot_id`; success is never claimed before that.
6. **On by default, with an opt-out.**
   - Fresh installs and `sudo serverdock upgrade` write the units on supported Debian and Ubuntu hosts, and enable the path units after `daemon-reload`.
   - `--no-host-updates` (on install and upgrade) and `sudo serverdock host-updates disable` remove them and leave a root-owned marker, so later upgrades respect the choice.
   - Lifecycle commands stop only the `.path` units, never a running `.service`.
   - Container installs and other distributions get no units, and the panel says so.

**Uninstall** (the same list as plan 0030 D6 and `docs/install.md`):
1. stop and disable the three `.path` units;
2. remove the six `serverdock-host-update-*` unit files;
3. remove `/etc/serverdock/host-updates.off`;
4. remove `/var/lib/serverdock/host-requests/` (with `DATA`, when `DATA` is removed);
5. keep `/var/lib/serverdock-host/updates/`, which is outside what `uninstall` deletes (ADR 0019). The uninstall output lists it, with the command to remove it.

**Consequences.**

- **Liveness.** The runner holds an OFD write lock on `/run/serverdock-host-update-run.alive` (root:serverdock 0640, set on every run) while it runs; if the lock cannot be taken the run is refused as busy. The service only asks (`F_OFD_GETLK` with a write-lock probe, so any lock reads as alive), so it cannot block a run with it, and other local users cannot open the file. No lock while the status says `running` means the runner died, and the panel says interrupted.

- **Idle cost: none.** Path units are inotify watches held by PID 1. ServerDock adds no goroutine, timer or poll. The service reads the files only when someone opens Settings › Updates or a run is in progress.
- **The attack surface grows** by six static root units and one root subcommand. A compromised service can make root run:
  - a package-list refresh, at most once per 5 minutes across `check` and `upgrade`;
  - an upgrade from sources already configured;
  - a reboot, at most once per 10 minutes of uptime and 3 times in 24 hours.

  It cannot choose a package, a flag, a source or a command. That is less than the Docker socket already gives it.
- **Lockout is unlikely, not impossible.**
  - Configuration files the admin edited are kept, both dpkg's and ucf's. Whether every package (`openssh-server`'s `sshd_config`, `grub-pc`'s device question) behaves safely without a terminal is still being confirmed (plan 0030 F8). Until then, the docs do not promise that sshd's configuration is never changed.
  - A reboot into a kernel that does not boot is the same risk as the admin typing `sudo reboot`.
  - The provider's console is the way back, and the dialog and the guide say so.
- **Apps stop when Docker is upgraded.** The preview flags `docker-ce`, `docker.io`, `containerd.io` and `containerd`, and the confirmation says every app stops for tens of seconds. Plan 0023's restart watch reports what came back.
- **What is installed is what was previewed**, or the run stops and shows the new list for review. Its lists are at most 5 minutes old.
- **The RHEL family and container installs** show "Not available on this system", with the safe-update guide.

**Alternatives rejected.**

- **Keep printing commands (the status quo).** Overruled by the maintainer.
- **A sudoers rule or capabilities for the service.** It breaks ADR 0016 (`NoNewPrivileges`, the bounding set).
- **A root helper listening on a socket.** A long-running root process that parses input from the service, and costs idle RAM. ADR 0019 rejected it for the same reason.
- **One path unit that reads the requested operation from the file.** Root would parse data the service wrote. Three units cost three tiny static files and remove the parser.
- **`unattended-upgrades` configured by ServerDock.** That is a policy change on the host, not an operation the admin asked for, and it already exists for those who want it. The panel shows whether it is on.
- **Running the operations in a privileged container over the Docker socket.** It works, but it hides root actions from systemd and the journal, and it depends on Docker being healthy while Docker itself may be upgrading.
